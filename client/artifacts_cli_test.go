package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListJobArtifactsPagePaginationAndLegacyFallback(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("paged") == "1" {
			_ = json.NewEncoder(w).Encode(JobArtifactsPage{
				JobArtifacts: JobArtifacts{
					SchemaVersion: ArtifactSchemaVersion,
					JobID:         "j1",
					Artifacts:     []JobArtifact{{Path: "b", Availability: ArtifactAvailabilityAvailable}},
				},
				Total: 2, Offset: 1, Limit: 1,
			})
			return
		}
		// Simulate an older server that returns the full manifest and
		// ignores the pagination query parameters.
		_ = json.NewEncoder(w).Encode(JobArtifacts{
			SchemaVersion: ArtifactSchemaVersion,
			JobID:         "j1",
			Artifacts: []JobArtifact{
				{Path: "a", Availability: ArtifactAvailabilityAvailable},
				{Path: "b", Availability: ArtifactAvailabilityAvailable},
			},
		})
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	page, err := c.ListJobArtifactsPage("j1", 1, 1)
	if err != nil {
		t.Fatalf("legacy fallback page: %v", err)
	}
	if !strings.Contains(gotQuery, "limit=1") || !strings.Contains(gotQuery, "offset=1") {
		t.Fatalf("query = %q", gotQuery)
	}
	if page.Total != 2 || page.Offset != 1 || page.Limit != 1 || page.HasMore || len(page.Artifacts) != 1 || page.Artifacts[0].Path != "b" {
		t.Fatalf("legacy fallback page = %+v", page)
	}

	if _, err := c.ListJobArtifactsPage("j1", -1, 0); err == nil {
		t.Fatal("negative limit accepted")
	}
	if _, err := c.ListJobArtifactsPage("j1", 0, -1); err == nil {
		t.Fatal("negative offset accepted")
	}
	if _, err := c.ListJobArtifactsPage("../bad", 0, 0); err == nil {
		t.Fatal("invalid job id accepted")
	}
}

func TestValidateArtifactPathAndDigest(t *testing.T) {
	valid := []string{"a", "a/b", "dir/sub/report.csv", ".hidden/file"}
	for _, p := range valid {
		if got, err := ValidateArtifactPath(p); err != nil || got != p {
			t.Errorf("ValidateArtifactPath(%q) = %q, %v", p, got, err)
		}
	}
	bad := []string{"", ".", "..", "/a", "a/", "a//b", "a/./b", "a/../b", `a\b`, "a\x00b"}
	for _, p := range bad {
		if _, err := ValidateArtifactPath(p); err == nil {
			t.Errorf("ValidateArtifactPath(%q) accepted", p)
		}
	}
	digest := strings.Repeat("a", 64)
	if !ValidArtifactDigest(digest) || ValidArtifactDigest(strings.Repeat("A", 64)) || ValidArtifactDigest("abc") {
		t.Fatal("digest validation mismatch")
	}
}
