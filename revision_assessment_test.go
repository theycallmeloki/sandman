package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/quality"
)

func assessmentTestPipeline(name string) client.Pipeline {
	return client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf hello > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
	}
}

func assessmentTestFailedPipeline(name string) client.Pipeline {
	return client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `exit 1`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
	}
}

func loadPersistedAssessment(t *testing.T, d *daemon, jobID string) (*assessment.Assessment, []byte) {
	t.Helper()
	path := filepath.Join(d.state, "assessments", jobID+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read assessment for %s: %v", jobID, err)
	}
	a, err := assessment.Decode(b)
	if err != nil {
		t.Fatalf("decode assessment for %s: %v\n%s", jobID, err, b)
	}
	return a, b
}

func hasReasonCode(reasons []assessment.Reason, code string) bool {
	for _, r := range reasons {
		if r.Code == code && r.Blocking {
			return true
		}
	}
	return false
}

func hasWarningCode(warnings []assessment.Warning, code string) bool {
	for _, w := range warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func TestRevisionAssessmentSuccessPersistedAndImmutable(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := assessmentTestPipeline("assess-success")
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess || job.OutputCommit == "" {
		t.Fatalf("job = %s output=%q reason=%q", job.State, job.OutputCommit, job.Reason)
	}
	if job.AssessmentID == "" || job.AssessmentHash == "" {
		t.Fatalf("terminal job record missing assessment anchors: id=%q hash=%q", job.AssessmentID, job.AssessmentHash)
	}
	a, raw := loadPersistedAssessment(t, d, job.ID)
	if a.ID != job.AssessmentID || a.AssessmentHash != job.AssessmentHash {
		t.Fatalf("assessment anchors = %s/%s, job = %s/%s", a.ID, a.AssessmentHash, job.AssessmentID, job.AssessmentHash)
	}
	if a.SchemaVersion != 1 || a.RulesVersion != 1 {
		t.Fatalf("schema/rules version = %d/%d", a.SchemaVersion, a.RulesVersion)
	}
	if a.ID != assessment.ComputeID(job.Pipeline, job.ID) {
		t.Fatalf("assessment id = %q, want deterministic %q", a.ID, assessment.ComputeID(job.Pipeline, job.ID))
	}
	if a.Classification != assessment.ClassificationProductionReady || !a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v gaps=%+v", a.Classification, a.ProductionEligible, a.Reasons, a.Evidence.Gaps)
	}
	if len(a.Reasons) != 0 {
		t.Fatalf("production_ready reasons = %+v", a.Reasons)
	}
	if !hasWarningCode(a.Warnings, assessment.WarningQualityPolicyAbsent) {
		t.Fatalf("warnings = %+v, want quality_policy_absent", a.Warnings)
	}
	if a.Subject.Repo != p.Name || a.Subject.Pipeline != p.Name || a.Subject.JobID != job.ID ||
		a.Subject.OutputCommit != job.OutputCommit || a.Subject.OutputBranch != "master" ||
		a.Subject.PipelineVersion != 1 || a.Subject.ManifestID == "" ||
		a.Subject.ExecutionPlanHash == "" || a.Subject.ExecutionIdentityKey == "" {
		t.Fatalf("subject = %+v", a.Subject)
	}
	if a.Execution.State != assessment.ExecutionSuccess || a.Execution.Outcome != assessment.OutcomeSuccess {
		t.Fatalf("execution = %+v", a.Execution)
	}
	if a.Datums.Total != 1 || a.Datums.Processed != 1 || a.Datums.Failed != 0 ||
		a.Datums.PartialOutput || a.Datums.DatumResultsHash == nil {
		t.Fatalf("datums = %+v", a.Datums)
	}
	if a.Quality.Declared || a.Quality.Required || a.Quality.EvidenceState != assessment.QualityAbsentPolicy ||
		a.Quality.ReportAvailable || len(a.Quality.FailedChecks) != 0 {
		t.Fatalf("quality = %+v", a.Quality)
	}
	if a.Publication.Outcome != "published" || a.Publication.OutputCommitLifecycle == nil ||
		*a.Publication.OutputCommitLifecycle != assessment.LifecycleFinished {
		t.Fatalf("publication = %+v", a.Publication)
	}
	if !a.PublicationPolicy.RequireValidEvidence || a.PublicationPolicy.Historical ||
		a.PublicationPolicy.QualityRequired || a.PublicationPolicy.PartialOutputPolicy != "none" {
		t.Fatalf("publicationPolicy = %+v", a.PublicationPolicy)
	}
	if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
		t.Fatalf("evidence = %+v", a.Evidence)
	}
	if a.Evidence.Digests.Manifest == nil || a.Evidence.Digests.ExecutionPlan == nil ||
		a.Evidence.Digests.PipelineVersion == nil || a.Evidence.Digests.Commit == nil {
		t.Fatalf("evidence digests = %+v", a.Evidence.Digests)
	}
	if !bytes.Contains(raw, []byte(`"assessmentId":"`+a.ID+`"`)) && !bytes.Contains(raw, []byte(a.ID)) {
		t.Fatalf("assessment file does not carry its id: %s", raw)
	}

	// The durable job record carries the additive anchors.
	var onDisk map[string]any
	jb, err := os.ReadFile(filepath.Join(d.jobDir(job.ID), "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(jb, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk["assessmentId"] != a.ID || onDisk["assessmentHash"] != a.AssessmentHash {
		t.Fatalf("job record assessment anchors = %v/%v", onDisk["assessmentId"], onDisk["assessmentHash"])
	}

	// Re-ensuring is idempotent and preserves the exact bytes.
	if err := d.ensureRevisionAssessment(job); err != nil {
		t.Fatalf("idempotent ensure: %v", err)
	}
	_, raw2 := loadPersistedAssessment(t, d, job.ID)
	if !bytes.Equal(raw, raw2) {
		t.Fatal("idempotent ensure rewrote assessment bytes")
	}

	// A conflicting document for the same deterministic id is refused and
	// never overwrites the immutable record.
	conflict := *a
	conflict.Execution.Reason = "tampered"
	conflict.AssessmentHash = ""
	if err := conflict.Seal(); err != nil {
		t.Fatal(err)
	}
	if _, err := assessment.Save(assessment.Root(d.state), &conflict); err == nil || !strings.Contains(err.Error(), "integrity conflict") {
		t.Fatalf("conflicting assessment write error = %v, want integrity conflict", err)
	}
	_, raw3 := loadPersistedAssessment(t, d, job.ID)
	if !bytes.Equal(raw, raw3) {
		t.Fatal("conflicting write overwrote the immutable assessment")
	}

	// Deleting the job record preserves the immutable assessment evidence.
	if err := d.deleteJob(job.ID); err != nil {
		t.Fatalf("delete job: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.state, "assessments", job.ID+".json")); err != nil {
		t.Fatalf("assessment did not survive job deletion: %v", err)
	}
}

func TestRevisionAssessmentPartialFailure(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("assess-partial", `{"maxFailureRatio":0.5}`)
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("partial job state = %s, want failure", job.State)
	}
	a, _ := loadPersistedAssessment(t, d, job.ID)
	if a.Classification != assessment.ClassificationExecutionFailed || a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v gaps=%+v", a.Classification, a.ProductionEligible, a.Reasons, a.Evidence.Gaps)
	}
	if !a.Datums.PartialOutput || a.Datums.Failed != 1 || a.Datums.Processed != 1 ||
		a.Execution.Outcome != assessment.OutcomePartial {
		t.Fatalf("partial datums/execution = %+v / %+v", a.Datums, a.Execution)
	}
	for _, code := range []string{assessment.ReasonPartialOutput, assessment.ReasonProducerFailed, assessment.ReasonNotPublished} {
		if !hasReasonCode(a.Reasons, code) {
			t.Errorf("partial reasons = %+v, missing %s", a.Reasons, code)
		}
	}
	if a.Quality.EvidenceState != assessment.QualityPassed || a.Publication.Outcome != "retained" ||
		a.Publication.OutputCommitLifecycle == nil || *a.Publication.OutputCommitLifecycle != assessment.LifecycleRetain {
		t.Fatalf("quality/publication = %+v / %+v", a.Quality, a.Publication)
	}
	if a.PublicationPolicy.PartialOutputPolicy != "retain" || !a.PublicationPolicy.QualityRequired {
		t.Fatalf("publicationPolicy = %+v", a.PublicationPolicy)
	}
	if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
		t.Fatalf("partial evidence = %+v", a.Evidence)
	}
}

