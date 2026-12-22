// Package consistency implements the read-only deep semantic consistency
// verifier (ADR 0007). It examines durable state under a single state root
// (a live daemon state directory or an extracted backup archive) as a
// logical node/edge graph without mutating anything.
package consistency

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/execution"
	"sandman/internal/store"
)

// ErrInvalidRequest marks an invalid scope request (bad names, both repo and
// job, etc.). Callers map it to HTTP 400 / usage validation.
var ErrInvalidRequest = errors.New("invalid request")

// ErrNotFound marks a missing scope target (repo or job not present).
var ErrNotFound = errors.New("not found")

// Default deterministic bounds (ADR 0007 §8).
const (
	DefaultMaxNodes        = 1_000_000
	DefaultMaxEdges        = 4_000_000
	DefaultMaxFindings     = 10_000
	DefaultMaxBytesRead    = int64(64 << 20)
	DefaultMaxDurationMs   = int64(60_000)
	DefaultMaxHistoryDepth = 100_000
)

const (
	SeverityViolation = "violation"
	SeverityWarning   = "warning"
	SeverityAllowed   = "allowed"
)

// Options configures one deep check run.
type Options struct {
	StateDir    string
	Repo        string
	Job         string
	VerifyBlobs bool
	Now         func() time.Time
	// Limits is a test seam for deterministic bounds; values are clamped to
	// the documented hard defaults.
	Limits *client.DeepCheckLimits
}

type limits struct {
	maxNodes        int
	maxEdges        int
	maxFindings     int
	maxBytesRead    int64
	maxDurationMs   int64
	maxHistoryDepth int
	verifyBlobs     bool
}

func effectiveLimits(in *client.DeepCheckLimits, verify bool) limits {
	l := limits{
		maxNodes:        DefaultMaxNodes,
		maxEdges:        DefaultMaxEdges,
		maxFindings:     DefaultMaxFindings,
		maxBytesRead:    DefaultMaxBytesRead,
		maxDurationMs:   DefaultMaxDurationMs,
		maxHistoryDepth: DefaultMaxHistoryDepth,
		verifyBlobs:     verify,
	}
	if in == nil {
		return l
	}
	clampInt := func(v, def int) int {
		if v <= 0 {
			return def
		}
		if v < def {
			return v
		}
		return def
	}
	clampI64 := func(v, def int64) int64 {
		if v <= 0 {
			return def
		}
		if v < def {
			return v
		}
		return def
	}
	l.maxNodes = clampInt(in.MaxNodes, DefaultMaxNodes)
	l.maxEdges = clampInt(in.MaxEdges, DefaultMaxEdges)
	l.maxFindings = clampInt(in.MaxFindings, DefaultMaxFindings)
	l.maxBytesRead = clampI64(in.MaxBytesRead, DefaultMaxBytesRead)
	l.maxDurationMs = clampI64(in.MaxDurationMs, DefaultMaxDurationMs)
	l.maxHistoryDepth = clampInt(in.MaxHistoryDepth, DefaultMaxHistoryDepth)
	l.verifyBlobs = verify || in.VerifyBlobs
	return l
}

type bindingRec struct {
	Path   []int  `json:"path,omitempty"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

func (b bindingRec) execBinding() execution.Binding {
	return execution.Binding{Path: b.Path, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit}
}

type fileRefRec struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size,omitempty"`
}

type datumRec struct {
	Hash                    string       `json:"hash"`
	Outcome                 string       `json:"outcome"`
	InputFiles              []fileRefRec `json:"inputFiles,omitempty"`
	Files                   []fileRefRec `json:"files,omitempty"`
	OutputCommit            string       `json:"outputCommit,omitempty"`
	CarriedFromJob          string       `json:"carriedFromJob,omitempty"`
	CarriedFromOutputCommit string       `json:"carriedFromOutputCommit,omitempty"`
}

