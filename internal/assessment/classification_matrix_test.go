package assessment

import (
	"reflect"
	"testing"
)

func assessmentMatrixReasonCodes(reasons []Reason) []string {
	out := make([]string, 0, len(reasons))
	for _, r := range reasons {
		blocking := ""
		if !r.Blocking {
			blocking = ":non_blocking"
		}
		out = append(out, r.Code+blocking)
	}
	return out
}

func assessmentMatrixWarningCodes(warnings []Warning) []string {
	out := make([]string, 0, len(warnings))
	for _, w := range warnings {
		out = append(out, w.Code)
	}
	return out
}

func TestFourthAuditRevisionAssessmentClassificationMatrix(t *testing.T) {
	type tc struct {
		name           string
		mutate         func(*Assessment)
		classification string
		eligible       bool
		reasons        []string
		warnings       []string
	}
	cases := []tc{
		{
			name:           "success with absent quality policy",
			mutate:         func(a *Assessment) {},
			classification: ClassificationProductionReady,
			eligible:       true,
			warnings:       []string{WarningQualityPolicyAbsent},
		},
		{
			name: "success with verified quality",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityPassed
				a.Quality.State = new("passed")
				a.Quality.Passed = new(true)
				a.Quality.ReportAvailable = true
			},
			classification: ClassificationProductionReady,
			eligible:       true,
			warnings:       []string{},
		},
		{
			name: "success with empty published output commit",
			mutate: func(a *Assessment) {
				a.SetClassificationHints(false, false, true)
			},
			classification: ClassificationProductionReady,
			eligible:       true,
			warnings:       []string{WarningEmptyOutputCommit, WarningQualityPolicyAbsent},
		},
		{
			name: "quality rejected",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityFailed
				a.Quality.State = new("failed")
				a.Quality.Passed = new(false)
				a.Quality.ReportAvailable = true
				a.Execution.State = ExecutionFailure
				a.Execution.Outcome = OutcomeFailure
				a.Publication.Outcome = "suppressed"
				a.Publication.OutputCommitLifecycle = new(LifecycleAbandon)
			},
			classification: ClassificationQualityRejected,
			eligible:       false,
			reasons:        []string{ReasonNotPublished, ReasonProducerFailed, ReasonQualityRejected},
			warnings:       []string{},
		},
		{
			name: "quarantined quality rejection",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityFailed
				a.Quality.State = new("quarantined")
				a.Quality.Passed = new(false)
				a.Quality.Quarantined = new(true)
				a.Quality.ReportAvailable = true
				a.Execution.State = ExecutionFailure
				a.Execution.Outcome = OutcomeFailure
				a.Publication.Outcome = "quarantined"
				a.Publication.OutputCommitLifecycle = new(LifecycleAbandon)
				a.Publication.Quarantine = &QuarantineEvidence{
					Enabled: true, Policy: "quarantine", Attempted: true,
					Repository: "quarantine", Branch: "quarantine-out", PathPrefix: ".quarantine", Commit: "q1",
				}
			},
			classification: ClassificationQualityRejected,
			eligible:       false,
			reasons:        []string{ReasonNotPublished, ReasonProducerFailed, ReasonQualityRejected},
			warnings:       []string{},
		},
		{
			name: "failed partial output retained",
			mutate: func(a *Assessment) {
				a.Execution.State = ExecutionFailure
				a.Execution.Outcome = OutcomePartial
				a.Datums.PartialOutput = true
				a.Datums.Processed = 1
				a.Datums.Failed = 1
				a.Publication.Outcome = "retained"
				a.Publication.OutputCommitLifecycle = new(LifecycleRetain)
			},
			classification: ClassificationExecutionFailed,
			eligible:       false,
			reasons:        []string{ReasonNotPublished, ReasonPartialOutput, ReasonProducerFailed},
		},
		{
			name: "failed partial output explicitly published",
			mutate: func(a *Assessment) {
				a.Execution.State = ExecutionFailure
				a.Execution.Outcome = OutcomePartial
				a.Datums.PartialOutput = true
				a.Datums.Processed = 1
				a.Datums.Failed = 1
				a.Publication.Outcome = "published"
				a.Publication.OutputCommitLifecycle = new(LifecycleFinished)
			},
			classification: ClassificationExecutionFailed,
			eligible:       false,
			reasons:        []string{ReasonPartialOutput, ReasonProducerFailed},
		},
		{
			name: "killed producer",
			mutate: func(a *Assessment) {
				a.Execution.State = ExecutionKilled
				a.Execution.Outcome = OutcomeCancelled
				a.Execution.Reason = "job_timeout: deadline exceeded"
				a.Execution.TimedOut = true
			},
			classification: ClassificationExecutionFailed,
			eligible:       false,
			reasons:        []string{ReasonProducerKilled},
		},
		{
			name: "skipped producer",
			mutate: func(a *Assessment) {
				a.Execution.State = ExecutionSkipped
				a.Execution.Outcome = OutcomeFailure
			},
			classification: ClassificationExecutionFailed,
			eligible:       false,
			reasons:        []string{ReasonProducerSkipped},
		},
		{
			name: "success state with failed outcome",
			mutate: func(a *Assessment) {
				a.Execution.State = ExecutionSuccess
				a.Execution.Outcome = OutcomeFailure
			},
			classification: ClassificationExecutionFailed,
			eligible:       false,
			reasons:        []string{ReasonProducerFailed},
		},
		{
			name: "terminal success with no output commit",
			mutate: func(a *Assessment) {
				a.Subject.OutputCommit = ""
				a.Publication.Outcome = "not_applicable"
				a.Publication.OutputCommitLifecycle = nil
			},
			classification: ClassificationNoOutput,
			eligible:       false,
			reasons:        []string{ReasonNoOutputCommit},
		},
		{
			name: "zero datum terminal success with no output commit",
			mutate: func(a *Assessment) {
				a.Subject.OutputCommit = ""
				a.Publication.Outcome = "not_applicable"
				a.Publication.OutputCommitLifecycle = nil
				a.Execution.ZeroDatumCategory = "legitimate_empty"
			},
			classification: ClassificationNoOutput,
			eligible:       false,
			reasons:        []string{ReasonNoOutputCommit, ReasonZeroDatumEmpty},
		},
		{
			name: "retained output not published",
			mutate: func(a *Assessment) {
				a.Publication.Outcome = "retained"
				a.Publication.OutputCommitLifecycle = new(LifecycleRetain)
			},
			classification: ClassificationNotPublished,
			eligible:       false,
			reasons:        []string{ReasonNotPublished},
		},
		{
			name: "abandoned output not published",
			mutate: func(a *Assessment) {
				a.Publication.Outcome = "suppressed"
				a.Publication.OutputCommitLifecycle = new(LifecycleAbandon)
			},
			classification: ClassificationNotPublished,
			eligible:       false,
			reasons:        []string{ReasonNotPublished},
		},
		{
			name: "output commit missing from repository",
			mutate: func(a *Assessment) {
				a.SetClassificationHints(true, false, false)
			},
			classification: ClassificationNotPublished,
			eligible:       false,
			reasons:        []string{ReasonOutputCommitUnpublished},
		},
		{
			name: "output commit unfinished",
			mutate: func(a *Assessment) {
				a.SetClassificationHints(false, true, false)
			},
			classification: ClassificationNotPublished,
			eligible:       false,
			reasons:        []string{ReasonOutputCommitUnfinished},
		},
		{
			name: "missing required quality evidence",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityUnavailable
				a.Quality.State = new("unavailable")
				a.Evidence.Complete = false
				a.Evidence.Gaps = []Gap{{
					Code: ReasonQualityEvidenceUnavailable, Source: "quality",
					Message: "required quality evidence is unavailable: quality report is missing",
				}}
			},
			classification: ClassificationUnverified,
			eligible:       false,
			reasons:        []string{ReasonQualityEvidenceUnavailable},
			warnings:       []string{},
		},
		{
			name: "quality evidence wrong revision",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityWrongRevision
				a.Evidence.Complete = false
				a.Evidence.Gaps = []Gap{{
					Code: ReasonQualityWrongRevision, Source: "quality",
					Message: "quality evidence belongs to a different revision or execution identity",
				}}
			},
			classification: ClassificationUnverified,
			eligible:       false,
			reasons:        []string{ReasonQualityWrongRevision},
			warnings:       []string{},
		},
		{
			name: "manifest evidence missing",
			mutate: func(a *Assessment) {
				a.Evidence.Complete = false
				a.Evidence.Gaps = []Gap{{
					Code: ReasonManifestMissing, Source: "manifest",
					Message: "producing job manifest is unavailable",
				}}
			},
			classification: ClassificationUnverified,
			eligible:       false,
			reasons:        []string{ReasonManifestMissing},
			warnings:       []string{WarningQualityPolicyAbsent},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := readyDoc()
			tc.mutate(&a)
			Classify(&a)
			if a.Classification != tc.classification || a.ProductionEligible != tc.eligible {
				t.Fatalf("decision = %s/%v, want %s/%v (reasons %+v warnings %+v gaps %+v)",
					a.Classification, a.ProductionEligible, tc.classification, tc.eligible, a.Reasons, a.Warnings, a.Evidence.Gaps)
			}
			wantReasons := tc.reasons
			if wantReasons == nil {
				wantReasons = []string{}
			}
			if got := assessmentMatrixReasonCodes(a.Reasons); !reflect.DeepEqual(got, wantReasons) {
				t.Fatalf("reasons = %v, want %v (all %+v)", got, wantReasons, a.Reasons)
			}
			wantWarnings := tc.warnings
			if wantWarnings == nil {
				wantWarnings = []string{WarningQualityPolicyAbsent}
			}
			if got := assessmentMatrixWarningCodes(a.Warnings); !reflect.DeepEqual(got, wantWarnings) {
				t.Fatalf("warnings = %v, want %v (all %+v)", got, wantWarnings, a.Warnings)
			}
			if tc.eligible != (a.Classification == ClassificationProductionReady && len(wantReasons) == 0) {
				t.Fatalf("productionEligible invariant violated for %s", a.Classification)
			}
			if err := a.Seal(); err != nil {
				t.Fatalf("seal: %v", err)
			}
			if err := Validate(&a); err != nil {
				t.Fatalf("validate classified document: %v", err)
			}
		})
	}
}
