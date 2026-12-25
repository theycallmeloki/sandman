package client

import (
	"net/url"
	"strconv"
)

// DatasetAnalysisSchemaVersion is the schema version of the stable JSON
// documents returned by the dataset analysis commands (`sandman diff`,
// `sandman lineage`, and `sandman impact`) and their API endpoints. See
// docs/guides/dataset-analysis.md for the field contract.
const DatasetAnalysisSchemaVersion = 1

// DatasetRevisionRef identifies one resolved dataset revision: the repo
// and reference the caller supplied, how that reference resolved
// (commit, branch, or tag), and the immutable commit identity plus the
// effective branch.
type DatasetRevisionRef struct {
	Repo   string `json:"repo"`
	Ref    string `json:"ref"`
	Kind   string `json:"kind"`
	Commit string `json:"commit"`
	Branch string `json:"branch,omitempty"`
	Tag    string `json:"tag,omitempty"`
}

// DatasetDiffSummary counts every change between two revisions. Byte
// totals cover the added, deleted, modified-old, and modified-new sides
// respectively.
type DatasetDiffSummary struct {
	Added            int    `json:"added"`
	Modified         int    `json:"modified"`
	Deleted          int    `json:"deleted"`
	Unchanged        int    `json:"unchanged"`
	TotalChanges     int    `json:"totalChanges"`
	AddedBytes       uint64 `json:"addedBytes"`
	ModifiedOldBytes uint64 `json:"modifiedOldBytes"`
	ModifiedNewBytes uint64 `json:"modifiedNewBytes"`
	DeletedBytes     uint64 `json:"deletedBytes"`
}

// DatasetDiffChange is one path-level change. Status is added, modified,
// or deleted. Old* fields are present for modified/deleted paths and
// New* fields for added/modified paths. Rename detection is disabled:
// a rename is reported deterministically as a delete plus an add.
type DatasetDiffChange struct {
	Path    string  `json:"path"`
	Status  string  `json:"status"`
	OldHash string  `json:"oldHash,omitempty"`
	OldSize *uint64 `json:"oldSize,omitempty"`
	NewHash string  `json:"newHash,omitempty"`
	NewSize *uint64 `json:"newSize,omitempty"`
}

// DatasetDiff is the bounded, paginated diff document. Total is the total
// number of changed paths; Changes holds the requested page.
type DatasetDiff struct {
	SchemaVersion   int                 `json:"schemaVersion"`
	From            DatasetRevisionRef  `json:"from"`
	To              DatasetRevisionRef  `json:"to"`
	RenameDetection string              `json:"renameDetection"`
	Summary         DatasetDiffSummary  `json:"summary"`
	Changes         []DatasetDiffChange `json:"changes"`
	Total           int                 `json:"total"`
	Limit           int                 `json:"limit"`
	Offset          int                 `json:"offset"`
	HasMore         bool                `json:"hasMore"`
	NextOffset      *int                `json:"nextOffset,omitempty"`
	// RecordDiff is present only when the caller explicitly requested a
	// keyed CSV record comparison with recordPath and recordKey.
	RecordDiff *RecordDiff `json:"recordDiff,omitempty"`
}

// DatasetDiffQuery selects two revisions to compare and one bounded page
// of changes. Optional Record* fields request the additive bounded keyed CSV
// record comparison for one explicit path and key column.
type DatasetDiffQuery struct {
	FromRepo         string
	FromRef          string
	ToRepo           string
	ToRef            string
	Limit            int
	Offset           int
	RecordPath       string
	RecordKey        string
	RecordMaxRows    int
	RecordMaxBytes   int
	RecordMaxChanges int
}

// DatasetDiff requests GET /api/v1/datasets/diff.
func (c *Client) DatasetDiff(q DatasetDiffQuery) (DatasetDiff, error) {
	v := url.Values{}
	v.Set("fromRepo", q.FromRepo)
	v.Set("fromRef", q.FromRef)
	v.Set("toRepo", q.ToRepo)
	v.Set("toRef", q.ToRef)
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	setRecordDiffQuery(v, q.RecordPath, q.RecordKey, q.RecordMaxRows, q.RecordMaxBytes, q.RecordMaxChanges)
	var out DatasetDiff
	err := c.do("GET", "/api/v1/datasets/diff?"+v.Encode(), nil, &out)
	return out, err
}

