package client

import (
	"encoding/json"
	"fmt"
	"net/url"
)

// Transform is the execution description of a pipeline. Image is the
// container image (empty means "alpine"); when Cmd is empty the pipeline
// runs the default entry point (see the package comment). AcceptReturnCode
// declares one non-zero exit code that is treated as success.
// DatumTries retries a failing datum that many times before it is marked
// failed; a value of zero means one attempt. ErrCmd is a secondary
// command run when the primary fails for a datum: if it succeeds the
// datum is recovered, not failed. DatumTimeout and JobTimeout bound a
// datum's and a whole job's execution.
type Transform struct {
	Image              string            `json:"image,omitempty"`
	Cmd                []string          `json:"cmd,omitempty"`
	Stdin              []string          `json:"stdin,omitempty"`
	ErrCmd             []string          `json:"errCmd,omitempty"`
	ErrStdin           []string          `json:"errStdin,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	User               string            `json:"user,omitempty"`
	Workdir            string            `json:"workdir,omitempty"`
	AcceptReturnCode   int               `json:"acceptReturnCode,omitempty"`
	DatumTries         int               `json:"datumTries,omitempty"`
	DatumTimeout       string            `json:"datumTimeout,omitempty"`
	JobTimeout         string            `json:"jobTimeout,omitempty"`
	QueueTimeout       string            `json:"queueTimeout,omitempty"`
	PlacementTimeout   string            `json:"placementTimeout,omitempty"`
	PreparationTimeout string            `json:"preparationTimeout,omitempty"`
	EvaluationTimeout  string            `json:"evaluationTimeout,omitempty"`
	PublicationTimeout string            `json:"publicationTimeout,omitempty"`
	TotalTimeout       string            `json:"totalTimeout,omitempty"`
	// PodSpec is a full execution-environment customization document: a
	// JSON object {"env": {...}, "volumes": {...}, "workdir": ...}
	// applied to every execution participant. PodPatch is a JSON
	// modification list (RFC 6902 operations) applied to the document
	// after the spec. Both are validated as JSON at creation; malformed
	// customization fails pipeline creation.
	PodSpec  string `json:"podSpec,omitempty"`
	PodPatch string `json:"podPatch,omitempty"`
	// Secrets binds named secrets from the system's secret store into
	// every job's environment: a mount's Key is written as a file at
	// MountPath/<key> and/or injected as the EnvVar.
	// Each reference names an existing secret — the binding is explicit.
	Secrets []SecretMount `json:"secrets,omitempty"`
	// ResourceRequests and ResourceLimits declare the execution
	// environment's resources: Memory as a size
	// string ("100M"), CPU as a fractional core count, Disk as a size
	// string. Sandbox deviation: docker expresses a CPU request only as
	// an allocation, and a disk request is recorded but not enforceable
	// on docker's default driver.
	ResourceRequests *ResourceRequests `json:"resourceRequests,omitempty"`
	ResourceLimits   *ResourceLimits   `json:"resourceLimits,omitempty"`
}

// ResourceRequests are the pipeline's requested resources.
type ResourceRequests struct {
	Memory string  `json:"memory,omitempty"`
	CPU    float64 `json:"cpu,omitempty"`
	Disk   string  `json:"disk,omitempty"`
	// GPU is the number of GPUs each datum worker requires (0 = none).
	// GPU work is never "all GPUs by default": the control plane places
	// it on a registered execution host advertising enough free devices
	// and allocates specific device indices per job, so parallel jobs
	// (and parallel datum workers) each get their own device. A pipeline
	// requesting GPUs with no satisfiable host surfaces the outage as
	// the crashed state, exactly like an unsatisfiable placement label.
	GPU int `json:"gpu,omitempty"`
}

// ResourceLimits are the pipeline's hard resource limits.
type ResourceLimits struct {
	Memory string  `json:"memory,omitempty"`
	CPU    float64 `json:"cpu,omitempty"`
}

// Input is a file-scoped input: files of the repo matched by Glob.
// Name aliases the input's environment variable and defaults to the repo
// name; it must be a valid shell identifier and not "out".
// Branch defaults to "master". Cross, when non-empty, makes the input the
// cartesian product of the listed inputs (each member is itself a
// file-scoped input with its own repo, glob, branch, and name); a
// file-scoped Input with Cross set is invalid.
// Trigger is a size-based commit trigger: bytes newly committed
// to the watched branch accumulate, and when the accumulated total
// reaches SizeBytes the pipeline runs on the accumulated data. The input
// reads its dedicated accumulation branch (derived from the pipeline and
// the input's position), not the watched branch.
type Trigger struct {
	SizeBytes int64 `json:"sizeBytes,omitempty"`
	// Branch is the watched branch (default "master").
	Branch string `json:"branch,omitempty"`
}

// GitInput declares an external git repository as a pipeline input: the
// repository at URL is mapped to an auto-created repository named by the
// input's own Name or derived from the URL when the input has no name,
// and a push event for URL on the tracked
// branch commits the pushed revision into that repository and triggers
// the pipeline.
type GitInput struct {
	URL string `json:"url"`
	// Branch is the tracked branch (default "master"): pushes to any
	// other branch are ignored entirely.
	Branch string `json:"branch,omitempty"`
}

type Input struct {
	Name   string  `json:"name,omitempty"`
	Repo   string  `json:"repo,omitempty"`
	Glob   string  `json:"glob,omitempty"`
	Branch string  `json:"branch,omitempty"`
	Cross  []Input `json:"cross,omitempty"`
	// Join, when non-empty, makes the input a join: each member's glob
	// captures a key (JoinOn selects the captured group, e.g. "$1" or
	// "$1$3") and a datum exists for every key present in all members,
	// containing one file per member. Outer marks a member whose
	// unmatched keys still produce datums, each carrying only that
	// member's file — the unmatched members' directories are absent.
	// A file-scoped Input with Join set is invalid.
	Join   []Input `json:"join,omitempty"`
	JoinOn string  `json:"joinOn,omitempty"`
	Outer  bool    `json:"outer,omitempty"`
	// Group, when non-empty, makes the input a group: files across all
	// members are collected by their GroupBy capture value into one datum
	// per key (union, not cross product). A member with JoinOn
	// joins first, then groups the joined pairs.
	Group   []Input `json:"group,omitempty"`
	GroupBy string  `json:"groupBy,omitempty"`
	// Union, when non-empty, makes the input a union: the members'
	// (branches') files are exposed under this input's namespace, and
	// files at the same path from different branches merge by
	// concatenation in branch order — one datum per distinct path.
	// A member may be a plain repo, a cross, or a nested
	// union; the exposed namespace is the member's own Name.
	Union []Input `json:"union,omitempty"`
	// Cron makes the input a scheduled cron input: the
	// schedule is an "@every <duration>" spec, and at each tick the
	// system commits a file named by the tick time (UTC RFC3339) to the
	// input's auto-created repository (named after the pipeline and the
	// input). Overwrite makes each tick's commit replace the previous
	// tick's file instead of accumulating. A cron input needs no repo or
	// glob.
	Cron      string `json:"cron,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	// Git makes the input a git input: the external repository at URL is
	// mapped to an auto-created repository named by the input's own Name
	// or derived from the URL when unnamed;
	// a push event for URL on the tracked branch (Branch, default
	// "master") commits the pushed revision into the mapped repository
	// and triggers the pipeline. A git input needs no repo or glob.
	Git *GitInput `json:"git,omitempty"`
	// Trigger makes the input a size trigger: bytes newly
	// committed to the watched branch accumulate, and every completed
	// threshold unit runs the pipeline on the accumulated data, from the
	// input's dedicated accumulation branch.
	Trigger *Trigger `json:"trigger,omitempty"`
	// Lazy marks the input as materialized on demand rather than eagerly.
	// The flag is part of the pipeline spec and is recorded on every job's
	// input snapshot; sandman materializes the files for execution either
	// way.
	Lazy bool `json:"lazy,omitempty"`
}

