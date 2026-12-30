package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWorkerShutdownTrackerDraining(t *testing.T) {
	tracker := NewTracker()
	var mu sync.Mutex
	var killed []string
	tracker.killContainer = func(name string) {
		mu.Lock()
		killed = append(killed, name)
		mu.Unlock()
	}
	if !tracker.begin("sandman-job-1") {
		t.Fatal("tracker rejected work before draining")
	}
	tracker.BeginDrain()
	if tracker.CanAccept() || tracker.begin("sandman-job-2") {
		t.Fatal("tracker accepted work after draining")
	}
	rec := httptest.NewRecorder()
	tracker.WriteDraining(rec)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"worker_draining"`) {
		t.Fatalf("draining rejection = %d %s", rec.Code, rec.Body.String())
	}
	handler := Executor{Name: "worker-a", Tracker: tracker}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(`{}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "worker draining") {
		t.Fatalf("tracked handler draining = %d %s", rec.Code, rec.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if tracker.Wait(ctx) {
		t.Fatal("wait completed while work was in-flight")
	}
	if n := tracker.KillActive(); n != 1 {
		t.Fatalf("killActive = %d, want 1", n)
	}
	mu.Lock()
	if len(killed) != 2 || killed[0] != "sandman-job-1" || killed[1] != "sandman-job-1-err" {
		t.Fatalf("killed containers = %v", killed)
	}
	mu.Unlock()
	tracker.done("sandman-job-1")
	if !tracker.Wait(ctx) {
		t.Fatal("wait did not complete after in-flight finished")
	}
}
