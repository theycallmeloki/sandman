package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

type promotionCommitOpts struct {
	Writes     map[string]string
	Appends    map[string]string
	Deletes    []string
	Provenance []string
	Empty      bool
}

func promotionTestCommit(t *testing.T, d *daemon, repo, branch string, opts promotionCommitOpts) client.Commit {
	t.Helper()
	cm, err := d.store.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	writeMap := func(m map[string]string, fn func(string, string) error) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sortStrings(keys)
		for _, k := range keys {
			if err := fn(cm.ID, k); err != nil {
				t.Fatalf("write %s: %v", k, err)
			}
		}
	}
	writeMap(opts.Writes, func(id, p string) error {
		return d.store.OverwriteFile(id, p, []byte(opts.Writes[p]))
	})
	writeMap(opts.Appends, func(id, p string) error {
		return d.store.PutFile(id, p, []byte(opts.Appends[p]))
	})
	for _, p := range opts.Deletes {
		if err := d.store.DeleteFile(cm.ID, p); err != nil {
			t.Fatalf("delete %s: %v", p, err)
		}
	}
	var fin client.Commit
	if opts.Empty {
		fin, err = d.store.FinishCommitWithProvenance(cm.ID, "", true, opts.Provenance)
	} else if len(opts.Provenance) > 0 {
		fin, err = d.store.FinishCommitWithProvenance(cm.ID, "", false, opts.Provenance)
	} else {
		fin, err = d.store.FinishCommit(cm.ID, "", false)
	}
	if err != nil {
		t.Fatalf("finish commit %s: %v", cm.ID, err)
	}
	return fin
}

func sortStrings(in []string) {
	for i := 1; i < len(in); i++ {
		for j := i; j > 0 && in[j] < in[j-1]; j-- {
			in[j], in[j-1] = in[j-1], in[j]
		}
	}
}

func promotionTestBranch(t *testing.T, d *daemon, repo, branch, head string) {
	t.Helper()
	if _, err := d.store.RetargetBranch(repo, branch, head); err != nil {
		t.Fatalf("point %s@%s at %s: %v", repo, branch, head, err)
	}
}

func promotionTestHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	d.registerPromotionRoutes(mux)
	return mux
}

func promotionTestPostPlanRaw(t *testing.T, h http.Handler, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/promotions/plan", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func promotionTestPostPlan(t *testing.T, h http.Handler, req client.PromotionPlanRequest) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return promotionTestPostPlanRaw(t, h, string(b))
}

func promotionTestDecodePlan(t *testing.T, raw []byte) client.PromotionPlan {
	t.Helper()
	var plan client.PromotionPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatalf("decode plan: %v\n%s", err, raw)
	}
	return plan
}

func promotionTestDecodeErr(t *testing.T, raw []byte) promotionErrorBody {
	t.Helper()
	var body promotionErrorBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode error: %v\n%s", err, raw)
	}
	return body
}

func promotionTestSnapshotState(t *testing.T, d *daemon) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(d.state, func(path string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(d.state, path)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		if de.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = "dir"
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot state: %v", err)
	}
	return out
}

func promotionTestWriteJob(t *testing.T, d *daemon, rec *jobRec) {
	t.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	prevOutput := d.outputJobs().Commit(rec.ID)
	d.observeOutputJob(rec)
	d.observeProvenanceForJob(rec, prevOutput)
}

