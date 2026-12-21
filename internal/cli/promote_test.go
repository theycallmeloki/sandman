package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

type promotionCLICapture struct {
	Calls []client.PromotionPlanRequest
}

func promotionCLIPlan(applyable bool) client.PromotionPlan {
	plan := client.PromotionPlan{
		SchemaVersion:    client.PromotionSchemaVersion,
		DryRun:           true,
		Action:           "promote",
		PlanHash:         "6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
		ValidationPolicy: "require",
		AllowEmpty:       false,
		Source: client.PromotionRevision{
			Ref: "data@staging", Repo: "data", Branch: "staging",
			Commit: "1111222233334444", OriginBranch: "staging",
			Parent: "0000111122223333", Description: "training split",
			CreatedAt: "2026-12-16T12:00:00Z", Finished: true, Empty: false,
		},
		Destination: client.PromotionDestination{
			Ref: "data@production", Repo: "data", Branch: "production",
			OpenCommits: []string{"open-commit-1"},
		},
		ExpectedDestinationHead: "aaaabbbbccccdddd",
		ResultRevision:          "1111222233334444",
		RollbackRevision:        new("aaaabbbbccccdddd"),
		NoChanges:               false,
		Applyable:               applyable,
		Blocking:                []client.PromotionBlocking{},
		Warnings:                []string{"destination branch has 1 open commit(s): open-commit-1; finishing them after expansion requires rebase"},
		Diff: client.PromotionDiff{
			BaseRevision: "aaaabbbbccccdddd",
			HeadRevision: "1111222233334444",
			BaseBytes:    100,
			HeadBytes:    160,
			DeltaBytes:   60,
			Counts:       client.PromotionDiffCounts{Added: 1, Modified: 1, Deleted: 0},
			TotalChanges: 2,
			Truncated:    false,
			Files: []client.PromotionDiffFile{
				{Path: "/labels.csv", Change: "added", NewHash: "newhash-labels", BaseSize: 0, NewSize: 40, DeltaBytes: 40},
				{Path: "/train.csv", Change: "modified", BaseHash: "oldhash-train", NewHash: "newhash-train", BaseSize: 100, NewSize: 120, DeltaBytes: 20},
			},
		},
		Provenance: client.PromotionProvenance{
			SourceCommit:       "1111222233334444",
			RecordedProvenance: []string{"2222333344445555"},
			ProducerJobs: []client.PromotionProducerJob{{
				JobID: "node-job-0001", Pipeline: "train", PipelineVersion: 2,
				SpecCommit: "spec-1", ExecutionPlanHash: "plan-hash-example",
				ManifestID: "manifest-example", ManifestAvailable: true,
				State: "success", OutputCommit: "1111222233334444",
				Image: "python:3.12-slim", ImageDigest: new("sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
				InputBindings: []client.PromotionInputBinding{{
					Path: []int{0}, Key: "training", Repo: "raw", Branch: "master", Commit: "2222333344445555",
				}},
				InputCommits: []string{"2222333344445555"},
				Finished:     "2026-12-16T12:00:00Z",
				Eligible:     true,
				AssessmentID: "ra-producer-0001", AssessmentHash: "assessment-hash-0001",
				AssessmentOrigin: "persisted", Classification: "production_ready", ProductionEligible: true,
			}},
			Complete:    true,
			Unavailable: []client.PromotionGap{},
		},
		Validation: client.PromotionValidation{
			Policy:   "require",
			Outcome:  "passed",
			Revision: "1111222233334444",
			Checks: []client.PromotionCheck{{
				ID: "requiredPaths", Kind: "quality", Pipeline: "train", Required: true,
				Status: "passed", Reason: "all required paths present",
				Evidence: client.PromotionEvidence{
					JobID: "node-job-0001", OutputCommit: "1111222233334444",
					ManifestID: "manifest-example", CheckID: "requiredPaths", State: "passed",
				},
			}},
			Overridden: false,
		},
		Downstream: []client.PromotionDownstreamEntry{
			{
				Pipeline: "serve", Role: "direct", Hop: 0, Repo: "data", Branch: "production",
				State: "running", Stopped: false, WillTrigger: true,
				InputKeys: []string{"production_data"}, EstimatedJobs: 1,
			},
			{
				Pipeline: "report", Role: "downstream", Hop: 1, Repo: "serve", Branch: "master",
				State: "running", Stopped: false, WillTrigger: true, Reason: "",
				InputKeys: []string{}, EstimatedJobs: 1,
			},
		},
		DownstreamSummary: client.PromotionDownstreamSummary{Direct: 1, Downstream: 1, WillTrigger: 2, EstimatedJobs: 2},
		Delivery: client.PromotionDelivery{
			Key:      "example-delivery-key",
			Existing: false, Notify: true, Action: "create",
		},
	}
	if !applyable {
		plan.Applyable = false
		plan.Validation.Outcome = "failed"
		plan.Validation.Checks = []client.PromotionCheck{{
			ID: "minFiles", Kind: "quality", Pipeline: "train", Required: true,
			Status: "failed", Reason: "output has too few files",
			Evidence: client.PromotionEvidence{JobID: "node-job-0001", CheckID: "minFiles", State: "failed"},
		}}
		plan.Blocking = []client.PromotionBlocking{{
			Code: "validation_failed", Message: "required validation checks failed", CheckIDs: []string{"minFiles"},
		}}
		plan.DownstreamSummary.WillTrigger = 0
		plan.DownstreamSummary.EstimatedJobs = 0
		plan.Downstream[0].WillTrigger = false
		plan.Downstream[0].EstimatedJobs = 0
		plan.Downstream[0].Reason = "validation blocked"
		plan.Downstream[1].WillTrigger = false
		plan.Downstream[1].EstimatedJobs = 0
		plan.Downstream[1].Reason = "validation blocked"
	}
	return plan
}

func promotionCLITestServer(t *testing.T) (*httptest.Server, *promotionCLICapture) {
	t.Helper()
	cap := &promotionCLICapture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/promotions/plan", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "method not allowed"})
			return
		}
		var req client.PromotionPlanRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid request body", "code": "invalid_request"})
			return
		}
		cap.Calls = append(cap.Calls, req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Source {
		case "data@missing":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "source revision \"missing\" not found in repo \"data\"", "code": "source_not_found",
			})
		case "data@evidence":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "source revision evidence is unavailable: source_blob abc123", "code": "source_evidence_unavailable",
				"details": []client.PromotionGap{{
					Item: "source_blob", ID: "abc123", Pipeline: "", Reason: "blob is not readable",
				}},
			})
		case "data@blocked":
			plan := promotionCLIPlan(false)
			plan.ValidationPolicy = req.ValidationPolicy
			if plan.ValidationPolicy == "" {
				plan.ValidationPolicy = "require"
			}
			_ = json.NewEncoder(w).Encode(plan)
		case "data@servererror":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "leaked s3cr3t-auth-pass in daemon failure", "code": "internal_error",
			})
		default:
			plan := promotionCLIPlan(true)
			plan.ValidationPolicy = req.ValidationPolicy
			if plan.ValidationPolicy == "" {
				plan.ValidationPolicy = "require"
			}
			plan.AllowEmpty = req.AllowEmpty
			_ = json.NewEncoder(w).Encode(plan)
		}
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