// InputBranch is the effective branch of an input side.
func InputBranch(s Input) string {
	if s.Branch == "" {
		return "master"
	}
	return s.Branch
}

// InputSides normalizes an input into its constituent sides: a file-scoped
// input is its own single side; a cross input is its members in
// declaration order.
func InputSides(in *Input) []Input {
	if in == nil {
		return nil
	}
	if len(in.Cross) > 0 {
		return in.Cross
	}
	if len(in.Join) > 0 {
		return in.Join
	}
	if len(in.Group) > 0 {
		return in.Group
	}
	if len(in.Union) > 0 {
		return in.Union
	}
	return []Input{*in}
}

type Parallelism struct {
	Constant    int     `json:"constant,omitempty"`
	Coefficient float64 `json:"coefficient,omitempty"`
}

// ChunkSpec configures how a side's glob matches are grouped into datums:
// either a target number of datums or a target chunk size. It is
// an internal scheduling knob — the output must be identical regardless.
type ChunkSpec struct {
	Number    int `json:"number,omitempty"`
	SizeBytes int `json:"sizeBytes,omitempty"`
}

// WorkerStatus is one worker's live state while its job runs: the datum
// it is processing, when it started, and how many datums are
// queued behind it (bounded by the pipeline's maxQueueSize).
type WorkerStatus struct {
	Worker  int    `json:"worker"`
	Datum   string `json:"datum,omitempty"`
	Started string `json:"started,omitempty"`
	Queue   int    `json:"queue"`
}

