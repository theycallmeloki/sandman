package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"sandman/client"
	"sandman/internal/quality"
)

func datasetPagesHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	d.registerDatasetPageRoutes(mux)
	d.registerDatasetPreviewRoutes(mux)
	d.registerDatasetProfileRoutes(mux)
	return mux
}

func datasetPagesFixture(t *testing.T) (*daemon, http.Handler, client.Commit, client.Commit) {
	t.Helper()
	d := newExplainTestDaemon(t)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"a.txt": "one", "dir/b.txt": "two-two",
	}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"a.txt": "changed", "c.txt": "three",
	}, []string{"dir/b.txt"}, []string{c1.ID})
	datasetTestPipeline(t, d, "consumer", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "consumer", false)
	datasetTestPipeline(t, d, "blocked", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "blocked", true)
	job := promotionTestJobRec("job-page-producer", "producer", c2.ID, "manifest-page", nil)
	job.InputCommits = []string{c1.ID}
	job.Quality = &client.JobQuality{
		State:           client.QualityStatePassed,
		Passed:          true,
		ReportAvailable: true,
	}
	promotionTestWriteJob(t, d, job)
	if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         job.ID,
		Pipeline:      job.Pipeline,
		OutputCommit:  c2.ID,
		Passed:        true,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusPassed,
			Passed: true, Reason: "ok",
		}},
	}); err != nil {
		t.Fatalf("save quality report: %v", err)
	}
	return d, datasetPagesHandler(d), c1, c2
}

