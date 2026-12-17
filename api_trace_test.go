package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func traceTestHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	d.registerTraceRoutes(mux)
	return mux
}

func traceTestGetRaw(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.String()
}

func traceTestGet(t *testing.T, h http.Handler, path string, out any) int {
	t.Helper()
	code, body := traceTestGetRaw(t, h, path)
	if out != nil && code == http.StatusOK {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			t.Fatalf("GET %s: invalid JSON: %v\n%s", path, err, body)
		}
	}
	return code
}

func traceTestWriteLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	base := time.Now().UTC().Add(-time.Duration(len(lines)) * time.Second)
	for i, line := range lines {
		raw, err := json.Marshal(logLineRec{
			T:    base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
			Line: line,
		})
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func traceTestSaveDirectJob(t *testing.T, d *daemon, rec jobRec) {
	t.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDatasetTraceMultiDatumEvidenceAndDeterminism(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{
		"in1.txt": "input-one", "in2.txt": "input-two",
	}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{
		"result.txt": "one-two",
	}, nil, []string{raw.ID})
	digest := "sha256:" + strings.Repeat("b", 64)
	started := "2026-12-17T00:00:00Z"
	finished := "2026-12-17T00:00:05Z"
	rec := &jobRec{
		ID: "job-1", Pipeline: "pipe", State: stateSuccess,
		Started: started, ExecutionStarted: started, Finished: finished,
		Version: 2, SpecCommit: "spec-commit-1",
		Transform: &client.Transform{
			Image: "alpine", Cmd: []string{"sh", "-c", "cat"},
			Env: map[string]string{"API_TOKEN": "hunter2-secret-value"},
		},
		Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"gpu", "cpu"},
		Image: "alpine", ImageDigest: &digest,
		InputCommits: []string{raw.ID}, InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit:  out.ID, DatumIDs: []string{"datum-b", "datum-a"}, Processed: 2,
		DatumResults: map[string]datumState{
			"datum-a": {
				Hash: "agg-a", Outcome: stateSuccess,
				InputFiles: []fileRef{{Path: "in1.txt", Hash: datasetTestSHA("input-one"), Size: uint64(len("input-one"))}},
				Files:      []fileRef{{Path: "result.txt", Hash: datasetTestSHA("one"), Size: 3}},
				Tries:      1, Started: started, Finished: finished,
			},
			"datum-b": {
				Hash: "agg-b", Outcome: stateSuccess,
				InputFiles: []fileRef{{Path: "in2.txt", Hash: datasetTestSHA("input-two"), Size: uint64(len("input-two"))}},
				Files:      []fileRef{{Path: "result.txt", Hash: datasetTestSHA("two"), Size: 3}},
				Tries:      1, Started: started, Finished: finished,
			},
		},
	}
	explainTestSaveJob(t, d, rec)
	traceTestWriteLog(t, d.logPath(rec.ID), "line-one", "line-two", "line-three")

	h := traceTestHandler(d)
	var tr client.DatasetTrace
	code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &tr)
	if code != http.StatusOK {
		t.Fatalf("trace status = %d", code)
	}
	if tr.SchemaVersion != client.TraceSchemaVersion || tr.Revision.Kind != "branch" ||
		tr.Revision.Commit != out.ID || tr.Revision.Branch != "master" || tr.Path != "result.txt" {
		t.Fatalf("trace header = %+v", tr)
	}
	if tr.Origin != "pipeline" || !tr.Ambiguous {
		t.Fatalf("origin/ambiguous = %q/%t, want pipeline/true", tr.Origin, tr.Ambiguous)
	}
	if tr.Artifact == nil || !tr.Artifact.Present || tr.Artifact.Path != "result.txt" ||
		tr.Artifact.Size != uint64(len("one-two")) || tr.Artifact.Hash != datasetTestSHA("one-two") {
		t.Fatalf("artifact = %+v", tr.Artifact)
	}
	// Multi-datum output: both contributors are deterministic, sorted by
	// datum id, and the lowest datum id is selected.
	if tr.Datum == nil || tr.Datum.DatumID != "datum-a" || tr.Datum.Outcome != stateSuccess ||
		tr.Datum.InputHash != "agg-a" || tr.Datum.OutputCommit != out.ID {
		t.Fatalf("selected datum = %+v", tr.Datum)
	}
	if len(tr.Datum.InputFiles) != 1 || tr.Datum.InputFiles[0].Path != "in1.txt" ||
		tr.Datum.InputFiles[0].Hash != datasetTestSHA("input-one") || tr.Datum.InputFiles[0].Size != uint64(len("input-one")) {
		t.Fatalf("datum input files = %+v", tr.Datum.InputFiles)
	}
	if len(tr.Datum.OutputFiles) != 1 || tr.Datum.OutputFiles[0].Path != "result.txt" ||
		tr.Datum.OutputFiles[0].Hash != datasetTestSHA("one") || tr.Datum.OutputFiles[0].Size != 3 {
		t.Fatalf("datum output files = %+v", tr.Datum.OutputFiles)
	}
	if len(tr.DatumCandidates) != 2 {
		t.Fatalf("datum candidates = %+v", tr.DatumCandidates)
	}
	if c0, c1 := tr.DatumCandidates[0], tr.DatumCandidates[1]; c0.DatumID != "datum-a" || !c0.Selected ||
		c0.Hash != datasetTestSHA("one") || c1.DatumID != "datum-b" || c1.Selected ||
		c1.Hash != datasetTestSHA("two") || c0.OutputCommit != out.ID || c1.OutputCommit != out.ID {
		t.Fatalf("datum candidates = %+v", tr.DatumCandidates)
	}
	if tr.Job == nil || tr.Job.ID != "job-1" || tr.Job.Pipeline != "pipe" || tr.Job.PipelineVersion != 2 ||
		tr.Job.PipelineVersionRef != "pipeline:pipe@2" || tr.Job.SpecCommit != "spec-commit-1" ||
		tr.Job.Worker != "worker-1" || tr.Job.OutputCommit != out.ID || tr.Job.Manifest == nil ||
		tr.Job.Manifest.ID == "" || len(tr.Job.Manifest.DatumResults) != 2 {
		t.Fatalf("job = %+v", tr.Job)
	}
	if len(tr.Job.InputBindings) != 1 || tr.Job.InputBindings[0].Commit != raw.ID || tr.Job.InputBindings[0].Key != "raw" {
		t.Fatalf("job input bindings = %+v", tr.Job.InputBindings)
	}
	if tr.Worker == nil || tr.Worker.Identity != "worker-1" || tr.Worker.Kind != "worker" ||
		strings.Join(tr.Worker.Labels, ",") != "cpu,gpu" || tr.Worker.Image != "alpine" ||
		tr.Worker.ImageDigest == nil || *tr.Worker.ImageDigest != digest {
		t.Fatalf("worker = %+v", tr.Worker)
	}
	if tr.Pipeline == nil || tr.Pipeline.Name != "pipe" || tr.Pipeline.Version != 2 ||
		tr.Pipeline.VersionRef != "pipeline:pipe@2" || tr.Pipeline.SpecCommit != "spec-commit-1" ||
		tr.Pipeline.OutputBranch != "master" || tr.Pipeline.Archived ||
		tr.Pipeline.Transform == nil || tr.Pipeline.Transform.Image != "alpine" ||
		tr.Pipeline.Transform.Hash == "" || !containsString(tr.Pipeline.Transform.EnvNames, "API_TOKEN") {
		t.Fatalf("pipeline = %+v", tr.Pipeline)
	}
	if len(tr.Inputs) != 1 || tr.Inputs[0].Key != "raw" || tr.Inputs[0].Repo != "raw" || tr.Inputs[0].Branch != "master" ||
		tr.Inputs[0].Commit != raw.ID || !tr.Inputs[0].Present || tr.Inputs[0].FileCount != 2 ||
		len(tr.Inputs[0].Files) != 2 || tr.Inputs[0].Files[0].Path != "in1.txt" ||
		tr.Inputs[0].Files[0].Hash != datasetTestSHA("input-one") ||
		tr.Inputs[0].Files[1].Path != "in2.txt" || tr.Inputs[0].Files[1].Hash != datasetTestSHA("input-two") {
		t.Fatalf("inputs = %+v", tr.Inputs)
	}
	if tr.Logs.JobID != "job-1" || tr.Logs.State != "available" || !tr.Logs.Available ||
		tr.Logs.FileCount != 1 || tr.Logs.Bytes == 0 ||
		strings.Join(tr.Logs.Lines, ",") != "line-one,line-two,line-three" || tr.Logs.Truncated {
		t.Fatalf("logs = %+v", tr.Logs)
	}
	if len(tr.EarlierVersions) != 0 || len(tr.Gaps) != 0 || !tr.Complete || tr.Truncated {
		t.Fatalf("completeness: earlier=%v gaps=%+v complete=%t truncated=%t", tr.EarlierVersions, tr.Gaps, tr.Complete, tr.Truncated)
	}
	// Redacted transform metadata never carries environment values.
	rawJSON, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "hunter2-secret-value") {
		t.Fatalf("trace leaked transform environment value: %s", rawJSON)
	}

	// Identical requests are byte-deterministic.
	codeA, bodyA := traceTestGetRaw(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt")
	codeB, bodyB := traceTestGetRaw(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=/result.txt")
	if codeA != http.StatusOK || codeB != http.StatusOK || bodyA != bodyB {
		t.Fatalf("trace responses not deterministic: %d/%d equal=%t", codeA, codeB, bodyA == bodyB)
	}

	// The log bound reports truncation and marks the report incomplete.
	var bounded client.DatasetTrace
	code = traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt&logsLimit=2", &bounded)
	if code != http.StatusOK {
		t.Fatalf("bounded trace status = %d", code)
	}
	if strings.Join(bounded.Logs.Lines, ",") != "line-two,line-three" || !bounded.Logs.Truncated ||
		bounded.Logs.Reason != "limit" || !bounded.Truncated || bounded.Complete {
		t.Fatalf("bounded logs = %+v truncated=%t complete=%t", bounded.Logs, bounded.Truncated, bounded.Complete)
	}
}

func TestDatasetTraceMissingArtifactAndMissingManifest(t *testing.T) {
	t.Run("missing artifact blob", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		d.name = "daemon-test"
		raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "in"}, nil, nil)
		out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "output-content"}, nil, []string{raw.ID})
		rec := &jobRec{
			ID: "job-1", Pipeline: "pipe", State: stateSuccess, Started: now(), Finished: now(),
			OutputCommit: out.ID, InputCommits: []string{raw.ID}, InputBindingVersion: 1,
			InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
			Worker:        "worker-1", WorkerKind: "worker",
			DatumIDs: []string{"d1"}, Processed: 1,
			DatumResults: map[string]datumState{
				"d1": {Outcome: stateSuccess, Files: []fileRef{{Path: "result.txt", Hash: datasetTestSHA("output-content"), Size: uint64(len("output-content"))}}},
			},
		}
		explainTestSaveJob(t, d, rec)
		traceTestWriteLog(t, d.logPath(rec.ID), "ok")
		if err := os.Remove(d.store.ObjectPath(datasetTestSHA("output-content"))); err != nil {
			t.Fatalf("remove artifact blob: %v", err)
		}
		h := traceTestHandler(d)
		var tr client.DatasetTrace
		code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &tr)
		if code != http.StatusOK {
			t.Fatalf("trace status = %d, want 200 report with gap", code)
		}
		if tr.Artifact == nil || tr.Artifact.Present || tr.Artifact.Hash != "" || tr.Artifact.Size != uint64(len("output-content")) {
			t.Fatalf("artifact = %+v, want present=false with reported size", tr.Artifact)
		}
		if tr.Complete || !hasTraceGap(tr.Gaps, "missing_artifact") {
			t.Fatalf("gaps = %+v complete=%t, want missing_artifact", tr.Gaps, tr.Complete)
		}
	})

	t.Run("no datum output evidence", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "in"}, nil, nil)
		out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "res"}, nil, []string{raw.ID})
		rec := &jobRec{
			ID: "job-1", Pipeline: "pipe", State: stateSuccess, Started: now(), Finished: now(),
			OutputCommit: out.ID, InputCommits: []string{raw.ID}, InputBindingVersion: 1,
			InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
			Worker:        "worker-1", WorkerKind: "worker",
			DatumIDs: []string{"other"}, Processed: 1,
			DatumResults: map[string]datumState{
				"other": {Outcome: stateSuccess, Files: []fileRef{{Path: "other.txt", Hash: datasetTestSHA("other"), Size: 5}}},
			},
		}
		explainTestSaveJob(t, d, rec)
		traceTestWriteLog(t, d.logPath(rec.ID), "ok")
		// The datum references a blob that need not exist for this test; only
		// the manifest's path mapping is inspected.
		h := traceTestHandler(d)
		var tr client.DatasetTrace
		code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &tr)
		if code != http.StatusOK {
			t.Fatalf("trace status = %d", code)
		}
		if tr.Datum != nil || len(tr.DatumCandidates) != 0 || tr.Complete || !hasTraceGap(tr.Gaps, "missing_artifact") {
			t.Fatalf("trace = %+v, want missing_artifact gap with no datum", tr)
		}
	})

	t.Run("missing manifest keeps job-level datum evidence", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "in"}, nil, nil)
		out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "res"}, nil, []string{raw.ID})
		rec := jobRec{
			ID: "job-legacy", Pipeline: "pipe", State: stateSuccess, OutputCommit: out.ID,
			InputCommits: []string{raw.ID}, InputBindingVersion: 1,
			InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
			DatumIDs:      []string{"d1"}, Processed: 1,
			DatumResults: map[string]datumState{
				"d1": {
					Outcome: stateSuccess,
					Files:   []fileRef{{Path: "result.txt", Hash: datasetTestSHA("res"), Size: 3}},
				},
			},
		}
		// Direct record write preserves a legacy record with no manifest.
		traceTestSaveDirectJob(t, d, rec)
		traceTestWriteLog(t, d.logPath(rec.ID), "ok")
		h := traceTestHandler(d)
		var tr client.DatasetTrace
		code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &tr)
		if code != http.StatusOK {
			t.Fatalf("trace status = %d", code)
		}
		if tr.Job == nil || tr.Job.ID != "job-legacy" || tr.Datum == nil || tr.Datum.DatumID != "d1" ||
			tr.Datum.OutputCommit != out.ID || !tr.Artifact.Present {
			t.Fatalf("legacy trace evidence = %+v", tr)
		}
		if tr.Complete || !hasTraceGap(tr.Gaps, "missing_manifest") || !hasTraceGap(tr.Gaps, "missing_worker") {
			t.Fatalf("gaps = %+v complete=%t, want missing_manifest and missing_worker", tr.Gaps, tr.Complete)
		}
	})
}

