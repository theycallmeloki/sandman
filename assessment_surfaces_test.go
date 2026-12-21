package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
)

func assessmentSurfaceGet(t *testing.T, h http.Handler, path string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func assessmentSurfaceDecodeMap(t *testing.T, label string, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s is not valid JSON: %v\n%s", label, err, raw)
	}
	return m
}

func assessmentSurfaceSummaryMap(t *testing.T, label string, doc map[string]any) map[string]any {
	t.Helper()
	raw, ok := doc["assessment"]
	if !ok {
		t.Fatalf("%s missing assessment field: %v", label, doc)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("%s assessment is not an object: %v", label, raw)
	}
	for _, key := range []string{"available", "origin", "persisted", "rulesVersion", "classification", "productionEligible", "reasons", "warnings"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("%s assessment missing %q: %v", label, key, m)
		}
	}
	if _, ok := m["reasons"].([]any); !ok {
		t.Fatalf("%s assessment reasons is not an array: %v", label, m["reasons"])
	}
	if _, ok := m["warnings"].([]any); !ok {
		t.Fatalf("%s assessment warnings is not an array: %v", label, m["warnings"])
	}
	return m
}

func assertAssessmentSurfaceReason(t *testing.T, label string, m map[string]any, code string) {
	t.Helper()
	reasons, _ := m["reasons"].([]any)
	for _, raw := range reasons {
		r, ok := raw.(map[string]any)
		if ok && r["code"] == code {
			return
		}
	}
	t.Fatalf("%s assessment reasons missing %q: %v", label, code, reasons)
}

