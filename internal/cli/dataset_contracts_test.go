package cli

// Contract tests for the dataset analysis and trace CLI commands: exact
// human and JSON documents (golden fixtures), schema/field-name assertions,
// query mapping and defaults, missing/expired evidence rendering, structured
// error envelopes and exit codes, and credential redaction. See
// docs/reference/dataset-analysis-contracts.md.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
)

const (
	dcContractCommitFrom = "c111111111111111"
	dcContractCommitTo   = "c222222222222222"
	dcContractCommitRaw  = "c000000000000000"
	dcContractCommitOld  = "c333333333333333"
	dcContractSentinel   = "dc-contract-secret-42"
)

func dcContractDigest() *string {
	s := "sha256:" + strings.Repeat("a", 64)
	return new(s)
}

func dcContractDiffDoc(fromRepo, fromRef string, offset int, leak bool) client.DatasetDiff {
	from := client.DatasetRevisionRef{
		Repo: fromRepo, Ref: fromRef, Kind: "tag", Commit: dcContractCommitFrom,
		Branch: "master", Tag: "data@v1",
	}
	if leak {
		from.Branch = dcContractSentinel
	}
	doc := client.DatasetDiff{
		SchemaVersion:   client.DatasetAnalysisSchemaVersion,
		From:            from,
		To:              client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: dcContractCommitTo, Branch: "master"},
		RenameDetection: "none",
		Summary: client.DatasetDiffSummary{
			Added: 1, Modified: 1, Deleted: 1, Unchanged: 2, TotalChanges: 3,
			AddedBytes: 4, ModifiedOldBytes: 3, ModifiedNewBytes: 9, DeletedBytes: 3,
		},
		Total: 3, Limit: 2, Offset: offset,
	}
	pathPrefix := ""
	if leak {
		pathPrefix = dcContractSentinel + "-"
	}
	if offset >= 2 {
		doc.Changes = []client.DatasetDiffChange{
			{Path: pathPrefix + "c.txt", Status: "added", NewHash: "h-added", NewSize: new(uint64(4))},
		}
		return doc
	}
	doc.Changes = []client.DatasetDiffChange{
		{Path: pathPrefix + "a.txt", Status: "modified", OldHash: "h-mod-old", OldSize: new(uint64(3)), NewHash: "h-mod-new", NewSize: new(uint64(9))},
		{Path: pathPrefix + "b.txt", Status: "deleted", OldHash: "h-deleted", OldSize: new(uint64(3))},
	}
	doc.HasMore = true
	doc.NextOffset = new(2)
	return doc
}

func dcContractEmptyDiffDoc() client.DatasetDiff {
	return client.DatasetDiff{
		SchemaVersion:   client.DatasetAnalysisSchemaVersion,
		From:            client.DatasetRevisionRef{Repo: "empty", Ref: "master", Kind: "branch", Commit: dcContractCommitFrom, Branch: "master"},
		To:              client.DatasetRevisionRef{Repo: "empty", Ref: "master", Kind: "branch", Commit: dcContractCommitFrom, Branch: "master"},
		RenameDetection: "none",
		Summary:         client.DatasetDiffSummary{},
		Changes:         []client.DatasetDiffChange{},
		Total:           0, Limit: 200, Offset: 0, HasMore: false,
	}
}

