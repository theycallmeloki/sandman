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
