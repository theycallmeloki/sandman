package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/peer"
	"sandman/internal/publication"
	"sandman/internal/store"
)

func newExplainTestDaemon(t *testing.T) *daemon {
	t.Helper()
	dir := t.TempDir()
	d := &daemon{
		state:   dir,
		store:   store.New(filepath.Join(dir, "store")),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

func explainTestCommit(t *testing.T, d *daemon, repo, branch string, files map[string]string, provenance []string) client.Commit {
	t.Helper()
	cm, err := d.store.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := d.store.OverwriteFile(cm.ID, p, []byte(files[p])); err != nil {
			t.Fatalf("write %s: %v", p, err)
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

func explainTestSavePipeline(t *testing.T, d *daemon, rec *pipelineRec) {
	t.Helper()
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", rec.Pipeline.Name, err)
	}
}

func explainTestSaveJob(t *testing.T, d *daemon, rec *jobRec) {
	t.Helper()
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save job %s: %v", rec.ID, err)
	}
}

func explainTestInput(repo string) *client.Input {
	return &client.Input{Repo: repo, Glob: "*", Branch: "master"}
}

func explainTestBinding(repo, commit string) inputBinding {
	return inputBinding{Key: envName(repo), Name: envName(repo), Repo: repo, Branch: "master", Commit: commit}
}

func explainTestHas(list []string, want string) bool {
	for _, s := range list {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

func TestExplainPipelineCases(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
	if err := d.store.CreateRepo("in2"); err != nil {
		t.Fatal(err)
	}
	d.hosts.register("w1", "10.0.0.1:9000", []string{"gpu"}, []GpuInfo{
		{Index: 0, Name: "A100", MemoryMiB: 40960},
		{Index: 1, Name: "A100", MemoryMiB: 40960},
	})

	ready := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:        "ready",
			Transform:   &client.Transform{Image: "alpine", ResourceRequests: &client.ResourceRequests{CPU: 0.5, Memory: "64M", GPU: 1}},
			Input:       explainTestInput("in"),
			Placement:   "gpu",
			Parallelism: &client.Parallelism{Constant: 2},
		},
		State: stateRunning, Version: 2, SpecCommit: "spec-ready",
	}
	explainTestSavePipeline(t, d, ready)
	finished := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-ready", Pipeline: "ready", State: stateSuccess, Finished: finished,
		Started: finished, InputCommits: []string{c1.ID},
		Input:               &client.Input{Repo: "in", Glob: "*", Branch: "master"},
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("in", c1.ID)},
		Version: 2,
	})
	got, err := d.explainPipeline("ready")
	if err != nil {
		t.Fatalf("explain ready: %v", err)
	}
	if !got.Ready || len(got.Inputs) != 1 || !got.Inputs[0].Ready || got.Inputs[0].Branch != "master" || got.Inputs[0].LatestCommit != c1.ID {
		t.Fatalf("ready inputs wrong: %+v", got.Inputs)
	}
	if got.Version != 2 || got.VersionRef != "pipeline:ready@2" || got.SpecCommit != "spec-ready" {
		t.Fatalf("version fields wrong: %+v", got)
	}
	if got.LastSuccessAt != finished {
		t.Fatalf("last success = %q, want %q", got.LastSuccessAt, finished)
	}
	if got.Placement.GPUPerDatum != 1 || got.Placement.GPURequest != 2 || got.Placement.Label != "gpu" || got.Placement.CPURequest != 0.5 {
		t.Fatalf("placement wrong: %+v", got.Placement)
	}
	if len(got.EligibleWorkers) != 1 || got.EligibleWorkers[0] != "w1" || len(got.AvailableWorkers) != 1 || got.AvailableWorkers[0] != "w1" {
		t.Fatalf("workers wrong: eligible=%v available=%v", got.EligibleWorkers, got.AvailableWorkers)
	}
	if len(got.WaitingReasons) != 0 {
		t.Fatalf("ready pipeline has waiting reasons: %v", got.WaitingReasons)
	}

	missing := &pipelineRec{
		Pipeline: client.Pipeline{Name: "missing", Transform: &client.Transform{Image: "alpine"}, Input: explainTestInput("in2")},
		State:    stateRunning, Version: 1,
	}
	explainTestSavePipeline(t, d, missing)
	got, err = d.explainPipeline("missing")
	if err != nil {
		t.Fatalf("explain missing: %v", err)
	}
	if got.Ready || len(got.Inputs) != 1 || got.Inputs[0].Status != "missing" || got.Inputs[0].Ready {
		t.Fatalf("missing input wrong: %+v", got.Inputs)
	}
	if !explainTestHas(got.WaitingReasons, "missing finished revision") || !explainTestHas(got.WaitingReasons, "in2@master") {
		t.Fatalf("missing waiting reasons: %v", got.WaitingReasons)
	}

	gpuQueued := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "gpuq",
			Transform: &client.Transform{Image: "alpine", ResourceRequests: &client.ResourceRequests{GPU: 3}},
			Input:     explainTestInput("in"),
			Placement: "gpu",
		},
		State: stateCrashed, Version: 1, Reason: "waiting for GPU host",
	}
	explainTestSavePipeline(t, d, gpuQueued)
	started := time.Now().UTC().Add(-30 * time.Second).Format(time.RFC3339Nano)
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-gpuq", Pipeline: "gpuq", State: stateQueued, Started: started,
		InputCommits: []string{c1.ID}, Input: explainTestInput("in"),
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("in", c1.ID)},
		Version: 1,
	})
	got, err = d.explainPipeline("gpuq")
	if err != nil {
		t.Fatalf("explain gpuq: %v", err)
	}
	if len(got.AvailableWorkers) != 0 || len(got.EligibleWorkers) != 0 {
		t.Fatalf("gpuq workers: eligible=%v available=%v", got.EligibleWorkers, got.AvailableWorkers)
	}
	if len(got.QueuedJobs) != 1 || got.QueuedJobs[0].ID != "j-gpuq" || got.OldestQueueAgeSeconds < 20 {
		t.Fatalf("gpuq queue wrong: %+v oldest=%v", got.QueuedJobs, got.OldestQueueAgeSeconds)
	}
	if !explainTestHas(got.WaitingReasons, "unavailable worker") || !explainTestHas(got.WaitingReasons, "3 free GPUs") {
		t.Fatalf("gpuq waiting reasons: %v", got.WaitingReasons)
	}

	if _, err := d.explainPipeline("nope"); err == nil {
		t.Fatal("missing pipeline should error")
	}
}

