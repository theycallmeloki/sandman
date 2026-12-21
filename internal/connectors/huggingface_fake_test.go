package connectors

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// fakeHF is a minimal in-process Hugging Face Hub HTTP server covering the
// subset the connector source client uses: revision resolution, recursive
// tree listing with Link pagination, and revision-pinned file resolve GETs.
// Tests can inject per-request failures or responses through hook.
type fakeHFFile struct {
	Path string
	Data []byte
	OID  string
	LFS  bool
}

type fakeHFRequest struct {
	Method   string
	Path     string
	RawPath  string
	RawQuery string
	Query    url.Values
	Header   http.Header
}

type fakeHF struct {
	mu            sync.Mutex
	repoType      string
	repoID        string
	requiredToken string
	revisions     map[string]string
	commits       map[string]map[string]fakeHFFile
	pageSize      int
	requests      []fakeHFRequest
	calls         int
	hook          func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool
}

func newFakeHF(repoType, repoID string) *fakeHF {
	return &fakeHF{
		repoType:  repoType,
		repoID:    repoID,
		revisions: map[string]string{},
		commits:   map[string]map[string]fakeHFFile{},
		pageSize:  1000,
	}
}

func fakeHFGitOID(data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	_, _ = h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func (f *fakeHF) setRevision(rev, sha string, files map[string][]byte, lfsPaths ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lfs := map[string]bool{}
	for _, p := range lfsPaths {
		lfs[p] = true
	}
	commit := map[string]fakeHFFile{}
	for p, data := range files {
		commit[p] = fakeHFFile{
			Path: p,
			Data: append([]byte(nil), data...),
			OID:  fakeHFGitOID(data),
			LFS:  lfs[p],
		}
	}
	f.revisions[rev] = sha
	f.revisions[sha] = sha
	f.commits[sha] = commit
}

func (f *fakeHF) setRequiredToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requiredToken = token
}

func (f *fakeHF) setPageSize(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageSize = n
}

func (f *fakeHF) setHook(h func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = h
}

func (f *fakeHF) requestLog() []fakeHFRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeHFRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *fakeHF) resolveRequestCount(repoPath string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, req := range f.requests {
		if strings.Contains(req.Path, "/resolve/") && strings.HasSuffix(req.Path, "/"+repoPath) {
			count++
		}
	}
	return count
}

func (f *fakeHF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := fakeHFRequest{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawPath:  r.URL.EscapedPath(),
		RawQuery: r.URL.RawQuery,
		Query:    r.URL.Query(),
		Header:   r.Header.Clone(),
	}
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.requests = append(f.requests, req)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil && hook(w, r, call, req) {
		return
	}
	f.handleDefault(w, r)
}

func writeHFTestError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (f *fakeHF) handleDefault(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	repoType := f.repoType
	repoID := f.repoID
	requiredToken := f.requiredToken
	revisions := map[string]string{}
	for k, v := range f.revisions {
		revisions[k] = v
	}
	commits := map[string]map[string]fakeHFFile{}
	for sha, files := range f.commits {
		cp := map[string]fakeHFFile{}
		for p, file := range files {
			cp[p] = fakeHFFile{Path: file.Path, Data: append([]byte(nil), file.Data...), OID: file.OID, LFS: file.LFS}
		}
		commits[sha] = cp
	}
	pageSize := f.pageSize
	f.mu.Unlock()
	if pageSize <= 0 {
		pageSize = 1000
	}
	if r.Method != http.MethodGet {
		writeHFTestError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if requiredToken != "" {
		if r.Header.Get("Authorization") != "Bearer "+requiredToken {
			writeHFTestError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}
	plural := "models"
	if repoType == "dataset" {
		plural = "datasets"
	}
	apiBase := "/api/" + plural + "/" + repoID
	if strings.HasPrefix(r.URL.Path, apiBase+"/revision/") {
		rev := strings.TrimPrefix(r.URL.Path, apiBase+"/revision/")
		sha := ""
		if commit, ok := commits[rev]; ok {
			sha = rev
			_ = commit
		} else {
			sha = revisions[rev]
		}
		if sha == "" {
			writeHFTestError(w, http.StatusNotFound, "repository or revision not found")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": repoID, "sha": sha})
		return
	}
	if strings.HasPrefix(r.URL.Path, apiBase+"/tree/") {
		sha := strings.TrimPrefix(r.URL.Path, apiBase+"/tree/")
		files, ok := commits[sha]
		if !ok {
			writeHFTestError(w, http.StatusNotFound, "revision not found")
			return
		}
		paths := make([]string, 0, len(files))
		for p := range files {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		offset := 0
		if raw := r.URL.Query().Get("cursor"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeHFTestError(w, http.StatusBadRequest, "invalid cursor")
				return
			}
			offset = n
		}
		if offset > len(paths) {
			offset = len(paths)
		}
		end := offset + pageSize
		if end > len(paths) {
			end = len(paths)
		}
		type lfsRef struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		}
		type treeEntry struct {
			Type string  `json:"type"`
			Path string  `json:"path"`
			Size int64   `json:"size"`
			OID  string  `json:"oid"`
			LFS  *lfsRef `json:"lfs,omitempty"`
		}
		entries := make([]treeEntry, 0, end-offset)
		for _, p := range paths[offset:end] {
			file := files[p]
			entry := treeEntry{Type: "file", Path: p, Size: int64(len(file.Data)), OID: file.OID}
			if file.LFS {
				sum := sha256.Sum256(file.Data)
				entry.LFS = &lfsRef{OID: hex.EncodeToString(sum[:]), Size: int64(len(file.Data))}
			}
			entries = append(entries, entry)
		}
		if end < len(paths) {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			next := fmt.Sprintf("%s://%s%s?recursive=true&expand=false&cursor=%d", scheme, r.Host, r.URL.Path, end)
			w.Header().Set("Link", "<"+next+">; rel=\"next\"")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(entries)
		return
	}
	resolveBase := "/" + repoID + "/resolve/"
	if repoType == "dataset" {
		resolveBase = "/datasets/" + repoID + "/resolve/"
	}
	if strings.HasPrefix(r.URL.Path, resolveBase) {
		rest := strings.TrimPrefix(r.URL.Path, resolveBase)
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 {
			writeHFTestError(w, http.StatusNotFound, "file not found")
			return
		}
		sha, repoPath := parts[0], parts[1]
		files, ok := commits[sha]
		if !ok {
			writeHFTestError(w, http.StatusNotFound, "revision not found")
			return
		}
		file, ok := files[repoPath]
		if !ok {
			writeHFTestError(w, http.StatusNotFound, "file not found")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(file.Data)))
		_, _ = w.Write(file.Data)
		return
	}
	writeHFTestError(w, http.StatusNotFound, "not found")
}

func newFakeHFServer(f *fakeHF) *httptest.Server {
	return httptest.NewServer(f)
}
