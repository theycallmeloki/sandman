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
	Calls []client.PromotionApplyRequest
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
	mux.HandleFunc("POST /api/v1/promotions", func(w http.ResponseWriter, r *http.Request) {
		var req client.PromotionApplyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body", "code": "invalid_request"})
			return
		}
		cap.Calls = append(cap.Calls, req)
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
