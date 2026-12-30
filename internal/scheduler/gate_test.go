package scheduler

import (
	"testing"
	"time"
)

func waitGateQueued(t *testing.T, g *Gate, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		count := 0
		for cur := g.head; cur != nil; cur = cur.next {
			count++
		}
		g.mu.Unlock()
		if count == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("gate never reached %d queued waiter(s)", n)
}

func TestGateSerializesInSpawnOrder(t *testing.T) {
	var g Gate
	cancel := make(chan struct{})
	if !g.Enter(cancel) {
		t.Fatal("first entrant refused the free slot")
	}
	order := make(chan string, 3)
	startWaiter := func(name string) {
		go func() {
			if !g.Enter(cancel) {
				order <- name + ":cancelled"
				return
			}
			order <- name
			g.Release()
		}()
	}
	startWaiter("second")
	waitGateQueued(t, &g, 1)
	startWaiter("third")
	waitGateQueued(t, &g, 2)

	g.Release()
	if got := <-order; got != "second" {
		t.Fatalf("first handed slot went to %q, want second", got)
	}
	if got := <-order; got != "third" {
		t.Fatalf("second handed slot went to %q, want third", got)
	}

	// The empty queue frees the slot for a fresh entrant.
	if !g.Enter(cancel) {
		t.Fatal("released empty gate refused a new entrant")
	}
	g.Release()
}

func TestGateQueuedCancelUnlinksAndPassesSlot(t *testing.T) {
	var g Gate
	holderCancel := make(chan struct{})
	if !g.Enter(holderCancel) {
		t.Fatal("holder refused the free slot")
	}
	queuedCancel := make(chan struct{})
	done := make(chan bool, 1)
	go func() { done <- g.Enter(queuedCancel) }()
	waitGateQueued(t, &g, 1)
	close(queuedCancel)
	select {
	case ok := <-done:
		if ok {
			t.Fatal("cancelled queued caller was handed the slot")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued cancel did not return")
	}
	// The cancelled waiter is gone; the next caller takes the slot once the
	// holder releases, and a fresh caller gets the slot directly afterwards.
	g.Release()
	nextCancel := make(chan struct{})
	if !g.Enter(nextCancel) {
		t.Fatal("next caller refused the freed slot")
	}
	g.Release()
}

func TestGateCancelRacingReleaseStillPassesSlot(t *testing.T) {
	for i := range 32 {
		var g Gate
		holderCancel := make(chan struct{})
		if !g.Enter(holderCancel) {
			t.Fatal("holder refused the free slot")
		}
		queuedCancel := make(chan struct{})
		done := make(chan bool, 1)
		go func() { done <- g.Enter(queuedCancel) }()
		waitGateQueued(t, &g, 1)
		// Race cancellation against the slot hand-off in both orders.
		close(queuedCancel)
		g.Release()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("racing cancel/release left the waiter blocked")
		}
		// Whether the waiter declined or accepted-then-released the slot,
		// the gate must remain usable: the very next caller gets it.
		finalCancel := make(chan struct{})
		if !g.Enter(finalCancel) {
			t.Fatalf("iteration %d: gate dropped the slot after cancel/release race", i)
		}
		g.Release()
	}
}

func TestGateQueuedCancelWhileHolderBusyLeavesNextWaiter(t *testing.T) {
	var g Gate
	cancel := make(chan struct{})
	if !g.Enter(cancel) {
		t.Fatal("holder refused the free slot")
	}
	cancelled := make(chan bool, 1)
	go func() {
		c := make(chan struct{})
		close(c)
		cancelled <- g.Enter(c)
	}()
	// Wait for the cancelled waiter to exit before queuing the survivor.
	select {
	case ok := <-cancelled:
		if ok {
			t.Fatal("pre-cancelled caller was handed the slot")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pre-cancelled caller blocked")
	}
	survivor := make(chan bool, 1)
	go func() { survivor <- g.Enter(make(chan struct{})) }()
	waitGateQueued(t, &g, 1)
	g.Release()
	select {
	case ok := <-survivor:
		if !ok {
			t.Fatal("surviving waiter was refused the released slot")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("surviving waiter never got the slot")
	}
	g.Release()
}

func TestGateQueuedPreCancelledEntrantDeclinesWithoutSlotLoss(t *testing.T) {
	var g Gate
	holder := make(chan struct{})
	if !g.Enter(holder) {
		t.Fatal("holder refused the free slot")
	}
	closed := make(chan struct{})
	close(closed)
	for i := range 3 {
		if g.Enter(closed) {
			t.Fatalf("pre-cancelled queued entrant %d was handed the held slot", i)
		}
	}
	// The declined entrants must not wedge or consume the queue: releasing
	// the holder leaves the gate usable by the next live waiter.
	g.Release()
	live := make(chan struct{})
	if !g.Enter(live) {
		t.Fatal("gate stayed wedged after queued pre-cancelled entrants declined")
	}
	g.Release()
}

func TestPipelineGates(t *testing.T) {
	var a, b PipelineGates
	g := a.For("one")
	if a.For("one") != g || a.For("two") == g || b.For("one") == g {
		t.Fatal("expected one gate per pipeline and daemon")
	}
}