type Pipeline struct {
	Name        string       `json:"name"`
	Project     string       `json:"project,omitempty"`
	Description string       `json:"description,omitempty"`
	Transform   *Transform   `json:"transform"`
	Input       *Input       `json:"input"`
	Parallelism *Parallelism `json:"parallelism,omitempty"`
	ChunkSpec   *ChunkSpec   `json:"chunkSpec,omitempty"`
	// MaxQueueSize bounds each worker's queued (not yet started) datums;
	// a value of zero means a queue of one. Autoscaling derives the
	// execution scale from the datum count, capped at the configured
	// parallelism (the cap is never exceeded, and never more workers than
	// datums).
	MaxQueueSize int  `json:"maxQueueSize,omitempty"`
	Autoscaling  bool `json:"autoscaling,omitempty"`
	// Standby pipelines idle in the standby state and activate only when
	// work arrives, returning to standby once it settles.
	Standby bool `json:"standby,omitempty"`
	// OutputBranch names the branch the pipeline writes its output to
	// (default "master"); a downstream pipeline that watches a different
	// branch of the output repo does not run until that branch is pointed
	// at the output commit.
	OutputBranch string `json:"outputBranch,omitempty"`
	// Reprocess is a persisted spec field: every job re-executes all of
	// its datums instead of skipping datums unchanged from a previous
	// successful run (an update that sets it requests full reprocessing).
	// EnableStats persists per-datum statistics: a stats branch on the
	// output repo and inspectable datum records; it is one-way — an
	// update cannot disable it. Update is a request flag (create when
	// absent).
	Update      bool `json:"update,omitempty"`
	Reprocess   bool `json:"reprocess,omitempty"`
	EnableStats bool `json:"enableStats,omitempty"`
	// Placement names the placement label a host must bear for this
	// pipeline's jobs to run. An operator designates execution hosts
	// with placement labels, and a host joins the cluster by registering
	// with the control plane using configuration set at host setup time;
	// the control plane schedules labeled work onto a registered host
	// bearing the label — the pipeline definition never enumerates a
	// host address or identity, and a job completes only once a host
	// bearing the required label is available, its output provably
	// coming from that host's execution. Empty means unconstrained —
	// the control plane's own executor runs the jobs (unplaceable work
	// surfaces as the crashed pipeline state until a host returns).
	Placement string `json:"placement,omitempty"`
	// Framework names an execution framework; sandman supports none, so
	// any non-empty value is rejected at creation naming the framework.
	Framework string `json:"framework,omitempty"`
	// Spout, when set, makes the pipeline a spout: it must not
	// declare an input, its transform runs in the background, and the
	// daemon commits each data-bearing cycle to the output branch.
	Spout *Spout `json:"spout,omitempty"`
	// Service, when set, makes the pipeline a service: instead
	// of settling after processing a revision, one long-running process
	// serves the pipeline's input over HTTP, and new input revisions are
	// served automatically without redeploying. InternalPort is where the
	// user's process listens inside the execution environment;
	// ExternalPort is bound on the control-plane host and proxied to the
	// process wherever it runs: even when the process runs on a remote
	// execution host, the control plane forwards traffic arriving at its
	// external port to the remote worker's internal port, so clients only
	// ever need the control-plane host's address, reachability converges
	// as the worker's process comes up, and the response is the exact
	// served file content from the pipeline's input data. Annotations are
	// preserved on the service record alongside the system's own
	// pipelineName annotation.
	Service *Service `json:"service,omitempty"`
	// Egress, when set, copies the job's finished output to an external
	// destination after the output commit succeeds; a failed egress write
	// fails the job with an egress-related reason even though the output
	// commit itself succeeded.
	Egress *Egress `json:"egress,omitempty"`
	// Quality is the optional output-quality declaration validated by the
	// project parser and evaluated after a job's output is merged. It is
	// stored as the raw JSON block so the daemon can decode it into the
	// project schema without a client -> internal import cycle.
	Quality json.RawMessage `json:"quality,omitempty"`
	// Requires, when set, is an opt-in dispatch precondition: before a job
	// runs, the daemon reads a context pack from a repository commit,
	// evaluates it against one subject record, and refuses to dispatch
	// unless every applicable requirement is satisfied. Omitted means no
	// precondition, exactly as before.
	Requires *ContextRequires `json:"requires,omitempty"`
}

