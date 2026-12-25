package client

// Unified revision comparison wire contract (schema version 1). A comparison
// is a deterministic, read-only document over one (base, head) resolved
// revision pair answering file changes, input causes, pipeline identity,
// schema changes, quality deltas, cost differences, promotion suitability,
// and downstream impact. Every answer carries explicit status, reasons,
// pinned evidence targets, gaps, and truncation/completeness flags; missing
// evidence is never converted into a fabricated pass or zero cost. See
// docs/reference/revision-comparison-contracts.md for the field contract.

import (
	"net/url"
	"strconv"
)

// RevisionComparisonSchemaVersion is the schema version of the unified
// revision comparison document returned by GET /api/v1/datasets/compare.
const RevisionComparisonSchemaVersion = 1

// Closed comparison answer status values.
const (
	RevisionComparisonStatusChanged       = "changed"
	RevisionComparisonStatusUnchanged     = "unchanged"
	RevisionComparisonStatusUnknown       = "unknown"
	RevisionComparisonStatusNotApplicable = "not_applicable"
	RevisionComparisonStatusEligible      = "eligible"
	RevisionComparisonStatusBlocked       = "blocked"
	RevisionComparisonStatusAffected      = "affected"
	RevisionComparisonStatusNone          = "none"
)

// RevisionComparisonQuery selects the head revision, optional base and
// destination, bounds, and shared cost assumptions for
// GET /api/v1/datasets/compare. A zero bound omits the parameter so the
// server default applies. One assumption object applies to both sides.
type RevisionComparisonQuery struct {
	Repo        string
	Ref         string
	Base        string
	Destination string
	JobsLimit   int
	MaxFiles    int
	MaxRows     int
	MaxBytes    int
	Assumptions CostAssumptionsInput
	// Optional bounded keyed CSV record comparison for one explicit path
	// and key column; omitted fields leave the comparison JSON unchanged.
	RecordPath       string
	RecordKey        string
	RecordMaxRows    int
	RecordMaxBytes   int
	RecordMaxChanges int
}

// RevisionComparisonBounds echoes the effective bounds used by one comparison.
type RevisionComparisonBounds struct {
	JobsLimit int `json:"jobsLimit"`
	MaxFiles  int `json:"maxFiles"`
	MaxRows   int `json:"maxRows"`
	MaxBytes  int `json:"maxBytes"`
}

// RevisionComparisonReason is one sorted, deduplicated structured reason.
type RevisionComparisonReason struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// RevisionComparisonEvidence is one stable read-only evidence reference. Kind
// is one of the closed documented set (diff, changed-files, lineage, trace,
// provenance, profile, quality, contract-evaluation, impact, consumers,
// promotion-plan, job, job-quality, manifest, usage, cost-estimate). ID is a
// pinned immutable identifier and Target is a relative API path with
// deterministic query encoding.
type RevisionComparisonEvidence struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Target string `json:"target"`
}

// RevisionComparisonAnswer is embedded as the common envelope of every
// comparison answer. Complete is true only when Gaps is empty and Truncated
// is false for this answer.
type RevisionComparisonAnswer struct {
	Status    string                       `json:"status"`
	Reasons   []RevisionComparisonReason   `json:"reasons"`
	Evidence  []RevisionComparisonEvidence `json:"evidence"`
	Gaps      []DatasetGap                 `json:"gaps"`
	Truncated bool                         `json:"truncated"`
	Complete  bool                         `json:"complete"`
}

// RevisionComparisonAssessment carries the base/head revision-level
// assessment summaries using the existing AssessmentSummary vocabulary.
type RevisionComparisonAssessment struct {
	Base *AssessmentSummary `json:"base"`
	Head *AssessmentSummary `json:"head"`
}

// RevisionComparison is the top-level deterministic unified comparison
// document. Base is explicit JSON null when no base was resolved.
type RevisionComparison struct {
	SchemaVersion int                          `json:"schemaVersion"`
	Base          *DatasetRevisionRef          `json:"base"`
	Head          DatasetRevisionRef           `json:"head"`
	BaseSource    string                       `json:"baseSource"`
	Bounds        RevisionComparisonBounds     `json:"bounds"`
	Assessment    RevisionComparisonAssessment `json:"assessment"`
	Answers       RevisionComparisonAnswers    `json:"answers"`
	Gaps          []DatasetGap                 `json:"gaps"`
	Truncated     bool                         `json:"truncated"`
	Complete      bool                         `json:"complete"`
}

