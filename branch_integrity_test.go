package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func branchTestDaemon(t *testing.T, dir, name string) (*daemon, *store.Store) {
	t.Helper()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{
		state:   dir,
		name:    name,
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	return d, st
}

func branchTestWatcher(t *testing.T, d *daemon, name, repo, branch string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: repo, Branch: branch, Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func branchTestSettle(t *testing.T, d *daemon, want int) []client.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		jobs := d.mustListJobs()
		if len(jobs) == want {
			return jobs
		}
		if time.Now().After(deadline) {
			return jobs
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBranchRetargetRejectsUnfinishedCommit(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "br-open")
	base := commitTestRevision(t, st, "br-open", "master", map[string]string{"f": "base"})

	open, err := st.StartCommit("br-open", "draft", "still open")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutFile(open.ID, "f", []byte("open")); err != nil {
		t.Fatal(err)
	}

	err = d.createBranch("br-open", "master", open.ID)
	if err == nil {
		t.Fatal("pointing a branch at an unfinished commit succeeded")
	}
	var unfinished *store.UnfinishedCommitError
	if !errors.Is(err, store.ErrCommitNotFinished) || !errors.As(err, &unfinished) {
		t.Fatalf("error = %v, want *store.UnfinishedCommitError wrapping ErrCommitNotFinished", err)
	}
	if got := st.HeadCommit("br-open", "master"); got != base.ID {
		t.Fatalf("head after rejected retarget = %q, want %q", got, base.ID)
	}
	if _, err := st.LoadCommitByID(open.ID); err != nil {
		t.Fatalf("open commit disappeared: %v", err)
	}

	// The HTTP surface classifies the refusal as a conflict (409), not a
	// generic bad request.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/repos/br-open/branches/master",
		strings.NewReader(`{"head":"`+open.ID+`"}`))
	req.SetPathValue("name", "br-open")
	req.SetPathValue("branch", "master")
	rec := httptest.NewRecorder()
	hErr(d.createBranchH)(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("HTTP status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
}

func TestOpenCommitMutationLeavesVisibleHeadUnchanged(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "br-mut")
	base := commitTestRevision(t, st, "br-mut", "master", map[string]string{"f": "base"})

	open, err := st.StartCommit("br-mut", "master", "open branch child")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutFile(open.ID, "f", []byte("from-open")); err != nil {
		t.Fatal(err)
	}
	if err := d.createBranch("br-mut", "master", open.ID); err == nil {
		t.Fatal("retarget to open commit succeeded")
	}
	// Mutating the open commit succeeds as a write to the open revision,
	// but cannot alter the visible branch head or its view.
	if err := st.OverwriteFile(open.ID, "f", []byte("mutated-after-retarget")); err != nil {
		t.Fatalf("mutate open commit: %v", err)
	}
	if got := st.HeadCommit("br-mut", "master"); got != base.ID {
		t.Fatalf("visible head = %q, want %q", got, base.ID)
	}
	headRec, err := st.LoadCommitByID(st.HeadCommit("br-mut", "master"))
	if err != nil || !headRec.Finished {
		t.Fatalf("visible head = %+v (err %v), want finished", headRec, err)
	}
	for p, e := range st.ResolveView(headRec) {
		if p == "f" {
			b, err := e.Bytes(st)
			if err != nil || string(b) != "base" {
				t.Fatalf("visible head file f = %q (err %v), want base", string(b), err)
			}
		}
	}
}

func TestBranchRetargetRaceWithFinalizationLinearizable(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "br-race")
	base := commitTestRevision(t, st, "br-race", "master", map[string]string{"f": "base"})
	if err := d.createBranch("br-race", "side", base.ID); err != nil {
		t.Fatalf("create side branch: %v", err)
	}

	stopObs := make(chan struct{})
	obsDone := make(chan struct{})
	var badHead string
	var obsMu sync.Mutex
	go func() {
		defer close(obsDone)
		for {
			select {
			case <-stopObs:
				return
			default:
			}
			id := st.HeadCommit("br-race", "side")
			if id == "" {
				continue
			}
			rec, err := st.LoadCommitByID(id)
			if err != nil || !rec.Finished {
				obsMu.Lock()
				if badHead == "" {
					badHead = id
				}
				obsMu.Unlock()
				return
			}
		}
	}()

	sideHead := base.ID
	for i := 0; i < 40; i++ {
		open, err := st.StartCommit("br-race", "master", "race")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutFile(open.ID, "f", []byte("race")); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var retargetErr, finishErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func(id string) {
			defer wg.Done()
			<-start
			retargetErr = d.createBranch("br-race", "side", id)
		}(open.ID)
		go func(id string) {
			defer wg.Done()
			<-start
			_, finishErr = st.FinishCommit(id, "", false)
		}(open.ID)
		close(start)
		wg.Wait()

		if finishErr != nil {
			t.Fatalf("iteration %d: finish failed: %v", i, finishErr)
		}
		got := st.HeadCommit("br-race", "side")
		if retargetErr != nil {
			if !errors.Is(retargetErr, store.ErrCommitNotFinished) {
				t.Fatalf("iteration %d: retarget error = %v, want unfinished conflict", i, retargetErr)
			}
			if got != sideHead {
				t.Fatalf("iteration %d: rejected retarget moved head to %q, want %q", i, got, sideHead)
			}
			// The finish moved master; the side branch is still untouched.
			if st.HeadCommit("br-race", "master") != open.ID {
				t.Fatalf("iteration %d: finish did not advance master", i)
			}
		} else {
			if got != open.ID {
				t.Fatalf("iteration %d: successful retarget head = %q, want %q", i, got, open.ID)
			}
			sideHead = open.ID
		}
		headRec, err := st.LoadCommitByID(got)
		if err != nil || !headRec.Finished {
			t.Fatalf("iteration %d: side head %q is not finished (err %v)", i, got, err)
		}
	}
	close(stopObs)
	<-obsDone
	obsMu.Lock()
	bad := badHead
	obsMu.Unlock()
	if bad != "" {
		t.Fatalf("observer saw unfinished commit %q as a visible branch head", bad)
	}
}

func TestBranchRetargetJournalRecoveryIdempotent(t *testing.T) {
	d, st, dir := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "br-rec")
	base := commitTestRevision(t, st, "br-rec", "master", map[string]string{"f": "base"})
	target := commitTestRevision(t, st, "br-rec", "staging", map[string]string{"f": "target"})
	branchTestWatcher(t, d, "br-rec-down", "br-rec", "master")

	// Simulate a crash after the journal intent was written but before the
	// branch head moved or the retarget trigger ran.
	if err := d.beginBranchRetargetOperation("br-rec", "master", target.ID, base.ID); err != nil {
		t.Fatalf("journal retarget: %v", err)
	}
	if got := st.HeadCommit("br-rec", "master"); got != base.ID {
		t.Fatalf("head before recovery = %q, want %q", got, base.ID)
	}

	d2, st2 := branchTestDaemon(t, dir, "br-rec-restarted")
	d2.rebuildPipelineSubscriberIndex()
	d2.reconcileOperationJournal()
	if got := st2.HeadCommit("br-rec", "master"); got != target.ID {
		t.Fatalf("recovered head = %q, want %q", got, target.ID)
	}
	if !noRecoveryJournal(d2, opKindBranchRetarget, branchRetargetOpID("br-rec", "master")) {
		t.Fatal("recovery left the branch retarget journal behind")
	}
	jobs := branchTestSettle(t, d2, 1)
	if len(jobs) != 1 {
		t.Fatalf("recovered retarget fired %d jobs, want 1", len(jobs))
	}
	key := publicationKey("br-rec", "master", target.ID)
	if rec, ok := d2.loadCommitDelivery(key); !ok || rec.State != deliveryDelivered {
		t.Fatalf("delivery after recovery = %+v (found %t), want delivered", rec, ok)
	}

	// Replaying recovery (or a second guard call) is idempotent: head stays,
	// no duplicate job, journal stays gone.
	d2.reconcileOperationJournal()
	d2.reconcileCommitDeliveries()
	if n := len(branchTestSettle(t, d2, 1)); n != 1 {
		t.Fatalf("second recovery produced %d jobs, want 1", n)
	}
	if got := st2.HeadCommit("br-rec", "master"); got != target.ID {
		t.Fatalf("head after repeat recovery = %q, want %q", got, target.ID)
	}

	// Crash after the head moved but before the delivery/trigger completed:
	// recovery verifies the finished target, keeps the head, and triggers once.
	d3, st3 := branchTestDaemon(t, dir, "br-rec-restarted-2")
	target2 := commitTestRevision(t, st3, "br-rec", "staging2", map[string]string{"f": "target2"})
	if _, err := st3.RetargetBranch("br-rec", "master", target2.ID); err != nil {
		t.Fatalf("pre-move retarget: %v", err)
	}
	if err := d3.beginBranchRetargetOperation("br-rec", "master", target2.ID, target.ID); err != nil {
		t.Fatalf("journal retarget after head move: %v", err)
	}
	d4, st4 := branchTestDaemon(t, dir, "br-rec-restarted-3")
	d4.rebuildPipelineSubscriberIndex()
	d4.reconcileOperationJournal()
	if got := st4.HeadCommit("br-rec", "master"); got != target2.ID {
		t.Fatalf("head after post-move recovery = %q, want %q", got, target2.ID)
	}
	d4.reconcileOperationJournal()
	d4.reconcileCommitDeliveries()
	jobs = branchTestSettle(t, d4, 2)
	if len(jobs) != 2 {
		t.Fatalf("post-move recovery fired %d total jobs, want 2", len(jobs))
	}
	if !noRecoveryJournal(d4, opKindBranchRetarget, branchRetargetOpID("br-rec", "master")) {
		t.Fatal("post-move recovery left the branch retarget journal behind")
	}
}

