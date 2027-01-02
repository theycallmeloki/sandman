// Package assessment owns the schema-version-1 immutable revision assessment
// document, its deterministic identity/hash, strict decoding, the pure
// classification/eligibility rules, pure projections from durable job,
// quality, and policy evidence, and the immutable record storage: paths,
// validated reads, and atomic write-once persistence. It holds no mutable
// package state; the daemon gathers durable evidence and binds producer
// identity around these records.
package assessment

// SchemaVersion is the only revision assessment schema version written or
// accepted. Any other value is refused and treated as unverified.
const SchemaVersion = 1

// RulesVersion versions the classification and eligibility rule set.
const RulesVersion = 1

// Classification values in precedence order (most severe first).
const (
	ClassificationProductionReady = "production_ready"
	ClassificationQualityRejected = "quality_rejected"
	ClassificationExecutionFailed = "execution_failed"
	ClassificationNotPublished    = "not_published"
	ClassificationUnverified      = "unverified"
	ClassificationNoOutput        = "no_output"
)

// Execution states, outcomes, and publication lifecycle vocabularies.
const (
	ExecutionSuccess  = "success"
	ExecutionFailure  = "failure"
	ExecutionKilled   = "killed"
	ExecutionSkipped  = "skipped"
	OutcomeSuccess    = "success"
	OutcomePartial    = "partial_failure"
	OutcomeFailure    = "failure"
	OutcomeCancelled  = "cancelled"
	LifecycleFinished = "finished"
	LifecycleAbandon  = "abandoned"
	LifecycleRetain   = "retained"
	LifecycleDiscard  = "discarded"
)

// Quality evidence state vocabulary shared with internal/quality.
const (
	QualityAbsentPolicy   = "absent_policy"
	QualityPassed         = "passed"
	QualityFailed         = "failed"
	QualityUnavailable    = "unavailable"
	QualityWrongRevision  = "wrong_revision"
	QualityMismatchedHash = "mismatched_hash"
)

// Stable blocking reason codes.
const (
	ReasonManifestMissing            = "manifest_missing"
	ReasonExecutionPlanMissing       = "execution_plan_missing"
	ReasonPipelineVersionUnavailable = "pipeline_version_unavailable"
	ReasonQualityEvidenceUnavailable = "quality_evidence_unavailable"
	ReasonQualityWrongRevision       = "quality_evidence_wrong_revision"
	ReasonQualityMismatchedHash      = "quality_evidence_mismatched_hash"
	ReasonEvidenceDigestMismatch     = "evidence_digest_mismatch"
	ReasonSubjectMismatch            = "subject_mismatch"
	ReasonSchemaUnsupported          = "assessment_schema_unsupported"
	ReasonQualityRejected            = "quality_rejected"
	ReasonProducerFailed             = "producer_failed"
	ReasonProducerKilled             = "producer_killed"
	ReasonProducerSkipped            = "producer_skipped"
	ReasonPartialOutput              = "partial_output"
	ReasonNotPublished               = "not_published"
	ReasonOutputCommitUnfinished     = "output_commit_unfinished"
	ReasonOutputCommitUnpublished    = "output_commit_unpublished"
	ReasonNoOutputCommit             = "no_output_commit"
	ReasonZeroDatumEmpty             = "zero_datum_empty"
	ReasonArtifactManifestMissing    = "artifact_manifest_missing"
)

// Non-blocking warning codes.
const (
	WarningQualityPolicyAbsent = "quality_policy_absent"
	WarningEmptyOutputCommit   = "empty_output_commit"
)

