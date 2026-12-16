package recovery

// Multi-step operation journal (sandman-wcb.8.1, sandman-wcb.8.2).
//
// Publication, branch retarget, and transaction finishing are multi-step
// operations: an intent, one or more durable side effects, then a terminal
// step (delivery, branch head move, or the transaction's head-job
// coordinator). Each operation writes a small JSON record under
// <state>/journal/ before its first durable side effect and removes it only
// after the terminal state is verified.
//
// The record is a resume hint and an inspection aid, never a second source of
// truth. Recovery always decides from the durable state itself — commit
// records, branch refs, delivery records, and pipeline records — so a stale
// record cannot invent work and a rebuilt record cannot lose it.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"

	"sandman/client"
	"sandman/internal/store"
)

// Operation kinds.
const (
	KindPublication    = "publication"
	KindTransaction    = "transaction"
	KindBranchRetarget = "branch-retarget"
)

// Operation lifecycle states.
const (
	StateOpen    = "open"
	StateApplied = "applied"
)

// Operation progress steps (inspection only, never decisions).
const (
	StepOpened      = "opened"
	StepPublished   = "published"
	StepRetargeted  = "retargeted"
	StepApplied     = "applied"
	StepCoordinated = "coordinated"
)

// OperationRecord is one multi-step operation's durable intent. The payload
// fields are keyed by kind; State/Steps are progress observations used for
// inspection, not decisions.
type OperationRecord struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Steps     []string `json:"steps,omitempty"`
	CreatedAt string   `json:"createdAt,omitempty"`
	UpdatedAt string   `json:"updatedAt,omitempty"`

	// Publication payload.
	CommitID string `json:"commitId,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Notify   bool   `json:"notify,omitempty"`

	// Branch retarget payload. CommitID is the target commit; Repo/Branch
	// identify the retargeted branch and PrevHead is the branch's head when
	// the intent was journaled.
	PrevHead string `json:"prevHead,omitempty"`

	// Transaction payload.
	Pipelines []string            `json:"pipelines,omitempty"`
	Deps      map[string][]string `json:"deps,omitempty"`
	Order     []string            `json:"order,omitempty"`
}

// JournalDir is the operation-journal directory under the state dir.
func JournalDir(stateDir string) string {
	return filepath.Join(stateDir, "journal")
}

// JournalPath is the durable path for one operation record.
func JournalPath(stateDir, kind, id string) string {
	return filepath.Join(JournalDir(stateDir), kind+"-"+id+".json")
}

// Journal is a state-dir rooted operation journal. It holds no mutable state;
// callers may construct one per call.
type Journal struct {
	Dir string
}

// NewJournal returns a journal rooted at <stateDir>/journal.
func NewJournal(stateDir string) *Journal {
	return &Journal{Dir: JournalDir(stateDir)}
}

// Path returns the file path for kind/id.
func (j *Journal) Path(kind, id string) string {
	return filepath.Join(j.Dir, kind+"-"+id+".json")
}

// AddStep appends step once for inspection.
func AddStep(rec *OperationRecord, step string) {
	if step == "" {
		return
	}
	for _, have := range rec.Steps {
		if have == step {
			return
		}
	}
	rec.Steps = append(rec.Steps, step)
}

// Save atomically writes rec. The error is authoritative and must be
// propagated (or explicitly logged) by the caller.
func (j *Journal) Save(rec *OperationRecord) error {
	if rec == nil || rec.ID == "" || rec.Kind == "" {
		return fmt.Errorf("operation journal: missing id or kind")
	}
	ts := store.Now()
	if rec.CreatedAt == "" {
		rec.CreatedAt = ts
	}
	rec.UpdatedAt = ts
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return err
	}
	path := j.Path(rec.Kind, rec.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads one record. A missing record returns (nil, nil).
func (j *Journal) Load(kind, id string) (*OperationRecord, error) {
	b, err := os.ReadFile(j.Path(kind, id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec OperationRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, fmt.Errorf("operation journal %s/%s is corrupt: %w", kind, id, err)
	}
	if rec.ID == "" || rec.Kind == "" {
		return nil, fmt.Errorf("operation journal %s/%s is incomplete", kind, id)
	}
	return &rec, nil
}

// Remove deletes one record; a missing record is a no-op.
func (j *Journal) Remove(kind, id string) {
	if err := os.Remove(j.Path(kind, id)); err != nil && !os.IsNotExist(err) {
		log.Printf("operation journal %s/%s: remove: %v", kind, id, err)
	}
}

// All lists readable records. A corrupt record is logged and skipped:
// recovery must not refuse to start because one hint file is unreadable, and
// the durable state remains authoritative.
func (j *Journal) All() []OperationRecord {
	entries, err := os.ReadDir(j.Dir)
	if err != nil {
		return nil
	}
	out := make([]OperationRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(j.Dir, e.Name()))
		if err != nil {
			continue
		}
		var rec OperationRecord
		if json.Unmarshal(b, &rec) != nil || rec.ID == "" || rec.Kind == "" {
			log.Printf("operation journal %s: unreadable, ignoring", e.Name())
			continue
		}
		out = append(out, rec)
	}
	return out
}

// MarkStep records progress for inspection. A failed write is logged, never
// propagated: progress is not authoritative.
func (j *Journal) MarkStep(kind, id, step string) {
	rec, err := j.Load(kind, id)
	if err != nil || rec == nil {
		if err != nil {
			log.Printf("operation journal %s/%s: %v", kind, id, err)
		}
		return
	}
	AddStep(rec, step)
	if err := j.Save(rec); err != nil {
		log.Printf("operation journal %s/%s: mark %s: %v", kind, id, step, err)
	}
}

// Snapshot final names helper for transaction records.
func sortedPipelineNames(final map[string]client.Pipeline) []string {
	names := make([]string, 0, len(final))
	for name := range final {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
