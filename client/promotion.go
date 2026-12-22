package client

// Dataset promotion wire contracts (schema version 1). The plan document is
// computed read-only from live control-plane state: a source revision, the
// destination branch's current head, file-level diff/size deltas, pipeline
// provenance, validation outcomes, downstream impact, and delivery preview.
// See docs/adr/0004-dataset-promotion.md and docs/guides/promotion.md.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// PromotionSchemaVersion is the schema version of the promotion plan/record
// JSON documents.
const PromotionSchemaVersion = 1

// Diff file-list bounds shared by the API and CLI. The API accepts a request
// maxDiffFiles in 1..PromotionMaxDiffFiles; the default is
// PromotionDefaultMaxDiffFiles. Counts and byte totals always cover the full
// diff even when the file list is truncated.
const (
	PromotionDefaultMaxDiffFiles = 1000
	PromotionMaxDiffFiles        = 10000
)

// PromotionPlanRequest selects a promotion (or rollback) preview.
type PromotionPlanRequest struct {
	Action           string                    `json:"action,omitempty"`
	Source           string                    `json:"source,omitempty"`
	Destination      string                    `json:"destination"`
	PromotionID      string                    `json:"promotionId,omitempty"`
	ValidationPolicy string                    `json:"validationPolicy,omitempty"`
	DownstreamPolicy string                    `json:"downstreamPolicy,omitempty"`
	AllowEmpty       bool                      `json:"allowEmpty,omitempty"`
	MaxDiffFiles     int                       `json:"maxDiffFiles,omitempty"`
	Override         *PromotionOverrideRequest `json:"override,omitempty"`
}

// PromotionOverrideRequest is the explicit, audited exceptional promotion
// override for recovery. Presence opts in; both actor and reason are required
// and recorded in the promotion plan/audit manifest. Default is off (nil).
type PromotionOverrideRequest struct {
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
}

