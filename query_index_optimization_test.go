package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
)

// plantHistoricalJobs writes unrelated durable job records after the query
// indexes are warm. The records are real authoritative history but must not
// be enumerated by steady-state trace/lineage/impact/compare queries.
func plantHistoricalJobs(t *testing.T, d *daemon, count int) {
	t.Helper()
	jobsRoot := filepath.Join(d.state, "jobs")
	if err := os.MkdirAll(jobsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := filepath.Join(d.state, "historical-template.json")
	hist, err := json.Marshal(&jobRec{
		ID:           "historical",
		Pipeline:     "historical-pipe",
		State:        stateSuccess,
		Started:      now(),
		Finished:     now(),
		OutputCommit: "ffffffffffffffff",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpl, hist, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		dir := filepath.Join(jobsRoot, fmt.Sprintf("hist-%06d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir historical job %d: %v", i, err)
		}
		if err := os.Symlink(tmpl, filepath.Join(dir, "job.json")); err != nil {
			t.Fatalf("link historical job %d: %v", i, err)
		}
	}
}

func TestDatasetLineageTraceUseIndexesWithoutHistoricalJobScan(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "one"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "one-out"}, nil, []string{raw.ID})
	digest := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-trace", Pipeline: "pipe", State: stateSuccess, Started: now(), Finished: now(),
		Version: 1, SpecCommit: "spec-1", Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"cpu"},
		Image: "alpine", ImageDigest: &digest,
		InputCommits: []string{raw.ID}, InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit:  out.ID, DatumIDs: []string{"d1"}, Processed: 1,
	})
	// Warm the durable job index through the fixture save, then add unrelated
	// historical job directories after the index was written.
	plantHistoricalJobs(t, d, 1500)
	d.runtime().jobHistoryListings.Store(0)

	lin, err := d.datasetLineage("out", "master", 100)
	if err != nil {
		t.Fatalf("lineage: %v", err)
	}
	if !lin.Complete || lin.Truncated || len(lin.Nodes) != 2 {
		t.Fatalf("lineage = complete:%t truncated:%t nodes:%d gaps:%+v", lin.Complete, lin.Truncated, len(lin.Nodes), lin.Gaps)
	}
	if lin.Nodes[0].ProducerJob == nil || lin.Nodes[0].ProducerJob.ID != "job-trace" ||
		len(lin.Nodes[0].Inputs) != 1 || lin.Nodes[0].Inputs[0].Commit != raw.ID {
		t.Fatalf("lineage root = %+v", lin.Nodes[0])
	}
	if lin.Nodes[1].Commit != raw.ID || lin.Nodes[1].ProducerJob != nil {
		t.Fatalf("lineage source node = %+v", lin.Nodes[1])
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("lineage scanned historical job records %d time(s)", n)
	}

	tr, err := d.datasetTrace("out", "master", "result.txt", traceDefaultLogsLimit, traceDefaultVersionsLimit)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if tr.Origin != "pipeline" || tr.Job == nil || tr.Job.ID != "job-trace" || tr.Artifact == nil || !tr.Artifact.Present {
		t.Fatalf("trace = origin:%q job:%+v artifact:%+v gaps:%+v", tr.Origin, tr.Job, tr.Artifact, tr.Gaps)
	}
	if len(tr.Inputs) != 1 || tr.Inputs[0].Commit != raw.ID || !tr.Inputs[0].Present || tr.Inputs[0].FileCount != 1 {
		t.Fatalf("trace inputs = %+v", tr.Inputs)
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("trace scanned historical job records %d time(s)", n)
	}

	// A source commit has no producer; the query must not fall back to a
	// historical job-directory scan to prove that absence.
	srcTrace, err := d.datasetTrace("raw", "master", "in.txt", traceDefaultLogsLimit, traceDefaultVersionsLimit)
	if err != nil {
		t.Fatalf("source trace: %v", err)
	}
	if srcTrace.Origin != "commit" || srcTrace.Job != nil {
		t.Fatalf("source trace origin=%q job=%+v", srcTrace.Origin, srcTrace.Job)
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("source trace scanned historical job records %d time(s)", n)
	}
}

