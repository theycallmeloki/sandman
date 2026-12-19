package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

type promotionApplyCLICapture struct {
	Calls     []client.PromotionApplyRequest
	PlanCalls []client.PromotionPlanRequest
}

func promotionApplyCLIRecord(req client.PromotionApplyRequest) client.PromotionRecord {
	reb := "aaaabbbbccccdddd"
	return client.PromotionRecord{
		SchemaVersion:           client.PromotionSchemaVersion,
		ID:                      promotionCLIPromotionID(req.IdempotencyKey),
		Action:                  "promote",
		Status:                  "completed",
		IdempotencyKey:          req.IdempotencyKey,
		RequestHash:             "9c8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a0b9c8d",
		PlanHash:                "6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
		Source:                  client.PromotionRevision{Ref: "data@staging", Repo: "data", Branch: "staging", Commit: "1111222233334444", OriginBranch: "staging", Finished: true},
		Destination:             client.PromotionRecordDestination{Ref: "data@production", Repo: "data", Branch: "production", PriorHead: "aaaabbbbccccdddd", ResultingHead: "1111222233334444"},
		ExpectedDestinationHead: req.ExpectedDestinationHead,
		ResultRevision:          "1111222233334444",
		RollbackRevision:        &reb,
		NoChanges:               false,
		Diff: client.PromotionDiff{
			BaseRevision: "aaaabbbbccccdddd", HeadRevision: "1111222233334444",
			BaseBytes: 100, HeadBytes: 160, DeltaBytes: 60,
			Counts: client.PromotionDiffCounts{Added: 1, Modified: 1}, TotalChanges: 2,
			Files: []client.PromotionDiffFile{
				{Path: "/labels.csv", Change: "added", NewHash: "newhash", BaseSize: 0, NewSize: 40, DeltaBytes: 40},
			},
		},
		Provenance: client.PromotionProvenance{SourceCommit: "1111222233334444", RecordedProvenance: []string{}, ProducerJobs: []client.PromotionProducerJob{}, Complete: true, Unavailable: []client.PromotionGap{}},
		Validation: client.PromotionValidation{
			Policy: "require", Outcome: "passed", Revision: "1111222233334444",
			Checks:     []client.PromotionCheck{},
			Overridden: false,
		},
		Downstream: []client.PromotionDownstreamEntry{{
			Pipeline: "serve", Role: "direct", Hop: 0, Repo: "data", Branch: "production",
			State: "running", WillTrigger: true, InputKeys: []string{"production_data"}, EstimatedJobs: 1,
		}},
		Delivery: client.PromotionDelivery{Key: "delivery-key", Existing: false, Notify: true, Action: "create"},
		Result: client.PromotionRecordResult{
			Applied: true, BranchMoved: true, FromHead: "aaaabbbbccccdddd", ToHead: "1111222233334444",
			DownstreamTriggered: true, DeliveryKey: "delivery-key", DeliveryAction: "create", DeliveryStateAtCompletion: "delivered",
		},
		Error:       nil,
		CreatedAt:   "2026-12-17T10:00:00Z",
		AppliedAt:   "2026-12-17T10:00:00.001Z",
		CompletedAt: "2026-12-17T10:00:00.002Z",
	}
}

func promotionCLIRollbackPlan(applyable bool) client.PromotionPlan {
	plan := promotionCLIPlan(applyable)
	plan.Action = "rollback"
	plan.Source = client.PromotionRevision{
		Ref: "data@5555666677778888", Repo: "data", Branch: "",
		Commit: "5555666677778888", OriginBranch: "production",
		Parent: "0000111122223333", Description: "prior revision",
		CreatedAt: "2026-12-16T12:00:00Z", Finished: true, Empty: false,
	}
	plan.ExpectedDestinationHead = "1111222233334444"
	plan.ResultRevision = "5555666677778888"
	plan.RollbackRevision = nil
	plan.RollbackOf = "promo-11223344556677889900aabbccddeeff"
	plan.Delivery = client.PromotionDelivery{
		Key:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Existing: false, Notify: false, Action: "none", Reason: "rollback does not notify downstream",
	}
	for i := range plan.Downstream {
		plan.Downstream[i].WillTrigger = false
		plan.Downstream[i].EstimatedJobs = 0
		plan.Downstream[i].Reason = "rollback does not notify downstream"
	}
	plan.DownstreamSummary.WillTrigger = 0
	plan.DownstreamSummary.EstimatedJobs = 0
	return plan
}

