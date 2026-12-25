package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDatasetJourneyClientQueryAndJSONShape(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for k := range r.URL.Query() {
			gotQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/journey" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		if r.URL.Query().Get("ref") == "missing" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision not found"})
			return
		}
		base := DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "1111111111111111", Branch: "master"}
		_ = json.NewEncoder(w).Encode(DatasetJourney{
			SchemaVersion: DatasetJourneySchemaVersion,
			Requested:     &DatasetJourneyRequest{Repo: "data", Ref: "master", Base: "1111111111111111", Destination: "data@master"},
			Subject:       DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "2222222222222222", Branch: "master"},
			Base:          &base,
			Destination:   &DatasetJourneyDestination{Repo: "data", Ref: "data@master", Commit: "2222222222222222"},
			Observed: &DatasetJourneyObserved{
				SubjectHead: &DatasetJourneyHeadObservation{
					Repo: "data", Branch: "master", Commit: "3333333333333333", SnapshotCommit: "2222222222222222",
					Available: true, Moved: true, ChangedDuringRequest: true,
				},
			},
			Navigation: &DatasetJourneyNavigation{
				RequestedRepo: "data", RequestedRef: "master", RequestedBase: "1111111111111111", RequestedDestination: "data@master",
				SubjectRef: "master", SubjectCommit: "2222222222222222", CurrentBranch: "master",
				CurrentHead: "3333333333333333", CurrentHeadAvailable: true,
				ComparisonBaseRef: "master", ComparisonBaseCommit: "1111111111111111",
				PromotionDestination: "data@master", PromotionDestinationCommit: "2222222222222222",
				PromotionDestinationHead: "3333333333333333", PromotionDestinationHeadAvailable: true,
			},
			BaseRelationship: &DatasetJourneyBaseRelationship{
				Kind: DatasetJourneyBaseRelationshipComparisonBase, Label: DatasetJourneyBaseRelationshipLabelComparisonBase,
				Source: "explicit", Repo: "data", Ref: "master", Commit: "1111111111111111",
			},
			Focus: DatasetJourneyFocus{Stage: "job", JobID: "job-1", Pipeline: "p", Available: false, Historical: true, UnavailableReason: "producer record unavailable"},
			IncidentSummary: &DatasetJourneyIncidentSummary{
				Dataset: "data@master at commit 2222222222222222", Execution: "succeeded — producer job execution succeeded",
				CauseKind: DatasetJourneyCauseNone, Cause: "no execution failure identified",
				Limitations: []string{"Quality policy not configured"}, Output: "data@2222222222222222",
				Promotion: "eligible", BaseRelationship: DatasetJourneyBaseRelationshipComparisonBase,
				BaseLabel: DatasetJourneyBaseRelationshipLabelComparisonBase, Base: "data at commit 1111111111111111",
				Evidence:          "incomplete — Quality policy not configured",
				InvestigationLink: "#/investigate/data/2222222222222222", SnapshotAvailable: true, SnapshotStatus: "available",
				Text: "Sandman incident investigation summary\nComparison base: data at commit 1111111111111111\nInvestigation link: #/investigate/data/2222222222222222",
			},
			Stages: []DatasetJourneyStage{{
				Key: "dataset", Order: 1, Label: "Dataset", Status: DatasetJourneyStatusOK,
				Summary: "ok", Counts: map[string]int64{"files": 1},
				Reasons: []DatasetJourneyReason{{Code: "branch_moved", Blocking: false, Message: "moved"}},
				Gaps:    []DatasetGap{},
				Links: []DatasetJourneyLink{
					{Rel: "browse", Label: "Browse files (commit 2222222222222222)", Href: "#/datasets/data/2222222222222222/browse", Mode: DatasetJourneyLinkModeSnapshot, Commit: "2222222222222222"},
					{Rel: "latest-browse", Label: "Browse latest branch head (live data@master)", Href: "#/datasets/data/master/browse", Mode: DatasetJourneyLinkModeLive},
				},
				Evidence: []DatasetJourneyEvidence{},
			}},
			Gaps: []DatasetGap{}, Truncated: false, Complete: true,
		})
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	doc, err := c.DatasetJourney(DatasetJourneyQuery{
		Repo: "data", Ref: "master", Base: "1111111111111111", Destination: "data@master",
		Job: "job-1", Pipeline: "p", JobsLimit: 10, EvaluationsLimit: 5,
		MaxFiles: 20, MaxRows: 100, MaxBytes: 2048,
	})
	if err != nil {
		t.Fatalf("DatasetJourney: %v", err)
	}
	if gotPath != "/api/v1/datasets/journey" {
		t.Fatalf("path = %q", gotPath)
	}
	wantQuery := map[string]string{
		"repo": "data", "ref": "master", "base": "1111111111111111", "destination": "data@master",
		"job": "job-1", "pipeline": "p", "jobsLimit": "10", "evaluationsLimit": "5",
		"maxFiles": "20", "maxRows": "100", "maxBytes": "2048",
	}
	for k, want := range wantQuery {
		if gotQuery[k] != want {
			t.Fatalf("query %s = %q, want %q", k, gotQuery[k], want)
		}
	}
	if doc.SchemaVersion != DatasetJourneySchemaVersion || len(doc.Stages) != 1 ||
		doc.Stages[0].Key != DatasetJourneyStageDataset || doc.Stages[0].Status != DatasetJourneyStatusOK ||
		doc.Base == nil || doc.Base.Commit != "1111111111111111" || doc.Destination == nil {
		t.Fatalf("decoded journey = %+v", doc)
	}
	if doc.Requested == nil || doc.Requested.Repo != "data" || doc.Requested.Ref != "master" || doc.Requested.Base != "1111111111111111" || doc.Requested.Destination != "data@master" {
		t.Fatalf("requested metadata = %+v", doc.Requested)
	}
	if doc.Observed == nil || doc.Observed.SubjectHead == nil ||
		doc.Observed.SubjectHead.Commit != "3333333333333333" || doc.Observed.SubjectHead.SnapshotCommit != "2222222222222222" ||
		!doc.Observed.SubjectHead.Available || !doc.Observed.SubjectHead.Moved || !doc.Observed.SubjectHead.ChangedDuringRequest {
		t.Fatalf("observed metadata = %+v", doc.Observed)
	}
	if doc.Subject.Commit != "2222222222222222" {
		t.Fatalf("immutable subject changed: %+v", doc.Subject)
	}
	if doc.Navigation == nil || doc.Navigation.SubjectCommit != "2222222222222222" ||
		doc.Navigation.RequestedRef != "master" || doc.Navigation.CurrentHead != "3333333333333333" ||
		doc.Navigation.ComparisonBaseCommit != "1111111111111111" ||
		doc.Navigation.PromotionDestination != "data@master" ||
		doc.Navigation.PromotionDestinationHead != "3333333333333333" {
		t.Fatalf("navigation identity decode = %+v", doc.Navigation)
	}
	if len(doc.Stages[0].Links) != 2 ||
		doc.Stages[0].Links[0].Mode != DatasetJourneyLinkModeSnapshot ||
		doc.Stages[0].Links[0].Commit != "2222222222222222" ||
		doc.Stages[0].Links[1].Mode != DatasetJourneyLinkModeLive ||
		doc.Stages[0].Links[1].Commit != "" {
		t.Fatalf("link mode/commit decode = %+v", doc.Stages[0].Links)
	}
	if DatasetJourneyLinkModeSnapshot != "snapshot" || DatasetJourneyLinkModeLive != "live" {
		t.Fatal("navigation link mode vocabulary changed")
	}
	if doc.IncidentSummary == nil || !doc.IncidentSummary.SnapshotAvailable ||
		doc.IncidentSummary.InvestigationLink != "#/investigate/data/2222222222222222" ||
		doc.IncidentSummary.CauseKind != DatasetJourneyCauseNone ||
		doc.IncidentSummary.BaseLabel != DatasetJourneyBaseRelationshipLabelComparisonBase ||
		len(doc.IncidentSummary.Limitations) != 1 ||
		!strings.Contains(doc.IncidentSummary.Text, "Sandman incident investigation summary") {
		t.Fatalf("incident summary decode = %+v", doc.IncidentSummary)
	}
	if doc.BaseRelationship == nil || doc.BaseRelationship.Kind != DatasetJourneyBaseRelationshipComparisonBase ||
		doc.BaseRelationship.Label != DatasetJourneyBaseRelationshipLabelComparisonBase {
		t.Fatalf("base relationship decode = %+v", doc.BaseRelationship)
	}
	if doc.Focus.Stage != "job" || doc.Focus.Available || !doc.Focus.Historical || doc.Focus.UnavailableReason == "" {
		t.Fatalf("focus decode = %+v", doc.Focus)
	}
	if _, err := c.DatasetJourney(DatasetJourneyQuery{Repo: "data", Ref: "missing"}); err == nil {
		t.Fatal("missing revision should error")
	}
}

func TestExplainJobClientDecodesIncrementalBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/explain/job/j1" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(ExplainJob{
			ID: "j1", Pipeline: "p", State: "success",
			DatumResults:  []ManifestDatumResult{},
			InputBindings: []ExplainInputBinding{}, InputCommits: []string{},
			Blockers: []string{}, Dependencies: []ExplainDependency{},
			Incremental: &JobIncremental{
				SchemaVersion:          IncrementalSchemaVersion,
				Available:              true,
				HistoryScanTruncated:   true,
				HistoryScanUsed:        true,
				HistoryScanNotNeeded:   false,
				HistoryScanRecordsRead: 2,
				CachePolicy:            IncrementalCachePolicy{Mode: "live"},
				Counts: IncrementalCounts{
					Total: 1, Skipped: 1,
					ByReason: []IncrementalReasonCount{{Code: IncrementalReasonLiveDedupHit, Count: 1}},
				},
				Datums: []IncrementalDatum{{
					DatumID: "a.txt", Outcome: IncrementalOutcomeSkipped,
					ReasonCode: IncrementalReasonLiveDedupHit, Source: "live_dedup",
					Provenance: IncrementalProvenanceObserved, PreviousJobID: "j0",
					MismatchFields: []string{},
					Evidence:       []IncrementalEvidence{{Kind: "job", ID: "j1", Target: "/api/v1/explain/job/j1"}},
					ObservedDecision: &IncrementalObservedDecision{
						Recorded: true, Reason: IncrementalReasonLiveDedupHit, Source: "live_dedup",
						PriorJobID: "j0", PreviousOutcome: IncrementalOutcomeProcessed,
						PreviousOutputCommit: "out-0", MismatchFields: []string{},
					},
					RelatedHistory: &IncrementalRelatedHistory{
						Provenance: IncrementalProvenanceInferred, JobID: "j0",
						Outcome: IncrementalOutcomeProcessed, OutputCommit: "out-0",
					},
				}},
				TransferCache: IncrementalTransferCache{
					Available: false, Known: false, Source: "none",
					Gaps: []DatasetGap{{Code: "worker_cache_evidence_unavailable", Subject: "transferCache", Message: "unavailable"}},
				},
				Gaps: []DatasetGap{}, Complete: true,
			},
		})
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	got, err := c.ExplainJob("j1")
	if err != nil {
		t.Fatalf("ExplainJob: %v", err)
	}
	if got.Incremental == nil || !got.Incremental.Available || !got.Incremental.HistoryScanTruncated ||
		!got.Incremental.HistoryScanUsed || got.Incremental.HistoryScanNotNeeded ||
		got.Incremental.HistoryScanRecordsRead != 2 ||
		got.Incremental.Counts.Total != 1 ||
		len(got.Incremental.Datums) != 1 || got.Incremental.Datums[0].ReasonCode != IncrementalReasonLiveDedupHit ||
		got.Incremental.Datums[0].Provenance != IncrementalProvenanceObserved ||
		got.Incremental.Datums[0].PreviousJobID != "j0" {
		t.Fatalf("incremental = %+v", got.Incremental)
	}
	dt := got.Incremental.Datums[0]
	if dt.ObservedDecision == nil || !dt.ObservedDecision.Recorded ||
		dt.ObservedDecision.PriorJobID != "j0" || dt.ObservedDecision.PreviousOutputCommit != "out-0" {
		t.Fatalf("observedDecision = %+v", dt.ObservedDecision)
	}
	if dt.RelatedHistory == nil || dt.RelatedHistory.Provenance != IncrementalProvenanceInferred ||
		dt.RelatedHistory.JobID != "j0" || dt.RelatedHistory.OutputCommit != "out-0" {
		t.Fatalf("relatedHistory = %+v", dt.RelatedHistory)
	}
	wire, err := json.Marshal(got.Incremental)
	if err != nil {
		t.Fatalf("marshal incremental: %v", err)
	}
	for _, field := range []string{
		`"provenance":"observed"`, `"previousJobId":"j0"`, `"historyScanTruncated":true`,
		`"historyScanNotNeeded":false`, `"historyScanRecordsRead":2`,
		`"observedDecision":{"recorded":true`, `"relatedHistory":{"provenance":"inferred"`,
	} {
		if !strings.Contains(string(wire), field) {
			t.Fatalf("incremental wire JSON missing %s: %s", field, wire)
		}
	}
	// Additive vocabulary constants are stable.
	if IncrementalReasonInsufficientHistory != "insufficient_history" ||
		IncrementalProvenanceInferred != "inferred" || IncrementalProvenanceUnknown != "unknown" {
		t.Fatal("incremental additive vocabulary changed")
	}
	if got.Incremental.TransferCache.Hits != nil || len(got.Incremental.TransferCache.Gaps) != 1 {
		t.Fatalf("transfer cache = %+v", got.Incremental.TransferCache)
	}
	if _, err := c.ExplainJob("missing"); err == nil {
		t.Fatal("missing job should error")
	}
}
