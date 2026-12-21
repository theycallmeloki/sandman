package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestDatasetExplorationClientQueryContracts covers the page, preview, and
// profile client methods against one fake server: optional zero bounds are
// omitted so server defaults apply, positive bounds use the documented
// camelCase names, and repo/ref/prefix/path values are URL-encoded.
func TestDatasetExplorationClientQueryContracts(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for k := range r.URL.Query() {
			gotQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		rev := DatasetRevisionRef{Repo: "data repo", Ref: "feature/one", Kind: "branch", Commit: "0123456789abcdef", Branch: "feature/one"}
		switch r.URL.Path {
		case "/api/v1/datasets/overview":
			_ = json.NewEncoder(w).Encode(DatasetOverview{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev,
				ChangedFiles: DatasetOverviewChangedFiles{HasBase: true, Summary: DatasetDiffSummary{}},
				Quality:      DatasetOverviewQuality{Contracts: []DatasetOverviewContract{}, Gaps: []DatasetGap{}},
				Gaps:         []DatasetGap{},
			})
		case "/api/v1/datasets/files":
			_ = json.NewEncoder(w).Encode(DatasetFiles{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev,
				Files: []FileInfo{}, Gaps: []DatasetGap{}, Complete: true,
			})
		case "/api/v1/datasets/file":
			_ = json.NewEncoder(w).Encode(DatasetFilePreview{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev,
				Path: "dir/a b&c.csv", PreviewAvailable: true,
				Preview: &DatasetFilePreviewBody{Kind: "table", Columns: []string{"a"}, Rows: [][]string{{"1"}}, RowCount: 1},
				Gaps:    []DatasetGap{},
			})
		case "/api/v1/datasets/profile":
			_ = json.NewEncoder(w).Encode(DatasetProfile{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev,
				Formats: []DatasetProfileFormat{}, Tables: []DatasetProfileTable{},
				SchemaChanges: []DatasetProfileSchemaChange{}, Gaps: []DatasetGap{}, Complete: true,
			})
		case "/api/v1/datasets/changed-files":
			_ = json.NewEncoder(w).Encode(DatasetChangedFiles{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev, Base: &rev,
				Summary: DatasetDiffSummary{}, Changes: []DatasetDiffChange{},
			})
		case "/api/v1/datasets/quality":
			_ = json.NewEncoder(w).Encode(DatasetQuality{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev,
				ProducerJobs: []DatasetQualityProducerJob{}, ContractBindings: []DatasetQualityContractBinding{},
				ContractEvaluations: []DatasetQualityContractEvaluation{}, Gaps: []DatasetGap{}, Complete: true,
			})
		case "/api/v1/datasets/consumers":
			_ = json.NewEncoder(w).Encode(DatasetConsumers{
				SchemaVersion: DatasetPageSchemaVersion, Revision: rev,
				AffectedPipelines: []ImpactPipeline{}, AffectedBranches: []string{}, Warnings: []string{},
			})
		case "/api/v1/datasets/history":
			_ = json.NewEncoder(w).Encode(DatasetHistory{
				SchemaVersion: DatasetPageSchemaVersion, Repo: "data repo", Head: "0123456789abcdef",
				Commits: []DatasetHistoryCommit{}, Gaps: []DatasetGap{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	}))
	defer srv.Close()
	c := New(srv.URL[len("http://"):])

	check := func(name string, want map[string]string, forbid ...string) {
		t.Helper()
		for k, v := range want {
			if gotQuery[k] != v {
				t.Fatalf("%s query %s = %q, want %q (all=%v)", name, k, gotQuery[k], v, gotQuery)
			}
		}
		for _, k := range forbid {
			if _, ok := gotQuery[k]; ok {
				t.Fatalf("%s sent omitted %s: %v", name, k, gotQuery)
			}
		}
	}

	// Overview: explicit optional bounds, then defaults omitted.
	if _, err := c.DatasetOverview(DatasetOverviewQuery{
		Repo: "data repo", Ref: "feature/one", Base: "master", JobsLimit: 25, EvaluationsLimit: 7,
	}); err != nil {
		t.Fatalf("DatasetOverview: %v", err)
	}
	if gotPath != "/api/v1/datasets/overview" {
		t.Fatalf("overview path = %q", gotPath)
	}
	check("overview", map[string]string{
		"repo": "data repo", "ref": "feature/one", "base": "master", "jobsLimit": "25", "evaluationsLimit": "7",
	})
	if _, err := c.DatasetOverview(DatasetOverviewQuery{Repo: "data repo", Ref: "feature/one"}); err != nil {
		t.Fatalf("DatasetOverview defaults: %v", err)
	}
	check("overview defaults", map[string]string{"repo": "data repo", "ref": "feature/one"}, "base", "jobsLimit", "evaluationsLimit")

	// Browse: prefix encoding, sort, pagination, and omitted zero bounds.
	if _, err := c.DatasetFiles(DatasetFilesQuery{
		Repo: "data repo", Ref: "feature/one", Prefix: "dir/a b/", Sort: "size", Limit: 50, Offset: 10,
	}); err != nil {
		t.Fatalf("DatasetFiles: %v", err)
	}
	if gotPath != "/api/v1/datasets/files" {
		t.Fatalf("files path = %q", gotPath)
	}
	check("files", map[string]string{
		"repo": "data repo", "ref": "feature/one", "prefix": "dir/a b/", "sort": "size", "limit": "50", "offset": "10",
	})
	if _, err := c.DatasetFiles(DatasetFilesQuery{Repo: "data repo", Ref: "feature/one"}); err != nil {
		t.Fatalf("DatasetFiles defaults: %v", err)
	}
	check("files defaults", map[string]string{"repo": "data repo", "ref": "feature/one"}, "prefix", "sort", "limit", "offset")

	// Preview: path with space and ampersand survives query encoding.
	prev, err := c.DatasetFilePreview(DatasetFileQuery{
		Repo: "data repo", Ref: "feature/one", Path: "dir/a b&c.csv", MaxBytes: 1024, MaxRows: 5,
	})
	if err != nil {
		t.Fatalf("DatasetFilePreview: %v", err)
	}
	if gotPath != "/api/v1/datasets/file" {
		t.Fatalf("preview path = %q", gotPath)
	}
	check("preview", map[string]string{
		"repo": "data repo", "ref": "feature/one", "path": "dir/a b&c.csv", "maxBytes": "1024", "maxRows": "5",
	})
	if prev.Path != "dir/a b&c.csv" || !prev.PreviewAvailable || prev.Preview == nil || prev.Preview.Kind != "table" {
		t.Fatalf("preview response = %+v", prev)
	}
	if _, err := c.DatasetFilePreview(DatasetFileQuery{Repo: "data repo", Ref: "feature/one", Path: "dir/a b&c.csv"}); err != nil {
		t.Fatalf("DatasetFilePreview defaults: %v", err)
	}
	check("preview defaults", map[string]string{"path": "dir/a b&c.csv"}, "maxBytes", "maxRows")

	// Profile: all three bounds sent when positive, omitted at zero.
	prof, err := c.DatasetProfile(DatasetProfileQuery{
		Repo: "data repo", Ref: "feature/one", MaxFiles: 10, MaxRows: 100, MaxBytes: 10000,
	})
	if err != nil {
		t.Fatalf("DatasetProfile: %v", err)
	}
	if gotPath != "/api/v1/datasets/profile" {
		t.Fatalf("profile path = %q", gotPath)
	}
	check("profile", map[string]string{
		"repo": "data repo", "ref": "feature/one", "maxFiles": "10", "maxRows": "100", "maxBytes": "10000",
	})
	if prof.SchemaVersion != DatasetPageSchemaVersion || !prof.Complete || prof.Tables == nil || prof.SchemaChanges == nil {
		t.Fatalf("profile response = %+v", prof)
	}
	if _, err := c.DatasetProfile(DatasetProfileQuery{Repo: "data repo", Ref: "feature/one"}); err != nil {
		t.Fatalf("DatasetProfile defaults: %v", err)
	}
	check("profile defaults", map[string]string{"repo": "data repo", "ref": "feature/one"}, "maxFiles", "maxRows", "maxBytes")

	// Changed files, quality, consumers, and history query encoding.
	if _, err := c.DatasetChangedFiles(DatasetChangedFilesQuery{
		Repo: "data repo", Ref: "feature/one", Base: "master", Limit: 20, Offset: 4,
	}); err != nil {
		t.Fatalf("DatasetChangedFiles: %v", err)
	}
	check("changed-files", map[string]string{
		"repo": "data repo", "ref": "feature/one", "base": "master", "limit": "20", "offset": "4",
	})
	if _, err := c.DatasetQuality(DatasetQualityQuery{
		Repo: "data repo", Ref: "feature/one", JobsLimit: 15, EvaluationsLimit: 3,
	}); err != nil {
		t.Fatalf("DatasetQuality: %v", err)
	}
	check("quality", map[string]string{"jobsLimit": "15", "evaluationsLimit": "3"})
	if _, err := c.DatasetConsumers(DatasetConsumersQuery{
		Repo: "data repo", Ref: "feature/one", JobsLimit: 12,
	}); err != nil {
		t.Fatalf("DatasetConsumers: %v", err)
	}
	check("consumers", map[string]string{"jobsLimit": "12"})
	// History total is explicit JSON null until decoded; zero page bounds omitted.
	hist, err := c.DatasetHistory(DatasetHistoryQuery{Repo: "data repo", Ref: "feature/one"})
	if err != nil {
		t.Fatalf("DatasetHistory: %v", err)
	}
	check("history defaults", map[string]string{"repo": "data repo", "ref": "feature/one"}, "limit", "offset")
	if hist.Total != nil || gotQuery["repo"] != "data repo" || gotQuery["ref"] != "feature/one" {
		t.Fatalf("history response = %+v", hist)
	}
	if _, err := c.DatasetHistory(DatasetHistoryQuery{Repo: "data repo", Ref: "feature/one", Limit: 25, Offset: 5}); err != nil {
		t.Fatalf("DatasetHistory bounds: %v", err)
	}
	check("history", map[string]string{"limit": "25", "offset": "5"})
}
