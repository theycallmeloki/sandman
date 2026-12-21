package promotion

import (
	"testing"

	"sandman/internal/assessment"
)

func TestDestinationPromotionPolicyMatrix(t *testing.T) {
	cases := []struct {
		name           string
		env            DestinationPolicy
		requested      string
		allowEmpty     bool
		hasOverride    bool
		wantPolicy     string
		wantAllowEmpty bool
		wantOverride   bool
		wantErrCode    string
		wantSource     string
	}{
		{
			name:       "legacy default require",
			wantPolicy: PolicyRequire, wantOverride: true, wantSource: "destination_default",
		},
		{
			name:       "legacy request advisory",
			requested:  PolicyAdvisory,
			wantPolicy: PolicyAdvisory, wantOverride: true, wantSource: "destination_default",
		},
		{
			name:       "environment advisory default",
			env:        DestinationPolicy{Present: true, ValidationPolicy: PolicyAdvisory, AllowEmpty: true},
			wantPolicy: PolicyAdvisory, wantAllowEmpty: true, wantOverride: true, wantSource: "destination_environment",
		},
		{
			name:       "environment advisory tightened by request require",
			env:        DestinationPolicy{Present: true, ValidationPolicy: PolicyAdvisory},
			requested:  PolicyRequire,
			wantPolicy: PolicyRequire, wantOverride: true, wantSource: "destination_environment",
		},
		{
			name:       "environment require floor beats request advisory",
			env:        DestinationPolicy{Present: true, ValidationPolicy: PolicyRequire},
			requested:  PolicyAdvisory,
			wantPolicy: PolicyRequire, wantOverride: false, wantSource: "destination_environment",
		},
		{
			name:       "explicit request allow empty overrides omitted environment",
			env:        DestinationPolicy{Present: true, ValidationPolicy: PolicyRequire},
			allowEmpty: true,
			wantPolicy: PolicyRequire, wantAllowEmpty: true, wantOverride: false, wantSource: "destination_environment",
		},
		{
			name:        "environment require forbids override",
			env:         DestinationPolicy{Present: true, ValidationPolicy: PolicyRequire, AllowOverride: false},
			hasOverride: true,
			wantErrCode: "promotion_override_not_allowed",
		},
		{
			name:       "environment require marks overrides disallowed",
			env:        DestinationPolicy{Present: true, ValidationPolicy: PolicyRequire, AllowOverride: false},
			wantPolicy: PolicyRequire, wantOverride: false, wantSource: "destination_environment",
		},
		{
			name:        "environment empty policy with requireContracts forbids override",
			env:         DestinationPolicy{Present: true, RequireContracts: true, AllowOverride: false},
			hasOverride: true,
			wantErrCode: "promotion_override_not_allowed",
		},
		{
			name:        "environment require allows explicit override",
			env:         DestinationPolicy{Present: true, ValidationPolicy: PolicyRequire, AllowOverride: true},
			hasOverride: true,
			wantPolicy:  PolicyRequire, wantOverride: true, wantSource: "destination_environment",
		},
		{
			name:        "environment advisory permits override without allowOverride",
			env:         DestinationPolicy{Present: true, ValidationPolicy: PolicyAdvisory, AllowOverride: false},
			hasOverride: true,
			wantPolicy:  PolicyAdvisory, wantOverride: true, wantSource: "destination_environment",
		},
		{
			name:        "advisory environment with requireContracts forbids override",
			env:         DestinationPolicy{Present: true, ValidationPolicy: PolicyAdvisory, RequireContracts: true, AllowOverride: false},
			hasOverride: true,
			wantErrCode: "promotion_override_not_allowed",
		},
		{
			name:        "invalid requested policy",
			requested:   "strict",
			wantErrCode: "invalid_validation_policy",
		},
		{
			name:        "invalid environment policy",
			env:         DestinationPolicy{Present: true, ValidationPolicy: "strict"},
			wantErrCode: "invalid_validation_policy",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := ResolveDestinationPolicy(tc.env, tc.requested, tc.allowEmpty, tc.hasOverride)
			if tc.wantErrCode != "" {
				if err == nil || err.Code != tc.wantErrCode {
					t.Fatalf("error = %+v, want code %s", err, tc.wantErrCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected policy error: %v", err)
			}
			if res.ValidationPolicy != tc.wantPolicy || res.AllowEmpty != tc.wantAllowEmpty ||
				res.OverrideAllowed != tc.wantOverride || res.PolicySource != tc.wantSource {
				t.Fatalf("resolution = %+v, want policy=%s allowEmpty=%t override=%t source=%s",
					res, tc.wantPolicy, tc.wantAllowEmpty, tc.wantOverride, tc.wantSource)
			}
		})
	}
}

func promotionTestAssessment(executionState, outcome, outputOutcome string, qualityState string, gaps []assessment.Gap) *assessment.Assessment {
	a := &assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		Subject: assessment.Subject{
			Repo: "data", Pipeline: "train", PipelineVersion: 1, JobID: "job-1", OutputCommit: "aaaa1111bbbb2222",
		},
		Execution: assessment.Execution{State: executionState, Outcome: outcome},
		Quality:   assessment.Quality{EvidenceState: qualityState, FailedChecks: []string{}},
		PublicationPolicy: assessment.PublicationPolicy{
			RequireValidEvidence: true, PartialOutputPolicy: "none",
		},
		Publication: assessment.Publication{Outcome: outputOutcome},
		Evidence:    assessment.Evidence{Complete: len(gaps) == 0, Gaps: gaps},
	}
	if outputOutcome == "published" {
		lifecycle := assessment.LifecycleFinished
		a.Publication.OutputCommitLifecycle = &lifecycle
	} else if outputOutcome != "not_applicable" {
		lifecycle := assessment.LifecycleAbandon
		a.Publication.OutputCommitLifecycle = &lifecycle
	}
	a.SetClassificationHints(false, false, false)
	assessment.Classify(a)
	a.Normalize()
	return a
}

