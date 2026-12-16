package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"sandman/client"
)

type artifactFakeServer struct {
	mu        sync.Mutex
	manifests map[string]client.JobArtifacts
	content   map[string][]byte
	tamper    map[string][]byte
	aliases   map[string]string
	jobs      []client.Job
	requests  []string
}

func newArtifactFakeServer() (*artifactFakeServer, *httptest.Server) {
	f := &artifactFakeServer{
		manifests: map[string]client.JobArtifacts{},
		content:   map[string][]byte{},
		tamper:    map[string][]byte{},
		aliases:   map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/jobs/{id}/artifacts/{path...}", f.getArtifact)
	mux.HandleFunc("GET /api/v1/jobs/{id}/artifacts", f.listArtifacts)
	mux.HandleFunc("GET /api/v1/jobs/{id}", f.inspectJob)
	mux.HandleFunc("GET /api/v1/jobs", f.listJobs)
	return f, httptest.NewServer(mux)
}

func artifactFakeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_ = json.NewEncoder(w).Encode(v)
}

func artifactFakeErr(w http.ResponseWriter, status int, msg string) {
	artifactFakeJSON(w, status, map[string]string{"error": msg})
}

func artifactFakeKey(canonical, p string) string { return canonical + "\x00" + p }

func (f *artifactFakeServer) record(r *http.Request) {
	f.requests = append(f.requests, r.URL.Path)
}

func (f *artifactFakeServer) sawRequest(target string) bool {
	for _, req := range f.requests {
		if req == target {
			return true
		}
	}
	return false
}

func (f *artifactFakeServer) canonical(ref string) string {
	if _, ok := f.manifests[ref]; ok {
		return ref
	}
	return f.aliases[ref]
}

func (f *artifactFakeServer) addJob(job client.Job, manifest client.JobArtifacts, files map[string][]byte) {
	if manifest.SchemaVersion == 0 {
		manifest.SchemaVersion = client.ArtifactSchemaVersion
	}
	if manifest.JobID == "" {
		manifest.JobID = job.ID
	}
	if manifest.Pipeline == "" {
		manifest.Pipeline = job.Pipeline
	}
	if manifest.OutputCommit == "" {
		manifest.OutputCommit = job.OutputCommit
	}
	for i := range manifest.Artifacts {
		if manifest.Artifacts[i].Availability == "" {
			manifest.Artifacts[i].Availability = client.ArtifactAvailabilityAvailable
		}
	}
	f.jobs = append(f.jobs, job)
	f.manifests[job.ID] = manifest
	f.aliases[job.ID] = job.ID
	if job.OutputCommit != "" {
		f.aliases[job.OutputCommit] = job.ID
	}
	for p, data := range files {
		f.content[artifactFakeKey(job.ID, p)] = data
	}
}

