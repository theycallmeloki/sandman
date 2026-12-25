package investigation

import (
	"strings"
	"testing"

	"sandman/client"
)

func baseStages() []client.DatasetJourneyStage {
	return []client.DatasetJourneyStage{
		{Key: client.DatasetJourneyStageDataset, Order: 1, Label: "Dataset", Status: client.DatasetJourneyStatusOK, Summary: "2 files",
			Counts: map[string]int64{"files": 2, "bytes": 10}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageRevision, Order: 2, Label: "Revision", Status: client.DatasetJourneyStatusOK, Summary: "commit", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageJob, Order: 3, Label: "Job", Status: client.DatasetJourneyStatusOK, Summary: "1 producer job(s): success=1 failed/killed=0",
			Counts: map[string]int64{"producers": 1, "success": 1}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageInputs, Order: 4, Label: "Inputs", Status: client.DatasetJourneyStatusOK, Summary: "inputs", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStagePipeline, Order: 5, Label: "Pipeline", Status: client.DatasetJourneyStatusOK, Summary: "pipeline", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageQuality, Order: 6, Label: "Quality", Status: client.DatasetJourneyStatusOK, Summary: "quality outcome passed",
			Counts: map[string]int64{"quarantined": 0}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{},
			Links: []client.DatasetJourneyLink{{Rel: "quality", Href: "#/datasets/data/2222/quality", Mode: client.DatasetJourneyLinkModeSnapshot}}},
		{Key: client.DatasetJourneyStageComparison, Order: 7, Label: "Comparison", Status: client.DatasetJourneyStatusOK, Summary: "comparison",
			Counts: map[string]int64{"changedFiles": 3}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{},
			Links: []client.DatasetJourneyLink{{Rel: "compare", Href: "#/datasets/data/2222/compare?base=1111", Mode: client.DatasetJourneyLinkModeSnapshot}}},
		{Key: client.DatasetJourneyStagePromotion, Order: 8, Label: "Promotion", Status: client.DatasetJourneyStatusOK, Summary: "destination data@prod: applyable=true blocking=0 warnings=0",
			Counts: map[string]int64{"blocking": 0, "warnings": 0, "applyable": 1}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{},
			Links: []client.DatasetJourneyLink{{Rel: "promote", Href: "#/datasets/data/2222/promote", Mode: client.DatasetJourneyLinkModeSnapshot}}},
		{Key: client.DatasetJourneyStageRecoveryRollback, Order: 9, Label: "Recovery", Status: client.DatasetJourneyStatusNotApplicable, Summary: "recovery",
			Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
	}
}

func baseDoc(stages []client.DatasetJourneyStage) client.DatasetJourney {
	return client.DatasetJourney{
		SchemaVersion: client.DatasetJourneySchemaVersion,
		Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "master", Commit: "2222222222222222"},
		Base:          &client.DatasetRevisionRef{Repo: "data", Ref: "main", Commit: "1111111111111111"},
		Destination:   &client.DatasetJourneyDestination{Repo: "data", Ref: "data@prod", Commit: "3333333333333333"},
		Stages:        stages, Gaps: []client.DatasetGap{}, Complete: true,
	}
}

func findStage(stages []client.DatasetJourneyStage, key string) *client.DatasetJourneyStage {
	for i := range stages {
		if stages[i].Key == key {
			return &stages[i]
		}
	}
	return nil
}

func hasLimitation(limitations []string, want string) bool {
	for _, l := range limitations {
		if l == want {
			return true
		}
	}
	return false
}

func nextStepRels(steps []client.DatasetJourneySummaryNextStep) map[string]client.DatasetJourneySummaryNextStep {
	out := map[string]client.DatasetJourneySummaryNextStep{}
	for _, s := range steps {
		out[s.Rel] = s
	}
	return out
}

