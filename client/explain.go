package client

import "net/url"

// Explain* are the stable wire models for `sandman explain`. The server
// computes them from bounded reads (no full commit/job history scans) and
// the CLI prints the same structured fields in human and --json modes.

type ExplainPipeline struct {
	Name                  string                 `json:"name"`
	State                 string                 `json:"state"`
	Reason                string                 `json:"reason"`
	Stopped               bool                   `json:"stopped"`
	Version               int                    `json:"version"`
	VersionRef            string                 `json:"versionRef"`
	SpecCommit            string                 `json:"specCommit"`
	LastSuccessAt         string                 `json:"lastSuccessAt"`
	Ready                 bool                   `json:"ready"`
	Inputs                []ExplainPipelineInput `json:"inputs"`
	Placement             ExplainPlacement       `json:"placement"`
	Workers               []ExplainWorkerEval    `json:"workers"`
	EligibleWorkers       []string               `json:"eligibleWorkers"`
	AvailableWorkers      []string               `json:"availableWorkers"`
	QueuedJobs            []ExplainQueuedJob     `json:"queuedJobs"`
	RunningJobs           []ExplainQueuedJob     `json:"runningJobs"`
	OldestQueueAgeSeconds float64                `json:"oldestQueueAgeSeconds"`
	WaitingReasons        []string               `json:"waitingReasons"`
	ScanTruncated         bool                   `json:"scanTruncated"`
}

type ExplainPipelineInput struct {
	Key            string `json:"key"`
	Name           string `json:"name"`
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	Path           []int  `json:"path"`
	Ready          bool   `json:"ready"`
	Status         string `json:"status"`
	HeadCommit     string `json:"headCommit"`
	LatestCommit   string `json:"latestCommit"`
	LatestFinished bool   `json:"latestFinished"`
	Detail         string `json:"detail,omitempty"`
}

type ExplainPlacement struct {
	Label         string  `json:"label"`
	CPURequest    float64 `json:"cpuRequest"`
	CPULimit      float64 `json:"cpuLimit"`
	MemoryRequest string  `json:"memoryRequest"`
	MemoryLimit   string  `json:"memoryLimit"`
	GPUPerDatum   int     `json:"gpuPerDatum"`
	GPURequest    int     `json:"gpuRequest"`
	Parallelism   int     `json:"parallelism"`
}

type ExplainWorkerEval struct {
	Name           string   `json:"name"`
	State          string   `json:"state"`
	Labels         []string `json:"labels"`
	AdvertisedGPUs int      `json:"advertisedGpus"`
	FreeGPUs       int      `json:"freeGpus"`
	Eligible       bool     `json:"eligible"`
	Available      bool     `json:"available"`
	Reason         string   `json:"reason"`
	Heartbeat      string   `json:"heartbeat"`
	Disabled       bool     `json:"disabled,omitempty"`
	Drained        bool     `json:"drained,omitempty"`
}

type ExplainQueuedJob struct {
	ID              string   `json:"id"`
	Pipeline        string   `json:"pipeline"`
	State           string   `json:"state"`
	Started         string   `json:"started"`
	QueueAgeSeconds float64  `json:"queueAgeSeconds"`
	InputCommits    []string `json:"inputCommits"`
	Blockers        []string `json:"blockers"`
}

type ExplainJob struct {
	ID                  string                `json:"id"`
	Pipeline            string                `json:"pipeline"`
	PipelineVersion     int                   `json:"pipelineVersion"`
	PipelineVersionRef  string                `json:"pipelineVersionRef"`
	State               string                `json:"state"`
	Outcome             string                `json:"outcome"`
	Reason              string                `json:"reason"`
	Assessment          *AssessmentSummary    `json:"assessment,omitempty"`
	Disposition         *DispositionSummary   `json:"disposition,omitempty"`
	Recovery            *RecoverySummary      `json:"recovery,omitempty"`
	Image               string                `json:"image"`
	ImageDigest         *string               `json:"imageDigest"`
	Worker              string                `json:"worker"`
	WorkerKnown         bool                  `json:"workerKnown"`
	GPUs                []int                 `json:"gpus"`
	Started             string                `json:"started"`
	ExecutionStarted    string                `json:"executionStarted"`
	Finished            string                `json:"finished"`
	Phases              *JobPhases            `json:"phases,omitempty"`
	QueueAgeSeconds     float64               `json:"queueAgeSeconds"`
	RunDurationSeconds  float64               `json:"runDurationSeconds"`
	InputBindingVersion int                   `json:"inputBindingVersion"`
	InputBindings       []ExplainInputBinding `json:"inputBindings"`
	InputCommits        []string              `json:"inputCommits"`
	OutputCommit        string                `json:"outputCommit"`
	StatsCommit         string                `json:"statsCommit"`
	Manual              bool                  `json:"manual"`
	Terminal            bool                  `json:"terminal"`
	Blockers            []string              `json:"blockers"`
	Dependencies        []ExplainDependency   `json:"dependencies"`
	Attempts            ExplainAttempts       `json:"attempts"`
	// DatumResults exposes the job's immutable per-datum output refs
	// (path, blob hash, size, owning output commit, identity, carried
	// provenance) for audit/explain. Sorted by datum id.
	DatumResults []ManifestDatumResult `json:"datumResults"`
	// ExecutionPlan is the redacted intended-work plan; ExecutionPlanHash
	// is its content identity. PlanComparison reconciles the plan with the
	// job's manifest evidence when both exist (legacy records omit plan
	// and comparison fields).
	ExecutionPlanHash string                `json:"executionPlanHash,omitempty"`
	ExecutionPlan     *ExecutionPlanSummary `json:"executionPlan,omitempty"`
	PlanComparison    *PlanComparison       `json:"planComparison,omitempty"`
	// PlacementDecision is the placement-policy-v1 snapshot persisted when
	// the job was dispatched (absent on legacy/pre-dispatch records).
	PlacementDecision *PlacementDecision `json:"placementDecision,omitempty"`
	Progress          *JobProgress       `json:"progress"`
	Logs              ExplainLogTail     `json:"logs"`
	Links             ExplainJobLinks    `json:"links"`
	// Incremental explains reused versus executed work from durable
	// execution evidence (additive; never fabricated).
	Incremental *JobIncremental `json:"incremental,omitempty"`
}