func promotionApplyCLIRollbackRecord(req client.PromotionApplyRequest) client.PromotionRecord {
	rec := promotionApplyCLIRecord(req)
	rec.Action = "rollback"
	rec.Source = client.PromotionRevision{
		Ref: "data@5555666677778888", Repo: "data", Branch: "",
		Commit: "5555666677778888", OriginBranch: "production", CreatedAt: "2026-12-16T12:00:00Z",
		Finished: true,
	}
	rec.RollbackRevision = nil
	rec.RollbackOf = req.PromotionID
	if rec.RollbackOf == "" {
		rec.RollbackOf = "promo-11223344556677889900aabbccddeeff"
	}
	rec.Destination.PriorHead = req.ExpectedDestinationHead
	rec.Destination.ResultingHead = "5555666677778888"
	rec.ResultRevision = "5555666677778888"
	rec.Result = client.PromotionRecordResult{
		Applied: true, BranchMoved: true,
		FromHead: req.ExpectedDestinationHead, ToHead: "5555666677778888",
		DownstreamTriggered: false,
	}
	rec.Delivery = client.PromotionDelivery{
		Key:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Existing: false, Notify: false, Action: "none", Reason: "rollback does not notify downstream",
	}
	for i := range rec.Downstream {
		rec.Downstream[i].WillTrigger = false
		rec.Downstream[i].EstimatedJobs = 0
		rec.Downstream[i].Reason = "rollback does not notify downstream"
	}
	return rec
}

func promotionCLIPromotionID(key string) string {
	// Keep the test id deterministic and shaped like the daemon id.
	if len(key) == 0 {
		return "promo-00000000000000000000000000000000"
	}
	const hexdigits = "0123456789abcdef"
	var b strings.Builder
	b.WriteString("promo-")
	for i := range 32 {
		b.WriteByte(hexdigits[int(key[i%len(key)])%16])
	}
	return b.String()
}

func promotionApplyCLIServer(t *testing.T) (*httptest.Server, *promotionApplyCLICapture) {
	t.Helper()
	cap := &promotionApplyCLICapture{}
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /api/v1/promotions/plan", func(w http.ResponseWriter, r *http.Request) {
		var req client.PromotionPlanRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body", "code": "invalid_request"})
			return
		}
		cap.PlanCalls = append(cap.PlanCalls, req)
		switch req.Destination {
		case "data@unavailable":
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "promotion rollback is unavailable", "code": "rollback_unavailable", "reason": "no_active_promotion",
			})
		case "data@blocked":
			plan := promotionCLIRollbackPlan(false)
			plan.ValidationPolicy = req.ValidationPolicy
			if plan.ValidationPolicy == "" {
				plan.ValidationPolicy = "require"
			}
			writeJSON(w, http.StatusOK, plan)
		default:
			plan := promotionCLIRollbackPlan(true)
			plan.ValidationPolicy = req.ValidationPolicy
			if plan.ValidationPolicy == "" {
				plan.ValidationPolicy = "require"
			}
			plan.AllowEmpty = req.AllowEmpty
			if req.PromotionID != "" {
				plan.RollbackOf = req.PromotionID
			}
			writeJSON(w, http.StatusOK, plan)
		}
	})
	mux.HandleFunc("POST /api/v1/promotions", func(w http.ResponseWriter, r *http.Request) {
		var req client.PromotionApplyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body", "code": "invalid_request"})
			return
		}
		cap.Calls = append(cap.Calls, req)
		if req.Action == "rollback" {
			switch req.Destination {
			case "data@unavailable":
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "promotion rollback is unavailable", "code": "rollback_unavailable", "reason": "already_rolled_back",
					"promotionId": promotionCLIPromotionID(req.IdempotencyKey), "idempotencyKey": req.IdempotencyKey,
				})
				return
			case "data@conflict":
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":       "destination branch head changed: expected aaaabbbbccccdddd, current eeeeffff00001111",
					"code":        "destination_head_changed",
					"promotionId": promotionCLIPromotionID(req.IdempotencyKey), "idempotencyKey": req.IdempotencyKey,
					"expectedDestinationHead": "aaaabbbbccccdddd", "currentDestinationHead": "eeeeffff00001111",
				})
				return
			case "data@servererror":
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"error": "leaked s3cr3t-auth-pass in daemon failure", "code": "persistence_failed",
					"idempotencyKey": req.IdempotencyKey,
				})
				return
			case "data@blocked":
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
					"error": "rollback revision is empty; pass allowEmpty to restore it", "code": "source_empty",
					"promotionId": promotionCLIPromotionID(req.IdempotencyKey), "idempotencyKey": req.IdempotencyKey,
					"blocking": []client.PromotionBlocking{{Code: "source_empty", Message: "rollback revision is empty; pass allowEmpty to restore it"}},
				})
				return
			default:
				rec := promotionApplyCLIRollbackRecord(req)
				rec.Replayed = req.Destination == "data@replay"
				writeJSON(w, http.StatusOK, rec)
				return
			}
		}
		switch req.Source {
		case "data@conflict":
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":       "destination branch head changed: expected aaaabbbbccccdddd, current eeeeffff00001111",
				"code":        "destination_head_changed",
				"promotionId": promotionCLIPromotionID(req.IdempotencyKey), "idempotencyKey": req.IdempotencyKey,
				"expectedDestinationHead": "aaaabbbbccccdddd", "currentDestinationHead": "eeeeffff00001111",
			})
		case "data@validation":
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"error": "required validation checks failed", "code": "validation_failed",
				"promotionId": promotionCLIPromotionID(req.IdempotencyKey), "idempotencyKey": req.IdempotencyKey,
				"blocking": []client.PromotionBlocking{{Code: "validation_failed", Message: "required validation checks failed", CheckIDs: []string{"minFiles"}}},
			})
		case "data@servererror":
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"error": "leaked s3cr3t-auth-pass in daemon failure", "code": "persistence_failed",
			})
		default:
			rec := promotionApplyCLIRecord(req)
			rec.Replayed = req.Source == "data@replay"
			writeJSON(w, http.StatusOK, rec)
		}
	})
	mux.HandleFunc("GET /api/v1/promotions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "missing" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "promotion \"missing\" not found", "code": "promotion_not_found"})
			return
		}
		writeJSON(w, http.StatusOK, promotionApplyCLIRecord(client.PromotionApplyRequest{IdempotencyKey: "inspect-key"}))
	})
	mux.HandleFunc("GET /api/v1/promotions", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, client.PromotionList{
			SchemaVersion: client.PromotionSchemaVersion,
			Promotions:    []client.PromotionRecord{promotionApplyCLIRecord(client.PromotionApplyRequest{IdempotencyKey: "list-key"})},
			Truncated:     r.URL.Query().Get("limit") == "1",
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() {
		SetAddr(oldAddr)
		SetAuth("", "")
	})
	return srv, cap
}