func TestExplainJobCases(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
	pl := &pipelineRec{
		Pipeline: client.Pipeline{Name: "p", Transform: &client.Transform{Image: "img:1"}, Input: explainTestInput("in")},
		State:    stateRunning, Version: 3,
	}
	explainTestSavePipeline(t, d, pl)

	digest := "sha256:deadbeef"
	nowT := time.Now().UTC()
	started := nowT.Add(-20 * time.Second).Format(time.RFC3339Nano)
	execStarted := nowT.Add(-15 * time.Second).Format(time.RFC3339Nano)
	finished := nowT.Add(-5 * time.Second).Format(time.RFC3339Nano)
	j := &jobRec{
		ID: "j-fail", Pipeline: "p", State: stateFailure, Reason: "datum d1 failed: exit 1",
		InputCommits: []string{c1.ID}, Input: explainTestInput("in"), InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("in", c1.ID)},
		Image:         "img:1", ImageDigest: &digest, Version: 3,
		Transform: &client.Transform{Image: "img:1"},
		Started:   started, ExecutionStarted: execStarted, Finished: finished,
		OutputCommit: "out-1", DatumIDs: []string{"d1"},
		DatumStates: map[string]string{"d1": stateFailed}, Failed: 1,
	}
	explainTestSaveJob(t, d, j)
	if err := d.saveDedup("p", map[string]datumState{
		"d1": {Outcome: stateFailed, Tries: 2, Reason: "exit 1"},
	}); err != nil {
		t.Fatalf("save dedup: %v", err)
	}
	lc, err := newLogCapture(d.logPath("j-fail"))
	if err != nil {
		t.Fatalf("create log capture: %v", err)
	}
	for i := range 40 {
		fmt.Fprintf(lc, "line-%02d %s\n", i, strings.Repeat("x", 180))
	}
	lc.Close()

	got, err := d.explainJob("j-fail")
	if err != nil {
		t.Fatalf("explain failed job: %v", err)
	}
	if got.Outcome != "failed" || got.State != stateFailure || !got.Terminal {
		t.Fatalf("failed outcome mismatch: %+v", got)
	}
	if got.PipelineVersion != 3 || got.PipelineVersionRef != "pipeline:p@3" {
		t.Fatalf("version fields wrong: %+v", got)
	}
	if len(got.InputBindings) != 1 || got.InputBindings[0].Commit != c1.ID || !got.InputBindings[0].CommitReady {
		t.Fatalf("input bindings wrong: %+v", got.InputBindings)
	}
	if got.Image != "img:1" || got.ImageDigest == nil || *got.ImageDigest != digest {
		t.Fatalf("image evidence wrong: image=%q digest=%v", got.Image, got.ImageDigest)
	}
	if got.Worker != "control-plane" || !got.WorkerKnown {
		t.Fatalf("local worker attribution wrong: %q known=%v", got.Worker, got.WorkerKnown)
	}
	if got.Attempts.DatumCount != 1 || got.Attempts.Failed != 1 || got.Attempts.MaxTries != 2 || got.Attempts.Retried != 1 {
		t.Fatalf("attempts wrong: %+v", got.Attempts)
	}
	if len(got.Attempts.FailedDatums) != 1 || got.Attempts.FailedDatums[0].Tries != 2 || got.Attempts.FailedDatums[0].Reason != "exit 1" {
		t.Fatalf("failed datum detail wrong: %+v", got.Attempts.FailedDatums)
	}
	if !got.Logs.Truncated || got.Logs.LineCount > explainMaxLogLines || len(got.Logs.Lines) > explainMaxLogLines || got.Logs.ByteCount > explainMaxLogBytes {
		t.Fatalf("log tail not bounded: %+v", got.Logs)
	}
	if len(got.Logs.Lines) == 0 || !strings.Contains(got.Logs.Lines[len(got.Logs.Lines)-1], "line-39") {
		t.Fatalf("log tail missing newest line: %v", got.Logs.Lines)
	}
	if got.Links.OutputCommit != "out-1" || got.Links.PipelineVersion != "pipeline:p@3" {
		t.Fatalf("links wrong: %+v", got.Links)
	}

	blocked := &jobRec{
		ID: "j-blocked", Pipeline: "p", State: stateQueued,
		Started: nowT.Format(time.RFC3339Nano), Input: explainTestInput("in"), InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("in", "")}, Version: 3,
	}
	explainTestSaveJob(t, d, blocked)
	got, err = d.explainJob("j-blocked")
	if err != nil {
		t.Fatalf("explain blocked job: %v", err)
	}
	if got.Outcome != "blocked" || got.Terminal {
		t.Fatalf("blocked outcome wrong: %+v", got)
	}
	if !explainTestHas(got.Blockers, "missing finished revision for input in") {
		t.Fatalf("blocked blockers: %v", got.Blockers)
	}

	// Outcome vocabulary: queued, running, succeeded.
	pq := &pipelineRec{
		Pipeline: client.Pipeline{Name: "pq", Transform: &client.Transform{Image: "img:1"}, Input: explainTestInput("in")},
		State:    stateRunning, Version: 1,
	}
	explainTestSavePipeline(t, d, pq)
	baseJob := func(id, state string) *jobRec {
		return &jobRec{
			ID: id, Pipeline: "pq", State: state, Started: nowT.Format(time.RFC3339Nano),
			InputCommits: []string{c1.ID}, Input: explainTestInput("in"), InputBindingVersion: 1,
			InputBindings: []inputBinding{explainTestBinding("in", c1.ID)}, Version: 1,
		}
	}
	for _, tc := range []struct{ id, state, outcome string }{
		{"j-q", stateQueued, "queued"},
		{"j-r", stateRunning, "running"},
		{"j-s", stateSuccess, "succeeded"},
	} {
		jr := baseJob(tc.id, tc.state)
		if tc.state == stateSuccess {
			jr.Finished = nowT.Format(time.RFC3339Nano)
		}
		if tc.state == stateRunning {
			jr.ExecutionStarted = nowT.Format(time.RFC3339Nano)
		}
		explainTestSaveJob(t, d, jr)
		res, err := d.explainJob(tc.id)
		if err != nil {
			t.Fatalf("explain %s: %v", tc.id, err)
		}
		if res.Outcome != tc.outcome {
			t.Fatalf("job %s outcome = %q, want %q (blockers=%v)", tc.id, res.Outcome, tc.outcome, res.Blockers)
		}
	}
	if _, err := d.explainJob("does-not-exist"); err == nil {
		t.Fatal("missing job should error")
	}
}

