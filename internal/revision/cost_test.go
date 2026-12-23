package revision

import (
	"testing"

	"sandman/client"
	"sandman/internal/provenance"
)

type fakeCostPort struct{}

func (fakeCostPort) UnavailableBreakdown(reason string) client.CostBreakdown {
	return client.CostBreakdown{
		CPUCompute:  client.CostLine{Available: false, Reason: reason},
		GPUCompute:  client.CostLine{Available: false, Reason: reason},
		Electricity: client.CostLine{Available: false, Reason: reason},
		Storage:     client.CostLine{Available: false, Reason: reason},
		Total:       client.CostLine{Available: false, Reason: reason},
	}
}

func (fakeCostPort) Item(a client.CostAssumptions, meta client.CostEstimateItem, u *client.JobUsage, missingReason string) client.CostEstimateItem {
	if u == nil {
		meta.UsageKnown = false
		meta.MissingReason = missingReason
		meta.Estimate = fakeCostPort{}.UnavailableBreakdown(missingReason)
		return meta
	}
	meta.UsageKnown = true
	meta.MeasuredUsage = client.CostMeasuredUsage{
		UsageJobs: 1, ExecutionSeconds: u.ExecutionSeconds, WallSeconds: u.WallSeconds,
		IncrementalStorageBytes: u.IncrementalStorageBytes,
	}
	amount := u.ExecutionSeconds
	meta.Estimate = client.CostBreakdown{
		CPUCompute:  client.CostLine{Available: true, Amount: amount, Basis: "measured_cpu_seconds"},
		GPUCompute:  client.CostLine{Available: true, Amount: 0, Basis: "gpu_not_requested"},
		Electricity: client.CostLine{Available: true, Amount: 0, Basis: "measured"},
		Storage:     client.CostLine{Available: true, Amount: 0, Basis: "measured"},
		Total:       client.CostLine{Available: true, Amount: amount, Basis: "sum_of_components"},
	}
	return meta
}

func (fakeCostPort) AddMeasuredUsage(dst *client.CostMeasuredUsage, src client.CostMeasuredUsage) {
	dst.UsageJobs += src.UsageJobs
	dst.ExecutionSeconds += src.ExecutionSeconds
	dst.WallSeconds += src.WallSeconds
	dst.IncrementalStorageBytes += src.IncrementalStorageBytes
}

func (fakeCostPort) Notes() []string { return []string{"note"} }

func costTestSide(commit string, producers ...provenance.Producer) *Side {
	return &Side{
		Resolved: ResolvedRevision{Ref: testRevisionRef(commit)},
		Prov:     provenance.RevisionProvenance{Repo: "data", Commit: commit, Found: true, Producers: producers},
		ProvOK:   true,
		Jobs:     map[string]JobRecord{},
	}
}

func TestBuildCostNoBaseGolden(t *testing.T) {
	head := costTestSide("head")
	assumptions := client.CostAssumptions{Currency: "USD"}
	got := BuildCost(head, nil, assumptions, fakeCostPort{})
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "no_base" ||
		got.Delta.Total.Available || got.Delta.Total.Reason != "no_base" ||
		got.Head.Complete || len(got.Head.Items) != 0 || len(got.Head.UnavailableProducers) != 0 {
		t.Fatalf("cost = %+v delta=%+v", got, got.Delta)
	}
	if got.Head.Estimate.Total.Reason != "no_items" {
		t.Fatalf("no-item estimate = %+v", got.Head.Estimate)
	}
}

func TestBuildCostChangedWithUsageAndMissingEvidence(t *testing.T) {
	base := costTestSide("base", provenance.Producer{Kind: "job", JobID: "job-base", Pipeline: "data"})
	base.Jobs["job-base"] = JobRecord{ID: "job-base", Pipeline: "data", State: "success", Usage: &client.JobUsage{ExecutionSeconds: 10, WallSeconds: 12, IncrementalStorageBytes: 100}}
	head := costTestSide("head",
		provenance.Producer{Kind: "job", JobID: "job-head", Pipeline: "data"},
		provenance.Producer{Kind: "job", JobID: "job-missing", Pipeline: "other"},
		provenance.Producer{Kind: "connector", Pipeline: "src"},
	)
	head.Jobs["job-head"] = JobRecord{ID: "job-head", Pipeline: "data", State: "success", Usage: &client.JobUsage{ExecutionSeconds: 25, WallSeconds: 30, IncrementalStorageBytes: 250}}

	got := BuildCost(head, base, client.CostAssumptions{Currency: "USD"}, fakeCostPort{})
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete || got.Truncated {
		t.Fatalf("cost status = %+v", got.RevisionComparisonAnswer)
	}
	if got.Delta.Total.Available || got.Delta.Total.Reason != "right_unavailable" ||
		got.Delta.MeasuredUsage.Available || got.Delta.MeasuredUsage.Reason != "right_unavailable" {
		t.Fatalf("delta = %+v", got.Delta)
	}
	if got.Head.Complete || !got.Base.Complete {
		t.Fatalf("completeness head=%t base=%t", got.Head.Complete, got.Base.Complete)
	}
	if len(got.Head.MissingUsageJobs) != 1 || got.Head.MissingUsageJobs[0] != "job-missing" ||
		len(got.Head.UnavailableProducers) != 1 || got.Head.UnavailableProducers[0].Kind != "connector" ||
		got.Head.UnavailableProducers[0].ID != "src" || got.Head.UnavailableProducers[0].Reason != "connector_usage_not_applicable" {
		t.Fatalf("head side = %+v", got.Head)
	}
	if !GapPresent(got.Gaps, "job_record_missing") || !GapPresent(got.Gaps, "connector_usage_not_applicable") {
		t.Fatalf("gaps = %+v", got.Gaps)
	}
	if len(got.Evidence) != 5 {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
	if len(got.Notes) != 1 || got.Notes[0] != "note" {
		t.Fatalf("notes = %+v", got.Notes)
	}
}

func TestBuildCostNoProducingJobsNotApplicable(t *testing.T) {
	base := costTestSide("base")
	head := costTestSide("head")
	got := BuildCost(head, base, client.CostAssumptions{Currency: "USD"}, fakeCostPort{})
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "no_producing_jobs" {
		t.Fatalf("cost = %+v", got.RevisionComparisonAnswer)
	}
	if got.Base.Complete || len(got.Base.Items) != 0 {
		t.Fatalf("base = %+v", got.Base)
	}
}
