package promotion

import (
	"fmt"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/quality"
)

// AssessmentEligibility is the promotion-consumer projection of one immutable
// revision assessment. It preserves the stable promotion producer reason
// vocabulary (C1/C2) while the assessment remains the authoritative decision
// source.
type AssessmentEligibility struct {
	Eligible        bool
	Classification  string
	Status          string
	QualityState    string
	BlockingReasons []string
}

// EvaluateAssessment projects an assessment's classification, eligibility,
// reasons, and quality evidence state into the promotion producer/validation
// vocabulary. A nil assessment fails closed as unavailable.
func EvaluateAssessment(a *assessment.Assessment) AssessmentEligibility {
	if a == nil {
		return AssessmentEligibility{
			Status:          OutcomeUnavailable,
			BlockingReasons: []string{"assessment_unavailable"},
		}
	}
	out := AssessmentEligibility{
		Eligible:        a.ProductionEligible,
		Classification:  a.Classification,
		QualityState:    quality.NormalizeEvidenceState(a.Quality.EvidenceState),
		BlockingReasons: []string{},
	}
	seen := map[string]bool{}
	for _, r := range a.Reasons {
		if !r.Blocking {
			continue
		}
		code := promotionReasonCode(r.Code)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out.BlockingReasons = append(out.BlockingReasons, code)
	}
	sort.Strings(out.BlockingReasons)
	if !out.Eligible && len(out.BlockingReasons) == 0 {
		out.BlockingReasons = append(out.BlockingReasons, "assessment_unverified")
	}
	out.Status = eligibilityStatus(a, out.BlockingReasons)
	return out
}

func promotionReasonCode(code string) string {
	switch code {
	case assessment.ReasonProducerFailed:
		return "producer_failed"
	case assessment.ReasonProducerKilled:
		return "producer_killed"
	case assessment.ReasonProducerSkipped:
		return "producer_skipped"
	case assessment.ReasonPartialOutput:
		return "partial_output"
	case assessment.ReasonQualityRejected:
		return "quality_rejected"
	case assessment.ReasonQualityEvidenceUnavailable:
		return "quality_evidence_unavailable"
	case assessment.ReasonQualityWrongRevision:
		return "quality_evidence_wrong_revision"
	case assessment.ReasonQualityMismatchedHash:
		return "quality_evidence_mismatched_hash"
	case assessment.ReasonManifestMissing:
		return "manifest_missing"
	case "":
		return ""
	default:
		// Additional assessment evidence/classification codes (for example
		// not_published or output_commit_unfinished) remain stable blocking
		// reasons for the promotion consumer.
		return code
	}
}

func eligibilityStatus(a *assessment.Assessment, reasons []string) string {
	if len(reasons) == 0 && a.ProductionEligible {
		return OutcomePassed
	}
	switch a.Classification {
	case assessment.ClassificationQualityRejected, assessment.ClassificationExecutionFailed:
		return OutcomeFailed
	}
	for _, r := range reasons {
		switch r {
		case "producer_failed", "producer_killed", "producer_skipped", "partial_output",
			"quality_rejected", "not_published", "output_commit_unfinished",
			"output_commit_unpublished", "no_output_commit", "zero_datum_empty":
			return OutcomeFailed
		}
	}
	if a.Classification == assessment.ClassificationNoOutput {
		return OutcomeFailed
	}
	return OutcomeUnavailable
}

// EligibilityReasonSource identifies the authoritative rule family that
// contributed a producer blocking code. The wire/API projection remains the
// sorted Code list; source is structured attribution for callers and tests.
type EligibilityReasonSource string

const (
	ReasonSourceAssessment  EligibilityReasonSource = "assessment"
	ReasonSourceDisposition EligibilityReasonSource = "disposition"
	ReasonSourceQuality     EligibilityReasonSource = "quality"
	ReasonSourceProducer    EligibilityReasonSource = "producer"
	ReasonSourceManifest    EligibilityReasonSource = "manifest"
)

// EligibilityReason is one structured blocking reason for a producer.
type EligibilityReason struct {
	Code   string
	Source EligibilityReasonSource
}

