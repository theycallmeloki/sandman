package promotion

import (
	"sort"
	"strings"

	"sandman/internal/assessment"
	"sandman/internal/disposition"
)

// DispositionGateIssue is one fail-closed error discovered while scanning a
// durable disposition for one producer. The daemon scan owns I/O; the gate
// consumes structured issues.
type DispositionGateIssue struct {
	Code   string
	Reason string
}

// DispositionGateJob is the surviving durable job identity evidence used to
// cross-check a disposition. Present is false when the job record is missing.
type DispositionGateJob struct {
	Present         bool
	State           string
	DispositionID   string
	DispositionHash string
}

// DispositionGateAssessment is the surviving immutable assessment evidence
// used to cross-check a disposition.
type DispositionGateAssessment struct {
	Present             bool
	SubjectJobID        string
	SubjectOutputCommit string
	ExecutionState      string
	ExecutionOutcome    string
}

// DispositionGateInput is the structured evidence for one managed producer's
// promotion eligibility decision over its durable disposition. All daemon I/O
// (scanning, job/assessment loading, commit digest/lifecycle/head lookup) is
// resolved by the caller before invoking the pure gate.
type DispositionGateInput struct {
	JobID                   string
	ProducerOutputCommit    string
	ProducerPipeline        string
	ProducerPipelineVersion int
	ProducerRecordAvailable bool
	SourceRepo              string
	SourceCommit            string
	Issues                  []DispositionGateIssue
	Records                 []*disposition.Record
	// Commit evidence for the output commit.
	CommitLifecycle     string
	CurrentCommitDigest string
	// BranchHeadMatchesSource is true when the managed output commit advanced
	// its branch head (the caller resolves this only for non-finished
	// lifecycles, matching the promotion lifecycle invariant).
	BranchHeadMatchesSource bool
	Job                     *DispositionGateJob
	Assessment              *DispositionGateAssessment
}

// DispositionGateResult is the structured promotion gate verdict over one
// durable producer disposition. Blocked is never false for a managed producer
// whose disposition is missing, unreadable, unsupported, conflicting,
// mismatched, unknown, failed, partial, or abandoned.
type DispositionGateResult struct {
	Blocked bool
	Status  string
	Reasons []string
	Detail  string
}

