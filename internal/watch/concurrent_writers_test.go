package watch

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// gatedWritersRemote extends the watch test fake so two simultaneous writers
// both open their commit against the same head before either finishes.
// The second finish then deterministically hits the stale-head conflict.
type gatedWritersRemote struct {
	*fakeRemote
	mu         sync.Mutex
	started    int
	allStarted chan struct{}
	once       sync.Once
}

func (g *gatedWritersRemote) StartCommit(repo, branch, description string) (string, error) {
	id, err := g.fakeRemote.StartCommit(repo, branch, description)
	if err == nil {
		g.mu.Lock()
		g.started++
		if g.started == 2 {
			g.once.Do(func() { close(g.allStarted) })
		}
		g.mu.Unlock()
	}
	return id, err
}

func (g *gatedWritersRemote) FinishCommit(commitID, description string) (string, error) {
	select {
	case <-g.allStarted:
	case <-time.After(5 * time.Second):
		return "", errors.New("timed out waiting for both writers to start")
	}
	return g.fakeRemote.FinishCommit(commitID, description)
}

// TestWatchSimultaneousWritersConverge is combination 10 (watch x
// simultaneous writers): a stale-head conflict abandons only the open commit
// and never loses either writer's local changes; retrying from the new head
// merges both revisions and subsequent reconciliations/restarts converge
// without duplicate commits.
func TestWatchSimultaneousWritersConverge(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	writeSource(t, rootA, "a.txt", "from-a")
	writeSource(t, rootB, "b.txt", "from-b")

	remote := &gatedWritersRemote{fakeRemote: newFakeRemote(), allStarted: make(chan struct{})}
	engA := newTestEngine(t, rootA, remote, nil)
	engB := newTestEngine(t, rootB, remote, nil)

	type outcome struct {
		eng *Engine
		res Result
		err error
	}
	ch := make(chan outcome, 2)
	go func() {
		res, err := engA.Sync()
		ch <- outcome{engA, res, err}
	}()
	go func() {
		res, err := engB.Sync()
		ch <- outcome{engB, res, err}
	}()

	var outs []outcome
	for range 2 {
		select {
		case o := <-ch:
			outs = append(outs, o)
		case <-time.After(5 * time.Second):
			t.Fatal("simultaneous writer Sync did not complete")
		}
	}

	var winner, loser *Engine
	conflicts := 0
	for _, o := range outs {
		switch {
		case o.err == nil && o.res.Published:
			if winner != nil {
				t.Fatalf("both simultaneous writers published the same head: %+v", outs)
			}
			winner = o.eng
		case errors.Is(o.err, ErrConflict) && !o.res.Published:
			conflicts++
			loser = o.eng
		default:
			t.Fatalf("unexpected simultaneous Sync outcome: res=%+v err=%v", o.res, o.err)
		}
	}
	if winner == nil || loser == nil || conflicts != 1 {
		t.Fatalf("simultaneous writers winner=%v loser=%v conflicts=%d, want one winner and one stale-head conflict", winner != nil, loser != nil, conflicts)
	}
	if remote.finishedCount("in") != 1 || remote.openCommitCount() != 0 {
		t.Fatalf("after conflict: finished=%d open=%d, want 1 finished and 0 open", remote.finishedCount("in"), remote.openCommitCount())
	}
	if eng := loser.State(); eng.Pending != nil {
		t.Fatalf("loser journal kept abandoned pending commit: %+v", eng.Pending)
	}

	// The next reconciliation retries from the new head and re-publishes the
	// loser's local change on top of the winner's revision.
	res, err := loser.Sync()
	if err != nil || !res.Published {
		t.Fatalf("loser retry = %+v, %v; want published", res, err)
	}
	if remote.finishedCount("in") != 2 || remote.openCommitCount() != 0 {
		t.Fatalf("after retry: finished=%d open=%d, want 2 finished and 0 open", remote.finishedCount("in"), remote.openCommitCount())
	}
	view := remote.headView(t, "in", "master")
	if string(view["data/a.txt"]) != "from-a" || string(view["data/b.txt"]) != "from-b" {
		t.Fatalf("converged head view = %v, want both writers' local changes", view)
	}

	// Further reconciliations from both engines and after a restart publish
	// nothing new: the branch converged and neither writer loses state.
	for _, eng := range []*Engine{engA, engB} {
		res, err := eng.Sync()
		if err != nil || res.Published {
			t.Fatalf("steady-state Sync = %+v, %v; want no publication", res, err)
		}
	}
	for _, root := range []string{rootA, rootB} {
		eng := newTestEngine(t, root, remote, nil)
		res, err := eng.Sync()
		if err != nil || res.Published {
			t.Fatalf("restart Sync = %+v, %v; want no publication", res, err)
		}
	}
	if remote.finishedCount("in") != 2 || remote.openCommitCount() != 0 {
		t.Fatalf("after reconciliation: finished=%d open=%d, want 2 finished and 0 open", remote.finishedCount("in"), remote.openCommitCount())
	}
}