func (f *artifactFakeServer) listJobs(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	q := r.URL.Query()
	out := make([]client.Job, 0)
	for _, j := range f.jobs {
		if pipe := q.Get("pipeline"); pipe != "" && j.Pipeline != pipe {
			continue
		}
		if states := q["state"]; len(states) > 0 {
			match := false
			for _, s := range states {
				if s == j.State {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		out = append(out, j)
	}
	artifactFakeJSON(w, http.StatusOK, out)
}

func (f *artifactFakeServer) inspectJob(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	id := r.PathValue("id")
	for _, j := range f.jobs {
		if j.ID == id || (j.OutputCommit != "" && j.OutputCommit == id) {
			artifactFakeJSON(w, http.StatusOK, j)
			return
		}
	}
	artifactFakeErr(w, http.StatusNotFound, fmt.Sprintf("job %q not found: specify a Job or an OutputCommit", id))
}

func (f *artifactFakeServer) listArtifacts(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	ref := r.PathValue("id")
	canonical := f.canonical(ref)
	if canonical == "" {
		artifactFakeErr(w, http.StatusNotFound, fmt.Sprintf("job %q not found: specify a Job or an OutputCommit", ref))
		return
	}
	m := f.manifests[canonical]
	if m.Artifacts == nil {
		m.Artifacts = []client.JobArtifact{}
	}
	q := r.URL.Query()
	if !q.Has("limit") && !q.Has("offset") {
		artifactFakeJSON(w, http.StatusOK, m)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	all := len(m.Artifacts)
	start := offset
	if start > all {
		start = all
	}
	end := all
	if limit > 0 && limit < all-start {
		end = start + limit
	}
	page := client.JobArtifactsPage{
		JobArtifacts: m,
		Total:        all,
		Offset:       offset,
		Limit:        limit,
		HasMore:      end < all,
	}
	page.Artifacts = append([]client.JobArtifact{}, m.Artifacts[start:end]...)
	if page.HasMore {
		next := end
		page.NextOffset = &next
	}
	artifactFakeJSON(w, http.StatusOK, page)
}

func (f *artifactFakeServer) getArtifact(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	ref := r.PathValue("id")
	path := r.PathValue("path")
	canonical := f.canonical(ref)
	if canonical == "" {
		artifactFakeErr(w, http.StatusNotFound, fmt.Sprintf("job %q not found", ref))
		return
	}
	m := f.manifests[canonical]
	var artifact *client.JobArtifact
	for i := range m.Artifacts {
		if m.Artifacts[i].Path == path {
			a := m.Artifacts[i]
			artifact = &a
			break
		}
	}
	if artifact == nil {
		artifactFakeErr(w, http.StatusNotFound, fmt.Sprintf("artifact %q not found in job %s", path, ref))
		return
	}
	key := artifactFakeKey(canonical, path)
	data, ok := f.tamper[key]
	if !ok {
		data, ok = f.content[key]
	}
	if !ok {
		artifactFakeErr(w, http.StatusNotFound, fmt.Sprintf("artifact %q content is no longer available", path))
		return
	}
	ct := artifact.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Sandman-Artifact-Digest", artifact.Digest)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func fakeArtifact(path, data, ctype string, available bool, reason string) client.JobArtifact {
	sum := sha256.Sum256([]byte(data))
	avail := client.ArtifactAvailabilityAvailable
	if !available {
		avail = client.ArtifactAvailabilityUnavailable
	}
	return client.JobArtifact{
		Path: path, Size: int64(len(data)), Digest: hex.EncodeToString(sum[:]),
		ContentType: ctype, Availability: avail, AvailabilityReason: reason,
	}
}

func setupArtifactFake(t *testing.T) (*artifactFakeServer, *httptest.Server) {
	t.Helper()
	f, srv := newArtifactFakeServer()
	t.Cleanup(srv.Close)

	listingJob := client.Job{
		ID: "job1", Pipeline: "listing-pipe", State: "success", OutputCommit: "out1",
		Started: "2026-01-05T00:00:00Z", Finished: "2026-01-05T00:00:01Z",
	}
	listingManifest := client.JobArtifacts{
		Artifacts: []client.JobArtifact{
			fakeArtifact("a.txt", "alpha", "text/plain", true, ""),
			fakeArtifact("expired.txt", "gone", "text/plain", false, "content is no longer stored (expired or removed)"),
			fakeArtifact("nested/b.txt", "beta", "text/plain", true, ""),
		},
	}
	f.addJob(listingJob, listingManifest, map[string][]byte{
		"a.txt":        []byte("alpha"),
		"nested/b.txt": []byte("beta"),
	})

	badJob := client.Job{
		ID: "badjob", Pipeline: "other", State: "success", OutputCommit: "outbad",
		Started: "2026-01-06T00:00:00Z", Finished: "2026-01-06T00:00:01Z",
	}
	f.addJob(badJob, client.JobArtifacts{
		Artifacts: []client.JobArtifact{fakeArtifact("bad.txt", "good", "text/plain", true, "")},
	}, map[string][]byte{"bad.txt": []byte("good")})
	f.tamper[artifactFakeKey("badjob", "bad.txt")] = []byte("evil") // same size, wrong digest

	bigJob := client.Job{
		ID: "bigjob", Pipeline: "other", State: "success", OutputCommit: "outbig",
		Started: "2026-01-06T01:00:00Z", Finished: "2026-01-06T01:00:01Z",
	}
	f.addJob(bigJob, client.JobArtifacts{
		Artifacts: []client.JobArtifact{fakeArtifact("big.txt", "tiny", "text/plain", true, "")},
	}, map[string][]byte{"big.txt": []byte("tiny")})
	f.tamper[artifactFakeKey("bigjob", "big.txt")] = []byte("too-long") // wrong size

	oldPipeJob := client.Job{
		ID: "pipe-old", Pipeline: "pipe", State: "success", OutputCommit: "outold",
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
	}
	f.addJob(oldPipeJob, client.JobArtifacts{
		Artifacts: []client.JobArtifact{fakeArtifact("out.txt", "old-output", "text/plain", true, "")},
	}, map[string][]byte{"out.txt": []byte("old-output")})

	newPipeJob := client.Job{
		ID: "pipe-new", Pipeline: "pipe", State: "success", OutputCommit: "outnew",
		Started: "2026-01-03T00:00:00Z", Finished: "2026-01-03T00:00:01Z",
	}
	f.addJob(newPipeJob, client.JobArtifacts{
		Artifacts: []client.JobArtifact{fakeArtifact("out.txt", "new-output", "text/plain", true, "")},
	}, map[string][]byte{"out.txt": []byte("new-output")})

	failedPipeJob := client.Job{
		ID: "pipe-failed", Pipeline: "pipe", State: "failure", OutputCommit: "outfail",
		Started: "2026-01-04T00:00:00Z", Finished: "2026-01-04T00:00:01Z",
	}
	f.addJob(failedPipeJob, client.JobArtifacts{
		Artifacts: []client.JobArtifact{fakeArtifact("out.txt", "failed-output", "text/plain", true, "")},
	}, map[string][]byte{"out.txt": []byte("failed-output")})

	return f, srv
}

func TestArtifactsCommandListing(t *testing.T) {
	_, srv := setupArtifactFake(t)
	oldAddr := addr
	addr = strings.TrimPrefix(srv.URL, "http://")
	defer func() { addr = oldAddr }()

	run := func(args ...string) string {
		cmd := newArtifactsCmd()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("artifacts %v: %v (%s)", args, err, errOut.String())
		}
		return out.String()
	}

	jsonOut := run("job1", "--json", "--limit", "2")
	var page client.JobArtifactsPage
	if err := json.Unmarshal([]byte(jsonOut), &page); err != nil {
		t.Fatalf("artifacts --json not JSON: %v\n%s", err, jsonOut)
	}
	if page.Total != 3 || len(page.Artifacts) != 2 || !page.HasMore || page.NextOffset == nil || *page.NextOffset != 2 {
		t.Fatalf("json page = %+v", page)
	}
	if page.Limit != 2 || page.Offset != 0 || page.JobID != "job1" || page.OutputCommit != "out1" {
		t.Fatalf("json page metadata = %+v", page)
	}
	if page.Artifacts[0].Path != "a.txt" || page.Artifacts[0].Size != 5 ||
		page.Artifacts[0].Digest == "" || page.Artifacts[0].ContentType != "text/plain" ||
		page.Artifacts[0].Availability != client.ArtifactAvailabilityAvailable {
		t.Fatalf("first artifact = %+v", page.Artifacts[0])
	}
	if page.Artifacts[1].Path != "expired.txt" ||
		page.Artifacts[1].Availability != client.ArtifactAvailabilityUnavailable ||
		!strings.Contains(page.Artifacts[1].AvailabilityReason, "expired") {
		t.Fatalf("unavailable artifact = %+v", page.Artifacts[1])
	}

	human := run("job1", "--limit", "1", "--offset", "1")
	for _, want := range []string{"PATH", "DIGEST", "AVAILABILITY", "expired.txt", "unavailable", "expired", "showing 2-2 of 3 artifacts", "next page: --offset 2"} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}
	if strings.Contains(human, "a.txt") || strings.Contains(human, "nested/b.txt") {
		t.Fatalf("paged human output leaked other rows:\n%s", human)
	}

	allOut := run("job1", "--json", "--limit", "0")
	var all client.JobArtifactsPage
	if err := json.Unmarshal([]byte(allOut), &all); err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 || len(all.Artifacts) != 3 || all.HasMore {
		t.Fatalf("limit 0 json = %+v", all)
	}

	pageOut := run("job1", "--json", "--limit", "1", "--page", "2")
	var paged client.JobArtifactsPage
	if err := json.Unmarshal([]byte(pageOut), &paged); err != nil {
		t.Fatal(err)
	}
	if paged.Offset != 2 || len(paged.Artifacts) != 1 || paged.Artifacts[0].Path != "nested/b.txt" {
		t.Fatalf("page flag json = %+v", paged)
	}
}

func TestFetchCommandExactOverwriteAndShortcuts(t *testing.T) {
	_, srv := setupArtifactFake(t)
	oldAddr := addr
	addr = strings.TrimPrefix(srv.URL, "http://")
	defer func() { addr = oldAddr }()
	dir := t.TempDir()

	runFetch := func(dest string, extra ...string) string {
		cmd := newFetchCmd()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append([]string{"job1:/nested/b.txt", "--output", dest}, extra...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("fetch to %s: %v (%s)", dest, err, errOut.String())
		}
		return out.String()
	}

	dest := filepath.Join(dir, "sub", "nested.txt")
	out := runFetch(dest)
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "beta" {
		t.Fatalf("nested fetch = %q, %v", got, err)
	}
	if !strings.Contains(out, "wrote") {
		t.Fatalf("fetch output = %q", out)
	}

	// Existing targets are refused by default and replaced only with
	// --overwrite (atomically, after verification).
	existing := filepath.Join(dir, "existing.txt")
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fetchArtifactVerified(cliClient(), "job1", "a.txt", existing, false); err == nil {
		t.Fatal("existing target was overwritten without --overwrite")
	} else if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("overwrite refusal error = %v", err)
	}
	if got, _ := os.ReadFile(existing); string(got) != "keep" {
		t.Fatalf("existing target changed on refusal: %q", got)
	}
	cmdOverwrite := newFetchCmd()
	cmdOverwrite.SetOut(&bytes.Buffer{})
	cmdOverwrite.SetErr(&bytes.Buffer{})
	cmdOverwrite.SetArgs([]string{"job1:/a.txt", "--output", existing, "--overwrite"})
	if err := cmdOverwrite.Execute(); err != nil {
		t.Fatalf("fetch --overwrite: %v", err)
	}
	if got, _ := os.ReadFile(existing); string(got) != "alpha" {
		t.Fatalf("overwritten target = %q", got)
	}

	// Pipeline shortcuts resolve the newest successful job's output commit.
	cases := []struct {
		ref  string
		dest string
	}{
		{"pipe:/out.txt", filepath.Join(dir, "pipe-plain.txt")},
		{"pipeline:pipe:/out.txt", filepath.Join(dir, "pipe-explicit.txt")},
		{"pipe@latest:/out.txt", filepath.Join(dir, "pipe-at-latest.txt")},
		{"pipe@pipe-new:/out.txt", filepath.Join(dir, "pipe-at-job.txt")},
	}
	for _, tc := range cases {
		cmd := newFetchCmd()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs([]string{tc.ref, "--output", tc.dest})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("fetch %s: %v (%s)", tc.ref, err, errOut.String())
		}
		got, err := os.ReadFile(tc.dest)
		if err != nil || string(got) != "new-output" {
			t.Fatalf("fetch %s = %q, %v", tc.ref, got, err)
		}
	}
}

