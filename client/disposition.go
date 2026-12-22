package client

// Durable producer-disposition backfill wire contract. The daemon derives
// immutable schema-version-1 disposition records from durable job, commit,
// quality, and assessment evidence in bounded, resumable batches. Records
// that already exist are verified and left untouched; newer schema versions
// are refused rather than overwritten.

// DispositionBackfillSchemaVersion is the schema version of the backfill
// request/result documents.
const DispositionBackfillSchemaVersion = 1

// DispositionBackfillRequest selects one bounded backfill pass. Limit bounds
// the number of commit records inspected by the call; the cursor persisted
// by the daemon resumes the next pass. DryRun reports what would happen
// without writing disposition or progress records. ResetCursor discards the
// persisted cursor and starts from the first repository/commit.
type DispositionBackfillRequest struct {
	SchemaVersion int  `json:"schemaVersion,omitempty"`
	Limit         int  `json:"limit,omitempty"`
	DryRun        bool `json:"dryRun,omitempty"`
	ResetCursor   bool `json:"resetCursor,omitempty"`
}

// DispositionBackfillCursor identifies the last commit record inspected by a
// bounded pass. The next pass resumes strictly after this key.
type DispositionBackfillCursor struct {
	Repo     string `json:"repo"`
	CommitID string `json:"commitId"`
}

// DispositionBackfillIssue is one bounded error/conflict observed while
// backfilling. No file contents, logs, or secrets are included.
type DispositionBackfillIssue struct {
	Repo     string `json:"repo,omitempty"`
	CommitID string `json:"commitId,omitempty"`
	JobID    string `json:"jobId,omitempty"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// DispositionBackfillResult reports progress for one bounded pass.
type DispositionBackfillResult struct {
	SchemaVersion int                        `json:"schemaVersion"`
	DryRun        bool                       `json:"dryRun"`
	Done          bool                       `json:"done"`
	Scanned       int                        `json:"scanned"`
	Managed       int                        `json:"managed"`
	Created       int                        `json:"created"`
	Existing      int                        `json:"existing"`
	Unknown       int                        `json:"unknown"`
	Unmanaged     int                        `json:"unmanaged"`
	Conflicts     int                        `json:"conflicts"`
	Skipped       int                        `json:"skipped"`
	Remaining     int                        `json:"remaining"`
	Next          *DispositionBackfillCursor `json:"next,omitempty"`
	IssueCount    int                        `json:"issueCount"`
	Issues        []DispositionBackfillIssue `json:"issues"`
}

// BackfillProducerDispositions runs one bounded producer-disposition
// backfill pass on the control plane.
func (c *Client) BackfillProducerDispositions(req DispositionBackfillRequest) (DispositionBackfillResult, error) {
	if req.SchemaVersion == 0 {
		req.SchemaVersion = DispositionBackfillSchemaVersion
	}
	var out DispositionBackfillResult
	err := c.do("POST", "/api/v1/dispositions/backfill", req, &out)
	return out, err
}

// Disposition summary origins. persisted means a valid sealed schema-v1
// record was loaded; missing means a managed output revision has no required
// record; unavailable means records exist but cannot be trusted (unreadable,
// unsupported schema/format, subject mismatch, or conflict); manual means the
// revision has no managed producer and no disposition is required.
const (
	DispositionOriginPersisted   = "persisted"
	DispositionOriginMissing     = "missing"
	DispositionOriginUnavailable = "unavailable"
	DispositionOriginManual      = "manual"
)

// Disposition ownership and completeness values mirror internal/disposition.
const (
	DispositionOwnershipManaged = "managed"
	DispositionOwnershipManual  = "manual"

	DispositionCompletenessComplete  = "complete"
	DispositionCompletenessPartial   = "partial"
	DispositionCompletenessFailed    = "failed"
	DispositionCompletenessAbandoned = "abandoned"
	DispositionCompletenessUnknown   = "unknown"
)

// DispositionSummary is the compact, additive, read-only producer-disposition
// view exposed by job/commit inspection, explain, and the revision assessment
// summary. It carries the sealed record identity, bounded classification,
// reason/blocking codes, subject identifiers, and digest-presence evidence. It
// never embeds file contents, logs, environment values, or credentials.
type DispositionSummary struct {
	Available       bool   `json:"available"`
	Origin          string `json:"origin"`
	Persisted       bool   `json:"persisted"`
	Required        bool   `json:"required"`
	ID              string `json:"id,omitempty"`
	DispositionHash string `json:"dispositionHash,omitempty"`
	Repo            string `json:"repo,omitempty"`
	OutputCommit    string `json:"outputCommit,omitempty"`
	Ownership       string `json:"ownership,omitempty"`
	Completeness    string `json:"completeness,omitempty"`
	State           string `json:"state,omitempty"`
	Outcome         string `json:"outcome,omitempty"`
	Source          string `json:"source,omitempty"`

	ProducerKind    string `json:"producerKind,omitempty"`
	ProducerJobID   string `json:"producerJobId,omitempty"`
	Pipeline        string `json:"pipeline,omitempty"`
	PipelineVersion int    `json:"pipelineVersion,omitempty"`
	ManualRun       bool   `json:"manualRun,omitempty"`

	Reason          DispositionReason `json:"reason"`
	BlockingReasons []string          `json:"blockingReasons"`

	PublicationOutcome    string `json:"publicationOutcome,omitempty"`
	OutputCommitLifecycle string `json:"outputCommitLifecycle,omitempty"`
	QualityEvidenceState  string `json:"qualityEvidenceState,omitempty"`

	Digests       DispositionDigestSummary `json:"digests"`
	RecordedAt    string                   `json:"recordedAt,omitempty"`
	ProducerCount int                      `json:"producerCount"`
	Issues        []DispositionIssue       `json:"issues,omitempty"`
}

// DispositionReason is the primary bounded disposition reason.
type DispositionReason struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// DispositionDigestSummary reports which evidence-digest anchors are present
// in the sealed record. It carries presence booleans only, never digest
// contents.
type DispositionDigestSummary struct {
	Present          bool   `json:"present"`
	Scheme           string `json:"scheme,omitempty"`
	Commit           bool   `json:"commit"`
	Job              bool   `json:"job"`
	Manifest         bool   `json:"manifest"`
	QualityReport    bool   `json:"qualityReport"`
	ProtectedMirror  bool   `json:"protectedMirror"`
	Assessment       bool   `json:"assessment"`
	PipelineVersion  bool   `json:"pipelineVersion"`
	ArtifactManifest bool   `json:"artifactManifest"`
	Bindings         bool   `json:"bindings"`
}

// DispositionIssue is one bounded unreadable/unsupported/conflicting
// disposition observation surfaced by inspection. It never contains file
// contents, logs, or secrets.
type DispositionIssue struct {
	ProducerJobID string `json:"producerJobId,omitempty"`
	Code          string `json:"code"`
	Message       string `json:"message,omitempty"`
}