// ProducerEligibilityCheck is the producer:<jobId> validation check decision
// derived by the component. The daemon edge expands it into the API check
// with the existing ID, Kind, Pipeline, Required, Reason and Evidence shape.
type ProducerEligibilityCheck struct {
	Status string
	Detail string
}

// ProducerEligibilityInput is the structured evidence for one producer job's
// promotion eligibility decision. The daemon gathers I/O evidence (persisted
// assessment acquisition, quality report verification, disposition scan) and
// this component owns the combined eligibility verdict, reasons, producer
// check decision, and quality-state anchor enforcement.
type ProducerEligibilityInput struct {
	JobID             string
	State             string
	PartialOutput     bool
	Datums            client.PromotionDatumCounts
	ManifestAvailable bool
	SummaryState      string

	// QualityState is the verified durable quality evidence state and
	// QualityChecked reports whether the quality verifier already emitted a
	// check (passed or blocking) for this producer.
	QualityState   string
	QualityChecked bool
	// QualityCheckBlocked reports whether an earlier quality check already
	// blocks validation. PriorBlockingCheck carries provenance-only blocking
	// checks that suppress redundant producer ineligibility checks for
	// unmanaged sources.
	QualityCheckBlocked bool
	PriorBlockingCheck  bool

	ReportHashAvailable bool
	CurrentReportHash   string

	// Assessment is the persisted or legacy-derived revision assessment, or
	// nil for a non-terminal producer. AssessmentPersisted selects the
	// persisted origin/id/hash and quality-report anchor enforcement.
	Assessment           *assessment.Assessment
	AssessmentPersisted  bool
	AssessmentLoadReason string

	// ProducerManaged marks a job-managed output revision. Managed producers
	// require durable producer disposition evidence; nil or empty evidence
	// fails closed in this component even if a caller omitted the gate.
	ProducerManaged bool
	// DispositionEvidence is the structured durable disposition gate evidence
	// for a managed producer. The component evaluates the gate itself so
	// missing, unknown, mismatched, deleted, or conflicting evidence is
	// integrated into the authoritative producer verdict and precedence.
	DispositionEvidence *DispositionGateInput
}

// ProducerEligibilityResult is the authoritative combined eligibility result
// for one producer. It preserves the plan producer fields and blocking reason
// vocabulary while exposing structured reason attribution and the producer
// check decision.
type ProducerEligibilityResult struct {
	Eligible                      bool
	AssessmentOrigin              string
	AssessmentID                  string
	AssessmentHash                string
	Classification                string
	ProductionEligible            bool
	QualityState                  string
	AssessmentStatus              string
	Reasons                       []EligibilityReason
	BlockingReasons               []string
	Check                         *ProducerEligibilityCheck
	SynthesizeQualityFailureCheck bool
}

