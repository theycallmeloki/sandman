package main

// Cache-aware remote shipping and placement affinity helpers.
//
// Input digests are the content hashes of the files a job's datum will
// read. They serve two advisory purposes:
//
//   - placement: when a job must be placed on a registered worker,
//     placement_factors.go and placement_score.go score eligible workers by
//     cached input bytes and transfer estimate among the other policy
//     factors, without relaxing label, GPU, liveness, or capacity
//     constraints;
//   - transfer: when shipping a datum attempt to a worker that advertised
//     holding a file's digest, the control plane sends a digest reference
//     instead of the file bytes. The worker verifies the digest before
//     using the cached file; a miss/corruption returns the missing digests
//     and the control plane retries once with the full bytes.
//
// Neither hint is proof of correctness: cache contents are rebuildable
// derived state and every read is digest-verified.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"sandman/internal/cache"
	"sandman/internal/execution"
)

// execCacheMissError reports that a worker could not satisfy one or more
// digest-referenced inputs from its cache (missing, expired, or corrupted).
// The control plane responds by re-shipping the full file bytes.
type execCacheMissError struct {
	Digests []string
}

func (e *execCacheMissError) Error() string {
	return fmt.Sprintf("worker input cache miss: %d digest(s)", len(e.Digests))
}

// shipDatumSides builds a datum's per-side files for the exec wire. For a
// host that advertised streaming input support, each file is shipped as an
// ordered list of stored CAS blob references plus its full digest/size;
// the worker streams those objects over HTTP instead of receiving one
// base64 JSON payload. For older hosts the historical inline Data path is
// preserved byte-for-byte. With useCache and a host that advertised the
// file's digest, the file is sent as a digest reference (no bytes on the
// wire); the worker verifies it locally, and a miss is retried with the full
// streaming reference (or inline bytes for an older host).
func (d *daemon) shipDatumSides(jx *jobExec, dt datum, useCache bool) ([]execution.ExecSide, error) {
	var sides []execution.ExecSide
	stream := jx != nil && jx.host != nil && jx.host.StreamInputs
	for _, sd := range dt.Sides {
		side := execution.ExecSide{Name: sd.Name}
		for _, f := range sd.Files {
			if stream {
				parts, digest, size, err := d.sideFileShipParts(jx, sd, f)
				if err != nil {
					return nil, err
				}
				side.Files = append(side.Files, streamShipFile(f, parts, digest, size, jx.host, useCache))
				continue
			}
			data, err := d.sideFileData(jx, sd, f)
			if err != nil {
				return nil, err
			}
			side.Files = append(side.Files, cacheShipFile(f, data, jx.host, useCache))
		}
		sides = append(sides, side)
	}
	return sides, nil
}

// streamShipFile builds a streaming wire file. Empty files have no parts and
// a null-omitted Parts field (the worker handles an empty inline payload,
// whose digest is SHA-256 of zero bytes). A cache reference omits Parts: the
// control plane re-ships them in the fallback request only on a miss.
func streamShipFile(path string, parts []execution.ShipPart, digest string, size int64, host *execHost, useCache bool) execution.ShipFile {
	sf := execution.ShipFile{Path: path, Digest: digest, Size: size, Parts: parts}
	if useCache && host != nil && host.hasCachedDigest(digest) {
		sf.CacheRef = true
		sf.Parts = nil
	}
	return sf
}

// sideFileShipParts resolves one datum side file into ordered CAS blob
// parts and its full content digest/size without buffering the file. A
// single-part file's digest is the blob's content address; multi-part
// (append/union) files are hashed incrementally with a bounded buffer.
func (d *daemon) sideFileShipParts(jx *jobExec, sd datumSide, f string) ([]execution.ShipPart, string, int64, error) {
	var parts []execution.ShipPart
	if refs, ok := sd.Merge[f]; ok {
		for _, r := range refs {
			if len(r.Parts) > 0 {
				// Preserve the historical merge concatenation order: every
				// recorded part contributes its bytes in branch order.
				for _, part := range r.Parts {
					parts = append(parts, execution.ShipPart{Digest: part.SHA})
				}
				continue
			}
			if r.Hash == "" {
				return nil, "", 0, fmt.Errorf("input reference for %q has no content digest", f)
			}
			parts = append(parts, execution.ShipPart{Digest: r.Hash})
		}
	} else {
		entry := jx.views[sd.Name][f]
		raw := entry.Parts()
		// ViewEntry content is the accumulated segments after the last
		// overwrite contribution; mirrors ViewEntry.Bytes/Size.
		start := 0
		for i, p := range raw {
			if p.Overwrite {
				start = i
			}
		}
		for _, part := range raw[start:] {
			parts = append(parts, execution.ShipPart{Digest: part.SHA})
		}
	}
	if len(parts) == 0 {
		sum := sha256.Sum256(nil)
		return nil, hex.EncodeToString(sum[:]), 0, nil
	}
	var total int64
	for i := range parts {
		if !cache.ValidDigest(parts[i].Digest) {
			return nil, "", 0, fmt.Errorf("invalid input content digest %q", parts[i].Digest)
		}
		info, err := os.Stat(d.store.ObjectPath(parts[i].Digest))
		if err != nil {
			return nil, "", 0, err
		}
		parts[i].Size = info.Size()
		total += info.Size()
	}
	if len(parts) == 1 {
		return parts, parts[0].Digest, parts[0].Size, nil
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	for _, part := range parts {
		fh, err := os.Open(d.store.ObjectPath(part.Digest))
		if err != nil {
			return nil, "", 0, err
		}
		n, copyErr := io.CopyBuffer(h, fh, buf)
		closeErr := fh.Close()
		if copyErr != nil {
			return nil, "", 0, copyErr
		}
		if closeErr != nil {
			return nil, "", 0, closeErr
		}
		if n != part.Size {
			return nil, "", 0, fmt.Errorf("input blob %s changed while hashing: read %d of %d bytes", part.Digest, n, part.Size)
		}
	}
	return parts, hex.EncodeToString(h.Sum(nil)), total, nil
}

// cacheShipFile decides one legacy inline wire file: when useCache is set
// and host advertised the content digest, the file travels as a digest
// reference with no bytes; otherwise the bytes ship alongside the digest.
func cacheShipFile(path string, data []byte, host *execHost, useCache bool) execution.ShipFile {
	digest := cache.Digest(data)
	sf := execution.ShipFile{Path: path, Digest: digest}
	if useCache && host != nil && host.hasCachedDigest(digest) {
		sf.CacheRef = true
	} else {
		sf.Data = data
	}
	return sf
}

// isCacheMissError reports whether err is a worker cache miss and returns
// its missing digests.
func isCacheMissError(err error) ([]string, bool) {
	var miss *execCacheMissError
	if errors.As(err, &miss) {
		return miss.Digests, true
	}
	return nil, false
}
