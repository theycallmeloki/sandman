package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDatasetTraceClientMethodAndJSONShape(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for k := range r.URL.Query() {
			gotQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/trace" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		if r.URL.Query().Get("path") == "missing.txt" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "path \"missing.txt\" not found"})
			return
		}
		size := uint64(7)
		_ = json.NewEncoder(w).Encode(DatasetTrace{
			SchemaVersion: TraceSchemaVersion,
			Revision:      DatasetRevisionRef{Repo: "out", Ref: "master", Kind: "branch", Commit: "c222222222222222", Branch: "master"},
			Path:          "result.txt",
			Origin:        "pipeline",
			Ambiguous:     true,
			Artifact:      &TraceArtifact{Path: "result.txt", Size: size, Hash: "hash-out", Present: true},
			Datum: &ManifestDatumResult{
				DatumID:      "d1",
				Outcome:      "success",
				InputHash:    "agg",
				InputFiles:   []ManifestDatumFile{{Path: "in.txt", Hash: "hash-in", Size: 3}},
				OutputFiles:  []ManifestDatumFile{{Path: "result.txt", Hash: "hash-one", Size: 3}},
				OutputCommit: "c222222222222222",
			},
			DatumCandidates: []TraceDatumCandidate{
				{DatumID: "d1", Outcome: "success", OutputCommit: "c222222222222222", Hash: "hash-one", Size: 3, Selected: true},
				{DatumID: "d2", Outcome: "success", OutputCommit: "c222222222222222", Hash: "hash-two", Size: 3},
			},
			Job: &LineageJob{
				ID: "job-1", Pipeline: "pipe", PipelineVersion: 2, PipelineVersionRef: "pipeline:pipe@2",
				InputCommits: []string{"c111111111111111"}, InputBindings: []ManifestInput{},
				WorkerLabels: []string{}, Manifest: &LineageManifest{ID: "manifest-1", DatumResults: []ManifestDatumResult{}},
			},
			Inputs: []TraceInput{{
				Path: []int{}, Key: "raw", Repo: "raw", Branch: "master", Commit: "c111111111111111",
				Present: true, FileCount: 1, Files: []FileInfo{{Path: "in.txt", Size: 3, Hash: "hash-in"}},
			}},
			Pipeline: &TracePipeline{
				Name: "pipe", Version: 2, VersionRef: "pipeline:pipe@2", SpecCommit: "spec-1",
				OutputBranch: "master", Transform: &ManifestTransform{Image: "alpine", EnvNames: []string{"API_TOKEN"}},
			},
			Worker: &TraceWorker{Identity: "worker-1", Kind: "worker", Labels: []string{"cpu"}, Image: "alpine"},
			Logs: TraceLogs{
				JobID: "job-1", State: "available", Available: true, FileCount: 1, Bytes: 20,
				Lines: []string{"line-one"}, Limit: 100,
			},
			EarlierVersions: []TraceVersion{{
				Commit: "c000000000000000", Repo: "out", Branch: "master", Size: 3, Hash: "hash-old", Finished: true,
			}},
			Gaps:     []TraceGap{{Code: "logs_expired", Subject: "job-0", Message: "expired"}},
			Complete: true,
		})
	}))
	defer srv.Close()
	c := New(srv.URL[len("http://"):])

	tr, err := c.DatasetTrace(TraceQuery{
		Repo: "out", Ref: "master", Path: "result.txt", LogsLimit: 25, VersionsLimit: 5,
	})
	if err != nil {
		t.Fatalf("DatasetTrace: %v", err)
	}
	if gotPath != "/api/v1/datasets/trace" || gotQuery["repo"] != "out" || gotQuery["ref"] != "master" ||
		gotQuery["path"] != "result.txt" || gotQuery["logsLimit"] != "25" || gotQuery["versionsLimit"] != "5" {
		t.Fatalf("trace request path=%s query=%v", gotPath, gotQuery)
	}
	if tr.SchemaVersion != TraceSchemaVersion || tr.Revision.Commit != "c222222222222222" ||
		tr.Path != "result.txt" || tr.Origin != "pipeline" || !tr.Ambiguous {
		t.Fatalf("trace header = %+v", tr)
	}
	if tr.Artifact == nil || !tr.Artifact.Present || tr.Artifact.Hash != "hash-out" ||
		tr.Datum == nil || tr.Datum.DatumID != "d1" || len(tr.DatumCandidates) != 2 ||
		tr.Job == nil || tr.Job.ID != "job-1" || tr.Pipeline == nil || tr.Pipeline.Name != "pipe" ||
		tr.Worker == nil || tr.Worker.Identity != "worker-1" || len(tr.Inputs) != 1 ||
		len(tr.Logs.Lines) != 1 || len(tr.EarlierVersions) != 1 || len(tr.Gaps) != 1 || !tr.Complete {
		t.Fatalf("trace response = %+v", tr)
	}

	// Standard client error decoding applies to the trace endpoint.
	if _, err := c.DatasetTrace(TraceQuery{Repo: "out", Ref: "master", Path: "missing.txt"}); err == nil {
		t.Fatal("expected not-found error")
	} else if ce, ok := err.(*Error); !ok || ce.Status != http.StatusNotFound || ce.Message != "path \"missing.txt\" not found" {
		t.Fatalf("client error = %#v", err)
	}
}
