package transactions

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/recovery"
)

// ---- storage layout ----

// Dir returns the transaction directory for id under stateDir.
func Dir(stateDir, id string) string {
	return filepath.Join(stateDir, "transactions", id)
}

// JournalPath returns the finish journal path for transaction id.
func JournalPath(stateDir, id string) string {
	return filepath.Join(Dir(stateDir, id), JournalName)
}

// OpNumber reports whether a transaction-directory entry is a staged
// operation file and its numeric position.
func OpNumber(name string) (int, bool) {
	if !strings.HasSuffix(name, ".json") || name == JournalName {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(name, ".json"))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// Exists reports whether transaction id has a staged directory, returning a
// not-found error otherwise.
func (m *Manager) Exists(id string) error {
	if st, err := os.Stat(Dir(m.host.StateDir(), id)); err != nil || !st.IsDir() {
		return m.host.NotFound("transaction %q not found", id)
	}
	return nil
}

// LoadOps reads the staged operations of id in sequence order.
func (m *Manager) LoadOps(id string) ([]Op, error) {
	dir := Dir(m.host.StateDir(), id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, m.host.NotFound("transaction %q not found", id)
	}
	type numbered struct {
		n  int
		op Op
	}
	var staged []numbered
	for _, e := range entries {
		n, ok := OpNumber(e.Name())
		if !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var op Op
		if json.Unmarshal(b, &op) != nil {
			return nil, fmt.Errorf("transaction %q has a corrupted operation record", id)
		}
		staged = append(staged, numbered{n: n, op: op})
	}
	sort.Slice(staged, func(i, j int) bool { return staged[i].n < staged[j].n })
	ops := make([]Op, len(staged))
	for i := range staged {
		ops[i] = staged[i].op
	}
	return ops, nil
}

// ---- finish journal ----

// LoadJournal reads the finish journal of id, returning nil when absent.
func (m *Manager) LoadJournal(id string) (*Journal, error) {
	b, err := os.ReadFile(JournalPath(m.host.StateDir(), id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("transaction %q has a corrupted journal", id)
	}
	return &j, nil
}

// WriteJournal atomically replaces transaction id's finish journal.
func (m *Manager) WriteJournal(id string, j *Journal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	p := JournalPath(m.host.StateDir(), id)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// RemoveJournal removes transaction id's finish journal if present.
func (m *Manager) RemoveJournal(id string) error {
	if err := os.Remove(JournalPath(m.host.StateDir(), id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ---- operation journal (transaction kind) ----

// OperationJournalPath returns the transaction operation record path for id.
func (m *Manager) OperationJournalPath(id string) string {
	return recovery.JournalPath(m.host.StateDir(), operationKindTransaction, id)
}

func (m *Manager) operationJournal() *recovery.Journal {
	return recovery.NewJournal(m.host.StateDir())
}

// LoadOperation reads the transaction operation record for id, returning nil
// when absent.
func (m *Manager) LoadOperation(id string) (*OperationRecord, error) {
	return m.operationJournal().Load(operationKindTransaction, id)
}

// CompleteOperation removes the transaction operation journal record for id
// through the shared journal; removal failures are logged as the record is
// a hint.
func (m *Manager) CompleteOperation(id string) {
	m.operationJournal().Remove(operationKindTransaction, id)
}

// BeginOperation writes the durable open intent for staging id, including
// the applied shape and scheduling graph.
func (m *Manager) BeginOperation(id string, final map[string]client.Pipeline, deps map[string][]string, order []string) error {
	names := make([]string, 0, len(final))
	for name := range final {
		names = append(names, name)
	}
	sort.Strings(names)
	return m.operationJournal().Save(&OperationRecord{
		ID:        id,
		Kind:      operationKindTransaction,
		State:     operationStateOpen,
		Steps:     []string{operationStepOpened},
		CreatedAt: m.host.Now(),
		Pipelines: names,
		Deps:      deps,
		Order:     order,
	})
}

// MarkOperationApplied moves the transaction operation record to applied —
// the durable hand-off between the apply loop and the coordinator.
func (m *Manager) MarkOperationApplied(id string) error {
	rec, err := m.LoadOperation(id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("transaction %q recovery record disappeared during apply", id)
	}
	rec.State = operationStateApplied
	recovery.AddStep(rec, operationStepApplied)
	return m.operationJournal().Save(rec)
}

// MarkOperationCoordinated records that the head-job coordinator finished.
// A failed write is logged, never propagated: progress is not authoritative.
func (m *Manager) MarkOperationCoordinated(id string) {
	rec, err := m.LoadOperation(id)
	if err != nil || rec == nil {
		return
	}
	recovery.AddStep(rec, operationStepCoordinated)
	if err := m.operationJournal().Save(rec); err != nil {
		log.Printf("transaction %s: mark coordinated: %v", id, err)
	}
}

// ---- staging ----

// KnownNames is the set of pipeline names the staged operations will produce
// or update. Their output repos resolve inside the transaction even before
// apply creates them.
func KnownNames(ops []Op) map[string]client.Pipeline {
	final := map[string]client.Pipeline{}
	for _, op := range ops {
		if op.Spec.Name != "" {
			final[op.Spec.Name] = op.Spec
		}
	}
	return final
}

// PortTaken reports an external-port conflict with another staged pipeline's
// final service declaration, or with a live pipeline the transaction does
// not touch. The transaction's own transient mid-apply store is not
// consulted: a service swapping ports with another service in the same
// transaction must not be rejected because its target port is still held by
// that other pipeline until its own operation applies.
func (m *Manager) PortTaken(final map[string]client.Pipeline) func(port int, except string) bool {
	return func(port int, except string) bool {
		for name, spec := range final {
			if name != except && spec.Service != nil && spec.Service.ExternalPort == port {
				return true
			}
		}
		pipes, err := m.host.ListPipelines()
		if err != nil {
			return false
		}
		for _, p := range pipes {
			if p.Name == except {
				continue
			}
			if _, inTx := final[p.Name]; inTx {
				continue
			}
			if p.Service != nil && p.Service.ExternalPort == port {
				return true
			}
		}
		return false
	}
}

// StageScope validates a staged operation against the live store and the
// operations already staged. Repository existence is deferred to finish: a
// pipeline staged later may create the repo.
func (m *Manager) StageScope(ops []Op) Scope {
	return Scope{PortTaken: m.PortTaken(KnownNames(ops))}
}

// ApplyScope validates against the transaction's final shape: every staged
// output repository resolves, and ports are checked against the final
// service declarations rather than the transient mid-apply store.
func (m *Manager) ApplyScope(final map[string]client.Pipeline, hook func(string) error) Scope {
	return m.ApplyScopeWithRepos(final, nil, hook)
}

// ApplyScopeWithRepos is ApplyScope plus the declared repositories the
// transaction itself creates: a staged pipeline may consume one of those
// input repositories before the create has physically landed.
func (m *Manager) ApplyScopeWithRepos(final map[string]client.Pipeline, repos []string, hook func(string) error) Scope {
	owned := make(map[string]bool, len(repos))
	for _, repo := range repos {
		owned[repo] = true
	}
	return Scope{
		RepoExists: func(repo string) bool {
			if _, ok := final[repo]; ok {
				return true
			}
			if owned[repo] {
				return true
			}
			return m.host.RepoExists(repo)
		},
		PortTaken:         m.PortTaken(final),
		SpecCommitStarted: hook,
	}
}

// Stage records a create or update into an open transaction. It runs the
// same validation and planning as direct creation, so a definition a
// transaction accepts is one direct creation accepts (and vice versa); the
// only deferred check is input repository existence, because a pipeline
// staged later in the transaction may create that repository — finish
// resolves it against the transaction's final shape. The transaction lock
// serializes operation reads, validation, sequence allocation, and the
// durable atomic write.
func (m *Manager) Stage(id string, p client.Pipeline) error {
	locks := m.host.Locks()
	locks.LockTx(id)
	defer locks.UnlockTx(id)

	if err := m.Exists(id); err != nil {
		return err
	}
	ops, err := m.LoadOps(id)
	if err != nil {
		return err
	}
	planned, err := m.host.ValidateAndPlan(p, m.StageScope(ops))
	if err != nil {
		return err
	}
	p = planned
	op := Op{Spec: p}
	if p.Update {
		op.Kind = KindUpdate
		if state, err := m.host.LoadPipeline(p.Name); err == nil {
			op.Baseline = state.Version
		}
	} else {
		op.Kind = KindCreate
	}
	next := 0
	entries, err := os.ReadDir(Dir(m.host.StateDir(), id))
	if err != nil {
		return m.host.NotFound("transaction %q not found", id)
	}
	for _, e := range entries {
		if n, ok := OpNumber(e.Name()); ok && n >= next {
			next = n + 1
		}
	}
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	return m.WriteOpAtomic(id, next, b)
}

// WriteOpAtomic writes one staged operation as a temp file in the
// transaction directory and renames it into place, so a reader (or a crash)
// never observes a partially written operation record. The caller holds the
// transaction's lifecycle lock, which also owns sequence allocation.
func (m *Manager) WriteOpAtomic(id string, seq int, b []byte) error {
	dir := Dir(m.host.StateDir(), id)
	f, err := os.CreateTemp(dir, ".op-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, fmt.Sprintf("%06d.json", seq))); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Start creates a new empty transaction directory and returns its id.
func (m *Manager) Start() (string, error) {
	out, _, err := m.StartWithRequest(DeploymentRequest{})
	if err != nil {
		return "", err
	}
	return out.ID, nil
}
