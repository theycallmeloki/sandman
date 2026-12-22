package objectstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"sandman/client"
)

const verificationReportLimit = 256

// MigrateOptions controls one bounded, resumable mirror-backfill invocation.
// MaxObjects <= 0 scans all remaining local CAS objects. Repair explicitly
// replaces a corrupt derived mirror object; without it corruption is an
// error and nothing is overwritten. Fault is a test-only crash-injection seam.
type MigrateOptions struct {
	MaxObjects int
	Repair     bool
	Fault      func(point string) error
}

// MigrateResult reports the persisted journal and whether this invocation
// reached the end of the local CAS listing.
type MigrateResult struct {
	Journal Journal
	Done    bool
}

// LoadJournal reads and validates the migration journal. A missing journal
// returns (nil, nil). A corrupt journal returns ErrCorruptJournal; newer
// versions return ErrNewerVersion.
func LoadJournal(stateDir string) (*Journal, error) {
	raw, err := os.ReadFile(JournalPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("object store journal: read: %w", err)
	}
	var j Journal
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrCorruptJournal, err)
	}
	if j.SchemaVersion > client.ObjectStoreJournalSchemaVersion {
		return nil, fmt.Errorf("%w: migration journal schemaVersion %d (supported %d)",
			ErrNewerVersion, j.SchemaVersion, client.ObjectStoreJournalSchemaVersion)
	}
	if j.SchemaVersion != client.ObjectStoreJournalSchemaVersion {
		return nil, fmt.Errorf("%w: unsupported schemaVersion %d", ErrCorruptJournal, j.SchemaVersion)
	}
	switch j.State {
	case client.ObjectStoreMigrationInProgress, client.ObjectStoreMigrationCompleted,
		client.ObjectStoreMigrationFailed, client.ObjectStoreMigrationRolledBack:
	default:
		return nil, fmt.Errorf("%w: invalid state %q", ErrCorruptJournal, j.State)
	}
	if j.Cursor != "" && !ValidDigest(j.Cursor) {
		return nil, fmt.Errorf("%w: invalid cursor", ErrCorruptJournal)
	}
	if j.Scanned < 0 || j.Copied < 0 || j.Skipped < 0 || j.Verified < 0 || j.Failed < 0 {
		return nil, fmt.Errorf("%w: negative counters", ErrCorruptJournal)
	}
	return &j, nil
}

func saveJournal(stateDir string, j *Journal) error {
	if j == nil {
		return fmt.Errorf("object store journal: nil")
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("object store journal: encode: %w", err)
	}
	b = append(b, '\n')
	return writeFileAtomic(JournalPath(stateDir), b, 0o644)
}

// ErrorClass maps an error to a stable, path-free and digest-free class used
// in the migration journal.
func ErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrDigestMismatch):
		return "digest_mismatch"
	case errors.Is(err, ErrSizeMismatch):
		return "size_mismatch"
	case errors.Is(err, ErrCorrupt):
		return "corrupt"
	case errors.Is(err, ErrReadOnly):
		return "read_only"
	case errors.Is(err, ErrTooLarge):
		return "too_large"
	case errors.Is(err, ErrUnsupportedBackend):
		return "unsupported_backend"
	case errors.Is(err, ErrInvalidDigest):
		return "invalid_digest"
	case errors.Is(err, ErrCorruptJournal):
		return "corrupt_journal"
	case errors.Is(err, ErrNewerVersion):
		return "newer_version"
	case errors.Is(err, ErrDisabled):
		return "disabled"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	default:
		return "io_error"
	}
}

func faultAt(opts MigrateOptions, point string) error {
	if opts.Fault == nil {
		return nil
	}
	return opts.Fault(point)
}

type mirrorOutcome int

const (
	mirrorCopied mirrorOutcome = iota
	mirrorVerifiedExisting
	mirrorVanished
)