// Assessment is the immutable schema-version-1 revision assessment document.
// Field order is the canonical JSON order.
type Assessment struct {
	SchemaVersion      int               `json:"schemaVersion"`
	ID                 string            `json:"id"`
	AssessmentHash     string            `json:"assessmentHash,omitempty"`
	RulesVersion       int               `json:"rulesVersion"`
	AssessedAt         string            `json:"assessedAt"`
	Subject            Subject           `json:"subject"`
	Execution          Execution         `json:"execution"`
	Datums             Datums            `json:"datums"`
	Quality            Quality           `json:"quality"`
	Provenance         Provenance        `json:"provenance"`
	PublicationPolicy  PublicationPolicy `json:"publicationPolicy"`
	Publication        Publication       `json:"publication"`
	Evidence           Evidence          `json:"evidence"`
	Classification     string            `json:"classification"`
	ProductionEligible bool              `json:"productionEligible"`
	Reasons            []Reason          `json:"reasons"`
	Warnings           []Warning         `json:"warnings"`

	// Builder-only classification hints, never serialized.
	commitMissing bool
	commitOpen    bool
	commitEmpty   bool
}

// RevisionAssessment is an alias for Assessment.
type RevisionAssessment = Assessment

// Subject binds the assessment to one producing job and its revision.
type Subject struct {
	Repo                 string  `json:"repo"`
	Pipeline             string  `json:"pipeline"`
	PipelineVersion      int     `json:"pipelineVersion"`
	SpecCommit           string  `json:"specCommit"`
	JobID                string  `json:"jobId"`
	OutputCommit         string  `json:"outputCommit"`
	OutputBranch         string  `json:"outputBranch"`
	ExecutionPlanHash    string  `json:"executionPlanHash"`
	ExecutionPlanMode    string  `json:"executionPlanMode,omitempty"`
	ExecutionIdentityKey string  `json:"executionIdentityKey"`
	ManifestID           string  `json:"manifestId"`
	Image                string  `json:"image,omitempty"`
	ImageDigest          *string `json:"imageDigest"`
	InputBindingVersion  int     `json:"inputBindingVersion,omitempty"`
	ReplayOf             string  `json:"replayOf,omitempty"`
	BackfillID           string  `json:"backfillId,omitempty"`
}

// Execution copies durable terminal execution evidence.
type Execution struct {
	State             string `json:"state"`
	Outcome           string `json:"outcome"`
	Reason            string `json:"reason,omitempty"`
	StartedAt         string `json:"startedAt,omitempty"`
	FinishedAt        string `json:"finishedAt,omitempty"`
	TimedOut          bool   `json:"timedOut"`
	ZeroDatumCategory string `json:"zeroDatumCategory,omitempty"`
}

// Datums records datum accounting and the manifest datum-results anchor.
type Datums struct {
	Total            int     `json:"total"`
	Processed        int     `json:"processed"`
	Recovered        int     `json:"recovered"`
	Failed           int     `json:"failed"`
	Skipped          int     `json:"skipped"`
	Retried          int     `json:"retried,omitempty"`
	MaxTries         int     `json:"maxTries,omitempty"`
	PartialOutput    bool    `json:"partialOutput"`
	DatumResultsHash *string `json:"datumResultsHash"`
}

// Quality records quality evidence classification and contract identity.
type Quality struct {
	Declared                 bool              `json:"declared"`
	Required                 bool              `json:"required"`
	EvidenceState            string            `json:"evidenceState"`
	PolicyHash               *string           `json:"policyHash"`
	ReportHash               *string           `json:"reportHash"`
	Contract                 *ContractSnapshot `json:"contract"`
	State                    *string           `json:"state"`
	Passed                   *bool             `json:"passed"`
	Quarantined              *bool             `json:"quarantined"`
	Reason                   string            `json:"reason,omitempty"`
	FailedChecks             []string          `json:"failedChecks"`
	ReportAvailable          bool              `json:"reportAvailable"`
	ProtectedMirrorAvailable bool              `json:"protectedMirrorAvailable"`
}