func TestRevisionAssessmentExecutionFailure(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := assessmentTestFailedPipeline("assess-fail")
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("failed job state = %s, want failure", job.State)
	}
	a, _ := loadPersistedAssessment(t, d, job.ID)
	if a.Classification != assessment.ClassificationExecutionFailed || a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
	}
	if a.Execution.State != assessment.ExecutionFailure || a.Datums.Failed != 1 ||
		a.Datums.PartialOutput {
		t.Fatalf("failure execution/datums = %+v / %+v", a.Execution, a.Datums)
	}
	if !hasReasonCode(a.Reasons, assessment.ReasonProducerFailed) {
		t.Fatalf("failure reasons = %+v, want producer_failed", a.Reasons)
	}
	if !a.Evidence.Complete {
		t.Fatalf("failure evidence unexpectedly incomplete: %+v", a.Evidence.Gaps)
	}
}

func TestRevisionAssessmentQualityRejected(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("assess-quality-reject", `{
		"minFiles": 1,
		"requiredPaths": ["missing.txt"],
		"quarantine": {"enabled": false}
	}`)
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("quality rejected job state = %s, want failure", job.State)
	}
	a, _ := loadPersistedAssessment(t, d, job.ID)
	if a.Classification != assessment.ClassificationQualityRejected || a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v gaps=%+v", a.Classification, a.ProductionEligible, a.Reasons, a.Evidence.Gaps)
	}
	if !a.Quality.Declared || !a.Quality.Required || a.Quality.EvidenceState != assessment.QualityFailed ||
		!a.Quality.ReportAvailable || a.Quality.Passed == nil || *a.Quality.Passed ||
		len(a.Quality.FailedChecks) == 0 {
		t.Fatalf("quality evidence = %+v", a.Quality)
	}
	if !hasReasonCode(a.Reasons, assessment.ReasonQualityRejected) {
		t.Fatalf("reasons = %+v, want quality_rejected", a.Reasons)
	}
	if !a.Evidence.Complete || len(a.Evidence.Gaps) != 0 {
		t.Fatalf("verified failure evidence should be complete: %+v", a.Evidence)
	}
}

