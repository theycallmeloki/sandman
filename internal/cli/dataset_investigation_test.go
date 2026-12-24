package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			Focus: client.DatasetJourneyFocus{Stage: "job", JobID: "job-1", Pipeline: "pipe"},
			Summary: &client.DatasetJourneySummary{
				Headline:     "Blocked: quality reports or contract evaluations failed",
				Outcome:      client.DatasetJourneyStatusBlocked,
				WhatHappened: "2 file(s) in resolved view; quality outcome failed",
				Why: []client.DatasetJourneySummaryWhy{{
					Stage: "quality", Code: "quality_failed", Blocking: true, Message: "quality reports or contract evaluations failed",
				}},
				DataChanged: client.DatasetJourneySummaryDataChanged{
					Available: true, BaseCommit: "c111111111111111", ChangedFiles: 2, Files: 2, Bytes: 12, Message: "2 changed file(s) vs c111…1111",
				},
				Trust: client.DatasetJourneySummaryTrust{
					Complete: false, Truncated: true, Gaps: 1, QualityStatus: "blocked", QualityOutcome: "failed", Message: "evidence truncated; quality blocked; 1 gap(s)",
				},
				NextSteps: []client.DatasetJourneySummaryNextStep{{
					Rel: "inspect-quality", Label: "Inspect failed quality check", Href: "#/datasets/data/c222222222222222/quality", Mode: client.DatasetJourneyLinkModeSnapshot, Stage: "quality", Kind: "link",
				}},
			},
			Reproducible: &client.DatasetJourneyReproducible{
				Repo: "data", SubjectCommit: "c222222222222222", ComparisonBaseCommit: "c111111111111111",
				JobID: "job-1", Pipeline: "pipe", Destination: "data@prod", DestinationCommit: "c333333333333333", FindingsSnapshot: "abc123",
				Route:      "#/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123",
				CLICommand: "sandman investigate data@c222222222222222 --base c111111111111111 --destination data@prod --destination-commit c333333333333333 --job job-1 --pipeline pipe",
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
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })

	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(),
		"data@master", "--json", "--base", "v1", "--destination", "data@prod", "--destination-commit", "c333333333333333", "--job", "job-1", "--pipeline", "pipe",
		"--snapshot", "abc123",
		"--jobs-limit", "10", "--evaluations-limit", "5", "--max-files", "20", "--max-rows", "100", "--max-bytes", "2048")
	if err != nil || errOut != "" {
		t.Fatalf("investigate --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "investigate", out)
	assertSchemaVersion(t, "investigate", raw, client.DatasetJourneySchemaVersion)
	assertKeys(t, "investigate", raw, "schemaVersion", "subject", "base", "destination", "navigation", "focus", "summary", "reproducible", "stages", "gaps", "truncated", "complete")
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
		"data_changed: available=true changedFiles=2 files=2 bytes=12 base=c111111111111111 message=\"2 changed file(s) vs c111…1111\"",
		"trust_quality: complete=false truncated=true gaps=1 qualityStatus=blocked qualityOutcome=failed",
		"next_steps:",
		"- [inspect-quality] Inspect failed quality check -> #/datasets/data/c222222222222222/quality (stage=quality kind=link mode=snapshot)",
		"reproducible:",
		"route: #/investigate/data/c222222222222222?base=c111111111111111&destination=data%40prod&destinationCommit=c333333333333333&job=job-1&pipeline=pipe&snapshot=abc123",
		"command: sandman investigate data@c222222222222222 --base c111111111111111 --destination data@prod --destination-commit c333333333333333 --job job-1 --pipeline pipe",
		"destination_commit: c333333333333333",
		"findings_snapshot: abc123",
		"snapshot_match: not_requested",
		"live_destination: data@prod head=c333333333333333 snapshot=c333333333333333 status=unchanged available=true moved=false changedDuringRequest=false",
		"navigation: requested=data@master subject=c222222222222222 currentHead=c444444444444444 comparisonBase=c111111111111111 promotionDestination=data@prod destinationCommit=c333333333333333 destinationHead=c333333333333333",
		"base: data@v1 [tag c111111111111111",
		"destination: data@prod commit=c333333333333333",
		"focus: stage=job job=job-1 pipeline=pipe",
		"complete: false truncated: true gaps: 1 stages: 1",
		"stage dataset order=1 label=\"Dataset\" status=attention truncated=true summary=\"2 file(s) in resolved view\"",
		"counts: bytes=12 files=2",
		"reason code=branch_moved blocking=false message=\"branch moved\"",
		"gap code=files_truncated subject=data@master message=\"listing bounded\"",
		"evidence kind=datasets.overview id=overview target=/api/v1/datasets/overview?repo=data&ref=master",
		"link rel=browse mode=snapshot label=\"Browse files (commit c222222222)\" href=#/datasets/data/c222222222222222/browse",
		"link rel=latest-browse mode=live label=\"Browse latest branch head (live data@master)\" href=#/datasets/data/master/browse",
		"gaps:",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("investigate human output missing %q:\n%s", want, human)
		}
	}
	summaryAt := strings.Index(human, "summary:")
	stageAt := strings.Index(human, "stage dataset ")
	if summaryAt < 0 || stageAt < 0 || summaryAt > stageAt {
		t.Fatalf("summary must render before detailed stages:\n%s", human)
	}

	verified, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--snapshot", "abc123")
	if err != nil || errOut != "" {
		t.Fatalf("investigate snapshot verify: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(verified, "snapshot_match: true") {
		t.Fatalf("snapshot verification output missing match:\n%s", verified)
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
