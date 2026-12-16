package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func TestArtifactListingAvailabilityPaginationAndErrors(t *testing.T) {
	d := maNewDaemon(t)
	const jobID = "artifact-cli-job"
	const outputCommit = "fedcba9876543210"
	outDir := filepath.Join(d.jobDir(jobID), "out")
	maWriteFile(t, filepath.Join(outDir, "a.txt"), []byte("alpha"))
	maWriteFile(t, filepath.Join(outDir, "nested", "b.txt"), []byte("beta"))
	maWriteFile(t, filepath.Join(outDir, "c.json"), []byte(`{"c":1}`))
	maSaveTerminalJob(t, d, &jobRec{
		ID: jobID, Pipeline: "art-cli-pipe", State: stateSuccess, OutputCommit: outputCommit,
	})
	c, srv := maServer(t, d)
	if _, err := c.DeclareJobArtifacts(jobID, client.ArtifactDeclaration{
		Paths: []string{"a.txt", "nested", "c.json"}, Source: "out",
	}); err != nil {
		t.Fatalf("declare artifacts: %v", err)
	}

	// Bounded listing: page metadata and live availability are present.
	page, err := c.ListJobArtifactsPage(jobID, 2, 0)
	if err != nil {
		t.Fatalf("list page 0: %v", err)
	}
	if page.Total != 3 || len(page.Artifacts) != 2 || !page.HasMore {
		t.Fatalf("page 0 = total=%d len=%d hasMore=%v", page.Total, len(page.Artifacts), page.HasMore)
	}
	if page.Offset != 0 || page.Limit != 2 || page.NextOffset == nil || *page.NextOffset != 2 {
		t.Fatalf("page 0 metadata = %+v", page)
	}
	if page.JobID != jobID || page.OutputCommit != outputCommit || page.Pipeline != "art-cli-pipe" {
		t.Fatalf("page manifest identity = %+v", page.JobArtifacts)
	}
	if len(page.Artifacts[0].Digest) != 64 || page.Artifacts[0].ContentType == "" {
		t.Fatalf("artifact metadata missing digest/content type: %+v", page.Artifacts[0])
	}
	for _, a := range page.Artifacts {
		if a.Availability != client.ArtifactAvailabilityAvailable {
			t.Fatalf("artifact %q availability = %q", a.Path, a.Availability)
		}
	}

	page2, err := c.ListJobArtifactsPage(jobID, 2, 2)
	if err != nil {
		t.Fatalf("list page 1: %v", err)
	}
	if page2.Total != 3 || len(page2.Artifacts) != 1 || page2.HasMore || page2.NextOffset != nil {
		t.Fatalf("page 1 = %+v", page2)
	}
	if page2.Offset != 2 || page2.Limit != 2 {
		t.Fatalf("page 1 metadata = %+v", page2)
	}

	all, err := c.ListJobArtifactsPage(jobID, 0, 0)
	if err != nil || all.Total != 3 || len(all.Artifacts) != 3 || all.HasMore {
		t.Fatalf("limit 0 listing = %+v, %v", all, err)
	}

	// The no-query manifest response stays compatible and still carries
	// availability on each entry.
	manifest, err := c.ListJobArtifacts(jobID)
	if err != nil {
		t.Fatalf("legacy list: %v", err)
	}
	if len(manifest.Artifacts) != 3 {
		t.Fatalf("legacy artifacts = %+v", manifest.Artifacts)
	}
	blob, _ := json.Marshal(manifest)
	if strings.Contains(string(blob), d.state) {
		t.Fatalf("listing leaked host state path: %s", blob)
	}

	// page= is accepted as an alias for offset-driven pagination.
	resp, err := http.Get(srv.URL + "/api/v1/jobs/" + jobID + "/artifacts?limit=1&page=2")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page query status = %d", resp.StatusCode)
	}
	var paged client.JobArtifactsPage
	if err := json.NewDecoder(resp.Body).Decode(&paged); err != nil {
		t.Fatal(err)
	}
	if paged.Total != 3 || paged.Offset != 2 || len(paged.Artifacts) != 1 || paged.Artifacts[0].Path != "nested/b.txt" {
		t.Fatalf("page query response = %+v", paged)
	}

	// Invalid pagination parameters are rejected, not clamped.
	badResp, err := http.Get(srv.URL + "/api/v1/jobs/" + jobID + "/artifacts?limit=-1")
	if err != nil {
		t.Fatal(err)
	}
	defer badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative limit status = %d", badResp.StatusCode)
	}
	badBody, _ := io.ReadAll(badResp.Body)
	if !strings.Contains(string(badBody), "non-negative") {
		t.Fatalf("negative limit body = %s", badBody)
	}

	// Deleting a blob removes availability without removing the manifest
	// entry or leaking the blob's host path.
	var aDigest string
	for _, a := range manifest.Artifacts {
		if a.Path == "a.txt" {
			aDigest = a.Digest
		}
	}
	if err := os.Remove(d.artifactBlobPath(jobID, aDigest)); err != nil {
		t.Fatal(err)
	}
	after, err := c.ListJobArtifactsPage(jobID, 0, 0)
	if err != nil {
		t.Fatalf("list after blob removal: %v", err)
	}
	var found bool
	for _, a := range after.Artifacts {
		if a.Path != "a.txt" {
			continue
		}
		found = true
		if a.Availability != client.ArtifactAvailabilityUnavailable {
			t.Fatalf("deleted blob availability = %q", a.Availability)
		}
		if !strings.Contains(a.AvailabilityReason, "expired") && !strings.Contains(a.AvailabilityReason, "no longer stored") {
			t.Fatalf("unavailable reason = %q", a.AvailabilityReason)
		}
	}
	if !found {
		t.Fatal("manifest entry vanished after blob deletion")
	}
	if _, err := c.GetJobArtifact(jobID, "a.txt"); err == nil {
		t.Fatal("deleted blob fetch should fail")
	} else if strings.Contains(err.Error(), d.state) {
		t.Fatalf("fetch error leaked host path: %v", err)
	}

	// Invalid and unknown job IDs produce useful, path-free errors.
	if _, err := c.ListJobArtifacts("../escape"); err == nil {
		t.Fatal("path traversal job id must fail")
	} else if !strings.Contains(err.Error(), "invalid job id") {
		t.Fatalf("invalid job id error = %v", err)
	}
	if _, err := c.ListJobArtifacts("does-not-exist"); err == nil {
		t.Fatal("unknown job id must fail")
	} else if !strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), d.state) {
		t.Fatalf("unknown job id error = %v", err)
	}
}

func TestArtifactClientPathValidation(t *testing.T) {
	for _, bad := range []string{"", "../x", "/etc/passwd", "a/../b", "a/./b", "a//b", "a/", `a\\b`, "a\x00b", "."} {
		if _, err := client.ValidateArtifactPath(bad); err == nil {
			t.Errorf("ValidateArtifactPath(%q) accepted", bad)
		}
	}
	if _, err := client.ValidateArtifactPath("dir/sub.txt"); err != nil {
		t.Fatalf("valid path rejected: %v", err)
	}
	d := maNewDaemon(t)
	c, _ := maServer(t, d)
	for _, bad := range []string{"../x", "/etc/passwd", "a//b"} {
		if _, err := c.GetJobArtifact("job-1", bad); err == nil {
			t.Errorf("GetJobArtifact accepted %q", bad)
		}
	}
}

func TestArtifactListingMissingJobHTTPStatus(t *testing.T) {
	d := maNewDaemon(t)
	_, srv := maServer(t, d)
	resp, err := http.Get(srv.URL + "/api/v1/jobs/unknown-job/artifacts")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown job status = %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "not found") || strings.Contains(string(body), d.state) {
		t.Fatalf("unknown job body = %s", body)
	}
}
