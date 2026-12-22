package main

// Jobs: the job lifecycle — spawn, trigger, gate, cancel, output finish —
// and the durable job records under <state>/jobs/<id>/job.json. Splitting
// the control plane into pipeline.go (spec validation + CRUD), jobs.go
// (lifecycle) and execute.go (runJob + the execution-backend seam) keeps
// each file under ~1300 lines and map-pable.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/quality"
	"sandman/internal/scheduler"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

// ---- jobs ----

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
	PlacementDecision *PlacementDecision `json:"placementDecision,omitempty"`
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

func (d *daemon) jobDir(id string) string {
	return filepath.Join(d.state, "jobs", id)
}

func cloneJobOutcome(in *client.JobOutcome) *client.JobOutcome {
	if in == nil {
		return nil
	}
	cp := *in
	if in.Quarantine != nil {
		q := *in.Quarantine
		cp.Quarantine = &q
	}
	return &cp
}

// executionOutcome maps the durable terminal state and datum counters to
// the explicit execution dimension.
func executionOutcome(rec *jobRec) string {
	if rec == nil {
		return client.ExecutionOutcomeFailure
	}
	switch rec.State {
	case stateSuccess:
		return client.ExecutionOutcomeSuccess
	case stateKilled, stateSkipped:
		return client.ExecutionOutcomeCancelled
	case stateFailure:
		succ := rec.Processed + rec.Recovered + rec.Skipped
		if succ == 0 && len(rec.DatumStates) > 0 {
			for _, st := range rec.DatumStates {
				switch st {
				case stateSuccess, stateRecovered, stateSkipped:
					succ++
				}
			}
		}
		if rec.Failed > 0 && succ > 0 {
			return client.ExecutionOutcomePartialFailure
		}
		return client.ExecutionOutcomeFailure
	}
	return client.ExecutionOutcomeFailure
}

// dataQualityOutcome maps quality evidence to the explicit data-quality
// dimension. A timeout/cancellation that interrupts an unsuccessful quality
// evaluation is unavailable evidence, never a data-quality rejection.
func dataQualityOutcome(rec *jobRec) string {
	if rec == nil || rec.Quality == nil {
		return client.DataQualityOutcomeSkipped
	}
	switch rec.Quality.State {
	case client.QualityStatePassed:
		return client.DataQualityOutcomePassed
	case client.QualityStateUnavailable:
		return client.DataQualityOutcomeUnavailable
	case client.QualityStateFailed, client.QualityStateQuarantined, client.QualityStateQuarantineFailed:
		if rec.State == stateKilled || rec.TimedOut || (rec.Outcome != nil && rec.Outcome.DataQuality == client.DataQualityOutcomeUnavailable) {
			return client.DataQualityOutcomeUnavailable
		}
		return client.DataQualityOutcomeRejected
	default:
		if rec.Quality.Passed {
			return client.DataQualityOutcomePassed
		}
		return client.DataQualityOutcomeRejected
	}
}

func publicationOutcomeDefault(rec *jobRec) string {
	if rec == nil {
		return client.PublicationOutcomeSuppressed
	}
	if rec.Quality != nil && rec.Quality.Quarantined && !rec.Quality.Passed {
		return client.PublicationOutcomeQuarantined
	}
	if rec.Outcome != nil {
		switch rec.Outcome.OutputCommitLifecycle {
		case client.CommitLifecycleRetained:
			return client.PublicationOutcomeRetained
		case client.CommitLifecycleAbandoned, client.CommitLifecycleDiscarded:
			return client.PublicationOutcomeSuppressed
		}
	}
	if rec.OutputCommit == "" {
		return client.PublicationOutcomeSuppressed
	}
	switch rec.State {
	case stateSuccess, stateFailure, stateKilled:
		return client.PublicationOutcomePublished
	}
	return client.PublicationOutcomeSuppressed
}

// finalizeJobOutcome refreshes the independent dimensions on a terminal job
// record before persistence. Explicit publication evidence recorded by the
// orchestrator is preserved; execution and data-quality dimensions always
// reflect the authoritative terminal state/evidence.
func finalizeJobOutcome(rec *jobRec) {
	if rec == nil || !terminalJobState(rec.State) {
		return
	}
	if rec.Outcome == nil {
		rec.Outcome = &client.JobOutcome{}
	}
	o := rec.Outcome
	o.SchemaVersion = client.JobOutcomeSchemaVersion
	o.Execution = executionOutcome(rec)
	o.DataQuality = dataQualityOutcome(rec)
	if o.Publication == "" {
		o.Publication = publicationOutcomeDefault(rec)
	}
	// A legacy/default suppressed outcome that later gains a published
	// output commit (the propagated-failure path records terminal failure
	// before opening/linking the empty output revision) is re-derived.
	if o.Publication == client.PublicationOutcomeSuppressed && o.PublicationReason == "" &&
		rec.OutputCommit != "" && (rec.Quality == nil || rec.Quality.Passed) {
		o.Publication = publicationOutcomeDefault(rec)
	}
	if o.OutputCommitLifecycle == "" {
		switch o.Publication {
		case client.PublicationOutcomeRetained:
			o.OutputCommitLifecycle = client.CommitLifecycleRetained
		case client.PublicationOutcomeQuarantined, client.PublicationOutcomeSuppressed:
			if rec.OutputCommit != "" {
				o.OutputCommitLifecycle = client.CommitLifecycleAbandoned
			}
		case client.PublicationOutcomePublished:
			if rec.OutputCommit != "" {
				o.OutputCommitLifecycle = client.CommitLifecycleFinished
			}
		}
	}
}

// setJobPublicationOutcome records the orchestrator's explicit publication
// disposition before the terminal state is persisted, so the durable outcome
// and the crash-recovery pass agree on the managed commit disposition.
func setJobPublicationOutcome(rec *jobRec, publication, policy, reason string) {
	if rec == nil {
		return
	}
	if rec.Outcome == nil {
		rec.Outcome = &client.JobOutcome{}
	}
	rec.Outcome.Publication = publication
	rec.Outcome.PublicationReason = reason
	if policy != "" {
		rec.Outcome.PartialOutputPolicy = policy
	}
	switch publication {
	case client.PublicationOutcomeRetained:
		rec.Outcome.OutputCommitLifecycle = client.CommitLifecycleRetained
	case client.PublicationOutcomeQuarantined, client.PublicationOutcomeSuppressed:
		if rec.OutputCommit != "" {
			rec.Outcome.OutputCommitLifecycle = client.CommitLifecycleAbandoned
		}
	case client.PublicationOutcomePublished:
		if rec.OutputCommit != "" {
			rec.Outcome.OutputCommitLifecycle = client.CommitLifecycleFinished
		}
	}
}

func (rec *jobRec) job() client.Job {
	// Legacy records without a durable outcome derive the same independent
	// dimensions on read without mutating the persisted record.
	cp := *rec
	if cp.Outcome == nil && terminalJobState(cp.State) {
		finalizeJobOutcome(&cp)
	}
	planHash := rec.ExecutionPlanHash
	if planHash == "" && rec.ExecutionPlan != nil {
		planHash = rec.ExecutionPlan.IdentityHash()
	}
	return client.Job{
		ID:                rec.ID,
		Pipeline:          rec.Pipeline,
		State:             rec.State,
		Reason:            rec.Reason,
		InputCommits:      rec.InputCommits,
		OutputCommit:      rec.OutputCommit,
		Started:           rec.Started,
		ExecutionStarted:  rec.ExecutionStarted,
		Finished:          rec.Finished,
		Phases:            jobPhasesFromRec(rec),
		Image:             rec.Image,
		ImageDigest:       rec.ImageDigest,
		Version:           rec.Version,
		StatsCommit:       rec.StatsCommit,
		Processed:         rec.Processed,
		Recovered:         rec.Recovered,
		Failed:            rec.Failed,
		Skipped:           rec.Skipped,
		ExecutionPlanHash: planHash,
		TimedOut:          rec.TimedOut,
		Timeout:           cloneJobTimeout(rec.Timeout),
		Usage:             cloneJobUsage(rec.Usage),
		Quota:             cloneJobQuotaDecision(rec.Quota),
		DiskPressure:      cloneDiskPressureDecision(rec.DiskPressure),
		Quality:           cloneJobQuality(rec.Quality),
		QualityContract:   promotionQualityContract(rec.QualityContract),
		Outcome:           cloneJobOutcome(cp.Outcome),
		AssessmentID:      rec.AssessmentID,
		AssessmentHash:    rec.AssessmentHash,
		DispositionID:     rec.DispositionID,
		DispositionHash:   rec.DispositionHash,
	}
}

