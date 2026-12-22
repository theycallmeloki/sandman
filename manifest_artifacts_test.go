package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func maNewDaemon(t *testing.T) *daemon {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := store.New(dir)
	d := &daemon{
		state:   dir,
		name:    "manifest-node",
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	return d
}

func maServer(t *testing.T, d *daemon) (*client.Client, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	d.registerManifestArtifactRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return client.New(strings.TrimPrefix(srv.URL, "http://")), srv
}

func maWriteFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func maSaveTerminalJob(t *testing.T, d *daemon, rec *jobRec) *jobRec {
	t.Helper()
	if rec.Finished == "" {
		rec.Finished = now()
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save job %s: %v", rec.ID, err)
	}
	loaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatalf("load job %s: %v", rec.ID, err)
	}
	return loaded
}

func TestJobManifestLifecycleAndImmutability(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("ds"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "ds", "master", map[string]string{"a.txt": "hello"})
	if err := store.EnsureSecretDir(filepath.Join(d.state, "secrets")); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteSecretFile(filepath.Join(d.state, "secrets"), "topsecret.json",
		`{"name":"topsecret","type":"Opaque","data":{"token":"hidden-secret-value"}}`); err != nil {
		t.Fatal(err)
	}

	p := client.Pipeline{
		Name: "manifest-pipe",
		Transform: &client.Transform{
			Image: "alpine",
			Env:   map[string]string{"API_SECRET": "super-secret-env-value"},
			Secrets: []client.SecretMount{{
				Name: "topsecret", Key: "token", EnvVar: "SECRET_TOKEN",
			}},
		},
		Input: &client.Input{Name: "ds", Repo: "ds", Branch: "master", Glob: "/*"},
	}
	pl := pipelineRec{Pipeline: p, State: stateRunning, Version: 7, SpecCommit: "spec-ref-7"}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatal(err)
	}
	d.triggerForCommit(client.Commit{ID: cm.ID, Repo: "ds", Branch: "master"})

	var jobID string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range d.mustListJobs() {
			if j.Pipeline == "manifest-pipe" {
				jobID = j.ID
			}
		}
		if jobID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if jobID == "" {
		t.Fatal("job was never created")
	}
	rec := ibWaitTerminal(t, d, jobID)
	m := rec.Manifest
	if m == nil {
		t.Fatal("terminal job has no manifest")
	}
	if m.SchemaVersion != client.ManifestSchemaVersion || m.ID == "" {
		t.Fatalf("manifest schema/id = %d/%q", m.SchemaVersion, m.ID)
	}
	if m.JobID != rec.ID || m.Pipeline != "manifest-pipe" || m.PipelineVersion != 7 || m.PipelineVersionRef != "spec-ref-7" {
		t.Fatalf("manifest identity = %+v", m)
	}
	if len(m.Inputs) != 1 || m.Inputs[0].Key != "ds" || m.Inputs[0].Repo != "ds" || m.Inputs[0].Branch != "master" || m.Inputs[0].Commit != cm.ID {
		t.Fatalf("manifest inputs = %+v", m.Inputs)
	}
	if m.OutputCommit == "" || m.State != stateSuccess {
		t.Fatalf("manifest output/state = %q/%q reason=%q", m.OutputCommit, m.State, rec.Reason)
	}
	if m.Worker.Identity != d.name || m.Worker.Kind != "daemon" {
		t.Fatalf("manifest worker = %+v", m.Worker)
	}
	if m.Runtime.OS == "" || m.Runtime.GoVersion == "" || m.Runtime.DaemonVersion == "" {
		t.Fatalf("manifest runtime = %+v", m.Runtime)
	}
	if m.Timestamps.Queued == "" || m.Timestamps.ExecutionStarted == "" || m.Timestamps.Finished == "" {
		t.Fatalf("manifest timestamps = %+v", m.Timestamps)
	}
	if len(m.Attempts) != 1 || m.Attempts[0].JobID != rec.ID || m.Attempts[0].Number != 1 {
		t.Fatalf("manifest attempts = %+v", m.Attempts)
	}
	blob, _ := json.Marshal(m)
	if strings.Contains(string(blob), "super-secret-env-value") {
		t.Fatal("manifest leaked an environment value")
	}
	if !strings.Contains(string(blob), "API_SECRET") || !strings.Contains(string(blob), "topsecret") {
		t.Fatalf("manifest did not record env/secret names: %s", blob)
	}
	if strings.Contains(string(blob), "hidden-secret-value") {
		t.Fatal("manifest leaked a secret value")
	}

	// Immutability across a re-save/retry: reloading and changing terminal
	// fields must not rewrite the manifest.
	firstID := m.ID
	again, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	again.Reason = "retry changed reason"
	again.Processed = 99
	if err := d.saveJob(again); err != nil {
		t.Fatal(err)
	}
	reloaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Manifest == nil || reloaded.Manifest.ID != firstID {
		t.Fatalf("manifest changed across re-save: before=%s after=%+v", firstID, reloaded.Manifest)
	}

	// Restart/replay: a fresh daemon over the same state sees the same
	// manifest, addressable by job ID and by output commit.
	d2 := &daemon{state: d.state, name: d.name, store: store.New(d.state), running: map[string]*runningJob{}}
	m2, err := d2.resolveJobRec(rec.ID)
	if err != nil || m2.Manifest == nil || m2.Manifest.ID != firstID {
		t.Fatalf("restart lost manifest: rec=%+v err=%v", m2, err)
	}
	m3, err := d2.resolveJobRec(rec.OutputCommit)
	if err != nil || m3.ID != rec.ID {
		t.Fatalf("output commit lookup: rec=%+v err=%v", m3, err)
	}

	// HTTP endpoints: job id and output commit both resolve the manifest.
	c, _ := maServer(t, d2)
	got, err := c.GetJobManifest(rec.ID)
	if err != nil || got.ID != firstID {
		t.Fatalf("GetJobManifest(job): %+v, %v", got, err)
	}
	gotCommit, err := c.GetCommitManifest(rec.OutputCommit)
	if err != nil || gotCommit.ID != firstID {
		t.Fatalf("GetCommitManifest(commit): %+v, %v", gotCommit, err)
	}
}

