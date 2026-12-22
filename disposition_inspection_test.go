package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/disposition"
)

func dispositionInspectionSave(t *testing.T, f promotionDispositionFixture, rec disposition.Record) *disposition.Record {
	t.Helper()
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		t.Fatalf("seal disposition: %v", err)
	}
	if _, err := f.d.saveProducerDisposition(&rec); err != nil {
		t.Fatalf("save disposition: %v", err)
	}
	return &rec
}

func dispositionInspectionGetMap(t *testing.T, h http.Handler, path string) map[string]any {
	t.Helper()
	code, raw := assessmentSurfaceGet(t, h, path)
	if code != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", path, code, raw)
	}
	return assessmentSurfaceDecodeMap(t, path, raw)
}

func dispositionInspectionDoc(t *testing.T, label string, doc map[string]any) map[string]any {
	t.Helper()
	raw, ok := doc["disposition"]
	if !ok {
		t.Fatalf("%s missing disposition object: %v", label, doc)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("%s disposition is not an object: %v", label, raw)
	}
	for _, key := range []string{"available", "origin", "persisted", "required", "reason", "blockingReasons", "digests", "producerCount"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("%s disposition missing %q: %v", label, key, m)
		}
	}
	if _, ok := m["blockingReasons"].([]any); !ok {
		t.Fatalf("%s disposition blockingReasons is not an array: %v", label, m["blockingReasons"])
	}
	if _, ok := m["digests"].(map[string]any); !ok {
		t.Fatalf("%s disposition digests is not an object: %v", label, m["digests"])
	}
	if _, ok := m["reason"].(map[string]any); !ok {
		t.Fatalf("%s disposition reason is not an object: %v", label, m["reason"])
	}
	return m
}

func dispositionInspectionAssertFields(t *testing.T, label string, m map[string]any, want map[string]any) {
	t.Helper()
	for key, expected := range want {
		if got := m[key]; !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s disposition.%s = %#v, want %#v (%v)", label, key, got, expected, m)
		}
	}
}