func TestExplainJobDatumResultsPreferImmutableRecord(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
	pl := &pipelineRec{
		Pipeline: client.Pipeline{Name: "p", Transform: &client.Transform{Image: "img:1"}, Input: explainTestInput("in")},
		State:    stateRunning, Version: 2,
	}
	explainTestSavePipeline(t, d, pl)
	finished := time.Now().UTC().Format(time.RFC3339Nano)
	j := &jobRec{
		ID: "j-datums", Pipeline: "p", State: stateFailure, Finished: finished,
		InputCommits: []string{c1.ID}, Input: explainTestInput("in"), InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("in", c1.ID)},
		Version:       2, OutputCommit: "out-orig",
		DatumIDs:    []string{"a.txt", "b.txt"},
		DatumStates: map[string]string{"a.txt": stateSuccess, "b.txt": stateFailed},
		DatumResults: map[string]datumState{
			"a.txt": {
				Hash: "in-a", Outcome: stateSuccess, OutputCommit: "out-orig",
				Files:           []fileRef{{Path: "a.txt", Hash: "blob-orig", Size: 4}},
				PipelineVersion: 2, SpecCommit: "spec-v2", TransformHash: "th", ImageDigest: "sha256:aa", ExecConfigHash: "cfg",
			},
			"b.txt": {Hash: "in-b", Outcome: stateFailed, Reason: "exit 1", Tries: 1},
		},
	}
	explainTestSaveJob(t, d, j)
	// A newer live dedup entry for the same datum must not leak into explain.
	if err := d.saveDedup("p", map[string]datumState{
		"a.txt": {Hash: "in-a", Outcome: stateSuccess, Files: []fileRef{{Path: "a.txt", Hash: "blob-newer", Size: 99}}},
	}); err != nil {
		t.Fatalf("save dedup: %v", err)
	}
	got, err := d.explainJob("j-datums")
	if err != nil {
		t.Fatalf("explain job: %v", err)
	}
	if len(got.DatumResults) != 2 {
		t.Fatalf("datum results = %+v, want 2", got.DatumResults)
	}
	if got.DatumResults[0].DatumID != "a.txt" || len(got.DatumResults[0].OutputFiles) != 1 ||
		got.DatumResults[0].OutputFiles[0].Hash != "blob-orig" ||
		got.DatumResults[0].OutputFiles[0].Size != 4 ||
		got.DatumResults[0].OutputCommit != "out-orig" ||
		got.DatumResults[0].ExecutionIdentity == nil || got.DatumResults[0].ExecutionIdentity.PipelineVersion != 2 {
		t.Fatalf("immutable datum result a = %+v", got.DatumResults[0])
	}
	if got.DatumResults[1].DatumID != "b.txt" || got.DatumResults[1].Outcome != stateFailed || got.DatumResults[1].Reason != "exit 1" {
		t.Fatalf("immutable datum result b = %+v", got.DatumResults[1])
	}
}

func TestExplainCommitCases(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "repo", "master", map[string]string{"a.txt": "one", "b.txt": "two"}, nil)
	c2 := explainTestCommit(t, d, "repo", "master", map[string]string{"a.txt": "one-changed", "c.txt": "three"}, []string{"src1"})
	if c2.ParentID != c1.ID {
		t.Fatalf("c2 parent = %s, want %s", c2.ParentID, c1.ID)
	}
	nowT := time.Now().UTC()
	key := publicationKey("repo", "master", c2.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: key, CommitID: c2.ID, Repo: "repo", Branch: "master", Notify: true,
		State: deliveryDelivered, CreatedAt: nowT.Format(time.RFC3339Nano), FinishedAt: nowT.Format(time.RFC3339Nano),
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: subscriberDelivered, Attempts: 1, JobID: "j-down"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-down", Pipeline: "p", State: stateSuccess, InputCommits: []string{c2.ID},
		Started: nowT.Format(time.RFC3339Nano), Finished: nowT.Format(time.RFC3339Nano),
	})

	got, err := d.explainCommit(c2.ID)
	if err != nil {
		t.Fatalf("explain finished commit: %v", err)
	}
	if got.Open || !got.Finished || got.Orphaned || got.Stale {
		t.Fatalf("finished flags wrong: %+v", got)
	}
	if got.Repo != "repo" || got.Branch != "master" || len(got.Branches) != 1 || got.Branches[0] != "master" {
		t.Fatalf("branch fields wrong: %+v", got)
	}
	if got.Parent != c1.ID || !got.ParentExists {
		t.Fatalf("parent wrong: %q exists=%v", got.Parent, got.ParentExists)
	}
	if got.Changes.Added != 1 || got.Changes.Modified != 1 || got.Changes.Deleted != 0 || got.Changes.Total != 2 {
		t.Fatalf("changes wrong: %+v", got.Changes)
	}
	if got.Publication.Status != "delivered" || got.Publication.Pending || got.Publication.Stuck {
		t.Fatalf("publication wrong: %+v", got.Publication)
	}
	if len(got.Deliveries) != 1 || got.Deliveries[0].State != deliveryDelivered || len(got.Deliveries[0].Subscribers) != 1 {
		t.Fatalf("deliveries wrong: %+v", got.Deliveries)
	}
	if got.DownstreamJobCount != 1 || len(got.DownstreamJobs) != 1 || got.DownstreamJobs[0].ID != "j-down" {
		t.Fatalf("downstream jobs wrong: %+v", got.DownstreamJobs)
	}
	if got.ProvenanceCount != 1 || len(got.Provenance) != 1 || got.Provenance[0] != "src1" {
		t.Fatalf("provenance wrong: %+v", got.Provenance)
	}

	// Open stale commit.
	oc, err := d.store.StartCommit("repo", "master", "still open")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.OverwriteFile(oc.ID, "d.txt", []byte("four")); err != nil {
		t.Fatal(err)
	}
	rec, err := d.store.LoadCommit("repo", oc.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.CreatedAt = nowT.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	if err := d.store.SaveCommit(rec); err != nil {
		t.Fatal(err)
	}
	got, err = d.explainCommit(oc.ID)
	if err != nil {
		t.Fatalf("explain open commit: %v", err)
	}
	if !got.Open || got.Finished || !got.Stale {
		t.Fatalf("open/stale flags wrong: %+v", got)
	}
	if !explainTestHas(got.StaleReasons, "open commit is older than") {
		t.Fatalf("open stale reasons: %v", got.StaleReasons)
	}
	if !explainTestHas(got.Warnings, "commit is open") {
		t.Fatalf("open warnings: %v", got.Warnings)
	}
	if got.Changes.Added != 1 || len(got.Changes.Files) != 1 || got.Changes.Files[0].Path != "d.txt" {
		t.Fatalf("open commit changes wrong: %+v", got.Changes)
	}

	// Orphan finished commit with a stuck pending delivery.
	orphan := explainTestCommit(t, d, "repo", "master", map[string]string{"e.txt": "five"}, nil)
	if err := d.store.SetHead("repo", "master", c2.ID); err != nil {
		t.Fatal(err)
	}
	old := nowT.Add(-30 * time.Minute).Format(time.RFC3339Nano)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: publicationKey("repo", "master", orphan.ID), CommitID: orphan.ID,
		Repo: "repo", Branch: "master", Notify: true, State: deliveryPending,
		CreatedAt: old,
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: subscriberFailed, Attempts: 2, LastError: "persist job failed"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	got, err = d.explainCommit(orphan.ID)
	if err != nil {
		t.Fatalf("explain orphan commit: %v", err)
	}
	if !got.Orphaned || len(got.Branches) != 0 {
		t.Fatalf("orphan not called out: orphaned=%v branches=%v", got.Orphaned, got.Branches)
	}
	if !explainTestHas(got.Warnings, "orphaned") {
		t.Fatalf("orphan warning missing: %v", got.Warnings)
	}
	if got.Publication.Status != "stuck" || !got.Publication.Stuck || !got.Publication.Pending {
		t.Fatalf("stuck delivery not reported: %+v", got.Publication)
	}
	if len(got.Publication.SubscriberFailures) != 1 || !strings.Contains(got.Publication.SubscriberFailures[0], "persist job failed") {
		t.Fatalf("subscriber failures wrong: %v", got.Publication.SubscriberFailures)
	}
	if !got.Stale || !explainTestHas(got.StaleReasons, "delivery on branch master") {
		t.Fatalf("stale delivery reasons wrong: stale=%v reasons=%v", got.Stale, got.StaleReasons)
	}
	if len(got.Deliveries) == 0 || !got.Deliveries[0].Stuck {
		t.Fatalf("delivery not marked stuck: %+v", got.Deliveries)
	}

	// Bounded file-change summary.
	files := map[string]string{}
	for i := range describeChangeCount() {
		files[fmt.Sprintf("f-%02d.txt", i)] = "data"
	}
	big := explainTestCommit(t, d, "repo2", "master", files, nil)
	got, err = d.explainCommit(big.ID)
	if err != nil {
		t.Fatalf("explain big commit: %v", err)
	}
	if got.Changes.Total != 60 || !got.Changes.Truncated || len(got.Changes.Files) != explainMaxFileChanges {
		t.Fatalf("bounded changes wrong: total=%d truncated=%v listed=%d", got.Changes.Total, got.Changes.Truncated, len(got.Changes.Files))
	}
	if _, err := d.explainCommit("missing"); err == nil {
		t.Fatal("missing commit should error")
	}
}