// EvaluateProducerEligibility is the single authoritative producer promotion
// eligibility decision. It combines the revision assessment projection with
// verified quality evidence, manifest availability, producer terminal state,
// and the durable disposition gate, preserving the stable blocking reason
// vocabulary and status selection of the promotion plan API.
func EvaluateProducerEligibility(in ProducerEligibilityInput) ProducerEligibilityResult {
	res := ProducerEligibilityResult{
		Eligible:         true,
		QualityState:     quality.NormalizeEvidenceState(in.QualityState),
		AssessmentStatus: OutcomeUnavailable,
		Reasons:          []EligibilityReason{},
		BlockingReasons:  []string{},
	}
	if in.QualityState == "" {
		res.QualityState = ""
	}
	ordered := []EligibilityReason{}
	seen := map[string]int{}
	add := func(code string, source EligibilityReasonSource) {
		if code == "" {
			return
		}
		if idx, ok := seen[code]; ok {
			// Duplicate codes keep the most authoritative contributor's
			// source: assessment > disposition > producer > quality > manifest.
			if eligibilityReasonSourceRank(source) < eligibilityReasonSourceRank(ordered[idx].Source) {
				ordered[idx].Source = source
			}
			return
		}
		seen[code] = len(ordered)
		ordered = append(ordered, EligibilityReason{Code: code, Source: source})
	}
	codes := func() []string {
		out := make([]string, 0, len(ordered))
		for _, r := range ordered {
			out = append(out, r.Code)
		}
		return out
	}

	if in.AssessmentLoadReason != "" {
		res.Eligible = false
		add(in.AssessmentLoadReason, ReasonSourceAssessment)
		res.AssessmentOrigin = client.AssessmentOriginAbsent
		res.Classification = assessment.ClassificationUnverified
		res.ProductionEligible = false
	} else if in.Assessment != nil {
		eval := EvaluateAssessment(in.Assessment)
		res.AssessmentStatus = eval.Status
		if !eval.Eligible {
			res.Eligible = false
		}
		if in.AssessmentPersisted {
			res.AssessmentOrigin = client.AssessmentOriginPersisted
			res.AssessmentID = in.Assessment.ID
			res.AssessmentHash = in.Assessment.AssessmentHash
		} else {
			res.AssessmentOrigin = client.AssessmentOriginLegacyDerived
		}
		res.Classification = in.Assessment.Classification
		res.ProductionEligible = in.Assessment.ProductionEligible
		for _, reason := range eval.BlockingReasons {
			add(reason, ReasonSourceAssessment)
		}
		// A persisted assessment anchors the evidence it evaluated. If the
		// durable quality report was replaced or removed after the assessment
		// was sealed, fail closed rather than trusting the stale eligibility
		// decision.
		if in.AssessmentPersisted &&
			in.Assessment.Quality.ReportHash != nil && *in.Assessment.Quality.ReportHash != "" {
			anchor := *in.Assessment.Quality.ReportHash
			switch {
			case !in.ReportHashAvailable:
				res.Eligible = false
				add("quality_evidence_unavailable", ReasonSourceQuality)
			case in.CurrentReportHash != anchor:
				res.Eligible = false
				add("quality_evidence_mismatched_hash", ReasonSourceQuality)
				if res.QualityState == "" || res.QualityState == quality.OutcomePassed || res.QualityState == quality.OutcomeAbsentPolicy {
					res.QualityState = quality.OutcomeMismatchedHash
				}
			}
		}
	}

	// Durable producer disposition is a required fail-closed input for every
	// job-managed output revision. Unmanaged/manual revisions have no
	// disposition requirement. The pure gate owns anchor/integrity/lifecycle
	// checks and recorded-verdict translation; this component owns the
	// combined producer eligibility decision and outcome precedence.
	var disposition *DispositionGateResult
	if in.ProducerManaged {
		if in.DispositionEvidence == nil {
			disposition = &DispositionGateResult{
				Blocked: true,
				Status:  OutcomeUnavailable,
				Reasons: []string{"producer_disposition_missing"},
				Detail:  "required durable producer disposition evidence is missing",
			}
		} else {
			gate := EvaluateDispositionGate(*in.DispositionEvidence)
			if gate.Blocked {
				disposition = &gate
			}
		}
	}
	dispositionBlocked := disposition != nil && disposition.Blocked
	if dispositionBlocked {
		res.Eligible = false
		for _, reason := range disposition.Reasons {
			add(reason, ReasonSourceDisposition)
		}
	}

	blockingCheckAdded := in.PriorBlockingCheck || in.QualityCheckBlocked
	producerCheckAdded := false
	if in.State != "success" {
		res.Eligible = false
		code := "producer_state_" + in.State
		status := OutcomeFailed
		switch in.State {
		case "failure":
			code = "producer_failed"
			if quality.SummaryRejected(in.SummaryState) || res.QualityState == quality.OutcomeFailed {
				add("quality_rejected", ReasonSourceQuality)
			}
		case "killed":
			code = "producer_killed"
		case "skipped":
			code = "producer_skipped"
		case "running":
			code = "producer_running"
			status = OutcomeUnavailable
		case "queued":
			code = "producer_queued"
			status = OutcomeUnavailable
		default:
			if in.State == "" {
				code = "producer_state_unknown"
			}
			status = OutcomeUnavailable
		}
		add(code, ReasonSourceProducer)
		if in.PartialOutput {
			add("partial_output", ReasonSourceProducer)
		}
		detail := fmt.Sprintf("%s (state=%s, datums total=%d processed=%d recovered=%d failed=%d skipped=%d)",
			code, in.State, in.Datums.Total, in.Datums.Processed, in.Datums.Recovered, in.Datums.Failed, in.Datums.Skipped)
		if in.PartialOutput {
			detail += "; partial_output: partial output revision"
		}
		if in.SummaryState == "" {
			detail += "; quality evidence absent"
		}
		if reasonCodes := codes(); len(reasonCodes) > 0 {
			detail += "; assessment reasons: " + strings.Join(reasonCodes, ", ")
		}
		if dispositionBlocked {
			status = stricterOutcomeStatus(status, disposition.Status)
		}
		if dispositionBlocked && disposition.Detail != "" {
			detail += "; disposition: " + disposition.Detail
		}
		res.Check = &ProducerEligibilityCheck{Status: status, Detail: detail}
		blockingCheckAdded = true
		producerCheckAdded = true
	}
	if res.QualityState == quality.OutcomeFailed || quality.SummaryRejected(in.SummaryState) {
		res.Eligible = false
		add("quality_rejected", ReasonSourceQuality)
		if !in.QualityChecked {
			res.SynthesizeQualityFailureCheck = true
			blockingCheckAdded = true
		}
	}
	switch res.QualityState {
	case quality.OutcomeUnavailable:
		res.Eligible = false
		add("quality_evidence_unavailable", ReasonSourceQuality)
	case quality.OutcomeWrongRevision:
		res.Eligible = false
		add("quality_evidence_wrong_revision", ReasonSourceQuality)
	case quality.OutcomeMismatchedHash:
		res.Eligible = false
		add("quality_evidence_mismatched_hash", ReasonSourceQuality)
	}
	if !in.ManifestAvailable {
		res.Eligible = false
		add("manifest_missing", ReasonSourceManifest)
	}
	if !res.Eligible && !producerCheckAdded && (!blockingCheckAdded || dispositionBlocked) {
		status := res.AssessmentStatus
		if dispositionBlocked {
			status = stricterOutcomeStatus(status, disposition.Status)
		}
		if status == "" || status == OutcomePassed {
			status = OutcomeUnavailable
		}
		detail := "producer ineligible under revision assessment"
		if reasonCodes := codes(); len(reasonCodes) > 0 {
			detail += ": " + strings.Join(reasonCodes, ", ")
		}
		if dispositionBlocked && disposition.Detail != "" {
			detail += "; disposition: " + disposition.Detail
		}
		res.Check = &ProducerEligibilityCheck{Status: status, Detail: detail}
	}

	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Code < ordered[j].Code })
	res.Reasons = ordered
	res.BlockingReasons = make([]string, 0, len(ordered))
	for _, r := range ordered {
		res.BlockingReasons = append(res.BlockingReasons, r.Code)
	}
	return res
}

func eligibilityReasonSourceRank(source EligibilityReasonSource) int {
	switch source {
	case ReasonSourceAssessment:
		return 0
	case ReasonSourceDisposition:
		return 1
	case ReasonSourceProducer:
		return 2
	case ReasonSourceQuality:
		return 3
	case ReasonSourceManifest:
		return 4
	default:
		return 5
	}
}

// stricterOutcomeStatus selects the more severe validation outcome when a
// producer check combines assessment, disposition, and state evidence:
// failed > unavailable > passed. Unknown/empty statuses lose to every ranked
// outcome. This makes precedence independent of contributor order.
func stricterOutcomeStatus(base, other string) string {
	if outcomeStatusRank(other) > outcomeStatusRank(base) {
		return other
	}
	return base
}

func outcomeStatusRank(status string) int {
	switch status {
	case OutcomeFailed:
		return 3
	case OutcomeUnavailable:
		return 2
	case OutcomePassed:
		return 1
	default:
		return 0
	}
}