func TestPromoteApplyCLIJSONHumanAndGeneratedKey(t *testing.T) {
	_, cap := promotionApplyCLIServer(t)
	out, errOut, err := runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd",
		"--expect-source", "1111222233334444", "--validation-policy", "advisory",
		"--allow-empty", "--idempotency-key", "cli-apply-key", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("promote apply --json: err=%v stderr=%s", err, errOut)
	}
	if len(cap.Calls) != 1 {
		t.Fatalf("server calls = %d", len(cap.Calls))
	}
	gotReq := cap.Calls[0]
	if gotReq.Action != "promote" || gotReq.Source != "data@staging" || gotReq.Destination != "data@production" ||
		gotReq.ExpectedDestinationHead != "aaaabbbbccccdddd" || gotReq.ExpectedSourceCommit != "1111222233334444" ||
		gotReq.ValidationPolicy != "advisory" || !gotReq.AllowEmpty || gotReq.IdempotencyKey != "cli-apply-key" {
		t.Fatalf("apply request = %+v", gotReq)
	}
	raw := decodeJSONObject(t, "promote apply", out)
	assertSchemaVersion(t, "promote apply", raw, client.PromotionSchemaVersion)
	for _, key := range []string{
		"id", "action", "status", "idempotencyKey", "requestHash", "planHash", "source", "destination",
		"expectedDestinationHead", "resultRevision", "rollbackRevision", "noChanges", "diff",
		"provenance", "validation", "downstream", "delivery", "result", "error", "createdAt",
		"appliedAt", "completedAt",
	} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("promote apply JSON missing %q", key)
		}
	}
	if _, ok := raw["replayed"]; ok {
		t.Fatalf("first apply JSON must omit replayed: %s", out)
	}
	var decoded client.PromotionRecord
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Status != "completed" || decoded.ID != promotionCLIPromotionID("cli-apply-key") || decoded.Replayed {
		t.Fatalf("decoded apply record = %+v", decoded)
	}

	// Human output renders the same audit manifest values.
	human, errOut, err := runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd",
		"--idempotency-key", "cli-apply-key")
	if err != nil || errOut != "" {
		t.Fatalf("promote apply human: err=%v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"promotion record: action=promote status=completed id=" + promotionCLIPromotionID("cli-apply-key"),
		"idempotency key: cli-apply-key replayed=false",
		"source: data@staging", "commit=1111222233334444",
		"destination: data@production", "priorHead=aaaabbbbccccdddd", "resultingHead=1111222233334444",
		"expected head: aaaabbbbccccdddd", "result revision: 1111222233334444",
		"result: applied=true branchMoved=true", "downstreamTriggered=true", "deliveryAction=create", "deliveryState=delivered",
		"audit: created=2026-12-17T10:00:00Z", "applied=2026-12-17T10:00:00.001Z", "completed=2026-12-17T10:00:00.002Z",
		"diff: base=aaaabbbbccccdddd head=1111222233334444 totalChanges=2",
		"provenance: sourceCommit=1111222233334444 complete=true",
		"validation: policy=require outcome=passed", "downstream direct hop=0 pipeline=serve", "delivery: key=delivery-key",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}

	// Omitted key: a random 32-hex key is generated and reported in the
	// JSON result, and replay responses carry replayed:true.
	out, errOut, err = runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@replay", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("generated key apply: err=%v stderr=%s", err, errOut)
	}
	genReq := cap.Calls[len(cap.Calls)-1]
	if len(genReq.IdempotencyKey) != 32 || genReq.IdempotencyKey != strings.ToLower(genReq.IdempotencyKey) {
		t.Fatalf("generated idempotency key = %q, want 32 lowercase hex", genReq.IdempotencyKey)
	}
	rawReplay := decodeJSONObject(t, "replay apply", out)
	if string(rawReplay["replayed"]) != "true" {
		t.Fatalf("replay JSON replayed = %s, want true", rawReplay["replayed"])
	}
	if !strings.Contains(out, `"idempotencyKey": "`+genReq.IdempotencyKey+`"`) {
		t.Fatalf("generated key missing from result output:\n%s", out)
	}
}

