package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/disposition"
	"sandman/internal/promotion"
	"sandman/internal/store"
)

// Promotion-invariant matrix. The invariant is that no allowed history
// mutation -- deleting a job, pipeline, or commit; retention/GC; daemon
// restart; backup+restore; or migration/backfill -- can improve promotion
// eligibility or drop blocking evidence for a managed output revision that
// still exists. Output commit bytes, file contents, and durable disposition
// bytes are compared before and after each mutation, and read-only inspection
// must agree with the promotion plan.
//
// The matrix retains failed-producer/deletion assertions across
// failed/partial/abandoned/unknown managed states and the manual/unmanaged
// control.

type matrixState struct {
	name         string
	manual       bool
	jobPresent   bool
	commitLife   string
	jobState     string
	partial      bool
	completeness string
	dispState    string
	outcome      string
	pub          string
	lifecycle    string
	reason       string
	blocking     []string
	quality      string
	blocked      bool
	wantApply    string
	keyReason    string
}

var matrixStates = []matrixState{
	{
		name: "failed", jobPresent: true, commitLife: "abandoned", jobState: stateFailure,
		completeness: disposition.CompletenessFailed, dispState: disposition.StateFailure,
		outcome: "failure", pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned,
		reason: "producer_failed", blocking: []string{"not_published", "producer_failed"},
		blocked: true, wantApply: "validation_failed", keyReason: "producer_failed",
	},
	{
		name: "partial", jobPresent: true, commitLife: "retained", jobState: stateFailure, partial: true,
		completeness: disposition.CompletenessPartial, dispState: disposition.StateFailure,
		outcome: "partial_failure", pub: disposition.PubRetained, lifecycle: disposition.LifecycleRetained,
		reason: "partial_output", blocking: []string{"partial_output", "producer_failed"},
		blocked: true, wantApply: "validation_failed", keyReason: "partial_output",
	},
	{
		name: "abandoned", jobPresent: true, commitLife: "abandoned", jobState: stateKilled,
		completeness: disposition.CompletenessAbandoned, dispState: disposition.StateKilled,
		outcome: "cancelled", pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned,
		reason: "producer_killed", blocking: []string{"not_published", "producer_killed"},
		blocked: true, wantApply: "validation_failed", keyReason: "producer_killed",
	},
	{
		name: "unknown", jobPresent: true, commitLife: "finished", jobState: stateSuccess,
		completeness: disposition.CompletenessUnknown, dispState: disposition.StateSuccess,
		outcome: "success", pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished,
		reason: "producer_record_deleted", blocking: []string{"producer_disposition_unknown"},
		blocked: true, wantApply: "validation_unavailable", keyReason: "producer_disposition_unknown",
	},
	{
		name: "complete", jobPresent: true, commitLife: "finished", jobState: stateSuccess,
		completeness: disposition.CompletenessComplete, dispState: disposition.StateSuccess,
		outcome: "success", pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished,
		reason: "producer_complete", blocking: []string{},
		blocked: false,
	},
	{
		name: "manual", manual: true, commitLife: "finished", jobState: stateSuccess,
		blocked: false,
	},
}

var matrixMutations = []string{
	"delete_job",
	"delete_pipeline",
	"delete_commit",
	"retention_gc",
	"restart",
	"backup_restore",
	"backfill",
}

type matrixFixture struct {
	t        *testing.T
	d        *daemon
	state    string
	base     string
	inputID  string
	planH    http.Handler
	inspectH http.Handler
}