func setRecordDiffQuery(v url.Values, path, key string, maxRows, maxBytes, maxChanges int) {
	if path != "" {
		v.Set("recordPath", path)
	}
	if key != "" {
		v.Set("recordKey", key)
	}
	if maxRows > 0 {
		v.Set("recordMaxRows", strconv.Itoa(maxRows))
	}
	if maxBytes > 0 {
		v.Set("recordMaxBytes", strconv.Itoa(maxBytes))
	}
	if maxChanges > 0 {
		v.Set("recordMaxChanges", strconv.Itoa(maxChanges))
	}
}

// LineageGap reports one piece of provenance evidence that could not be
// found. Gaps are never silently dropped; Complete is false whenever the
// gaps array is non-empty.
type LineageGap struct {
	Code    string `json:"code"`
	Subject string `json:"subject"`
	Message string `json:"message"`
}

// LineageInput is one input side consumed by a producing job's binding.
// Present reports whether the referenced input commit exists in the store;
// the corresponding commit node carries the bounded file/hash listing.
type LineageInput struct {
	Path    []int  `json:"path"`
	Key     string `json:"key"`
	Name    string `json:"name,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Commit  string `json:"commit"`
	Present bool   `json:"present"`
}

// LineageManifest is the immutable manifest evidence recorded for a
// producing job, bounded in datum-result count.
type LineageManifest struct {
	ID                    string                `json:"id"`
	SchemaVersion         int                   `json:"schemaVersion"`
	JobID                 string                `json:"jobId"`
	Pipeline              string                `json:"pipeline"`
	PipelineVersion       int                   `json:"pipelineVersion"`
	PipelineVersionRef    string                `json:"pipelineVersionRef,omitempty"`
	State                 string                `json:"state"`
	CreatedAt             string                `json:"createdAt,omitempty"`
	Worker                ManifestWorker        `json:"worker"`
	InputCommits          []string              `json:"inputCommits"`
	OutputCommit          string                `json:"outputCommit,omitempty"`
	ImageDigest           *string               `json:"imageDigest"`
	TransformHash         string                `json:"transformHash,omitempty"`
	DatumResults          []ManifestDatumResult `json:"datumResults"`
	DatumResultsTruncated bool                  `json:"datumResultsTruncated"`
}

// LineageJob is the job, pipeline-version, worker, and manifest evidence
// that produced a commit.
type LineageJob struct {
	ID                 string           `json:"id"`
	Pipeline           string           `json:"pipeline"`
	PipelineVersion    int              `json:"pipelineVersion"`
	PipelineVersionRef string           `json:"pipelineVersionRef"`
	SpecCommit         string           `json:"specCommit,omitempty"`
	State              string           `json:"state"`
	Reason             string           `json:"reason,omitempty"`
	Worker             string           `json:"worker,omitempty"`
	WorkerKind         string           `json:"workerKind,omitempty"`
	WorkerLabels       []string         `json:"workerLabels"`
	Image              string           `json:"image,omitempty"`
	ImageDigest        *string          `json:"imageDigest"`
	Started            string           `json:"started,omitempty"`
	Finished           string           `json:"finished,omitempty"`
	OutputCommit       string           `json:"outputCommit,omitempty"`
	InputCommits       []string         `json:"inputCommits"`
	InputBindings      []ManifestInput  `json:"inputBindings"`
	Manifest           *LineageManifest `json:"manifest,omitempty"`
}

// LineageNode is one commit in the lineage graph, root (the requested
// revision) first, followed by its input commits breadth-first.
type LineageNode struct {
	Commit         string         `json:"commit"`
	Repo           string         `json:"repo"`
	Branch         string         `json:"branch,omitempty"`
	Description    string         `json:"description,omitempty"`
	Parent         string         `json:"parent,omitempty"`
	CreatedAt      string         `json:"createdAt,omitempty"`
	Finished       bool           `json:"finished"`
	Depth          int            `json:"depth"`
	Provenance     []string       `json:"provenance"`
	FileCount      int            `json:"fileCount"`
	Files          []FileInfo     `json:"files"`
	FilesTruncated bool           `json:"filesTruncated"`
	ProducerJob    *LineageJob    `json:"producerJob,omitempty"`
	Inputs         []LineageInput `json:"inputs"`
}

// DatasetLineage is the stable lineage document for one dataset revision.
type DatasetLineage struct {
	SchemaVersion int                `json:"schemaVersion"`
	Revision      DatasetRevisionRef `json:"revision"`
	Root          string             `json:"root"`
	Nodes         []LineageNode      `json:"nodes"`
	Gaps          []LineageGap       `json:"gaps"`
	Complete      bool               `json:"complete"`
	Truncated     bool               `json:"truncated"`
}

// DatasetLineage requests GET /api/v1/datasets/lineage.
func (c *Client) DatasetLineage(repo, ref string, filesLimit int) (DatasetLineage, error) {
	v := url.Values{}
	v.Set("repo", repo)
	v.Set("ref", ref)
	if filesLimit > 0 {
		v.Set("filesLimit", strconv.Itoa(filesLimit))
	}
	var out DatasetLineage
	err := c.do("GET", "/api/v1/datasets/lineage?"+v.Encode(), nil, &out)
	return out, err
}

// ImpactBinding is one pipeline input binding that connects a pipeline to
// the affected revision or upstream output. Head is the watched branch's
// current head commit at analysis time when it exists.
type ImpactBinding struct {
	Path   []int  `json:"path"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Head   string `json:"head,omitempty"`
}

