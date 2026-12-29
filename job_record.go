package main

// Job record schema, input bindings, and execution-request projection:
// the durable jobRec shape under <state>/jobs/<id>/job.json, its input
// binding aliases/helpers, and the record construction/decode helpers.

import (
	"encoding/json"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/quality"
	"sandman/internal/store"
)

// datumRef is one input file of a job — its path and content hash — the
// per-datum handle for log filters. A job's datum set is the
// input revision's full view. The type is the store's DatumRef.
type datumRef = store.DatumRef

// jobRec is the persisted form of a job. Version, Transform, and Input are
// snapshots of the pipeline version that created the job: historical jobs
// keep their original transform across pipeline updates.
type jobRec struct {
	ID       string `json:"id"`
	Pipeline string `json:"pipeline"`
	State    string `json:"state"` // running | queued | success | failure | killed | skipped
	Reason   string `json:"reason,omitempty"`
	// InputCommits is the job's durable execution request: the exact
	// input revision set resolved when the job was created (the triggering
	// commit plus every other side at its then-current head). Dispatch
	// materializes this stored set rather than re-reading branch heads, so
	// a head that advances after the request was recorded can never
	// replace or extend what the job consumes.
	InputCommits []string `json:"inputCommits,omitempty"`
	// InputBindings is the explicit, per-input-side execution request:
	// each consumed input leaf records its input key/name, repository,
	// watched branch, immutable commit ID (empty when the side had no
	// finished head at job creation), and the nested path needed to
	// reconstruct the view map for cross/join/group/union inputs. The
	// watched branch is stored independently of the commit record's
	// original branch, so a branch retarget (staging -> production) still
	// reconstructs the exact commit on the side that consumed it.
	//
	// The field is optional for legacy records (InputBindingVersion 0 and
	// no bindings); requestHeads/runJob then use the clearly documented
	// legacy compatibility path that matches frozen InputCommits by their
	// original repo/branch. New records always write version 1.
	InputBindings       []inputBinding `json:"inputBindings,omitempty"`
	InputBindingVersion int            `json:"inputBindingVersion,omitempty"`
	OutputCommit        string         `json:"outputCommit,omitempty"`
	// Started is queue-entry time; ExecutionStarted is the real start,
	// stamped when the per-pipeline gate hands the job its slot; Finished
	// is the terminal/execution-finish time. All three are timestamps,
	// never duration arithmetic: the run-observability/v1 projection
	// derives queue wait from Started→ExecutionStarted and execution
	// duration from ExecutionStarted→Finished.
	Started          string `json:"started,omitempty"`
	ExecutionStarted string `json:"executionStarted,omitempty"`
	Finished         string `json:"finished,omitempty"`
	// Phase timestamps are measured boundaries (never swapped for
	// durations): Job/Explain project them into JobPhases on read.
	PlacementStarted    string `json:"placementStarted,omitempty"`
	PlacementFinished   string `json:"placementFinished,omitempty"`
	PreparationStarted  string `json:"preparationStarted,omitempty"`
	PreparationFinished string `json:"preparationFinished,omitempty"`
	EvaluationStarted   string `json:"evaluationStarted,omitempty"`
	EvaluationFinished  string `json:"evaluationFinished,omitempty"`
	PublicationStarted  string `json:"publicationStarted,omitempty"`
	// Image is the transform image reference; ImageDigest is the
	// immutable digest the execution backend resolved for it. A nil
	// digest is serialized as JSON null (explicit unknown), so a reader
	// never mistakes a missing observation for a zero/fabricated value.
	Image       string            `json:"image,omitempty"`
	ImageDigest *string           `json:"imageDigest"`
	Version     int               `json:"version,omitempty"`
	Transform   *client.Transform `json:"transform,omitempty"`
	Input       *client.Input     `json:"input,omitempty"`
	Datums      []datumRef        `json:"datums,omitempty"`
	DatumIDs    []string          `json:"datumIds,omitempty"`
	DatumStates map[string]string `json:"datumStates,omitempty"`
	StatsCommit string            `json:"statsCommit,omitempty"`
	// Delivery is the durable publication delivery that created this job.
	// A retried delivery reads it back to skip pipelines it already
	// notified, so a crash between spawning and marking the delivery
	// cannot fire the same wave twice.
	Delivery string `json:"delivery,omitempty"`
	// Manual marks a job spawned by an explicit pipeline run: its output
	// never propagates downstream.
	Manual    bool `json:"manual,omitempty"`
	Processed int  `json:"processed,omitempty"`
	Recovered int  `json:"recovered,omitempty"`
	Failed    int  `json:"failed,omitempty"`
	Skipped   int  `json:"skipped,omitempty"`

	// SpecCommit is the pipeline specification commit for the version this
	// job ran under (the provenance anchor recorded at job creation).
	SpecCommit string `json:"specCommit,omitempty"`
	// Worker/WorkerKind/WorkerLabels identify the execution participant
	// (the placed host identity, or the control-plane daemon) recorded for
	// the reproducibility manifest. Names and labels only, no addresses.
	Worker       string   `json:"worker,omitempty"`
	WorkerKind   string   `json:"workerKind,omitempty"`
	WorkerLabels []string `json:"workerLabels,omitempty"`
	// Manifest is the immutable, redacted reproducibility manifest written
	// once when the job becomes terminal. Re-saves/retries preserve it.
	Manifest *client.ReproducibilityManifest `json:"manifest,omitempty"`
	// Attempts links prior/retried attempts when a job record is retried or
	// replayed; an ordinary job has one terminal attempt.
	Attempts []client.ManifestAttempt `json:"attempts,omitempty"`
	// ArtifactDeclarations are the explicit artifact paths/directories this
	// job publishes. Terminal jobs capture them into durable artifact
	// storage independent of job scratch retention.
	ArtifactDeclarations []client.ArtifactDeclaration `json:"artifactDeclarations,omitempty"`
	// Replay lineage: a replay job is a new job linked to the original job
	// it re-runs (ReplayOf). ReplayMode is "full" or "failed-only";
	// ReplayOnlyDatums is the explicit failed-datum filter for failed-only
	// replay (empty for full replay). ReplayBranch is the linked output
	// branch the replay publishes to, chosen so the original pipeline
	// output branch and its commits are never overwritten. The original
	// job record and manifest are never mutated.
	ReplayOf         string   `json:"replayOf,omitempty"`
	ReplayMode       string   `json:"replayMode,omitempty"`
	ReplayOnlyDatums []string `json:"replayOnlyDatums,omitempty"`
	ReplayBranch     string   `json:"replayBranch,omitempty"`
	// BackfillID links a historical backfill job to its durable backfill
	// record; BackfillDestinationBranch names the isolated branch.
	BackfillID                string `json:"backfillId,omitempty"`
	BackfillDestinationBranch string `json:"backfillDestinationBranch,omitempty"`
	// SideEffects is the effective, durable side-effect policy this job
	// executes under (absent on legacy/live records: live defaults apply).
	SideEffects *client.SideEffectPolicy `json:"sideEffects,omitempty"`
	// ExecutionIdentity is the version-aware cache equivalence identity
	// recorded for the job (pipeline version/spec, transform hash, image
	// digest, execution config hash).
	ExecutionIdentity *client.ExecutionIdentity `json:"executionIdentity,omitempty"`
	// DatumResults is the immutable per-datum result evidence of this job:
	// outcome, input/output file refs (path, blob hash, size), owning
	// output commit, and the execution identity that produced them, plus
	// carried-replay provenance when applicable. Failed-only replay carries
	// successful datums from here instead of the live pipeline dedup table.
	DatumResults map[string]datumState `json:"datumResults,omitempty"`
	// ExecutionPlan is the immutable execution plan built before dispatch
	// (mode, pipeline version/spec, image identity, bindings, cache and
	// side-effect policy, resources, redacted transform intent).
	// ExecutionPlanHash is its deterministic content identity. Both are
	// optional for legacy records; load validates a present plan and hash.
	ExecutionPlan     *execution.Plan `json:"executionPlan,omitempty"`
	ExecutionPlanHash string          `json:"executionPlanHash,omitempty"`
	// Quota is the structured admission decision recorded when resource
	// quotas are evaluated (admitted/queued/refused with diagnostics).
	Quota *client.JobQuotaDecision `json:"quota,omitempty"`
	// DiskPressure records a structured admission pause when critical disk
	// pressure refused new work.
	DiskPressure *client.DiskPressureDecision `json:"diskPressure,omitempty"`
	// TimedOut/Timeout carry structured whole-job deadline expiration
	// evidence; terminal state is killed and Reason names the deadline.
	TimedOut bool               `json:"timedOut,omitempty"`
	Timeout  *client.JobTimeout `json:"timeout,omitempty"`
	// Usage is the durable per-job usage attribution computed once at
	// terminal settlement.
	Usage *client.JobUsage `json:"usage,omitempty"`
	// Quality is the job's terminal quality-gate outcome when the pipeline
	// version declares a quality block. It is compact summary evidence; the
	// full structured report is persisted alongside as quality.json.
	Quality *client.JobQuality `json:"quality,omitempty"`
	// QualityContract is the expected quality contract bound to this job's
	// execution/revision identity (required, policy hash, report hash,
	// outcome, and identity fields). Persisting it on the job record keeps
	// expected evidence knowable even if the report sidecar is lost.
	QualityContract *quality.Contract `json:"qualityContract,omitempty"`
	// Outcome separates the job's execution, data-quality, and publication
	// dimensions (schemaVersion 1; additive for legacy records).
	Outcome *client.JobOutcome `json:"outcome,omitempty"`
	// AssessmentID and AssessmentHash anchor the job's immutable revision
	// assessment under <state>/assessments/<jobId>.json. They are written once
	// at terminal settlement with the assessment record and never rewritten.
	AssessmentID   string `json:"assessmentId,omitempty"`
	AssessmentHash string `json:"assessmentHash,omitempty"`
	// DispositionID and DispositionHash anchor the immutable producer
	// disposition under <state>/dispositions/<outputCommit>/job-<jobId>.json.
	// They are written once no later than output revision visibility and are
	// never rewritten.
	DispositionID   string `json:"dispositionId,omitempty"`
	DispositionHash string `json:"dispositionHash,omitempty"`

	// assessmentDeferred is a builder-only flag used while a settlement path
	// is about to link evidence (the propagated-failure output commit) before
	// the immutable assessment is fixed. It is never serialized.
	assessmentDeferred bool
	// manifestFromDurableOnly is a builder-only flag set by the historical
	// disposition backfill so synthesized legacy manifests never depend on
	// live dedup state or the current daemon name. It is never serialized.
	manifestFromDurableOnly bool
	// PlacementDecision is the immutable placement snapshot used at dispatch
	// (placement-policy-v1). It records the chosen host, every candidate's
	// scores/factors, rejected hosts and constraints, overrides, freshness,
	// and tie-break values. Explain renders this stored snapshot verbatim
	// instead of re-scoring against newer registry state. Absent on legacy
	// job records.
	PlacementDecision *client.PlacementDecision `json:"placementDecision,omitempty"`
}

