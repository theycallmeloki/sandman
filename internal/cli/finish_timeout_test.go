package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
)

// slowFinishStreamServer holds the finish response open past the client's
// finish-timeout flag, then delegates to the streaming upload stub so the
// commit finishes server-side after the client has given up.
type slowFinishStreamServer struct {
	*cliStreamServer
	finishDelay time.Duration
	finishDone  chan struct{}
	deleteCalls atomic.Int32
}

func newSlowFinishStreamServer(delay time.Duration) *slowFinishStreamServer {
	return &slowFinishStreamServer{
		cliStreamServer: newCLIStreamServer(),
		finishDelay:     delay,
		finishDone:      make(chan struct{}),
	}
}

func (s *slowFinishStreamServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/finish") {
		time.Sleep(s.finishDelay)
		defer close(s.finishDone)
	}
	if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/commits/") {
		s.deleteCalls.Add(1)
	}
	s.cliStreamServer.ServeHTTP(w, r)
}

func TestCLIPutFinishTimeoutPreservesCommitAndHintsRecovery(t *testing.T) {
	state := newSlowFinishStreamServer(200 * time.Millisecond)
	srv := httptest.NewServer(state)
	defer srv.Close()
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(src, []byte("uploaded-tree-file"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, errOut, code := runCLIStream(t, srv, "put", "--no-progress", "--finish-timeout", "40ms", src, "in@master:a.bin")
	if code == 0 {
		t.Fatalf("put with a timed-out finish succeeded: stdout=%q stderr=%q", out, errOut)
	}
	select {
	case <-state.finishDone:
	case <-time.After(5 * time.Second):
		t.Fatal("finish handler did not complete")
	}

	if strings.Contains(errOut, "discarded") {
		t.Fatalf("timed-out finish reported the commit as discarded: %q", errOut)
	}
	if !strings.Contains(errOut, "timed out") {
		t.Fatalf("stderr does not identify the finish timeout: %q", errOut)
	}
	if strings.Contains(out, "wrote ") {
		t.Fatalf("timed-out finish reported success output: %q", out)
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	if len(state.commits) != 1 {
		t.Fatalf("timed-out finish deleted or lost the commit: commits=%d", len(state.commits))
	}
	var cmID string
	for id, cm := range state.commits {
		cmID = id
		if got := string(cm.files["a.bin"]); got != "uploaded-tree-file" {
			t.Fatalf("uploaded file lost after finish timeout: %q", got)
		}
	}
	if got := state.deleteCalls.Load(); got != 0 {
		t.Fatalf("timed-out finish issued %d commit delete request(s), want 0", got)
	}
	for _, want := range []string{
		"preserved",
		"sandman commit inspect " + cmID,
		"sandman commit finish " + cmID,
		"sandman commit delete " + cmID,
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr missing recovery hint %q:\n%s", want, errOut)
		}
	}
}

func TestCLICommitFinishTimeoutFlagPreservesCommit(t *testing.T) {
	var finishCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/commits/c1/finish" {
			http.NotFound(w, r)
			return
		}
		finishCalls.Add(1)
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.Commit{ID: "c1", Repo: "repo", Branch: "master", Started: true, Finished: true})
	}))
	defer srv.Close()

	out, errOut, code := runCommitRecoveryCLI(t, srv, "finish", "c1", "--finish-timeout", "40ms")
	if code != 1 {
		t.Fatalf("commit finish timeout exit = %d, want 1; stdout=%q stderr=%q", code, out, errOut)
	}
	if finishCalls.Load() != 1 {
		t.Fatalf("finish requests = %d, want 1", finishCalls.Load())
	}
	if strings.Contains(errOut, "discarded") {
		t.Fatalf("timed-out commit finish reported discard: %q", errOut)
	}
	for _, want := range []string{
		"timed out",
		"preserved",
		"c1",
		"sandman commit inspect c1",
		"sandman commit finish c1",
		"sandman commit delete c1",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr missing %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(out, "finished commit") {
		t.Fatalf("timed-out commit finish reported success: %q", out)
	}

	// A non-positive deadline is a usage error before any request.
	out, errOut, code = runCommitRecoveryCLI(t, srv, "finish", "c1", "--finish-timeout", "0s")
	if code != 2 {
		t.Fatalf("commit finish --finish-timeout 0s exit = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
	}
	if finishCalls.Load() != 1 {
		t.Fatalf("invalid timeout still sent a finish request: %d", finishCalls.Load())
	}
}
