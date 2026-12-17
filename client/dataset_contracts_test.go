package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Contract tests for the dataset analysis client query encoding: zero bounds
// and offsets are omitted so the server defaults apply, positive bounds are
// sent under their documented camelCase names, and values are URL-encoded.
func TestDatasetAnalysisClientQueryContracts(t *testing.T) {
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				To:              DatasetRevisionRef{Repo: "r", Ref: "master", Kind: "branch", Commit: "c2", Branch: "master"},
				RenameDetection: "none",
				Changes:         []DatasetDiffChange{},
			})
		case "/api/v1/datasets/lineage":
			_ = json.NewEncoder(w).Encode(DatasetLineage{
				SchemaVersion: DatasetAnalysisSchemaVersion,
				Revision:      DatasetRevisionRef{Repo: "r", Ref: "master", Kind: "branch", Commit: "c2", Branch: "master"},
				Root:          "c2", Nodes: []LineageNode{}, Gaps: []LineageGap{}, Complete: true,
			})
		case "/api/v1/datasets/impact":
			_ = json.NewEncoder(w).Encode(DatasetImpact{
				SchemaVersion:     DatasetAnalysisSchemaVersion,
				Revision:          DatasetRevisionRef{Repo: "r", Ref: "master", Kind: "branch", Commit: "c2", Branch: "master"},
				AffectedPipelines: []ImpactPipeline{}, AffectedBranches: []string{},
				Summary: ImpactSummary{}, Warnings: []string{},
			})
		case "/api/v1/datasets/trace":
			_ = json.NewEncoder(w).Encode(DatasetTrace{
				SchemaVersion: TraceSchemaVersion,
				Revision:      DatasetRevisionRef{Repo: "r", Ref: "master", Kind: "branch", Commit: "c2", Branch: "master"},
				Path:          "dir/file name.txt", Origin: "commit",
				Artifact:        &TraceArtifact{Path: "dir/file name.txt", Present: true},
				DatumCandidates: []TraceDatumCandidate{}, Inputs: []TraceInput{},
				Logs:            TraceLogs{State: "none", Lines: []string{}, Limit: 100},
				EarlierVersions: []TraceVersion{}, Gaps: []TraceGap{}, Complete: true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	}))
	defer srv.Close()
	c := New(srv.URL[len("http://"):])

	// Zero bounds/offset are omitted; required params stay present.
	if _, err := c.DatasetDiff(DatasetDiffQuery{FromRepo: "r", FromRef: "v1", ToRepo: "r", ToRef: "master"}); err != nil {
		t.Fatalf("DatasetDiff zero bounds: %v", err)
	}
	for _, k := range []string{"limit", "offset"} {
		if _, ok := gotQuery[k]; ok {
			t.Fatalf("DatasetDiff zero %s sent: %v", k, gotQuery)
		}
	}
	if _, err := c.DatasetLineage("r", "master", 0); err != nil {
		t.Fatalf("DatasetLineage zero limit: %v", err)
	}
	if _, ok := gotQuery["filesLimit"]; ok {
		t.Fatalf("DatasetLineage zero filesLimit sent: %v", gotQuery)
	}
	if _, err := c.DatasetImpact("r", "master", 0); err != nil {
		t.Fatalf("DatasetImpact zero limit: %v", err)
	}
	if _, ok := gotQuery["jobsLimit"]; ok {
		t.Fatalf("DatasetImpact zero jobsLimit sent: %v", gotQuery)
	}
	if _, err := c.DatasetTrace(TraceQuery{Repo: "r", Ref: "master", Path: "dir/file name.txt"}); err != nil {
		t.Fatalf("DatasetTrace zero limits: %v", err)
	}
	for _, k := range []string{"logsLimit", "versionsLimit"} {
		if _, ok := gotQuery[k]; ok {
			t.Fatalf("DatasetTrace zero %s sent: %v", k, gotQuery)
		}
	}
	if gotQuery["path"] != "dir/file name.txt" {
		t.Fatalf("DatasetTrace encoded path = %q", gotQuery["path"])
	}

	// Positive bounds/offsets are sent under their contract names.
	if _, err := c.DatasetDiff(DatasetDiffQuery{FromRepo: "r", FromRef: "v1", ToRepo: "r", ToRef: "master", Limit: 5, Offset: 10}); err != nil {
		t.Fatalf("DatasetDiff positive bounds: %v", err)
	}
	if gotQuery["limit"] != "5" || gotQuery["offset"] != "10" {
		t.Fatalf("DatasetDiff positive query = %v", gotQuery)
	}
	if _, err := c.DatasetLineage("r", "master", 7); err != nil {
		t.Fatalf("DatasetLineage positive limit: %v", err)
	}
	if gotQuery["filesLimit"] != "7" {
		t.Fatalf("DatasetLineage positive query = %v", gotQuery)
	}
	if _, err := c.DatasetImpact("r", "master", 9); err != nil {
		t.Fatalf("DatasetImpact positive limit: %v", err)
	}
	if gotQuery["jobsLimit"] != "9" {
		t.Fatalf("DatasetImpact positive query = %v", gotQuery)
	}
	if _, err := c.DatasetTrace(TraceQuery{Repo: "r", Ref: "master", Path: "a.txt", LogsLimit: 3, VersionsLimit: 4}); err != nil {
		t.Fatalf("DatasetTrace positive limits: %v", err)
	}
	if gotQuery["logsLimit"] != "3" || gotQuery["versionsLimit"] != "4" {
		t.Fatalf("DatasetTrace positive query = %v", gotQuery)
	}
}