// ContextRequires is a pipeline's opt-in context-pack precondition. Pack is
// the pack repository and branch in repo@branch form; Path is the pack
// directory within that revision (empty means the repository root); Subject
// names the record at <Path>/subjects/<Subject>.json. The pack is read at
// dispatch time from the branch head, so an updated pack applies to the next
// job without a pipeline update.
type ContextRequires struct {
	Pack    string `json:"pack"`
	Path    string `json:"path,omitempty"`
	Subject string `json:"subject"`
}

// SecretMount references one secret's key into the execution
// environment: MountPath mounts the key's value as a file at
// MountPath/<key> (paths must live under /sandman/ — the execution
// namespace); EnvVar injects the key's value as that environment
// variable. At least one of the two must be set.
type SecretMount struct {
	Name      string `json:"name"`
	Key       string `json:"key,omitempty"`
	MountPath string `json:"mountPath,omitempty"`
	EnvVar    string `json:"envVar,omitempty"`
}

// Egress is a pipeline's external output destination. URL names the
// destination; file:// destinations copy the output files
// into the target directory, and any other scheme is refused at egress
// time, failing the job.
type Egress struct {
	URL string `json:"url"`
}

// Service is a service pipeline's declaration.
type Service struct {
	InternalPort int               `json:"internalPort"`
	ExternalPort int               `json:"externalPort"`
	Annotations  map[string]string `json:"annotations,omitempty"`
}

// Spout is a spout pipeline's options: Overwrite replaces the
// committed file content each cycle instead of accumulating it, and
// Marker names a directory whose files are committed to a separate marker
// branch (a name with glob metacharacters is rejected).
type Spout struct {
	Overwrite bool   `json:"overwrite,omitempty"`
	Marker    string `json:"marker,omitempty"`
}