// PromotionRevision is the resolved source revision snapshot.
type PromotionRevision struct {
	Ref          string `json:"ref"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	OriginBranch string `json:"originBranch"`
	Parent       string `json:"parent,omitempty"`
	Description  string `json:"description,omitempty"`
	CreatedAt    string `json:"createdAt,omitempty"`
	Finished     bool   `json:"finished"`
	Empty        bool   `json:"empty"`
}

// PromotionDestination is the canonical destination branch snapshot.
type PromotionDestination struct {
	Ref         string   `json:"ref"`
	Repo        string   `json:"repo"`
	Branch      string   `json:"branch"`
	OpenCommits []string `json:"openCommits"`
}

// PromotionBlocking explains why apply would refuse the reviewed plan.
type PromotionBlocking struct {
	Code          string   `json:"code"`
	Message       string   `json:"message"`
	CheckIDs      []string `json:"checkIds,omitempty"`
	Reasons       []string `json:"reasons,omitempty"`
	ProducerJobID string   `json:"producerJobId,omitempty"`
}

// PromotionDiffCounts counts changed paths by kind across the full diff.
type PromotionDiffCounts struct {
	Added    int `json:"added"`
	Modified int `json:"modified"`
	Deleted  int `json:"deleted"`
}

// PromotionDiffFile is one path-level change with resolved content hashes,
// byte sizes, and the signed size delta.
type PromotionDiffFile struct {
	Path       string `json:"path"`
	Change     string `json:"change"`
	BaseHash   string `json:"baseHash,omitempty"`
	NewHash    string `json:"newHash,omitempty"`
	BaseSize   uint64 `json:"baseSize"`
	NewSize    uint64 `json:"newSize"`
	DeltaBytes int64  `json:"deltaBytes"`
}

// PromotionDiff is the bounded file diff and exact size summary between the
// destination's current resolved view and the source revision's view.
type PromotionDiff struct {
	BaseRevision string              `json:"baseRevision"`
	HeadRevision string              `json:"headRevision"`
	BaseBytes    uint64              `json:"baseBytes"`
	HeadBytes    uint64              `json:"headBytes"`
	DeltaBytes   int64               `json:"deltaBytes"`
	Counts       PromotionDiffCounts `json:"counts"`
	TotalChanges int                 `json:"totalChanges"`
	Truncated    bool                `json:"truncated"`
	Files        []PromotionDiffFile `json:"files"`
}

// PromotionGap is one piece of provenance evidence that could not be read.
type PromotionGap struct {
	Item     string `json:"item"`
	ID       string `json:"id"`
	Pipeline string `json:"pipeline"`
	Reason   string `json:"reason"`
}

// PromotionInputBinding is a producer job's frozen per-input binding.
type PromotionInputBinding struct {
	Path   []int  `json:"path"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// PromotionDatumCounts summarizes a producer job's datum outcomes.
type PromotionDatumCounts struct {
	Total     int `json:"total"`
	Processed int `json:"processed"`
	Recovered int `json:"recovered"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
}

// PromotionQualityContract is the expected quality contract bound to a
// producer execution/revision identity as projected into promotion plans.
type PromotionQualityContract struct {
	SchemaVersion        int                     `json:"schemaVersion,omitempty"`
	Required             bool                    `json:"required"`
	PolicyHash           string                  `json:"policyHash,omitempty"`
	ReportHash           string                  `json:"reportHash,omitempty"`
	Outcome              string                  `json:"outcome"`
	JobID                string                  `json:"jobId,omitempty"`
	Pipeline             string                  `json:"pipeline,omitempty"`
	PipelineVersion      int                     `json:"pipelineVersion,omitempty"`
	SpecCommit           string                  `json:"specCommit,omitempty"`
	OutputCommit         string                  `json:"outputCommit,omitempty"`
	ExecutionPlanHash    string                  `json:"executionPlanHash,omitempty"`
	ExecutionIdentityKey string                  `json:"executionIdentityKey,omitempty"`
	DatasetContract      *QualityDatasetContract `json:"datasetContract,omitempty"`
}

// QualityContract is the shared wire name for the persisted quality contract.
type QualityContract = PromotionQualityContract

// PromotionProducerJob is the durable evidence for one job that produced the
// source revision. imageDigest is explicit null when unknown.
type PromotionProducerJob struct {
	JobID                string                    `json:"jobId"`
	Pipeline             string                    `json:"pipeline"`
	PipelineVersion      int                       `json:"pipelineVersion"`
	SpecCommit           string                    `json:"specCommit,omitempty"`
	ExecutionPlanHash    string                    `json:"executionPlanHash"`
	ExecutionIdentityKey string                    `json:"executionIdentityKey,omitempty"`
	ManifestID           string                    `json:"manifestId"`
	ManifestAvailable    bool                      `json:"manifestAvailable"`
	State                string                    `json:"state"`
	OutputCommit         string                    `json:"outputCommit"`
	Image                string                    `json:"image,omitempty"`
	ImageDigest          *string                   `json:"imageDigest"`
	InputBindings        []PromotionInputBinding   `json:"inputBindings"`
	InputCommits         []string                  `json:"inputCommits"`
	Finished             string                    `json:"finished,omitempty"`
	Datums               PromotionDatumCounts      `json:"datums"`
	PartialOutput        bool                      `json:"partialOutput"`
	Eligible             bool                      `json:"eligible"`
	BlockingReasons      []string                  `json:"blockingReasons"`
	QualityState         string                    `json:"qualityState,omitempty"`
	QualityContract      *PromotionQualityContract `json:"qualityContract,omitempty"`
	// Revision-assessment decision evidence. assessmentId/assessmentHash
	// identify the immutable persisted record (present only for persisted
	// origin); legacy-derived terminal producers report
	// assessmentOrigin:"legacy_derived". classification and productionEligible
	// mirror the assessment decision even when destination policy or another
	// check independently blocks promotion.
	AssessmentID       string `json:"assessmentId,omitempty"`
	AssessmentHash     string `json:"assessmentHash,omitempty"`
	AssessmentOrigin   string `json:"assessmentOrigin,omitempty"`
	Classification     string `json:"classification,omitempty"`
	ProductionEligible bool   `json:"productionEligible"`
	// Durable producer-disposition evidence. DispositionSource is
	// settlement|backfill|deletion_guard|manual|missing. A missing or
	// unreadable disposition is never projected as eligible.
	DispositionID           string `json:"dispositionId,omitempty"`
	DispositionHash         string `json:"dispositionHash,omitempty"`
	DispositionSource       string `json:"dispositionSource,omitempty"`
	DispositionCompleteness string `json:"dispositionCompleteness,omitempty"`
	DispositionOwnership    string `json:"dispositionOwnership,omitempty"`
	ProducerRecordAvailable bool   `json:"producerRecordAvailable"`
}

// PromotionProvenance describes how the source revision was produced.
type PromotionProvenance struct {
	SourceCommit       string                 `json:"sourceCommit"`
	RecordedProvenance []string               `json:"recordedProvenance"`
	ProducerJobs       []PromotionProducerJob `json:"producerJobs"`
	Complete           bool                   `json:"complete"`
	Unavailable        []PromotionGap         `json:"unavailable"`
}

// PromotionEvidence carries safe evidence references for one validation check.
type PromotionEvidence struct {
	JobID              string `json:"jobId,omitempty"`
	OutputCommit       string `json:"outputCommit,omitempty"`
	ManifestID         string `json:"manifestId,omitempty"`
	CheckID            string `json:"checkId,omitempty"`
	DefinitionHash     string `json:"definitionHash,omitempty"`
	ExitCode           *int   `json:"exitCode,omitempty"`
	State              string `json:"state,omitempty"`
	QualityState       string `json:"qualityState,omitempty"`
	PolicyHash         string `json:"policyHash,omitempty"`
	ReportHash         string `json:"reportHash,omitempty"`
	ExpectedReportHash string `json:"expectedReportHash,omitempty"`
	DispositionID      string `json:"dispositionId,omitempty"`
	DispositionHash    string `json:"dispositionHash,omitempty"`
}

// PromotionCheck is one quality, provenance, or policy validation outcome.
type PromotionCheck struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	Pipeline string            `json:"pipeline,omitempty"`
	Required bool              `json:"required"`
	Status   string            `json:"status"`
	Reason   string            `json:"reason,omitempty"`
	Evidence PromotionEvidence `json:"evidence"`
}

// PromotionValidation aggregates the recorded validation outcomes.
type PromotionValidation struct {
	Policy     string                     `json:"policy"`
	Outcome    string                     `json:"outcome"`
	Revision   string                     `json:"revision"`
	Checks     []PromotionCheck           `json:"checks"`
	Overridden bool                       `json:"overridden"`
	Override   *PromotionOverrideEvidence `json:"override,omitempty"`
}

// PromotionOverrideEvidence is the audited record of an explicit exceptional
// promotion override request. Applied is true only when it permitted a
// blocked validation/eligibility outcome; actor/reason are always recorded.
type PromotionOverrideEvidence struct {
	Actor            string   `json:"actor"`
	Reason           string   `json:"reason"`
	Applied          bool     `json:"applied"`
	OverriddenChecks []string `json:"overriddenChecks,omitempty"`
	// PolicyAllowed records the destination-policy authorization decision for
	// the explicit override; PolicySource names the effective policy source
	// (destination_environment or destination_default). Both are additive audit evidence.
	PolicyAllowed bool   `json:"policyAllowed,omitempty"`
	PolicySource  string `json:"policySource,omitempty"`
}

// PromotionDownstreamEntry is one directly or transitively affected pipeline.
type PromotionDownstreamEntry struct {
	Pipeline      string   `json:"pipeline"`
	Role          string   `json:"role"`
	Hop           int      `json:"hop"`
	Repo          string   `json:"repo"`
	Branch        string   `json:"branch"`
	State         string   `json:"state"`
	Stopped       bool     `json:"stopped"`
	WillTrigger   bool     `json:"willTrigger"`
	Reason        string   `json:"reason,omitempty"`
	InputKeys     []string `json:"inputKeys"`
	EstimatedJobs int      `json:"estimatedJobs"`
	// CurrentOutputRevision is the affected pipeline's current output branch
	// head for rollback plans (empty when no output materialization exists).
	CurrentOutputRevision string `json:"currentOutputRevision,omitempty"`
	// Inconsistent reports that rollback restores the destination branch
	// without recomputing this downstream dataset, whose current output was
	// derived from the revision being removed.
	Inconsistent       bool   `json:"inconsistent,omitempty"`
	InconsistentReason string `json:"inconsistentReason,omitempty"`
	// DownstreamOutcome is the rollback downstream policy outcome for this
	// pipeline: none, recompute, or restore.
	DownstreamOutcome string `json:"downstreamOutcome,omitempty"`
	// RestoreTargetRevision is the prior finished output revision selected by
	// the restore policy (empty unless DownstreamOutcome is restore).
	RestoreTargetRevision string `json:"restoreTargetRevision,omitempty"`
	// RecomputeJobID is the durable job scheduled by an applied recompute
	// policy (empty in plans and for other outcomes).
	RecomputeJobID string `json:"recomputeJobId,omitempty"`
}

// PromotionDownstreamSummary totals the affected pipeline set and estimate.
type PromotionDownstreamSummary struct {
	Direct        int `json:"direct"`
	Downstream    int `json:"downstream"`
	WillTrigger   int `json:"willTrigger"`
	EstimatedJobs int `json:"estimatedJobs"`
	Inconsistent  int `json:"inconsistent,omitempty"`
	Recompute     int `json:"recompute,omitempty"`
	Restore       int `json:"restore,omitempty"`
}

// PromotionDownstreamConsistency is durable per-promotion evidence about a
// downstream dataset's output revision at promotion time. A consistent entry
// records the downstream output revision verified to derive from the
// destination's prior head and not from the promoted source revision; rollback
// restore policy can select that recorded revision instead of guessing from
// branch ancestry.
type PromotionDownstreamConsistency struct {
	Pipeline            string `json:"pipeline"`
	OutputBranch        string `json:"outputBranch"`
	Revision            string `json:"revision,omitempty"`
	DestinationRevision string `json:"destinationRevision,omitempty"`
	Consistent          bool   `json:"consistent"`
	Reason              string `json:"reason,omitempty"`
}

// PromotionDelivery previews the durable delivery action without mutating it.
type PromotionDelivery struct {
	Key           string `json:"key"`
	Existing      bool   `json:"existing"`
	ExistingState string `json:"existingState,omitempty"`
	Notify        bool   `json:"notify"`
	Action        string `json:"action"`
	Reason        string `json:"reason,omitempty"`
}

// PromotionManagedCommitDiagnostics is the destination-repository-scoped,
// non-destructive summary of job-managed output commit lifecycles surfaced
// in promotion plans.
type PromotionManagedCommitDiagnostics struct {
	Total     int `json:"total"`
	Open      int `json:"open"`
	Abandoned int `json:"abandoned"`
	Retained  int `json:"retained"`
	Discarded int `json:"discarded"`
}

// PromotionPlan is the deterministic, read-only promotion plan document.
type PromotionPlan struct {
	SchemaVersion           int                                `json:"schemaVersion"`
	DryRun                  bool                               `json:"dryRun"`
	Action                  string                             `json:"action"`
	PlanHash                string                             `json:"planHash"`
	ValidationPolicy        string                             `json:"validationPolicy"`
	DownstreamPolicy        string                             `json:"downstreamPolicy,omitempty"`
	AllowEmpty              bool                               `json:"allowEmpty"`
	Source                  PromotionRevision                  `json:"source"`
	Destination             PromotionDestination               `json:"destination"`
	ExpectedDestinationHead string                             `json:"expectedDestinationHead"`
	ResultRevision          string                             `json:"resultRevision"`
	RollbackRevision        *string                            `json:"rollbackRevision"`
	RollbackOf              string                             `json:"rollbackOf,omitempty"`
	NoChanges               bool                               `json:"noChanges"`
	Applyable               bool                               `json:"applyable"`
	Blocking                []PromotionBlocking                `json:"blocking"`
	Warnings                []string                           `json:"warnings"`
	Diff                    PromotionDiff                      `json:"diff"`
	Provenance              PromotionProvenance                `json:"provenance"`
	Validation              PromotionValidation                `json:"validation"`
	Downstream              []PromotionDownstreamEntry         `json:"downstream"`
	DownstreamSummary       PromotionDownstreamSummary         `json:"downstreamSummary"`
	DownstreamConsistency   []PromotionDownstreamConsistency   `json:"downstreamConsistency,omitempty"`
	ManagedCommits          *PromotionManagedCommitDiagnostics `json:"managedCommits,omitempty"`
	Delivery                PromotionDelivery                  `json:"delivery"`
	ProtectedBranch         bool                               `json:"protectedBranch,omitempty"`
	Approval                *PromotionPlanApproval             `json:"approval,omitempty"`
}

// PromotionError is a structured promotion API refusal. It unwraps to the
// underlying *Error carrying the HTTP status and message, so existing
// errors.As(err, *Error) classification keeps working.
type PromotionError struct {
	Status                  int                 `json:"-"`
	Code                    string              `json:"code"`
	Message                 string              `json:"message"`
	Reason                  string              `json:"reason,omitempty"`
	PromotionID             string              `json:"promotionId,omitempty"`
	IdempotencyKey          string              `json:"idempotencyKey,omitempty"`
	ExpectedDestinationHead string              `json:"expectedDestinationHead,omitempty"`
	CurrentDestinationHead  string              `json:"currentDestinationHead,omitempty"`
	Replayed                bool                `json:"replayed,omitempty"`
	Blocking                []PromotionBlocking `json:"blocking,omitempty"`
	Details                 []PromotionGap      `json:"details,omitempty"`
	underlying              error
}

func (e *PromotionError) Error() string {
	if e == nil {
		return "promotion request failed"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "promotion request failed"
}

// Unwrap exposes the generic API error (or *ConflictError for 409) so
// status-based classification and errors.As(*Error) keep working.
func (e *PromotionError) Unwrap() error {
	if e == nil {
		return nil
	}
	if e.underlying != nil {
		return e.underlying
	}
	return &Error{Status: e.Status, Message: e.Error()}
}

// promotionErrorFromResponse decodes a non-2xx promotion response, preserving
// the stable promotion fields and the underlying HTTP status.
func promotionErrorFromResponse(status int, body []byte) error {
	var payload struct {
		Error                   string              `json:"error"`
		Code                    string              `json:"code"`
		Reason                  string              `json:"reason"`
		PromotionID             string              `json:"promotionId"`
		IdempotencyKey          string              `json:"idempotencyKey"`
		ExpectedDestinationHead string              `json:"expectedDestinationHead"`
		CurrentDestinationHead  string              `json:"currentDestinationHead"`
		Replayed                bool                `json:"replayed"`
		Blocking                []PromotionBlocking `json:"blocking"`
		Details                 []PromotionGap      `json:"details"`
	}
	msg := ""
	if json.Unmarshal(body, &payload) == nil {
		msg = payload.Error
		if msg == "" {
			msg = payload.Code
		}
		if msg != "" || payload.Code != "" {
			if msg == "" {
				msg = http.StatusText(status)
			}
			base := &Error{Status: status, Message: msg}
			var underlying error = base
			if status == http.StatusConflict {
				underlying = &ConflictError{
					Status:   status,
					Message:  msg,
					Expected: payload.ExpectedDestinationHead,
					Actual:   payload.CurrentDestinationHead,
					api:      base,
				}
			}
			return &PromotionError{
				Status:                  status,
				Code:                    payload.Code,
				Message:                 msg,
				Reason:                  payload.Reason,
				PromotionID:             payload.PromotionID,
				IdempotencyKey:          payload.IdempotencyKey,
				ExpectedDestinationHead: payload.ExpectedDestinationHead,
				CurrentDestinationHead:  payload.CurrentDestinationHead,
				Replayed:                payload.Replayed,
				Blocking:                payload.Blocking,
				Details:                 payload.Details,
				underlying:              underlying,
			}
		}
	}
	msg = strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	base := &Error{Status: status, Message: msg}
	return &PromotionError{Status: status, Message: msg, underlying: base}
}

// promotionDo is the promotion-request transport: like do, but non-2xx
// responses decode the full promotion error payload into *PromotionError.
func (c *Client) promotionDo(method, p string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+p, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.setAuth(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return promotionErrorFromResponse(resp.StatusCode, b)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decode promotion response: %w", err)
		}
		return nil
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

// PromotePlan calls POST /api/v1/promotions/plan: a deterministic, read-only
// preview of promoting source onto the destination branch.
func (c *Client) PromotePlan(req PromotionPlanRequest) (PromotionPlan, error) {
	var out PromotionPlan
	err := c.promotionDo("POST", "/api/v1/promotions/plan", req, &out)
	return out, err
}

// ApplyPromotionWithOverride calls POST /api/v1/promotions with an explicit
// audited exceptional override request alongside the standard apply request.
// It exists so callers can opt in without mutating the base apply contract.
func (c *Client) ApplyPromotionWithOverride(req PromotionApplyRequest, override *PromotionOverrideRequest) (PromotionRecord, error) {
	var out PromotionRecord
	if override != nil {
		req.Override = override
	}
	err := c.promotionDo("POST", "/api/v1/promotions", req, &out)
	return out, err
}