func matrixDaemon(t *testing.T, state, name string) *daemon {
	t.Helper()
	d := &daemon{
		state:   state,
		name:    name,
		store:   store.New(state),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

func matrixRestartDaemon(t *testing.T, state, name string) *daemon {
	t.Helper()
	d := matrixDaemon(t, state, name)
	if err := d.ensureDerivedRepo("spec"); err != nil {
		t.Fatalf("restart spec repo: %v", err)
	}
	d.markStaleJobsFailed()
	d.runStartupRecovery()
	d.reconcileManagedOutputCommits()
	return d
}

func newMatrixFixture(t *testing.T) *matrixFixture {
	t.Helper()
	state := t.TempDir()
	f := &matrixFixture{t: t, state: state}
	f.activate(matrixDaemon(t, state, "matrix"), state)
	input := promotionTestCommit(t, f.d, "raw", "master", promotionCommitOpts{
		Writes: map[string]string{"input.txt": "input"},
	})
	f.inputID = input.ID
	base := promotionTestCommit(t, f.d, "data", "master", promotionCommitOpts{
		Writes: map[string]string{"base.txt": "base"},
	})
	f.base = base.ID
	promotionTestBranch(t, f.d, "data", "production", base.ID)
	promotionTestBranch(t, f.d, "data", "staging", base.ID)
	promotionTestBranch(t, f.d, "data", "other", base.ID)
	return f
}

func (f *matrixFixture) activate(d *daemon, state string) {
	f.d = d
	f.state = state
	f.planH = promotionTestHandler(d)
	f.inspectH = d.apiHandler()
}

func (f *matrixFixture) commitPath(commitID string) string {
	return filepath.Join(f.state, "repos", "data", "commits", commitID+".json")
}

func (f *matrixFixture) dispositionPath(commitID, jobID string) string {
	return filepath.Join(f.state, "dispositions", commitID, "job-"+jobID+".json")
}

type matrixCase struct {
	commitID    string
	jobID       string
	jobPresent  bool
	disp        *disposition.Record
	dispRaw     []byte
	commitRaw   []byte
	filePath    string
	fileContent string
}

func (f *matrixFixture) writeJobRec(st matrixState, jobID, commitID string) *jobRec {
	rec := promotionTestJobRec(jobID, "train", commitID, "manifest-"+jobID, nil)
	if f.inputID != "" {
		rec.InputCommits = []string{f.inputID}
		for i := range rec.InputBindings {
			rec.InputBindings[i].Repo = "raw"
			rec.InputBindings[i].Branch = "master"
			rec.InputBindings[i].Commit = f.inputID
		}
		if rec.Manifest != nil {
			rec.Manifest.InputCommits = []string{f.inputID}
			for i := range rec.Manifest.Inputs {
				rec.Manifest.Inputs[i].Repo = "raw"
				rec.Manifest.Inputs[i].Branch = "master"
				rec.Manifest.Inputs[i].Commit = f.inputID
			}
		}
	}
	rec.State = st.jobState
	if st.jobState != stateSuccess {
		rec.Reason = "producer " + st.jobState
		if st.partial {
			rec.DatumIDs = []string{"datum-ok", "datum-fail"}
			rec.DatumStates = map[string]string{"datum-ok": stateSuccess, "datum-fail": stateFailure}
			rec.Processed = 1
			rec.Failed = 1
			if rec.Manifest != nil {
				rec.Manifest.State = stateFailure
			}
		} else {
			rec.DatumIDs = []string{"datum-fail"}
			rec.DatumStates = map[string]string{"datum-fail": stateFailure}
			rec.Failed = 1
		}
	}
	return rec
}

func (f *matrixFixture) createState(st matrixState, jobID, branch string, omitDisposition bool) matrixCase {
	t := f.t
	if branch == "" {
		branch = "staging"
	}
	if st.manual {
		cm := promotionTestCommit(t, f.d, "data", branch, promotionCommitOpts{
			Writes: map[string]string{"manual.txt": "manual"},
		})
		raw, err := os.ReadFile(f.commitPath(cm.ID))
		if err != nil {
			t.Fatalf("read manual commit record: %v", err)
		}
		return matrixCase{
			commitID: cm.ID, commitRaw: raw, filePath: "manual.txt", fileContent: "manual",
		}
	}
	cm, err := f.d.store.StartManagedCommit("data", branch, "", jobID, "train")
	if err != nil {
		t.Fatalf("start managed commit: %v", err)
	}
	content := "output-" + jobID
	if err := f.d.store.OverwriteFile(cm.ID, "out.txt", []byte(content)); err != nil {
		t.Fatalf("write managed output: %v", err)
	}
	switch st.commitLife {
	case "abandoned":
		if _, err := f.d.store.AbandonManagedCommit(cm.ID, "producer failed"); err != nil {
			t.Fatalf("abandon managed commit: %v", err)
		}
	case "retained":
		if _, err := f.d.store.RetainManagedCommit(cm.ID, "partial output retained"); err != nil {
			t.Fatalf("retain managed commit: %v", err)
		}
	default:
		if _, err := f.d.store.FinishCommit(cm.ID, "", false); err != nil {
			t.Fatalf("finish managed commit: %v", err)
		}
	}
	commitRaw, err := os.ReadFile(f.commitPath(cm.ID))
	if err != nil {
		t.Fatalf("read managed commit record: %v", err)
	}
	cs := matrixCase{
		commitID: cm.ID, jobID: jobID, jobPresent: st.jobPresent,
		commitRaw: commitRaw, filePath: "out.txt", fileContent: content,
	}
	if !omitDisposition {
		spec := promotionDispositionSpec{
			jobID: jobID, pipeline: "train", commitID: cm.ID,
			completeness: st.completeness, state: st.dispState, outcome: st.outcome,
			pub: st.pub, lifecycle: st.lifecycle, reasonCode: st.reason,
			blocking: append([]string{}, st.blocking...), partial: st.partial,
			quality: st.quality, source: disposition.SourceSettlement,
		}
		rec := spec.record()
		rec.OutputBranch = branch
		rec.Normalize()
		if err := rec.Seal(); err != nil {
			t.Fatalf("seal disposition: %v", err)
		}
		if _, err := f.d.saveProducerDisposition(&rec); err != nil {
			t.Fatalf("save disposition: %v", err)
		}
		raw, err := os.ReadFile(f.dispositionPath(cm.ID, jobID))
		if err != nil {
			t.Fatalf("read disposition: %v", err)
		}
		cs.disp = &rec
		cs.dispRaw = raw
	}
	if st.jobPresent {
		job := f.writeJobRec(st, jobID, cm.ID)
		if cs.disp != nil {
			job.DispositionID = cs.disp.ID
			job.DispositionHash = cs.disp.RecordHash
		}
		promotionTestWriteJob(t, f.d, job)
	}
	return cs
}

func matrixPlan(t *testing.T, h http.Handler, commitID string) client.PromotionPlan {
	t.Helper()
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source:           "data@" + commitID,
		Destination:      "data@production",
		ValidationPolicy: promotion.PolicyRequire,
	})
	if code != http.StatusOK {
		t.Fatalf("plan for data@%s status=%d body=%s", commitID, code, raw)
	}
	return promotionTestDecodePlan(t, raw)
}

func matrixBlockingReasons(plan client.PromotionPlan) map[string]bool {
	out := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" {
			out[s] = true
		}
	}
	for _, b := range plan.Blocking {
		add(b.Code)
	}
	for _, pj := range plan.Provenance.ProducerJobs {
		for _, r := range pj.BlockingReasons {
			add(r)
		}
	}
	return out
}

func matrixSortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func matrixAssertBlocked(t *testing.T, label string, plan client.PromotionPlan) {
	t.Helper()
	if plan.Applyable {
		t.Fatalf("%s: plan is applyable, want blocked; validation=%+v blocking=%+v provenance=%+v",
			label, plan.Validation, plan.Blocking, plan.Provenance)
	}
	if plan.Validation.Outcome == promotion.OutcomePassed || plan.Validation.Outcome == promotion.OutcomeSkipped {
		t.Fatalf("%s: validation outcome=%q, want failed/unavailable; %+v",
			label, plan.Validation.Outcome, plan.Validation)
	}
	if len(plan.Blocking) == 0 {
		t.Fatalf("%s: blocked plan has no blocking entries", label)
	}
}

func matrixAssertSuperset(t *testing.T, label string, before, after map[string]bool) {
	t.Helper()
	for _, reason := range matrixSortedKeys(before) {
		if !after[reason] {
			t.Fatalf("%s: blocking reason %q disappeared; before=%v after=%v",
				label, reason, matrixSortedKeys(before), matrixSortedKeys(after))
		}
	}
}

func matrixAssertHead(t *testing.T, d *daemon, want string) {
	t.Helper()
	if got := d.store.HeadCommit("data", "production"); got != want {
		t.Fatalf("destination production head=%q, want %q", got, want)
	}
}