func TestAssessmentSuccessfulIncompleteKeepsExecutionAndPromotionSeparate(t *testing.T) {
	stages := baseStages()
	q := findStage(stages, client.DatasetJourneyStageQuality)
	q.Status = client.DatasetJourneyStatusNotApplicable
	q.Summary = "quality outcome : 0 producer job(s), 0 report(s), 0 contract evaluation(s)"
	q.Reasons = []client.DatasetJourneyReason{{Code: "no_quality_policy", Blocking: false, Message: "no quality policy, contract, or producer quality evidence applies"}}
	q.Links = []client.DatasetJourneyLink{}
	doc := baseDoc(stages)
	doc.Complete = false // incomplete investigation despite no gaps

	a := Assess(&doc, "", SummaryFacts{CostAvailable: false, CostReason: "cost estimate unavailable"})
	if a.Execution.Status != client.DatasetJourneyExecutionSucceeded || !a.Execution.Succeeded {
		t.Fatalf("execution = %+v, want succeeded", a.Execution)
	}
	if a.Promotion.Status != client.DatasetJourneyPromotionEligible {
		t.Fatalf("promotion = %+v, want eligible", a.Promotion)
	}
	if a.Evidence.Status != client.DatasetJourneyEvidenceIncomplete || a.Evidence.Complete || a.Evidence.QualityPolicyConfigured || a.Evidence.CostAvailable {
		t.Fatalf("evidence = %+v, want incomplete with optional evidence absent", a.Evidence)
	}
	if a.Outcome != client.DatasetJourneyStatusUnknown || !strings.Contains(a.Headline, "Investigation incomplete") {
		t.Fatalf("outcome/headline = %q/%q", a.Outcome, a.Headline)
	}
	if a.CauseKind != client.DatasetJourneyCauseNone || a.Cause != "no execution failure identified" {
		t.Fatalf("cause = %q kind=%q, want no failure", a.Cause, a.CauseKind)
	}
	if !hasLimitation(a.Limitations, "Quality policy not configured") || !hasLimitation(a.Limitations, "Cost estimate unavailable") {
		t.Fatalf("limitations = %v, want explicit optional evidence", a.Limitations)
	}
	steps := nextStepRels(a.NextSteps)
	if len(steps) != 1 {
		t.Fatalf("successful incomplete next steps = %+v, want only evidence-backed compare action", a.NextSteps)
	}
	if _, ok := steps["compare-changes"]; !ok {
		t.Fatalf("successful incomplete next steps missing compare-changes: %+v", a.NextSteps)
	}
}

func TestAssessmentManualRevisionHasNoFabricatedActionOrCause(t *testing.T) {
	stages := baseStages()
	job := findStage(stages, client.DatasetJourneyStageJob)
	job.Status = client.DatasetJourneyStatusNotApplicable
	job.Summary = "unmanaged/manual commit has no producing job"
	job.Counts = map[string]int64{}
	job.Reasons = []client.DatasetJourneyReason{{Code: "no_producer_job", Blocking: false, Message: "revision has no managed producing job"}}
	q := findStage(stages, client.DatasetJourneyStageQuality)
	q.Status = client.DatasetJourneyStatusNotApplicable
	q.Reasons = []client.DatasetJourneyReason{{Code: "no_quality_policy", Blocking: false, Message: "no quality policy applies"}}
	q.Links = []client.DatasetJourneyLink{}
	doc := baseDoc(stages)
	doc.Base = nil
	doc.BaseRelationship = &client.DatasetJourneyBaseRelationship{Kind: client.DatasetJourneyBaseRelationshipNone, Label: client.DatasetJourneyBaseRelationshipLabelComparisonBase, Source: "none"}

	a := Assess(&doc, "", SummaryFacts{CostAvailable: false, CostReason: "cost estimate unavailable"})
	if a.Execution.Status != client.DatasetJourneyExecutionNotApplicable || a.Execution.Succeeded {
		t.Fatalf("manual execution = %+v, want not_applicable", a.Execution)
	}
	if a.CauseKind != client.DatasetJourneyCauseNone || a.Cause != "no execution failure identified" {
		t.Fatalf("manual cause = %q kind=%q", a.Cause, a.CauseKind)
	}
	if len(a.NextSteps) != 0 {
		t.Fatalf("manual revision fabricated next steps: %+v", a.NextSteps)
	}
	if a.DataChanged.Available || a.DataChanged.Message != "no comparison base resolved" {
		t.Fatalf("manual dataChanged = %+v", a.DataChanged)
	}
	inc := a.IncidentSummary(&doc)
	if inc.CauseKind != client.DatasetJourneyCauseNone || !strings.Contains(inc.Text, "Limitations: Quality policy not configured; Cost estimate unavailable") {
		t.Fatalf("manual incident = %+v", inc)
	}
}

