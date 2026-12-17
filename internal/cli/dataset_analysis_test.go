package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func datasetAnalysisTestServer(t *testing.T) (*httptest.Server, map[string]string) {
	t.Helper()
	lastQuery := map[string]string{}
	size := func(v uint64) *uint64 { return &v }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.URL.Query() {
			lastQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/datasets/diff":
			_ = json.NewEncoder(w).Encode(client.DatasetDiff{
				SchemaVersion: client.DatasetAnalysisSchemaVersion,
				From: client.DatasetRevisionRef{
					Repo: r.URL.Query().Get("fromRepo"), Ref: r.URL.Query().Get("fromRef"),
					Kind: "tag", Commit: "c111111111111111", Branch: "master", Tag: "data@v1",
				},
				To: client.DatasetRevisionRef{
					Repo: r.URL.Query().Get("toRepo"), Ref: r.URL.Query().Get("toRef"),
					Kind: "branch", Commit: "c222222222222222", Branch: "master",
				},
				RenameDetection: "none",
				Summary: client.DatasetDiffSummary{
					Added: 1, Modified: 1, Deleted: 1, TotalChanges: 3,
				},
				Changes: []client.DatasetDiffChange{
					{Path: "added.txt", Status: "added", NewHash: "hash-a", NewSize: size(3)},
					{Path: "mod.txt", Status: "modified", OldHash: "hash-old", OldSize: size(3), NewHash: "hash-new", NewSize: size(4)},
				},
				Total: 3, Limit: 2, Offset: 0, HasMore: true, NextOffset: intPtr(2),
			})
		case "/api/v1/datasets/lineage":
			if r.URL.Query().Get("repo") == "missing" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision \"nope\" not found in repo \"missing\""})
				return
			}
			_ = json.NewEncoder(w).Encode(client.DatasetLineage{
				SchemaVersion: client.DatasetAnalysisSchemaVersion,
				Revision: client.DatasetRevisionRef{
					Repo: r.URL.Query().Get("repo"), Ref: r.URL.Query().Get("ref"),
					Kind: "branch", Commit: "c222222222222222", Branch: "master",
				},
				Root: "c222222222222222",
				Nodes: []client.LineageNode{{
					Commit: "c222222222222222", Repo: "out", Branch: "master", Finished: true, Depth: 0,
					Provenance: []string{"c111111111111111"}, FileCount: 1,
					Files:  []client.FileInfo{{Path: "result.txt", Size: 4, Hash: "hash-out"}},
					Inputs: []client.LineageInput{{Path: []int{}, Key: "raw", Repo: "raw", Branch: "master", Commit: "c111111111111111", Present: true}},
					ProducerJob: &client.LineageJob{
						ID: "job-1", Pipeline: "pipe", PipelineVersion: 2, PipelineVersionRef: "pipeline:pipe@2",
						State: "success", Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"gpu"},
						InputCommits: []string{"c111111111111111"}, InputBindings: []client.ManifestInput{},
						OutputCommit: "c222222222222222",
						Manifest: &client.LineageManifest{
							ID: "manifest-1", SchemaVersion: 1, JobID: "job-1", State: "success",
							InputCommits: []string{"c111111111111111"}, DatumResults: []client.ManifestDatumResult{},
						},
					},
				}},
				Gaps: []client.LineageGap{}, Complete: true,
			})
		case "/api/v1/datasets/impact":
			_ = json.NewEncoder(w).Encode(client.DatasetImpact{
				SchemaVersion: client.DatasetAnalysisSchemaVersion,
				Revision: client.DatasetRevisionRef{
					Repo: r.URL.Query().Get("repo"), Ref: r.URL.Query().Get("ref"),
					Kind: "branch", Commit: "c111111111111111", Branch: "master",
				},
				AffectedPipelines: []client.ImpactPipeline{{
					Pipeline: "p-direct", Role: "direct", Hop: 0,
					Branches: []string{"master"}, Via: []string{"raw"},
					Bindings: []client.ImpactBinding{{Path: []int{}, Key: "raw", Repo: "raw", Branch: "master", Head: "c111111111111111"}},
					State:    "running", Version: 1, OutputBranch: "master", BlockedBy: []string{},
					Jobs:     []client.ImpactJob{{ID: "j1", Pipeline: "p-direct", State: "success", InputCommits: []string{"c111111111111111"}}},
					JobCount: 1,
				}, {
					Pipeline: "p-stopped", Role: "downstream", Hop: 1,
					Branches: []string{"published"}, Via: []string{"p-direct"},
					Bindings: []client.ImpactBinding{{Path: []int{}, Key: "p-direct", Repo: "p-direct", Branch: "published"}},
					Stopped:  true, State: "paused", Version: 1, OutputBranch: "master",
					BlockedBy: []string{}, Jobs: []client.ImpactJob{}, JobCount: 0,
				}},
				AffectedBranches: []string{"master", "published"},
				Summary:          client.ImpactSummary{Direct: 1, Downstream: 1, Total: 2, Stopped: 1, Blocked: 1, AffectedJobs: 1},
				Warnings:         []string{"pipeline \"p-stopped\" is stopped; affected work waits until it is started"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, lastQuery
}

func intPtr(v int) *int { return &v }

func TestDatasetCLIJSONAndHuman(t *testing.T) {
	srv, lastQuery := datasetAnalysisTestServer(t)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })

	// diff --json
	out, errOut, err := runJSONContractCommand(t, newDatasetDiffCmd(), "data@v1", "data@master", "--json", "--limit", "2", "--offset", "0")
	if err != nil || errOut != "" {
		t.Fatalf("diff --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "diff", out)
	assertSchemaVersion(t, "diff", raw, client.DatasetAnalysisSchemaVersion)
	assertKeys(t, "diff", raw, "schemaVersion", "from", "to", "renameDetection", "summary", "changes", "total", "limit", "offset", "hasMore", "nextOffset")
	if lastQuery["fromRepo"] != "data" || lastQuery["fromRef"] != "v1" || lastQuery["toRepo"] != "data" || lastQuery["toRef"] != "master" ||
		lastQuery["limit"] != "2" {
		t.Fatalf("diff query = %v", lastQuery)
	}
	human, errOut, err := runJSONContractCommand(t, newDatasetDiffCmd(), "data@v1", "data@master", "--limit", "2")
	if err != nil || errOut != "" {
		t.Fatalf("diff human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{"from: data@v1 [tag c111111111111111", "to: data@master [branch c222222222222222", "rename detection: none",
		"changes: 3", "+ added.txt size=3 hash=hash-a", "~ mod.txt oldSize=3 newSize=4 oldHash=hash-old newHash=hash-new",
		"showing 1-2 of 3 changes", "next page: --offset 2"} {
		if !strings.Contains(human, want) {
			t.Fatalf("diff human output missing %q:\n%s", want, human)
		}
	}

	// lineage --json and human
	out, errOut, err = runJSONContractCommand(t, newDatasetLineageCmd(), "out@master", "--json", "--files-limit", "50")
	if err != nil || errOut != "" {
		t.Fatalf("lineage --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "lineage", out)
	assertSchemaVersion(t, "lineage", raw, client.DatasetAnalysisSchemaVersion)
	assertKeys(t, "lineage", raw, "schemaVersion", "revision", "root", "nodes", "gaps", "complete", "truncated")
	if lastQuery["repo"] != "out" || lastQuery["ref"] != "master" || lastQuery["filesLimit"] != "50" {
		t.Fatalf("lineage query = %v", lastQuery)
	}
	human, errOut, err = runJSONContractCommand(t, newDatasetLineageCmd(), "out@master")
	if err != nil || errOut != "" {
		t.Fatalf("lineage human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{"lineage: out@master [branch c222222222222222", "complete: true", "node c222222222222222 depth=0",
		"file result.txt size=4 hash=hash-out", "producer job job-1 pipeline=pipe version=2",
		"worker worker-1 kind=worker labels=gpu", "manifest manifest-1 schemaVersion=1",
		"key=raw repo=raw@master", "commit=c111111111111111 present=true"} {
		if !strings.Contains(human, want) {
			t.Fatalf("lineage human output missing %q:\n%s", want, human)
		}
	}

	// impact --json and human
	out, errOut, err = runJSONContractCommand(t, newDatasetImpactCmd(), "raw@master", "--json", "--jobs-limit", "10")
	if err != nil || errOut != "" {
		t.Fatalf("impact --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "impact", out)
	assertSchemaVersion(t, "impact", raw, client.DatasetAnalysisSchemaVersion)
	assertKeys(t, "impact", raw, "schemaVersion", "revision", "affectedPipelines", "affectedBranches", "summary", "warnings")
	if lastQuery["repo"] != "raw" || lastQuery["ref"] != "master" || lastQuery["jobsLimit"] != "10" {
		t.Fatalf("impact query = %v", lastQuery)
	}
	human, errOut, err = runJSONContractCommand(t, newDatasetImpactCmd(), "raw@master")
	if err != nil || errOut != "" {
		t.Fatalf("impact human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{"impact: raw@master", "affected pipelines: 2 (direct 1, downstream 1, stopped 1, blocked 1)",
		"affected branches: master, published", "pipeline p-direct role=direct hop=0", "binding key=raw name= repo=raw@master",
		"job j1 state=success", "pipeline p-stopped role=downstream hop=1", "stopped=true", "warnings:",
		"pipeline \"p-stopped\" is stopped"} {
		if !strings.Contains(human, want) {
			t.Fatalf("impact human output missing %q:\n%s", want, human)
		}
	}
}

func TestDatasetRevisionArgParsing(t *testing.T) {
	cases := []struct {
		raw      string
		wantRepo string
		wantRef  string
		wantErr  bool
	}{
		{"data", "data", "master", false},
		{"data@v1", "data", "v1", false},
		{"data@0123456789abcdef", "data", "0123456789abcdef", false},
		{" data@release ", "data", "release", false},
		{"", "", "", true},
		{"@v1", "", "", true},
		{"data@", "", "", true},
		{"data@v1@v2", "", "", true},
	}
	for _, tc := range cases {
		repo, ref, err := parseDatasetRevisionArg(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("parseDatasetRevisionArg(%q) = %q, %q; want error", tc.raw, repo, ref)
			}
			continue
		}
		if err != nil || repo != tc.wantRepo || ref != tc.wantRef {
			t.Fatalf("parseDatasetRevisionArg(%q) = %q, %q, %v; want %q, %q", tc.raw, repo, ref, err, tc.wantRepo, tc.wantRef)
		}
	}
}

func TestDatasetCLIJSONErrorsAndUsage(t *testing.T) {
	srv, _ := datasetAnalysisTestServer(t)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })

	// API 404 becomes a not_found envelope on stderr with exit code 1.
	out, errOut, err := runJSONContractCommand(t, newDatasetLineageCmd(), "missing@nope", "--json")
	if err == nil {
		t.Fatal("expected not_found error")
	}
	if out != "" {
		t.Fatalf("error stdout = %q, want empty", out)
	}
	assertEnvelope(t, "lineage not found", errOut, ErrorCodeNotFound, 1, http.StatusNotFound)
	if ExitCode(err) != 1 {
		t.Fatalf("exit code = %d, want 1", ExitCode(err))
	}

	// Usage errors (missing args, negative flags, malformed ref) are
	// structured usage_error envelopes with exit code 2.
	usageCases := []struct {
		name string
		args []string
		cmd  func(args ...string) (string, string, error)
	}{
		{"diff missing arg", []string{"data@v1", "--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
		}},
		{"diff negative limit", []string{"data@v1", "data@master", "--limit", "-1", "--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
		}},
		{"diff malformed ref", []string{"data@", "data@master", "--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
		}},
		{"lineage missing arg", []string{"--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetLineageCmd(), args...)
		}},
		{"lineage negative files limit", []string{"out@master", "--files-limit", "-2", "--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetLineageCmd(), args...)
		}},
		{"impact missing arg", []string{"--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetImpactCmd(), args...)
		}},
		{"impact negative jobs limit", []string{"raw@master", "--jobs-limit", "-3", "--json"}, func(args ...string) (string, string, error) {
			return runJSONContractCommand(t, newDatasetImpactCmd(), args...)
		}},
	}
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := tc.cmd(tc.args...)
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
