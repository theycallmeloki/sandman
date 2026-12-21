package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

func assessmentMatrixReasonCodeList(reasons []assessment.Reason) []string {
	out := make([]string, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, r.Code)
	}
	return out
}

func assessmentMatrixWarningCodeList(warnings []assessment.Warning) []string {
	out := make([]string, 0, len(warnings))
	for _, w := range warnings {
		out = append(out, w.Code)
	}
	return out
}

func assertAssessmentMatrixDecision(t *testing.T, a *assessment.Assessment, wantClass string, wantEligible bool, wantReasons, wantWarnings []string) {
	t.Helper()
	if a.Classification != wantClass || a.ProductionEligible != wantEligible {
		t.Fatalf("decision = %s/%v, want %s/%v (reasons %+v warnings %+v gaps %+v)",
			a.Classification, a.ProductionEligible, wantClass, wantEligible, a.Reasons, a.Warnings, a.Evidence.Gaps)
	}
	if wantReasons == nil {
		wantReasons = []string{}
	}
	if got := assessmentMatrixReasonCodeList(a.Reasons); !reflect.DeepEqual(got, wantReasons) {
		t.Fatalf("reasons = %v, want %v (all %+v)", got, wantReasons, a.Reasons)
	}
	if wantWarnings == nil {
		wantWarnings = []string{}
	}
	if got := assessmentMatrixWarningCodeList(a.Warnings); !reflect.DeepEqual(got, wantWarnings) {
		t.Fatalf("warnings = %v, want %v (all %+v)", got, wantWarnings, a.Warnings)
	}
	if wantEligible != (a.Classification == assessment.ClassificationProductionReady && len(a.Reasons) == 0) {
		t.Fatalf("productionEligible invariant violated for %s", a.Classification)
	}
	// The promotion consumer projection must carry the same decision and
	// stable blocking reason vocabulary as the persisted assessment.
	elig := promotion.EvaluateAssessment(a)
	if elig.Eligible != wantEligible || elig.Classification != a.Classification {
		t.Fatalf("promotion eligibility = %+v, want eligible=%t classification=%s",
			elig, wantEligible, a.Classification)
	}
	wantStatus := promotion.OutcomePassed
	if !wantEligible {
		wantStatus = promotion.OutcomeFailed
		if a.Classification == assessment.ClassificationUnverified {
			wantStatus = promotion.OutcomeUnavailable
		}
	}
	if elig.Status != wantStatus {
		t.Fatalf("promotion status = %s, want %s (assessment %s)", elig.Status, wantStatus, a.Classification)
	}
	if got := elig.BlockingReasons; len(got) != len(wantReasons) || (len(got) > 0 && !reflect.DeepEqual(got, wantReasons)) {
		t.Fatalf("promotion blocking reasons = %v, want %v", got, wantReasons)
	}
}

func assertAssessmentMatrixSummary(t *testing.T, d *daemon, rec *jobRec, a *assessment.Assessment) {
	t.Helper()
	summary := d.assessmentSummaryForJobRec(rec)
	if summary == nil {
		t.Fatal("terminal job has no assessment summary")
	}
	if !summary.Available || summary.Origin != client.AssessmentOriginPersisted || !summary.Persisted ||
		summary.ID != a.ID || summary.AssessmentHash != a.AssessmentHash ||
		summary.RulesVersion != a.RulesVersion || summary.Classification != a.Classification ||
		summary.ProductionEligible != a.ProductionEligible {
		t.Fatalf("assessment summary = %+v, want persisted decision %s/%v", summary, a.Classification, a.ProductionEligible)
	}
	gotReasons := make([]string, 0, len(summary.Reasons))
	for _, r := range summary.Reasons {
		gotReasons = append(gotReasons, r.Code)
	}
	if want := assessmentMatrixReasonCodeList(a.Reasons); !reflect.DeepEqual(gotReasons, want) {
		t.Fatalf("summary reasons = %v, want %v", gotReasons, want)
	}
	gotWarnings := make([]string, 0, len(summary.Warnings))
	for _, w := range summary.Warnings {
		gotWarnings = append(gotWarnings, w.Code)
	}
	if want := assessmentMatrixWarningCodeList(a.Warnings); !reflect.DeepEqual(gotWarnings, want) {
		t.Fatalf("summary warnings = %v, want %v", gotWarnings, want)
	}
}