func TestAssessmentMissingOptionalPolicyIsLimitationNotCause(t *testing.T) {
	stages := baseStages()
	q := findStage(stages, client.DatasetJourneyStageQuality)
	q.Status = client.DatasetJourneyStatusNotApplicable
	q.Summary = "quality outcome : 0 producer job(s)"
	q.Reasons = []client.DatasetJourneyReason{{Code: "no_quality_policy", Blocking: false, Message: "no quality policy applies"}}
	doc := baseDoc(stages)
	doc.Complete = false

	a := Assess(&doc, "", SummaryFacts{CostAvailable: true})
	if a.CauseKind != client.DatasetJourneyCauseNone {
		t.Fatalf("missing policy became cause %q (%q)", a.CauseKind, a.Cause)
	}
	if len(a.Evidence.Items) == 0 || a.Evidence.Items[0].Code != "quality_policy_not_configured" {
		t.Fatalf("evidence items = %+v, want quality_policy_not_configured", a.Evidence.Items)
	}
	if a.Evidence.QualityPolicyConfigured {
		t.Fatalf("qualityPolicyConfigured should be false for no_quality_policy")
	}
	if hasLimitation(a.Limitations, "Quality evidence unavailable") {
		t.Fatalf("missing optional policy reported as unavailable evidence: %v", a.Limitations)
	}
}

func TestAssessmentNonParentComparisonLabelAndBase(t *testing.T) {
	doc := baseDoc(baseStages())
	doc.BaseRelationship = &client.DatasetJourneyBaseRelationship{
		Kind:   client.DatasetJourneyBaseRelationshipComparisonBase,
		Label:  client.DatasetJourneyBaseRelationshipLabelComparisonBase,
		Source: "explicit",
		Repo:   "data", Ref: "main", Commit: "1111111111111111",
	}
	a := Assess(&doc, "passed")
	if a.DataChanged.BaseRelationship != client.DatasetJourneyBaseRelationshipComparisonBase ||
		a.DataChanged.BaseLabel != client.DatasetJourneyBaseRelationshipLabelComparisonBase {
		t.Fatalf("dataChanged base = %+v, want comparison base", a.DataChanged)
	}
	if !strings.Contains(a.DataChanged.Message, "3 changed file(s) vs comparison base") {
		t.Fatalf("dataChanged message = %q", a.DataChanged.Message)
	}
	steps := nextStepRels(a.NextSteps)
	step, ok := steps["compare-changes"]
	if !ok || !strings.Contains(step.Label, "against base") {
		t.Fatalf("compare next step = %+v, want base wording", step)
	}
	inc := a.IncidentSummary(&doc)
	if inc.BaseRelationship != client.DatasetJourneyBaseRelationshipComparisonBase ||
		inc.BaseLabel != client.DatasetJourneyBaseRelationshipLabelComparisonBase ||
		!strings.Contains(inc.Base, "data@main at commit 1111111111111111") {
		t.Fatalf("incident base = kind %q label %q value %q", inc.BaseRelationship, inc.BaseLabel, inc.Base)
	}
	if strings.Contains(inc.Text, "Parent revision") {
		t.Fatalf("non-parent base mislabelled as parent:\n%s", inc.Text)
	}
}

func TestAssessmentDeletedProducerIsUnknownLimitationNotFailure(t *testing.T) {
	stages := baseStages()
	job := findStage(stages, client.DatasetJourneyStageJob)
	job.Status = client.DatasetJourneyStatusUnknown
	job.Gaps = []client.DatasetGap{{Code: "producer_job_unreadable", Subject: "job-deleted", Message: "producer job record job-deleted is unavailable; durable producer disposition evidence remains"}}
	job.Evidence = []client.DatasetJourneyEvidence{{Kind: "producer-disposition", ID: "disp-1", Target: "/api/v1/explain/commit/2222222222222222"}}
	doc := baseDoc(stages)
	doc.Focus = client.DatasetJourneyFocus{
		Stage:             "job",
		JobID:             "job-deleted",
		Pipeline:          "transform",
		Available:         false,
		Historical:        true,
		UnavailableReason: "producing job record \"job-deleted\" is unavailable; relationship verified from durable producer disposition/provenance evidence",
	}
	doc.Gaps = []client.DatasetGap{{Code: "producer_job_unreadable", Subject: "job-deleted", Message: "producer job record job-deleted is unavailable; durable producer disposition evidence remains"}}

	a := Assess(&doc, "passed")
	if a.Execution.Status != client.DatasetJourneyExecutionUnknown || a.Execution.Succeeded {
		t.Fatalf("deleted producer execution = %+v, want unknown not failed", a.Execution)
	}
	if a.CauseKind != client.DatasetJourneyCauseUnknown || a.CauseKind == client.DatasetJourneyCauseExecutionFailed {
		t.Fatalf("deleted producer cause = %q (%q)", a.CauseKind, a.Cause)
	}
	if !hasLimitation(a.Limitations, "Evidence gap (producer_job_unreadable)") {
		t.Fatalf("limitations = %v, want producer_job_unreadable gap", a.Limitations)
	}
	if !strings.Contains(a.Output, "focus job job-deleted (historical focus; producer record unavailable)") {
		t.Fatalf("output = %q, want historical unavailable focus", a.Output)
	}
	for _, step := range a.NextSteps {
		if step.Rel == "review-recovery" || step.Rel == "review-rollback" {
			t.Fatalf("deleted producer fabricated recovery action: %+v", step)
		}
	}
	inc := a.IncidentSummary(&doc)
	if inc.CauseKind != client.DatasetJourneyCauseUnknown || strings.Contains(inc.Cause, "failed") {
		t.Fatalf("deleted producer incident cause = %q kind=%q", inc.Cause, inc.CauseKind)
	}
}

