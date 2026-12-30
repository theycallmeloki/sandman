package main

// Document-intelligence reference end-to-end fixture:
// exercises the committed reference dataset under examples/document-intelligence
// through the real daemon API: search-index quality pass, quality
// reject/quarantine on a corrupted embedding, promotion producer eligibility
// and audit, rollback, and the live search-api serving API with atomic index
// reload. Also directly exercises search-api startup/degraded/bad-index
// behavior and endpoint contracts.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/peer"
	"sandman/internal/store"
)

const diExampleRoot = "examples/document-intelligence"

type diSearchQueryFile struct {
	SchemaVersion  int                          `json:"schemaVersion"`
	CorpusSnapshot string                       `json:"corpusSnapshot"`
	MinScore       float64                      `json:"minScore"`
	ScoreTolerance float64                      `json:"scoreTolerance"`
	TopK           int                          `json:"topK"`
	Models         map[string]diSearchModelMeta `json:"models"`
	Queries        []diSearchQueryExpectation   `json:"queries"`
}

type diSearchModelMeta struct {
	IndexDir     string `json:"indexDir"`
	IndexCommit  string `json:"indexCommit"`
	ModelVersion string `json:"modelVersion"`
}

type diSearchQueryExpectation struct {
	Fixture  string                              `json:"fixture"`
	Query    string                              `json:"query"`
	Expected map[string][]diSearchExpectedResult `json:"expected"`
}

type diSearchExpectedResult struct {
	DocumentID string  `json:"documentId"`
	ChunkID    string  `json:"chunkId"`
	Ordinal    int     `json:"ordinal"`
	Score      float64 `json:"score"`
}

type diSearchResponse struct {
	SchemaVersion int    `json:"schemaVersion"`
	Query         string `json:"query"`
	K             int    `json:"k"`
	ModelVersion  string `json:"modelVersion"`
	IndexCommit   string `json:"indexCommit"`
	Results       []struct {
		ChunkID     string  `json:"chunkId"`
		DocumentID  string  `json:"documentId"`
		Ordinal     int     `json:"ordinal"`
		Score       float64 `json:"score"`
		TextPreview string  `json:"textPreview"`
		SourcePath  string  `json:"sourcePath"`
	} `json:"results"`
}

type diStatusResponse struct {
	SchemaVersion     int    `json:"schemaVersion"`
	IndexCommit       string `json:"indexCommit"`
	SourceEmbedCommit string `json:"sourceEmbedCommit"`
	Model             struct {
		Name     string `json:"name"`
		Revision string `json:"revision"`
		Dim      int    `json:"dim"`
	} `json:"model"`
	DocumentCount int    `json:"documentCount"`
	ChunkCount    int    `json:"chunkCount"`
	IndexDigest   string `json:"indexDigest"`
	LoadedAt      string `json:"loadedAt"`
	State         string `json:"state"`
	Code          string `json:"code"`
	Error         string `json:"error"`
}

func diPython(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("python3 is required for the document-intelligence reference fixture: %v", err)
	}
	return path
}

func diExamplePath(t *testing.T, parts ...string) string {
	t.Helper()
	all := append([]string{diExampleRoot}, parts...)
	abs, err := filepath.Abs(filepath.Join(all...))
	if err != nil {
		t.Fatalf("resolve example path: %v", err)
	}
	return abs
}

func diStageExampleRoot(t *testing.T) string {
	t.Helper()
	realRoot := diExamplePath(t)
	if !strings.HasPrefix(realRoot, "/tmp/") {
		return realRoot
	}
	// The process backend translates container-style /tmp paths in command
	// arguments to the job temp dir. When the checkout lives under /tmp,
	// expose the example assets through a stable non-/tmp symlink.
	base := ""
	for _, parent := range []string{"/dev/shm", "/var/tmp", os.Getenv("HOME")} {
		if parent == "" || strings.HasPrefix(parent, "/tmp") {
			continue
		}
		dir, err := os.MkdirTemp(parent, "sandman-di-stage-")
		if err == nil {
			base = dir
			break
		}
	}
	if base == "" {
		t.Fatal("cannot create a non-/tmp staging directory for process-backend script paths")
	}
	link := filepath.Join(base, "document-intelligence")
	if err := os.Symlink(realRoot, link); err != nil {
		os.RemoveAll(base)
		t.Fatalf("symlink example root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	return link
}

func diCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy tree %s -> %s: %v", src, dst, err)
	}
}

func diReadTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("read tree %s: %v", root, err)
	}
	return out
}

func diCommitTree(t *testing.T, c *client.Client, repo, branch string, files map[string][]byte, replace bool, description string) client.Commit {
	t.Helper()
	cm, err := c.StartCommit(repo, branch, description)
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	if replace {
		if head, err := c.HeadCommit(repo, branch); err == nil && head.ID != "" {
			existing, err := c.ListFiles(head.ID)
			if err != nil {
				t.Fatalf("list files %s@%s: %v", repo, branch, err)
			}
			for _, f := range existing {
				if err := c.DeleteFile(cm.ID, f.Path); err != nil {
					t.Fatalf("tombstone %s in %s@%s: %v", f.Path, repo, branch, err)
				}
			}
		}
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := c.PutFile(cm.ID, p, files[p]); err != nil {
			t.Fatalf("put %s in %s@%s: %v", p, repo, branch, err)
		}
	}
	fin, err := c.FinishCommit(cm.ID, description, false)
	if err != nil {
		t.Fatalf("finish commit %s@%s: %v", repo, branch, err)
	}
	return fin
}

func diFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("close free port listener: %v", err)
	}
	return port
}

func diWaitUntil(t *testing.T, desc string, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func diTryHTTPJSON(rawURL string) (int, []byte, bool) {
	hc := &http.Client{Timeout: 5 * time.Second}
	resp, err := hc.Get(rawURL)
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, false
	}
	return resp.StatusCode, body, true
}

func diHTTPJSON(t *testing.T, rawURL string) (int, []byte) {
	t.Helper()
	code, body, ok := diTryHTTPJSON(rawURL)
	if !ok {
		t.Fatalf("GET %s failed", rawURL)
	}
	return code, body
}

func diHealthIs(body []byte, status, code string) bool {
	var h struct {
		Status string `json:"status"`
		Code   string `json:"code"`
	}
	if json.Unmarshal(body, &h) != nil {
		return false
	}
	return h.Status == status && (code == "" || h.Code == code)
}

func diDecodeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, body)
	}
	return out
}

func diLoadQueries(t *testing.T) diSearchQueryFile {
	t.Helper()
	raw, err := os.ReadFile(diExamplePath(t, "expected", "search", "queries.json"))
	if err != nil {
		t.Fatalf("read golden search queries: %v", err)
	}
	q := diDecodeJSON[diSearchQueryFile](t, raw)
	if q.SchemaVersion != 1 || q.TopK != 3 || len(q.Queries) != 6 {
		t.Fatalf("unexpected golden search query file: %+v", q)
	}
	return q
}

func diCheckSearchQueries(t *testing.T, baseURL string, golden diSearchQueryFile, modelName, wantCommit, wantModelVersion string) {
	t.Helper()
	tolerance := golden.ScoreTolerance
	if tolerance <= 0 {
		tolerance = 1e-4
	}
	for _, tc := range golden.Queries {
		params := url.Values{}
		params.Set("q", tc.Query)
		params.Set("k", fmt.Sprintf("%d", golden.TopK))
		params.Set("minScore", fmt.Sprintf("%g", golden.MinScore))
		code, body := diHTTPJSON(t, baseURL+"/v1/search?"+params.Encode())
		if code != 200 {
			t.Fatalf("search %q status %d body=%s", tc.Fixture, code, body)
		}
		resp := diDecodeJSON[diSearchResponse](t, body)
		if resp.SchemaVersion != 1 || resp.Query != tc.Query || resp.K != golden.TopK {
			t.Fatalf("search %q envelope = %+v", tc.Fixture, resp)
		}
		if resp.ModelVersion != wantModelVersion || resp.IndexCommit != wantCommit {
			t.Fatalf("search %q model/commit = %q/%q want %q/%q", tc.Fixture, resp.ModelVersion, resp.IndexCommit, wantModelVersion, wantCommit)
		}
		want := tc.Expected[modelName]
		if len(resp.Results) != len(want) {
			t.Fatalf("search %q returned %d results, want %d: %+v", tc.Fixture, len(resp.Results), len(want), resp.Results)
		}
		for i, w := range want {
			got := resp.Results[i]
			if got.DocumentID != w.DocumentID || got.ChunkID != w.ChunkID || got.Ordinal != w.Ordinal {
				t.Fatalf("search %q result %d = %+v, want %+v", tc.Fixture, i, got, w)
			}
			if diff := got.Score - w.Score; diff > tolerance || diff < -tolerance {
				t.Fatalf("search %q result %d score %.6f != %.6f (tol %g)", tc.Fixture, i, got.Score, w.Score, tolerance)
			}
			if got.TextPreview == "" || len(got.TextPreview) > 256 || got.SourcePath == "" {
				t.Fatalf("search %q result %d missing preview/sourcePath: %+v", tc.Fixture, i, got)
			}
		}
		if len(resp.Results) == 0 || resp.Results[0].DocumentID != tc.Fixture {
			t.Fatalf("search %q top result = %+v, want fixture %s", tc.Fixture, resp.Results, tc.Fixture)
		}
	}
}

