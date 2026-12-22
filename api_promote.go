package main

// Dataset promotion plan endpoint (read-only preview). See
// docs/adr/0004-dataset-promotion.md and docs/guides/promotion.md.
//
// Registration (parent wiring): call d.registerPromotionRoutes(mux) from
// apiHandler (api.go) after the dataset routes.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/store"
)

const promotionPlanMaxBody = 1 << 20

// registerPromotionRoutes wires the promotion endpoints. Plan is read-only:
// its handler performs reads only and never creates/moves refs, deliveries,
// jobs, or promotion audit state.
func (d *daemon) registerPromotionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/promotions/plan", d.instrument("promotions.plan", d.promotionPlanH))
	mux.HandleFunc("POST /api/v1/promotions", d.instrument("promotions.apply", d.promotionApplyH))
	mux.HandleFunc("GET /api/v1/promotions/by-key/{key}", d.instrument("promotions.byKey", d.promotionByKeyH))
	mux.HandleFunc("GET /api/v1/promotions/{id}", d.instrument("promotions.inspect", d.promotionInspectH))
	mux.HandleFunc("GET /api/v1/promotions", d.instrument("promotions.list", d.promotionListH))
	d.registerApprovalRoutes(mux)
}

// promotionErrorBody is the structured promotion error payload. It keeps the
// existing {"error": ...} shape and adds stable promotion fields.
type promotionErrorBody struct {
	Error                   string                     `json:"error"`
	Code                    string                     `json:"code,omitempty"`
	Reason                  string                     `json:"reason,omitempty"`
	PromotionID             string                     `json:"promotionId,omitempty"`
	IdempotencyKey          string                     `json:"idempotencyKey,omitempty"`
	ExpectedDestinationHead string                     `json:"expectedDestinationHead,omitempty"`
	CurrentDestinationHead  string                     `json:"currentDestinationHead,omitempty"`
	Replayed                bool                       `json:"replayed,omitempty"`
	Blocking                []client.PromotionBlocking `json:"blocking,omitempty"`
	Details                 []client.PromotionGap      `json:"details,omitempty"`
}

type promotionAPIError struct {
	status                  int
	code                    string
	message                 string
	reason                  string
	blocking                []client.PromotionBlocking
	details                 []client.PromotionGap
	promotionID             string
	idempotencyKey          string
	expectedDestinationHead string
	currentDestinationHead  string
	replayed                bool
}

func (e *promotionAPIError) Error() string { return e.message }

func promotionErr(status int, code, format string, args ...any) *promotionAPIError {
	return &promotionAPIError{status: status, code: code, message: fmt.Sprintf(format, args...)}
}

func writePromotionError(w http.ResponseWriter, err *promotionAPIError) {
	if err == nil {
		err = promotionErr(http.StatusInternalServerError, "internal_error", "promotion request failed")
	}
	status := err.status
	if status == 0 {
		status = http.StatusBadRequest
	}
	body := promotionErrorBody{
		Error:                   err.message,
		Code:                    err.code,
		Reason:                  err.reason,
		PromotionID:             err.promotionID,
		IdempotencyKey:          err.idempotencyKey,
		ExpectedDestinationHead: err.expectedDestinationHead,
		CurrentDestinationHead:  err.currentDestinationHead,
		Replayed:                err.replayed,
		Blocking:                err.blocking,
		Details:                 err.details,
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (d *daemon) promotionPlanH(w http.ResponseWriter, r *http.Request) {
	req, apiErr := decodePromotionPlanRequest(r)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	if req.Action == promotion.ActionRollback {
		destRef, err := promotion.ParseDestinationRef(req.Destination)
		if err != nil {
			writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "%s", err.Error()))
			return
		}
		if destRef.Bare {
			writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "rollback destination must be repo@branch"))
			return
		}
		plan, apiErr := d.buildRollbackPromotionPlan(req, destRef)
		if apiErr != nil {
			writePromotionError(w, apiErr)
			return
		}
		writeJSON(w, plan)
		return
	}
	sourceRef, err := promotion.ParseSourceRef(req.Source)
	if err != nil {
		writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_source_ref", "%s", err.Error()))
		return
	}
	destRef, err := promotion.ParseDestinationRef(req.Destination)
	if err != nil {
		writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "%s", err.Error()))
		return
	}
	plan, apiErr := d.buildPromotionPlan(req, sourceRef, destRef)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	writeJSON(w, plan)
}