func TestBranchRetargetRecoveryRefusesInvalidTarget(t *testing.T) {
	d, st, dir := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "br-bad")
	base := commitTestRevision(t, st, "br-bad", "master", map[string]string{"f": "base"})
	open, err := st.StartCommit("br-bad", "draft", "unfinished")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutFile(open.ID, "f", []byte("open")); err != nil {
		t.Fatal(err)
	}
	// Journal an impossible retarget to an unfinished commit.
	if err := d.beginBranchRetargetOperation("br-bad", "master", open.ID, base.ID); err != nil {
		t.Fatal(err)
	}
	// Also journal a foreign-repo retarget whose commit belongs to br-bad.
	newPublicationTestRepo(t, st, "br-other")
	foreign := &operationRecord{
		ID:        branchRetargetOpID("br-other", "master"),
		Kind:      opKindBranchRetarget,
		State:     opStateOpen,
		Steps:     []string{opStepOpened},
		CreatedAt: now(),
		CommitID:  base.ID,
		Repo:      "br-other",
		Branch:    "master",
		Notify:    true,
	}
	if err := d.saveOperationJournal(foreign); err != nil {
		t.Fatal(err)
	}

	d2, st2 := branchTestDaemon(t, dir, "br-bad-restarted")
	d2.reconcileOperationJournal()
	if got := st2.HeadCommit("br-bad", "master"); got != base.ID {
		t.Fatalf("unfinished recovery moved head to %q, want %q", got, base.ID)
	}
	if got := st2.HeadCommit("br-other", "master"); got != "" {
		t.Fatalf("foreign-repo recovery moved head to %q, want none", got)
	}
	if _, ok := d2.loadCommitDelivery(publicationKey("br-bad", "master", open.ID)); ok {
		t.Fatal("unfinished recovery created a delivery for the open commit")
	}
	if !noRecoveryJournal(d2, opKindBranchRetarget, branchRetargetOpID("br-bad", "master")) ||
		!noRecoveryJournal(d2, opKindBranchRetarget, branchRetargetOpID("br-other", "master")) {
		t.Fatal("invalid retarget journal was not dropped")
	}
}