type ExplainInputBinding struct {
	Path         []int  `json:"path"`
	Key          string `json:"key"`
	Name         string `json:"name"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	CommitReady  bool   `json:"commitReady"`
	CommitReason string `json:"commitReason,omitempty"`
}

type ExplainDependency struct {
	Key         string `json:"key"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Commit      string `json:"commit"`
	State       string `json:"state"`
	Blocker     string `json:"blocker,omitempty"`
	ProducerJob string `json:"producerJob,omitempty"`
}

type ExplainAttempts struct {
	DatumCount            int                  `json:"datumCount"`
	Succeeded             int                  `json:"succeeded"`
	Recovered             int                  `json:"recovered"`
	Failed                int                  `json:"failed"`
	Skipped               int                  `json:"skipped"`
	Retried               int                  `json:"retried"`
	MaxTries              int                  `json:"maxTries"`
	FailedDatums          []ExplainFailedDatum `json:"failedDatums"`
	FailedDatumsTruncated bool                 `json:"failedDatumsTruncated"`
}

type ExplainFailedDatum struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Tries   int    `json:"tries"`
	Reason  string `json:"reason"`
}

type ExplainLogTail struct {
	Lines     []string `json:"lines"`
	LineCount int      `json:"lineCount"`
	ByteCount int      `json:"byteCount"`
	FileBytes int64    `json:"fileBytes"`
	Truncated bool     `json:"truncated"`
	MaxLines  int      `json:"maxLines"`
	MaxBytes  int      `json:"maxBytes"`
}

type ExplainJobLinks struct {
	Pipeline        string   `json:"pipeline"`
	PipelineVersion string   `json:"pipelineVersion"`
	InputCommits    []string `json:"inputCommits"`
	OutputCommit    string   `json:"outputCommit"`
}

type ExplainCommit struct {
	ID                      string                 `json:"id"`
	Repo                    string                 `json:"repo"`
	Branch                  string                 `json:"branch"`
	Branches                []string               `json:"branches"`
	Parent                  string                 `json:"parent"`
	ParentExists            bool                   `json:"parentExists"`
	Description             string                 `json:"description"`
	CreatedAt               string                 `json:"createdAt"`
	AgeSeconds              float64                `json:"ageSeconds"`
	Open                    bool                   `json:"open"`
	Finished                bool                   `json:"finished"`
	Empty                   bool                   `json:"empty"`
	Assessment              *AssessmentSummary     `json:"assessment,omitempty"`
	Disposition             *DispositionSummary    `json:"disposition,omitempty"`
	Changes                 ExplainCommitChanges   `json:"changes"`
	Publication             ExplainPublication     `json:"publication"`
	Deliveries              []ExplainDelivery      `json:"deliveries"`
	DownstreamJobs          []ExplainDownstreamJob `json:"downstreamJobs"`
	DownstreamJobCount      int                    `json:"downstreamJobCount"`
	DownstreamJobsTruncated bool                   `json:"downstreamJobsTruncated"`
	ProducerJob             string                 `json:"producerJob"`
	Provenance              []string               `json:"provenance"`
	ProvenanceCount         int                    `json:"provenanceCount"`
	ProvenanceTruncated     bool                   `json:"provenanceTruncated"`
	Orphaned                bool                   `json:"orphaned"`
	Stale                   bool                   `json:"stale"`
	StaleReasons            []string               `json:"staleReasons"`
	Warnings                []string               `json:"warnings"`
	ScanTruncated           bool                   `json:"scanTruncated"`
}

type ExplainCommitChanges struct {
	Total     int                 `json:"total"`
	Added     int                 `json:"added"`
	Modified  int                 `json:"modified"`
	Deleted   int                 `json:"deleted"`
	Truncated bool                `json:"truncated"`
	Files     []ExplainFileChange `json:"files"`
}