func promotionTestJobRec(id, pipeline, outputCommit, manifestID string, provenance []string) *jobRec {
	rec := &jobRec{
		ID:                  id,
		Pipeline:            pipeline,
		State:               stateSuccess,
		Version:             2,
		SpecCommit:          "spec-" + pipeline,
		OutputCommit:        outputCommit,
		InputCommits:        []string{"1111222233334444"},
		InputBindingVersion: 1,
		InputBindings: []inputBinding{{
			Path: []int{0}, Key: "training", Name: "training",
			Repo: "raw", Branch: "master", Commit: "1111222233334444",
		}},
		Image:       "python:3.12-slim",
		ImageDigest: new("sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
		Finished:    "2026-12-16T12:00:00Z",
		Manifest: &client.ReproducibilityManifest{
			SchemaVersion: client.ManifestSchemaVersion,
			ID:            manifestID,
			JobID:         id,
			Pipeline:      pipeline,
			State:         stateSuccess,
			OutputCommit:  outputCommit,
			InputCommits:  []string{"1111222233334444"},
			Inputs: []client.ManifestInput{{
				Path: []int{0}, Key: "training", Name: "training",
				Repo: "raw", Branch: "master", Commit: "1111222233334444",
			}},
			Image:       "python:3.12-slim",
			ImageDigest: new("sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
		},
	}
	_ = provenance
	return rec
}

func promotionTestPipeline(t *testing.T, d *daemon, name string, input *client.Input, outputBranch string, state string, stopped bool, service bool) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:         name,
			Transform:    &client.Transform{Image: "alpine"},
			Input:        input,
			OutputBranch: outputBranch,
		},
		State:   state,
		Version: 1,
		Stopped: stopped,
	}
	if service {
		rec.Pipeline.Service = &client.Service{}
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func TestPromotePlanDeterministicReadOnly(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"a.txt": "alpha", "b.txt": "beta-old", "c.txt": "deleted", "keep.txt": "same",
	}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{
		Writes:  map[string]string{"b.txt": "beta-new", "added.txt": "brand-new"},
		Appends: map[string]string{"a.txt": "-more"},
		Deletes: []string{"c.txt"},
	})

	// Producer job with manifest, bindings, and passed quality evidence.
	job := promotionTestJobRec("job-train", "train", source.ID, "manifest-train", source.Provenance)
	promotionTestWriteJob(t, d, job)
	if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         job.ID,
		Pipeline:      job.Pipeline,
		OutputCommit:  source.ID,
		Passed:        true,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusPassed,
			Passed: true, Reason: "all required paths present",
		}},
	}); err != nil {
		t.Fatalf("save quality report: %v", err)
	}

	// Direct, downstream, skipped, and size-trigger pipelines.
	promotionTestPipeline(t, d, "serve", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "report", &client.Input{Repo: "serve", Glob: "*", Branch: "master"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "paused", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", statePaused, true, false)
	promotionTestPipeline(t, d, "broken", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", stateFailure, false, false)
	promotionTestPipeline(t, d, "svc", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", stateRunning, false, true)
	promotionTestPipeline(t, d, "sizer", &client.Input{Repo: "data", Glob: "*", Branch: "sizer-0", Trigger: &client.Trigger{SizeBytes: 100, Branch: "production"}}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "other", &client.Input{Repo: "data", Glob: "*", Branch: "staging"}, "master", stateRunning, false, false)

	open := promotionTestCommitOpen(t, d, "data", "production")
	key := publicationKey("data", "production", source.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: key, CommitID: source.ID, Repo: "data", Branch: "production",
		Notify: false, State: deliverySuppressed,
	}); err != nil {
		t.Fatalf("seed delivery: %v", err)
	}

	h := promotionTestHandler(d)
	before := promotionTestSnapshotState(t, d)
	req := client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"}
	code1, raw1 := promotionTestPostPlan(t, h, req)
	if code1 != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code1, raw1)
	}
	code2, raw2 := promotionTestPostPlan(t, h, req)
	if code2 != http.StatusOK {
		t.Fatalf("second plan status = %d body=%s", code2, raw2)
	}
	after := promotionTestSnapshotState(t, d)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("plan mutated control-plane state:\nbefore=%v\nafter=%v", before, after)
	}
	if _, err := os.Stat(filepath.Join(d.state, "promotions")); !os.IsNotExist(err) {
		t.Fatalf("plan created promotions state: %v", err)
	}
	if string(raw1) != string(raw2) {
		t.Fatalf("plan output is not byte-identical across identical requests:\n%s\n---\n%s", raw1, raw2)
	}
	plan := promotionTestDecodePlan(t, raw1)
	if plan.PlanHash == "" || len(plan.PlanHash) != 64 {
		t.Fatalf("planHash = %q", plan.PlanHash)
	}
	recomputed, err := promotion.PlanHash(plan)
	if err != nil || recomputed != plan.PlanHash {
		t.Fatalf("recomputed planHash = %q err=%v, want %q", recomputed, err, plan.PlanHash)
	}
	if plan.SchemaVersion != 1 || !plan.DryRun || plan.Action != "promote" || !plan.Applyable {
		t.Fatalf("plan header = schema %d dryRun=%t action=%s applyable=%t", plan.SchemaVersion, plan.DryRun, plan.Action, plan.Applyable)
	}
	if plan.Source.Ref != "data@staging" || plan.Source.Repo != "data" || plan.Source.Branch != "staging" ||
		plan.Source.Commit != source.ID || plan.Source.OriginBranch != "staging" || !plan.Source.Finished || plan.Source.Empty {
		t.Fatalf("source = %+v", plan.Source)
	}
	if plan.Destination.Ref != "data@production" || plan.Destination.Repo != "data" || plan.Destination.Branch != "production" {
		t.Fatalf("destination = %+v", plan.Destination)
	}
	if plan.ExpectedDestinationHead != base.ID || plan.ResultRevision != source.ID || plan.NoChanges {
		t.Fatalf("revisions: expected=%s result=%s noChanges=%t", plan.ExpectedDestinationHead, plan.ResultRevision, plan.NoChanges)
	}
	if plan.RollbackRevision == nil || *plan.RollbackRevision != base.ID {
		t.Fatalf("rollbackRevision = %v, want %s", plan.RollbackRevision, base.ID)
	}
	if len(plan.Destination.OpenCommits) != 1 || plan.Destination.OpenCommits[0] != open.ID {
		t.Fatalf("openCommits = %v, want [%s]", plan.Destination.OpenCommits, open.ID)
	}
	if !promotionTestContainsSubstring(plan.Warnings, open.ID) {
		t.Fatalf("warnings do not mention open commit %s: %v", open.ID, plan.Warnings)
	}
	if !plan.Provenance.Complete || len(plan.Provenance.ProducerJobs) != 1 {
		t.Fatalf("provenance = %+v", plan.Provenance)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.JobID != job.ID || pj.Pipeline != "train" || pj.PipelineVersion != 2 || pj.ManifestID != "manifest-train" ||
		!pj.ManifestAvailable || pj.ExecutionPlanHash != job.ExecutionPlanHash || pj.OutputCommit != source.ID ||
		pj.ImageDigest == nil || *pj.ImageDigest != *job.ImageDigest ||
		len(pj.InputBindings) != 1 || pj.InputBindings[0].Key != "training" || pj.InputBindings[0].Path[0] != 0 ||
		len(pj.InputCommits) != 1 || pj.Finished != job.Finished {
		t.Fatalf("producer job = %+v", pj)
	}
	if plan.Validation.Outcome != promotion.OutcomePassed || plan.Validation.Overridden || plan.Validation.Policy != promotion.PolicyRequire {
		t.Fatalf("validation = %+v", plan.Validation)
	}
	if len(plan.Validation.Checks) != 1 {
		t.Fatalf("validation checks = %+v", plan.Validation.Checks)
	}
	qc := plan.Validation.Checks[0]
	if qc.ID != "requiredPaths" || qc.Kind != "quality" || !qc.Required || qc.Status != promotion.OutcomePassed ||
		qc.Evidence.JobID != job.ID || qc.Evidence.OutputCommit != source.ID || qc.Evidence.ManifestID != "manifest-train" ||
		qc.Evidence.CheckID != "requiredPaths" || qc.Evidence.State != promotion.OutcomePassed {
		t.Fatalf("quality check = %+v", qc)
	}
	if plan.Delivery.Key != key || !plan.Delivery.Existing || plan.Delivery.ExistingState != deliverySuppressed ||
		!plan.Delivery.Notify || plan.Delivery.Action != "promote" {
		t.Fatalf("delivery = %+v", plan.Delivery)
	}
	if len(plan.Downstream) != 6 {
		t.Fatalf("downstream entries = %+v", plan.Downstream)
	}
	// deterministic sorted arrays
	if !promotionTestSortedStrings(plan.Warnings) || !promotionTestSortedStrings(plan.Destination.OpenCommits) || !promotionTestSortedStrings(plan.Provenance.RecordedProvenance) {
		t.Fatalf("arrays are not sorted deterministically")
	}
	if !promotionTestSortedGaps(plan.Provenance.Unavailable) {
		t.Fatalf("provenance gaps are not sorted")
	}
}

func promotionTestCommitOpen(t *testing.T, d *daemon, repo, branch string) client.Commit {
	t.Helper()
	cm, err := d.store.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start open commit: %v", err)
	}
	return cm
}

func promotionTestContainsSubstring(values []string, want string) bool {
	for _, v := range values {
		if strings.Contains(v, want) {
			return true
		}
	}
	return false
}

