package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/dataset"
)

func datasetTestCommit(t *testing.T, d *daemon, repo, branch string, writes map[string]string, deletes []string, provenance []string) client.Commit {
	t.Helper()
	cm, err := d.store.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	paths := make([]string, 0, len(writes))
	for p := range writes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := d.store.OverwriteFile(cm.ID, p, []byte(writes[p])); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	for _, p := range deletes {
		if err := d.store.DeleteFile(cm.ID, p); err != nil {
			t.Fatalf("delete %s: %v", p, err)
		}
	}
	var fin client.Commit
	if len(provenance) > 0 {
		fin, err = d.store.FinishCommitWithProvenance(cm.ID, "", false, provenance)
	} else {
		fin, err = d.store.FinishCommit(cm.ID, "", false)
	}
	if err != nil {
		t.Fatalf("finish commit %s: %v", cm.ID, err)
	}
	return fin
}

func datasetTestPipeline(t *testing.T, d *daemon, name string, input *client.Input, outputBranch string, stopped bool) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name: name, Transform: &client.Transform{Image: "alpine"},
			Input: input, OutputBranch: outputBranch,
		},
		State: stateRunning, Version: 1,
	}
	if stopped {
		rec.Stopped = true
		rec.State = statePaused
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func datasetTestSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func datasetTestHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	d.registerDatasetRoutes(mux)
	return mux
}

func datasetTestGet(t *testing.T, h http.Handler, path string, out any) int {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if out != nil && rr.Code == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
			t.Fatalf("GET %s: invalid JSON: %v\n%s", path, err, rr.Body.String())
		}
	}
	return rr.Code
}

