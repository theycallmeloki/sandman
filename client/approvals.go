package client

// Multi-stage promotion approval and risk-gate wire contracts (schema
// version 1) plus client methods. See docs/architecture/deployment-approvals-and-risk-gates.md.
// Approval records are durable authorization evidence bound to one frozen
// plan snapshot; they are additive to the promotion contract and never weaken
// CAS, validation, override, or rollback evidence rules.

import (
	"net/url"
	"strconv"
)

// ApprovalSchemaVersion versions approval request/decision documents.
const ApprovalSchemaVersion = 1

// Approval lifecycle states.
const (
	ApprovalStatusPending     = "pending"
	ApprovalStatusApproved    = "approved"
	ApprovalStatusConsumed    = "consumed"
	ApprovalStatusRejected    = "rejected"
	ApprovalStatusCancelled   = "cancelled"
	ApprovalStatusExpired     = "expired"
	ApprovalStatusInvalidated = "invalidated"
	ApprovalStatusRevoked     = "revoked"
)

// Approval stage states.
const (
	ApprovalStageWaiting     = "waiting"
	ApprovalStageActive      = "active"
	ApprovalStageApproved    = "approved"
	ApprovalStageRejected    = "rejected"
	ApprovalStageExpired     = "expired"
	ApprovalStageCancelled   = "cancelled"
	ApprovalStageInvalidated = "invalidated"
	ApprovalStageRevoked     = "revoked"
)

// Approval decision values.
const (
	ApprovalDecisionApprove = "approve"
	ApprovalDecisionReject  = "reject"
)

// WorkspaceApprovalStage declares one ordered approval checkpoint under
// environments.<env>.policies.promotion.approvalStages.
type WorkspaceApprovalStage struct {
	ID                    string                     `json:"id"`
	RequiredApprovals     int                        `json:"requiredApprovals"`
	Approvers             WorkspaceApprovalApprovers `json:"approvers"`
	DistinctFromRequester *bool                      `json:"distinctFromRequester,omitempty"`
	DistinctAcrossStages  *bool                      `json:"distinctAcrossStages,omitempty"`
	ExpiresAfter          string                     `json:"expiresAfter,omitempty"`
}

// WorkspaceApprovalApprovers is the closed approver selector. At least one
// listed permission or role must match the authenticated principal; the base
// approve permission is always required.
type WorkspaceApprovalApprovers struct {
	Permissions []string `json:"permissions,omitempty"`
	Roles       []string `json:"roles,omitempty"`
}

// WorkspaceRiskGate declares one deterministic criterion over existing plan
// evidence. Action is block, require-stage, or advisory.
type WorkspaceRiskGate struct {
	ID     string                `json:"id"`
	Action string                `json:"action"`
	Stage  string                `json:"stage,omitempty"`
	When   WorkspaceRiskCriteria `json:"when"`
}

// WorkspaceRiskCriteria is a bounded declarative match: any listed condition
// matches OR all listed conditions match; when both are set both groups must
// match. Each condition is an AND of its specified fields.
type WorkspaceRiskCriteria struct {
	Any []WorkspaceRiskCondition `json:"any,omitempty"`
	All []WorkspaceRiskCondition `json:"all,omitempty"`
}

// WorkspaceRiskCondition is one closed set of evidence predicates. Absent
// fields do not participate; unavailable evidence fails closed.
type WorkspaceRiskCondition struct {
	ActionIn                      []string `json:"actionIn,omitempty"`
	DownstreamPolicyIn            []string `json:"downstreamPolicyIn,omitempty"`
	TotalChangesAtLeast           *int     `json:"totalChangesAtLeast,omitempty"`
	DeltaBytesAtLeast             *int64   `json:"deltaBytesAtLeast,omitempty"`
	ValidationOverridden          *bool    `json:"validationOverridden,omitempty"`
	ProvenanceIncomplete          *bool    `json:"provenanceIncomplete,omitempty"`
	ValidationOutcomeIn           []string `json:"validationOutcomeIn,omitempty"`
	OverridePresent               *bool    `json:"overridePresent,omitempty"`
	ProtectedBranch               *bool    `json:"protectedBranch,omitempty"`
	NoChanges                     *bool    `json:"noChanges,omitempty"`
	DownstreamInconsistentAtLeast *int     `json:"downstreamInconsistentAtLeast,omitempty"`
	DownstreamWillTriggerAtLeast  *int     `json:"downstreamWillTriggerAtLeast,omitempty"`
	ProducerIneligible            *bool    `json:"producerIneligible,omitempty"`
	PartialOutput                 *bool    `json:"partialOutput,omitempty"`
}

// ApprovalRiskFinding records one evaluated risk gate. Outcome is matched,
// not_matched, unavailable, or error; unavailable/error findings fail closed.
type ApprovalRiskFinding struct {
	GateID  string `json:"gateId"`
	Action  string `json:"action"`
	Stage   string `json:"stage,omitempty"`
	Outcome string `json:"outcome"`
	Message string `json:"message,omitempty"`
}

