package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func traceCLITestServer(t *testing.T) (*httptest.Server, map[string]string) {
	t.Helper()
	lastQuery := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.URL.Query() {
			lastQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/trace" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		if r.URL.Query().Get("repo") == "missing" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision \"master\" not found in repo \"missing\""})
			return
		}
		digest := "sha256:" + strings.Repeat("a", 64)
		_ = json.NewEncoder(w).Encode(client.DatasetTrace{
			SchemaVersion: client.TraceSchemaVersion,
			Revision: client.DatasetRevisionRef{
				Repo: r.URL.Query().Get("repo"), Ref: r.URL.Query().Get("ref"),
				Kind: "branch", Commit: "c222222222222222", Branch: "master",
			},
			Path:      r.URL.Query().Get("path"),
			Origin:    "pipeline",
			Ambiguous: true,
			Artifact:  &client.TraceArtifact{Path: "result.txt", Size: 7, Hash: "hash-out", Present: true},
			Datum: &client.ManifestDatumResult{
				DatumID: "d1", Outcome: "success", InputHash: "agg",
				InputFiles:   []client.ManifestDatumFile{{Path: "in.txt", Hash: "hash-in", Size: 3}},
				OutputFiles:  []client.ManifestDatumFile{{Path: "result.txt", Hash: "hash-one", Size: 3}},
				OutputCommit: "c222222222222222",
			},
			DatumCandidates: []client.TraceDatumCandidate{
				{DatumID: "d1", Outcome: "success", OutputCommit: "c222222222222222", Hash: "hash-one", Size: 3, Selected: true},
				{DatumID: "d2", Outcome: "success", OutputCommit: "c222222222222222", Hash: "hash-two", Size: 3},
			},
			Job: &client.LineageJob{
				ID: "job-1", Pipeline: "pipe", PipelineVersion: 2, PipelineVersionRef: "pipeline:pipe@2",
				SpecCommit: "spec-1", State: "success", Worker: "worker-1", WorkerKind: "worker",
				WorkerLabels: []string{"cpu"}, Image: "alpine", ImageDigest: &digest,
				OutputCommit: "c222222222222222", InputCommits: []string{"c111111111111111"},
				InputBindings: []client.ManifestInput{{Path: []int{}, Key: "raw", Repo: "raw", Branch: "master", Commit: "c111111111111111"}},
				Manifest: &client.LineageManifest{
					ID: "manifest-1", SchemaVersion: 1, JobID: "job-1", State: "success",
					InputCommits: []string{"c111111111111111"}, DatumResults: []client.ManifestDatumResult{},
				},
			},
			Inputs: []client.TraceInput{{
				Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master",
				Commit: "c111111111111111", Present: true, FileCount: 1,
				Files: []client.FileInfo{{Path: "in.txt", Size: 3, Hash: "hash-in"}},
			}},
			Pipeline: &client.TracePipeline{
				Name: "pipe", Version: 2, VersionRef: "pipeline:pipe@2", SpecCommit: "spec-1",
				OutputBranch: "master", Transform: &client.ManifestTransform{
					Image: "alpine", Hash: "transform-hash", Cmd: []string{"sh", "-c", "cat"},
					EnvNames: []string{"API_TOKEN"}, SecretNames: []string{"credentials"},
				},
			},
			Worker: &client.TraceWorker{
				Identity: "worker-1", Kind: "worker", Labels: []string{"cpu"},
				Image: "alpine", ImageDigest: &digest,
			},
			Logs: client.TraceLogs{
				JobID: "job-1", State: "available", Available: true, FileCount: 1, Bytes: 40,
				Lines: []string{"run with trace-secret-value"}, Limit: 100,
			},
			EarlierVersions: []client.TraceVersion{{
				Commit: "c000000000000000", Repo: "out", Branch: "master",
				Size: 3, Hash: "hash-old", Finished: true,
			}},
			Gaps:     []client.TraceGap{},
			Complete: true,
		})
	}))
	t.Cleanup(srv.Close)
	return srv, lastQuery
}

func TestTraceArgParsing(t *testing.T) {
	cases := []struct {
		raw      string
		wantRepo string
		wantRef  string
		wantPath string
		wantErr  bool
	}{
		{"data@v1:dir/file.txt", "data", "v1", "dir/file.txt", false},
		{"data@0123456789abcdef:/a.txt", "data", "0123456789abcdef", "a.txt", false},
		{" data@release:a:b.txt ", "data", "release", "a:b.txt", false},
		{"", "", "", "", true},
		{"data@master", "", "", "", true},
		{"@master:a.txt", "", "", "", true},
		{"data@:a.txt", "", "", "", true},
		{"data@a@b:a.txt", "", "", "", true},
		{"data@master:", "", "", "", true},
		{"data@master:/", "", "", "", true},
		{"data@master://a.txt", "", "", "", true},
		{"data@master:../a.txt", "", "", "", true},
		{"data@master:a//b.txt", "", "", "", true},
		{"data@master:a/./b.txt", "", "", "", true},
		{"data@master:a\\b.txt", "", "", "", true},
	}
	for _, tc := range cases {
		repo, ref, path, err := parseTraceArg(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("parseTraceArg(%q) = %q, %q, %q; want error", tc.raw, repo, ref, path)
			}
			continue
		}
		if err != nil || repo != tc.wantRepo || ref != tc.wantRef || path != tc.wantPath {
			t.Fatalf("parseTraceArg(%q) = %q, %q, %q, %v; want %q, %q, %q", tc.raw, repo, ref, path, err, tc.wantRepo, tc.wantRef, tc.wantPath)
		}
	}
}