func diCheckServing(t *testing.T, baseURL string, golden diSearchQueryFile, modelName, wantRevision, wantEmbedCommit, wantCommit string, wantDocs, wantChunks, wantDim int) {
	t.Helper()
	code, body := diHTTPJSON(t, baseURL+"/healthz")
	if code != 200 {
		t.Fatalf("healthz status %d body=%s", code, body)
	}
	health := diDecodeJSON[map[string]any](t, body)
	if health["status"] != "ok" || health["schemaVersion"] != float64(1) {
		t.Fatalf("healthz body = %s", body)
	}
	code, body = diHTTPJSON(t, baseURL+"/v1/status")
	if code != 200 {
		t.Fatalf("status status %d body=%s", code, body)
	}
	status := diDecodeJSON[diStatusResponse](t, body)
	if status.SchemaVersion != 1 || status.IndexCommit != wantCommit || status.SourceEmbedCommit != wantEmbedCommit {
		t.Fatalf("status commits = %+v, want index=%s source=%s", status, wantCommit, wantEmbedCommit)
	}
	if status.Model.Name != modelName || status.Model.Revision != wantRevision || status.Model.Dim != wantDim {
		t.Fatalf("status model = %+v", status.Model)
	}
	if status.DocumentCount != wantDocs || status.ChunkCount != wantChunks || status.IndexDigest == "" || status.LoadedAt == "" || status.State != "ready" {
		t.Fatalf("status body = %+v", status)
	}

	code, body = diHTTPJSON(t, baseURL+"/v1/index/manifest")
	if code != 200 {
		t.Fatalf("manifest status %d body=%s", code, body)
	}
	manifest := diDecodeJSON[map[string]any](t, body)
	if manifest["indexCommit"] != wantCommit || manifest["sourceEmbedCommit"] != wantEmbedCommit {
		t.Fatalf("manifest = %s", body)
	}
	if digest, _ := manifest["indexDigest"].(string); digest != status.IndexDigest {
		t.Fatalf("manifest indexDigest %q != status %q", digest, status.IndexDigest)
	}

	diCheckSearchQueries(t, baseURL, golden, modelName, wantCommit, golden.Models[modelName].ModelVersion)

	for _, tc := range golden.Queries {
		code, body = diHTTPJSON(t, baseURL+"/v1/documents/"+url.PathEscape(tc.Fixture))
		if code != 200 {
			t.Fatalf("document %s status %d body=%s", tc.Fixture, code, body)
		}
		doc := diDecodeJSON[struct {
			SchemaVersion int    `json:"schemaVersion"`
			DocumentID    string `json:"documentId"`
			SourcePath    string `json:"sourcePath"`
			ChunkCount    int    `json:"chunkCount"`
			Chunks        []struct {
				ChunkID string `json:"chunkId"`
				Ordinal int    `json:"ordinal"`
				Text    string `json:"text"`
			} `json:"chunks"`
		}](t, body)
		if doc.SchemaVersion != 1 || doc.DocumentID != tc.Fixture || doc.SourcePath == "" || doc.ChunkCount == 0 || len(doc.Chunks) != doc.ChunkCount {
			t.Fatalf("document %s body = %+v", tc.Fixture, doc)
		}
		found := false
		for i, chunk := range doc.Chunks {
			if chunk.Ordinal != i || chunk.ChunkID == "" || chunk.Text == "" {
				t.Fatalf("document %s chunk %d invalid: %+v", tc.Fixture, i, chunk)
			}
			for _, want := range tc.Expected[modelName] {
				if want.ChunkID == chunk.ChunkID && want.DocumentID == tc.Fixture {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("document %s did not expose expected chunk: %+v", tc.Fixture, doc.Chunks)
		}
	}

	code, body = diHTTPJSON(t, baseURL+"/v1/documents/does-not-exist")
	if code != 404 {
		t.Fatalf("unknown document status %d body=%s", code, body)
	}
	errBody := diDecodeJSON[map[string]any](t, body)
	if errBody["code"] != "document_not_found" || errBody["schemaVersion"] != float64(1) {
		t.Fatalf("unknown document error = %s", body)
	}

	longQuery := strings.Repeat("x", 1025)
	invalidQueries := []url.Values{
		{},
		{"q": {""}},
		{"q": {longQuery}},
		{"q": {"hello"}, "k": {"0"}},
		{"q": {"hello"}, "k": {"51"}},
		{"q": {"hello"}, "k": {"abc"}},
		{"q": {"hello"}, "minScore": {"-0.1"}},
		{"q": {"hello"}, "minScore": {"2"}},
		{"q": {"hello"}, "minScore": {"not-a-number"}},
	}
	for _, params := range invalidQueries {
		code, body = diHTTPJSON(t, baseURL+"/v1/search?"+params.Encode())
		if code != 400 {
			t.Fatalf("invalid search %v status %d body=%s", params, code, body)
		}
		bad := diDecodeJSON[map[string]any](t, body)
		if bad["code"] != "invalid_query" || bad["schemaVersion"] != float64(1) {
			t.Fatalf("invalid search %v error = %s", params, body)
		}
	}

	params := url.Values{}
	params.Set("q", golden.Queries[0].Query)
	params.Set("k", "1")
	code, body = diHTTPJSON(t, baseURL+"/v1/search?"+params.Encode())
	if code != 200 {
		t.Fatalf("k=1 search status %d body=%s", code, body)
	}
	one := diDecodeJSON[diSearchResponse](t, body)
	if len(one.Results) != 1 || one.K != 1 {
		t.Fatalf("k=1 search = %+v", one)
	}

	code, body = diHTTPJSON(t, baseURL+"/metrics")
	if code != 200 {
		t.Fatalf("metrics status %d body=%s", code, body)
	}
	metrics := diDecodeJSON[map[string]any](t, body)
	if metrics["schemaVersion"] != float64(1) {
		t.Fatalf("metrics body = %s", body)
	}
	if strings.Contains(string(body), golden.Queries[0].Query) {
		t.Fatalf("metrics leaked query text: %s", body)
	}
	indexMetrics, _ := metrics["index"].(map[string]any)
	if indexMetrics == nil || indexMetrics["loaded"] != true {
		t.Fatalf("metrics index = %s", body)
	}
	if gen, _ := indexMetrics["generation"].(float64); gen < 1 {
		t.Fatalf("metrics index generation = %v", indexMetrics["generation"])
	}
}

func diTamperedEmbedTree(t *testing.T) map[string][]byte {
	t.Helper()
	files := diReadTree(t, diExamplePath(t, "expected", "embed-v1"))
	embPath := "docs/digital-report/embeddings.jsonl"
	manifestPath := "docs/digital-report/embeddings.manifest.json"
	raw := files[embPath]
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		record := map[string]any{}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode golden embeddings: %v", err)
		}
		model, _ := record["model"].(map[string]any)
		dim, _ := model["dim"].(float64)
		vector := make([]any, int(dim))
		for i := range vector {
			vector[i] = 0.0
		}
		if len(vector) > 0 {
			vector[0] = 2.0
		}
		record["vector"] = vector
		record["norm"] = 2.0
		encoded, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("encode tampered embedding: %v", err)
		}
		lines = append(lines, string(encoded))
	}
	tampered := []byte(strings.Join(lines, "\n") + "\n")
	files[embPath] = tampered
	manifest := map[string]any{}
	if err := json.Unmarshal(files[manifestPath], &manifest); err != nil {
		t.Fatalf("decode golden embeddings manifest: %v", err)
	}
	sum := sha256.Sum256(tampered)
	manifest["embeddingsSha256"] = hex.EncodeToString(sum[:])
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("encode tampered embeddings manifest: %v", err)
	}
	files[manifestPath] = append(encoded, '\n')
	return files
}

func diWaitNewJob(t *testing.T, c *client.Client, pipeline string, exclude map[string]bool) client.Job {
	t.Helper()
	var found client.Job
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := c.ListJobsFiltered(client.JobFilter{Pipeline: pipeline})
		if err == nil {
			for _, j := range jobs {
				if !exclude[j.ID] {
					found = j
					break
				}
			}
		}
		if found.ID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if found.ID == "" {
		t.Fatalf("no new job scheduled for pipeline %s", pipeline)
	}
	done, err := c.WaitJob(found.ID, 60*time.Second)
	if err != nil {
		t.Fatalf("wait job %s: %v", found.ID, err)
	}
	return done
}

