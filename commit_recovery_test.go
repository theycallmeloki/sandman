package main

// Commit recovery HTTP workflows: diff an open commit against a branch head,
// rebase it with conflict refusal and safe state on failure, detect a
// concurrent branch change, and finish/recover clean commits with durable
// publication while unresolved conflicts remain actionable.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func newCommitRecoveryTestClient(t *testing.T) (*daemon, *store.Store, *client.Client) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{state: dir, store: st, name: "recovery", running: map[string]*runningJob{}}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/repos", hErr(d.createRepoH))
	mux.HandleFunc("POST /api/v1/repos/{name}/commits", hErr(d.startCommitH))
	mux.HandleFunc("GET /api/v1/repos/{name}/branches/{branch}/head", hErr(d.headCommitH))
	mux.HandleFunc("POST /api/v1/commits/{id}/finish", hErr(d.finishCommitH))
	mux.HandleFunc("GET /api/v1/commits/{id}", hErr(d.inspectCommitH))
	mux.HandleFunc("PUT /api/v1/commits/{id}/files/{path...}", hErr(d.putFileH))
	mux.HandleFunc("DELETE /api/v1/commits/{id}/files/{path...}", hErr(d.deleteFileH))
	d.registerCommitRecoveryRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"))
	return d, st, cl
}

func recoveryCommit(t *testing.T, cl *client.Client, repo, branch string, files map[string]string) client.Commit {
	t.Helper()
	cm, err := cl.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	for p, content := range files {
		if err := cl.PutFile(cm.ID, p, []byte(content)); err != nil {
			t.Fatalf("put %s: %v", p, err)
		}
	}
	fin, err := cl.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish commit %s@%s: %v", repo, branch, err)
	}
	return fin
}

