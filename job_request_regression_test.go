package main

// TestJobRequestSurvivesReloadAndRedispatch pins the durability of a job's
// execution request. A trigger resolves the exact input set once (the
// firing commit plus every other side's head at that moment) and persists
// it as the job record's InputCommits. Dispatch must materialize that
// stored set: a head that advances after the request was recorded can
// never replace or extend what the job consumes, including after the
// record is reloaded by a restarted daemon.
//
// The fixture makes dispatch observable without executing anything: the
// pipeline declares a context-pack precondition whose pack is absent, so
// spawnJob records the job (with its request) and refuses to dispatch it
// before any runner is involved.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func writeRequestTestCommit(t *testing.T, st *store.Store, repo, path, content string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, "master", "")
	if err != nil {
		t.Fatalf("start %s commit: %v", repo, err)
	}
	if err := st.OverwriteFile(cm.ID, path, []byte(content)); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish %s commit: %v", repo, err)
	}
	return fin
}

func requestTestCommitIn(commits []string, id string) bool {
	for _, c := range commits {
		if c == id {
			return true
		}
	}
	return false
}

func TestJobRequestSurvivesReloadAndRedispatch(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	for _, repo := range []string{"a", "b"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	a := writeRequestTestCommit(t, st, "a", "a.txt", "A")
	b1 := writeRequestTestCommit(t, st, "b", "b.txt", "B1")

	d := &daemon{state: dir, store: st}
	rec := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "req-cross",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Cross: []client.Input{
				{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
				{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
			}},
			// A valid-format pack reference that does not resolve: the
			// dispatch-time precondition refuses, recording the job's
			// request synchronously without invoking a runner.
			Requires: &client.ContextRequires{Pack: "absent-pack@master", Subject: "s"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&rec); err != nil {
		t.Fatal(err)
	}

	// The trigger for A records the request [A, B1].
	d.triggerForCommit(a)
	jobs := d.mustListJobs()
	if len(jobs) != 1 {
		t.Fatalf("trigger recorded %d jobs, want 1", len(jobs))
	}
	job := jobs[0]
	if !requestTestCommitIn(job.InputCommits, a.ID) || !requestTestCommitIn(job.InputCommits, b1.ID) {
		t.Fatalf("trigger request = %v, want both A (%s) and B1 (%s)", job.InputCommits, a.ID, b1.ID)
	}

	// The other side advances after the request was recorded.
	b2 := writeRequestTestCommit(t, st, "b", "b.txt", "B2")
	if head := st.HeadCommit("b", "master"); head != b2.ID {
		t.Fatalf("fixture: b head = %s, want B2 (%s)", head, b2.ID)
	}

	// Restart: a fresh daemon and store over the same state directory.
	d2 := &daemon{state: dir, store: store.New(filepath.Join(dir, "store"))}

	// The record survives the reload and still exposes the exact request.
	b, err := os.ReadFile(filepath.Join(d2.jobDir(job.ID), "job.json"))
	if err != nil {
		t.Fatalf("reload job record: %v", err)
	}
	var loaded jobRec
	if err := json.Unmarshal(b, &loaded); err != nil {
		t.Fatalf("decode job record: %v", err)
	}
	if len(loaded.InputCommits) != 2 ||
		!requestTestCommitIn(loaded.InputCommits, a.ID) ||
		!requestTestCommitIn(loaded.InputCommits, b1.ID) ||
		requestTestCommitIn(loaded.InputCommits, b2.ID) {
		t.Fatalf("reloaded request = %v, want exactly [A %s, B1 %s] (B2 %s must not appear)",
			loaded.InputCommits, a.ID, b1.ID, b2.ID)
	}
	inspected, err := d2.inspectJob(job.ID)
	if err != nil {
		t.Fatalf("inspect reloaded job: %v", err)
	}
	if !requestTestCommitIn(inspected.InputCommits, b1.ID) || requestTestCommitIn(inspected.InputCommits, b2.ID) {
		t.Fatalf("inspected job request = %v, want B1 (%s) and never the newer B2 (%s)",
			inspected.InputCommits, b1.ID, b2.ID)
	}

	// Dispatch materializes the persisted request, not the current heads:
	// requestHeads resolves the stored commits and leaves the newer B2 out.
	heads, err := d2.requestHeads(&loaded)
	if err != nil {
		t.Fatalf("materialize reloaded request: %v", err)
	}
	if len(heads) != 2 {
		t.Fatalf("request materialized %d side heads, want 2", len(heads))
	}
	if heads[0].ID != a.ID {
		t.Fatalf("side a dispatch head = %s, want the persisted A (%s)", heads[0].ID, a.ID)
	}
	if heads[1].ID != b1.ID {
		t.Fatalf("side b dispatch head = %s, want the persisted B1 (%s), not the newer B2 (%s)", heads[1].ID, b1.ID, b2.ID)
	}

	// A fresh dispatch of that materialized request records the same set.
	pl, err := d2.loadPipeline("req-cross")
	if err != nil {
		t.Fatalf("load pipeline: %v", err)
	}
	id := newJobID(d2.name)
	jr := newJobRec(*pl, heads, id)
	if err := d2.saveJob(jr); err != nil {
		t.Fatal(err)
	}
	d2.spawnJob(pl, heads, "", id, jr)
	got, err := d2.inspectJob(id)
	if err != nil {
		t.Fatalf("inspect re-dispatched job: %v", err)
	}
	if !requestTestCommitIn(got.InputCommits, a.ID) || !requestTestCommitIn(got.InputCommits, b1.ID) ||
		requestTestCommitIn(got.InputCommits, b2.ID) {
		t.Fatalf("re-dispatched request = %v, want exactly [A %s, B1 %s] despite B2 (%s)",
			got.InputCommits, a.ID, b1.ID, b2.ID)
	}

	// Re-executing the original job (the respawn/rerun path) reuses the
	// persisted request rather than the current branch head.
	replay, err := d2.runPipeline("req-cross", nil, job.ID)
	if err != nil {
		t.Fatalf("re-execute job %s: %v", job.ID, err)
	}
	if !requestTestCommitIn(replay.InputCommits, a.ID) || !requestTestCommitIn(replay.InputCommits, b1.ID) ||
		requestTestCommitIn(replay.InputCommits, b2.ID) {
		t.Fatalf("re-executed request = %v, want exactly [A %s, B1 %s] despite B2 (%s)",
			replay.InputCommits, a.ID, b1.ID, b2.ID)
	}
}
