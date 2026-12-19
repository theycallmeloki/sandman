package client

import (
	"fmt"
	"net/url"
	"strings"
)

// ManifestSchemaVersion is the version of the per-job reproducibility
// manifest document returned by GetJobManifest / GetCommitManifest.
const ManifestSchemaVersion = 1

// ManifestInput is one explicit input binding recorded on a job manifest:
// the watched repository/branch identity and the immutable commit that was
// consumed (empty when the side was explicitly empty at job creation).
type ManifestInput struct {
	Path   []int  `json:"path,omitempty"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// ManifestWorker identifies the execution participant that ran a job. It
// carries names and labels only — never addresses or host paths.
type ManifestWorker struct {
	Identity string   `json:"identity,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Labels   []string `json:"labels,omitempty"`
}

// ManifestRuntime captures tool/runtime metadata available at execution
// time.
type ManifestRuntime struct {
	DaemonVersion string `json:"daemonVersion,omitempty"`
	GoVersion     string `json:"goVersion,omitempty"`
	OS            string `json:"os,omitempty"`
	Arch          string `json:"arch,omitempty"`
}

// ManifestTransform is the redacted execution description recorded in a
// manifest. Environment variables are recorded by name only; values are
// never included. Secret bindings are recorded by secret name only.
type ManifestTransform struct {
	Hash               string   `json:"hash,omitempty"`
	Image              string   `json:"image,omitempty"`
	Cmd                []string `json:"cmd,omitempty"`
	Workdir            string   `json:"workdir,omitempty"`
	User               string   `json:"user,omitempty"`
	AcceptReturnCode   int      `json:"acceptReturnCode,omitempty"`
	DatumTries         int      `json:"datumTries,omitempty"`
	DatumTimeout       string   `json:"datumTimeout,omitempty"`
	JobTimeout         string   `json:"jobTimeout,omitempty"`
	QueueTimeout       string   `json:"queueTimeout,omitempty"`
	PlacementTimeout   string   `json:"placementTimeout,omitempty"`
	PreparationTimeout string   `json:"preparationTimeout,omitempty"`
	EvaluationTimeout  string   `json:"evaluationTimeout,omitempty"`
	PublicationTimeout string   `json:"publicationTimeout,omitempty"`
	TotalTimeout       string   `json:"totalTimeout,omitempty"`
	EnvNames           []string `json:"envNames,omitempty"`
	SecretNames        []string `json:"secretNames,omitempty"`
	SecretEnvNames     []string `json:"secretEnvNames,omitempty"`
}

// ManifestDatumSummary summarizes the job's datum outcomes and retry
// evidence.
type ManifestDatumSummary struct {
	Count     int `json:"count"`
	Processed int `json:"processed"`
	Recovered int `json:"recovered"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
	Retried   int `json:"retried,omitempty"`
	MaxTries  int `json:"maxTries,omitempty"`
}

// ManifestDatumFile identifies one immutable stored-blob contribution of a
// datum result. Hash is the content-addressed store blob digest and Path is
// the output-relative path.
type ManifestDatumFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size"`
}

// ManifestDatumResult is one settled datum's immutable output evidence:
// its identity/outcome, input and output file refs (paths, blob hashes,
// sizes), the output commit that owns them, the producing execution
// identity, and the original job/commit when a failed-only replay carried
// the result. Results are sorted by DatumID.
type ManifestDatumResult struct {
	DatumID                 string              `json:"datumId"`
	Outcome                 string              `json:"outcome"`
	InputHash               string              `json:"inputHash,omitempty"`
	InputFiles              []ManifestDatumFile `json:"inputFiles"`
	OutputFiles             []ManifestDatumFile `json:"outputFiles"`
	OutputCommit            string              `json:"outputCommit,omitempty"`
	CarriedFromJob          string              `json:"carriedFromJob,omitempty"`
	CarriedFromOutputCommit string              `json:"carriedFromOutputCommit,omitempty"`
	ExecutionIdentity       *ExecutionIdentity  `json:"executionIdentity,omitempty"`
	Tries                   int                 `json:"tries,omitempty"`
	Started                 string              `json:"started,omitempty"`
	Finished                string              `json:"finished,omitempty"`
	ProcessTime             float64             `json:"processTime,omitempty"`
	Reason                  string              `json:"reason,omitempty"`
}

