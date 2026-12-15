package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
)

type cliRecoveryExit struct{ code int }

// runCommitRecoveryCLI drives the real commit commands in-process against
// an HTTP server while capturing stdout/stderr and the die exit code.
func runCommitRecoveryCLI(t *testing.T, srv *httptest.Server, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	oldAddr, oldExit := addr, exitFunc
	oldStdout, oldStderr := os.Stdout, os.Stderr
	outF, err := os.CreateTemp(t.TempDir(), "stdout-")
	if err != nil {
		t.Fatal(err)
	}
	errF, err := os.CreateTemp(t.TempDir(), "stderr-")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outF, errF
	addr = strings.TrimPrefix(srv.URL, "http://")
	exitFunc = func(c int) { panic(cliRecoveryExit{code: c}) }
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
		exitFunc, addr = oldExit, oldAddr
		os.Remove(outF.Name())
		os.Remove(errF.Name())
	}()

	commitCmd := newCommitCmd()
	registerCommitRecoveryCommands(commitCmd)
	root := &cobra.Command{Use: "sandman", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(commitCmd)
	root.SetArgs(append([]string{"commit"}, args...))
	code = 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(cliRecoveryExit); ok {
					code = e.code
					return
				}
				t.Fatalf("unexpected panic: %v", r)
			}
		}()
		if err := root.Execute(); err != nil {
			t.Fatalf("execute %v: %v", args, err)
		}
	}()
	if err := outF.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errF.Close(); err != nil {
		t.Fatal(err)
	}
	outB, err := os.ReadFile(outF.Name())
	if err != nil {
		t.Fatal(err)
	}
	errB, err := os.ReadFile(errF.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(outB), string(errB), code
}

func TestCommitDiffCLIShowsConflicts(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.CommitDiff{
			CommitID:    "c1",
			Repo:        "repo",
			Branch:      "master",
			ParentID:    "p1",
			TargetRef:   "master",
			TargetHead:  "h2",
			CurrentHead: "h2",
			HeadMoved:   true,
			Open:        true,
			Dirty:       true,
			Clean:       false,
			Changes:     []client.CommitChange{{Path: "shared.txt", Kind: "modified"}},
			Conflicts: []client.CommitConflict{{
				Path:       "shared.txt",
				Reason:     "both changed path to different content",
				Resolution: "overwrite shared.txt and rerun `sandman commit rebase c1 --onto master`",
			}},
			Unresolved: []string{"shared.txt"},
			Resolution: "resolve conflicts then rerun `sandman commit rebase c1 --onto master`",
		})
	}))
	defer srv.Close()
	out, errOut, code := runCommitRecoveryCLI(t, srv, "diff", "c1", "--against", "master")
	if code != 0 {
		t.Fatalf("diff exit %d, stderr %q", code, errOut)
	}
	if gotMethod != "GET" || gotPath != "/api/v1/commits/c1/diff" || gotQuery != "against=master" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
	for _, want := range []string{"commit c1", "shared.txt", "conflicts (1)", "resolve:", "sandman commit rebase", "next:"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff stdout missing %q:\n%s", want, out)
		}
	}
}

