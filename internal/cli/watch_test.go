package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

type watchFakeOp struct {
	path string
	data []byte
	del  bool
}

type watchFakeCommit struct {
	id       string
	repo     string
	branch   string
	desc     string
	parent   string
	finished bool
	ops      []watchFakeOp
}

type watchFakeServer struct {
	mu       sync.Mutex
	repos    map[string]bool
	commits  map[string]*watchFakeCommit
	heads    map[string]string
	finished []string
	next     int
}

func newWatchFakeServer() (*httptest.Server, *watchFakeServer) {
	f := &watchFakeServer{
		repos:   map[string]bool{"in": true},
		commits: map[string]*watchFakeCommit{},
		heads:   map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos/{name}", f.inspectRepo)
	mux.HandleFunc("GET /api/v1/repos/{name}/branches/{branch}", f.inspectBranch)
	mux.HandleFunc("POST /api/v1/repos/{name}/commits", f.startCommit)
	mux.HandleFunc("PUT /api/v1/commits/{id}/files/{path...}", f.putFile)
	mux.HandleFunc("DELETE /api/v1/commits/{id}/files/{path...}", f.deleteFile)
	mux.HandleFunc("POST /api/v1/commits/{id}/finish", f.finishCommit)
	mux.HandleFunc("GET /api/v1/commits/{id}", f.inspectCommit)
	mux.HandleFunc("GET /api/v1/commits/{id}/files", f.listFiles)
	mux.HandleFunc("DELETE /api/v1/commits/{id}", f.deleteCommit)
	return httptest.NewServer(mux), f
}

func watchWriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func watchWriteErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (f *watchFakeServer) inspectRepo(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := r.PathValue("name")
	if !f.repos[name] {
		watchWriteErr(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", name))
		return
	}
	watchWriteJSON(w, map[string]any{"name": name})
}

func (f *watchFakeServer) inspectBranch(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	repo := r.PathValue("name")
	branch := r.PathValue("branch")
	if !f.repos[repo] {
		watchWriteErr(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", repo))
		return
	}
	head := f.heads[repo+"\x00"+branch]
	if head == "" {
		watchWriteErr(w, http.StatusNotFound, fmt.Sprintf("branch %q not found", branch))
		return
	}
	watchWriteJSON(w, map[string]any{"repo": repo, "branch": branch, "head": head})
}

func (f *watchFakeServer) listFiles(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	if f.commits[id] == nil {
		watchWriteErr(w, http.StatusNotFound, "commit not found")
		return
	}
	view := f.viewLocked(id, map[string]bool{})
	paths := make([]string, 0, len(view))
	for p := range view {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]map[string]any, 0, len(paths))
	for _, p := range paths {
		sum := sha256.Sum256(view[p])
		out = append(out, map[string]any{
			"path": p,
			"size": len(view[p]),
			"hash": hex.EncodeToString(sum[:]),
		})
	}
	watchWriteJSON(w, out)
}

func (f *watchFakeServer) startCommit(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	repo := r.PathValue("name")
	if !f.repos[repo] {
		watchWriteErr(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", repo))
		return
	}
	var body struct {
		Branch      string `json:"branch"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		watchWriteErr(w, http.StatusBadRequest, "bad body")
		return
	}
	f.next++
	id := fmt.Sprintf("%016x", f.next)
	key := repo + "\x00" + body.Branch
	c := &watchFakeCommit{
		id:     id,
		repo:   repo,
		branch: body.Branch,
		desc:   body.Description,
		parent: f.heads[key],
	}
	f.commits[id] = c
	watchWriteJSON(w, map[string]any{
		"id": id, "repo": repo, "branch": body.Branch,
		"description": body.Description, "started": true, "parentId": c.parent,
	})
}

func (f *watchFakeServer) putFile(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.commits[r.PathValue("id")]
	if c == nil {
		watchWriteErr(w, http.StatusNotFound, "commit not found")
		return
	}
	if c.finished {
		watchWriteErr(w, http.StatusBadRequest, "commit is not open")
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		watchWriteErr(w, http.StatusBadRequest, err.Error())
		return
	}
	c.ops = append(c.ops, watchFakeOp{path: r.PathValue("path"), data: data})
	watchWriteJSON(w, map[string]string{"ok": "true"})
}

func (f *watchFakeServer) deleteFile(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.commits[r.PathValue("id")]
	if c == nil {
		watchWriteErr(w, http.StatusNotFound, "commit not found")
		return
	}
	if c.finished {
		watchWriteErr(w, http.StatusBadRequest, "commit is not open")
		return
	}
	c.ops = append(c.ops, watchFakeOp{path: r.PathValue("path"), del: true})
	watchWriteJSON(w, map[string]string{"ok": "true"})
}

func (f *watchFakeServer) finishCommit(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.commits[r.PathValue("id")]
	if c == nil {
		watchWriteErr(w, http.StatusNotFound, "commit not found")
		return
	}
	if c.finished {
		watchWriteErr(w, http.StatusBadRequest, "commit already finished")
		return
	}
	key := c.repo + "\x00" + c.branch
	if f.heads[key] != c.parent {
		watchWriteJSON(w, map[string]any{
			"error": "stale branch head", "repo": c.repo, "branch": c.branch,
			"expected": c.parent, "actual": f.heads[key],
		})
		return
	}
	var body struct {
		Description string `json:"description"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Description != "" {
		c.desc = body.Description
	}
	c.finished = true
	f.heads[key] = c.id
	f.finished = append(f.finished, c.id)
	watchWriteJSON(w, map[string]any{
		"id": c.id, "repo": c.repo, "branch": c.branch,
		"description": c.desc, "started": true, "finished": true,
	})
}

func (f *watchFakeServer) inspectCommit(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.commits[r.PathValue("id")]
	if c == nil {
		watchWriteErr(w, http.StatusNotFound, "commit not found")
		return
	}
	watchWriteJSON(w, map[string]any{
		"id": c.id, "repo": c.repo, "branch": c.branch,
		"description": c.desc, "started": true, "finished": c.finished,
	})
}

func (f *watchFakeServer) deleteCommit(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.commits, r.PathValue("id"))
	watchWriteJSON(w, map[string]string{"ok": "true"})
}

func (f *watchFakeServer) viewLocked(id string, seen map[string]bool) map[string][]byte {
	out := map[string][]byte{}
	c := f.commits[id]
	if c == nil || seen[id] {
		return out
	}
	seen[id] = true
	if c.parent != "" {
		for k, v := range f.viewLocked(c.parent, seen) {
			out[k] = append([]byte(nil), v...)
		}
	}
	for _, op := range c.ops {
		if op.del {
			delete(out, op.path)
			continue
		}
		out[op.path] = append([]byte(nil), op.data...)
	}
	return out
}

func (f *watchFakeServer) headView(t *testing.T, repo, branch string) map[string][]byte {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.viewLocked(f.heads[repo+"\x00"+branch], map[string]bool{})
}

func (f *watchFakeServer) finishedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.finished)
}

type watchCLIExit struct{ code int }

func runWatchOnceExpectExit(t *testing.T, addr string, args ...string) (int, string) {
	t.Helper()
	oldAddr, oldExit := addr, exitFunc
	oldStderr := os.Stderr
	errF, err := os.CreateTemp(t.TempDir(), "watch-stderr-")
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = errF
	defer func() {
		os.Stderr = oldStderr
		exitFunc, addr = oldExit, oldAddr
		_ = os.Remove(errF.Name())
	}()
	SetAddr(addr)
	exitFunc = func(c int) { panic(watchCLIExit{code: c}) }
	code := 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(watchCLIExit); ok {
					code = e.code
					return
				}
				panic(r)
			}
		}()
		cmd := newWatchCmd()
		cmd.SetArgs(args)
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		if err := cmd.Execute(); err != nil {
			t.Fatalf("watch %v: %v", args, err)
		}
	}()
	if err := errF.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(errF.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(b)
}