func TestPromotePlanCLIJSONAndHuman(t *testing.T) {
	_, cap := promotionCLITestServer(t)

	parent := newPromoteCmd()
	if parent.Name() != "promote" {
		t.Fatalf("promote command name = %q", parent.Name())
	}
	foundPlan := false
	for _, c := range parent.Commands() {
		if c.Name() == "plan" {
			foundPlan = true
		}
	}
	if !foundPlan {
		t.Fatalf("promote command has no plan subcommand")
	}

	out, errOut, err := runJSONContractCommand(t, newPromotePlanCmd(),
		"data@staging", "--to", "data@production", "--json",
		"--validation-policy", "advisory", "--allow-empty", "--max-diff-files", "25")
	if err != nil || errOut != "" {
		t.Fatalf("promote plan --json: err=%v stderr=%s", err, errOut)
	}
	if len(cap.Calls) != 1 {
		t.Fatalf("server calls = %d", len(cap.Calls))
	}
	gotReq := cap.Calls[0]
	if gotReq.Action != "promote" || gotReq.Source != "data@staging" || gotReq.Destination != "data@production" ||
		gotReq.ValidationPolicy != "advisory" || !gotReq.AllowEmpty || gotReq.MaxDiffFiles != 25 {
		t.Fatalf("request = %+v", gotReq)
	}
	raw := decodeJSONObject(t, "promote plan", out)
	assertSchemaVersion(t, "promote plan", raw, client.PromotionSchemaVersion)
	for _, key := range []string{
		"schemaVersion", "dryRun", "action", "planHash", "validationPolicy", "allowEmpty",
		"source", "destination", "expectedDestinationHead", "resultRevision", "rollbackRevision",
		"noChanges", "applyable", "blocking", "warnings", "diff", "provenance", "validation",
		"downstream", "downstreamSummary", "delivery",
	} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("promote plan JSON missing %q", key)
		}
	}
	if strings.TrimSpace(string(raw["blocking"])) != "[]" {
		t.Fatalf("blocking = %s, want []", raw["blocking"])
	}
	for _, key := range []string{"warnings", "downstream"} {
		if !strings.HasPrefix(strings.TrimSpace(string(raw[key])), "[") {
			t.Fatalf("%s = %s, want a JSON array", key, raw[key])
		}
	}
	var decoded client.PromotionPlan
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if decoded.PlanHash != "6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d" ||
		decoded.Source.Ref != "data@staging" || decoded.ExpectedDestinationHead != "aaaabbbbccccdddd" ||
		decoded.RollbackRevision == nil || *decoded.RollbackRevision != "aaaabbbbccccdddd" {
		t.Fatalf("decoded plan = %+v", decoded)
	}
	pj := decoded.Provenance.ProducerJobs[0]
	if pj.AssessmentID != "ra-producer-0001" || pj.AssessmentHash != "assessment-hash-0001" ||
		pj.AssessmentOrigin != "persisted" || pj.Classification != "production_ready" || !pj.ProductionEligible {
		t.Fatalf("decoded producer assessment = %+v", pj)
	}
	var provRaw map[string]any
	if err := json.Unmarshal(raw["provenance"], &provRaw); err != nil {
		t.Fatalf("promote plan provenance JSON: %v", err)
	}
	producersRaw, ok := provRaw["producerJobs"].([]any)
	if !ok || len(producersRaw) != 1 {
		t.Fatalf("provenance producerJobs JSON = %v", provRaw["producerJobs"])
	}
	prodDoc := producersRaw[0].(map[string]any)
	if prodDoc["assessmentId"] != "ra-producer-0001" || prodDoc["assessmentHash"] != "assessment-hash-0001" ||
		prodDoc["assessmentOrigin"] != "persisted" || prodDoc["classification"] != "production_ready" ||
		prodDoc["productionEligible"] != true {
		t.Fatalf("producer assessment JSON = %v", prodDoc)
	}

	// Human output renders the same plan values.
	human, errOut, err := runJSONContractCommand(t, newPromotePlanCmd(),
		"data@staging", "--to", "data@production", "--max-diff-files", "25")
	if err != nil || errOut != "" {
		t.Fatalf("promote plan human: err=%v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"promotion plan: promote (dry-run, applyable=true)",
		"source: data@staging", "commit=1111222233334444",
		"destination: data@production", "expected head: aaaabbbbccccdddd",
		"result revision: 1111222233334444", "rollback revision: aaaabbbbccccdddd",
		"plan hash: 6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
		"diff: base=aaaabbbbccccdddd head=1111222233334444 totalChanges=2 added=1 modified=1 deleted=0",
		"size: base=100 head=160 delta=+60 bytes",
		"/labels.csv", "/train.csv",
		"provenance: sourceCommit=1111222233334444 complete=true producers=1 gaps=0",
		"producer job node-job-0001 pipeline=train", "manifest-example",
		"assessmentOrigin=persisted assessmentId=ra-producer-0001 assessmentHash=assessment-hash-0001 classification=production_ready productionEligible=true",
		"validation: policy=require outcome=passed", "[passed] quality requiredPaths",
		"downstream: direct=1 downstream=1 willTrigger=2 estimatedJobs=2",
		"direct hop=0 pipeline=serve", "downstream hop=1 pipeline=report", "delivery: key=example-delivery-key", "action=create",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}

	// applyable:false prints the plan on stdout and a validation_failed
	// envelope on stderr, exit 1.
	out, errOut, err = runJSONContractCommand(t, newPromotePlanCmd(),
		"data@blocked", "--to", "data@production", "--json")
	if err == nil {
		t.Fatal("applyable:false plan unexpectedly succeeded")
	}
	if ExitCode(err) != 1 {
		t.Fatalf("applyable:false exit code = %d, want 1", ExitCode(err))
	}
	blockedRaw := decodeJSONObject(t, "blocked plan", out)
	var blocked client.PromotionPlan
	if err := json.Unmarshal([]byte(out), &blocked); err != nil || blocked.Applyable || len(blocked.Blocking) != 1 || blocked.Blocking[0].Code != "validation_failed" {
		t.Fatalf("blocked plan stdout = %s (err=%v)", out, err)
	}
	_ = blockedRaw
	env := decodePromotionEnvelope(t, "applyable:false", errOut)
	if env.Error.Code != ErrorCodeValidation || env.Error.ExitCode != 1 || env.Error.Status != 0 ||
		len(env.Error.Blocking) != 1 || env.Error.Blocking[0].Code != "validation_failed" {
		t.Fatalf("applyable:false envelope = %+v", env.Error)
	}
	if !strings.Contains(env.Error.Message, "not applyable") || !strings.Contains(env.Error.Message, "validation_failed") {
		t.Fatalf("applyable:false message = %q", env.Error.Message)
	}

	// Human applyable:false prints plan and human blocking line.
	humanBlocked, humanErr, err := runJSONContractCommand(t, newPromotePlanCmd(),
		"data@blocked", "--to", "data@production")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("human blocked plan err=%v code=%d", err, ExitCode(err))
	}
	if !strings.Contains(humanBlocked, "applyable=false") || !strings.Contains(humanBlocked, "blocking:") {
		t.Fatalf("human blocked plan = %s", humanBlocked)
	}
	if !strings.Contains(humanErr, "sandman: promotion plan is not applyable") {
		t.Fatalf("human blocked stderr = %q", humanErr)
	}
}