// The immutable execution-request bindings live in internal/execution;
// these aliases keep the durable job-record shape and existing callers
// stable.
const inputBindingsVersion = execution.BindingsVersion

type inputBinding = execution.Binding

// inputLeaves walks an input declaration and returns its repo-scoped
// leaves in declaration order (see internal/execution.InputLeaves).
func inputLeaves(in *client.Input) []execution.Leaf { return execution.InputLeaves(in) }

// bindingLabel names a binding in diagnostics.
func bindingLabel(b inputBinding) string { return execution.BindingLabel(b) }

// bindInputs builds explicit bindings for every input leaf from a pairing
// of commits (see internal/execution.BindInputs).
func bindInputs(in *client.Input, heads []client.Commit) []inputBinding {
	return execution.BindInputs(in, heads)
}

// jobExecutionRequest projects a job record onto its immutable execution
// request for resolution/materialization by internal/execution. A job with
// a persisted execution plan uses the plan's frozen request/bindings; legacy
// records use their persisted fields through the documented compatibility
// path.
func jobExecutionRequest(rec *jobRec) execution.Request {
	if rec != nil && rec.ExecutionPlan != nil {
		return rec.ExecutionPlan.ExecutionRequest()
	}
	return execution.Request{
		Input:          rec.Input,
		BindingVersion: rec.InputBindingVersion,
		Bindings:       rec.InputBindings,
		InputCommits:   rec.InputCommits,
	}
}