func TestJobManifestDatumResultsImmutableAndRestart(t *testing.T) {
	d := maNewDaemon(t)
	// A newer live dedup entry (same pipeline, different output) must never
	// influence the manifest of the older job that owns its DatumResults.
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := d.saveDedup("p", map[string]datumState{
		"a.txt": {Hash: "in-a", Outcome: stateSuccess, Files: []fileRef{{Path: "a.txt", Hash: "blob-new", Size: 99}}},
	}); err != nil {
		t.Fatal(err)
	}
	rec := &jobRec{
		ID: "datum-failure-job", Pipeline: "p", State: stateFailure, Reason: "datum b.txt failed",
		Version: 4, SpecCommit: "spec-4", OutputCommit: "out-c1",
		Transform:   &client.Transform{Image: "alpine"},
		DatumIDs:    []string{"b.txt", "a.txt"},
		DatumStates: map[string]string{"a.txt": stateSuccess, "b.txt": stateFailed},
		DatumResults: map[string]datumState{
			"a.txt": {
				Hash: "in-a", Outcome: stateSuccess,
				InputFiles: []fileRef{{Path: "a.txt", Hash: "in-a-blob", Size: 3}},
				Files:      []fileRef{{Path: "out/a.txt", Hash: "blob-a", Size: 5}},
				Tries:      2, Reason: "",
				PipelineVersion: 4, SpecCommit: "spec-4", TransformHash: "th",
				ImageDigest: digest, ExecConfigHash: "cfg",
			},
			"b.txt": {
				Hash: "in-b", Outcome: stateFailed, Reason: "exit 1", Tries: 1,
				PipelineVersion: 4, SpecCommit: "spec-4", TransformHash: "th",
				ImageDigest: digest, ExecConfigHash: "cfg",
			},
		},
	}
	loaded := maSaveTerminalJob(t, d, rec)
	if got := loaded.DatumResults["a.txt"].OutputCommit; got != "out-c1" {
		t.Fatalf("per-datum output commit = %q, want out-c1", got)
	}
	m := loaded.Manifest
	if m == nil {
		t.Fatal("terminal job has no manifest")
	}
	if len(m.DatumResults) != 2 {
		t.Fatalf("manifest datumResults = %+v, want 2", m.DatumResults)
	}
	if m.DatumResults[0].DatumID != "a.txt" || m.DatumResults[1].DatumID != "b.txt" {
		t.Fatalf("manifest datumResults not sorted by datum id: %+v", m.DatumResults)
	}
	a := m.DatumResults[0]
	if a.Outcome != stateSuccess || a.InputHash != "in-a" || a.OutputCommit != "out-c1" ||
		len(a.InputFiles) != 1 || a.InputFiles[0].Hash != "in-a-blob" || a.InputFiles[0].Size != 3 ||
		len(a.OutputFiles) != 1 || a.OutputFiles[0].Path != "out/a.txt" || a.OutputFiles[0].Hash != "blob-a" ||
		a.OutputFiles[0].Size != 5 || a.Tries != 2 {
		t.Fatalf("manifest datumResult a = %+v", a)
	}
	if a.ExecutionIdentity == nil || a.ExecutionIdentity.PipelineVersion != 4 || a.ExecutionIdentity.ImageDigest != digest {
		t.Fatalf("manifest datumResult identity = %+v", a.ExecutionIdentity)
	}
	b := m.DatumResults[1]
	if b.Outcome != stateFailed || b.Reason != "exit 1" || b.OutputFiles == nil || len(b.OutputFiles) != 0 {
		t.Fatalf("manifest datumResult b = %+v", b)
	}
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), `"datumResults":[`) || !strings.Contains(string(blob), `"hash":"blob-a"`) {
		t.Fatalf("manifest JSON missing datumResults output refs: %s", blob)
	}

	// Restart/reload preserves the per-datum mapping and manifest identity.
	d2 := &daemon{state: d.state, name: "restarted", store: store.New(d.state), running: map[string]*runningJob{}}
	reloaded, err := d2.loadJobRec(loaded.ID)
	if err != nil {
		t.Fatalf("reload job: %v", err)
	}
	if len(reloaded.DatumResults) != 2 || reloaded.DatumResults["a.txt"].Files[0].Hash != "blob-a" ||
		reloaded.DatumResults["a.txt"].OutputCommit != "out-c1" {
		t.Fatalf("reloaded datum results = %+v", reloaded.DatumResults)
	}
	m2, err := d2.manifestForJob(reloaded)
	if err != nil {
		t.Fatalf("manifest after restart: %v", err)
	}
	if m2.ID != m.ID || len(m2.DatumResults) != 2 || m2.DatumResults[0].OutputFiles[0].Hash != "blob-a" {
		t.Fatalf("manifest changed across restart: before=%+v after=%+v", m, m2)
	}
	// Later live dedup mutation cannot change the immutable manifest evidence.
	if err := d2.saveDedup("p", map[string]datumState{
		"a.txt": {Hash: "in-a", Outcome: stateSuccess, Files: []fileRef{{Path: "a.txt", Hash: "blob-newer", Size: 100}}},
	}); err != nil {
		t.Fatal(err)
	}
	m3, err := d2.manifestForJob(reloaded)
	if err != nil {
		t.Fatal(err)
	}
	if m3.ID != m.ID || m3.DatumResults[0].OutputFiles[0].Hash != "blob-a" {
		t.Fatalf("live dedup mutation changed manifest: %+v", m3)
	}
}