func dcContractLineageDoc(broken, leak bool) client.DatasetLineage {
	digest := dcContractDigest()
	if !broken {
		worker := "worker-1"
		if leak {
			worker = "worker-" + dcContractSentinel
		}
		doc := client.DatasetLineage{
			SchemaVersion: client.DatasetAnalysisSchemaVersion,
			Revision:      client.DatasetRevisionRef{Repo: "out", Ref: "master", Kind: "branch", Commit: dcContractCommitTo, Branch: "master"},
			Root:          dcContractCommitTo,
			Nodes: []client.LineageNode{
				{
					Commit: dcContractCommitTo, Repo: "out", Branch: "master", Finished: true, Depth: 0,
					Provenance: []string{dcContractCommitFrom}, FileCount: 1,
					Files:  []client.FileInfo{{Path: "result.txt", Size: 4, Hash: "h-out"}},
					Inputs: []client.LineageInput{{Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: dcContractCommitFrom, Present: true}},
					ProducerJob: &client.LineageJob{
						ID: "job-1", Pipeline: "pipe", PipelineVersion: 2, PipelineVersionRef: "pipeline:pipe@2",
						SpecCommit: "spec-1", State: "success", Reason: "done",
						Worker: worker, WorkerKind: "worker", WorkerLabels: []string{"gpu"},
						Image: "alpine", ImageDigest: digest,
						Started: "2026-12-17T00:00:00Z", Finished: "2026-12-17T00:00:05Z",
						OutputCommit: dcContractCommitTo, InputCommits: []string{dcContractCommitFrom},
						InputBindings: []client.ManifestInput{{Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: dcContractCommitFrom}},
						Manifest: &client.LineageManifest{
							ID: "manifest-1", SchemaVersion: 1, JobID: "job-1", Pipeline: "pipe",
							PipelineVersion: 2, PipelineVersionRef: "spec-1", State: "success",
							CreatedAt:    "2026-12-17T00:00:05Z",
							Worker:       client.ManifestWorker{Identity: "worker-1", Kind: "worker", Labels: []string{"gpu"}},
							InputCommits: []string{dcContractCommitFrom}, OutputCommit: dcContractCommitTo,
							ImageDigest: digest, TransformHash: "transform-hash",
							DatumResults: []client.ManifestDatumResult{{
								DatumID: "d1", Outcome: "success", InputHash: "agg",
								InputFiles:   []client.ManifestDatumFile{{Path: "in.txt", Hash: "h-in", Size: 3}},
								OutputFiles:  []client.ManifestDatumFile{{Path: "result.txt", Hash: "h-out", Size: 4}},
								OutputCommit: dcContractCommitTo, Tries: 1,
							}},
							DatumResultsTruncated: false,
						},
					},
				},
				{
					Commit: dcContractCommitFrom, Repo: "raw", Branch: "master", Finished: true, Depth: 1,
					Provenance: []string{}, FileCount: 1,
					Files:  []client.FileInfo{{Path: "input.txt", Size: 3, Hash: "h-in"}},
					Inputs: []client.LineageInput{},
				},
			},
			Gaps: []client.LineageGap{}, Complete: true,
		}
		return doc
	}
	return client.DatasetLineage{
		SchemaVersion: client.DatasetAnalysisSchemaVersion,
		Revision:      client.DatasetRevisionRef{Repo: "broken", Ref: "master", Kind: "branch", Commit: dcContractCommitOld, Branch: "master"},
		Root:          dcContractCommitOld,
		Nodes: []client.LineageNode{
			{
				Commit: dcContractCommitOld, Repo: "broken", Branch: "master", Finished: false, Depth: 0,
				Provenance: []string{"deadbeefdeadbeef"}, FileCount: 2,
				Files:          []client.FileInfo{{Path: "x.txt", Size: 1, Hash: "hx"}},
				FilesTruncated: true,
				Inputs: []client.LineageInput{{
					Path: []int{}, Key: "raw", Repo: "raw", Branch: "master",
					Commit: "deadbeefdeadbeef", Present: false,
				}},
				ProducerJob: &client.LineageJob{
					ID: "job-b", Pipeline: "bp", PipelineVersion: 1, PipelineVersionRef: "pipeline:bp@1",
					State: "success", WorkerLabels: []string{}, OutputCommit: dcContractCommitOld,
					InputCommits: []string{}, InputBindings: []client.ManifestInput{},
				},
			},
			{
				Commit: "c444444444444444", Repo: "derived", Branch: "master", Finished: true, Depth: 1,
				Provenance: []string{}, FileCount: 0, Files: []client.FileInfo{},
				Inputs: []client.LineageInput{},
			},
		},
		Gaps: []client.LineageGap{
			{Code: "commit_not_finished", Subject: dcContractCommitOld, Message: "commit c333333333333333 is not finished"},
			{Code: "lineage_truncated", Subject: "", Message: "lineage traversal stopped after 1000 commit nodes"},
			{Code: "missing_input_commit", Subject: "deadbeefdeadbeef", Message: "job job-b input raw references commit deadbeefdeadbeef which is not in the store"},
			{Code: "missing_manifest", Subject: "job-b", Message: "job job-b has no persisted reproducibility manifest"},
			{Code: "missing_producer_job", Subject: "c444444444444444", Message: "derived commit c444444444444444 has provenance but no producing job record was found"},
			{Code: "missing_worker", Subject: "job-b", Message: "job job-b has no recorded worker identity"},
		},
		Complete: false, Truncated: true,
	}
}

func dcContractImpactDoc(empty, leak bool) client.DatasetImpact {
	if empty {
		return client.DatasetImpact{
			SchemaVersion:     client.DatasetAnalysisSchemaVersion,
			Revision:          client.DatasetRevisionRef{Repo: "empty", Ref: "master", Kind: "branch", Commit: dcContractCommitFrom, Branch: "master"},
			AffectedPipelines: []client.ImpactPipeline{},
			AffectedBranches:  []string{},
			Summary:           client.ImpactSummary{},
			Warnings:          []string{},
		}
	}
	leakName := ""
	if leak {
		leakName = dcContractSentinel
	}
	pStop := "p-stopped"
	if leak {
		pStop = "p-stopped-" + leakName
	}
	return client.DatasetImpact{
		SchemaVersion: client.DatasetAnalysisSchemaVersion,
		Revision:      client.DatasetRevisionRef{Repo: "raw", Ref: "master", Kind: "branch", Commit: dcContractCommitFrom, Branch: "master"},
		AffectedPipelines: []client.ImpactPipeline{
			{
				Pipeline: "p-direct", Role: "direct", Hop: 0,
				Branches: []string{"master"}, Via: []string{"raw"},
				Bindings: []client.ImpactBinding{{Path: []int{}, Key: "raw", Name: "raw_input", Repo: "raw", Branch: "master", Head: dcContractCommitFrom}},
				State:    "running", Version: 3, OutputBranch: "published", BlockedBy: []string{},
				Jobs: []client.ImpactJob{{
					ID: "j1", Pipeline: "p-direct", State: "success",
					Started: "2026-12-17T00:00:00Z", Finished: "2026-12-17T00:00:05Z",
					OutputCommit: dcContractCommitTo, Reason: "done", InputCommits: []string{dcContractCommitFrom},
				}},
				JobCount: 1, JobsTruncated: false,
			},
			{
				Pipeline: pStop, Role: "downstream", Hop: 1,
				Branches: []string{"published"}, Via: []string{"p-direct"},
				Bindings: []client.ImpactBinding{{Path: []int{0}, Key: "direct", Name: "direct", Repo: "p-direct", Branch: "published"}},
				Stopped:  true, State: "paused", Version: 1, OutputBranch: "master",
				BlockedBy: []string{}, Jobs: []client.ImpactJob{}, JobCount: 0,
			},
			{
				Pipeline: "p-blocked", Role: "downstream", Hop: 2,
				Branches: []string{"master"}, Via: []string{pStop},
				Bindings: []client.ImpactBinding{{Path: []int{0}, Key: "stopped", Name: "stopped", Repo: pStop, Branch: "master"}},
				State:    "queued", Version: 1, OutputBranch: "master", BlockedBy: []string{pStop},
				Jobs: []client.ImpactJob{{
					ID: "j2", Pipeline: "p-blocked", State: "queued",
					Started: "2026-12-17T00:00:06Z", InputCommits: []string{},
				}},
				JobCount: 2, JobsTruncated: true,
			},
		},
		AffectedBranches: []string{"master", "published"},
		Summary:          client.ImpactSummary{Direct: 1, Downstream: 2, Total: 3, Stopped: 1, Blocked: 2, AffectedJobs: 3},
		Warnings: []string{
			"pipeline \"p-blocked\" is blocked by upstream " + pStop,
			"pipeline \"" + pStop + "\" is stopped; affected work waits until it is started",
		},
	}
}

