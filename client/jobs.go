package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Job states: running, queued, success, failure, killed, skipped.
type Job struct {
	ID           string   `json:"id"`
	Pipeline     string   `json:"pipeline"`
	State        string   `json:"state"`
	Reason       string   `json:"reason,omitempty"`
	InputCommits []string `json:"inputCommits,omitempty"`
	OutputCommit string   `json:"outputCommit,omitempty"`
	// Started is queue-entry time: the record is created in the queued
	// state and Started is stamped then, before the per-pipeline gate
	// hands the job a slot. It is deliberately not execution start.
	Started string `json:"started,omitempty"`
	// ExecutionStarted is the instant the job actually began executing:
	// the gate handed it the pipeline slot and it left the queue. It is
	// absent for a job that never executed (a queued job, a cancelled
	// queue entry, or a job short-circuited by an upstream failure), so
	// Unknown is explicit rather than a zero timestamp.
	ExecutionStarted string `json:"executionStarted,omitempty"`
	// Finished is terminal time. Together with ExecutionStarted it bounds
	// the real execution duration; without ExecutionStarted it is only
	// wall-clock elapsed since queue entry.
	Finished string `json:"finished,omitempty"`
	// Phases reports measured waiting/placement/preparation/evaluation/
	// publication phase durations derived from durable phase timestamps.
	Phases *JobPhases `json:"phases,omitempty"`
	// Usage is the durable per-job resource/usage attribution with measured/
	// derived provenance (absent for legacy records).
	Usage *JobUsage `json:"usage,omitempty"`
	// Image is the transform image reference (tag) the job declared.
	// Empty means the execution backend's default image.
	Image string `json:"image,omitempty"`
	// ImageDigest is the immutable OCI digest the execution backend
	// resolved for Image, when it could. A nil value is the explicit
	// unknown state — never a zero or fabricated digest — and is emitted
	// as JSON null so downstream evidence projections can distinguish
	// "not observed" from "observed and different".
	ImageDigest *string `json:"imageDigest"`
	// Version is the pipeline version the job ran under; Transform and
	// Input are snapshots of that version's spec, populated only in full
	// listings: a lightweight listing omits the spec-heavy fields while
	// core identity fields such as the pipeline name stay populated, and
	// the two modes return the same set of jobs with the same count —
	// truncation affects only the spec fields, never core identity or
	// the job count. Historical jobs keep their own version's spec even
	// after a pipeline update.
	Version   int        `json:"version,omitempty"`
	Transform *Transform `json:"transform,omitempty"`
	Input     *Input     `json:"input,omitempty"`
	// StatsCommit is the job's per-datum statistics commit on the output
	// repo's "stats" branch, when statistics are enabled.
	StatsCommit string `json:"statsCommit,omitempty"`
	// Per-datum outcome counts: processed (success), recovered
	// (primary failed, error handler succeeded), failed, skipped (datum
	// unchanged from a previous successful run).
	Processed int `json:"processed,omitempty"`
	Recovered int `json:"recovered,omitempty"`
	Failed    int `json:"failed,omitempty"`
	Skipped   int `json:"skipped,omitempty"`
	// ExecutionPlanHash is the deterministic identity hash of the job's
	// immutable execution plan (omitted for legacy records). The full plan
	// is persisted on the job record and surfaced by explain.
	ExecutionPlanHash string `json:"executionPlanHash,omitempty"`
	// Workers is the live per-worker status while the job runs.
	Workers []WorkerStatus `json:"workers,omitempty"`
	// Progress is a live progress snapshot computed on inspection (never
	// in lightweight listings): the job's full datum count plus current
	// done/running/queued/failed counts and the mean process time of the
	// finished datums — the dashboard's progress bar and ETA inputs.
	Progress *JobProgress `json:"progress,omitempty"`
	// TimedOut and Timeout expose structured whole-job deadline evidence
	// when the job's configured JobTimeout expired.
	TimedOut bool        `json:"timedOut,omitempty"`
	Timeout  *JobTimeout `json:"timeout,omitempty"`
	// Quota is the structured quota admission decision (admitted, queued,
	// or refused with diagnostics) recorded for the job when quotas are
	// evaluated.
	Quota *JobQuotaDecision `json:"quota,omitempty"`
	// DiskPressure is the structured admission-pause decision recorded when
	// critical disk pressure refused new work.
	DiskPressure *DiskPressureDecision `json:"diskPressure,omitempty"`
	// Quality is the job's terminal quality-gate outcome for pipelines that
	// declare a quality block. The job state stays "failure" for a failed
	// gate; Quality distinguishes a plain rejection from a quarantined or
	// quarantine-failed output and carries the destination/commit evidence.
	Quality         *JobQuality      `json:"quality,omitempty"`
	QualityContract *QualityContract `json:"qualityContract,omitempty"`
	// QualityReport is the complete structured quality report evidence,
	// populated on job inspection when the durable quality.json sidecar is
	// readable. Missing/corrupt sidecars leave it absent and set
	// Quality.ReportError instead.
	QualityReport *QualityReport `json:"qualityReport,omitempty"`
	// Outcome models the independent execution, data-quality, and
	// publication dimensions of the terminal job result. It is additive:
	// legacy records without it decode as nil and readers derive the same
	// dimensions from state/quality/output fields (see docs/reference/quality-gates.md).
	Outcome *JobOutcome `json:"outcome,omitempty"`
	// AssessmentID and AssessmentHash anchor the immutable terminal revision
	// assessment persisted under <state>/assessments/<jobId>.json.
	AssessmentID   string `json:"assessmentId,omitempty"`
	AssessmentHash string `json:"assessmentHash,omitempty"`
	// DispositionID and DispositionHash anchor the immutable producer
	// disposition persisted under <state>/dispositions/<outputCommit>/job-<id>.json.
	DispositionID   string `json:"dispositionId,omitempty"`
	DispositionHash string `json:"dispositionHash,omitempty"`
	// Assessment is the compact terminal revision-assessment summary,
	// populated on job inspection (persisted or read-only legacy-derived).
	// Non-terminal jobs and lightweight listings omit it.
	Assessment *AssessmentSummary `json:"assessment,omitempty"`
	// Disposition is the compact read-only producer-disposition summary,
	// populated on terminal job inspection when an output revision exists.
	// Non-terminal jobs and lightweight listings omit it.
	Disposition *DispositionSummary `json:"disposition,omitempty"`
	// Recovery is the additive, read-only recovery summary for terminal
	// failed/killed jobs. Non-terminal, successful, skipped, legacy-daemon,
	// and lightweight listing responses omit it.
	Recovery *RecoverySummary `json:"recovery,omitempty"`
}