func TestDatumAPIExposesImmutableJobOutputRefs(t *testing.T) {
	d := maNewDaemon(t)
	pl := pipelineRec{
		Pipeline: client.Pipeline{Name: "p", EnableStats: true, Transform: &client.Transform{Image: "alpine"}},
		State:    stateRunning, Version: 3,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatal(err)
	}
	rec := &jobRec{
		ID: "datum-audit-job", Pipeline: "p", State: stateSuccess, OutputCommit: "out-c1",
		Version: 3, SpecCommit: "spec-3", Transform: &client.Transform{Image: "alpine"},
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess},
		DatumResults: map[string]datumState{
			"a.txt": {
				Hash: "in-a", Outcome: stateSuccess,
				Files:           []fileRef{{Path: "a.txt", Hash: "blob-a", Size: 5}},
				PipelineVersion: 3, SpecCommit: "spec-3", TransformHash: "th",
				ImageDigest: "sha256:aa", ExecConfigHash: "cfg",
			},
		},
	}
	maSaveTerminalJob(t, d, rec)
	if err := d.saveDedup("p", map[string]datumState{
		"a.txt": {Hash: "in-a", Outcome: stateSuccess, Files: []fileRef{{Path: "a.txt", Hash: "blob-newer", Size: 99}}},
	}); err != nil {
		t.Fatal(err)
	}
	page, err := d.listDatums(rec.ID, 0, 0)
	if err != nil {
		t.Fatalf("list datums: %v", err)
	}
	if len(page.Datums) != 1 {
		t.Fatalf("datums = %+v, want 1", page.Datums)
	}
	dt := page.Datums[0]
	if dt.ID != "a.txt" || dt.State != stateSuccess || dt.OutputCommit != "out-c1" || dt.InputHash != "in-a" ||
		len(dt.OutputFiles) != 1 || dt.OutputFiles[0].Path != "a.txt" || dt.OutputFiles[0].Hash != "blob-a" ||
		dt.OutputFiles[0].Size != 5 || dt.ExecutionIdentity == nil || dt.ExecutionIdentity.PipelineVersion != 3 {
		t.Fatalf("datum output refs = %+v", dt)
	}
	insp, err := d.inspectDatum(rec.ID, "a.txt")
	if err != nil {
		t.Fatalf("inspect datum: %v", err)
	}
	if insp.OutputCommit != "out-c1" || len(insp.OutputFiles) != 1 || insp.OutputFiles[0].Hash != "blob-a" {
		t.Fatalf("inspect datum output refs = %+v", insp)
	}
}

