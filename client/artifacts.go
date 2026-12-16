package client

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ArtifactSchemaVersion is the version of the per-job artifact manifest.
const ArtifactSchemaVersion = 1

// Artifact availability values reported by the listing endpoint. The
// manifest records what was captured; availability is derived live from
// whether the content-addressed blob is still stored.
const (
	ArtifactAvailabilityAvailable   = "available"
	ArtifactAvailabilityUnavailable = "unavailable"
)

// ArtifactDeclaration explicitly declares files a job publishes as
// artifacts. Paths are relative to the logical source root ("out" by
// default, the job's output directory; "artifacts" is the job's dedicated
// scratch artifact directory). Directory, when set, publishes every file
// under that relative directory. Traversal paths are rejected.
type ArtifactDeclaration struct {
	Paths     []string `json:"paths,omitempty"`
	Directory string   `json:"directory,omitempty"`
	Source    string   `json:"source,omitempty"`
}

// JobArtifact is one captured artifact's manifest metadata. Digest is the
// hex SHA-256 of the stored content; Path is relative to the job root and
// is never a host path. Availability/AvailabilityReason are derived by
// the listing endpoint and are not persisted in the manifest.
type JobArtifact struct {
	Path               string `json:"path"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
	ContentType        string `json:"contentType,omitempty"`
	Producer           string `json:"producer,omitempty"`
	Availability       string `json:"availability,omitempty"`
	AvailabilityReason string `json:"availabilityReason,omitempty"`
}

// JobArtifacts is a job's durable artifact manifest.
type JobArtifacts struct {
	SchemaVersion int                   `json:"schemaVersion"`
	JobID         string                `json:"jobId"`
	Pipeline      string                `json:"pipeline,omitempty"`
	OutputCommit  string                `json:"outputCommit,omitempty"`
	Declarations  []ArtifactDeclaration `json:"declarations,omitempty"`
	Artifacts     []JobArtifact         `json:"artifacts"`
	CapturedAt    string                `json:"capturedAt,omitempty"`
}

// JobArtifactsPage is one bounded page of a job's artifact listing. It
// carries the manifest identity fields alongside the page metadata so
// callers can display the job context without a second request. A page
// requested with limit 0 returns every artifact and HasMore=false.
type JobArtifactsPage struct {
	JobArtifacts
	Total      int  `json:"total"`
	Offset     int  `json:"offset"`
	Limit      int  `json:"limit"`
	HasMore    bool `json:"hasMore"`
	NextOffset *int `json:"nextOffset,omitempty"`
}

// ArtifactFetch is the response of a raw artifact GET.
type ArtifactFetch struct {
	Data        []byte
	ContentType string
	Digest      string
	Size        int64
}

// ValidateArtifactPath accepts only a strict relative slash path: no
// leading/trailing slash, no empty, ".", or ".." segments, no backslash
// or NUL. This rejects every traversal spelling before any filesystem
// access or HTTP request.
func ValidateArtifactPath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("artifact path is empty")
	}
	if strings.ContainsRune(p, '\x00') || strings.Contains(p, "\\") {
		return "", fmt.Errorf("invalid artifact path %q", p)
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return "", fmt.Errorf("artifact path %q must be a relative path without traversal", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("artifact path %q must be a relative path without traversal", p)
		}
	}
	return p, nil
}

// ValidArtifactDigest reports whether s is a lowercase hex SHA-256 digest.
func ValidArtifactDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validateArtifactJobRef rejects references the server cannot address as
// a job id or output commit before they become a URL or filesystem
// component. It matches the store's safe-name rule.
func validateArtifactJobRef(ref string) error {
	if ref == "" {
		return fmt.Errorf("job id is empty")
	}
	if ref == "." || ref == ".." || strings.HasPrefix(ref, ".") {
		return fmt.Errorf("invalid job id %q", ref)
	}
	if strings.ContainsAny(ref, "/\\\x00") {
		return fmt.Errorf("invalid job id %q", ref)
	}
	return nil
}

// escapeArtifactPath escapes each path segment while preserving slashes.
func escapeArtifactPath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// DeclareJobArtifacts declares a job's artifact set and, once the job is
// terminal, captures the declared files into durable artifact storage.
func (c *Client) DeclareJobArtifacts(jobID string, decl ArtifactDeclaration) (JobArtifacts, error) {
	if err := validateArtifactJobRef(jobID); err != nil {
		return JobArtifacts{}, err
	}
	var out JobArtifacts
	err := c.do("POST", "/api/v1/jobs/"+url.PathEscape(jobID)+"/artifacts", decl, &out)
	return out, err
}

// ListJobArtifacts returns a job's artifact manifest (artifacts is an empty
// array, never null, when none were declared or captured).
func (c *Client) ListJobArtifacts(jobID string) (JobArtifacts, error) {
	if err := validateArtifactJobRef(jobID); err != nil {
		return JobArtifacts{}, err
	}
	var out JobArtifacts
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(jobID)+"/artifacts", nil, &out)
}

// ListJobArtifactsPage lists a bounded page of a job's artifacts with
// availability metadata. limit 0 returns every artifact; offset skips
// that many manifest entries. The pagination response is additive over
// the manifest fields, so older servers that ignore the query parameters
// are sliced locally.
func (c *Client) ListJobArtifactsPage(jobID string, limit, offset int) (JobArtifactsPage, error) {
	if err := validateArtifactJobRef(jobID); err != nil {
		return JobArtifactsPage{}, err
	}
	if limit < 0 {
		return JobArtifactsPage{}, fmt.Errorf("artifact limit must not be negative")
	}
	if offset < 0 {
		return JobArtifactsPage{}, fmt.Errorf("artifact offset must not be negative")
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(offset))
	var out JobArtifactsPage
	if err := c.do("GET", "/api/v1/jobs/"+url.PathEscape(jobID)+"/artifacts?"+q.Encode(), nil, &out); err != nil {
		return JobArtifactsPage{}, err
	}
	if out.Artifacts == nil {
		out.Artifacts = []JobArtifact{}
	}
	if out.Total == 0 && len(out.Artifacts) > 0 {
		// A server predating pagination returned the full manifest.
		// Slice locally so the caller still sees bounded output.
		all := out.Artifacts
		out.Total = len(all)
		start := min(offset, len(all))
		end := len(all)
		if limit > 0 && start+limit < end {
			end = start + limit
		}
		out.Artifacts = append([]JobArtifact{}, all[start:end]...)
		out.Offset = offset
		out.Limit = limit
		out.HasMore = end < len(all)
		if out.HasMore {
			next := end
			out.NextOffset = &next
		}
	}
	return out, nil
}

// GetJobArtifact fetches one artifact's bytes by job id (or output commit)
// and relative artifact path.
func (c *Client) GetJobArtifact(jobID, path string) ([]byte, error) {
	f, err := c.FetchJobArtifact(jobID, path)
	return f.Data, err
}

// FetchJobArtifact fetches one artifact with its response metadata.
func (c *Client) FetchJobArtifact(jobID, path string) (ArtifactFetch, error) {
	var buf bytes.Buffer
	f, err := c.FetchJobArtifactTo(&buf, jobID, path, 0)
	f.Data = buf.Bytes()
	return f, err
}

// FetchJobArtifactTo streams one artifact into w without buffering it.
func (c *Client) FetchJobArtifactTo(w io.Writer, jobID, path string, timeout time.Duration) (ArtifactFetch, error) {
	if err := validateArtifactJobRef(jobID); err != nil {
		return ArtifactFetch{}, err
	}
	clean, err := ValidateArtifactPath(path)
	if err != nil {
		return ArtifactFetch{}, err
	}
	u := "/api/v1/jobs/" + url.PathEscape(jobID) + "/artifacts/" + escapeArtifactPath(clean)
	hc := c.hc
	if timeout > 0 {
		cp := *c.hc
		cp.Timeout = timeout
		hc = &cp
	}
	req, err := http.NewRequest("GET", c.base+u, nil)
	if err != nil {
		return ArtifactFetch{}, err
	}
	c.setAuth(req)
	resp, err := hc.Do(req)
	if err != nil {
		return ArtifactFetch{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ArtifactFetch{}, decodeError(resp.StatusCode, b)
	}
	if err := copyCapped(w, resp.Body, maxFetchBytes); err != nil {
		return ArtifactFetch{}, err
	}
	size := int64(-1)
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n >= 0 {
			size = n
		}
	}
	return ArtifactFetch{
		ContentType: resp.Header.Get("Content-Type"),
		Digest:      resp.Header.Get("X-Sandman-Artifact-Digest"),
		Size:        size,
	}, nil
}