func TestPromotionAssessmentEligibilityMatrix(t *testing.T) {
	cases := []struct {
		name       string
		assessment *assessment.Assessment
		eligible   bool
		status     string
		reasons    []string
		quality    string
	}{
		{
			name:       "production ready",
			assessment: promotionTestAssessment(assessment.ExecutionSuccess, assessment.OutcomeSuccess, "published", assessment.QualityPassed, nil),
			eligible:   true,
			status:     OutcomePassed,
			quality:    OutcomePassed,
		},
		{
			name:       "quality rejected",
			assessment: promotionTestAssessment(assessment.ExecutionSuccess, assessment.OutcomeSuccess, "suppressed", assessment.QualityFailed, nil),
			eligible:   false,
			status:     OutcomeFailed,
			reasons:    []string{"not_published", "quality_rejected"},
			quality:    OutcomeFailed,
		},
		{
			name: "execution failed partial output",
			assessment: func() *assessment.Assessment {
				a := promotionTestAssessment(assessment.ExecutionFailure, assessment.OutcomePartial, "published", assessment.QualityPassed, nil)
				a.Datums.PartialOutput = true
				assessment.Classify(a)
				return a
			}(),
			eligible: false,
			status:   OutcomeFailed,
			reasons:  []string{"partial_output", "producer_failed"},
			quality:  OutcomePassed,
		},
		{
			name:       "unverified missing manifest",
			assessment: promotionTestAssessment(assessment.ExecutionSuccess, assessment.OutcomeSuccess, "published", assessment.QualityAbsentPolicy, []assessment.Gap{{Code: assessment.ReasonManifestMissing, Source: "manifest"}}),
			eligible:   false,
			status:     OutcomeUnavailable,
			reasons:    []string{"manifest_missing"},
			quality:    OutcomeAbsentPolicy,
		},
		{
			name:       "quality evidence wrong revision",
			assessment: promotionTestAssessment(assessment.ExecutionSuccess, assessment.OutcomeSuccess, "published", assessment.QualityWrongRevision, []assessment.Gap{{Code: assessment.ReasonQualityWrongRevision, Source: "quality"}}),
			eligible:   false,
			status:     OutcomeUnavailable,
			reasons:    []string{"quality_evidence_wrong_revision"},
			quality:    OutcomeWrongRevision,
		},
		{
			name:       "nil assessment fails closed",
			assessment: nil,
			eligible:   false,
			status:     OutcomeUnavailable,
			reasons:    []string{"assessment_unavailable"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAssessment(tc.assessment)
			if got.Eligible != tc.eligible || got.Status != tc.status || got.QualityState != tc.quality {
				t.Fatalf("eligibility = %+v, want eligible=%t status=%s quality=%s", got, tc.eligible, tc.status, tc.quality)
			}
			if len(got.BlockingReasons) != len(tc.reasons) {
				t.Fatalf("reasons = %v, want %v", got.BlockingReasons, tc.reasons)
			}
			for i, want := range tc.reasons {
				if got.BlockingReasons[i] != want {
					t.Fatalf("reasons = %v, want %v", got.BlockingReasons, tc.reasons)
				}
			}
		})
	}
}