func TestPromoteApplyCLIErrorsAndEnvelopes(t *testing.T) {
	_, _ = promotionApplyCLIServer(t)
	usageCases := []struct {
		name string
		args []string
	}{
		{"missing --to", []string{"data@staging", "--expect-head", "aaaabbbbccccdddd", "--json"}},
		{"missing --expect-head", []string{"data@staging", "--to", "data@production", "--json"}},
		{"invalid source", []string{"badref", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json"}},
		{"invalid destination", []string{"data@staging", "--to", "data@production:path", "--expect-head", "aaaabbbbccccdddd", "--json"}},
		{"invalid expect-head", []string{"data@staging", "--to", "data@production", "--expect-head", "nope", "--json"}},
		{"invalid expect-source", []string{"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--expect-source", "x", "--json"}},
		{"invalid expect-plan", []string{"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--expect-plan", "ABC", "--json"}},
		{"invalid policy", []string{"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--validation-policy", "strict", "--json"}},
		{"invalid key", []string{"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--idempotency-key", " bad", "--json"}},
		{"unknown flag", []string{"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json", "--bogus"}},
	}
	for _, tc := range usageCases {
		out, errOut, err := runJSONContractCommand(t, newPromoteApplyCmd(), tc.args...)
		if err == nil || ExitCode(err) != 2 {
			t.Fatalf("%s: err=%v code=%d stderr=%s", tc.name, err, ExitCode(err), errOut)
		}
		if out != "" {
			t.Fatalf("%s: stdout = %q, want empty", tc.name, out)
		}
		env := decodePromotionEnvelope(t, tc.name, errOut)
		if env.Error.Code != ErrorCodeUsage || env.Error.ExitCode != 2 {
			t.Fatalf("%s: envelope = %+v", tc.name, env.Error)
		}
	}

	// Daemon 409 conflict maps to api_error with reason/details, id/key.
	_, errOut, err := runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@conflict", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd",
		"--idempotency-key", "conflict-key", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("conflict err=%v code=%d", err, ExitCode(err))
	}
	env := decodePromotionEnvelope(t, "conflict", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusConflict || env.Error.Reason != "destination_head_changed" ||
		env.Error.PromotionID != promotionCLIPromotionID("conflict-key") || env.Error.IdempotencyKey != "conflict-key" ||
		env.Error.ExpectedDestinationHead != "aaaabbbbccccdddd" || env.Error.CurrentDestinationHead != "eeeeffff00001111" {
		t.Fatalf("conflict envelope = %+v", env.Error)
	}

	// Daemon 422 validation refusal preserves blocking evidence.
	_, errOut, err = runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@validation", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("validation err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "validation", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusUnprocessableEntity ||
		env.Error.Reason != "validation_failed" || len(env.Error.Blocking) != 1 ||
		env.Error.Blocking[0].CheckIDs[0] != "minFiles" {
		t.Fatalf("validation envelope = %+v", env.Error)
	}

	// Daemon 5xx with an omitted key still names the generated retry key.
	_, errOut, err = runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@servererror", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("500 err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "500", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusInternalServerError {
		t.Fatalf("500 envelope = %+v", env.Error)
	}
	if env.Error.IdempotencyKey == "" || !strings.Contains(env.Error.Message, env.Error.IdempotencyKey) ||
		!strings.Contains(env.Error.Message, "same key") {
		t.Fatalf("500 envelope did not name retry key: %+v", env.Error)
	}

	// Credential redaction applies to server-error envelopes/messages.
	SetAuth("sandman", "s3cr3t-auth-pass")
	_, errOut, err = runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@servererror", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json")
	if err == nil {
		t.Fatal("expected server error")
	}
	if strings.Contains(errOut, "s3cr3t-auth-pass") || !strings.Contains(errOut, "[REDACTED]") {
		t.Fatalf("credential was not redacted: %s", errOut)
	}
	SetAuth("", "")

	// Connection failure maps to daemon_unreachable and reports the
	// generated key for ambiguous reconciliation.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedAddr := closed.URL
	closed.Close()
	SetAddr(strings.TrimPrefix(closedAddr, "http://"))
	_, errOut, err = runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("unreachable err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "unreachable", errOut)
	if env.Error.Code != ErrorCodeUnreachable || env.Error.IdempotencyKey == "" ||
		!strings.Contains(env.Error.Message, env.Error.IdempotencyKey) {
		t.Fatalf("unreachable envelope = %+v", env.Error)
	}
}

func TestPromoteInspectListCLIContract(t *testing.T) {
	_, _ = promotionApplyCLIServer(t)
	out, errOut, err := runJSONContractCommand(t, newPromoteInspectCmd(), "promo-abc", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("inspect --json: err=%v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "promote inspect", out)
	assertSchemaVersion(t, "promote inspect", raw, client.PromotionSchemaVersion)
	if _, ok := raw["replayed"]; ok {
		t.Fatal("inspect must not synthesize response-only replayed")
	}
	_, errOut, err = runJSONContractCommand(t, newPromoteInspectCmd(), "missing", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("inspect missing err=%v code=%d", err, ExitCode(err))
	}
	env := decodePromotionEnvelope(t, "inspect missing", errOut)
	if env.Error.Code != ErrorCodeNotFound || env.Error.Status != http.StatusNotFound || env.Error.Reason != "promotion_not_found" {
		t.Fatalf("inspect missing envelope = %+v", env.Error)
	}

	out, errOut, err = runJSONContractCommand(t, newPromoteListCmd(), "--destination", "data@production", "--status", "completed", "--limit", "1", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("list --json: err=%v stderr=%s", err, errOut)
	}
	rawList := decodeJSONObject(t, "promote list", out)
	assertSchemaVersion(t, "promote list", rawList, client.PromotionSchemaVersion)
	if string(rawList["truncated"]) != "true" {
		t.Fatalf("list truncated = %s, want true", rawList["truncated"])
	}
	human, errOut, err := runJSONContractCommand(t, newPromoteListCmd(), "--limit", "5")
	if err != nil || errOut != "" || !strings.Contains(human, "promotion records: 1") || !strings.Contains(human, "status=completed") {
		t.Fatalf("list human err=%v stderr=%s output=%s", err, errOut, human)
	}
}

func TestPromoteRollbackCLIContract(t *testing.T) {
	_, cap := promotionApplyCLIServer(t)
	promoID := "promo-11223344556677889900aabbccddeeff"
	planHash := "6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d"

	parent := newPromoteCmd()
	foundRollback := false
	for _, c := range parent.Commands() {
		if c.Name() == "rollback" {
			foundRollback = true
		}
	}
	if !foundRollback {
		t.Fatal("promote command has no rollback subcommand")
	}

	// Dry-run JSON: rollback plan request and stable schema.
	out, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--promotion", promoID, "--dry-run",
		"--validation-policy", "advisory", "--allow-empty", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("promote rollback --dry-run --json: err=%v stderr=%s", err, errOut)
	}
	if len(cap.PlanCalls) != 1 {
		t.Fatalf("plan calls = %d, want 1", len(cap.PlanCalls))
	}
	gotPlanReq := cap.PlanCalls[0]
	if gotPlanReq.Action != "rollback" || gotPlanReq.Destination != "data@production" ||
		gotPlanReq.PromotionID != promoID || gotPlanReq.ValidationPolicy != "advisory" || !gotPlanReq.AllowEmpty || gotPlanReq.Source != "" {
		t.Fatalf("rollback plan request = %+v", gotPlanReq)
	}
	raw := decodeJSONObject(t, "promote rollback plan", out)
	assertSchemaVersion(t, "promote rollback plan", raw, client.PromotionSchemaVersion)
	for _, key := range []string{
		"schemaVersion", "dryRun", "action", "planHash", "validationPolicy", "allowEmpty",
		"source", "destination", "expectedDestinationHead", "resultRevision", "rollbackRevision",
		"rollbackOf", "noChanges", "applyable", "blocking", "warnings", "diff", "provenance",
		"validation", "downstream", "downstreamSummary", "delivery",
	} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("promote rollback plan JSON missing %q", key)
		}
	}
	if strings.TrimSpace(string(raw["rollbackRevision"])) != "null" {
		t.Fatalf("rollback plan rollbackRevision = %s, want null", raw["rollbackRevision"])
	}
	var decodedPlan client.PromotionPlan
	if err := json.Unmarshal([]byte(out), &decodedPlan); err != nil {
		t.Fatal(err)
	}
	if decodedPlan.Action != "rollback" || decodedPlan.RollbackOf != promoID || decodedPlan.RollbackRevision != nil ||
		decodedPlan.Delivery.Action != "none" || decodedPlan.Delivery.Notify {
		t.Fatalf("decoded rollback plan = %+v", decodedPlan)
	}

	// Dry-run human output derives from the same plan.
	human, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(), "data@production", "--dry-run")
	if err != nil || errOut != "" {
		t.Fatalf("promote rollback dry-run human: err=%v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"promotion plan: rollback (dry-run, applyable=true)",
		"source: data@5555666677778888", "destination: data@production",
		"expected head: 1111222233334444", "result revision: 5555666677778888",
		"rollback revision: (none)", "rollback of: " + promoID,
		"delivery: ", "action=none", "reason=rollback does not notify downstream",
		"willTrigger=false", "reason=rollback does not notify downstream",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("rollback human plan missing %q:\n%s", want, human)
		}
	}

	// Apply JSON: action rollback, no source, all pins, no downstream.
	out, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--promotion", promoID,
		"--expect-head", "1111222233334444", "--expect-plan", planHash,
		"--validation-policy", "advisory", "--allow-empty",
		"--idempotency-key", "cli-rollback-key", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("promote rollback --json: err=%v stderr=%s", err, errOut)
	}
	if len(cap.Calls) != 1 {
		t.Fatalf("apply calls = %d, want 1", len(cap.Calls))
	}
	gotReq := cap.Calls[0]
	if gotReq.Action != "rollback" || gotReq.Source != "" || gotReq.Destination != "data@production" ||
		gotReq.PromotionID != promoID || gotReq.ExpectedDestinationHead != "1111222233334444" ||
		gotReq.ExpectedPlanHash != planHash || gotReq.ValidationPolicy != "advisory" ||
		!gotReq.AllowEmpty || gotReq.IdempotencyKey != "cli-rollback-key" {
		t.Fatalf("rollback apply request = %+v", gotReq)
	}
	rawApply := decodeJSONObject(t, "promote rollback apply", out)
	assertSchemaVersion(t, "promote rollback apply", rawApply, client.PromotionSchemaVersion)
	for _, key := range []string{
		"id", "action", "status", "idempotencyKey", "requestHash", "planHash", "source", "destination",
		"expectedDestinationHead", "resultRevision", "rollbackRevision", "rollbackOf", "noChanges",
		"diff", "provenance", "validation", "downstream", "delivery", "result", "error",
		"createdAt", "appliedAt", "completedAt",
	} {
		if _, ok := rawApply[key]; !ok {
			t.Fatalf("promote rollback apply JSON missing %q", key)
		}
	}
	if strings.TrimSpace(string(rawApply["rollbackRevision"])) != "null" {
		t.Fatalf("rollback apply rollbackRevision = %s, want null", rawApply["rollbackRevision"])
	}
	if _, ok := rawApply["replayed"]; ok {
		t.Fatalf("first rollback apply JSON must omit replayed: %s", out)
	}
	var decodedRec client.PromotionRecord
	if err := json.Unmarshal([]byte(out), &decodedRec); err != nil {
		t.Fatal(err)
	}
	if decodedRec.Action != "rollback" || decodedRec.Status != "completed" || decodedRec.RollbackOf != promoID ||
		decodedRec.RollbackRevision != nil || decodedRec.Result.DownstreamTriggered ||
		decodedRec.Delivery.Action != "none" || decodedRec.Replayed {
		t.Fatalf("decoded rollback record = %+v", decodedRec)
	}

	// Human apply output renders the same audit record values.
	humanApply, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--promotion", promoID,
		"--expect-head", "1111222233334444", "--idempotency-key", "cli-rollback-key")
	if err != nil || errOut != "" {
		t.Fatalf("promote rollback human apply: err=%v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"promotion record: action=rollback status=completed id=" + promotionCLIPromotionID("cli-rollback-key"),
		"idempotency key: cli-rollback-key replayed=false",
		"source: data@5555666677778888", "destination: data@production",
		"expected head: 1111222233334444", "result revision: 5555666677778888",
		"rollback revision: (none)", "rollback of: " + promoID,
		"result: applied=true branchMoved=true", "downstreamTriggered=false",
		"delivery: ", "action=none", "reason=rollback does not notify downstream",
	} {
		if !strings.Contains(humanApply, want) {
			t.Fatalf("rollback human apply missing %q:\n%s", want, humanApply)
		}
	}

	// Generated key is 32 lowercase hex and reported; replayed marker is
	// response-only.
	out, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@replay", "--expect-head", "1111222233334444", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("generated rollback key: err=%v stderr=%s", err, errOut)
	}
	genReq := cap.Calls[len(cap.Calls)-1]
	if len(genReq.IdempotencyKey) != 32 || genReq.IdempotencyKey != strings.ToLower(genReq.IdempotencyKey) {
		t.Fatalf("generated rollback key = %q", genReq.IdempotencyKey)
	}
	rawReplay := decodeJSONObject(t, "rollback replay", out)
	if string(rawReplay["replayed"]) != "true" {
		t.Fatalf("rollback replay replayed = %s, want true", rawReplay["replayed"])
	}
	if !strings.Contains(out, `"idempotencyKey": "`+genReq.IdempotencyKey+`"`) {
		t.Fatalf("generated rollback key missing from output:\n%s", out)
	}
}