func TestJobManifestLegacyRecordWithoutDatumResultsCompatible(t *testing.T) {
	d := maNewDaemon(t)
	dir := d.jobDir("legacy-job")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"id":"legacy-job","pipeline":"p","state":"failure","reason":"boom","outputCommit":"out-old","finished":"2026-12-16T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := d.loadJobRec("legacy-job")
	if err != nil {
		t.Fatalf("load legacy job: %v", err)
	}
	if rec.DatumResults != nil {
		t.Fatalf("legacy job DatumResults = %+v, want nil", rec.DatumResults)
	}
	m, err := d.manifestForJob(rec)
	if err != nil {
		t.Fatalf("manifest for legacy job: %v", err)
	}
	if m.DatumResults == nil || len(m.DatumResults) != 0 {
		t.Fatalf("legacy manifest datumResults = %#v, want empty array", m.DatumResults)
	}
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), `"datumResults":[]`) {
		t.Fatalf("empty datumResults must serialize as []: %s", blob)
	}
	// Older manifest JSON without datumResults still decodes cleanly.
	var old client.ReproducibilityManifest
	if err := json.Unmarshal([]byte(`{"schemaVersion":1,"id":"old-id","jobId":"j","pipeline":"p","state":"failure"}`), &old); err != nil {
		t.Fatalf("decode legacy manifest: %v", err)
	}
	if old.ID != "old-id" || old.DatumResults != nil {
		t.Fatalf("legacy manifest decode = %+v", old)
	}
}

