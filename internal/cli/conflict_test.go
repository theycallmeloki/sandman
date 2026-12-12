package cli

// Commit-finish conflicts at the command level: the real binary, talking
// to a stub that answers 409, must print an actionable message naming the
// expected and current heads and the retarget step, exit 1, and make no
// second finish request.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

func TestConflictCommitFinishActionable(t *testing.T) {
	const expected = "1111111111111111"
	const actual = "2222222222222222"
	finishCalls := 0
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/api/v1/commits/opencommit/finish" {
			finishCalls++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":    fmt.Sprintf("stale branch head in repo %q branch %q: expected head %q (the commit's parent), actual head %q — reparent the open commit to the current head and finish it again", "repo", "master", expected, actual),
				"code":     "stale_head",
				"repo":     "repo",
				"branch":   "master",
				"expected": expected,
				"actual":   actual,
			})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "no such route"})
	})

	ts := httptest.NewServer(h)
	defer ts.Close()
	cmd := exec.Command(binPath, "-addr", strings.TrimPrefix(ts.URL, "http://"), "commit", "finish", "opencommit")
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running %s: %v", binPath, err)
		}
		code = ee.ExitCode()
	}

	if code != 1 {
		t.Fatalf("conflict must exit 1, got %d (stderr: %s)", code, errB.String())
	}
	if finishCalls != 1 {
		t.Fatalf("conflict must not be retried automatically: %d finish requests", finishCalls)
	}
	stderr := errB.String()
	for _, want := range []string{"commit finish", "stale branch head", "repo", "master", expected, actual, "current head", "retarget", "retry"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("conflict message missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(outB.String(), "finished commit") {
		t.Errorf("conflict must not report success:\n%s", outB.String())
	}
}