func dcContractTraceDoc(repo, path string, leak bool) client.DatasetTrace {
	if repo == "source" {
		return client.DatasetTrace{
			SchemaVersion: client.TraceSchemaVersion,
			Revision:      client.DatasetRevisionRef{Repo: "source", Ref: "master", Kind: "branch", Commit: "c444444444444444", Branch: "master"},
			Path:          path, Origin: "commit", Ambiguous: false,
			Artifact:        &client.TraceArtifact{Path: path, Size: 5, Hash: "", Present: false},
			DatumCandidates: []client.TraceDatumCandidate{},
			Inputs:          []client.TraceInput{},
			Logs:            client.TraceLogs{JobID: "", State: "none", Available: false, FileCount: 0, Bytes: 0, Lines: []string{}, Truncated: false, Limit: 100},
			EarlierVersions: []client.TraceVersion{},
			Gaps:            []client.TraceGap{{Code: "missing_artifact", Subject: path, Message: "artifact " + path + " at commit c444444444444444 is unavailable"}},
			Complete:        false, Truncated: false,
		}
	}
	if repo == "aged" {
		return client.DatasetTrace{
			SchemaVersion: client.TraceSchemaVersion,
			Revision:      client.DatasetRevisionRef{Repo: "aged", Ref: "master", Kind: "branch", Commit: dcContractCommitOld, Branch: "master"},
			Path:          path, Origin: "pipeline", Ambiguous: false,
			Artifact: &client.TraceArtifact{Path: path, Size: 3, Hash: "h-res", Present: true},
			Datum: &client.ManifestDatumResult{
				DatumID: "d1", Outcome: "success",
				InputFiles: []client.ManifestDatumFile{}, OutputFiles: []client.ManifestDatumFile{{Path: path, Hash: "h-res", Size: 3}},
				OutputCommit: dcContractCommitOld,
			},
			DatumCandidates: []client.TraceDatumCandidate{{
				DatumID: "d1", Outcome: "success", OutputCommit: dcContractCommitOld, Hash: "h-res", Size: 3, Selected: true,
			}},
			Job: &client.LineageJob{
				ID: "job-old", Pipeline: "pipe", PipelineVersion: 1, PipelineVersionRef: "pipeline:pipe@1",
				State: "success", Started: "2026-12-17T00:00:00Z", Finished: "2026-12-17T00:00:05Z",
				WorkerLabels: []string{}, OutputCommit: dcContractCommitOld,
				InputCommits: []string{"deadbeefdeadbeef"},
				InputBindings: []client.ManifestInput{{
					Key: "raw", Repo: "raw", Branch: "master", Commit: "deadbeefdeadbeef",
				}},
			},
			Inputs: []client.TraceInput{{
				Path: []int{}, Key: "raw", Repo: "raw", Branch: "master",
				Commit: "deadbeefdeadbeef", Present: false, FileCount: 0,
				Files: []client.FileInfo{}, FilesTruncated: false,
			}},
			Pipeline: &client.TracePipeline{
				Name: "pipe", Version: 1, VersionRef: "pipeline:pipe@1",
				OutputBranch: "master", Archived: false,
			},
			Worker: &client.TraceWorker{Labels: []string{}},
			Logs: client.TraceLogs{
				JobID: "job-old", State: "expired", Available: false, FileCount: 0, Bytes: 0,
				Lines: []string{}, Truncated: false, Limit: 100,
			},
			EarlierVersions: []client.TraceVersion{},
			Gaps: []client.TraceGap{
				{Code: "logs_expired", Subject: "job-old", Message: "logs for terminal job job-old are unavailable (expired by retention or never captured)"},
				{Code: "missing_input_commit", Subject: "deadbeefdeadbeef", Message: "input raw references commit deadbeefdeadbeef which is not in the store"},
				{Code: "missing_manifest", Subject: "job-old", Message: "job job-old has no persisted reproducibility manifest"},
				{Code: "missing_worker", Subject: "job-old", Message: "job job-old has no recorded worker identity"},
			},
			Complete: false, Truncated: false,
		}
	}
	if repo == "cut" {
		return client.DatasetTrace{
			SchemaVersion: client.TraceSchemaVersion,
			Revision:      client.DatasetRevisionRef{Repo: "cut", Ref: "master", Kind: "branch", Commit: dcContractCommitTo, Branch: "master"},
			Path:          path, Origin: "commit", Ambiguous: false,
			Artifact:        &client.TraceArtifact{Path: path, Size: 3, Hash: "h-cut", Present: true},
			DatumCandidates: []client.TraceDatumCandidate{},
			Inputs:          []client.TraceInput{},
			Logs: client.TraceLogs{
				JobID: "job-cut", State: "available", Available: true, FileCount: 1, Bytes: 20,
				Lines: []string{"partial"}, Truncated: true, Reason: "limit", Limit: 1,
			},
			EarlierVersions: []client.TraceVersion{{
				Commit: dcContractCommitOld, Repo: "cut", Branch: "master", Finished: true, Size: 3, Hash: "h-older",
			}},
			EarlierVersionsTruncated: true,
			Gaps:                     []client.TraceGap{},
			Complete:                 false, Truncated: true,
		}
	}
	digest := dcContractDigest()
	lines := []string{"line-one", "line-two", "line-three"}
	if leak {
		lines = []string{"line-with-" + dcContractSentinel}
	}
	return client.DatasetTrace{
		SchemaVersion: client.TraceSchemaVersion,
		Revision:      client.DatasetRevisionRef{Repo: "out", Ref: "master", Kind: "branch", Commit: dcContractCommitTo, Branch: "master"},
		Path:          path, Origin: "pipeline", Ambiguous: true,
		Artifact: &client.TraceArtifact{Path: path, Size: 7, Hash: "h-out", Present: true},
		Datum: &client.ManifestDatumResult{
			DatumID: "d1", Outcome: "success", InputHash: "agg",
			InputFiles:   []client.ManifestDatumFile{{Path: "in.txt", Hash: "h-in", Size: 3}},
			OutputFiles:  []client.ManifestDatumFile{{Path: "result.txt", Hash: "h-one", Size: 3}},
			OutputCommit: dcContractCommitTo,
		},
		DatumCandidates: []client.TraceDatumCandidate{
			{DatumID: "d1", Outcome: "success", OutputCommit: dcContractCommitTo, Hash: "h-one", Size: 3, Selected: true},
			{DatumID: "d2", Outcome: "success", OutputCommit: dcContractCommitTo, Hash: "h-two", Size: 3},
		},
		Job: &client.LineageJob{
			ID: "job-1", Pipeline: "pipe", PipelineVersion: 2, PipelineVersionRef: "pipeline:pipe@2",
			SpecCommit: "spec-1", State: "success", Reason: "done",
			Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"cpu", "gpu"},
			Image: "alpine", ImageDigest: digest,
			Started: "2026-12-17T00:00:00Z", Finished: "2026-12-17T00:00:05Z",
			OutputCommit: dcContractCommitTo, InputCommits: []string{dcContractCommitFrom},
			InputBindings: []client.ManifestInput{{Key: "raw", Repo: "raw", Branch: "master", Commit: dcContractCommitFrom}},
			Manifest: &client.LineageManifest{
				ID: "manifest-1", SchemaVersion: 1, JobID: "job-1", Pipeline: "pipe",
				PipelineVersion: 2, PipelineVersionRef: "spec-1", State: "success",
				CreatedAt:    "2026-12-17T00:00:05Z",
				Worker:       client.ManifestWorker{Identity: "worker-1", Kind: "worker", Labels: []string{"cpu", "gpu"}},
				InputCommits: []string{dcContractCommitFrom}, OutputCommit: dcContractCommitTo,
				ImageDigest: digest, TransformHash: "transform-hash",
				DatumResults: []client.ManifestDatumResult{{
					DatumID: "d1", Outcome: "success", InputHash: "agg",
					InputFiles:   []client.ManifestDatumFile{{Path: "in.txt", Hash: "h-in", Size: 3}},
					OutputFiles:  []client.ManifestDatumFile{{Path: "result.txt", Hash: "h-one", Size: 3}},
					OutputCommit: dcContractCommitTo, Tries: 1,
				}},
				DatumResultsTruncated: false,
			},
		},
		Inputs: []client.TraceInput{{
			Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master",
			Commit: dcContractCommitFrom, Present: true, FileCount: 1,
			Files: []client.FileInfo{{Path: "in.txt", Size: 3, Hash: "h-in"}},
		}},
		Pipeline: &client.TracePipeline{
			Name: "pipe", Version: 2, VersionRef: "pipeline:pipe@2", SpecCommit: "spec-1",
			Description: "demo pipeline", OutputBranch: "master", Placement: "local", Archived: false,
			Transform: &client.ManifestTransform{
				Image: "alpine", Hash: "transform-hash", Cmd: []string{"sh", "-c", "cat"},
				EnvNames: []string{"API_TOKEN"}, SecretNames: []string{"credentials"}, SecretEnvNames: []string{"CREDENTIALS"},
			},
		},
		Worker: &client.TraceWorker{
			Identity: "worker-1", Kind: "worker", Labels: []string{"cpu", "gpu"},
			Image: "alpine", ImageDigest: digest,
		},
		Logs: client.TraceLogs{
			JobID: "job-1", State: "available", Available: true, FileCount: 1, Bytes: 60,
			Lines: lines, Truncated: false, Limit: 25,
		},
		EarlierVersions: []client.TraceVersion{{
			Commit: dcContractCommitOld, Repo: "out", Branch: "master", Description: "older",
			CreatedAt: "2026-12-16T00:00:00Z", Finished: true, Size: 3, Hash: "h-old",
		}},
		Gaps:     []client.TraceGap{},
		Complete: true,
	}
}

