package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sandman/client"
)

func TestGCCLIDryRunAndConfirmation(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	var postedGC atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/gc/plan":
			_ = json.NewEncoder(w).Encode(client.GCPlan{
				GeneratedAt:             "2026-01-01T00:00:00Z",
				DryRun:                  true,
				ReclaimableKnown:        true,
				EstimatedReclaimBytes:   42,
				EstimatedReclaimObjects: 2,
				EstimatedBlobBytes:      30,
				EstimatedBlobObjects:    1,
				EstimatedScratchBytes:   12,
				EstimatedScratchObjects: 1,
				BlobCandidates:          []client.GCBlobCandidate{{SHA: "aa", Bytes: 30, Reason: "unreferenced"}},
				ScratchCandidates:       []client.GCScratchCandidate{{JobID: "j1", Pipeline: "p", Category: "out", Bytes: 12, Reason: "expired_terminal_job_scratch"}},
				Reachability:            client.GCReachability{BranchHeads: client.GCReachSource{Roots: 1, ProtectedObjects: 1, ProtectedBytes: 10}},
			})
		case "/api/v1/gc":
			postedGC.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr = strings.TrimPrefix(srv.URL, "http://")

	if _, err := runCLICommand(t, newGCCmd()); err == nil {
		t.Fatal("gc without --dry-run or --yes succeeded")
	}
	if _, err := runCLICommand(t, newGCCmd(), "--dry-run", "--yes"); err == nil {
		t.Fatal("gc --dry-run --yes succeeded")
	}
	out, err := runCLICommand(t, newGCCmd(), "--dry-run", "--json")
	if err != nil {
		t.Fatalf("gc --dry-run --json: %v", err)
	}
	for _, want := range []string{`"dryRun": true`, `"blobCandidates"`, `"scratchCandidates"`, `"estimatedReclaimBytes": 42`, `"reachability"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("gc --dry-run --json missing %s: %s", want, out)
		}
	}
	out, err = runCLICommand(t, newGCCmd(), "--dry-run")
	if err != nil {
		t.Fatalf("gc --dry-run: %v", err)
	}
	for _, want := range []string{"gc reclaim plan", "blob aa", "scratch job=j1", "protected reachability"} {
		if !strings.Contains(out, want) {
			t.Fatalf("gc --dry-run output missing %q: %s", want, out)
		}
	}
	if postedGC.Load() {
		t.Fatal("gc --dry-run invoked real garbage collection")
	}
	if _, err = runCLICommand(t, newGCCmd(), "--yes"); err != nil {
		t.Fatalf("gc --yes: %v", err)
	}
	if !postedGC.Load() {
		t.Fatal("gc --yes did not invoke real garbage collection")
	}
	out, err = runCLICommand(t, newGCCmd(), "--yes", "--json")
	if err != nil || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("gc --yes --json: %v out=%s", err, out)
	}
}