func describeChangeCount() int { return explainMaxFileChanges + 10 }

func TestExplainWorkerCases(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
	pl := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "gp",
			Transform: &client.Transform{Image: "alpine", ResourceRequests: &client.ResourceRequests{GPU: 1}},
			Input:     explainTestInput("in"),
			Placement: "gpu",
		},
		State: stateRunning, Version: 1,
	}
	explainTestSavePipeline(t, d, pl)

	d.hosts.register("w1", "10.0.0.1:9000", []string{"gpu"}, []GpuInfo{
		{Index: 0, Name: "A100", MemoryMiB: 40960},
		{Index: 1, Name: "A100", MemoryMiB: 40960},
	})
	if _, _, ok := d.hosts.pickAndReserve("gpu", 1); !ok {
		t.Fatal("could not reserve one GPU for running job fixture")
	}
	d.reg = peer.NewRegistry(t.TempDir(), "daemon")
	d.reg.MergeSync("w1", "127.0.0.1:4242", "24.0", "worker", "0.3.11")
	nowT := time.Now().UTC()
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-run", Pipeline: "gp", State: stateRunning,
		Started:      nowT.Add(-5 * time.Second).Format(time.RFC3339Nano),
		InputCommits: []string{c1.ID}, Input: explainTestInput("in"), InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("in", c1.ID)}, Version: 1,
	})
	d.running["j-run"] = &runningJob{pipeline: "gp", jx: &jobExec{host: &execHost{Name: "w1"}, gpus: []int{0}}}
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-queued", Pipeline: "gp", State: stateQueued,
		Started:      nowT.Add(-2 * time.Second).Format(time.RFC3339Nano),
		InputCommits: []string{c1.ID}, Input: explainTestInput("in"), InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("in", c1.ID)}, Version: 1,
	})
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-failed", Pipeline: "gp", State: stateFailure, Reason: "datum d failed: exit 2",
		Started:  nowT.Add(-10 * time.Second).Format(time.RFC3339Nano),
		Finished: nowT.Add(-9 * time.Second).Format(time.RFC3339Nano), Version: 1,
	})

	got, err := d.explainWorker("w1")
	if err != nil {
		t.Fatalf("explain healthy worker: %v", err)
	}
	if !got.Found || got.State != "healthy" {
		t.Fatalf("healthy worker state wrong: %+v", got)
	}
	if got.Version != "0.3.11" || got.DockerVersion != "24.0" {
		t.Fatalf("worker version wrong: %q %q", got.Version, got.DockerVersion)
	}
	if !containsString(got.Labels, "gpu") {
		t.Fatalf("worker labels wrong: %v", got.Labels)
	}
	if got.Capacity.GPUs != 2 || got.Capacity.FreeGPUs != 1 || got.Capacity.GPUMemoryMiB != 81920 {
		t.Fatalf("worker GPU capacity wrong: %+v", got.Capacity)
	}
	if len(got.RunningJobs) != 1 || got.RunningJobs[0].ID != "j-run" || len(got.RunningJobs[0].GPUs) != 1 {
		t.Fatalf("running jobs wrong: %+v", got.RunningJobs)
	}
	if len(got.QueuedJobs) != 1 || got.QueuedJobs[0].ID != "j-queued" || !got.QueuedJobs[0].Schedulable || len(got.QueuedJobs[0].Reasons) != 0 {
		t.Fatalf("queued jobs wrong: %+v", got.QueuedJobs)
	}
	if len(got.RecentFailures) != 1 || got.RecentFailures[0].JobID != "j-failed" {
		t.Fatalf("recent failures wrong: %+v", got.RecentFailures)
	}

	// Stale worker: heartbeat older than TTL.
	d.hosts.register("w2", "10.0.0.2:9000", []string{"gpu"}, []GpuInfo{{Index: 0, Name: "A100", MemoryMiB: 1024}})
	d.hosts.mu.Lock()
	d.hosts.hosts["w2"].Seen = time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
	d.hosts.mu.Unlock()
	got, err = d.explainWorker("w2")
	if err != nil {
		t.Fatalf("explain stale worker: %v", err)
	}
	if !got.Found || got.State != "stale" || got.HeartbeatAgeSeconds < 60 {
		t.Fatalf("stale worker wrong: %+v", got)
	}
	if !explainTestHas(got.WaitingReasons, "heartbeat is stale") {
		t.Fatalf("stale waiting reasons: %v", got.WaitingReasons)
	}
	if len(got.QueuedJobs) == 0 || got.QueuedJobs[0].Schedulable || !explainTestHas(got.QueuedJobs[0].Reasons, "heartbeat is stale") {
		t.Fatalf("stale queued reasons wrong: %+v", got.QueuedJobs)
	}

	// Unavailable worker: no registration at all.
	got, err = d.explainWorker("ghost")
	if err != nil {
		t.Fatalf("explain unavailable worker: %v", err)
	}
	if got.Found || got.State != "unavailable" {
		t.Fatalf("unavailable worker wrong: %+v", got)
	}
	if !explainTestHas(got.WaitingReasons, "not registered") {
		t.Fatalf("unavailable waiting reasons: %v", got.WaitingReasons)
	}

	// Worker with no GPU capacity cannot satisfy a GPU job.
	d.hosts.register("w3", "10.0.0.3:9000", []string{"gpu"}, nil)
	got, err = d.explainWorker("w3")
	if err != nil {
		t.Fatalf("explain no-capacity worker: %v", err)
	}
	if got.State != "healthy" || got.Capacity.GPUs != 0 || got.Capacity.FreeGPUs != 0 {
		t.Fatalf("no-capacity worker wrong: %+v", got)
	}
	if len(got.QueuedJobs) == 0 || got.QueuedJobs[0].Schedulable || !explainTestHas(got.QueuedJobs[0].Reasons, "requires 1 GPUs; worker advertises 0") {
		t.Fatalf("no-capacity queued reasons wrong: %+v", got.QueuedJobs)
	}

	// Worker with wrong labels cannot satisfy placement.
	d.hosts.register("w4", "10.0.0.4:9000", nil, []GpuInfo{{Index: 0, Name: "A100", MemoryMiB: 1024}})
	got, err = d.explainWorker("w4")
	if err != nil {
		t.Fatalf("explain wrong-label worker: %v", err)
	}
	if len(got.QueuedJobs) == 0 || got.QueuedJobs[0].Schedulable || !explainTestHas(got.QueuedJobs[0].Reasons, "requires placement label \"gpu\"") {
		t.Fatalf("wrong-label queued reasons wrong: %+v", got.QueuedJobs)
	}
}