func TestFourthAuditRevisionAssessmentClassificationMatrixCrossFeature(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := assessmentTestPipeline("assess-matrix-success")
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateSuccess || job.OutputCommit == "" {
			t.Fatalf("job = %s output=%q reason=%q", job.State, job.OutputCommit, job.Reason)
		}
		a, _ := loadPersistedAssessment(t, d, job.ID)
		assertAssessmentMatrixDecision(t, a,
			assessment.ClassificationProductionReady, true, nil,
			[]string{assessment.WarningQualityPolicyAbsent})
		if a.Execution.State != assessment.ExecutionSuccess || a.Execution.Outcome != assessment.OutcomeSuccess {
			t.Fatalf("execution = %+v", a.Execution)
		}
		if a.Publication.Outcome != "published" || a.Publication.OutputCommitLifecycle == nil ||
			*a.Publication.OutputCommitLifecycle != assessment.LifecycleFinished {
			t.Fatalf("publication = %+v", a.Publication)
		}
		if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
			t.Fatalf("evidence = %+v", a.Evidence)
		}
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertAssessmentMatrixSummary(t, d, rec, a)
	})

	t.Run("failed partial output", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
		p := partialQualityPipeline("assess-matrix-partial", `{"maxFailureRatio":0.5}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure {
			t.Fatalf("partial job state = %s, want failure", job.State)
		}
		a, _ := loadPersistedAssessment(t, d, job.ID)
		assertAssessmentMatrixDecision(t, a,
			assessment.ClassificationExecutionFailed, false,
			[]string{assessment.ReasonNotPublished, assessment.ReasonPartialOutput, assessment.ReasonProducerFailed},
			nil)
		if !a.Datums.PartialOutput || a.Datums.Processed != 1 || a.Datums.Failed != 1 ||
			a.Execution.Outcome != assessment.OutcomePartial {
			t.Fatalf("datums/execution = %+v / %+v", a.Datums, a.Execution)
		}
		if a.Quality.EvidenceState != assessment.QualityPassed ||
			a.PublicationPolicy.PartialOutputPolicy != "retain" ||
			a.Publication.Outcome != "retained" || a.Publication.OutputCommitLifecycle == nil ||
			*a.Publication.OutputCommitLifecycle != assessment.LifecycleRetain {
			t.Fatalf("quality/policy/publication = %+v / %+v / %+v",
				a.Quality, a.PublicationPolicy, a.Publication)
		}
		if !a.Evidence.Complete {
			t.Fatalf("partial evidence incomplete: %+v", a.Evidence.Gaps)
		}
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertAssessmentMatrixSummary(t, d, rec, a)
	})

	t.Run("killed", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := assessmentTestPipeline("assess-matrix-killed")
		p.Transform.Cmd = []string{"sh", "-c", "sleep 5"}
		p.Transform.JobTimeout = "150ms"
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateKilled || !job.TimedOut || !strings.HasPrefix(job.Reason, "job_timeout:") {
			t.Fatalf("killed job = state %q timedOut=%t reason=%q", job.State, job.TimedOut, job.Reason)
		}
		a, _ := loadPersistedAssessment(t, d, job.ID)
		assertAssessmentMatrixDecision(t, a,
			assessment.ClassificationExecutionFailed, false,
			[]string{assessment.ReasonProducerKilled},
			[]string{assessment.WarningQualityPolicyAbsent})
		if a.Execution.State != assessment.ExecutionKilled || a.Execution.Outcome != assessment.OutcomeCancelled ||
			!a.Execution.TimedOut || !strings.HasPrefix(a.Execution.Reason, "job_timeout:") {
			t.Fatalf("killed execution = %+v", a.Execution)
		}
		if a.Datums.PartialOutput {
			t.Fatalf("killed output must not be partial: %+v", a.Datums)
		}
		if a.Subject.OutputCommit == "" || a.Publication.Outcome != "published" ||
			a.Publication.OutputCommitLifecycle == nil ||
			*a.Publication.OutputCommitLifecycle != assessment.LifecycleFinished {
			t.Fatalf("killed subject/publication = %+v / %+v", a.Subject, a.Publication)
		}
		if a.Quality.EvidenceState != assessment.QualityAbsentPolicy {
			t.Fatalf("killed quality = %+v", a.Quality)
		}
		if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
			t.Fatalf("killed evidence = %+v", a.Evidence)
		}
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertAssessmentMatrixSummary(t, d, rec, a)
	})

	t.Run("quality rejected", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := qualityTestPipeline("assess-matrix-rejected", `{
			"minFiles": 1,
			"requiredPaths": ["missing.txt"],
			"quarantine": {"enabled": false}
		}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure || job.OutputCommit == "" {
			t.Fatalf("rejected job = state %q output=%q reason=%q", job.State, job.OutputCommit, job.Reason)
		}
		a, _ := loadPersistedAssessment(t, d, job.ID)
		assertAssessmentMatrixDecision(t, a,
			assessment.ClassificationQualityRejected, false,
			[]string{assessment.ReasonNotPublished, assessment.ReasonProducerFailed, assessment.ReasonQualityRejected},
			nil)
		if !a.Quality.Declared || !a.Quality.Required ||
			a.Quality.EvidenceState != assessment.QualityFailed ||
			a.Quality.State == nil || *a.Quality.State != "failed" ||
			a.Quality.Passed == nil || *a.Quality.Passed ||
			a.Quality.Quarantined == nil || *a.Quality.Quarantined ||
			!a.Quality.ReportAvailable || len(a.Quality.FailedChecks) == 0 {
			t.Fatalf("rejected quality = %+v", a.Quality)
		}
		if a.Publication.Outcome != "suppressed" || a.Publication.OutputCommitLifecycle == nil ||
			*a.Publication.OutputCommitLifecycle != assessment.LifecycleAbandon {
			t.Fatalf("rejected publication = %+v", a.Publication)
		}
		if a.PublicationPolicy.Quarantine == nil || a.PublicationPolicy.Quarantine.Enabled {
			t.Fatalf("rejected quarantine policy = %+v", a.PublicationPolicy.Quarantine)
		}
		if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
			t.Fatalf("rejected evidence = %+v", a.Evidence)
		}
		if head := st.HeadCommit(p.Name, "master"); head != "" {
			t.Fatalf("rejected output advanced production branch to %q", head)
		}
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertAssessmentMatrixSummary(t, d, rec, a)
	})

	t.Run("quarantined quality rejection", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := qualityTestPipeline("assess-matrix-quarantined", `{
			"minFiles": 1,
			"requiredPaths": ["missing.txt"],
			"quarantine": {"repository": "quarantine", "branch": "q-matrix", "pathPrefix": ".quarantine"}
		}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure || job.OutputCommit == "" {
			t.Fatalf("quarantined job = state %q output=%q reason=%q", job.State, job.OutputCommit, job.Reason)
		}
		a, _ := loadPersistedAssessment(t, d, job.ID)
		assertAssessmentMatrixDecision(t, a,
			assessment.ClassificationQualityRejected, false,
			[]string{assessment.ReasonNotPublished, assessment.ReasonProducerFailed, assessment.ReasonQualityRejected},
			nil)
		if !a.Quality.Declared || !a.Quality.Required ||
			a.Quality.EvidenceState != assessment.QualityFailed ||
			a.Quality.State == nil || *a.Quality.State != "quarantined" ||
			a.Quality.Passed == nil || *a.Quality.Passed ||
			a.Quality.Quarantined == nil || !*a.Quality.Quarantined ||
			!a.Quality.ReportAvailable || len(a.Quality.FailedChecks) == 0 {
			t.Fatalf("quarantined quality = %+v", a.Quality)
		}
		if a.Publication.Outcome != "quarantined" || a.Publication.OutputCommitLifecycle == nil ||
			*a.Publication.OutputCommitLifecycle != assessment.LifecycleAbandon ||
			a.Publication.Quarantine == nil || a.Publication.Quarantine.Commit == "" ||
			a.Publication.Quarantine.Repository != "quarantine" ||
			a.Publication.Quarantine.Branch != "q-matrix" ||
			a.Publication.Quarantine.PathPrefix != ".quarantine" ||
			!a.Publication.Quarantine.Attempted {
			t.Fatalf("quarantined publication = %+v quarantine=%+v", a.Publication, a.Publication.Quarantine)
		}
		qp := a.PublicationPolicy.Quarantine
		if qp == nil || !qp.Enabled || qp.OnFailure != "quarantine" ||
			qp.Repository != "quarantine" || qp.Branch != "q-matrix" || qp.PathPrefix != ".quarantine" {
			t.Fatalf("quarantine policy snapshot = %+v", qp)
		}
		if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
			t.Fatalf("quarantined evidence = %+v", a.Evidence)
		}
		if head := st.HeadCommit(p.Name, "master"); head != "" {
			t.Fatalf("quarantined output advanced production branch to %q", head)
		}
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertAssessmentMatrixSummary(t, d, rec, a)
	})

	t.Run("missing required quality evidence", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := qualityTestPipeline("assess-matrix-missing-quality", `{"minFiles": 1}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateSuccess {
			t.Fatalf("quality job state = %s (%s)", job.State, job.Reason)
		}
		baseline, _ := loadPersistedAssessment(t, d, job.ID)
		if baseline.Classification != assessment.ClassificationProductionReady {
			t.Fatalf("baseline classification = %s (%+v)", baseline.Classification, baseline.Evidence.Gaps)
		}
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		reportPath := filepath.Join(d.jobDir(job.ID), quality.ReportFileName)
		if err := os.Remove(reportPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(quality.ProtectedReportPath(d.state, job.ID)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		a, err := d.buildRevisionAssessment(rec)
		if err != nil {
			t.Fatalf("build missing-quality assessment: %v", err)
		}
		assertAssessmentMatrixDecision(t, &a,
			assessment.ClassificationUnverified, false,
			[]string{assessment.ReasonQualityEvidenceUnavailable},
			nil)
		if !a.Quality.Declared || !a.Quality.Required ||
			a.Quality.EvidenceState != assessment.QualityUnavailable ||
			a.Quality.State == nil || *a.Quality.State != "unavailable" ||
			a.Quality.ReportAvailable {
			t.Fatalf("missing-quality evidence = %+v", a.Quality)
		}
		if a.Evidence.Complete || len(a.Evidence.Gaps) != 1 ||
			a.Evidence.Gaps[0].Code != assessment.ReasonQualityEvidenceUnavailable ||
			a.Evidence.Gaps[0].Source != "quality" {
			t.Fatalf("missing-quality gaps = %+v", a.Evidence)
		}
		if a.Execution.State != assessment.ExecutionSuccess || a.Publication.Outcome != "published" {
			t.Fatalf("missing-quality execution/publication = %+v / %+v", a.Execution, a.Publication)
		}
	})

	t.Run("manual dataset and manual pipeline run", func(t *testing.T) {
		t.Run("manual pipeline run assessment", func(t *testing.T) {
			d, st, _ := ibNewDaemon(t)
			if err := st.CreateRepo("src"); err != nil {
				t.Fatal(err)
			}
			c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
			p := assessmentTestPipeline("assess-matrix-manual-run")
			rpSavePipeline(t, d, p, 1)

			snapshot, err := d.runPipeline(p.Name, []string{c1.ID}, "")
			if err != nil {
				t.Fatalf("manual run: %v", err)
			}
			rec := rpWaitTerminal(t, d, snapshot.ID)
			waitTerminalDeliveries(t, d)
			if rec.State != stateSuccess || !rec.Manual || rec.OutputCommit == "" {
				t.Fatalf("manual job = state %q manual=%t output=%q reason=%q",
					rec.State, rec.Manual, rec.OutputCommit, rec.Reason)
			}
			a, _ := loadPersistedAssessment(t, d, rec.ID)
			assertAssessmentMatrixDecision(t, a,
				assessment.ClassificationProductionReady, true, nil,
				[]string{assessment.WarningQualityPolicyAbsent})
			if a.Subject.ExecutionPlanMode != "manual" ||
				a.PublicationPolicy.Historical ||
				a.PublicationPolicy.SideEffects.Downstream {
				t.Fatalf("manual subject/policy = %+v / %+v", a.Subject, a.PublicationPolicy)
			}
			if a.Publication.Outcome != "published" || a.Publication.OutputCommitLifecycle == nil ||
				*a.Publication.OutputCommitLifecycle != assessment.LifecycleFinished {
				t.Fatalf("manual publication = %+v", a.Publication)
			}
			assertAssessmentMatrixSummary(t, d, rec, a)
		})

		t.Run("manually authored dataset commit outside job assessment", func(t *testing.T) {
			d, h, _, source := promotionEligibilityFixture(t)
			// The source commit has no producing job: revision views must not
			// fabricate a job assessment.
			code, raw := assessmentSurfaceGet(t, d.apiHandler(), "/api/v1/explain/commit/"+source.ID)
			if code != 200 {
				t.Fatalf("explain manual dataset commit status=%d body=%s", code, raw)
			}
			m := assessmentSurfaceSummaryMap(t, "manual dataset commit",
				assessmentSurfaceDecodeMap(t, "manual dataset commit", raw))
			if m["origin"] != client.AssessmentOriginExternal || m["available"] != false ||
				m["persisted"] != false ||
				m["classification"] != assessmentSurfaceClassificationExternal ||
				m["productionEligible"] != false {
				t.Fatalf("manual dataset commit assessment = %v", m)
			}
			assertAssessmentSurfaceReason(t, "manual dataset commit", m, assessmentSurfaceExternalUnassessed)

			// Promotion keeps its explicit validation/allowEmpty behavior and
			// produces no producer-job assessment entries.
			code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
				Source: "data@staging", Destination: "data@production",
			})
			if code != 200 {
				t.Fatalf("manual dataset promotion plan status=%d body=%s", code, raw)
			}
			plan := promotionTestDecodePlan(t, raw)
			if !plan.Applyable || plan.Validation.Outcome != promotion.OutcomeSkipped ||
				len(plan.Validation.Checks) != 0 || len(plan.Blocking) != 0 ||
				!plan.Provenance.Complete || len(plan.Provenance.ProducerJobs) != 0 {
				t.Fatalf("manual dataset promotion plan = applyable=%t validation=%+v provenance=%+v blocking=%+v",
					plan.Applyable, plan.Validation, plan.Provenance, plan.Blocking)
			}
		})
	})

	t.Run("historical replay policy", func(t *testing.T) {
		d, st, _ := rpNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := assessmentTestPipeline("assess-matrix-history")
		rpSavePipeline(t, d, p, 1)
		orig := rpTriggerAndWait(t, d, p.Name, c1)
		waitTerminalDeliveries(t, d)
		if orig.State != stateSuccess || orig.OutputCommit == "" {
			t.Fatalf("original job = %s output=%q reason=%q", orig.State, orig.OutputCommit, orig.Reason)
		}
		liveHead := st.HeadCommit(p.Name, "master")
		if liveHead == "" {
			t.Fatal("original job did not publish production output")
		}

		res, err := d.replayJob(orig.ID, false)
		if err != nil {
			t.Fatalf("replay: %v", err)
		}
		replayed := rpWaitTerminal(t, d, res.JobID)
		waitTerminalDeliveries(t, d)
		if replayed.State != stateSuccess || replayed.OutputCommit == "" {
			t.Fatalf("replay job = %s output=%q reason=%q", replayed.State, replayed.OutputCommit, replayed.Reason)
		}
		a, _ := loadPersistedAssessment(t, d, replayed.ID)
		assertAssessmentMatrixDecision(t, a,
			assessment.ClassificationProductionReady, true, nil,
			[]string{assessment.WarningQualityPolicyAbsent})
		if !a.PublicationPolicy.Historical {
			t.Fatalf("historical policy not recorded: %+v", a.PublicationPolicy)
		}
		se := a.PublicationPolicy.SideEffects
		if se.Egress || se.Downstream || se.LiveDedup || se.Stats || se.Health {
			t.Fatalf("historical policy side effects must be isolated: %+v", se)
		}
		if a.PublicationPolicy.PartialOutputPolicy != "none" ||
			a.Subject.ReplayOf != orig.ID ||
			a.Subject.OutputBranch != replayBranchFor(orig.ID) ||
			a.Subject.ReplayOf == "" {
			t.Fatalf("historical subject/policy = %+v / %+v", a.Subject, a.PublicationPolicy)
		}
		if a.Publication.Outcome != "published" || a.Publication.OutputCommitLifecycle == nil ||
			*a.Publication.OutputCommitLifecycle != assessment.LifecycleFinished {
			t.Fatalf("historical publication = %+v", a.Publication)
		}
		if head := st.HeadCommit(p.Name, "master"); head != liveHead {
			t.Fatalf("historical replay moved live branch %q -> %q", liveHead, head)
		}
		assertAssessmentMatrixSummary(t, d, replayed, a)
	})
}
