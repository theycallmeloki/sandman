package main

// Scaling pins for the scheduler's indexes:
//
//   - output-commit → producing job is an index lookup, rebuilt from durable
//     records at startup and maintained on save/delete, with duplicate
//     producers resolved deterministically.
//   - repo/branch → subscribing pipelines is an index, rebuilt at startup and
//     maintained through create/update/stop/start/delete, so dispatch walks
//     subscribers only — not the pipeline fleet and not historical job
//     records.
//
// The scale test deliberately plants 100k durable historical job records
// and asserts dispatch neither scans them (the diagnostic listing counter
// stays put) nor slows down.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func commitIndexScalingRevision(t *testing.T, st *store.Store, repo, branch, name, content string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start %s@%s commit: %v", repo, branch, err)
	}
	if err := st.OverwriteFile(cm.ID, name, []byte(content)); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish %s@%s commit: %v", repo, branch, err)
	}
	return fin
}

func cleanupIndexScalingJobs(t *testing.T, d *daemon) {
	t.Helper()
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	for _, id := range ids {
		if _, err := d.cancelJobNoWait(id); err != nil {
			t.Logf("cancel job %s: %v", id, err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for d.countRunningJobs() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// TestIndexScalingOutputCommitIndexRebuildAndInvalidation pins the output-commit
// index contract: duplicate producers resolve to the smallest job id,
// a fresh daemon resolves nothing until it rebuilds, an output-commit
// correction moves the job's key, and deleteJob releases the producer.
func TestIndexScalingOutputCommitIndexRebuildAndInvalidation(t *testing.T) {
	state := t.TempDir()
	st := store.New(filepath.Join(state, "store"))
	d1 := &daemon{state: state, store: st}

	save := func(rec *jobRec) {
		t.Helper()
		// These synthetic terminal records exercise the output-commit index,
		// not assessment persistence; keep their later output corrections
		// independent of immutable assessment identity checks.
		rec.AssessmentDeferred = true
		if err := d1.saveJob(rec); err != nil {
			t.Fatalf("save job %s: %v", rec.ID, err)
		}
	}
	save(&jobRec{ID: "job-b", Pipeline: "p", State: stateSuccess, OutputCommit: "out-1", Started: now(), Finished: now()})
	save(&jobRec{ID: "job-a", Pipeline: "p", State: stateSuccess, OutputCommit: "out-1", Started: now(), Finished: now()})
	save(&jobRec{ID: "job-c", Pipeline: "p", State: stateSuccess, OutputCommit: "out-2", Started: now(), Finished: now()})
	save(&jobRec{ID: "job-z", Pipeline: "p", State: stateSuccess, OutputCommit: "out-3", Started: now(), Finished: now()})
	save(&jobRec{ID: "job-m", Pipeline: "p", State: stateSuccess, OutputCommit: "out-3", Started: now(), Finished: now()})

	if got, ok := d1.jobByOutput("out-1"); !ok || got.ID != "job-a" {
		t.Fatalf("jobByOutput(out-1) = %q, %t; want the smallest duplicate producer job-a", got.ID, ok)
	}
	if got, ok := d1.jobByOutput("out-3"); !ok || got.ID != "job-m" {
		t.Fatalf("jobByOutput(out-3) = %q, %t; want job-m regardless of save order", got.ID, ok)
	}
	if _, ok := d1.jobByOutput(""); ok {
		t.Fatal("jobByOutput(\"\") must never resolve a producer")
	}

	// A fresh daemon over the same state has no index until startup
	// rebuild: the resolver must not fall back to scanning history.
	d2 := &daemon{state: state, store: store.New(filepath.Join(state, "store"))}
	if _, ok := d2.jobByOutput("out-1"); ok {
		t.Fatal("a daemon that never rebuilt resolved a producer by scanning history")
	}
	d2.rebuildOutputJobIndex()
	if got, ok := d2.jobByOutput("out-1"); !ok || got.ID != "job-a" {
		t.Fatalf("rebuilt jobByOutput(out-1) = %q, %t; want job-a", got.ID, ok)
	}

	// Correcting a record's output commit releases its old key.
	if err := d2.saveJob(&jobRec{ID: "job-a", Pipeline: "p", State: stateSuccess, OutputCommit: "out-2", Started: now(), Finished: now()}); err != nil {
		t.Fatal(err)
	}
	if got, ok := d2.jobByOutput("out-1"); !ok || got.ID != "job-b" {
		t.Fatalf("after correction jobByOutput(out-1) = %q, %t; want job-b", got.ID, ok)
	}
	if got, ok := d2.jobByOutput("out-2"); !ok || got.ID != "job-a" {
		t.Fatalf("after correction jobByOutput(out-2) = %q, %t; want job-a", got.ID, ok)
	}

	// Deleting the only producer of a commit releases it.
	if err := d2.deleteJob("job-b"); err != nil {
		t.Fatalf("delete job-b: %v", err)
	}
	if _, ok := d2.jobByOutput("out-1"); ok {
		t.Fatal("a deleted job still resolves as an output producer")
	}
}

func pipelineSubscribers(d *daemon, repo, branch string) []string {
	return d.subscribersFor(repo, branch)
}

func pipelineSubscriberPositions(t *testing.T, d *daemon, repo, branch, pipeline string) []int {
	t.Helper()
	return d.pipelineSubs().Lookup(makeSubscriberKey(repo, branch))[pipeline]
}

// TestIndexScalingPipelineSubscriberIndexNestedAndLifecycle pins the subscriber
// index: nested cross/union members are all subscribed at their
// walkInputs positions, a fresh daemon is empty until rebuild, a branch
// update moves the key, stop removes and start restores the pipeline, and
// delete releases it.
func TestIndexScalingPipelineSubscriberIndexNestedAndLifecycle(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state}

	nested := &pipelineRec{
		Pipeline: client.Pipeline{
			Name: "nested-subscriber",
			Input: &client.Input{Cross: []client.Input{
				{Union: []client.Input{
					{Name: "alpha", Repo: "alpha", Branch: "master", Glob: "/*"},
					{Name: "beta", Repo: "beta", Branch: "dev", Glob: "/*"},
				}},
				{Name: "gamma", Repo: "gamma", Branch: "main", Glob: "/*"},
			}},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(nested); err != nil {
		t.Fatal(err)
	}
	if got := pipelineSubscribers(d, "alpha", "master"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("alpha@master subscribers = %v, want [nested-subscriber]", got)
	}
	if got := pipelineSubscribers(d, "beta", "dev"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("beta@dev subscribers = %v, want [nested-subscriber]", got)
	}
	if got := pipelineSubscribers(d, "gamma", "main"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("gamma@main subscribers = %v, want [nested-subscriber]", got)
	}
	if got := pipelineSubscribers(d, "alpha", "dev"); len(got) != 0 {
		t.Fatalf("alpha@dev subscribers = %v, want none", got)
	}
	if got := pipelineSubscriberPositions(t, d, "alpha", "master", "nested-subscriber"); !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("alpha@master positions = %v, want [0]", got)
	}
	if got := pipelineSubscriberPositions(t, d, "beta", "dev", "nested-subscriber"); !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("beta@dev positions = %v, want [1]", got)
	}
	if got := pipelineSubscriberPositions(t, d, "gamma", "main", "nested-subscriber"); !reflect.DeepEqual(got, []int{3}) {
		t.Fatalf("gamma@main positions = %v, want [3]", got)
	}

	// A fresh daemon's index starts empty; the explicit startup rebuild
	// (and, for a daemon constructed without that hook, first use) fills
	// it from the durable records.
	d2 := &daemon{state: state}
	if got := d2.pipelineSubs().Lookup(makeSubscriberKey("alpha", "master")); len(got) != 0 {
		t.Fatalf("a freshly constructed index already holds subscribers %v", got)
	}
	d2.rebuildPipelineSubscriberIndex()
	if got := pipelineSubscribers(d2, "alpha", "master"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("rebuilt alpha@master subscribers = %v, want [nested-subscriber]", got)
	}

	// A branch change on an update moves the subscription; the other
	// members keep theirs.
	nested.Pipeline.Input.Cross[0].Union[0].Branch = "release"
	if err := d.savePipeline(nested); err != nil {
		t.Fatal(err)
	}
	if got := pipelineSubscribers(d, "alpha", "master"); len(got) != 0 {
		t.Fatalf("after the branch update alpha@master subscribers = %v, want none", got)
	}
	if got := pipelineSubscribers(d, "alpha", "release"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("after the branch update alpha@release subscribers = %v, want [nested-subscriber]", got)
	}
	if got := pipelineSubscribers(d, "beta", "dev"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("after the branch update beta@dev subscribers = %v, want [nested-subscriber]", got)
	}

	// Stop removes the pipeline; start restores it.
	nested.Stopped = true
	if err := d.savePipeline(nested); err != nil {
		t.Fatal(err)
	}
	if got := pipelineSubscribers(d, "alpha", "release"); len(got) != 0 {
		t.Fatalf("a stopped pipeline is still a subscriber: %v", got)
	}
	nested.Stopped = false
	if err := d.savePipeline(nested); err != nil {
		t.Fatal(err)
	}
	if got := pipelineSubscribers(d, "alpha", "release"); !reflect.DeepEqual(got, []string{"nested-subscriber"}) {
		t.Fatalf("a restarted pipeline is not a subscriber: %v", got)
	}

	// Delete releases every key.
	if err := d.deletePipeline("nested-subscriber", true, true); err != nil {
		t.Fatalf("delete pipeline: %v", err)
	}
	for _, key := range [][2]string{{"alpha", "release"}, {"beta", "dev"}, {"gamma", "main"}} {
		if got := pipelineSubscribers(d, key[0], key[1]); len(got) != 0 {
			t.Fatalf("deleted pipeline still subscribes %s@%s: %v", key[0], key[1], got)
		}
	}
}

// TestIndexScalingTriggerDispatchUsesSubscriberIndex pins that dispatch considers a
// commit's subscribers only: a large fleet of unrelated pipelines is
// present, and exactly the one subscribed pipeline gets a job.
func TestIndexScalingTriggerDispatchUsesSubscriberIndex(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	if err := st.CreateRepo("subscriber-source"); err != nil {
		t.Fatal(err)
	}
	cm := commitIndexScalingRevision(t, st, "subscriber-source", "master", "in.txt", "x\n")
	d := &daemon{state: dir, store: st, runner: &blockingRunner{}, running: map[string]*runningJob{}}
	defer cleanupIndexScalingJobs(t, d)

	for i := range 300 {
		name := fmt.Sprintf("fleet-%03d", i)
		rec := &pipelineRec{
			Pipeline: client.Pipeline{
				Name:      name,
				Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
				Input:     &client.Input{Name: "other", Repo: "fleet-other", Branch: "master", Glob: "/*"},
			},
			State:   stateRunning,
			Version: 1,
		}
		if err := d.savePipeline(rec); err != nil {
			t.Fatal(err)
		}
	}
	sub := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "subscriber-pipeline",
			Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "want", Repo: "subscriber-source", Branch: "master", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(sub); err != nil {
		t.Fatal(err)
	}

	if got := pipelineSubscribers(d, "subscriber-source", "master"); !reflect.DeepEqual(got, []string{"subscriber-pipeline"}) {
		t.Fatalf("subscriber-source@master subscribers = %v, want only [subscriber-pipeline]", got)
	}
	d.triggerForCommit(cm)
	if !d.hasRunningJobWithInputs("subscriber-pipeline", []client.Commit{{ID: cm.ID}}) {
		t.Fatal("the subscribed pipeline did not receive a job")
	}
	jobs := d.mustListJobs()
	if len(jobs) != 1 || jobs[0].Pipeline != "subscriber-pipeline" {
		t.Fatalf("dispatch spawned %v; want exactly the subscriber's job", jobs)
	}
}

// TestIndexScalingDispatchIgnores100kHistoricalJobs pins the scaling requirement: a
// state directory holding 100k durable terminal job records (including
// terminal records for the subscribed pipeline and the same input set)
// must neither be scanned by dispatch nor slow it. The diagnostic listing
// counter proves no history scan happened; the time bound catches a scan
// that bypasses the counter.
func TestIndexScalingDispatchIgnores100kHistoricalJobs(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	if err := st.CreateRepo("scale-source"); err != nil {
		t.Fatal(err)
	}
	cm := commitIndexScalingRevision(t, st, "scale-source", "master", "in.txt", "x\n")

	sub := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "scale-subscriber",
			Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "scale", Repo: "scale-source", Branch: "master", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	d := &daemon{state: dir, store: st, runner: &blockingRunner{}, running: map[string]*runningJob{}}
	if err := d.savePipeline(sub); err != nil {
		t.Fatal(err)
	}
	defer cleanupIndexScalingJobs(t, d)

	// One compact record, hard-linked under 100k job ids: the records are
	// real durable history but cost no meaningful disk space. Each is
	// terminal and names the subscribed pipeline with the very input set
	// the trigger will use — only an index (not history) may decide the
	// duplicate question.
	jobsRoot := filepath.Join(dir, "jobs")
	if err := os.MkdirAll(jobsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := filepath.Join(dir, "hist-template.json")
	hist, err := json.Marshal(&jobRec{
		ID: "historical-job", Pipeline: "scale-subscriber", State: stateSuccess,
		InputCommits: []string{cm.ID}, Started: now(), Finished: now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpl, hist, 0o644); err != nil {
		t.Fatal(err)
	}
	const historical = 100000
	for i := range historical {
		jobDir := filepath.Join(jobsRoot, fmt.Sprintf("historical-job-%06d", i))
		if err := os.Mkdir(jobDir, 0o755); err != nil {
			t.Fatalf("mkdir historical job %d: %v", i, err)
		}
		// Symlink, not hardlink: 100k hardlinks exceed Linux's per-file
		// link limit. loadJobRec reads through the symlink unchanged.
		if err := os.Symlink(tmpl, filepath.Join(jobDir, "job.json")); err != nil {
			t.Fatalf("link historical job %d: %v", i, err)
		}
	}

	// Startup rebuilds the indexes from those records (and must find no
	// active job among the terminal history).
	d.rebuildActiveJobIndex()
	d.rebuildOutputJobIndex()
	d.runtime().jobHistoryListings.Store(0)

	start := time.Now()
	d.triggerForCommit(cm)
	elapsed := time.Since(start)

	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("dispatch scanned the job history %d time(s) despite the indexes", n)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("dispatch over 100k historical jobs took %s", elapsed)
	}
	if !d.hasRunningJobWithInputs("scale-subscriber", []client.Commit{{ID: cm.ID}}) {
		t.Fatal("terminal historical job records suppressed the real dispatch (duplicate check scanned history)")
	}
}