// Migrate copies every local CAS object to the configured shared mirror in
// deterministic digest order. Each object is verified on both sides, staged
// atomically, and its progress cursor is committed atomically to the journal
// before advancing. Re-running after a crash/failure resumes from the last
// committed cursor; re-running a completed migration starts a new incremental
// scan and skips already-verified objects. A changed target identity resets
// the journal so an old cursor can never skip objects in a new mirror.
func Migrate(ctx context.Context, local, shared Backend, stateDir string, opts MigrateOptions) (MigrateResult, error) {
	if local == nil {
		return MigrateResult{}, fmt.Errorf("%w: nil source backend", ErrUnsupportedBackend)
	}
	if err := RequireMirrorBackend(shared); err != nil {
		return MigrateResult{}, err
	}
	if opts.MaxObjects < 0 {
		return MigrateResult{}, fmt.Errorf("objectstore migrate: maxObjects must be non-negative")
	}
	if err := checkContext(ctx); err != nil {
		return MigrateResult{}, err
	}

	targetID := shared.TargetID()
	now := nowTimestamp()
	loaded, err := LoadJournal(stateDir)
	if err != nil {
		if errors.Is(err, ErrCorruptJournal) {
			// The journal is an operational hint, never authority. Losing it
			// only costs a verified rescan; every copy is idempotent.
			loaded = nil
		} else {
			return MigrateResult{}, err
		}
	}
	var j *Journal
	fresh := loaded == nil ||
		loaded.State == client.ObjectStoreMigrationCompleted ||
		loaded.State == client.ObjectStoreMigrationRolledBack ||
		loaded.TargetID != targetID
	if fresh {
		j = &Journal{
			SchemaVersion: client.ObjectStoreJournalSchemaVersion,
			State:         client.ObjectStoreMigrationInProgress,
			Backend:       shared.Name(),
			TargetID:      targetID,
			StartedAt:     now,
			UpdatedAt:     now,
		}
	} else {
		copy := *loaded
		j = &copy
		j.State = client.ObjectStoreMigrationInProgress
		j.Backend = shared.Name()
		j.CompletedAt = ""
		j.LastError = ""
		j.UpdatedAt = now
	}
	if err := saveJournal(stateDir, j); err != nil {
		return MigrateResult{Journal: *j}, err
	}
	res := MigrateResult{Journal: *j}

	processed := 0
	more := false
	listLimit := 0
	if opts.MaxObjects > 0 {
		listLimit = opts.MaxObjects + 1
	}
	var objectErr error
	listErr := local.List(ctx, ListOptions{After: j.Cursor, Limit: listLimit}, func(info ObjectInfo) error {
		if objectErr != nil {
			return objectErr
		}
		if opts.MaxObjects > 0 && processed >= opts.MaxObjects {
			more = true
			return nil
		}
		processed++
		if err := checkContext(ctx); err != nil {
			objectErr = err
			return err
		}
		if err := ValidateInfo(info); err != nil {
			objectErr = err
			return err
		}
		if err := faultAt(opts, "before-object"); err != nil {
			objectErr = err
			return err
		}
		outcome, err := mirrorOne(ctx, local, shared, info, opts.Repair)
		if err != nil {
			objectErr = err
			return err
		}
		if err := faultAt(opts, "after-object"); err != nil {
			objectErr = err
			return err
		}
		next := *j
		next.Scanned++
		switch outcome {
		case mirrorCopied:
			next.Copied++
			next.Verified++
		case mirrorVerifiedExisting:
			next.Skipped++
			next.Verified++
		case mirrorVanished:
			next.Skipped++
		}
		next.Cursor = info.SHA256
		next.UpdatedAt = nowTimestamp()
		if err := faultAt(opts, "before-journal-commit"); err != nil {
			objectErr = err
			return err
		}
		if err := saveJournal(stateDir, &next); err != nil {
			objectErr = err
			return err
		}
		*j = next
		if err := faultAt(opts, "after-journal-commit"); err != nil {
			objectErr = err
			return err
		}
		return nil
	})
	err = listErr
	if err == nil {
		err = objectErr
	}
	if err != nil {
		j.State = client.ObjectStoreMigrationFailed
		j.Failed++
		j.LastError = ErrorClass(err)
		j.UpdatedAt = nowTimestamp()
		saveErr := saveJournal(stateDir, j)
		res.Journal = *j
		if saveErr != nil {
			return res, errors.Join(err, saveErr)
		}
		return res, err
	}
	j.UpdatedAt = nowTimestamp()
	if more {
		j.State = client.ObjectStoreMigrationInProgress
	} else {
		j.State = client.ObjectStoreMigrationCompleted
		j.CompletedAt = j.UpdatedAt
	}
	if err := saveJournal(stateDir, j); err != nil {
		return MigrateResult{Journal: *j}, err
	}
	res.Journal = *j
	res.Done = !more
	return res, nil
}