func cloneJobTimeout(in *client.JobTimeout) *client.JobTimeout {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneDiskPressureDecision(in *client.DiskPressureDecision) *client.DiskPressureDecision {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneJobQuotaDecision(in *client.JobQuotaDecision) *client.JobQuotaDecision {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Diagnostics = append([]client.QuotaDiagnostic(nil), in.Diagnostics...)
	return &cp
}

func (d *daemon) saveJob(rec *jobRec) (err error) {
	defer func() {
		if err != nil && !jobIsHistoricalRec(rec) {
			// Historical executions isolate health/pipeline-level
			// mutations, including metadata failure counters.
			d.recordMetadataWriteFailure()
		}
	}()
	// A persisted plan must be valid and carry its recorded identity hash
	// before any manifest or record bytes are derived from it.
	if rec.ExecutionPlan != nil {
		if err := rec.ExecutionPlan.Validate(); err != nil {
			return fmt.Errorf("job %s: invalid executionPlan: %w", rec.ID, err)
		}
		hash := rec.ExecutionPlan.IdentityHash()
		if hash == "" {
			return fmt.Errorf("job %s: executionPlan has no identity hash", rec.ID)
		}
		if rec.ExecutionPlanHash != "" && rec.ExecutionPlanHash != hash {
			return fmt.Errorf("job %s: executionPlanHash mismatch: got %s, want %s", rec.ID, rec.ExecutionPlanHash, hash)
		}
		rec.ExecutionPlanHash = hash
	} else if rec.ExecutionPlanHash != "" {
		return fmt.Errorf("job %s: executionPlanHash is present without executionPlan", rec.ID)
	}
	// Stamp the job's published output commit onto each recorded per-datum
	// result that does not already carry one. The per-datum mapping stays
	// owned by this job; a carried replay result keeps its original source
	// fields and only gains this job's output commit when it had none.
	if rec.OutputCommit != "" {
		for id, st := range rec.DatumResults {
			if st.OutputCommit == "" {
				st.OutputCommit = rec.OutputCommit
				rec.DatumResults[id] = st
			}
		}
	}
	// Every terminal job carries the explicit three-dimensional outcome
	// and an immutable reproducibility manifest, assigned once and
	// preserved across retries/restarts by subsequent saves.
	if terminalJobState(rec.State) {
		finalizeJobOutcome(rec)
		if rec.Manifest == nil {
			rec.Manifest = d.buildJobManifest(rec)
		}
		if rec.Usage == nil {
			rec.Usage = computeJobUsage(rec)
			if rec.Usage != nil && !jobIsHistoricalRec(rec) {
				if err := d.accumulatePipelineUsage(rec.Pipeline, rec.Usage); err != nil {
					log.Printf("job %s: accumulate pipeline usage: %v", rec.ID, err)
				}
			}
		}
		// Capture declared artifacts before fixing the immutable assessment so
		// its artifact-manifest digest anchors the durable manifest.
		if len(rec.ArtifactDeclarations) > 0 {
			if _, aerr := d.ensureJobArtifacts(rec); aerr != nil {
				log.Printf("job %s: capture artifacts: %v", rec.ID, aerr)
			}
		}
		// The immutable revision assessment is persisted before the terminal
		// job record naming it becomes visible. A persistence/conflict error
		// fails the save closed.
		if err := d.ensureRevisionAssessment(rec); err != nil {
			return err
		}
		// The durable producer disposition is fixed before the terminal job
		// record (and any managed output revision lifecycle) becomes visible.
		if err := d.ensureProducerDisposition(rec); err != nil {
			return err
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	// atomic write: a concurrent reader (the trigger dedup's mustListJobs,
	// flushes, listings) must see the record complete or not at all — a
	// plain WriteFile lets a racing read decode a half-written record and
	// silently drop the job, which makes the duplicate-pairing guard miss
	// (two triggers for the same input set)
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "job.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "job.json")); err != nil {
		return err
	}
	// mirror the record's activity into the in-memory indexes before any
	// waiter runs: a queue/running record claims its pipeline+input-set
	// key, a terminal record releases it, and a produced output commit is
	// resolvable without rescanning job history. Every state write funnels
	// here, so the trigger's duplicate guard never rescans job history.
	prevOutput := d.outputJobs().Commit(rec.ID)
	d.observeActiveJob(rec)
	d.observeOutputJob(rec)
	d.observeJobIndex(rec)
	// Keep the reverse provenance index fresh after the durable job record
	// (and any assessment/quality/artifact evidence it references) is
	// written. Non-terminal saves that did not move the output link skip the
	// projection to keep datum saves off the evidence path.
	if terminalJobState(rec.State) || rec.OutputCommit != prevOutput {
		d.observeProvenanceForJob(rec, prevOutput)
	}
	// Emit the durable lifecycle event only after the job record write is
	// durable; duplicate state saves collapse onto the same deterministic
	// event identity.
	d.emitJobLifecycleEvent(rec)
	// every job-record change can advance a flush (a new job, a datum
	// state, a terminal transition): wake the blocking waits
	d.stateChanged.signal()
	// Terminal jobs with explicit artifact declarations capture them into
	// durable artifact storage before scratch retention can remove the
	// source. Capture failure is observable through the artifact endpoint
	// (which retries); job persistence itself must not fail because a
	// declared source is absent yet.
	if terminalJobState(rec.State) && len(rec.ArtifactDeclarations) > 0 {
		if _, aerr := d.ensureJobArtifacts(rec); aerr != nil {
			log.Printf("job %s: capture artifacts: %v", rec.ID, aerr)
		}
	}
	return nil
}

// persistJob saves an authoritative job record from a worker or lifecycle
// path that cannot return an error to its caller. A failed write is logged
// with context and, when the pipeline record is writable, recorded as a
// durable pipeline failure so authoritative state loss is observable rather
// than silently swallowed. Callers that can propagate an error (manual run,
// trigger dispatch) use saveJob directly and return the error.
func (d *daemon) persistJob(rec *jobRec, stage string) error {
	if err := d.saveJob(rec); err != nil {
		wrapped := fmt.Errorf("job %s (%s): persist %s: %w", rec.ID, rec.Pipeline, stage, err)
		d.recordPersistenceFailure(rec.Pipeline, wrapped.Error())
		return wrapped
	}
	d.emitJobTerminalNotification(rec)
	return nil
}

// persistPipeline saves an authoritative pipeline record and logs a failed
// write with context. Callers that can propagate an error return it; state
// transition helpers whose callers cannot return use the returned error only
// for observability (the write already happened or failed atomically).
func (d *daemon) persistPipeline(rec *pipelineRec, stage string) error {
	if err := d.savePipeline(rec); err != nil {
		d.recordMetadataWriteFailure()
		wrapped := fmt.Errorf("pipeline %s: persist %s: %w", rec.Pipeline.Name, stage, err)
		log.Printf("persistence failure: %v", wrapped)
		return wrapped
	}
	return nil
}

// recordPersistenceFailure logs an authoritative write failure and records
// it durably on the pipeline record when that record is writable. It must
// not be called while holding pipelineRecMu.
func (d *daemon) recordPersistenceFailure(pipeline, reason string) {
	log.Printf("persistence failure: %s", reason)
	if pipeline == "" {
		return
	}
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	rec, err := d.loadPipeline(pipeline)
	if err != nil || rec.Stopped {
		return
	}
	rec.State = stateFailure
	rec.Reason = reason
	if err := d.savePipeline(rec); err != nil {
		d.recordMetadataWriteFailure()
		log.Printf("persistence failure: pipeline %s: record failed state: %v", pipeline, err)
	}
}

func (d *daemon) listJobs() ([]client.Job, error) {
	return d.listJobsFiltered("", "", nil, false, nil, nil)
}

// requirePipeline fails when the named pipeline does not exist or its
// definition record is corrupted (the listing of jobs or logs of a missing
// pipeline is an error, not an empty result).
func (d *daemon) requirePipeline(pipeline string) error {
	if _, err := d.loadPipeline(pipeline); err != nil {
		if _, statErr := os.Stat(d.pipelinePath(pipeline)); statErr == nil {
			return fmt.Errorf("pipeline %q is incomplete", pipeline)
		}
		return notFound("pipeline %q not found", pipeline)
	}
	return nil
}

// listJobsFiltered lists jobs, applying the pipeline, output-commit, and
// inclusive state-set filters, plus a history depth (0 = current version
// only, N = N most recent versions, -1 = every version). The output-commit
// filter accepts an exact commit id or a commit reference on the
// pipeline's output branch — the branch-head reference resolves to the
// same producing job as the concrete commit filter — and works without a
// pipeline filter, so jobs across all pipelines are searched. The
// state-set filter is inclusive: only jobs whose state is in the set are
// returned, and a job matches only filters containing its actual state.
// Full listings carry each job's own version's transform and input
// snapshots; lightweight listings omit those spec-heavy fields while core
// identity stays populated, and both modes return the same set of jobs.
// Listing jobs for a pipeline that does not exist is an error, not an
// empty list.
func (d *daemon) listJobsFiltered(pipeline, outputCommit string, states []string, full bool, history *int, inputCommits []string) ([]client.Job, error) {
	page, err := d.queryJobs(jobQuery{
		Pipeline:     pipeline,
		OutputCommit: outputCommit,
		States:       states,
		Full:         full,
		History:      history,
		InputCommits: inputCommits,
	})
	if err != nil {
		return nil, err
	}
	return page.Jobs, nil
}

// inspectJob is keyed by a job id or the output commit it produced: an
// empty request — neither a job nor an output commit — is rejected with an
// error stating that one of the two must be specified, and a commit that
// exists but was never processed by any pipeline is reported as not found
// rather than as an empty job. The live per-worker status is attached when
// present.
func (d *daemon) inspectJob(id string) (client.Job, error) {
	var info client.Job
	var rec *jobRec
	if r, err := d.loadJobRec(id); err == nil {
		rec = r
		info = rec.job()
	}
	// a job may also be keyed by the output commit it produced
	if info.ID == "" {
		if jid, ok := d.outputJobs().Smallest(id); ok {
			if r, err := d.loadJobRec(jid); err == nil {
				rec = r
				info = rec.job()
			}
		}
	}
	if info.ID == "" {
		for _, j := range d.mustListJobs() {
			if j.OutputCommit == id {
				info = j
				break
			}
		}
	}
	if info.ID == "" {
		return client.Job{}, notFound("job %q not found: specify a Job or an OutputCommit", id)
	}
	// keyed by output commit: load the record so the progress snapshot
	// (below) still has the datum set and states
	if rec == nil {
		if r, err := d.loadJobRec(info.ID); err == nil {
			rec = r
		}
	}
	// the live per-worker status
	if b, err := os.ReadFile(filepath.Join(d.jobDir(info.ID), "workers.json")); err == nil {
		var ws []workerStatus
		if json.Unmarshal(b, &ws) == nil {
			for _, w := range ws {
				info.Workers = append(info.Workers, client.WorkerStatus{
					Worker: w.Worker, Datum: w.Datum, Started: w.Started, Queue: w.Queue,
				})
			}
		}
	}
	// the live progress snapshot
	if rec != nil {
		info.Progress = d.jobProgress(rec, info.Workers)
		// quality report evidence: attach the durable sidecar or expose its
		// missing/corrupt state explicitly (never as a passed report).
		d.attachJobQuality(&info, rec)
		// terminal revision-assessment summary (persisted or read-only
		// legacy-derived); non-terminal jobs omit it.
		info.Assessment = d.assessmentSummaryForJobRec(rec)
		// read-only producer-disposition summary for terminal jobs with an
		// output revision; non-terminal and zero-output jobs omit it.
		if terminalJobState(rec.State) {
			info.Disposition = d.dispositionSummaryForJobRec(rec)
			if info.Assessment != nil {
				info.Assessment.Disposition = info.Disposition
			}
		}
	}
	return info, nil
}

// jobProgress derives a job's live progress snapshot. Terminal datums
// are counted from the job record's datum states or the pipeline dedup
// outcomes (setDatum persists each datum's outcome as it finishes, so
// the dedup on disk is live mid-run); running datums are the workers'
// active datums; the remainder is queued. AvgProcessTime is the mean
// process time of the finished non-skipped datums so far.
func (d *daemon) jobProgress(rec *jobRec, workers []client.WorkerStatus) *client.JobProgress {
	dedup := d.loadJobDedup(rec)
	p := &client.JobProgress{Total: len(rec.DatumIDs)}
	running := map[string]bool{}
	for _, w := range workers {
		if w.Datum != "" {
			running[w.Datum] = true
		}
	}
	p.Running = len(running)
	sum, n := 0.0, 0
	for _, id := range rec.DatumIDs {
		st, ok := rec.DatumStates[id]
		if !ok {
			st = dedup[id].Outcome
		}
		switch st {
		case stateSuccess, stateRecovered, stateFailure, stateFailed, stateSkipped:
			p.Done++
			if st == stateFailure || st == stateFailed {
				p.Failed++
			}
		}
		if st != stateSkipped {
			if pt := dedup[id].ProcessTime; pt > 0 {
				sum += pt
				n++
			}
		}
	}
	p.Queued = p.Total - p.Done - p.Running
	if n > 0 {
		p.AvgProcessTime = sum / float64(n)
	}
	return p
}

// markStaleJobsFailed repairs the state after a daemon restart: only
// committed state survives a control-plane restart, so a job that was
// running when the daemon died can never finish here (its container was
// orphaned and will be pruned) — it is recorded failed with the reason
// 'daemon restarted mid-job' rather than left dangling. Committed data
// and repos stay intact, and a standby pipeline whose in-flight work was
// lost that way has no pending work left and returns to standby, to be
// re-triggered by fresh input.
func (d *daemon) markStaleJobsFailed() {
	// rebuild the in-memory job indexes from the durable records first:
	// the active set is the trigger path's only view of in-flight work,
	// the output index is the only producer lookup, and the terminal
	// transitions below remove each stale job from both
	d.rebuildActiveJobIndex()
	d.rebuildOutputJobIndex()
	for _, j := range d.mustListJobs() {
		if j.State == stateRunning || j.State == stateQueued {
			// Preserve the evidence the job already produced: a job that
			// was executing keeps its real start and observed image
			// digest, so the failed record still distinguishes queue wait
			// from execution and names what ran. A queued job keeps an
			// empty ExecutionStarted (explicit unknown).
			// The publication delivery that created the job is preserved: a
			// delivery retried after the restart reads it back and does not
			// spawn a duplicate for a wave already recorded.
			var rec jobRec
			loaded := false
			if b, err := os.ReadFile(filepath.Join(d.jobDir(j.ID), "job.json")); err == nil {
				if json.Unmarshal(b, &rec) == nil {
					loaded = true
				}
			}
			if !loaded {
				rec = jobRec{ID: j.ID, Pipeline: j.Pipeline, InputCommits: j.InputCommits,
					OutputCommit: j.OutputCommit, Started: j.Started,
					ExecutionStarted: j.ExecutionStarted,
					Image:            j.Image, ImageDigest: j.ImageDigest}
			}
			// Preserve the durable execution request — including the
			// explicit input bindings/version and input snapshot — so a
			// restarted daemon can still reconstruct exactly what the
			// stale job was bound to, never a fresh branch head.
			if len(rec.InputCommits) == 0 && len(j.InputCommits) > 0 {
				rec.InputCommits = j.InputCommits
			}
			rec.ID = j.ID
			rec.Pipeline = j.Pipeline
			if err := d.jobRecorder(&rec).Fail(reasonDaemonRestarted, "restart failure"); err != nil {
				// persistJob logged the failure and recorded it on the
				// pipeline when possible; continue recovering other jobs.
				log.Printf("job %s: restart failure persistence: %v", rec.ID, err)
			}
			if !jobIsHistoricalRec(&rec) {
				if p, err := d.loadPipeline(j.Pipeline); err == nil && p.Pipeline.Standby && p.State == stateRunning {
					p.State = stateStandby
					if err := d.persistPipeline(p, "standby after restart"); err != nil {
						// logged by persistPipeline; remaining recovery continues.
						log.Printf("pipeline %s: standby after restart persistence: %v", p.Pipeline.Name, err)
					}
				}
			}
		}
	}
	// Terminal non-publication jobs interrupted between durable terminal
	// record and managed-commit disposal are recovered after restart.
	d.reconcileManagedOutputCommits()
}

// reconcileManagedOutputCommits performs the idempotent startup recovery
// for terminal jobs whose managed output commit was left open. Only jobs
// whose durable outcome says the revision must not publish (suppressed,
// quarantined, or retained) are touched: suppressed/quarantined commits are
// abandoned; retained partial output is uploaded from any surviving staged
// directory and marked retained. Published/normal paths and user commits are
// never modified.
func (d *daemon) reconcileManagedOutputCommits() {
	if d == nil || d.store == nil || d.state == "" {
		return
	}
	for _, j := range d.mustListJobs() {
		if !terminalJobState(j.State) || j.OutputCommit == "" {
			continue
		}
		rec, err := d.loadJobRec(j.ID)
		if err != nil {
			continue
		}
		cm, err := d.store.LoadCommitByID(rec.OutputCommit)
		if err != nil {
			cm = nil
		}
		openCommit := cm != nil && !cm.Finished && !client.IsTerminalManagedLifecycle(cm.Lifecycle)
		// Crash recovery converges missing dispositions only for jobs that
		// carry disposition anchors (new settlement contract) or whose managed
		// output commit is still open. Historical unanchored jobs with closed
		// outputs are left to the bounded backfill path (A4) so daemon startup
		// does not synchronously rewrite the whole job history.
		if rec.DispositionID != "" || rec.DispositionHash != "" || openCommit {
			if err := d.ensureProducerDisposition(rec); err != nil {
				log.Printf("job %s: recover producer disposition: %v", rec.ID, err)
			}
		}
		pub := ""
		if rec.Outcome != nil {
			pub = rec.Outcome.Publication
		}
		if pub == "" && rec.Quality != nil && !rec.Quality.Passed {
			pub = client.PublicationOutcomeSuppressed
		}
		switch pub {
		case client.PublicationOutcomeSuppressed, client.PublicationOutcomeQuarantined, client.PublicationOutcomeRetained:
		default:
			continue
		}
		if cm == nil || cm.Finished || client.IsTerminalManagedLifecycle(cm.Lifecycle) {
			continue
		}
		if pub == client.PublicationOutcomeRetained {
			outDir := filepath.Join(d.jobDir(rec.ID), "out")
			if info, statErr := os.Stat(outDir); statErr == nil && info.IsDir() {
				if err := d.store.AddFilesFromDir(cm.ID, outDir); err != nil {
					log.Printf("job %s: recover retained output upload: %v", rec.ID, err)
				}
			}
			if _, err := d.store.RetainManagedCommit(cm.ID, fmt.Sprintf("recovered retained partial output for job %s (%s)", rec.ID, pub)); err != nil && !client.IsTerminalManagedLifecycle(cm.Lifecycle) {
				log.Printf("job %s: recover retained output commit %s: %v", rec.ID, cm.ID, err)
			}
			continue
		}
		if _, err := d.store.AbandonManagedCommit(cm.ID, fmt.Sprintf("recovered %s output commit for terminal job %s", pub, rec.ID)); err != nil && !client.IsTerminalManagedLifecycle(cm.Lifecycle) {
			log.Printf("job %s: recover abandon output commit %s: %v", rec.ID, cm.ID, err)
		}
	}
}

// respawnBackgroundJobs resurrects spout and service pipelines after a
// daemon restart. Their jobs died with the old process (markStaleJobsFailed
// records them failed) and nothing else would bring them back: the pipeline
// record still says "running" — a restart never sets Stopped — so
// startPipeline is a no-op. Spouts resume from their preserved marker
// state; services re-materialize the current input head. Stopped or
// standby pipelines stay down (they are not running work to resurrect).
func (d *daemon) respawnBackgroundJobs() {
	entries, err := os.ReadDir(filepath.Join(d.state, "pipelines"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rec, err := d.loadPipeline(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil || rec.Stopped || rec.State != stateRunning {
			continue
		}
		switch {
		case rec.Pipeline.Spout != nil:
			d.spawnSpoutJob(rec, false)
		case rec.Pipeline.Service != nil:
			d.spawnServiceJob(rec)
		}
	}
}

func (d *daemon) mustListJobs() []client.Job {
	jobs, _ := d.listJobs()
	return jobs
}

// jobByOutput finds the job that produced a commit, if any. Commits with
// no producing job — user commits and spec commits — are not failures.
// Resolution reads only the output-commit index and the indexed job's
// record, never a branch head and never job history: the producing job of
// a revision is fixed when that revision is published and cannot be
// substituted by a newer one. When several records name the same output
// commit (a repaired or duplicated record), the smallest job id wins, so
// every caller — the failure propagation and the provenance walk —
// resolves the same job regardless of directory iteration order.
func (d *daemon) jobByOutput(commitID string) (client.Job, bool) {
	if commitID == "" {
		return client.Job{}, false
	}
	idx := d.outputJobs()
	for {
		id, ok := idx.Smallest(commitID)
		if !ok {
			return client.Job{}, false
		}
		rec, err := d.loadJobRec(id)
		if err != nil {
			// the record was removed behind the index (an explicit delete
			// that bypassed saveJob): drop the stale entry and fall through
			// to the next duplicate producer, if any.
			idx.Remove(id)
			continue
		}
		return rec.job(), true
	}
}

// outputJobs returns this daemon's output-commit index. The index type and
// its semantics live in internal/scheduler.
func (d *daemon) outputJobs() *scheduler.OutputIndex {
	return &d.runtime().outputJobs
}

// observeOutputJob mirrors one saved record's output link into the index. A
// record with no output commit (still running, or a failed job that never
// published) occupies no output key but is still tracked so a later save can
// move it.
func (d *daemon) observeOutputJob(rec *jobRec) {
	d.outputJobs().Observe(rec.ID, rec.OutputCommit)
}

// rebuildOutputJobIndex reconstructs the output index from the durable job
// records (startup, before any provenance lookup runs).
func (d *daemon) rebuildOutputJobIndex() {
	d.outputJobs().Rebuild(d.mustListJobs())
}

// propagatedFailure resolves the upstream failure a job inherits from its
// persisted execution request: the producing job of each commit in the
// request, in request order. The request's commit set is fixed at trigger
// time (InputCommits), so a branch head that advanced afterwards can never
// attach a newer revision's job to this one, and a revision the job does
// not consume can never fail it. The first failed producer in request
// order is the cause; a request commit no job produced is not a failure.
func (d *daemon) propagatedFailure(inputs []string) string {
	seen := map[string]bool{}
	for _, id := range inputs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		j, ok := d.jobByOutput(id)
		if !ok || j.State != stateFailure {
			continue
		}
		return "upstream job " + j.ID + " failed: " + j.Reason
	}
	return ""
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

// commitRevision writes and finishes one revision and triggers the
// pipelines that consume it — the shared tail of every commit-and-trigger
// path (cron tick, size-trigger fire, spout cycle, git push). The writer
// fills the commit's tree and reports whether the revision is complete:
// false abandons the commit (no finish, no trigger), so a caller can
// refuse to publish a partial revision. finishCommit and the consumer
// trigger are one step so no caller can produce a finished commit that
// never triggers.
//
// Provenance (optional — the spout's epoch anchor) is part of the revision,
// not an annotation applied to it afterwards: it is supplied to the store's
// finalization, which saves the record and advances the head in one
// operation, so any consumer that can see the finished commit can already
// see its provenance. A separate write after the finish left a window in
// which a finished commit was readable with no provenance — and, because
// that write's error was swallowed, a permanently unanchored commit on any
// store hiccup. Observed on CI as one spout commit of an epoch reporting
// provenance = [] while its siblings carried the epoch's spec commit
// (TestSpoutEpochsAndMarker/provenance_epochs_across_updates).
func (d *daemon) commitRevision(repo, branch string, write func(commitID string) bool, provenance []string) bool {
	pub := &commitPublication{
		Repo:       repo,
		Branch:     branch,
		Provenance: provenance,
		Notify:     true,
	}
	if write != nil {
		pub.Write = func(commitID string) error {
			if !write(commitID) {
				return errPublicationAbandoned
			}
			return nil
		}
	}
	_, err := d.publishCommit(pub)
	return err == nil
}

// triggerForCommit launches one job per running pipeline subscribed to the
// commit's repo. Jobs run in their own goroutines; the trigger never
// blocks. It is called by the commit-finish callers (the HTTP handler,
// job output, cron, spout, git push). Every finished commit on a watched
// branch — including commits with no file changes — triggers exactly one
// job per consuming pipeline. Exactly one job is created per input pairing
// per wave: near-simultaneous commits on two sides can each pair with the
// other's fresh head, so the duplicate check and the job record's creation
// are atomic under triggerMu — a racing trigger sees the record and skips
// instead of double-spawning — and a pairing that would join a fresh
// commit with the other side's still-stale head is deferred
// (crossPairingConsistent) until the catch-up trigger forms the coherent
// pairing. Every new commit on any cross side pairs with the other sides'
// current heads at trigger time, so a lone side whose partner has no head
// yet still gets a job; a cross may combine an upstream pipeline's output
// repository with a plain repository, running against the current upstream
// output (never a stale or partial one). The bookkeeping stays correct
// under a large burst of rapid input revisions across many pipelines:
// every revision is accepted and consumed with a job, and the final head
// converges to completion.
func (d *daemon) triggerForCommit(cm client.Commit) {
	// The durable delivery is the authority: a revision already delivered
	// (or one whose publication stored a suppressed record) is not fired
	// again; a direct caller (branch retarget, legacy/test path) journals
	// the intent here before any job is spawned.
	d.notifyCommit(cm)
}

// notifyCommitBody spawns the jobs for one durable delivery, updating the
// per-subscriber ledger after each outcome. already names the pipelines a
// prior, interrupted consumption of the same delivery already notified;
// they are skipped so a retry cannot double-fire. All subscribers are
// processed even when one fails: a successful subscriber stays durably
// delivered while a failed one remains retryable. The body is called with
// no publication lock held.
func (d *daemon) notifyCommitBody(delivery *commitDelivery, cm client.Commit, already map[string]bool) error {
	// size triggers watching the commit's branch accumulate their bytes and
	// may fire; the trigger commits they create re-enter here
	d.accumulateTriggers(cm)
	var errs []error
	saveDelivery := func() {
		if err := d.saveCommitDelivery(*delivery); err != nil {
			errs = append(errs, fmt.Errorf("commit %s: persist subscriber ledger: %w", cm.ID, err))
		}
	}
	// Durable job records are authoritative evidence of a subscriber that
	// was already notified: recover ledger entries for a legacy delivering
	// record or a crash between saveJob and the ledger write.
	if len(already) > 0 {
		durable := d.deliveryJobRecords(delivery.Key)
		for name, ok := range already {
			if !ok {
				continue
			}
			jobID := durable[name]
			out, _ := delivery.Subscriber(name)
			if out.State == subscriberDelivered && out.JobID == jobID {
				continue
			}
			delivery.MarkSubscriberDelivered(name, jobID, now())
			saveDelivery()
		}
	}
	// Candidate subscribers are the current index members plus any
	// unresolved ledger entries (so a stopped/removed pipeline converges to
	// an explicit skip and a failed subscriber is retried).
	names := d.subscribersFor(cm.Repo, cm.Branch)
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		seen[name] = true
	}
	for name, out := range delivery.Subscribers {
		if out.State == subscriberDelivered || out.State == subscriberSkipped {
			continue
		}
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	sort.Strings(names)
	pendingAdded := false
	for _, name := range names {
		if out, ok := delivery.Subscriber(name); ok &&
			(out.State == subscriberDelivered || out.State == subscriberSkipped) {
			continue
		}
		if delivery.EnsureSubscriber(name) {
			pendingAdded = true
		}
	}
	if pendingAdded {
		saveDelivery()
	}
	markSkipped := func(name, reason string) {
		delivery.MarkSubscriberSkipped(name, reason, now())
		saveDelivery()
	}
	// only the commit's subscribers are candidates: the repository/branch
	// index replaced a full pipeline listing, so dispatch cost tracks the
	// consumers of this revision, not the size of the pipeline fleet.
	for _, name := range names {
		if delivery.SubscriberResolved(name) {
			continue // already delivered/skipped by an earlier consumption
		}
		if already[name] {
			// The durable job merge above normally records this; keep the
			// guard so a supplied already map can never double-spawn.
			delivery.MarkSubscriberDelivered(name, "", now())
			saveDelivery()
			continue
		}
		// A pipeline whose transaction head job has not been scheduled yet
		// must not be triggered twice: the transaction coordinator is the
		// sole scheduler for it.
		if d.txNoteTrigger(name) {
			markSkipped(name, "transaction coordinator owns trigger")
			continue
		}
		rec, err := d.loadPipeline(name)
		if err != nil || rec.Pipeline.Input == nil {
			markSkipped(name, "pipeline unavailable")
			continue
		}
		if rec.State == stateFailure || rec.State == stateCrashed {
			markSkipped(name, "pipeline not running")
			continue
		}
		if rec.Stopped {
			markSkipped(name, "pipeline stopped")
			continue // stopped pipelines ignore new commits
		}
		if rec.Pipeline.Service != nil {
			// a service is never triggered per commit: its single
			// long-lived job refreshes its served input itself
			markSkipped(name, "service pipeline")
			continue
		}
		if !pipelineConsumes(rec.Pipeline.Input, cm.Repo, cm.Branch) {
			markSkipped(name, "pipeline does not consume commit")
			continue
		}
		// the pairing at trigger time: the commit that fired the trigger
		// on its side, each other side at its current head. Anchoring the
		// firing revision matters when the branch has already advanced
		// past it — a delayed trigger must process the revision whose
		// finish called it, not the newer head.
		heads := d.pairHeadsForCommit(rec.Pipeline.Input, cm)
		// exactly one job per input pairing: two sides' commits landing
		// near-simultaneously can each pair with the other's fresh head,
		// and the second trigger must not spawn a duplicate job for the
		// same input set (one job per wave, never extra). The
		// duplicate check and the job record's creation are atomic, so a
		// racing trigger sees the record instead of double-spawning.
		rt := d.runtime()
		rt.triggerMu.Lock()
		if d.hasRunningJobWithInputs(rec.Pipeline.Name, heads) {
			rt.triggerMu.Unlock()
			markSkipped(name, "input pairing already has a job")
			continue
		}
		// provenance consistency: two sides that derive from the same
		// source branch must pair at the same source revision. A trigger
		// that pairs a fresh commit with the other side's still-stale head
		// (the other side has not caught up yet) is deferred instead of
		// spawning a mismatched job — the catch-up trigger will form the
		// coherent pairing (one commit per source revision, never one per
		// dependency path).
		if !d.crossPairingConsistent(heads) {
			rt.triggerMu.Unlock()
			markSkipped(name, "input pairing inconsistent")
			continue
		}
		id := newJobID(d.name)
		jr, planErr := newJobRecForMode(*rec, heads, id, execution.ModeNormal, jobPlanOptions{})
		if planErr != nil {
			markSkipped(name, "execution plan: "+planErr.Error())
			rt.triggerMu.Unlock()
			continue
		}
		jr.Delivery = delivery.Key
		var saveErr error
		if f := d.runtime().publicationFault; f != nil {
			if ferr := f(publicationBeforeSubscriberJob+":"+name, cm); ferr != nil {
				saveErr = ferr
			}
		}
		if saveErr == nil {
			saveErr = d.saveJob(jr) // creates the job dir atomically
		}
		rt.triggerMu.Unlock()
		if saveErr != nil {
			prev, _ := delivery.Subscriber(name)
			delivery.MarkSubscriberFailed(name, saveErr.Error(), now(), subscriberRetryAt(prev.Attempts+1))
			saveDelivery()
			errs = append(errs, fmt.Errorf("commit %s: save job for pipeline %s: %w", cm.ID, name, saveErr))
			continue
		}
		// The job is durable: record the subscriber delivered immediately
		// so a later dispatch error cannot make a retry create another job.
		delivery.MarkSubscriberDelivered(name, id, now())
		saveDelivery()
		// the saved record is the request: dispatch materializes exactly
		// the input set persisted above, never a fresh branch-head read (a
		// head that advanced between the request's creation and dispatch
		// must not replace it)
		reqHeads, err := d.requestHeads(jr)
		if err != nil {
			if serr := d.saveJobRecorder(jr).Fail("execution request: "+err.Error(), "execution request failure"); serr != nil {
				errs = append(errs, fmt.Errorf("commit %s: save failed job %s for pipeline %s: %w", cm.ID, jr.ID, name, serr))
			}
			continue
		}
		// a commit produced by a failed job propagates the failure: the
		// consuming job is recorded failed without executing. The
		// producing job is resolved from this job's persisted execution
		// request, not from the commit that fired the trigger: a caller
		// that re-resolved a newer head must never attach that head's
		// failure (or miss the request commit's) to work it does not
		// consume.
		propagated := d.propagatedFailure(jr.InputCommits)
		d.spawnJob(rec, reqHeads, propagated, id, jr)
	}
	// a finished commit always wakes the blocking waits, even when no
	// job spawned (a service pipeline consumes the commit by refreshing
	// its served input; an empty flush re-checks its closure): services
	// and flushes advance on the signal
	d.stateChanged.signal()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if !delivery.SubscribersResolved() {
		return fmt.Errorf("commit %s: delivery has unresolved subscribers", cm.ID)
	}
	return nil
}

// finishedHead returns the branch's finished head commit, or the zero
// Commit when the branch has none or its head is unfinished — the empty
// contribution in input pairings (pairHeads) and the no-view case in
// input enumeration. The shared query shape: headCommitRec + Finished
// check.
func (d *daemon) finishedHead(repo, branch string) client.Commit {
	if h, err := d.store.HeadCommitRec(repo, branch); err == nil && h.Finished {
		return h
	}
	return client.Commit{}
}

// pairHeads resolves the current finished head of every input leaf, in
// declaration order, with the leaf's watched repo/branch identity (not the
// commit record's original branch). A leaf with no finished head yields a
// zero commit — its contribution to the cross is no datums.
func (d *daemon) pairHeads(in *client.Input) []client.Commit {
	leaves := inputLeaves(in)
	heads := make([]client.Commit, len(leaves))
	for i, l := range leaves {
		if l.Input.Repo == "" {
			continue
		}
		branch := inputBranch(l.Input)
		h := d.finishedHead(l.Input.Repo, branch)
		if h.ID != "" {
			heads[i] = client.Commit{ID: h.ID, Repo: l.Input.Repo, Branch: branch}
		}
	}
	return heads
}

// pairHeadsForCommit resolves the input pairing for a trigger fired by cm:
// every leaf that consumes cm's (repo, branch) contributes cm itself — the
// revision whose finish fired the trigger — instead of the branch's
// current finished head, which may have advanced to a newer revision while
// the trigger was pending. Every other leaf uses its current finished
// head, exactly as pairHeads does. Nested cross and union sides are walked
// recursively, so a nested member that consumes cm anchors the pairing
// just as a direct side does. Each head carries the leaf's watched branch
// identity, so a retargeted commit (origin branch staging, watched branch
// production) still binds the production side to the exact commit.
func (d *daemon) pairHeadsForCommit(in *client.Input, cm client.Commit) []client.Commit {
	leaves := inputLeaves(in)
	heads := make([]client.Commit, len(leaves))
	for i, l := range leaves {
		if l.Input.Repo == "" {
			continue
		}
		branch := inputBranch(l.Input)
		if l.Input.Repo == cm.Repo && branch == cm.Branch {
			heads[i] = client.Commit{ID: cm.ID, Repo: l.Input.Repo, Branch: branch}
			continue
		}
		h := d.finishedHead(l.Input.Repo, branch)
		if h.ID != "" {
			heads[i] = client.Commit{ID: h.ID, Repo: l.Input.Repo, Branch: branch}
		}
	}
	return heads
}

// pipelineConsumes reports whether any input side subscribes to the
// (repo, branch) pair — the trigger condition for a commit. Union and
// cross branches are walked recursively, so a union of crosses still
// triggers on its members' repos.
func pipelineConsumes(in *client.Input, repo, branch string) bool {
	for _, s := range inputSides(in) {
		if s.Repo != "" {
			if s.Repo == repo && inputBranch(s) == branch {
				return true
			}
			continue
		}
		if len(s.Cross) > 0 || len(s.Union) > 0 {
			if pipelineConsumes(&s, repo, branch) {
				return true
			}
		}
	}
	return false
}

// inputConsumesRepo reports whether any input side reads from repo.
func inputConsumesRepo(in *client.Input, repo string) bool {
	for _, s := range inputSides(in) {
		if s.Repo == repo {
			return true
		}
		if s.Repo == "" && (len(s.Cross) > 0 || len(s.Union) > 0) && inputConsumesRepo(&s, repo) {
			return true
		}
	}
	return false
}

// triggerMu (runtimeState) serializes the duplicate check and the job
// record's creation in triggerForCommit.

// activeJobKey identifies an active job by its pipeline and its exact input
// set. The key's canonicalization and the index live in internal/scheduler.
type activeJobKey = scheduler.ExactInputKey

// makeActiveJobKey canonicalizes a pipeline's input set: empty ids are absent
// sides, order carries no meaning, and a revision repeated on two sides is
// one input.
func makeActiveJobKey(pipeline string, inputCommits []string) activeJobKey {
	return scheduler.NewExactInputKey(pipeline, inputCommits)
}

// activeJobs returns this daemon's active-job index. The index type and its
// semantics live in internal/scheduler.
func (d *daemon) activeJobs() *scheduler.ActiveIndex {
	return &d.runtime().activeJobs
}

// observeActiveJob mirrors a saved record into the index: queued/running
// claims the record's current key (dropping any previous key when an input
// set changed), terminal releases it.
func (d *daemon) observeActiveJob(rec *jobRec) {
	active := rec.State == stateRunning || rec.State == stateQueued
	d.activeJobs().Observe(rec.ID, rec.Pipeline, rec.InputCommits, active)
}

// rebuildActiveJobIndex reconstructs the active-job index from the
// durable job records (startup, before the trigger path accepts work).
func (d *daemon) rebuildActiveJobIndex() {
	d.activeJobs().Rebuild(d.mustListJobs())
}

// hasRunningJobWithInputs reports whether the pipeline already has a
// non-terminal job consuming exactly this input set — the guard against
// duplicate pairing jobs when two input sides' commits land together. It
// consults the in-memory active-job index only; historical job records
// are never scanned on the trigger path.
func (d *daemon) hasRunningJobWithInputs(pipeline string, heads []client.Commit) bool {
	ids := make([]string, 0, len(heads))
	for _, h := range heads {
		if h.ID != "" {
			ids = append(ids, h.ID)
		}
	}
	return d.activeJobs().Contains(pipeline, ids)
}

// crossPairingConsistent reports whether a cross pairing's sides reference
// each source branch at exactly one revision. Two sides deriving from the
// same source must pair at the same source revision — pairing a fresh
// commit with the other side's stale head would process a mismatched
// revision pair and is deferred until the catch-up trigger forms the
// coherent pairing. The rule yields exactly one downstream commit per
// source revision, never one per dependency path, at every stage of a DAG
// with multiple provenance routes or a diamond, so the downstream diff
// always sees matched revisions. Disjoint sources are always consistent.
func (d *daemon) crossPairingConsistent(heads []client.Commit) bool {
	sources := map[string]string{} // repo+branch → source commit
	for _, h := range heads {
		if h.ID == "" {
			continue // an empty side contributes no source
		}
		for _, leaf := range d.provenanceOf(h.ID, map[string]bool{}) {
			rec, err := d.store.LoadCommitByID(leaf)
			if err != nil {
				continue
			}
			key := rec.Repo + "/" + rec.Branch
			if prev, ok := sources[key]; ok && prev != leaf {
				return false
			}
			sources[key] = leaf
		}
	}
	return true
}

// provenanceOf expands a commit to the leaf source commits it derives
// from: the commit itself when no job produced it, otherwise its producing
// job's inputs, recursively.
func (d *daemon) provenanceOf(commitID string, seen map[string]bool) []string {
	if seen[commitID] {
		return nil
	}
	seen[commitID] = true
	if j, ok := d.jobByOutput(commitID); ok {
		var out []string
		for _, ic := range j.InputCommits {
			out = append(out, d.provenanceOf(ic, seen)...)
		}
		return out
	}
	return []string{commitID}
}

// runningJob is the handle on an in-flight job's execution; pipeline is the
// owning pipeline (for update/delete cancellation), done signals
// the job goroutine has settled, cancelled distinguishes a deliberate kill
// from a plain failure. containers tracks the live datum
// container names so a cancel can kill every one of them. jx is the live
// execution context while the job runs (datum API restart),
// attached under d.jobsMu by setJobExec.
type runningJob struct {
	pipeline   string
	cancelled  atomic.Bool
	cancelCh   chan struct{}
	cancelOnce sync.Once
	started    atomic.Bool // the job passed the pipeline's gate
	done       chan struct{}

	jx *jobExec

	containersMu sync.Mutex
	containers   map[string]struct{}

	// Whole-job deadline state: set when the orchestrator arms JobTimeout;
	// expiration records structured timeout evidence and signals cancelCh so
	// both local containers and remote worker HTTP calls are cancelled.
	deadlineMu sync.Mutex
	deadlineAt string
	timeout    *client.JobTimeout
	timedOut   atomic.Bool

	// Shared execution context: cancelled when the job is cancelled or its
	// whole-job deadline fires, and carrying the deadline itself so quality,
	// quarantine, egress, and settlement inherit the same cancellation.
	ctxMu      sync.Mutex
	baseCtx    context.Context
	baseCancel context.CancelFunc
	ctx        context.Context
	ctxCancel  context.CancelFunc
}

func (rj *runningJob) setDeadline(configured, deadlineAt string) {
	rj.deadlineMu.Lock()
	rj.deadlineAt = deadlineAt
	rj.timeout = &client.JobTimeout{
		SchemaVersion: client.JobTimeoutSchemaVersion,
		Configured:    configured,
		DeadlineAt:    deadlineAt,
	}
	rj.deadlineMu.Unlock()
	rj.ctxMu.Lock()
	if rj.ctxCancel != nil {
		rj.ctxCancel()
		rj.ctxCancel = nil
	}
	base := rj.baseCtx
	if base == nil {
		base = context.Background()
	}
	if at, err := time.Parse(time.RFC3339Nano, deadlineAt); err == nil {
		ctx, cancel := context.WithDeadline(base, at)
		rj.ctx = ctx
		rj.ctxCancel = cancel
	}
	rj.ctxMu.Unlock()
}

// context returns the shared cancellation/deadline context for the job.
// Before the deadline is armed it is the cancellable base context.
func (rj *runningJob) context() context.Context {
	rj.ctxMu.Lock()
	defer rj.ctxMu.Unlock()
	if rj.ctx != nil {
		return rj.ctx
	}
	if rj.baseCtx != nil {
		return rj.baseCtx
	}
	return context.Background()
}

// cancelContext cancels the shared context when the job is cancelled or
// timed out.
func (rj *runningJob) cancelContext() {
	rj.ctxMu.Lock()
	if rj.ctxCancel != nil {
		rj.ctxCancel()
		rj.ctxCancel = nil
	}
	if rj.baseCancel != nil {
		rj.baseCancel()
		rj.baseCancel = nil
	}
	rj.ctxMu.Unlock()
}

func (rj *runningJob) deadlineAtTime() string {
	rj.deadlineMu.Lock()
	defer rj.deadlineMu.Unlock()
	return rj.deadlineAt
}

// markTimedOut records deterministic timeout evidence and cancels the job.
// It is idempotent and safe to call from the coordinator timer and from a
// worker-reported deadline expiration.
func (rj *runningJob) markTimedOut(cancelledBy string) *client.JobTimeout {
	rj.timedOut.Store(true)
	if cancelledBy == "" {
		cancelledBy = "coordinator"
	}
	rj.deadlineMu.Lock()
	if rj.timeout == nil {
		rj.timeout = &client.JobTimeout{SchemaVersion: client.JobTimeoutSchemaVersion}
	}
	t := rj.timeout
	if t.ExpiredAt == "" {
		t.ExpiredAt = now()
	}
	if t.CancelledBy == "" {
		t.CancelledBy = cancelledBy
	}
	if t.Reason == "" {
		if t.Configured != "" {
			t.Reason = fmt.Sprintf("job_timeout: execution deadline exceeded after %s (expired %s)", t.Configured, t.ExpiredAt)
		} else {
			t.Reason = fmt.Sprintf("job_timeout: execution deadline exceeded at %s", t.ExpiredAt)
		}
	}
	cp := *t
	rj.deadlineMu.Unlock()
	rj.cancelled.Store(true)
	rj.signalCancelled()
	return &cp
}

// markPhaseTimedOut records deterministic phase timeout evidence and cancels
// the job. If a whole-job deadline already expired first, that evidence is
// preserved. It is idempotent and safe to call from a coordinator timer.
func (rj *runningJob) markPhaseTimedOut(phase, configured, deadlineAt string) *client.JobTimeout {
	if phase == "" {
		return rj.markTimedOut("coordinator")
	}
	rj.deadlineMu.Lock()
	if rj.timeout == nil {
		rj.timeout = &client.JobTimeout{SchemaVersion: client.JobTimeoutSchemaVersion}
	}
	t := rj.timeout
	if t.ExpiredAt == "" {
		t.Phase = phase
		if t.Configured == "" {
			t.Configured = configured
		}
		if deadlineAt != "" {
			t.DeadlineAt = deadlineAt
		}
		t.ExpiredAt = now()
		if t.CancelledBy == "" {
			t.CancelledBy = "coordinator"
		}
		cfg := configured
		if cfg == "" {
			cfg = t.Configured
		}
		if cfg != "" {
			t.Reason = fmt.Sprintf("phase_timeout:%s: phase exceeded %s (expired %s)", phase, cfg, t.ExpiredAt)
		} else {
			t.Reason = fmt.Sprintf("phase_timeout:%s: phase exceeded at %s", phase, t.ExpiredAt)
		}
	}
	cp := *t
	rj.deadlineMu.Unlock()
	rj.timedOut.Store(true)
	rj.cancelled.Store(true)
	rj.signalCancelled()
	return &cp
}

// signalCancelled closes cancelCh once and cancels the shared context.
func (rj *runningJob) signalCancelled() {
	if rj.cancelCh != nil {
		rj.cancelOnce.Do(func() {
			close(rj.cancelCh)
			rj.cancelContext()
		})
	}
}

func (rj *runningJob) timeoutEvidence() *client.JobTimeout {
	rj.deadlineMu.Lock()
	defer rj.deadlineMu.Unlock()
	if rj.timeout == nil {
		return nil
	}
	cp := *rj.timeout
	return &cp
}

func (rj *runningJob) registerContainer(name string) {
	rj.containersMu.Lock()
	defer rj.containersMu.Unlock()
	if rj.containers == nil {
		rj.containers = map[string]struct{}{}
	}
	rj.containers[name] = struct{}{}
}

func (rj *runningJob) unregisterContainer(name string) {
	rj.containersMu.Lock()
	defer rj.containersMu.Unlock()
	delete(rj.containers, name)
}

func (rj *runningJob) containerNames() []string {
	rj.containersMu.Lock()
	defer rj.containersMu.Unlock()
	names := make([]string, 0, len(rj.containers))
	for n := range rj.containers {
		names = append(names, n)
	}
	return names
}

// registerRunning puts a job in the live registry (d.running, under
// d.jobsMu). The handle exists from spawn to settlement: a cancel
// arriving in that window finds it, and waitJobSettled/countRunningJobs
// see the job.
func (d *daemon) registerRunning(id, pipeline string) *runningJob {
	ctx, cancel := context.WithCancel(context.Background())
	rj := &runningJob{pipeline: pipeline, cancelCh: make(chan struct{}), done: make(chan struct{}),
		baseCtx: ctx, baseCancel: cancel, ctx: ctx}
	d.jobsMu.Lock()
	d.running[id] = rj
	d.jobsMu.Unlock()
	return rj
}

// unregisterRunning removes the job from the live registry and signals
// settlement (the JobTimeout kill-select and waitJobSettled select on
// rj.done).
func (d *daemon) unregisterRunning(id string, rj *runningJob) {
	d.jobsMu.Lock()
	delete(d.running, id)
	d.jobsMu.Unlock()
	close(rj.done)
}

// setJobExec attaches the execution context to the running handle (the
// datum API reads it via restartDatum). The job may have settled between
// registerRunning and the jx being built (an early failure path) — the
// handle is then gone and the jx is simply dropped.
func (d *daemon) setJobExec(id string, jx *jobExec) {
	d.jobsMu.Lock()
	if rj, ok := d.running[id]; ok {
		rj.jx = jx
	}
	d.jobsMu.Unlock()
}

// cancelPipelineJobs cancels every in-flight job of the pipeline and
// waits for them to settle under one shared deadline (used by update and
// delete). Per-job sequential waits wedged the API handler when several
// jobs were in flight.
func (d *daemon) cancelPipelineJobs(pipeline string) {
	d.jobsMu.Lock()
	var ids []string
	for id, rj := range d.running {
		if rj.pipeline == pipeline {
			ids = append(ids, id)
		}
	}
	d.jobsMu.Unlock()
	var rjs []*runningJob
	for _, id := range ids {
		if rj, err := d.cancelJobNoWait(id); err == nil && rj != nil {
			rjs = append(rjs, rj)
		}
	}
	waitJobsSettled(rjs, cancelSettleBudget)
}

// markPipelineFailed records a pipeline-level failure with a reason; the
// pipeline stops scheduling until repaired.
func (d *daemon) markPipelineFailed(name, reason string) {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && !rec.Stopped {
		rec.State = stateFailure
		rec.Reason = reason
		if err := d.persistPipeline(rec, "failure state"); err != nil {
			// persistPipeline logged the failed write.
			log.Printf("pipeline %s: failure state persistence: %v", rec.Pipeline.Name, err)
		}
	}
}

// markPipelineCrashed records that a pipeline's execution environment
// could not be provisioned: the pipeline transitions to the crashed state
// with a non-empty recorded reason rather than hanging in a running
// state, and the system keeps retrying provisioning until the crash
// converges. The reason is queryable through pipeline inspection.
func (d *daemon) markPipelineCrashed(name, reason string) {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && !rec.Stopped {
		rec.State = stateCrashed
		rec.Reason = reason
		if err := d.persistPipeline(rec, "crashed state"); err != nil {
			// persistPipeline logged the failed write.
			log.Printf("pipeline %s: crashed state persistence: %v", rec.Pipeline.Name, err)
		}
	}
}

// markPipelineRunning clears the placement-outage crash once a host bearing
// the pipeline's label has registered: the crashed state was only the
// unplaced outage, and placement has become possible again.
func (d *daemon) markPipelineRunning(name string) {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && rec.State == stateCrashed {
		rec.State = stateRunning
		rec.Reason = ""
		if err := d.persistPipeline(rec, "running state"); err != nil {
			// persistPipeline logged the failed write.
			log.Printf("pipeline %s: running state persistence: %v", rec.Pipeline.Name, err)
		}
	}
}

// recordPipelineQuality records the latest live quality-gate outcome on the
// pipeline record without changing its scheduling state. Historical,
// manual, and policy-isolated executions never call this path, so live
// pipeline health/metadata is isolated from replay/backfill quality failures.
func (d *daemon) recordPipelineQuality(name string, q *client.JobQuality) {
	if name == "" || q == nil {
		return
	}
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	rec, err := d.loadPipeline(name)
	if err != nil {
		return
	}
	rec.LastQuality = cloneJobQuality(q)
	if err := d.persistPipeline(rec, "quality status"); err != nil {
		log.Printf("pipeline %s: quality status persistence: %v", rec.Pipeline.Name, err)
	}
}

// clearPipelineFailure clears a pipeline's failure state when the reason
// starts with the given prefix: the failure was a per-event condition
// (e.g. an uncloneable git repository — the repository becoming cloneable
// again is the recovery signal) rather than a persistent structural one
// (output repository missing) that stays failed until an explicit repair.
// It reports whether the state was cleared.
func (d *daemon) clearPipelineFailure(name, reasonPrefix string) bool {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && rec.State == stateFailure && strings.HasPrefix(rec.Reason, reasonPrefix) {
		rec.State = stateRunning
		rec.Reason = ""
		if err := d.persistPipeline(rec, "cleared failure"); err != nil {
			// persistPipeline logged the failed write; report no durable clear.
			return false
		}
		return true
	}
	return false
}

// jobGate serializes a pipeline's jobs in spawn order: strictly one job at
// a time, the slot handed to the oldest waiter. With parallelism
// 1 the jobs of successive commits therefore come up in commit order and
// only one runs at a time; cancelling the running job lets the next queued
// job start, and cancelling one job never touches the others. Serializing
// every job of a pipeline also keeps its output commits strictly ordered,
// so a later commit's content is never stranded under an earlier commit's
// output.
type jobGate struct {
	mu   sync.Mutex
	head *jobGateNode // the next waiter to receive the slot
	tail *jobGateNode
	held bool // the slot is taken by a running job
}

type jobGateNode struct {
	ch   chan struct{}
	next *jobGateNode
}

func (d *daemon) jobGate(pipeline string) *jobGate {
	rt := d.runtime()
	rt.jobGatesMu.Lock()
	defer rt.jobGatesMu.Unlock()
	g, ok := rt.jobGates[pipeline]
	if !ok {
		g = &jobGate{}
		rt.jobGates[pipeline] = g
	}
	return g
}

// enter queues the job and blocks until it is handed the slot. It returns
// false when a cancel arrived while the job was queued (or raced the slot
// hand-off): the job never ran, and the slot was released or passed on.
func (g *jobGate) enter(rj *runningJob) bool {
	n := &jobGateNode{ch: make(chan struct{})}
	g.mu.Lock()
	if g.tail != nil {
		g.tail.next = n
	} else {
		g.head = n
	}
	g.tail = n
	start := false
	if !g.held {
		// the gate is free: hand the slot to this job immediately
		g.held = true
		g.head = n.next
		if g.head == nil {
			g.tail = nil
		}
		start = true
	}
	g.mu.Unlock()
	if !start {
		select {
		case <-n.ch:
		case <-rj.cancelCh:
			// cancelled while queued: unlink so the slot reaches the next
			// waiter when the current holder releases it. If the holder
			// released at the same instant (both channels ready and the
			// select picked us), the node is already unlinked and the slot
			// was handed to THIS job: pass it on instead of dropping it.
			if !g.remove(n) {
				g.release()
			}
			return false
		}
	}
	rj.started.Store(true)
	if rj.cancelled.Load() {
		// a cancel raced the hand-off: decline the slot
		g.release()
		return false
	}
	return true
}

// remove unlinks a still-queued node; the jobs behind it move up. It
// reports whether the node was still queued — false means the slot had
// already been handed to it (release popped it).
func (g *jobGate) remove(n *jobGateNode) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	var prev *jobGateNode
	for cur := g.head; cur != nil; cur = cur.next {
		if cur == n {
			if prev != nil {
				prev.next = cur.next
			} else {
				g.head = cur.next
			}
			if g.tail == cur {
				g.tail = prev
			}
			return true
		}
		prev = cur
	}
	return false
}

// release hands the slot to the next queued job, or frees it when the
// queue is empty.
func (g *jobGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.head != nil {
		n := g.head
		g.head = n.next
		if g.head == nil {
			g.tail = nil
		}
		close(n.ch)
		return
	}
	g.held = false
}

// repoLock serializes each repository's output-commit write phase. Output
// commits are opened at job start (their id goes into the job's
// environment); concurrent jobs of one repository would otherwise parent
// against the same stale head and the last finisher would orphan the other
// off the branch. Under the lock the open commit is re-parented to the
// current head, so the branch stays linear whatever order the jobs finish.
func (d *daemon) repoLock(repo string) *sync.Mutex {
	rt := d.runtime()
	rt.repoLocksMu.Lock()
	defer rt.repoLocksMu.Unlock()
	m, ok := rt.repoLocks[repo]
	if !ok {
		m = &sync.Mutex{}
		rt.repoLocks[repo] = m
	}
	return m
}

// finishLinear closes an output commit onto its branch's current head:
// re-parent while the recorded parent is not the head, then finish. A
// stale-head refusal means a writer outside this pipeline advanced the
// branch between the re-parent and the finish; the commit is still open,
// so the loop re-parents onto the new head and retries. The bound keeps a
// pathological writer storm finite; the pipeline's own jobs cannot
// trigger it because they serialize on the same repo lock.
func (d *daemon) finishLinear(repo, branch, commitID string, empty bool, provenance []string) (client.Commit, error) {
	const attempts = 8
	var lastErr error
	for range attempts {
		rec, err := d.store.LoadCommitByID(commitID)
		if err != nil {
			return client.Commit{}, err
		}
		if head := d.store.HeadCommit(repo, branch); head != "" && head != rec.ParentID {
			if err := d.store.Reparent(commitID, head); err != nil {
				return client.Commit{}, err
			}
		}
		fin, err := d.store.FinishCommitWithProvenance(commitID, "", empty, provenance)
		if err == nil {
			return fin, nil
		}
		if !errors.Is(err, store.ErrStaleHead) {
			return client.Commit{}, err
		}
		lastErr = err
	}
	return client.Commit{}, lastErr
}

// provenanceFor expands a job's input commits into the derivation recorded
// on its output commit: each input and, transitively, the provenance those
// commits already carry. The recorded provenance makes spout epochs and
// spec-commit subvenance observable: a downstream commit's recorded
// provenance includes its upstream spout commit AND that spout's
// specification commit, so the spec commit's subvenants are exactly the
// spout output and the downstream output. The result is the value handed
// to the store's finalization; nothing is saved here.
func (d *daemon) provenanceFor(inputs []string) []string {
	seen := map[string]bool{}
	var prov []string
	var expand func(id string)
	expand = func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		prov = append(prov, id)
		if cm, err := d.store.LoadCommitByID(id); err == nil {
			for _, p := range cm.Provenance {
				expand(p)
			}
		}
	}
	for _, in := range inputs {
		expand(in)
	}
	return prov
}

// cancelAllRunningJobs cancels every in-flight job; the kill loops run
// asynchronously (cancelJob spawns its own retry goroutine), so a
// shutdown path calls this and then waits on countRunningJobs draining.
func (d *daemon) cancelAllRunningJobs() {
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	var rjs []*runningJob
	for _, id := range ids {
		if rj, err := d.cancelJobNoWait(id); err == nil && rj != nil {
			rjs = append(rjs, rj)
		}
	}
	waitJobsSettled(rjs, cancelSettleBudget)
}

// countRunningJobs reports the number of in-flight jobs (shutdown drain).
func (d *daemon) countRunningJobs() int {
	d.jobsMu.Lock()
	defer d.jobsMu.Unlock()
	return len(d.running)
}

// cancelJob kills a running job and waits for it to settle as KILLED. A
// terminal job cancels to a no-op. The kill retries: a job can be cancelled
// the instant it appears, before its container exists (docker run still
// starting), and a single kill would be silently lost. The stop is scoped
// to that job: the job for a later input commit is still created and runs
// to completion, and a queued job settles as killed when it reaches the
// front of the pipeline gate, never blocking the next job.
func (d *daemon) cancelJob(id string) error {
	rj, err := d.cancelJobNoWait(id)
	if err != nil {
		return err
	}
	if rj == nil {
		return nil // already terminal, or queued (settles as killed at the gate)
	}
	select {
	case <-rj.done:
		return nil
	case <-time.After(30 * time.Second):
		return fmt.Errorf("job %q did not settle after cancel", id)
	}
}

// cancelJobNoWait marks the job cancelled and starts its kill loop, then
// returns the running handle (nil when the job is already terminal or
// queued). A running job's in-flight work is terminated — every container
// it registered is killed — and the job settles as killed within a bounded
// window; cancelling a terminal or queued job is a no-op. Callers that
// cancel several jobs together use this and wait once with a shared
// deadline (deleteCommit, cancelPipelineJobs): the per-job sequential 30s
// waits in cancelJob wedged the API handler past the client timeout
// whenever a handful of jobs were in flight.
func (d *daemon) cancelJobNoWait(id string) (*runningJob, error) {
	// the live running handle is the authority — a cancel must not abort
	// on a transiently unreadable job record (a concurrent save can race
	// the read; the job then escapes the cancel and runs the old version
	// indefinitely)
	d.jobsMu.Lock()
	rj, ok := d.running[id]
	d.jobsMu.Unlock()
	if !ok {
		if _, err := d.inspectJob(id); err != nil {
			return nil, err
		}
		return nil, nil // already terminal
	}
	rj.cancelled.Store(true)
	rj.signalCancelled()
	if !rj.started.Load() {
		// the job is queued behind the pipeline's gate: it has no work to
		// kill, and it will settle as killed when it reaches the slot's
		// front. Returning now lets a later job start as soon as
		// the running one settles — a queued cancel never blocks on it.
		return nil, nil
	}
	go func() {
		for i := 0; i < 120; i++ { // ~30s of retries, or until the job settles
			select {
			case <-rj.done:
				return
			default:
			}
			// kill every container the job has registered (per-datum
			// execution runs several concurrently); a single kill can be
			// lost the instant the job appears, before its containers exist
			names := rj.containerNames()
			if len(names) == 0 {
				time.Sleep(250 * time.Millisecond)
				continue
			}
			all := true
			for _, n := range names {
				if d.runner.Kill(n) != nil {
					all = false
				}
			}
			if all {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
	}()
	return rj, nil
}

// waitJobsSettled waits for the handles to close their done channels,
// bounded by one shared deadline: the cancels run concurrently, so a
// batch of in-flight jobs settles in the slowest job's time, never the
// sum of per-job waits.
func waitJobsSettled(rjs []*runningJob, budget time.Duration) {
	deadline := time.Now().Add(budget)
	for _, rj := range rjs {
		select {
		case <-rj.done:
		case <-time.After(time.Until(deadline)):
			return
		}
	}
}

// cancelSettleBudget is the shared settle deadline for batched cancels
// (deleteCommit, cancelPipelineJobs, shutdown): a wedged job can hold the
// API handler for the budget, never for the sum of per-job waits.
// Overridable for tests (a test seam, not daemon runtime state).
var cancelSettleBudget = 30 * time.Second

// deleteJob removes a job's record. Deleting a job — even one whose
// execution is still running — must not leave its output commit stuck
// open: the job is first cancelled so its in-flight work settles and the
// output revision is finalized with whatever output was produced so far,
// then the job's record and logs are removed. A deleted job is no longer
// inspectable, and its output commit transitions to the finished state
// within a short window after the deletion.
func (d *daemon) deleteJob(id string) error {
	if _, err := d.inspectJob(id); err != nil {
		return err
	}
	if err := d.cancelJob(id); err != nil {
		return err
	}
	rec, _ := d.loadJobRec(id)
	if err := d.guardProducerDispositionForJobID(id, rec); err != nil {
		return fmt.Errorf("job %s: persist producer disposition before deletion: %w", id, err)
	}
	d.removeJobLogs(id)
	err := os.RemoveAll(d.jobDir(id))
	d.deleteJobArtifacts(id)
	d.removeJobIndex(id)
	// a job deleted while still queued never writes a terminal record (its
	// settle path refuses to resurrect a removed record), so release its
	// active key and its output-commit link here: an explicitly deleted
	// job must neither suppress a later wave nor resolve a producer.
	d.activeJobs().Remove(id)
	d.outputJobs().Remove(id)
	d.observeProvenanceJobDeleted(rec)
	return err
}

// checkMetadata verifies the control-plane metadata parses, tolerating
// missing records but not corrupted ones.
func (d *daemon) checkMetadata() error {
	pdir := filepath.Join(d.state, "pipelines")
	if entries, err := os.ReadDir(pdir); err == nil {
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(pdir, e.Name())); err == nil && !json.Valid(b) {
				return fmt.Errorf("pipeline record %s is not valid JSON", e.Name())
			}
		}
	}
	jdir := filepath.Join(d.state, "jobs")
	if entries, err := os.ReadDir(jdir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(jdir, e.Name(), "job.json")
			if b, err := os.ReadFile(p); err == nil && !json.Valid(b) {
				return fmt.Errorf("job record %s is not valid JSON", e.Name())
			}
		}
	}
	dispDir := d.dispositionsRoot()
	if commits, err := os.ReadDir(dispDir); err == nil {
		for _, ce := range commits {
			if !ce.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(dispDir, ce.Name()))
			if err != nil {
				continue
			}
			for _, fe := range files {
				if fe.IsDir() || !strings.HasSuffix(fe.Name(), ".json") {
					continue
				}
				b, err := os.ReadFile(filepath.Join(dispDir, ce.Name(), fe.Name()))
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					return fmt.Errorf("producer disposition %s/%s is unreadable: %v", ce.Name(), fe.Name(), err)
				}
				if !json.Valid(b) {
					return fmt.Errorf("producer disposition %s/%s is not valid JSON", ce.Name(), fe.Name())
				}
			}
		}
	}
	return nil
}