// Job outcome schema version. Version 1 is the only outcome schema written
// or accepted by this package's helpers.
const JobOutcomeSchemaVersion = 1

// Explicit execution dimensions of a job result.
const (
	ExecutionOutcomeSuccess        = "success"
	ExecutionOutcomePartialFailure = "partial_failure"
	ExecutionOutcomeFailure        = "failure"
	ExecutionOutcomeCancelled      = "cancelled"
)

// Explicit data-quality dimensions of a job result.
const (
	DataQualityOutcomePassed      = "passed"
	DataQualityOutcomeRejected    = "rejected"
	DataQualityOutcomeUnavailable = "unavailable"
	DataQualityOutcomeSkipped     = "skipped"
)

// Explicit publication dimensions of a job result.
const (
	PublicationOutcomePublished   = "published"
	PublicationOutcomeQuarantined = "quarantined"
	PublicationOutcomeRetained    = "retained"
	PublicationOutcomeSuppressed  = "suppressed"
)

// Partial-output publication policy values.
const (
	PartialOutputPolicyPublish    = "publish"
	PartialOutputPolicyRetain     = "retain"
	PartialOutputPolicyQuarantine = "quarantine"
)

// JobOutcome separates the three independent result dimensions of a job:
// what execution did, what data quality concluded, and what publication did
// with the managed output commit. A failed quality gate can therefore be
// rejected+quarantined (or suppressed), a partial execution can be
// partial_failure+passed+retained, and a cancelled execution can be
// cancelled+skipped+published (empty) without any dimension overwriting
// another.
type JobOutcome struct {
	SchemaVersion int `json:"schemaVersion"`
	// Execution is success | partial_failure | failure | cancelled.
	Execution string `json:"execution"`
	// DataQuality is passed | rejected | unavailable | skipped. "skipped"
	// means the pipeline version declared no quality contract.
	DataQuality string `json:"dataQuality"`
	// Publication is published | quarantined | retained | suppressed.
	Publication string `json:"publication"`
	// PartialOutputPolicy is the resolved policy applied to partial datum
	// failures when a quality block is declared: publish | retain |
	// quarantine. Empty when no quality block was declared.
	PartialOutputPolicy string `json:"partialOutputPolicy,omitempty"`
	// PublicationReason is the bounded reason for the publication
	// disposition (policy, quality rejection, timeout, early failure).
	PublicationReason string `json:"publicationReason,omitempty"`
	// OutputCommitLifecycle mirrors the managed output commit's terminal
	// lifecycle when one was recorded: abandoned | retained | discarded |
	// finished. Empty when no output commit was opened.
	OutputCommitLifecycle string `json:"outputCommitLifecycle,omitempty"`
	// Quarantine carries the durable quarantine destination/commit when the
	// publication disposition is quarantined (quality-gate failure or the
	// partial-output quarantine policy).
	Quarantine *QualityQuarantineEvidence `json:"quarantine,omitempty"`
}