// RevisionComparisonAnswers holds the eight named answers in fixed order.
type RevisionComparisonAnswers struct {
	WhatChanged RevisionComparisonWhatChanged `json:"whatChanged"`
	Inputs      RevisionComparisonInputs      `json:"inputs"`
	Pipeline    RevisionComparisonPipeline    `json:"pipeline"`
	Schema      RevisionComparisonSchema      `json:"schema"`
	Quality     RevisionComparisonQuality     `json:"quality"`
	Cost        RevisionComparisonCost        `json:"cost"`
	Promotion   RevisionComparisonPromotion   `json:"promotion"`
	Downstream  RevisionComparisonDownstream  `json:"downstream"`
}

// ---- Q1 whatChanged ----

// RevisionComparisonWhatChanged reuses the existing diff summary derivation.
// Rename detection is always "none"; the full paginated change list remains
// on GET /api/v1/datasets/diff.
type RevisionComparisonWhatChanged struct {
	RevisionComparisonAnswer
	RenameDetection string             `json:"renameDetection"`
	Summary         DatasetDiffSummary `json:"summary"`
	// RecordDiff is present only when the caller explicitly requested a
	// keyed CSV record comparison with recordPath and recordKey.
	RecordDiff *RecordDiff `json:"recordDiff,omitempty"`
}

// ---- Q2 inputs ----

// RevisionComparisonCommitment is one frozen input binding or connector
// source commitment projected from the reverse provenance index.
type RevisionComparisonCommitment struct {
	Kind                   string `json:"kind"`
	Path                   []int  `json:"path"`
	Key                    string `json:"key,omitempty"`
	Name                   string `json:"name,omitempty"`
	Repo                   string `json:"repo,omitempty"`
	Branch                 string `json:"branch,omitempty"`
	Commit                 string `json:"commit,omitempty"`
	Connector              string `json:"connector,omitempty"`
	Version                string `json:"version,omitempty"`
	SpecHash               string `json:"specHash,omitempty"`
	SourceIdentityHash     string `json:"sourceIdentityHash,omitempty"`
	RunID                  string `json:"runId,omitempty"`
	ManifestDigest         string `json:"manifestDigest,omitempty"`
	BeforeCheckpointDigest string `json:"beforeCheckpointDigest,omitempty"`
	AfterCheckpointDigest  string `json:"afterCheckpointDigest,omitempty"`
}

// RevisionComparisonProducer is the input-cause projection of one producer.
// Origin is "job" or "connector".
type RevisionComparisonProducer struct {
	Origin             string                         `json:"origin"`
	JobID              string                         `json:"jobId,omitempty"`
	Pipeline           string                         `json:"pipeline,omitempty"`
	PipelineVersion    int                            `json:"pipelineVersion,omitempty"`
	PipelineVersionRef string                         `json:"pipelineVersionRef,omitempty"`
	SpecCommit         string                         `json:"specCommit,omitempty"`
	OutputCommit       string                         `json:"outputCommit,omitempty"`
	State              string                         `json:"state,omitempty"`
	ManifestID         string                         `json:"manifestId,omitempty"`
	ManifestAvailable  bool                           `json:"manifestAvailable"`
	SourceCommitments  []RevisionComparisonCommitment `json:"sourceCommitments"`
	InputCommits       []string                       `json:"inputCommits"`
}

// RevisionComparisonInputSide is one side's input-cause facts.
type RevisionComparisonInputSide struct {
	Producers    []RevisionComparisonProducer `json:"producers"`
	InputCommits []string                     `json:"inputCommits"`
}

// RevisionComparisonInputChange is one aligned input binding change. Change
// is added, removed, changed, or unchanged. Kind "producer" reports a
// producer row added or removed with no binding payload.
type RevisionComparisonInputChange struct {
	Pipeline      string                        `json:"pipeline,omitempty"`
	Kind          string                        `json:"kind,omitempty"`
	Path          []int                         `json:"path"`
	Key           string                        `json:"key,omitempty"`
	Name          string                        `json:"name,omitempty"`
	Repo          string                        `json:"repo,omitempty"`
	Branch        string                        `json:"branch,omitempty"`
	Connector     string                        `json:"connector,omitempty"`
	Change        string                        `json:"change"`
	ChangedFields []string                      `json:"changedFields"`
	Base          *RevisionComparisonCommitment `json:"base,omitempty"`
	Head          *RevisionComparisonCommitment `json:"head,omitempty"`
}