func TestPromoteRollbackCLIDownstreamPolicy(t *testing.T) {
	_, cap := promotionApplyCLIServer(t)
	promoID := "promo-11223344556677889900aabbccddeeff"

	// Dry-run forwards --downstream to the rollback plan request.
	if _, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--promotion", promoID, "--downstream", "recompute", "--dry-run", "--json"); err != nil || errOut != "" {
		t.Fatalf("rollback dry-run recompute: err=%v stderr=%s", err, errOut)
	}
	if len(cap.PlanCalls) != 1 || cap.PlanCalls[0].DownstreamPolicy != "recompute" {
		t.Fatalf("rollback recompute plan calls = %+v", cap.PlanCalls)
	}

	// Apply forwards --downstream to the rollback apply request.
	if _, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--promotion", promoID,
		"--expect-head", "1111222233334444", "--downstream", "restore",
		"--idempotency-key", "cli-rollback-restore", "--json"); err != nil || errOut != "" {
		t.Fatalf("rollback apply restore: err=%v stderr=%s", err, errOut)
	}
	if len(cap.Calls) != 1 || cap.Calls[0].DownstreamPolicy != "restore" {
		t.Fatalf("rollback restore apply calls = %+v", cap.Calls)
	}

	// Default is none, and an invalid policy is a usage error (exit 2).
	if _, _, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--dry-run", "--json"); err != nil {
		t.Fatalf("rollback default plan: %v", err)
	}
	if got := cap.PlanCalls[len(cap.PlanCalls)-1].DownstreamPolicy; got != "none" {
		t.Fatalf("rollback default downstream policy = %q, want none", got)
	}
	out, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--downstream", "bogus", "--dry-run", "--json")
	if err == nil || ExitCode(err) != 2 || out != "" {
		t.Fatalf("invalid downstream policy: err=%v code=%d stdout=%q", err, ExitCode(err), out)
	}
	env := decodePromotionEnvelope(t, "invalid downstream policy", errOut)
	if env.Error.Code != ErrorCodeUsage || env.Error.ExitCode != 2 {
		t.Fatalf("invalid downstream policy envelope = %+v", env.Error)
	}
}