// EvaluateDispositionGate combines durable disposition evidence with the
// surviving commit/job/assessment evidence for one producer. It translates
// the recorded disposition verdict into the stable promotion blocking
// vocabulary without re-running the settlement classifier.
func EvaluateDispositionGate(in DispositionGateInput) DispositionGateResult {
	jobID := in.JobID
	var addList []string
	add := func(code string) {
		if code == "" {
			return
		}
		for _, existing := range addList {
			if existing == code {
				return
			}
		}
		addList = append(addList, code)
	}
	detail := ""
	status := ""
	issues := in.Issues
	recs := in.Records
	if len(issues) > 0 {
		for _, issue := range issues {
			add(issue.Code)
			if issue.Reason != "" {
				detail = joinNonEmptyText(detail, "; ", issue.Code+": "+issue.Reason)
			}
		}
		status = OutcomeUnavailable
		sort.Strings(addList)
		return DispositionGateResult{Blocked: true, Status: status, Reasons: addList, Detail: detail}
	}
	if len(recs) > 1 {
		add("producer_disposition_conflict")
		return DispositionGateResult{
			Blocked: true, Status: OutcomeUnavailable, Reasons: addList,
			Detail: "multiple durable producer dispositions exist for this producer",
		}
	}
	if len(recs) == 0 {
		add("producer_disposition_missing")
		if !in.ProducerRecordAvailable {
			add("producer_state_missing")
			add("producer_record_deleted")
		}
		return DispositionGateResult{
			Blocked: true, Status: OutcomeUnavailable, Reasons: addList,
			Detail: "required durable producer disposition is missing for managed output revision",
		}
	}
	rec := recs[0]
	if rec.OutputCommit != in.SourceCommit || rec.Repo != in.SourceRepo {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition subject does not match the source revision")
	}
	if dispositionJobID(rec) != jobID {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition job identity does not match the producer")
	}
	if rec.Ownership != disposition.OwnershipManaged {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition ownership is not managed for a managed output revision")
	}
	if !in.ProducerRecordAvailable {
		add("producer_record_deleted")
	}
	if in.ProducerOutputCommit != "" && in.ProducerOutputCommit != rec.OutputCommit {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition output commit does not match the producer job")
	}
	if in.ProducerPipeline != "" && rec.Producer.Pipeline != "" && in.ProducerPipeline != rec.Producer.Pipeline {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition pipeline does not match the producer job")
	}
	if in.ProducerPipelineVersion != 0 && rec.Producer.PipelineVersion != 0 && in.ProducerPipelineVersion != rec.Producer.PipelineVersion {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition pipeline version does not match the producer job")
	}
	// Commit identity digest, when recorded, must still bind the commit record.
	if rec.Digests.Commit != nil && *rec.Digests.Commit != "" {
		if in.CurrentCommitDigest != "" && in.CurrentCommitDigest != *rec.Digests.Commit {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition commit digest does not match the durable commit record")
		}
	}
	// Job anchors and terminal state must agree with the disposition when the
	// job record survives.
	if in.Job != nil && in.Job.Present {
		if in.Job.DispositionID != "" && in.Job.DispositionID != rec.ID {
			add("producer_disposition_conflict")
			detail = joinNonEmptyText(detail, "; ", "job dispositionId anchor does not match the durable disposition record")
		}
		if in.Job.DispositionHash != "" && in.Job.DispositionHash != rec.RecordHash {
			add("producer_disposition_conflict")
			detail = joinNonEmptyText(detail, "; ", "job dispositionHash anchor does not match the durable disposition record")
		}
		if in.Job.State != "" && rec.Execution.State != "" && in.Job.State != rec.Execution.State {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition execution state does not match the durable job record")
		}
	}
	if in.Assessment != nil && in.Assessment.Present {
		ar := in.Assessment
		if ar.SubjectJobID != "" && ar.SubjectJobID != jobID {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition and revision assessment job identities differ")
		}
		if ar.SubjectOutputCommit != "" && ar.SubjectOutputCommit != rec.OutputCommit {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition and revision assessment output commits differ")
		}
		if ar.ExecutionState != "" && rec.Execution.State != "" &&
			ar.ExecutionState != rec.Execution.State {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition execution state does not match the revision assessment")
		}
		if ar.ExecutionOutcome != "" && rec.Execution.Outcome != "" {
			wantOutcome := assessment.OutcomeSuccess
			switch rec.Execution.State {
			case disposition.StateFailure:
				if rec.Execution.Datums.PartialOutput || rec.Completeness == disposition.CompletenessPartial {
					wantOutcome = assessment.OutcomePartial
				} else {
					wantOutcome = assessment.OutcomeFailure
				}
			case disposition.StateKilled, disposition.StateSkipped:
				wantOutcome = assessment.OutcomeFailure
			}
			if ar.ExecutionOutcome != wantOutcome {
				add("producer_disposition_mismatch")
				detail = joinNonEmptyText(detail, "; ", "producer disposition execution outcome does not match the revision assessment")
			}
		}
	}
	// Commit lifecycle cross-check. A disposition may never claim a published
	// finished revision when the durable commit is abandoned/retained/open, or
	// vice versa.
	actualLifecycle := in.CommitLifecycle
	dispLifecycle := rec.Publication.OutputCommitLifecycle
	if !dispositionLifecycleCompatible(dispLifecycle, actualLifecycle) {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition publication lifecycle does not match the managed output commit")
	}
	if rec.Publication.Outcome == disposition.PubPublished {
		if dispLifecycle != disposition.LifecycleFinished || actualLifecycle != disposition.LifecycleFinished {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition claims a published revision whose output commit is not finished")
		}
	} else if rec.Publication.Outcome == disposition.PubRetained {
		if dispLifecycle != disposition.LifecycleRetained {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition retention does not match its lifecycle")
		}
	} else if rec.Publication.Outcome == disposition.PubSuppressed || rec.Publication.Outcome == disposition.PubQuarantined {
		if dispLifecycle != disposition.LifecycleAbandoned {
			add("producer_disposition_mismatch")
			detail = joinNonEmptyText(detail, "; ", "producer disposition non-publication does not match its lifecycle")
		}
	} else {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition publication outcome is unknown")
	}
	if actualLifecycle != disposition.LifecycleFinished && in.BranchHeadMatchesSource {
		add("producer_disposition_mismatch")
		detail = joinNonEmptyText(detail, "; ", "producer disposition is non-publishing but the managed output commit advanced the branch")
	}

	negative := false
	failedStatus := false
	addNegative := func(code string) {
		add(code)
		negative = true
		failedStatus = true
	}
	addBlocking := func() {
		for _, r := range dispositionReasonCodes(rec) {
			r = strings.TrimSpace(r)
			if r == "" || len(r) > 128 {
				continue
			}
			add(r)
		}
	}
	switch rec.Completeness {
	case disposition.CompletenessComplete:
		if rec.Execution.State != disposition.StateSuccess {
			add("producer_disposition_mismatch")
			switch rec.Execution.State {
			case disposition.StateFailure:
				addNegative("producer_failed")
			case disposition.StateKilled:
				addNegative("producer_killed")
			case disposition.StateSkipped:
				addNegative("producer_skipped")
			default:
				add("producer_state_" + rec.Execution.State)
			}
		}
		if rec.Execution.Outcome != "success" {
			add("producer_disposition_mismatch")
		}
		if rec.Execution.Datums.PartialOutput {
			add("producer_disposition_mismatch")
			addNegative("partial_output")
			addNegative("producer_failed")
		}
		if rec.Publication.Outcome != disposition.PubPublished || dispLifecycle != disposition.LifecycleFinished {
			addNegative("not_published")
		}
		switch rec.Quality.EvidenceState {
		case disposition.QualityPassed, disposition.QualityAbsentPolicy:
		case disposition.QualityFailed:
			add("producer_disposition_mismatch")
			addNegative("quality_rejected")
		case disposition.QualityUnavailable:
			add("quality_evidence_unavailable")
		case disposition.QualityWrongRevision:
			add("quality_evidence_wrong_revision")
		case disposition.QualityMismatchedHash:
			add("quality_evidence_mismatched_hash")
		default:
			add("producer_disposition_unknown")
			add("quality_evidence_unavailable")
		}
	case disposition.CompletenessPartial:
		addNegative("partial_output")
		addNegative("producer_failed")
		addBlocking()
		if rec.Publication.Outcome != disposition.PubPublished && rec.Publication.Outcome != disposition.PubRetained &&
			rec.Publication.Outcome != disposition.PubQuarantined {
			addNegative("not_published")
		}
	case disposition.CompletenessFailed:
		addBlocking()
		if rec.Execution.Datums.PartialOutput {
			addNegative("partial_output")
			addNegative("producer_failed")
		}
		if len(rec.BlockingReasons) == 0 && rec.Reason.Code == "" {
			addNegative("producer_failed")
		}
		if rec.Publication.Outcome != disposition.PubPublished && rec.Publication.Outcome != disposition.PubRetained {
			add("not_published")
		}
		if rec.Quality.EvidenceState == disposition.QualityFailed {
			add("quality_rejected")
		}
		// Completeness failed means the producer is ineligible even if its
		// blockingReasons only carry a quality/disposition code.
		negative = true
		failedStatus = true
	case disposition.CompletenessAbandoned:
		addBlocking()
		if rec.Execution.State == disposition.StateKilled {
			add("producer_killed")
		}
		if rec.Reason.Code == "producer_cancelled" || rec.Execution.State == disposition.StateKilled {
			if rec.Reason.Code == "producer_cancelled" {
				add("producer_cancelled")
			}
		}
		if rec.Publication.Outcome != disposition.PubPublished {
			add("not_published")
		}
		negative = true
		failedStatus = true
	case disposition.CompletenessUnknown:
		add("producer_disposition_unknown")
		addBlocking()
		if rec.Execution.State != "" && rec.Execution.State != disposition.StateSuccess && rec.Execution.State != disposition.StateUnknown && rec.Execution.State != disposition.StateMissing {
			switch rec.Execution.State {
			case disposition.StateFailure:
				add("producer_failed")
			case disposition.StateKilled:
				add("producer_killed")
			case disposition.StateSkipped:
				add("producer_skipped")
			}
		}
		if !in.ProducerRecordAvailable {
			add("producer_record_deleted")
		}
	default:
		add("producer_disposition_unknown")
	}
	if negative {
		// Preserve explicit state failure codes even for failed completeness.
		switch rec.Execution.State {
		case disposition.StateFailure:
			add("producer_failed")
		case disposition.StateKilled:
			add("producer_killed")
		case disposition.StateSkipped:
			add("producer_skipped")
		}
	}
	if failedStatus || negative {
		status = OutcomeFailed
	} else if status == "" {
		status = OutcomeUnavailable
	} else {
		status = OutcomeUnavailable
	}
	if len(addList) == 0 {
		return DispositionGateResult{}
	}
	sort.Strings(addList)
	if detail == "" {
		detail = "producer disposition blocks promotion: " + strings.Join(addList, ", ")
	}
	return DispositionGateResult{Blocked: true, Status: status, Reasons: addList, Detail: detail}
}

func dispositionJobID(rec *disposition.Record) string {
	if rec == nil {
		return ""
	}
	if rec.Producer.JobID != "" {
		return rec.Producer.JobID
	}
	if rec.Producer.Kind == disposition.ProducerManualCommit {
		return rec.OutputCommit
	}
	return ""
}

func dispositionReasonCodes(rec *disposition.Record) []string {
	if rec == nil {
		return nil
	}
	out := make([]string, 0, len(rec.BlockingReasons)+1)
	out = append(out, rec.BlockingReasons...)
	if rec.Completeness != disposition.CompletenessComplete && rec.Reason.Code != "" {
		out = append(out, rec.Reason.Code)
	}
	return out
}

func dispositionLifecycleCompatible(disp, actual string) bool {
	if disp == actual {
		return true
	}
	// A discarded commit is cleanup acknowledgement of an abandoned managed
	// commit; the producer disposition remains the immutable abandonment.
	if disp == disposition.LifecycleAbandoned && actual == disposition.LifecycleDiscarded {
		return true
	}
	return false
}

func joinNonEmptyText(a, sep, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + sep + b
}