func TestExplainLargeFleetHostCaps(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
	pl := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "gp",
			Transform: &client.Transform{Image: "alpine", ResourceRequests: &client.ResourceRequests{GPU: 1}},
			Input:     explainTestInput("in"),
			Placement: "gpu",
		},
		State: stateRunning, Version: 1,
	}
	explainTestSavePipeline(t, d, pl)
	explainTestSaveJob(t, d, &jobRec{
		ID: "j-queued", Pipeline: "gp", State: stateQueued,
		Started:      time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano),
		InputCommits: []string{c1.ID}, Input: explainTestInput("in"),
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("in", c1.ID)},
		Version: 1,
	})
	// Fill the display cap with hosts that cannot satisfy the placement, then
	// register the only eligible worker beyond the cap.
	for i := range explainMaxHosts {
		name := fmt.Sprintf("a%03d", i)
		d.hosts.register(name, fmt.Sprintf("10.0.0.%d:9000", i+1), []string{"other"}, nil)
	}
	const eligible = "z-gpu"
	d.hosts.register(eligible, "10.0.1.1:9000", []string{"gpu"}, []GpuInfo{
		{Index: 0, Name: "A100", MemoryMiB: 1024},
	})

	var firstWorkers []client.ExplainWorkerEval
	var firstEligible, firstAvailable, firstReasons []string
	for run := 0; run < 25; run++ {
		got, err := d.explainPipeline("gp")
		if err != nil {
			t.Fatalf("explain pipeline run %d: %v", run, err)
		}
		if len(got.Workers) != explainMaxHosts {
			t.Fatalf("run %d workers len = %d, want %d", run, len(got.Workers), explainMaxHosts)
		}
		for i := 1; i < len(got.Workers); i++ {
			if got.Workers[i-1].Name >= got.Workers[i].Name {
				t.Fatalf("run %d workers not sorted: %q >= %q", run, got.Workers[i-1].Name, got.Workers[i].Name)
			}
		}
		if len(got.EligibleWorkers) != 1 || got.EligibleWorkers[0] != eligible ||
			len(got.AvailableWorkers) != 1 || got.AvailableWorkers[0] != eligible {
			t.Fatalf("run %d eligible=%v available=%v, want [%s]", run, got.EligibleWorkers, got.AvailableWorkers, eligible)
		}
		if explainTestHas(got.WaitingReasons, "unavailable worker") {
			t.Fatalf("run %d reported unavailable worker: %v", run, got.WaitingReasons)
		}
		if len(got.QueuedJobs) != 1 || len(got.QueuedJobs[0].Blockers) != 0 {
			t.Fatalf("run %d queued jobs = %+v", run, got.QueuedJobs)
		}
		if run == 0 {
			firstWorkers = got.Workers
			firstEligible = got.EligibleWorkers
			firstAvailable = got.AvailableWorkers
			firstReasons = got.WaitingReasons
			continue
		}
		if !reflect.DeepEqual(got.Workers, firstWorkers) ||
			!reflect.DeepEqual(got.EligibleWorkers, firstEligible) ||
			!reflect.DeepEqual(got.AvailableWorkers, firstAvailable) ||
			!reflect.DeepEqual(got.WaitingReasons, firstReasons) {
			t.Fatalf("run %d pipeline explain changed:\nworkers=%+v\neligible=%v available=%v reasons=%v",
				run, got.Workers, got.EligibleWorkers, got.AvailableWorkers, got.WaitingReasons)
		}
	}

	job, err := d.explainJob("j-queued")
	if err != nil {
		t.Fatalf("explain job: %v", err)
	}
	if job.Outcome != "queued" || len(job.Blockers) != 0 {
		t.Fatalf("queued job outcome=%q blockers=%v", job.Outcome, job.Blockers)
	}

	var firstWorker client.ExplainWorker
	for run := 0; run < 25; run++ {
		got, err := d.explainWorker(eligible)
		if err != nil {
			t.Fatalf("explain worker run %d: %v", run, err)
		}
		if !got.Found || got.State != "healthy" {
			t.Fatalf("run %d eligible worker = %+v", run, got)
		}
		if len(got.Labels) != 1 || got.Labels[0] != "gpu" || got.Capacity.GPUs != 1 {
			t.Fatalf("run %d eligible worker capacity = %+v", run, got)
		}
		got.HeartbeatAgeSeconds = 0
		for i := range got.QueuedJobs {
			got.QueuedJobs[i].QueueAgeSeconds = 0
		}
		if run == 0 {
			firstWorker = got
			continue
		}
		if !reflect.DeepEqual(got, firstWorker) {
			t.Fatalf("run %d worker explain changed:\nfirst=%+v\ngot=%+v", run, firstWorker, got)
		}
	}
}