// ManifestAttempt links one execution attempt of a job to the manifest.
type ManifestAttempt struct {
	Number        int    `json:"number"`
	JobID         string `json:"jobId"`
	Started       string `json:"started,omitempty"`
	Finished      string `json:"finished,omitempty"`
	State         string `json:"state,omitempty"`
	Reason        string `json:"reason,omitempty"`
	RetriedDatums int    `json:"retriedDatums,omitempty"`
}

// ManifestTimestamps are the job's lifecycle timestamps.
type ManifestTimestamps struct {
	Queued           string `json:"queued,omitempty"`
	ExecutionStarted string `json:"executionStarted,omitempty"`
	Finished         string `json:"finished,omitempty"`
}

// ReproducibilityManifest is the immutable, redacted record of what a job
// consumed, what executed it, and what it produced. ID is a stable
// content digest over the manifest's fields.
type ReproducibilityManifest struct {
	SchemaVersion       int                  `json:"schemaVersion"`
	ID                  string               `json:"id"`
	JobID               string               `json:"jobId"`
	Pipeline            string               `json:"pipeline"`
	PipelineVersion     int                  `json:"pipelineVersion"`
	PipelineVersionRef  string               `json:"pipelineVersionRef,omitempty"`
	State               string               `json:"state"`
	Reason              string               `json:"reason,omitempty"`
	InputBindingVersion int                  `json:"inputBindingVersion,omitempty"`
	Inputs              []ManifestInput      `json:"inputs"`
	InputCommits        []string             `json:"inputCommits,omitempty"`
	OutputCommit        string               `json:"outputCommit,omitempty"`
	Image               string               `json:"image,omitempty"`
	ImageDigest         *string              `json:"imageDigest"`
	Worker              ManifestWorker       `json:"worker"`
	Runtime             ManifestRuntime      `json:"runtime"`
	Transform           ManifestTransform    `json:"transform"`
	Datums              ManifestDatumSummary `json:"datums"`
	Attempts            []ManifestAttempt    `json:"attempts"`
	Timestamps          ManifestTimestamps   `json:"timestamps"`
	CreatedAt           string               `json:"createdAt,omitempty"`
	// Replay lineage: a replay job records the original job it re-runs,
	// the replay mode ("full" or "failed-only"), and the linked output
	// branch the replay publishes to so the original outputs stay intact.
	// Ordinary jobs leave these empty (omitted from JSON).
	ReplayOf     string `json:"replayOf,omitempty"`
	ReplayMode   string `json:"replayMode,omitempty"`
	ReplayBranch string `json:"replayBranch,omitempty"`
	// SideEffects is the effective side-effect policy the job executed
	// under. ExecutionIdentity is the version-aware cache equivalence
	// identity (pipeline version/spec commit, transform hash, image
	// digest, execution config hash).
	SideEffects       *SideEffectPolicy  `json:"sideEffects,omitempty"`
	ExecutionIdentity *ExecutionIdentity `json:"executionIdentity,omitempty"`
	// QualityContract is the expected quality contract bound to this job's
	// execution identity (required, policy hash, report hash, outcome).
	QualityContract *QualityContract `json:"qualityContract,omitempty"`
	// Outcome separates the job's execution, data-quality, and publication
	// dimensions (additive; omitted on legacy manifests).
	Outcome *JobOutcome `json:"outcome,omitempty"`
	// Timeout is the structured whole-job deadline evidence for a job that
	// expired under its configured JobTimeout.
	Timeout *JobTimeout `json:"timeout,omitempty"`
	// ExecutionPlanHash is the deterministic content identity hash of the
	// immutable execution plan the job was created from. PlanComparison is
	// the intended-plan versus observed-manifest comparison computed when
	// the manifest was fixed. Legacy manifests without a plan omit both.
	ExecutionPlanHash string          `json:"executionPlanHash,omitempty"`
	PlanComparison    *PlanComparison `json:"planComparison,omitempty"`
	// DatumResults is the immutable per-datum output mapping (sorted by
	// datum id): outcome, input/output blob refs (path, hash, size), owning
	// output commit, execution identity, and carried-replay provenance.
	// Empty array (never null) for a record with no datum results; legacy
	// manifests that predate the field decode with no entries.
	DatumResults []ManifestDatumResult `json:"datumResults"`
}

// PlanMismatch is one field where the intended execution plan and the
// recorded manifest evidence disagree. Plan and Manifest are safe,
// redacted display values (never secret material).
type PlanMismatch struct {
	Field    string `json:"field"`
	Plan     string `json:"plan"`
	Manifest string `json:"manifest"`
}

