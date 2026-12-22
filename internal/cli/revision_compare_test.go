package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
)

// revisionComparisonTestDoc is a coherent, complete comparison document with
// every answer populated so human/JSON parity can assert each rendered section.
func revisionComparisonTestDoc() client.RevisionComparison {
	base := client.DatasetRevisionRef{
		Repo: "data", Ref: "v1", Kind: "tag", Commit: "fedcba9876543210",
		Branch: "master", Tag: "data@v1",
	}
	head := client.DatasetRevisionRef{
		Repo: "data", Ref: "staging", Kind: "branch", Commit: "0123456789abcdef", Branch: "staging",
	}
	baseAssessment := &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
		ID: "ra-base", AssessmentHash: "hash-base", RulesVersion: 1,
		Classification: "production_ready", ProductionEligible: true,
		Reasons:  []client.AssessmentReason{{Code: "quality_policy_present", Message: "policy passed"}},
		Warnings: []client.AssessmentWarning{{Code: "minor_warning", Message: "heads up"}},
	}
	headAssessment := &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
		ID: "ra-head", AssessmentHash: "hash-head", RulesVersion: 1,
		Classification: "blocked", ProductionEligible: false,
		Reasons:  []client.AssessmentReason{{Code: "missing_quality", Blocking: true, Message: "quality evidence missing"}},
		Warnings: []client.AssessmentWarning{},
	}
	answer := func(status string) client.RevisionComparisonAnswer {
		return client.RevisionComparisonAnswer{
			Status: status, Reasons: []client.RevisionComparisonReason{},
			Evidence: []client.RevisionComparisonEvidence{}, Gaps: []client.DatasetGap{},
			Complete: true,
		}
	}
	rb := "abc123"
	return client.RevisionComparison{
		SchemaVersion: client.RevisionComparisonSchemaVersion,
		Base:          &base,
		Head:          head,
		BaseSource:    "explicit",
		Bounds:        client.RevisionComparisonBounds{JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000},
		Assessment:    client.RevisionComparisonAssessment{Base: baseAssessment, Head: headAssessment},
		Answers: client.RevisionComparisonAnswers{
			WhatChanged: client.RevisionComparisonWhatChanged{
				RevisionComparisonAnswer: client.RevisionComparisonAnswer{
					Status: client.RevisionComparisonStatusChanged,
					Reasons: []client.RevisionComparisonReason{{
						Code: "file_changes", Message: "1 added path",
					}},
					Evidence: []client.RevisionComparisonEvidence{{
						Kind: "diff", ID: "fedcba9876543210..0123456789abcdef",
						Target: "/api/v1/datasets/diff?fromRef=fedcba9876543210&toRef=0123456789abcdef",
					}, {
						Kind: "changed-files", ID: "0123456789abcdef",
						Target: "/api/v1/datasets/changed-files?base=fedcba9876543210&ref=0123456789abcdef",
					}},
					Gaps:     []client.DatasetGap{},
					Complete: true,
				},
				RenameDetection: "none",
				Summary:         client.DatasetDiffSummary{Added: 1, TotalChanges: 1, AddedBytes: 3},
			},
			Inputs: client.RevisionComparisonInputs{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusChanged),
				Base: &client.RevisionComparisonInputSide{
					Producers: []client.RevisionComparisonProducer{{
						Origin: "job", JobID: "job-base", Pipeline: "build", PipelineVersion: 1,
						PipelineVersionRef: "pipeline:build@1", SpecCommit: "spec-1",
						OutputCommit: "fedcba9876543210", State: "success",
						ManifestID: "manifest-base", ManifestAvailable: true,
						SourceCommitments: []client.RevisionComparisonCommitment{}, InputCommits: []string{"c0"},
					}},
					InputCommits: []string{"c0"},
				},
				Head: client.RevisionComparisonInputSide{
					Producers: []client.RevisionComparisonProducer{{
						Origin: "job", JobID: "job-head", Pipeline: "build", PipelineVersion: 2,
						PipelineVersionRef: "pipeline:build@2", SpecCommit: "spec-2",
						OutputCommit: "0123456789abcdef", State: "success",
						ManifestID: "manifest-head", ManifestAvailable: true,
						SourceCommitments: []client.RevisionComparisonCommitment{}, InputCommits: []string{"c0", "c1"},
					}},
					InputCommits: []string{"c0", "c1"},
				},
				Changes: []client.RevisionComparisonInputChange{{
					Pipeline: "build", Kind: "input", Path: []int{0}, Key: "raw", Name: "raw",
					Repo: "raw", Branch: "master", Change: "changed", ChangedFields: []string{"commit"},
					Base: &client.RevisionComparisonCommitment{Kind: "input", Path: []int{0}, Key: "raw", Repo: "raw", Branch: "master", Commit: "c0"},
					Head: &client.RevisionComparisonCommitment{Kind: "input", Path: []int{0}, Key: "raw", Repo: "raw", Branch: "master", Commit: "c1"},
				}},
				ChangedCommits: []client.RevisionComparisonCommitChange{{Commit: "c1", Change: "added"}},
				MissingCommits: []string{},
			},
			Pipeline: client.RevisionComparisonPipeline{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusChanged),
				Base: &client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{{
					Origin: "job", JobID: "job-base", Pipeline: "build", PipelineVersion: 1,
					PipelineVersionRef: "pipeline:build@1", OutputCommit: "fedcba9876543210",
					PipelineVersionAvailable: true, ExecutionPlanHash: "plan-1",
					ExecutionPlanAvailable: true, ExecutionPlanMode: "standard",
					Image: "alpine", ImageDigest: "sha256:base",
					ManifestID: "manifest-base", ManifestAvailable: true,
					Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"cpu"},
				}}},
				Head: client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{{
					Origin: "job", JobID: "job-head", Pipeline: "build", PipelineVersion: 2,
					PipelineVersionRef: "pipeline:build@2", OutputCommit: "0123456789abcdef",
					PipelineVersionAvailable: true, ExecutionPlanHash: "plan-2",
					ExecutionPlanAvailable: true, ExecutionPlanMode: "standard",
					Image: "alpine", ImageDigest: "sha256:head",
					ManifestID: "manifest-head", ManifestAvailable: true,
					Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"cpu"},
				}}},
				Changes: []client.RevisionComparisonPipelineChange{{
					Origin: "job", Pipeline: "build", Change: "changed",
					ChangedFields: []string{"pipelineVersion", "executionPlanHash"},
					Fields: []client.RevisionComparisonPipelineField{
						{Field: "pipelineVersion", Base: "1", Head: "2", Changed: true},
						{Field: "executionPlanHash", Base: "plan-1", Head: "plan-2", Changed: true},
					},
				}},
			},
			Schema: client.RevisionComparisonSchema{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusChanged),
				Scope:                    "csv_tsv_only",
				Base: &client.RevisionComparisonSchemaSide{
					Summary: client.RevisionComparisonProfileSummary{TotalFiles: 1, TotalBytes: 10, TabularFiles: 1, FilesProfiled: 1, BytesRead: 10},
					Formats: []client.DatasetProfileFormat{{Format: "csv", Files: 1, Bytes: 10}},
					Limits:  client.DatasetProfileLimits{MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576},
				},
				Head: client.RevisionComparisonSchemaSide{
					Summary: client.RevisionComparisonProfileSummary{TotalFiles: 2, TotalBytes: 20, TabularFiles: 2, FilesProfiled: 2, BytesRead: 20},
					Formats: []client.DatasetProfileFormat{{Format: "csv", Files: 2, Bytes: 20}},
					Limits:  client.DatasetProfileLimits{MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576},
				},
				Delta: client.RevisionComparisonSchemaDelta{
					SchemaChanges: []client.DatasetProfileSchemaChange{{Path: "data.csv", Kind: "added_column", Column: "amount"}},
					Formats: []client.RevisionComparisonSchemaFormatDelta{{
						Format: "csv", BaseFiles: 1, HeadFiles: 2, BaseBytes: 10, HeadBytes: 20,
						FilesDelta: 1, BytesDelta: 10,
					}},
					TotalFilesDelta: 1, TotalBytesDelta: 10, TabularFilesDelta: 1, FilesProfiledDelta: 1,
				},
			},
			Quality: client.RevisionComparisonQuality{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusChanged),
				Base: &client.DatasetQuality{
					SchemaVersion: 1, Revision: base, Outcome: "passed",
					ProducerJobs: []client.DatasetQualityProducerJob{}, JobsTruncated: false,
					ContractBindings:    []client.DatasetQualityContractBinding{},
					ContractEvaluations: []client.DatasetQualityContractEvaluation{},
					Gaps:                []client.DatasetGap{}, Complete: true,
				},
				Head: client.DatasetQuality{
					SchemaVersion: 1, Revision: head, Outcome: "failed",
					ProducerJobs: []client.DatasetQualityProducerJob{}, JobsTruncated: false,
					ContractBindings:    []client.DatasetQualityContractBinding{},
					ContractEvaluations: []client.DatasetQualityContractEvaluation{},
					Gaps:                []client.DatasetGap{}, Complete: true,
				},
				Delta: client.RevisionComparisonQualityDelta{
					OutcomeChanged: true, BaseOutcome: "passed", HeadOutcome: "failed",
					ProducerChanges: []client.RevisionComparisonQualityProducerChange{{
						Pipeline: "build", BaseJobID: "job-base", HeadJobID: "job-head",
						Change: "changed", ChangedFields: []string{"checks"}, BaseState: "success", HeadState: "success",
						BaseChecks: &client.DatasetQualityCheckCounts{Passed: 2},
						HeadChecks: &client.DatasetQualityCheckCounts{Passed: 1, Failed: 1},
					}},
					ContractChanges: []client.RevisionComparisonQualityContractChange{{
						Contract: client.DatasetContractRef{Name: "orders", Version: 1, Hash: "contract-hash"},
						PathGlob: "/*.csv", Change: "changed", ChangedFields: []string{"outcome"},
						BaseOutcome: "passed", HeadOutcome: "failed",
						BaseFindings: &client.DatasetQualityFindingCounts{},
						HeadFindings: &client.DatasetQualityFindingCounts{Breaking: 1},
					}},
					FindingsDelta: client.RevisionComparisonQualityFindingDelta{Breaking: 1},
				},
			},
			Cost: client.RevisionComparisonCost{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusChanged),
				Assumptions: client.CostAssumptions{
					Currency: "EUR", ElectricityPerKWh: 0.2, CPUHour: 0.1, GPUHour: 0.5,
					StorageGBMonth: 0.02, WattsPerCPU: 25, WattsPerGPU: 300, BaseWatts: 50,
					Source: client.CostAssumptionSourceMixed, Defaulted: []string{"electricityPerKWh"},
				},
				Base: &client.RevisionComparisonCostSide{
					Items: []client.CostEstimateItem{{
						Kind: "job", ID: "job-base", Pipeline: "build", State: "success", UsageKnown: true,
						MeasuredUsage: client.CostMeasuredUsage{UsageJobs: 1, CPUSeconds: 1, ExecutionSeconds: 2, WallSeconds: 3},
						Estimate: client.CostBreakdown{
							CPUCompute: client.CostLine{Available: true, Amount: 0.5},
							Total:      client.CostLine{Available: true, Amount: 1.5},
						},
					}},
					MeasuredUsage: client.CostMeasuredUsage{UsageJobs: 1, CPUSeconds: 1, ExecutionSeconds: 2, WallSeconds: 3},
					Estimate: client.CostBreakdown{
						CPUCompute: client.CostLine{Available: true, Amount: 0.5},
						Total:      client.CostLine{Available: true, Amount: 1.5},
					},
					MissingUsageJobs: []string{}, UnavailableProducers: []client.RevisionComparisonCostUnavailable{},
					Complete: true,
				},
				Head: client.RevisionComparisonCostSide{
					Items: []client.CostEstimateItem{{
						Kind: "job", ID: "job-head", Pipeline: "build", State: "success", UsageKnown: true,
						MeasuredUsage: client.CostMeasuredUsage{UsageJobs: 1, CPUSeconds: 3, ExecutionSeconds: 6, WallSeconds: 8},
						Estimate: client.CostBreakdown{
							CPUCompute: client.CostLine{Available: true, Amount: 1.0},
							Total:      client.CostLine{Available: true, Amount: 3.0},
						},
					}},
					MeasuredUsage: client.CostMeasuredUsage{UsageJobs: 1, CPUSeconds: 3, ExecutionSeconds: 6, WallSeconds: 8},
					Estimate: client.CostBreakdown{
						CPUCompute: client.CostLine{Available: true, Amount: 1.0},
						Total:      client.CostLine{Available: true, Amount: 3.0},
					},
					MissingUsageJobs: []string{}, UnavailableProducers: []client.RevisionComparisonCostUnavailable{},
					Complete: true,
				},
				Delta: client.RevisionComparisonCostDelta{
					CostComparison: client.CostComparison{
						Currency:    "EUR",
						Total:       client.CostDelta{Available: true, Amount: 1.5},
						CPUCompute:  client.CostDelta{Available: true, Amount: 0.5},
						GPUCompute:  client.CostDelta{Available: true, Amount: 0},
						Electricity: client.CostDelta{Available: true, Amount: 0.5},
						Storage:     client.CostDelta{Available: true, Amount: 0.5},
					},
					MeasuredUsage: client.RevisionComparisonUsageDelta{
						Available: true, CPUSeconds: 2, GPUSeconds: 0,
						ExecutionSeconds: 4, WallSeconds: 5, IncrementalStorageBytes: 100,
					},
				},
				Notes: []string{"estimates are deterministic references, not provider quotes"},
			},
			Promotion: client.RevisionComparisonPromotion{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusBlocked),
				Assessment:               client.RevisionComparisonAssessment{Base: baseAssessment, Head: headAssessment},
				AssessmentChanges: []client.RevisionComparisonAssessmentChange{
					{Field: "classification", Base: "production_ready", Head: "blocked"},
					{Field: "productionEligible", Base: "true", Head: "false"},
				},
				HeadClassification:     "blocked",
				HeadProductionEligible: false,
				Destination: &client.RevisionComparisonDestinationPlan{
					Ref: "data@prod", Repo: "data", Branch: "prod",
					DestinationPolicySource: "destination_default", ValidationPolicy: "require",
					AllowEmpty: false, ExpectedDestinationHead: "abc123",
					ResultRevision: "0123456789abcdef", RollbackRevision: &rb, NoChanges: false,
					PlanHash: "plan-hash", Applyable: false,
					Blocking: []client.PromotionBlocking{{
						Code: "validation_failed", Message: "required validation failed",
						CheckIDs: []string{"check-1"}, Reasons: []string{"quality"}, ProducerJobID: "job-head",
					}},
					Warnings: []string{"destination policy default applied"},
					Validation: client.PromotionValidation{
						Policy: "require", Outcome: "failed", Revision: "0123456789abcdef",
						Checks: []client.PromotionCheck{{
							ID: "check-1", Kind: "quality", Pipeline: "build",
							Required: true, Status: "failed", Reason: "contract failed",
						}},
						Overridden: false,
					},
					Delivery: client.PromotionDelivery{
						Key: "delivery-1", Existing: false, Notify: true,
						Action: "will_deliver", Reason: "new revision",
					},
					DownstreamSummary: client.PromotionDownstreamSummary{
						Direct: 1, Downstream: 1, WillTrigger: 1, EstimatedJobs: 2,
					},
				},
			},
			Downstream: client.RevisionComparisonDownstream{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusAffected),
				Head: client.RevisionComparisonDownstreamSide{
					Revision: head, EffectiveBranch: "staging",
					Summary: client.ImpactSummary{Direct: 1, Downstream: 1, Total: 2, AffectedJobs: 2},
					AffectedPipelines: []client.ImpactPipeline{{
						Pipeline: "p-direct", Role: "direct", Hop: 0,
						Branches: []string{"staging"}, Via: []string{"raw"},
						Bindings: []client.ImpactBinding{}, State: "running", Version: 1,
						BlockedBy: []string{}, Jobs: []client.ImpactJob{}, JobCount: 1,
					}},
					AffectedBranches: []string{"master"}, Warnings: []string{},
				},
				Base: &client.RevisionComparisonDownstreamSide{
					Revision: base, EffectiveBranch: "master",
					Summary: client.ImpactSummary{}, AffectedPipelines: []client.ImpactPipeline{},
					AffectedBranches: []string{}, Warnings: []string{},
				},
				Delta: client.RevisionComparisonDownstreamDelta{
					PipelinesAdded: []string{"p-direct"}, PipelinesRemoved: []string{}, PipelinesRetained: []string{},
					BranchesAdded: []string{}, BranchesRemoved: []string{}, BranchesRetained: []string{"master"},
					AffectedJobsDelta: 2, SameEffectiveBranch: false, StaticPipelineSetsEqual: true,
					Note: "consumer matching is repository+branch scoped",
				},
				Destination: &client.RevisionComparisonDownstreamDestination{
					Repo: "data", Branch: "prod",
					Summary:        client.PromotionDownstreamSummary{Direct: 1, Downstream: 1, WillTrigger: 1, EstimatedJobs: 2},
					DeliveryAction: "will_deliver", DeliveryReason: "new revision", Notify: true,
				},
			},
		},
		Gaps: []client.DatasetGap{}, Truncated: false, Complete: true,
	}
}