type ExplainFileChange struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	Size   uint64 `json:"size"`
}

type ExplainPublication struct {
	Status             string   `json:"status"`
	Pending            bool     `json:"pending"`
	Stuck              bool     `json:"stuck"`
	SubscriberFailures []string `json:"subscriberFailures"`
}

type ExplainDelivery struct {
	Key         string              `json:"key"`
	Branch      string              `json:"branch"`
	State       string              `json:"state"`
	Notify      bool                `json:"notify"`
	CreatedAt   string              `json:"createdAt"`
	FinishedAt  string              `json:"finishedAt"`
	Pending     bool                `json:"pending"`
	Stuck       bool                `json:"stuck"`
	Subscribers []ExplainSubscriber `json:"subscribers"`
}

type ExplainSubscriber struct {
	Pipeline      string `json:"pipeline"`
	State         string `json:"state"`
	Attempts      int    `json:"attempts"`
	JobID         string `json:"jobId"`
	LastError     string `json:"lastError"`
	Reason        string `json:"reason"`
	UpdatedAt     string `json:"updatedAt"`
	NextAttemptAt string `json:"nextAttemptAt"`
}

type ExplainDownstreamJob struct {
	ID           string `json:"id"`
	Pipeline     string `json:"pipeline"`
	State        string `json:"state"`
	Started      string `json:"started"`
	Finished     string `json:"finished"`
	OutputCommit string `json:"outputCommit"`
	Reason       string `json:"reason"`
}

type ExplainWorker struct {
	Name                string                   `json:"name"`
	Found               bool                     `json:"found"`
	State               string                   `json:"state"`
	Disabled            bool                     `json:"disabled,omitempty"`
	Drained             bool                     `json:"drained,omitempty"`
	Address             string                   `json:"address"`
	Heartbeat           string                   `json:"heartbeat"`
	HeartbeatAgeSeconds float64                  `json:"heartbeatAgeSeconds"`
	Version             string                   `json:"version"`
	DockerVersion       string                   `json:"dockerVersion"`
	Labels              []string                 `json:"labels"`
	Capacity            ExplainWorkerCapacity    `json:"capacity"`
	RunningJobs         []ExplainWorkerJob       `json:"runningJobs"`
	QueuedJobs          []ExplainWorkerQueuedJob `json:"queuedJobs"`
	QueuedJobsTruncated bool                     `json:"queuedJobsTruncated"`
	RecentFailures      []ExplainWorkerFailure   `json:"recentFailures"`
	FailuresTruncated   bool                     `json:"failuresTruncated"`
	WaitingReasons      []string                 `json:"waitingReasons"`
	ScanTruncated       bool                     `json:"scanTruncated"`
}

type ExplainWorkerCapacity struct {
	GPUs         int                `json:"gpus"`
	FreeGPUs     int                `json:"freeGpus"`
	GPUMemoryMiB int64              `json:"gpuMemoryMiB"`
	GPUDevices   []ExplainGPUDevice `json:"gpuDevices"`
}

type ExplainGPUDevice struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	MemoryMiB int64  `json:"memoryMiB"`
	Busy      bool   `json:"busy"`
}

type ExplainWorkerJob struct {
	ID              string  `json:"id"`
	Pipeline        string  `json:"pipeline"`
	State           string  `json:"state"`
	Started         string  `json:"started"`
	QueueAgeSeconds float64 `json:"queueAgeSeconds"`
	GPUs            []int   `json:"gpus"`
}

type ExplainWorkerQueuedJob struct {
	ID              string   `json:"id"`
	Pipeline        string   `json:"pipeline"`
	Started         string   `json:"started"`
	QueueAgeSeconds float64  `json:"queueAgeSeconds"`
	Placement       string   `json:"placement"`
	GPURequest      int      `json:"gpuRequest"`
	Schedulable     bool     `json:"schedulable"`
	Reasons         []string `json:"reasons"`
}

type ExplainWorkerFailure struct {
	JobID        string `json:"jobId"`
	Pipeline     string `json:"pipeline"`
	Finished     string `json:"finished"`
	Reason       string `json:"reason"`
	OutputCommit string `json:"outputCommit"`
}

func (c *Client) ExplainPipeline(name string) (ExplainPipeline, error) {
	var out ExplainPipeline
	return out, c.do("GET", "/api/v1/explain/pipeline/"+url.PathEscape(name), nil, &out)
}

func (c *Client) ExplainJob(id string) (ExplainJob, error) {
	var out ExplainJob
	return out, c.do("GET", "/api/v1/explain/job/"+url.PathEscape(id), nil, &out)
}

func (c *Client) ExplainCommit(id string) (ExplainCommit, error) {
	var out ExplainCommit
	return out, c.do("GET", "/api/v1/explain/commit/"+url.PathEscape(id), nil, &out)
}

func (c *Client) ExplainWorker(name string) (ExplainWorker, error) {
	var out ExplainWorker
	return out, c.do("GET", "/api/v1/explain/worker/"+url.PathEscape(name), nil, &out)
}
