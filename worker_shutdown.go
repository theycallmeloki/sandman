package main

// Worker graceful shutdown support: a draining gate rejects new exec/service
// work with a structured 503, tracks in-flight attempts and their container
// names, waits for natural completion up to the configured grace, kills any
// remaining containers, and deregisters the host so the control plane drops
// its placement leases/state.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	cachepkg "sandman/internal/cache"
	"sandman/internal/execution"
)

type workerShutdownTracker struct {
	mu            sync.Mutex
	draining      bool
	active        int
	containers    map[string]struct{}
	killContainer func(string)
}

func newWorkerShutdownTracker() *workerShutdownTracker {
	return &workerShutdownTracker{
		containers: map[string]struct{}{},
		killContainer: func(name string) {
			_ = exec.Command("docker", "kill", name).Run()
		},
	}
}

func (t *workerShutdownTracker) isDraining() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.draining
}

func (t *workerShutdownTracker) canAccept() bool {
	return !t.isDraining()
}

func (t *workerShutdownTracker) beginDrain() {
	t.mu.Lock()
	t.draining = true
	t.mu.Unlock()
}

func (t *workerShutdownTracker) begin(cname string) bool {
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

func (t *workerShutdownTracker) done(cname string) {
	t.mu.Lock()
	if t.active > 0 {
		t.active--
	}
	if cname != "" {
		delete(t.containers, cname)
	}
	t.mu.Unlock()
}

func (t *workerShutdownTracker) snapshot() (int, []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	names := make([]string, 0, len(t.containers))
	for name := range t.containers {
		names = append(names, name)
	}
	return t.active, names
}

func (t *workerShutdownTracker) writeDraining(w http.ResponseWriter) {
	active, _ := t.snapshot()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": "worker draining: not accepting new work", "code": "worker_draining",
		"draining": true, "inFlight": active,
	})
}

func (t *workerShutdownTracker) wait(ctx context.Context) bool {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		active, _ := t.snapshot()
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

func (t *workerShutdownTracker) killActive() int {
	_, names := t.snapshot()
	for _, name := range names {
		if t.killContainer != nil {
			t.killContainer(name)
			t.killContainer(name + "-err")
		}
	}
	return len(names)
}

func deregisterHost(control, name string, auth authConfig, workerToken string) error {
	if strings.TrimSpace(control) == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete,
		strings.TrimRight(control, "/")+"/api/v1/hosts/"+name, nil)
	if err != nil {
		return err
	}
	auth.apply(req)
	applyWorkerToken(req, workerToken)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(http.MaxBytesReader(nil, resp.Body, 512))
		return &workerDeregisterError{Status: resp.StatusCode, Body: strings.TrimSpace(buf.String())}
	}
	return nil
}

type workerDeregisterError struct {
	Status int
	Body   string
}

func (e *workerDeregisterError) Error() string {
	if e.Body == "" {
		return "host deregister failed"
	}
	return "host deregister failed: " + e.Body
}

// trackedWorkerExecHandlerWithDownloader wires worker shutdown draining into
// the existing exec handler. Rejections happen before body decoding or any
// container start; admitted requests count as in-flight until completion.
// workerExecHandlerWithDownloaderAndTracker is the worker exec handler with
// a streaming input downloader and the shutdown draining tracker. A nil
// cache/downloader keeps the historical inline/cache-ref behavior; a nil
// tracker disables draining checks.
func workerExecHandlerWithDownloaderAndTracker(nodeName, token string, c *cachepkg.Cache, dl *inputDownloader, tracker *workerShutdownTracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !workerTokenOK(r, token) {
			rejectWorkerToken(w)
			return
		}
		if tracker != nil && !tracker.canAccept() {
			tracker.writeDraining(w)
			return
		}
		var req execution.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if tracker != nil {
			if !tracker.begin(req.Cname) {
				tracker.writeDraining(w)
				return
			}
			defer tracker.done(req.Cname)
		}
		if req.Stream {
			serveExecStreamWithDownloader(w, r, nodeName, req, c, dl)
			return
		}
		writeJSON(w, runExecToWithDownload(nodeName, req, nil, c, dl, r.Context()))
	}
}