func datasetContractsHandler(lastQuery map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range lastQuery {
			delete(lastQuery, k)
		}
		for k := range r.URL.Query() {
			lastQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		repo := q.Get("repo")
		if repo == "" {
			repo = q.Get("fromRepo")
		}
		switch repo {
		case "missing", "missingpath":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision \"nope\" not found in repo \"missing\""})
			return
		case "denied":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		case "boom":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "boom"})
			return
		case "echo":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "boom password=" + dcContractSentinel})
			return
		case "bad":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad request"})
			return
		}
		leak := repo == "leak"
		switch r.URL.Path {
		case "/api/v1/datasets/diff":
			if repo == "empty" {
				_ = json.NewEncoder(w).Encode(dcContractEmptyDiffDoc())
				return
			}
			offset := 0
			if q.Get("offset") == "2" {
				offset = 2
			}
			_ = json.NewEncoder(w).Encode(dcContractDiffDoc(repo, q.Get("fromRef"), offset, leak))
		case "/api/v1/datasets/lineage":
			_ = json.NewEncoder(w).Encode(dcContractLineageDoc(repo == "broken", leak))
		case "/api/v1/datasets/impact":
			_ = json.NewEncoder(w).Encode(dcContractImpactDoc(repo == "empty", leak))
		case "/api/v1/datasets/trace":
			path := q.Get("path")
			path = strings.TrimPrefix(path, "/")
			if path == "" {
				path = "result.txt"
			}
			_ = json.NewEncoder(w).Encode(dcContractTraceDoc(repo, path, leak))
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	})
}