type promotionCLIErrorEnvelope struct {
	SchemaVersion int `json:"schemaVersion"`
	Error         struct {
		Code                    string                     `json:"code"`
		Message                 string                     `json:"message"`
		ExitCode                int                        `json:"exitCode"`
		Status                  int                        `json:"status,omitempty"`
		Reason                  string                     `json:"reason,omitempty"`
		PromotionID             string                     `json:"promotionId,omitempty"`
		IdempotencyKey          string                     `json:"idempotencyKey,omitempty"`
		ExpectedDestinationHead string                     `json:"expectedDestinationHead,omitempty"`
		CurrentDestinationHead  string                     `json:"currentDestinationHead,omitempty"`
		Blocking                []client.PromotionBlocking `json:"blocking,omitempty"`
		Details                 []client.PromotionGap      `json:"details,omitempty"`
	} `json:"error"`
}

func decodePromotionEnvelope(t *testing.T, label, raw string) promotionCLIErrorEnvelope {
	t.Helper()
	var env promotionCLIErrorEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("%s stderr is not a JSON envelope: %v\n%s", label, err, raw)
	}
	if env.SchemaVersion != JSONErrorSchemaVersion {
		t.Fatalf("%s envelope schemaVersion = %d, want %d", label, env.SchemaVersion, JSONErrorSchemaVersion)
	}
	if env.Error.Message == "" {
		t.Fatalf("%s envelope has empty message", label)
	}
	return env
}