// ApprovalStageRequirement is the frozen requirement set for one plan.
type ApprovalStageRequirement struct {
	ID                    string                     `json:"id"`
	RequiredApprovals     int                        `json:"requiredApprovals"`
	Approvers             WorkspaceApprovalApprovers `json:"approvers"`
	DistinctFromRequester bool                       `json:"distinctFromRequester"`
	DistinctAcrossStages  bool                       `json:"distinctAcrossStages"`
	ExpiresAfter          string                     `json:"expiresAfter,omitempty"`
}

// PromotionPlanApproval is the additive plan block emitted only when the
// destination environment declares approval/risk policy.
type PromotionPlanApproval struct {
	PolicySource     string                     `json:"policySource"`
	Workspace        string                     `json:"workspace,omitempty"`
	Environment      string                     `json:"environment,omitempty"`
	PolicyHash       string                     `json:"policyHash"`
	EvidenceDigest   string                     `json:"evidenceDigest"`
	RequiresApproval bool                       `json:"requiresApproval"`
	RequiredStages   []ApprovalStageRequirement `json:"requiredStages"`
	Findings         []ApprovalRiskFinding      `json:"findings"`
}

// ApprovalDecision is one immutable stage decision bound to a principal.
type ApprovalDecision struct {
	Stage          string   `json:"stage"`
	Principal      string   `json:"principal"`
	PrincipalKind  string   `json:"principalKind"`
	Roles          []string `json:"roles,omitempty"`
	Decision       string   `json:"decision"`
	Reason         string   `json:"reason,omitempty"`
	IdempotencyKey string   `json:"idempotencyKey"`
	RecordedAt     string   `json:"recordedAt"`
}

// ApprovalStage is one ordered stage inside an approval request.
type ApprovalStage struct {
	ID                    string                     `json:"id"`
	RequiredApprovals     int                        `json:"requiredApprovals"`
	Approvers             WorkspaceApprovalApprovers `json:"approvers"`
	DistinctFromRequester bool                       `json:"distinctFromRequester"`
	DistinctAcrossStages  bool                       `json:"distinctAcrossStages"`
	ExpiresAfter          string                     `json:"expiresAfter,omitempty"`
	Status                string                     `json:"status"`
	Decisions             []ApprovalDecision         `json:"decisions"`
}

// ApprovalConsumption links a consumed approval to the promotion apply that
// reserved it. Consumed approvals are never released or reused.
type ApprovalConsumption struct {
	PromotionID string `json:"promotionId"`
	RequestHash string `json:"requestHash"`
}

// ApprovalRecord is the durable approval request, frozen evidence snapshot,
// ordered stage decisions, and lifecycle linkage.
type ApprovalRecord struct {
	SchemaVersion           int                       `json:"schemaVersion"`
	ID                      string                    `json:"id"`
	IdempotencyKey          string                    `json:"idempotencyKey"`
	RequestHash             string                    `json:"requestHash"`
	Action                  string                    `json:"action"`
	Workspace               string                    `json:"workspace,omitempty"`
	Environment             string                    `json:"environment,omitempty"`
	PolicySource            string                    `json:"policySource,omitempty"`
	PolicyHash              string                    `json:"policyHash"`
	EvidenceDigest          string                    `json:"evidenceDigest"`
	PlanHash                string                    `json:"planHash"`
	Source                  PromotionRevision         `json:"source"`
	Destination             ApprovalDestination       `json:"destination"`
	ExpectedDestinationHead string                    `json:"expectedDestinationHead"`
	ExpectedSourceCommit    string                    `json:"expectedSourceCommit,omitempty"`
	ResultRevision          string                    `json:"resultRevision"`
	RollbackOf              string                    `json:"rollbackOf,omitempty"`
	RollbackRevision        *string                   `json:"rollbackRevision"`
	DownstreamPolicy        string                    `json:"downstreamPolicy,omitempty"`
	ValidationPolicy        string                    `json:"validationPolicy"`
	AllowEmpty              bool                      `json:"allowEmpty"`
	Override                *PromotionOverrideRequest `json:"override,omitempty"`
	ProtectedBranch         bool                      `json:"protectedBranch,omitempty"`
	RequesterID             string                    `json:"requesterId,omitempty"`
	RequesterKind           string                    `json:"requesterKind,omitempty"`
	RiskFindings            []ApprovalRiskFinding     `json:"riskFindings"`
	Stages                  []ApprovalStage           `json:"stages"`
	Status                  string                    `json:"status"`
	StatusReason            string                    `json:"statusReason,omitempty"`
	CreatedAt               string                    `json:"createdAt"`
	UpdatedAt               string                    `json:"updatedAt,omitempty"`
	ExpiresAt               string                    `json:"expiresAt"`
	ApprovedAt              string                    `json:"approvedAt,omitempty"`
	RejectedAt              string                    `json:"rejectedAt,omitempty"`
	CancelledAt             string                    `json:"cancelledAt,omitempty"`
	ExpiredAt               string                    `json:"expiredAt,omitempty"`
	InvalidatedAt           string                    `json:"invalidatedAt,omitempty"`
	RevokedAt               string                    `json:"revokedAt,omitempty"`
	ConsumedAt              string                    `json:"consumedAt,omitempty"`
	ConsumedBy              *ApprovalConsumption      `json:"consumedBy,omitempty"`
	ApprovalHash            string                    `json:"approvalHash"`
	Replayed                bool                      `json:"replayed,omitempty"`
}