func TestDatasetDiffRevisionsRenamesAndPagination(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"a.txt": "one", "b.txt": "two", "keep.txt": "same", "old.txt": "renamed-content",
	}, nil, nil)
	if _, err := d.store.RetargetBranch("data", "feature", c1.ID); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"a.txt": "one-changed", "c.txt": "three", "new.txt": "renamed-content",
	}, []string{"b.txt", "old.txt"}, nil)
	if err := d.store.PutTag("data@v1", []byte(c1.ID+"\n")); err != nil {
		t.Fatalf("put scoped tag: %v", err)
	}
	if err := d.store.PutTag("release", []byte(c2.ID)); err != nil {
		t.Fatalf("put global tag: %v", err)
	}
	if err := d.store.PutTag("bad-tag", []byte("not-a-commit")); err != nil {
		t.Fatalf("put invalid tag: %v", err)
	}

	h := datasetTestHandler(d)
	var diff client.DatasetDiff
	code := datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef=v1&toRepo=data&toRef=release", &diff)
	if code != http.StatusOK {
		t.Fatalf("diff status = %d", code)
	}
	if diff.SchemaVersion != client.DatasetAnalysisSchemaVersion {
		t.Fatalf("schemaVersion = %d", diff.SchemaVersion)
	}
	if diff.From.Kind != "tag" || diff.From.Tag != "data@v1" || diff.From.Commit != c1.ID || diff.From.Branch != "master" {
		t.Fatalf("from resolution = %+v", diff.From)
	}
	if diff.To.Kind != "tag" || diff.To.Tag != "release" || diff.To.Commit != c2.ID {
		t.Fatalf("to resolution = %+v", diff.To)
	}
	if diff.RenameDetection != "none" {
		t.Fatalf("renameDetection = %q, want none", diff.RenameDetection)
	}
	wantSummary := client.DatasetDiffSummary{
		Added: 2, Modified: 1, Deleted: 2, Unchanged: 1, TotalChanges: 5,
		AddedBytes:       uint64(len("three") + len("renamed-content")),
		ModifiedOldBytes: uint64(len("one")), ModifiedNewBytes: uint64(len("one-changed")),
		DeletedBytes: uint64(len("two") + len("renamed-content")),
	}
	if diff.Summary != wantSummary {
		t.Fatalf("summary = %+v, want %+v", diff.Summary, wantSummary)
	}
	if diff.Total != 5 || len(diff.Changes) != 5 || diff.HasMore || diff.NextOffset != nil {
		t.Fatalf("pagination = total %d changes %d hasMore %t next %v", diff.Total, len(diff.Changes), diff.HasMore, diff.NextOffset)
	}
	byPath := map[string]client.DatasetDiffChange{}
	for _, ch := range diff.Changes {
		byPath[ch.Path] = ch
	}
	if ch := byPath["a.txt"]; ch.Status != "modified" || ch.OldHash != datasetTestSHA("one") || ch.NewHash != datasetTestSHA("one-changed") ||
		ch.OldSize == nil || *ch.OldSize != 3 || ch.NewSize == nil || *ch.NewSize != 11 {
		t.Fatalf("modified change = %+v", ch)
	}
	if ch := byPath["b.txt"]; ch.Status != "deleted" || ch.OldHash != datasetTestSHA("two") || ch.OldSize == nil || *ch.OldSize != 3 || ch.NewHash != "" || ch.NewSize != nil {
		t.Fatalf("deleted change = %+v", ch)
	}
	if ch := byPath["c.txt"]; ch.Status != "added" || ch.NewHash != datasetTestSHA("three") || ch.NewSize == nil || *ch.NewSize != 5 || ch.OldHash != "" || ch.OldSize != nil {
		t.Fatalf("added change = %+v", ch)
	}
	// Rename is deterministic delete+add with identical content hashes.
	oldCh, newCh := byPath["old.txt"], byPath["new.txt"]
	if oldCh.Status != "deleted" || newCh.Status != "added" || oldCh.OldHash != newCh.NewHash || oldCh.OldHash != datasetTestSHA("renamed-content") {
		t.Fatalf("rename delete+add = old %+v new %+v", oldCh, newCh)
	}

	// Branch and commit revision forms resolve too.
	code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef=feature&toRepo=data&toRef="+c2.ID, &diff)
	if code != http.StatusOK {
		t.Fatalf("branch/commit diff status = %d", code)
	}
	if diff.From.Kind != "branch" || diff.From.Commit != c1.ID || diff.From.Branch != "feature" {
		t.Fatalf("branch resolution = %+v", diff.From)
	}
	if diff.To.Kind != "commit" || diff.To.Commit != c2.ID || diff.To.Branch != "master" {
		t.Fatalf("commit resolution = %+v", diff.To)
	}

	if code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef=bad-tag&toRepo=data&toRef=master", nil); code != http.StatusBadRequest {
		t.Fatalf("invalid tag diff status = %d, want 400", code)
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef=missing&toRepo=data&toRef=master", nil); code != http.StatusNotFound {
		t.Fatalf("missing revision status = %d, want 404", code)
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef=master&toRepo=data&toRef=master&offset=-1", nil); code != http.StatusBadRequest {
		t.Fatalf("negative offset status = %d, want 400", code)
	}

	// Large listing pagination: 25 added paths, bounded pages in path order.
	big1 := datasetTestCommit(t, d, "big", "master", map[string]string{"base.txt": "base"}, nil, nil)
	_ = big1
	writes := map[string]string{}
	for i := 0; i < 25; i++ {
		writes["g"+pad2(i)+".txt"] = "payload-" + pad2(i)
	}
	_ = datasetTestCommit(t, d, "big", "master", writes, nil, nil)

	var page client.DatasetDiff
	code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=big&fromRef=master&toRepo=big&toRef=master&limit=10", &page)
	if code != http.StatusOK {
		t.Fatalf("big diff status = %d", code)
	}
	// Same-revision diff is empty; use the base commit vs head below.
	if page.Total != 0 {
		t.Fatalf("same-revision total = %d, want 0", page.Total)
	}
	code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=big&fromRef="+big1.ID+"&toRepo=big&toRef=master&limit=10&offset=0", &page)
	if code != http.StatusOK {
		t.Fatalf("big diff status = %d", code)
	}
	if page.Total != 25 || page.Limit != 10 || len(page.Changes) != 10 || !page.HasMore ||
		page.NextOffset == nil || *page.NextOffset != 10 {
		t.Fatalf("page 0 = total %d limit %d changes %d hasMore %t next %v", page.Total, page.Limit, len(page.Changes), page.HasMore, page.NextOffset)
	}
	if page.Changes[0].Path != "g00.txt" || page.Changes[9].Path != "g09.txt" {
		t.Fatalf("page 0 paths = %s .. %s", page.Changes[0].Path, page.Changes[9].Path)
	}
	var page2 client.DatasetDiff
	code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=big&fromRef="+big1.ID+"&toRepo=big&toRef=master&limit=10&offset=10", &page2)
	if code != http.StatusOK || len(page2.Changes) != 10 || page2.Changes[0].Path != "g10.txt" || page2.Changes[9].Path != "g19.txt" {
		t.Fatalf("page 1 = status %d changes %d", code, len(page2.Changes))
	}
	var page3 client.DatasetDiff
	code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=big&fromRef="+big1.ID+"&toRepo=big&toRef=master&limit=10&offset=20", &page3)
	if code != http.StatusOK || len(page3.Changes) != 5 || page3.HasMore || page3.NextOffset != nil || page3.Changes[4].Path != "g24.txt" {
		t.Fatalf("page 2 = status %d changes %d hasMore %t next %v", code, len(page3.Changes), page3.HasMore, page3.NextOffset)
	}
	// Excessive limit is capped server-side.
	var capped client.DatasetDiff
	code = datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=big&fromRef="+big1.ID+"&toRepo=big&toRef=master&limit=5000", &capped)
	if code != http.StatusOK || capped.Limit != dataset.MaxDiffLimit || len(capped.Changes) != 25 || capped.HasMore {
		t.Fatalf("capped diff = status %d limit %d changes %d hasMore %t", code, capped.Limit, len(capped.Changes), capped.HasMore)
	}

	// The route is wired on the real API handler as well.
	req := httptest.NewRequest("GET", "/api/v1/datasets/diff", nil)
	rr := httptest.NewRecorder()
	d.apiHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("api handler diff missing params status = %d, want 400 (not 404)", rr.Code)
	}
}