// Quality gate outcome states. A failed quality gate never marks a job
// successful: the job remains in the terminal "failure" state and these
// values distinguish the quality-specific outcome.
const (
	QualityStatePassed           = "passed"
	QualityStateFailed           = "failed"
	QualityStateQuarantined      = "quarantined"
	QualityStateQuarantineFailed = "quarantine_failed"
	QualityStateUnavailable      = "unavailable"
)

// Quality policy values recorded in JobQuality.Policy.
const (
	QualityPolicyQuarantine = "quarantine"
	QualityPolicyFail       = "fail"
	QualityPolicyDisabled   = "disabled"
)

// JobQuality is the compact, durable quality-gate outcome for one job. It is
// safe to embed in job listings and pipeline metadata (bounded: failed check
// names and quarantine destination only, never logs or artifacts).
type JobQuality struct {
	State           string                     `json:"state"`
	Passed          bool                       `json:"passed"`
	Quarantined     bool                       `json:"quarantined"`
	Policy          string                     `json:"policy,omitempty"`
	Reason          string                     `json:"reason,omitempty"`
	FailedChecks    []string                   `json:"failedChecks,omitempty"`
	Quarantine      *QualityQuarantineEvidence `json:"quarantine,omitempty"`
	ReportAvailable bool                       `json:"reportAvailable"`
	ReportError     string                     `json:"reportError,omitempty"`
}

