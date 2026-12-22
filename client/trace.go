package client

import (
	"net/url"
	"strconv"
)

// TraceSchemaVersion is the schema version of the stable JSON document
// returned by `sandman trace` and GET /api/v1/datasets/trace. See
// docs/guides/trace.md for the field contract.
const TraceSchemaVersion = 1

// TraceQuery selects one file path at one dataset revision and bounds the
// supporting logs and earlier-version listings.
type TraceQuery struct {
	Repo          string
	Ref           string
	Path          string
	LogsLimit     int
	VersionsLimit int
}

// TraceGap reports one piece of trace evidence that could not be found.
// Gaps are never silently dropped; Complete is false whenever Gaps is
// non-empty or the report was truncated.
type TraceGap struct {
	Code    string `json:"code"`
	Subject string `json:"subject"`
	Message string `json:"message"`
}

// TraceArtifact is the requested path's resolved content at the resolved
// revision. Present is false when the path exists in the revision view but
// its content-addressed blob cannot be read.
type TraceArtifact struct {
	Path    string `json:"path"`
	Size    uint64 `json:"size"`
	Hash    string `json:"hash"`
	Present bool   `json:"present"`
}

// TraceDatumCandidate summarizes one datum result that contributed to the
// requested path. Selected marks the deterministic choice (lowest datum
// id). Multiple candidates are common for multi-datum outputs whose
// contributions are concatenated into one path.
type TraceDatumCandidate struct {
	DatumID      string `json:"datumId"`
	Outcome      string `json:"outcome"`
	InputHash    string `json:"inputHash,omitempty"`
	OutputCommit string `json:"outputCommit,omitempty"`
	Hash         string `json:"hash"`
	Size         uint64 `json:"size"`
	Selected     bool   `json:"selected"`
}

// TraceInput is one input binding consumed by the producing job, with the
// bounded file/hash listing of its immutable commit. Exact per-datum input
// file/hash evidence is on Datum.InputFiles.
type TraceInput struct {
	Path           []int      `json:"path"`
	Key            string     `json:"key"`
	Name           string     `json:"name,omitempty"`
	Repo           string     `json:"repo,omitempty"`
	Branch         string     `json:"branch,omitempty"`
	Commit         string     `json:"commit"`
	Present        bool       `json:"present"`
	FileCount      int        `json:"fileCount"`
	Files          []FileInfo `json:"files"`
	FilesTruncated bool       `json:"filesTruncated"`
}

// TraceWorker is the execution participant that produced the resolved
// revision: identity, kind, labels, image, and resolved image digest. It
// carries names and labels only, never addresses or host paths.
type TraceWorker struct {
	Identity    string   `json:"identity,omitempty"`
	Kind        string   `json:"kind,omitempty"`
	Labels      []string `json:"labels"`
	Image       string   `json:"image,omitempty"`
	ImageDigest *string  `json:"imageDigest"`
}

// TracePipeline is the producing pipeline's version identity plus the
// redacted transform metadata recorded for the job. Transform contains
// environment and secret names only, never values.
type TracePipeline struct {
	Name         string             `json:"name"`
	Version      int                `json:"version"`
	VersionRef   string             `json:"versionRef"`
	SpecCommit   string             `json:"specCommit,omitempty"`
	Description  string             `json:"description,omitempty"`
	OutputBranch string             `json:"outputBranch,omitempty"`
	Placement    string             `json:"placement,omitempty"`
	Archived     bool               `json:"archived"`
	Transform    *ManifestTransform `json:"transform,omitempty"`
}

// TraceLogs is the bounded log tail for the producing job. State is
// available, expired (terminal job whose log files are unavailable), pending
// (live job with no log file yet), or none (no producing job).
type TraceLogs struct {
	JobID     string   `json:"jobId,omitempty"`
	State     string   `json:"state"`
	Available bool     `json:"available"`
	FileCount int      `json:"fileCount"`
	Bytes     uint64   `json:"bytes"`
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
	Reason    string   `json:"reason,omitempty"`
	Limit     int      `json:"limit"`
}

// TraceVersion is one earlier same-repository revision of the requested
// path, newest first. Hash and Size describe the path's content in Commit.
type TraceVersion struct {
	Commit      string `json:"commit"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch,omitempty"`
	Description string `json:"description,omitempty"`
	CreatedAt   string `json:"createdAt,omitempty"`
	Finished    bool   `json:"finished"`
	Size        uint64 `json:"size"`
	Hash        string `json:"hash"`
}

// DatasetTrace is the file-level provenance document for one path at one
// dataset revision.
type DatasetTrace struct {
	SchemaVersion            int                   `json:"schemaVersion"`
	Revision                 DatasetRevisionRef    `json:"revision"`
	Path                     string                `json:"path"`
	Origin                   string                `json:"origin"`
	Ambiguous                bool                  `json:"ambiguous"`
	Artifact                 *TraceArtifact        `json:"artifact,omitempty"`
	Datum                    *ManifestDatumResult  `json:"datum,omitempty"`
	DatumCandidates          []TraceDatumCandidate `json:"datumCandidates"`
	DatumCandidatesTruncated bool                  `json:"datumCandidatesTruncated"`
	Job                      *LineageJob           `json:"job,omitempty"`
	Inputs                   []TraceInput          `json:"inputs"`
	Pipeline                 *TracePipeline        `json:"pipeline,omitempty"`
	Worker                   *TraceWorker          `json:"worker,omitempty"`
	Logs                     TraceLogs             `json:"logs"`
	EarlierVersions          []TraceVersion        `json:"earlierVersions"`
	EarlierVersionsTruncated bool                  `json:"earlierVersionsTruncated"`
	Gaps                     []TraceGap            `json:"gaps"`
	Complete                 bool                  `json:"complete"`
	Truncated                bool                  `json:"truncated"`
}

// DatasetTrace requests GET /api/v1/datasets/trace.
func (c *Client) DatasetTrace(q TraceQuery) (DatasetTrace, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	v.Set("path", q.Path)
	if q.LogsLimit > 0 {
		v.Set("logsLimit", strconv.Itoa(q.LogsLimit))
	}
	if q.VersionsLimit > 0 {
		v.Set("versionsLimit", strconv.Itoa(q.VersionsLimit))
	}
	var out DatasetTrace
	err := c.do("GET", "/api/v1/datasets/trace?"+v.Encode(), nil, &out)
	return out, err
}
