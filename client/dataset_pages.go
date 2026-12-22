package client

// Dataset page wire contracts (schema version 1): bounded read-only views
// over dataset revisions for the dashboard page. See docs/reference/dataset-page-api.md
// for the field contract, bounds, gap codes, and derivation sources.

import (
	"net/url"
	"strconv"
)

// DatasetPageSchemaVersion is the schema version of the dataset page JSON
// documents (overview, files, changed-files, quality, consumers).
const DatasetPageSchemaVersion = 1

// DatasetGap is one piece of evidence a bounded page derivation could not
// read or had to cut. Gaps are always explicit; they are never silently
// converted into a pass or an empty result.
type DatasetGap struct {
	Code    string `json:"code"`
	Subject string `json:"subject"`
	Message string `json:"message"`
}

// ---- revision overview ----

// DatasetOverviewCommit is the bounded commit metadata header for a resolved
// revision (the commit record fields without the expensive subvenant scan).
type DatasetOverviewCommit struct {
	ID              string   `json:"id"`
	Repo            string   `json:"repo"`
	Branch          string   `json:"branch,omitempty"`
	Description     string   `json:"description,omitempty"`
	Started         bool     `json:"started"`
	CreatedAt       string   `json:"createdAt,omitempty"`
	Finished        bool     `json:"finished"`
	Empty           bool     `json:"empty"`
	ParentID        string   `json:"parentId,omitempty"`
	Provenance      []string `json:"provenance"`
	Lifecycle       string   `json:"lifecycle,omitempty"`
	LifecycleReason string   `json:"lifecycleReason,omitempty"`
	LifecycleAt     string   `json:"lifecycleAt,omitempty"`
	ManagedJobID    string   `json:"managedJobId,omitempty"`
	ManagedPipeline string   `json:"managedPipeline,omitempty"`
}

// DatasetOverviewFiles summarizes the resolved view without returning paths.
type DatasetOverviewFiles struct {
	Count      int    `json:"count"`
	TotalBytes uint64 `json:"totalBytes"`
	Truncated  bool   `json:"truncated"`
}

// DatasetOverviewChangedFiles summarizes the full base/parent diff. Base is
// explicit JSON null when the resolved commit has no parent and no base was
// supplied.
type DatasetOverviewChangedFiles struct {
	HasBase bool                `json:"hasBase"`
	Base    *DatasetRevisionRef `json:"base"`
	Summary DatasetDiffSummary  `json:"summary"`
}

// DatasetContractRef is a resolved dataset contract identity.
type DatasetContractRef struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Hash    string `json:"hash"`
}