func TestAssessmentUnavailableDestinationIsPromotionUnknownLimitation(t *testing.T) {
	stages := baseStages()
	promo := findStage(stages, client.DatasetJourneyStagePromotion)
	promo.Status = client.DatasetJourneyStatusUnknown
	promo.Counts = map[string]int64{"blocking": 0, "warnings": 0}
	promo.Summary = "promotion unavailable for destination data@prod: plan evidence could not be resolved"
	promo.Gaps = []client.DatasetGap{{Code: "promotion_plan_unavailable", Subject: "data@prod", Message: "destination promotion plan is unavailable: destination branch is missing"}}
	promo.Links = []client.DatasetJourneyLink{}
	rec := findStage(stages, client.DatasetJourneyStageRecoveryRollback)
	rec.Status = client.DatasetJourneyStatusUnknown
	rec.Gaps = []client.DatasetGap{{Code: "recovery_target_unavailable", Subject: "data@prod", Message: "recovery target destination data@prod is unavailable: destination branch is missing"}}
	doc := baseDoc(stages)
	doc.Gaps = append(append([]client.DatasetGap{}, promo.Gaps...), rec.Gaps...)
	doc.Complete = false

	a := Assess(&doc, "passed", SummaryFacts{CostAvailable: true})
	if a.Promotion.Status != client.DatasetJourneyPromotionUnknown || a.Promotion.Status == client.DatasetJourneyPromotionBlocked {
		t.Fatalf("unavailable destination promotion = %+v, want unknown", a.Promotion)
	}
	if a.Execution.Status != client.DatasetJourneyExecutionSucceeded {
		t.Fatalf("execution = %+v, want succeeded", a.Execution)
	}
	if a.CauseKind != client.DatasetJourneyCauseNone {
		t.Fatalf("unavailable destination became cause %q (%q)", a.CauseKind, a.Cause)
	}
	if !hasLimitation(a.Limitations, "Evidence gap (promotion_plan_unavailable)") ||
		!hasLimitation(a.Limitations, "Evidence gap (recovery_target_unavailable)") {
		t.Fatalf("limitations = %v, want destination gaps", a.Limitations)
	}
	for _, step := range a.NextSteps {
		if step.Rel == "review-promotion" {
			t.Fatalf("unavailable destination fabricated blocking action: %+v", step)
		}
	}
}