func dispositionInspectionBlocking(m map[string]any) []string {
	raw, _ := m["blockingReasons"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestProducerDispositionInspectionSurfaces(t *testing.T) {
	type tc struct {
		name             string
		commitLife       string
		jobState         string
		completeness     string
		state            string
		outcome          string
		pub              string
		dispLifecycle    string
		reason           string
		blocking         []string
		partial          bool
		source           string
		wantBlocking     []string
		wantCompleteness string
	}
	cases := []tc{
		{
			name: "complete", commitLife: "finished", jobState: stateSuccess,
			completeness: disposition.CompletenessComplete, state: disposition.StateSuccess,
			outcome: "success", pub: disposition.PubPublished, dispLifecycle: disposition.LifecycleFinished,
			reason: "producer_complete", blocking: []string{}, source: disposition.SourceSettlement,
			wantBlocking: []string{}, wantCompleteness: disposition.CompletenessComplete,
		},
		{
			name: "failed", commitLife: "abandoned", jobState: stateFailure,
			completeness: disposition.CompletenessFailed, state: disposition.StateFailure,
			outcome: "failure", pub: disposition.PubSuppressed, dispLifecycle: disposition.LifecycleAbandoned,
			reason: "producer_failed", blocking: []string{"producer_failed"}, source: disposition.SourceSettlement,
			wantBlocking: []string{"producer_failed"}, wantCompleteness: disposition.CompletenessFailed,
		},
		{
			name: "partial", commitLife: "retained", jobState: stateFailure, partial: true,
			completeness: disposition.CompletenessPartial, state: disposition.StateFailure,
			outcome: "partial_failure", pub: disposition.PubRetained, dispLifecycle: disposition.LifecycleRetained,
			reason: "partial_output", blocking: []string{"partial_output", "producer_failed"}, source: disposition.SourceSettlement,
			wantBlocking: []string{"partial_output", "producer_failed"}, wantCompleteness: disposition.CompletenessPartial,
		},
		{
			name: "abandoned", commitLife: "abandoned", jobState: stateKilled,
			completeness: disposition.CompletenessAbandoned, state: disposition.StateKilled,
			outcome: "cancelled", pub: disposition.PubSuppressed, dispLifecycle: disposition.LifecycleAbandoned,
			reason: "producer_killed", blocking: []string{"not_published", "producer_killed"}, source: disposition.SourceSettlement,
			wantBlocking: []string{"not_published", "producer_killed"}, wantCompleteness: disposition.CompletenessAbandoned,
		},
		{
			name: "unknown", commitLife: "finished", jobState: stateFailure,
			completeness: disposition.CompletenessUnknown, state: disposition.StateUnknown,
			outcome: "unknown", pub: disposition.PubUnknown, dispLifecycle: disposition.LifecycleUnknown,
			reason: "producer_record_deleted", blocking: []string{"producer_disposition_unknown", "producer_record_deleted"},
			source:           disposition.SourceDeletionGuard,
			wantBlocking:     []string{"producer_disposition_unknown", "producer_record_deleted"},
			wantCompleteness: disposition.CompletenessUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPromotionDispositionFixture(t)
			h := f.d.apiHandler()
			jobID := "job-inspect-" + tc.name
			commitID := f.managedCommit(t, jobID, "train", tc.commitLife)
			spec := promotionDispositionSpec{
				jobID: jobID, pipeline: "train", commitID: commitID,
				completeness: tc.completeness, state: tc.state, outcome: tc.outcome,
				pub: tc.pub, lifecycle: tc.dispLifecycle, reasonCode: tc.reason,
				blocking: tc.blocking, partial: tc.partial, source: tc.source,
			}
			rec := spec.record()
			rec.Digests.Commit = new("test-commit-digest")
			rec.Digests.Job = new("test-job-digest")
			rec.Digests.Manifest = new("test-manifest-digest")
			rec.Digests.AssessmentID = "ra-" + jobID
			rec.Digests.AssessmentHash = "test-assessment-hash"
			saved := dispositionInspectionSave(t, f, rec)
			job := f.writeJob(t, jobID, "train", commitID, tc.jobState, tc.partial)
			job.DispositionID = saved.ID
			job.DispositionHash = saved.RecordHash
			f.writeJobRecord(t, job)

			wantCommon := map[string]any{
				"available": true, "origin": client.DispositionOriginPersisted,
				"persisted": true, "required": true,
				"id": saved.ID, "dispositionHash": saved.RecordHash,
				"repo": "data", "outputCommit": commitID,
				"ownership":    client.DispositionOwnershipManaged,
				"completeness": tc.wantCompleteness,
				"state":        tc.state, "outcome": tc.outcome,
				"source":        tc.source,
				"producerKind":  disposition.ProducerJob,
				"producerJobId": jobID,
				"pipeline":      "train", "pipelineVersion": float64(2),
				"publicationOutcome":    tc.pub,
				"outputCommitLifecycle": tc.dispLifecycle,
				"qualityEvidenceState":  disposition.QualityAbsentPolicy,
				"producerCount":         float64(1),
			}

			// Job inspection API: top-level summary, anchors, and assessment attachment.
			doc := dispositionInspectionGetMap(t, h, "/api/v1/jobs/"+jobID)
			m := dispositionInspectionDoc(t, "job inspect", doc)
			dispositionInspectionAssertFields(t, "job inspect", m, wantCommon)
			if got := dispositionInspectionBlocking(m); !reflect.DeepEqual(got, tc.wantBlocking) {
				t.Fatalf("job inspect blocking = %v, want %v", got, tc.wantBlocking)
			}
			reason := m["reason"].(map[string]any)
			if reason["code"] != tc.reason {
				t.Fatalf("job inspect reason = %v, want %q", reason, tc.reason)
			}
			digests := m["digests"].(map[string]any)
			if digests["present"] != true || digests["commit"] != true || digests["job"] != true ||
				digests["manifest"] != true || digests["assessment"] != true ||
				digests["qualityReport"] != false || digests["artifactManifest"] != false {
				t.Fatalf("job inspect digests = %v", digests)
			}
			if doc["dispositionId"] != saved.ID || doc["dispositionHash"] != saved.RecordHash {
				t.Fatalf("job inspect anchors = %v/%v, want %s/%s", doc["dispositionId"], doc["dispositionHash"], saved.ID, saved.RecordHash)
			}
			assessment := assessmentSurfaceSummaryMap(t, "job inspect", doc)
			assessDisp := dispositionInspectionDoc(t, "job inspect assessment", assessment)
			dispositionInspectionAssertFields(t, "job inspect assessment", assessDisp, wantCommon)
			var jobDoc client.Job
			raw := mustMarshalInspect(t, doc)
			if err := json.Unmarshal(raw, &jobDoc); err != nil {
				t.Fatal(err)
			}
			if jobDoc.Disposition == nil || jobDoc.Disposition.ID != saved.ID ||
				jobDoc.Assessment == nil || jobDoc.Assessment.Disposition == nil ||
				jobDoc.Assessment.Disposition.ID != saved.ID {
				t.Fatalf("decoded job = %+v assessment=%+v", jobDoc.Disposition, jobDoc.Assessment)
			}

			// Explain job API: same summary and assessment attachment.
			doc = dispositionInspectionGetMap(t, h, "/api/v1/explain/job/"+jobID)
			m = dispositionInspectionDoc(t, "explain job", doc)
			dispositionInspectionAssertFields(t, "explain job", m, wantCommon)
			assessment = assessmentSurfaceSummaryMap(t, "explain job", doc)
			dispositionInspectionAssertFields(t, "explain job assessment", dispositionInspectionDoc(t, "explain job assessment", assessment), wantCommon)

			// Commit inspection API: additive summary on client.Commit.
			doc = dispositionInspectionGetMap(t, h, "/api/v1/commits/"+commitID)
			m = dispositionInspectionDoc(t, "commit inspect", doc)
			dispositionInspectionAssertFields(t, "commit inspect", m, wantCommon)
			var commitDoc client.Commit
			if err := json.Unmarshal(mustMarshalInspect(t, doc), &commitDoc); err != nil {
				t.Fatal(err)
			}
			if commitDoc.Disposition == nil || commitDoc.Disposition.ID != saved.ID ||
				commitDoc.Disposition.Completeness != tc.wantCompleteness {
				t.Fatalf("commit inspect disposition = %+v", commitDoc.Disposition)
			}

			// Explain commit API: summary plus assessment attachment.
			doc = dispositionInspectionGetMap(t, h, "/api/v1/explain/commit/"+commitID)
			m = dispositionInspectionDoc(t, "explain commit", doc)
			dispositionInspectionAssertFields(t, "explain commit", m, wantCommon)
			assessment = assessmentSurfaceSummaryMap(t, "explain commit", doc)
			dispositionInspectionAssertFields(t, "explain commit assessment", dispositionInspectionDoc(t, "explain commit assessment", assessment), wantCommon)
			var explainCommit client.ExplainCommit
			if err := json.Unmarshal(mustMarshalInspect(t, doc), &explainCommit); err != nil {
				t.Fatal(err)
			}
			if explainCommit.Disposition == nil || explainCommit.Disposition.ID != saved.ID ||
				explainCommit.Assessment == nil || explainCommit.Assessment.Disposition == nil ||
				explainCommit.Assessment.Disposition.ID != saved.ID {
				t.Fatalf("explain commit = %+v assessment=%+v", explainCommit.Disposition, explainCommit.Assessment)
			}
		})
	}
}

func mustMarshalInspect(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProducerDispositionInspectionMissingManualAndUnavailable(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	h := f.d.apiHandler()

	// Managed output revision with no disposition: explicit fail-closed missing.
	jobID := "job-inspect-missing"
	commitID := f.managedCommit(t, jobID, "train", "finished")
	job := f.writeJob(t, jobID, "train", commitID, stateSuccess, false)
	f.writeJobRecord(t, job)

	doc := dispositionInspectionGetMap(t, h, "/api/v1/jobs/"+jobID)
	m := dispositionInspectionDoc(t, "missing job", doc)
	dispositionInspectionAssertFields(t, "missing job", m, map[string]any{
		"available": false, "origin": client.DispositionOriginMissing, "persisted": false,
		"required": true, "ownership": client.DispositionOwnershipManaged,
		"completeness": client.DispositionCompletenessUnknown, "state": disposition.StateMissing,
		"source": "missing", "producerJobId": jobID, "producerCount": float64(0),
	})
	if got := dispositionInspectionBlocking(m); !reflect.DeepEqual(got, []string{"producer_disposition_missing"}) {
		t.Fatalf("missing job blocking = %v", got)
	}
	if m["reason"].(map[string]any)["code"] != "producer_disposition_missing" {
		t.Fatalf("missing job reason = %v", m["reason"])
	}

	doc = dispositionInspectionGetMap(t, h, "/api/v1/commits/"+commitID)
	m = dispositionInspectionDoc(t, "missing commit", doc)
	dispositionInspectionAssertFields(t, "missing commit", m, map[string]any{
		"available": false, "origin": client.DispositionOriginMissing, "persisted": false,
		"required": true, "ownership": client.DispositionOwnershipManaged,
		"completeness": client.DispositionCompletenessUnknown, "producerJobId": jobID,
	})
	doc = dispositionInspectionGetMap(t, h, "/api/v1/explain/commit/"+commitID)
	m = dispositionInspectionDoc(t, "missing explain commit", doc)
	dispositionInspectionAssertFields(t, "missing explain commit", m, map[string]any{
		"available": false, "origin": client.DispositionOriginMissing, "required": true,
	})

	// Direct manual/external revision: no disposition is required and it is
	// never reported as managed-missing.
	manual := explainTestCommit(t, f.d, "data", "master", map[string]string{"manual.txt": "manual"}, nil)
	doc = dispositionInspectionGetMap(t, h, "/api/v1/commits/"+manual.ID)
	m = dispositionInspectionDoc(t, "manual commit", doc)
	dispositionInspectionAssertFields(t, "manual commit", m, map[string]any{
		"available": false, "origin": client.DispositionOriginManual, "persisted": false,
		"required": false, "ownership": client.DispositionOwnershipManual,
		"completeness": client.DispositionCompletenessUnknown, "repo": "data",
		"outputCommit": manual.ID, "producerCount": float64(0),
	})
	if got := dispositionInspectionBlocking(m); len(got) != 0 {
		t.Fatalf("manual commit blocking = %v, want empty", got)
	}
	if m["reason"].(map[string]any)["code"] != "manual_commit" {
		t.Fatalf("manual commit reason = %v", m["reason"])
	}
	doc = dispositionInspectionGetMap(t, h, "/api/v1/explain/commit/"+manual.ID)
	m = dispositionInspectionDoc(t, "manual explain commit", doc)
	dispositionInspectionAssertFields(t, "manual explain commit", m, map[string]any{
		"origin": client.DispositionOriginManual, "ownership": client.DispositionOwnershipManual, "required": false,
	})
	assessment := assessmentSurfaceSummaryMap(t, "manual explain commit", doc)
	if assessment["origin"] != client.AssessmentOriginExternal || assessment["classification"] != assessmentSurfaceClassificationExternal {
		t.Fatalf("manual explain commit assessment = %v", assessment)
	}

	// Optional persisted manual disposition: read-only and still non-required.
	manualSpec := promotionDispositionSpec{
		commitID: manual.ID, completeness: disposition.CompletenessComplete,
		state: disposition.StateSuccess, outcome: "success", pub: disposition.PubPublished,
		lifecycle: disposition.LifecycleFinished, reasonCode: "manual_commit_complete",
		kind: disposition.ProducerManualCommit, ownership: disposition.OwnershipManual,
		manual: true, source: disposition.SourceManual,
	}
	manualRec := dispositionInspectionSave(t, f, manualSpec.record())
	doc = dispositionInspectionGetMap(t, h, "/api/v1/commits/"+manual.ID)
	m = dispositionInspectionDoc(t, "manual persisted commit", doc)
	dispositionInspectionAssertFields(t, "manual persisted commit", m, map[string]any{
		"available": true, "origin": client.DispositionOriginPersisted, "persisted": true,
		"required": false, "ownership": client.DispositionOwnershipManual,
		"completeness": disposition.CompletenessComplete, "id": manualRec.ID,
		"dispositionHash": manualRec.RecordHash, "source": disposition.SourceManual,
		"producerKind": disposition.ProducerManualCommit, "producerCount": float64(1),
	})

	// Corrupt disposition record: explicit unavailable, not silently manual.
	badCommit := f.managedCommit(t, "job-inspect-corrupt", "train", "finished")
	badPath := f.dispositionPath(t, badCommit, "job-job-inspect-corrupt.json")
	if err := os.WriteFile(badPath, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc = dispositionInspectionGetMap(t, h, "/api/v1/commits/"+badCommit)
	m = dispositionInspectionDoc(t, "corrupt commit", doc)
	dispositionInspectionAssertFields(t, "corrupt commit", m, map[string]any{
		"available": false, "origin": client.DispositionOriginUnavailable, "persisted": false,
		"required": true, "ownership": client.DispositionOwnershipManaged,
		"completeness": client.DispositionCompletenessUnknown,
	})
	if m["reason"].(map[string]any)["code"] != "producer_disposition_unreadable" {
		t.Fatalf("corrupt commit reason = %v", m["reason"])
	}
	issues, ok := m["issues"].([]any)
	if !ok || len(issues) != 1 {
		t.Fatalf("corrupt commit issues = %v", m["issues"])
	}
}

func TestProducerDispositionInspectionDeletedJobSurvival(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	h := f.d.apiHandler()
	jobID := "job-inspect-deleted"
	commitID := f.managedCommit(t, jobID, "train", "finished")
	spec := promotionDispositionSpec{
		jobID: jobID, pipeline: "train", commitID: commitID,
		completeness: disposition.CompletenessPartial, state: disposition.StateFailure,
		outcome: "partial_failure", pub: disposition.PubRetained, lifecycle: disposition.LifecycleRetained,
		reasonCode: "partial_output", blocking: []string{"partial_output", "producer_failed"},
		partial: true, source: disposition.SourceSettlement,
	}
	saved := dispositionInspectionSave(t, f, spec.record())
	job := f.writeJob(t, jobID, "train", commitID, stateFailure, true)
	job.DispositionID = saved.ID
	job.DispositionHash = saved.RecordHash
	f.writeJobRecord(t, job)

	dispPath := f.d.dispositionPath(saved.Repo, saved.OutputCommit, saved.Producer.Kind, saved.Producer.JobID, saved.FileName())
	beforeDisp, err := os.ReadFile(dispPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.deleteJob(jobID); err != nil {
		t.Fatalf("deleteJob: %v", err)
	}
	if _, err := os.Stat(f.d.jobDir(jobID)); !os.IsNotExist(err) {
		t.Fatalf("job directory survived deletion: %v", err)
	}

	doc := dispositionInspectionGetMap(t, h, "/api/v1/commits/"+commitID)
	m := dispositionInspectionDoc(t, "deleted job commit inspect", doc)
	dispositionInspectionAssertFields(t, "deleted job commit inspect", m, map[string]any{
		"available": true, "origin": client.DispositionOriginPersisted, "persisted": true,
		"required": true, "id": saved.ID, "dispositionHash": saved.RecordHash,
		"ownership":    client.DispositionOwnershipManaged,
		"completeness": disposition.CompletenessPartial,
		"state":        disposition.StateFailure, "outcome": "partial_failure",
		"reason": map[string]any{"code": "partial_output", "message": m["reason"].(map[string]any)["message"]},
	})

	doc = dispositionInspectionGetMap(t, h, "/api/v1/explain/commit/"+commitID)
	m = dispositionInspectionDoc(t, "deleted job explain commit", doc)
	dispositionInspectionAssertFields(t, "deleted job explain commit", m, map[string]any{
		"available": true, "origin": client.DispositionOriginPersisted, "id": saved.ID,
		"dispositionHash": saved.RecordHash, "completeness": disposition.CompletenessPartial,
	})
	// The deleted producer job must not make the assessment external/manual:
	// the managed commit remains fail-closed with explicit producer evidence.
	assessmentMap := assessmentSurfaceSummaryMap(t, "deleted job explain commit", doc)
	if assessmentMap["origin"] == client.AssessmentOriginExternal ||
		assessmentMap["classification"] == assessmentSurfaceClassificationExternal {
		t.Fatalf("deleted producer job reclassified assessment external: %v", assessmentMap)
	}
	if assessmentMap["productionEligible"] != false || assessmentMap["available"] != false {
		t.Fatalf("deleted producer job assessment = %v", assessmentMap)
	}

	afterDisp, err := os.ReadFile(dispPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeDisp, afterDisp) {
		t.Fatal("inspection changed durable disposition bytes")
	}
}

func snapshotInspectState(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(root, path)
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot state %s: %v", root, err)
	}
	return out
}

func TestProducerDispositionInspectionIsReadOnly(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	jobID := "job-inspect-readonly"
	commitID := f.managedCommit(t, jobID, "train", "finished")
	spec := promotionDispositionSpec{
		jobID: jobID, pipeline: "train", commitID: commitID,
		completeness: disposition.CompletenessComplete, state: disposition.StateSuccess,
		outcome: "success", pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished,
		reasonCode: "producer_complete", blocking: []string{}, source: disposition.SourceSettlement,
	}
	saved := dispositionInspectionSave(t, f, spec.record())
	job := f.writeJob(t, jobID, "train", commitID, stateSuccess, false)
	job.DispositionID = saved.ID
	job.DispositionHash = saved.RecordHash
	f.writeJobRecord(t, job)

	before := snapshotInspectState(t, f.d.state)

	// Exercise the raw API surfaces.
	h := f.d.apiHandler()
	for _, path := range []string{
		"/api/v1/jobs/" + jobID,
		"/api/v1/commits/" + commitID,
		"/api/v1/explain/job/" + jobID,
		"/api/v1/explain/commit/" + commitID,
	} {
		doc := dispositionInspectionGetMap(t, h, path)
		dispositionInspectionDoc(t, path, doc)
	}

	// Exercise the Go client inspection methods against the same handler.
	srv := httptest.NewServer(h)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"))
	gotJob, err := cl.InspectJob(jobID)
	if err != nil || gotJob.Disposition == nil || gotJob.Disposition.ID != saved.ID {
		t.Fatalf("client InspectJob = %+v, %v", gotJob.Disposition, err)
	}
	gotCommit, err := cl.InspectCommit(commitID)
	if err != nil || gotCommit.Disposition == nil || gotCommit.Disposition.ID != saved.ID {
		t.Fatalf("client InspectCommit = %+v, %v", gotCommit.Disposition, err)
	}
	gotExplainJob, err := cl.ExplainJob(jobID)
	if err != nil || gotExplainJob.Disposition == nil || gotExplainJob.Disposition.ID != saved.ID {
		t.Fatalf("client ExplainJob = %+v, %v", gotExplainJob.Disposition, err)
	}
	gotExplainCommit, err := cl.ExplainCommit(commitID)
	if err != nil || gotExplainCommit.Disposition == nil || gotExplainCommit.Disposition.ID != saved.ID {
		t.Fatalf("client ExplainCommit = %+v, %v", gotExplainCommit.Disposition, err)
	}

	after := snapshotInspectState(t, f.d.state)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("read-only inspection mutated state files: before=%d after=%d", len(before), len(after))
	}
}