func runWatchOnce(t *testing.T, addr string, args ...string) {
	t.Helper()
	SetAddr(addr)
	cmd := newWatchCmd()
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	if err := cmd.Execute(); err != nil {
		t.Fatalf("watch %v: %v", args, err)
	}
}

func TestWatchCommandCorruptJournalAndMissingJournalRecover(t *testing.T) {
	srv, fake := newWatchFakeServer()
	defer srv.Close()
	oldAddr := addr
	defer SetAddr(oldAddr)
	addrStr := strings.TrimPrefix(srv.URL, "http://")

	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "alpha")
	writeFile(t, dir, "b.txt", "beta")
	args := []string{"--once", "--delete", dir, "in@master:data"}
	runWatchOnce(t, addrStr, args...)
	if fake.finishedCount() != 1 {
		t.Fatalf("finished commits = %d, want 1", fake.finishedCount())
	}

	journal := filepath.Join(dir, ".sandman-watch.json")
	if err := os.WriteFile(journal, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr := runWatchOnceExpectExit(t, addrStr, args...)
	if code == 0 {
		t.Fatalf("corrupt journal without --rebuild-state exited 0")
	}
	if !strings.Contains(stderr, "--rebuild-state") || !strings.Contains(stderr, "corrupt") {
		t.Fatalf("corrupt journal error is not actionable: %q", stderr)
	}
	if fake.finishedCount() != 1 {
		t.Fatalf("corrupt-journal run published: finished = %d", fake.finishedCount())
	}

	if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "a.txt", "alpha2")
	writeFile(t, dir, "c.txt", "gamma")
	rebuildArgs := append([]string{"--rebuild-state"}, args...)
	runWatchOnce(t, addrStr, rebuildArgs...)
	if fake.finishedCount() != 2 {
		t.Fatalf("rebuild finished commits = %d, want 2", fake.finishedCount())
	}
	view := fake.headView(t, "in", "master")
	if len(view) != 2 || string(view["data/a.txt"]) != "alpha2" || string(view["data/c.txt"]) != "gamma" {
		t.Fatalf("rebuilt head view = %v", view)
	}
	if _, leaked := view["data/.sandman-watch.json.corrupt"]; leaked {
		t.Fatalf("quarantined journal published: %v", view)
	}

	// A missing journal rebuilds from the remote head automatically and
	// still converges deletions under --delete.
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "c.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "d.txt", "delta")
	writeFile(t, dir, "a.txt", "alpha3")
	runWatchOnce(t, addrStr, args...)
	if fake.finishedCount() != 3 {
		t.Fatalf("missing-journal finished commits = %d, want 3", fake.finishedCount())
	}
	view = fake.headView(t, "in", "master")
	if len(view) != 2 || string(view["data/a.txt"]) != "alpha3" || string(view["data/d.txt"]) != "delta" {
		t.Fatalf("missing-journal head view = %v", view)
	}
}

