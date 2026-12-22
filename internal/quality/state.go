package quality

// Central quality-state vocabulary conversion helpers.
//
// The quality evidence state vocabulary (absent_policy, passed, failed,
// unavailable, wrong_revision, mismatched_hash) is shared by revision
// assessments, producer dispositions, provenance records, and promotion
// eligibility. Callers must not carry their own switch tables: every
// conversion into this vocabulary goes through the helpers below so an
// unknown or corrupt state always fails closed as unavailable.

// Persisted job quality summary states that are not part of the evidence-state
// vocabulary but are projected into it.
const (
	SummaryQuarantined      = "quarantined"
	SummaryQuarantineFailed = "quarantine_failed"
)

// NormalizeEvidenceState canonicalizes a quality evidence state string into
// the shared evidence-state vocabulary. Unknown or empty states fail closed as
// unavailable; explicit absent_policy is preserved.
func NormalizeEvidenceState(state string) string {
	switch state {
	case OutcomeAbsentPolicy:
		return OutcomeAbsentPolicy
	case OutcomePassed:
		return OutcomePassed
	case OutcomeFailed:
		return OutcomeFailed
	case OutcomeWrongRevision:
		return OutcomeWrongRevision
	case OutcomeMismatchedHash:
		return OutcomeMismatchedHash
	default:
		return OutcomeUnavailable
	}
}

// SummaryPassed reports whether a persisted job quality summary state records
// a passing quality evaluation.
func SummaryPassed(state string) bool {
	return state == OutcomePassed
}

// SummaryRejected reports whether a persisted job quality summary state
// records a quality rejection (failed, quarantined, or quarantine failed).
func SummaryRejected(state string) bool {
	switch state {
	case OutcomeFailed, SummaryQuarantined, SummaryQuarantineFailed:
		return true
	}
	return false
}

// SummaryEvidenceState maps a persisted job quality summary state into the
// canonical evidence-state vocabulary. Legacy or unrecognized summary states
// (including an empty state) use the recorded pass/fail flag.
func SummaryEvidenceState(state string, passedFallback bool) string {
	switch {
	case SummaryPassed(state):
		return OutcomePassed
	case SummaryRejected(state):
		return OutcomeFailed
	case state == OutcomeUnavailable:
		return OutcomeUnavailable
	default:
		if passedFallback {
			return OutcomePassed
		}
		return OutcomeFailed
	}
}

// EvidenceStateForReportOutcome returns the evidence state for a verified
// quality report outcome.
func EvidenceStateForReportOutcome(passed bool) string {
	if passed {
		return OutcomePassed
	}
	return OutcomeFailed
}

// ReportOutcomeForEvidenceState returns the report outcome ("passed"/"failed")
// recorded by a contract for an evidence state, if determinable. It returns ""
// for states that are not verified report outcomes.
func ReportOutcomeForEvidenceState(state string) string {
	switch state {
	case OutcomePassed:
		return OutcomePassed
	case OutcomeFailed:
		return OutcomeFailed
	}
	return ""
}