func TestDatasetImpactUsesPrerequisiteIndexesAndMatchesReconstruction(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"a": "1"}, nil, nil)
	datasetTestPipeline(t, d, "p-direct", &client.Input{Repo: "raw", Glob: "*", Branch: "master"}, "published", false)
	datasetTestPipeline(t, d, "p-a", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", false)
	datasetTestPipeline(t, d, "p-stopped", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", true)
	datasetTestPipeline(t, d, "p-after", &client.Input{Repo: "p-stopped", Glob: "*", Branch: "master"}, "", false)
	datasetTestPipeline(t, d, "p-other", &client.Input{Repo: "unrelated", Glob: "*", Branch: "master"}, "", false)

	started := "2026-12-17T00:00:00Z"
	explainTestSaveJob(t, d, &jobRec{ID: "j-direct", Pipeline: "p-direct", State: stateSuccess, Started: started, Finished: started, InputCommits: []string{raw.ID}})
	explainTestSaveJob(t, d, &jobRec{ID: "j-a-active", Pipeline: "p-a", State: stateRunning, Started: "2026-12-17T00:00:02Z"})
	explainTestSaveJob(t, d, &jobRec{ID: "j-a-input", Pipeline: "p-a", State: stateSuccess, Started: "2026-12-17T00:00:01Z", Finished: "2026-12-17T00:00:01Z", InputCommits: []string{raw.ID}})

	// Warm both indexes once; the first impact query builds the pipeline
	// input index from the durable pipeline records.
	warm, err := d.datasetImpact("raw", "master", 100)
	if err != nil {
		t.Fatalf("warm impact: %v", err)
	}
	byName := map[string]client.ImpactPipeline{}
	for _, p := range warm.AffectedPipelines {
		byName[p.Pipeline] = p
	}
	if len(byName) != 4 || byName["p-direct"].Role != "direct" ||
		byName["p-a"].Hop != 1 || byName["p-stopped"].Hop != 1 || !byName["p-stopped"].Stopped ||
		byName["p-after"].Hop != 2 || len(byName["p-after"].BlockedBy) != 1 ||
		byName["p-a"].JobCount != 2 || byName["p-direct"].JobCount != 1 {
		t.Fatalf("warm impact = %+v", warm)
	}
	if _, ok := byName["p-other"]; ok {
		t.Fatalf("unrelated pipeline affected: %+v", byName["p-other"])
	}

	plantHistoricalJobs(t, d, 1500)
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().pipelineInputRebuilds.Store(0)

	indexed, err := d.datasetImpact("raw", "master", 100)
	if err != nil {
		t.Fatalf("indexed impact: %v", err)
	}
	if !reflect.DeepEqual(indexed, warm) {
		t.Fatalf("indexed impact differs from warm result:\nindexed=%+v\nwarm=%+v", indexed, warm)
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("impact scanned historical job records %d time(s)", n)
	}
	if n := d.runtime().pipelineInputRebuilds.Load(); n != 0 {
		t.Fatalf("impact rebuilt pipeline input index %d time(s) on steady state", n)
	}

	// Reconstruct the pipeline-input index from durable pipeline records:
	// the result must be identical and still require no job-history scan.
	d.clearPipelineInputIndex()
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().pipelineInputRebuilds.Store(0)
	rebuiltPipelines, err := d.datasetImpact("raw", "master", 100)
	if err != nil {
		t.Fatalf("rebuilt-pipeline impact: %v", err)
	}
	if !reflect.DeepEqual(rebuiltPipelines, warm) {
		t.Fatalf("rebuilt pipeline index differs:\ngot=%+v\nwant=%+v", rebuiltPipelines, warm)
	}
	if n := d.runtime().pipelineInputRebuilds.Load(); n != 1 {
		t.Fatalf("pipeline input rebuilds = %d, want 1", n)
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("pipeline rebuild scanned job history %d time(s)", n)
	}

	// Reconstruct the job index from durable job records: the result must
	// match the indexed result (the rebuild is the explicit one-time cost).
	d.jobIndex().Clear()
	d.runtime().jobHistoryListings.Store(0)
	rebuiltJobs, err := d.datasetImpact("raw", "master", 100)
	if err != nil {
		t.Fatalf("rebuilt-job impact: %v", err)
	}
	if !reflect.DeepEqual(rebuiltJobs, warm) {
		t.Fatalf("rebuilt job index differs:\ngot=%+v\nwant=%+v", rebuiltJobs, warm)
	}
	if n := d.runtime().jobHistoryListings.Load(); n == 0 {
		t.Fatal("expected one explicit job-index rebuild scan")
	}
}

func TestJobCompareResolveUsesIndexesWithoutHistoricalJobScan(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "one"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "one-out"}, nil, []string{raw.ID})
	digest := "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	rec := &jobRec{
		ID: "job-compare", Pipeline: "pipe", State: stateSuccess, Started: now(), Finished: now(),
		Version: 1, SpecCommit: "spec-1", Worker: "worker-1", WorkerKind: "worker",
		Image: "alpine", ImageDigest: &digest,
		InputCommits: []string{raw.ID}, InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit:  out.ID, DatumIDs: []string{"d1"}, Processed: 1,
	}
	explainTestSaveJob(t, d, rec)
	d.runtime().jobHistoryListings.Store(0)

	byCommit, err := d.resolveJobRec(out.ID)
	if err != nil || byCommit.ID != rec.ID {
		t.Fatalf("resolve by output commit = %+v, %v", byCommit, err)
	}
	byID, err := d.resolveJobRec(rec.ID)
	if err != nil || byID.ID != rec.ID {
		t.Fatalf("resolve by job id = %+v, %v", byID, err)
	}
	if _, err := d.resolveJobRec("deadbeefdeadbeef"); err == nil {
		t.Fatal("unknown job reference resolved")
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("job reference resolution scanned historical job records %d time(s)", n)
	}

	// A second comparison resolution after unrelated history exists still
	// uses the output/job indexes.
	plantHistoricalJobs(t, d, 1500)
	d.runtime().jobHistoryListings.Store(0)
	manifestRec, err := d.resolveJobRec(out.ID)
	if err != nil {
		t.Fatalf("resolve after history: %v", err)
	}
	manifest, err := d.manifestForJob(manifestRec)
	if err != nil || manifest == nil || manifest.JobID != rec.ID || manifest.OutputCommit != out.ID {
		t.Fatalf("manifest = %+v, %v", manifest, err)
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("job compare manifest resolution scanned historical job records %d time(s)", n)
	}

	// A fresh daemon loading the durable job index produces the same record
	// without scanning job records.
	d2 := &daemon{state: d.state, store: d.store, running: map[string]*runningJob{}}
	d2.runtime().jobHistoryListings.Store(0)
	loaded, err := d2.resolveJobRec(out.ID)
	if err != nil || loaded.ID != rec.ID || loaded.Manifest == nil {
		t.Fatalf("fresh-daemon resolve = %+v, %v", loaded, err)
	}
	if n := d2.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("durable job index load scanned records %d time(s)", n)
	}
}

