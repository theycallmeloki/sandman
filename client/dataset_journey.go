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
	// Snapshot is an optional previously captured findings snapshot
	// (hex digest). When provided, the server reports whether the pinned
	// findings still match it without rejecting the request.
	Snapshot string
	// DestinationCommit is the optional expected destination branch head at
	// investigation capture time; when provided, the live destination
	// observation reports movement relative to this pinned commit.
	DestinationCommit string
}

// DatasetJourneyDestination is the resolved destination branch identity.
type DatasetJourneyDestination struct {
	Repo   string `json:"repo"`
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// DatasetJourneyRequest preserves the caller's requested display metadata
// (repo, ref, optional base and destination) and requested focus (optional job
// and pipeline) separate from resolved commit snapshots and resolved focus.
type DatasetJourneyRequest struct {
	Repo        string `json:"repo"`
	Ref         string `json:"ref"`
	Base        string `json:"base,omitempty"`
	Destination string `json:"destination,omitempty"`
	Job         string `json:"job,omitempty"`
	Pipeline    string `json:"pipeline,omitempty"`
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

// Base relationship vocabulary. Parent is a verified immediate-parent
// relationship; ComparisonBase is any non-parent base (newer, older, or other
// branch); None means no base resolved. Labels are the only human-facing
// wording and never imply chronology from argument order.
const (
	DatasetJourneyBaseRelationshipParent         = "parent"
	DatasetJourneyBaseRelationshipComparisonBase = "comparison_base"
	DatasetJourneyBaseRelationshipNone           = "none"

	DatasetJourneyBaseRelationshipLabelParent         = "Parent revision"
	DatasetJourneyBaseRelationshipLabelComparisonBase = "Comparison base"
)

// DatasetJourneyBaseRelationship is the explicit revision relationship model
// used across the summary, incident summary, CLI, and dashboard: a verified
// immediate parent is labelled Parent revision; any other explicit or
// resolved base is labelled Comparison base.
type DatasetJourneyBaseRelationship struct {
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Source string `json:"source"`
	Repo   string `json:"repo,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// DatasetJourneyFocus names the resolved focus selection: the selected stage
// and the resolved related job/pipeline. Requested job/pipeline metadata is
// preserved separately in DatasetJourneyRequest so inconsistent caller focus
// can never enter shared links. Available is false when the selected producer
// job record is unavailable; Historical marks a relationship proven from
// durable producer disposition/provenance evidence rather than a live job
// record, and UnavailableReason explains the explicit limitation.
type DatasetJourneyFocus struct {
	Stage             string `json:"stage"`
	JobID             string `json:"jobId,omitempty"`
	Pipeline          string `json:"pipeline,omitempty"`
	Available         bool   `json:"available"`
	Historical        bool   `json:"historical,omitempty"`
	UnavailableReason string `json:"unavailableReason,omitempty"`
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

// DatasetJourneySummaryWhy is one authoritative stage reason surfaced in the
// concise investigation summary. Stage names the journey stage; Code/Message
// are copied verbatim from the stage evidence.
type DatasetJourneySummaryWhy struct {
	Stage    string `json:"stage"`
	Code     string `json:"code"`
	Blocking bool   `json:"blocking"`
	Message  string `json:"message"`
}

// DatasetJourneySummaryDataChanged summarizes the authoritative comparison
// change counts and resolved base commit. Available is false when no base was
// resolved or comparison evidence is incomplete; Message explains why.
type DatasetJourneySummaryDataChanged struct {
	Available        bool   `json:"available"`
	BaseCommit       string `json:"baseCommit,omitempty"`
	BaseRelationship string `json:"baseRelationship,omitempty"`
	BaseLabel        string `json:"baseLabel,omitempty"`
	ChangedFiles     int64  `json:"changedFiles"`
	Files            int64  `json:"files"`
	Bytes            int64  `json:"bytes"`
	Message          string `json:"message"`
}

// DatasetJourneySummaryTrust summarizes completeness and quality evidence
// without re-deriving either: statuses and counts come from the journey's own
// stages and rollup.
type DatasetJourneySummaryTrust struct {
	Complete       bool   `json:"complete"`
	Truncated      bool   `json:"truncated"`
	Gaps           int    `json:"gaps"`
	QualityStatus  string `json:"qualityStatus"`
	QualityOutcome string `json:"qualityOutcome,omitempty"`
	Message        string `json:"message"`
}

// DatasetJourneySummaryNextStep is one evidence-backed follow-up navigation
// target derived from existing stage links or evidence. Rel is a stable
// identifier; Href is either a console hash route or a read-only API target.
type DatasetJourneySummaryNextStep struct {
	Rel   string `json:"rel"`
	Label string `json:"label"`
	Href  string `json:"href"`
	Mode  string `json:"mode,omitempty"`
	Stage string `json:"stage"`
	Kind  string `json:"kind"`
}

// Three-question presentation vocabulary. Execution outcome answers whether
// the producing execution succeeded; promotion eligibility answers whether
// the revision may be promoted under the current destination policy; evidence
// completeness answers whether optional/required evidence is present. They
// are kept separate so a successful execution with incomplete evidence is
// never presented as a failure or as complete.
const (
	DatasetJourneyExecutionSucceeded     = "succeeded"
	DatasetJourneyExecutionFailed        = "failed"
	DatasetJourneyExecutionInProgress    = "in_progress"
	DatasetJourneyExecutionUnknown       = "unknown"
	DatasetJourneyExecutionNotApplicable = "not_applicable"

	DatasetJourneyPromotionEligible = "eligible"
	DatasetJourneyPromotionBlocked  = "blocked"
	DatasetJourneyPromotionUnknown  = "unknown"

	DatasetJourneyEvidenceComplete   = "complete"
	DatasetJourneyEvidenceIncomplete = "incomplete"
)

// DatasetJourneySummaryExecution is the execution outcome answer derived from
// the authoritative producing-job stage. Reasons and gaps are copied verbatim.
type DatasetJourneySummaryExecution struct {
	Status        string                 `json:"status"`
	Succeeded     bool                   `json:"succeeded"`
	Message       string                 `json:"message"`
	Stage         string                 `json:"stage"`
	Producers     int64                  `json:"producers"`
	SucceededJobs int64                  `json:"succeededJobs"`
	FailedJobs    int64                  `json:"failedJobs"`
	Reasons       []DatasetJourneyReason `json:"reasons"`
	Gaps          []DatasetGap           `json:"gaps"`
}

// DatasetJourneySummaryPromotion is the promotion eligibility answer under
// the current destination policy, derived from the promotion stage.
type DatasetJourneySummaryPromotion struct {
	Status      string                 `json:"status"`
	Destination string                 `json:"destination,omitempty"`
	Message     string                 `json:"message"`
	Stage       string                 `json:"stage"`
	Blocking    int64                  `json:"blocking"`
	Warnings    int64                  `json:"warnings"`
	Reasons     []DatasetJourneyReason `json:"reasons"`
	Gaps        []DatasetGap           `json:"gaps"`
}

// DatasetJourneySummaryEvidenceItem is one explicit missing, unknown, or
// truncated evidence item (for example quality policy not configured or cost
// estimate unavailable). Items are never fabricated and unavailable evidence
// is always named.
type DatasetJourneySummaryEvidenceItem struct {
	Code    string `json:"code"`
	Label   string `json:"label"`
	Message string `json:"message,omitempty"`
	Stage   string `json:"stage,omitempty"`
}

// DatasetJourneySummaryEvidence is the evidence completeness answer derived
// from the quality/comparison evidence and the journey gap/truncation rollup.
type DatasetJourneySummaryEvidence struct {
	Status                  string                              `json:"status"`
	Complete                bool                                `json:"complete"`
	Truncated               bool                                `json:"truncated"`
	Gaps                    int                                 `json:"gaps"`
	QualityStatus           string                              `json:"qualityStatus"`
	QualityPolicyConfigured bool                                `json:"qualityPolicyConfigured"`
	CostAvailable           bool                                `json:"costAvailable"`
	Message                 string                              `json:"message"`
	Items                   []DatasetJourneySummaryEvidenceItem `json:"items"`
}

// DatasetJourneySummary is the additive concise summary rendered at the top of
// human investigation output. Every field is derived from the assembled
// journey stages and authoritative assessments; it never replaces or alters
// the detailed stages or JSON contract.
type DatasetJourneySummary struct {
	Headline     string                           `json:"headline"`
	Outcome      string                           `json:"outcome"`
	WhatHappened string                           `json:"whatHappened"`
	Why          []DatasetJourneySummaryWhy       `json:"why"`
	DataChanged  DatasetJourneySummaryDataChanged `json:"dataChanged"`
	Trust        DatasetJourneySummaryTrust       `json:"trust"`
	NextSteps    []DatasetJourneySummaryNextStep  `json:"nextSteps"`
	Execution    DatasetJourneySummaryExecution   `json:"execution"`
	Promotion    DatasetJourneySummaryPromotion   `json:"promotion"`
	Evidence     DatasetJourneySummaryEvidence    `json:"evidence"`
}

// DatasetJourneyIncidentSummary is the copyable plain-text incident
// investigation summary plus its structured fields, derived only from the
// authoritative summary, pinned reproducible identity, and evidence
// classification. No external service or persistent entity is involved.
// CauseKind classifies the incident cause: a demonstrated execution or quality
// failure, a blocked promotion explanation, an unknown execution (missing
// history), or none (manual/successful execution with no blocking cause).
// Evidence limitations are kept separate from the cause.
const (
	DatasetJourneyCauseExecutionFailed  = "execution_failed"
	DatasetJourneyCauseQualityFailed    = "quality_failed"
	DatasetJourneyCausePromotionBlocked = "promotion_blocked"
	DatasetJourneyCauseBlocked          = "blocked"
	DatasetJourneyCauseUnknown          = "unknown"
	DatasetJourneyCauseNone             = "none"
)

type DatasetJourneyIncidentSummary struct {
	Dataset              string   `json:"dataset"`
	Execution            string   `json:"execution"`
	CauseKind            string   `json:"causeKind"`
	Cause                string   `json:"cause"`
	Limitations          []string `json:"limitations"`
	Output               string   `json:"output"`
	Promotion            string   `json:"promotion"`
	BaseRelationship     string   `json:"baseRelationship"`
	BaseLabel            string   `json:"baseLabel"`
	Base                 string   `json:"base"`
	Evidence             string   `json:"evidence"`
	InvestigationLink    string   `json:"investigationLink"`
	InvestigationCommand string   `json:"investigationCommand,omitempty"`
	SnapshotAvailable    bool     `json:"snapshotAvailable"`
	SnapshotStatus       string   `json:"snapshotStatus"`
	FindingsSnapshot     string   `json:"findingsSnapshot,omitempty"`
	Text                 string   `json:"text"`
}

// DatasetJourneyReproducible identifies the pinned reproduction of an
// investigation: immutable subject/base commits, focused job/pipeline, limit
// bounds, findings snapshot digest, deterministic hash route and CLI command.
// LiveDestination is a mutable branch-head observation kept explicitly apart
// from the pinned findings snapshot; SnapshotMatch is present only when the
// request supplied a snapshot to verify.
type DatasetJourneyReproducible struct {
	SubjectCommit        string                         `json:"subjectCommit"`
	Repo                 string                         `json:"repo"`
	ComparisonBaseCommit string                         `json:"comparisonBaseCommit,omitempty"`
	JobID                string                         `json:"jobId,omitempty"`
	Pipeline             string                         `json:"pipeline,omitempty"`
	Destination          string                         `json:"destination,omitempty"`
	DestinationCommit    string                         `json:"destinationCommit,omitempty"`
	Limits               map[string]int                 `json:"limits,omitempty"`
	FindingsSnapshot     string                         `json:"findingsSnapshot"`
	Route                string                         `json:"route"`
	CLICommand           string                         `json:"cliCommand"`
	LiveDestination      *DatasetJourneyHeadObservation `json:"liveDestination,omitempty"`
	RequestedSnapshot    string                         `json:"requestedSnapshot,omitempty"`
	SnapshotMatch        *bool                          `json:"snapshotMatch,omitempty"`
}

// DatasetJourneyFieldSemantics is one matching profiled column carrying bound
// contract field semantic metadata. Path, Column, and the values inside
// Semantics are untrusted display/agent context (never policy or executable
// instructions) and are escaped as JSON; entries are emitted only for columns
// whose bound contract field declares ai_context or extended_metadata.
type DatasetJourneyFieldSemantics struct {
	Path      string                         `json:"path"`
	Column    string                         `json:"column"`
	Contract  *ContractRef                   `json:"contract,omitempty"`
	Semantics *DatasetProfileColumnSemantics `json:"semantics"`
}

// DatasetJourney is the top-level deterministic investigation document.
type DatasetJourney struct {
	SchemaVersion    int                             `json:"schemaVersion"`
	Requested        *DatasetJourneyRequest          `json:"requested,omitempty"`
	Subject          DatasetRevisionRef              `json:"subject"`
	Base             *DatasetRevisionRef             `json:"base"`
	BaseRelationship *DatasetJourneyBaseRelationship `json:"baseRelationship,omitempty"`
	Destination      *DatasetJourneyDestination      `json:"destination"`
	Observed         *DatasetJourneyObserved         `json:"observed,omitempty"`
	Navigation       *DatasetJourneyNavigation       `json:"navigation,omitempty"`
	Focus            DatasetJourneyFocus             `json:"focus"`
	Summary          *DatasetJourneySummary          `json:"summary,omitempty"`
	Reproducible     *DatasetJourneyReproducible     `json:"reproducible,omitempty"`
	IncidentSummary  *DatasetJourneyIncidentSummary  `json:"incidentSummary,omitempty"`
	FieldSemantics   []DatasetJourneyFieldSemantics  `json:"fieldSemantics,omitempty"`
	Stages           []DatasetJourneyStage           `json:"stages"`
	Gaps             []DatasetGap                    `json:"gaps"`
	Truncated        bool                            `json:"truncated"`
	Complete         bool                            `json:"complete"`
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
	if q.Snapshot != "" {
		v.Set("snapshot", q.Snapshot)
	}
	if q.DestinationCommit != "" {
		v.Set("destinationCommit", q.DestinationCommit)
	}
	var out DatasetJourney
	err := c.do("GET", "/api/v1/datasets/journey?"+v.Encode(), nil, &out)
	return out, err
}
