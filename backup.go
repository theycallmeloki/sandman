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
	"sync"
	"time"

	"sandman/internal/backup"
	"sandman/internal/stateinventory"
)

const (
	backupManifestName    = backup.ManifestName
	backupManifestFormat  = backup.ManifestFormat
	backupManifestVersion = backup.ManifestVersion
)

// Compatibility aliases: the shared archive types live in internal/backup
// so the server writer and the CLI verifier use one implementation.
type backupEntry = backup.Entry
type backupManifest = backup.Manifest

// backupH streams the entire control-plane state as a tar.gz: first the
// metadata roots (jobs, pipelines, deliveries, transactions, journal,
// backfills, promotions, ...), whose records are atomically replaced
// (tmp+rename), then the store's repos/tags tree under the store write lock.
// Restore: stop the daemon, extract the archive into the state dir, start
// the daemon.
//
// Capture order is the consistency barrier (reference-before-target): a
// writer persists the immutable commit record (or starts the commit) before
// the job/pipeline/delivery/backfill metadata that names its commit id, and
// the repos/tags tree is captured last under the store write lock. Any
// metadata record observed in the archive therefore has its commit and CAS
// objects present in the same archive; commits finishing after the metadata
// barrier appear in the later repo capture as harmless extra/open revisions.
// See internal/backup/snapshot.go for the full consistency model.
//
// The archive ends with a versioned manifest.json recording the
// authoritative state inventory, exclusions, snapshot metadata and a SHA-256
// for every included regular file. verifyBackupArchive validates the
// manifest and the semantic reference graph before restore.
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
	if err := d.writeBackupArchive(w); err != nil {
		return err
	}
	d.recordBackupSuccess(time.Now().UTC().Format(time.RFC3339Nano))
	return nil
}

// writeBackupArchive streams the complete control-plane backup (all registry
// declared backup roots, exclusions, and the versioned manifest) to w. It
// records the health backup timestamp only via the caller, so scheduled
// backups can verify the landed archive before counting it as successful.
func (d *daemon) writeBackupArchive(w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	entries := make([]backupEntry, 0, 256)
	record := func(path string, size int64, sha string) error {
		entries = append(entries, backupEntry{Path: path, Size: size, SHA256: sha})
		return nil
	}
	// Capture roots in reference-before-target order: every metadata root
	// first, then the store-locked repos/tags tree once under the store write
	// lock. The lock is held only for the store tree, not the whole archive.
	roots, snapshotInfo := backup.CapturePlan(stateinventory.BackupEntries())
	storeCaptured := false
	for _, root := range roots {
		switch root.Backup.Capture {
		case stateinventory.CaptureStoreLocked:
			if storeCaptured {
				continue
			}
			storeCaptured = true
			if hooks := d.backupCaptureHooks(); hooks.beforeStore != nil {
				hooks.beforeStore()
			}
			if err := d.store.BackupTarWithHashes(tw, record); err != nil {
				return err
			}
		case stateinventory.CaptureJobsFiltered, stateinventory.CaptureDirectory:
			rootName := root.Name
			skip := func(rel string, _ bool) bool {
				return stateinventory.ExcludedFromBackup(rootName, rel)
			}
			if err := d.store.TarDirFilteredWithHashes(tw, filepath.Join(d.state, rootName), rootName, skip, record); err != nil {
				return err
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	manifest := backupManifest{
		Format:    backupManifestFormat,
		Version:   backupManifestVersion,
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		State:     stateinventory.BackupRoots(),
		Excluded:  stateinventory.BackupExclusions(),
		Entries:   entries,
		Snapshot:  &snapshotInfo,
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
// manifest against the actual file entries and checksums, then verifies the
// semantic reference graph (jobs, commits, refs, CAS objects, spec commits,
// deliveries, transactions, backfills, promotions, quarantine evidence). It
// detects missing, corrupt or unexpected entries and dangling references;
// restore code should call this before applying an archive to a state
// directory.
func verifyBackupArchive(r io.Reader) error {
	_, err := backup.Verify(r)
	return err
}

// backupCaptureHooks is the deterministic test seam around the metadata
// barrier and store capture. Production leaves it unset.
type backupCaptureHooks struct {
	// beforeStore runs after every metadata root has been captured and
	// before the store-locked repos/tags tree is captured.
	beforeStore func()
}

var backupCaptureHookRegistry sync.Map // *daemon -> backupCaptureHooks

func (d *daemon) setBackupCaptureHooks(h backupCaptureHooks) {
	backupCaptureHookRegistry.Store(d, h)
}

func (d *daemon) backupCaptureHooks() backupCaptureHooks {
	if h, ok := backupCaptureHookRegistry.Load(d); ok {
		return h.(backupCaptureHooks)
	}
	return backupCaptureHooks{}
}

// skipJobSecretMounts reports whether a path under the jobs tree is a
// per-job secret bind dir (jobs/<id>/secrets[/...]) or anything beneath it,
// as declared by the state ownership registry's jobs exclusion pattern. The
// bind dir is named "secrets" only by the secret-binding code (execute.go,
// service.go), so pruning that subtree cannot drop job artifacts.
func skipJobSecretMounts(rel string, _ bool) bool {
	return stateinventory.ExcludedFromBackup(stateinventory.RootJobs, rel)
}
