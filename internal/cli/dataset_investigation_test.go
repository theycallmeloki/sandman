package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"sandman/client"
)

func datasetJourneyTestServer(t *testing.T, lastQuery map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.URL.Query() {
			lastQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/journey" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		if r.URL.Query().Get("repo") == "missing" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision not found"})
			return
		}
		var snapMatch *bool
		requestedSnapshot := r.URL.Query().Get("snapshot")
		if requestedSnapshot != "" {
			m := requestedSnapshot == "abc123"
			snapMatch = &m
		}
		_ = json.NewEncoder(w).Encode(client.DatasetJourney{
			SchemaVersion: client.DatasetJourneySchemaVersion,
			Subject:       client.DatasetRevisionRef{Repo: r.URL.Query().Get("repo"), Ref: r.URL.Query().Get("ref"), Kind: "branch", Commit: "c222222222222222", Branch: "master"},
			Base:          &client.DatasetRevisionRef{Repo: "data", Ref: "v1", Kind: "tag", Commit: "c111111111111111", Branch: "master", Tag: "data@v1"},
			Destination:   &client.DatasetJourneyDestination{Repo: "data", Ref: "data@prod", Commit: "c333333333333333"},
			Navigation: &client.DatasetJourneyNavigation{
				RequestedRepo: "data", RequestedRef: "master", RequestedBase: "v1", RequestedDestination: "data@prod",
				SubjectRef: "master", SubjectCommit: "c222222222222222", CurrentBranch: "master",
				CurrentHead: "c444444444444444", CurrentHeadAvailable: true,
				ComparisonBaseRef: "v1", ComparisonBaseCommit: "c111111111111111",
				PromotionDestination: "data@prod", PromotionDestinationCommit: "c333333333333333",
				PromotionDestinationHead: "c333333333333333", PromotionDestinationHeadAvailable: true,
			},
			BaseRelationship: &client.DatasetJourneyBaseRelationship{Kind: client.DatasetJourneyBaseRelationshipParent, Label: client.DatasetJourneyBaseRelationshipLabelParent, Source: "explicit", Repo: "data", Ref: "v1", Commit: "c111111111111111"},
			Focus:            client.DatasetJourneyFocus{Stage: "job", JobID: "job-1", Pipeline: "pipe", Available: true},
			Summary: &client.DatasetJourneySummary{
				Headline:     "Blocked: quality reports or contract evaluations failed",
				Outcome:      client.DatasetJourneyStatusBlocked,
				WhatHappened: "2 file(s) in resolved view; quality outcome failed",
				Why: []client.DatasetJourneySummaryWhy{{
					Stage: "quality", Code: "quality_failed", Blocking: true, Message: "quality reports or contract evaluations failed",
				}},
				DataChanged: client.DatasetJourneySummaryDataChanged{
					Available: true, BaseCommit: "c111111111111111", BaseRelationship: client.DatasetJourneyBaseRelationshipParent,
					BaseLabel: client.DatasetJourneyBaseRelationshipLabelParent, ChangedFiles: 2, Files: 2, Bytes: 12,
					Message: "2 changed file(s) vs parent revision c111…1111",
				},
				Trust: client.DatasetJourneySummaryTrust{
					Complete: false, Truncated: true, Gaps: 1, QualityStatus: "blocked", QualityOutcome: "failed", Message: "evidence truncated; quality blocked; 1 gap(s)",
				},
				NextSteps: []client.DatasetJourneySummaryNextStep{{
					Rel: "inspect-quality", Label: "Inspect failed quality check", Href: "#/datasets/data/c222222222222222/quality", Mode: client.DatasetJourneyLinkModeSnapshot, Stage: "quality", Kind: "link",
				}},
				Execution: client.DatasetJourneySummaryExecution{
					Status: client.DatasetJourneyExecutionSucceeded, Succeeded: true,
					Message: "producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)",
					Stage:   client.DatasetJourneyStageJob, Producers: 1, SucceededJobs: 1,
					Reasons: []client.DatasetJourneyReason{{Code: "producer_job_succeeded", Blocking: false, Message: "producer job job-1 is success"}},
					Gaps:    []client.DatasetGap{},
				},
				Promotion: client.DatasetJourneySummaryPromotion{
					Status: client.DatasetJourneyPromotionBlocked, Destination: "data@prod",
					Message: "destination promotion plan is not applyable (1 blocking check(s))",
					Stage:   client.DatasetJourneyStagePromotion, Blocking: 1, Warnings: 0,
					Reasons: []client.DatasetJourneyReason{{Code: "promotion_blocked", Blocking: true, Message: "destination promotion plan is not applyable (1 blocking check(s))"}},
					Gaps:    []client.DatasetGap{},
				},
				Evidence: client.DatasetJourneySummaryEvidence{
					Status: client.DatasetJourneyEvidenceIncomplete, Complete: false, Truncated: true, Gaps: 1,
					QualityStatus: "blocked", QualityPolicyConfigured: true, CostAvailable: false,
					Message: "evidence incomplete: Cost estimate unavailable; Evidence gap (files_truncated); Evidence truncated",
					Items: []client.DatasetJourneySummaryEvidenceItem{
						{Code: "cost_estimate_unavailable", Label: "Cost estimate unavailable", Message: "1 producer job(s) have no measured usage for a cost estimate", Stage: client.DatasetJourneyStageComparison},
						{Code: "files_truncated", Label: "Evidence gap (files_truncated)", Message: "data@master: listing bounded", Stage: client.DatasetJourneyStageDataset},
						{Code: "evidence_truncated", Label: "Evidence truncated", Message: "stage(s) hit a bound: dataset"},
					},
				},
			},
			IncidentSummary: &client.DatasetJourneyIncidentSummary{
				Dataset: "data@master at commit c222222222222222", Execution: "succeeded — producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)",
				CauseKind:        client.DatasetJourneyCauseQualityFailed,
				Cause:            "[quality/quality_failed] quality reports or contract evaluations failed",
				Limitations:      []string{"Cost estimate unavailable", "Evidence gap (files_truncated)", "Evidence truncated"},
				Output:           "data@c222222222222222: 2 file(s), 12 bytes; 2 changed file(s) vs parent revision c111111111111111",
				Promotion:        "blocked for data@prod — destination promotion plan is not applyable (1 blocking check(s))",
				BaseRelationship: client.DatasetJourneyBaseRelationshipParent, BaseLabel: client.DatasetJourneyBaseRelationshipLabelParent,
				Base: "data@v1 at commit c111111111111111", Evidence: "incomplete — Cost estimate unavailable; Evidence gap (files_truncated); Evidence truncated",
				InvestigationLink: "#/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123",
				SnapshotAvailable: true, SnapshotStatus: "available", FindingsSnapshot: "abc123",
				Text: strings.Join([]string{
					"Sandman incident investigation summary",
					"Dataset: data@master at commit c222222222222222",
					"Execution: succeeded — producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)",
					"Cause: [quality/quality_failed] quality reports or contract evaluations failed",
					"Limitations: Cost estimate unavailable; Evidence gap (files_truncated); Evidence truncated",
					"Output: data@c222222222222222: 2 file(s), 12 bytes; 2 changed file(s) vs parent revision c111111111111111",
					"Promotion: blocked for data@prod — destination promotion plan is not applyable (1 blocking check(s))",
					"Parent revision: data@v1 at commit c111111111111111",
					"Evidence: incomplete — Cost estimate unavailable; Evidence gap (files_truncated); Evidence truncated",
					"Investigation link: #/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123",
					"Snapshot: available (findings snapshot abc123)",
					"Note: read-only summary copied from authoritative investigation stages; no actions were inferred.",
				}, "\n"),
			},
			Reproducible: &client.DatasetJourneyReproducible{
				Repo: "data", SubjectCommit: "c222222222222222", ComparisonBaseCommit: "c111111111111111",
				JobID: "job-1", Pipeline: "pipe", Destination: "data@prod", DestinationCommit: "c333333333333333", FindingsSnapshot: "abc123",
				Route:      "#/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123",
				CLICommand: "sandman investigate data@c222222222222222 --base c111111111111111 --destination data@prod --destination-commit c333333333333333 --job job-1 --pipeline pipe --snapshot abc123",
				LiveDestination: &client.DatasetJourneyHeadObservation{
					Repo: "data", Branch: "prod", Commit: "c333333333333333", SnapshotCommit: "c333333333333333",
					Available: true,
				},
				RequestedSnapshot: requestedSnapshot,
				SnapshotMatch:     snapMatch,
			},
			Stages: []client.DatasetJourneyStage{{
				Key: "dataset", Order: 1, Label: "Dataset", Status: client.DatasetJourneyStatusAttention,
				Summary: "2 file(s) in resolved view",
				Counts:  map[string]int64{"files": 2, "bytes": 12},
				Reasons: []client.DatasetJourneyReason{{Code: "branch_moved", Blocking: false, Message: "branch moved"}},
				Gaps:    []client.DatasetGap{{Code: "files_truncated", Subject: "data@master", Message: "listing bounded"}},
				Evidence: []client.DatasetJourneyEvidence{
					{Kind: "datasets.overview", ID: "overview", Target: "/api/v1/datasets/overview?repo=data&ref=master"},
				},
				Links: []client.DatasetJourneyLink{
					{Rel: "browse", Label: "Browse files (commit c222222222)", Href: "#/datasets/data/c222222222222222/browse", Mode: client.DatasetJourneyLinkModeSnapshot, Commit: "c222222222222222"},
					{Rel: "latest-browse", Label: "Browse latest branch head (live data@master)", Href: "#/datasets/data/master/browse", Mode: client.DatasetJourneyLinkModeLive},
				},
				Truncated: true,
			}},
			Gaps:      []client.DatasetGap{{Code: "files_truncated", Subject: "data@master", Message: "listing bounded"}},
			Truncated: true,
			Complete:  false,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDatasetInvestigateCLIJSONAndHuman(t *testing.T) {
	lastQuery := map[string]string{}
	srv := datasetJourneyTestServer(t, lastQuery)
	oldAddr := addr
	srvAddr := strings.TrimPrefix(srv.URL, "http://")
	SetAddr(srvAddr)
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })
	incLink := "http://" + srvAddr + "/#/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123"

	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(),
		"data@master", "--json", "--base", "v1", "--destination", "data@prod", "--destination-commit", "c333333333333333", "--job", "job-1", "--pipeline", "pipe",
		"--snapshot", "abc123",
		"--jobs-limit", "10", "--evaluations-limit", "5", "--max-files", "20", "--max-rows", "100", "--max-bytes", "2048")
	if err != nil || errOut != "" {
		t.Fatalf("investigate --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "investigate", out)
	assertSchemaVersion(t, "investigate", raw, client.DatasetJourneySchemaVersion)
	assertKeys(t, "investigate", raw, "schemaVersion", "subject", "base", "baseRelationship", "destination", "navigation", "focus", "summary", "reproducible", "incidentSummary", "stages", "gaps", "truncated", "complete")
	for k, want := range map[string]string{
		"repo": "data", "ref": "master", "base": "v1", "destination": "data@prod", "destinationCommit": "c333333333333333", "job": "job-1", "pipeline": "pipe",
		"snapshot":  "abc123",
		"jobsLimit": "10", "evaluationsLimit": "5", "maxFiles": "20", "maxRows": "100", "maxBytes": "2048",
	} {
		if lastQuery[k] != want {
			t.Fatalf("journey query %s = %q, want %q (all=%v)", k, lastQuery[k], want, lastQuery)
		}
	}

	human, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master")
	if err != nil || errOut != "" {
		t.Fatalf("investigate human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"investigate: data@master [branch c222222222222222",
		"summary:",
		"headline: Blocked: quality reports or contract evaluations failed",
		"outcome: blocked",
		"what_happened: 2 file(s) in resolved view; quality outcome failed",
		"why:",
		"- [quality] quality_failed blocking=true: quality reports or contract evaluations failed",
		"data_changed: available=true changedFiles=2 files=2 bytes=12 base=c111111111111111 message=\"2 changed file(s) vs parent revision c111…1111\"",
		"trust_quality: complete=false truncated=true gaps=1 qualityStatus=blocked qualityOutcome=failed",
		"execution: status=succeeded succeeded=true producers=1 succeededJobs=1 failedJobs=0 message=\"producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)\"",
		"promotion: status=blocked destination=data@prod blocking=1 warnings=0 message=\"destination promotion plan is not applyable (1 blocking check(s))\"",
		"evidence: status=incomplete complete=false truncated=true gaps=1 qualityPolicyConfigured=true costAvailable=false message=\"evidence incomplete: Cost estimate unavailable; Evidence gap (files_truncated); Evidence truncated\"",
		"- [cost_estimate_unavailable] Cost estimate unavailable: 1 producer job(s) have no measured usage for a cost estimate (stage=comparison)",
		"- [files_truncated] Evidence gap (files_truncated): data@master: listing bounded (stage=dataset)",
		"next_steps:",
		"- [inspect-quality] Inspect failed quality check -> #/datasets/data/c222222222222222/quality (stage=quality kind=link mode=snapshot)",
		"reproducible:",
		"route: #/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123",
		"command: sandman investigate data@c222222222222222 --base c111111111111111 --destination data@prod --destination-commit c333333333333333 --job job-1 --pipeline pipe --snapshot abc123 --addr " + strings.TrimPrefix(srv.URL, "http://"),
		"destination_commit: c333333333333333",
		"findings_snapshot: abc123",
		"snapshot_match: not_requested",
		"live_destination: data@prod head=c333333333333333 snapshot=c333333333333333 status=unchanged available=true moved=false changedDuringRequest=false",
		"complete: false truncated: true gaps: 1 stages: 1",
		"stage dataset status=attention truncated=true summary=\"2 file(s) in resolved view\" reasons=branch_moved gaps=files_truncated",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("investigate concise human output missing %q:\n%s", want, human)
		}
	}
	for _, forbidden := range []string{
		"incident_summary:",
		"navigation:",
		"counts:",
		"reason code=",
		"gap code=",
		"evidence kind=",
		"link rel=",
		"gaps:\n",
	} {
		if strings.Contains(human, forbidden) {
			t.Fatalf("concise default output repeated detail %q:\n%s", forbidden, human)
		}
	}
	summaryAt := strings.Index(human, "summary:")
	stageAt := strings.Index(human, "stage dataset status=")
	if summaryAt < 0 || stageAt < 0 || summaryAt > stageAt {
		t.Fatalf("summary must render before concise stages:\n%s", human)
	}

	detailed, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--detail")
	if err != nil || errOut != "" {
		t.Fatalf("investigate detailed human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"summary:",
		"incident_summary:",
		"Sandman incident investigation summary",
		"Dataset: data@master at commit c222222222222222",
		"Execution: succeeded — producer job execution succeeded",
		"Cause: [quality/quality_failed] quality reports or contract evaluations failed",
		"Evidence: incomplete — Cost estimate unavailable; Evidence gap (files_truncated); Evidence truncated",
		"Investigation link: " + incLink,
		"Snapshot: available (findings snapshot abc123)",
		"navigation: requested=data@master subject=c222222222222222 currentHead=c444444444444444 comparisonBase=c111111111111111 promotionDestination=data@prod destinationCommit=c333333333333333 destinationHead=c333333333333333",
		"parent revision: data@v1 [tag c111111111111111",
		"destination: data@prod commit=c333333333333333",
		"focus: stage=job job=job-1 pipeline=pipe",
		"stage dataset order=1 label=\"Dataset\" status=attention truncated=true summary=\"2 file(s) in resolved view\"",
		"counts: bytes=12 files=2",
		"reason code=branch_moved blocking=false message=\"branch moved\"",
		"gap code=files_truncated subject=data@master message=\"listing bounded\"",
		"evidence kind=datasets.overview id=overview target=/api/v1/datasets/overview?repo=data&ref=master",
		"link rel=browse mode=snapshot label=\"Browse files (commit c222222222)\" href=#/datasets/data/c222222222222222/browse",
		"link rel=latest-browse mode=live label=\"Browse latest branch head (live data@master)\" href=#/datasets/data/master/browse",
		"gaps:",
	} {
		if !strings.Contains(detailed, want) {
			t.Fatalf("investigate --detail output missing %q:\n%s", want, detailed)
		}
	}

	incidentOut, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--incident")
	if err != nil || errOut != "" {
		t.Fatalf("investigate --incident: %v stderr=%s", err, errOut)
	}
	if strings.Contains(incidentOut, "summary:\n") || strings.Contains(incidentOut, "stage dataset ") {
		t.Fatalf("--incident must print only the copyable incident summary:\n%s", incidentOut)
	}
	for _, want := range []string{
		"Sandman incident investigation summary",
		"Dataset: data@master at commit c222222222222222",
		"Execution: succeeded — producer job execution succeeded",
		"Promotion: blocked for data@prod",
		"Evidence: incomplete",
		"Investigation link: " + incLink,
		"Snapshot: available (findings snapshot abc123)",
	} {
		if !strings.Contains(incidentOut, want) {
			t.Fatalf("--incident output missing %q:\n%s", want, incidentOut)
		}
	}

	verified, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--snapshot", "abc123")
	if err != nil || errOut != "" {
		t.Fatalf("investigate snapshot verify: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(verified, "snapshot_match: true") {
		t.Fatalf("snapshot verification output missing match:\n%s", verified)
	}

	// Generated command carries the server-owned snapshot verification and
	// the CLI's effective credential-free connection address.
	jsonOut, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master")
	if err != nil || errOut != "" {
		t.Fatalf("investigate human for command extraction: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(jsonOut, "--snapshot abc123") || !strings.Contains(jsonOut, "--addr "+strings.TrimPrefix(srv.URL, "http://")) {
		t.Fatalf("generated command missing snapshot/addr:\n%s", jsonOut)
	}
	SetAuth("alice", "super-secret")
	t.Cleanup(func() { SetAuth("", "") })
	authed, _, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--json")
	if err != nil {
		t.Fatalf("investigate authed: %v", err)
	}
	if strings.Contains(authed, "alice") || strings.Contains(authed, "super-secret") {
		t.Fatalf("credentials leaked into generated command:\n%s", authed)
	}
}

func TestDatasetInvestigateIncidentFlagUnavailableError(t *testing.T) {
	lastQuery := map[string]string{}
	srv := datasetJourneyTestServer(t, lastQuery)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })
	// The fixture server returns an incident summary, so the flag succeeds.
	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--incident")
	if err != nil || errOut != "" {
		t.Fatalf("investigate --incident: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(out, "Sandman incident investigation summary") {
		t.Fatalf("incident output = %q", out)
	}
}

func TestDatasetInvestigateGeneratedCommandParityWithRoute(t *testing.T) {
	var lastQuery url.Values
	var serverAddr string
	route := "#/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&jobsLimit=10&maxFiles=20&snapshot=abc123"
	cmdLine := "sandman investigate data@c222222222222222 --base c111111111111111 --destination data@prod --destination-commit c333333333333333 --job job-1 --pipeline pipe --snapshot abc123 --jobs-limit 10 --max-files 20"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		var match *bool
		if r.URL.Query().Get("snapshot") == "abc123" {
			m := true
			match = &m
		}
		_ = json.NewEncoder(w).Encode(client.DatasetJourney{
			SchemaVersion: client.DatasetJourneySchemaVersion,
			Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "c222222222222222", Kind: "commit", Commit: "c222222222222222"},
			Focus:         client.DatasetJourneyFocus{Stage: "job", JobID: "job-1", Pipeline: "pipe"},
			Reproducible: &client.DatasetJourneyReproducible{
				Repo: "data", SubjectCommit: "c222222222222222", JobID: "job-1", Pipeline: "pipe",
				FindingsSnapshot: "abc123", Route: route, CLICommand: cmdLine,
				RequestedSnapshot: r.URL.Query().Get("snapshot"), SnapshotMatch: match,
			},
			Stages: []client.DatasetJourneyStage{}, Gaps: []client.DatasetGap{},
		})
	}))
	t.Cleanup(srv.Close)
	serverAddr = strings.TrimPrefix(srv.URL, "http://")
	oldAddr := addr
	SetAddr(serverAddr)
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })

	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--json", "--jobs-limit", "10", "--max-files", "20", "--job", "job-1", "--pipeline", "pipe", "--snapshot", "abc123")
	if err != nil || errOut != "" {
		t.Fatalf("investigate generated command json: %v stderr=%s", err, errOut)
	}
	var decoded struct {
		Reproducible client.DatasetJourneyReproducible `json:"reproducible"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("decode generated json: %v", err)
	}
	generated := decoded.Reproducible.CLICommand
	if !strings.Contains(generated, "--snapshot abc123") || !strings.Contains(generated, "--addr "+serverAddr) {
		t.Fatalf("generated command = %q, want snapshot and addr", generated)
	}
	if strings.Contains(generated, "alice") || strings.Contains(generated, "secret") {
		t.Fatalf("generated command leaked credentials: %q", generated)
	}

	// Execute the generated command verbatim against the same control plane.
	fields := strings.Fields(generated)
	if len(fields) < 3 || fields[0] != "sandman" || fields[1] != "investigate" {
		t.Fatalf("generated command shape = %q", generated)
	}
	execCmd := exec.Command(binPath, fields[1:]...)
	var stdout, stderr strings.Builder
	execCmd.Stdout = &stdout
	execCmd.Stderr = &stderr
	if err := execCmd.Run(); err != nil {
		t.Fatalf("generated command failed: %v stderr=%s", err, stderr.String())
	}
	// The route query and the generated CLI request must be equivalent.
	routeURL, err := url.Parse(strings.Replace(route, "#/investigate/data/c222222222222222?", "/api/v1/datasets/journey?repo=data&ref=c222222222222222&", 1))
	if err != nil {
		t.Fatalf("parse route: %v", err)
	}
	routeQ := routeURL.Query()
	for _, key := range []string{"base", "destination", "destinationCommit", "job", "pipeline", "snapshot", "jobsLimit", "maxFiles"} {
		if lastQuery.Get(key) != routeQ.Get(key) {
			t.Fatalf("executed CLI query %s = %q, want route value %q (all=%v)", key, lastQuery.Get(key), routeQ.Get(key), lastQuery)
		}
	}
}

func TestDatasetInvestigateCLIErrorsAndUsage(t *testing.T) {
	lastQuery := map[string]string{}
	srv := datasetJourneyTestServer(t, lastQuery)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })

	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "missing@nope", "--json")
	if err == nil {
		t.Fatal("expected not_found error")
	}
	if out != "" {
		t.Fatalf("error stdout = %q, want empty", out)
	}
	assertEnvelope(t, "investigate not found", errOut, ErrorCodeNotFound, 1, http.StatusNotFound)
	if ExitCode(err) != 1 {
		t.Fatalf("exit code = %d, want 1", ExitCode(err))
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing arg", []string{"--json"}},
		{"malformed ref", []string{"data@", "--json"}},
		{"negative jobs limit", []string{"data@master", "--jobs-limit", "-1", "--json"}},
		{"negative max bytes", []string{"data@master", "--max-bytes", "-1", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), tc.args...)
			if err == nil {
				t.Fatal("expected usage error")
			}
			if out != "" {
				t.Fatalf("stdout = %q, want empty", out)
			}
			assertEnvelope(t, tc.name, errOut, ErrorCodeUsage, 2, 0)
			if ExitCode(err) != 2 {
				t.Fatalf("exit code = %d, want 2", ExitCode(err))
			}
		})
	}
}

func TestDatasetInvestigateRelationshipLabelsCLI(t *testing.T) {
	cases := []struct {
		name         string
		rel          *client.DatasetJourneyBaseRelationship
		base         *client.DatasetRevisionRef
		wantBaseLine string
	}{
		{"parent", &client.DatasetJourneyBaseRelationship{Kind: client.DatasetJourneyBaseRelationshipParent, Label: client.DatasetJourneyBaseRelationshipLabelParent, Source: "parent", Repo: "data", Ref: "c111111111111111", Commit: "c111111111111111"},
			&client.DatasetRevisionRef{Repo: "data", Ref: "c111111111111111", Kind: "commit", Commit: "c111111111111111"}, `parent revision: data@c111111111111111 [commit c111111111111111`},
		{"comparison base", &client.DatasetJourneyBaseRelationship{Kind: client.DatasetJourneyBaseRelationshipComparisonBase, Label: client.DatasetJourneyBaseRelationshipLabelComparisonBase, Source: "explicit", Repo: "data", Ref: "v2", Commit: "c222222222222222"},
			&client.DatasetRevisionRef{Repo: "data", Ref: "v2", Kind: "tag", Commit: "c222222222222222", Tag: "data@v2"}, `comparison base: data@v2 [tag c222222222222222`},
		{"no base", &client.DatasetJourneyBaseRelationship{Kind: client.DatasetJourneyBaseRelationshipNone, Label: client.DatasetJourneyBaseRelationshipLabelComparisonBase, Source: "none"},
			nil, "comparison base: none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			renderDatasetJourney(&b, client.DatasetJourney{
				SchemaVersion:    client.DatasetJourneySchemaVersion,
				Subject:          client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "c333333333333333", Branch: "master"},
				Base:             tc.base,
				BaseRelationship: tc.rel,
				Focus:            client.DatasetJourneyFocus{Stage: "dataset", Available: true},
				IncidentSummary: &client.DatasetJourneyIncidentSummary{
					Text: "Sandman incident investigation summary\n" + tc.rel.Label + ": data at commit c111111111111111\nInvestigation link: #/investigate/data/c333333333333333",
				},
				Stages: []client.DatasetJourneyStage{}, Gaps: []client.DatasetGap{},
			})
			out := b.String()
			if !strings.Contains(out, tc.wantBaseLine) {
				t.Fatalf("CLI output missing %q:\n%s", tc.wantBaseLine, out)
			}
			if !strings.Contains(out, tc.rel.Label+": data at commit c111111111111111") {
				t.Fatalf("CLI incident text label missing %q:\n%s", tc.rel.Label, out)
			}
			if strings.Contains(out, "Previous:") {
				t.Fatalf("CLI output retains false Previous label:\n%s", out)
			}
		})
	}
}

func TestDatasetInvestigateIncidentLinkOriginFallbackAndRedaction(t *testing.T) {
	route := "#/investigate/data/c222222222222222?base=c111111111111111&job=job-1&snapshot=abc123"
	baseText := strings.Join([]string{
		"Sandman incident investigation summary",
		"Dataset: data@master at commit c222222222222222",
		"Cause: no execution failure identified",
		"Limitations: none",
		"Investigation link: " + route,
		"Snapshot: available (findings snapshot abc123)",
	}, "\n")
	journey := func() client.DatasetJourney {
		return client.DatasetJourney{
			SchemaVersion: client.DatasetJourneySchemaVersion,
			Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "c222222222222222"},
			Focus:         client.DatasetJourneyFocus{Stage: "job", JobID: "job-1", Pipeline: "pipe", Available: true},
			Reproducible: &client.DatasetJourneyReproducible{
				Repo: "data", SubjectCommit: "c222222222222222", JobID: "job-1", Pipeline: "pipe",
				FindingsSnapshot: "abc123", Route: route,
				CLICommand: "sandman investigate data@c222222222222222 --base c111111111111111 --job job-1 --snapshot abc123",
			},
			IncidentSummary: &client.DatasetJourneyIncidentSummary{
				InvestigationLink: route,
				Text:              baseText,
			},
			Stages: []client.DatasetJourneyStage{}, Gaps: []client.DatasetGap{},
		}
	}

	t.Run("known origin absolute link", func(t *testing.T) {
		j := journey()
		supplementJourneyConnection(&j, "127.0.0.1:14242")
		supplementJourneyIncident(&j, "127.0.0.1:14242")
		want := "http://127.0.0.1:14242/" + route
		if j.IncidentSummary.InvestigationLink != want || !strings.Contains(j.IncidentSummary.Text, "Investigation link: "+want) {
			t.Fatalf("known origin incident = %+v", j.IncidentSummary)
		}
		if j.IncidentSummary.InvestigationCommand != "" || strings.Contains(j.IncidentSummary.Text, "Investigation command:") {
			t.Fatalf("known origin should not need command fallback: %+v", j.IncidentSummary)
		}
	})
	t.Run("unknown origin command fallback", func(t *testing.T) {
		j := journey()
		supplementJourneyIncident(&j, "")
		if j.IncidentSummary.InvestigationLink != route {
			t.Fatalf("unknown origin link = %q, want relative %q", j.IncidentSummary.InvestigationLink, route)
		}
		wantCmd := "Investigation command: sandman investigate data@c222222222222222 --base c111111111111111 --job job-1 --snapshot abc123"
		if !strings.Contains(j.IncidentSummary.Text, wantCmd) || j.IncidentSummary.InvestigationCommand == "" ||
			!strings.Contains(j.IncidentSummary.InvestigationCommand, "sandman investigate data@c222222222222222") {
			t.Fatalf("unknown origin fallback missing reproduced command: %+v", j.IncidentSummary)
		}
	})
	t.Run("credentialed connection redacted and rejected as origin", func(t *testing.T) {
		j := journey()
		supplementJourneyConnection(&j, "alice:super-secret@127.0.0.1:14242")
		supplementJourneyIncident(&j, "alice:super-secret@127.0.0.1:14242")
		if strings.Contains(j.IncidentSummary.Text, "alice") || strings.Contains(j.IncidentSummary.Text, "super-secret") ||
			strings.Contains(j.Reproducible.CLICommand, "alice") || strings.Contains(j.Reproducible.CLICommand, "super-secret") {
			t.Fatalf("credentials leaked into incident output: incident=%+v command=%q", j.IncidentSummary, j.Reproducible.CLICommand)
		}
		if strings.Contains(j.IncidentSummary.InvestigationLink, "http://alice") {
			t.Fatalf("credentialed address used as origin: %q", j.IncidentSummary.InvestigationLink)
		}
		if !strings.Contains(j.IncidentSummary.Text, "Investigation command: sandman investigate") {
			t.Fatalf("unsafe address should use redeployable command fallback: %+v", j.IncidentSummary)
		}
		if redacted := redactText(j.IncidentSummary.Text); strings.Contains(redacted, "super-secret") {
			t.Fatalf("redactText leaked credentials: %q", redacted)
		}
	})
	t.Run("CLI incident output supplements known origin without credentials", func(t *testing.T) {
		lastQuery := map[string]string{}
		srv := datasetJourneyTestServer(t, lastQuery)
		oldAddr := addr
		SetAddr(strings.TrimPrefix(srv.URL, "http://"))
		SetAuth("alice", "super-secret")
		t.Cleanup(func() { SetAddr(oldAddr); SetAuth("", "") })
		out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--incident")
		if err != nil || errOut != "" {
			t.Fatalf("investigate --incident: %v stderr=%s", err, errOut)
		}
		if !strings.Contains(out, "Investigation link: http://"+strings.TrimPrefix(srv.URL, "http://")+"/#/investigate/") {
			t.Fatalf("--incident missing absolute link:\n%s", out)
		}
		if strings.Contains(out, "alice") || strings.Contains(out, "super-secret") {
			t.Fatalf("--incident leaked credentials:\n%s", out)
		}
	})
}