func TestJobManifestIncompleteAndIdentity(t *testing.T) {
	d := maNewDaemon(t)
	rec := maSaveTerminalJob(t, d, &jobRec{ID: "incomplete-job", Pipeline: "p", State: stateFailure, Reason: "boom"})
	m := rec.Manifest
	if m == nil {
		t.Fatal("incomplete terminal job has no manifest")
	}
	if m.ID == "" || m.JobID != "incomplete-job" || m.State != stateFailure {
		t.Fatalf("manifest = %+v", m)
	}
	if m.Inputs == nil || len(m.Inputs) != 0 {
		t.Fatalf("inputs should be an empty array, got %#v", m.Inputs)
	}
	if m.ImageDigest != nil {
		t.Fatalf("unknown image digest must stay null, got %v", *m.ImageDigest)
	}
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(blob, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["imageDigest"]; !ok {
		t.Fatalf("imageDigest field missing from manifest JSON: %s", blob)
	}

	// Two jobs with identical data are deterministic except for JobID.
	rec2 := maSaveTerminalJob(t, d, &jobRec{ID: "incomplete-job-2", Pipeline: "p", State: stateFailure, Reason: "boom"})
	if rec2.Manifest == nil || rec2.Manifest.ID == "" || rec2.Manifest.ID == m.ID {
		t.Fatalf("distinct job manifests should differ in identity: %+v vs %+v", m, rec2.Manifest)
	}

	c, _ := maServer(t, d)
	got, err := c.GetJobManifest("incomplete-job")
	if err != nil || got.ID != m.ID {
		t.Fatalf("GetJobManifest: %+v, %v", got, err)
	}
	if _, err := c.GetJobManifest("does-not-exist"); err == nil {
		t.Fatal("unknown job manifest should fail")
	}
}

func TestJobArtifactsLifecycleAndRetention(t *testing.T) {
	d := maNewDaemon(t)
	const jobID = "artifact-job-1"
	outDir := filepath.Join(d.jobDir(jobID), "out")
	report := []byte("report contents\n")
	large := bytes.Repeat([]byte("0123456789abcdef"), 131072) // 2 MiB
	nested := []byte("nested content")
	maWriteFile(t, filepath.Join(outDir, "report.txt"), report)
	maWriteFile(t, filepath.Join(outDir, "dir", "sub.txt"), nested)
	maWriteFile(t, filepath.Join(outDir, "large.bin"), large)
	maWriteFile(t, filepath.Join(outDir, "empty.dir", ".keep"), []byte{})

	rec := maSaveTerminalJob(t, d, &jobRec{
		ID: jobID, Pipeline: "art-pipe", State: stateSuccess,
		OutputCommit: "0123456789abcdef",
	})

	c, _ := maServer(t, d)

	// Empty artifact set before declaration.
	empty, err := c.ListJobArtifacts(jobID)
	if err != nil {
		t.Fatalf("list empty artifacts: %v", err)
	}
	if empty.Artifacts == nil || len(empty.Artifacts) != 0 {
		t.Fatalf("empty artifacts = %#v", empty.Artifacts)
	}

	decl := client.ArtifactDeclaration{Paths: []string{"report.txt", "dir", "large.bin", "empty.dir"}, Source: "out"}
	manifest, err := c.DeclareJobArtifacts(jobID, decl)
	if err != nil {
		t.Fatalf("declare artifacts: %v", err)
	}
	if len(manifest.Artifacts) != 4 {
		t.Fatalf("artifacts = %+v, want 4 entries", manifest.Artifacts)
	}
	byPath := map[string]client.JobArtifact{}
	for _, a := range manifest.Artifacts {
		byPath[a.Path] = a
		if a.Producer != jobID {
			t.Errorf("artifact %q producer = %q", a.Path, a.Producer)
		}
		if len(a.Digest) != 64 {
			t.Errorf("artifact %q digest = %q", a.Path, a.Digest)
		}
		if a.ContentType == "" {
			t.Errorf("artifact %q has no content type", a.Path)
		}
	}
	for _, p := range []string{"report.txt", "dir/sub.txt", "large.bin", "empty.dir/.keep"} {
		if _, ok := byPath[p]; !ok {
			t.Errorf("missing artifact %q in %+v", p, manifest.Artifacts)
		}
	}
	if a := byPath["report.txt"]; a.Size != int64(len(report)) {
		t.Errorf("report size = %d, want %d", a.Size, len(report))
	}
	sum := sha256.Sum256(large)
	if a := byPath["large.bin"]; a.Size != int64(len(large)) || a.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("large.bin metadata = %+v", a)
	}

	// Retrieval by job id and by output commit; content is exact.
	for _, ref := range []string{jobID, "0123456789abcdef"} {
		got, err := c.GetJobArtifact(ref, "report.txt")
		if err != nil || !bytes.Equal(got, report) {
			t.Fatalf("GetJobArtifact(%s, report.txt) = %q, %v", ref, got, err)
		}
	}
	gotLarge, err := c.GetJobArtifact(jobID, "large.bin")
	if err != nil || !bytes.Equal(gotLarge, large) {
		t.Fatalf("large artifact fetch: len=%d err=%v", len(gotLarge), err)
	}
	gotNested, err := c.GetJobArtifact(jobID, "dir/sub.txt")
	if err != nil || !bytes.Equal(gotNested, nested) {
		t.Fatalf("nested artifact fetch = %q, %v", gotNested, err)
	}

	// No host path appears in the manifest or error responses.
	mblob, _ := json.Marshal(manifest)
	if strings.Contains(string(mblob), d.state) {
		t.Fatalf("artifact manifest leaked host state path: %s", mblob)
	}
	if _, err := c.GetJobArtifact(jobID, "missing.txt"); err == nil {
		t.Fatal("missing artifact fetch should fail")
	} else if strings.Contains(err.Error(), d.state) {
		t.Fatalf("artifact error leaked host path: %v", err)
	}

	// Retention prunes job scratch (out) but captured artifacts survive.
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	rec.Finished = old
	rec.Manifest = nil
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	loaded, err := d.loadJobRec(jobID)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Finished = old
	if err := d.saveJob(loaded); err != nil {
		t.Fatal(err)
	}
	// Force the scratch timestamp old enough for the sweep.
	jobFile := filepath.Join(d.jobDir(jobID), "job.json")
	if err := os.Chtimes(jobFile, time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	n, err := d.pruneJobScratch(time.Hour, false)
	if err != nil || n == 0 {
		t.Fatalf("prune scratch: n=%d err=%v", n, err)
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatalf("out scratch still exists after prune: %v", err)
	}
	again, err := c.ListJobArtifacts(jobID)
	if err != nil || len(again.Artifacts) != 4 {
		t.Fatalf("artifacts after scratch retention = %+v, %v", again, err)
	}
	still, err := c.GetJobArtifact(jobID, "dir/sub.txt")
	if err != nil || !bytes.Equal(still, nested) {
		t.Fatalf("artifact after scratch retention = %q, %v", still, err)
	}

	// A deleted blob becomes a not-found retrieval, never a host path.
	blobPath := d.artifactBlobPath(jobID, byPath["report.txt"].Digest)
	if err := os.Remove(blobPath); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetJobArtifact(jobID, "report.txt"); err == nil {
		t.Fatal("deleted artifact blob should not be retrievable")
	} else if !strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "no longer available") {
		t.Fatalf("deleted artifact error = %v", err)
	}
}

