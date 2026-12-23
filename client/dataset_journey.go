package client

// Dataset investigation journey wire contract (schema version 1). A journey
// is one deterministic, read-only document over a resolved dataset revision
// that connects the fixed nine investigation stages (dataset, revision, job,
// inputs, pipeline, quality, comparison, promotion, recovery_rollback).
// Every stage carries an explicit closed status, counts, structured reasons,
// gaps, evidence targets, and console links. Missing or bounded evidence is
// never converted into a fabricated "ok". See
// docs/reference/dataset-page-api.md for the field contract.

import (
	"net/url"
	"strconv"
)

// DatasetJourneySchemaVersion is the schema version of the investigation
// journey document returned by GET /api/v1/datasets/journey.
const DatasetJourneySchemaVersion = 1

// Closed journey stage status vocabulary (precedence blocked > unknown >
// not_applicable > attention > ok).
const (
	DatasetJourneyStatusBlocked       = "blocked"
	DatasetJourneyStatusUnknown       = "unknown"
	DatasetJourneyStatusNotApplicable = "not_applicable"
	DatasetJourneyStatusAttention     = "attention"
	DatasetJourneyStatusOK            = "ok"
)

// Fixed journey stage keys and order.
const (
	DatasetJourneyStageDataset          = "dataset"
	DatasetJourneyStageRevision         = "revision"
	DatasetJourneyStageJob              = "job"
	DatasetJourneyStageInputs           = "inputs"
	DatasetJourneyStagePipeline         = "pipeline"
	DatasetJourneyStageQuality          = "quality"
	DatasetJourneyStageComparison       = "comparison"
	DatasetJourneyStagePromotion        = "promotion"
	DatasetJourneyStageRecoveryRollback = "recovery_rollback"
)

// DatasetJourneyQuery selects the revision, optional base and destination,
// focus job/pipeline, and bounds for GET /api/v1/datasets/journey. A zero
// bound omits the parameter so the server default applies.
type DatasetJourneyQuery struct {
	Repo             string
	Ref              string
	Base             string
	Destination      string
	Job              string
	Pipeline         string
	JobsLimit        int
	EvaluationsLimit int
	MaxFiles         int
	MaxRows          int
	MaxBytes         int
}

// DatasetJourneyDestination is the resolved destination branch identity.
type DatasetJourneyDestination struct {
	Repo   string `json:"repo"`
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// DatasetJourneyFocus names the selected stage and optional related job or
// pipeline the caller focused.
type DatasetJourneyFocus struct {
	Stage    string `json:"stage"`
	JobID    string `json:"jobId,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
}

// DatasetJourneyReason is one structured stage reason.
type DatasetJourneyReason struct {
	Code     string `json:"code"`
	Blocking bool   `json:"blocking"`
	Message  string `json:"message"`
}

// DatasetJourneyEvidence is one stable read-only evidence reference.
type DatasetJourneyEvidence struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Target string `json:"target"`
}

// DatasetJourneyLink is one console hash route navigation target.
type DatasetJourneyLink struct {
	Rel   string `json:"rel"`
	Label string `json:"label"`
	Href  string `json:"href"`
}

// DatasetJourneyStage is one of the fixed nine journey stages. Counts is
// always an object (never null); Reasons, Gaps, Evidence, and Links are
// always arrays sorted deterministically.
type DatasetJourneyStage struct {
	Key       string                   `json:"key"`
	Order     int                      `json:"order"`
	Label     string                   `json:"label"`
	Status    string                   `json:"status"`
	Summary   string                   `json:"summary"`
	Counts    map[string]int64         `json:"counts"`
	Reasons   []DatasetJourneyReason   `json:"reasons"`
	Gaps      []DatasetGap             `json:"gaps"`
	Evidence  []DatasetJourneyEvidence `json:"evidence"`
	Links     []DatasetJourneyLink     `json:"links"`
	Truncated bool                     `json:"truncated"`
}

// DatasetJourney is the top-level deterministic investigation document.
type DatasetJourney struct {
	SchemaVersion int                        `json:"schemaVersion"`
	Subject       DatasetRevisionRef         `json:"subject"`
	Base          *DatasetRevisionRef        `json:"base"`
	Destination   *DatasetJourneyDestination `json:"destination"`
	Focus         DatasetJourneyFocus        `json:"focus"`
	Stages        []DatasetJourneyStage      `json:"stages"`
	Gaps          []DatasetGap               `json:"gaps"`
	Truncated     bool                       `json:"truncated"`
	Complete      bool                       `json:"complete"`
}

// DatasetJourney requests GET /api/v1/datasets/journey.
func (c *Client) DatasetJourney(q DatasetJourneyQuery) (DatasetJourney, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.Base != "" {
		v.Set("base", q.Base)
	}
	if q.Destination != "" {
		v.Set("destination", q.Destination)
	}
	if q.Job != "" {
		v.Set("job", q.Job)
	}
	if q.Pipeline != "" {
		v.Set("pipeline", q.Pipeline)
	}
	if q.JobsLimit > 0 {
		v.Set("jobsLimit", strconv.Itoa(q.JobsLimit))
	}
	if q.EvaluationsLimit > 0 {
		v.Set("evaluationsLimit", strconv.Itoa(q.EvaluationsLimit))
	}
	if q.MaxFiles > 0 {
		v.Set("maxFiles", strconv.Itoa(q.MaxFiles))
	}
	if q.MaxRows > 0 {
		v.Set("maxRows", strconv.Itoa(q.MaxRows))
	}
	if q.MaxBytes > 0 {
		v.Set("maxBytes", strconv.Itoa(q.MaxBytes))
	}
	var out DatasetJourney
	err := c.do("GET", "/api/v1/datasets/journey?"+v.Encode(), nil, &out)
	return out, err
}