// QualityQuarantineEvidence is the resolved quarantine policy and write
// outcome attached to a quality report and job/pipeline status.
type QualityQuarantineEvidence struct {
	Enabled    bool   `json:"enabled"`
	Policy     string `json:"policy"`
	Attempted  bool   `json:"attempted"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
	Historical bool   `json:"historical,omitempty"`
}

// QualityReport mirrors the durable quality.json evidence document for job
// inspection and the quality-report endpoint.
type QualityReport struct {
	SchemaVersion   int                        `json:"schemaVersion"`
	JobID           string                     `json:"jobId"`
	Pipeline        string                     `json:"pipeline"`
	OutputCommit    string                     `json:"outputCommit,omitempty"`
	Passed          bool                       `json:"passed"`
	Quarantined     bool                       `json:"quarantined"`
	Checks          []QualityCheckResult       `json:"checks"`
	Quarantine      *QualityQuarantineEvidence `json:"quarantine,omitempty"`
	QualityContract *QualityContract           `json:"qualityContract,omitempty"`
	DatasetContract *QualityDatasetContract    `json:"datasetContract,omitempty"`
}

// QualityDatasetContract is the additive dataset-contract evidence embedded
// in a quality report (ADR 0011).
type QualityDatasetContract struct {
	Name          string `json:"name"`
	Version       int    `json:"version"`
	Hash          string `json:"hash"`
	BindingSource string `json:"bindingSource,omitempty"`
	Enforcement   string `json:"enforcement,omitempty"`
	Outcome       string `json:"outcome"`
	EvaluationID  string `json:"evaluationId,omitempty"`
	ReportPath    string `json:"reportPath,omitempty"`
	Findings      int    `json:"findings,omitempty"`
}

// QualityCheckResult is one built-in or custom check's report evidence.
type QualityCheckResult struct {
	Name          string           `json:"name"`
	Type          string           `json:"type"`
	Builtin       string           `json:"builtin,omitempty"`
	Kind          string           `json:"kind,omitempty"`
	ContractCheck string           `json:"contractCheck,omitempty"`
	Status        string           `json:"status"`
	Passed        bool             `json:"passed"`
	Observed      map[string]any   `json:"observed,omitempty"`
	Limit         map[string]any   `json:"limit,omitempty"`
	Details       map[string]any   `json:"details,omitempty"`
	Reason        string           `json:"reason,omitempty"`
	Duration      string           `json:"duration"`
	DurationMs    float64          `json:"durationMs"`
	ExitCode      *int             `json:"exitCode,omitempty"`
	Timeout       bool             `json:"timeout,omitempty"`
	Crashed       bool             `json:"crashed,omitempty"`
	Logs          string           `json:"logs,omitempty"`
	LogsTruncated bool             `json:"logsTruncated,omitempty"`
	Artifact      *QualityArtifact `json:"artifact,omitempty"`
}

// QualityArtifact is captured structured evidence from a custom check.
type QualityArtifact struct {
	Path      string          `json:"path"`
	Size      int64           `json:"size"`
	JSON      json.RawMessage `json:"json,omitempty"`
	Text      string          `json:"text,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// JobProgress is one job's progress snapshot (see Job.Progress). Done
// counts every terminal datum (success, recovered, failed, skipped);
// Running is the workers' active datums; the rest is Queued.
type JobProgress struct {
	Total          int     `json:"total"`
	Done           int     `json:"done"`
	Failed         int     `json:"failed"`
	Running        int     `json:"running"`
	Queued         int     `json:"queued"`
	AvgProcessTime float64 `json:"avgProcessTime,omitempty"` // seconds
}

func (c *Client) ListJobs() ([]Job, error) {
	return c.ListJobsFiltered(JobFilter{})
}

// JobFilter selects the jobs a listing returns. OutputCommit matches the
// commit a job produced; States is an inclusive set; Full includes each
// job's transform and input spec; History is the version depth: 0 =
// current version only, N = current version plus N older versions, -1 =
// every version. InputCommits returns only jobs whose input set includes
// every listed commit.
type JobFilter struct {
	Pipeline     string
	OutputCommit string
	States       []string
	Full         bool
	History      *int
	InputCommits []string
}

func (c *Client) ListJobsFiltered(f JobFilter) ([]Job, error) {
	q := url.Values{}
	if f.Pipeline != "" {
		q.Set("pipeline", f.Pipeline)
	}
	if f.OutputCommit != "" {
		q.Set("outputCommit", f.OutputCommit)
	}
	for _, s := range f.States {
		q.Add("state", s)
	}
	for _, ic := range f.InputCommits {
		q.Add("inputCommit", ic)
	}
	if f.Full {
		q.Set("full", "1")
	}
	if f.History != nil {
		q.Set("history", fmt.Sprintf("%d", *f.History))
	}
	var out []Job
	qs := ""
	if len(q) > 0 {
		qs = "?" + q.Encode()
	}
	return out, c.do("GET", "/api/v1/jobs"+qs, nil, &out)
}

func (c *Client) InspectJob(id string) (Job, error) {
	var out Job
	// inspecting with neither a job nor an output commit identifier is
	// rejected stating that one of the two must be specified
	if id == "" {
		return out, fmt.Errorf("must specify a Job or an OutputCommit")
	}
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(id), nil, &out)
}

// InspectJobQuality fetches a job's structured quality report evidence from
// GET /api/v1/jobs/{id}/quality. A job without persisted quality evidence is
// reported as not found; a corrupt report is an error, never a passed report.
func (c *Client) InspectJobQuality(id string) (QualityReport, error) {
	var out QualityReport
	if id == "" {
		return out, fmt.Errorf("must specify a Job")
	}
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(id)+"/quality", nil, &out)
}

func (c *Client) CancelJob(id string) error {
	return c.do("POST", "/api/v1/jobs/"+url.PathEscape(id)+"/cancel", nil, nil)
}