func diNewFullDaemon(t *testing.T) (*daemon, *client.Client, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	for _, sub := range []string{"jobs", "logs"} {
		if err := os.MkdirAll(filepath.Join(state, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d := &daemon{
		reg:     peer.NewRegistry(state, "di-test"),
		state:   state,
		name:    "di-test",
		store:   store.New(filepath.Join(state, "store")),
		hosts:   newHostRegistry(time.Minute),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	d.runtime()
	srv := httptest.NewServer(d.apiHandler())
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	t.Cleanup(func() {
		_ = c.DeletePipeline("search-api", true, true)
		_ = c.DeletePipeline("search-index", true, true)
		d.cancelAllRunningJobs()
		waitTerminalDeliveries(t, d)
		srv.Close()
	})
	return d, c, srv
}

func diSearchIndexPipeline(t *testing.T, python, execRoot, rawQuality string) client.Pipeline {
	t.Helper()
	return client.Pipeline{
		Name: "search-index",
		Transform: &client.Transform{
			Image: "python:3.12-slim",
			Cmd:   []string{python, filepath.Join(execRoot, "scripts", "search_index.py")},
			Env: map[string]string{
				"PYTHONHASHSEED": "0",
				"TZ":             "UTC",
				"LC_ALL":         "C.UTF-8",
				"LANG":           "C.UTF-8",
			},
			DatumTries:   1,
			DatumTimeout: "2m",
			JobTimeout:   "5m",
		},
		Input: &client.Input{Name: "dataset", Cross: []client.Input{
			{Name: "embeddings", Repo: "embed", Branch: "master", Glob: "/docs"},
			{Name: "chunks", Repo: "chunk", Branch: "master", Glob: "/docs"},
			{Name: "normalized", Repo: "normalize", Branch: "master", Glob: "/docs"},
		}},
		OutputBranch: "candidate",
		Quality:      json.RawMessage(rawQuality),
	}
}

func diSearchIndexQuality(t *testing.T, python, execRoot string) string {
	t.Helper()
	q := map[string]any{
		"minFiles":        1,
		"minDatums":       1,
		"maxFailureRatio": 0,
		"requiredPaths": []string{
			"index/manifest.json",
			"index/documents.jsonl",
			"index/vectors.jsonl",
			"index/schema.json",
		},
		"checks": []map[string]any{
			{
				"name":       "manifest-schema",
				"builtin":    "schema",
				"schemaPath": "index/schema.json",
				"pattern":    "index/manifest.json",
			},
			{
				"name":    "index-contract",
				"command": []string{python, filepath.Join(execRoot, "scripts", "check_index.py"), "--root", "."},
				"timeout": "2m",
			},
			{
				"name":             "previous-output",
				"builtin":          "previousOutput",
				"minRetainedRatio": 0.5,
			},
		},
		"quarantine": map[string]any{
			"enabled":    true,
			"onFailure":  "quarantine",
			"repository": "quarantine",
			"branch":     "quarantine/out",
			"pathPrefix": ".quarantine",
		},
	}
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatalf("marshal quality block: %v", err)
	}
	return string(raw)
}

func TestReferenceDocumentIntelligenceQualityQuarantinePromotionRollbackServing(t *testing.T) {
	python := diPython(t)
	golden := diLoadQueries(t)
	execRoot := diStageExampleRoot(t)
	_, c, _ := diNewFullDaemon(t)

	for _, repo := range []string{"embed", "chunk", "normalize"} {
		if err := c.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	chunkCommit := diCommitTree(t, c, "chunk", "master", diReadTree(t, diExamplePath(t, "expected", "chunk")), false, "reference chunk golden")
	normalizeCommit := diCommitTree(t, c, "normalize", "master", diReadTree(t, diExamplePath(t, "expected", "normalize")), false, "reference normalize golden")
	embedV1 := diCommitTree(t, c, "embed", "master", diReadTree(t, diExamplePath(t, "expected", "embed-v1")), false, "reference embed v1 golden")
	_ = chunkCommit
	_ = normalizeCommit

	pipeline := diSearchIndexPipeline(t, python, execRoot, "")
	pipeline.Quality = json.RawMessage(diSearchIndexQuality(t, python, execRoot))
	if err := c.CreatePipeline(pipeline); err != nil {
		t.Fatalf("create search-index pipeline: %v", err)
	}
	seen := map[string]bool{}
	jobV1 := diWaitNewJob(t, c, "search-index", seen)
	seen[jobV1.ID] = true
	if jobV1.State != "success" || jobV1.OutputCommit == "" {
		t.Fatalf("v1 index job = %+v", jobV1)
	}
	if jobV1.Quality == nil || jobV1.Quality.State != client.QualityStatePassed || !jobV1.Quality.Passed || jobV1.Quality.Quarantined {
		t.Fatalf("v1 index quality = %+v", jobV1.Quality)
	}
	reportV1, err := c.InspectJobQuality(jobV1.ID)
	if err != nil {
		t.Fatalf("inspect v1 quality report: %v", err)
	}
	if reportV1.SchemaVersion != 1 || !reportV1.Passed || reportV1.Quarantined || reportV1.OutputCommit != jobV1.OutputCommit {
		t.Fatalf("v1 quality report = %+v", reportV1)
	}
	checkNames := map[string]bool{}
	for _, chk := range reportV1.Checks {
		checkNames[chk.Name] = chk.Passed
	}
	for _, name := range []string{"manifest-schema", "index-contract", "previous-output"} {
		if passed, ok := checkNames[name]; !ok || !passed {
			t.Fatalf("v1 index quality missing passed check %q: %+v", name, reportV1.Checks)
		}
	}
	indexV1 := jobV1.OutputCommit
	if head, err := c.InspectBranch("search-index", "candidate"); err != nil || head.Head != indexV1 {
		t.Fatalf("candidate head v1 = %+v err=%v, want %s", head, err, indexV1)
	}
	manifestV1Bytes, err := c.GetFile(indexV1, "index/manifest.json")
	if err != nil {
		t.Fatalf("read index v1 manifest: %v", err)
	}
	manifestV1 := diDecodeJSON[map[string]any](t, manifestV1Bytes)
	if manifestV1["indexCommit"] != indexV1 || manifestV1["sourceEmbedCommit"] != embedV1.ID {
		t.Fatalf("index v1 manifest commits = %s (want index=%s source=%s)", manifestV1Bytes, indexV1, embedV1.ID)
	}
	modelV1, _ := manifestV1["model"].(map[string]any)
	if modelV1["name"] != "mini-embed-v1" || modelV1["revision"] != "v1" {
		t.Fatalf("index v1 model = %s", manifestV1Bytes)
	}

	// Bootstrap production at the first accepted v1 index revision.
	if err := c.CreateBranch("search-index", "production", indexV1); err != nil {
		t.Fatalf("create production branch: %v", err)
	}

	// Start the real search-api service pipeline over search-index@production.
	internalPort := diFreePort(t)
	externalPort := diFreePort(t)
	serviceURL := fmt.Sprintf("http://127.0.0.1:%d", externalPort)
	servicePipeline := client.Pipeline{
		Name: "search-api",
		Transform: &client.Transform{
			Image: "python:3.12-slim",
			Cmd:   []string{python, filepath.Join(execRoot, "scripts", "search_api.py")},
			Env: map[string]string{
				"PYTHONHASHSEED":           "0",
				"TZ":                       "UTC",
				"LC_ALL":                   "C.UTF-8",
				"LANG":                     "C.UTF-8",
				"INDEX_DIR":                "/sandman/in/index",
				"EMBED_MODEL_REGISTRY":     filepath.Join(execRoot, "models", "embedding-models.json"),
				"INDEX_RELOAD_INTERVAL_MS": "50",
			},
		},
		Input:       &client.Input{Name: "index", Repo: "search-index", Branch: "production", Glob: "/"},
		Parallelism: &client.Parallelism{Constant: 1},
		Service:     &client.Service{InternalPort: internalPort, ExternalPort: externalPort},
	}
	if err := c.CreatePipeline(servicePipeline); err != nil {
		t.Fatalf("create search-api service pipeline: %v", err)
	}
	diWaitUntil(t, "search-api healthz for v1", 30*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(serviceURL + "/healthz")
		return ok && code == 200 && diHealthIs(body, "ok", "")
	})
	diCheckServing(t, serviceURL, golden, "mini-embed-v1", "v1", embedV1.ID, indexV1, 6, 6, 64)
	// Control-plane service proxy forwards the same endpoint.
	proxied, err := c.ServiceProxy("search-api", "v1/status")
	if err != nil {
		t.Fatalf("service proxy status: %v", err)
	}
	proxiedStatus := diDecodeJSON[diStatusResponse](t, proxied)
	if proxiedStatus.IndexCommit != indexV1 || proxiedStatus.Model.Name != "mini-embed-v1" {
		t.Fatalf("proxied status = %+v", proxiedStatus)
	}

	// Quality reject/quarantine: corrupted embedding output fails the custom
	// index-contract check (non-normalized vector) and is quarantined without
	// moving candidate or allowing promotion.
	tamperedCommit := diCommitTree(t, c, "embed", "master", diTamperedEmbedTree(t), true, "corrupt embed snapshot")
	jobBad := diWaitNewJob(t, c, "search-index", seen)
	seen[jobBad.ID] = true
	if jobBad.State != "failure" {
		t.Fatalf("corrupt index job state = %q (%s), want failure", jobBad.State, jobBad.Reason)
	}
	if jobBad.Quality == nil || jobBad.Quality.State != client.QualityStateQuarantined || jobBad.Quality.Passed || !jobBad.Quality.Quarantined {
		t.Fatalf("corrupt index job quality = %+v", jobBad.Quality)
	}
	if jobBad.Quality.Quarantine == nil || jobBad.Quality.Quarantine.Commit == "" ||
		jobBad.Quality.Quarantine.Repository != "quarantine" || jobBad.Quality.Quarantine.Branch != "quarantine-out" ||
		jobBad.Quality.Quarantine.PathPrefix != ".quarantine" || jobBad.Quality.Quarantine.Error != "" {
		t.Fatalf("corrupt index quarantine evidence = %+v", jobBad.Quality.Quarantine)
	}
	if !strings.Contains(jobBad.Reason, "quality gate failed") || !strings.Contains(jobBad.Reason, "index-contract") {
		t.Fatalf("corrupt index failure reason = %q", jobBad.Reason)
	}
	reportBad, err := c.InspectJobQuality(jobBad.ID)
	if err != nil {
		t.Fatalf("inspect corrupt quality report: %v", err)
	}
	if reportBad.Passed || !reportBad.Quarantined || reportBad.Quarantine == nil || reportBad.Quarantine.Commit != jobBad.Quality.Quarantine.Commit {
		t.Fatalf("corrupt quality report = %+v", reportBad)
	}
	failedCheck := false
	for _, chk := range reportBad.Checks {
		if chk.Name == "index-contract" && !chk.Passed && chk.Status == "failed" {
			failedCheck = true
		}
	}
	if !failedCheck {
		t.Fatalf("corrupt quality report missing failed index-contract check: %+v", reportBad.Checks)
	}
	qcommit := jobBad.Quality.Quarantine.Commit
	qmanifest, err := c.GetFile(qcommit, ".quarantine/index/manifest.json")
	if err != nil || len(qmanifest) == 0 {
		t.Fatalf("quarantine commit missing prefixed index manifest: %v", err)
	}
	if _, err := c.GetFile(qcommit, "index/manifest.json"); err == nil {
		t.Fatal("quarantine commit leaked unprefixed index path")
	}
	if head, err := c.InspectBranch("search-index", "candidate"); err != nil || head.Head != indexV1 {
		t.Fatalf("candidate head moved after quality failure: %+v err=%v", head, err)
	}
	if head, err := c.InspectBranch("quarantine", "quarantine-out"); err != nil || head.Head != qcommit {
		t.Fatalf("quarantine branch head = %+v err=%v, want %s", head, err, qcommit)
	}

	// Promotion refuses the failed/quarantined producer revision.
	badSource := "search-index@" + jobBad.OutputCommit
	badPlan, err := c.PromotePlan(client.PromotionPlanRequest{
		Action:           "promote",
		Source:           badSource,
		Destination:      "search-index@production",
		ValidationPolicy: "require",
	})
	if err == nil {
		if badPlan.Applyable {
			t.Fatalf("failed producer plan unexpectedly applyable: %+v", badPlan)
		}
		sawProducer := false
		for _, b := range badPlan.Blocking {
			if b.Code == "validation_failed" && len(b.CheckIDs) > 0 {
				sawProducer = true
			}
		}
		if !sawProducer {
			t.Fatalf("failed producer plan blocking = %+v", badPlan.Blocking)
		}
	}
	_, badApplyErr := c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  "promote",
		Source:                  badSource,
		Destination:             "search-index@production",
		ExpectedDestinationHead: indexV1,
		ValidationPolicy:        "require",
		IdempotencyKey:          "di-reject-bad-producer-key",
	})
	if badApplyErr == nil {
		t.Fatal("promotion of quarantined producer unexpectedly succeeded")
	}
	var badPE *client.PromotionError
	if !errors.As(badApplyErr, &badPE) || badPE.Status != 422 || badPE.Code != "validation_failed" {
		t.Fatalf("promotion of quarantined producer error = %T %v", badApplyErr, badApplyErr)
	}
	if head, err := c.InspectBranch("search-index", "production"); err != nil || head.Head != indexV1 {
		t.Fatalf("production head moved by rejected promotion: %+v err=%v", head, err)
	}

	// Model v2: a healthy embed v2 commit produces the dim-96 candidate index.
	embedV2 := diCommitTree(t, c, "embed", "master", diReadTree(t, diExamplePath(t, "expected", "embed-v2")), true, "reference embed v2 golden")
	_ = tamperedCommit
	jobV2 := diWaitNewJob(t, c, "search-index", seen)
	seen[jobV2.ID] = true
	if jobV2.State != "success" || jobV2.OutputCommit == "" {
		t.Fatalf("v2 index job = %+v", jobV2)
	}
	if jobV2.Quality == nil || jobV2.Quality.State != client.QualityStatePassed || !jobV2.Quality.Passed {
		t.Fatalf("v2 index quality = %+v", jobV2.Quality)
	}
	indexV2 := jobV2.OutputCommit
	manifestV2Bytes, err := c.GetFile(indexV2, "index/manifest.json")
	if err != nil {
		t.Fatalf("read index v2 manifest: %v", err)
	}
	manifestV2 := diDecodeJSON[map[string]any](t, manifestV2Bytes)
	if manifestV2["indexCommit"] != indexV2 || manifestV2["sourceEmbedCommit"] != embedV2.ID {
		t.Fatalf("index v2 manifest commits = %s (want index=%s source=%s)", manifestV2Bytes, indexV2, embedV2.ID)
	}
	if model, _ := manifestV2["model"].(map[string]any); model["name"] != "mini-embed-v2" || model["revision"] != "v2" {
		t.Fatalf("index v2 model = %s", manifestV2Bytes)
	}

	// Stale expected head conflict leaves both heads unchanged.
	_, staleErr := c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  "promote",
		Source:                  "search-index@candidate",
		Destination:             "search-index@production",
		ExpectedDestinationHead: "eeeeeeeeeeeeeeee",
		ValidationPolicy:        "require",
		IdempotencyKey:          "di-stale-head-key",
	})
	var stalePE *client.PromotionError
	if !errors.As(staleErr, &stalePE) || stalePE.Status != 409 || stalePE.Code != "destination_head_changed" {
		t.Fatalf("stale head promotion error = %T %v", staleErr, staleErr)
	}
	if head, err := c.InspectBranch("search-index", "production"); err != nil || head.Head != indexV1 {
		t.Fatalf("production head moved on stale conflict: %+v err=%v", head, err)
	}
	if head, err := c.InspectBranch("search-index", "candidate"); err != nil || head.Head != indexV2 {
		t.Fatalf("candidate head changed on stale conflict: %+v err=%v", head, err)
	}

	// Promotion plan/apply: eligible producer, CAS v1 -> v2, audit chain.
	planV2, err := c.PromotePlan(client.PromotionPlanRequest{
		Action:           "promote",
		Source:           "search-index@candidate",
		Destination:      "search-index@production",
		ValidationPolicy: "require",
	})
	if err != nil {
		t.Fatalf("promotion plan v2: %v", err)
	}
	if !planV2.Applyable || planV2.ExpectedDestinationHead != indexV1 || planV2.ResultRevision != indexV2 {
		t.Fatalf("promotion plan v2 = %+v", planV2)
	}
	if planV2.Validation.Outcome != "passed" {
		t.Fatalf("promotion plan v2 validation = %+v", planV2.Validation)
	}
	if len(planV2.Provenance.ProducerJobs) == 0 {
		t.Fatalf("promotion plan v2 missing producer provenance: %+v", planV2.Provenance)
	}
	if !planV2.Provenance.Complete {
		t.Fatalf("promotion plan v2 provenance incomplete: %+v", planV2.Provenance)
	}
	if len(planV2.Blocking) != 0 {
		t.Fatalf("promotion plan v2 blocking = %+v", planV2.Blocking)
	}
	promoteID := "di-promote-v2-id"
	promoteRec, err := c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  "promote",
		Source:                  "search-index@candidate",
		Destination:             "search-index@production",
		ExpectedDestinationHead: indexV1,
		ValidationPolicy:        "require",
		IdempotencyKey:          promoteID,
	})
	if err != nil {
		t.Fatalf("promotion apply v2: %v", err)
	}
	if promoteRec.SchemaVersion != 1 || promoteRec.Action != "promote" || promoteRec.Status != "completed" ||
		!promoteRec.Result.Applied || !promoteRec.Result.BranchMoved || promoteRec.Result.ToHead != indexV2 ||
		promoteRec.Destination.PriorHead != indexV1 || promoteRec.Destination.ResultingHead != indexV2 ||
		promoteRec.ResultRevision != indexV2 || promoteRec.RollbackRevision == nil || *promoteRec.RollbackRevision != indexV1 ||
		promoteRec.Error != nil || promoteRec.Replayed {
		t.Fatalf("promotion apply record = %+v", promoteRec)
	}
	if promoteRec.Validation.Outcome != "passed" || len(promoteRec.Provenance.ProducerJobs) == 0 {
		t.Fatalf("promotion apply evidence validation=%+v provenance=%+v", promoteRec.Validation, promoteRec.Provenance)
	}
	if head, err := c.InspectBranch("search-index", "production"); err != nil || head.Head != indexV2 {
		t.Fatalf("production head after promote = %+v err=%v, want %s", head, err, indexV2)
	}
	byKey, err := c.GetPromotionByKey(promoteID)
	if err != nil || byKey.ID != promoteRec.ID || byKey.Status != "completed" {
		t.Fatalf("promotion by key = %+v err=%v", byKey, err)
	}
	inspected, err := c.InspectPromotion(promoteRec.ID)
	if err != nil || inspected.ID != promoteRec.ID || inspected.Result.ToHead != indexV2 {
		t.Fatalf("inspect promotion = %+v err=%v", inspected, err)
	}

	// Serving reloads v2 without restart.
	diWaitUntil(t, "search-api status v2 after promotion", 30*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(serviceURL + "/v1/status")
		if !ok || code != 200 {
			return false
		}
		var st diStatusResponse
		if json.Unmarshal(body, &st) != nil {
			return false
		}
		return st.IndexCommit == indexV2 && st.Model.Revision == "v2"
	})
	diCheckServing(t, serviceURL, golden, "mini-embed-v2", "v2", embedV2.ID, indexV2, 6, 6, 96)

	// Rollback plan/apply restores the recorded prior revision; audit chain
	// records the rollback and serving reloads v1 again without restart.
	rollbackPlan, err := c.PlanRollback(client.PromotionPlanRequest{
		Destination:      "search-index@production",
		ValidationPolicy: "require",
	})
	if err != nil {
		t.Fatalf("rollback plan: %v", err)
	}
	if !rollbackPlan.Applyable || rollbackPlan.ExpectedDestinationHead != indexV2 || rollbackPlan.ResultRevision != indexV1 {
		t.Fatalf("rollback plan = %+v", rollbackPlan)
	}
	rollbackKey := "di-rollback-key"
	rollbackRec, err := c.RollbackPromotion(client.PromotionApplyRequest{
		Destination:             "search-index@production",
		ExpectedDestinationHead: indexV2,
		ValidationPolicy:        "require",
		IdempotencyKey:          rollbackKey,
	})
	if err != nil {
		t.Fatalf("rollback apply: %v", err)
	}
	if rollbackRec.SchemaVersion != 1 || rollbackRec.Action != "rollback" || rollbackRec.Status != "completed" ||
		!rollbackRec.Result.Applied || !rollbackRec.Result.BranchMoved || rollbackRec.Result.ToHead != indexV1 ||
		rollbackRec.Destination.PriorHead != indexV2 || rollbackRec.Destination.ResultingHead != indexV1 ||
		rollbackRec.ResultRevision != indexV1 || rollbackRec.Error != nil || rollbackRec.Result.DownstreamTriggered {
		t.Fatalf("rollback apply record = %+v", rollbackRec)
	}
	if head, err := c.InspectBranch("search-index", "production"); err != nil || head.Head != indexV1 {
		t.Fatalf("production head after rollback = %+v err=%v, want %s", head, err, indexV1)
	}
	list, err := c.ListPromotions("search-index@production", "", 0)
	if err != nil {
		t.Fatalf("list promotions: %v", err)
	}
	ids := map[string]bool{}
	for _, rec := range list.Promotions {
		ids[rec.ID] = true
		if rec.ID == rollbackRec.ID && (rec.Action != "rollback" || rec.Status != "completed") {
			t.Fatalf("rollback audit record = %+v", rec)
		}
	}
	if !ids[promoteRec.ID] || !ids[rollbackRec.ID] {
		t.Fatalf("promotion audit list missing records: %+v", list.Promotions)
	}
	diWaitUntil(t, "search-api status v1 after rollback", 30*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(serviceURL + "/v1/status")
		if !ok || code != 200 {
			return false
		}
		var st diStatusResponse
		if json.Unmarshal(body, &st) != nil {
			return false
		}
		return st.IndexCommit == indexV1 && st.Model.Revision == "v1"
	})
	diCheckServing(t, serviceURL, golden, "mini-embed-v1", "v1", embedV1.ID, indexV1, 6, 6, 64)
}