// DatasetQualityFindingCounts counts contract/drift findings by severity.
type DatasetQualityFindingCounts struct {
	Breaking int `json:"breaking"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
}

// DatasetQualityBaseline identifies the baseline revision an evaluation used.
type DatasetQualityBaseline struct {
	Kind     string              `json:"kind"`
	Revision *DatasetRevisionRef `json:"revision,omitempty"`
}

// DatasetOverviewContract is the compact contract/drift summary embedded in
// the revision overview.
type DatasetOverviewContract struct {
	Contract DatasetContractRef          `json:"contract"`
	Outcome  string                      `json:"outcome"`
	Findings DatasetQualityFindingCounts `json:"findings"`
	Baseline string                      `json:"baseline,omitempty"`
}

// DatasetOverviewQuality is the compact quality summary embedded in the
// revision overview (bounded by jobsLimit/evaluationsLimit).
type DatasetOverviewQuality struct {
	State          string                    `json:"state"`
	ProducerJobs   int                       `json:"producerJobs"`
	QualityReports int                       `json:"qualityReports"`
	Quarantined    bool                      `json:"quarantined"`
	Contracts      []DatasetOverviewContract `json:"contracts"`
	Gaps           []DatasetGap              `json:"gaps"`
}

// DatasetOverviewConsumers is the compact consumer summary embedded in the
// revision overview.
type DatasetOverviewConsumers struct {
	Direct       int `json:"direct"`
	Downstream   int `json:"downstream"`
	Total        int `json:"total"`
	Stopped      int `json:"stopped"`
	Blocked      int `json:"blocked"`
	AffectedJobs int `json:"affectedJobs"`
}

// DatasetOverviewPromotion is the read-only promotion observation for the
// inferred destination branch. ActivePromotionID is omitted when no
// open/applied record exists.
type DatasetOverviewPromotion struct {
	Destination       string `json:"destination"`
	ActivePromotionID string `json:"activePromotionId,omitempty"`
	LatestRecordID    string `json:"latestRecordId,omitempty"`
	LatestStatus      string `json:"latestStatus,omitempty"`
	RollbackAvailable bool   `json:"rollbackAvailable"`
}

// DatasetOverview is the single bounded landing/header document for a
// dataset revision page.
type DatasetOverview struct {
	SchemaVersion int                         `json:"schemaVersion"`
	Revision      DatasetRevisionRef          `json:"revision"`
	Commit        DatasetOverviewCommit       `json:"commit"`
	Files         DatasetOverviewFiles        `json:"files"`
	ChangedFiles  DatasetOverviewChangedFiles `json:"changedFiles"`
	Quality       DatasetOverviewQuality      `json:"quality"`
	Consumers     DatasetOverviewConsumers    `json:"consumers"`
	Promotion     DatasetOverviewPromotion    `json:"promotion"`
	Gaps          []DatasetGap                `json:"gaps"`
	Truncated     bool                        `json:"truncated"`
}

// DatasetOverviewQuery selects the revision and bounds for GET
// /api/v1/datasets/overview.
type DatasetOverviewQuery struct {
	Repo             string
	Ref              string
	Base             string
	JobsLimit        int
	EvaluationsLimit int
}

// DatasetOverview requests GET /api/v1/datasets/overview.
func (c *Client) DatasetOverview(q DatasetOverviewQuery) (DatasetOverview, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.Base != "" {
		v.Set("base", q.Base)
	}
	if q.JobsLimit > 0 {
		v.Set("jobsLimit", strconv.Itoa(q.JobsLimit))
	}
	if q.EvaluationsLimit > 0 {
		v.Set("evaluationsLimit", strconv.Itoa(q.EvaluationsLimit))
	}
	var out DatasetOverview
	err := c.do("GET", "/api/v1/datasets/overview?"+v.Encode(), nil, &out)
	return out, err
}

// ---- files (Browse) ----

// DatasetFiles is the bounded paginated file listing for a resolved view.
type DatasetFiles struct {
	SchemaVersion int                `json:"schemaVersion"`
	Revision      DatasetRevisionRef `json:"revision"`
	Prefix        string             `json:"prefix"`
	Sort          string             `json:"sort"`
	Files         []FileInfo         `json:"files"`
	Total         int                `json:"total"`
	Limit         int                `json:"limit"`
	Offset        int                `json:"offset"`
	HasMore       bool               `json:"hasMore"`
	NextOffset    *int               `json:"nextOffset,omitempty"`
	Gaps          []DatasetGap       `json:"gaps"`
	Complete      bool               `json:"complete"`
	Truncated     bool               `json:"truncated"`
}

// DatasetFilesQuery selects the revision, literal prefix filter, sort order,
// and page for GET /api/v1/datasets/files.
type DatasetFilesQuery struct {
	Repo   string
	Ref    string
	Prefix string
	Sort   string
	Limit  int
	Offset int
}

// DatasetFiles requests GET /api/v1/datasets/files.
func (c *Client) DatasetFiles(q DatasetFilesQuery) (DatasetFiles, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.Prefix != "" {
		v.Set("prefix", q.Prefix)
	}
	if q.Sort != "" {
		v.Set("sort", q.Sort)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	var out DatasetFiles
	err := c.do("GET", "/api/v1/datasets/files?"+v.Encode(), nil, &out)
	return out, err
}

// ---- changed files ----

// DatasetChangedFiles is the revision-scoped changed-files facade over the
// existing diff derivation. Base is explicit JSON null when HasBase is false.
type DatasetChangedFiles struct {
	SchemaVersion   int                 `json:"schemaVersion"`
	Revision        DatasetRevisionRef  `json:"revision"`
	HasBase         bool                `json:"hasBase"`
	Base            *DatasetRevisionRef `json:"base"`
	BaseSource      string              `json:"baseSource"`
	RenameDetection string              `json:"renameDetection"`
	Summary         DatasetDiffSummary  `json:"summary"`
	Changes         []DatasetDiffChange `json:"changes"`
	Total           int                 `json:"total"`
	Limit           int                 `json:"limit"`
	Offset          int                 `json:"offset"`
	HasMore         bool                `json:"hasMore"`
	NextOffset      *int                `json:"nextOffset,omitempty"`
}

// DatasetChangedFilesQuery selects the target revision, optional same-repo
// explicit base, and change page for GET /api/v1/datasets/changed-files.
type DatasetChangedFilesQuery struct {
	Repo   string
	Ref    string
	Base   string
	Limit  int
	Offset int
}

// DatasetChangedFiles requests GET /api/v1/datasets/changed-files.
func (c *Client) DatasetChangedFiles(q DatasetChangedFilesQuery) (DatasetChangedFiles, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.Base != "" {
		v.Set("base", q.Base)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	var out DatasetChangedFiles
	err := c.do("GET", "/api/v1/datasets/changed-files?"+v.Encode(), nil, &out)
	return out, err
}

// ---- quality ----

// DatasetQualityCheckCounts summarizes the quality report's checks.
type DatasetQualityCheckCounts struct {
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

// DatasetQualityJobSummary is the per-producer quality evidence summary.
type DatasetQualityJobSummary struct {
	State           string                    `json:"state"`
	ReportAvailable bool                      `json:"reportAvailable"`
	ReportHash      string                    `json:"reportHash,omitempty"`
	PolicyHash      string                    `json:"policyHash,omitempty"`
	ContractOutcome string                    `json:"contractOutcome,omitempty"`
	Quarantined     bool                      `json:"quarantined"`
	Checks          DatasetQualityCheckCounts `json:"checks"`
}

// DatasetQualityProducerJob is one job that produced the resolved revision.
type DatasetQualityProducerJob struct {
	JobID           string                   `json:"jobId"`
	Pipeline        string                   `json:"pipeline"`
	PipelineVersion int                      `json:"pipelineVersion"`
	State           string                   `json:"state"`
	OutputCommit    string                   `json:"outputCommit"`
	Quality         DatasetQualityJobSummary `json:"quality"`
}

// DatasetQualityContractBinding is one effective contract binding for the
// revision.
type DatasetQualityContractBinding struct {
	Contract      DatasetContractRef `json:"contract"`
	PathGlob      string             `json:"pathGlob"`
	Enforcement   string             `json:"enforcement"`
	BindingSource string             `json:"bindingSource"`
	Baseline      string             `json:"baseline,omitempty"`
}

// DatasetQualityContractEvaluation is one bounded contract/drift evaluation
// record for the revision.
type DatasetQualityContractEvaluation struct {
	EvaluationID string                      `json:"evaluationId"`
	Contract     DatasetContractRef          `json:"contract"`
	PathGlob     string                      `json:"pathGlob"`
	Outcome      string                      `json:"outcome"`
	Baseline     *DatasetQualityBaseline     `json:"baseline,omitempty"`
	EvaluatedAt  string                      `json:"evaluatedAt,omitempty"`
	Findings     DatasetQualityFindingCounts `json:"findings"`
	Complete     bool                        `json:"complete"`
	Truncated    bool                        `json:"truncated"`
	ReportHash   string                      `json:"reportHash,omitempty"`
	State        string                      `json:"state,omitempty"`
}

// DatasetQuality is the bounded quality evidence document for a revision.
// JobsTruncated is additive for the bounded producer job list.
type DatasetQuality struct {
	SchemaVersion       int                                `json:"schemaVersion"`
	Revision            DatasetRevisionRef                 `json:"revision"`
	Outcome             string                             `json:"outcome"`
	ProducerJobs        []DatasetQualityProducerJob        `json:"producerJobs"`
	JobsTruncated       bool                               `json:"jobsTruncated"`
	ContractBindings    []DatasetQualityContractBinding    `json:"contractBindings"`
	ContractEvaluations []DatasetQualityContractEvaluation `json:"contractEvaluations"`
	Gaps                []DatasetGap                       `json:"gaps"`
	Complete            bool                               `json:"complete"`
	Truncated           bool                               `json:"truncated"`
}

// DatasetQualityQuery selects the revision and bounds for GET
// /api/v1/datasets/quality.
type DatasetQualityQuery struct {
	Repo             string
	Ref              string
	JobsLimit        int
	EvaluationsLimit int
}

// DatasetQuality requests GET /api/v1/datasets/quality.
func (c *Client) DatasetQuality(q DatasetQualityQuery) (DatasetQuality, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.JobsLimit > 0 {
		v.Set("jobsLimit", strconv.Itoa(q.JobsLimit))
	}
	if q.EvaluationsLimit > 0 {
		v.Set("evaluationsLimit", strconv.Itoa(q.EvaluationsLimit))
	}
	var out DatasetQuality
	err := c.do("GET", "/api/v1/datasets/quality?"+v.Encode(), nil, &out)
	return out, err
}

// ---- consumers ----

// DatasetConsumers is the revision-scoped consumers document. It carries the
// exact impact derivation field shapes and ordering over the shared
// DatasetImpact implementation.
type DatasetConsumers struct {
	SchemaVersion     int                `json:"schemaVersion"`
	Revision          DatasetRevisionRef `json:"revision"`
	AffectedPipelines []ImpactPipeline   `json:"affectedPipelines"`
	AffectedBranches  []string           `json:"affectedBranches"`
	Summary           ImpactSummary      `json:"summary"`
	Warnings          []string           `json:"warnings"`
}

// DatasetConsumersQuery selects the revision and job bound for GET
// /api/v1/datasets/consumers.
type DatasetConsumersQuery struct {
	Repo      string
	Ref       string
	JobsLimit int
}

// DatasetConsumers requests GET /api/v1/datasets/consumers.
func (c *Client) DatasetConsumers(q DatasetConsumersQuery) (DatasetConsumers, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.JobsLimit > 0 {
		v.Set("jobsLimit", strconv.Itoa(q.JobsLimit))
	}
	var out DatasetConsumers
	err := c.do("GET", "/api/v1/datasets/consumers?"+v.Encode(), nil, &out)
	return out, err
}

// ---- history ----

// DatasetHistoryCommit mirrors the bounded commit metadata emitted on the
// history timeline (the same fields as the overview commit header).
type DatasetHistoryCommit = DatasetOverviewCommit

// DatasetHistory is the paginated commit parent-chain document for
// GET /api/v1/datasets/history. Total is explicit JSON null when the chain
// could not be counted within the traversal bounds.
type DatasetHistory struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Repo          string                 `json:"repo"`
	Branch        string                 `json:"branch,omitempty"`
	Head          string                 `json:"head"`
	Commits       []DatasetHistoryCommit `json:"commits"`
	Total         *int                   `json:"total"`
	Limit         int                    `json:"limit"`
	Offset        int                    `json:"offset"`
	HasMore       bool                   `json:"hasMore"`
	Truncated     bool                   `json:"truncated"`
	Gaps          []DatasetGap           `json:"gaps"`
}

// DatasetHistoryQuery selects the revision and page for
// GET /api/v1/datasets/history.
type DatasetHistoryQuery struct {
	Repo   string
	Ref    string
	Limit  int
	Offset int
}

// DatasetHistory requests GET /api/v1/datasets/history.
func (c *Client) DatasetHistory(q DatasetHistoryQuery) (DatasetHistory, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	var out DatasetHistory
	err := c.do("GET", "/api/v1/datasets/history?"+v.Encode(), nil, &out)
	return out, err
}
