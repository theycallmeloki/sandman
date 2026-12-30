package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"sync"
	"time"
)

type Tracker struct {
	mu            sync.Mutex
	draining      bool
	active        int
	containers    map[string]struct{}
	killContainer func(string)
}

func NewTracker() *Tracker {
	return &Tracker{
		containers: map[string]struct{}{},
		killContainer: func(name string) {
			_ = exec.Command("docker", "kill", name).Run()
		},
	}
}

func (t *Tracker) isDraining() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.draining
}

func (t *Tracker) CanAccept() bool {
	return !t.isDraining()
}

func (t *Tracker) BeginDrain() {
	t.mu.Lock()
	t.draining = true
	t.mu.Unlock()
}

func (t *Tracker) begin(cname string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.draining {
		return false
	}
	t.active++
	if cname != "" {
		t.containers[cname] = struct{}{}
	}
	return true
}

func (t *Tracker) done(cname string) {
	t.mu.Lock()
	if t.active > 0 {
		t.active--
	}
	if cname != "" {
		delete(t.containers, cname)
	}
	t.mu.Unlock()
}

func (t *Tracker) Snapshot() (int, []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	names := make([]string, 0, len(t.containers))
	for name := range t.containers {
		names = append(names, name)
	}
	return t.active, names
}

func (t *Tracker) WriteDraining(w http.ResponseWriter) {
	active, _ := t.Snapshot()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": "worker draining: not accepting new work", "code": "worker_draining",
		"draining": true, "inFlight": active,
	})
}

func (t *Tracker) Wait(ctx context.Context) bool {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		active, _ := t.Snapshot()
		if active == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func (t *Tracker) KillActive() int {
	_, names := t.Snapshot()
	for _, name := range names {
		if t.killContainer != nil {
			t.killContainer(name)
			t.killContainer(name + "-err")
		}
	}
	return len(names)
}
