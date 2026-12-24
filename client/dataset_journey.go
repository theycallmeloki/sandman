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

// Navigation link modes. Snapshot links are pinned to immutable resolved
// commits and remain valid after a branch advances; live links intentionally
// follow a mutable branch ref and are always explicitly labelled.
const (
	DatasetJourneyLinkModeSnapshot = "snapshot"
	DatasetJourneyLinkModeLive     = "live"
)

// DatasetJourneyNavigation is the explicit navigation identity model shared by
// snapshot actions and explicitly labelled live-branch actions. RequestedRef is
// the caller-facing ref exactly as requested, SubjectCommit is the immutable
// resolved revision the investigation facts are pinned to, CurrentHead is the
// separately observed current head of that branch, ComparisonBaseCommit pins
// the comparison base, and PromotionDestination* names the destination ref with
// both its plan snapshot commit and its separately observed current head.
type DatasetJourneyNavigation struct {
	RequestedRepo                     string `json:"requestedRepo"`
	RequestedRef                      string `json:"requestedRef"`
	RequestedBase                     string `json:"requestedBase,omitempty"`
	RequestedDestination              string `json:"requestedDestination,omitempty"`
	SubjectRef                        string `json:"subjectRef"`
	SubjectCommit                     string `json:"subjectCommit"`
	CurrentBranch                     string `json:"currentBranch,omitempty"`
	CurrentHead                       string `json:"currentHead,omitempty"`
	CurrentHeadAvailable              bool   `json:"currentHeadAvailable"`
	ComparisonBaseRef                 string `json:"comparisonBaseRef,omitempty"`
	ComparisonBaseCommit              string `json:"comparisonBaseCommit,omitempty"`
	PromotionDestination              string `json:"promotionDestination,omitempty"`
	PromotionDestinationCommit        string `json:"promotionDestinationCommit,omitempty"`
	PromotionDestinationHead          string `json:"promotionDestinationHead,omitempty"`
	PromotionDestinationHeadAvailable bool   `json:"promotionDestinationHeadAvailable"`
}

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

// DatasetJourneyRequest preserves the caller's requested display metadata
// (repo, ref, optional base and destination) separate from resolved commit
// snapshots.
type DatasetJourneyRequest struct {
	Repo        string `json:"repo"`
	Ref         string `json:"ref"`
	Base        string `json:"base,omitempty"`
	Destination string `json:"destination,omitempty"`
}

// DatasetJourneyHeadObservation is a mutable branch-head observation kept
// separate from immutable resolved revision facts. Commit is the observed
// head (empty when the branch ref is missing); SnapshotCommit is the resolved
// commit the request is pinned to; Moved is true when the observed head
// differs from the snapshot; ChangedDuringRequest is true when the observed
// head changed between resolution boundaries during the request.
type DatasetJourneyHeadObservation struct {
	Repo                 string `json:"repo"`
	Branch               string `json:"branch"`
	Commit               string `json:"commit,omitempty"`
	SnapshotCommit       string `json:"snapshotCommit,omitempty"`
	Available            bool   `json:"available"`
	Moved                bool   `json:"moved"`
	ChangedDuringRequest bool   `json:"changedDuringRequest"`
}

// DatasetJourneyObserved separates mutable current-head observations from
// the immutable subject/base snapshot of the investigation.
type DatasetJourneyObserved struct {
	SubjectHead     *DatasetJourneyHeadObservation `json:"subjectHead,omitempty"`
	DestinationHead *DatasetJourneyHeadObservation `json:"destinationHead,omitempty"`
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

// DatasetJourneyLink is one console hash route navigation target. Mode is
// "snapshot" for commit-pinned links (Commit is the immutable target commit)
// and "live" for explicitly labelled mutable-branch navigation.
type DatasetJourneyLink struct {
	Rel    string `json:"rel"`
	Label  string `json:"label"`
	Href   string `json:"href"`
	Mode   string `json:"mode,omitempty"`
	Commit string `json:"commit,omitempty"`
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
	Requested     *DatasetJourneyRequest     `json:"requested,omitempty"`
	Subject       DatasetRevisionRef         `json:"subject"`
	Base          *DatasetRevisionRef        `json:"base"`
	Destination   *DatasetJourneyDestination `json:"destination"`
	Observed      *DatasetJourneyObserved    `json:"observed,omitempty"`
	Navigation    *DatasetJourneyNavigation  `json:"navigation,omitempty"`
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
