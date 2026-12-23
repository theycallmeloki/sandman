package revision

import (
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
)

func TestBuildPromotionEligibleWithDestination(t *testing.T) {
	base := inputTestSide("base")
	base.Assessment = &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Classification: assessment.ClassificationUnverified,
		ProductionEligible: false, Reasons: []client.AssessmentReason{{Code: "unverified"}},
	}
	head := inputTestSide("head")
	head.Assessment = &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted,
		Classification: assessment.ClassificationProductionReady, ProductionEligible: true,
		Reasons: []client.AssessmentReason{{Code: "ok"}},
	}
	dest := &client.RevisionComparisonDestinationPlan{
		Repo: "data", Branch: "production", PlanHash: "planhash", Applyable: true,
	}
	got := BuildPromotion(head, base, dest)
	if got.Status != client.RevisionComparisonStatusEligible || !got.Complete || got.Truncated {
		t.Fatalf("promotion = %+v", got.RevisionComparisonAnswer)
	}
	if got.HeadClassification != assessment.ClassificationProductionReady || !got.HeadProductionEligible {
		t.Fatalf("head verdict = %+v", got)
	}
	if len(got.AssessmentChanges) != 3 {
		t.Fatalf("assessment changes = %+v", got.AssessmentChanges)
	}
	if got.AssessmentChanges[0].Field != "classification" ||
		got.AssessmentChanges[1].Field != "productionEligible" ||
		got.AssessmentChanges[2].Field != "reasons" {
		t.Fatalf("assessment change order = %+v", got.AssessmentChanges)
	}
	if !comparisonHasReason(got.RevisionComparisonAnswer, "destination_applyable") ||
		len(got.Evidence) != 3 {
		t.Fatalf("reasons=%+v evidence=%+v", got.Reasons, got.Evidence)
	}
}

func TestBuildPromotionUnknownAndExternal(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	head.Assessment = &client.AssessmentSummary{
		Available: false, Origin: client.AssessmentOriginAbsent,
		Classification: assessment.ClassificationUnverified,
	}
	got := BuildPromotion(head, base, nil)
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete ||
		!GapPresent(got.Gaps, "assessment_unavailable") ||
		!comparisonHasReason(got.RevisionComparisonAnswer, "assessment_unavailable") {
		t.Fatalf("promotion = %+v gaps=%+v", got.RevisionComparisonAnswer, got.Gaps)
	}

	head.Assessment = &client.AssessmentSummary{
		Available: false, Origin: client.AssessmentOriginExternal,
		Classification: "external",
	}
	got = BuildPromotion(head, nil, nil)
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "external_unassessed" {
		t.Fatalf("external promotion = %+v", got.RevisionComparisonAnswer)
	}
}

func comparisonHasReason(ans client.RevisionComparisonAnswer, code string) bool {
	for _, r := range ans.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}