func TestTraceCLIJSONHumanAndErrors(t *testing.T) {
	srv, lastQuery := traceCLITestServer(t)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() {
		SetAddr(oldAddr)
		SetAuth("", "")
	})

	out, errOut, err := runJSONContractCommand(t, newTraceCmd(), "out@master:result.txt", "--json", "--logs-limit", "25", "--versions-limit", "5")
	if err != nil || errOut != "" {
		t.Fatalf("trace --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "trace", out)
	assertSchemaVersion(t, "trace", raw, client.TraceSchemaVersion)
	assertKeys(t, "trace", raw,
		"schemaVersion", "revision", "path", "origin", "ambiguous", "artifact", "datum",
		"datumCandidates", "datumCandidatesTruncated", "job", "inputs", "pipeline", "worker",
		"logs", "earlierVersions", "earlierVersionsTruncated", "gaps", "complete", "truncated")
	if lastQuery["repo"] != "out" || lastQuery["ref"] != "master" || lastQuery["path"] != "result.txt" ||
		lastQuery["logsLimit"] != "25" || lastQuery["versionsLimit"] != "5" {
		t.Fatalf("trace query = %v", lastQuery)
	}

	human, errOut, err := runJSONContractCommand(t, newTraceCmd(), "out@master:/result.txt")
	if err != nil || errOut != "" {
		t.Fatalf("trace human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"trace: out@master [branch c222222222222222 branch=master] path=result.txt",
		"complete: true truncated: false origin: pipeline ambiguous: true",
		"artifact: path=result.txt size=7 hash=hash-out present=true",
		"datum: d1 outcome=success inputHash=agg outputCommit=c222222222222222",
		"datum input in.txt size=3 hash=hash-in",
		"datum output result.txt size=3 hash=hash-one",
		"datum candidates: 2",
		"job: id=job-1 pipeline=pipe version=2 versionRef=pipeline:pipe@2 specCommit=spec-1",
		"manifest: id=manifest-1 schemaVersion=1",
		"pipeline: name=pipe version=2 versionRef=pipeline:pipe@2 specCommit=spec-1",
		"transform: image=alpine hash=transform-hash",
		"worker: identity=worker-1 kind=worker labels=cpu",
		"key=raw name=raw repo=raw@master path=[] commit=c111111111111111 present=true files=1",
		"file in.txt size=3 hash=hash-in",
		"logs: job=job-1 state=available available=true files=1",
		"| run with trace-secret-value",
		"earlier versions: 1",
		"commit=c000000000000000 repo=out branch=master size=3 hash=hash-old",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("trace human output missing %q:\n%s", want, human)
		}
	}

	// Configured credentials are redacted from JSON and human output.
	SetAuth("user", "trace-secret-value")
	out, errOut, err = runJSONContractCommand(t, newTraceCmd(), "out@master:result.txt", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("trace redaction --json: %v stderr=%s", err, errOut)
	}
	if strings.Contains(out, "trace-secret-value") {
		t.Fatalf("trace JSON leaked configured credential:\n%s", out)
	}
	human, errOut, err = runJSONContractCommand(t, newTraceCmd(), "out@master:result.txt")
	if err != nil || errOut != "" {
		t.Fatalf("trace redaction human: %v stderr=%s", err, errOut)
	}
	if strings.Contains(human, "trace-secret-value") {
		t.Fatalf("trace human output leaked configured credential:\n%s", human)
	}
	SetAuth("", "")

	// Missing path/revision from the API becomes a not_found envelope.
	out, errOut, err = runJSONContractCommand(t, newTraceCmd(), "missing@master:a.txt", "--json")
	if err == nil {
		t.Fatal("expected not_found error")
	}
	if out != "" {
		t.Fatalf("error stdout = %q, want empty", out)
	}
	assertEnvelope(t, "trace not found", errOut, ErrorCodeNotFound, 1, http.StatusNotFound)
	if ExitCode(err) != 1 {
		t.Fatalf("exit code = %d, want 1", ExitCode(err))
	}

	usageCases := []struct {
		name string
		args []string
	}{
		{"missing arg", []string{"--json"}},
		{"missing colon", []string{"data@master", "--json"}},
		{"empty repo", []string{"@master:a.txt", "--json"}},
		{"empty ref", []string{"data@:a.txt", "--json"}},
		{"extra at", []string{"data@a@b:a.txt", "--json"}},
		{"empty path", []string{"data@master:", "--json"}},
		{"root path", []string{"data@master:/", "--json"}},
		{"traversal path", []string{"data@master:../a.txt", "--json"}},
		{"empty segment", []string{"data@master:a//b.txt", "--json"}},
		{"backslash path", []string{"data@master:a\\b.txt", "--json"}},
		{"negative logs limit", []string{"data@master:a.txt", "--logs-limit", "-1", "--json"}},
		{"negative versions limit", []string{"data@master:a.txt", "--versions-limit", "-2", "--json"}},
	}
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, newTraceCmd(), tc.args...)
			if err == nil {
				t.Fatal("expected usage error")
			}
			if out != "" {
				t.Fatalf("stdout = %q, want empty", out)
			}
			assertEnvelope(t, tc.name, errOut, ErrorCodeUsage, 2, 0)
			if ExitCode(err) != 2 {
				t.Fatalf("exit code = %d, want 2", ExitCode(err))
			}
		})
	}
}