func TestExplainAdministrativeHostExclusions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		disabled   bool
		drained    bool
		evalReason string
		queueCause string
	}{
		{name: "healthy"},
		{name: "disabled", disabled: true, evalReason: "administrative disable", queueCause: "worker is administratively disabled"},
		{name: "drained", drained: true, evalReason: "administrative drain", queueCause: "worker is administratively drained"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newExplainTestDaemon(t)
			c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
			pl := &pipelineRec{
				Pipeline: client.Pipeline{
					Name:      "gp",
					Transform: &client.Transform{Image: "alpine", ResourceRequests: &client.ResourceRequests{GPU: 1}},
					Input:     explainTestInput("in"),
					Placement: "gpu",
					// GPU demand is parallelism * gpu-per-datum; a stale
					// duplicate calculation must not report 1 here.
					Parallelism: &client.Parallelism{Constant: 2},
				},
				State: stateRunning, Version: 1,
			}
			explainTestSavePipeline(t, d, pl)
			explainTestSaveJob(t, d, &jobRec{
				ID: "j-queued", Pipeline: "gp", State: stateQueued,
				Started:      time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano),
				InputCommits: []string{c1.ID}, Input: explainTestInput("in"),
				InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("in", c1.ID)},
				Version: 1,
			})
			d.hosts.register("w1", "10.0.0.1:9000", []string{"gpu"}, []GpuInfo{
				{Index: 0, Name: "A100", MemoryMiB: 40960},
				{Index: 1, Name: "A100", MemoryMiB: 40960},
			})
			d.hosts.mu.Lock()
			if tc.disabled {
				d.hosts.hosts["w1"].Disabled = true
			}
			if tc.drained {
				// A drain mark alone must exclude the host even before the
				// registry mirrors it onto the host record.
				d.hosts.drains["w1"] = &workerDrainState{Host: "w1"}
			}
			d.hosts.mu.Unlock()

			snap := findHostSnapshot(d.snapshotHosts(), "w1")
			if snap == nil || snap.Disabled != tc.disabled || snap.Drained != tc.drained {
				t.Fatalf("snapshot control state wrong: %+v", snap)
			}

			pipeExplained, err := d.explainPipeline("gp")
			if err != nil {
				t.Fatalf("explain pipeline: %v", err)
			}
			if pipeExplained.Placement.GPUPerDatum != 1 || pipeExplained.Placement.GPURequest != 2 {
				t.Fatalf("pipeline GPU placement wrong: %+v", pipeExplained.Placement)
			}
			if len(pipeExplained.Workers) != 1 {
				t.Fatalf("pipeline workers = %+v", pipeExplained.Workers)
			}
			ev := pipeExplained.Workers[0]
			if ev.State != "healthy" || ev.Disabled != tc.disabled || ev.Drained != tc.drained {
				t.Fatalf("pipeline worker control state wrong: %+v", ev)
			}
			if tc.evalReason == "" {
				if !ev.Eligible || !ev.Available || ev.Reason != "" ||
					len(pipeExplained.EligibleWorkers) != 1 || pipeExplained.EligibleWorkers[0] != "w1" ||
					len(pipeExplained.AvailableWorkers) != 1 || pipeExplained.AvailableWorkers[0] != "w1" {
					t.Fatalf("healthy pipeline worker not available: %+v workers=%+v eligible=%v available=%v",
						ev, pipeExplained.Workers, pipeExplained.EligibleWorkers, pipeExplained.AvailableWorkers)
				}
				if explainTestHas(pipeExplained.WaitingReasons, "unavailable worker") {
					t.Fatalf("healthy pipeline reported unavailable worker: %v", pipeExplained.WaitingReasons)
				}
			} else {
				if ev.Eligible || ev.Available || ev.Reason != tc.evalReason ||
					len(pipeExplained.EligibleWorkers) != 0 || len(pipeExplained.AvailableWorkers) != 0 {
					t.Fatalf("excluded pipeline worker wrong: %+v eligible=%v available=%v",
						ev, pipeExplained.EligibleWorkers, pipeExplained.AvailableWorkers)
				}
				if !explainTestHas(pipeExplained.WaitingReasons, "unavailable worker") ||
					!explainTestHas(pipeExplained.WaitingReasons, "2 free GPUs") {
					t.Fatalf("excluded pipeline waiting reasons = %v", pipeExplained.WaitingReasons)
				}
			}

			jobExplained, err := d.explainJob("j-queued")
			if err != nil {
				t.Fatalf("explain job: %v", err)
			}
			if tc.evalReason == "" {
				if jobExplained.Outcome != "queued" || len(jobExplained.Blockers) != 0 {
					t.Fatalf("healthy job explanation wrong: outcome=%q blockers=%v",
						jobExplained.Outcome, jobExplained.Blockers)
				}
			} else if jobExplained.Outcome != "blocked" || !explainTestHas(jobExplained.Blockers, "unavailable worker") {
				t.Fatalf("excluded job explanation wrong: outcome=%q blockers=%v",
					jobExplained.Outcome, jobExplained.Blockers)
			}

			workerExplained, err := d.explainWorker("w1")
			if err != nil {
				t.Fatalf("explain worker: %v", err)
			}
			if !workerExplained.Found || workerExplained.State != "healthy" ||
				workerExplained.Disabled != tc.disabled || workerExplained.Drained != tc.drained {
				t.Fatalf("worker control state wrong: %+v", workerExplained)
			}
			if len(workerExplained.QueuedJobs) != 1 {
				t.Fatalf("worker queued jobs = %+v", workerExplained.QueuedJobs)
			}
			qj := workerExplained.QueuedJobs[0]
			if tc.queueCause == "" {
				if !qj.Schedulable || len(qj.Reasons) != 0 ||
					explainTestHas(workerExplained.WaitingReasons, "administratively") {
					t.Fatalf("healthy worker queued job wrong: %+v waiting=%v", qj, workerExplained.WaitingReasons)
				}
			} else if qj.Schedulable || len(qj.Reasons) != 1 || qj.Reasons[0] != tc.queueCause ||
				!explainTestHas(workerExplained.WaitingReasons, tc.queueCause) {
				t.Fatalf("excluded worker queued job wrong: %+v waiting=%v", qj, workerExplained.WaitingReasons)
			}
		})
	}
}