func TestDatasetTraceLogRetentionBoundary(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "in"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "res"}, nil, []string{raw.ID})
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	rec := &jobRec{
		ID: "job-old", Pipeline: "pipe", State: stateSuccess, Started: old, Finished: old,
		OutputCommit: out.ID, InputCommits: []string{raw.ID}, InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		Worker:        "worker-1", WorkerKind: "worker",
		DatumIDs: []string{"d1"}, Processed: 1,
		DatumResults: map[string]datumState{
			"d1": {Outcome: stateSuccess, Files: []fileRef{{Path: "result.txt", Hash: datasetTestSHA("res"), Size: 3}}},
		},
	}
	explainTestSaveJob(t, d, rec)
	logPath := d.logPath(rec.ID)
	traceTestWriteLog(t, logPath, "retained-line")
	stamp := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(logPath, stamp, stamp); err != nil {
		t.Fatal(err)
	}

	h := traceTestHandler(d)
	var before client.DatasetTrace
	if code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &before); code != http.StatusOK {
		t.Fatalf("trace before prune status = %d", code)
	}
	if before.Logs.State != "available" || !before.Logs.Available ||
		strings.Join(before.Logs.Lines, ",") != "retained-line" || !before.Complete {
		t.Fatalf("logs before prune = %+v complete=%t", before.Logs, before.Complete)
	}

	removed, _, err := d.pruneLogs(24*time.Hour, false, 0, "")
	if err != nil {
		t.Fatalf("pruneLogs: %v", err)
	}
	if removed != 1 {
		t.Fatalf("pruneLogs removed %d log(s), want 1", removed)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("pruned log still present (err=%v)", err)
	}

	var after client.DatasetTrace
	if code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &after); code != http.StatusOK {
		t.Fatalf("trace after prune status = %d", code)
	}
	if after.Logs.State != "expired" || after.Logs.Available || len(after.Logs.Lines) != 0 ||
		after.Complete || !hasTraceGap(after.Gaps, "logs_expired") {
		t.Fatalf("logs after prune = %+v gaps=%+v complete=%t", after.Logs, after.Gaps, after.Complete)
	}
}

