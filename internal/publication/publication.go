// Package publication is the pure delivery-record layer for durable commit
// publication.
//
// A commit's downstream delivery is journaled as one JSON record under the
// daemon's delivery directory, keyed by (repo, branch, commit id). The
// record moves pending → delivering → delivered; a suppressed record is a
// finished revision whose downstream wave is not automatic (manual/killed
// output, statistics written before the job's final state) and may later be
// promoted. This package owns that record's shape, file naming, disk
// representation, idempotent state transitions, and the in-memory claim set
// that keeps at most one goroutine consuming a delivery.
//
// The package deliberately holds no policy: deciding what to deliver, when
// to reconcile, how a delivery's jobs are spawned, and the crash-injection
// seams stay in the daemon. It imports only the standard library, so the
// record format has no dependency on daemon internals.
package publication

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Delivery lifecycle states. A record is created pending, moves to
// delivering once a consumer owns it, and ends delivered. The intermediate
// state is what makes a crash mid-consumption recognizable: the retry reads
// the jobs already created for the delivery instead of spawning them again.
const (
	StatePending    = "pending"
	StateDelivering = "delivering"
	StateDelivered  = "delivered"
	// StateSuppressed is a finished revision whose downstream wave is not
	// automatic (manual/killed output, statistics before the job's final
	// outcome). It is durable and reviewable, but reconciliation never
	// fires it; a later promotion makes the wave real.
	StateSuppressed = "suppressed"
)

// Per-subscriber outcome states inside a delivery record. A subscriber is
// pending until attempted, delivered once its downstream job is durable,
// failed when job persistence failed and the subscriber needs a retry, and
// skipped when this revision explicitly needs no job for that subscriber
// (stopped/service/transaction-owned pipeline, duplicate pairing, ...).
const (
	SubscriberStatePending   = "pending"
	SubscriberStateDelivered = "delivered"
	SubscriberStateFailed    = "failed"
	SubscriberStateSkipped   = "skipped"
)

// SubscriberOutcome is the durable delivery ledger entry for one consuming
// pipeline. Pipeline names are stable identities within a delivery; JobID
// records the durable job evidence when one was created.
type SubscriberOutcome struct {
	State         string `json:"state"`
	Attempts      int    `json:"attempts,omitempty"`
	JobID         string `json:"jobId,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	Reason        string `json:"reason,omitempty"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
	NextAttemptAt string `json:"nextAttemptAt,omitempty"`
}

// Record is the durable downstream event for one finished revision. Key is
// the delivery identity (repo+branch+commit); it is also recorded on every
// job the delivery creates, so recovery can tell which pipelines have
// already been notified. Subscribers is the per-pipeline delivery ledger;
// it is absent in records written before per-subscriber tracking existed
// and loads as an empty map.
type Record struct {
	Key         string                       `json:"key"`
	CommitID    string                       `json:"commitId"`
	Repo        string                       `json:"repo"`
	Branch      string                       `json:"branch"`
	Notify      bool                         `json:"notify"`
	State       string                       `json:"state"`
	CreatedAt   string                       `json:"createdAt,omitempty"`
	FinishedAt  string                       `json:"finishedAt,omitempty"`
	Subscribers map[string]SubscriberOutcome `json:"subscribers,omitempty"`
}

// Subscriber returns the durable outcome for one pipeline.
func (r Record) Subscriber(name string) (SubscriberOutcome, bool) {
	out, ok := r.Subscribers[name]
	return out, ok
}

// EnsureSubscriber registers a pipeline as pending when it has no ledger
// entry yet, reporting whether a new entry was added.
func (r *Record) EnsureSubscriber(name string) bool {
	if r.Subscribers == nil {
		r.Subscribers = map[string]SubscriberOutcome{}
	}
	if _, ok := r.Subscribers[name]; ok {
		return false
	}
	r.Subscribers[name] = SubscriberOutcome{State: SubscriberStatePending}
	return true
}

// SetSubscriber stores one pipeline's outcome.
func (r *Record) SetSubscriber(name string, out SubscriberOutcome) {
	if r.Subscribers == nil {
		r.Subscribers = map[string]SubscriberOutcome{}
	}
	r.Subscribers[name] = out
}

// MarkSubscriberDelivered records durable downstream job evidence for one
// pipeline. A repeated delivered mark preserves the original attempt count.
func (r *Record) MarkSubscriberDelivered(name, jobID, at string) {
	prev := r.Subscribers[name]
	attempts := prev.Attempts
	if prev.State != SubscriberStateDelivered {
		attempts++
	}
	r.SetSubscriber(name, SubscriberOutcome{
		State:     SubscriberStateDelivered,
		Attempts:  attempts,
		JobID:     jobID,
		UpdatedAt: at,
	})
}

// MarkSubscriberSkipped records an explicit terminal skip for one pipeline
// on this delivery.
func (r *Record) MarkSubscriberSkipped(name, reason, at string) {
	prev := r.Subscribers[name]
	r.SetSubscriber(name, SubscriberOutcome{
		State:     SubscriberStateSkipped,
		Attempts:  prev.Attempts,
		Reason:    reason,
		UpdatedAt: at,
	})
}

// MarkSubscriberFailed records a failed attempt and schedules the next
// retry. Every failure increments attempts and keeps the last error.
func (r *Record) MarkSubscriberFailed(name, errMsg, at, nextAt string) {
	prev := r.Subscribers[name]
	r.SetSubscriber(name, SubscriberOutcome{
		State:         SubscriberStateFailed,
		Attempts:      prev.Attempts + 1,
		JobID:         prev.JobID,
		LastError:     errMsg,
		UpdatedAt:     at,
		NextAttemptAt: nextAt,
	})
}