// ImpactJob is one existing job on an affected pipeline that is either
// in flight (queued/running) or already consumes the resolved revision
// commit directly.
type ImpactJob struct {
	ID           string   `json:"id"`
	Pipeline     string   `json:"pipeline"`
	State        string   `json:"state"`
	Started      string   `json:"started,omitempty"`
	Finished     string   `json:"finished,omitempty"`
	OutputCommit string   `json:"outputCommit,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	InputCommits []string `json:"inputCommits"`
}

// ImpactPipeline is one directly or transitively affected pipeline.
type ImpactPipeline struct {
	Pipeline      string          `json:"pipeline"`
	Role          string          `json:"role"`
	Hop           int             `json:"hop"`
	Branches      []string        `json:"branches"`
	Via           []string        `json:"via"`
	Bindings      []ImpactBinding `json:"bindings"`
	Stopped       bool            `json:"stopped"`
	State         string          `json:"state"`
	Version       int             `json:"version"`
	OutputBranch  string          `json:"outputBranch"`
	BlockedBy     []string        `json:"blockedBy"`
	Jobs          []ImpactJob     `json:"jobs"`
	JobCount      int             `json:"jobCount"`
	JobsTruncated bool            `json:"jobsTruncated"`
}

// ImpactSummary totals the affected pipeline set.
type ImpactSummary struct {
	Direct       int `json:"direct"`
	Downstream   int `json:"downstream"`
	Total        int `json:"total"`
	Stopped      int `json:"stopped"`
	Blocked      int `json:"blocked"`
	AffectedJobs int `json:"affectedJobs"`
}

// DatasetImpact is the stable downstream-impact document for one dataset
// revision.
type DatasetImpact struct {
	SchemaVersion     int                `json:"schemaVersion"`
	Revision          DatasetRevisionRef `json:"revision"`
	AffectedPipelines []ImpactPipeline   `json:"affectedPipelines"`
	AffectedBranches  []string           `json:"affectedBranches"`
	Summary           ImpactSummary      `json:"summary"`
	Warnings          []string           `json:"warnings"`
}

// DatasetImpact requests GET /api/v1/datasets/impact.
func (c *Client) DatasetImpact(repo, ref string, jobsLimit int) (DatasetImpact, error) {
	v := url.Values{}
	v.Set("repo", repo)
	v.Set("ref", ref)
	if jobsLimit > 0 {
		v.Set("jobsLimit", strconv.Itoa(jobsLimit))
	}
	var out DatasetImpact
	err := c.do("GET", "/api/v1/datasets/impact?"+v.Encode(), nil, &out)
	return out, err
}
