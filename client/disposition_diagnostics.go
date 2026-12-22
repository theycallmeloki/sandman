package client

// Producer-disposition diagnostics shared by the operational health report,
// the provider status endpoint, and the read-only doctor/check/storage
// surfaces. Every value is bounded, redacted, and derived from durable
// metadata only: counts, stable reason codes, bounded samples, and safe
// state-relative paths. File contents, log bodies, secrets, and host-private
// paths are never included.

// DispositionRemediation is one actionable operator remediation for a
// disposition diagnostic category. Codes are stable machine identifiers that
// match the deep-check remediation vocabulary where applicable.
type DispositionRemediation struct {
	Code string `json:"code"`
	Hint string `json:"hint"`
}

// DispositionDiagnosticSample is one bounded diagnostic observation for a
// managed output revision. Path is a safe state-relative path (for example
// "dispositions/<outputCommit>/<producer>.json") and is omitted when the
// underlying segment is not safe. Message is a fixed redacted reason.
type DispositionDiagnosticSample struct {
	Repo         string `json:"repo,omitempty"`
	OutputCommit string `json:"outputCommit,omitempty"`
	JobID        string `json:"jobId,omitempty"`
	Code         string `json:"code"`
	Severity     string `json:"severity"` // violation | warning
	Path         string `json:"path,omitempty"`
	Message      string `json:"message"`
	Remediation  string `json:"remediation"`
}

// ProducerDispositionDiagnostics summarizes durable producer-disposition
// coverage across managed output revisions. Manual/unmanaged revisions are
// counted separately in Manual: no disposition is required for them and they
// never produce diagnostic issues.
//
// Completeness counts (Complete/Partial/Failed/Abandoned/Unknown) are per
// managed output revision using the most severe valid sealed disposition;
// Valid is their sum. Missing counts managed revisions with no disposition
// record at all. Unverified counts managed revisions with at least one
// unreadable, unsupported, conflicting, mismatched, or lifecycle-mismatched
// record, and the per-category counters identify why. Dangling counts
// disposition records whose output commit or layout does not resolve.
type ProducerDispositionDiagnostics struct {
	Known             bool                          `json:"known"`
	Managed           int                           `json:"managed"`
	Manual            int                           `json:"manual"`
	Valid             int                           `json:"valid"`
	Complete          int                           `json:"complete"`
	Partial           int                           `json:"partial"`
	Failed            int                           `json:"failed"`
	Abandoned         int                           `json:"abandoned"`
	Unknown           int                           `json:"unknown"`
	Missing           int                           `json:"missing"`
	Unverified        int                           `json:"unverified"`
	Unreadable        int                           `json:"unreadable"`
	Unsupported       int                           `json:"unsupported"`
	Conflict          int                           `json:"conflict"`
	Mismatch          int                           `json:"mismatch"`
	LifecycleMismatch int                           `json:"lifecycleMismatch"`
	Dangling          int                           `json:"dangling"`
	Truncated         bool                          `json:"truncated"`
	Samples           []DispositionDiagnosticSample `json:"samples"`
	Remediations      []DispositionRemediation      `json:"remediations"`
}
