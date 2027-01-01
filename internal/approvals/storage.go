package approvals

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// Dir returns the approval record directory under the daemon state root.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootApprovals)
}

// RecordPath returns the on-disk path for one approval record id.
func RecordPath(stateDir, id string) string {
	return filepath.Join(Dir(stateDir), id+".json")
}

// Save atomically persists one approval record as <state>/approvals/<id>.json.
// Response-only replayed state is never written and the caller owns locking.
func Save(stateDir string, rec *client.ApprovalRecord) error {
	if rec == nil || !ValidID(rec.ID) {
		return fmt.Errorf("invalid approval record id")
	}
	out := *rec
	out.Replayed = false
	NormalizeRecord(&out)
	b, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := Dir(stateDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-approval-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, RecordPath(stateDir, rec.ID))
}

// Load reads and validates one persisted approval record. A missing record or
// non-canonical id returns found=false without error; corrupt, mismatched, or
// unsealed records return an error (mismatched/unsealed as *Refusal).
func Load(stateDir, id string) (client.ApprovalRecord, bool, error) {
	if !ValidID(id) {
		return client.ApprovalRecord{}, false, nil
	}
	b, err := os.ReadFile(RecordPath(stateDir, id))
	if err != nil {
		if os.IsNotExist(err) {
			return client.ApprovalRecord{}, false, nil
		}
		return client.ApprovalRecord{}, false, err
	}
	var rec client.ApprovalRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return client.ApprovalRecord{}, false, fmt.Errorf("decode approval %s: %w", id, err)
	}
	if rec.ID != id {
		return client.ApprovalRecord{}, false, &Refusal{
			Code:    "approval_evidence_unavailable",
			Message: fmt.Sprintf("approval record %s has mismatched id %q", id, rec.ID),
		}
	}
	if ref := ValidateRecord(rec); ref != nil {
		return client.ApprovalRecord{}, false, ref
	}
	NormalizeRecord(&rec)
	return rec, true, nil
}

// List returns all valid persisted approval records in the state directory.
// Missing approval state is an empty list; the first corrupt record fails the
// listing rather than being silently skipped. The caller owns locking.
func List(stateDir string) ([]client.ApprovalRecord, error) {
	entries, err := os.ReadDir(Dir(stateDir))
	if err != nil {
		if os.IsNotExist(err) {
			return []client.ApprovalRecord{}, nil
		}
		return nil, err
	}
	out := make([]client.ApprovalRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !ValidID(id) {
			continue
		}
		rec, ok, err := Load(stateDir, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}