func TestCommitRebaseCLIConflictAndClean(t *testing.T) {
	mode := "conflict"
	var gotReq client.RebaseRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/commits/c1/rebase" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		if mode == "conflict" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":      "rebase conflict for commit c1 on shared.txt — resolve then rerun `sandman commit rebase c1 --onto master`",
				"code":       "rebase_conflict",
				"commitId":   "c1",
				"repo":       "repo",
				"branch":     "master",
				"parentId":   "p1",
				"targetHead": "h2",
				"conflicts": []client.CommitConflict{{
					Path:       "shared.txt",
					Reason:     "both changed path to different content",
					Resolution: "overwrite shared.txt then rerun `sandman commit rebase c1 --onto master`",
				}},
				"unresolved": []string{"shared.txt"},
				"resolution": "resolve the conflict and rerun `sandman commit rebase c1 --onto master` or `sandman commit recover c1`",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(client.RebaseResult{
			Rebased: true,
			Commit:  client.Commit{ID: "c1", Repo: "repo", Branch: "master", ParentID: "h2", Started: true},
			Diff:    client.CommitDiff{CommitID: "c1", TargetHead: "h2", Clean: true},
		})
	}))
	defer srv.Close()

	out, errOut, code := runCommitRecoveryCLI(t, srv, "rebase", "c1", "--onto", "master", "--expect", "h2")
	if code != 1 {
		t.Fatalf("conflicting rebase exit %d, want 1 (stdout %q stderr %q)", code, out, errOut)
	}
	if gotReq.Onto != "master" || gotReq.ExpectedHead != "h2" {
		t.Fatalf("rebase request = %+v", gotReq)
	}
	for _, want := range []string{"commit rebase", "shared.txt", "unresolved conflicts", "resolve:", "sandman commit rebase c1 --onto master", "next:"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("rebase conflict stderr missing %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(out, "rebased commit") {
		t.Errorf("conflicting rebase reported success: %q", out)
	}

	mode = "clean"
	out, errOut, code = runCommitRecoveryCLI(t, srv, "rebase", "c1", "--onto", "master", "--expect", "h2")
	if code != 0 {
		t.Fatalf("clean rebase exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "rebased commit c1 onto h2") {
		t.Errorf("clean rebase stdout = %q", out)
	}
}

func TestCommitRecoverCLICleanConflictAndStaleHead(t *testing.T) {
	mode := "clean"
	var gotReq client.RecoverRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/commits/c1/recover" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "clean":
			_ = json.NewEncoder(w).Encode(client.RecoverResult{
				Commit:  client.Commit{ID: "c1", Repo: "repo", Branch: "master", ParentID: "h2", Started: true, Finished: true},
				Diff:    client.CommitDiff{CommitID: "c1", TargetHead: "h2", Clean: true},
				Rebased: true,
			})
		case "conflict":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":      "rebase conflict for commit c1",
				"code":       "rebase_conflict",
				"commitId":   "c1",
				"repo":       "repo",
				"branch":     "master",
				"targetHead": "h2",
				"conflicts": []client.CommitConflict{{
					Path:       "conflict.txt",
					Reason:     "both changed path to different content",
					Resolution: "overwrite conflict.txt then rerun `sandman commit rebase c1 --onto master`",
				}},
				"resolution": "resolve the conflict and rerun `sandman commit rebase c1 --onto master` or `sandman commit recover c1`",
			})
		case "stale":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":    fmt.Sprintf("stale branch head in repo %q branch %q for commit c1: expected head %q, actual head %q — inspect with `sandman commit diff c1 --against master`, rebase with `sandman commit rebase c1 --onto master --expect %s`, then finish with `sandman commit finish c1` (or recover in one step with `sandman commit recover c1 --expect %s`)", "repo", "master", "h1", "h3", "h3", "h3"),
				"code":     "stale_head",
				"repo":     "repo",
				"branch":   "master",
				"expected": "h1",
				"actual":   "h3",
			})
		}
	}))
	defer srv.Close()

	// Clean finish/recover advances the intended state.
	out, errOut, code := runCommitRecoveryCLI(t, srv, "recover", "c1", "--expect", "h2")
	if code != 0 {
		t.Fatalf("recover clean exit %d, stderr %q", code, errOut)
	}
	if gotReq.ExpectedHead != "h2" {
		t.Fatalf("recover request = %+v", gotReq)
	}
	if !strings.Contains(out, "recovered and finished commit c1 on repo@master") || !strings.Contains(out, "rebased=true") {
		t.Errorf("recover stdout = %q", out)
	}

	// Unresolved conflicts exit 1 with actionable paths and commands.
	mode = "conflict"
	out, errOut, code = runCommitRecoveryCLI(t, srv, "recover", "c1")
	if code != 1 {
		t.Fatalf("conflict recover exit %d, want 1", code)
	}
	for _, want := range []string{"commit recover", "conflict.txt", "unresolved conflicts", "sandman commit rebase c1 --onto master", "sandman commit recover c1"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("conflict recover stderr missing %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(out, "finished commit") {
		t.Errorf("conflicting recover reported success: %q", out)
	}

	// A concurrent branch change names the exact working commands.
	mode = "stale"
	out, errOut, code = runCommitRecoveryCLI(t, srv, "recover", "c1", "--expect", "h1")
	if code != 1 {
		t.Fatalf("stale recover exit %d, want 1", code)
	}
	for _, want := range []string{
		"commit recover", "stale branch head", "expected head h1", "current head h3",
		"sandman commit diff c1 --against master",
		"sandman commit rebase c1 --onto master --expect h3",
		"sandman commit finish c1",
		"sandman commit recover c1 --expect h3",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stale recover stderr missing %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(out, "finished commit") {
		t.Errorf("stale recover reported success: %q", out)
	}
}