func TestPromotePlanCLIErrorsJSONAndExitCodes(t *testing.T) {
	srv, _ := promotionCLITestServer(t)

	usageCases := []struct {
		name string
		args []string
	}{
		{"missing --to", []string{"data@staging", "--json"}},
		{"invalid source", []string{"badref", "--to", "data@production", "--json"}},
		{"invalid destination", []string{"data@staging", "--to", "data@production:path", "--json"}},
		{"invalid policy", []string{"data@staging", "--to", "data@production", "--validation-policy", "strict", "--json"}},
		{"zero max diff", []string{"data@staging", "--to", "data@production", "--max-diff-files", "0", "--json"}},
		{"unknown flag", []string{"data@staging", "--to", "data@production", "--json", "--bogus"}},
	}
	for _, tc := range usageCases {
		out, errOut, err := runJSONContractCommand(t, newPromotePlanCmd(), tc.args...)
		if err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
		if ExitCode(err) != 2 {
			t.Fatalf("%s: exit code = %d, want 2 (stderr=%s)", tc.name, ExitCode(err), errOut)
		}
		if out != "" {
			t.Fatalf("%s: stdout = %q, want empty", tc.name, out)
		}
		env := decodePromotionEnvelope(t, tc.name, errOut)
		if env.Error.Code != ErrorCodeUsage || env.Error.ExitCode != 2 || env.Error.Status != 0 {
			t.Fatalf("%s: envelope = %+v", tc.name, env.Error)
		}
	}

	// Daemon 409 source_evidence_unavailable maps to api_error with reason
	// and structured details.
	_, errOut, err := runJSONContractCommand(t, newPromotePlanCmd(),
		"data@evidence", "--to", "data@production", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("evidence error err=%v code=%d", err, ExitCode(err))
	}
	env := decodePromotionEnvelope(t, "evidence", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.ExitCode != 1 || env.Error.Status != http.StatusConflict ||
		env.Error.Reason != "source_evidence_unavailable" || len(env.Error.Details) != 1 ||
		env.Error.Details[0].Item != "source_blob" || env.Error.Details[0].ID != "abc123" {
		t.Fatalf("evidence envelope = %+v", env.Error)
	}
	if !strings.Contains(env.Error.Message, "promote plan:") || !strings.Contains(env.Error.Message, "source_blob") {
		t.Fatalf("evidence message = %q", env.Error.Message)
	}

	// Daemon 404 maps to not_found.
	_, errOut, err = runJSONContractCommand(t, newPromotePlanCmd(),
		"data@missing", "--to", "data@production", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("missing error err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "missing", errOut)
	if env.Error.Code != ErrorCodeNotFound || env.Error.Status != http.StatusNotFound ||
		env.Error.Reason != "source_not_found" {
		t.Fatalf("missing envelope = %+v", env.Error)
	}

	// Daemon 500 maps to api_error with status preserved.
	_, errOut, err = runJSONContractCommand(t, newPromotePlanCmd(),
		"data@servererror", "--to", "data@production", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("500 error err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "500", errOut)
	if env.Error.Code != ErrorCodeAPI || env.Error.Status != http.StatusInternalServerError {
		t.Fatalf("500 envelope = %+v", env.Error)
	}

	// Connection failure maps to daemon_unreachable and names the daemon.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedAddr := closed.URL
	closed.Close()
	SetAddr(strings.TrimPrefix(closedAddr, "http://"))
	_, errOut, err = runJSONContractCommand(t, newPromotePlanCmd(),
		"data@staging", "--to", "data@production", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("unreachable error err=%v code=%d", err, ExitCode(err))
	}
	env = decodePromotionEnvelope(t, "unreachable", errOut)
	if env.Error.Code != ErrorCodeUnreachable || env.Error.ExitCode != 1 {
		t.Fatalf("unreachable envelope = %+v", env.Error)
	}
	if !strings.Contains(env.Error.Message, "daemon not reachable") {
		t.Fatalf("unreachable message = %q", env.Error.Message)
	}

	// Configured credentials are never echoed in stdout or stderr.
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("sandman", "s3cr3t-auth-pass")
	_, errOut, err = runJSONContractCommand(t, newPromotePlanCmd(),
		"data@servererror", "--to", "data@production", "--json")
	if err == nil {
		t.Fatal("expected server error")
	}
	if strings.Contains(errOut, "s3cr3t-auth-pass") || !strings.Contains(errOut, "[REDACTED]") {
		t.Fatalf("credential was not redacted: %s", errOut)
	}
}
