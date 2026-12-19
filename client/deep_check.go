package client

// Deep semantic consistency check wire contract (ADR 0007).
// POST /api/v1/check/deep runs the read-only logical graph verifier and
// returns a DeepCheckReport (schemaVersion 1) for both passed and failed
// graph reports. Violations are domain findings in a 200 OK document, not
// transport errors.

// DeepCheckSchemaVersion is the schema version of the deep-check request,
// report, and embedded restore-drill report documents.
const DeepCheckSchemaVersion = 1

// DeepCheckRequest is the strict POST /api/v1/check/deep request body.
// Repo and Job are mutually exclusive; both empty requests full mode.
type DeepCheckRequest struct {
	Repo        string `json:"repo,omitempty"`
	Job         string `json:"job,omitempty"`
	VerifyBlobs bool   `json:"verifyBlobs,omitempty"`
}

// DeepCheckScope identifies the selected scope. Full mode has an empty
// object; scoped modes carry only the selected key.
type DeepCheckScope struct {
	Repo string `json:"repo,omitempty"`
	Job  string `json:"job,omitempty"`
}

// DeepCheckLimits reports the effective deterministic bounds of a run.
type DeepCheckLimits struct {
	MaxNodes        int   `json:"maxNodes"`
	MaxEdges        int   `json:"maxEdges"`
	MaxFindings     int   `json:"maxFindings"`
	MaxBytesRead    int64 `json:"maxBytesRead"`
	MaxDurationMs   int64 `json:"maxDurationMs"`
	VerifyBlobs     bool  `json:"verifyBlobs"`
	MaxHistoryDepth int   `json:"maxHistoryDepth"`
}

// DeepCheckSummary carries the report counts.
type DeepCheckSummary struct {
	ChecksRun    int   `json:"checksRun"`
	ChecksFailed int   `json:"checksFailed"`
	Violations   int   `json:"violations"`
	Warnings     int   `json:"warnings"`
	Allowed      int   `json:"allowed"`
	Nodes        int   `json:"nodes"`
	Edges        int   `json:"edges"`
	FilesRead    int   `json:"filesRead"`
	BytesRead    int64 `json:"bytesRead"`
	DurationMs   int64 `json:"durationMs"`
}

// DeepCheckCheck is one executed check's aggregate result.
type DeepCheckCheck struct {
	ID       string `json:"id"`
	Status   string `json:"status"` // passed | violations | warnings | skipped | incomplete
	Findings int    `json:"findings"`
	Reason   string `json:"reason,omitempty"`
}

// DeepCheckRemediation is a stable remediation code and bounded hint.
type DeepCheckRemediation struct {
	Code string `json:"code"`
	Hint string `json:"hint"`
}

// DeepFinding is one deterministic finding emitted by a check.
type DeepFinding struct {
	Code          string               `json:"code"`
	Severity      string               `json:"severity"` // violation | warning | allowed
	Subject       string               `json:"subject"`
	Related       []string             `json:"related"`
	Message       string               `json:"message"`
	Remediation   DeepCheckRemediation `json:"remediation"`
	AllowedReason string               `json:"allowedReason,omitempty"`
	Detail        map[string]any       `json:"detail,omitempty"`
}

// DeepCheckReport is the schemaVersion 1 deep consistency report.
type DeepCheckReport struct {
	SchemaVersion int              `json:"schemaVersion"`
	GeneratedAt   string           `json:"generatedAt"`
	Mode          string           `json:"mode"` // full | repo | job
	Scope         DeepCheckScope   `json:"scope"`
	Status        string           `json:"status"` // passed | failed
	Complete      bool             `json:"complete"`
	Truncated     bool             `json:"truncated"`
	Limits        DeepCheckLimits  `json:"limits"`
	Summary       DeepCheckSummary `json:"summary"`
	Checks        []DeepCheckCheck `json:"checks"`
	Findings      []DeepFinding    `json:"findings"`
}

// CheckDeep runs POST /api/v1/check/deep. A failed graph report is returned
// as a normal report with Status "failed" and a nil error; transport and
// request errors are returned as *Error.
func (c *Client) CheckDeep(req DeepCheckRequest) (DeepCheckReport, error) {
	var out DeepCheckReport
	err := c.do("POST", "/api/v1/check/deep", req, &out)
	return out, err
}