func TestRevisionAssessmentMissingEvidence(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("assess-missing-evidence", `{"minFiles": 1}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	persisted, _ := loadPersistedAssessment(t, d, job.ID)
	if persisted.Classification != assessment.ClassificationProductionReady {
		t.Fatalf("baseline assessment classification = %s (%+v)", persisted.Classification, persisted.Evidence.Gaps)
	}
	reportPath := filepath.Join(d.jobDir(job.ID), quality.ReportFileName)
	mirrorPath := quality.ProtectedReportPath(d.state, job.ID)
	reportBytes, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	mirrorBytes, err := os.ReadFile(mirrorPath)
	if err != nil {
		t.Fatal(err)
	}
	restoreEvidence := func(t *testing.T) {
		t.Helper()
		if err := os.WriteFile(reportPath, reportBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mirrorPath, mirrorBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("missing quality report", func(t *testing.T) {
		restoreEvidence(t)
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(d.jobDir(job.ID), quality.ReportFileName)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(quality.ProtectedReportPath(d.state, job.ID)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		a, err := d.buildRevisionAssessment(rec)
		if err != nil {
			t.Fatalf("build missing-quality assessment: %v", err)
		}
		if a.Classification != assessment.ClassificationUnverified || a.ProductionEligible {
			t.Fatalf("classification/eligible = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
		}
		if a.Quality.EvidenceState != assessment.QualityUnavailable || !hasReasonCode(a.Reasons, assessment.ReasonQualityEvidenceUnavailable) {
			t.Fatalf("quality evidence/reasons = %+v / %+v", a.Quality, a.Reasons)
		}
		if a.Evidence.Complete || len(a.Evidence.Gaps) == 0 {
			t.Fatalf("missing quality report evidence = %+v", a.Evidence)
		}
	})

	t.Run("missing manifest", func(t *testing.T) {
		restoreEvidence(t)
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec.Manifest = nil
		a, err := d.buildRevisionAssessment(rec)
		if err != nil {
			t.Fatalf("build missing-manifest assessment: %v", err)
		}
		if a.Classification != assessment.ClassificationUnverified || a.ProductionEligible {
			t.Fatalf("classification/eligible = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
		}
		if !hasReasonCode(a.Reasons, assessment.ReasonManifestMissing) || a.Datums.DatumResultsHash != nil {
			t.Fatalf("missing manifest reasons/datum hash = %+v / %+v", a.Reasons, a.Datums.DatumResultsHash)
		}
	})

	t.Run("tampered quality report", func(t *testing.T) {
		restoreEvidence(t)
		rec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := quality.LoadReport(d.jobDir(job.ID))
		if err != nil {
			t.Fatal(err)
		}
		// Rewrite the report with a changed contract binding; the job's
		// expected contract hash no longer matches.
		rep.Checks = append(rep.Checks, quality.CheckResult{Name: "extra", Status: quality.StatusPassed, Passed: true})
		if err := quality.SaveReport(d.jobDir(job.ID), rep); err != nil {
			t.Fatal(err)
		}
		a, err := d.buildRevisionAssessment(rec)
		if err != nil {
			t.Fatalf("build tampered-quality assessment: %v", err)
		}
		if a.Classification != assessment.ClassificationUnverified || a.ProductionEligible {
			t.Fatalf("classification/eligible = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
		}
		if a.Quality.EvidenceState != assessment.QualityMismatchedHash ||
			!hasReasonCode(a.Reasons, assessment.ReasonQualityMismatchedHash) {
			t.Fatalf("tampered quality evidence = %+v reasons=%+v", a.Quality, a.Reasons)
		}
	})
}

func TestRevisionAssessmentQualitySuccessProductionReady(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("assess-quality-pass", `{"minFiles": 1, "requiredPaths": ["result.txt"]}`)
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess {
		t.Fatalf("quality success job state = %s (%s)", job.State, job.Reason)
	}
	a, _ := loadPersistedAssessment(t, d, job.ID)
	if a.Classification != assessment.ClassificationProductionReady || !a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v gaps=%+v", a.Classification, a.ProductionEligible, a.Reasons, a.Evidence.Gaps)
	}
	if !a.Quality.Declared || !a.Quality.Required || a.Quality.EvidenceState != assessment.QualityPassed ||
		!a.Quality.ReportAvailable || !a.Quality.ProtectedMirrorAvailable ||
		a.Quality.Passed == nil || !*a.Quality.Passed || a.Quality.ReportHash == nil ||
		a.Quality.Contract == nil || a.Quality.Contract.OutputCommit != job.OutputCommit {
		t.Fatalf("quality evidence = %+v", a.Quality)
	}
	if a.Evidence.Digests.QualityReport == nil || a.Evidence.Digests.QualityContract == nil {
		t.Fatalf("quality evidence digests = %+v", a.Evidence.Digests)
	}
	if !a.PublicationPolicy.QualityRequired || a.PublicationPolicy.QualityPolicyHash == nil ||
		a.PublicationPolicy.PartialOutputPolicy != "retain" {
		t.Fatalf("publicationPolicy = %+v", a.PublicationPolicy)
	}
	if !a.Evidence.Complete {
		t.Fatalf("quality success evidence incomplete: %+v", a.Evidence.Gaps)
	}
}

func TestRevisionAssessmentZeroDatumNoOutput(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := zeroDatumTestPipeline("assess-zero", "src", "/*.csv", "")
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess || job.OutputCommit != "" {
		t.Fatalf("zero-datum job = %s output=%q", job.State, job.OutputCommit)
	}
	a, _ := loadPersistedAssessment(t, d, job.ID)
	if a.Classification != assessment.ClassificationNoOutput || a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
	}
	if a.Subject.OutputCommit != "" || a.Execution.ZeroDatumCategory != string(quality.ZeroDatumCategoryLegitimateEmpty) {
		t.Fatalf("zero-datum subject/execution = %+v / %+v", a.Subject, a.Execution)
	}
	if !hasReasonCode(a.Reasons, assessment.ReasonNoOutputCommit) ||
		!hasReasonCode(a.Reasons, assessment.ReasonZeroDatumEmpty) {
		t.Fatalf("zero-datum reasons = %+v", a.Reasons)
	}
	if !a.Evidence.Complete {
		t.Fatalf("zero-datum evidence incomplete: %+v", a.Evidence.Gaps)
	}
}

func TestEnsureRevisionAssessmentRejectsConflictingExistingEvidence(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := assessmentTestPipeline("assess-identity")
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess || job.OutputCommit == "" || job.AssessmentID == "" || job.AssessmentHash == "" {
		t.Fatalf("job = %s output=%q anchors=%q/%q", job.State, job.OutputCommit, job.AssessmentID, job.AssessmentHash)
	}
	a, raw := loadPersistedAssessment(t, d, job.ID)
	if a.Subject.OutputCommit != job.OutputCommit || a.Subject.PipelineVersion != job.Version {
		t.Fatalf("assessment subject = %+v, job output=%q version=%d", a.Subject, job.OutputCommit, job.Version)
	}
	assertPersistedUnchanged := func(bytesBefore []byte) {
		t.Helper()
		_, after := loadPersistedAssessment(t, d, job.ID)
		if !bytes.Equal(bytesBefore, after) {
			t.Fatal("ensureRevisionAssessment rewrote persisted assessment bytes")
		}
	}

	t.Run("conflicting output commit", func(t *testing.T) {
		bad := *job
		bad.OutputCommit = "different-output-commit"
		bad.AssessmentID = ""
		bad.AssessmentHash = ""
		err := d.ensureRevisionAssessment(&bad)
		if err == nil || !errors.Is(err, assessment.ErrConflict) || !strings.Contains(err.Error(), "output commit") {
			t.Fatalf("error = %v, want output commit integrity conflict", err)
		}
		if bad.AssessmentID != "" || bad.AssessmentHash != "" {
			t.Fatalf("failed ensure mutated anchors: id=%q hash=%q", bad.AssessmentID, bad.AssessmentHash)
		}
		assertPersistedUnchanged(raw)
	})

	t.Run("conflicting pipeline version", func(t *testing.T) {
		bad := *job
		bad.Version = a.Subject.PipelineVersion + 1
		bad.AssessmentID = ""
		bad.AssessmentHash = ""
		err := d.ensureRevisionAssessment(&bad)
		if err == nil || !errors.Is(err, assessment.ErrConflict) || !strings.Contains(err.Error(), "pipeline version") {
			t.Fatalf("error = %v, want pipeline version integrity conflict", err)
		}
		if bad.AssessmentID != "" || bad.AssessmentHash != "" {
			t.Fatalf("failed ensure mutated anchors: id=%q hash=%q", bad.AssessmentID, bad.AssessmentHash)
		}
		assertPersistedUnchanged(raw)
	})

	t.Run("repo check preserved", func(t *testing.T) {
		bad := *job
		bad.Pipeline = "different-pipeline"
		bad.AssessmentID = ""
		bad.AssessmentHash = ""
		err := d.ensureRevisionAssessment(&bad)
		if err == nil || !errors.Is(err, assessment.ErrConflict) || !strings.Contains(err.Error(), "subject repo") {
			t.Fatalf("error = %v, want subject repo integrity conflict", err)
		}
		if bad.AssessmentID != "" || bad.AssessmentHash != "" {
			t.Fatalf("failed ensure mutated anchors: id=%q hash=%q", bad.AssessmentID, bad.AssessmentHash)
		}
		assertPersistedUnchanged(raw)
	})

	t.Run("idempotent write", func(t *testing.T) {
		again := *job
		if err := d.ensureRevisionAssessment(&again); err != nil {
			t.Fatalf("idempotent ensure: %v", err)
		}
		if again.AssessmentID != a.ID || again.AssessmentHash != a.AssessmentHash {
			t.Fatalf("anchors = %q/%q, want %q/%q", again.AssessmentID, again.AssessmentHash, a.ID, a.AssessmentHash)
		}
		assertPersistedUnchanged(raw)
	})

	t.Run("valid legacy anchors and missing version", func(t *testing.T) {
		legacy := *job
		legacy.AssessmentID = ""
		legacy.AssessmentHash = ""
		legacy.Version = 0 // legacy record before archived pipeline version
		if err := d.ensureRevisionAssessment(&legacy); err != nil {
			t.Fatalf("valid legacy ensure: %v", err)
		}
		if legacy.AssessmentID != a.ID || legacy.AssessmentHash != a.AssessmentHash {
			t.Fatalf("legacy anchors = %q/%q, want %q/%q", legacy.AssessmentID, legacy.AssessmentHash, a.ID, a.AssessmentHash)
		}
		assertPersistedUnchanged(raw)
	})
}
