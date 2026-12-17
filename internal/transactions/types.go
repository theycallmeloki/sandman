// Package transactions owns the transaction control plane: staged pipeline
// operation records, the per-transaction serialization and atomic sequence
// allocation used by staging, finish/abort lifecycle transitions, finish
// validation and conflict detection, the durable finish journal (its
// write-ahead records and rollback), and the transaction operation journal.
//
// The package holds no package-level mutable state. Every lock, hold map,
// fault seam, pipeline store, and coordinator belongs to the caller's
// daemon; the package drives those daemon-owned facilities through Host
// callbacks and pure instance methods. Two daemons can therefore drive
// independent transaction managers in one process with no shared state.
//
// Transaction operations are plain JSON files under
// <state>/transactions/<id>/; the finish journal lives beside them as
// journal.json, and transaction operation records live under
// <state>/journal/transaction-<id>.json. All on-disk formats are compatible
// with the daemon's recovery code: recovery remains the owner of deciding
// what durable state exists, while the records here are hints and rollback
// backups.
package transactions

import (
	"sandman/client"
	"sandman/internal/recovery"
)

// JournalName is the finish attempt's durable journal inside a transaction
// directory. It lives beside the staged operations and never decodes as an
// operation.
const JournalName = "journal.json"

// Fault steps inject an abrupt process stop at each finish boundary.
const (
	FaultAfterJournal    = "after-journal"
	FaultAfterApply      = "after-apply"
	FaultAfterMark       = "after-journal-mark"
	FaultAfterArtifacts  = "after-artifacts"
	FaultAfterCoordinate = "after-coordinate"
)

// Op kinds.
const (
	KindCreate = "create"
	KindUpdate = "update"
)

// Operation journal vocabulary for transaction records. The record shape and
// <state>/journal storage are shared with internal/recovery; the transaction
// manager owns the transaction-kind state transitions over that journal.
const (
	operationKindTransaction = recovery.KindTransaction
	operationStateOpen       = recovery.StateOpen
	operationStateApplied    = recovery.StateApplied
	operationStepOpened      = recovery.StepOpened
	operationStepApplied     = recovery.StepApplied
	operationStepCoordinated = recovery.StepCoordinated
)

// Op is one staged operation. Baseline is the pipeline's version when the op
// was staged: finish refuses if the live pipeline has since been modified
// outside the transaction.
type Op struct {
	Kind     string          `json:"kind"` // create | update
	Spec     client.Pipeline `json:"spec"`
	Baseline int             `json:"baseline,omitempty"`
	// SpecCommit is the spec-repository commit the op wrote when it
	// applied; the rollback deletes it so an aborted transaction leaves
	// no orphaned spec commits.
	SpecCommit string `json:"specCommit,omitempty"`
}

// Journal is the durable record of a finish attempt. An entry is written
// before its operation's side effects and updated as they land, so a failed
// or crashed apply can be rolled back exactly once and a retried finish
// starts from the transaction's pre-apply state rather than a partially
// applied one. The journal holds no secret material.
type Journal struct {
	Started string         `json:"started"`
	Repos   []*JournalRepo `json:"repos,omitempty"`
	Ops     []*JournalOp   `json:"ops,omitempty"`
}

// JournalRepo is one repository a deployment transaction is authorized to
// create. Existed is captured before creation; rollback removes exactly the
// repositories that did not exist before the attempt.
type JournalRepo struct {
	Name    string `json:"name"`
	Existed bool   `json:"existed,omitempty"`
	Created bool   `json:"created,omitempty"`
}

// JournalOp is one operation's reversible pre-state and apply progress.
type JournalOp struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	Baseline    int      `json:"baseline,omitempty"`
	Version     int      `json:"version,omitempty"`
	RepoExisted bool     `json:"repoExisted,omitempty"`
	SideRepos   []string `json:"sideRepos,omitempty"`
	CronStarted []string `json:"cronStarted,omitempty"`
	DedupBackup string   `json:"dedupBackup,omitempty"`
	DedupAbsent bool     `json:"dedupAbsent,omitempty"`
	PrevRecord  string   `json:"prevRecord,omitempty"`
	SpecCommit  string   `json:"specCommit,omitempty"`
	Applied     bool     `json:"applied,omitempty"`
}

