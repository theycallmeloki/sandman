package assessment

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"sandman/internal/stateinventory"
)

// ErrConflict reports differing assessment bytes for an existing deterministic
// id. The existing record is authoritative and never rewritten.
var ErrConflict = errors.New("revision assessment integrity conflict")

// Root returns the directory holding persisted revision assessments under
// stateDir.
func Root(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootAssessments)
}

// validJobID matches the store's safe-name rule for a job directory component:
// non-empty, not dot/dotdot, no leading dot, no path separators.
func validJobID(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		switch name[i] {
		case '/', '\\':
			return false
		}
	}
	return name[0] != '.'
}

// Path returns the immutable record path for jobID under root. Invalid job
// identities (path separators, traversal, empty) are refused with "".
func Path(root, jobID string) string {
	if !validJobID(jobID) {
		return ""
	}
	return filepath.Join(root, jobID+".json")
}

// Load reads and strictly verifies one persisted record.
func Load(root, jobID string) (*Assessment, []byte, error) {
	path := Path(root, jobID)
	if path == "" {
		return nil, nil, fmt.Errorf("revision assessment: invalid job id %q", jobID)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	a, err := Decode(b)
	if err != nil {
		return nil, nil, fmt.Errorf("revision assessment %s: %w", jobID, err)
	}
	if a.Subject.JobID != jobID {
		return nil, nil, fmt.Errorf("revision assessment %s: subject jobId %q mismatch", jobID, a.Subject.JobID)
	}
	return a, b, nil
}

// Save persists one immutable assessment with write-once semantics. Existing
// identical hashes are an idempotent success; existing differing bytes/hashes
// are an integrity conflict and never overwritten. Writes are atomic: the
// canonical bytes are written to a synced temporary file and linked into place
// so a concurrent writer can never replace a committed record.
func Save(root string, a *Assessment) ([]byte, error) {
	if a == nil {
		return nil, fmt.Errorf("revision assessment: nil document")
	}
	if err := a.Seal(); err != nil {
		return nil, err
	}
	if err := Validate(a); err != nil {
		return nil, err
	}
	path := Path(root, a.Subject.JobID)
	if path == "" {
		return nil, fmt.Errorf("revision assessment: invalid job id %q", a.Subject.JobID)
	}
	b, err := CanonicalJSON(*a)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if existing, existingBytes, rerr := Load(root, a.Subject.JobID); rerr == nil {
		if existing.AssessmentHash == a.AssessmentHash && existing.ID == a.ID {
			return existingBytes, nil
		}
		return nil, fmt.Errorf("%w: job %s already has assessment %s (%s), refusing %s (%s)",
			ErrConflict, a.Subject.JobID, existing.ID, existing.AssessmentHash, a.ID, a.AssessmentHash)
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: existing assessment for job %s is unreadable: %v", ErrConflict, a.Subject.JobID, rerr)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("revision assessment: create directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return nil, fmt.Errorf("revision assessment: create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("revision assessment: chmod temp: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("revision assessment: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("revision assessment: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("revision assessment: close temp: %w", err)
	}
	// Link is atomic and refuses an existing target, so a concurrent writer
	// can never overwrite a committed record.
	if err := os.Link(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		if existing, existingBytes, rerr := Load(root, a.Subject.JobID); rerr == nil {
			if existing.AssessmentHash == a.AssessmentHash && existing.ID == a.ID {
				return existingBytes, nil
			}
			return nil, fmt.Errorf("%w: job %s assessment write conflicted with existing record", ErrConflict, a.Subject.JobID)
		}
		return nil, fmt.Errorf("revision assessment: commit %s: %w", a.Subject.JobID, err)
	}
	_ = os.Remove(tmpName)
	if df, derr := os.Open(dir); derr == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return b, nil
}
