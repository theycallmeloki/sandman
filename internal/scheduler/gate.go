package scheduler

import "sync"

// Gate serializes one pipeline's jobs in spawn order: strictly one job holds
// the slot at a time and the slot passes to the oldest waiter. enter queues a
// caller and blocks until the slot is handed off or its cancel channel closes;
// release hands the slot to the next waiter or frees it when the queue is
// empty.
//
// The queued-cancel/hand-off race is part of the contract: a cancel that
// races the slot hand-off must pass the slot on rather than drop it, so the
// next waiter still runs.
type Gate struct {
	mu   sync.Mutex
	head *gateNode // the next waiter to receive the slot
	tail *gateNode
	held bool // the slot is taken by a running job
}

type gateNode struct {
	ch   chan struct{}
	next *gateNode
}

// Enter queues the caller and blocks until it is handed the slot. It returns
// false when cancel closed while queued (or raced the slot hand-off): the
// caller never ran, and the slot was released or passed on.
func (g *Gate) Enter(cancel <-chan struct{}) bool {
	n := &gateNode{ch: make(chan struct{})}
	g.mu.Lock()
	if g.tail != nil {
		g.tail.next = n
	} else {
		g.head = n
	}
	g.tail = n
	start := false
	if !g.held {
		// the gate is free: hand the slot to this caller immediately
		g.held = true
		g.head = n.next
		if g.head == nil {
			g.tail = nil
		}
		start = true
	}
	g.mu.Unlock()
	if !start {
		select {
		case <-n.ch:
		case <-cancel:
			// cancelled while queued: unlink so the slot reaches the next
			// waiter when the current holder releases it. If the holder
			// released at the same instant (both channels ready and the
			// select picked cancellation), the node is already unlinked and
			// the slot was handed to THIS caller: pass it on instead of
			// dropping it.
			if !g.remove(n) {
				g.Release()
			}
			return false
		}
	}
	return true
}

// remove unlinks a still-queued node; the callers behind it move up. It
// reports whether the node was still queued — false means the slot had
// already been handed to it (release popped it).
func (g *Gate) remove(n *gateNode) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	var prev *gateNode
	for cur := g.head; cur != nil; cur = cur.next {
		if cur == n {
			if prev != nil {
				prev.next = cur.next
			} else {
				g.head = cur.next
			}
			if g.tail == cur {
				g.tail = prev
			}
			return true
		}
		prev = cur
	}
	return false
}

// Release hands the slot to the next queued caller, or frees it when the
// queue is empty.
func (g *Gate) Release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.head != nil {
		n := g.head
		g.head = n.next
		if g.head == nil {
			g.tail = nil
		}
		close(n.ch)
		return
	}
	g.held = false
}

// PipelineGates assigns one FIFO gate per pipeline within a daemon.
// The zero value is ready to use.
type PipelineGates struct {
	mu    sync.Mutex
	gates map[string]*Gate
}

func (g *PipelineGates) For(pipeline string) *Gate {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gates == nil {
		g.gates = make(map[string]*Gate)
	}
	if g.gates[pipeline] == nil {
		g.gates[pipeline] = new(Gate)
	}
	return g.gates[pipeline]
}