func revisionComparisonGapDoc() client.RevisionComparison {
	gap := func(code, subject, message string) []client.DatasetGap {
		return []client.DatasetGap{{Code: code, Subject: subject, Message: message}}
	}
	answer := func(status string, gaps []client.DatasetGap, truncated bool) client.RevisionComparisonAnswer {
		return client.RevisionComparisonAnswer{
			Status: status, Reasons: []client.RevisionComparisonReason{},
			Evidence: []client.RevisionComparisonEvidence{}, Gaps: gaps,
			Truncated: truncated, Complete: len(gaps) == 0 && !truncated,
		}
	}
	head := client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "0123456789abcdef", Branch: "master"}
	base := client.DatasetRevisionRef{Repo: "data", Ref: "parent", Kind: "commit", Commit: "fedcba9876543210", Branch: "master"}
	allGaps := []client.DatasetGap{
		{Code: "view_unavailable", Subject: "head", Message: "diff view unavailable"},
		{Code: "missing_input_commit", Subject: "c-missing", Message: "input commit is absent from the store"},
		{Code: "missing_manifest", Subject: "job-head", Message: "producer manifest is missing"},
		{Code: "profile_truncated", Subject: "head", Message: "profile scan reached its bound"},
		{Code: "quality_unavailable", Subject: "head", Message: "quality evidence is unavailable"},
		{Code: "missing_usage", Subject: "job-head", Message: "job usage document is missing"},
		{Code: "assessment_unavailable", Subject: "head", Message: "assessment evidence is unavailable"},
		{Code: "impact_unavailable", Subject: "head", Message: "impact derivation is unavailable"},
	}
	return client.RevisionComparison{
		SchemaVersion: client.RevisionComparisonSchemaVersion,
		Base:          &base, Head: head, BaseSource: "parent",
		Bounds: client.RevisionComparisonBounds{JobsLimit: 100, MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576},
		Assessment: client.RevisionComparisonAssessment{
			Base: &client.AssessmentSummary{Available: false, Origin: client.AssessmentOriginAbsent, Reasons: []client.AssessmentReason{}, Warnings: []client.AssessmentWarning{}},
			Head: &client.AssessmentSummary{Available: false, Origin: client.AssessmentOriginAbsent, Reasons: []client.AssessmentReason{}, Warnings: []client.AssessmentWarning{}},
		},
		Answers: client.RevisionComparisonAnswers{
			WhatChanged: client.RevisionComparisonWhatChanged{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("view_unavailable", "head", "diff view unavailable"), false),
				RenameDetection:          "none", Summary: client.DatasetDiffSummary{},
			},
			Inputs: client.RevisionComparisonInputs{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("missing_input_commit", "c-missing", "input commit is absent from the store"), false),
				Base:                     &client.RevisionComparisonInputSide{Producers: []client.RevisionComparisonProducer{}, InputCommits: []string{}},
				Head:                     client.RevisionComparisonInputSide{Producers: []client.RevisionComparisonProducer{}, InputCommits: []string{}},
				Changes:                  []client.RevisionComparisonInputChange{}, ChangedCommits: []client.RevisionComparisonCommitChange{},
				MissingCommits: []string{"c-missing"},
			},
			Pipeline: client.RevisionComparisonPipeline{
				RevisionComparisonAnswer: client.RevisionComparisonAnswer{
					Status: client.RevisionComparisonStatusUnknown,
					Reasons: []client.RevisionComparisonReason{{
						Code: "missing_producer_manifest", Message: "manifest evidence is missing",
					}},
					Evidence: []client.RevisionComparisonEvidence{},
					Gaps:     gap("missing_manifest", "job-head", "producer manifest is missing"),
					Complete: false,
				},
				Base:    &client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}},
				Head:    client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}},
				Changes: []client.RevisionComparisonPipelineChange{},
			},
			Schema: client.RevisionComparisonSchema{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("profile_truncated", "head", "profile scan reached its bound"), true),
				Scope:                    "csv_tsv_only",
				Head: client.RevisionComparisonSchemaSide{
					Summary: client.RevisionComparisonProfileSummary{}, Formats: []client.DatasetProfileFormat{},
				},
				Delta: client.RevisionComparisonSchemaDelta{
					SchemaChanges: []client.DatasetProfileSchemaChange{},
					Formats:       []client.RevisionComparisonSchemaFormatDelta{},
				},
			},
			Quality: client.RevisionComparisonQuality{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("quality_unavailable", "head", "quality evidence is unavailable"), false),
				Head: client.DatasetQuality{
					Revision: head, ProducerJobs: []client.DatasetQualityProducerJob{}, ContractBindings: []client.DatasetQualityContractBinding{},
					ContractEvaluations: []client.DatasetQualityContractEvaluation{}, Gaps: []client.DatasetGap{},
				},
				Delta: client.RevisionComparisonQualityDelta{
					ProducerChanges: []client.RevisionComparisonQualityProducerChange{},
					ContractChanges: []client.RevisionComparisonQualityContractChange{},
				},
			},
			Cost: client.RevisionComparisonCost{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("missing_usage", "job-head", "job usage document is missing"), false),
				Assumptions:              client.DefaultCostAssumptions(),
				Head: client.RevisionComparisonCostSide{
					Items: []client.CostEstimateItem{}, MissingUsageJobs: []string{"job-head"},
					UnavailableProducers: []client.RevisionComparisonCostUnavailable{{
						Kind: "connector", ID: "events", Reason: "connector has no job usage",
					}},
				},
				Delta: client.RevisionComparisonCostDelta{MeasuredUsage: client.RevisionComparisonUsageDelta{Reason: "usage missing on head"}},
				Notes: []string{},
			},
			Promotion: client.RevisionComparisonPromotion{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("assessment_unavailable", "head", "assessment evidence is unavailable"), false),
				Assessment:               client.RevisionComparisonAssessment{},
				AssessmentChanges:        []client.RevisionComparisonAssessmentChange{},
			},
			Downstream: client.RevisionComparisonDownstream{
				RevisionComparisonAnswer: answer(client.RevisionComparisonStatusUnknown, gap("impact_unavailable", "head", "impact derivation is unavailable"), false),
				Head: client.RevisionComparisonDownstreamSide{
					Revision: head, AffectedPipelines: []client.ImpactPipeline{},
					AffectedBranches: []string{}, Warnings: []string{},
				},
				Delta: client.RevisionComparisonDownstreamDelta{
					PipelinesAdded: []string{}, PipelinesRemoved: []string{}, PipelinesRetained: []string{},
					BranchesAdded: []string{}, BranchesRemoved: []string{}, BranchesRetained: []string{},
				},
			},
		},
		Gaps: allGaps, Truncated: true, Complete: false,
	}
}