func TestDatasetPagesOverviewFilesChangedQualityConsumers(t *testing.T) {
	_, h, c1, c2 := datasetPagesFixture(t)

	// Overview carries revision metadata, file counts, parent diff summary,
	// quality evidence, consumers, promotion observation, and provenance.
	var ov client.DatasetOverview
	code := datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data&ref=master&jobsLimit=10&evaluationsLimit=5", &ov)
	if code != http.StatusOK {
		t.Fatalf("overview status = %d", code)
	}
	if ov.SchemaVersion != client.DatasetPageSchemaVersion || ov.Revision.Repo != "data" ||
		ov.Revision.Branch != "master" || ov.Revision.Commit != c2.ID {
		t.Fatalf("overview revision = %+v", ov)
	}
	if ov.Commit.ID != c2.ID || !ov.Commit.Finished || len(ov.Commit.Provenance) != 1 || ov.Commit.Provenance[0] != c1.ID {
		t.Fatalf("overview commit = %+v", ov.Commit)
	}
	if ov.Files.Count != 2 || ov.Files.TotalBytes != uint64(len("changed")+len("three")) || ov.Files.Truncated {
		t.Fatalf("overview files = %+v", ov.Files)
	}
	if !ov.ChangedFiles.HasBase || ov.ChangedFiles.Base == nil || ov.ChangedFiles.Base.Commit != c1.ID ||
		ov.ChangedFiles.Summary.Added != 1 || ov.ChangedFiles.Summary.Modified != 1 ||
		ov.ChangedFiles.Summary.Deleted != 1 || ov.ChangedFiles.Summary.TotalChanges != 3 {
		t.Fatalf("overview changedFiles = %+v", ov.ChangedFiles)
	}
	if ov.Quality.State != "passed" || ov.Quality.ProducerJobs != 1 || ov.Quality.QualityReports != 1 ||
		ov.Quality.Quarantined || len(ov.Quality.Contracts) != 0 {
		t.Fatalf("overview quality = %+v", ov.Quality)
	}
	if ov.Consumers.Direct != 2 || ov.Consumers.Total != 2 || ov.Consumers.Stopped != 1 {
		t.Fatalf("overview consumers = %+v", ov.Consumers)
	}
	if ov.Promotion.Destination != "data@master" || ov.Promotion.RollbackAvailable {
		t.Fatalf("overview promotion = %+v", ov.Promotion)
	}
	if len(ov.Gaps) != 0 || ov.Truncated {
		t.Fatalf("overview gaps/truncated = %v/%t", ov.Gaps, ov.Truncated)
	}

	// File browsing filters by literal prefix, sorts, and paginates.
	var files client.DatasetFiles
	code = datasetTestGet(t, h, "/api/v1/datasets/files?repo=data&ref="+c1.ID+"&sort=size&limit=1", &files)
	if code != http.StatusOK {
		t.Fatalf("files status = %d", code)
	}
	if files.SchemaVersion != client.DatasetPageSchemaVersion || files.Revision.Commit != c1.ID ||
		files.Total != 2 || len(files.Files) != 1 || files.Files[0].Path != "a.txt" ||
		!files.HasMore || files.NextOffset == nil || *files.NextOffset != 1 || !files.Complete || files.Truncated {
		t.Fatalf("files page = %+v", files)
	}
	code = datasetTestGet(t, h, "/api/v1/datasets/files?repo=data&ref="+c1.ID+"&prefix=dir/", &files)
	if code != http.StatusOK || files.Total != 1 || len(files.Files) != 1 || files.Files[0].Path != "dir/b.txt" || files.HasMore {
		t.Fatalf("prefix files = %d %+v", code, files)
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/files?repo=data&ref=master&prefix=../x", nil); code != http.StatusBadRequest {
		t.Fatalf("invalid prefix status = %d", code)
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/files?repo=data&ref=master&sort=name", nil); code != http.StatusBadRequest {
		t.Fatalf("invalid sort status = %d", code)
	}

	// Changed files defaults to the parent base and paginates the diff.
	var changed client.DatasetChangedFiles
	code = datasetTestGet(t, h, "/api/v1/datasets/changed-files?repo=data&ref=master&limit=1", &changed)
	if code != http.StatusOK {
		t.Fatalf("changed-files status = %d", code)
	}
	if changed.SchemaVersion != client.DatasetPageSchemaVersion || !changed.HasBase ||
		changed.Base == nil || changed.Base.Commit != c1.ID || changed.BaseSource != "parent" ||
		changed.RenameDetection != "none" || changed.Total != 3 || len(changed.Changes) != 1 ||
		!changed.HasMore || changed.NextOffset == nil || *changed.NextOffset != 1 {
		t.Fatalf("changed-files page = %+v", changed)
	}
	code = datasetTestGet(t, h, "/api/v1/datasets/changed-files?repo=data&ref=master&base="+c1.ID, &changed)
	if code != http.StatusOK || changed.BaseSource != "explicit" || changed.Total != 3 || len(changed.Changes) != 3 {
		t.Fatalf("explicit base changed-files = %d %+v", code, changed)
	}
	code = datasetTestGet(t, h, "/api/v1/datasets/changed-files?repo=data&ref="+c1.ID, &changed)
	if code != http.StatusOK || changed.HasBase || changed.Base != nil || changed.BaseSource != "parent" ||
		changed.Total != 0 || len(changed.Changes) != 0 {
		t.Fatalf("base-less changed-files = %d %+v", code, changed)
	}

	// Quality exposes producer report evidence and check counts.
	var qual client.DatasetQuality
	code = datasetTestGet(t, h, "/api/v1/datasets/quality?repo=data&ref=master", &qual)
	if code != http.StatusOK {
		t.Fatalf("quality status = %d", code)
	}
	if qual.SchemaVersion != client.DatasetPageSchemaVersion || qual.Outcome != "passed" ||
		len(qual.ProducerJobs) != 1 || qual.JobsTruncated || !qual.Complete || qual.Truncated ||
		len(qual.ContractBindings) != 0 || len(qual.ContractEvaluations) != 0 {
		t.Fatalf("quality = %+v", qual)
	}
	pj := qual.ProducerJobs[0]
	if pj.JobID != "job-page-producer" || pj.Pipeline != "producer" || pj.OutputCommit != c2.ID ||
		pj.Quality.State != "passed" || !pj.Quality.ReportAvailable ||
		pj.Quality.Checks.Passed != 1 || pj.Quality.Checks.Failed != 0 || pj.Quality.Checks.Skipped != 0 {
		t.Fatalf("quality producer job = %+v", pj)
	}

	// Consumers returns the shared impact shape and ordering.
	var consumers client.DatasetConsumers
	code = datasetTestGet(t, h, "/api/v1/datasets/consumers?repo=data&ref=master", &consumers)
	if code != http.StatusOK {
		t.Fatalf("consumers status = %d", code)
	}
	if consumers.SchemaVersion != client.DatasetPageSchemaVersion || consumers.Revision.Commit != c2.ID ||
		consumers.Summary.Direct != 2 || consumers.Summary.Total != 2 || consumers.Summary.Stopped != 1 ||
		len(consumers.AffectedPipelines) != 2 || consumers.AffectedPipelines[0].Pipeline != "blocked" ||
		consumers.AffectedPipelines[1].Pipeline != "consumer" {
		t.Fatalf("consumers = %+v", consumers)
	}

	// Query validation and not-found behavior.
	if code = datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data", nil); code != http.StatusBadRequest {
		t.Fatalf("missing ref overview status = %d", code)
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/files?repo=missing&ref=master", nil); code != http.StatusNotFound {
		t.Fatalf("missing repo files status = %d", code)
	}
	if code = datasetTestGet(t, h, "/api/v1/datasets/consumers?repo=data&ref=master&jobsLimit=0", &consumers); code != http.StatusOK {
		t.Fatalf("jobsLimit=0 status = %d", code)
	}
}

func TestDatasetPagesJSONContractsAreNullableSafe(t *testing.T) {
	_, h, _, _ := datasetPagesFixture(t)
	for _, path := range []string{
		"/api/v1/datasets/overview?repo=data&ref=master",
		"/api/v1/datasets/files?repo=data&ref=master",
		"/api/v1/datasets/changed-files?repo=data&ref=master",
		"/api/v1/datasets/quality?repo=data&ref=master",
		"/api/v1/datasets/consumers?repo=data&ref=master",
	} {
		req := httptest.NewRequest("GET", path, nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rr.Code, rr.Body.String())
		}
		var decoded map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", path, err)
		}
		if decoded["schemaVersion"] != float64(client.DatasetPageSchemaVersion) {
			t.Fatalf("GET %s schemaVersion=%v", path, decoded["schemaVersion"])
		}
	}
}