// ContractSnapshot is the compact quality contract identity stored in an
// assessment without duplicating full check output.
type ContractSnapshot struct {
	SchemaVersion        int    `json:"schemaVersion"`
	Required             bool   `json:"required"`
	PolicyHash           string `json:"policyHash,omitempty"`
	ReportHash           string `json:"reportHash,omitempty"`
	Outcome              string `json:"outcome"`
	JobID                string `json:"jobId"`
	Pipeline             string `json:"pipeline"`
	PipelineVersion      int    `json:"pipelineVersion"`
	SpecCommit           string `json:"specCommit"`
	OutputCommit         string `json:"outputCommit"`
	ExecutionPlanHash    string `json:"executionPlanHash"`
	ExecutionIdentityKey string `json:"executionIdentityKey"`
}

// Provenance records frozen source bindings and artifact evidence reference.
type Provenance struct {
	InputBindings    []InputBinding   `json:"inputBindings"`
	InputCommits     []string         `json:"inputCommits"`
	CommitProvenance []string         `json:"commitProvenance"`
	ArtifactManifest ArtifactManifest `json:"artifactManifest"`
}

// InputBinding is one frozen input side commitment.
type InputBinding struct {
	Path   []int  `json:"path,omitempty"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit"`
}

// ArtifactManifest references the durable job artifact manifest by digest.
type ArtifactManifest struct {
	Available bool    `json:"available"`
	Digest    *string `json:"digest"`
	Count     int     `json:"count"`
}

// PublicationPolicy is the policy snapshot evaluated by the classifier.
type PublicationPolicy struct {
	RequireValidEvidence bool              `json:"requireValidEvidence"`
	Historical           bool              `json:"historical"`
	QualityRequired      bool              `json:"qualityRequired"`
	QualityPolicyHash    *string           `json:"qualityPolicyHash,omitempty"`
	PartialOutputPolicy  string            `json:"partialOutputPolicy"`
	Quarantine           *QuarantinePolicy `json:"quarantine,omitempty"`
	SideEffects          PolicySideEffects `json:"sideEffects"`
}

// QuarantinePolicy is the declared quarantine policy snapshot.
type QuarantinePolicy struct {
	Enabled    bool   `json:"enabled"`
	OnFailure  string `json:"onFailure"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
}

// PolicySideEffects records the five managed side-effect controls.
type PolicySideEffects struct {
	Egress     bool `json:"egress"`
	Downstream bool `json:"downstream"`
	LiveDedup  bool `json:"liveDedup"`
	Stats      bool `json:"stats"`
	Health     bool `json:"health"`
}

// Publication records the resolved publication disposition and evidence.
type Publication struct {
	Outcome               string              `json:"outcome"`
	OutputCommitLifecycle *string             `json:"outputCommitLifecycle"`
	Reason                string              `json:"reason,omitempty"`
	Quarantine            *QuarantineEvidence `json:"quarantine,omitempty"`
}

// QuarantineEvidence records a resolved quarantine write outcome.
type QuarantineEvidence struct {
	Enabled    bool   `json:"enabled,omitempty"`
	Policy     string `json:"policy,omitempty"`
	Attempted  bool   `json:"attempted,omitempty"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
	Historical bool   `json:"historical,omitempty"`
}

// Evidence records completeness, gaps, and digest anchors.
type Evidence struct {
	Complete bool    `json:"complete"`
	Gaps     []Gap   `json:"gaps"`
	Digests  Digests `json:"digests"`
}

// Gap is one explicit missing/unreadable/mismatched evidence anchor.
type Gap struct {
	Code    string `json:"code"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// Digests are the identity/hash anchors of the evaluated evidence snapshot.
type Digests struct {
	Manifest         *string `json:"manifest"`
	QualityReport    *string `json:"qualityReport"`
	QualityContract  *string `json:"qualityContract"`
	ExecutionPlan    *string `json:"executionPlan"`
	PipelineVersion  *string `json:"pipelineVersion"`
	Commit           *string `json:"commit"`
	ArtifactManifest *string `json:"artifactManifest"`
}

// Reason is a structured classification reason. Blocking reasons prevent
// production_ready; warnings are non-blocking observations.
type Reason struct {
	Code     string `json:"code"`
	Blocking bool   `json:"blocking"`
	Message  string `json:"message,omitempty"`
}

// Warning is a non-blocking observation.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}