// StopJob stops a running or merging job: the in-flight work is killed
// and the job is recorded as killed rather than waiting for it to finish.
// The stop is scoped to that job — the job for a later input commit is
// still created and runs to completion in the SUCCESS state, and job
// listing returns the newest job first. A queued job settles as killed
// when it reaches the front of the pipeline gate and never blocks the
// next job.
func (c *Client) StopJob(id string) error {
	return c.do("POST", "/api/v1/jobs/"+url.PathEscape(id)+"/stop", nil, nil)
}

func (c *Client) DeleteJob(id string) error {
	return c.do("DELETE", "/api/v1/jobs/"+url.PathEscape(id), nil, nil)
}

// PruneResult is the outcome of a job-scratch prune. OlderThan is the
// normalized duration the daemon applied; Jobs is the number of terminal
// jobs whose in/out scratch was (or, for a dry run, would be) removed.
type PruneResult struct {
	OlderThan string `json:"olderThan"`
	DryRun    bool   `json:"dryRun"`
	Jobs      int    `json:"jobs"`
}

// PruneJobs removes terminal job scratch older than olderThan (zero uses
// the daemon's configured default). Only in/out are removed: job records,
// logs, output commits, and provenance survive.
func (c *Client) PruneJobs(olderThan time.Duration, dryRun bool) (PruneResult, error) {
	body := map[string]any{"dryRun": dryRun}
	if olderThan > 0 {
		body["olderThan"] = olderThan.String()
	}
	var out PruneResult
	err := c.do("POST", "/api/v1/jobs/prune", body, &out)
	return out, err
}

// Flush waits until every job triggered by the commit — including jobs of
// downstream pipeline stages that consume its output commits — is terminal,
// and returns them, deduplicated per pipeline keeping the latest. A
// terminal snapshot is only final once a second read a moment later agrees:
// the job graph can still be growing (head backfill, downstream triggers),
// and returning on the first terminal poll would race that growth. When no
// job exists at all, the flush terminates empty once every pipeline that
// could schedule work for the commit's repository is terminal-for-
// scheduling (stopped, failed, or crashed) — otherwise it keeps waiting
// for the growth to appear. A timeout returns the jobs seen so far with
// their states as the error.
func (c *Client) Flush(commitID string, timeout time.Duration) ([]Job, error) {
	return c.flushSet([]string{commitID}, timeout)
}

// FlushSet flushes a set of input commits together: it returns only the
// jobs whose input set includes every commit in the set — a cross
// pipeline's pairing job — plus their downstream consumers, never the
// single-side jobs.
func (c *Client) FlushSet(commitIDs []string, timeout time.Duration) ([]Job, error) {
	return c.flushSet(commitIDs, timeout)
}

// flushSet blocks on the server-side flush: the daemon runs
// the flush loop — downstream closure terminal and stable — and the
// client waits on the long-poll response. A server timeout returns the
// jobs seen so far with a timeout error, preserving the flush contract.
func (c *Client) flushSet(commitIDs []string, timeout time.Duration) ([]Job, error) {
	var out struct {
		Jobs     []Job `json:"jobs"`
		TimedOut bool  `json:"timedOut"`
	}
	// the server returns at its own deadline; the HTTP client must
	// outlive it by a margin, or the request is cut mid-flush
	hc := &http.Client{Timeout: timeout + 30*time.Second}
	err := c.doClient(hc, "POST", "/api/v1/flush", map[string]any{
		"commits": commitIDs,
		"timeout": timeout.String(),
	}, &out)
	if err != nil {
		return out.Jobs, err
	}
	if out.TimedOut {
		return out.Jobs, fmt.Errorf("flush timeout: %d job(s) not terminal", len(out.Jobs))
	}
	return out.Jobs, nil
}

// WaitJob blocks until the job reaches a terminal state: the
// server long-polls its own state broadcasts, so the client makes one
// request. A timeout returns the job's current state with an error.
func (c *Client) WaitJob(jobID string, timeout time.Duration) (Job, error) {
	// the long-poll needs a client whose deadline outlives the server's
	// own wait deadline: equal deadlines race and the client
	// can time out "awaiting headers" just before the server's response
	hc := &http.Client{Timeout: timeout + 30*time.Second}
	var j Job
	err := c.doClient(hc, "GET", "/api/v1/jobs/"+url.PathEscape(jobID)+"/wait?timeout="+url.QueryEscape(timeout.String()), nil, &j)
	return j, err
}