// PlanComparison is the deterministic comparison between an immutable
// execution plan (intent fixed before dispatch) and a reproducibility
// manifest (observed evidence). Matches is true only when every compared
// field agrees; Mismatches is always an array (never null).
type PlanComparison struct {
	PlanHash   string         `json:"planHash"`
	Mode       string         `json:"mode"`
	Matches    bool           `json:"matches"`
	Mismatches []PlanMismatch `json:"mismatches"`
}

// ExecutionPlanMismatchError is the structured error returned when a plan
// and manifest cannot be reconciled for verification, replay, or dispatch.
// Field/Plan/Manifest describe the first mismatch; Mismatches carries all.
type ExecutionPlanMismatchError struct {
	Field      string         `json:"field"`
	Plan       string         `json:"plan"`
	Manifest   string         `json:"manifest"`
	Mismatches []PlanMismatch `json:"mismatches,omitempty"`
}

func (e *ExecutionPlanMismatchError) Error() string {
	if e == nil {
		return "execution plan mismatch"
	}
	field, plan, manifest := e.Field, e.Plan, e.Manifest
	if field == "" && len(e.Mismatches) > 0 {
		field, plan, manifest = e.Mismatches[0].Field, e.Mismatches[0].Plan, e.Mismatches[0].Manifest
	}
	msg := fmt.Sprintf("execution plan mismatch: %s (plan=%q, manifest=%q)", field, plan, manifest)
	if len(e.Mismatches) > 1 {
		fields := make([]string, 0, len(e.Mismatches))
		for _, m := range e.Mismatches {
			fields = append(fields, m.Field)
		}
		msg += " [" + strings.Join(fields, ", ") + "]"
	}
	return msg
}

// NewExecutionPlanMismatchError builds the structured mismatch error from a
// non-matching comparison.
func NewExecutionPlanMismatchError(c PlanComparison) error {
	if c.Matches {
		return nil
	}
	e := &ExecutionPlanMismatchError{Mismatches: append([]PlanMismatch(nil), c.Mismatches...)}
	if len(e.Mismatches) > 0 {
		e.Field = e.Mismatches[0].Field
		e.Plan = e.Mismatches[0].Plan
		e.Manifest = e.Mismatches[0].Manifest
	}
	if e.Field == "" {
		e.Field = "plan"
	}
	return e
}

// PlanSideEffects is the plan's redacted side-effect control projection.
type PlanSideEffects struct {
	Egress     bool `json:"egress"`
	Downstream bool `json:"downstream"`
	LiveDedup  bool `json:"liveDedup"`
	Stats      bool `json:"stats"`
	Health     bool `json:"health"`
}

// ExecutionPlanSummary is the stable, redacted wire view of an execution
// plan exposed by explain and replay outputs. It derives from the persisted
// plan document; it never contains environment values or secret material.
type ExecutionPlanSummary struct {
	SchemaVersion    int             `json:"schemaVersion"`
	Hash             string          `json:"hash"`
	Mode             string          `json:"mode"`
	Pipeline         string          `json:"pipeline"`
	PipelineVersion  int             `json:"pipelineVersion"`
	SpecCommit       string          `json:"specCommit"`
	Image            string          `json:"image,omitempty"`
	ImageDigest      *string         `json:"imageDigest"`
	OutputBranch     string          `json:"outputBranch"`
	CachePolicy      string          `json:"cachePolicy"`
	CacheNamespace   string          `json:"cacheNamespace,omitempty"`
	SideEffects      PlanSideEffects `json:"sideEffects"`
	TransformHash    string          `json:"transformHash"`
	Bindings         []ManifestInput `json:"bindings"`
	ReplayOf         string          `json:"replayOf,omitempty"`
	ReplayOnlyDatums []string        `json:"replayOnlyDatums,omitempty"`
	BackfillID       string          `json:"backfillId,omitempty"`
}

// JobManifest is an alias for ReproducibilityManifest.
type JobManifest = ReproducibilityManifest

// GetJobManifest fetches the reproducibility manifest for a job id or for
// the job that produced an output commit.
func (c *Client) GetJobManifest(id string) (JobManifest, error) {
	var out JobManifest
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(id)+"/manifest", nil, &out)
}

// GetCommitManifest fetches the reproducibility manifest of the job that
// produced the named output commit.
func (c *Client) GetCommitManifest(commitID string) (JobManifest, error) {
	var out JobManifest
	return out, c.do("GET", "/api/v1/commits/"+url.PathEscape(commitID)+"/manifest", nil, &out)
}
