package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	backupManifestName    = "manifest.json"
	backupManifestFormat  = "sandman-backup"
	backupManifestVersion = 1
)

// backupStateRoots is the authoritative state inventory a backup captures
// (in addition to the store's repos and tags). Keep this explicit: a new
// durable state directory must be added here or it is silently omitted from
// recovery archives.
var backupStateRoots = []string{
	"repos", "tags", "jobs", "pipelines", "dedup", "logs", "spout",
	"triggers", "transactions", "deliveries", "journal", "audit", "recovery",
}

var backupExcludedRoots = []string{"secrets", "jobs/*/secrets"}

// backupDaemonDirs are the daemon-owned trees written after the store tree.
// jobs uses the secret-mount filter; these directories are written with the
// same per-file hash collector as repos/tags.
var backupDaemonDirs = []string{
	"pipelines", "dedup", "logs", "spout", "triggers", "transactions",
	"deliveries", "journal", "audit", "recovery",
}

type backupEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// backupManifest versions the archive and records every included regular
// file's archive path, byte size and SHA-256. It is written as the final tar
// entry so the manifest describes the exact bytes captured by this backup.
type backupManifest struct {
	Format    string        `json:"format"`
	Version   int           `json:"version"`
	CreatedAt string        `json:"created_at"`
	State     []string      `json:"state"`
	Excluded  []string      `json:"excluded"`
	Entries   []backupEntry `json:"entries"`
}

// backupH streams the entire control-plane state as a tar.gz: the store's
// own dirs (repos, tags) under the store write lock — the single-writer's
// buffer, pending repo writes queue on the mutex and land after the
// snapshot — then the daemon-owned dirs, whose writes are individually
// atomic (tmp+rename). Restore: stop the daemon, extract the archive into
// the state dir, start the daemon.
//
// The archive ends with a versioned manifest.json recording the
// authoritative state inventory, exclusions and a SHA-256 for every included
// regular file. verifyBackupArchive validates the manifest against the tar
// entries before restore.
//
// The archive deliberately carries no secret material. A backup is a
// state snapshot, not a credential dump: the secret store (secrets/) is
// omitted, and the per-job secret bind directories (jobs/<id>/secrets/),
// which hold plaintext copies of mounted values, are pruned from the jobs
// tree. Everything else under those dirs — job records, logs, outputs —
// is preserved. Secret bindings in pipeline specs and job records name
// secrets only; the values must be recreated (or restored from an
// operator-controlled store) after a restore.
func (d *daemon) backupH(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="sandman-backup.tar.gz"`)
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	entries := make([]backupEntry, 0, 256)
	record := func(path string, size int64, sha string) error {
		entries = append(entries, backupEntry{Path: path, Size: size, SHA256: sha})
		return nil
	}
	if err := d.store.BackupTarWithHashes(tw, record); err != nil {
		return err
	}
	// jobs first, with the secret mount dirs pruned; then every other
	// daemon-owned dir, including the recovery journals. "secrets" is
	// absent on purpose (see above).
	if err := d.store.TarDirFilteredWithHashes(tw, filepath.Join(d.state, "jobs"), "jobs", skipJobSecretMounts, record); err != nil {
		return err
	}
	for _, dir := range backupDaemonDirs {
		if err := d.store.TarDirFilteredWithHashes(tw, filepath.Join(d.state, dir), dir, nil, record); err != nil {
			return err
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	manifest := backupManifest{
		Format:    backupManifestFormat,
		Version:   backupManifestVersion,
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		State:     append([]string(nil), backupStateRoots...),
		Excluded:  append([]string(nil), backupExcludedRoots...),
		Entries:   entries,
	}
	mb, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("backup manifest: %w", err)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:     backupManifestName,
		Mode:     0o644,
		ModTime:  time.Now().UTC(),
		Size:     int64(len(mb)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		return fmt.Errorf("backup manifest header: %w", err)
	}
	if _, err := tw.Write(mb); err != nil {
		return fmt.Errorf("backup manifest write: %w", err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("backup tar close: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("backup gzip close: %w", err)
	}
	return nil
}

// verifyBackupArchive reads a backup stream and checks its versioned
// manifest against the actual file entries and checksums. It detects
// missing, corrupt or unexpected entries; restore code should call this
// before applying an archive to a state directory.
func verifyBackupArchive(r io.Reader) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("backup verify: gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	actual := map[string]backupEntry{}
	var manifest *backupManifest
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("backup verify: tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Name == backupManifestName {
			b, err := io.ReadAll(tr)
			if err != nil {
				return fmt.Errorf("backup verify: read manifest: %w", err)
			}
			var m backupManifest
			if err := json.Unmarshal(b, &m); err != nil {
				return fmt.Errorf("backup verify: decode manifest: %w", err)
			}
			manifest = &m
			continue
		}
		h := sha256.New()
		n, err := io.Copy(h, tr)
		if err != nil {
			return fmt.Errorf("backup verify: read %s: %w", hdr.Name, err)
		}
		actual[hdr.Name] = backupEntry{
			Path:   hdr.Name,
			Size:   n,
			SHA256: hex.EncodeToString(h.Sum(nil)),
		}
	}
	if manifest == nil {
		return fmt.Errorf("backup verify: missing %s", backupManifestName)
	}
	if manifest.Format != backupManifestFormat {
		return fmt.Errorf("backup verify: unsupported format %q", manifest.Format)
	}
	if manifest.Version != backupManifestVersion {
		return fmt.Errorf("backup verify: unsupported version %d", manifest.Version)
	}
	listed := make(map[string]backupEntry, len(manifest.Entries))
	for _, e := range manifest.Entries {
		if _, dup := listed[e.Path]; dup {
			return fmt.Errorf("backup verify: duplicate manifest entry %q", e.Path)
		}
		listed[e.Path] = e
	}
	for path, want := range listed {
		got, ok := actual[path]
		if !ok {
			return fmt.Errorf("backup verify: missing entry %q", path)
		}
		if got.Size != want.Size || got.SHA256 != want.SHA256 {
			return fmt.Errorf("backup verify: corrupt entry %q", path)
		}
	}
	for path := range actual {
		if _, ok := listed[path]; !ok {
			return fmt.Errorf("backup verify: unlisted entry %q", path)
		}
	}
	return nil
}

// skipJobSecretMounts reports whether a path under the jobs tree is a
// per-job secret bind dir (jobs/<id>/secrets[/...]) or anything beneath
// it. The bind dir is named "secrets" only by the secret-binding code
// (execute.go, service.go), so pruning that subtree cannot drop job
// artifacts.
func skipJobSecretMounts(rel string, _ bool) bool {
	parts := strings.Split(rel, "/")
	return len(parts) >= 2 && parts[1] == "secrets"
}