func diWriteFileAtomic(t *testing.T, path string, data []byte) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatalf("rename %s -> %s: %v", tmp, path, err)
	}
}

func diCopyIndexTree(t *testing.T, src, dst string) {
	t.Helper()
	files := diReadTree(t, src)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	// Write payload files first and manifest last so a concurrent reloader
	// sees either the old valid index or a complete new index, never a
	// half-written manifest.
	for _, name := range names {
		if name == "manifest.json" {
			continue
		}
		diWriteFileAtomic(t, filepath.Join(dst, name), files[name])
	}
	if _, ok := files["manifest.json"]; ok {
		diWriteFileAtomic(t, filepath.Join(dst, "manifest.json"), files["manifest.json"])
	}
}

func diStartSearchAPI(t *testing.T, python, indexRoot, registry string, port int) (*exec.Cmd, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "search-api.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, diExamplePath(t, "scripts", "search_api.py"),
		"--index-dir", indexRoot,
		"--registry", registry,
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", port),
		"--reload-interval-ms", "30",
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(),
		"PYTHONHASHSEED=0",
		"TZ=UTC",
		"LC_ALL=C.UTF-8",
		"LANG=C.UTF-8",
	)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatalf("start search_api: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		logFile.Close()
	})
	return cmd, logPath
}