func mirrorOne(ctx context.Context, local, shared Backend, info ObjectInfo, repair bool) (mirrorOutcome, error) {
	sha := info.SHA256
	if _, err := shared.Stat(ctx, sha); err == nil {
		// Existing target: verify both sides before accepting it as mirrored.
		if verr := VerifyObject(ctx, local, sha, info.Size); verr != nil {
			if errors.Is(verr, ErrNotFound) {
				return mirrorVanished, nil
			}
			if errors.Is(verr, ErrDigestMismatch) || errors.Is(verr, ErrSizeMismatch) {
				return 0, fmt.Errorf("%w: local %s (%w)", ErrCorrupt, sha, verr)
			}
			return 0, verr
		}
		verr := VerifyObject(ctx, shared, sha, info.Size)
		if verr == nil {
			return mirrorVerifiedExisting, nil
		}
		if errors.Is(verr, ErrNotFound) {
			return copyOne(ctx, local, shared, info)
		}
		if errors.Is(verr, ErrDigestMismatch) || errors.Is(verr, ErrSizeMismatch) || errors.Is(verr, ErrCorrupt) {
			if !repair {
				return 0, fmt.Errorf("%w: mirror %s (%w)", ErrCorrupt, sha, verr)
			}
			if derr := shared.Delete(ctx, sha); derr != nil {
				return 0, derr
			}
			return copyOne(ctx, local, shared, info)
		}
		return 0, verr
	} else if !errors.Is(err, ErrNotFound) {
		return 0, err
	}
	return copyOne(ctx, local, shared, info)
}

func copyOne(ctx context.Context, local, shared Backend, info ObjectInfo) (mirrorOutcome, error) {
	sha := info.SHA256
	r, err := local.Open(ctx, sha)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return mirrorVanished, nil
		}
		if errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrSizeMismatch) || errors.Is(err, ErrCorrupt) {
			return 0, fmt.Errorf("%w: local %s (%w)", ErrCorrupt, sha, err)
		}
		return 0, err
	}
	if r.Info().Size != info.Size {
		_ = r.Close()
		return 0, fmt.Errorf("%w: local %s (%w)", ErrCorrupt, sha, ErrSizeMismatch)
	}
	putRes, putErr := shared.Put(ctx, sha, info.Size, r)
	closeErr := r.Close()
	if putErr != nil {
		if errors.Is(putErr, ErrDigestMismatch) || errors.Is(putErr, ErrSizeMismatch) {
			return 0, fmt.Errorf("%w: local %s (%w)", ErrCorrupt, sha, putErr)
		}
		return 0, putErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if !putRes.Verified {
		return 0, fmt.Errorf("%w: mirror put %s did not verify", ErrCorrupt, sha)
	}
	if putRes.Created {
		return mirrorCopied, nil
	}
	return mirrorVerifiedExisting, nil
}

// VerifyOptions bounds a mirror verification scan.
type VerifyOptions struct {
	After       string
	MaxObjects  int
	CheckExtras bool
}