func TestDatasetTraceEarlierVersionsAndMissingRevision(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	c1 := datasetTestCommit(t, d, "raw", "master", map[string]string{"a.txt": "one"}, nil, nil)
	c2 := datasetTestCommit(t, d, "raw", "master", map[string]string{"a.txt": "two"}, nil, nil)
	c3 := datasetTestCommit(t, d, "raw", "master", map[string]string{"a.txt": "three"}, nil, nil)

	h := traceTestHandler(d)
	var tr client.DatasetTrace
	code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=raw&ref=master&path=a.txt", &tr)
	if code != http.StatusOK {
		t.Fatalf("trace status = %d", code)
	}
	if tr.Origin != "commit" || tr.Job != nil || tr.Datum != nil || tr.Logs.State != "none" {
		t.Fatalf("manual-commit trace = %+v", tr)
	}
	if tr.Artifact == nil || tr.Artifact.Hash != datasetTestSHA("three") || !tr.Artifact.Present {
		t.Fatalf("artifact = %+v", tr.Artifact)
	}
	if len(tr.EarlierVersions) != 2 {
		t.Fatalf("earlier versions = %+v, want 2", tr.EarlierVersions)
	}
	if tr.EarlierVersions[0].Commit != c2.ID || tr.EarlierVersions[0].Hash != datasetTestSHA("two") ||
		tr.EarlierVersions[1].Commit != c1.ID || tr.EarlierVersions[1].Hash != datasetTestSHA("one") {
		t.Fatalf("earlier versions order/content = %+v", tr.EarlierVersions)
	}
	if tr.EarlierVersionsTruncated || tr.Truncated || !tr.Complete || len(tr.Gaps) != 0 {
		t.Fatalf("completeness = truncated %t/%t complete %t gaps %+v", tr.EarlierVersionsTruncated, tr.Truncated, tr.Complete, tr.Gaps)
	}

	var limited client.DatasetTrace
	code = traceTestGet(t, h, "/api/v1/datasets/trace?repo=raw&ref=master&path=a.txt&versionsLimit=1", &limited)
	if code != http.StatusOK {
		t.Fatalf("limited trace status = %d", code)
	}
	if len(limited.EarlierVersions) != 1 || limited.EarlierVersions[0].Commit != c2.ID ||
		!limited.EarlierVersionsTruncated || !limited.Truncated || limited.Complete {
		t.Fatalf("limited earlier versions = %+v truncated=%t/%t complete=%t",
			limited.EarlierVersions, limited.EarlierVersionsTruncated, limited.Truncated, limited.Complete)
	}

	// A referenced parent commit record that is gone is an explicit gap,
	// never a silently truncated history.
	if err := os.Remove(d.store.CommitPath("raw", c2.ID)); err != nil {
		t.Fatalf("remove parent commit record: %v", err)
	}
	var missing client.DatasetTrace
	code = traceTestGet(t, h, "/api/v1/datasets/trace?repo=raw&ref=master&path=a.txt", &missing)
	if code != http.StatusOK {
		t.Fatalf("missing-parent trace status = %d", code)
	}
	if missing.Complete || !hasTraceGap(missing.Gaps, "missing_revision") {
		t.Fatalf("missing-parent gaps = %+v complete=%t", missing.Gaps, missing.Complete)
	}
	if missing.Revision.Commit != c3.ID {
		t.Fatalf("revision = %+v, want %s", missing.Revision, c3.ID)
	}
}