// newJobID builds a job's unique id: <node>-<hex> (kept byte-identical
// to the historical format).
func newJobID(node string) string { return newID(node, "") }

// jobImageRef is the image reference a job record carries alongside its
// digest: the transform's declared tag, verbatim. An empty value means the
// execution backend's default image and stays empty — the record must not
// invent a reference the pipeline never declared. jobExecutionImage is the
// same reference resolved to the backend default for digest lookup.
func jobImageRef(tr *client.Transform) string {
	if tr == nil {
		return ""
	}
	return tr.Image
}

// jobExecutionImage resolves an empty transform image to the container
// backend's default ("alpine"), matching every container launch path.
func jobExecutionImage(tr *client.Transform) string {
	if tr == nil || tr.Image == "" {
		return "alpine"
	}
	return tr.Image
}

// newJobRec builds a job's initial record: the queued state, the input
// pairing it consumed, and the pipeline-version snapshots. The input
// snapshot is copied verbatim — including the lazy-input flag — so a
// downstream job records the same lazy semantics its pipeline declared,
// surviving the output-repo hop of a pipeline chain. The record flips to
// running when the per-pipeline gate hands the job its slot (runJob and
// the service/spout runners); until then the job is queued, visible, and
// cancellable.
//
// Every new record carries explicit per-input-side bindings (version 1)
// built from the pairing heads at job creation. Bindings preserve the
// watched branch identity independently of each commit's original branch,
// including nested cross/join/group/union sides, so dispatch/restart/replay
// can reconstruct the exact frozen request.
func decodeJobRec(b []byte) (*jobRec, error) {
	var rec jobRec
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	if err := validateLoadedJobPlan(&rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func newJobRec(pl pipelineRec, heads []client.Commit, id string) *jobRec {
	rec, _ := newJobRecForMode(pl, heads, id, execution.ModeNormal, jobPlanOptions{})
	return rec
}

// requestBindings returns the record's frozen per-side bindings through
// internal/execution. Versioned records validate their explicit bindings;
// legacy records use the documented compatibility path matching frozen
// InputCommits by each commit's original repo/branch.
func (d *daemon) requestBindings(rec *jobRec) ([]inputBinding, error) {
	return jobExecutionRequest(rec).ResolveBindings(d.store)
}

// requestHeads materializes a job's persisted execution request into the
// per-binding commits dispatch consumes through internal/execution.
func (d *daemon) requestHeads(rec *jobRec) ([]client.Commit, error) {
	return jobExecutionRequest(rec).Heads(d.store)
}