// reset removes every repository, pipeline, and job along with all
// statistics state, and is idempotent: afterwards listings of repos,
// pipelines, and jobs are all empty and names are reusable. It cancels
// in-flight work and wipes the entire state directory — including stats
// and datum records — leaving no leftover statistics metadata to collide
// with a recreated stats-enabled pipeline. The reset path must never
// assume any particular metadata record exists: it completes no matter
// which subset of records is missing. Corrupted metadata aborts the reset
// instead of being wiped around: removing the corrupt record restores the
// reset path.
func (d *daemon) reset() error {
	if err := d.checkMetadata(); err != nil {
		return fmt.Errorf("reset aborted: corrupted metadata (%w)", err)
	}
	// stop cron tickers first: a tick landing after the repos/ sweep would
	// write a commit into a freshly recreated repo and resurrect state
	// (a runaway pipeline must not survive its own reset).
	d.stopAllCronTickers()
	// cancel in-flight work so no goroutine writes into removed state
	d.jobsMu.Lock()
	var ids []string
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	for _, id := range ids {
		d.cancelJob(id)
	}
	// The whole state dir goes (repos, pipelines, jobs, logs, dedup, spout
	// markers, trigger ledgers, secrets, transactions, backfills, caches,
	// ...) except roots the state ownership registry declares ResetPreserve.
	preserve := map[string]bool{}
	for _, e := range stateinventory.All() {
		if e.Reset.Behavior == stateinventory.ResetPreserve {
			preserve[e.Name] = true
		}
	}
	entries, err := os.ReadDir(d.state)
	if err == nil {
		for _, dirEntry := range entries {
			name := dirEntry.Name()
			if preserve[name] {
				continue
			}
			os.RemoveAll(filepath.Join(d.state, name))
		}
	}
	if err := os.MkdirAll(filepath.Join(d.state, stateinventory.RootRepos), 0o755); err != nil {
		return err
	}
	// every job record is gone; a queued job cancelled above may have lost
	// the race to write its terminal record before the wipe
	d.activeJobs().Clear()
	d.outputJobs().Clear()
	d.pipelineSubs().Clear()
	d.clearPipelineInputIndex()
	d.clearJobIndex()
	d.clearProvenanceIndex()
	// the spec repository is internal and recreated empty
	return d.store.CreateRepo("spec")
}