func TestJobArtifactsMissingTraversalAndEmptyDirectory(t *testing.T) {
	d := maNewDaemon(t)
	const jobID = "artifact-job-2"
	outDir := filepath.Join(d.jobDir(jobID), "out")
	maWriteFile(t, filepath.Join(outDir, "ok.txt"), []byte("ok"))
	maSaveTerminalJob(t, d, &jobRec{ID: jobID, Pipeline: "p", State: stateFailure, Reason: "failed"})
	c, _ := maServer(t, d)

	// Missing declared artifact is rejected without leaking a host path.
	if _, err := c.DeclareJobArtifacts(jobID, client.ArtifactDeclaration{Paths: []string{"missing.txt"}}); err == nil {
		t.Fatal("missing artifact declaration should fail")
	} else if strings.Contains(err.Error(), d.state) {
		t.Fatalf("missing artifact error leaked host path: %v", err)
	}

	// Traversal spellings are rejected.
	for _, bad := range []string{"../outside.txt", "/etc/passwd", "a/../../b", `a\..\b`, ".", "a//b", "a/"} {
		if _, err := c.DeclareJobArtifacts(jobID, client.ArtifactDeclaration{Paths: []string{bad}}); err == nil {
			t.Errorf("traversal path %q was accepted", bad)
		}
	}

	// A symlink escaping the job root is rejected.
	outside := filepath.Join(d.state, "outside-secret.txt")
	maWriteFile(t, outside, []byte("host-secret"))
	if err := os.Symlink(outside, filepath.Join(outDir, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeclareJobArtifacts(jobID, client.ArtifactDeclaration{Paths: []string{"escape"}}); err == nil {
		t.Fatal("escaping symlink was accepted as an artifact")
	}
	if err := os.Remove(filepath.Join(outDir, "escape")); err != nil {
		t.Fatal(err)
	}

	// An empty directory declaration yields an empty artifact array.
	if err := os.MkdirAll(filepath.Join(outDir, "emptydir"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := c.DeclareJobArtifacts(jobID, client.ArtifactDeclaration{Directory: "emptydir"})
	if err != nil {
		t.Fatalf("empty directory declaration: %v", err)
	}
	if m.Artifacts == nil || len(m.Artifacts) != 0 {
		t.Fatalf("empty directory artifacts = %#v", m.Artifacts)
	}

	// Dedicated artifact scratch source ("artifacts") is captured too.
	artDir := filepath.Join(d.jobDir(jobID), "artifacts")
	maWriteFile(t, filepath.Join(artDir, "extra.bin"), []byte("extra"))
	m, err = c.DeclareJobArtifacts(jobID, client.ArtifactDeclaration{Paths: []string{"extra.bin"}, Source: "artifacts"})
	if err != nil {
		t.Fatalf("artifact source declaration: %v", err)
	}
	if len(m.Artifacts) != 1 || m.Artifacts[0].Path != "extra.bin" {
		t.Fatalf("artifact source artifacts = %+v", m.Artifacts)
	}
	got, err := c.GetJobArtifact(jobID, "extra.bin")
	if err != nil || string(got) != "extra" {
		t.Fatalf("artifact source fetch = %q, %v", got, err)
	}

	// Empty declaration on a fresh job records an empty manifest.
	const emptyJob = "artifact-job-empty"
	maSaveTerminalJob(t, d, &jobRec{ID: emptyJob, Pipeline: "p", State: stateSuccess})
	m, err = c.DeclareJobArtifacts(emptyJob, client.ArtifactDeclaration{})
	if err != nil {
		t.Fatalf("empty declaration: %v", err)
	}
	if m.Artifacts == nil || len(m.Artifacts) != 0 {
		t.Fatalf("empty declaration artifacts = %#v", m.Artifacts)
	}
}

func TestJobArtifactsBackupInventory(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, store: store.New(state)}
	// Baseline state dirs backup expects on disk.
	for _, dir := range []string{"jobs", "logs"} {
		if err := os.MkdirAll(filepath.Join(state, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const jobID = "backup-art-job"
	maWriteFile(t, filepath.Join(d.jobDir(jobID), "out", "a.txt"), []byte("artifact-backup"))
	rec := maSaveTerminalJob(t, d, &jobRec{ID: jobID, Pipeline: "p", State: stateSuccess})
	if _, err := d.declareJobArtifacts(rec, client.ArtifactDeclaration{Paths: []string{"a.txt"}}); err != nil {
		t.Fatalf("declare for backup: %v", err)
	}
	rr := httptest.NewRecorder()
	if err := d.backupH(rr, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	body := rr.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(body)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	sawArtifactManifest := false
	sawBlob := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(h.Name, "artifacts/"+jobID+"/manifest.json") {
			sawArtifactManifest = true
		}
		if strings.HasPrefix(h.Name, "artifacts/"+jobID+"/blobs/") {
			sawBlob = true
		}
		if h.Name == backupManifestName {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), `"artifacts"`) {
				t.Fatalf("backup manifest missing artifacts inventory: %s", b)
			}
		}
	}
	if !sawArtifactManifest || !sawBlob {
		t.Fatalf("backup missing artifacts: manifest=%v blob=%v", sawArtifactManifest, sawBlob)
	}
}
