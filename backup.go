package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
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
// metadata roots in reverse-reference order (promotions, deliveries,
// backfills, ..., then jobs/pipelines), whose records are atomically replaced
// (tmp+rename), then the store's repos/tags tree under the store write lock.
// Restore: stop the daemon, extract the archive into the state dir, start
// the daemon.
//
// Capture order is the consistency barrier (reference-before-target): a
// writer persists the target of a reference before the metadata record that
// names it, and each referencing root is captured before the root that owns
// its targets. Promotions are captured before deliveries, deliveries and
// backfills before jobs, and jobs/pipelines before the store-locked
// repos/tags tree. Any metadata record observed in the archive therefore has
// its referenced jobs, deliveries, commits, and CAS objects present in the
// same archive; records written after their root was captured are simply
// absent from the older metadata view (never observed with a missing
// target). Multi-file mutable roots such as backfill generations are
// captured under their mutation lock, and hidden staging generations are
// excluded. See internal/backup/snapshot.go for the full consistency model.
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
	if err := d.requirePermission(r, permBackupRead, client.AccessScope{}); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="sandman-backup.tar.gz"`)
	started := time.Now().UTC()
	if err := d.writeBackupArchive(w); err != nil {
		d.emitBackupEvent(backupRunStatusFailed, started.Format(time.RFC3339Nano), "",
			err.Error(), backupRunTriggerManual, "", "write_failed", time.Since(started).Milliseconds())
		return err
	}
	finished := time.Now().UTC()
	d.recordBackupSuccess(finished.Format(time.RFC3339Nano))
	d.emitBackupEvent(backupRunStatusSuccess, started.Format(time.RFC3339Nano), "",
		"", backupRunTriggerManual, "", "", finished.Sub(started).Milliseconds())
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
	// Capture roots in reference-before-target order: dependent metadata
	// roots first, then the store-locked repos/tags tree once under the
	// store write lock. The lock is held only for the store tree, not the
	// whole archive; multi-file mutable roots take their own mutation lock
	// for the duration of their walk.
	roots, snapshotInfo := backup.CapturePlan(stateinventory.BackupEntries())
	storeCaptured := false
	for _, root := range roots {
		if hooks := d.backupCaptureHooks(); hooks.beforeRoot != nil {
			hooks.beforeRoot(root.Name)
		}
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
			skip := func(rel string, isDir bool) bool {
				if stateinventory.ExcludedFromBackup(rootName, rel) {
					return true
				}
				// Backfill generations are staged in hidden
				// ".<id>.staging-<gen>" directories before an atomic
				// rename. They are scratch, never authoritative state, and
				// may disappear at any point in SaveRecord.
				return isDir && isHiddenBackupStagingDir(rel)
			}
			capture := func() error {
				return d.store.TarDirFilteredWithHashes(tw, filepath.Join(d.state, rootName), rootName, skip, record)
			}
			var err error
			if rootName == stateinventory.RootBackfills {
				// Backfill generations/progress are multi-file mutable
				// records; every writer holds backfillStateMu across the
				// staging rename, manifest commit, and old-generation
				// cleanup. Capturing under the same lock prevents walking
				// a half-transitioned generation set.
				backfillStateMu.Lock()
				err = capture()
				backfillStateMu.Unlock()
			} else {
				err = capture()
			}
			if err != nil {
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
	// beforeRoot runs before a named backup root is captured.
	beforeRoot func(root string)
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

// isHiddenBackupStagingDir reports whether rel names a hidden staging
// generation directory (for example "backfills/.bf-1.staging-000002").
// These scratch directories are written before an atomic rename and may be
// removed or renamed concurrently, so a capture must never include them.
func isHiddenBackupStagingDir(rel string) bool {
	base := path.Base(filepath.ToSlash(rel))
	return strings.HasPrefix(base, ".") && strings.Contains(base, ".staging-")
}

// skipJobSecretMounts reports whether a path under the jobs tree is a
// per-job secret bind dir (jobs/<id>/secrets[/...]) or anything beneath it,
// as declared by the state ownership registry's jobs exclusion pattern. The
// bind dir is named "secrets" only by the secret-binding code (execute.go,
// service.go), so pruning that subtree cannot drop job artifacts.
func skipJobSecretMounts(rel string, _ bool) bool {
	return stateinventory.ExcludedFromBackup(stateinventory.RootJobs, rel)
}
