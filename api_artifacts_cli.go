package main

// Artifact listing enhancements for the artifacts CLI: live availability
// marking and optional bounded pagination on the existing job artifact
// manifest endpoint. The no-query response stays the durable manifest
// shape; adding limit/offset/page returns the same manifest fields plus
// page metadata (total, offset, limit, hasMore, nextOffset).

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"sandman/client"
)

// artifactAvailability derives an artifact's live availability from the
// content-addressed blob store. It never reports or formats a host path.
func (d *daemon) artifactAvailability(jobID string, a client.JobArtifact) (status, reason string) {
	if !validArtifactDigest(a.Digest) {
		return client.ArtifactAvailabilityUnavailable, "artifact manifest digest is invalid"
	}
	p := d.artifactBlobPath(jobID, a.Digest)
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return client.ArtifactAvailabilityUnavailable, "content is no longer stored (expired or removed)"
	}
	if a.Size < 0 || fi.Size() != a.Size {
		return client.ArtifactAvailabilityUnavailable, "stored content size does not match the artifact manifest"
	}
	return client.ArtifactAvailabilityAvailable, ""
}

// enrichJobArtifactsAvailability copies the manifest and marks each
// artifact with live availability without mutating the durable manifest.
func (d *daemon) enrichJobArtifactsAvailability(jobID string, m *client.JobArtifacts) client.JobArtifacts {
	out := *m
	out.Artifacts = make([]client.JobArtifact, len(m.Artifacts))
	for i, a := range m.Artifacts {
		a.Availability, a.AvailabilityReason = d.artifactAvailability(jobID, a)
		out.Artifacts[i] = a
	}
	return out
}

// parseArtifactPaging reads optional limit/offset/page query parameters.
// Any of them switches the response to the paginated shape; none yields
// the legacy manifest response unchanged.
func parseArtifactPaging(q url.Values) (limit, offset int, paged bool, err error) {
	paged = q.Has("limit") || q.Has("offset") || q.Has("page")
	if !paged {
		return 0, 0, false, nil
	}
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 0 {
			return 0, 0, true, fmt.Errorf("artifact limit must be a non-negative integer")
		}
	}
	if q.Has("offset") {
		offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || offset < 0 {
			return 0, 0, true, fmt.Errorf("artifact offset must be a non-negative integer")
		}
	}
	if q.Has("page") {
		if q.Has("offset") {
			return 0, 0, true, fmt.Errorf("artifact pagination accepts page or offset, not both")
		}
		page, perr := strconv.Atoi(q.Get("page"))
		if perr != nil || page < 0 {
			return 0, 0, true, fmt.Errorf("artifact page must be a non-negative integer")
		}
		if page > 0 && limit == 0 {
			return 0, 0, true, fmt.Errorf("artifact page requires a positive limit")
		}
		if limit > 0 && page > math.MaxInt/limit {
			return 0, 0, true, fmt.Errorf("artifact page offset is too large")
		}
		offset = page * limit
	}
	return limit, offset, true, nil
}

// listJobArtifactsREST serves GET /api/v1/jobs/{id}/artifacts, including
// availability metadata and optional bounded pagination.
func (d *daemon) listJobArtifactsREST(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	m, err := d.jobArtifacts(rec)
	if err != nil {
		return err
	}
	limit, offset, paged, err := parseArtifactPaging(r.URL.Query())
	if err != nil {
		return err
	}
	enriched := d.enrichJobArtifactsAvailability(rec.ID, m)
	if !paged {
		writeJSON(w, enriched)
		return nil
	}
	all := len(enriched.Artifacts)
	start := offset
	if start > all {
		start = all
	}
	end := all
	if limit > 0 && limit < all-start {
		end = start + limit
	}
	page := client.JobArtifactsPage{
		JobArtifacts: enriched,
		Total:        all,
		Offset:       offset,
		Limit:        limit,
		HasMore:      end < all,
	}
	page.Artifacts = make([]client.JobArtifact, end-start)
	copy(page.Artifacts, enriched.Artifacts[start:end])
	if page.HasMore {
		next := end
		page.NextOffset = &next
	}
	writeJSON(w, page)
	return nil
}
