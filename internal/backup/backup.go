// Package backup holds the versioned manifest and verification logic shared
// by the server's backup writer and the CLI's offline verifier. The archive
// format lives here so one implementation validates every backup archive.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"sandman/internal/stateinventory"
)

const (
	// ManifestName is the final tar entry carrying the archive manifest.
	ManifestName = "manifest.json"
	// ManifestFormat identifies a sandman control-plane backup.
	ManifestFormat = "sandman-backup"
	// ManifestVersion is the current manifest version.
	ManifestVersion = 1
)

// Entry is one regular file captured by a backup.
type Entry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest versions the archive and records every included regular file's
// archive path, byte size and SHA-256. It is written as the final tar entry
// so it describes the exact bytes captured by this backup.
type Manifest struct {
	Format    string        `json:"format"`
	Version   int           `json:"version"`
	CreatedAt string        `json:"created_at"`
	State     []string      `json:"state"`
	Excluded  []string      `json:"excluded"`
	Entries   []Entry       `json:"entries"`
	Snapshot  *SnapshotInfo `json:"snapshot,omitempty"`
}

// Result is the verified archive summary.
type Result struct {
	Manifest   *Manifest
	FileCount  int
	TotalBytes int64
	Semantic   *SemanticResult
}

// StateRoots returns the control-plane state inventory a v1 backup must
// declare in its manifest, derived from the central state ownership registry.
// Omitting a declared root silently drops that state from recovery archives,
// and the verifier rejects a manifest whose state inventory is incomplete.
func StateRoots() []string {
	return stateinventory.BackupRoots()
}

// DaemonStateRoots returns the daemon-owned directory roots written after the
// store's repos/tags tree and the filtered jobs tree. Each is captured
// recursively with the shared per-file hash collector.
func DaemonStateRoots() []string {
	return stateinventory.BackupRootsByCapture(stateinventory.CaptureDirectory)
}

// ExcludedRoots returns the manifest exclusion inventory derived from the
// state ownership registry (excluded roots plus per-root exclusion patterns).
func ExcludedRoots() []string {
	return stateinventory.BackupExclusions()
}

