// Package disposition owns the schema-version-1 immutable producer
// disposition document, its deterministic identity/hash, strict decoding,
// and validation. It performs no I/O and holds no mutable package state; the
// daemon gathers durable evidence and persists records.
package disposition

// SchemaVersion is the only producer disposition schema version written or
// accepted. Any other value is refused and treated as fail-closed unknown.
const SchemaVersion = 1

// Format identifies a producer disposition document.
const Format = "sandman.producer-disposition"

// DigestScheme is the provenance digest scheme used by digest anchors.
const DigestScheme = "sha256-raw-v1"

// Ownership distinguishes a revision produced by a managed job from a
// revision authored outside managed job execution.
const (
	OwnershipManaged = "managed"
	OwnershipManual  = "manual"
)

// Completeness is the disposition's bounded statement about the output
// revision. It is NOT eligibility.
const (
	CompletenessComplete  = "complete"
	CompletenessPartial   = "partial"
	CompletenessFailed    = "failed"
	CompletenessAbandoned = "abandoned"
	CompletenessUnknown   = "unknown"
)

// Producer kinds.
const (
	ProducerJob          = "job"
	ProducerManualCommit = "manual_commit"
	ProducerManualRun    = "manual_run"
)

// Execution state vocabulary (extends job states with absence/uncertainty).
const (
	StateSuccess = "success"
	StateFailure = "failure"
	StateKilled  = "killed"
	StateSkipped = "skipped"
	StateRunning = "running"
	StateQueued  = "queued"
	StateMissing = "missing"
	StateUnknown = "unknown"
)

// Publication outcome / lifecycle vocabulary shared with client.JobOutcome
// and client.CommitLifecycle*, plus unknown for fail-closed readers.
const (
	PubPublished   = "published"
	PubQuarantined = "quarantined"
	PubRetained    = "retained"
	PubSuppressed  = "suppressed"
	PubNone        = "none"
	PubUnknown     = "unknown"

	LifecycleFinished  = "finished"
	LifecycleAbandoned = "abandoned"
	LifecycleRetained  = "retained"
	LifecycleDiscarded = "discarded"
	LifecycleOpen      = "open"
	LifecycleUnknown   = "unknown"
)

// Quality evidence states mirror internal/quality/assessment vocabulary.
const (
	QualityPassed         = "passed"
	QualityFailed         = "failed"
	QualityAbsentPolicy   = "absent_policy"
	QualityUnavailable    = "unavailable"
	QualityWrongRevision  = "wrong_revision"
	QualityMismatchedHash = "mismatched_hash"
	QualityUnknown        = "unknown"
)

// Record sources.
const (
	SourceSettlement    = "settlement"
	SourceBackfill      = "backfill"
	SourceDeletionGuard = "deletion_guard"
	SourceManual        = "manual"
)

// Record is the immutable schema-version-1 producer disposition document.
// Field order is the canonical JSON order.
type Record struct {
	SchemaVersion   int         `json:"schemaVersion"`
	ID              string      `json:"id"`
	RecordHash      string      `json:"recordHash,omitempty"`
	Format          string      `json:"format"`
	Repo            string      `json:"repo"`
	OutputCommit    string      `json:"outputCommit"`
	OutputBranch    string      `json:"outputBranch,omitempty"`
	Ownership       string      `json:"ownership"`
	Producer        Producer    `json:"producer"`
	Execution       Execution   `json:"execution"`
	Completeness    string      `json:"completeness"`
	Reason          Reason      `json:"reason"`
	BlockingReasons []string    `json:"blockingReasons"`
	Publication     Publication `json:"publication"`
	Quality         Quality     `json:"quality"`
	Inputs          Inputs      `json:"inputs"`
	Digests         Digests     `json:"digests"`
	Timestamps      Timestamps  `json:"timestamps"`
	TimestampSource string      `json:"timestampSource,omitempty"`
	Source          string      `json:"source"`
}

