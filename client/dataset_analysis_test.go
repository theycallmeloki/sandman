package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDatasetAnalysisClientMethodsAndJSONShape(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for k := range r.URL.Query() {
			gotQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/datasets/diff":
			_ = json.NewEncoder(w).Encode(DatasetDiff{
				SchemaVersion:   DatasetAnalysisSchemaVersion,
				From:            DatasetRevisionRef{Repo: "r", Ref: "v1", Kind: "tag", Commit: "c1", Branch: "master", Tag: "r@v1"},
				To:              DatasetRevisionRef{Repo: "r", Ref: "main", Kind: "branch", Commit: "c2", Branch: "main"},
				RenameDetection: "none",
				Summary:         DatasetDiffSummary{Added: 1, TotalChanges: 1, AddedBytes: 3},
				Changes:         []DatasetDiffChange{{Path: "a", Status: "added", NewHash: "h1", NewSize: uint64Ptr(3)}},
				Total:           1, Limit: 10, Offset: 0,
			})
		case "/api/v1/datasets/lineage":
			if r.URL.Query().Get("repo") == "missing" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(DatasetLineage{
				SchemaVersion: DatasetAnalysisSchemaVersion,
				Revision:      DatasetRevisionRef{Repo: "r", Ref: "c2", Kind: "commit", Commit: "c2", Branch: "master"},
				Root:          "c2",
				Nodes: []LineageNode{{
					Commit: "c2", Repo: "r", Depth: 0, Finished: true,
					Provenance: []string{}, Files: []FileInfo{{Path: "a", Size: 3, Hash: "h1"}},
					Inputs: []LineageInput{}, ProducerJob: &LineageJob{
						ID: "j1", Pipeline: "p", PipelineVersion: 2, PipelineVersionRef: "pipeline:p@2",
						InputCommits: []string{"c1"}, InputBindings: []ManifestInput{}, WorkerLabels: []string{},
						Manifest: &LineageManifest{ID: "mid", DatumResults: []ManifestDatumResult{}, InputCommits: []string{"c1"}},
					},
				}},
				Gaps: []LineageGap{}, Complete: true,
			})
		case "/api/v1/datasets/impact":
			_ = json.NewEncoder(w).Encode(DatasetImpact{
				SchemaVersion: DatasetAnalysisSchemaVersion,
				Revision:      DatasetRevisionRef{Repo: "r", Ref: "master", Kind: "branch", Commit: "c1", Branch: "master"},
				AffectedPipelines: []ImpactPipeline{{
					Pipeline: "p", Role: "direct", Hop: 0, Branches: []string{"master"}, Via: []string{"r"},
					Bindings: []ImpactBinding{{Path: []int{}, Key: "r", Repo: "r", Branch: "master", Head: "c1"}},
					State:    "running", Version: 1, OutputBranch: "master",
					BlockedBy: []string{}, Jobs: []ImpactJob{}, JobCount: 0,
				}},
				AffectedBranches: []string{"master"},
				Summary:          ImpactSummary{Direct: 1, Total: 1},
				Warnings:         []string{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	diff, err := c.DatasetDiff(DatasetDiffQuery{FromRepo: "r", FromRef: "v1", ToRepo: "r", ToRef: "main", Limit: 10, Offset: 2})
	if err != nil {
		t.Fatalf("DatasetDiff: %v", err)
	}
	if gotPath != "/api/v1/datasets/diff" || gotQuery["fromRepo"] != "r" || gotQuery["fromRef"] != "v1" ||
		gotQuery["toRepo"] != "r" || gotQuery["toRef"] != "main" || gotQuery["limit"] != "10" || gotQuery["offset"] != "2" {
		t.Fatalf("diff request path=%s query=%v", gotPath, gotQuery)
	}
	if diff.SchemaVersion != DatasetAnalysisSchemaVersion || diff.From.Kind != "tag" || diff.From.Tag != "r@v1" ||
		len(diff.Changes) != 1 || diff.Changes[0].Path != "a" || diff.Changes[0].NewSize == nil || *diff.Changes[0].NewSize != 3 {
		t.Fatalf("diff response = %+v", diff)
	}

	lin, err := c.DatasetLineage("r", "c2", 25)
	if err != nil {
		t.Fatalf("DatasetLineage: %v", err)
	}
	if gotPath != "/api/v1/datasets/lineage" || gotQuery["repo"] != "r" || gotQuery["ref"] != "c2" || gotQuery["filesLimit"] != "25" {
		t.Fatalf("lineage request path=%s query=%v", gotPath, gotQuery)
	}
	if lin.Root != "c2" || len(lin.Nodes) != 1 || lin.Nodes[0].ProducerJob == nil || lin.Nodes[0].ProducerJob.Manifest.ID != "mid" {
		t.Fatalf("lineage response = %+v", lin)
	}

	imp, err := c.DatasetImpact("r", "master", 5)
	if err != nil {
		t.Fatalf("DatasetImpact: %v", err)
	}
	if gotPath != "/api/v1/datasets/impact" || gotQuery["repo"] != "r" || gotQuery["ref"] != "master" || gotQuery["jobsLimit"] != "5" {
		t.Fatalf("impact request path=%s query=%v", gotPath, gotQuery)
	}
	if len(imp.AffectedPipelines) != 1 || imp.AffectedPipelines[0].Pipeline != "p" || imp.Summary.Direct != 1 {
		t.Fatalf("impact response = %+v", imp)
	}

	// Standard client error decoding applies to the new endpoints.
	if _, err := c.DatasetLineage("missing", "master", 0); err == nil {
		t.Fatal("expected not-found error")
	} else if ce, ok := err.(*Error); !ok || ce.Status != http.StatusNotFound || ce.Message != "not found" {
		t.Fatalf("client error = %#v", err)
	}
}

func uint64Ptr(v uint64) *uint64 { return &v }