// RevisionComparisonCommitChange is one input-commit set difference.
type RevisionComparisonCommitChange struct {
	Commit string `json:"commit"`
	Change string `json:"change"`
}

// RevisionComparisonInputs answers which inputs changed (Q2).
type RevisionComparisonInputs struct {
	RevisionComparisonAnswer
	Base           *RevisionComparisonInputSide     `json:"base"`
	Head           RevisionComparisonInputSide      `json:"head"`
	Changes        []RevisionComparisonInputChange  `json:"changes"`
	ChangedCommits []RevisionComparisonCommitChange `json:"changedCommits"`
	MissingCommits []string                         `json:"missingCommits"`
}

// ---- Q3 pipeline ----

// RevisionComparisonPipelineProducer projects one producer's pipeline
// definition/version identity for a revision.
type RevisionComparisonPipelineProducer struct {
	Origin                   string   `json:"origin"`
	JobID                    string   `json:"jobId,omitempty"`
	Pipeline                 string   `json:"pipeline,omitempty"`
	PipelineVersion          int      `json:"pipelineVersion,omitempty"`
	PipelineVersionRef       string   `json:"pipelineVersionRef,omitempty"`
	SpecCommit               string   `json:"specCommit,omitempty"`
	OutputCommit             string   `json:"outputCommit,omitempty"`
	PipelineVersionAvailable bool     `json:"pipelineVersionAvailable"`
	PipelineVersionDigest    string   `json:"pipelineVersionDigest,omitempty"`
	ExecutionPlanHash        string   `json:"executionPlanHash,omitempty"`
	ExecutionPlanAvailable   bool     `json:"executionPlanAvailable"`
	ExecutionPlanMode        string   `json:"executionPlanMode,omitempty"`
	ExecutionIdentityKey     string   `json:"executionIdentityKey,omitempty"`
	Image                    string   `json:"image,omitempty"`
	ImageDigest              string   `json:"imageDigest,omitempty"`
	ManifestID               string   `json:"manifestId,omitempty"`
	ManifestAvailable        bool     `json:"manifestAvailable"`
	ManifestDigest           string   `json:"manifestDigest,omitempty"`
	TransformHash            string   `json:"transformHash,omitempty"`
	Worker                   string   `json:"worker,omitempty"`
	WorkerKind               string   `json:"workerKind,omitempty"`
	WorkerLabels             []string `json:"workerLabels"`
}

// RevisionComparisonPipelineSide is one side's pipeline identity rows.
type RevisionComparisonPipelineSide struct {
	Producers []RevisionComparisonPipelineProducer `json:"producers"`
}

// RevisionComparisonPipelineField is one fixed field comparison.
type RevisionComparisonPipelineField struct {
	Field   string `json:"field"`
	Base    string `json:"base"`
	Head    string `json:"head"`
	Changed bool   `json:"changed"`
}

// RevisionComparisonPipelineChange compares one aligned producer identity.
type RevisionComparisonPipelineChange struct {
	Origin        string                              `json:"origin,omitempty"`
	Pipeline      string                              `json:"pipeline,omitempty"`
	Change        string                              `json:"change"`
	ChangedFields []string                            `json:"changedFields"`
	Fields        []RevisionComparisonPipelineField   `json:"fields"`
	Base          *RevisionComparisonPipelineProducer `json:"base,omitempty"`
	Head          *RevisionComparisonPipelineProducer `json:"head,omitempty"`
}

// RevisionComparisonPipeline answers pipeline definition/version comparison
// (Q3).
type RevisionComparisonPipeline struct {
	RevisionComparisonAnswer
	Base    *RevisionComparisonPipelineSide    `json:"base"`
	Head    RevisionComparisonPipelineSide     `json:"head"`
	Changes []RevisionComparisonPipelineChange `json:"changes"`
}

// ---- Q4 schema ----

// RevisionComparisonProfileSummary is the per-side bounded profile summary.
type RevisionComparisonProfileSummary struct {
	TotalFiles    int    `json:"totalFiles"`
	TotalBytes    uint64 `json:"totalBytes"`
	FilesProfiled int    `json:"filesProfiled"`
	BytesRead     int    `json:"bytesRead"`
	TabularFiles  int    `json:"tabularFiles"`
}

