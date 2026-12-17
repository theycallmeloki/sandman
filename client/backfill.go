package client

import "net/url"

// Backfill execution wire contract (sandman-q9y.3.16). A backfill request is
// accepted by the control plane, persisted as a durable record, and executed
// as durable jobs pinned to the selected revisions. The record below is both
// the progress snapshot and the final summary document.
//
// Schema version 2 adds frozen execution plans (pipeline version, spec
// commit, image digest, complete input bindings/policy, output branch,
// resources, and side-effect policy) to every accepted item. Schema version 1
// records remain readable and are migrated on load/dispatch; items whose
// complete input pairing cannot be reconstructed fail explicitly instead of
// silently processing empty input sides.

// BackfillSchemaVersion is the schema version of the persistent backfill
// record returned by the execution endpoints.
const BackfillSchemaVersion = 2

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

// Historical input-resolution policies. original reconstructs every input
// leaf from the selected revision plus the original historical job's
// complete immutable bindings; explicit requires the caller to supply every
// non-selected leaf revision. current and as-of are reserved enum values and
// are rejected with an explicit unsupported-policy error until implemented.
const (
	BackfillInputPolicyOriginal = "original"
	BackfillInputPolicyExplicit = "explicit"
	BackfillInputPolicyCurrent  = "current"
	BackfillInputPolicyAsOf     = "as-of"
)