func TestCommitRecoveryDiffRebaseConflictAndCleanResolution(t *testing.T) {
	_, st, cl := newCommitRecoveryTestClient(t)
	if err := cl.CreateRepo("rec"); err != nil {
		t.Fatal(err)
	}
	base := recoveryCommit(t, cl, "rec", "master", map[string]string{
		"shared.txt": "base",
		"keep.txt":   "base",
	})
	open, err := cl.StartCommit("rec", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(open.ID, "shared.txt", []byte("open")); err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(open.ID, "new.txt", []byte("open add")); err != nil {
		t.Fatal(err)
	}
	current := recoveryCommit(t, cl, "rec", "master", map[string]string{
		"shared.txt": "target",
		"target.txt": "target add",
	})

	diff, err := cl.DiffCommit(open.ID, "")
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	if diff.CommitID != open.ID || diff.ParentID != base.ID || diff.TargetHead != current.ID {
		t.Fatalf("diff identities = %+v, want commit=%s parent=%s target=%s", diff, open.ID, base.ID, current.ID)
	}
	if !diff.Open || diff.Finished || !diff.Dirty || diff.Clean || !diff.HeadMoved {
		t.Fatalf("diff state open=%t finished=%t dirty=%t clean=%t headMoved=%t", diff.Open, diff.Finished, diff.Dirty, diff.Clean, diff.HeadMoved)
	}
	if len(diff.Conflicts) != 1 || diff.Conflicts[0].Path != "shared.txt" {
		t.Fatalf("diff conflicts = %+v, want shared.txt", diff.Conflicts)
	}
	if len(diff.Unresolved) != 1 || diff.Unresolved[0] != "shared.txt" {
		t.Fatalf("unresolved = %v, want [shared.txt]", diff.Unresolved)
	}
	if !strings.Contains(diff.Conflicts[0].Resolution, "sandman commit rebase") {
		t.Errorf("conflict resolution lacks working command: %q", diff.Conflicts[0].Resolution)
	}
	if !strings.Contains(diff.Resolution, "sandman commit rebase") {
		t.Errorf("diff resolution lacks working command: %q", diff.Resolution)
	}
	foundOpen := map[string]string{}
	for _, c := range diff.Changes {
		foundOpen[c.Path] = c.Kind
	}
	if foundOpen["shared.txt"] != "modified" || foundOpen["new.txt"] != "added" {
		t.Fatalf("open changes = %+v", diff.Changes)
	}
	foundTarget := map[string]string{}
	for _, c := range diff.TargetChanges {
		foundTarget[c.Path] = c.Kind
	}
	if foundTarget["shared.txt"] != "modified" || foundTarget["target.txt"] != "added" {
		t.Fatalf("target changes = %+v", diff.TargetChanges)
	}

	// Conflicting rebase answers 409 with structured conflicts and leaves
	// both the commit record and branch ref unchanged.
	_, err = cl.RebaseCommit(open.ID, client.RebaseRequest{Onto: "master", ExpectedHead: current.ID})
	var rebaseConflict *client.RebaseConflictError
	if !errors.As(err, &rebaseConflict) {
		t.Fatalf("conflicting rebase error = %T %v, want *client.RebaseConflictError", err, err)
	}
	if rebaseConflict.Status != http.StatusConflict || rebaseConflict.CommitID != open.ID {
		t.Fatalf("conflict status/id = %d/%q", rebaseConflict.Status, rebaseConflict.CommitID)
	}
	if len(rebaseConflict.Conflicts) != 1 || rebaseConflict.Conflicts[0].Path != "shared.txt" {
		t.Fatalf("rebase conflicts = %+v", rebaseConflict.Conflicts)
	}
	if !strings.Contains(rebaseConflict.Error(), "failed") && !strings.Contains(rebaseConflict.Error(), "conflict") {
		t.Errorf("conflict message %q lacks conflict explanation", rebaseConflict.Error())
	}
	if rec, err := st.LoadCommitByID(open.ID); err != nil {
		t.Fatal(err)
	} else if rec.ParentID != base.ID || rec.Finished {
		t.Fatalf("failed rebase changed state: parent=%s finished=%t", rec.ParentID, rec.Finished)
	}
	if head, err := cl.HeadCommit("rec", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != current.ID {
		t.Fatalf("failed rebase moved branch head to %s, want %s", head.ID, current.ID)
	}

	// Resolve the same-path conflict by making the open commit's content
	// match the target, then rebase cleanly. The commit id is preserved.
	if err := cl.PutFile(open.ID, "shared.txt", []byte("target")); err != nil {
		t.Fatal(err)
	}
	clean, err := cl.DiffCommit(open.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !clean.Clean || len(clean.Conflicts) != 0 || len(clean.Unresolved) != 0 {
		t.Fatalf("resolved diff still conflicts: %+v", clean)
	}
	res, err := cl.RebaseCommit(open.ID, client.RebaseRequest{Onto: "master", ExpectedHead: current.ID})
	if err != nil {
		t.Fatalf("clean rebase: %v", err)
	}
	if !res.Rebased || res.Commit.ID != open.ID || res.Commit.ParentID != current.ID || res.Commit.Finished {
		t.Fatalf("clean rebase result = %+v", res)
	}
	if rec, err := st.LoadCommitByID(open.ID); err != nil {
		t.Fatal(err)
	} else if rec.ID != open.ID || rec.ParentID != current.ID || rec.Finished {
		t.Fatalf("clean rebase state = %+v", rec)
	}
	if head, err := cl.HeadCommit("rec", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != current.ID {
		t.Fatalf("rebase moved branch head to %s, want unchanged %s", head.ID, current.ID)
	}
}

func TestCommitRecoveryRebaseDetectsConcurrentBranchChange(t *testing.T) {
	_, st, cl := newCommitRecoveryTestClient(t)
	if err := cl.CreateRepo("race"); err != nil {
		t.Fatal(err)
	}
	base := recoveryCommit(t, cl, "race", "master", map[string]string{"f.txt": "base"})
	open, err := cl.StartCommit("race", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(open.ID, "other.txt", []byte("open")); err != nil {
		t.Fatal(err)
	}
	mover := recoveryCommit(t, cl, "race", "master", map[string]string{"moved.txt": "mover"})

	// The caller observed base but the branch moved to mover: expected-head
	// concurrency check refuses and leaves state unchanged.
	_, err = cl.RebaseCommit(open.ID, client.RebaseRequest{Onto: "master", ExpectedHead: base.ID})
	var conflict *client.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("concurrent rebase error = %T %v, want *client.ConflictError", err, err)
	}
	if conflict.Status != http.StatusConflict || conflict.Repo != "race" || conflict.Branch != "master" ||
		conflict.Expected != base.ID || conflict.Actual != mover.ID {
		t.Fatalf("stale-head conflict = %+v", conflict)
	}
	for _, want := range []string{"stale branch head", "sandman commit diff", "sandman commit rebase", "sandman commit finish", "sandman commit recover"} {
		if !strings.Contains(conflict.Message, want) {
			t.Errorf("stale-head message missing %q: %s", want, conflict.Message)
		}
	}
	if rec, err := st.LoadCommitByID(open.ID); err != nil {
		t.Fatal(err)
	} else if rec.ParentID != base.ID || rec.Finished {
		t.Fatalf("refused concurrent rebase changed state: parent=%s finished=%t", rec.ParentID, rec.Finished)
	}
	if head, err := cl.HeadCommit("race", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != mover.ID {
		t.Fatalf("refused concurrent rebase moved head to %s, want %s", head.ID, mover.ID)
	}

	// Without a stale expectation the rebase targets the branch's current
	// head inside the store lock.
	res, err := cl.RebaseCommit(open.ID, client.RebaseRequest{Onto: "master"})
	if err != nil {
		t.Fatalf("rebase onto current head: %v", err)
	}
	if !res.Rebased || res.Commit.ParentID != mover.ID || res.Commit.ID != open.ID {
		t.Fatalf("rebase result = %+v", res)
	}
}

func TestCommitRecoveryRecoverAPIStateAndConflicts(t *testing.T) {
	d, st, cl := newCommitRecoveryTestClient(t)
	if err := cl.CreateRepo("recfin"); err != nil {
		t.Fatal(err)
	}
	base := recoveryCommit(t, cl, "recfin", "master", map[string]string{"base.txt": "base"})
	open, err := cl.StartCommit("recfin", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(open.ID, "open.txt", []byte("open data")); err != nil {
		t.Fatal(err)
	}
	mover := recoveryCommit(t, cl, "recfin", "master", map[string]string{"moved.txt": "moved data"})

	// Expected-head mismatch fails as stale_head and changes nothing.
	_, err = cl.RecoverCommit(open.ID, client.RecoverRequest{ExpectedHead: base.ID})
	var stale *client.ConflictError
	if !errors.As(err, &stale) || stale.Status != http.StatusConflict || stale.Expected != base.ID || stale.Actual != mover.ID {
		t.Fatalf("recover with stale expectation = %T %+v, want stale_head expected=%s actual=%s", err, err, base.ID, mover.ID)
	}
	if cm, err := cl.InspectCommit(open.ID); err != nil {
		t.Fatal(err)
	} else if cm.Finished || cm.ParentID != base.ID {
		t.Fatalf("failed recover changed open commit: %+v", cm)
	}
	if head, err := cl.HeadCommit("recfin", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != mover.ID {
		t.Fatalf("failed recover moved head to %s, want %s", head.ID, mover.ID)
	}

	// Clean recovery rebases onto the current head, finishes, advances the
	// branch, records the description, and publishes its delivery.
	res, err := cl.RecoverCommit(open.ID, client.RecoverRequest{Description: "recovered commit"})
	if err != nil {
		t.Fatalf("recover clean commit: %v", err)
	}
	if res.Commit.ID != open.ID || !res.Commit.Finished || res.Commit.ParentID != mover.ID || res.Rebased != true {
		t.Fatalf("recover result = %+v", res)
	}
	if res.Commit.Description != "recovered commit" {
		t.Fatalf("recover description = %q", res.Commit.Description)
	}
	if head, err := cl.HeadCommit("recfin", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != open.ID {
		t.Fatalf("recover branch head = %s, want %s", head.ID, open.ID)
	}
	if cm, err := cl.InspectCommit(open.ID); err != nil {
		t.Fatal(err)
	} else if !cm.Finished || cm.ParentID != mover.ID {
		t.Fatalf("recovered commit state = %+v", cm)
	}
	if rec, ok := d.loadCommitDelivery(publicationKey("recfin", "master", open.ID)); !ok || rec.State != deliveryDelivered {
		t.Fatalf("recovered commit delivery = %+v ok=%t, want delivered", rec, ok)
	}
	if rec, err := st.LoadCommitByID(open.ID); err != nil {
		t.Fatal(err)
	} else if view := st.ResolveView(rec); view["open.txt"].Size() != uint64(len("open data")) {
		t.Fatalf("recovered head view missing open.txt: %+v", view)
	}

	// Repeating recovery on an already finished commit fails without
	// moving the head.
	if _, err := cl.RecoverCommit(open.ID, client.RecoverRequest{}); err == nil {
		t.Fatal("recover on finished commit succeeded")
	}
	if head, err := cl.HeadCommit("recfin", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != open.ID {
		t.Fatalf("duplicate recover moved head to %s", head.ID)
	}

	// Unresolved conflict: recovery answers 409 with conflicts and leaves
	// state unchanged; diff shows the unresolved path and dirty/open state.
	conflictOpen, err := cl.StartCommit("recfin", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(conflictOpen.ID, "conflict.txt", []byte("ours")); err != nil {
		t.Fatal(err)
	}
	theirs := recoveryCommit(t, cl, "recfin", "master", map[string]string{"conflict.txt": "theirs"})
	_, err = cl.RecoverCommit(conflictOpen.ID, client.RecoverRequest{})
	var rc *client.RebaseConflictError
	if !errors.As(err, &rc) {
		t.Fatalf("conflicting recover error = %T %v, want *client.RebaseConflictError", err, err)
	}
	if rc.Status != http.StatusConflict || rc.CommitID != conflictOpen.ID {
		t.Fatalf("conflict recover status/id = %d/%q", rc.Status, rc.CommitID)
	}
	if len(rc.Conflicts) != 1 || rc.Conflicts[0].Path != "conflict.txt" {
		t.Fatalf("conflict recover conflicts = %+v", rc.Conflicts)
	}
	if !strings.Contains(rc.Resolution, "sandman commit rebase") || !strings.Contains(rc.Resolution, "sandman commit recover") {
		t.Errorf("conflict resolution lacks working commands: %q", rc.Resolution)
	}
	if diff, err := cl.DiffCommit(conflictOpen.ID, ""); err != nil {
		t.Fatal(err)
	} else if diff.Clean || !diff.Open || diff.Finished || !diff.Dirty || len(diff.Unresolved) != 1 || diff.Unresolved[0] != "conflict.txt" {
		t.Fatalf("conflict diff = %+v", diff)
	}
	if cm, err := cl.InspectCommit(conflictOpen.ID); err != nil {
		t.Fatal(err)
	} else if cm.Finished || cm.ParentID != open.ID {
		t.Fatalf("failed recover changed commit: %+v", cm)
	}
	if head, err := cl.HeadCommit("recfin", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != theirs.ID {
		t.Fatalf("failed recover moved head to %s, want %s", head.ID, theirs.ID)
	}

	// Resolve it by overwriting with the target content, then recover.
	if err := cl.PutFile(conflictOpen.ID, "conflict.txt", []byte("theirs")); err != nil {
		t.Fatal(err)
	}
	res, err = cl.RecoverCommit(conflictOpen.ID, client.RecoverRequest{})
	if err != nil {
		t.Fatalf("recover after resolution: %v", err)
	}
	if !res.Commit.Finished || res.Commit.ParentID != theirs.ID || !res.Rebased {
		t.Fatalf("resolved recover result = %+v", res)
	}
	if head, err := cl.HeadCommit("recfin", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != conflictOpen.ID {
		t.Fatalf("resolved recover head = %s, want %s", head.ID, conflictOpen.ID)
	}

	// A clean open commit with no changes (not dirty, still open) also
	// advances the branch through recover.
	cleanOpen, err := cl.StartCommit("recfin", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	diff, err := cl.DiffCommit(cleanOpen.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if diff.Dirty || !diff.Open || diff.Finished || !diff.Clean {
		t.Fatalf("clean open diff state = %+v", diff)
	}
	res, err = cl.RecoverCommit(cleanOpen.ID, client.RecoverRequest{ExpectedHead: conflictOpen.ID})
	if err != nil {
		t.Fatalf("recover clean no-op commit: %v", err)
	}
	if res.Rebased || !res.Commit.Finished || res.Commit.ParentID != conflictOpen.ID {
		t.Fatalf("clean no-op recover result = %+v", res)
	}
	if head, err := cl.HeadCommit("recfin", "master"); err != nil {
		t.Fatal(err)
	} else if head.ID != cleanOpen.ID {
		t.Fatalf("clean no-op recover head = %s, want %s", head.ID, cleanOpen.ID)
	}
}

func TestCommitRecoveryDeleteModifyAndTypeConflicts(t *testing.T) {
	_, st, cl := newCommitRecoveryTestClient(t)

	// Modify/delete conflict: target deletes a path the open commit changed.
	if err := cl.CreateRepo("recdel"); err != nil {
		t.Fatal(err)
	}
	base := recoveryCommit(t, cl, "recdel", "master", map[string]string{"gone.txt": "base"})
	open, err := cl.StartCommit("recdel", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(open.ID, "gone.txt", []byte("ours")); err != nil {
		t.Fatal(err)
	}
	mover, err := cl.StartCommit("recdel", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.DeleteFile(mover.ID, "gone.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.FinishCommit(mover.ID, "", false); err != nil {
		t.Fatal(err)
	}
	diff, err := cl.DiffCommit(open.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Conflicts) != 1 || diff.Conflicts[0].Path != "gone.txt" || diff.Conflicts[0].TargetKind != "deleted" {
		t.Fatalf("delete/modify conflicts = %+v", diff.Conflicts)
	}
	if !strings.Contains(diff.Conflicts[0].Resolution, "DELETE /api/v1/commits/"+open.ID+"/files/gone.txt") {
		t.Errorf("delete/modify resolution lacks working action: %q", diff.Conflicts[0].Resolution)
	}
	if _, err := cl.RebaseCommit(open.ID, client.RebaseRequest{}); err == nil {
		t.Fatal("delete/modify rebase succeeded without resolution")
	} else {
		var rc *client.RebaseConflictError
		if !errors.As(err, &rc) || rc.Conflicts[0].Path != "gone.txt" {
			t.Fatalf("delete/modify rebase error = %T %v", err, err)
		}
	}
	if rec, err := st.LoadCommitByID(open.ID); err != nil || rec.ParentID != base.ID || rec.Finished {
		t.Fatalf("failed delete/modify rebase changed state: %+v (err %v)", rec, err)
	}
	if err := cl.DeleteFile(open.ID, "gone.txt"); err != nil {
		t.Fatal(err)
	}
	if res, err := cl.RebaseCommit(open.ID, client.RebaseRequest{}); err != nil {
		t.Fatalf("resolved delete/modify rebase: %v", err)
	} else if !res.Rebased || res.Commit.ParentID != mover.ID {
		t.Fatalf("resolved delete/modify result = %+v", res)
	}

	// Type conflict: open adds file "x", target adds "x/y"; the rebased
	// view would have both a file and a directory at x.
	if err := cl.CreateRepo("rectype"); err != nil {
		t.Fatal(err)
	}
	recoveryCommit(t, cl, "rectype", "master", map[string]string{"base.txt": "base"})
	typeOpen, err := cl.StartCommit("rectype", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(typeOpen.ID, "x", []byte("file")); err != nil {
		t.Fatal(err)
	}
	typeMover, err := cl.StartCommit("rectype", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PutFile(typeMover.ID, "x/y", []byte("nested")); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.FinishCommit(typeMover.ID, "", false); err != nil {
		t.Fatal(err)
	}
	diff, err = cl.DiffCommit(typeOpen.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if diff.Clean || len(diff.Conflicts) != 1 {
		t.Fatalf("type conflict diff = %+v", diff)
	}
	if !strings.Contains(diff.Conflicts[0].Reason, "type conflict") {
		t.Errorf("type conflict reason = %q", diff.Conflicts[0].Reason)
	}
	if _, err := cl.RebaseCommit(typeOpen.ID, client.RebaseRequest{}); err == nil {
		t.Fatal("type-conflicting rebase succeeded without resolution")
	} else {
		var rc *client.RebaseConflictError
		if !errors.As(err, &rc) || rc.Status != http.StatusConflict {
			t.Fatalf("type-conflict rebase error = %T %v", err, err)
		}
	}
	if rec, err := st.LoadCommitByID(typeOpen.ID); err != nil || rec.ParentID == typeMover.ID || rec.Finished {
		t.Fatalf("failed type-conflict rebase changed state: %+v (err %v)", rec, err)
	}
	if err := cl.DeleteFile(typeOpen.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if res, err := cl.RebaseCommit(typeOpen.ID, client.RebaseRequest{}); err != nil {
		t.Fatalf("resolved type-conflict rebase: %v", err)
	} else if !res.Rebased || res.Diff.Clean == false {
		t.Fatalf("resolved type-conflict result = %+v", res)
	}
}