// RevisionComparisonSchemaSide is one side's bounded profile metadata.
type RevisionComparisonSchemaSide struct {
	Summary RevisionComparisonProfileSummary `json:"summary"`
	Formats []DatasetProfileFormat           `json:"formats"`
	Limits  DatasetProfileLimits             `json:"limits"`
}

// RevisionComparisonSchemaFormatDelta is one format distribution difference
// (head - base).
type RevisionComparisonSchemaFormatDelta struct {
	Format     string `json:"format"`
	BaseFiles  int    `json:"baseFiles"`
	HeadFiles  int    `json:"headFiles"`
	BaseBytes  uint64 `json:"baseBytes"`
	HeadBytes  uint64 `json:"headBytes"`
	FilesDelta int    `json:"filesDelta"`
	BytesDelta int64  `json:"bytesDelta"`
}

// RevisionComparisonSchemaDelta compares base and head tabular profiles using
// the existing DatasetProfileSchemaChange kinds.
type RevisionComparisonSchemaDelta struct {
	SchemaChanges      []DatasetProfileSchemaChange          `json:"schemaChanges"`
	Formats            []RevisionComparisonSchemaFormatDelta `json:"formats"`
	TotalFilesDelta    int                                   `json:"totalFilesDelta"`
	TotalBytesDelta    int64                                 `json:"totalBytesDelta"`
	TabularFilesDelta  int                                   `json:"tabularFilesDelta"`
	FilesProfiledDelta int                                   `json:"filesProfiledDelta"`
}

// RevisionComparisonSchema answers schema changes (Q4). Scope is always
// "csv_tsv_only".
type RevisionComparisonSchema struct {
	RevisionComparisonAnswer
	Scope string                        `json:"scope"`
	Base  *RevisionComparisonSchemaSide `json:"base"`
	Head  RevisionComparisonSchemaSide  `json:"head"`
	Delta RevisionComparisonSchemaDelta `json:"delta"`
}

// ---- Q5 quality ----

// RevisionComparisonQualityProducerChange compares one aligned producer
// quality summary.
type RevisionComparisonQualityProducerChange struct {
	Pipeline      string                     `json:"pipeline"`
	BaseJobID     string                     `json:"baseJobId,omitempty"`
	HeadJobID     string                     `json:"headJobId,omitempty"`
	Change        string                     `json:"change"`
	ChangedFields []string                   `json:"changedFields"`
	BaseState     string                     `json:"baseState,omitempty"`
	HeadState     string                     `json:"headState,omitempty"`
	BaseChecks    *DatasetQualityCheckCounts `json:"baseChecks,omitempty"`
	HeadChecks    *DatasetQualityCheckCounts `json:"headChecks,omitempty"`
}

// RevisionComparisonQualityContractChange compares one aligned contract
// evaluation.
type RevisionComparisonQualityContractChange struct {
	Contract      DatasetContractRef           `json:"contract"`
	PathGlob      string                       `json:"pathGlob,omitempty"`
	Change        string                       `json:"change"`
	ChangedFields []string                     `json:"changedFields"`
	BaseOutcome   string                       `json:"baseOutcome,omitempty"`
	HeadOutcome   string                       `json:"headOutcome,omitempty"`
	BaseFindings  *DatasetQualityFindingCounts `json:"baseFindings,omitempty"`
	HeadFindings  *DatasetQualityFindingCounts `json:"headFindings,omitempty"`
	BaseContract  *DatasetContractRef          `json:"baseContract,omitempty"`
	HeadContract  *DatasetContractRef          `json:"headContract,omitempty"`
}