func datasetContractsServer(t *testing.T) (*httptest.Server, map[string]string) {
	t.Helper()
	lastQuery := map[string]string{}
	srv := httptest.NewServer(datasetContractsHandler(lastQuery))
	t.Cleanup(srv.Close)
	return srv, lastQuery
}

func dcGoldenCompare(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "dataset_contracts", name)
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if got != string(want) {
		t.Fatalf("golden mismatch for %s:\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestDatasetContractsGoldenHumanAndJSON(t *testing.T) {
	srv, _ := datasetContractsServer(t)
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	cases := []struct {
		name    string
		newCmd  func() *cobra.Command
		args    []string
		golden  string
		jsonDoc bool
	}{
		{"diff json", newDatasetDiffCmd, []string{"data@v1", "data@master", "--json", "--limit", "2"}, "diff.json", true},
		{"diff human", newDatasetDiffCmd, []string{"data@v1", "data@master", "--limit", "2"}, "diff.txt", false},
		{"lineage json", newDatasetLineageCmd, []string{"out@master", "--json", "--files-limit", "50"}, "lineage.json", true},
		{"lineage human", newDatasetLineageCmd, []string{"out@master"}, "lineage.txt", false},
		{"lineage gaps json", newDatasetLineageCmd, []string{"broken@master", "--json"}, "lineage_gaps.json", true},
		{"lineage gaps human", newDatasetLineageCmd, []string{"broken@master"}, "lineage_gaps.txt", false},
		{"impact json", newDatasetImpactCmd, []string{"raw@master", "--json", "--jobs-limit", "1"}, "impact.json", true},
		{"impact human", newDatasetImpactCmd, []string{"raw@master", "--jobs-limit", "1"}, "impact.txt", false},
		{"trace json", newTraceCmd, []string{"out@master:result.txt", "--json", "--logs-limit", "25", "--versions-limit", "5"}, "trace.json", true},
		{"trace human", newTraceCmd, []string{"out@master:/result.txt"}, "trace.txt", false},
		{"trace expired json", newTraceCmd, []string{"aged@master:result.txt", "--json"}, "trace_expired.json", true},
		{"trace expired human", newTraceCmd, []string{"aged@master:result.txt"}, "trace_expired.txt", false},
		{"trace source json", newTraceCmd, []string{"source@master:missing.txt", "--json"}, "trace_source.json", true},
		{"trace source human", newTraceCmd, []string{"source@master:missing.txt"}, "trace_source.txt", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, tc.newCmd(), tc.args...)
			if err != nil {
				t.Fatalf("%s: %v (stderr=%s)", tc.name, err, errOut)
			}
			if errOut != "" {
				t.Fatalf("%s wrote stderr: %s", tc.name, errOut)
			}
			if tc.jsonDoc {
				raw := decodeJSONObject(t, tc.name, out)
				wantVersion := client.DatasetAnalysisSchemaVersion
				if strings.Contains(tc.name, "trace") {
					wantVersion = client.TraceSchemaVersion
				}
				assertSchemaVersion(t, tc.name, raw, wantVersion)
			}
			dcGoldenCompare(t, tc.golden, out)
		})
	}
}

