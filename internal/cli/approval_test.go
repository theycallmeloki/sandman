package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/approvals"
)

type approvalCLICapture struct {
	Create  []client.ApprovalCreateRequest
	Decide  []client.ApprovalDecisionRequest
	Actions []client.ApprovalActionRequest
	Apply   []client.PromotionApplyRequest
	Path    string
}

func approvalCLIServer(t *testing.T) (*httptest.Server, *approvalCLICapture) {
	t.Helper()
	cap := &approvalCLICapture{}
	rec := client.ApprovalRecord{
		SchemaVersion:  client.ApprovalSchemaVersion,
		ID:             approvals.ApprovalID("cli-key"),
		IdempotencyKey: "cli-key",
		Action:         "promote",
		Destination:    client.ApprovalDestination{Ref: "data@production", Repo: "data", Branch: "production"},
		Status:         client.ApprovalStatusPending,
		PolicyHash:     strings.Repeat("a", 64),
		EvidenceDigest: strings.Repeat("b", 64),
		PlanHash:       strings.Repeat("c", 64),
		ApprovalHash:   strings.Repeat("d", 64),
		RequesterID:    "alice",
		ExpiresAt:      "2026-12-23T00:00:00Z",
		CreatedAt:      "2026-12-22T00:00:00Z",
		Stages: []client.ApprovalStage{{
			ID: "data-owner", RequiredApprovals: 1, Status: client.ApprovalStageActive,
			Approvers: client.WorkspaceApprovalApprovers{Permissions: []string{"promote.approve"}},
			Decisions: []client.ApprovalDecision{},
		}},
		RiskFindings: []client.ApprovalRiskFinding{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/promotions/approvals", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			var req client.ApprovalCreateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad request","code":"invalid_request"}`))
				return
			}
			cap.Create = append(cap.Create, req)
			_ = json.NewEncoder(w).Encode(rec)
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(client.ApprovalList{SchemaVersion: 1, Approvals: []client.ApprovalRecord{rec}})
		}
	})
	mux.HandleFunc("/api/v1/promotions/approvals/by-key/", func(w http.ResponseWriter, r *http.Request) {
		cap.Path = r.URL.Path
		_ = json.NewEncoder(w).Encode(rec)
	})
	mux.HandleFunc("/api/v1/promotions/approvals/", func(w http.ResponseWriter, r *http.Request) {
		cap.Path = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/decisions"):
			var req client.ApprovalDecisionRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad request","code":"invalid_request"}`))
				return
			}
			cap.Decide = append(cap.Decide, req)
			rec.Status = client.ApprovalStatusApproved
			_ = json.NewEncoder(w).Encode(rec)
		case strings.HasSuffix(r.URL.Path, "/cancel"), strings.HasSuffix(r.URL.Path, "/revoke"):
			var req client.ApprovalActionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			cap.Actions = append(cap.Actions, req)
			_ = json.NewEncoder(w).Encode(rec)
		default:
			_ = json.NewEncoder(w).Encode(rec)
		}
	})
	mux.HandleFunc("/api/v1/promotions", func(w http.ResponseWriter, r *http.Request) {
		var req client.PromotionApplyRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		cap.Apply = append(cap.Apply, req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.PromotionRecord{SchemaVersion: 1, ID: "promo-x", Status: "completed", Replayed: true})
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

func TestPromoteApprovalCLICommands(t *testing.T) {
	_, cap := approvalCLIServer(t)
	parent := newPromoteCmd()
	found := false
	for _, c := range parent.Commands() {
		if c.Name() == "approval" {
			found = true
		}
	}
	if !found {
		t.Fatal("promote command missing approval subcommand")
	}
	out, errOut, err := runJSONContractCommand(t, newPromoteApprovalRequestCmd(),
		"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd",
		"--idempotency-key", "cli-key", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("approval request --json: err=%v stderr=%s", err, errOut)
	}
	if len(cap.Create) != 1 || cap.Create[0].Action != "promote" || cap.Create[0].Source != "data@staging" ||
		cap.Create[0].Destination != "data@production" || cap.Create[0].ExpectedDestinationHead != "aaaabbbbccccdddd" ||
		cap.Create[0].IdempotencyKey != "cli-key" {
		t.Fatalf("create request = %+v", cap.Create)
	}
	rawObj := decodeJSONObject(t, "approval request", out)
	assertSchemaVersion(t, "approval request", rawObj, client.ApprovalSchemaVersion)

	// Human show accepts an idempotency key and prints stage/risk evidence.
	out, errOut, err = runJSONContractCommand(t, newPromoteApprovalShowCmd(), "cli-key")
	if err != nil || errOut != "" || !strings.Contains(out, "approval: id="+approvals.ApprovalID("cli-key")) ||
		!strings.Contains(out, "- data-owner") {
		t.Fatalf("approval show human: out=%s errOut=%s err=%v", out, errOut, err)
	}
	if !strings.HasSuffix(cap.Path, "/by-key/cli-key") {
		t.Fatalf("show by key path = %q", cap.Path)
	}

	// Approve and reject carry stage/decision/reason/idempotency key.
	if _, _, err := runJSONContractCommand(t, newPromoteApprovalDecideCmd("approve"),
		approvals.ApprovalID("cli-key"), "--stage", "data-owner", "--reason", "ok",
		"--idempotency-key", "decision-key", "--json"); err != nil {
		t.Fatalf("approval approve: %v", err)
	}
	if _, _, err := runJSONContractCommand(t, newPromoteApprovalDecideCmd("reject"),
		approvals.ApprovalID("cli-key"), "--stage", "data-owner", "--reason", "no",
		"--idempotency-key", "reject-key", "--json"); err != nil {
		t.Fatalf("approval reject: %v", err)
	}
	if len(cap.Decide) != 2 || cap.Decide[0].Decision != "approve" || cap.Decide[0].Stage != "data-owner" ||
		cap.Decide[0].IdempotencyKey != "decision-key" || cap.Decide[1].Decision != "reject" {
		t.Fatalf("decision requests = %+v", cap.Decide)
	}

	if _, _, err := runJSONContractCommand(t, newPromoteApprovalCancelCmd(),
		approvals.ApprovalID("cli-key"), "--reason", "done", "--json"); err != nil {
		t.Fatalf("approval cancel: %v", err)
	}
	if _, _, err := runJSONContractCommand(t, newPromoteApprovalRevokeCmd(),
		approvals.ApprovalID("cli-key"), "--reason", "policy", "--json"); err != nil {
		t.Fatalf("approval revoke: %v", err)
	}
	if len(cap.Actions) != 2 || cap.Actions[0].Reason != "done" || cap.Actions[1].Reason != "policy" {
		t.Fatalf("action requests = %+v", cap.Actions)
	}

	// Apply and rollback propagate the additive approval reference flags.
	if out, errOut, err := runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd",
		"--approval", approvals.ApprovalID("cli-key"), "--expect-approval", strings.Repeat("d", 64),
		"--idempotency-key", "apply-key", "--json"); err != nil || errOut != "" {
		t.Fatalf("apply with approval: out=%s errOut=%s err=%v", out, errOut, err)
	} else if len(cap.Apply) != 1 || cap.Apply[0].ApprovalID != approvals.ApprovalID("cli-key") ||
		cap.Apply[0].ExpectedApprovalHash != strings.Repeat("d", 64) {
		t.Fatalf("apply approval fields = %+v", cap.Apply)
	}
	if out, errOut, err := runJSONContractCommand(t, newPromoteRollbackCmd(),
		"data@production", "--expect-head", "aaaabbbbccccdddd",
		"--approval", approvals.ApprovalID("cli-key"), "--expect-approval", strings.Repeat("d", 64),
		"--idempotency-key", "rollback-key", "--json"); err != nil || errOut != "" {
		t.Fatalf("rollback with approval: out=%s errOut=%s err=%v", out, errOut, err)
	} else if len(cap.Apply) != 2 || cap.Apply[1].Action != "rollback" ||
		cap.Apply[1].ApprovalID != approvals.ApprovalID("cli-key") {
		t.Fatalf("rollback approval fields = %+v", cap.Apply)
	}

	// Usage errors for malformed approval flags stay exit code 2.
	_, errOut, err = runJSONContractCommand(t, newPromoteApplyCmd(),
		"data@staging", "--to", "data@production", "--expect-head", "aaaabbbbccccdddd",
		"--approval", "not-an-approval", "--json")
	if err == nil || ExitCode(err) != 2 || !strings.Contains(errOut, `"code": "usage_error"`) {
		t.Fatalf("malformed approval flag: err=%v stderr=%s", err, errOut)
	}
}