type opRec struct {
	Path      string `json:"path"`
	SHA       string `json:"sha"`
	Size      uint64 `json:"size"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Delete    bool   `json:"delete,omitempty"`
}

type commitRec struct {
	ID              string   `json:"id"`
	Repo            string   `json:"repo"`
	Branch          string   `json:"branch"`
	ParentID        string   `json:"parentId,omitempty"`
	Finished        bool     `json:"finished"`
	Empty           bool     `json:"empty"`
	ManagedJobID    string   `json:"managedJobId,omitempty"`
	ManagedPipeline string   `json:"managedPipeline,omitempty"`
	Lifecycle       string   `json:"lifecycle,omitempty"`
	LifecycleReason string   `json:"lifecycleReason,omitempty"`
	LifecycleAt     string   `json:"lifecycleAt,omitempty"`
	Ops             []opRec  `json:"ops,omitempty"`
	Files           []opRec  `json:"files,omitempty"`
	Deleted         []string `json:"deleted,omitempty"`
	Provenance      []string `json:"provenance,omitempty"`
	path            string
	selected        bool
}

func (c *commitRec) allOps() []opRec {
	out := make([]opRec, 0, len(c.Ops)+len(c.Files))
	out = append(out, c.Ops...)
	for _, f := range c.Files {
		f.Overwrite = true
		out = append(out, f)
	}
	return out
}

type refRec struct {
	Repo   string
	Branch string
	Commit string
	Empty  bool
	Path   string
}

type tagRec struct {
	Name    string
	Payload string
	Path    string
	Sel     bool
}

type pipelineModel struct {
	Name       string
	Pipeline   client.Pipeline
	State      string
	Stopped    bool
	Version    int
	SpecCommit string
	Path       string
	Selected   bool
}

type pipelineVersionModel struct {
	Name       string
	Version    int
	Pipeline   client.Pipeline
	State      string
	Stopped    bool
	SpecCommit string
	Path       string
	ParseErr   bool
}

type jobModel struct {
	ID                  string
	Pipeline            string
	State               string
	Reason              string
	InputCommits        []string
	InputBindings       []bindingRec
	InputBindingVersion int
	OutputCommit        string
	DispositionID       string
	DispositionHash     string
	Version             int
	SpecCommit          string
	Started             string
	ExecutionStarted    string
	Finished            string
	Delivery            string
	ReplayOf            string
	ReplayMode          string
	ReplayBranch        string
	BackfillID          string
	StatsCommit         string
	DatumResults        map[string]datumRec
	Manifest            *client.ReproducibilityManifest
	Quality             *client.JobQuality
	Path                string
	Selected            bool
}

type dispositionModel struct {
	Rel          string
	CommitID     string
	FileName     string
	Rec          *disposition.Record
	Present      bool
	ParseCode    string
	ParseMessage string
	PathMismatch string
	Selected     bool
}

type qualityModel struct {
	Report   client.QualityReport
	Path     string
	JobIDDir string
	Selected bool
}

type artifactModel struct {
	Manifest client.JobArtifacts
	Path     string
	JobIDDir string
	Selected bool
}

type subOutcome struct {
	State string `json:"state"`
	JobID string `json:"jobId,omitempty"`
}

type deliveryFile struct {
	Key         string
	CommitID    string
	Repo        string
	Branch      string
	State       string
	Subscribers map[string]subOutcome
	HasSubs     bool
	Path        string
	FileKey     string
	Compacted   bool
	Selected    bool
}

type promotionModel struct {
	Rec       client.PromotionRecord
	Path      string
	FileID    string
	Selected  bool
	ParseFail bool
}

type backupStateModel struct {
	SchemaVersion int    `json:"schemaVersion"`
	LastArtifact  string `json:"lastArtifact,omitempty"`
}

type parseErr struct {
	Rel   string
	Msg   string
	Kind  string
	Owner string
}

type checker struct {
	opts        Options
	stateDir    string
	mode        string
	scopeRepo   string
	scopeJob    string
	limits      limits
	now         func() time.Time
	started     time.Time
	verifyBlobs bool

	filesRead       int
	bytesRead       int64
	nodes           map[string]bool
	edges           map[string]bool
	truncated       bool
	complete        bool
	stopped         bool
	boundHit        bool
	boundReason     string
	findingOverflow bool
	findings        []client.DeepFinding
	findingSeen     map[string]bool
	checkReason     map[string]string
	checkSkipped    map[string]string
	foundCodes      map[string]bool

	// discovered state inventory
	repoDirs  map[string]bool
	repoOrder []string

	// selected graph contents
	commits               map[string]map[string]*commitRec // repo -> id -> rec (selected or external)
	refs                  []*refRec
	tags                  []*tagRec
	pipelines             map[string]*pipelineModel // parsed pipeline records (all discovered, Selected flag)
	pipelineExists        map[string]bool
	allPipelines          map[string]*pipelineModel
	versions              map[string]map[int]*pipelineVersionModel
	versionMissing        map[string]map[int]bool
	versionParseFailed    map[string]map[int]bool
	versionLoaded         map[string]bool
	jobLoaded             map[string]bool
	qualityLoaded         map[string]bool
	artifactLoaded        map[string]bool
	deliveryLoaded        map[string]bool
	promotionLoaded       map[string]bool
	selectedPaths         map[string]bool
	selectedJobIDs        map[string]bool
	selectedPipelineNames map[string]bool
	jobs                  map[string]*jobModel
	jobExists             map[string]bool
	allJobs               map[string]*jobModel
	qualities             map[string]*qualityModel
	qualityExists         map[string]bool
	artifacts             map[string]*artifactModel
	artifactExists        map[string]bool
	artifactDirs          []string
	deliveries            map[string]*deliveryFile // canonical rel path -> file
	deliveryByKey         map[string]*deliveryFile // resolved selected (live shadows compacted)
	selectedDeliveryKeys  map[string]bool
	promotions            map[string]*promotionModel // id -> selected/loaded
	allPromotions         []*promotionModel
	tagPayloadCommitRepo  map[string]string // tag name -> resolved repo (for repo scope)
	parseErrs             []parseErr
	backupConfig          *client.BackupScheduleConfig
	backupState           *backupStateModel
	backupStatePresent    bool
	backupConfigErr       string
	backupStateErr        string
	backupConfigPresent   bool
	backupsDirEntries     map[string]bool
	dispositions          map[string]*dispositionModel // rel -> loaded record
	dispositionLoaded     map[string]bool
	dispositionCommitIDs  map[string]bool

	// caches for blob stat/hash
	blobStat        map[string]blobStatResult
	blobHash        map[string]string // "" ok, else mismatch/error marker? use map sha->bool mismatch/err
	blobHashChecked map[string]bool
}

type blobStatResult struct {
	exists bool
	size   int64
}

func newChecker(opts Options) *checker {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	mode := "full"
	scopeRepo, scopeJob := "", ""
	if opts.Repo != "" || opts.Job != "" {
		if opts.Repo != "" && opts.Job != "" {
			mode = "invalid"
		} else if opts.Repo != "" {
			mode = "repo"
			scopeRepo = opts.Repo
		} else {
			mode = "job"
			scopeJob = opts.Job
		}
	}
	c := &checker{
		opts:                  opts,
		stateDir:              opts.StateDir,
		mode:                  mode,
		scopeRepo:             scopeRepo,
		scopeJob:              scopeJob,
		limits:                effectiveLimits(opts.Limits, opts.VerifyBlobs),
		now:                   now,
		started:               now(),
		verifyBlobs:           opts.VerifyBlobs || (opts.Limits != nil && opts.Limits.VerifyBlobs),
		nodes:                 map[string]bool{},
		edges:                 map[string]bool{},
		complete:              true,
		findingSeen:           map[string]bool{},
		checkReason:           map[string]string{},
		checkSkipped:          map[string]string{},
		foundCodes:            map[string]bool{},
		repoDirs:              map[string]bool{},
		commits:               map[string]map[string]*commitRec{},
		pipelines:             map[string]*pipelineModel{},
		pipelineExists:        map[string]bool{},
		allPipelines:          map[string]*pipelineModel{},
		versions:              map[string]map[int]*pipelineVersionModel{},
		versionMissing:        map[string]map[int]bool{},
		versionParseFailed:    map[string]map[int]bool{},
		versionLoaded:         map[string]bool{},
		jobLoaded:             map[string]bool{},
		qualityLoaded:         map[string]bool{},
		artifactLoaded:        map[string]bool{},
		deliveryLoaded:        map[string]bool{},
		promotionLoaded:       map[string]bool{},
		jobs:                  map[string]*jobModel{},
		jobExists:             map[string]bool{},
		allJobs:               map[string]*jobModel{},
		qualities:             map[string]*qualityModel{},
		qualityExists:         map[string]bool{},
		artifacts:             map[string]*artifactModel{},
		artifactExists:        map[string]bool{},
		deliveries:            map[string]*deliveryFile{},
		deliveryByKey:         map[string]*deliveryFile{},
		selectedDeliveryKeys:  map[string]bool{},
		promotions:            map[string]*promotionModel{},
		tagPayloadCommitRepo:  map[string]string{},
		selectedPaths:         map[string]bool{},
		selectedJobIDs:        map[string]bool{},
		selectedPipelineNames: map[string]bool{},
		blobStat:              map[string]blobStatResult{},
		blobHash:              map[string]string{},
		blobHashChecked:       map[string]bool{},
		backupsDirEntries:     map[string]bool{},
		dispositions:          map[string]*dispositionModel{},
		dispositionLoaded:     map[string]bool{},
		dispositionCommitIDs:  map[string]bool{},
	}
	return c
}

// ---- deterministic bounds ----

func (c *checker) elapsedExceeded() bool {
	if c.limits.maxDurationMs <= 0 {
		return false
	}
	return c.now().Sub(c.started) >= time.Duration(c.limits.maxDurationMs)*time.Millisecond
}

func (c *checker) checkDeadline() bool {
	if c.stopped || c.elapsedExceeded() {
		c.hitBound("maxDurationMs")
		return true
	}
	return false
}

func (c *checker) hitBound(reason string) {
	if reason != "" && c.boundReason == "" {
		c.boundReason = reason
	}
	c.boundHit = true
	c.truncated = true
	c.complete = false
	if reason == "maxNodes" || reason == "maxEdges" || reason == "maxBytesRead" || reason == "maxDurationMs" {
		c.stopped = true
	}
}

var errBudget = errors.New("scan budget exceeded")

func (c *checker) addNode(id string) bool {
	if id == "" {
		return false
	}
	if c.nodes[id] {
		return true
	}
	if len(c.nodes) >= c.limits.maxNodes {
		c.hitBound("maxNodes")
		return false
	}
	c.nodes[id] = true
	return true
}

func (c *checker) addEdge(from, typ, to string) bool {
	if from == "" || to == "" {
		return false
	}
	key := from + "\x00" + typ + "\x00" + to
	if c.edges[key] {
		return true
	}
	if len(c.edges) >= c.limits.maxEdges {
		c.hitBound("maxEdges")
		return false
	}
	c.edges[key] = true
	return true
}

// readFile reads one state-relative file, honoring the byte/duration bounds
// and updating the read statistics. Missing files return os.ErrNotExist.
func (c *checker) readFile(rel string) ([]byte, error) {
	if c.checkDeadline() {
		return nil, errBudget
	}
	path := filepath.Join(c.stateDir, filepath.FromSlash(rel))
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c.filesRead++
	remaining := c.limits.maxBytesRead - c.bytesRead
	if remaining < 0 {
		c.hitBound("maxBytesRead")
		return nil, errBudget
	}
	b, err := io.ReadAll(io.LimitReader(f, remaining+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > remaining {
		c.bytesRead += remaining
		c.hitBound("maxBytesRead")
		return nil, errBudget
	}
	c.bytesRead += int64(len(b))
	if c.checkDeadline() {
		return b, errBudget
	}
	return b, nil
}

func (c *checker) consumeStreamBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	if c.bytesRead+n > c.limits.maxBytesRead {
		c.bytesRead = c.limits.maxBytesRead
		c.hitBound("maxBytesRead")
		return errBudget
	}
	c.bytesRead += n
	if c.checkDeadline() {
		return errBudget
	}
	return nil
}

// ---- findings and remediation ----

func remediationFor(code string, severity string) client.DeepCheckRemediation {
	if severity == SeverityAllowed {
		return client.DeepCheckRemediation{Code: "none_allowed", Hint: "No action required: the absence is expected from the named retention or deletion mechanism."}
	}
	codeMap := map[string]client.DeepCheckRemediation{
		"record.parse":                            {Code: "restore_authoritative_record", Hint: "Restore the affected authoritative record from a verified backup; never delete records to silence a finding."},
		"record.schema":                           {Code: "restore_authoritative_record", Hint: "Restore the affected authoritative record from a verified backup or recreate it through supported workflows."},
		"backup.config":                           {Code: "restore_authoritative_record", Hint: "Restore backups/config.json or backups/state.json from backup; corrupt schedule evidence is never silently repaired."},
		"backup.last_artifact_missing":            {Code: "none_allowed", Hint: "Scheduled backup artifacts age out under retention policy; verify an off-host copy if needed."},
		"ref.head_exists":                         {Code: "repair_commit_graph", Hint: "Restore the lost commit record first; inspect open commits/recovery and repair refs only through documented workflows."},
		"ref.head_finished":                       {Code: "repair_commit_graph", Hint: "Finish or rebase the open commit before it can be a branch head; never point a ref at an open commit."},
		"commit.parent_exists":                    {Code: "repair_commit_graph", Hint: "Restore lost commit records before repairing parent links; use documented commit recovery workflows."},
		"commit.parent_finished":                  {Code: "repair_commit_graph", Hint: "Inspect the commit ancestry and open commits; repair chains through documented recovery, never by hand-editing records."},
		"commit.provenance_exists":                {Code: "repair_commit_graph", Hint: "Restore the provenance target or correct the derivation through supported re-execution; do not rewrite history by hand."},
		"commit_id_ambiguous":                     {Code: "repair_commit_graph", Hint: "Resolve the ambiguous commit id by using an explicit repository reference; inspect duplicate commit records."},
		"commit.blob_present":                     {Code: "restore_blob", Hint: "Restore the referenced blob from backup or re-create it through the producing pipeline; never run GC as a fix."},
		"commit.blob_digest":                      {Code: "restore_blob", Hint: "The referenced object content does not match its digest; restore the correct blob from backup."},
		"commit.id_matches_file":                  {Code: "repair_commit_graph", Hint: "Restore the affected commit record from backup; record identity must match its storage location."},
		"tag.payload":                             {Code: "repair_commit_graph", Hint: "Restore the tag payload or re-create the tag with the intended object reference."},
		"commit.unreachable_finished":             {Code: "none_allowed", Hint: "Unreachable finished commits are an observation; review recovery history before any operator action."},
		"blob.store_hygiene":                      {Code: "investigate_state_store", Hint: "Inspect unexpected object-store entries and permissions before cleanup; valid unreferenced blobs are normal GC candidates."},
		"pipeline.spec_exists":                    {Code: "repair_pipeline_spec", Hint: "Restore the pipeline spec commit or re-apply the authoritative project definition through the normal project workflow."},
		"pipeline.spec_missing_legacy":            {Code: "repair_pipeline_spec", Hint: "Legacy pipeline lacks a spec commit; update it through the supported pipeline workflow when convenient."},
		"pipeline.version_current":                {Code: "repair_pipeline_spec", Hint: "Restore the current pipeline version archive from backup or reapply the authoritative definition."},
		"pipeline.version_spec":                   {Code: "repair_pipeline_spec", Hint: "Restore the spec commit referenced by the archived pipeline version."},
		"pipeline.input_repos":                    {Code: "repair_pipeline_spec", Hint: "Restore the missing input repository or fix the pipeline definition through supported workflows."},
		"pipeline.output_repo":                    {Code: "repair_pipeline_spec", Hint: "Pipeline output repository is absent; recreate it through normal pipeline/repo workflows if still expected."},
		"job.pipeline_exists":                     {Code: "repair_job_evidence", Hint: "Restore the pipeline record or confirm explicit deletion; never fabricate job evidence."},
		"job.version_exists":                      {Code: "repair_job_evidence", Hint: "Restore the job's pipeline version archive from backup or reproduce the job under a valid version."},
		"job.version_missing_legacy":              {Code: "repair_job_evidence", Hint: "Legacy job has no version archive; review job lineage with operator intent."},
		"job.spec_exists":                         {Code: "repair_job_evidence", Hint: "Restore the spec commit referenced by the job."},
		"job.spec_missing_legacy":                 {Code: "repair_job_evidence", Hint: "Legacy job has no spec commit; review job lineage with operator intent."},
		"job.input_bindings":                      {Code: "repair_job_evidence", Hint: "Confirm explicit deletion or restore the recorded input commits; never fabricate bindings."},
		"job.bindings_legacy":                     {Code: "repair_job_evidence", Hint: "Legacy v0 job has no explicit bindings; review its recorded input commits."},
		"job.input_commits":                       {Code: "repair_job_evidence", Hint: "Restore the missing input commit records from backup or reproduce the job."},
		"job.output_commit":                       {Code: "repair_job_evidence", Hint: "Confirm explicit commit deletion or restore the output commit from backup / reproduce the job."},
		"job.state_vocabulary":                    {Code: "repair_job_evidence", Hint: "Inspect the job record for corruption; restore from backup if invalid."},
		"job.manifest_present":                    {Code: "repair_job_evidence", Hint: "Terminal job manifest is missing; restore the job record from backup or reproduce the job."},
		"job.manifest_identity":                   {Code: "repair_job_evidence", Hint: "Manifest does not agree with its job record; restore the affected record from backup."},
		"job.manifest_blobs":                      {Code: "restore_blob", Hint: "Restore the missing manifest/datum blob from backup or re-create it through supported reproduction."},
		"job.datum_result_links":                  {Code: "repair_job_evidence", Hint: "Inspect datum result output commitments; restore missing evidence or explicitly account for deletion."},
		"job.replay_link":                         {Code: "repair_job_evidence", Hint: "Inspect the replay lineage; restore the original job record if unexpectedly lost."},
		"job.delivery_link":                       {Code: "reconcile_delivery", Hint: "Inspect delivery state via explain/health and restore missing delivery records from backup if corrupt."},
		"quality.attachment":                      {Code: "repair_job_evidence", Hint: "Restore the quality report or correct the affected evidence through supported workflows."},
		"quality.quarantine":                      {Code: "repair_job_evidence", Hint: "Restore the recorded quarantine commit from backup or confirm explicit deletion."},
		"artifact.manifest":                       {Code: "repair_job_evidence", Hint: "Restore the artifact manifest/blob from backup or re-capture through the producing job."},
		"artifact.orphan":                         {Code: "none_allowed", Hint: "Review orphan artifact directories for cleanup; they are not lineage corruption."},
		"delivery.identity":                       {Code: "reconcile_delivery", Hint: "Inspect delivery records and restore missing/corrupt deliveries from backup."},
		"delivery.state":                          {Code: "reconcile_delivery", Hint: "Let live reconciliation run or restore the delivery record from backup if corrupt."},
		"delivery.target":                         {Code: "reconcile_delivery", Hint: "Inspect the delivery target and live commit state; restore corrupt records from backup."},
		"delivery.commit_open":                    {Code: "reconcile_delivery", Hint: "Publication is in flight; let reconciliation/finish complete and rerun the check."},
		"delivery.subscribers":                    {Code: "reconcile_delivery", Hint: "Inspect delivery subscriber links and restore missing delivery records from backup if corrupt."},
		"promotion.identity":                      {Code: "review_promotion_evidence", Hint: "Inspect with sandman promote inspect; restore the affected promotion record from backup if corrupt."},
		"promotion.lifecycle":                     {Code: "review_promotion_evidence", Hint: "Inspect promotion state and errors; promotion actions remain explicit operator decisions."},
		"promotion.evidence":                      {Code: "review_promotion_evidence", Hint: "Inspect embedded promotion evidence; restore referenced evidence if unexpectedly lost."},
		"promotion.delivery":                      {Code: "review_promotion_evidence", Hint: "Inspect promotion delivery linkage with sandman promote inspect; never auto-replan or auto-rollback."},
		"promotion.rollback":                      {Code: "review_promotion_evidence", Hint: "Inspect the rollback promotion and its target record; rollback decisions remain explicit."},
		"missing_producer_disposition":            {Code: "backfill_producer_disposition", Hint: "Run `sandman dispositions backfill` or restore authoritative dispositions from backup; never delete job records, commits, or dispositions to silence a finding."},
		"producer_disposition_unreadable":         {Code: "restore_authoritative_record", Hint: "Inspect and restore the affected disposition record from a verified backup; readers stay fail-closed and never fabricate evidence."},
		"producer_disposition_schema_unsupported": {Code: "upgrade_binary_or_restore", Hint: "The disposition record was written by a newer schema; use a compatible binary or restore a matching backup. Never downgrade or rewrite it."},
		"producer_disposition_conflict":           {Code: "restore_authoritative_record", Hint: "Resolve the conflicting disposition/job anchors by restoring the correct sealed record from backup; never choose a more permissive value."},
		"producer_disposition_mismatch":           {Code: "restore_authoritative_record", Hint: "The disposition does not match its path, commit lifecycle, or job anchors; inspect with sandman dispositions/promote inspect and restore authoritative evidence."},
		"producer_disposition_unknown":            {Code: "backfill_producer_disposition", Hint: "The disposition is an explicit fail-closed unknown; run bounded backfill after restoring missing producer evidence, or keep it ineligible."},
		"scan_budget_exceeded":                    {Code: "investigate_state_store", Hint: "The scan hit a deterministic bound; use a scoped check (--repo/--job) or review limits. Never ignore complete:false."},
		"findings_truncated":                      {Code: "investigate_state_store", Hint: "Findings exceeded maxFindings; use a scoped check and remediate violations before re-running."},
	}
	if r, ok := codeMap[code]; ok {
		return r
	}
	if strings.HasPrefix(code, "delivery.") {
		return client.DeepCheckRemediation{Code: "reconcile_delivery", Hint: "Inspect delivery records via explain/health and restore corrupt records from backup."}
	}
	if strings.HasPrefix(code, "promotion.") {
		return client.DeepCheckRemediation{Code: "review_promotion_evidence", Hint: "Inspect with sandman promote inspect; restore unexpectedly missing evidence."}
	}
	if strings.HasPrefix(code, "pipeline.") {
		return client.DeepCheckRemediation{Code: "repair_pipeline_spec", Hint: "Restore the pipeline definition/version/spec from backup or reapply through normal workflows."}
	}
	if strings.HasPrefix(code, "quality.") || strings.HasPrefix(code, "artifact.") {
		return client.DeepCheckRemediation{Code: "repair_job_evidence", Hint: "Restore affected job evidence from backup or reproduce the job through supported commands."}
	}
	if strings.HasPrefix(code, "commit.") || strings.HasPrefix(code, "ref.") || strings.HasPrefix(code, "tag.") {
		return client.DeepCheckRemediation{Code: "repair_commit_graph", Hint: "Restore lost commit/tag records first; use documented recovery workflows."}
	}
	return client.DeepCheckRemediation{Code: "restore_authoritative_record", Hint: "Restore the affected authoritative record from a verified backup and rerun deep check."}
}

func (c *checker) finding(code, severity, subject string, related []string, message string, allowedReason string, detail map[string]any) {
	if c.foundCodes == nil {
		c.foundCodes = map[string]bool{}
	}
	c.foundCodes[code] = true
	if c.checkReason[code] == "" {
		c.checkReason[code] = message
	}
	rel := append([]string{}, related...)
	sort.Strings(rel)
	key := code + "\x00" + severity + "\x00" + subject + "\x00" + strings.Join(rel, "\x01") + "\x00" + allowedReason + "\x00" + message
	if c.findingSeen[key] {
		return
	}
	c.findingSeen[key] = true
	if c.limits.maxFindings > 0 && len(c.findings) >= c.limits.maxFindings {
		c.findingOverflow = true
		c.truncated = true
		c.complete = false
		return
	}
	f := client.DeepFinding{
		Code:          code,
		Severity:      severity,
		Subject:       subject,
		Related:       rel,
		Message:       boundedMessage(message),
		Remediation:   remediationFor(code, severity),
		AllowedReason: allowedReason,
	}
	if detail != nil {
		f.Detail = detail
	}
	if f.Related == nil {
		f.Related = []string{}
	}
	c.findings = append(c.findings, f)
}

func boundedMessage(s string) string {
	if len(s) > 512 {
		return s[:509] + "..."
	}
	return s
}

func (c *checker) violation(code, subject string, related []string, message string) {
	c.finding(code, SeverityViolation, subject, related, message, "", nil)
}

func (c *checker) violationDetail(code, subject string, related []string, message string, detail map[string]any) {
	c.finding(code, SeverityViolation, subject, related, message, "", detail)
}

func (c *checker) warning(code, subject string, related []string, message string) {
	c.finding(code, SeverityWarning, subject, related, message, "", nil)
}

func (c *checker) allowed(code, subject string, related []string, message, reason string) {
	c.finding(code, SeverityAllowed, subject, related, message, reason, nil)
}

func (c *checker) appendParseErr(rel, msg, kind, owner string) {
	c.parseErrs = append(c.parseErrs, parseErr{Rel: rel, Msg: msg, Kind: kind, Owner: owner})
}

func parseErrMessage(rel string, err error) string {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return "record is truncated JSON"
	}
	return "record is not valid JSON"
}

// ---- report assembly ----

var canonicalChecks = []string{
	"record.parse", "record.schema", "backup.config", "backup.last_artifact_missing",
	"ref.head_exists", "ref.head_finished",
	"commit.parent_exists", "commit.parent_finished", "commit.provenance_exists", "commit_id_ambiguous",
	"commit.blob_present", "commit.blob_digest", "commit.id_matches_file", "tag.payload",
	"commit.unreachable_finished", "blob.store_hygiene",
	"pipeline.spec_exists", "pipeline.spec_missing_legacy", "pipeline.version_current", "pipeline.version_spec",
	"pipeline.input_repos", "pipeline.output_repo",
	"job.pipeline_exists", "job.version_exists", "job.version_missing_legacy", "job.spec_exists",
	"job.spec_missing_legacy", "job.input_bindings", "job.bindings_legacy", "job.input_commits",
	"job.output_commit", "job.state_vocabulary", "job.manifest_present", "job.manifest_identity",
	"job.manifest_blobs", "job.datum_result_links", "job.replay_link", "job.delivery_link",
	"quality.attachment", "quality.quarantine",
	"artifact.manifest", "artifact.orphan",
	"delivery.identity", "delivery.state", "delivery.target", "delivery.commit_open", "delivery.subscribers",
	"promotion.identity", "promotion.lifecycle", "promotion.evidence", "promotion.delivery", "promotion.rollback",
	"missing_producer_disposition", "producer_disposition_unreadable",
	"producer_disposition_schema_unsupported", "producer_disposition_conflict",
	"producer_disposition_mismatch", "producer_disposition_unknown",
	"scan_budget_exceeded", "findings_truncated",
}

func checkApplicable(mode, id string) (bool, string) {
	if mode == "job" {
		switch id {
		case "ref.head_exists", "ref.head_finished", "commit.unreachable_finished", "blob.store_hygiene",
			"backup.config", "backup.last_artifact_missing", "tag.payload":
			return false, "not applicable in job scope"
		}
	}
	if mode == "repo" {
		switch id {
		case "backup.config", "backup.last_artifact_missing", "blob.store_hygiene":
			return false, "not applicable in repo scope"
		}
	}
	return true, ""
}

func severityRank(s string) int {
	switch s {
	case SeverityViolation:
		return 0
	case SeverityWarning:
		return 1
	default:
		return 2
	}
}

func (c *checker) addBoundFinding(code, message string, detail map[string]any) {
	for _, f := range c.findings {
		if f.Code == code {
			return
		}
	}
	f := client.DeepFinding{
		Code:        code,
		Severity:    SeverityViolation,
		Subject:     "scan",
		Related:     []string{},
		Message:     boundedMessage(message),
		Remediation: remediationFor(code, SeverityViolation),
		Detail:      detail,
	}
	c.foundCodes[code] = true
	c.checkReason[code] = f.Message
	c.findings = append(c.findings, f)
}

func (c *checker) buildReport() client.DeepCheckReport {
	// Ensure bound marker findings exist as violations, even when the
	// finding cap has already been reached.
	if c.boundHit {
		c.addBoundFinding("scan_budget_exceeded",
			fmt.Sprintf("deterministic scan bound reached (%s); scan is incomplete", boundReasonLabel(c.boundReason)),
			map[string]any{"bound": c.boundReason})
		c.truncated = true
		c.complete = false
	}
	if c.findingOverflow {
		c.addBoundFinding("findings_truncated",
			"finding limit reached; additional findings were suppressed",
			map[string]any{"limit": c.limits.maxFindings})
		c.truncated = true
		c.complete = false
	}

	sort.SliceStable(c.findings, func(i, j int) bool {
		a, b := c.findings[i], c.findings[j]
		if ra, rb := severityRank(a.Severity), severityRank(b.Severity); ra != rb {
			return ra < rb
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Subject != b.Subject {
			return a.Subject < b.Subject
		}
		aj, bj := strings.Join(a.Related, "\x00"), strings.Join(b.Related, "\x00")
		if aj != bj {
			return aj < bj
		}
		if a.AllowedReason != b.AllowedReason {
			return a.AllowedReason < b.AllowedReason
		}
		return a.Message < b.Message
	})

	// Enforce maxFindings while guaranteeing bound markers remain present.
	if c.limits.maxFindings > 0 && len(c.findings) > c.limits.maxFindings {
		markerCodes := map[string]bool{"scan_budget_exceeded": true, "findings_truncated": true}
		var markers, rest []client.DeepFinding
		for _, f := range c.findings {
			if markerCodes[f.Code] {
				markers = append(markers, f)
			} else {
				rest = append(rest, f)
			}
		}
		// Prefer the most specific marker when only one slot exists.
		if len(markers) > 1 && c.limits.maxFindings == 1 {
			if c.findingOverflow {
				markers = markers[:1]
				for _, m := range c.findings {
					if m.Code == "findings_truncated" {
						markers[0] = m
					}
				}
			} else {
				markers = markers[:1]
			}
		}
		out := make([]client.DeepFinding, 0, c.limits.maxFindings)
		for _, m := range markers {
			if len(out) < c.limits.maxFindings {
				out = append(out, m)
			}
		}
		for _, f := range rest {
			if len(out) >= c.limits.maxFindings {
				break
			}
			out = append(out, f)
		}
		c.findings = out
		c.truncated = true
		c.complete = false
	}

	if c.findings == nil {
		c.findings = []client.DeepFinding{}
	}

	summary := client.DeepCheckSummary{
		Nodes:      len(c.nodes),
		Edges:      len(c.edges),
		FilesRead:  c.filesRead,
		BytesRead:  c.bytesRead,
		DurationMs: c.now().Sub(c.started).Milliseconds(),
	}
	if summary.DurationMs < 0 {
		summary.DurationMs = 0
	}
	findingsByCode := map[string][]client.DeepFinding{}
	for _, f := range c.findings {
		findingsByCode[f.Code] = append(findingsByCode[f.Code], f)
		switch f.Severity {
		case SeverityViolation:
			summary.Violations++
		case SeverityWarning:
			summary.Warnings++
		case SeverityAllowed:
			summary.Allowed++
		}
	}

	checkIDs := append([]string{}, canonicalChecks...)
	for code := range c.foundCodes {
		found := false
		for _, id := range checkIDs {
			if id == code {
				found = true
				break
			}
		}
		if !found {
			if _, ok := findingsByCode[code]; ok || true {
				checkIDs = append(checkIDs, code)
			}
		}
	}
	sort.Strings(checkIDs)

	checks := make([]client.DeepCheckCheck, 0, len(checkIDs))
	for _, id := range checkIDs {
		applicable, skipReason := checkApplicable(c.mode, id)
		fs := findingsByCode[id]
		entry := client.DeepCheckCheck{ID: id, Findings: len(fs)}
		if !applicable && len(fs) == 0 {
			entry.Status = "skipped"
			entry.Reason = skipReason
			checks = append(checks, entry)
			continue
		}
		hasViolation, hasWarning, hasIncomplete := false, false, false
		for _, f := range fs {
			switch f.Severity {
			case SeverityViolation:
				hasViolation = true
			case SeverityWarning:
				hasWarning = true
			}
			if id == "scan_budget_exceeded" || id == "findings_truncated" {
				hasIncomplete = true
			}
		}
		switch {
		case hasIncomplete:
			entry.Status = "incomplete"
		case hasViolation:
			entry.Status = "violations"
		case hasWarning:
			entry.Status = "warnings"
		default:
			entry.Status = "passed"
		}
		if len(fs) > 0 {
			entry.Reason = fs[0].Message
		} else if r, ok := c.checkReason[id]; ok && r != "" {
			entry.Reason = r
		}
		checks = append(checks, entry)
		if entry.Status == "violations" || entry.Status == "incomplete" {
			summary.ChecksFailed++
		}
	}
	summary.ChecksRun = len(checks)

	status := "passed"
	if summary.Violations > 0 || !c.complete {
		status = "failed"
	}
	report := client.DeepCheckReport{
		SchemaVersion: client.DeepCheckSchemaVersion,
		GeneratedAt:   c.now().UTC().Format(time.RFC3339Nano),
		Mode:          c.mode,
		Status:        status,
		Complete:      c.complete,
		Truncated:     c.truncated,
		Limits: client.DeepCheckLimits{
			MaxNodes:        c.limits.maxNodes,
			MaxEdges:        c.limits.maxEdges,
			MaxFindings:     c.limits.maxFindings,
			MaxBytesRead:    c.limits.maxBytesRead,
			MaxDurationMs:   c.limits.maxDurationMs,
			VerifyBlobs:     c.limits.verifyBlobs,
			MaxHistoryDepth: c.limits.maxHistoryDepth,
		},
		Summary:  summary,
		Checks:   checks,
		Findings: c.findings,
	}
	switch c.mode {
	case "repo":
		report.Scope = client.DeepCheckScope{Repo: c.scopeRepo}
	case "job":
		report.Scope = client.DeepCheckScope{Job: c.scopeJob}
	default:
		report.Scope = client.DeepCheckScope{}
	}
	return report
}

func boundReasonLabel(r string) string {
	if r == "" {
		return "budget"
	}
	return r
}

// keyStatusMatches reports whether a commit request's derived status code
// mapping is available (kept for API mapping helpers).
func httpStatusForErr(err error) int {
	switch {
	case errors.Is(err, ErrInvalidRequest):
		return http.StatusBadRequest
	case errors.Is(err, ErrNotFound) || errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

// APIStatusForError maps an engine error to the HTTP status for the API.
func APIStatusForError(err error) int { return httpStatusForErr(err) }