// AllTerminal reports whether every job in the slice has settled: an
// empty slice is not terminal (nothing to wait on). Used by flush's
// downstream-consumer check.
func AllTerminal(jobs []Job) bool {
	if len(jobs) == 0 {
		return false
	}
	for _, j := range jobs {
		if j.State == "running" || j.State == "queued" {
			return false
		}
	}
	return true
}

// DownstreamJobsSet returns every job in the graph whose input set
// includes every commit in the set (a cross pipeline's pairing), then
// every consumer of those jobs' outputs, transitively.
func DownstreamJobsSet(jobs []Job, commitIDs []string) []Job {
	if len(commitIDs) == 0 {
		return nil
	}
	// reference flush semantics: the set's downstream is the INTERSECTION
	// of each commit's downstream closure — a job is reported only if it
	// is downstream of every flushed commit (wave 1: B's output is
	// downstream of A only, so it is excluded; C's pairing and D are
	// downstream of both). A single closure seeded by jobs whose inputs
	// contain every commit is wrong when the set spans a DAG: the pairing
	// job's inputs reference the upstream OUTPUT commit (B-out), not A's
	// raw commit, so no direct match exists to seed the walk.
	//
	// The walk is indexed: a commit→consuming-jobs adjacency map is built
	// once, and each queue head follows it directly instead of scanning
	// every job (the previous walk was O(J²·I) per commit — a full job
	// scan per queued head plus queue-slice shifts; with the index it is
	// O(J·I + closure size) per commit, which is what a flush's signal
	// loop pays on every state-change broadcast).
	type closure struct {
		set map[string]bool
		ord []string
	}
	byID := map[string]Job{}
	byCommit := map[string][]string{}
	for _, j := range jobs {
		byID[j.ID] = j
		for _, ic := range j.InputCommits {
			byCommit[ic] = append(byCommit[ic], j.ID)
		}
	}
	cl := make([]closure, len(commitIDs))
	for i, id := range commitIDs {
		c := closure{set: map[string]bool{}}
		seen := map[string]bool{}
		queued := map[string]bool{} // a produced commit is walked once
		var queue []string
		enqueue := func(j Job) {
			if seen[j.ID] {
				return
			}
			seen[j.ID] = true
			c.set[j.ID] = true
			c.ord = append(c.ord, j.ID)
			if j.OutputCommit != "" && !queued[j.OutputCommit] {
				queued[j.OutputCommit] = true
				queue = append(queue, j.OutputCommit)
			}
			if j.StatsCommit != "" && !queued[j.StatsCommit] {
				queued[j.StatsCommit] = true
				queue = append(queue, j.StatsCommit)
			}
		}
		for _, jid := range byCommit[id] {
			enqueue(byID[jid])
		}
		// an index cursor instead of queue[1:] slicing (a slice shift per
		// pop is quadratic in the queue length)
		for qpos := 0; qpos < len(queue); qpos++ {
			for _, jid := range byCommit[queue[qpos]] {
				j := byID[jid]
				// mirrors the original walk: a job producing no output
				// commit is not a downstream consumer
				if j.OutputCommit == "" {
					continue
				}
				enqueue(j)
			}
		}
		cl[i] = c
	}
	// intersect in first-closure order
	first := cl[0]
	var out []Job
	for _, id := range first.ord {
		ok := true
		for _, c := range cl[1:] {
			if !c.set[id] {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, byID[id])
		}
	}
	return out
}

// LatestPerPipeline keeps only the newest job of each pipeline (Started is
// RFC3339, so byte order is time order) — e.g. after a pipeline was deleted
// and recreated, flushing a shared input commit reports the fresh
// incarnation's job.
func LatestPerPipeline(jobs []Job) []Job {
	best := map[string]Job{}
	var order []string
	for _, j := range jobs {
		if prev, ok := best[j.Pipeline]; !ok || j.Started > prev.Started {
			if !ok {
				order = append(order, j.Pipeline)
			}
			best[j.Pipeline] = j
		}
	}
	out := make([]Job, 0, len(order))
	for _, p := range order {
		out = append(out, best[p])
	}
	return out
}