// OperationRecord is one multi-step operation's durable intent, in the
// daemon's operation journal directory. For transaction records it captures
// the applied shape and scheduling graph after the transaction directory is
// removed.
type OperationRecord = recovery.OperationRecord

// PipelineState is the daemon's view of a live pipeline record.
type PipelineState struct {
	Spec     client.Pipeline
	Version  int
	Existing any // opaque handle passed back to ApplyUpdate
}

// ApplyResult is the durable result of applying one staged operation.
type ApplyResult struct {
	Version int
}

// Outcome and request spellings for deployment persistence. The on-disk
// outcome is a client.DeploymentOutcome so the API, CLI, and daemon share one
// stable JSON shape. Statuses are persisted independently of the open
// transaction directory.
const (
	OutcomeStatusOpen     = client.DeploymentStatusOpen
	OutcomeStatusFinished = client.DeploymentStatusFinished
	OutcomeStatusRejected = client.DeploymentStatusRejected
	OutcomeStatusAborted  = client.DeploymentStatusAborted
)

// Outcome is a durable deployment/transaction outcome keyed by transaction
// id and (when supplied) idempotency key.
type Outcome = client.DeploymentOutcome

// OutcomeOp is one applied pipeline operation recorded in an outcome.
type OutcomeOp = client.DeploymentOp

// DeploymentRequest is the idempotency-keyed request identity recorded when a
// deployment transaction is opened.
type DeploymentRequest = client.DeploymentRequest

// Scope is the surrounding control-plane state a pipeline definition is
// validated and planned against. See the daemon's pipelineScope for the
// documented direct-versus-transaction semantics.
type Scope struct {
	RepoExists        func(repo string) bool
	PortTaken         func(port int, except string) bool
	SpecCommitStarted func(commitID string) error
}

// Locks is the daemon-owned lock pair serializing transaction lifecycle
// transitions. LockFinish serializes finish and abort for the control plane;
// LockTx serializes staging and lifecycle work for one transaction id.
// Callers always acquire LockFinish before LockTx.
type Locks interface {
	LockFinish()
	UnlockFinish()
	LockTx(id string)
	UnlockTx(id string)
}

// Host supplies the daemon-owned state and side-effect hooks the transaction
// manager operates on. Implementations must be safe for concurrent use, and
// the manager never caches daemon mutable state beyond a call.
type Host interface {
	StateDir() string
	Now() string
	NewID() string
	NotFound(format string, args ...any) error
	Locks() Locks

	// Pipeline validation and records.
	ValidateAndPlan(spec client.Pipeline, scope Scope) (client.Pipeline, error)
	LoadPipeline(name string) (PipelineState, error)
	ListPipelines() ([]client.PipelineInfo, error)
	PipelinePath(name string) string
	VersionPath(name string, version int) string
	VersionArchiveDir(name string) string
	DedupPath(name string) string
	RepoExists(name string) bool
	DeleteRepoIfEmpty(name string) error
	DeleteCommit(ref string) error
	IsNotFoundError(err error) bool

	// Apply operations.
	ApplyCreate(spec client.Pipeline, scope Scope) (ApplyResult, error)
	ApplyUpdate(existing any, spec client.Pipeline, scope Scope) (ApplyResult, error)
	CancelPipelineJobs(name string)
	CreateRepo(name string) error

	// Cron ticker state.
	CronTickerRunning(repo string) bool
	StopCronTicker(repo string)

	// Fault returns the configured crash-injection error for step, or nil.
	// Implementations should capture the seam when the Host is constructed
	// so a test clearing it after finish returns cannot race the coordinator.
	Fault(step string) error

	// Daemon runtime controls.
	Hold(names []string)
	ReleaseHolds(names []string)
	RunAsync(fn func())
	CoordinatePipelines(final map[string]client.Pipeline, deps map[string][]string, order []string)
	ResumeTransactionOperation(id string) bool
}

// Manager drives transaction operations for one Host. It holds no mutable
// state of its own; daemon runtime state stays in the Host.
type Manager struct {
	host Host
}

// New returns a transaction manager bound to host.
func New(host Host) *Manager {
	return &Manager{host: host}
}
