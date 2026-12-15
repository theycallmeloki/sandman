package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/internal/backup"
)

const (
	backupManifestName    = backup.ManifestName
	backupManifestFormat  = backup.ManifestFormat
	backupManifestVersion = backup.ManifestVersion
)

// backupStateRoots is the authoritative state inventory a backup captures
// (in addition to the store's repos and tags). Keep this explicit: a new
// durable state directory must be added here or it is silently omitted from
// recovery archives.
var backupStateRoots = []string{
	"repos", "tags", "jobs", "pipelines", "dedup", "logs", "spout",
	"triggers", "transactions", "deliveries", "journal", "audit", "recovery",
	"health", "artifacts",
}

var backupExcludedRoots = []string{"secrets", "jobs/*/secrets"}

// backupDaemonDirs are the daemon-owned trees written after the store tree.
// jobs uses the secret-mount filter; these directories are written with the
// same per-file hash collector as repos/tags.
var backupDaemonDirs = []string{
	"pipelines", "dedup", "logs", "spout", "triggers", "transactions",
	"deliveries", "journal", "audit", "recovery", "health", "artifacts",
}

// Compatibility aliases: the shared archive types live in internal/backup
// so the server writer and the CLI verifier use one implementation.
type backupEntry = backup.Entry
type backupManifest = backup.Manifest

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
	d.recordBackupSuccess(time.Now().UTC().Format(time.RFC3339Nano))
	return nil
}

// verifyBackupArchive reads a backup stream and checks its versioned
// manifest against the actual file entries and checksums. It detects
// missing, corrupt or unexpected entries; restore code should call this
// before applying an archive to a state directory.
func verifyBackupArchive(r io.Reader) error {
	_, err := backup.Verify(r)
	return err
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