func promotionTestSortedStrings(values []string) bool {
	for i := 1; i < len(values); i++ {
		if values[i] < values[i-1] {
			return false
		}
	}
	return true
}

func promotionTestSortedGaps(gaps []client.PromotionGap) bool {
	for i := 1; i < len(gaps); i++ {
		a, b := gaps[i-1], gaps[i]
		if a.Item > b.Item || (a.Item == b.Item && a.ID > b.ID) {
			return false
		}
	}
	return true
}

func TestPromotePlanDiffSizesTruncationAndNoOp(t *testing.T) {
	d := newExplainTestDaemon(t)
	baseWrites := map[string]string{
		"del.txt": "deleted-data", "mod.txt": "old", "append.txt": "ab", "keep.txt": "stay",
	}
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: baseWrites})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{
		Writes:  map[string]string{"mod.txt": "new-content-longer", "added.txt": "brand-new"},
		Appends: map[string]string{"append.txt": "cd"},
		Deletes: []string{"del.txt"},
	})
	h := promotionTestHandler(d)

	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	diff := plan.Diff
	if diff.BaseRevision != base.ID || diff.HeadRevision != source.ID {
		t.Fatalf("diff revisions = %s -> %s", diff.BaseRevision, diff.HeadRevision)
	}
	// base: 12+3+2+4 = 21; head: 18+4+4+9 = 35.
	if diff.BaseBytes != 21 || diff.HeadBytes != 35 || diff.DeltaBytes != 14 {
		t.Fatalf("size totals = base %d head %d delta %d", diff.BaseBytes, diff.HeadBytes, diff.DeltaBytes)
	}
	if diff.Counts.Added != 1 || diff.Counts.Modified != 2 || diff.Counts.Deleted != 1 || diff.TotalChanges != 4 || diff.Truncated {
		t.Fatalf("diff counts = %+v total=%d truncated=%t", diff.Counts, diff.TotalChanges, diff.Truncated)
	}
	wantPaths := []string{"added.txt", "append.txt", "del.txt", "mod.txt"}
	if len(diff.Files) != len(wantPaths) {
		t.Fatalf("diff files = %+v", diff.Files)
	}
	for i, p := range wantPaths {
		if diff.Files[i].Path != p {
			t.Fatalf("file[%d].path = %q, want %q", i, diff.Files[i].Path, p)
		}
	}
	added := diff.Files[0]
	if added.Change != "added" || added.BaseHash != "" || added.NewHash != promotionTestHash("brand-new") ||
		added.BaseSize != 0 || added.NewSize != 9 || added.DeltaBytes != 9 {
		t.Fatalf("added entry = %+v", added)
	}
	appended := diff.Files[1]
	if appended.Change != "modified" || appended.BaseHash != promotionTestHash("ab") ||
		appended.NewHash != promotionTestHash("abcd") || appended.BaseSize != 2 || appended.NewSize != 4 || appended.DeltaBytes != 2 {
		t.Fatalf("appended entry = %+v", appended)
	}
	deleted := diff.Files[2]
	if deleted.Change != "deleted" || deleted.NewHash != "" || deleted.BaseHash != promotionTestHash("deleted-data") ||
		deleted.BaseSize != 12 || deleted.NewSize != 0 || deleted.DeltaBytes != -12 {
		t.Fatalf("deleted entry = %+v", deleted)
	}

	// Truncated file list still carries exact totals and counts.
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production", MaxDiffFiles: 2,
	})
	if code != http.StatusOK {
		t.Fatalf("truncated plan status = %d body=%s", code, raw)
	}
	truncated := promotionTestDecodePlan(t, raw)
	if !truncated.Diff.Truncated || len(truncated.Diff.Files) != 2 ||
		truncated.Diff.TotalChanges != 4 || truncated.Diff.BaseBytes != 21 || truncated.Diff.HeadBytes != 35 || truncated.Diff.DeltaBytes != 14 ||
		truncated.Diff.Counts.Added != 1 || truncated.Diff.Counts.Modified != 2 || truncated.Diff.Counts.Deleted != 1 {
		t.Fatalf("truncated diff = %+v", truncated.Diff)
	}
	if truncated.Diff.Files[0].Path != "added.txt" || truncated.Diff.Files[1].Path != "append.txt" {
		t.Fatalf("truncated files = %+v", truncated.Diff.Files)
	}

	// No-op: destination already names the source revision.
	promotionTestBranch(t, d, "data", "production", source.ID)
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("no-op plan status = %d body=%s", code, raw)
	}
	noop := promotionTestDecodePlan(t, raw)
	if !noop.NoChanges || noop.ExpectedDestinationHead != source.ID || noop.ResultRevision != source.ID {
		t.Fatalf("no-op revisions = %+v", noop)
	}
	if noop.RollbackRevision != nil {
		t.Fatalf("no-op rollbackRevision = %v, want null", *noop.RollbackRevision)
	}
	if noop.Diff.TotalChanges != 0 || len(noop.Diff.Files) != 0 || noop.Diff.DeltaBytes != 0 ||
		noop.Diff.BaseBytes != 35 || noop.Diff.HeadBytes != 35 || noop.Diff.Truncated {
		t.Fatalf("no-op diff = %+v", noop.Diff)
	}
	if noop.Delivery.Action != "none" || noop.Delivery.Notify || noop.Delivery.Key == "" ||
		!strings.Contains(noop.Delivery.Reason, "no-op") {
		t.Fatalf("no-op delivery = %+v", noop.Delivery)
	}
	if !noop.Applyable || len(noop.Blocking) != 0 {
		t.Fatalf("no-op applyable=%t blocking=%+v", noop.Applyable, noop.Blocking)
	}

	// Empty destination base view is handled: every source path is added.
	promotionTestBranch(t, d, "data", "production", base.ID)
	emptyDest := promotionTestCommit(t, d, "data", "empty-dest", promotionCommitOpts{Empty: true})
	promotionTestBranch(t, d, "data", "production", emptyDest.ID)
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("empty-base plan status = %d body=%s", code, raw)
	}
	emptyBase := promotionTestDecodePlan(t, raw)
	if emptyBase.Diff.BaseRevision != emptyDest.ID || emptyBase.Diff.BaseBytes != 0 || emptyBase.Diff.DeltaBytes != 35 ||
		emptyBase.Diff.Counts.Added != 4 || emptyBase.Diff.Counts.Deleted != 0 || emptyBase.Diff.Counts.Modified != 0 {
		t.Fatalf("empty base diff = %+v", emptyBase.Diff)
	}
}

func promotionTestHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestPromotePlanRefsTagsBranchesPinsAndErrors(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"src.txt": "one"}})
	if err := d.store.PutTag("data@rel", []byte(source.ID+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutTag("globalrel", []byte(source.ID)); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutTag("data@bad", []byte("not-a-commit")); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutTag("data@dangling", []byte("0000111122223333")); err != nil {
		t.Fatal(err)
	}
	advanced := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"src.txt": "two"}})
	open := promotionTestCommitOpen(t, d, "data", "staging")
	other := promotionTestCommit(t, d, "other", "staging", promotionCommitOpts{Writes: map[string]string{"other.txt": "other"}})
	emptySrc := promotionTestCommit(t, d, "data", "staging-empty", promotionCommitOpts{Empty: true})
	h := promotionTestHandler(d)

	post := func(source, dest string) (int, []byte) {
		return promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: source, Destination: dest})
	}

	// Branch ref resolves the current finished head.
	code, raw := post("data@staging", "data@production")
	if code != http.StatusOK {
		t.Fatalf("branch plan status = %d body=%s", code, raw)
	}
	p := promotionTestDecodePlan(t, raw)
	if p.Source.Commit != advanced.ID || p.Source.Branch != "staging" || p.Source.Ref != "data@staging" {
		t.Fatalf("branch source = %+v", p.Source)
	}

	// A tag pins the exact commit even after the branch advances.
	for _, tc := range []struct {
		name string
		src  string
		ref  string
	}{
		{"scoped tag", "data@rel", "data@rel"},
		{"global tag fallback", "data@globalrel", "data@globalrel"},
	} {
		code, raw := post(tc.src, "data@production")
		if code != http.StatusOK {
			t.Fatalf("%s plan status = %d body=%s", tc.name, code, raw)
		}
		tp := promotionTestDecodePlan(t, raw)
		if tp.Source.Commit != source.ID || tp.Source.Ref != tc.ref || tp.Source.Branch != "" || tp.Source.OriginBranch != "staging" {
			t.Fatalf("%s source = %+v", tc.name, tp.Source)
		}
	}

	// Explicit commit refs: repo@commit and bare commit id.
	for _, tc := range []struct {
		name    string
		src     string
		dest    string
		wantRef string
	}{
		{"repo pin", "data@" + source.ID, "data@production", "data@" + source.ID},
		{"bare commit with bare destination", source.ID, "production", "data@" + source.ID},
	} {
		code, raw := post(tc.src, tc.dest)
		if code != http.StatusOK {
			t.Fatalf("%s plan status = %d body=%s", tc.name, code, raw)
		}
		cp := promotionTestDecodePlan(t, raw)
		if cp.Source.Commit != source.ID || cp.Source.Ref != tc.wantRef || cp.Source.Branch != "" {
			t.Fatalf("%s source = %+v", tc.name, cp.Source)
		}
		if cp.Destination.Ref != "data@production" {
			t.Fatalf("%s canonical destination = %q", tc.name, cp.Destination.Ref)
		}
	}

	// Cross-repository promotion is refused explicitly.
	for _, src := range []string{"other@staging", other.ID} {
		code, raw := post(src, "data@production")
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("cross-repo %s status = %d body=%s", src, code, raw)
		}
		body := promotionTestDecodeErr(t, raw)
		if body.Code != "promotion_cross_repo_unsupported" {
			t.Fatalf("cross-repo %s code = %q", src, body.Code)
		}
	}

	// Unfinished source commit is a conflict.
	code, raw = post("data@"+open.ID, "data@production")
	if code != http.StatusConflict {
		t.Fatalf("unfinished status = %d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "source_unfinished" {
		t.Fatalf("unfinished code = %q", body.Code)
	}

	// Malformed refs and paths.
	for _, tc := range []struct {
		name, src, dest, code string
		status                int
	}{
		{"source path suffix", "data@staging:sub", "data@production", "invalid_source_ref", http.StatusBadRequest},
		{"dest path suffix", "data@staging", "data@production:sub", "invalid_destination_ref", http.StatusBadRequest},
		{"source spec repo", "spec@master", "data@production", "invalid_source_ref", http.StatusBadRequest},
		{"dest spec repo", "data@staging", "spec@master", "invalid_destination_ref", http.StatusBadRequest},
		{"source malformed", "staging", "data@production", "invalid_source_ref", http.StatusBadRequest},
		{"source missing branch", "data@nope", "data@production", "source_not_found", http.StatusNotFound},
		{"source missing repo", "missing@master", "data@production", "source_not_found", http.StatusNotFound},
		{"dest missing branch", "data@staging", "data@nope", "destination_branch_not_found", http.StatusNotFound},
		{"dest missing repo", "data@staging", "missing@master", "destination_repo_not_found", http.StatusNotFound},
		{"bad tag payload", "data@bad", "data@production", "invalid_source_ref", http.StatusBadRequest},
		{"dangling tag", "data@dangling", "data@production", "source_not_found", http.StatusNotFound},
	} {
		code, raw := post(tc.src, tc.dest)
		if code != tc.status {
			t.Fatalf("%s status = %d, want %d body=%s", tc.name, code, tc.status, raw)
		}
		if body := promotionTestDecodeErr(t, raw); body.Code != tc.code || body.Error == "" {
			t.Fatalf("%s error = %+v, want code %s", tc.name, body, tc.code)
		}
	}

	// Empty source is a plan blocking entry unless allowEmpty is explicit.
	code, raw = post("data@staging-empty", "data@production")
	if code != http.StatusOK {
		t.Fatalf("empty source status = %d body=%s", code, raw)
	}
	emptyPlan := promotionTestDecodePlan(t, raw)
	if emptyPlan.Applyable || !emptyPlan.Source.Empty || len(emptyPlan.Blocking) != 1 || emptyPlan.Blocking[0].Code != "source_empty" {
		t.Fatalf("empty source plan applyable=%t source=%+v blocking=%+v", emptyPlan.Applyable, emptyPlan.Source, emptyPlan.Blocking)
	}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging-empty", Destination: "data@production", AllowEmpty: true,
	})
	if code != http.StatusOK {
		t.Fatalf("allowEmpty status = %d body=%s", code, raw)
	}
	allowed := promotionTestDecodePlan(t, raw)
	if !allowed.Applyable || !allowed.AllowEmpty || len(allowed.Blocking) != 0 || !promotionTestContainsSubstring(allowed.Warnings, "empty") {
		t.Fatalf("allowEmpty plan = applyable %t allowEmpty %t blocking %+v warnings %v", allowed.Applyable, allowed.AllowEmpty, allowed.Blocking, allowed.Warnings)
	}
	_ = emptySrc
}