// VerifyResult reports bounded mirror parity against local CAS. Missing,
// corrupt, and extra lists are capped at 256 samples with full counts.
type VerifyResult struct {
	Checked      int
	Verified     int
	Complete     bool
	Missing      []string
	MissingCount int
	Corrupt      []string
	CorruptCount int
	Extra        []string
	ExtraCount   int
}

// OK reports whether the verified slice is complete and matches local CAS.
func (r VerifyResult) OK() bool {
	return r.Complete && r.MissingCount == 0 && r.CorruptCount == 0 && r.ExtraCount == 0
}

// Verify streams every local CAS object (bounded by options) and verifies the
// mirror holds matching bytes and exact size. Missing or corrupt mirror
// objects and (when requested) extra mirror keys are reported without error;
// backend I/O failures return an error. Verify never writes state.
func Verify(ctx context.Context, local, shared Backend, opts VerifyOptions) (VerifyResult, error) {
	if local == nil || shared == nil {
		return VerifyResult{}, fmt.Errorf("%w: nil backend", ErrUnsupportedBackend)
	}
	if opts.MaxObjects < 0 {
		return VerifyResult{}, fmt.Errorf("objectstore verify: maxObjects must be non-negative")
	}
	if opts.After != "" {
		if err := ValidateDigest(opts.After); err != nil {
			return VerifyResult{}, err
		}
	}
	var res VerifyResult
	processed := 0
	more := false
	listLimit := 0
	if opts.MaxObjects > 0 {
		listLimit = opts.MaxObjects + 1
	}
	err := local.List(ctx, ListOptions{After: opts.After, Limit: listLimit}, func(info ObjectInfo) error {
		if opts.MaxObjects > 0 && processed >= opts.MaxObjects {
			more = true
			return nil
		}
		processed++
		if err := checkContext(ctx); err != nil {
			return err
		}
		if err := ValidateInfo(info); err != nil {
			return err
		}
		res.Checked++
		verr := VerifyObject(ctx, shared, info.SHA256, info.Size)
		switch {
		case verr == nil:
			res.Verified++
		case errors.Is(verr, ErrNotFound):
			res.MissingCount++
			if len(res.Missing) < verificationReportLimit {
				res.Missing = append(res.Missing, info.SHA256)
			}
		case errors.Is(verr, ErrDigestMismatch) || errors.Is(verr, ErrSizeMismatch) || errors.Is(verr, ErrCorrupt):
			res.CorruptCount++
			if len(res.Corrupt) < verificationReportLimit {
				res.Corrupt = append(res.Corrupt, info.SHA256)
			}
		default:
			return verr
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	res.Complete = !more
	if opts.CheckExtras {
		err = shared.List(ctx, ListOptions{}, func(info ObjectInfo) error {
			if err := checkContext(ctx); err != nil {
				return err
			}
			if err := ValidateInfo(info); err != nil {
				return err
			}
			_, serr := local.Stat(ctx, info.SHA256)
			if serr == nil {
				return nil
			}
			if !errors.Is(serr, ErrNotFound) {
				return serr
			}
			res.ExtraCount++
			if len(res.Extra) < verificationReportLimit {
				res.Extra = append(res.Extra, info.SHA256)
			}
			return nil
		})
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

// PruneOptions bounds derived-mirror reconciliation.
type PruneOptions struct {
	After      string
	MaxObjects int
}

// PruneResult reports how many derived mirror keys were checked/removed.
type PruneResult struct {
	Scanned  int
	Removed  int
	Complete bool
}

// PruneMirror removes derived mirror objects that no longer exist in local
// CAS, in bounded digest order. It never modifies local CAS. Callers must
// ensure the mirror namespace is owned by this daemon (the configured shared
// root is a dedicated mirror).
func PruneMirror(ctx context.Context, local, shared Backend, opts PruneOptions) (PruneResult, error) {
	if local == nil || shared == nil {
		return PruneResult{}, fmt.Errorf("%w: nil backend", ErrUnsupportedBackend)
	}
	caps := shared.Capabilities()
	if caps.ReadOnly || !caps.Delete || !caps.List || !caps.ImmutableKeys {
		return PruneResult{}, fmt.Errorf("%w: mirror %s cannot prune", ErrUnsupportedBackend, shared.Name())
	}
	if opts.MaxObjects < 0 {
		return PruneResult{}, fmt.Errorf("objectstore prune: maxObjects must be non-negative")
	}
	if opts.After != "" {
		if err := ValidateDigest(opts.After); err != nil {
			return PruneResult{}, err
		}
	}
	var res PruneResult
	processed := 0
	more := false
	listLimit := 0
	if opts.MaxObjects > 0 {
		listLimit = opts.MaxObjects + 1
	}
	err := shared.List(ctx, ListOptions{After: opts.After, Limit: listLimit}, func(info ObjectInfo) error {
		if opts.MaxObjects > 0 && processed >= opts.MaxObjects {
			more = true
			return nil
		}
		processed++
		if err := checkContext(ctx); err != nil {
			return err
		}
		if err := ValidateInfo(info); err != nil {
			return err
		}
		res.Scanned++
		if _, err := local.Stat(ctx, info.SHA256); err == nil {
			return nil
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := shared.Delete(ctx, info.SHA256); err != nil {
			return err
		}
		res.Removed++
		return nil
	})
	if err != nil {
		return res, err
	}
	res.Complete = !more
	return res, nil
}

// RollbackOptions controls mirror rollback. Prune explicitly reconciles
// derived mirror keys against local CAS; local CAS is never changed.
type RollbackOptions struct {
	Prune      bool
	After      string
	MaxObjects int
}

// RollbackResult reports the rolled-back journal and optional prune result.
type RollbackResult struct {
	Journal Journal
	Prune   PruneResult
}

// Rollback marks the mirror migration rolled back and optionally prunes
// derived mirror keys absent from local CAS. It never deletes or rewrites
// local CAS objects. A corrupt journal is replaced safely; a newer-version
// journal is refused.
func Rollback(ctx context.Context, local, shared Backend, stateDir string, opts RollbackOptions) (RollbackResult, error) {
	if shared == nil {
		return RollbackResult{}, fmt.Errorf("%w: nil mirror backend", ErrUnsupportedBackend)
	}
	if opts.Prune && local == nil {
		return RollbackResult{}, fmt.Errorf("%w: nil source backend", ErrUnsupportedBackend)
	}
	if err := checkContext(ctx); err != nil {
		return RollbackResult{}, err
	}
	loaded, err := LoadJournal(stateDir)
	if err != nil {
		if errors.Is(err, ErrCorruptJournal) {
			loaded = nil
		} else {
			return RollbackResult{}, err
		}
	}
	now := nowTimestamp()
	var j *Journal
	if loaded == nil {
		j = &Journal{
			SchemaVersion: client.ObjectStoreJournalSchemaVersion,
			Backend:       shared.Name(),
			TargetID:      shared.TargetID(),
			StartedAt:     now,
		}
	} else {
		copy := *loaded
		j = &copy
		if j.Backend == "" {
			j.Backend = shared.Name()
		}
		if j.TargetID == "" {
			j.TargetID = shared.TargetID()
		}
	}
	j.State = client.ObjectStoreMigrationRolledBack
	j.LastError = ""
	j.UpdatedAt = now
	j.CompletedAt = now
	if err := saveJournal(stateDir, j); err != nil {
		return RollbackResult{Journal: *j}, err
	}
	res := RollbackResult{Journal: *j}
	if opts.Prune {
		pr, perr := PruneMirror(ctx, local, shared, PruneOptions{After: opts.After, MaxObjects: opts.MaxObjects})
		res.Prune = pr
		if perr != nil {
			return res, perr
		}
	}
	return res, nil
}