// ApprovalDestination is the canonical destination snapshot bound by an
// approval request.
type ApprovalDestination struct {
	Ref    string `json:"ref"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
}

// ApprovalCreateRequest creates a durable approval request from the same
// action/source/destination/pins as a promotion plan.
type ApprovalCreateRequest struct {
	Action                  string                    `json:"action,omitempty"`
	Source                  string                    `json:"source,omitempty"`
	Destination             string                    `json:"destination"`
	PromotionID             string                    `json:"promotionId,omitempty"`
	ValidationPolicy        string                    `json:"validationPolicy,omitempty"`
	DownstreamPolicy        string                    `json:"downstreamPolicy,omitempty"`
	AllowEmpty              bool                      `json:"allowEmpty,omitempty"`
	Override                *PromotionOverrideRequest `json:"override,omitempty"`
	ExpectedDestinationHead string                    `json:"expectedDestinationHead"`
	ExpectedPlanHash        string                    `json:"expectedPlanHash,omitempty"`
	IdempotencyKey          string                    `json:"idempotencyKey"`
}

// ApprovalDecisionRequest records one approve/reject decision for the active
// stage.
type ApprovalDecisionRequest struct {
	Stage          string `json:"stage"`
	Decision       string `json:"decision"`
	Reason         string `json:"reason,omitempty"`
	IdempotencyKey string `json:"idempotencyKey"`
}

// ApprovalActionRequest cancels or revokes a pending/approved request.
type ApprovalActionRequest struct {
	Reason         string `json:"reason,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ApprovalList is the GET /api/v1/promotions/approvals response document.
type ApprovalList struct {
	SchemaVersion int              `json:"schemaVersion"`
	Approvals     []ApprovalRecord `json:"approvals"`
	Truncated     bool             `json:"truncated"`
}

// PromotionApprovalSummary is the additive approval evidence embedded in the
// immutable promotion audit manifest before any branch CAS.
type PromotionApprovalSummary struct {
	ID                  string                `json:"id"`
	ApprovalHash        string                `json:"approvalHash"`
	RequestHash         string                `json:"requestHash"`
	PolicyHash          string                `json:"policyHash"`
	EvidenceDigest      string                `json:"evidenceDigest"`
	PlanHash            string                `json:"planHash"`
	Status              string                `json:"status"`
	RiskFindings        []ApprovalRiskFinding `json:"riskFindings"`
	Stages              []ApprovalStage       `json:"stages"`
	ConsumedAt          string                `json:"consumedAt,omitempty"`
	ConsumedByPromotion string                `json:"consumedByPromotionId,omitempty"`
}

// CreateApproval calls POST /api/v1/promotions/approvals.
func (c *Client) CreateApproval(req ApprovalCreateRequest) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := c.promotionDo("POST", "/api/v1/promotions/approvals", req, &out)
	return out, err
}

// GetApproval calls GET /api/v1/promotions/approvals/{id}.
func (c *Client) GetApproval(id string) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := c.promotionDo("GET", "/api/v1/promotions/approvals/"+url.PathEscape(id), nil, &out)
	return out, err
}

// GetApprovalByKey calls GET /api/v1/promotions/approvals/by-key/{key}.
func (c *Client) GetApprovalByKey(key string) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := c.promotionDo("GET", "/api/v1/promotions/approvals/by-key/"+url.PathEscape(key), nil, &out)
	return out, err
}

// ListApprovals calls GET /api/v1/promotions/approvals with optional
// status, action, destination, workspace, environment, and limit filters.
func (c *Client) ListApprovals(status, action, destination, workspace, environment string, limit int) (ApprovalList, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if action != "" {
		q.Set("action", action)
	}
	if destination != "" {
		q.Set("destination", destination)
	}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if environment != "" {
		q.Set("environment", environment)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/promotions/approvals"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out ApprovalList
	err := c.promotionDo("GET", path, nil, &out)
	return out, err
}

// DecideApproval calls POST /api/v1/promotions/approvals/{id}/decisions.
func (c *Client) DecideApproval(id string, req ApprovalDecisionRequest) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := c.promotionDo("POST", "/api/v1/promotions/approvals/"+url.PathEscape(id)+"/decisions", req, &out)
	return out, err
}

// CancelApproval calls POST /api/v1/promotions/approvals/{id}/cancel.
func (c *Client) CancelApproval(id string, req ApprovalActionRequest) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := c.promotionDo("POST", "/api/v1/promotions/approvals/"+url.PathEscape(id)+"/cancel", req, &out)
	return out, err
}

// RevokeApproval calls POST /api/v1/promotions/approvals/{id}/revoke.
func (c *Client) RevokeApproval(id string, req ApprovalActionRequest) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := c.promotionDo("POST", "/api/v1/promotions/approvals/"+url.PathEscape(id)+"/revoke", req, &out)
	return out, err
}
