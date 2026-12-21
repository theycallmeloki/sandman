// Package quality evaluates pipeline output quality expectations declared in
// a project file (project.Quality) against a job's staged outputs, datum and
// custom-command evidence, and previous successful output.
//
// The package holds no daemon state or globals. Evaluation is pure apart from
// reading the supplied output/schema directories and executing configured
// custom check commands in an isolated temporary working copy.
package quality

import (
	"encoding/json"
	"time"

	"sandman/internal/project"
)

// SchemaVersion is the version of the structured quality report document.
// Version 1 is the only schema written or accepted by this package.
const SchemaVersion = 1

// ReportFileName is the durable sidecar file written under a job directory
// by SaveReport and read by LoadReport.
const ReportFileName = "quality.json"

// Check types.
const (
	TypeBuiltin = "builtin"
	TypeCommand = "command"
)

// Check statuses.
const (
	StatusPassed = "passed"
	StatusFailed = "failed"
)

// Evidence bounds. Check logs and captured artifacts are bounded so a
// misbehaving command cannot grow the job evidence without limit.
const (
	MaxLogBytes      = 64 << 10
	MaxArtifactBytes = 1 << 20
	// MaxCommandOutput is an alias for MaxLogBytes kept for callers that
	// frame the bound in terms of command output.
	MaxCommandOutput = MaxLogBytes
)

// File is one output file's relative path and byte size.
type File struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// Datum is one job datum's identity and terminal outcome
// (success, recovered, failed, or skipped).
type Datum struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
}

// Output identifies a previously published successful output revision, used
// by the maxSizeReduction and previousOutput checks. A nil *Output in
// Evaluation.Previous means no previous successful output was available.
type Output struct {
	Commit string `json:"commit,omitempty"`
	Dir    string `json:"dir,omitempty"`
	Files  []File `json:"files,omitempty"`
}

// Evaluation is one job's quality evaluation input. Quality is consumed as
// parsed and validated by internal/project; evaluation does not re-validate
// the project document.
type Evaluation struct {
	JobID        string
	Pipeline     string
	OutputCommit string
	Quality      *project.Quality

	// OutDir is the staged output directory. File checks walk it when Files
	// is nil; schema validation and custom check commands read from it.
	OutDir string
	// Files optionally overrides the output snapshot derived from OutDir.
	Files []File

	// Datums are the job's datum outcomes. Total datums is len(Datums);
	// failed datums are those with Outcome == "failed".
	Datums []Datum

	// Previous is the previous successful output revision, or nil when the
	// pipeline has no previous successful output.
	Previous *Output

	// SchemaDir is the base directory for the schema check's schemaPath.
	// When empty, OutDir is used. ReadSchema, when non-nil, takes precedence
	// and resolves the relative schemaPath itself.
	SchemaDir  string
	ReadSchema func(relPath string) ([]byte, error)

	// RedactSecrets are exact secret values removed from custom check logs
	// and captured artifacts. The redactor additionally removes common
	// secret assignment and bearer-token patterns.
	RedactSecrets []string

	// ExtraEnv are additional KEY=VALUE entries passed to custom check
	// commands. Values of secret-looking keys are added to the redaction
	// set automatically.
	ExtraEnv []string

	// WorkRoot is the parent directory for isolated custom-check temporary
	// working copies. Empty uses os.TempDir().
	WorkRoot string
}

// Report is the structured quality evaluation result for one job. It is the
// durable evidence document (JSON schemaVersion 1) attached to job evidence.
type Report struct {
	SchemaVersion int           `json:"schemaVersion"`
	JobID         string        `json:"jobId"`
	Pipeline      string        `json:"pipeline"`
	OutputCommit  string        `json:"outputCommit,omitempty"`
	Passed        bool          `json:"passed"`
	Quarantined   bool          `json:"quarantined"`
	Checks        []CheckResult `json:"checks"`
	// Quarantine is the resolved quarantine policy and, when a gate failed,
	// the quarantine write outcome (destination, commit, or error). It is
	// evidence for why an output was preserved in quarantine or rejected.
	Quarantine *QuarantineEvidence `json:"quarantine,omitempty"`
	// Contract is the expected quality contract bound to this report's
	// execution identity. It records the policy/report hashes and outcome so
	// promotion can detect missing, tampered, or mismatched evidence.
	Contract *Contract `json:"qualityContract,omitempty"`
	// DatasetContract is the resolved dataset contract identity and evaluation
	// outcome for a pipeline that declared quality.contract (ADR 0011).
	DatasetContract *DatasetContractEvidence `json:"datasetContract,omitempty"`
}