func TestExplainJSONEndpointStable(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := explainTestCommit(t, d, "in", "master", map[string]string{"a.txt": "one"}, nil)
	pl := &pipelineRec{
		Pipeline: client.Pipeline{Name: "p", Transform: &client.Transform{Image: "alpine"}, Input: explainTestInput("in")},
		State:    stateRunning, Version: 1,
	}
	explainTestSavePipeline(t, d, pl)
	explainTestSaveJob(t, d, &jobRec{
		ID: "j1", Pipeline: "p", State: stateSuccess, Started: now(),
		Finished: now(), InputCommits: []string{c1.ID}, Input: explainTestInput("in"),
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("in", c1.ID)}, Version: 1,
	})
	d.hosts.register("w1", "10.0.0.1:9000", []string{"gpu"}, []GpuInfo{{Index: 0, Name: "A100"}})

	mux := http.NewServeMux()
	d.registerExplainRoutes(mux)
	getJSON := func(path string, wantCode int) map[string]any {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != wantCode {
			t.Fatalf("GET %s: status %d, want %d: %s", path, rr.Code, wantCode, rr.Body.String())
		}
		if wantCode != 200 {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
			t.Fatalf("GET %s: invalid JSON: %v", path, err)
		}
		return m
	}
	hasKeys := func(name string, m map[string]any, keys ...string) {
		t.Helper()
		for _, k := range keys {
			if _, ok := m[k]; !ok {
				t.Fatalf("%s JSON missing stable key %q: %v", name, k, m)
			}
		}
	}
	p := getJSON("/api/v1/explain/pipeline/p", 200)
	hasKeys("pipeline", p, "name", "state", "reason", "stopped", "version", "versionRef", "specCommit",
		"lastSuccessAt", "ready", "inputs", "placement", "workers", "eligibleWorkers", "availableWorkers",
		"queuedJobs", "runningJobs", "oldestQueueAgeSeconds", "waitingReasons", "scanTruncated")
	j := getJSON("/api/v1/explain/job/j1", 200)
	hasKeys("job", j, "id", "pipeline", "pipelineVersion", "pipelineVersionRef", "state", "outcome", "reason",
		"image", "imageDigest", "worker", "workerKnown", "gpus", "started", "executionStarted", "finished",
		"queueAgeSeconds", "runDurationSeconds", "inputBindingVersion", "inputBindings", "inputCommits",
		"outputCommit", "statsCommit", "manual", "terminal", "blockers", "dependencies", "attempts",
		"progress", "logs", "links")
	c := getJSON("/api/v1/explain/commit/"+c1.ID, 200)
	hasKeys("commit", c, "id", "repo", "branch", "branches", "parent", "parentExists", "description",
		"createdAt", "ageSeconds", "open", "finished", "empty", "changes", "publication", "deliveries",
		"downstreamJobs", "downstreamJobCount", "downstreamJobsTruncated", "producerJob", "provenance",
		"provenanceCount", "provenanceTruncated", "orphaned", "stale", "staleReasons", "warnings", "scanTruncated")
	w := getJSON("/api/v1/explain/worker/w1", 200)
	hasKeys("worker", w, "name", "found", "state", "address", "heartbeat", "heartbeatAgeSeconds", "version",
		"dockerVersion", "labels", "capacity", "runningJobs", "queuedJobs", "queuedJobsTruncated",
		"recentFailures", "failuresTruncated", "waitingReasons", "scanTruncated")
	ghost := getJSON("/api/v1/explain/worker/ghost", 200)
	if ghost["state"] != "unavailable" {
		t.Fatalf("ghost worker state = %v", ghost["state"])
	}
	getJSON("/api/v1/explain/pipeline/nope", 404)
	getJSON("/api/v1/explain/job/nope", 404)
	getJSON("/api/v1/explain/commit/nope", 404)
}