// promotionPlanRequestJSON mirrors PromotionPlanRequest but keeps
// maxDiffFiles as a pointer so an explicitly supplied 0 is rejected rather
// than confused with the omitted default.
type promotionPlanRequestJSON struct {
	Action           string                           `json:"action"`
	Source           string                           `json:"source"`
	Destination      string                           `json:"destination"`
	PromotionID      string                           `json:"promotionId"`
	ValidationPolicy string                           `json:"validationPolicy"`
	DownstreamPolicy string                           `json:"downstreamPolicy"`
	AllowEmpty       bool                             `json:"allowEmpty"`
	MaxDiffFiles     *int                             `json:"maxDiffFiles"`
	Override         *client.PromotionOverrideRequest `json:"override"`
}

func decodePromotionPlanRequest(r *http.Request) (client.PromotionPlanRequest, *promotionAPIError) {
	var raw promotionPlanRequestJSON
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, promotionPlanMaxBody+1))
	if err != nil {
		return client.PromotionPlanRequest{}, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if int64(len(body)) > promotionPlanMaxBody {
		return client.PromotionPlanRequest{}, promotionErr(http.StatusBadRequest, "invalid_request", "request body exceeds %d bytes", promotionPlanMaxBody)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return client.PromotionPlanRequest{}, promotionErr(http.StatusBadRequest, "invalid_request", "request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return client.PromotionPlanRequest{}, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return client.PromotionPlanRequest{}, promotionErr(http.StatusBadRequest, "invalid_request", "request body must contain one JSON object")
		}
		return client.PromotionPlanRequest{}, promotionErr(http.StatusBadRequest, "invalid_request", "invalid trailing data: %v", err)
	}
	req := client.PromotionPlanRequest{
		Action:           raw.Action,
		Source:           raw.Source,
		Destination:      raw.Destination,
		PromotionID:      raw.PromotionID,
		ValidationPolicy: raw.ValidationPolicy,
		DownstreamPolicy: raw.DownstreamPolicy,
		AllowEmpty:       raw.AllowEmpty,
	}

	if req.Action == "" {
		req.Action = promotion.ActionPromote
	}
	if req.Action != promotion.ActionPromote && req.Action != promotion.ActionRollback {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "action must be %q or %q", promotion.ActionPromote, promotion.ActionRollback)
	}
	if strings.TrimSpace(req.Destination) == "" {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "destination is required")
	}
	if req.Action == promotion.ActionPromote {
		if strings.TrimSpace(req.Source) == "" {
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "source is required")
		}
		if req.PromotionID != "" {
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "promotionId is only valid for rollback")
		}
	} else {
		if strings.TrimSpace(req.Source) != "" {
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "source is not valid for rollback")
		}
		if req.PromotionID != "" && !validPromotionID(req.PromotionID) {
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "promotionId must be a promo- promotion record id")
		}
	}
	policy, err := promotion.NormalizeValidationPolicy(req.ValidationPolicy)
	if err != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_validation_policy", "%s", err.Error())
	}
	// Preserve an omitted policy as empty so plan construction can inherit a
	// destination workspace/environment policy before applying the default.
	if strings.TrimSpace(req.ValidationPolicy) != "" {
		req.ValidationPolicy = policy
	}
	downstreamPolicy, derr := promotion.NormalizeDownstreamPolicy(req.DownstreamPolicy)
	if derr != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "%s", derr.Error())
	}
	if req.Action != promotion.ActionRollback && downstreamPolicy != promotion.DownstreamNone {
		return req, promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "downstreamPolicy is only valid for rollback")
	}
	req.DownstreamPolicy = downstreamPolicy
	override, oerr := promotion.NormalizeOverride(raw.Override)
	if oerr != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_override", "%s", oerr.Error())
	}
	req.Override = override
	if raw.MaxDiffFiles == nil {
		req.MaxDiffFiles = promotion.DefaultMaxDiffFiles
	} else if *raw.MaxDiffFiles < 1 || *raw.MaxDiffFiles > promotion.MaxDiffFiles {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "maxDiffFiles must be between 1 and %d", promotion.MaxDiffFiles)
	} else {
		req.MaxDiffFiles = *raw.MaxDiffFiles
	}
	return req, nil
}

// promotionIsNotFound reports whether err is a not-found marker.
func promotionIsNotFound(err error) bool {
	return errors.Is(err, errNotFound) || errors.Is(err, store.ErrNotFound)
}