func pad2(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func TestDatasetLineageMultiStageAndMissingEvidence(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"a.txt": "one"}, nil, nil)
	o1 := datasetTestCommit(t, d, "stage1", "master", map[string]string{"a.txt": "one-out"}, nil, []string{raw.ID})
	o2 := datasetTestCommit(t, d, "stage2", "master", map[string]string{"b.txt": "two-out"}, nil, []string{o1.ID})
	if err := d.store.PutTag("stage2@release", []byte(o2.ID)); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	rawInput := &client.Input{Repo: "raw", Glob: "*", Branch: "master"}
	stage1Input := &client.Input{Repo: "stage1", Glob: "*", Branch: "master"}
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-stage1", Pipeline: "stage1", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{raw.ID}, Input: rawInput, Version: 2, SpecCommit: "spec-stage1",
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit: o1.ID, Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"gpu"},
		Image: "alpine", ImageDigest: &digest, DatumIDs: []string{"d1"}, Processed: 1,
	})
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-stage2", Pipeline: "stage2", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{o1.ID}, Input: stage1Input, Version: 3, SpecCommit: "spec-stage2",
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("stage1", o1.ID)},
		OutputCommit: o2.ID, Worker: "worker-2", WorkerKind: "worker", WorkerLabels: []string{"gpu"},
		Image: "alpine", ImageDigest: &digest,
	})
	j1, err := d.loadJobRec("job-stage1")
	if err != nil || j1.Manifest == nil || j1.Manifest.ID == "" {
		t.Fatalf("stage1 manifest not built: rec=%+v err=%v", j1, err)
	}
	j2, err := d.loadJobRec("job-stage2")
	if err != nil || j2.Manifest == nil || j2.Manifest.ID == "" {
		t.Fatalf("stage2 manifest not built: rec=%+v err=%v", j2, err)
	}

	h := datasetTestHandler(d)
	var lin client.DatasetLineage
	code := datasetTestGet(t, h, "/api/v1/datasets/lineage?repo=stage2&ref=release&filesLimit=100", &lin)
	if code != http.StatusOK {
		t.Fatalf("lineage status = %d", code)
	}
	if lin.SchemaVersion != client.DatasetAnalysisSchemaVersion || lin.Root != o2.ID || lin.Revision.Kind != "tag" || lin.Revision.Commit != o2.ID {
		t.Fatalf("lineage header = %+v", lin)
	}
	if !lin.Complete || lin.Truncated || len(lin.Gaps) != 0 {
		t.Fatalf("lineage should be complete: complete=%t truncated=%t gaps=%+v", lin.Complete, lin.Truncated, lin.Gaps)
	}
	if len(lin.Nodes) != 3 {
		t.Fatalf("lineage nodes = %d, want 3: %+v", len(lin.Nodes), lin.Nodes)
	}
	n0, n1, n2 := lin.Nodes[0], lin.Nodes[1], lin.Nodes[2]
	if n0.Commit != o2.ID || n0.Depth != 0 || n0.Repo != "stage2" || len(n0.Files) != 1 ||
		n0.Files[0].Path != "b.txt" || n0.Files[0].Hash != datasetTestSHA("two-out") {
		t.Fatalf("root node = %+v", n0)
	}
	if n0.ProducerJob == nil || n0.ProducerJob.ID != "job-stage2" || n0.ProducerJob.Pipeline != "stage2" ||
		n0.ProducerJob.PipelineVersion != 3 || n0.ProducerJob.SpecCommit != "spec-stage2" ||
		n0.ProducerJob.Worker != "worker-2" || n0.ProducerJob.Manifest == nil || n0.ProducerJob.Manifest.ID != j2.Manifest.ID {
		t.Fatalf("root producer = %+v", n0.ProducerJob)
	}
	if len(n0.Inputs) != 1 || n0.Inputs[0].Commit != o1.ID || !n0.Inputs[0].Present || n0.Inputs[0].Repo != "stage1" {
		t.Fatalf("root inputs = %+v", n0.Inputs)
	}
	if n1.Commit != o1.ID || n1.Depth != 1 || n1.ProducerJob == nil || n1.ProducerJob.ID != "job-stage1" ||
		n1.ProducerJob.Worker != "worker-1" || n1.ProducerJob.Manifest == nil || n1.ProducerJob.Manifest.ID != j1.Manifest.ID ||
		len(n1.Inputs) != 1 || n1.Inputs[0].Commit != raw.ID || !n1.Inputs[0].Present {
		t.Fatalf("stage1 node = %+v", n1)
	}
	if n1.Files[0].Hash != datasetTestSHA("one-out") {
		t.Fatalf("stage1 file hash = %+v", n1.Files)
	}
	if n2.Commit != raw.ID || n2.Depth != 2 || n2.ProducerJob != nil || len(n2.Files) != 1 ||
		n2.Files[0].Hash != datasetTestSHA("one") || n2.Files[0].Size != 3 {
		t.Fatalf("raw node = %+v", n2)
	}

	// Missing producer job for a derived commit is an explicit gap.
	derived := datasetTestCommit(t, d, "derived", "master", map[string]string{"x": "y"}, nil, []string{raw.ID})
	var missingProducer client.DatasetLineage
	code = datasetTestGet(t, h, "/api/v1/datasets/lineage?repo=derived&ref=master", &missingProducer)
	if code != http.StatusOK {
		t.Fatalf("derived lineage status = %d", code)
	}
	if missingProducer.Complete || len(missingProducer.Gaps) != 1 ||
		missingProducer.Gaps[0].Code != "missing_producer_job" || missingProducer.Gaps[0].Subject != derived.ID {
		t.Fatalf("missing producer lineage = %+v", missingProducer)
	}

	// A producer job with missing manifest/worker and a missing input commit
	// reports every gap explicitly instead of fabricating evidence.
	legacy := datasetTestCommit(t, d, "legacy", "master", map[string]string{"out": "z"}, nil, []string{raw.ID})
	legacyRec := &jobRec{
		ID: "job-legacy", Pipeline: "legacy", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{"deadbeefdeadbeef"}, OutputCommit: legacy.ID,
		InputBindingVersion: 1, InputBindings: []inputBinding{{Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: "deadbeefdeadbeef"}},
	}
	jobPath := filepath.Join(d.jobDir(legacyRec.ID), "job.json")
	if err := os.MkdirAll(filepath.Dir(jobPath), 0o755); err != nil {
		t.Fatal(err)
	}
	rawJob, err := json.Marshal(legacyRec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobPath, rawJob, 0o644); err != nil {
		t.Fatal(err)
	}
	var missingEvidence client.DatasetLineage
	code = datasetTestGet(t, h, "/api/v1/datasets/lineage?repo=legacy&ref=master", &missingEvidence)
	if code != http.StatusOK {
		t.Fatalf("legacy lineage status = %d", code)
	}
	if missingEvidence.Complete || len(missingEvidence.Nodes) != 1 {
		t.Fatalf("legacy lineage = %+v", missingEvidence)
	}
	gaps := map[string]bool{}
	for _, g := range missingEvidence.Gaps {
		gaps[g.Code] = true
	}
	for _, want := range []string{"missing_manifest", "missing_worker", "missing_input_commit"} {
		if !gaps[want] {
			t.Fatalf("legacy lineage gaps missing %q: %+v", want, missingEvidence.Gaps)
		}
	}
	if missingEvidence.Nodes[0].ProducerJob == nil || missingEvidence.Nodes[0].ProducerJob.Manifest != nil ||
		len(missingEvidence.Nodes[0].Inputs) != 1 || missingEvidence.Nodes[0].Inputs[0].Present {
		t.Fatalf("legacy root = %+v", missingEvidence.Nodes[0])
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/lineage?repo=nope&ref=master", nil); code != http.StatusNotFound {
		t.Fatalf("missing repo lineage status = %d, want 404", code)
	}
}