func TestReferenceDocumentIntelligenceSearchAPIReloadAndValidation(t *testing.T) {
	python := diPython(t)
	golden := diLoadQueries(t)
	registry := diExamplePath(t, "models", "embedding-models.json")
	indexRoot := t.TempDir()
	indexDir := filepath.Join(indexRoot, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	port := diFreePort(t)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	_, logPath := diStartSearchAPI(t, python, indexRoot, registry, port)

	// No valid production index yet: health is degraded and API calls return
	// the stable error shape; the process stays up and reloads when one lands.
	diWaitUntil(t, "search-api healthz degraded without index", 15*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(baseURL + "/healthz")
		return ok && code == 503 && diHealthIs(body, "degraded", "index_unavailable")
	})
	code, body := diHTTPJSON(t, baseURL+"/v1/status")
	if code != 503 {
		t.Fatalf("status without index = %d %s", code, body)
	}
	if errBody := diDecodeJSON[map[string]any](t, body); errBody["code"] != "index_unavailable" || errBody["schemaVersion"] != float64(1) {
		t.Fatalf("status without index error = %s", body)
	}
	code, body = diHTTPJSON(t, baseURL+"/v1/search?q=hello")
	if code != 503 {
		t.Fatalf("search without index = %d %s", code, body)
	}
	code, body = diHTTPJSON(t, baseURL+"/v1/index/manifest")
	if code != 503 {
		t.Fatalf("manifest without index = %d %s", code, body)
	}

	// A valid index appears: service loads it without restart.
	diCopyIndexTree(t, diExamplePath(t, "expected", "index-v1", "index"), indexDir)
	diWaitUntil(t, "search-api healthz ok with v1", 15*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(baseURL + "/healthz")
		return ok && code == 200 && diHealthIs(body, "ok", "")
	})
	code, body = diHTTPJSON(t, baseURL+"/v1/status")
	if code != 200 {
		t.Fatalf("status v1 = %d %s (%s)", code, body, diReadFileString(logPath))
	}
	stV1 := diDecodeJSON[diStatusResponse](t, body)
	if stV1.IndexCommit != golden.Models["mini-embed-v1"].IndexCommit || stV1.Model.Name != "mini-embed-v1" || stV1.Model.Revision != "v1" {
		t.Fatalf("status v1 = %+v", stV1)
	}
	diCheckSearchQueries(t, baseURL, golden, "mini-embed-v1", stV1.IndexCommit, golden.Models["mini-embed-v1"].ModelVersion)

	// Malformed index is rejected atomically: health reports degraded, search
	// keeps serving the last valid index.
	diWriteFileAtomic(t, filepath.Join(indexDir, "manifest.json"), []byte(`{"schemaVersion":1}`))
	diWaitUntil(t, "search-api healthz degraded on invalid reload", 15*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(baseURL + "/healthz")
		return ok && code == 503 && diHealthIs(body, "degraded", "index_invalid")
	})
	code, body = diHTTPJSON(t, baseURL+"/v1/status")
	if code != 200 {
		t.Fatalf("status degraded = %d %s", code, body)
	}
	stDegraded := diDecodeJSON[diStatusResponse](t, body)
	if stDegraded.State != "degraded" || stDegraded.Code != "index_invalid" || stDegraded.Error == "" ||
		stDegraded.IndexCommit != golden.Models["mini-embed-v1"].IndexCommit {
		t.Fatalf("degraded status = %+v", stDegraded)
	}
	diCheckSearchQueries(t, baseURL, golden, "mini-embed-v1", stDegraded.IndexCommit, golden.Models["mini-embed-v1"].ModelVersion)

	// A valid v2 index replaces the rejected content; reload swaps atomically
	// and clears the degraded health error.
	diCopyIndexTree(t, diExamplePath(t, "expected", "index-v2", "index"), indexDir)
	diWaitUntil(t, "search-api healthz ok with v2", 15*time.Second, func() bool {
		code, body, ok := diTryHTTPJSON(baseURL + "/healthz")
		return ok && code == 200 && diHealthIs(body, "ok", "")
	})
	code, body = diHTTPJSON(t, baseURL+"/v1/status")
	if code != 200 {
		t.Fatalf("status v2 = %d %s", code, body)
	}
	stV2 := diDecodeJSON[diStatusResponse](t, body)
	if stV2.IndexCommit != golden.Models["mini-embed-v2"].IndexCommit || stV2.Model.Name != "mini-embed-v2" || stV2.Model.Revision != "v2" || stV2.State != "ready" {
		t.Fatalf("status v2 = %+v", stV2)
	}
	diCheckSearchQueries(t, baseURL, golden, "mini-embed-v2", stV2.IndexCommit, golden.Models["mini-embed-v2"].ModelVersion)

	code, body = diHTTPJSON(t, baseURL+"/metrics")
	if code != 200 {
		t.Fatalf("metrics status %d body=%s", code, body)
	}
	metrics := diDecodeJSON[map[string]any](t, body)
	indexMetrics, _ := metrics["index"].(map[string]any)
	if indexMetrics == nil || indexMetrics["loaded"] != true {
		t.Fatalf("metrics = %s", body)
	}
	if gen, _ := indexMetrics["generation"].(float64); gen < 2 {
		t.Fatalf("metrics generation = %v, want >=2 after reload", indexMetrics["generation"])
	}
	errorsMetrics, _ := metrics["errors"].(map[string]any)
	if errorsMetrics == nil || errorsMetrics["total"].(float64) < 1 {
		t.Fatalf("metrics errors = %s", body)
	}
	if strings.Contains(string(body), golden.Queries[0].Query) || strings.Contains(string(body), "Quarterly Operations Report") {
		t.Fatalf("metrics leaked query/document content: %s", body)
	}
}