// BackfillInputBinding freezes one input leaf's immutable revision for a
// backfill item. Path mirrors the nested cross/join/group/union index path
// used by the execution request; Key is the leaf's view key; Repo/Branch are
// the watched input identity; Commit is the immutable revision (never empty
// in an accepted plan); Source records how it was resolved (selected,
// historical, or explicit).
type BackfillInputBinding struct {
	Path   []int  `json:"path,omitempty"`
	Key    string `json:"key,omitempty"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Commit string `json:"commit"`
	Source string `json:"source,omitempty"`
}

// BackfillPipelineSnapshot is the immutable pipeline execution plan frozen at
// backfill acceptance: the pipeline version and specification commit, the
// image reference and resolved digest (nil means explicitly unknown), the
// complete pipeline specification (transform, inputs, parallelism, placement,
// resources, output branch), and the effective historical side-effect policy.
type BackfillPipelineSnapshot struct {
	Name             string            `json:"name"`
	Version          int               `json:"version"`
	SpecCommit       string            `json:"specCommit"`
	ImageDigest      *string           `json:"imageDigest"`
	Pipeline         Pipeline          `json:"pipeline"`
	OutputBranch     string            `json:"outputBranch"`
	ResourceRequests *ResourceRequests `json:"resourceRequests,omitempty"`
	ResourceLimits   *ResourceLimits   `json:"resourceLimits,omitempty"`
	SideEffects      SideEffectPolicy  `json:"sideEffects"`
}

// BackfillHistoricalJob is the durable binding evidence of a historical job
// used by the original input-resolution policy. It is exposed by the
// backfill planning endpoint, never inferred from current branch heads.
type BackfillHistoricalJob struct {
	ID            string                 `json:"id"`
	Pipeline      string                 `json:"pipeline"`
	State         string                 `json:"state,omitempty"`
	Started       string                 `json:"started,omitempty"`
	Finished      string                 `json:"finished,omitempty"`
	BackfillID    string                 `json:"backfillId,omitempty"`
	ReplayOf      string                 `json:"replayOf,omitempty"`
	InputCommits  []string               `json:"inputCommits,omitempty"`
	InputBindings []BackfillInputBinding `json:"inputBindings,omitempty"`
}

// BackfillRequest is the request body accepted by POST /api/v1/backfills.
// It mirrors the dry-run planner selection and records the execution
// parameters the daemon must honor.
type BackfillRequest struct {
	Repo              string                 `json:"repo"`
	Branches          []string               `json:"branches,omitempty"`
	From              string                 `json:"from,omitempty"`
	To                string                 `json:"to,omitempty"`
	FailedOnly        bool                   `json:"failedOnly,omitempty"`
	MaxConcurrency    int                    `json:"maxConcurrency,omitempty"`
	DownstreamPolicy  string                 `json:"downstreamPolicy,omitempty"`
	DestinationBranch string                 `json:"destinationBranch,omitempty"`
	FailurePolicy     string                 `json:"failurePolicy,omitempty"`
	InputPolicy       string                 `json:"inputPolicy,omitempty"`
	InputBindings     []BackfillInputBinding `json:"inputBindings,omitempty"`
}

// BackfillItem is one durable planned job in a backfill request. Revision is
// the immutable input commit selected by the plan; JobID and OutputCommit
// are durable evidence once the item is dispatched/completed. Provenance is
// the recorded derivation evidence for the produced output revision (the
// selected input revision and, when available, the output commit's recorded
// provenance chain).
//
// A schema-version-2 item freezes its complete execution plan: InputPolicy,
// InputBindings (one per recursive input leaf), PipelineVersion, SpecCommit,
// ImageDigest, and FrozenPipeline (full pipeline specification including
// transform/resources/output/side-effect policy). Dispatch uses these frozen
// fields and never reloads the mutable current pipeline definition.
type BackfillItem struct {
	Pipeline          string                    `json:"pipeline"`
	Revision          string                    `json:"revision"`
	Branch            string                    `json:"branch"`
	DestinationBranch string                    `json:"destinationBranch"`
	State             string                    `json:"state"`
	JobID             string                    `json:"jobId,omitempty"`
	OutputCommit      string                    `json:"outputCommit,omitempty"`
	Provenance        []string                  `json:"provenance"`
	Reason            string                    `json:"reason,omitempty"`
	Started           string                    `json:"started,omitempty"`
	Finished          string                    `json:"finished,omitempty"`
	InputPolicy       string                    `json:"inputPolicy,omitempty"`
	InputBindings     []BackfillInputBinding    `json:"inputBindings,omitempty"`
	PipelineVersion   int                       `json:"pipelineVersion,omitempty"`
	SpecCommit        string                    `json:"specCommit,omitempty"`
	ImageDigest       *string                   `json:"imageDigest,omitempty"`
	FrozenPipeline    *BackfillPipelineSnapshot `json:"frozenPipeline,omitempty"`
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
	InputPolicy       string           `json:"inputPolicy,omitempty"`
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
	// FrozenPipelines are the immutable per-pipeline execution snapshots
	// captured at acceptance (one per affected direct pipeline). Items also
	// carry their own copy so an item remains self-contained.
	FrozenPipelines []BackfillPipelineSnapshot `json:"frozenPipelines,omitempty"`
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

// BackfillJobBindings returns durable historical job binding evidence for a
// pipeline/revision pair. It reads job records only and never resolves
// current branch heads.
func (c *Client) BackfillJobBindings(pipeline, commit string) ([]BackfillHistoricalJob, error) {
	q := url.Values{}
	q.Set("pipeline", pipeline)
	q.Set("commit", commit)
	var out []BackfillHistoricalJob
	err := c.do("GET", "/api/v1/backfills/job-bindings?"+q.Encode(), nil, &out)
	if out == nil {
		out = []BackfillHistoricalJob{}
	}
	return out, err
}

// BackfillPipelineSnapshot returns the daemon's frozen execution snapshot of
// one pipeline for a destination branch: version, spec commit, resolved image
// digest, full pipeline spec, resource configuration, and side-effect policy.
func (c *Client) BackfillPipelineSnapshot(name, destinationBranch string) (BackfillPipelineSnapshot, error) {
	q := url.Values{}
	if destinationBranch != "" {
		q.Set("destinationBranch", destinationBranch)
	}
	path := "/api/v1/backfills/pipeline-snapshots/" + url.PathEscape(name)
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out BackfillPipelineSnapshot
	err := c.do("GET", path, nil, &out)
	return out, err
}