func TestDatasetImpactFanOutStoppedAndBranches(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	rev := datasetTestCommit(t, d, "raw", "master", map[string]string{"a": "1"}, nil, nil)
	devRev := datasetTestCommit(t, d, "raw", "dev", map[string]string{"a": "dev"}, nil, nil)

	datasetTestPipeline(t, d, "p-direct", &client.Input{Repo: "raw", Glob: "*", Branch: "master"}, "published", false)
	datasetTestPipeline(t, d, "p-a", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", false)
	datasetTestPipeline(t, d, "p-b", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", false)
	datasetTestPipeline(t, d, "p-c", &client.Input{
		Name: "pairs",
		Cross: []client.Input{
			{Name: "a", Repo: "p-a", Glob: "*", Branch: "master"},
			{Name: "b", Repo: "p-b", Glob: "*", Branch: "master"},
		},
	}, "", false)
	datasetTestPipeline(t, d, "p-stopped", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", true)
	datasetTestPipeline(t, d, "p-after-stopped", &client.Input{Repo: "p-stopped", Glob: "*", Branch: "master"}, "", false)
	datasetTestPipeline(t, d, "p-dev", &client.Input{Repo: "raw", Glob: "*", Branch: "dev"}, "", false)
	datasetTestPipeline(t, d, "p-other", &client.Input{Repo: "unrelated", Glob: "*", Branch: "master"}, "", false)
	datasetTestPipeline(t, d, "p-wrong-branch", &client.Input{Repo: "p-direct", Glob: "*", Branch: "master"}, "", false)

	started := "2026-12-17T00:00:00Z"
	explainTestSaveJob(t, d, &jobRec{ID: "j-direct", Pipeline: "p-direct", State: stateSuccess, Started: started, Finished: started, InputCommits: []string{rev.ID}})
	explainTestSaveJob(t, d, &jobRec{ID: "j-a-1", Pipeline: "p-a", State: stateQueued, Started: started})
	explainTestSaveJob(t, d, &jobRec{ID: "j-a-2", Pipeline: "p-a", State: stateQueued, Started: "2026-12-17T00:00:01Z"})
	explainTestSaveJob(t, d, &jobRec{ID: "j-c", Pipeline: "p-c", State: stateRunning, Started: started, InputCommits: []string{"feedbeefdeadbeef"}})
	explainTestSaveJob(t, d, &jobRec{ID: "j-wrong", Pipeline: "p-wrong-branch", State: stateQueued, Started: started})

	h := datasetTestHandler(d)
	var imp client.DatasetImpact
	code := datasetTestGet(t, h, "/api/v1/datasets/impact?repo=raw&ref=master&jobsLimit=100", &imp)
	if code != http.StatusOK {
		t.Fatalf("impact status = %d", code)
	}
	if imp.SchemaVersion != client.DatasetAnalysisSchemaVersion || imp.Revision.Kind != "branch" || imp.Revision.Commit != rev.ID || imp.Revision.Branch != "master" {
		t.Fatalf("impact header = %+v", imp)
	}
	byName := map[string]client.ImpactPipeline{}
	for _, p := range imp.AffectedPipelines {
		byName[p.Pipeline] = p
	}
	for _, absent := range []string{"p-dev", "p-other", "p-wrong-branch"} {
		if _, ok := byName[absent]; ok {
			t.Fatalf("pipeline %s should not be affected: %+v", absent, byName[absent])
		}
	}
	direct, ok := byName["p-direct"]
	if !ok || direct.Role != "direct" || direct.Hop != 0 || direct.OutputBranch != "published" ||
		len(direct.Branches) != 1 || direct.Branches[0] != "master" ||
		len(direct.Via) != 1 || direct.Via[0] != "raw" || len(direct.Bindings) != 1 ||
		direct.Bindings[0].Repo != "raw" || direct.Bindings[0].Branch != "master" || direct.Bindings[0].Head != rev.ID ||
		direct.JobCount != 1 || len(direct.Jobs) != 1 || direct.Jobs[0].ID != "j-direct" {
		t.Fatalf("direct pipeline = %+v", direct)
	}
	pa, ok := byName["p-a"]
	if !ok || pa.Role != "downstream" || pa.Hop != 1 || len(pa.Via) != 1 || pa.Via[0] != "p-direct" ||
		len(pa.Bindings) != 1 || pa.Bindings[0].Repo != "p-direct" || pa.Bindings[0].Branch != "published" ||
		pa.Branches[0] != "published" || pa.JobCount != 2 || len(pa.Jobs) != 2 {
		t.Fatalf("p-a pipeline = %+v", pa)
	}
	pc, ok := byName["p-c"]
	if !ok || pc.Hop != 2 || len(pc.Via) != 2 || pc.Via[0] != "p-a" || pc.Via[1] != "p-b" ||
		len(pc.Bindings) != 2 || pc.Bindings[0].Key != "a" || pc.Bindings[0].Repo != "p-a" ||
		pc.Bindings[1].Key != "b" || pc.Bindings[1].Repo != "p-b" ||
		len(pc.Bindings[0].Path) != 1 || pc.Bindings[0].Path[0] != 0 || pc.Bindings[1].Path[0] != 1 ||
		pc.JobCount != 1 || len(pc.Jobs) != 1 || pc.Jobs[0].ID != "j-c" {
		t.Fatalf("p-c pipeline = %+v", pc)
	}
	stopped, ok := byName["p-stopped"]
	if !ok || stopped.Role != "downstream" || stopped.Hop != 1 || !stopped.Stopped || stopped.State != statePaused {
		t.Fatalf("p-stopped pipeline = %+v", stopped)
	}
	after, ok := byName["p-after-stopped"]
	if !ok || after.Hop != 2 || after.Stopped || len(after.BlockedBy) != 1 || after.BlockedBy[0] != "p-stopped" {
		t.Fatalf("p-after-stopped pipeline = %+v", after)
	}
	if imp.Summary.Direct != 1 || imp.Summary.Downstream != 5 || imp.Summary.Total != 6 ||
		imp.Summary.Stopped != 1 || imp.Summary.Blocked != 2 || imp.Summary.AffectedJobs < 4 {
		t.Fatalf("impact summary = %+v", imp.Summary)
	}
	if len(imp.AffectedBranches) != 2 || imp.AffectedBranches[0] != "master" || imp.AffectedBranches[1] != "published" {
		t.Fatalf("affected branches = %v", imp.AffectedBranches)
	}
	foundStoppedWarning, foundBlockedWarning := false, false
	for _, w := range imp.Warnings {
		if strings.Contains(w, "p-stopped") {
			foundStoppedWarning = true
		}
		if strings.Contains(w, "p-after-stopped") && strings.Contains(w, "blocked") {
			foundBlockedWarning = true
		}
	}
	if !foundStoppedWarning || !foundBlockedWarning {
		t.Fatalf("impact warnings = %v", imp.Warnings)
	}

	// jobsLimit bounds per-pipeline job listings while preserving JobCount.
	var truncated client.DatasetImpact
	code = datasetTestGet(t, h, "/api/v1/datasets/impact?repo=raw&ref=master&jobsLimit=1", &truncated)
	if code != http.StatusOK {
		t.Fatalf("truncated impact status = %d", code)
	}
	for _, p := range truncated.AffectedPipelines {
		if p.Pipeline == "p-a" {
			if p.JobCount != 2 || len(p.Jobs) != 1 || !p.JobsTruncated {
				t.Fatalf("p-a truncated jobs = %+v", p)
			}
		}
	}

	// Branch-scoped impact only affects consumers of that branch.
	var devImp client.DatasetImpact
	code = datasetTestGet(t, h, "/api/v1/datasets/impact?repo=raw&ref=dev", &devImp)
	if code != http.StatusOK {
		t.Fatalf("dev impact status = %d", code)
	}
	if len(devImp.AffectedPipelines) != 1 || devImp.AffectedPipelines[0].Pipeline != "p-dev" ||
		devImp.AffectedPipelines[0].Role != "direct" || devImp.Revision.Commit != devRev.ID {
		t.Fatalf("dev impact = %+v", devImp)
	}
}