func (d *daemon) loadPipeline(name string) (*pipelineRec, error) {
	b, err := os.ReadFile(d.pipelinePath(name))
	if err != nil {
		return nil, err
	}
	var rec pipelineRec
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	rec.Usage = d.loadPipelineUsage(name)
	return &rec, nil
}

// runJob executes one job: materialize the input view, run the transform
// (or the default copy entry point), upload the OUT directory into a new
// commit of the pipeline's output repo, and finish it. All or nothing: a
// failed job's output commit is finished empty, so partial output is never
// observable. The job id is supplied by the caller so schedulers can track
// the job they spawned.
// jobEnv builds the job-scoped execution environment: each input side's
// commit, the output directory, and job identity — OUT, JOB_ID,
// OUTPUT_COMMIT, and <NAME>_COMMIT for each input's revision. Custom
// variables declared in the transform's execution configuration join this
// environment unmodified (reserved names are never shadowed), and each
// value round-trips exactly, never truncated or defaulted. The input
// directory variables are per datum (each datum's own staging mount) and
// are appended by the datum executor.
func (d *daemon) jobEnv(pl pipelineRec, id, outCommit string, sides []client.Input, heads []client.Commit) []string {
	env := []string{
		"OUT=/sandman/out",
		"JOB_ID=" + id,
		"OUTPUT_COMMIT=" + outCommit,
	}
	for i, s := range sides {
		if i < len(heads) && heads[i].ID != "" {
			env = append(env, s.Name+"_COMMIT="+heads[i].ID)
		}
	}
	for k, v := range pl.Pipeline.Transform.Env {
		if !reservedEnv[k] {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// failedDatumReason summarizes a job's failed datums for the job reason:
// when a datum's execution exits nonzero, the job terminates in failure
// and its recorded reason identifies the datum that failed, attributing
// the failure to its input unit for diagnosis.
func failedDatumReason(dedup map[string]datumState, datums []datum) string {
	var parts []string
	for _, dt := range datums {
		st := dedup[dt.ID]
		if st.Outcome != stateFailed {
			continue
		}
		r := "datum " + dt.ID + " failed"
		if st.Reason != "" {
			r += ": " + st.Reason
		}
		parts = append(parts, r)
	}
	reason := strings.Join(parts, "; ")
	if len(reason) > 4000 {
		reason = reason[len(reason)-4000:]
	}
	return reason
}

// resolveCommitRef resolves a commit reference: a commit id, or
// repo@branch meaning that branch's head. A repo@<commit-id> reference
// addresses the commit (the canonical explicit-commit flow, F14): a
// 16-hex ref must not be read as a branch — that branch could only be a
// phantom created by a ref misfire. The commit must belong to the
// addressed repo; otherwise the ref falls through to branch resolution.
func (d *daemon) resolveCommitRef(ref string) (*store.CommitRec, error) {
	if repo, branch, ok := strings.Cut(ref, "@"); ok {
		if store.IsCommitID(branch) {
			if rec, err := d.store.LoadCommitByID(branch); err == nil && rec.Repo == repo {
				return rec, nil
			}
		}
		head, err := d.store.HeadCommitRec(repo, branch)
		if err != nil {
			return nil, err
		}
		return d.store.LoadCommitByID(head.ID)
	}
	return d.store.LoadCommitByID(ref)
}

// allCommitRecs enumerates every commit record in every repository,
// including the internal spec repository (its commits reference spec
// blobs that garbage collection must keep).
func (d *daemon) allCommitRecs() []*store.CommitRec {
	var out []*store.CommitRec
	repos, _ := d.store.ListRepos()
	for _, r := range repos {
		out = append(out, d.repoCommitRecs(r.Name)...)
	}
	// the spec repository is internal and not listed as a user repo,
	// but its commits are still durable references
	out = append(out, d.repoCommitRecs("spec")...)
	return out
}

func (d *daemon) repoCommitRecs(repo string) []*store.CommitRec {
	var out []*store.CommitRec
	dir := filepath.Join(d.store.RepoDir(repo), "commits")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			var rec store.CommitRec
			if json.Unmarshal(b, &rec) == nil {
				out = append(out, &rec)
			}
		}
	}
	return out
}

// deleteCommit removes a commit (by id or repo@branch reference) and
// everything derived from it: the commit's own record, every commit in
// any repository whose provenance includes it (transitively through the
// DAG), and the jobs that consumed any of them. Surviving commits whose
// parent was removed get their parent link cleared — the survivor becomes
// the first commit of its branch — and branch heads that pointed at a
// removed commit move to the nearest surviving ancestor or disappear.
// Deleting a branch-head commit supersedes the in-flight job processing
// it: the job is cancelled and removed, the branch reverts to the prior
// commit (reads at the branch serve the prior commit's data), and later
// commits are still processed normally. Deletion never triggers
// pipelines: the surviving revisions were already processed.
func (d *daemon) deleteCommit(ref string) error {
	rec, err := d.resolveCommitRef(ref)
	if err != nil {
		return err
	}
	// the deletion set: the commit and every commit derived from it.
	// The derived relation is indexed once (input commit -> the outputs
	// of jobs consuming it) and closed by BFS: the historical repeated
	// full scans with a per-hop job-record scan were quadratic — a
	// mid-suite deleteCommit (every job record re-read per hop) wedged
	// the API handler past the client timeout.
	byInput := map[string][]string{}
	for _, j := range d.mustListJobs() {
		for _, ic := range j.InputCommits {
			byInput[ic] = append(byInput[ic], j.OutputCommit)
		}
	}
	deleted := map[string]bool{rec.ID: true}
	for queue := []string{rec.ID}; len(queue) > 0; {
		cur := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, out := range byInput[cur] {
			if !deleted[out] {
				deleted[out] = true
				queue = append(queue, out)
			}
		}
	}
	// cancel in-flight jobs that consumed a deleted commit, then remove
	// every affected job record (job history reflects the removal; the
	// in-flight job is superseded, not left running). The
	// cancels run concurrently under one shared deadline — sequential
	// per-job 30s waits wedged the handler past the client timeout when
	// several jobs were in flight; the records are removed only
	// after the settle wait so a settling run cannot resurrect one.
	var rjs []*runningJob
	for _, j := range d.mustListJobs() {
		hit := false
		for _, ic := range j.InputCommits {
			if deleted[ic] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		if rj, err := d.cancelJobNoWait(j.ID); err == nil && rj != nil {
			rjs = append(rjs, rj)
		}
	}
	waitJobsSettled(rjs, cancelSettleBudget)
	// Materialize/verify durable producer dispositions before any affected job
	// record is removed. A persistence failure aborts before destructive edits.
	for _, j := range d.mustListJobs() {
		hit := false
		for _, ic := range j.InputCommits {
			if deleted[ic] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		rec, _ := d.loadJobRec(j.ID)
		if err := d.guardProducerDispositionForJobID(j.ID, rec); err != nil {
			return fmt.Errorf("delete commit: job %s: persist producer disposition before deletion: %w", j.ID, err)
		}
	}
	var removedJobKeys [][2]string
	for _, j := range d.mustListJobs() {
		hit := false
		for _, ic := range j.InputCommits {
			if deleted[ic] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		if j.OutputCommit != "" && j.Pipeline != "" {
			removedJobKeys = append(removedJobKeys, [2]string{j.Pipeline, j.OutputCommit})
		}
		os.RemoveAll(d.jobDir(j.ID))
		d.deleteJobArtifacts(j.ID)
		d.removeJobLogs(j.ID)
		d.removeJobIndex(j.ID)
		d.activeJobs().Remove(j.ID)
		d.outputJobs().Remove(j.ID)
	}
	// branch heads that point at a removed commit move to the nearest
	// surviving ancestor, or the ref goes away. The repair is computed
	// before the records are removed — a deleted head's parent chain is
	// unrecoverable afterwards.
	type headFix struct {
		repo, branch, newHead string
	}
	var fixes []headFix
	// every repo directory — including the internal "spec" definition
	// repository, which listRepos hides: a deleted spec commit
	// must not leave a stale branch head
	repoDirs, err := os.ReadDir(d.store.Dir())
	if err == nil {
		for _, rd := range repoDirs {
			if !rd.IsDir() || strings.HasPrefix(rd.Name(), ".") {
				continue
			}
			refsDir := filepath.Join(d.store.RepoDir(rd.Name()), "refs")
			entries, err := os.ReadDir(refsDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				head := d.store.HeadCommit(rd.Name(), e.Name())
				if head == "" || !deleted[head] {
					continue
				}
				newHead := ""
				for cur := head; ; {
					cm, err := d.store.LoadCommit(rd.Name(), cur)
					if err != nil || cm.ParentID == "" {
						break
					}
					cur = cm.ParentID
					if !deleted[cur] {
						newHead = cur
						break
					}
				}
				fixes = append(fixes, headFix{repo: rd.Name(), branch: e.Name(), newHead: newHead})
			}
		}
	}
	// repair surviving commits: a removed parent is relinked to the
	// nearest surviving ancestor (or cleared when none exists), so the
	// branch chain stays connected. The walk needs the removed commits'
	// records, so the fixes are captured before they are removed.
	type parentFix struct {
		cm     *store.CommitRec
		newPar string
	}
	var pfixes []parentFix
	for _, cm := range d.allCommitRecs() {
		if deleted[cm.ID] || cm.ParentID == "" {
			continue
		}
		if deleted[cm.ParentID] {
			newPar := ""
			for cur := cm.ParentID; cur != ""; {
				if !deleted[cur] {
					newPar = cur
					break
				}
				prec, err := d.store.LoadCommit(cm.Repo, cur)
				if err != nil || prec.ParentID == "" {
					break
				}
				cur = prec.ParentID
			}
			pfixes = append(pfixes, parentFix{cm: cm, newPar: newPar})
		}
	}
	// remove the commit records, then apply the parent repairs. These are
	// authoritative graph rewrites: collect failures and report them rather
	// than leaving a silently half-repaired history.
	var repairErrs []error
	var removedCommitKeys [][2]string
	for _, cm := range d.allCommitRecs() {
		if deleted[cm.ID] {
			removedCommitKeys = append(removedCommitKeys, [2]string{cm.Repo, cm.ID})
			if err := os.Remove(d.store.CommitPath(cm.Repo, cm.ID)); err != nil && !os.IsNotExist(err) {
				repairErrs = append(repairErrs, fmt.Errorf("remove commit record %s: %w", cm.ID, err))
			} else {
				// The referenced output commit/record is gone; its disposition
				// directory is no longer an authoritative target.
				d.deleteDispositionForCommit(cm.ID)
			}
		}
	}
	for _, pf := range pfixes {
		pf.cm.ParentID = pf.newPar
		if err := d.store.SaveCommit(pf.cm); err != nil {
			repairErrs = append(repairErrs, fmt.Errorf("repair parent of commit %s: %w", pf.cm.ID, err))
		}
	}
	// apply the captured head repairs
	for _, fx := range fixes {
		if fx.newHead == "" {
			if err := os.Remove(filepath.Join(d.store.RepoDir(fx.repo), "refs", fx.branch)); err != nil && !os.IsNotExist(err) {
				repairErrs = append(repairErrs, fmt.Errorf("clear head %s/%s: %w", fx.repo, fx.branch, err))
			}
		} else if err := d.store.SetHead(fx.repo, fx.branch, fx.newHead); err != nil {
			repairErrs = append(repairErrs, fmt.Errorf("repair head %s/%s: %w", fx.repo, fx.branch, err))
		}
	}
	for _, k := range removedJobKeys {
		d.observeProvenanceKey(k[0], k[1])
	}
	for _, k := range removedCommitKeys {
		d.observeProvenanceKey(k[0], k[1])
	}
	for _, pf := range pfixes {
		d.observeProvenanceKey(pf.cm.Repo, pf.cm.ID)
	}
	return errors.Join(repairErrs...)
}

// settlePanicJob marks a job whose runJob goroutine panicked as failed:
// the guard would otherwise abandon it with a forever-"running" record,
// which wedges every later flush (timeout) and garbage collection
// (refusal) — the stuck-job class. The record update is the wedge-
// breaker and touches no locks; the empty-commit finish is best-effort
// (the panic may have struck while the pipeline's repo lock was held, in
// which case the finish is skipped and the next job's own start-output
// failure path reports the open commit).
func (d *daemon) settlePanicJob(id string) {
	dir := d.jobDir(id)
	b, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil {
		return // the panic struck before the record existed
	}
	var rec jobRec
	if json.Unmarshal(b, &rec) != nil || (rec.State != stateRunning && rec.State != stateQueued) {
		return // already terminal: nothing to settle
	}
	if err := d.jobRecorder(&rec).Fail("internal error: job goroutine panicked", "panic failure"); err != nil {
		// persistJob logged the failure and recorded it on the pipeline when
		// possible; still attempt to close the output commit below.
		log.Printf("job %s: panic failure persistence: %v", rec.ID, err)
	}
	if rec.OutputCommit == "" {
		return
	}
	// close the output commit empty so the DAG stays continuous; the
	// publication primitive journals the (suppressed) delivery and stamps
	// the job's provenance. Bounded so a panic under the repo lock cannot
	// wedge this settle too.
	go func() {
		done := make(chan struct{}, 1)
		go func() {
			if _, err := d.store.LoadCommitByID(rec.OutputCommit); err != nil {
				// the panic struck before the output commit was opened:
				// nothing to close, and no revision to journal.
				done <- struct{}{}
				return
			}
			branch := defaultBranch
			if pl, err := d.loadPipeline(rec.Pipeline); err == nil {
				branch = outputBranch(*pl)
			}
			_, _ = d.publishCommit(&commitPublication{
				Repo:       rec.Pipeline,
				Branch:     branch,
				Open:       client.Commit{ID: rec.OutputCommit, Repo: rec.Pipeline, Branch: branch},
				Provenance: d.provenanceFor(rec.InputCommits),
				Empty:      true,
				Linear:     true,
				LockRepo:   true,
				Notify:     false,
			})
			done <- struct{}{}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}()
}
