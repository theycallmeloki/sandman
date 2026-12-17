package client

import "net/url"

// Backfill execution wire contract (sandman-q9y.3.16). A backfill request is
// accepted by the control plane, persisted as a durable record, and executed
// as durable jobs pinned to the selected revisions. The record below is both
// the progress snapshot and the final summary document.
//
// Schema version 1 is additive over the dry-run plan schema: the selection
// and execution parameters are the same, plus failurePolicy and the durable
// execution items/progress.

// BackfillSchemaVersion is the schema version of the persistent backfill
// record returned by the execution endpoints.
const BackfillSchemaVersion = 1

// Backfill record (run) states.
const (
	BackfillStatePending    = "pending"
	BackfillStateRunning    = "running"
	BackfillStateCancelling = "cancelling"
	BackfillStateSucceeded  = "succeeded"
	BackfillStateFailed     = "failed"
	BackfillStateCancelled  = "cancelled"
)

// Backfill item (one planned pipeline+revision job) states.
const (
	BackfillItemPending     = "pending"
	BackfillItemDispatching = "dispatching"
	BackfillItemRunning     = "running"
	BackfillItemSuccess     = "success"
	BackfillItemFailure     = "failure"
	BackfillItemKilled      = "killed"
	BackfillItemSkipped     = "skipped"
)

// Backfill failure policies.
const (
	BackfillFailureContinue = "continue"
	BackfillFailureStop     = "stop"
)

// BackfillRequest is the request body accepted by POST /api/v1/backfills.
// It mirrors the dry-run planner selection and records the execution
// parameters the daemon must honor.
type BackfillRequest struct {
	Repo              string   `json:"repo"`
	Branches          []string `json:"branches,omitempty"`
	From              string   `json:"from,omitempty"`
	To                string   `json:"to,omitempty"`
	FailedOnly        bool     `json:"failedOnly,omitempty"`
	MaxConcurrency    int      `json:"maxConcurrency,omitempty"`
	DownstreamPolicy  string   `json:"downstreamPolicy,omitempty"`
	DestinationBranch string   `json:"destinationBranch,omitempty"`
	FailurePolicy     string   `json:"failurePolicy,omitempty"`
}

// BackfillItem is one durable planned job in a backfill request. Revision is
// the immutable input commit selected by the plan; JobID and OutputCommit
// are durable evidence once the item is dispatched/completed. Provenance is
// the recorded derivation evidence for the produced output revision (the
// selected input revision and, when available, the output commit's recorded
// provenance chain).
type BackfillItem struct {
	Pipeline          string   `json:"pipeline"`
	Revision          string   `json:"revision"`
	Branch            string   `json:"branch"`
	DestinationBranch string   `json:"destinationBranch"`
	State             string   `json:"state"`
	JobID             string   `json:"jobId,omitempty"`
	OutputCommit      string   `json:"outputCommit,omitempty"`
	Provenance        []string `json:"provenance"`
	Reason            string   `json:"reason,omitempty"`
	Started           string   `json:"started,omitempty"`
	Finished          string   `json:"finished,omitempty"`
}

// BackfillProgress is the deterministic progress projection of a backfill
// record. RunningJobs lists the durable job ids of currently in-flight
// items in item order, so a cancellation response makes the running work
// explicit while new dispatch has stopped.
type BackfillProgress struct {
	Total       int      `json:"total"`
	Pending     int      `json:"pending"`
	Running     int      `json:"running"`
	Success     int      `json:"success"`
	Failure     int      `json:"failure"`
	Killed      int      `json:"killed"`
	Skipped     int      `json:"skipped"`
	RunningJobs []string `json:"runningJobs"`
}

// BackfillRecord is the stable JSON progress/final summary of an accepted
// backfill request. Empty collections are always [], not null.
type BackfillRecord struct {
	SchemaVersion     int              `json:"schemaVersion"`
	ID                string           `json:"id"`
	State             string           `json:"state"`
	Repo              string           `json:"repo"`
	Branches          []string         `json:"branches"`
	From              string           `json:"from"`
	To                string           `json:"to"`
	FailedOnly        bool             `json:"failedOnly"`
	MaxConcurrency    int              `json:"maxConcurrency"`
	DownstreamPolicy  string           `json:"downstreamPolicy"`
	DestinationBranch string           `json:"destinationBranch"`
	FailurePolicy     string           `json:"failurePolicy"`
	CreatedAt         string           `json:"createdAt"`
	StartedAt         string           `json:"startedAt,omitempty"`
	FinishedAt        string           `json:"finishedAt,omitempty"`
	CancelRequested   bool             `json:"cancelRequested"`
	Items             []BackfillItem   `json:"items"`
	Progress          BackfillProgress `json:"progress"`
	Warnings          []string         `json:"warnings"`
	// SideEffects is the effective historical side-effect policy applied
	// to every job dispatched by this backfill record.
	SideEffects *SideEffectPolicy `json:"sideEffects,omitempty"`
}

// CreateBackfill accepts and starts a backfill request. The daemon plans
// against live state, persists the durable record, and begins bounded
// execution; the accepted record is returned immediately.
func (c *Client) CreateBackfill(req BackfillRequest) (BackfillRecord, error) {
	var out BackfillRecord
	err := c.do("POST", "/api/v1/backfills", req, &out)
	return out, err
}

// ListBackfills lists every durable backfill record.
func (c *Client) ListBackfills() ([]BackfillRecord, error) {
	var out []BackfillRecord
	err := c.do("GET", "/api/v1/backfills", nil, &out)
	if out == nil {
		out = []BackfillRecord{}
	}
	return out, err
}

// GetBackfill returns the current progress snapshot of one backfill.
func (c *Client) GetBackfill(id string) (BackfillRecord, error) {
	var out BackfillRecord
	err := c.do("GET", "/api/v1/backfills/"+url.PathEscape(id), nil, &out)
	return out, err
}

// CancelBackfill requests graceful cancellation: no new items dispatch,
// running jobs continue and are reported in progress.runningJobs.
func (c *Client) CancelBackfill(id string) (BackfillRecord, error) {
	var out BackfillRecord
	err := c.do("POST", "/api/v1/backfills/"+url.PathEscape(id)+"/cancel", nil, &out)
	return out, err
}
