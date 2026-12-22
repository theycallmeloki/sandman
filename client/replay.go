package client

import (
	"fmt"
	"net/url"
)

// ReproduceSchemaVersion is the schema version of the exported
// reproducibility manifest document (sandman-q9y.3.2). Version 1 wraps the
// immutable per-job manifest together with the explicit list of fields the
// exporter could not observe. The schema is documented in
// docs/guides/reproduce-replay.md.
const ReproduceSchemaVersion = 1

// ReproduceManifest is the self-contained, versioned export produced by
// `sandman job reproduce <job-id> --export <file>`. It is inspection-only:
// building or exporting it never executes a job and never mutates the
// recorded manifest. MissingFields names every field required by schema v1
// that the source job did not record; the exporter reports them explicitly
// instead of inventing values.
type ReproduceManifest struct {
	SchemaVersion int                     `json:"schemaVersion"`
	ExportedAt    string                  `json:"exportedAt"`
	Manifest      ReproducibilityManifest `json:"manifest"`
	MissingFields []string                `json:"missingFields"`
}

// ReplayMode values recorded on a replay job and its manifest.
const (
	ReplayModeFull       = "full"
	ReplayModeFailedOnly = "failed-only"
)

// ReplayResult is the outcome of a replay request. A new job is created
// (linked to the original via ReplayOf) unless an identical replay job is
// already queued, running, or succeeded — in which case Deduplicated is
// true and the existing job's metadata is returned. Replayed, Skipped, and
// Unreplayable summarize the original execution's datums: in failed-only
// mode they report the items relaunched, the successful items left alone,
// and the items that could not be reconstructed.
type ReplayResult struct {
	JobID               string   `json:"jobId,omitempty"`
	Pipeline            string   `json:"pipeline,omitempty"`
	State               string   `json:"state,omitempty"`
	Reason              string   `json:"reason,omitempty"`
	ReplayOf            string   `json:"replayOf"`
	Mode                string   `json:"mode"`
	Deduplicated        bool     `json:"deduplicated"`
	OutputCommit        string   `json:"outputCommit,omitempty"`
	OutputBranch        string   `json:"outputBranch,omitempty"`
	Attempt             int      `json:"attempt,omitempty"`
	Replayed            int      `json:"replayed"`
	Skipped             int      `json:"skipped"`
	Unreplayable        int      `json:"unreplayable"`
	UnreplayableReasons []string `json:"unreplayableReasons,omitempty"`

	// Provenance and version selection evidence (schema additive; fields are
	// omitted when the source record cannot populate them).
	PipelineVersion int                   `json:"pipelineVersion,omitempty"`
	SpecCommit      string                `json:"specCommit,omitempty"`
	CachePolicy     string                `json:"cachePolicy,omitempty"`
	CacheReason     string                `json:"cacheReason,omitempty"`
	Executed        int                   `json:"executed,omitempty"`
	Carried         int                   `json:"carried,omitempty"`
	Identity        *ExecutionIdentity    `json:"identity,omitempty"`
	CarriedOutputs  []ReplayCarriedOutput `json:"carriedOutputs,omitempty"`
	SideEffects     *SideEffectPolicy     `json:"sideEffects,omitempty"`
	// Execution plan identity and comparison evidence (additive). The new
	// replay job's plan hash/summary records the frozen intent built from
	// the original job; PlanComparison verifies the original job's intended
	// plan against its recorded manifest evidence.
	ExecutionPlanHash string                `json:"executionPlanHash,omitempty"`
	ExecutionPlan     *ExecutionPlanSummary `json:"executionPlan,omitempty"`
	PlanComparison    *PlanComparison       `json:"planComparison,omitempty"`
}

// MissingReproduceFields returns the schema-v1 fields a manifest does not
// populate. The list is deterministic and sorted by field name; an
// explicitly empty input side is reported as a missing commit binding
// rather than silently treated as reproducible.
func MissingReproduceFields(m *ReproducibilityManifest) []string {
	var missing []string
	if m == nil {
		return []string{"manifest"}
	}
	add := func(cond bool, field string) {
		if cond {
			missing = append(missing, field)
		}
	}
	add(m.JobID == "", "jobId")
	add(m.Pipeline == "", "pipeline")
	add(m.PipelineVersion <= 0, "pipelineVersion")
	add(m.State == "", "state")
	add(len(m.Inputs) == 0, "inputs")
	if len(m.Inputs) > 0 {
		for i, in := range m.Inputs {
			add(in.Repo == "", fmt.Sprintf("inputs[%d].repo", i))
			add(in.Branch == "", fmt.Sprintf("inputs[%d].branch", i))
			add(in.Commit == "", fmt.Sprintf("inputs[%d].commit", i))
		}
	}
	add(m.Image == "", "image")
	add(m.ImageDigest == nil || *m.ImageDigest == "", "imageDigest")
	add(m.Worker.Identity == "", "worker.identity")
	add(m.Transform.Hash == "", "transform.hash")
	add(len(m.Attempts) == 0, "attempts")
	add(m.OutputCommit == "", "outputCommit")
	add(m.Timestamps.Finished == "", "timestamps.finished")
	return missing
}

// GetJobReproduce fetches the versioned reproduce export for a job id or
// the job that produced an output commit. It is read-only.
func (c *Client) GetJobReproduce(id string) (ReproduceManifest, error) {
	var out ReproduceManifest
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(id)+"/reproduce", nil, &out)
}

// ReplayJob requests a replay of a job. With failedOnly false every datum
// is re-executed from the recorded immutable bindings, pipeline version,
// and image digest. With failedOnly true only the original execution's
// failed datums are relaunched; successful items are skipped and the
// result reports replayed, skipped, and unreplayable counts. The replay
// creates a new job linked to the original and publishes to a linked
// replay branch so old outputs are never overwritten.
func (c *Client) ReplayJob(id string, failedOnly bool) (ReplayResult, error) {
	var out ReplayResult
	body := map[string]any{"failedOnly": failedOnly}
	return out, c.do("POST", "/api/v1/jobs/"+url.PathEscape(id)+"/replay", body, &out)
}