func TestBranchRetargetFinishedTriggersAndIsIdempotent(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "br-trig")
	base := commitTestRevision(t, st, "br-trig", "master", map[string]string{"f": "base"})
	target := commitTestRevision(t, st, "br-trig", "staging", map[string]string{"f": "target"})
	branchTestWatcher(t, d, "br-trig-down", "br-trig", "master")

	if err := d.createBranch("br-trig", "master", target.ID); err != nil {
		t.Fatalf("retarget to finished commit: %v", err)
	}
	if got := st.HeadCommit("br-trig", "master"); got != target.ID {
		t.Fatalf("head = %q, want %q", got, target.ID)
	}
	jobs := branchTestSettle(t, d, 1)
	if len(jobs) != 1 {
		t.Fatalf("branch retarget triggered %d jobs, want 1", len(jobs))
	}
	if len(jobs[0].InputCommits) == 0 || jobs[0].InputCommits[0] != target.ID {
		t.Fatalf("triggered job inputs = %v, want target %s", jobs[0].InputCommits, target.ID)
	}
	if !noRecoveryJournal(d, opKindBranchRetarget, branchRetargetOpID("br-trig", "master")) {
		t.Fatal("completed retarget left its journal behind")
	}

	// Retargeting to the same finished commit is idempotent: no second wave.
	if err := d.createBranch("br-trig", "master", target.ID); err != nil {
		t.Fatalf("repeat retarget: %v", err)
	}
	if n := len(branchTestSettle(t, d, 1)); n != 1 {
		t.Fatalf("repeat retarget produced %d jobs, want 1", n)
	}
	// Retargeting back to the earlier finished commit is allowed too.
	if err := d.createBranch("br-trig", "master", base.ID); err != nil {
		t.Fatalf("retarget back to base: %v", err)
	}
	if got := st.HeadCommit("br-trig", "master"); got != base.ID {
		t.Fatalf("head after retarget back = %q, want %q", got, base.ID)
	}
}
