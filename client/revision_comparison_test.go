package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRevisionCompareClientQueryAndJSONShape(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string
	rev := DatasetRevisionRef{Repo: "data repo", Ref: "staging", Kind: "branch", Commit: "0123456789abcdef", Branch: "staging"}
	base := DatasetRevisionRef{Repo: "data repo", Ref: "master", Kind: "branch", Commit: "fedcba9876543210", Branch: "master"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for k := range r.URL.Query() {
			gotQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/compare" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		if r.URL.Query().Get("ref") == "missing" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision not found"})
			return
		}
		answer := func(status string) RevisionComparisonAnswer {
			return RevisionComparisonAnswer{
				Status: status, Reasons: []RevisionComparisonReason{}, Evidence: []RevisionComparisonEvidence{},
				Gaps: []DatasetGap{}, Complete: true,
			}
		}
		emptyAssessment := &AssessmentSummary{
			Available: true, Origin: AssessmentOriginPersisted, Persisted: true,
			RulesVersion: 1, Classification: "production_ready", ProductionEligible: true,
			Reasons: []AssessmentReason{}, Warnings: []AssessmentWarning{},
		}
		doc := RevisionComparison{
			SchemaVersion: RevisionComparisonSchemaVersion,
			Base:          &base,
			Head:          rev,
			BaseSource:    "explicit",
			Bounds:        RevisionComparisonBounds{JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000},
			Assessment:    RevisionComparisonAssessment{Base: emptyAssessment, Head: emptyAssessment},
			Answers: RevisionComparisonAnswers{
				WhatChanged: RevisionComparisonWhatChanged{
					RevisionComparisonAnswer: answer("changed"),
					RenameDetection:          "none",
					Summary:                  DatasetDiffSummary{Added: 1, TotalChanges: 1, AddedBytes: 3},
				},
				Inputs: RevisionComparisonInputs{
					RevisionComparisonAnswer: answer("changed"),
					Base:                     &RevisionComparisonInputSide{Producers: []RevisionComparisonProducer{}, InputCommits: []string{}},
					Head:                     RevisionComparisonInputSide{Producers: []RevisionComparisonProducer{}, InputCommits: []string{}},
					Changes: []RevisionComparisonInputChange{{
						Pipeline: "p", Kind: "input", Path: []int{0}, Key: "k", Change: "changed",
						ChangedFields: []string{"commit"},
						Head:          &RevisionComparisonCommitment{Kind: "input", Path: []int{0}, Key: "k", Commit: "c2"},
					}},
					ChangedCommits: []RevisionComparisonCommitChange{{Commit: "c2", Change: "added"}},
					MissingCommits: []string{},
				},
				Pipeline: RevisionComparisonPipeline{
					RevisionComparisonAnswer: answer("changed"),
					Base:                     &RevisionComparisonPipelineSide{Producers: []RevisionComparisonPipelineProducer{}},
					Head:                     RevisionComparisonPipelineSide{Producers: []RevisionComparisonPipelineProducer{}},
					Changes: []RevisionComparisonPipelineChange{{
						Pipeline: "p", Change: "changed", ChangedFields: []string{"pipelineVersion"},
						Fields: []RevisionComparisonPipelineField{{Field: "pipelineVersion", Base: "1", Head: "2", Changed: true}},
					}},
				},
				Schema: RevisionComparisonSchema{
					RevisionComparisonAnswer: answer("changed"),
					Scope:                    "csv_tsv_only",
					Base:                     &RevisionComparisonSchemaSide{Formats: []DatasetProfileFormat{}},
					Head:                     RevisionComparisonSchemaSide{Formats: []DatasetProfileFormat{}},
					Delta: RevisionComparisonSchemaDelta{
						SchemaChanges: []DatasetProfileSchemaChange{{Path: "t.csv", Kind: "added_column", Column: "x"}},
						Formats:       []RevisionComparisonSchemaFormatDelta{},
					},
				},
				Quality: RevisionComparisonQuality{
					RevisionComparisonAnswer: answer("changed"),
					Base:                     &DatasetQuality{ProducerJobs: []DatasetQualityProducerJob{}, ContractBindings: []DatasetQualityContractBinding{}, ContractEvaluations: []DatasetQualityContractEvaluation{}, Gaps: []DatasetGap{}},
					Head:                     DatasetQuality{ProducerJobs: []DatasetQualityProducerJob{}, ContractBindings: []DatasetQualityContractBinding{}, ContractEvaluations: []DatasetQualityContractEvaluation{}, Gaps: []DatasetGap{}},
					Delta: RevisionComparisonQualityDelta{
						OutcomeChanged: true, ProducerChanges: []RevisionComparisonQualityProducerChange{},
						ContractChanges: []RevisionComparisonQualityContractChange{},
					},
				},
				Cost: RevisionComparisonCost{
					RevisionComparisonAnswer: answer("changed"),
					Assumptions:              DefaultCostAssumptions(),
					Base: &RevisionComparisonCostSide{
						Items: []CostEstimateItem{}, MissingUsageJobs: []string{},
						UnavailableProducers: []RevisionComparisonCostUnavailable{},
					},
					Head: RevisionComparisonCostSide{
						Items: []CostEstimateItem{}, MissingUsageJobs: []string{},
						UnavailableProducers: []RevisionComparisonCostUnavailable{},
					},
					Delta: RevisionComparisonCostDelta{
						CostComparison: CostComparison{Currency: "EUR", Total: CostDelta{Available: true, Amount: 1.5}},
						MeasuredUsage:  RevisionComparisonUsageDelta{Available: true, CPUSeconds: 2},
					},
					Notes: []string{"estimate"},
				},
				Promotion: RevisionComparisonPromotion{
					RevisionComparisonAnswer: answer("eligible"),
					Assessment:               RevisionComparisonAssessment{Base: emptyAssessment, Head: emptyAssessment},
					AssessmentChanges:        []RevisionComparisonAssessmentChange{},
					HeadClassification:       "production_ready",
					HeadProductionEligible:   true,
					Destination: &RevisionComparisonDestinationPlan{
						Ref: "data@production", Repo: "data", Branch: "production",
						PlanHash: "plan-hash", Applyable: true,
						Blocking: []PromotionBlocking{}, Warnings: []string{},
						Validation:        PromotionValidation{Checks: []PromotionCheck{}},
						DownstreamSummary: PromotionDownstreamSummary{},
					},
				},
				Downstream: RevisionComparisonDownstream{
					RevisionComparisonAnswer: answer("affected"),
					Head: RevisionComparisonDownstreamSide{
						Revision: rev, EffectiveBranch: "staging",
						AffectedPipelines: []ImpactPipeline{}, AffectedBranches: []string{"master"}, Warnings: []string{},
					},
					Base: &RevisionComparisonDownstreamSide{
						Revision: base, EffectiveBranch: "master",
						AffectedPipelines: []ImpactPipeline{}, AffectedBranches: []string{"master"}, Warnings: []string{},
					},
					Delta: RevisionComparisonDownstreamDelta{
						PipelinesAdded: []string{}, PipelinesRemoved: []string{}, PipelinesRetained: []string{},
						BranchesAdded: []string{}, BranchesRemoved: []string{}, BranchesRetained: []string{"master"},
					},
				},
			},
			Gaps:     []DatasetGap{},
			Complete: true,
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()
	c := New(srv.URL[len("http://"):])

	currency := "EUR"
	cpuHour := 0.25
	got, err := c.RevisionCompare(RevisionComparisonQuery{
		Repo: "data repo", Ref: "staging", Base: "master", Destination: "data@production",
		JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000,
		Assumptions: CostAssumptionsInput{Currency: &currency, CPUHour: &cpuHour},
	})
	if err != nil {
		t.Fatalf("RevisionCompare: %v", err)
	}
	if gotPath != "/api/v1/datasets/compare" {
		t.Fatalf("path = %q", gotPath)
	}
	wantQuery := map[string]string{
		"repo": "data repo", "ref": "staging", "base": "master", "destination": "data@production",
		"jobsLimit": "10", "maxFiles": "5", "maxRows": "20", "maxBytes": "1000",
		"currency": "EUR", "cpuHour": "0.25",
	}
	for k, want := range wantQuery {
		if gotQuery[k] != want {
			t.Fatalf("query[%s] = %q, want %q (all=%v)", k, gotQuery[k], want, gotQuery)
		}
	}
	if _, ok := gotQuery["electricityPerKWh"]; ok {
		t.Fatalf("unexpected defaulted assumption in query: %v", gotQuery)
	}
	if got.SchemaVersion != RevisionComparisonSchemaVersion || got.Base == nil || got.Head.Commit != rev.Commit ||
		got.BaseSource != "explicit" || got.Answers.Inputs.Head.Producers == nil ||
		got.Answers.Cost.Assumptions.Currency != "USD" ||
		got.Answers.Cost.Delta.Total.Amount != 1.5 || got.Answers.Cost.Delta.MeasuredUsage.CPUSeconds != 2 ||
		got.Answers.WhatChanged.Summary.TotalChanges != 1 ||
		got.Answers.Schema.Delta.SchemaChanges[0].Column != "x" ||
		got.Answers.Promotion.Destination == nil || !got.Answers.Promotion.Destination.Applyable ||
		got.Answers.Downstream.Head.EffectiveBranch != "staging" {
		t.Fatalf("decoded comparison = %+v", got)
	}

	// Zero optional bounds are omitted so server defaults apply.
	_, err = c.RevisionCompare(RevisionComparisonQuery{Repo: "r", Ref: "main"})
	if err != nil {
		t.Fatalf("default RevisionCompare: %v", err)
	}
	for _, key := range []string{"base", "destination", "jobsLimit", "maxFiles", "maxRows", "maxBytes", "currency", "cpuHour"} {
		if _, ok := gotQuery[key]; ok {
			t.Fatalf("zero bound %s should be omitted: %v", key, gotQuery)
		}
	}

	// Standard client error decoding applies.
	if _, err := c.RevisionCompare(RevisionComparisonQuery{Repo: "r", Ref: "missing"}); err == nil {
		t.Fatal("expected not-found error")
	} else if ce, ok := err.(*Error); !ok || ce.Status != http.StatusNotFound || ce.Message != "revision not found" {
		t.Fatalf("client error = %#v", err)
	}
}

func TestRevisionCompareClientAPIErrorDecoding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("base") {
		case "cross-repo":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "base revision belongs to another repository",
				"code":  "invalid_base_ref",
			})
		case "unprocessable":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "comparison failed"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "revision not found"})
		}
	}))
	defer srv.Close()
	c := New(srv.URL[len("http://"):])

	_, err := c.RevisionCompare(RevisionComparisonQuery{Repo: "data", Ref: "main", Base: "cross-repo"})
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest ||
		ce.Code != "invalid_base_ref" || ce.Message != "base revision belongs to another repository" {
		t.Fatalf("bad request error = %#v", err)
	}
	_, err = c.RevisionCompare(RevisionComparisonQuery{Repo: "data", Ref: "main", Base: "unprocessable"})
	if !errors.As(err, &ce) || ce.Status != http.StatusInternalServerError || ce.Code != "" || ce.Message != "comparison failed" {
		t.Fatalf("server error = %#v", err)
	}
}
