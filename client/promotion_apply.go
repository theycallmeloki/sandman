package client

// Dataset promotion apply/audit wire contracts (schema version 1) and
// client methods. Apply performs a guarded, idempotent destination branch CAS
// and persists an immutable audit manifest discoverable by promotion id or
// idempotency key. See docs/adr/0004-dataset-promotion.md and
// docs/guides/promotion.md.

import (
	"net/url"
	"strconv"
)

// PromotionApplyRequest is the POST /api/v1/promotions request body.
type PromotionApplyRequest struct {
	Action                  string                    `json:"action,omitempty"`
	Source                  string                    `json:"source,omitempty"`
	Destination             string                    `json:"destination"`
	PromotionID             string                    `json:"promotionId,omitempty"`
	ExpectedDestinationHead string                    `json:"expectedDestinationHead"`
	ExpectedSourceCommit    string                    `json:"expectedSourceCommit,omitempty"`
	ExpectedPlanHash        string                    `json:"expectedPlanHash,omitempty"`
	ValidationPolicy        string                    `json:"validationPolicy,omitempty"`
	DownstreamPolicy        string                    `json:"downstreamPolicy,omitempty"`
	AllowEmpty              bool                      `json:"allowEmpty,omitempty"`
	IdempotencyKey          string                    `json:"idempotencyKey"`
	Override                *PromotionOverrideRequest `json:"override,omitempty"`
	ApprovalID              string                    `json:"approvalId,omitempty"`
	ExpectedApprovalHash    string                    `json:"expectedApprovalHash,omitempty"`
}

// PromotionRecordDestination is the audit record's destination snapshot:
// priorHead is the head being replaced and resultingHead is the head after
// the attempt.
type PromotionRecordDestination struct {
	Ref           string `json:"ref"`
	Repo          string `json:"repo"`
	Branch        string `json:"branch"`
	PriorHead     string `json:"priorHead"`
	ResultingHead string `json:"resultingHead"`
}

// PromotionRecordResult summarizes what apply actually did.
type PromotionRecordResult struct {
	Applied                   bool   `json:"applied"`
	BranchMoved               bool   `json:"branchMoved"`
	FromHead                  string `json:"fromHead"`
	ToHead                    string `json:"toHead"`
	DownstreamTriggered       bool   `json:"downstreamTriggered"`
	DeliveryKey               string `json:"deliveryKey,omitempty"`
	DeliveryAction            string `json:"deliveryAction,omitempty"`
	DeliveryStateAtCompletion string `json:"deliveryStateAtCompletion,omitempty"`
	DownstreamRecomputed      int    `json:"downstreamRecomputed,omitempty"`
	DownstreamRestored        int    `json:"downstreamRestored,omitempty"`
}

// PromotionRecordError is the terminal refusal/conflict explanation stored in
// an audit manifest. It is null for successful records.
type PromotionRecordError struct {
	Code                    string              `json:"code"`
	Message                 string              `json:"message"`
	Blocking                []PromotionBlocking `json:"blocking,omitempty"`
	ExpectedDestinationHead string              `json:"expectedDestinationHead,omitempty"`
	CurrentDestinationHead  string              `json:"currentDestinationHead,omitempty"`
}

// PromotionRecord is the authoritative, persisted promotion audit manifest
// (also returned by apply, inspect, by-key, and list). Replayed is a
// response-only marker and is never persisted.
type PromotionRecord struct {
	SchemaVersion           int                              `json:"schemaVersion"`
	ID                      string                           `json:"id"`
	Action                  string                           `json:"action"`
	Status                  string                           `json:"status"`
	IdempotencyKey          string                           `json:"idempotencyKey"`
	RequestHash             string                           `json:"requestHash"`
	PlanHash                string                           `json:"planHash"`
	Source                  PromotionRevision                `json:"source"`
	Destination             PromotionRecordDestination       `json:"destination"`
	ExpectedDestinationHead string                           `json:"expectedDestinationHead"`
	ResultRevision          string                           `json:"resultRevision"`
	RollbackRevision        *string                          `json:"rollbackRevision"`
	RollbackOf              string                           `json:"rollbackOf,omitempty"`
	NoChanges               bool                             `json:"noChanges"`
	Diff                    PromotionDiff                    `json:"diff"`
	Provenance              PromotionProvenance              `json:"provenance"`
	Validation              PromotionValidation              `json:"validation"`
	DownstreamPolicy        string                           `json:"downstreamPolicy,omitempty"`
	Downstream              []PromotionDownstreamEntry       `json:"downstream"`
	DownstreamConsistency   []PromotionDownstreamConsistency `json:"downstreamConsistency,omitempty"`
	Delivery                PromotionDelivery                `json:"delivery"`
	Approval                *PromotionApprovalSummary        `json:"approval,omitempty"`
	Result                  PromotionRecordResult            `json:"result"`
	Error                   *PromotionRecordError            `json:"error"`
	CreatedAt               string                           `json:"createdAt"`
	AppliedAt               string                           `json:"appliedAt,omitempty"`
	CompletedAt             string                           `json:"completedAt,omitempty"`
	Replayed                bool                             `json:"replayed,omitempty"`
}

// PromotionList is the GET /api/v1/promotions response document.
type PromotionList struct {
	SchemaVersion int               `json:"schemaVersion"`
	Promotions    []PromotionRecord `json:"promotions"`
	Truncated     bool              `json:"truncated"`
}

// ApplyPromotion calls POST /api/v1/promotions. Retrying the same request
// with the same idempotencyKey returns the stored record with Replayed=true
// (or the same structured refusal) without a second branch move or delivery.
func (c *Client) ApplyPromotion(req PromotionApplyRequest) (PromotionRecord, error) {
	var out PromotionRecord
	err := c.promotionDo("POST", "/api/v1/promotions", req, &out)
	return out, err
}

// InspectPromotion calls GET /api/v1/promotions/{id}.
func (c *Client) InspectPromotion(id string) (PromotionRecord, error) {
	var out PromotionRecord
	err := c.promotionDo("GET", "/api/v1/promotions/"+url.PathEscape(id), nil, &out)
	return out, err
}

// PlanRollback calls POST /api/v1/promotions/plan with action rollback. It
// returns the same deterministic read-only PromotionPlan shape as PromotePlan.
func (c *Client) PlanRollback(req PromotionPlanRequest) (PromotionPlan, error) {
	req.Action = "rollback"
	return c.PromotePlan(req)
}

// RollbackPromotion calls POST /api/v1/promotions with action rollback,
// restoring the destination branch to the active promotion's recorded
// rollbackRevision without notifying downstream pipelines.
func (c *Client) RollbackPromotion(req PromotionApplyRequest) (PromotionRecord, error) {
	req.Action = "rollback"
	req.Source = ""
	return c.ApplyPromotion(req)
}

// GetPromotionByKey calls GET /api/v1/promotions/by-key/{key}, discovering
// the result of an apply after a lost response or ambiguous failure.
func (c *Client) GetPromotionByKey(key string) (PromotionRecord, error) {
	var out PromotionRecord
	err := c.promotionDo("GET", "/api/v1/promotions/by-key/"+url.PathEscape(key), nil, &out)
	return out, err
}

// ListPromotions calls GET /api/v1/promotions with optional destination,
// status, and limit filters.
func (c *Client) ListPromotions(destination, status string, limit int) (PromotionList, error) {
	q := url.Values{}
	if destination != "" {
		q.Set("destination", destination)
	}
	if status != "" {
		q.Set("status", status)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/promotions"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out PromotionList
	err := c.promotionDo("GET", path, nil, &out)
	return out, err
}