// Producer identifies the producer and its execution identity.
type Producer struct {
	Kind                 string `json:"kind"`
	JobID                string `json:"jobId,omitempty"`
	Pipeline             string `json:"pipeline,omitempty"`
	PipelineVersion      int    `json:"pipelineVersion,omitempty"`
	SpecCommit           string `json:"specCommit,omitempty"`
	ExecutionPlanHash    string `json:"executionPlanHash,omitempty"`
	ExecutionIdentityKey string `json:"executionIdentityKey,omitempty"`
	ManualRun            bool   `json:"manualRun"`
	ReplayOf             string `json:"replayOf,omitempty"`
	BackfillID           string `json:"backfillId,omitempty"`
}

// Execution copies durable terminal execution evidence.
type Execution struct {
	State    string `json:"state"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason,omitempty"`
	TimedOut bool   `json:"timedOut"`
	Datums   Datums `json:"datums"`
}

// Datums records datum accounting and the partial-output flag.
type Datums struct {
	Total         int  `json:"total"`
	Processed     int  `json:"processed"`
	Recovered     int  `json:"recovered"`
	Failed        int  `json:"failed"`
	Skipped       int  `json:"skipped"`
	PartialOutput bool `json:"partialOutput"`
}

// Publication records the resolved publication disposition.
type Publication struct {
	Outcome               string      `json:"outcome"`
	OutputCommitLifecycle string      `json:"outputCommitLifecycle"`
	PartialOutputPolicy   string      `json:"partialOutputPolicy,omitempty"`
	Reason                string      `json:"reason,omitempty"`
	Quarantine            *Quarantine `json:"quarantine,omitempty"`
}

// Quarantine records a resolved quarantine write outcome.
type Quarantine struct {
	Enabled    bool   `json:"enabled"`
	Policy     string `json:"policy,omitempty"`
	Attempted  bool   `json:"attempted"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Quality records quality evidence classification and contract identity.
type Quality struct {
	EvidenceState            string   `json:"evidenceState"`
	Required                 bool     `json:"required"`
	Declared                 bool     `json:"declared"`
	PolicyHash               *string  `json:"policyHash"`
	ReportHash               *string  `json:"reportHash"`
	ContractOutcome          string   `json:"contractOutcome,omitempty"`
	ReportAvailable          bool     `json:"reportAvailable"`
	ProtectedMirrorAvailable bool     `json:"protectedMirrorAvailable"`
	FailedChecks             []string `json:"failedChecks"`
}

// Inputs records frozen input bindings and commit roots.
type Inputs struct {
	Bindings       []Binding `json:"bindings"`
	InputCommits   []string  `json:"inputCommits"`
	BindingsDigest string    `json:"bindingsDigest,omitempty"`
}

// Binding is one frozen input side commitment.
type Binding struct {
	Path   []int  `json:"path"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// Digests are SHA-256 anchors in the provenance digest scheme. Explicit null
// means the evidence was unavailable at recording time.
type Digests struct {
	Scheme           string  `json:"scheme"`
	Commit           *string `json:"commit"`
	Job              *string `json:"job"`
	Manifest         *string `json:"manifest"`
	QualityReport    *string `json:"qualityReport"`
	ProtectedMirror  *string `json:"protectedMirror"`
	AssessmentID     string  `json:"assessmentId,omitempty"`
	AssessmentHash   string  `json:"assessmentHash,omitempty"`
	PipelineVersion  *string `json:"pipelineVersion"`
	ArtifactManifest *string `json:"artifactManifest"`
	Bindings         *string `json:"bindings"`
}

// Timestamps records durable event timestamps.
type Timestamps struct {
	StartedAt   string `json:"startedAt,omitempty"`
	FinishedAt  string `json:"finishedAt,omitempty"`
	CommittedAt string `json:"committedAt,omitempty"`
	LifecycleAt string `json:"lifecycleAt,omitempty"`
	RecordedAt  string `json:"recordedAt,omitempty"`
}

// Reason is the primary bounded reason.
type Reason struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
