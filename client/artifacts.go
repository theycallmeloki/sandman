package client

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ArtifactSchemaVersion is the version of the per-job artifact manifest.
const ArtifactSchemaVersion = 1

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
// is never a host path.
type JobArtifact struct {
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Digest      string `json:"digest"`
	ContentType string `json:"contentType,omitempty"`
	Producer    string `json:"producer,omitempty"`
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

// ArtifactFetch is the response of a raw artifact GET.
type ArtifactFetch struct {
	Data        []byte
	ContentType string
	Digest      string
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
	var out JobArtifacts
	err := c.do("POST", "/api/v1/jobs/"+url.PathEscape(jobID)+"/artifacts", decl, &out)
	return out, err
}

// ListJobArtifacts returns a job's artifact manifest (artifacts is an empty
// array, never null, when none were declared or captured).
func (c *Client) ListJobArtifacts(jobID string) (JobArtifacts, error) {
	var out JobArtifacts
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(jobID)+"/artifacts", nil, &out)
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
	u := "/api/v1/jobs/" + url.PathEscape(jobID) + "/artifacts/" + escapeArtifactPath(path)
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
	return ArtifactFetch{
		ContentType: resp.Header.Get("Content-Type"),
		Digest:      resp.Header.Get("X-Sandman-Artifact-Digest"),
	}, nil
}
