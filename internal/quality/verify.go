package quality

import (
	"fmt"
	"strings"
)

// ReportEvidenceInput is the structured durable quality evidence for one
// producer job. Callers own I/O (loading the report, protected mirror, and
// archived pipeline quality declaration) and pass the resolved facts here.
type ReportEvidenceInput struct {
	JobID                string
	Pipeline             string
	PipelineVersion      int
	SpecCommit           string
	OutputCommit         string
	ExecutionPlanHash    string
	ExecutionIdentityKey string

	// SummaryState is the persisted job quality summary state, normalized by
	// the caller (for example absent_policy is treated as empty for legacy
	// promotion producers).
	SummaryState string

	// ExpectedContract is the contract recorded on the job record.
	ExpectedContract *Contract
	// DeclaredPolicyHash is the policy hash of the authoritative archived
	// pipeline quality declaration, when available.
	DeclaredPolicyHash string

	Report          Report
	ReportHash      string
	ReportHashError string

	// Mirror evidence: Available is true when the protected mirror loaded,
	// MirrorError is non-empty when it was unreadable for a reason other than
	// absence, and MirrorMissing is true when no mirror exists (tolerated for
	// legacy records).
	MirrorAvailable bool
	Mirror          *Report
	MirrorError     string
}

// ReportEvidenceResult is the structured outcome of verifying one producer's
// report, contract, identity, summary, and protected mirror. EvidenceState is
// one of passed, failed, wrong_revision, or mismatched_hash; wrong-revision
// and mismatch detail are reported separately so consumers can preserve their
// edge-specific gap/check text.
type ReportEvidenceResult struct {
	EvidenceState string
	ReportHash    string
	ReportPassed  bool
	Quarantined   bool
	WrongRevision []string
	Mismatch      []string
	MirrorChecked bool
	MirrorMatched bool
}