func diReadFileString(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(data))
}

// TestReferenceDocumentIntelligenceScriptFailsOnGoldenRegression proves the
// bounded shell workflow is a regression gate, not only a happy-path smoke
// test: with a mutated golden whose checksum manifest is updated to match,
// the script must still fail at the exact golden tree comparison.
func TestReferenceDocumentIntelligenceScriptFailsOnGoldenRegression(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is required for the document-intelligence reference script")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is required for the document-intelligence reference script")
	}
	_ = diPython(t)
	root := t.TempDir()
	scriptDir := filepath.Join(root, "scripts")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scriptData, err := os.ReadFile("scripts/document-intelligence-reference-test.sh")
	if err != nil {
		t.Fatalf("read reference script: %v", err)
	}
	scriptPath := filepath.Join(scriptDir, "document-intelligence-reference-test.sh")
	if err := os.WriteFile(scriptPath, scriptData, 0o755); err != nil {
		t.Fatalf("write reference script copy: %v", err)
	}
	projectCopy := filepath.Join(root, "examples", "document-intelligence")
	diCopyTree(t, diExamplePath(t), projectCopy)

	golden := filepath.Join(projectCopy, "expected", "extract", "docs", "digital-report", "extract.json")
	original, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	mutated := append(append([]byte{}, original...), '\n')
	if err := os.WriteFile(golden, mutated, 0o644); err != nil {
		t.Fatalf("mutate golden: %v", err)
	}
	sumsPath := filepath.Join(projectCopy, "expected", "SHA256SUMS")
	sumsData, err := os.ReadFile(sumsPath)
	if err != nil {
		t.Fatalf("read expected SHA256SUMS: %v", err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(mutated))
	entry := "expected/extract/docs/digital-report/extract.json"
	lines := strings.Split(string(sumsData), "\n")
	updated := false
	for i, line := range lines {
		if strings.HasSuffix(line, "  "+entry) {
			lines[i] = sum + "  " + entry
			updated = true
			break
		}
	}
	if !updated {
		t.Fatalf("expected SHA256SUMS missing entry for %s", entry)
	}
	if err := os.WriteFile(sumsPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("update expected SHA256SUMS: %v", err)
	}

	// The regression must be caught at the golden diff, after validation
	// succeeds; a minimal validate-only fake keeps the check independent of a
	// freshly built daemon binary.
	fakeCLI := filepath.Join(root, "fake-sandman")
	fakeScript := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--json" ]; then
    printf '%s\n' '{"valid":true,"project":"document-intelligence-reference","summary":{"pipelines":3,"resources":3}}'
    exit 0
  fi
done
printf 'valid\n'
`
	if err := os.WriteFile(fakeCLI, []byte(fakeScript), 0o755); err != nil {
		t.Fatalf("write fake sandman CLI: %v", err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Env = append(os.Environ(),
		"SANDMAN_BIN="+fakeCLI,
		"PYTHONHASHSEED=0",
		"TZ=UTC",
		"LC_ALL=C.UTF-8",
		"LANG=C.UTF-8",
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("reference script passed with a mutated golden:\n%s", out)
	}
	if !strings.Contains(string(out), "local extract output differs from expected/extract") {
		t.Fatalf("reference script failed for an unexpected reason: %v\n%s", err, out)
	}
}
