package main

// TestRapidCommitsPairWithTheTriggeringRevision pins the pairing rule for a
// trigger: the revision whose finish fired the trigger must be the revision
// the job consumes on that side, never whatever the branch head happens to
// be by the time the trigger runs. pairHeads reads every input side's
// current finished head — including the side that fired — so a delayed
// trigger for commit A, arriving after the branch already advanced to B,
// pairs with B. Depending on whether B's own trigger has already recorded a
// job, A's trigger either records a duplicate [B] pairing (the wrong
// revision is processed) or is suppressed by the duplicate guard entirely
// (A's wave is missed). Either way no job consumes A.
//
// The fixture makes the pairing observable without executing anything: the
// pipeline declares a context-pack precondition whose pack is absent, so
// spawnJob records the job (with its InputCommits pairing) and refuses to
// dispatch it before any runner is involved. The failure is then a pure
// statement about the pairing recorded for A's trigger.

import (
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func TestRapidCommitsPairWithTheTriggeringRevision(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	if err := st.CreateRepo("a"); err != nil {
		t.Fatal(err)
	}

	// A then B on a@master; B is the branch head when A's trigger runs.
	acm, err := st.StartCommit("a", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.OverwriteFile(acm.ID, "f", []byte("A")); err != nil {
		t.Fatal(err)
	}
	a, err := st.FinishCommit(acm.ID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	bcm, err := st.StartCommit("a", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.OverwriteFile(bcm.ID, "f", []byte("B")); err != nil {
		t.Fatal(err)
	}
	b, err := st.FinishCommit(bcm.ID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if head := st.HeadCommit("a", "master"); head != b.ID {
		t.Fatalf("fixture: head = %s, want B (%s)", head, b.ID)
	}

	d := &daemon{state: dir, store: st}
	rec := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "consume-a",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
			// A valid-format pack reference that does not resolve: the
			// dispatch-time precondition refuses, recording the job's
			// InputCommits pairing synchronously without invoking a runner.
			Requires: &client.ContextRequires{Pack: "absent-pack@master", Subject: "s"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&rec); err != nil {
		t.Fatal(err)
	}

	// Invoke the trigger for A after B has already become the head — the
	// window a near-simultaneous pair of finishes opens.
	d.triggerForCommit(a)

	jobs := d.mustListJobs()
	var pairings [][]string
	exactA := false
	for _, j := range jobs {
		pairings = append(pairings, j.InputCommits)
		if len(j.InputCommits) == 1 && j.InputCommits[0] == a.ID {
			exactA = true
		}
	}
	if !exactA {
		t.Fatalf("trigger for A (%s) created no job pairing exactly [A]; recorded input pairings = %v (B = %s): the trigger paired with the current head instead of the revision that fired", a.ID, pairings, b.ID)
	}
}