// Pipeline state machine: running, stopped, standby, failure, crashed. Stopped is a persistent flag distinct from the transient state:
// stopping a pipeline sets Stopped and reports state "paused".
// Transform and Input are populated in full inspections; the other fields
// are the current version's state.
type PipelineInfo struct {
	Name         string           `json:"name"`
	State        string           `json:"state"`
	Reason       string           `json:"reason,omitempty"`
	Description  string           `json:"description,omitempty"`
	Stopped      bool             `json:"stopped"`
	Version      int              `json:"version,omitempty"`
	Transform    *Transform       `json:"transform,omitempty"`
	Input        *Input           `json:"input,omitempty"`
	Parallelism  *Parallelism     `json:"parallelism,omitempty"`
	ChunkSpec    *ChunkSpec       `json:"chunkSpec,omitempty"`
	MaxQueueSize int              `json:"maxQueueSize,omitempty"`
	Autoscaling  bool             `json:"autoscaling,omitempty"`
	Standby      bool             `json:"standby,omitempty"`
	OutputBranch string           `json:"outputBranch,omitempty"`
	Reprocess    bool             `json:"reprocess,omitempty"`
	EnableStats  bool             `json:"enableStats,omitempty"`
	Spout        *Spout           `json:"spout,omitempty"`
	Service      *Service         `json:"service,omitempty"`
	Egress       *Egress          `json:"egress,omitempty"`
	Secrets      []SecretMount    `json:"secrets,omitempty"`
	Placement    string           `json:"placement,omitempty"`
	Requires     *ContextRequires `json:"requires,omitempty"`
	Quality      json.RawMessage  `json:"quality,omitempty"`
	// LastQuality is the terminal quality outcome of the pipeline's most
	// recent live quality-evaluated job (passed, failed, quarantined, or
	// quarantine_failed). It is absent for pipelines without quality gates
	// and is never mutated by historical/replay/backfill executions.
	LastQuality *JobQuality `json:"lastQuality,omitempty"`
	// Usage is the cumulative attribution of terminal live jobs for this
	// pipeline (historical/replay/backfill executions are excluded).
	Usage *PipelineUsage `json:"usage,omitempty"`
	// JobCounts maps every job state to the number of that pipeline's
	// jobs currently in that state, derived live from the job records
	// and keyed strictly by state — a successful job increments only the
	// success bucket and never bleeds into any other.
	JobCounts map[string]int `json:"jobCounts,omitempty"`
}

func (c *Client) CreatePipeline(p Pipeline) error {
	return c.do("POST", "/api/v1/pipelines", p, nil)
}

func (c *Client) ListPipelines() ([]PipelineInfo, error) {
	return c.ListPipelinesFiltered(nil, "", false)
}

// ListPipelinesFiltered lists pipelines. history < 0 lists every historical
// version of every pipeline; history >= 1 (or nil) lists only the most
// recent version of each pipeline; name restricts the listing to one
// pipeline (all its versions when history < 0). allowIncomplete includes
// pipelines whose definition is lost, as name-only entries.
func (c *Client) ListPipelinesFiltered(history *int, name string, allowIncomplete bool) ([]PipelineInfo, error) {
	q := url.Values{}
	if history != nil {
		q.Set("history", fmt.Sprintf("%d", *history))
	}
	if name != "" {
		q.Set("name", name)
	}
	if allowIncomplete {
		q.Set("allowIncomplete", "1")
	}
	qs := ""
	if len(q) > 0 {
		qs = "?" + q.Encode()
	}
	var out []PipelineInfo
	return out, c.do("GET", "/api/v1/pipelines"+qs, nil, &out)
}

func (c *Client) InspectPipeline(name string) (PipelineInfo, error) {
	return c.InspectPipelineVersion(name, 0)
}

// InspectPipelineVersion inspects the pipeline at ancestry depth k: 0 is
// the current version, 1 the previous, up to the oldest.
func (c *Client) InspectPipelineVersion(name string, ancestry int) (PipelineInfo, error) {
	var out PipelineInfo
	q := ""
	if ancestry > 0 {
		q = fmt.Sprintf("?ancestry=%d", ancestry)
	}
	return out, c.do("GET", "/api/v1/pipelines/"+url.PathEscape(name)+q, nil, &out)
}

func (c *Client) DeletePipeline(name string, force, keepRepo bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	if keepRepo {
		q.Set("keepRepo", "1")
	}
	qs := ""
	if len(q) > 0 {
		qs = "?" + q.Encode()
	}
	return c.do("DELETE", "/api/v1/pipelines/"+url.PathEscape(name)+qs, nil, nil)
}