// VerifyReportEvidence is the single authoritative verifier for durable
// producer quality evidence used by both revision assessments and promotion
// plans. It checks report/contract identity binding, report and contract
// digests, policy hash agreement, contract outcome and summary agreement, and
// protected-mirror agreement.
func VerifyReportEvidence(in ReportEvidenceInput) ReportEvidenceResult {
	out := ReportEvidenceResult{
		ReportHash:    in.ReportHash,
		ReportPassed:  in.Report.Passed,
		Quarantined:   in.Report.Quarantined,
		WrongRevision: []string{},
		Mismatch:      []string{},
	}
	wrongRev := []string{}
	mismatch := []string{}
	if in.ReportHashError != "" {
		mismatch = append(mismatch, "quality report cannot be hashed: "+in.ReportHashError)
	}
	checkIdentity := func(c *Contract, source string) {
		if c == nil {
			return
		}
		if c.JobID != "" && c.JobID != in.JobID {
			wrongRev = append(wrongRev, source+" job id does not match the producer job")
		}
		if c.Pipeline != "" && in.Pipeline != "" && c.Pipeline != in.Pipeline {
			wrongRev = append(wrongRev, source+" pipeline does not match the producer job")
		}
		if c.OutputCommit != "" && in.OutputCommit != "" && c.OutputCommit != in.OutputCommit {
			wrongRev = append(wrongRev, source+" output commit does not match the producer job output")
		}
		if c.OutputCommit != "" && in.OutputCommit == "" {
			wrongRev = append(wrongRev, source+" output commit is present for a job with no output commit")
		}
		if c.PipelineVersion != 0 && in.PipelineVersion != 0 && c.PipelineVersion != in.PipelineVersion {
			wrongRev = append(wrongRev, source+" pipeline version does not match the producer job")
		}
		if c.SpecCommit != "" && in.SpecCommit != "" && c.SpecCommit != in.SpecCommit {
			wrongRev = append(wrongRev, source+" spec commit does not match the producer job")
		}
		if c.ExecutionPlanHash != "" && in.ExecutionPlanHash != "" && c.ExecutionPlanHash != in.ExecutionPlanHash {
			wrongRev = append(wrongRev, source+" execution plan hash does not match the producer job")
		}
		if c.ExecutionIdentityKey != "" && in.ExecutionIdentityKey != "" && c.ExecutionIdentityKey != in.ExecutionIdentityKey {
			wrongRev = append(wrongRev, source+" execution identity does not match the producer job")
		}
	}

	rep := in.Report
	reportContract := rep.Contract
	if rep.JobID != "" && rep.JobID != in.JobID {
		wrongRev = append(wrongRev, "quality report job id does not match the producer job")
	}
	if rep.Pipeline != "" && in.Pipeline != "" && rep.Pipeline != in.Pipeline {
		wrongRev = append(wrongRev, "quality report pipeline does not match the producer job")
	}
	if rep.OutputCommit != "" && rep.OutputCommit != in.OutputCommit {
		wrongRev = append(wrongRev, "quality report output commit does not match the source revision")
	}
	checkIdentity(in.ExpectedContract, "job quality contract")
	checkIdentity(reportContract, "quality report contract")

	if reportContract != nil {
		if err := VerifyReportContract(rep); err != nil {
			mismatch = append(mismatch, err.Error())
		}
		if reportContract.ReportHash != "" && reportContract.ReportHash != in.ReportHash {
			mismatch = append(mismatch, fmt.Sprintf("quality report hash mismatch: computed %s, recorded %s",
				in.ReportHash, reportContract.ReportHash))
		}
		if reportContract.SchemaVersion > ContractSchemaVersion {
			mismatch = append(mismatch, "quality report contract schemaVersion is unsupported")
		}
	}
	if expected := in.ExpectedContract; expected != nil {
		if expected.SchemaVersion > ContractSchemaVersion {
			mismatch = append(mismatch, "job quality contract schemaVersion is unsupported")
		}
		if expected.ReportHash != "" && expected.ReportHash != in.ReportHash {
			mismatch = append(mismatch, fmt.Sprintf("job quality contract report hash mismatch: computed %s, recorded %s",
				in.ReportHash, expected.ReportHash))
		}
		if expected.Required && expected.ReportHash == "" {
			mismatch = append(mismatch, "job quality contract is missing its expected report hash")
		}
		if reportContract == nil && expected.Required {
			mismatch = append(mismatch, "quality report is missing its contract binding")
		}
		if expected.PolicyHash != "" {
			if reportContract != nil && reportContract.PolicyHash != "" && reportContract.PolicyHash != expected.PolicyHash {
				mismatch = append(mismatch, fmt.Sprintf("quality policy hash mismatch: computed %s, recorded %s",
					expected.PolicyHash, reportContract.PolicyHash))
			}
			if reportContract != nil && reportContract.PolicyHash == "" && expected.Required {
				mismatch = append(mismatch, "quality report contract is missing its policy hash")
			}
		}
		if len(mismatch) == 0 && in.DeclaredPolicyHash != "" && in.DeclaredPolicyHash != expected.PolicyHash && expected.PolicyHash != "" {
			mismatch = append(mismatch, fmt.Sprintf("quality policy hash does not match the recorded pipeline quality declaration: computed %s, contract %s",
				in.DeclaredPolicyHash, expected.PolicyHash))
		}
	}
	if reportContract != nil && in.ExpectedContract == nil {
		mismatch = append(mismatch, "job record is missing the expected quality contract")
	}
	if len(mismatch) == 0 && in.SummaryState != "" {
		summaryPassed := SummaryPassed(in.SummaryState)
		summaryFailed := SummaryRejected(in.SummaryState)
		if (summaryPassed && !rep.Passed) || (summaryFailed && rep.Passed) {
			mismatch = append(mismatch, fmt.Sprintf("quality report outcome does not match the persisted job quality summary %q", in.SummaryState))
		}
	}
	if len(mismatch) == 0 && in.ExpectedContract != nil && in.ExpectedContract.Outcome != "" {
		reportOutcome := OutcomeFailed
		if rep.Passed {
			reportOutcome = OutcomePassed
		}
		if in.ExpectedContract.Outcome != reportOutcome {
			mismatch = append(mismatch, fmt.Sprintf("quality contract outcome mismatch: recorded %s, report %s",
				in.ExpectedContract.Outcome, reportOutcome))
		}
	}
	if len(mismatch) == 0 {
		out.MirrorChecked = true
		switch {
		case in.MirrorAvailable && in.Mirror != nil:
			if mh, herr := ReportHash(*in.Mirror); herr != nil || mh != in.ReportHash {
				mismatch = append(mismatch, "protected quality evidence mirror does not match the primary quality report")
			} else {
				out.MirrorMatched = true
			}
		case in.MirrorError != "":
			mismatch = append(mismatch, "protected quality evidence mirror is unreadable")
		}
	}

	out.WrongRevision = wrongRev
	out.Mismatch = mismatch
	switch {
	case len(wrongRev) > 0:
		out.EvidenceState = OutcomeWrongRevision
	case len(mismatch) > 0:
		out.EvidenceState = OutcomeMismatchedHash
	default:
		out.EvidenceState = EvidenceStateForReportOutcome(rep.Passed)
	}
	return out
}

// JoinReasons renders detailed verifier issues into a stable single-line
// reason body for edge-specific gap/check text.
func JoinReasons(parts []string) string {
	return strings.Join(parts, "; ")
}