func TestPromoteRollbackCLIErrorsAndEnvelopes(t *testing.T) {
	_, _ = promotionApplyCLIServer(t)
	promoID := "promo-11223344556677889900aabbccddeeff"
	usageCases := []struct {
		name string
		args []string
	}{
		{"bare destination", []string{"production", "--dry-run", "--json"}},
		{"invalid destination", []string{"data@production:path", "--dry-run", "--json"}},
		{"invalid promotion id", []string{"data@production", "--promotion", "promo-abc", "--dry-run", "--json"}},
		{"invalid expect-head", []string{"data@production", "--expect-head", "nope", "--json"}},
		{"invalid expect-plan", []string{"data@production", "--expect-head", "1111222233334444", "--expect-plan", "ABC", "--json"}},
		{"invalid policy", []string{"data@production", "--dry-run", "--validation-policy", "strict", "--json"}},
		{"missing expect-head", []string{"data@production", "--json"}},
		{"invalid key", []string{"data@production", "--expect-head", "1111222233334444", "--idempotency-key", " bad", "--json"}},
		{"unknown flag", []string{"data@production", "--dry-run", "--json", "--bogus"}},
	}
	for _, tc := range usageCases {
		out, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(), tc.args...)
		if err == nil || ExitCode(err) != 2 {
			t.Fatalf("%s: err=%v code=%d stderr=%s", tc.name, err, ExitCode(err), errOut)
		}
		if out != "" {
			t.Fatalf("%s: stdout = %q, want empty", tc.name, out)
		}
		env := decodePromotionEnvelope(t, tc.name, errOut)
		if env.Error.Code != ErrorCodeUsage || env.Error.ExitCode != 2 {
			t.Fatalf("%s: envelope = %+v", tc.name, env.Error)
		}
	}

	// Rollback selection refusal from plan dry-run carries reason.
	out, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@unavailable", "--dry-run", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("unavailable rollback plan err=%v code=%d stdout=%s", err, ExitCode(err), out)
	}
	env := decodePromotionEnvelope(t, "unavailable plan", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusConflict ||
		env.Error.Reason != "rollback_unavailable" {
		t.Fatalf("unavailable plan envelope = %+v", env.Error)
	}

	// Blocked rollback plan prints plan on stdout and validation envelope.
	out, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@blocked", "--dry-run", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("blocked rollback plan err=%v code=%d", err, ExitCode(err))
	}
	var blocked client.PromotionPlan
	if err := json.Unmarshal([]byte(out), &blocked); err != nil || blocked.Action != "rollback" ||
		blocked.Applyable || len(blocked.Blocking) == 0 {
		t.Fatalf("blocked rollback plan stdout = %s err=%v", out, err)
	}
	env = decodePromotionEnvelope(t, "blocked plan", errOut)
	if env.Error.Code != ErrorCodeValidation || env.Error.ExitCode != 1 || env.Error.Status != 0 ||
		len(env.Error.Blocking) == 0 {
		t.Fatalf("blocked rollback envelope = %+v", env.Error)
	}

	// Daemon 409 rollback_unavailable and destination conflict map to
	// api_error with reason and additive fields.
	_, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@unavailable", "--expect-head", "1111222233334444", "--idempotency-key", "rb-unavail-key", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("unavailable apply err=%v", err)
	}
	env = decodePromotionEnvelope(t, "unavailable apply", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusConflict ||
		env.Error.Reason != "rollback_unavailable" || env.Error.IdempotencyKey != "rb-unavail-key" {
		t.Fatalf("unavailable apply envelope = %+v", env.Error)
	}
	_, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@conflict", "--promotion", promoID, "--expect-head", "1111222233334444",
		"--idempotency-key", "rb-conflict-key", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("conflict apply err=%v", err)
	}
	env = decodePromotionEnvelope(t, "conflict apply", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusConflict ||
		env.Error.Reason != "destination_head_changed" || env.Error.PromotionID != promotionCLIPromotionID("rb-conflict-key") ||
		env.Error.IdempotencyKey != "rb-conflict-key" || env.Error.ExpectedDestinationHead != "aaaabbbbccccdddd" ||
		env.Error.CurrentDestinationHead != "eeeeffff00001111" {
		t.Fatalf("conflict apply envelope = %+v", env.Error)
	}

	// Source-empty rejection carries blocking evidence.
	_, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@blocked", "--expect-head", "1111222233334444", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("blocked apply err=%v", err)
	}
	env = decodePromotionEnvelope(t, "blocked apply", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusUnprocessableEntity ||
		env.Error.Reason != "source_empty" || len(env.Error.Blocking) == 0 {
		t.Fatalf("blocked apply envelope = %+v", env.Error)
	}

	// Ambiguous 5xx names the generated retry key and redacts credentials.
	_, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@servererror", "--expect-head", "1111222233334444", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("500 err=%v", err)
	}
	env = decodePromotionEnvelope(t, "500", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusInternalServerError ||
		env.Error.IdempotencyKey == "" || !strings.Contains(env.Error.Message, env.Error.IdempotencyKey) {
		t.Fatalf("500 envelope = %+v", env.Error)
	}
	SetAuth("sandman", "s3cr3t-auth-pass")
	_, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@servererror", "--expect-head", "1111222233334444", "--json")
	if err == nil {
		t.Fatal("expected server error")
	}
	if strings.Contains(errOut, "s3cr3t-auth-pass") || !strings.Contains(errOut, "[REDACTED]") {
		t.Fatalf("rollback credential was not redacted: %s", errOut)
	}
	SetAuth("", "")

	// Unreachable daemon maps to daemon_unreachable with generated key.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedAddr := closed.URL
	closed.Close()
	SetAddr(strings.TrimPrefix(closedAddr, "http://"))
	_, errOut, err = runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--expect-head", "1111222233334444", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("unreachable err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "unreachable", errOut)
	if env.Error.Code != ErrorCodeUnreachable || env.Error.IdempotencyKey == "" ||
		!strings.Contains(env.Error.Message, env.Error.IdempotencyKey) {
		t.Fatalf("unreachable envelope = %+v", env.Error)
	}
}