// DatasetContractEvidence is the bounded dataset contract evidence embedded in
// a quality report and quality contract. It binds the report to the exact
// resolved contract identity and stored evaluation record.
type DatasetContractEvidence struct {
	Name          string `json:"name"`
	Version       int    `json:"version"`
	Hash          string `json:"hash"`
	BindingSource string `json:"bindingSource,omitempty"`
	Enforcement   string `json:"enforcement,omitempty"`
	Outcome       string `json:"outcome"`
	EvaluationID  string `json:"evaluationId,omitempty"`
	ReportPath    string `json:"reportPath,omitempty"`
	Findings      int    `json:"findings,omitempty"`
}

// QuarantineEvidence records the effective quarantine policy for one quality
// evaluation and the outcome of any quarantine write. Policy is one of
// "quarantine", "fail", or "disabled". Commit is set only after the
// quarantined output commit is durable; Error is set when the quarantine
// write failed (in which case Passed/Quarantined stay false and the output is
// rejected).
type QuarantineEvidence struct {
	Enabled    bool   `json:"enabled"`
	Policy     string `json:"policy"`
	Attempted  bool   `json:"attempted"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
	Historical bool   `json:"historical,omitempty"`
}

// CheckResult is one built-in or custom check's structured pass/fail
// evidence. Observed and Limit carry the measured and expected values;
// Details carries bounded auxiliary evidence (missing paths, matched files,
// schema errors, artifact/log capture metadata). Logs and artifacts are
// already redacted.
type CheckResult struct {
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	Builtin       string         `json:"builtin,omitempty"`
	Kind          string         `json:"kind,omitempty"`
	ContractCheck string         `json:"contractCheck,omitempty"`
	Status        string         `json:"status"`
	Passed        bool           `json:"passed"`
	Observed      map[string]any `json:"observed,omitempty"`
	Limit         map[string]any `json:"limit,omitempty"`
	Details       map[string]any `json:"details,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Duration      string         `json:"duration"`
	DurationMs    float64        `json:"durationMs"`

	// Command execution evidence (custom checks only).
	ExitCode      *int      `json:"exitCode,omitempty"`
	Timeout       bool      `json:"timeout,omitempty"`
	Crashed       bool      `json:"crashed,omitempty"`
	Logs          string    `json:"logs,omitempty"`
	LogsTruncated bool      `json:"logsTruncated,omitempty"`
	Artifact      *Artifact `json:"artifact,omitempty"`
}

// Artifact is a captured structured result artifact from a custom check.
// JSON holds the redacted JSON document when the artifact parses as JSON;
// otherwise Text holds the redacted text content. Size is the original
// byte size before truncation/redaction.
type Artifact struct {
	Path      string          `json:"path"`
	Size      int64           `json:"size"`
	JSON      json.RawMessage `json:"json,omitempty"`
	Text      string          `json:"text,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// MarshalJSON serializes the report after normalization so an empty checks
// slice is always emitted as [] rather than null.
func (r Report) MarshalJSON() ([]byte, error) {
	r.Normalize()
	type reportAlias Report
	return json.Marshal(reportAlias(r))
}

// Normalize fills the schema version and ensures the checks array serializes
// as [] rather than null.
func (r *Report) Normalize() {
	if r.SchemaVersion == 0 {
		r.SchemaVersion = SchemaVersion
	}
	if r.Checks == nil {
		r.Checks = []CheckResult{}
	}
	for i := range r.Checks {
		if r.Checks[i].Status == "" {
			if r.Checks[i].Passed {
				r.Checks[i].Status = StatusPassed
			} else {
				r.Checks[i].Status = StatusFailed
			}
		}
	}
}

// FailedChecks returns the failed checks in report order.
func (r Report) FailedChecks() []CheckResult {
	var out []CheckResult
	for _, c := range r.Checks {
		if !c.Passed || c.Status == StatusFailed {
			out = append(out, c)
		}
	}
	return out
}

// formatDuration converts a measured duration to the stable evidence fields.
func formatDuration(d time.Duration) (string, float64) {
	if d < 0 {
		d = 0
	}
	return d.Round(time.Microsecond).String(), float64(d) / float64(time.Millisecond)
}