func (c *Client) StopPipeline(name string) error {
	return c.do("POST", "/api/v1/pipelines/"+url.PathEscape(name)+"/stop", nil, nil)
}

func (c *Client) StartPipeline(name string) error {
	return c.do("POST", "/api/v1/pipelines/"+url.PathEscape(name)+"/start", nil, nil)
}

// RunPipeline manually triggers a pipeline run. Provenance, when
// non-empty, is the exact set of input revisions the job must process —
// not the branch heads; when empty, the current branch heads are used.
// JobID, when non-empty, targets an existing job whose input pairing is
// re-executed. A run never propagates downstream.
func (c *Client) RunPipeline(name string, provenance []string, jobID string) (Job, error) {
	var out Job
	body := map[string]any{}
	if len(provenance) > 0 {
		body["provenance"] = provenance
	}
	if jobID != "" {
		body["job"] = jobID
	}
	return out, c.do("POST", "/api/v1/pipelines/"+url.PathEscape(name)+"/run", body, &out)
}

// TriggerCron creates an immediate tick on every cron input of the
// pipeline: a commit lands now regardless of the schedule, and
// scheduled ticks keep flowing.
func (c *Client) TriggerCron(name string) error {
	return c.do("POST", "/api/v1/pipelines/"+url.PathEscape(name)+"/trigger", nil, nil)
}

// PushGitEvent delivers a git push event: the daemon
// commits the pushed revision into every mapped repository bound to the
// URL (on the tracked branch) and triggers the consuming pipelines.
// files is the pushed revision's working tree (the external repository's
// content); private marks a repository the system cannot clone (no
// credentials) — the event is accepted but produces no commit and the
// bound pipelines fail with a reason naming the URL.
func (c *Client) PushGitEvent(url, branch, revision string, files map[string]string, private bool) error {
	return c.do("POST", "/api/v1/git/push", map[string]any{
		"url":      url,
		"branch":   branch,
		"revision": revision,
		"files":    files,
		"private":  private,
	}, nil)
}

// PushGitDelta delivers an edit to a git-input mapped repository: files
// holds the complete new content of every path the edit adds or changes,
// deleted the paths it removes — both apply onto the repository's existing
// tree, so unchanged paths are untouched. base is the external revision
// the edit was made against ("" applies blindly onto the head); revision
// is the edit's own external revision identifier. private marks a
// repository the system cannot access (no credentials), mirroring
// PushGitEvent.
func (c *Client) PushGitDelta(url, branch, revision, base string, files map[string]string, deleted []string, private bool) error {
	return c.do("POST", "/api/v1/git/delta", map[string]any{
		"url":      url,
		"branch":   branch,
		"revision": revision,
		"base":     base,
		"files":    files,
		"deleted":  deleted,
		"private":  private,
	}, nil)
}

// GitDeltaResult is the delta receiver's delivery report: applied is false
// when the edit bound no pipeline (URL spelling drift, untracked branch)
// or failed every repository's base check, with reason naming the refusal;
// head is the resulting head commit id when the edit landed. (The wire's
// "ok" field is the delivery-accepted string "true" — this report is about
// whether the edit LANDED, which is "applied".)
type GitDeltaResult struct {
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
	Head    string `json:"head,omitempty"`
}

// PushGitDeltaReport delivers a delta like PushGitDelta and decodes the
// receiver's outcome report, so a caller can learn immediately that its
// edit was not applied instead of discovering a silent no-op later.
func (c *Client) PushGitDeltaReport(url, branch, revision, base string, files map[string]string, deleted []string, private bool) (GitDeltaResult, error) {
	var out GitDeltaResult
	err := c.do("POST", "/api/v1/git/delta", map[string]any{
		"url":      url,
		"branch":   branch,
		"revision": revision,
		"base":     base,
		"files":    files,
		"deleted":  deleted,
		"private":  private,
	}, &out)
	return out, err
}
