package main

// The commit-finish conflict surface: a finish refused because the branch
// head moved is a conflict (409), not a validation error or an internal
// failure. The API says so with a stable typed body, the client exposes a
// typed *client.ConflictError, and the MCP tool reports the actionable
// identities instead of a generic error.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// seedStaleConflict opens two commits on the same branch, finishes the
// second (moving the head), and returns the still-open first commit with
// its expected (parent) and actual (new head) ids.
func seedStaleConflict(t *testing.T, st *store.Store) (open client.Commit, expected, actual string) {
	t.Helper()
	if err := st.CreateRepo("conflict"); err != nil {
		t.Fatalf("create repo: %v", err)
	}
	base, err := st.StartCommit("conflict", "master", "")
	if err != nil {
		t.Fatalf("start base commit: %v", err)
	}
	if _, err := st.FinishCommit(base.ID, "", false); err != nil {
		t.Fatalf("finish base commit: %v", err)
	}
	open, err = st.StartCommit("conflict", "master", "")
	if err != nil {
		t.Fatalf("start open commit: %v", err)
	}
	current, err := st.StartCommit("conflict", "master", "")
	if err != nil {
		t.Fatalf("start current commit: %v", err)
	}
	if _, err := st.FinishCommit(current.ID, "", false); err != nil {
		t.Fatalf("finish current commit: %v", err)
	}
	return open, base.ID, current.ID
}

// TestConflictFinishAPIUses409 pins the wire contract: finishing a commit
// whose parent is no longer the branch head answers 409 with a stable
// JSON body naming repo, branch, expected, and actual — never 400/404/500
// — and leaves the commit open.
func TestConflictFinishAPIUses409(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st}
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	open, expected, actual := seedStaleConflict(t, st)

	req, err := http.NewRequest("POST", srv.URL+"/api/v1/commits/"+open.ID+"/finish", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("finish request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale-head finish must answer 409, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("conflict body must be JSON, got Content-Type %q", ct)
	}
	var body struct {
		Error    string `json:"error"`
		Code     string `json:"code"`
		Repo     string `json:"repo"`
		Branch   string `json:"branch"`
		Expected string `json:"expected"`
		Actual   string `json:"actual"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode conflict body: %v", err)
	}
	if body.Code != "stale_head" {
		t.Errorf("stable code = %q, want %q", body.Code, "stale_head")
	}
	if body.Repo != "conflict" || body.Branch != "master" {
		t.Errorf("conflict names repo/branch %q/%q, want conflict/master", body.Repo, body.Branch)
	}
	if body.Expected != expected || body.Actual != actual {
		t.Errorf("conflict heads = %q/%q, want %q/%q", body.Expected, body.Actual, expected, actual)
	}
	if !strings.Contains(body.Error, "stale branch head") {
		t.Errorf("conflict message %q lacks the stale-head explanation", body.Error)
	}

	cm, err := st.InspectCommit(open.ID)
	if err != nil {
		t.Fatalf("inspect open commit: %v", err)
	}
	if cm.Finished {
		t.Fatal("a refused finish must leave the commit open")
	}
}

// TestConflictClientTypedError pins the client contract: a 409 decodes to
// *client.ConflictError with the stale-head identities while the message
// survives, and a 404 stays a plain not-found *client.Error (never a
// conflict). The conflict also still matches *client.Error through
// unwrapping, so status/message callers keep working.
func TestConflictClientTypedError(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st}
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	open, expected, actual := seedStaleConflict(t, st)
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"))

	_, err := cl.FinishCommit(open.ID, "", false)
	var conflict *client.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("stale-head finish error is %T, want *client.ConflictError: %v", err, err)
	}
	if conflict.Status != http.StatusConflict {
		t.Errorf("conflict status = %d, want 409", conflict.Status)
	}
	if conflict.Repo != "conflict" || conflict.Branch != "master" {
		t.Errorf("conflict names repo/branch %q/%q, want conflict/master", conflict.Repo, conflict.Branch)
	}
	if conflict.Expected != expected || conflict.Actual != actual {
		t.Errorf("conflict heads = %q/%q, want %q/%q", conflict.Expected, conflict.Actual, expected, actual)
	}
	if !strings.Contains(conflict.Message, "stale branch head") || !strings.Contains(conflict.Error(), conflict.Message) {
		t.Errorf("conflict must still carry the server message, got %q", conflict.Message)
	}
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Message != conflict.Message {
		t.Errorf("conflict must unwrap to *client.Error with status/message, got %v", apiErr)
	}

	_, err = cl.FinishCommit("0000000000000000", "", false)
	var notFound *client.Error
	if !errors.As(err, &notFound) || notFound.Status != http.StatusNotFound {
		t.Fatalf("missing commit error = %v, want a 404 *client.Error", err)
	}
	var notConflict *client.ConflictError
	if errors.As(err, &notConflict) {
		t.Fatalf("not-found error must not be a ConflictError: %v", err)
	}
}

// TestMCPCommitFinishConflict pins the MCP contract: a stale-head finish
// is a tool error carrying repo, branch, and both heads plus the retarget
// instruction — not a generic internal error.
func TestMCPCommitFinishConflict(t *testing.T) {
	d, addr, cleanup := setupTestDaemon(t)
	defer cleanup()

	open, expected, actual := seedStaleConflict(t, d.store)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sr, msgPath := connectSSE(ctx, t, fmt.Sprintf("http://%s/mcp/sse", addr))
	defer sr.resp.Body.Close()
	msgURL := fmt.Sprintf("http://%s%s", addr, msgPath)

	resp, err := postMessage(t, msgURL, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "commit_finish",
			"arguments": map[string]any{"commit_id": open.ID},
		},
	})
	if err != nil {
		t.Fatalf("commit_finish POST: %v", err)
	}
	defer resp.Body.Close()

	ev, err := sr.readEvent(5 * time.Second)
	if err != nil {
		t.Fatalf("read commit_finish event: %v", err)
	}
	var rpc struct {
		Result *mcpToolResult `json:"result"`
		Error  *jsonRPCError  `json:"error"`
	}
	if err := json.Unmarshal([]byte(ev.Data), &rpc); err != nil {
		t.Fatalf("unmarshal commit_finish response: %v\ndata: %s", err, ev.Data)
	}
	if rpc.Error != nil {
		t.Fatalf("commit_finish must be a tool error, got RPC error: %+v", rpc.Error)
	}
	if rpc.Result == nil || !rpc.Result.IsError {
		t.Fatalf("commit_finish conflict must set isError, got %+v", rpc.Result)
	}
	if len(rpc.Result.Content) == 0 {
		t.Fatal("commit_finish conflict must carry a message")
	}
	text := rpc.Result.Content[0].Text
	for _, want := range []string{"commit_finish conflict", "conflict", "master", expected, actual, "retarget", "still open"} {
		if !strings.Contains(text, want) {
			t.Errorf("MCP conflict message missing %q: %s", want, text)
		}
	}
	if strings.Contains(strings.ToLower(text), "internal error") {
		t.Errorf("MCP conflict must not surface a generic internal error: %s", text)
	}
}