func TestDatasetContractsQueryMappingDefaultsAndBounds(t *testing.T) {
	srv, lastQuery := datasetContractsServer(t)
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	// Default flags send the documented CLI defaults; zero bounds are omitted
	// from the query so the server default applies.
	cases := []struct {
		name   string
		newCmd func() *cobra.Command
		args   []string
		want   map[string]string
		absent []string
	}{
		{
			"diff defaults", newDatasetDiffCmd, []string{"data@v1", "data@master", "--json"},
			map[string]string{"fromRepo": "data", "fromRef": "v1", "toRepo": "data", "toRef": "master", "limit": "200"},
			[]string{"offset"},
		},
		{
			"diff zero/offset", newDatasetDiffCmd, []string{"data@v1", "data@master", "--json", "--limit", "0", "--offset", "5"},
			map[string]string{"fromRepo": "data", "fromRef": "v1", "toRepo": "data", "toRef": "master", "offset": "5"},
			[]string{"limit"},
		},
		{
			"lineage defaults", newDatasetLineageCmd, []string{"out@master", "--json"},
			map[string]string{"repo": "out", "ref": "master", "filesLimit": "200"}, nil,
		},
		{
			"lineage zero", newDatasetLineageCmd, []string{"out@master", "--json", "--files-limit", "0"},
			map[string]string{"repo": "out", "ref": "master"}, []string{"filesLimit"},
		},
		{
			"impact defaults", newDatasetImpactCmd, []string{"raw@master", "--json"},
			map[string]string{"repo": "raw", "ref": "master", "jobsLimit": "100"}, nil,
		},
		{
			"impact zero", newDatasetImpactCmd, []string{"raw@master", "--json", "--jobs-limit", "0"},
			map[string]string{"repo": "raw", "ref": "master"}, []string{"jobsLimit"},
		},
		{
			"trace defaults and leading slash", newTraceCmd, []string{"out@master:/result.txt", "--json"},
			map[string]string{"repo": "out", "ref": "master", "path": "result.txt", "logsLimit": "100", "versionsLimit": "50"}, nil,
		},
		{
			"trace zero", newTraceCmd, []string{"out@master:result.txt", "--json", "--logs-limit", "0", "--versions-limit", "0"},
			map[string]string{"repo": "out", "ref": "master", "path": "result.txt"}, []string{"logsLimit", "versionsLimit"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, tc.newCmd(), tc.args...)
			if err != nil || errOut != "" {
				t.Fatalf("%s: %v stderr=%s", tc.name, err, errOut)
			}
			for k, want := range tc.want {
				if got := lastQuery[k]; got != want {
					t.Fatalf("%s query %s = %q, want %q (query=%v)", tc.name, k, got, want, lastQuery)
				}
			}
			for _, k := range tc.absent {
				if _, ok := lastQuery[k]; ok {
					t.Fatalf("%s query unexpectedly has %s=%q", tc.name, k, lastQuery[k])
				}
			}
			_ = out
		})
	}

	// Diff second page omits nextOffset; human output prints the final change
	// and no next-page hint.
	out, errOut, err := runJSONContractCommand(t, newDatasetDiffCmd(), "data@v1", "data@master", "--offset", "2", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("diff page 2: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "diff page 2", out)
	if _, ok := raw["nextOffset"]; ok {
		t.Fatalf("diff last page has nextOffset: %s", out)
	}
	if len(raw["changes"]) == 0 {
		t.Fatalf("diff last page changes empty: %s", out)
	}
	human, errOut, err := runJSONContractCommand(t, newDatasetDiffCmd(), "data@v1", "data@master", "--offset", "2")
	if err != nil || errOut != "" {
		t.Fatalf("diff human page 2: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(human, "+ c.txt") || strings.Contains(human, "next page:") {
		t.Fatalf("diff human last page = %q", human)
	}

	// Empty diff: arrays stay [] and human says no changes.
	out, errOut, err = runJSONContractCommand(t, newDatasetDiffCmd(), "empty@master", "data@master", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("empty diff json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "empty diff", out)
	if strings.TrimSpace(string(raw["changes"])) != "[]" {
		t.Fatalf("empty diff changes = %s, want []", raw["changes"])
	}
	if strings.TrimSpace(string(raw["hasMore"])) != "false" {
		t.Fatalf("empty diff hasMore = %s, want false", raw["hasMore"])
	}
	human, errOut, err = runJSONContractCommand(t, newDatasetDiffCmd(), "empty@master", "data@master")
	if err != nil || errOut != "" {
		t.Fatalf("empty diff human: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(human, "no changes") {
		t.Fatalf("empty diff human = %q, want no changes", human)
	}

	// Empty impact keeps arrays rendered as [] and summary zeroed.
	out, errOut, err = runJSONContractCommand(t, newDatasetImpactCmd(), "empty@master", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("empty impact json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "empty impact", out)
	for _, key := range []string{"affectedPipelines", "affectedBranches", "warnings"} {
		if strings.TrimSpace(string(raw[key])) != "[]" {
			t.Fatalf("empty impact %s = %s, want []", key, raw[key])
		}
	}
	human, errOut, err = runJSONContractCommand(t, newDatasetImpactCmd(), "empty@master")
	if err != nil || errOut != "" {
		t.Fatalf("empty impact human: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(human, "affected pipelines: 0") || !strings.Contains(human, "affected branches: (none)") {
		t.Fatalf("empty impact human = %q", human)
	}

	// Truncated trace reports the flags, never a synthetic gap.
	out, errOut, err = runJSONContractCommand(t, newTraceCmd(), "cut@master:result.txt", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("cut trace json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "cut trace", out)
	if strings.TrimSpace(string(raw["truncated"])) != "true" || strings.TrimSpace(string(raw["complete"])) != "false" ||
		strings.TrimSpace(string(raw["earlierVersionsTruncated"])) != "true" ||
		strings.TrimSpace(string(raw["gaps"])) != "[]" {
		t.Fatalf("cut trace flags = complete %s truncated %s earlier %s gaps %s",
			raw["complete"], raw["truncated"], raw["earlierVersionsTruncated"], raw["gaps"])
	}
	human, errOut, err = runJSONContractCommand(t, newTraceCmd(), "cut@master:result.txt")
	if err != nil || errOut != "" {
		t.Fatalf("cut trace human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{"truncated: true", "truncated=true reason=limit", "earlier versions truncated"} {
		if !strings.Contains(human, want) {
			t.Fatalf("cut trace human missing %q:\n%s", want, human)
		}
	}
	if strings.Contains(human, "gaps:") {
		t.Fatalf("cut trace human unexpectedly rendered gaps:\n%s", human)
	}

	// Source commit with missing artifact renders explicit no-evidence
	// markers and keeps producer-only JSON fields absent.
	out, errOut, err = runJSONContractCommand(t, newTraceCmd(), "source@master:missing.txt", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("source trace json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "source trace", out)
	for _, absent := range []string{"datum", "job", "pipeline", "worker"} {
		if _, ok := raw[absent]; ok {
			t.Fatalf("source trace unexpectedly has %q: %s", absent, out)
		}
	}
	human, errOut, err = runJSONContractCommand(t, newTraceCmd(), "source@master:missing.txt")
	if err != nil || errOut != "" {
		t.Fatalf("source trace human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{"origin: commit", "artifact: path=missing.txt size=5 hash= present=false",
		"datum: (none)", "job: (none)", "inputs: (none)", "state=none", "gaps: 1", "missing_artifact missing.txt"} {
		if !strings.Contains(human, want) {
			t.Fatalf("source trace human missing %q:\n%s", want, human)
		}
	}
}

func TestDatasetContractsCLIErrorEnvelopesAndUsage(t *testing.T) {
	srv, _ := datasetContractsServer(t)
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	errorCases := []struct {
		name     string
		newCmd   func() *cobra.Command
		args     []string
		code     string
		status   int
		exitCode int
	}{
		{"diff missing repo", newDatasetDiffCmd, []string{"missing@master", "data@master", "--json"}, ErrorCodeNotFound, http.StatusNotFound, 1},
		{"lineage missing repo", newDatasetLineageCmd, []string{"missing@nope", "--json"}, ErrorCodeNotFound, http.StatusNotFound, 1},
		{"impact forbidden", newDatasetImpactCmd, []string{"denied@master", "--json"}, ErrorCodeUnauthorized, http.StatusForbidden, 1},
		{"trace missing path", newTraceCmd, []string{"missing@master:a.txt", "--json"}, ErrorCodeNotFound, http.StatusNotFound, 1},
		{"diff api 400", newDatasetDiffCmd, []string{"bad@master", "data@master", "--json"}, ErrorCodeAPI, http.StatusBadRequest, 1},
		{"lineage api 500", newDatasetLineageCmd, []string{"boom@master", "--json"}, ErrorCodeAPI, http.StatusInternalServerError, 1},
		{"impact api 400", newDatasetImpactCmd, []string{"bad@master", "--json"}, ErrorCodeAPI, http.StatusBadRequest, 1},
		{"trace api 500", newTraceCmd, []string{"boom@master:a.txt", "--json"}, ErrorCodeAPI, http.StatusInternalServerError, 1},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, tc.newCmd(), tc.args...)
			if err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			if out != "" {
				t.Fatalf("%s stdout = %q, want empty", tc.name, out)
			}
			assertEnvelope(t, tc.name, errOut, tc.code, tc.exitCode, tc.status)
			if ExitCode(err) != tc.exitCode {
				t.Fatalf("%s exit code = %d, want %d", tc.name, ExitCode(err), tc.exitCode)
			}
		})
	}

	// Human mode keeps the human wording and does not emit a JSON envelope.
	out, errOut, err := runJSONContractCommand(t, newDatasetLineageCmd(), "missing@nope")
	if err == nil || out != "" {
		t.Fatalf("human error: err=%v stdout=%q", err, out)
	}
	if !strings.HasPrefix(errOut, "sandman:") || strings.Contains(errOut, "schemaVersion") {
		t.Fatalf("human error stderr = %q", errOut)
	}

	// API errors echoing a configured credential are redacted in the JSON
	// envelope.
	SetAuth("user", dcContractSentinel)
	out, errOut, err = runJSONContractCommand(t, newDatasetLineageCmd(), "echo@master", "--json")
	if err == nil || out != "" {
		t.Fatalf("echo error: err=%v stdout=%q", err, out)
	}
	if strings.Contains(errOut, dcContractSentinel) {
		t.Fatalf("error envelope leaked credential: %s", errOut)
	}
	env := assertEnvelope(t, "echo error", errOut, ErrorCodeAPI, 1, http.StatusInternalServerError)
	if !strings.Contains(env.Error.Message, "[REDACTED]") {
		t.Fatalf("error envelope message not redacted: %q", env.Error.Message)
	}
	SetAuth("", "")

	// Unreachable daemon maps to daemon_unreachable with status omitted.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadAddr := strings.TrimPrefix(dead.URL, "http://")
	dead.Close()
	SetAddr(deadAddr)
	out, errOut, err = runJSONContractCommand(t, newDatasetDiffCmd(), "data@v1", "data@master", "--json")
	if err == nil || out != "" {
		t.Fatalf("unreachable error: err=%v stdout=%q", err, out)
	}
	assertEnvelope(t, "unreachable", errOut, ErrorCodeUnreachable, 1, 0)
	if ExitCode(err) != 1 {
		t.Fatalf("unreachable exit = %d, want 1", ExitCode(err))
	}
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))

	usageCases := []struct {
		name   string
		newCmd func() *cobra.Command
		args   []string
	}{
		{"diff missing arg", newDatasetDiffCmd, []string{"data@v1", "--json"}},
		{"diff extra arg", newDatasetDiffCmd, []string{"data@v1", "data@master", "extra", "--json"}},
		{"diff negative limit", newDatasetDiffCmd, []string{"data@v1", "data@master", "--limit", "-1", "--json"}},
		{"diff negative offset", newDatasetDiffCmd, []string{"data@v1", "data@master", "--offset", "-1", "--json"}},
		{"diff malformed ref", newDatasetDiffCmd, []string{"data@", "data@master", "--json"}},
		{"diff unknown flag", newDatasetDiffCmd, []string{"--json", "--bogus", "data@v1", "data@master"}},
		{"diff non-integer limit", newDatasetDiffCmd, []string{"data@v1", "data@master", "--json", "--limit", "x"}},
		{"lineage missing arg", newDatasetLineageCmd, []string{"--json"}},
		{"lineage extra arg", newDatasetLineageCmd, []string{"out@master", "extra", "--json"}},
		{"lineage negative files limit", newDatasetLineageCmd, []string{"out@master", "--files-limit", "-2", "--json"}},
		{"lineage malformed ref", newDatasetLineageCmd, []string{"@master", "--json"}},
		{"lineage unknown flag", newDatasetLineageCmd, []string{"--json", "--bogus", "out@master"}},
		{"impact missing arg", newDatasetImpactCmd, []string{"--json"}},
		{"impact extra arg", newDatasetImpactCmd, []string{"raw@master", "extra", "--json"}},
		{"impact negative jobs limit", newDatasetImpactCmd, []string{"raw@master", "--jobs-limit", "-3", "--json"}},
		{"impact malformed ref", newDatasetImpactCmd, []string{"data@", "--json"}},
		{"impact unknown flag", newDatasetImpactCmd, []string{"--json", "--bogus", "raw@master"}},
		{"trace missing arg", newTraceCmd, []string{"--json"}},
		{"trace extra arg", newTraceCmd, []string{"out@master:a.txt", "extra", "--json"}},
		{"trace missing colon", newTraceCmd, []string{"data@master", "--json"}},
		{"trace empty path", newTraceCmd, []string{"data@master:", "--json"}},
		{"trace root path", newTraceCmd, []string{"data@master:/", "--json"}},
		{"trace traversal", newTraceCmd, []string{"data@master:../a.txt", "--json"}},
		{"trace dot segment", newTraceCmd, []string{"data@master:a/./b.txt", "--json"}},
		{"trace empty segment", newTraceCmd, []string{"data@master:a//b.txt", "--json"}},
		{"trace backslash", newTraceCmd, []string{"data@master:a\\b.txt", "--json"}},
		{"trace negative logs limit", newTraceCmd, []string{"data@master:a.txt", "--logs-limit", "-1", "--json"}},
		{"trace negative versions limit", newTraceCmd, []string{"data@master:a.txt", "--versions-limit", "-2", "--json"}},
		{"trace unknown flag", newTraceCmd, []string{"--json", "--bogus", "data@master:a.txt"}},
	}
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, tc.newCmd(), tc.args...)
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

func TestDatasetContractsCLISuccessRedaction(t *testing.T) {
	srv, _ := datasetContractsServer(t)
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("user", dcContractSentinel)

	jsonCases := []struct {
		name   string
		newCmd func() *cobra.Command
		args   []string
	}{
		{"diff", newDatasetDiffCmd, []string{"leak@v1", "data@master", "--json"}},
		{"lineage", newDatasetLineageCmd, []string{"leak@master", "--json"}},
		{"impact", newDatasetImpactCmd, []string{"leak@master", "--json"}},
		{"trace", newTraceCmd, []string{"leak@master:result.txt", "--json"}},
	}
	for _, tc := range jsonCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, tc.newCmd(), tc.args...)
			if err != nil || errOut != "" {
				t.Fatalf("%s: %v stderr=%s", tc.name, err, errOut)
			}
			if strings.Contains(out, dcContractSentinel) {
				t.Fatalf("%s JSON leaked configured credential:\n%s", tc.name, out)
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("%s JSON did not redact credential:\n%s", tc.name, out)
			}
			decodeJSONObject(t, tc.name, out)
		})
	}
	// Trace human output (including log lines) is redacted.
	human, errOut, err := runJSONContractCommand(t, newTraceCmd(), "leak@master:result.txt")
	if err != nil || errOut != "" {
		t.Fatalf("trace human redaction: %v stderr=%s", err, errOut)
	}
	if strings.Contains(human, dcContractSentinel) || !strings.Contains(human, "[REDACTED]") {
		t.Fatalf("trace human redaction output = %q", human)
	}
}

func TestDatasetContractsBinaryUsageAndAPIErrorEnvelopes(t *testing.T) {
	handler := datasetContractsHandler(map[string]string{})
	usageCases := [][]string{
		{"diff", "data@v1", "--json"},
		{"diff", "data@v1", "data@master", "--bogus", "--json"},
		{"lineage", "--json", "--bogus"},
		{"impact", "--json"},
		{"trace", "data@master", "--json"},
	}
	for _, args := range usageCases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, errOut, code := runDoctorBinary(t, handler, nil, args...)
			if code != 2 || out != "" {
				t.Fatalf("%v exit=%d stdout=%q stderr=%s", args, code, out, errOut)
			}
			assertEnvelope(t, strings.Join(args, " "), errOut, ErrorCodeUsage, 2, 0)
		})
	}

	out, errOut, code := runDoctorBinary(t, handler, nil, "impact", "missing@master", "--json")
	if code != 1 || out != "" {
		t.Fatalf("impact missing exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "impact missing", errOut, ErrorCodeNotFound, 1, http.StatusNotFound)

	out, errOut, code = runDoctorBinary(t, handler, nil, "trace", "out@master:result.txt", "--json", "--bogus")
	if code != 2 || out != "" {
		t.Fatalf("trace unknown flag exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "trace unknown flag", errOut, ErrorCodeUsage, 2, 0)
}