func TestRevisionAssessmentInspectExplainPersisted(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	cm := explainTestCommit(t, d, "data", "master", map[string]string{"out.txt": "hello"}, nil)
	rec := promotionTestJobRec("job-assess-inspect", "train", cm.ID, "manifest-inspect", nil)
	a := promotionTestPersistAssessment(t, d, rec, stateSuccess)
	if a.Classification != assessment.ClassificationProductionReady || !a.ProductionEligible {
		t.Fatalf("fixture assessment = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
	}
	rec.AssessmentID = a.ID
	rec.AssessmentHash = a.AssessmentHash
	promotionTestWriteJob(t, d, rec)

	// Job inspection API: additive assessment summary with persisted identity.
	code, raw := assessmentSurfaceGet(t, h, "/api/v1/jobs/"+rec.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect job status=%d body=%s", code, raw)
	}
	doc := assessmentSurfaceDecodeMap(t, "inspect job", raw)
	m := assessmentSurfaceSummaryMap(t, "inspect job", doc)
	if m["available"] != true || m["origin"] != client.AssessmentOriginPersisted || m["persisted"] != true ||
		m["id"] != a.ID || m["assessmentHash"] != a.AssessmentHash ||
		m["classification"] != assessment.ClassificationProductionReady ||
		m["productionEligible"] != true || m["rulesVersion"] != float64(assessment.RulesVersion) {
		t.Fatalf("inspect job assessment = %v", m)
	}
	if _, ok := doc["assessmentId"]; !ok {
		t.Fatalf("inspect job missing assessmentId anchor: %v", doc)
	}
	var inspected client.Job
	if err := json.Unmarshal(raw, &inspected); err != nil {
		t.Fatal(err)
	}
	if inspected.Assessment == nil || inspected.Assessment.ID != a.ID ||
		inspected.Assessment.Origin != client.AssessmentOriginPersisted ||
		!inspected.Assessment.ProductionEligible {
		t.Fatalf("decoded job assessment = %+v", inspected.Assessment)
	}

	// Explain job: same persisted summary.
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/explain/job/"+rec.ID)
	if code != http.StatusOK {
		t.Fatalf("explain job status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "explain job", assessmentSurfaceDecodeMap(t, "explain job", raw))
	if m["origin"] != client.AssessmentOriginPersisted || m["id"] != a.ID ||
		m["classification"] != assessment.ClassificationProductionReady || m["productionEligible"] != true {
		t.Fatalf("explain job assessment = %v", m)
	}
	var explained client.ExplainJob
	if err := json.Unmarshal(raw, &explained); err != nil {
		t.Fatal(err)
	}
	if explained.Assessment == nil || explained.Assessment.AssessmentHash != a.AssessmentHash ||
		len(explained.Assessment.Warnings) != 1 || explained.Assessment.Warnings[0].Code != assessment.WarningQualityPolicyAbsent {
		t.Fatalf("decoded explain job assessment = %+v", explained.Assessment)
	}

	// Explain commit: single producer is exposed as the revision assessment.
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/explain/commit/"+cm.ID)
	if code != http.StatusOK {
		t.Fatalf("explain commit status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "explain commit", assessmentSurfaceDecodeMap(t, "explain commit", raw))
	if m["origin"] != client.AssessmentOriginPersisted || m["id"] != a.ID ||
		m["classification"] != assessment.ClassificationProductionReady || m["productionEligible"] != true {
		t.Fatalf("explain commit assessment = %v", m)
	}
	var explainedCommit client.ExplainCommit
	if err := json.Unmarshal(raw, &explainedCommit); err != nil {
		t.Fatal(err)
	}
	if explainedCommit.Assessment == nil || explainedCommit.Assessment.Origin != client.AssessmentOriginPersisted ||
		explainedCommit.Assessment.Classification != assessment.ClassificationProductionReady {
		t.Fatalf("decoded explain commit assessment = %+v", explainedCommit.Assessment)
	}
}

func TestRevisionAssessmentInspectExplainLegacyAbsenceAndUnavailable(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	cm := explainTestCommit(t, d, "data", "master", map[string]string{"out.txt": "hello"}, nil)

	// Terminal job without a persisted assessment: read-only legacy view.
	legacy := promotionTestJobRec("job-assess-legacy", "train", cm.ID, "manifest-legacy", nil)
	promotionTestWriteJob(t, d, legacy)
	code, raw := assessmentSurfaceGet(t, h, "/api/v1/jobs/"+legacy.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect legacy status=%d body=%s", code, raw)
	}
	m := assessmentSurfaceSummaryMap(t, "legacy inspect", assessmentSurfaceDecodeMap(t, "legacy inspect", raw))
	if m["available"] != true || m["origin"] != client.AssessmentOriginLegacyDerived || m["persisted"] != false {
		t.Fatalf("legacy inspect assessment = %v", m)
	}
	if _, ok := m["id"]; ok {
		t.Fatalf("legacy inspect summary carries persisted id: %v", m)
	}
	if _, ok := m["assessmentHash"]; ok {
		t.Fatalf("legacy inspect summary carries persisted hash: %v", m)
	}
	if m["classification"] != assessment.ClassificationUnverified || m["productionEligible"] != false {
		t.Fatalf("legacy inspect decision = %v", m)
	}
	assertAssessmentSurfaceReason(t, "legacy inspect", m, assessment.ReasonPipelineVersionUnavailable)

	// Explain job carries the same legacy summary.
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/explain/job/"+legacy.ID)
	if code != http.StatusOK {
		t.Fatalf("explain legacy status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "legacy explain", assessmentSurfaceDecodeMap(t, "legacy explain", raw))
	if m["origin"] != client.AssessmentOriginLegacyDerived || m["persisted"] != false {
		t.Fatalf("legacy explain assessment = %v", m)
	}

	// A run-record anchor whose assessment file is missing fails closed as
	// an explicit unavailable summary rather than silently deriving.
	missing := promotionTestJobRec("job-assess-missing", "train", cm.ID, "manifest-missing", nil)
	missing.AssessmentID = "ra-missing"
	missing.AssessmentHash = strings.Repeat("a", 64)
	promotionTestWriteJob(t, d, missing)
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/jobs/"+missing.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect missing assessment status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "missing", assessmentSurfaceDecodeMap(t, "missing", raw))
	if m["available"] != false || m["origin"] != client.AssessmentOriginAbsent || m["persisted"] != false ||
		m["classification"] != assessment.ClassificationUnverified || m["productionEligible"] != false {
		t.Fatalf("missing assessment summary = %v", m)
	}
	assertAssessmentSurfaceReason(t, "missing", m, assessmentSurfaceUnavailable)

	// An unreadable/corrupt persisted record is also explicit unavailable.
	corrupt := promotionTestJobRec("job-assess-corrupt", "train", cm.ID, "manifest-corrupt", nil)
	promotionTestWriteJob(t, d, corrupt)
	assessmentDir := filepath.Join(d.state, "assessments")
	if err := os.MkdirAll(assessmentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assessmentDir, corrupt.ID+".json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/jobs/"+corrupt.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect corrupt assessment status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "corrupt", assessmentSurfaceDecodeMap(t, "corrupt", raw))
	if m["available"] != false || m["origin"] != client.AssessmentOriginAbsent ||
		m["classification"] != assessment.ClassificationUnverified || m["productionEligible"] != false {
		t.Fatalf("corrupt assessment summary = %v", m)
	}
	assertAssessmentSurfaceReason(t, "corrupt", m, assessmentSurfaceUnavailable)

	// A persisted assessment bound to a different output revision is refused
	// with an explicit subject mismatch.
	mismatch := promotionTestJobRec("job-assess-mismatch", "train", cm.ID, "manifest-mismatch", nil)
	other := *mismatch
	other.OutputCommit = "ffff0000ffff0000"
	_ = promotionTestPersistAssessment(t, d, &other, stateSuccess)
	promotionTestWriteJob(t, d, mismatch)
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/jobs/"+mismatch.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect mismatch assessment status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "mismatch", assessmentSurfaceDecodeMap(t, "mismatch", raw))
	if m["available"] != false || m["origin"] != client.AssessmentOriginAbsent {
		t.Fatalf("mismatch assessment summary = %v", m)
	}
	assertAssessmentSurfaceReason(t, "mismatch", m, assessmentSurfaceSubjectMismatch)

	// Non-terminal jobs omit the assessment summary entirely.
	nonTerminal := promotionTestJobRec("job-assess-running", "train", "", "manifest-running", nil)
	nonTerminal.State = stateRunning
	nonTerminal.Finished = ""
	promotionTestWriteJob(t, d, nonTerminal)
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/jobs/"+nonTerminal.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect non-terminal status=%d body=%s", code, raw)
	}
	if _, ok := assessmentSurfaceDecodeMap(t, "non-terminal inspect", raw)["assessment"]; ok {
		t.Fatalf("non-terminal inspect unexpectedly has assessment: %s", raw)
	}
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/explain/job/"+nonTerminal.ID)
	if code != http.StatusOK {
		t.Fatalf("explain non-terminal status=%d body=%s", code, raw)
	}
	if _, ok := assessmentSurfaceDecodeMap(t, "non-terminal explain", raw)["assessment"]; ok {
		t.Fatalf("non-terminal explain unexpectedly has assessment: %s", raw)
	}
}

func TestRevisionAssessmentExplainCommitExternalAndAggregate(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()

	// External/manual commit with no producing job.
	external := explainTestCommit(t, d, "data", "master", map[string]string{"a.txt": "one"}, nil)
	code, raw := assessmentSurfaceGet(t, h, "/api/v1/explain/commit/"+external.ID)
	if code != http.StatusOK {
		t.Fatalf("explain external commit status=%d body=%s", code, raw)
	}
	m := assessmentSurfaceSummaryMap(t, "external commit", assessmentSurfaceDecodeMap(t, "external commit", raw))
	if m["origin"] != client.AssessmentOriginExternal || m["available"] != false ||
		m["classification"] != assessmentSurfaceClassificationExternal || m["productionEligible"] != false {
		t.Fatalf("external commit assessment = %v", m)
	}
	assertAssessmentSurfaceReason(t, "external commit", m, assessmentSurfaceExternalUnassessed)

	// Multiple producers aggregate conservatively: the failed producer wins
	// and no single-processor identity is claimed.
	cm := explainTestCommit(t, d, "data", "master", map[string]string{"b.txt": "two"}, nil)
	good := promotionTestJobRec("job-producer-good", "train", cm.ID, "manifest-good", nil)
	bad := promotionTestJobRec("job-producer-bad", "train", cm.ID, "manifest-bad", nil)
	promotionTestWriteJob(t, d, good)
	promotionTestWriteJob(t, d, bad)
	ga := promotionTestPersistAssessment(t, d, good, stateSuccess)
	ba := promotionTestPersistAssessment(t, d, bad, stateFailure)
	good.AssessmentID, good.AssessmentHash = ga.ID, ga.AssessmentHash
	bad.AssessmentID, bad.AssessmentHash = ba.ID, ba.AssessmentHash
	promotionTestWriteJob(t, d, good)
	promotionTestWriteJob(t, d, bad)

	code, raw = assessmentSurfaceGet(t, h, "/api/v1/explain/commit/"+cm.ID)
	if code != http.StatusOK {
		t.Fatalf("explain aggregate commit status=%d body=%s", code, raw)
	}
	m = assessmentSurfaceSummaryMap(t, "aggregate commit", assessmentSurfaceDecodeMap(t, "aggregate commit", raw))
	if m["origin"] != client.AssessmentOriginPersisted || m["available"] != true ||
		m["classification"] != assessment.ClassificationExecutionFailed || m["productionEligible"] != false {
		t.Fatalf("aggregate commit assessment = %v", m)
	}
	if _, ok := m["id"]; ok {
		t.Fatalf("aggregate commit summary claims a single assessment id: %v", m)
	}
	assertAssessmentSurfaceReason(t, "aggregate commit", m, assessment.ReasonProducerFailed)
}