func revisionComparisonTestServer(t *testing.T, handler func(r *http.Request) (client.RevisionComparison, int, string)) (*httptest.Server, *map[string]string, *int) {
	t.Helper()
	lastQuery := map[string]string{}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		lastQuery = map[string]string{}
		for k := range r.URL.Query() {
			lastQuery[k] = r.URL.Query().Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/compare" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		doc, status, message := handler(r)
		if status >= 400 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(srv.Close)
	return srv, &lastQuery, &calls
}

func useRevisionComparisonAddr(t *testing.T, srv *httptest.Server) {
	t.Helper()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })
}

func TestRevisionCompareCLIJSONAndHumanParity(t *testing.T) {
	doc := revisionComparisonTestDoc()
	srv, lastQuery, _ := revisionComparisonTestServer(t, func(r *http.Request) (client.RevisionComparison, int, string) {
		return doc, 0, ""
	})
	useRevisionComparisonAddr(t, srv)

	args := []string{
		"data@v1", "data@staging", "--destination", "data@prod",
		"--jobs-limit", "10", "--max-files", "5", "--max-rows", "20", "--max-bytes", "1000",
		"--currency", "EUR", "--cpu-hour", "0.25",
	}
	out, errOut, err := runJSONContractCommand(t, newRevisionCompareCmd(), append(append([]string{}, args...), "--json")...)
	if err != nil || errOut != "" {
		t.Fatalf("compare --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "compare", out)
	assertSchemaVersion(t, "compare", raw, client.RevisionComparisonSchemaVersion)
	var got client.RevisionComparison
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("compare --json decode: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(got, doc) {
		t.Fatalf("compare --json differs from API document:\ngot  %+v\nwant %+v", got, doc)
	}
	wantQuery := map[string]string{
		"repo": "data", "ref": "staging", "base": "v1", "destination": "data@prod",
		"jobsLimit": "10", "maxFiles": "5", "maxRows": "20", "maxBytes": "1000",
		"currency": "EUR", "cpuHour": "0.25",
	}
	for k, want := range wantQuery {
		if (*lastQuery)[k] != want {
			t.Fatalf("query[%s] = %q, want %q (all=%v)", k, (*lastQuery)[k], want, *lastQuery)
		}
	}
	for _, key := range []string{"electricityPerKWh", "gpuHour", "storageGBMonth", "wattsPerCPU", "wattsPerGPU", "baseWatts"} {
		if _, ok := (*lastQuery)[key]; ok {
			t.Fatalf("unexpected defaulted assumption %q in query: %v", key, *lastQuery)
		}
	}

	human, errOut, err := runJSONContractCommand(t, newRevisionCompareCmd(), args...)
	if err != nil || errOut != "" {
		t.Fatalf("compare human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"revision comparison",
		"base: data@v1 [tag fedcba9876543210 branch=master tag=data@v1] source=explicit",
		"head: data@staging [branch 0123456789abcdef branch=staging]",
		"complete: true truncated: false gaps: 0",
		"bounds: jobsLimit=10 maxFiles=5 maxRows=20 maxBytes=1000",
		"assessment base: origin=persisted persisted=true available=true rulesVersion=1 id=ra-base hash=hash-base classification=production_ready productionEligible=true",
		"- reason quality_policy_present blocking=false: policy passed",
		"- warning minor_warning: heads up",
		"assessment head: origin=persisted persisted=true available=true rulesVersion=1 id=ra-head hash=hash-head classification=blocked productionEligible=false",
		"- reason missing_quality blocking=true: quality evidence missing",
		"changes: status=changed complete=true truncated=false reasons=1 evidence=2 gaps=0",
		"reason file_changes: 1 added path",
		"evidence diff fedcba9876543210..0123456789abcdef -> /api/v1/datasets/diff?fromRef=fedcba9876543210&toRef=0123456789abcdef",
		"summary: added=1 modified=0 deleted=0 unchanged=0 totalChanges=1 addedBytes=3",
		"inputs: status=changed complete=true truncated=false",
		"producer origin=job jobId=job-base pipeline=build pipelineVersion=1",
		"change pipeline=build kind=input key=raw repo=raw@master connector= change=changed fields=commit base=(kind=input path=[0] key=raw repo=raw@master commit=c0) head=(kind=input path=[0] key=raw repo=raw@master commit=c1)",
		"changedCommit c1 added",
		"pipeline: status=changed complete=true truncated=false",
		"change pipeline=build origin=job change=changed fields=pipelineVersion, executionPlanHash",
		"field pipelineVersion base=1 head=2 changed=true",
		"field executionPlanHash base=plan-1 head=plan-2 changed=true",
		"schema: status=changed complete=true truncated=false",
		"scope: csv_tsv_only",
		"schemaChange path=data.csv kind=added_column column=amount",
		"formatDelta format=csv baseFiles=1 headFiles=2 baseBytes=10 headBytes=20 filesDelta=1 bytesDelta=10",
		"delta: totalFilesDelta=1 totalBytesDelta=10 tabularFilesDelta=1 filesProfiledDelta=1",
		"quality: status=changed complete=true truncated=false",
		"base: outcome=passed producerJobs=0",
		"head: outcome=failed producerJobs=0",
		"delta: outcomeChanged=true baseOutcome=passed headOutcome=failed findingsDelta breaking=1 warning=0 info=0",
		"producerChange pipeline=build change=changed fields=checks baseJobId=job-base headJobId=job-head baseState=success headState=success",
		"contractChange contract=orders@1 pathGlob=/*.csv change=changed fields=outcome baseOutcome=passed headOutcome=failed",
		"cost: status=changed complete=true truncated=false",
		"assumptions: currency=EUR electricityPerKWh=0.2 cpuHour=0.1 gpuHour=0.5 storageGBMonth=0.02 wattsPerCPU=25 wattsPerGPU=300 baseWatts=50 source=mixed defaulted=electricityPerKWh",
		"note: estimates are deterministic references, not provider quotes",
		"item job:job-base pipeline=build state=success usageKnown=true estimate=(available=true amount=1.50000000)",
		"delta: currency=EUR total=(available=true amount=1.50000000)",
		"measuredUsageDelta: available=true cpuSeconds=2.000000 gpuSeconds=0.000000 executionSeconds=4.000000 wallSeconds=5.000000 incrementalStorageBytes=100",
		"promotion: status=blocked complete=true truncated=false",
		"headClassification: blocked productionEligible=false",
		"assessmentChange field=classification base=production_ready head=blocked",
		"destination: data@prod repo=data branch=prod policySource=destination_default validationPolicy=require allowEmpty=false",
		"expectedDestinationHead=abc123 resultRevision=0123456789abcdef rollbackRevision=abc123 noChanges=false planHash=plan-hash applyable=false",
		"blocking validation_failed: required validation failed checkIds=check-1 reasons=quality producerJobId=job-head",
		"warning destination policy default applied",
		"validation: policy=require outcome=failed revision=0123456789abcdef checks=1 overridden=false",
		"check check-1 kind=quality required=true status=failed pipeline=build reason=contract failed",
		"delivery: key=delivery-1 existing=false existingState= notify=true action=will_deliver reason=new revision",
		"downstream: direct=1 downstream=1 willTrigger=1 estimatedJobs=2",
		"downstream: status=affected complete=true truncated=false",
		"revision=data@v1 [tag fedcba9876543210 branch=master tag=data@v1] effectiveBranch=master",
		"revision=data@staging [branch 0123456789abcdef branch=staging] effectiveBranch=staging",
		"pipeline p-direct role=direct hop=0 state=running stopped=false version=1 jobCount=1",
		"delta: pipelinesAdded=p-direct pipelinesRemoved=(none) pipelinesRetained=(none) branchesAdded=(none) branchesRemoved=(none) branchesRetained=master",
		"note: consumer matching is repository+branch scoped",
		"destination: repo=data branch=prod deliveryAction=will_deliver deliveryReason=new revision notify=true",
		"all gaps: 0",
		"next steps:",
		"sandman diff data@fedcba9876543210 data@0123456789abcdef",
		"sandman lineage data@0123456789abcdef",
		"sandman impact data@0123456789abcdef",
		"sandman explain commit 0123456789abcdef",
		"sandman promote plan data@0123456789abcdef --to data@prod",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("compare human output missing %q:\n%s", want, human)
		}
	}

	// A bare destination branch is resolved in the head repository.
	out, errOut, err = runJSONContractCommand(t, newRevisionCompareCmd(), "data@v1", "data@staging", "--destination", "prod", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("compare bare destination: %v stderr=%s", err, errOut)
	}
	if (*lastQuery)["destination"] != "data@prod" {
		t.Fatalf("bare destination query = %q, want data@prod", (*lastQuery)["destination"])
	}
}

func TestExplainRevisionCLIJSONAndHuman(t *testing.T) {
	doc := revisionComparisonTestDoc()
	srv, lastQuery, _ := revisionComparisonTestServer(t, func(r *http.Request) (client.RevisionComparison, int, string) {
		out := doc
		if r.URL.Query().Get("base") == "" {
			out.BaseSource = "parent"
		}
		return out, 0, ""
	})
	useRevisionComparisonAddr(t, srv)

	out, errOut, err := runJSONContractCommand(t, newExplainRevisionCmd(), "data@staging", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("explain revision --json: %v stderr=%s", err, errOut)
	}
	var got client.RevisionComparison
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("explain revision --json decode: %v\n%s", err, out)
	}
	if got.BaseSource != "parent" || got.Head.Ref != "staging" {
		t.Fatalf("explain revision decoded = %+v", got)
	}
	if (*lastQuery)["repo"] != "data" || (*lastQuery)["ref"] != "staging" {
		t.Fatalf("explain revision query = %v", *lastQuery)
	}
	for _, key := range []string{"base", "destination", "jobsLimit", "maxFiles", "maxRows", "maxBytes"} {
		if _, ok := (*lastQuery)[key]; ok {
			t.Fatalf("explain revision unexpected query %q: %v", key, *lastQuery)
		}
	}

	human, errOut, err := runJSONContractCommand(t, newExplainRevisionCmd(), "data@staging")
	if err != nil || errOut != "" {
		t.Fatalf("explain revision human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"base: data@v1 [tag fedcba9876543210 branch=master tag=data@v1] source=parent",
		"changes: status=changed",
		"promotion: status=blocked",
		"sandman diff data@fedcba9876543210 data@0123456789abcdef",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("explain revision human output missing %q:\n%s", want, human)
		}
	}
}

func TestRevisionCompareValidationErrors(t *testing.T) {
	srv, _, calls := revisionComparisonTestServer(t, func(r *http.Request) (client.RevisionComparison, int, string) {
		return revisionComparisonTestDoc(), 0, ""
	})
	useRevisionComparisonAddr(t, srv)

	cases := []struct {
		name string
		cmd  func() *cobra.Command
		args []string
		want string
	}{
		{"compare missing arg", newRevisionCompareCmd, []string{"data@v1", "--json"}, "accepts 2 arg(s)"},
		{"compare malformed head", newRevisionCompareCmd, []string{"data@v1", "data@", "--json"}, "head revision"},
		{"compare malformed base", newRevisionCompareCmd, []string{"@v1", "data@staging", "--json"}, "base revision"},
		{"compare cross-repo base", newRevisionCompareCmd, []string{"other@v1", "data@staging", "--json"}, "must share a repository"},
		{"compare negative jobs-limit", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--jobs-limit", "-1", "--json"}, "jobs-limit"},
		{"compare negative max-files", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--max-files", "-1", "--json"}, "max-files"},
		{"compare negative max-rows", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--max-rows", "-1", "--json"}, "max-rows"},
		{"compare negative max-bytes", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--max-bytes", "-1", "--json"}, "max-bytes"},
		{"compare invalid cost assumption", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--cpu-hour", "-1", "--json"}, "cpuHour"},
		{"compare malformed destination", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--destination", "data@", "--json"}, "destination"},
		{"compare cross-repo destination", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--destination", "other@prod", "--json"}, "destination must be the same repository"},
		{"compare empty destination", newRevisionCompareCmd, []string{"data@v1", "data@staging", "--destination", "", "--json"}, "must not be empty"},
		{"explain revision malformed", newExplainRevisionCmd, []string{"data@", "--json"}, "revision"},
		{"explain revision negative bound", newExplainRevisionCmd, []string{"data@staging", "--max-rows", "-2", "--json"}, "max-rows"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, tc.cmd(), tc.args...)
			if err == nil {
				t.Fatalf("%s: expected error, stdout=%s", tc.name, out)
			}
			if got := ExitCode(err); got != 2 {
				t.Fatalf("%s: exit code = %d, want 2 (err=%v)", tc.name, got, err)
			}
			if out != "" {
				t.Fatalf("%s: stdout = %q, want empty", tc.name, out)
			}
			if !strings.Contains(errOut, tc.want) {
				t.Fatalf("%s: stderr missing %q: %s", tc.name, tc.want, errOut)
			}
			assertEnvelope(t, tc.name, errOut, ErrorCodeUsage, 2, 0)
		})
	}
	if *calls != 0 {
		t.Fatalf("validation errors issued %d API request(s), want 0", *calls)
	}

	// Human-mode usage errors use the shared prefix and exit code 2.
	out, errOut, err := runJSONContractCommand(t, newRevisionCompareCmd(), "other@v1", "data@staging")
	if err == nil || ExitCode(err) != 2 || out != "" {
		t.Fatalf("human validation: exit=%d err=%v stdout=%q", ExitCode(err), err, out)
	}
	if !strings.Contains(errOut, "sandman: compare:") || !strings.Contains(errOut, "must share a repository") {
		t.Fatalf("human validation stderr = %q", errOut)
	}
	if *calls != 0 {
		t.Fatalf("human validation issued %d API request(s), want 0", *calls)
	}
}

func TestRevisionCompareMissingEvidenceGapsAndTruncation(t *testing.T) {
	doc := revisionComparisonGapDoc()
	srv, _, _ := revisionComparisonTestServer(t, func(r *http.Request) (client.RevisionComparison, int, string) {
		return doc, 0, ""
	})
	useRevisionComparisonAddr(t, srv)

	out, errOut, err := runJSONContractCommand(t, newRevisionCompareCmd(), "data@parent", "data@master", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("gaps --json: %v stderr=%s", err, errOut)
	}
	var got client.RevisionComparison
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("gaps --json decode: %v\n%s", err, out)
	}
	if got.Complete || !got.Truncated || len(got.Gaps) != len(doc.Gaps) {
		t.Fatalf("gaps document completeness = complete=%t truncated=%t gaps=%d, want false/true/%d",
			got.Complete, got.Truncated, len(got.Gaps), len(doc.Gaps))
	}
	statuses := []string{
		got.Answers.WhatChanged.Status, got.Answers.Inputs.Status, got.Answers.Pipeline.Status,
		got.Answers.Schema.Status, got.Answers.Quality.Status, got.Answers.Cost.Status,
		got.Answers.Promotion.Status, got.Answers.Downstream.Status,
	}
	for i, status := range statuses {
		if status != client.RevisionComparisonStatusUnknown {
			t.Fatalf("answer %d status = %q, want unknown", i, status)
		}
	}
	for _, gap := range doc.Gaps {
		if !strings.Contains(out, gap.Code) {
			t.Fatalf("JSON missing gap code %q", gap.Code)
		}
	}

	human, errOut, err := runJSONContractCommand(t, newRevisionCompareCmd(), "data@parent", "data@master")
	if err != nil || errOut != "" {
		t.Fatalf("gaps human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"complete: false truncated: true gaps: 8",
		"incomplete: gaps=8 truncated=true",
		"changes: status=unknown complete=false truncated=false",
		"gap view_unavailable head: diff view unavailable",
		"reason missing_producer_manifest: manifest evidence is missing",
		"gap missing_input_commit c-missing: input commit is absent from the store",
		"schema: status=unknown complete=false truncated=true",
		"gap profile_truncated head: profile scan reached its bound",
		"quality: status=unknown complete=false truncated=false",
		"gap quality_unavailable head: quality evidence is unavailable",
		"cost: status=unknown complete=false truncated=false",
		"missingUsageJobs=job-head",
		"unavailableProducer connector:events pipeline= reason=connector has no job usage",
		"measuredUsageDelta: available=false",
		"reason=usage missing on head",
		"promotion: status=unknown complete=false truncated=false",
		"gap assessment_unavailable head: assessment evidence is unavailable",
		"downstream: status=unknown complete=false truncated=false",
		"gap impact_unavailable head: impact derivation is unavailable",
		"all gaps: 8",
		"- missing_usage job-head: job usage document is missing",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("gaps human output missing %q:\n%s", want, human)
		}
	}
	if strings.Contains(human, "sandman promote plan") {
		t.Fatalf("gaps human output must not offer promote plan without a destination:\n%s", human)
	}
}

func TestRevisionCompareAPIErrorExitCodes(t *testing.T) {
	srv, _, _ := revisionComparisonTestServer(t, func(r *http.Request) (client.RevisionComparison, int, string) {
		switch r.URL.Query().Get("ref") {
		case "missing":
			return client.RevisionComparison{}, http.StatusNotFound, `revision "missing" not found`
		case "bad":
			return client.RevisionComparison{}, http.StatusBadRequest, "malformed revision"
		default:
			return revisionComparisonTestDoc(), 0, ""
		}
	})
	useRevisionComparisonAddr(t, srv)

	out, errOut, err := runJSONContractCommand(t, newRevisionCompareCmd(), "data@v1", "data@missing", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("compare not-found: exit=%d err=%v stdout=%q", ExitCode(err), err, out)
	}
	assertEnvelope(t, "compare not-found", errOut, ErrorCodeNotFound, 1, http.StatusNotFound)

	out, errOut, err = runJSONContractCommand(t, newExplainRevisionCmd(), "data@missing", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("explain revision not-found: exit=%d err=%v stdout=%q", ExitCode(err), err, out)
	}
	assertEnvelope(t, "explain revision not-found", errOut, ErrorCodeNotFound, 1, http.StatusNotFound)

	out, errOut, err = runJSONContractCommand(t, newRevisionCompareCmd(), "data@v1", "data@bad", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("compare bad request: exit=%d err=%v stdout=%q", ExitCode(err), err, out)
	}
	assertEnvelope(t, "compare bad request", errOut, ErrorCodeAPI, 1, http.StatusBadRequest)

	out, errOut, err = runJSONContractCommand(t, newRevisionCompareCmd(), "data@v1", "data@missing")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("compare human not-found: exit=%d err=%v stdout=%q", ExitCode(err), err, out)
	}
	if !strings.Contains(errOut, "sandman: compare:") || !strings.Contains(errOut, "not found") {
		t.Fatalf("human API error stderr = %q", errOut)
	}
}

func TestExplainRevisionNoBaseJSONAndHuman(t *testing.T) {
	head := client.DatasetRevisionRef{Repo: "data", Ref: "root", Kind: "commit", Commit: "0123456789abcdef", Branch: "master"}
	notApplicable := client.RevisionComparisonAnswer{
		Status: client.RevisionComparisonStatusNotApplicable,
		Reasons: []client.RevisionComparisonReason{{
			Code: "no_base", Message: "no base revision was resolved",
		}},
		Evidence: []client.RevisionComparisonEvidence{}, Gaps: []client.DatasetGap{},
		Complete: true,
	}
	doc := client.RevisionComparison{
		SchemaVersion: client.RevisionComparisonSchemaVersion,
		Base:          nil, Head: head, BaseSource: "none",
		Bounds: client.RevisionComparisonBounds{JobsLimit: 100, MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576},
		Assessment: client.RevisionComparisonAssessment{
			Base: nil,
			Head: &client.AssessmentSummary{Available: false, Origin: client.AssessmentOriginExternal, Reasons: []client.AssessmentReason{}, Warnings: []client.AssessmentWarning{}},
		},
		Answers: client.RevisionComparisonAnswers{
			WhatChanged: client.RevisionComparisonWhatChanged{RevisionComparisonAnswer: notApplicable, RenameDetection: "none"},
			Inputs:      client.RevisionComparisonInputs{RevisionComparisonAnswer: notApplicable, Head: client.RevisionComparisonInputSide{Producers: []client.RevisionComparisonProducer{}, InputCommits: []string{}}, Changes: []client.RevisionComparisonInputChange{}, ChangedCommits: []client.RevisionComparisonCommitChange{}, MissingCommits: []string{}},
			Pipeline:    client.RevisionComparisonPipeline{RevisionComparisonAnswer: notApplicable, Head: client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}}, Changes: []client.RevisionComparisonPipelineChange{}},
			Schema: client.RevisionComparisonSchema{
				RevisionComparisonAnswer: notApplicable, Scope: "csv_tsv_only",
				Head:  client.RevisionComparisonSchemaSide{Summary: client.RevisionComparisonProfileSummary{}, Formats: []client.DatasetProfileFormat{}},
				Delta: client.RevisionComparisonSchemaDelta{SchemaChanges: []client.DatasetProfileSchemaChange{}, Formats: []client.RevisionComparisonSchemaFormatDelta{}},
			},
			Quality: client.RevisionComparisonQuality{
				RevisionComparisonAnswer: notApplicable,
				Head:                     client.DatasetQuality{Revision: head, ProducerJobs: []client.DatasetQualityProducerJob{}, ContractBindings: []client.DatasetQualityContractBinding{}, ContractEvaluations: []client.DatasetQualityContractEvaluation{}, Gaps: []client.DatasetGap{}},
				Delta:                    client.RevisionComparisonQualityDelta{ProducerChanges: []client.RevisionComparisonQualityProducerChange{}, ContractChanges: []client.RevisionComparisonQualityContractChange{}},
			},
			Cost: client.RevisionComparisonCost{
				RevisionComparisonAnswer: notApplicable, Assumptions: client.DefaultCostAssumptions(),
				Head:  client.RevisionComparisonCostSide{Items: []client.CostEstimateItem{}, MissingUsageJobs: []string{}, UnavailableProducers: []client.RevisionComparisonCostUnavailable{}},
				Notes: []string{},
			},
			Promotion: client.RevisionComparisonPromotion{
				RevisionComparisonAnswer: notApplicable, AssessmentChanges: []client.RevisionComparisonAssessmentChange{},
			},
			Downstream: client.RevisionComparisonDownstream{
				RevisionComparisonAnswer: notApplicable,
				Head: client.RevisionComparisonDownstreamSide{
					Revision: head, EffectiveBranch: "master", AffectedPipelines: []client.ImpactPipeline{},
					AffectedBranches: []string{}, Warnings: []string{},
				},
				Delta: client.RevisionComparisonDownstreamDelta{
					PipelinesAdded: []string{}, PipelinesRemoved: []string{}, PipelinesRetained: []string{},
					BranchesAdded: []string{}, BranchesRemoved: []string{}, BranchesRetained: []string{},
				},
			},
		},
		Gaps: []client.DatasetGap{}, Complete: true,
	}
	srv, _, _ := revisionComparisonTestServer(t, func(r *http.Request) (client.RevisionComparison, int, string) {
		return doc, 0, ""
	})
	useRevisionComparisonAddr(t, srv)

	out, errOut, err := runJSONContractCommand(t, newExplainRevisionCmd(), "data@root", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("no-base --json: %v stderr=%s", err, errOut)
	}
	var got client.RevisionComparison
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("no-base --json decode: %v\n%s", err, out)
	}
	if got.Base != nil || got.BaseSource != "none" {
		t.Fatalf("no-base JSON base = %+v source=%q, want null/none", got.Base, got.BaseSource)
	}
	if !strings.Contains(out, `"base": null`) {
		t.Fatalf("no-base JSON must emit explicit null base:\n%s", out)
	}

	human, errOut, err := runJSONContractCommand(t, newExplainRevisionCmd(), "data@root")
	if err != nil || errOut != "" {
		t.Fatalf("no-base human: %v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"base: (none) source=none",
		"assessment base: (none)",
		"changes: status=not_applicable complete=true",
		"reason no_base: no base revision was resolved",
		"complete: true truncated: false gaps: 0",
		"sandman lineage data@0123456789abcdef",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("no-base human output missing %q:\n%s", want, human)
		}
	}
	if strings.Contains(human, "sandman diff ") || strings.Contains(human, "sandman promote plan") {
		t.Fatalf("no-base human output must not offer diff/promote drill-downs:\n%s", human)
	}
}

func TestRevisionCompareHelpSurfaceAndRegistry(t *testing.T) {
	compareMeta, ok := CommandMetadataFor("compare")
	if !ok {
		t.Fatal("compare missing from command registry")
	}
	if compareMeta.Group != GroupWorkingWithData {
		t.Fatalf("compare group = %q", compareMeta.Group)
	}
	if strings.TrimSpace(compareMeta.Example) == "" || strings.TrimSpace(compareMeta.Short) == "" {
		t.Fatalf("compare metadata incomplete: %+v", compareMeta)
	}
	revisionMeta, ok := CommandMetadataFor("explain revision")
	if !ok {
		t.Fatal("explain revision missing from command registry")
	}
	if group, ok := DefaultCommandRegistry.GroupForPath("explain revision"); !ok || group != GroupDevelopingPipelines {
		t.Fatalf("explain revision group = %q, %v", group, ok)
	}
	if strings.TrimSpace(revisionMeta.Example) == "" || strings.TrimSpace(revisionMeta.Short) == "" {
		t.Fatalf("explain revision metadata incomplete: %+v", revisionMeta)
	}
	if explainMeta, ok := CommandMetadataFor("explain"); !ok || !strings.Contains(explainMeta.Short, "revision") {
		t.Fatalf("explain metadata does not mention revision: %+v", explainMeta)
	}

	for _, tc := range []struct {
		name string
		cmd  func() *cobra.Command
		use  string
		meta CommandMetadata
	}{
		{"compare", newRevisionCompareCmd, "compare <base> <head>", compareMeta},
		{"explain revision", newExplainRevisionCmd, "revision <repo@rev>", revisionMeta},
	} {
		cmd := tc.cmd()
		if cmd.Use != tc.use || cmd.Use != tc.meta.Synopsis() {
			t.Fatalf("%s Use = %q, want %q / registry %q", tc.name, cmd.Use, tc.use, tc.meta.Synopsis())
		}
		for _, flag := range []string{
			"destination", "jobs-limit", "max-files", "max-rows", "max-bytes",
			"currency", "electricity-per-kwh", "cpu-hour", "gpu-hour", "storage-gb-month",
			"watts-per-cpu", "watts-per-gpu", "base-watts", "json",
		} {
			if cmd.Flags().Lookup(flag) == nil {
				t.Fatalf("%s missing flag --%s", tc.name, flag)
			}
		}
		out, errOut, err := runJSONContractCommand(t, tc.cmd(), "--help")
		if err != nil || errOut != "" {
			t.Fatalf("%s --help: %v stderr=%s", tc.name, err, errOut)
		}
		for _, want := range []string{"Usage:", tc.use, "--destination", "--jobs-limit", "--max-files", "--max-rows", "--max-bytes", "--json"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s --help missing %q:\n%s", tc.name, want, out)
			}
		}
	}
}