func TestDatasetTraceErrorsPathNotFoundAndSyntax(t *testing.T) {
	d := newExplainTestDaemon(t)
	datasetTestCommit(t, d, "raw", "master", map[string]string{"a.txt": "one"}, nil, nil)
	h := traceTestHandler(d)
	cases := []struct {
		name   string
		path   string
		status int
	}{
		{"missing params", "/api/v1/datasets/trace", http.StatusBadRequest},
		{"missing path", "/api/v1/datasets/trace?repo=raw&ref=master", http.StatusBadRequest},
		{"missing ref", "/api/v1/datasets/trace?repo=raw&path=a.txt", http.StatusBadRequest},
		{"traversal path", "/api/v1/datasets/trace?repo=raw&ref=master&path=../a.txt", http.StatusBadRequest},
		{"dot path", "/api/v1/datasets/trace?repo=raw&ref=master&path=./a.txt", http.StatusBadRequest},
		{"empty segment", "/api/v1/datasets/trace?repo=raw&ref=master&path=a//b.txt", http.StatusBadRequest},
		{"backslash path", "/api/v1/datasets/trace?repo=raw&ref=master&path=a%5Cb.txt", http.StatusBadRequest},
		{"root path", "/api/v1/datasets/trace?repo=raw&ref=master&path=/", http.StatusBadRequest},
		{"negative logs limit", "/api/v1/datasets/trace?repo=raw&ref=master&path=a.txt&logsLimit=-1", http.StatusBadRequest},
		{"non-integer versions limit", "/api/v1/datasets/trace?repo=raw&ref=master&path=a.txt&versionsLimit=x", http.StatusBadRequest},
		{"path not found", "/api/v1/datasets/trace?repo=raw&ref=master&path=nope.txt", http.StatusNotFound},
		{"missing revision", "/api/v1/datasets/trace?repo=raw&ref=nope&path=a.txt", http.StatusNotFound},
		{"missing repo", "/api/v1/datasets/trace?repo=nope&ref=master&path=a.txt", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, body := traceTestGetRaw(t, h, tc.path); code != tc.status {
				t.Fatalf("GET %s status = %d, want %d body=%s", tc.path, code, tc.status, body)
			}
		})
	}
	var ok client.DatasetTrace
	if code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=raw&ref=master&path=/a.txt", &ok); code != http.StatusOK {
		t.Fatalf("leading-slash trace status = %d", code)
	}
	if ok.Path != "a.txt" {
		t.Fatalf("normalized path = %q, want a.txt", ok.Path)
	}
}

func hasTraceGap(gaps []client.TraceGap, code string) bool {
	for _, g := range gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}