// SubscriberResolved reports whether one pipeline's ledger entry is
// terminal (delivered or skipped).
func (r Record) SubscriberResolved(name string) bool {
	out, ok := r.Subscribers[name]
	if !ok {
		return false
	}
	return out.State == SubscriberStateDelivered || out.State == SubscriberStateSkipped
}

// SubscribersResolved reports whether every recorded subscriber is
// terminal. An empty ledger is resolved: a delivery with no subscribers
// has no downstream job to wait for.
func (r Record) SubscribersResolved() bool {
	for _, out := range r.Subscribers {
		if out.State != SubscriberStateDelivered && out.State != SubscriberStateSkipped {
			return false
		}
	}
	return true
}

// Key is the delivery identity. Branch is part of it: retargeting an
// existing commit to another branch is itself a trigger, and must be able
// to deliver the same revision once per watched branch.
func Key(repo, branch, commitID string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + branch + "\x00" + commitID))
	return hex.EncodeToString(sum[:])
}

// Active reports whether the record's delivery is owned by a consumer or
// already finished: such a record must never be downgraded to pending or
// suppressed.
func (r Record) Active() bool {
	return r.State == StateDelivering || r.State == StateDelivered
}

// Transition advances the record to state, reporting whether anything
// changed. It is idempotent: a delivered record is terminal, a delivering
// record cannot be downgraded to pending or suppressed, and a transition to
// the current state is a no-op. Delivered and suppressed transitions stamp
// FinishedAt with at.
func (r Record) Transition(state, at string) (Record, bool) {
	if r.State == StateDelivered || r.State == state {
		return r, false
	}
	if state == StatePending && r.State == StateDelivering {
		return r, false
	}
	if state == StateSuppressed && r.State == StateDelivering {
		return r, false
	}
	r.State = state
	if state == StateDelivered || state == StateSuppressed {
		r.FinishedAt = at
	}
	return r, true
}

// Promoted makes the record's downstream wave explicit: Notify is set and a
// never-started or suppressed record returns to pending, while a record
// already being consumed keeps its delivering state. A delivered record is
// returned unchanged.
func (r Record) Promoted() Record {
	if r.State == StateDelivered {
		return r
	}
	if r.State == "" || r.State == StateSuppressed {
		r.State = StatePending
	}
	r.Notify = true
	return r
}

// Begin marks the record as being consumed: delivering, notify-worthy, and
// created now when it never carried a creation timestamp. A delivered
// record is returned unchanged.
func (r Record) Begin(at string) Record {
	if r.State == StateDelivered {
		return r
	}
	r.State = StateDelivering
	r.Notify = true
	if r.CreatedAt == "" {
		r.CreatedAt = at
	}
	return r
}

// Complete marks the record's delivery finished, stamping the finish time.
func (r Record) Complete(at string) Record {
	r.State = StateDelivered
	r.FinishedAt = at
	return r
}

// Store is the on-disk delivery journal rooted at Dir. It is stateless apart
// from its root; every write replaces one record atomically (tmp+rename) and
// the file name is the record key.
type Store struct {
	Dir string
}

// NewStore returns a store rooted at dir.
func NewStore(dir string) *Store {
	return &Store{Dir: dir}
}

// Path returns the record file path for key: <dir>/<key>.json.
func (s *Store) Path(key string) string {
	return filepath.Join(s.Dir, key+".json")
}

// Save writes rec atomically: a crash leaves either the previous record or
// the new one, never a partial file.
func (s *Store) Save(rec Record) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	path := s.Path(rec.Key)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads the record for key, reporting false when it is absent or
// unreadable/incomplete (the record carries no key).
func (s *Store) Load(key string) (Record, bool) {
	b, err := os.ReadFile(s.Path(key))
	if err != nil {
		return Record{}, false
	}
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil || rec.Key == "" {
		return Record{}, false
	}
	return rec, true
}

// Remove deletes the record for key; a missing record is not an error.
func (s *Store) Remove(key string) error {
	err := os.Remove(s.Path(key))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// All lists every record in the store, for startup reconciliation. Records
// are kept after delivery so a repeated trigger for the same revision (a
// branch retarget replay, a retried call) is recognized as already
// delivered.
func (s *Store) All() []Record {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil
	}
	out := make([]Record, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		rec, ok := s.Load(e.Name()[:len(e.Name())-len(".json")])
		if ok {
			out = append(out, rec)
		}
	}
	return out
}

// ClaimSet keeps at most one goroutine owning a named delivery claim. The
// zero value is ready to use: the id set is created on first claim.
type ClaimSet struct {
	mu  sync.Mutex
	ids map[string]bool
}

// Claim records the caller as the owner, reporting false when another
// goroutine already holds the claim.
func (c *ClaimSet) Claim(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ids == nil {
		c.ids = map[string]bool{}
	}
	if c.ids[id] {
		return false
	}
	c.ids[id] = true
	return true
}

// Release drops the caller's claim.
func (c *ClaimSet) Release(id string) {
	c.mu.Lock()
	delete(c.ids, id)
	c.mu.Unlock()
}

// Active reports whether any claim is currently held.
func (c *ClaimSet) Active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.ids) > 0
}