func matrixApplyRefused(t *testing.T, f *matrixFixture, commitID, key, wantCode string) {
	t.Helper()
	code, raw := promotionTestPostApply(t, f.planH, promotionApplyRequest(
		"data@"+commitID, "data@production", f.base, key))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("apply %s status=%d body=%s, want 422", commitID, code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != wantCode {
		t.Fatalf("apply %s error code=%q, want %q (%+v)", commitID, body.Code, wantCode, body)
	}
	matrixAssertHead(t, f.d, f.base)
}

func matrixInspectCommit(t *testing.T, h http.Handler, commitID string) (map[string]any, map[string]any) {
	t.Helper()
	code, raw := assessmentSurfaceGet(t, h, "/api/v1/commits/"+commitID)
	if code != http.StatusOK {
		t.Fatalf("inspect commit %s status=%d body=%s", commitID, code, raw)
	}
	doc := assessmentSurfaceDecodeMap(t, "/api/v1/commits/"+commitID, raw)
	disp := dispositionInspectionDoc(t, "/api/v1/commits/"+commitID, doc)
	code, raw = assessmentSurfaceGet(t, h, "/api/v1/explain/commit/"+commitID)
	if code != http.StatusOK {
		t.Fatalf("explain commit %s status=%d body=%s", commitID, code, raw)
	}
	explainDoc := assessmentSurfaceDecodeMap(t, "/api/v1/explain/commit/"+commitID, raw)
	explainDisp := dispositionInspectionDoc(t, "/api/v1/explain/commit/"+commitID, explainDoc)
	for _, key := range []string{"available", "origin", "persisted", "required", "ownership", "completeness"} {
		if disp[key] != explainDisp[key] {
			t.Fatalf("inspect/explain commit %s disposition.%s disagrees: %v vs %v",
				commitID, key, disp[key], explainDisp[key])
		}
	}
	return doc, disp
}

func matrixInspectFields(t *testing.T, m map[string]any, want map[string]any) {
	t.Helper()
	dispositionInspectionAssertFields(t, "matrix inspect", m, want)
}

func matrixAssertInspectionAgreement(t *testing.T, f *matrixFixture, st matrixState, cs matrixCase, plan client.PromotionPlan) {
	t.Helper()
	var beforeDisp, beforeCommit []byte
	if !st.manual {
		raw, err := os.ReadFile(f.dispositionPath(cs.commitID, cs.jobID))
		if err != nil {
			t.Fatalf("read disposition before inspection: %v", err)
		}
		beforeDisp = raw
	}
	rawCommit, err := os.ReadFile(f.commitPath(cs.commitID))
	if err != nil {
		t.Fatalf("read commit before inspection: %v", err)
	}
	beforeCommit = rawCommit

	_, m := matrixInspectCommit(t, f.inspectH, cs.commitID)
	if st.manual {
		matrixInspectFields(t, m, map[string]any{
			"available": false, "origin": client.DispositionOriginManual,
			"persisted": false, "required": false,
			"ownership":     client.DispositionOwnershipManual,
			"completeness":  client.DispositionCompletenessUnknown,
			"producerCount": float64(0),
		})
		if got := dispositionInspectionBlocking(m); len(got) != 0 {
			t.Fatalf("manual commit inspection blocking=%v, want empty", got)
		}
		if len(plan.Provenance.ProducerJobs) != 0 {
			t.Fatalf("manual revision plan has producer entries: %+v", plan.Provenance.ProducerJobs)
		}
	} else {
		matrixInspectFields(t, m, map[string]any{
			"available": true, "origin": client.DispositionOriginPersisted,
			"persisted": true, "required": true,
			"ownership":    client.DispositionOwnershipManaged,
			"completeness": st.completeness,
			"id":           cs.disp.ID, "dispositionHash": cs.disp.RecordHash,
			"producerJobId": cs.jobID,
		})
		if st.keyReason != "" {
			if !promotionTestContains(dispositionInspectionBlocking(m), st.keyReason) {
				t.Fatalf("inspection disposition blocking=%v missing %q", dispositionInspectionBlocking(m), st.keyReason)
			}
		}
		var pj *client.PromotionProducerJob
		for i := range plan.Provenance.ProducerJobs {
			if plan.Provenance.ProducerJobs[i].JobID == cs.jobID {
				pj = &plan.Provenance.ProducerJobs[i]
				break
			}
		}
		if pj == nil {
			t.Fatalf("plan missing producer entry for %s: %+v", cs.jobID, plan.Provenance.ProducerJobs)
		}
		if pj.DispositionID != cs.disp.ID || pj.DispositionHash != cs.disp.RecordHash ||
			pj.DispositionCompleteness != st.completeness || pj.DispositionOwnership != disposition.OwnershipManaged {
			t.Fatalf("plan producer disposition=%+v, want inspection id=%s hash=%s completeness=%s",
				pj, cs.disp.ID, cs.disp.RecordHash, st.completeness)
		}
		if plan.Applyable && !pj.Eligible && st.completeness == disposition.CompletenessComplete {
			t.Fatalf("applyable complete producer not eligible: %+v", pj)
		}
		if !plan.Applyable && pj.Eligible {
			t.Fatalf("blocked plan has eligible producer: %+v", pj)
		}
	}

	if !st.manual {
		afterDisp, err := os.ReadFile(f.dispositionPath(cs.commitID, cs.jobID))
		if err != nil || !bytes.Equal(beforeDisp, afterDisp) {
			t.Fatalf("read-only inspection changed disposition bytes: %v", err)
		}
	}
	afterCommit, err := os.ReadFile(f.commitPath(cs.commitID))
	if err != nil || !bytes.Equal(beforeCommit, afterCommit) {
		t.Fatalf("read-only inspection changed commit record bytes: %v", err)
	}
}

func matrixAssertTargetData(t *testing.T, f *matrixFixture, cs matrixCase) {
	t.Helper()
	raw, err := os.ReadFile(f.commitPath(cs.commitID))
	if err != nil {
		t.Fatalf("read commit record after mutation: %v", err)
	}
	if !bytes.Equal(raw, cs.commitRaw) {
		t.Fatal("mutation rewrote the managed output commit record")
	}
	body, err := f.d.store.GetFile(cs.commitID, cs.filePath)
	if err != nil || string(body) != cs.fileContent {
		t.Fatalf("mutation changed output contents: got %q err=%v, want %q", body, err, cs.fileContent)
	}
}

func matrixAssertDispositionBytes(t *testing.T, f *matrixFixture, st matrixState, cs matrixCase) {
	t.Helper()
	if st.manual {
		if _, err := os.Stat(filepath.Join(f.state, "dispositions", cs.commitID)); !os.IsNotExist(err) {
			t.Fatalf("manual revision gained a disposition directory: %v", err)
		}
		return
	}
	raw, err := os.ReadFile(f.dispositionPath(cs.commitID, cs.jobID))
	if err != nil {
		t.Fatalf("disposition missing after mutation: %v", err)
	}
	if !bytes.Equal(raw, cs.dispRaw) {
		t.Fatal("mutation rewrote or truncated the sealed disposition bytes")
	}
}

func matrixRunRetention(t *testing.T, f *matrixFixture, cs matrixCase, st matrixState) {
	t.Helper()
	oldTime, err := time.Parse(time.RFC3339, "2026-12-16T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !st.manual && cs.jobPresent {
		for _, sub := range []string{"in", "out", "view", "datum", "tmp"} {
			p := filepath.Join(f.d.jobDir(cs.jobID), sub, "f")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("scratch-"+sub), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		logPath := f.d.logPath(cs.jobID)
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logPath, []byte(`{"line":"old"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(logPath, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	orphanSHA, err := f.d.store.WriteBlob([]byte("orphan-" + cs.commitID))
	if err != nil {
		t.Fatal(err)
	}
	f.d.jobRetention = 24 * time.Hour
	f.d.jobViewRetention = 12 * time.Hour
	f.d.configureLogs(func(c *logConfig) { c.Retention = 24 * time.Hour })
	now := time.Now().UTC().Add(48 * time.Hour)
	res, err := f.d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if !res.Applied {
		t.Fatalf("retention apply did not complete cleanly: %+v", res)
	}
	if err := f.d.collectGarbageSafe(); err != nil {
		t.Fatalf("collectGarbageSafe: %v", err)
	}
	if _, err := os.Stat(f.d.store.ObjectPath(orphanSHA)); !os.IsNotExist(err) {
		t.Fatalf("unreferenced orphan blob survived retention/GC: %v", err)
	}
	if !st.manual && cs.jobPresent {
		if _, err := os.Stat(filepath.Join(f.d.jobDir(cs.jobID), "out")); !os.IsNotExist(err) {
			t.Fatalf("old scratch survived retention: %v", err)
		}
		if _, err := os.Stat(f.d.logPath(cs.jobID)); !os.IsNotExist(err) {
			t.Fatalf("old log survived retention: %v", err)
		}
		if _, err := os.Stat(filepath.Join(f.d.jobDir(cs.jobID), "job.json")); err != nil {
			t.Fatalf("retention pruned job record: %v", err)
		}
	}
	plan, err := f.d.gcPlan(now)
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	if !st.manual && plan.Reachability.ProducerDispositions.Roots == 0 {
		t.Fatalf("GC plan did not report disposition roots: %+v", plan.Reachability)
	}
}

func matrixBackupRestore(t *testing.T, f *matrixFixture) {
	t.Helper()
	var buf bytes.Buffer
	if err := f.d.writeBackupArchive(&buf); err != nil {
		t.Fatalf("writeBackupArchive: %v", err)
	}
	if err := verifyBackupArchive(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("verifyBackupArchive: %v", err)
	}
	archive := filepath.Join(t.TempDir(), "state.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restore")
	// The backup verifier checks the semantic reference graph; the synthetic
	// promotion fixture does not model full job manifest/pipeline archives for
	// the separate whole-state deep consistency check.
	drill, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archive, TargetDir: target})
	if err != nil {
		status, code := "", ""
		if drill != nil {
			status, code = drill.Status, drill.ErrorCode
		}
		t.Fatalf("restore drill: %v status=%s errorCode=%s", err, status, code)
	}
	if drill.SemanticIssues != nil {
		t.Fatalf("restore drill semantic issues: %+v", drill.SemanticIssues)
	}
	if drill.SemanticChecked == false {
		t.Fatalf("restore drill did not check backup semantics: %+v", drill)
	}
	restored := matrixRestartDaemon(t, target, "matrix-restored")
	f.activate(restored, target)
}

func matrixAssertCaseBytes(t *testing.T, f *matrixFixture, cs matrixCase) {
	t.Helper()
	raw, err := os.ReadFile(f.commitPath(cs.commitID))
	if err != nil || !bytes.Equal(raw, cs.commitRaw) {
		t.Fatalf("auxiliary commit bytes changed: %v", err)
	}
	disp, err := os.ReadFile(f.dispositionPath(cs.commitID, cs.jobID))
	if err != nil || !bytes.Equal(disp, cs.dispRaw) {
		t.Fatalf("auxiliary disposition bytes changed: %v", err)
	}
	body, err := f.d.store.GetFile(cs.commitID, cs.filePath)
	if err != nil || string(body) != cs.fileContent {
		t.Fatalf("auxiliary commit contents changed: %q err=%v", body, err)
	}
}

func TestProducerDispositionPromotionInvariantMatrix(t *testing.T) {
	for _, st := range matrixStates {
		for _, mutation := range matrixMutations {
			name := st.name + "/" + mutation
			t.Run(name, func(t *testing.T) {
				f := newMatrixFixture(t)
				if mutation == "delete_pipeline" {
					promotionTestPipeline(t, f.d, "train", nil, "staging", statePaused, true, false)
				}
				cs := f.createState(st, "job-"+st.name+"-"+mutation, "staging", false)

				// A manual control has no producer history of its own. Exercise
				// job/pipeline deletion on an unrelated managed blocked revision
				// and verify the manual revision remains unaffected.
				var aux matrixCase
				if st.manual && (mutation == "delete_job" || mutation == "delete_pipeline") {
					aux = f.createState(matrixStates[0], "job-aux-"+mutation, "other", false)
				}

				var sibling matrixCase
				var siblingState matrixState
				var siblingBefore client.PromotionPlan
				if mutation == "delete_commit" {
					siblingState = matrixStates[0] // failed managed producer
					sibling = f.createState(siblingState, "job-sibling-"+st.name+"-"+mutation, "other", false)
					siblingBefore = matrixPlan(t, f.planH, sibling.commitID)
					matrixAssertBlocked(t, "sibling before", siblingBefore)
					if !matrixBlockingReasons(siblingBefore)[siblingState.keyReason] {
						t.Fatalf("sibling before plan missing %q: %+v", siblingState.keyReason, siblingBefore)
					}
				}

				before := matrixPlan(t, f.planH, cs.commitID)
				var beforeReasons map[string]bool
				if st.manual {
					if !before.Applyable || len(before.Provenance.ProducerJobs) != 0 ||
						before.Validation.Outcome != promotion.OutcomeSkipped {
						t.Fatalf("manual control plan = applyable:%t outcome:%q provenance:%+v",
							before.Applyable, before.Validation.Outcome, before.Provenance)
					}
				} else if st.blocked {
					matrixAssertBlocked(t, "before", before)
					if before.Blocking[0].Code != st.wantApply {
						t.Fatalf("before blocking code=%q, want %q: %+v", before.Blocking[0].Code, st.wantApply, before.Blocking)
					}
					beforeReasons = matrixBlockingReasons(before)
					if !beforeReasons[st.keyReason] {
						t.Fatalf("before plan missing %q: %v", st.keyReason, matrixSortedKeys(beforeReasons))
					}
				} else if !before.Applyable {
					t.Fatalf("complete managed plan before mutation is not applyable: %+v", before)
				}
				matrixAssertHead(t, f.d, f.base)

				switch mutation {
				case "delete_job":
					deletedJob := cs.jobID
					if st.manual {
						deletedJob = aux.jobID
					}
					if err := f.d.deleteJob(deletedJob); err != nil {
						t.Fatalf("deleteJob: %v", err)
					}
					if _, err := os.Stat(f.d.jobDir(deletedJob)); !os.IsNotExist(err) {
						t.Fatalf("job directory survived deletion: %v", err)
					}
					if st.manual {
						matrixAssertCaseBytes(t, f, aux)
					}
				case "delete_pipeline":
					if err := f.d.deletePipeline("train", true, true); err != nil {
						t.Fatalf("deletePipeline: %v", err)
					}
					deletedJob := cs.jobID
					if st.manual {
						deletedJob = aux.jobID
					}
					if _, err := os.Stat(f.d.jobDir(deletedJob)); !os.IsNotExist(err) {
						t.Fatalf("pipeline deletion left job directory: %v", err)
					}
					if _, err := os.Stat(f.d.pipelinePath("train")); !os.IsNotExist(err) {
						t.Fatalf("pipeline record survived deletion: %v", err)
					}
					if st.manual {
						matrixAssertCaseBytes(t, f, aux)
					}
				case "delete_commit":
					if err := f.d.deleteCommit(cs.commitID); err != nil {
						t.Fatalf("deleteCommit: %v", err)
					}
				case "retention_gc":
					matrixRunRetention(t, f, cs, st)
				case "restart":
					restarted := matrixRestartDaemon(t, f.state, "matrix-restarted")
					f.activate(restarted, f.state)
				case "backup_restore":
					matrixBackupRestore(t, f)
				case "backfill":
					if _, err := migrateMetadataAtStartup(f.state); err != nil {
						t.Fatalf("startup migration: %v", err)
					}
					res, err := f.d.backfillProducerDispositions(context.Background(), dispositionBackfillOptions{Limit: 100})
					if err != nil {
						t.Fatalf("backfill: %v", err)
					}
					if !res.Done || res.Created != 0 || res.Unknown != 0 {
						t.Fatalf("backfill over existing disposition mutated state: %+v", res)
					}
					if !st.manual && res.Existing != 1 {
						t.Fatalf("backfill did not preserve existing disposition: %+v", res)
					}
					if st.manual && res.Unmanaged == 0 {
						t.Fatalf("backfill did not classify manual revision as unmanaged: %+v", res)
					}
				default:
					t.Fatalf("unknown mutation %q", mutation)
				}

				if mutation == "delete_commit" {
					matrixAssertDeleteCommit(t, f, cs, st, sibling, siblingState, siblingBefore)
					return
				}

				matrixAssertTargetData(t, f, cs)
				matrixAssertDispositionBytes(t, f, st, cs)
				after := matrixPlan(t, f.planH, cs.commitID)

				allowedAfter := false
				switch {
				case st.manual:
					allowedAfter = true
				case !st.blocked:
					allowedAfter = mutation != "delete_job" && mutation != "delete_pipeline"
				}
				if allowedAfter {
					if !after.Applyable {
						t.Fatalf("after %s plan blocked: validation=%+v blocking=%+v provenance=%+v",
							mutation, after.Validation, after.Blocking, after.Provenance)
					}
					matrixAssertInspectionAgreement(t, f, st, cs, after)
					code, raw := promotionTestPostApply(t, f.planH, promotionApplyRequest(
						"data@"+cs.commitID, "data@production", f.base, "matrix-"+st.name+"-"+mutation))
					if code != http.StatusOK {
						t.Fatalf("apply after %s status=%d body=%s", mutation, code, raw)
					}
					matrixAssertHead(t, f.d, cs.commitID)
					return
				}

				matrixAssertBlocked(t, "after "+mutation, after)
				afterReasons := matrixBlockingReasons(after)
				if st.blocked {
					matrixAssertSuperset(t, "after "+mutation, beforeReasons, afterReasons)
					if !afterReasons[st.keyReason] {
						t.Fatalf("after %s plan missing %q: %v", mutation, st.keyReason, matrixSortedKeys(afterReasons))
					}
					if after.Blocking[0].Code != st.wantApply {
						t.Fatalf("after %s blocking code=%q, want %q: %+v",
							mutation, after.Blocking[0].Code, st.wantApply, after.Blocking)
					}
				} else {
					if !afterReasons["producer_record_deleted"] {
						t.Fatalf("complete managed revision lost producer_record_deleted after %s: %v",
							mutation, matrixSortedKeys(afterReasons))
					}
				}
				wantApply := st.wantApply
				if wantApply == "" {
					wantApply = after.Blocking[0].Code
				}
				matrixAssertInspectionAgreement(t, f, st, cs, after)
				matrixApplyRefused(t, f, cs.commitID, "matrix-"+st.name+"-"+mutation, wantApply)
			})
		}
	}
}

func matrixAssertDeleteCommit(t *testing.T, f *matrixFixture, cs matrixCase, st matrixState, sibling matrixCase, siblingState matrixState, siblingBefore client.PromotionPlan) {
	t.Helper()
	if _, err := os.Stat(f.commitPath(cs.commitID)); !os.IsNotExist(err) {
		t.Fatalf("deleted commit record still present: %v", err)
	}
	if !st.manual {
		if _, err := os.Stat(filepath.Join(f.state, "dispositions", cs.commitID)); !os.IsNotExist(err) {
			t.Fatalf("deleted commit disposition directory survived: %v", err)
		}
	}
	code, raw := promotionTestPostPlan(t, f.planH, client.PromotionPlanRequest{
		Source:           "data@" + cs.commitID,
		Destination:      "data@production",
		ValidationPolicy: promotion.PolicyRequire,
	})
	if code == http.StatusOK {
		t.Fatalf("plan for deleted commit succeeded: %s", raw)
	}
	if code < 400 {
		t.Fatalf("plan for deleted commit status=%d body=%s, want refusal", code, raw)
	}
	applyCode, applyRaw := promotionTestPostApply(t, f.planH, promotionApplyRequest(
		"data@"+cs.commitID, "data@production", f.base, "matrix-delete-commit-gone-"+st.name))
	if applyCode == http.StatusOK {
		t.Fatalf("apply of deleted commit succeeded: %s", applyRaw)
	}
	matrixAssertHead(t, f.d, f.base)
	inspectCode, inspectRaw := assessmentSurfaceGet(t, f.inspectH, "/api/v1/commits/"+cs.commitID)
	if inspectCode == http.StatusOK {
		t.Fatalf("inspection of deleted commit succeeded: %s", inspectRaw)
	}

	// The surviving blocked sibling revision is unchanged and remains blocked.
	rawSibling, err := os.ReadFile(f.commitPath(sibling.commitID))
	if err != nil || !bytes.Equal(rawSibling, sibling.commitRaw) {
		t.Fatalf("deleteCommit changed sibling commit bytes: %v", err)
	}
	disp, err := os.ReadFile(f.dispositionPath(sibling.commitID, sibling.jobID))
	if err != nil || !bytes.Equal(disp, sibling.dispRaw) {
		t.Fatalf("deleteCommit changed sibling disposition bytes: %v", err)
	}
	body, err := f.d.store.GetFile(sibling.commitID, sibling.filePath)
	if err != nil || string(body) != sibling.fileContent {
		t.Fatalf("deleteCommit changed sibling contents: %q err=%v", body, err)
	}
	siblingAfter := matrixPlan(t, f.planH, sibling.commitID)
	matrixAssertBlocked(t, "sibling after delete_commit", siblingAfter)
	matrixAssertSuperset(t, "sibling after delete_commit", matrixBlockingReasons(siblingBefore), matrixBlockingReasons(siblingAfter))
	matrixAssertInspectionAgreement(t, f, siblingState, sibling, siblingAfter)
	matrixApplyRefused(t, f, sibling.commitID, "matrix-sibling-"+st.name, siblingState.wantApply)
}

func TestProducerDispositionPromotionInvariantLegacyBackfill(t *testing.T) {
	legacyStates := []matrixState{
		matrixStates[0], // failed
		matrixStates[1], // partial
		matrixStates[2], // abandoned
		{
			name: "unknown-missing-job", jobPresent: false, commitLife: "finished", jobState: stateSuccess,
			completeness: disposition.CompletenessUnknown, blocked: true,
			wantApply: "validation_unavailable", keyReason: "producer_disposition_unknown",
		},
	}
	for _, st := range legacyStates {
		t.Run(st.name, func(t *testing.T) {
			f := newMatrixFixture(t)
			cs := f.createState(st, "job-legacy-"+st.name, "staging", true)
			if _, err := os.Stat(filepath.Join(f.state, "dispositions", cs.commitID)); !os.IsNotExist(err) {
				t.Fatalf("legacy fixture unexpectedly has a disposition: %v", err)
			}
			before := matrixPlan(t, f.planH, cs.commitID)
			matrixAssertBlocked(t, "legacy before backfill", before)
			beforeReasons := matrixBlockingReasons(before)
			if !beforeReasons["producer_disposition_missing"] {
				t.Fatalf("legacy managed commit before backfill missing producer_disposition_missing: %v", matrixSortedKeys(beforeReasons))
			}
			matrixAssertHead(t, f.d, f.base)

			if _, err := migrateMetadataAtStartup(f.state); err != nil {
				t.Fatalf("startup migration: %v", err)
			}
			res, err := f.d.backfillProducerDispositions(context.Background(), dispositionBackfillOptions{Limit: 100})
			if err != nil {
				t.Fatalf("backfill: %v", err)
			}
			if !res.Done || res.Created != 1 || res.Conflicts != 0 {
				t.Fatalf("legacy backfill result = %+v", res)
			}
			if st.name == "unknown-missing-job" && res.Unknown != 1 {
				t.Fatalf("missing producer backfill did not record unknown: %+v", res)
			}
			rec, raw, err := f.d.loadJobProducerDisposition("data", cs.commitID, cs.jobID)
			if err != nil {
				t.Fatalf("load backfilled disposition: %v", err)
			}
			if rec.Completeness != st.completeness || rec.Ownership != disposition.OwnershipManaged {
				t.Fatalf("backfilled disposition completeness=%q ownership=%q, want %q/managed",
					rec.Completeness, rec.Ownership, st.completeness)
			}
			if rec.Completeness == disposition.CompletenessComplete {
				t.Fatal("backfill fabricated complete evidence")
			}
			cs.disp = rec
			cs.dispRaw = raw
			cs.commitRaw, err = os.ReadFile(f.commitPath(cs.commitID))
			if err != nil {
				t.Fatal(err)
			}

			// A repeated pass is a byte-identical no-op.
			again, err := f.d.backfillProducerDispositions(context.Background(), dispositionBackfillOptions{Limit: 100})
			if err != nil {
				t.Fatalf("second backfill: %v", err)
			}
			if !again.Done || again.Created != 0 || again.Conflicts != 0 {
				t.Fatalf("second backfill = %+v", again)
			}
			afterRaw, err := os.ReadFile(f.dispositionPath(cs.commitID, cs.jobID))
			if err != nil || !bytes.Equal(afterRaw, raw) {
				t.Fatalf("second backfill rewrote disposition: %v", err)
			}

			matrixAssertTargetData(t, f, cs)
			after := matrixPlan(t, f.planH, cs.commitID)
			matrixAssertBlocked(t, "legacy after backfill", after)
			afterReasons := matrixBlockingReasons(after)
			if !afterReasons[st.keyReason] {
				t.Fatalf("after backfill plan missing %q: %v", st.keyReason, matrixSortedKeys(afterReasons))
			}
			if after.Blocking[0].Code != st.wantApply {
				t.Fatalf("after backfill blocking code=%q, want %q: %+v",
					after.Blocking[0].Code, st.wantApply, after.Blocking)
			}
			matrixAssertInspectionAgreement(t, f, st, cs, after)
			matrixApplyRefused(t, f, cs.commitID, "legacy-"+st.name, st.wantApply)
		})
	}
}

// matrixAssertDeletionChainStep checks the promotion invariant after one
// lifecycle operation on a state whose producer history has already been
// deleted: the sealed disposition and output data are byte-identical, the
// destination head is unchanged, blocking reasons never shrink, and apply is
// still refused with the same validation code.
func matrixAssertDeletionChainStep(t *testing.T, f *matrixFixture, st matrixState, cs matrixCase, beforeReasons map[string]bool, label string) {
	t.Helper()
	matrixAssertTargetData(t, f, cs)
	matrixAssertDispositionBytes(t, f, st, cs)
	matrixAssertHead(t, f.d, f.base)
	after := matrixPlan(t, f.planH, cs.commitID)
	matrixAssertBlocked(t, label, after)
	afterReasons := matrixBlockingReasons(after)
	matrixAssertSuperset(t, label, beforeReasons, afterReasons)
	if !afterReasons[st.keyReason] {
		t.Fatalf("%s: plan missing %q: %v", label, st.keyReason, matrixSortedKeys(afterReasons))
	}
	if after.Blocking[0].Code != st.wantApply {
		t.Fatalf("%s: blocking code=%q, want %q: %+v", label, after.Blocking[0].Code, st.wantApply, after.Blocking)
	}
	matrixAssertInspectionAgreement(t, f, st, cs, after)
	matrixApplyRefused(t, f, cs.commitID, "chain-"+st.name+"-"+label, st.wantApply)
}

// TestProducerDispositionPromotionInvariantAcrossLifecycle composes the
// required lifecycle operations instead of exercising them independently:
// deleting the producer job (or its pipeline) is followed by retention/GC,
// a daemon restart, and backup plus restore. At every step eligibility must
// never improve, blocking evidence must not disappear, and output commit
// bytes, file contents, sealed disposition bytes, and destination heads must
// remain identical.
func TestProducerDispositionPromotionInvariantAcrossLifecycle(t *testing.T) {
	for _, st := range matrixStates[:3] { // failed, partial, abandoned
		for _, deletion := range []string{"delete_job", "delete_pipeline"} {
			t.Run(st.name+"/"+deletion, func(t *testing.T) {
				f := newMatrixFixture(t)
				if deletion == "delete_pipeline" {
					promotionTestPipeline(t, f.d, "train", nil, "staging", statePaused, true, false)
				}
				cs := f.createState(st, "job-chain-"+st.name+"-"+deletion, "staging", false)
				before := matrixPlan(t, f.planH, cs.commitID)
				matrixAssertBlocked(t, "before", before)
				beforeReasons := matrixBlockingReasons(before)
				if !beforeReasons[st.keyReason] {
					t.Fatalf("before plan missing %q: %v", st.keyReason, matrixSortedKeys(beforeReasons))
				}
				if before.Blocking[0].Code != st.wantApply {
					t.Fatalf("before blocking code=%q, want %q: %+v", before.Blocking[0].Code, st.wantApply, before.Blocking)
				}
				matrixAssertHead(t, f.d, f.base)

				switch deletion {
				case "delete_job":
					if err := f.d.deleteJob(cs.jobID); err != nil {
						t.Fatalf("deleteJob: %v", err)
					}
				case "delete_pipeline":
					if err := f.d.deletePipeline("train", true, true); err != nil {
						t.Fatalf("deletePipeline: %v", err)
					}
					if _, err := os.Stat(f.d.pipelinePath("train")); !os.IsNotExist(err) {
						t.Fatalf("pipeline record survived deletion: %v", err)
					}
				default:
					t.Fatalf("unknown deletion %q", deletion)
				}
				if _, err := os.Stat(f.d.jobDir(cs.jobID)); !os.IsNotExist(err) {
					t.Fatalf("producer job directory survived deletion: %v", err)
				}
				if _, err := f.d.loadJobRec(cs.jobID); err == nil {
					t.Fatal("producer job record survived deletion")
				}
				matrixAssertDeletionChainStep(t, f, st, cs, beforeReasons, "after_"+deletion)

				// Retention and GC with the producer history gone must still
				// protect the managed output and disposition while collecting
				// an unreferenced orphan blob.
				orphanSHA, err := f.d.store.WriteBlob([]byte("orphan-after-delete-" + cs.commitID))
				if err != nil {
					t.Fatalf("write orphan blob: %v", err)
				}
				f.d.jobRetention = 24 * time.Hour
				f.d.jobViewRetention = 12 * time.Hour
				f.d.configureLogs(func(c *logConfig) { c.Retention = 24 * time.Hour })
				now := time.Now().UTC().Add(48 * time.Hour)
				res, err := f.d.applyRetention(true, now)
				if err != nil {
					t.Fatalf("applyRetention: %v", err)
				}
				if !res.Applied {
					t.Fatalf("retention apply did not complete cleanly: %+v", res)
				}
				if err := f.d.collectGarbageSafe(); err != nil {
					t.Fatalf("collectGarbageSafe: %v", err)
				}
				if _, err := os.Stat(f.d.store.ObjectPath(orphanSHA)); !os.IsNotExist(err) {
					t.Fatalf("unreferenced orphan blob survived GC: %v", err)
				}
				plan, err := f.d.gcPlan(now)
				if err != nil {
					t.Fatalf("gcPlan: %v", err)
				}
				if plan.Reachability.ProducerDispositions.Roots == 0 {
					t.Fatalf("GC plan did not report disposition roots: %+v", plan.Reachability)
				}
				matrixAssertDeletionChainStep(t, f, st, cs, beforeReasons, "after_gc")

				// A daemon restart over the deleted-producer state must not
				// materialize, rewrite, or drop the disposition.
				restarted := matrixRestartDaemon(t, f.state, "matrix-chain-restarted")
				f.activate(restarted, f.state)
				matrixAssertDeletionChainStep(t, f, st, cs, beforeReasons, "after_restart")

				// Backup and restore preserve the sealed evidence and blocked
				// promotion state; the deleted job does not come back.
				matrixBackupRestore(t, f)
				if _, err := os.Stat(f.d.jobDir(cs.jobID)); !os.IsNotExist(err) {
					t.Fatalf("restored state resurrected deleted job dir: %v", err)
				}
				if _, err := f.d.loadJobRec(cs.jobID); err == nil {
					t.Fatal("restored state resurrected deleted job record")
				}
				matrixAssertDeletionChainStep(t, f, st, cs, beforeReasons, "after_backup_restore")
			})
		}
	}
}
