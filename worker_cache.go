package main

// Cache-aware remote shipping and placement affinity helpers.
//
// Input digests are the content hashes of the files a job's datum will
// read. They serve two advisory purposes:
//
//   - placement: when a job must be placed on a registered worker, an
//     eligible worker that already advertises more of the job's input
//     digests is preferred, without relaxing label, GPU, liveness, or
//     capacity constraints;
//   - transfer: when shipping a datum attempt to a worker that advertised
//     holding a file's digest, the control plane sends a digest reference
//     instead of the file bytes. The worker verifies the digest before
//     using the cached file; a miss/corruption returns the missing digests
//     and the control plane retries once with the full bytes.
//
// Neither hint is proof of correctness: cache contents are rebuildable
// derived state and every read is digest-verified.

import (
	"errors"
	"fmt"
	"sort"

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

// shipDatumSides reads a datum's per-side files and builds the exec wire
// sides. With useCache and a host that advertised the file's digest, the
// file is sent as a digest reference (no bytes on the wire); otherwise the
// bytes travel as before. Digest is always populated so a cache-enabled
// worker can populate its cache from a full shipment.
func (d *daemon) shipDatumSides(jx *jobExec, dt datum, useCache bool) ([]execSide, error) {
	var sides []execSide
	for _, sd := range dt.Sides {
		side := execSide{Name: sd.Name}
		for _, f := range sd.Files {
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

// cacheShipFile decides one wire file: when useCache is set and host
// advertised the content digest, the file travels as a digest reference
// with no bytes; otherwise the bytes ship alongside the digest.
func cacheShipFile(path string, data []byte, host *execHost, useCache bool) shipFile {
	digest := cache.Digest(data)
	sf := shipFile{Path: path, Digest: digest}
	if useCache && host != nil && host.hasCachedDigest(digest) {
		sf.CacheRef = true
	} else {
		sf.Data = data
	}
	return sf
}

// inputAffinityDigests returns the distinct content digests of a job's
// resolved input views, used only as scheduler affinity hints. Resolution
// failures yield no hints (placement and input preparation still report
// the real error through their own paths); a cache hint must never block
// or alter placement correctness.
func (d *daemon) inputAffinityDigests(pl pipelineRec, rec *jobRec) []string {
	mat, err := execution.Materialize(pl.Pipeline.Input, jobExecutionRequest(rec), d.store, d.store)
	if err != nil {
		return nil
	}
	set := map[string]struct{}{}
	for _, view := range mat.Views {
		for _, e := range view {
			h, err := e.Hash(d.store)
			if err != nil || h == "" {
				continue
			}
			set[h] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for dg := range set {
		out = append(out, dg)
	}
	sort.Strings(out)
	return out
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