func TestAssessmentNextStepsSupportedAndUnsupportedActions(t *testing.T) {
	stages := baseStages()
	q := findStage(stages, client.DatasetJourneyStageQuality)
	q.Status = client.DatasetJourneyStatusBlocked
	q.Counts = map[string]int64{"quarantined": 1}
	q.Reasons = []client.DatasetJourneyReason{{Code: "quality_failed", Blocking: true, Message: "quality reports failed"}}
	q.Links = append(q.Links, client.DatasetJourneyLink{Rel: "job", Href: "#/pipelines/data/jobs/job-1", Mode: client.DatasetJourneyLinkModeSnapshot})
	promo := findStage(stages, client.DatasetJourneyStagePromotion)
	promo.Status = client.DatasetJourneyStatusBlocked
	promo.Reasons = []client.DatasetJourneyReason{{Code: "promotion_blocked", Blocking: true, Message: "destination promotion plan is not applyable"}}
	rec := findStage(stages, client.DatasetJourneyStageRecoveryRollback)
	rec.Status = client.DatasetJourneyStatusAttention
	rec.Reasons = []client.DatasetJourneyReason{
		{Code: "retry_available", Blocking: false, Message: "failed-only replay action available"},
		{Code: "rollback_available", Blocking: false, Message: "rollback candidate available"},
	}
	rec.Links = []client.DatasetJourneyLink{
		{Rel: "job", Href: "#/pipelines/data/jobs/job-failed", Mode: client.DatasetJourneyLinkModeSnapshot},
		{Rel: "rollback", Href: "#/datasets/data/2222/rollback", Mode: client.DatasetJourneyLinkModeSnapshot},
	}
	dataset := findStage(stages, client.DatasetJourneyStageDataset)
	dataset.Gaps = []client.DatasetGap{{Code: "current_head_moved", Subject: "data@master", Message: "current head differs"}}
	dataset.Links = append(dataset.Links, client.DatasetJourneyLink{Rel: "latest-browse", Href: "#/datasets/data/master/browse", Mode: client.DatasetJourneyLinkModeLive})
	doc := baseDoc(stages)
	doc.Gaps = []client.DatasetGap{{Code: "current_head_moved", Subject: "data@master", Message: "current head differs"}}
	doc.Complete = false

	steps := nextStepRels(Assess(&doc, "failed").NextSteps)
	for _, want := range []string{
		"inspect-quality", "review-quarantined", "compare-changes", "review-promotion",
		"review-recovery", "review-rollback", "follow-latest-branch",
	} {
		if _, ok := steps[want]; !ok {
			t.Fatalf("supported actions missing %s: %+v", want, steps)
		}
	}
	if steps["inspect-quality"].Kind != "link" || steps["inspect-quality"].Href != "#/datasets/data/2222/quality" {
		t.Fatalf("inspect-quality = %+v", steps["inspect-quality"])
	}
	if steps["follow-latest-branch"].Mode != client.DatasetJourneyLinkModeLive {
		t.Fatalf("follow-latest-branch = %+v, want live mode", steps["follow-latest-branch"])
	}

	// Blocked stages without authoritative links/evidence never fabricate an action.
	unsupported := baseStages()
	uq := findStage(unsupported, client.DatasetJourneyStageQuality)
	uq.Status = client.DatasetJourneyStatusBlocked
	uq.Reasons = []client.DatasetJourneyReason{{Code: "quality_failed", Blocking: true, Message: "quality failed"}}
	uq.Links = []client.DatasetJourneyLink{}
	up := findStage(unsupported, client.DatasetJourneyStagePromotion)
	up.Status = client.DatasetJourneyStatusBlocked
	up.Reasons = []client.DatasetJourneyReason{{Code: "promotion_blocked", Blocking: true, Message: "promotion blocked"}}
	up.Links = []client.DatasetJourneyLink{}
	udoc := baseDoc(unsupported)
	udoc.Base = nil
	if steps := Assess(&udoc, "failed").NextSteps; len(steps) != 0 {
		t.Fatalf("unsupported actions fabricated: %+v", steps)
	}
}

func TestAssessmentOwnsMeaningAndIncidentIsProjection(t *testing.T) {
	doc := baseDoc(baseStages())
	a := Assess(&doc, "passed", SummaryFacts{CostAvailable: true})
	s := a.Summary()
	inc := a.IncidentSummary(&doc)
	if inc.Execution != "succeeded — "+a.Execution.Message {
		t.Fatalf("incident execution %q does not project assessment execution %+v", inc.Execution, a.Execution)
	}
	if inc.Cause != a.Cause || inc.CauseKind != a.CauseKind || inc.Output != a.Output {
		t.Fatalf("incident fields diverge from assessment: inc=%+v assessment=%+v", inc, a)
	}
	// Incident formatting must copy assessment meaning rather than reinterpret stages.
	mutated := a
	mutated.Cause = "cause from structured assessment"
	mutated.CauseKind = client.DatasetJourneyCauseBlocked
	mutated.Execution.Message = "execution message from assessment"
	mutated.Limitations = []string{"limitation from assessment"}
	minc := mutated.IncidentSummary(&doc)
	if minc.Cause != mutated.Cause || minc.CauseKind != mutated.CauseKind {
		t.Fatalf("incident reinterpreted cause: %+v", minc)
	}
	if !strings.Contains(minc.Execution, "execution message from assessment") ||
		!strings.Contains(minc.Text, "Limitations: limitation from assessment") {
		t.Fatalf("incident did not project assessment fields:\n%s", minc.Text)
	}
	// Projecting the summary assessment yields the same incident meaning.
	fromSummary := AssessmentFromSummary(&doc, s).IncidentSummary(&doc)
	if fromSummary.Cause != inc.Cause || fromSummary.Execution != inc.Execution ||
		fromSummary.Promotion != inc.Promotion || fromSummary.Evidence != inc.Evidence ||
		fromSummary.CauseKind != inc.CauseKind {
		t.Fatalf("summary projection diverged: %+v vs %+v", fromSummary, inc)
	}
}