// TestScanJobRecsBoundedPrioritizesRelevantJobs proves that bounded explain
// scans over more than the 2,000-job cap still include active jobs and exact
// commit producers, order deterministically, leave durable state read-only,
// and report truncation honestly at the cap boundary.
func TestScanJobRecsBoundedPrioritizesRelevantJobs(t *testing.T) {
	d := newExplainTestDaemon(t)
	writeJob := func(rec *jobRec) {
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
	}
	writeJob(&jobRec{ID: "z-active-a", Pipeline: "gp", State: stateQueued,
		Started: "2027-01-01T00:00:02Z", Version: 1})
	writeJob(&jobRec{ID: "z-active-b", Pipeline: "gp", State: stateRunning,
		Started: "2027-01-01T00:00:03Z", Version: 1})
	writeJob(&jobRec{ID: "z-producer", Pipeline: "gp", State: stateSuccess,
		OutputCommit: "target-commit", Started: "2020-01-01T00:00:00Z",
		Finished: "2020-01-01T00:00:01Z", Version: 1})

	const fillerCount = explainMaxJobScan + 5
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range fillerCount {
		id := fmt.Sprintf("a-%04d", i)
		started := base.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
		writeJob(&jobRec{ID: id, Pipeline: "other", State: stateSuccess,
			Started: started, Finished: started, Version: 1})
	}

	indexPath := d.jobIndex().Path()
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("fresh explain daemon unexpectedly has a job index: %v", err)
	}

	// Without a durable index the fallback must still select by priority
	// deterministically and must not create durable state.
	first, truncated := d.scanJobRecsBounded("target-commit")
	if !truncated {
		t.Fatal("scan over >2000 jobs reported truncated=false")
	}
	if len(first) != explainMaxJobScan {
		t.Fatalf("bounded scan returned %d records, want %d", len(first), explainMaxJobScan)
	}
	wantPrefix := []string{"z-active-b", "z-active-a", "z-producer"}
	for i, want := range wantPrefix {
		if first[i].ID != want {
			t.Fatalf("fallback scan[%d] = %q, want %q; order=%v", i, first[i].ID, want, first[:3])
		}
	}
	firstIDs := make([]string, len(first))
	for i := range first {
		firstIDs[i] = first[i].ID
	}
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("read-only fallback scan created job index: %v", err)
	}
	second, truncatedAgain := d.scanJobRecsBounded("target-commit")
	if !truncatedAgain || second[0].ID != first[0].ID || second[len(second)-1].ID != first[len(first)-1].ID {
		t.Fatal("fallback scan ordering is not deterministic")
	}
	for i := range second {
		if second[i].ID != firstIDs[i] {
			t.Fatalf("fallback scan order differs at %d: \nfirst=%v\nsecond=%v", i, firstIDs, second)
		}
	}

	// Build the durable index and prove the indexed path selects the same
	// priority order without rewriting the index.
	if err := d.jobIndex().Ensure(); err != nil {
		t.Fatalf("build job index: %v", err)
	}
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	indexed, indexedTruncated := d.scanJobRecsBounded("target-commit")
	if !indexedTruncated {
		t.Fatal("indexed scan over >2000 jobs reported truncated=false")
	}
	if len(indexed) != explainMaxJobScan {
		t.Fatalf("indexed scan returned %d records, want %d", len(indexed), explainMaxJobScan)
	}
	for i := range indexed {
		if indexed[i].ID != firstIDs[i] {
			t.Fatalf("indexed scan order differs at %d: got %q want %q", i, indexed[i].ID, firstIDs[i])
		}
	}
	d.scanJobRecsBounded("target-commit")
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(indexBefore) != string(indexAfter) {
		t.Fatal("read-only bounded scan rewrote the durable job index")
	}

	// Exact output-commit lookup must still resolve the priority producer
	// when the commit id is not a job id and history exceeds the cap.
	out, err := d.explainJob("target-commit")
	if err != nil {
		t.Fatalf("explain job by output commit: %v", err)
	}
	if out.ID != "z-producer" {
		t.Fatalf("explain job by output commit resolved %q, want z-producer", out.ID)
	}

	// Removing just enough jobs to reach the cap must clear truncation
	// honestly; the changed directory also forces the stale-index fallback.
	for i := fillerCount - 8; i < fillerCount; i++ {
		if err := os.RemoveAll(d.jobDir(fmt.Sprintf("a-%04d", i))); err != nil {
			t.Fatal(err)
		}
	}
	atCap, atCapTruncated := d.scanJobRecsBounded("target-commit")
	if atCapTruncated {
		t.Fatal("scan at exactly the cap reported truncated=true")
	}
	if len(atCap) != explainMaxJobScan {
		t.Fatalf("scan at cap returned %d records, want %d", len(atCap), explainMaxJobScan)
	}
	for i, want := range wantPrefix {
		if atCap[i].ID != want {
			t.Fatalf("at-cap scan[%d] = %q, want %q", i, atCap[i].ID, want)
		}
	}
}

// TestScanJobRecsBoundedDirectoryFallbackBudgetAndCorruptIndex pins the
// read-only directory fallback when no usable job index exists: a corrupt
// durable index falls back without being rewritten, and an exhausted scan
// budget reports the scan as incomplete instead of silently returning a
// complete empty selection. Neither path creates or mutates durable state.
func TestScanJobRecsBoundedDirectoryFallbackBudgetAndCorruptIndex(t *testing.T) {
	writeJob := func(t *testing.T, d *daemon, rec *jobRec) {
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
	}

	t.Run("missing index", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		writeJob(t, d, &jobRec{ID: "j-history", Pipeline: "p", State: stateSuccess,
			Started: "2026-01-01T00:00:00Z", Version: 1})
		writeJob(t, d, &jobRec{ID: "j-active", Pipeline: "p", State: stateQueued,
			Started: "2025-01-01T00:00:00Z", Version: 1})
		writeJob(t, d, &jobRec{ID: "j-producer", Pipeline: "p", State: stateSuccess,
			OutputCommit: "out-1", Started: "2024-01-01T00:00:00Z", Version: 1})
		got, truncated := d.scanJobRecsBounded("out-1")
		if truncated {
			t.Fatal("small complete fallback scan reported truncation")
		}
		want := []string{"j-active", "j-producer", "j-history"}
		if len(got) != len(want) {
			t.Fatalf("fallback returned %d jobs, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i].ID != want[i] {
				t.Fatalf("fallback order[%d] = %q, want %q", i, got[i].ID, want[i])
			}
		}
		if _, err := os.Stat(d.jobIndex().Path()); !os.IsNotExist(err) {
			t.Fatalf("fallback created durable job index: %v", err)
		}
	})

	t.Run("corrupt index", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		writeJob(t, d, &jobRec{ID: "j-history", Pipeline: "p", State: stateSuccess,
			Started: "2026-01-01T00:00:00Z", Version: 1})
		writeJob(t, d, &jobRec{ID: "j-active", Pipeline: "p", State: stateRunning,
			Started: "2025-01-01T00:00:00Z", Version: 1})
		indexPath := d.jobIndex().Path()
		if err := os.MkdirAll(filepath.Dir(indexPath), 0o755); err != nil {
			t.Fatal(err)
		}
		const corrupt = "not a job index\n"
		if err := os.WriteFile(indexPath, []byte(corrupt), 0o644); err != nil {
			t.Fatal(err)
		}
		got, truncated := d.scanJobRecsBounded()
		if truncated || len(got) != 2 || got[0].ID != "j-active" || got[1].ID != "j-history" {
			t.Fatalf("corrupt-index fallback = %v truncated=%v", got, truncated)
		}
		after, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != corrupt {
			t.Fatalf("fallback rewrote corrupt index: %q", after)
		}
		entries, err := os.ReadDir(filepath.Dir(indexPath))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "jobs.jsonl" {
			t.Fatalf("fallback left durable index artifacts: %v", entries)
		}
	})

	t.Run("exhausted budget", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		writeJob(t, d, &jobRec{ID: "j-active", Pipeline: "p", State: stateQueued,
			Started: "2025-01-01T00:00:00Z", Version: 1})
		old := explainDirectoryScanBudget
		explainDirectoryScanBudget = -time.Second
		defer func() { explainDirectoryScanBudget = old }()
		got, truncated := d.scanJobRecsBounded()
		if !truncated {
			t.Fatalf("budget-exhausted scan = %v truncated=%v, want explicit incomplete", got, truncated)
		}
		if _, err := os.Stat(d.jobIndex().Path()); !os.IsNotExist(err) {
			t.Fatalf("budget-exhausted fallback created durable job index: %v", err)
		}
	})
}