func TestWatchCommandOnceBatchesIgnoresAndDeletes(t *testing.T) {
	srv, fake := newWatchFakeServer()
	defer srv.Close()
	oldAddr := addr
	defer SetAddr(oldAddr)
	addrStr := strings.TrimPrefix(srv.URL, "http://")

	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "alpha")
	writeFile(t, dir, "sub/b.txt", "beta")
	writeFile(t, dir, "skip.log", "ignored")
	args := []string{"--once", "--delete", "--ignore", "*.log", dir, "in@master:data"}

	runWatchOnce(t, addrStr, args...)
	if fake.finishedCount() != 1 {
		t.Fatalf("finished commits = %d, want 1", fake.finishedCount())
	}
	view := fake.headView(t, "in", "master")
	keys := make([]string, 0, len(view))
	for k := range view {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"data/a.txt", "data/sub/b.txt"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("published paths = %v, want %v", keys, want)
	}
	if string(view["data/a.txt"]) != "alpha" || string(view["data/sub/b.txt"]) != "beta" {
		t.Fatalf("published content = %v", view)
	}
	if _, err := os.Stat(filepath.Join(dir, ".sandman-watch.json")); err != nil {
		t.Fatalf("journal not created: %v", err)
	}

	// A second run resumes from the journal and publishes no duplicate.
	runWatchOnce(t, addrStr, args...)
	if fake.finishedCount() != 1 {
		t.Fatalf("restart duplicated commit: finished = %d", fake.finishedCount())
	}

	// Modify/add/delete: one new commit reflects the batch.
	if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "sub/c.txt", "gamma")
	runWatchOnce(t, addrStr, args...)
	if fake.finishedCount() != 2 {
		t.Fatalf("finished commits = %d, want 2", fake.finishedCount())
	}
	view = fake.headView(t, "in", "master")
	if _, ok := view["data/a.txt"]; ok {
		t.Fatalf("deleted file still present: %v", view)
	}
	if string(view["data/sub/c.txt"]) != "gamma" {
		t.Fatalf("new file missing: %v", view)
	}

	// Without --delete, a local removal leaves the remote file alone and
	// creates no revision.
	if err := os.Remove(filepath.Join(dir, "sub/b.txt")); err != nil {
		t.Fatal(err)
	}
	argsNoDelete := []string{"--once", "--ignore", "*.log", dir, "in@master:data"}
	runWatchOnce(t, addrStr, argsNoDelete...)
	if fake.finishedCount() != 2 {
		t.Fatalf("no-delete run created a commit: finished = %d", fake.finishedCount())
	}
	if string(fake.headView(t, "in", "master")["data/sub/b.txt"]) != "beta" {
		t.Fatalf("no-delete run removed remote file")
	}
}