// RevisionComparisonQualityFindingDelta is head - base finding counts.
type RevisionComparisonQualityFindingDelta struct {
	Breaking int `json:"breaking"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
}

// RevisionComparisonQualityDelta compares bounded quality evidence.
type RevisionComparisonQualityDelta struct {
	OutcomeChanged  bool                                      `json:"outcomeChanged"`
	BaseOutcome     string                                    `json:"baseOutcome,omitempty"`
	HeadOutcome     string                                    `json:"headOutcome"`
	ProducerChanges []RevisionComparisonQualityProducerChange `json:"producerChanges"`
	ContractChanges []RevisionComparisonQualityContractChange `json:"contractChanges"`
	FindingsDelta   RevisionComparisonQualityFindingDelta     `json:"findingsDelta"`
}

// RevisionComparisonQuality answers quality/contract deltas (Q5).
type RevisionComparisonQuality struct {
	RevisionComparisonAnswer
	Base  *DatasetQuality                `json:"base"`
	Head  DatasetQuality                 `json:"head"`
	Delta RevisionComparisonQualityDelta `json:"delta"`
}

// ---- Q6 cost ----

// RevisionComparisonCostUnavailable records one producer whose usage is not
// applicable or unavailable for cost aggregation.
type RevisionComparisonCostUnavailable struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Pipeline string `json:"pipeline,omitempty"`
	Reason   string `json:"reason"`
}

// RevisionComparisonCostSide is one revision's bounded cost aggregation over
// its producer jobs under the shared assumptions.
type RevisionComparisonCostSide struct {
	Items                []CostEstimateItem                  `json:"items"`
	MeasuredUsage        CostMeasuredUsage                   `json:"measuredUsage"`
	Estimate             CostBreakdown                       `json:"estimate"`
	MissingUsageJobs     []string                            `json:"missingUsageJobs"`
	UnavailableProducers []RevisionComparisonCostUnavailable `json:"unavailableProducers"`
	Truncated            bool                                `json:"truncated"`
	Complete             bool                                `json:"complete"`
}

// RevisionComparisonUsageDelta is head - base measured usage, available only
// when both sides have complete measured usage.
type RevisionComparisonUsageDelta struct {
	Available               bool    `json:"available"`
	CPUSeconds              float64 `json:"cpuSeconds"`
	GPUSeconds              float64 `json:"gpuSeconds"`
	ExecutionSeconds        float64 `json:"executionSeconds"`
	WallSeconds             float64 `json:"wallSeconds"`
	IncrementalStorageBytes int64   `json:"incrementalStorageBytes"`
	Reason                  string  `json:"reason,omitempty"`
}

// RevisionComparisonCostDelta is head - base under one shared assumption
// set. CostComparison fields are flattened; measured usage deltas are
// separate and unavailable when either side is missing usage.
type RevisionComparisonCostDelta struct {
	CostComparison
	MeasuredUsage RevisionComparisonUsageDelta `json:"measuredUsage"`
}

// RevisionComparisonCost answers cost/usage differences (Q6). No wall-clock
// report timestamp is included so repeated comparisons remain byte-identical.
type RevisionComparisonCost struct {
	RevisionComparisonAnswer
	Assumptions CostAssumptions             `json:"assumptions"`
	Base        *RevisionComparisonCostSide `json:"base"`
	Head        RevisionComparisonCostSide  `json:"head"`
	Delta       RevisionComparisonCostDelta `json:"delta"`
	Notes       []string                    `json:"notes"`
}

// ---- Q7 promotion ----

// RevisionComparisonAssessmentChange is one changed assessment field between
// base and head. Field is available, classification, origin,
// productionEligible, or reasons.
type RevisionComparisonAssessmentChange struct {
	Field string `json:"field"`
	Base  string `json:"base,omitempty"`
	Head  string `json:"head,omitempty"`
}

// RevisionComparisonDestinationPlan is the compact projection of the existing
// promotion plan builder for an optional destination. Revision-level
// production eligibility stays separate from destination applyability.
type RevisionComparisonDestinationPlan struct {
	Ref                     string                     `json:"ref"`
	Repo                    string                     `json:"repo"`
	Branch                  string                     `json:"branch"`
	DestinationPolicySource string                     `json:"destinationPolicySource"`
	ValidationPolicy        string                     `json:"validationPolicy"`
	AllowEmpty              bool                       `json:"allowEmpty"`
	ExpectedDestinationHead string                     `json:"expectedDestinationHead"`
	ResultRevision          string                     `json:"resultRevision"`
	RollbackRevision        *string                    `json:"rollbackRevision"`
	NoChanges               bool                       `json:"noChanges"`
	PlanHash                string                     `json:"planHash"`
	Applyable               bool                       `json:"applyable"`
	Blocking                []PromotionBlocking        `json:"blocking"`
	Warnings                []string                   `json:"warnings"`
	Validation              PromotionValidation        `json:"validation"`
	Delivery                PromotionDelivery          `json:"delivery"`
	DownstreamSummary       PromotionDownstreamSummary `json:"downstreamSummary"`
}

// RevisionComparisonPromotion answers promotion suitability (Q7). The status
// is the destination-independent head revision assessment verdict; an
// optional destination plan is reported separately.
type RevisionComparisonPromotion struct {
	RevisionComparisonAnswer
	Assessment             RevisionComparisonAssessment         `json:"assessment"`
	AssessmentChanges      []RevisionComparisonAssessmentChange `json:"assessmentChanges"`
	HeadClassification     string                               `json:"headClassification"`
	HeadProductionEligible bool                                 `json:"headProductionEligible"`
	Destination            *RevisionComparisonDestinationPlan   `json:"destination"`
}

// ---- Q8 downstream ----

// RevisionComparisonDownstreamSide is one revision's impact derivation.
type RevisionComparisonDownstreamSide struct {
	Revision          DatasetRevisionRef `json:"revision"`
	EffectiveBranch   string             `json:"effectiveBranch"`
	Summary           ImpactSummary      `json:"summary"`
	AffectedPipelines []ImpactPipeline   `json:"affectedPipelines"`
	AffectedBranches  []string           `json:"affectedBranches"`
	Warnings          []string           `json:"warnings"`
	Truncated         bool               `json:"truncated"`
}

// RevisionComparisonDownstreamDelta compares base/head affected pipeline and
// branch sets.
type RevisionComparisonDownstreamDelta struct {
	PipelinesAdded          []string `json:"pipelinesAdded"`
	PipelinesRemoved        []string `json:"pipelinesRemoved"`
	PipelinesRetained       []string `json:"pipelinesRetained"`
	BranchesAdded           []string `json:"branchesAdded"`
	BranchesRemoved         []string `json:"branchesRemoved"`
	BranchesRetained        []string `json:"branchesRetained"`
	AffectedJobsDelta       int      `json:"affectedJobsDelta"`
	SameEffectiveBranch     bool     `json:"sameEffectiveBranch"`
	StaticPipelineSetsEqual bool     `json:"staticPipelineSetsEqual"`
	Note                    string   `json:"note,omitempty"`
}

// RevisionComparisonDownstreamDestination is the optional destination-scoped
// impact summary projected from the promotion plan (never recomputed here).
type RevisionComparisonDownstreamDestination struct {
	Repo           string                     `json:"repo"`
	Branch         string                     `json:"branch"`
	Summary        PromotionDownstreamSummary `json:"summary"`
	DeliveryAction string                     `json:"deliveryAction"`
	DeliveryReason string                     `json:"deliveryReason,omitempty"`
	Notify         bool                       `json:"notify"`
}

// RevisionComparisonDownstream answers downstream impact (Q8).
type RevisionComparisonDownstream struct {
	RevisionComparisonAnswer
	Head        RevisionComparisonDownstreamSide         `json:"head"`
	Base        *RevisionComparisonDownstreamSide        `json:"base"`
	Delta       RevisionComparisonDownstreamDelta        `json:"delta"`
	Destination *RevisionComparisonDownstreamDestination `json:"destination"`
}

// PinnedArg renders the immutable repo@commit argument for a resolved
// revision, falling back to the caller reference when no commit is present.
func (r DatasetRevisionRef) PinnedArg() string {
	ref := r.Commit
	if ref == "" {
		ref = r.Ref
	}
	return r.Repo + "@" + ref
}

// RevisionCompare requests GET /api/v1/datasets/compare.
func (c *Client) RevisionCompare(q RevisionComparisonQuery) (RevisionComparison, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.Base != "" {
		v.Set("base", q.Base)
	}
	if q.Destination != "" {
		v.Set("destination", q.Destination)
	}
	if q.JobsLimit > 0 {
		v.Set("jobsLimit", strconv.Itoa(q.JobsLimit))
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
	setRecordDiffQuery(v, q.RecordPath, q.RecordKey, q.RecordMaxRows, q.RecordMaxBytes, q.RecordMaxChanges)
	setCostAssumptionQuery(v, q.Assumptions)
	var out RevisionComparison
	err := c.do("GET", "/api/v1/datasets/compare?"+v.Encode(), nil, &out)
	return out, err
}
