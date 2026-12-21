package transactions

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// Deployment outcomes live as JSON files beside transaction directories
// under <state>/transactions/outcome-<id-hash>.json. They are files (never
// directories), so transaction listing, health, retention, recovery journal
// reconciliation, and backup restore snapshots that enumerate transaction
// directories do not mistake an outcome for an open transaction. The
// transactions root is already an authoritative backup root, so outcomes are
// captured by backups without a new top-level state directory.

// OutcomePath returns the durable outcome file path for transaction id.
func OutcomePath(stateDir, id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(stateDir, "transactions", "outcome-"+hex.EncodeToString(sum[:8])+".json")
}

// LoadOutcome reads the durable outcome for transaction id, returning nil
// when no outcome exists.
func (m *Manager) LoadOutcome(id string) (*Outcome, error) {
	b, err := os.ReadFile(OutcomePath(m.host.StateDir(), id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out Outcome
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("deployment outcome %q is corrupt: %w", id, err)
	}
	if out.ID == "" && out.TransactionID == "" {
		return nil, fmt.Errorf("deployment outcome %q is incomplete", id)
	}
	if out.ID == "" {
		out.ID = out.TransactionID
	}
	if out.TransactionID == "" {
		out.TransactionID = out.ID
	}
	return &out, nil
}

// SaveOutcome atomically persists rec. The error is authoritative and must
// be propagated by callers: a completed deployment whose outcome was not
// durable cannot be discovered after a lost response.
func (m *Manager) SaveOutcome(rec *Outcome) error {
	if rec == nil || rec.OpID() == "" {
		return fmt.Errorf("deployment outcome: missing transaction id")
	}
	if rec.ID == "" {
		rec.ID = rec.TransactionID
	}
	if rec.TransactionID == "" {
		rec.TransactionID = rec.ID
	}
	now := m.host.Now()
	if rec.CreatedAt == "" {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	// Idempotent is a response flag, never persisted state.
	rec.Idempotent = false
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := filepath.Join(m.host.StateDir(), "transactions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := OutcomePath(m.host.StateDir(), rec.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// outcomes returns every readable persisted outcome in deterministic id
// order. Corrupt or unreadable outcome files are logged and skipped: one
// damaged historical record must not wedge lookup of unrelated deployments.
func (m *Manager) outcomes() ([]*Outcome, error) {
	dir := filepath.Join(m.host.StateDir(), "transactions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Outcome
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "outcome-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			log.Printf("deployment outcome %s: read: %v", e.Name(), err)
			continue
		}
		var rec Outcome
		if err := json.Unmarshal(b, &rec); err != nil {
			log.Printf("deployment outcome %s: unreadable, ignoring: %v", e.Name(), err)
			continue
		}
		if rec.ID == "" {
			rec.ID = rec.TransactionID
		}
		if rec.ID == "" {
			continue
		}
		if rec.TransactionID == "" {
			rec.TransactionID = rec.ID
		}
		out = append(out, &rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// FindOutcomeByKey returns the outcome recorded for idempotency key, or nil
// when the key was never used.
func (m *Manager) FindOutcomeByKey(key string) (*Outcome, error) {
	if key == "" {
		return nil, nil
	}
	all, err := m.outcomes()
	if err != nil {
		return nil, err
	}
	for _, rec := range all {
		if rec.IdempotencyKey == key {
			return rec, nil
		}
	}
	return nil, nil
}

func validIdempotencyKey(key string) error {
	if key == "" {
		return nil
	}
	if len(key) > 256 {
		return fmt.Errorf("idempotency key exceeds 256 bytes")
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return fmt.Errorf("idempotency key contains a control character")
		}
	}
	if strings.TrimSpace(key) != key {
		return fmt.Errorf("idempotency key must not have leading or trailing whitespace")
	}
	return nil
}

func normalizeDeploymentRepos(repos []string) []string {
	if len(repos) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(repos))
	out := make([]string, 0, len(repos))
	for _, name := range repos {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]string(nil), a...)
	bb := append([]string(nil), b...)
	sort.Strings(aa)
	sort.Strings(bb)
	for i := range aa {
		if aa[i] != bb[i] {
			return false
		}
	}
	return true
}

func sameDeploymentRequest(a, b DeploymentRequest) bool {
	if a.Project != "" && b.Project != "" && a.Project != b.Project {
		return false
	}
	if a.RequestHash != "" && b.RequestHash != "" && a.RequestHash != b.RequestHash {
		return false
	}
	if a.Workspace != "" && b.Workspace != "" && a.Workspace != b.Workspace {
		return false
	}
	if a.Environment != "" && b.Environment != "" && a.Environment != b.Environment {
		return false
	}
	if len(a.Repos) > 0 || len(b.Repos) > 0 {
		if !sameStringSet(a.Repos, b.Repos) {
			return false
		}
	}
	return true
}

// StartWithRequest opens a transaction, optionally recording an idempotency
// key and the server-owned repository set for the deployment. A duplicate
// key returns the existing outcome with Idempotent=true rather than opening a
// second transaction; a key reused for a different request is refused.
func (m *Manager) StartWithRequest(req DeploymentRequest) (*Outcome, bool, error) {
	if err := validIdempotencyKey(req.IdempotencyKey); err != nil {
		return nil, false, err
	}
	req.Repos = normalizeDeploymentRepos(req.Repos)
	if req.IdempotencyKey != "" {
		locks := m.host.Locks()
		locks.LockFinish()
		defer locks.UnlockFinish()
		existing, err := m.FindOutcomeByKey(req.IdempotencyKey)
		if err != nil {
			return nil, false, err
		}
		if existing != nil {
			if !sameDeploymentRequest(DeploymentRequest{
				IdempotencyKey: existing.IdempotencyKey,
				RequestHash:    existing.RequestHash,
				Project:        existing.Project,
				Workspace:      existing.Workspace,
				Environment:    existing.Environment,
				Repos:          existing.Repos,
			}, req) {
				return nil, false, fmt.Errorf("idempotency key %q was already used for a different deployment request", req.IdempotencyKey)
			}
			if existing.Status == OutcomeStatusOpen && m.Exists(existing.ID) != nil {
				// The open transaction directory vanished without a terminal
				// outcome (external cleanup or a damaged state tree). Record
				// it as rejected rather than replaying an impossible open
				// deployment forever.
				existing.Status = OutcomeStatusRejected
				existing.Error = fmt.Sprintf("transaction %s no longer exists", existing.ID)
				if err := m.SaveOutcome(existing); err != nil {
					return nil, false, err
				}
			}
			existing.Idempotent = true
			return existing, false, nil
		}
	}

	id := m.host.NewID()
	if err := os.MkdirAll(Dir(m.host.StateDir(), id), 0o755); err != nil {
		return nil, false, err
	}
	out := &Outcome{
		ID:             id,
		TransactionID:  id,
		IdempotencyKey: req.IdempotencyKey,
		RequestHash:    req.RequestHash,
		Project:        req.Project,
		Workspace:      req.Workspace,
		Environment:    req.Environment,
		Status:         OutcomeStatusOpen,
		Repos:          append([]string(nil), req.Repos...),
	}
	if req.IdempotencyKey != "" {
		if err := m.SaveOutcome(out); err != nil {
			_ = os.RemoveAll(Dir(m.host.StateDir(), id))
			return nil, false, err
		}
	}
	return out, true, nil
}