func TestPromotePlanProvenanceEvidenceAndValidation(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{
		Writes:     map[string]string{"out.txt": "output"},
		Provenance: []string{base.ID},
	})
	h := promotionTestHandler(d)
	post := func(sourceRef string, policy string) (int, []byte) {
		return promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: sourceRef, Destination: "data@production", ValidationPolicy: policy,
		})
	}

	// Producer job with manifest, bindings, and passed quality report.
	job := promotionTestJobRec("job-a", "train", source.ID, "manifest-a", nil)
	promotionTestWriteJob(t, d, job)
	if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion, JobID: job.ID, Pipeline: job.Pipeline,
		OutputCommit: source.ID, Passed: true,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusPassed,
			Passed: true, Reason: "all required paths present",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	code, raw := post("data@staging", "")
	if code != http.StatusOK {
		t.Fatalf("provenance plan status = %d body=%s", code, raw)
	}
	p := promotionTestDecodePlan(t, raw)
	if !p.Provenance.Complete || len(p.Provenance.ProducerJobs) != 1 || len(p.Provenance.Unavailable) != 0 {
		t.Fatalf("provenance = %+v", p.Provenance)
	}
	if len(p.Provenance.RecordedProvenance) != 1 || p.Provenance.RecordedProvenance[0] != base.ID {
		t.Fatalf("recordedProvenance = %v", p.Provenance.RecordedProvenance)
	}
	if p.Provenance.ProducerJobs[0].ManifestAvailable != true || p.Provenance.ProducerJobs[0].ImageDigest == nil {
		t.Fatalf("producer evidence = %+v", p.Provenance.ProducerJobs[0])
	}
	if p.Validation.Outcome != promotion.OutcomePassed || !p.Applyable {
		t.Fatalf("validation = %+v applyable=%t", p.Validation, p.Applyable)
	}
	if len(p.Validation.Checks) != 1 || p.Validation.Checks[0].Status != promotion.OutcomePassed {
		t.Fatalf("validation checks = %+v", p.Validation.Checks)
	}

	// External commit with no producing job is complete with an empty list.
	promotionTestBranch(t, d, "data", "external", base.ID)
	external := promotionTestCommit(t, d, "data", "external", promotionCommitOpts{Writes: map[string]string{"manual.txt": "manual"}})
	code, raw = post("data@external", "")
	if code != http.StatusOK {
		t.Fatalf("external plan status = %d body=%s", code, raw)
	}
	ext := promotionTestDecodePlan(t, raw)
	if !ext.Provenance.Complete || len(ext.Provenance.ProducerJobs) != 0 || len(ext.Provenance.Unavailable) != 0 {
		t.Fatalf("external provenance = %+v", ext.Provenance)
	}
	if ext.Validation.Outcome != promotion.OutcomeSkipped || !ext.Applyable || len(ext.Validation.Checks) != 0 {
		t.Fatalf("external validation = %+v applyable=%t", ext.Validation, ext.Applyable)
	}
	_ = external

	// Missing manifest: complete false, structured gap, required provenance
	// check unavailable; require blocks and advisory overrides.
	promotionTestBranch(t, d, "data", "nomanifest", base.ID)
	srcNoManifest := promotionTestCommit(t, d, "data", "nomanifest", promotionCommitOpts{Writes: map[string]string{"nm.txt": "no manifest"}})
	jobNM := promotionTestJobRec("job-nm", "train", srcNoManifest.ID, "", nil)
	jobNM.Manifest = nil
	promotionTestWriteJob(t, d, jobNM)
	code, raw = post("data@nomanifest", "")
	if code != http.StatusOK {
		t.Fatalf("missing manifest plan status = %d body=%s", code, raw)
	}
	nm := promotionTestDecodePlan(t, raw)
	if nm.Provenance.Complete || len(nm.Provenance.Unavailable) != 1 ||
		nm.Provenance.Unavailable[0].Item != "manifest" || nm.Provenance.Unavailable[0].ID != jobNM.ID ||
		nm.Provenance.Unavailable[0].Pipeline != "train" {
		t.Fatalf("missing manifest provenance = %+v", nm.Provenance)
	}
	if nm.Provenance.ProducerJobs[0].ManifestAvailable || nm.Provenance.ProducerJobs[0].ManifestID != "" {
		t.Fatalf("missing manifest producer = %+v", nm.Provenance.ProducerJobs[0])
	}
	if nm.Validation.Outcome != promotion.OutcomeUnavailable || nm.Applyable ||
		len(nm.Blocking) != 1 || nm.Blocking[0].Code != "validation_unavailable" ||
		!reflect.DeepEqual(nm.Blocking[0].CheckIDs, []string{"pipeline_provenance"}) {
		t.Fatalf("missing manifest validation = %+v blocking=%+v applyable=%t", nm.Validation, nm.Blocking, nm.Applyable)
	}
	if len(nm.Validation.Checks) != 1 || nm.Validation.Checks[0].ID != "pipeline_provenance" ||
		nm.Validation.Checks[0].Kind != "provenance" || nm.Validation.Checks[0].Status != promotion.OutcomeUnavailable {
		t.Fatalf("missing manifest checks = %+v", nm.Validation.Checks)
	}
	code, raw = post("data@nomanifest", promotion.PolicyAdvisory)
	if code != http.StatusOK {
		t.Fatalf("advisory missing manifest status = %d body=%s", code, raw)
	}
	nma := promotionTestDecodePlan(t, raw)
	if !nma.Applyable || !nma.Validation.Overridden || len(nma.Blocking) != 0 ||
		!promotionTestContainsSubstring(nma.Warnings, "pipeline_provenance") {
		t.Fatalf("advisory missing manifest = applyable %t validation %+v blocking %+v warnings %v", nma.Applyable, nma.Validation, nma.Blocking, nma.Warnings)
	}

	// Failed quality outcome: require blocks validation_failed; advisory overrides.
	promotionTestBranch(t, d, "data", "failedq", base.ID)
	srcFailed := promotionTestCommit(t, d, "data", "failedq", promotionCommitOpts{Writes: map[string]string{"fq.txt": "failed quality"}})
	jobFQ := promotionTestJobRec("job-fq", "train", srcFailed.ID, "manifest-fq", nil)
	promotionTestWriteJob(t, d, jobFQ)
	if err := quality.SaveReport(d.jobDir(jobFQ.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion, JobID: jobFQ.ID, Pipeline: jobFQ.Pipeline,
		OutputCommit: srcFailed.ID, Passed: false, Quarantined: true,
		Checks: []quality.CheckResult{{
			Name: "minFiles", Type: quality.TypeBuiltin, Status: quality.StatusFailed,
			Passed: false, Reason: "output has too few files",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	code, raw = post("data@failedq", "")
	if code != http.StatusOK {
		t.Fatalf("failed quality plan status = %d body=%s", code, raw)
	}
	fq := promotionTestDecodePlan(t, raw)
	if fq.Validation.Outcome != promotion.OutcomeFailed || fq.Applyable ||
		len(fq.Blocking) != 1 || fq.Blocking[0].Code != "validation_failed" ||
		!reflect.DeepEqual(fq.Blocking[0].CheckIDs, []string{"minFiles"}) {
		t.Fatalf("failed quality validation = %+v blocking=%+v applyable=%t", fq.Validation, fq.Blocking, fq.Applyable)
	}
	if fq.Validation.Checks[0].Evidence.State != "quarantined" || fq.Validation.Checks[0].Evidence.CheckID != "minFiles" {
		t.Fatalf("failed quality evidence = %+v", fq.Validation.Checks[0].Evidence)
	}
	code, raw = post("data@failedq", promotion.PolicyAdvisory)
	if code != http.StatusOK {
		t.Fatalf("advisory failed quality status = %d body=%s", code, raw)
	}
	fqa := promotionTestDecodePlan(t, raw)
	if !fqa.Applyable || !fqa.Validation.Overridden || len(fqa.Blocking) != 0 ||
		!promotionTestContainsSubstring(fqa.Warnings, "minFiles") {
		t.Fatalf("advisory failed quality = applyable %t validation %+v warnings %v", fqa.Applyable, fqa.Validation, fqa.Warnings)
	}

	// Unreadable quality sidecar is a structured unavailable check.
	promotionTestBranch(t, d, "data", "badsidecar", base.ID)
	srcBadSidecar := promotionTestCommit(t, d, "data", "badsidecar", promotionCommitOpts{Writes: map[string]string{"bs.txt": "bad sidecar"}})
	jobBS := promotionTestJobRec("job-bs", "train", srcBadSidecar.ID, "manifest-bs", nil)
	promotionTestWriteJob(t, d, jobBS)
	if err := os.WriteFile(filepath.Join(d.jobDir(jobBS.ID), quality.ReportFileName), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, raw = post("data@badsidecar", "")
	if code != http.StatusOK {
		t.Fatalf("bad sidecar plan status = %d body=%s", code, raw)
	}
	bs := promotionTestDecodePlan(t, raw)
	if bs.Validation.Outcome != promotion.OutcomeUnavailable || bs.Applyable ||
		len(bs.Validation.Checks) != 1 || bs.Validation.Checks[0].ID != "quality_report" {
		t.Fatalf("bad sidecar validation = %+v applyable=%t", bs.Validation, bs.Applyable)
	}

	// Missing provenance commit is an unavailable evidence gap.
	promotionTestBranch(t, d, "data", "danglingprov", base.ID)
	srcDangling := promotionTestCommit(t, d, "data", "danglingprov", promotionCommitOpts{
		Writes:     map[string]string{"dp.txt": "dangling"},
		Provenance: []string{"1111222233334444"},
	})
	code, raw = post("data@danglingprov", "")
	if code != http.StatusOK {
		t.Fatalf("dangling provenance status = %d body=%s", code, raw)
	}
	dp := promotionTestDecodePlan(t, raw)
	if dp.Provenance.Complete || len(dp.Provenance.Unavailable) != 1 ||
		dp.Provenance.Unavailable[0].Item != "provenance_commit" || dp.Provenance.Unavailable[0].ID != "1111222233334444" {
		t.Fatalf("dangling provenance = %+v", dp.Provenance)
	}
	_ = srcDangling

	// Missing source blob: hard structured error with gap details.
	promotionTestBranch(t, d, "data", "missingblob", base.ID)
	unique := "unique-blob-content-for-missing-check"
	srcBlob := promotionTestCommit(t, d, "data", "missingblob", promotionCommitOpts{Writes: map[string]string{"gone.txt": unique}})
	sha := promotionTestHash(unique)
	if err := os.Remove(d.store.ObjectPath(sha)); err != nil {
		t.Fatalf("remove source blob: %v", err)
	}
	code, raw = post("data@missingblob", "")
	if code != http.StatusConflict {
		t.Fatalf("missing blob status = %d body=%s", code, raw)
	}
	blobErr := promotionTestDecodeErr(t, raw)
	if blobErr.Code != "source_evidence_unavailable" || len(blobErr.Details) == 0 ||
		blobErr.Details[0].Item != "source_blob" || blobErr.Details[0].ID != sha {
		t.Fatalf("missing blob error = %+v", blobErr)
	}
	_ = srcBlob

	// Missing provenance commit has no writer; keep compile-time reference.
	_ = srcDangling
}

func TestPromotePlanDownstreamImpactAndDeliveryPreview(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"src.txt": "src"}})

	promotionTestPipeline(t, d, "direct-a", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "prod", stateRunning, false, false)
	promotionTestPipeline(t, d, "direct-b", &client.Input{Cross: []client.Input{
		{Name: "second", Repo: "data", Glob: "*", Branch: "production"},
		{Name: "first", Repo: "data", Glob: "*", Branch: "production"},
	}}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "stopped", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", statePaused, true, false)
	promotionTestPipeline(t, d, "failing", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", stateFailure, false, false)
	promotionTestPipeline(t, d, "svc", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", stateRunning, false, true)
	promotionTestPipeline(t, d, "sizer", &client.Input{Repo: "data", Glob: "*", Branch: "sizer-0", Trigger: &client.Trigger{SizeBytes: 100, Branch: "production"}}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "other", &client.Input{Repo: "data", Glob: "*", Branch: "staging"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "hop1", &client.Input{Repo: "direct-a", Glob: "*", Branch: "prod"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "hop1-via-direct-b", &client.Input{Repo: "direct-b", Glob: "*", Branch: "master"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "stopped-down", &client.Input{Repo: "direct-a", Glob: "*", Branch: "prod"}, "master", statePaused, true, false)
	promotionTestPipeline(t, d, "hop2", &client.Input{Repo: "hop1", Glob: "*", Branch: "master"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "master-consumer", &client.Input{Repo: "data", Glob: "*"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "master-child", &client.Input{Repo: "master-consumer", Glob: "*", Branch: "master"}, "master", stateRunning, false, false)

	h := promotionTestHandler(d)
	planFor := func(sourceRef, destRef string) client.PromotionPlan {
		t.Helper()
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: sourceRef, Destination: destRef})
		if code != http.StatusOK {
			t.Fatalf("plan %s -> %s status = %d body=%s", sourceRef, destRef, code, raw)
		}
		return promotionTestDecodePlan(t, raw)
	}

	plan := planFor("data@staging", "data@production")
	if plan.Delivery.Action != "create" || plan.Delivery.Existing || !plan.Delivery.Notify {
		t.Fatalf("absent delivery preview = %+v", plan.Delivery)
	}
	wantDirect := []string{"direct-a", "direct-b", "failing", "sizer", "stopped", "svc"}
	wantDownstream := []string{"hop1", "hop1-via-direct-b", "stopped-down", "hop2"}
	var gotDirect, gotDownstream []string
	for _, e := range plan.Downstream {
		if e.Role == "direct" {
			gotDirect = append(gotDirect, e.Pipeline)
			if e.Hop != 0 || e.Repo != "data" || e.Branch != "production" {
				t.Fatalf("direct entry = %+v", e)
			}
		} else {
			gotDownstream = append(gotDownstream, e.Pipeline)
		}
	}
	if !reflect.DeepEqual(gotDirect, wantDirect) {
		t.Fatalf("direct pipelines = %v, want %v", gotDirect, wantDirect)
	}
	if !reflect.DeepEqual(gotDownstream, wantDownstream) {
		t.Fatalf("downstream pipelines = %v, want %v", gotDownstream, wantDownstream)
	}
	byName := map[string]client.PromotionDownstreamEntry{}
	for _, e := range plan.Downstream {
		byName[e.Pipeline] = e
	}
	if e := byName["direct-b"]; !e.WillTrigger || e.EstimatedJobs != 1 ||
		!reflect.DeepEqual(e.InputKeys, []string{"first", "second"}) {
		t.Fatalf("direct-b = %+v", e)
	}
	if e := byName["stopped"]; e.WillTrigger || !e.Stopped || e.EstimatedJobs != 0 || !strings.Contains(e.Reason, "stopped") {
		t.Fatalf("stopped = %+v", e)
	}
	if e := byName["failing"]; e.WillTrigger || e.EstimatedJobs != 0 || !strings.Contains(e.Reason, "not running") {
		t.Fatalf("failing = %+v", e)
	}
	if e := byName["svc"]; e.WillTrigger || e.EstimatedJobs != 0 || !strings.Contains(e.Reason, "service") {
		t.Fatalf("svc = %+v", e)
	}
	if e := byName["sizer"]; e.WillTrigger || e.EstimatedJobs != 0 || !strings.Contains(e.Reason, "size-trigger") {
		t.Fatalf("sizer = %+v", e)
	}
	if e := byName["hop1"]; e.Role != "downstream" || e.Hop != 1 || e.Repo != "direct-a" || e.Branch != "prod" ||
		!e.WillTrigger || e.EstimatedJobs != 1 || len(e.InputKeys) != 0 {
		t.Fatalf("hop1 = %+v", e)
	}
	if e := byName["hop1-via-direct-b"]; e.Hop != 1 || e.Repo != "direct-b" || e.Branch != "master" || !e.WillTrigger {
		t.Fatalf("hop1-via-direct-b = %+v", e)
	}
	if e := byName["stopped-down"]; e.Hop != 1 || e.WillTrigger || !strings.Contains(e.Reason, "stopped") {
		t.Fatalf("stopped-down = %+v", e)
	}
	if e := byName["hop2"]; e.Hop != 2 || e.Repo != "hop1" || e.Branch != "master" || !e.WillTrigger {
		t.Fatalf("hop2 = %+v", e)
	}
	if _, ok := byName["master-consumer"]; ok {
		t.Fatalf("pipeline watching a different branch was included as direct")
	}
	if _, ok := byName["other"]; ok {
		t.Fatalf("pipeline watching another branch was included")
	}
	if plan.DownstreamSummary != (client.PromotionDownstreamSummary{Direct: 6, Downstream: 4, WillTrigger: 5, EstimatedJobs: 5}) {
		t.Fatalf("downstream summary = %+v", plan.DownstreamSummary)
	}

	// Delivery preview state transitions.
	key := publicationKey("data", "production", source.ID)
	saveDelivery := func(notify bool, state string) {
		t.Helper()
		if err := d.saveCommitDelivery(commitDelivery{
			Key: key, CommitID: source.ID, Repo: "data", Branch: "production",
			Notify: notify, State: state,
		}); err != nil {
			t.Fatalf("save delivery: %v", err)
		}
	}
	saveDelivery(false, deliverySuppressed)
	p := planFor("data@staging", "data@production")
	if p.Delivery.Action != "promote" || !p.Delivery.Existing || p.Delivery.ExistingState != deliverySuppressed || !p.Delivery.Notify {
		t.Fatalf("suppressed delivery preview = %+v", p.Delivery)
	}
	saveDelivery(true, deliveryPending)
	p = planFor("data@staging", "data@production")
	if p.Delivery.Action != "resume" || !p.Delivery.Existing || p.Delivery.ExistingState != deliveryPending || !p.Delivery.Notify {
		t.Fatalf("pending notify delivery preview = %+v", p.Delivery)
	}
	saveDelivery(false, deliveryPending)
	p = planFor("data@staging", "data@production")
	if p.Delivery.Action != "promote" || !p.Delivery.Existing || p.Delivery.ExistingState != deliveryPending || !p.Delivery.Notify {
		t.Fatalf("pending non-notify delivery preview = %+v", p.Delivery)
	}
	saveDelivery(true, deliveryDelivered)
	p = planFor("data@staging", "data@production")
	if p.Delivery.Action != "already_delivered" || !p.Delivery.Existing || p.Delivery.ExistingState != deliveryDelivered ||
		p.Delivery.Notify || !strings.Contains(p.Delivery.Reason, "already delivered") {
		t.Fatalf("delivered preview = %+v", p.Delivery)
	}
	if p.DownstreamSummary.WillTrigger != 0 || p.DownstreamSummary.EstimatedJobs != 0 {
		t.Fatalf("delivered wave summary = %+v", p.DownstreamSummary)
	}
	for _, e := range p.Downstream {
		if e.WillTrigger || e.EstimatedJobs != 0 || !strings.Contains(e.Reason, "already delivered") {
			t.Fatalf("delivered entry = %+v", e)
		}
	}

	// Default branch (master) matching.
	masterPlan := planFor("data@staging", "data@master")
	var masterDirect, masterDownstream []string
	for _, e := range masterPlan.Downstream {
		if e.Role == "direct" {
			masterDirect = append(masterDirect, e.Pipeline)
		} else {
			masterDownstream = append(masterDownstream, e.Pipeline)
		}
	}
	if !reflect.DeepEqual(masterDirect, []string{"master-consumer"}) {
		t.Fatalf("master direct = %v", masterDirect)
	}
	if !reflect.DeepEqual(masterDownstream, []string{"master-child"}) {
		t.Fatalf("master downstream = %v", masterDownstream)
	}
	if e := masterPlan.Downstream[0]; e.Repo != "data" || e.Branch != "master" || e.Hop != 0 {
		t.Fatalf("master direct entry = %+v", e)
	}
}

func TestPromotePlanHTTPContractStrictDecodeAndClient(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"src.txt": "src"}})
	open := promotionTestCommitOpen(t, d, "data", "staging")
	other := promotionTestCommit(t, d, "other", "master", promotionCommitOpts{Writes: map[string]string{"o.txt": "o"}})
	h := promotionTestHandler(d)

	badBodies := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"empty body", "", http.StatusBadRequest, "invalid_request"},
		{"malformed", "{", http.StatusBadRequest, "invalid_request"},
		{"unknown field", `{"source":"data@staging","destination":"data@production","bogus":1}`, http.StatusBadRequest, "invalid_request"},
		{"trailing data", `{"source":"data@staging","destination":"data@production"}{"x":1}`, http.StatusBadRequest, "invalid_request"},
		{"missing source", `{"destination":"data@production"}`, http.StatusBadRequest, "invalid_request"},
		{"missing destination", `{"source":"data@staging"}`, http.StatusBadRequest, "invalid_request"},
		{"invalid action", `{"action":"bogus","source":"data@staging","destination":"data@production"}`, http.StatusBadRequest, "invalid_request"},
		{"promotionId on promote", `{"source":"data@staging","destination":"data@production","promotionId":"promo-x"}`, http.StatusBadRequest, "invalid_request"},
		{"invalid policy", `{"source":"data@staging","destination":"data@production","validationPolicy":"strict"}`, http.StatusBadRequest, "invalid_validation_policy"},
		{"zero maxDiffFiles", `{"source":"data@staging","destination":"data@production","maxDiffFiles":0}`, http.StatusBadRequest, "invalid_request"},
		{"negative maxDiffFiles", `{"source":"data@staging","destination":"data@production","maxDiffFiles":-1}`, http.StatusBadRequest, "invalid_request"},
		{"capped maxDiffFiles", `{"source":"data@staging","destination":"data@production","maxDiffFiles":10001}`, http.StatusBadRequest, "invalid_request"},
		{"invalid source", `{"source":"data@staging:sub","destination":"data@production"}`, http.StatusBadRequest, "invalid_source_ref"},
		{"invalid destination", `{"source":"data@staging","destination":"data@production:sub"}`, http.StatusBadRequest, "invalid_destination_ref"},
		{"source not found", `{"source":"data@nope","destination":"data@production"}`, http.StatusNotFound, "source_not_found"},
		{"destination branch not found", `{"source":"data@staging","destination":"data@nope"}`, http.StatusNotFound, "destination_branch_not_found"},
		{"destination repo not found", `{"source":"data@staging","destination":"nope@master"}`, http.StatusNotFound, "destination_repo_not_found"},
		{"source unfinished", `{"source":"data@` + open.ID + `","destination":"data@production"}`, http.StatusConflict, "source_unfinished"},
		{"cross repo", `{"source":"other@master","destination":"data@production"}`, http.StatusUnprocessableEntity, "promotion_cross_repo_unsupported"},
	}
	for _, tc := range badBodies {
		code, raw := promotionTestPostPlanRaw(t, h, tc.body)
		if code != tc.status {
			t.Fatalf("%s: status = %d, want %d body=%s", tc.name, code, tc.status, raw)
		}
		body := promotionTestDecodeErr(t, raw)
		if body.Code != tc.code || body.Error == "" {
			t.Fatalf("%s: error = %+v, want code %s", tc.name, body, tc.code)
		}
	}
	_ = source
	_ = other

	// Valid request via the real client works and returns the plan.
	srv := httptest.NewServer(h)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"))
	got, err := cl.PromotePlan(client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production", MaxDiffFiles: 5})
	if err != nil {
		t.Fatalf("client PromotePlan: %v", err)
	}
	if got.SchemaVersion != 1 || got.Source.Commit != source.ID || got.ExpectedDestinationHead != base.ID ||
		got.ResultRevision != source.ID || got.PlanHash == "" {
		t.Fatalf("client plan = %+v", got)
	}

	// Structured promotion error survives client decoding with status/code
	// details and unwraps to the generic *client.Error.
	_, err = cl.PromotePlan(client.PromotionPlanRequest{Source: "data@nope", Destination: "data@production"})
	if err == nil {
		t.Fatal("expected promotion error")
	}
	var pe *client.PromotionError
	if !errors.As(err, &pe) {
		t.Fatalf("error is not *client.PromotionError: %T %v", err, err)
	}
	if pe.Status != http.StatusNotFound || pe.Code != "source_not_found" || pe.Message == "" {
		t.Fatalf("promotion error = %+v", pe)
	}
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Status != http.StatusNotFound {
		t.Fatalf("promotion error does not unwrap to *client.Error: %v", err)
	}

	// Evidence error details decode through the client too.
	promotionTestBranch(t, d, "data", "missingblob", base.ID)
	unique := "client-missing-blob-content"
	promotionTestCommit(t, d, "data", "missingblob", promotionCommitOpts{Writes: map[string]string{"gone.txt": unique}})
	if err := os.Remove(d.store.ObjectPath(promotionTestHash(unique))); err != nil {
		t.Fatal(err)
	}
	_, err = cl.PromotePlan(client.PromotionPlanRequest{Source: "data@missingblob", Destination: "data@production"})
	if err == nil {
		t.Fatal("expected evidence error")
	}
	if !errors.As(err, &pe) || pe.Status != http.StatusConflict || pe.Code != "source_evidence_unavailable" ||
		len(pe.Details) == 0 || pe.Details[0].Item != "source_blob" {
		t.Fatalf("evidence error = %+v (%v)", pe, err)
	}
}
