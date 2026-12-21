package quality

// Quality contract and durable evidence helpers.
//
// A pipeline that declares a quality block creates an expected quality
// contract bound to the execution identity of the job that evaluated it.
// The contract records whether validation evidence is required, the policy
// hash of the declared quality expectation, the report hash of the durable
// report document, the outcome, and the identity fields of the producing
// execution/revision. It is persisted on the job record and embedded in the
// quality report so expected evidence remains knowable after report loss and
// tampering is detectable.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/internal/project"
)

// ContractSchemaVersion is the quality contract document schema version.
const ContractSchemaVersion = 1

// Quality evidence outcome/classification states used by promotion:
//
//   - absent_policy: no quality policy/contract was declared for the producer
//   - passed / failed: required evidence present and verified
//   - unavailable: expected evidence missing, unreadable, or persistence failed
//   - wrong_revision: evidence belongs to a different revision/execution identity
//   - mismatched_hash: policy hash or report content hash does not match
const (
	OutcomeAbsentPolicy   = "absent_policy"
	OutcomePassed         = "passed"
	OutcomeFailed         = "failed"
	OutcomeUnavailable    = "unavailable"
	OutcomeWrongRevision  = "wrong_revision"
	OutcomeMismatchedHash = "mismatched_hash"
)

// ProtectedReportDir is the durable evidence mirror directory under the
// state jobs root. It is outside job scratch/view subtrees so ordinary job
// history retention and GC cannot remove required validation evidence.
const ProtectedReportDir = ".quality-evidence"

// Contract is the persisted quality contract for one job/execution. Required
// says whether promotion requires valid evidence; PolicyHash digests the
// declared quality block; ReportHash digests the durable report document;
// Outcome is the recorded evaluation outcome. Identity fields bind the
// contract to the job, pipeline version/spec, output revision, execution plan
// and execution identity.
type Contract struct {
	SchemaVersion        int                      `json:"schemaVersion"`
	Required             bool                     `json:"required"`
	PolicyHash           string                   `json:"policyHash,omitempty"`
	ReportHash           string                   `json:"reportHash,omitempty"`
	Outcome              string                   `json:"outcome"`
	JobID                string                   `json:"jobId,omitempty"`
	Pipeline             string                   `json:"pipeline,omitempty"`
	PipelineVersion      int                      `json:"pipelineVersion,omitempty"`
	SpecCommit           string                   `json:"specCommit,omitempty"`
	OutputCommit         string                   `json:"outputCommit,omitempty"`
	ExecutionPlanHash    string                   `json:"executionPlanHash,omitempty"`
	ExecutionIdentityKey string                   `json:"executionIdentityKey,omitempty"`
	DatasetContract      *DatasetContractEvidence `json:"datasetContract,omitempty"`
}

// PolicyHash returns the deterministic SHA-256 of the canonical JSON of a
// declared quality block. A nil/absent block returns "" (absent policy).
func PolicyHash(q *project.Quality) (string, error) {
	if q == nil {
		return "", nil
	}
	b, err := json.Marshal(q)
	if err != nil {
		return "", fmt.Errorf("quality: marshal policy: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// ReportHash returns the deterministic SHA-256 of the canonical report
// document with Contract.ReportHash cleared (the hash cannot cover itself).
func ReportHash(rep Report) (string, error) {
	cp := rep
	if rep.Contract != nil {
		c := *rep.Contract
		c.ReportHash = ""
		cp.Contract = &c
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return "", fmt.Errorf("quality: marshal report: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// PrepareContract fills Contract.Outcome from the report and binds the
// report hash into both the contract and the embedded report contract.
func PrepareContract(c *Contract, rep *Report) error {
	if c == nil || rep == nil {
		return fmt.Errorf("quality: prepare contract: nil contract or report")
	}
	if c.SchemaVersion == 0 {
		c.SchemaVersion = ContractSchemaVersion
	}
	if rep.Passed {
		c.Outcome = OutcomePassed
	} else {
		c.Outcome = OutcomeFailed
	}
	c.ReportHash = ""
	rep.Contract = c
	h, err := ReportHash(*rep)
	if err != nil {
		return err
	}
	c.ReportHash = h
	copied := *c
	rep.Contract = &copied
	return nil
}

// VerifyReportContract checks the embedded report hash when present.
func VerifyReportContract(rep Report) error {
	if rep.Contract == nil || rep.Contract.ReportHash == "" {
		return nil
	}
	h, err := ReportHash(rep)
	if err != nil {
		return err
	}
	if h != rep.Contract.ReportHash {
		return fmt.Errorf("quality: report hash mismatch: computed %s, recorded %s", h, rep.Contract.ReportHash)
	}
	return nil
}

// ProtectedReportPath returns the durable quality evidence mirror path for a
// job under the state jobs root. The mirror survives job scratch retention,
// job record deletion, and blob GC because it is neither scratch nor a blob.
func ProtectedReportPath(stateDir, jobID string) string {
	if stateDir == "" || jobID == "" || jobID == "." || jobID == ".." ||
		strings.ContainsAny(jobID, `/\`) {
		return ""
	}
	return filepath.Join(stateDir, "jobs", ProtectedReportDir, jobID+".json")
}

// SaveProtectedReport atomically writes a durable mirror of the normalized
// quality report under <state>/jobs/.quality-evidence/<jobID>.json.
func SaveProtectedReport(stateDir, jobID string, report Report) error {
	path := ProtectedReportPath(stateDir, jobID)
	if path == "" {
		return fmt.Errorf("quality: invalid protected evidence location")
	}
	if err := writeReportFile(path, report); err != nil {
		return fmt.Errorf("quality: save protected report: %w", err)
	}
	return nil
}

// LoadProtectedReport reads the durable quality evidence mirror.
func LoadProtectedReport(stateDir, jobID string) (Report, error) {
	path := ProtectedReportPath(stateDir, jobID)
	if path == "" {
		return Report{}, fmt.Errorf("quality: invalid protected evidence location")
	}
	return readReportFile(path)
}

func writeReportFile(path string, report Report) error {
	report.Normalize()
	if report.SchemaVersion != SchemaVersion {
		return fmt.Errorf("quality: unsupported report schemaVersion %d", report.SchemaVersion)
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("quality: marshal report: %w", err)
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("quality: create job directory: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("quality: write report: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("quality: commit report: %w", err)
	}
	return nil
}

func readReportFile(path string) (Report, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Report{}, fmt.Errorf("quality: read report: %w", err)
	}
	var report Report
	if err := json.Unmarshal(b, &report); err != nil {
		return Report{}, fmt.Errorf("quality: decode report: %w", err)
	}
	if report.SchemaVersion != SchemaVersion {
		return Report{}, fmt.Errorf("quality: unsupported report schemaVersion %d", report.SchemaVersion)
	}
	report.Normalize()
	return report, nil
}
