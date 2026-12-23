package revision

import (
	"net/url"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
)

const (
	// DestinationApplyableReason explains an applyable destination plan.
	DestinationApplyableReason = "destination promotion plan is applyable"
	// DestinationBlockedReason explains a non-applyable destination plan.
	DestinationBlockedReason = "destination promotion plan is not applyable"
)

func comparisonBoolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func comparisonReasonCodes(reasons []client.AssessmentReason) string {
	codes := []string{}
	for _, r := range reasons {
		if r.Code != "" {
			codes = append(codes, r.Code)
		}
	}
	return strings.Join(SortedSet(codes), ",")
}

func comparisonAssessmentSide(side *Side) *client.AssessmentSummary {
	if side == nil {
		return nil
	}
	return side.Assessment
}

func comparisonAssessmentChanges(base, head *client.AssessmentSummary) []client.RevisionComparisonAssessmentChange {
	out := []client.RevisionComparisonAssessmentChange{}
	if base == nil || head == nil {
		return out
	}
	type field struct {
		name string
		base string
		head string
	}
	fields := []field{
		{"available", comparisonBoolText(base.Available), comparisonBoolText(head.Available)},
		{"classification", base.Classification, head.Classification},
		{"origin", base.Origin, head.Origin},
		{"productionEligible", comparisonBoolText(base.ProductionEligible), comparisonBoolText(head.ProductionEligible)},
		{"reasons", comparisonReasonCodes(base.Reasons), comparisonReasonCodes(head.Reasons)},
	}
	for _, f := range fields {
		if f.base != f.head {
			out = append(out, client.RevisionComparisonAssessmentChange{Field: f.name, Base: f.base, Head: f.head})
		}
	}
	return out
}

// BuildPromotion derives the Q7 promotion suitability comparison over head and
// optional base assessments plus an optional compact destination plan.
func BuildPromotion(head, base *Side, dest *client.RevisionComparisonDestinationPlan) client.RevisionComparisonPromotion {
	headAssess := comparisonAssessmentSide(head)
	baseAssess := comparisonAssessmentSide(base)
	out := client.RevisionComparisonPromotion{
		Assessment:        client.RevisionComparisonAssessment{Base: baseAssess, Head: headAssess},
		AssessmentChanges: comparisonAssessmentChanges(baseAssess, headAssess),
		Destination:       dest,
	}
	if headAssess != nil {
		out.HeadClassification = headAssess.Classification
		out.HeadProductionEligible = headAssess.ProductionEligible
	}
	out.Evidence = append(out.Evidence, Evidence("provenance", head.Resolved.Ref.Commit,
		"/api/v1/repos/"+url.PathEscape(head.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(head.Resolved.Ref.Commit)+"/provenance", url.Values{}))
	if base != nil {
		out.Evidence = append(out.Evidence, Evidence("provenance", base.Resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(base.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(base.Resolved.Ref.Commit)+"/provenance", url.Values{}))
	}
	if dest != nil {
		out.Evidence = append(out.Evidence, Evidence("promotion-plan", dest.PlanHash,
			"/api/v1/promotions/plan", url.Values{}))
		if dest.Applyable {
			AppendReason(&out.RevisionComparisonAnswer, "destination_applyable", DestinationApplyableReason)
		} else {
			AppendReason(&out.RevisionComparisonAnswer, "destination_blocked", DestinationBlockedReason)
		}
	}

	unknown := false
	if headAssess == nil {
		unknown = true
	} else if !headAssess.Available && !AssessmentExternal(headAssess) {
		unknown = true
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "assessment_unavailable", Subject: head.Resolved.Ref.Commit,
			Message: "head revision assessment evidence is unavailable",
		})
	}
	if base != nil && baseAssess != nil && !baseAssess.Available && !AssessmentExternal(baseAssess) {
		unknown = true
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "assessment_unavailable", Subject: base.Resolved.Ref.Commit,
			Message: "base revision assessment evidence is unavailable",
		})
	}
	switch {
	case AssessmentExternal(headAssess):
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "external_unassessed", "head revision has no producing job and is not assessed")
	case unknown || headAssess == nil || !headAssess.Available:
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "assessment_unavailable", "revision assessment evidence is unavailable")
	case headAssess.Classification == assessment.ClassificationProductionReady && headAssess.ProductionEligible:
		out.Status = client.RevisionComparisonStatusEligible
	default:
		out.Status = client.RevisionComparisonStatusBlocked
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}