func TestJobIndexInputAndActiveBucketsMatchFilteredScan(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	for _, p := range []string{"p1", "p2"} {
		b, err := json.Marshal(&pipelineRec{Pipeline: client.Pipeline{Name: p}, Version: 1, State: stateRunning})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(state, "pipelines"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.pipelinePath(p), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().UTC().Add(-time.Hour)
	jobs := []jobRec{
		{ID: "j1", Pipeline: "p1", State: stateSuccess, Started: base.Add(0 * time.Second).Format(time.RFC3339Nano), InputCommits: []string{"aaaa", "bbbb"}},
		{ID: "j2", Pipeline: "p1", State: stateRunning, Started: base.Add(1 * time.Second).Format(time.RFC3339Nano), InputCommits: []string{"cccc"}},
		{ID: "j3", Pipeline: "p1", State: stateQueued, Started: base.Add(2 * time.Second).Format(time.RFC3339Nano), InputCommits: []string{"aaaa", "dddd"}},
		{ID: "j4", Pipeline: "p2", State: stateSuccess, Started: base.Add(3 * time.Second).Format(time.RFC3339Nano), InputCommits: []string{"aaaa"}},
		{ID: "j5", Pipeline: "p2", State: stateFailure, Started: base.Add(4 * time.Second).Format(time.RFC3339Nano), InputCommits: []string{"eeee"}},
	}
	for _, rec := range jobs {
		writeDirectJob(t, d, rec)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		t.Fatal(err)
	}
	assertIDs := func(label string, q jobindex.Query, want ...string) {
		t.Helper()
		page, err := d.jobIndex().List(q)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		got := listIDs(page.Jobs)
		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", label, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s = %v, want %v", label, got, want)
			}
		}
	}
	// Listing order is newest Started first.
	assertIDs("input aaaa", jobindex.Query{InputCommits: []string{"aaaa"}}, "j4", "j3", "j1")
	assertIDs("input aaaa p1", jobindex.Query{Pipeline: "p1", InputCommits: []string{"aaaa"}}, "j3", "j1")
	assertIDs("p1 active", jobindex.Query{Pipeline: "p1", States: []string{stateQueued, stateRunning}}, "j3", "j2")
	assertIDs("p1 active input cccc", jobindex.Query{Pipeline: "p1", States: []string{stateQueued, stateRunning}, InputCommits: []string{"cccc"}}, "j2")
	assertIDs("p2 success", jobindex.Query{Pipeline: "p2", States: []string{stateSuccess}}, "j4")
	assertIDs("no match", jobindex.Query{Pipeline: "p1", InputCommits: []string{"eeee"}})
}