func TestFetchPathValidationAndFailureAtomicity(t *testing.T) {
	f, srv := setupArtifactFake(t)
	oldAddr := addr
	addr = strings.TrimPrefix(srv.URL, "http://")
	defer func() { addr = oldAddr }()
	c := cliClient()
	dir := t.TempDir()

	for _, tc := range []struct {
		raw     string
		ref     string
		path    string
		wantErr bool
	}{
		{"job1:/dir/sub.txt", "job1", "dir/sub.txt", false},
		{"job1:dir/sub.txt", "job1", "dir/sub.txt", false},
		{"pipeline:pipe:/dir/sub.txt", "pipeline:pipe", "dir/sub.txt", false},
		{"job1:../secret", "", "", true},
		{"job1:/../secret", "", "", true},
		{"job1:/a/../../b", "", "", true},
		{"job1://etc/passwd", "", "", true},
		{"job1:/a//b", "", "", true},
		{`job1:a\b`, "", "", true},
		{"job1:/", "", "", true},
		{"job1:", "", "", true},
		{"job1", "", "", true},
		{":/x", "", "", true},
		{"pipeline::/x", "", "", true},
	} {
		ref, rawPath, err := parseArtifactFetchRef(tc.raw)
		if tc.wantErr && err == nil {
			if _, err = normalizeFetchArtifactPath(rawPath); err == nil {
				t.Errorf("path %q was accepted", tc.raw)
			}
			continue
		}
		if err != nil {
			if !tc.wantErr {
				t.Errorf("parse %q: %v", tc.raw, err)
			}
			continue
		}
		clean, err := normalizeFetchArtifactPath(rawPath)
		if tc.wantErr {
			if err == nil {
				t.Errorf("path %q normalized to %q, want rejection", tc.raw, clean)
			}
			continue
		}
		if err != nil || ref != tc.ref || clean != tc.path {
			t.Errorf("parse %q = ref=%q path=%q err=%v", tc.raw, ref, clean, err)
		}
	}

	// Unavailable/expired artifact is refused before any content fetch.
	outMissing := filepath.Join(dir, "expired.txt")
	if _, err := fetchArtifactVerified(c, "job1", "expired.txt", outMissing, false); err == nil {
		t.Fatal("unavailable artifact fetch succeeded")
	} else if !strings.Contains(err.Error(), "unavailable") || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("unavailable fetch error = %v", err)
	}
	if _, err := os.Stat(outMissing); !os.IsNotExist(err) {
		t.Fatalf("unavailable fetch left output: %v", err)
	}
	if f.sawRequest("/api/v1/jobs/job1/artifacts/expired.txt") {
		t.Fatal("unavailable artifact content was requested")
	}

	// Digest mismatch fails and leaves no target or temp file.
	badOut := filepath.Join(dir, "bad.txt")
	if _, err := fetchArtifactVerified(c, "badjob", "bad.txt", badOut, false); err == nil {
		t.Fatal("digest mismatch fetch succeeded")
	} else if !strings.Contains(err.Error(), "failed verification") || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("digest mismatch error = %v", err)
	}
	if _, err := os.Stat(badOut); !os.IsNotExist(err) {
		t.Fatalf("digest mismatch left target: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".sandman-fetch-") {
			t.Fatalf("digest mismatch left temp file %q", e.Name())
		}
	}

	// A failed overwrite leaves the original target intact.
	existing := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(existing, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fetchArtifactVerified(c, "badjob", "bad.txt", existing, true); err == nil {
		t.Fatal("digest mismatch overwrite succeeded")
	}
	if got, _ := os.ReadFile(existing); string(got) != "original" {
		t.Fatalf("failed overwrite corrupted target: %q", got)
	}

	// Oversized payload fails on the manifest size bound.
	bigOut := filepath.Join(dir, "big.txt")
	if _, err := fetchArtifactVerified(c, "bigjob", "big.txt", bigOut, false); err == nil {
		t.Fatal("oversized artifact fetch succeeded")
	} else if !strings.Contains(err.Error(), "size") {
		t.Fatalf("oversized artifact error = %v", err)
	}
	if _, err := os.Stat(bigOut); !os.IsNotExist(err) {
		t.Fatalf("oversized fetch left target: %v", err)
	}

	// Missing artifacts and unknown pipeline references fail clearly.
	if _, err := fetchArtifactVerified(c, "job1", "missing.txt", filepath.Join(dir, "missing"), false); err == nil {
		t.Fatal("missing artifact fetch succeeded")
	} else if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing artifact error = %v", err)
	}
	if _, err := resolveArtifactFetchRef(c, "no-such-pipe"); err == nil {
		t.Fatal("unknown pipeline reference resolved")
	} else if !strings.Contains(err.Error(), "no-such-pipe") {
		t.Fatalf("unknown pipeline error = %v", err)
	}
}