// Verify reads a backup stream and checks its versioned manifest against the
// actual file entries and checksums. It detects missing, corrupt, unlisted
// and truncated entries. It never writes to or modifies a state directory.
func Verify(r io.Reader) (*Result, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("backup verify: truncated archive: gzip: %w", err)
		}
		return nil, fmt.Errorf("backup verify: gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	actual := map[string]Entry{}
	meta := map[string][]byte{}
	var manifest *Manifest
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("backup verify: truncated archive: tar: %w", err)
			}
			return nil, fmt.Errorf("backup verify: tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Name == ManifestName {
			if manifest != nil {
				return nil, fmt.Errorf("backup verify: duplicate %s", ManifestName)
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("backup verify: read manifest: %w", err)
			}
			var m Manifest
			if err := json.Unmarshal(b, &m); err != nil {
				return nil, fmt.Errorf("backup verify: decode manifest: %w", err)
			}
			manifest = &m
			continue
		}
		h := sha256.New()
		var buf *bytes.Buffer
		w := io.Writer(h)
		if isSemanticMetaPath(hdr.Name) {
			buf = &bytes.Buffer{}
			w = io.MultiWriter(h, buf)
		}
		n, err := io.Copy(w, tr)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("backup verify: truncated archive: read %s: %w", hdr.Name, err)
			}
			return nil, fmt.Errorf("backup verify: read %s: %w", hdr.Name, err)
		}
		if buf != nil {
			meta[hdr.Name] = buf.Bytes()
		}
		actual[hdr.Name] = Entry{
			Path:   hdr.Name,
			Size:   n,
			SHA256: hex.EncodeToString(h.Sum(nil)),
		}
	}
	// tar.Reader stops at the tar end-of-archive blocks without consuming the
	// gzip trailer. Drain the rest so a truncated gzip stream or bad checksum
	// is detected instead of passing verification.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("backup verify: truncated archive: gzip stream: %w", err)
		}
		return nil, fmt.Errorf("backup verify: corrupt gzip stream: %w", err)
	}
	if manifest == nil {
		return nil, fmt.Errorf("backup verify: missing %s", ManifestName)
	}
	if manifest.Format != ManifestFormat {
		return nil, fmt.Errorf("backup verify: unsupported format %q", manifest.Format)
	}
	if manifest.Version != ManifestVersion {
		return nil, fmt.Errorf("backup verify: unsupported version %d", manifest.Version)
	}
	listed := make(map[string]Entry, len(manifest.Entries))
	for _, e := range manifest.Entries {
		if _, dup := listed[e.Path]; dup {
			return nil, fmt.Errorf("backup verify: duplicate manifest entry %q", e.Path)
		}
		listed[e.Path] = e
	}
	var total int64
	for _, want := range manifest.Entries {
		got, ok := actual[want.Path]
		if !ok {
			return nil, fmt.Errorf("backup verify: missing entry %q", want.Path)
		}
		if got.Size != want.Size || got.SHA256 != want.SHA256 {
			return nil, fmt.Errorf("backup verify: corrupt entry %q: size %d (want %d), sha256 %s (want %s)",
				want.Path, got.Size, want.Size, got.SHA256, want.SHA256)
		}
		total += got.Size
	}
	var unexpected []string
	for path := range actual {
		if _, ok := listed[path]; !ok {
			unexpected = append(unexpected, path)
		}
	}
	if len(unexpected) > 0 {
		sort.Strings(unexpected)
		return nil, fmt.Errorf("backup verify: unexpected entry %q (not in manifest)", unexpected[0])
	}
	declared := make(map[string]bool, len(manifest.State))
	for _, root := range manifest.State {
		declared[root] = true
	}
	for _, root := range StateRoots() {
		if !declared[root] {
			return nil, fmt.Errorf("backup verify: missing state root %q", root)
		}
	}
	for root := range declared {
		if !stateinventory.IsBackupIncluded(root) {
			return nil, fmt.Errorf("backup verify: state root %q is not declared as backup-included", root)
		}
	}
	sem, err := verifySemanticsWithMode(actual, meta, manifest.Snapshot != nil)
	if err != nil {
		return nil, err
	}
	return &Result{Manifest: manifest, FileCount: len(actual), TotalBytes: total, Semantic: sem}, nil
}

// isSemanticMetaPath reports whether an archive entry is a metadata record
// whose references the semantic verifier checks. Content-addressed blobs,
// logs and scratch trees are deliberately not buffered.
func isSemanticMetaPath(p string) bool {
	switch {
	case strings.HasPrefix(p, "jobs/"):
		parts := strings.Split(p, "/")
		return len(parts) == 3 && (parts[2] == "job.json" || parts[2] == "quality.json")
	case strings.HasPrefix(p, "repos/"):
		parts := strings.Split(p, "/")
		if len(parts) == 4 {
			if parts[1] == "" || parts[1] == ".objects" {
				return false
			}
			if parts[2] == "commits" && strings.HasSuffix(parts[3], ".json") {
				return true
			}
			if parts[2] == "refs" && !strings.HasPrefix(parts[3], ".ref-tmp-") && !strings.HasSuffix(parts[3], ".tmp") {
				return true
			}
		}
		return len(parts) == 3 && parts[2] == "default"
	case strings.HasPrefix(p, "pipelines/"),
		strings.HasPrefix(p, "deliveries/"),
		strings.HasPrefix(p, "transactions/"),
		strings.HasPrefix(p, "journal/"),
		strings.HasPrefix(p, "backfills/"),
		strings.HasPrefix(p, "promotions/"),
		strings.HasPrefix(p, "dispositions/"):
		return strings.HasSuffix(p, ".json")
	}
	return false
}
