package revision

import (
	"fmt"
	"net/url"
	"sort"

	"sandman/client"
)

const (
	// CostReportMaxItems bounds per-item rows in one revision cost aggregation.
	CostReportMaxItems = 1000
	// CostJobRecordMissingReason marks a producer whose job record is absent.
	CostJobRecordMissingReason = "job_record_missing"
	// UsageMissingReason marks a producer job with no persisted usage document.
	UsageMissingReason = "no_usage_document"
)

// CostPort is the narrow daemon port exposing the authoritative cost
// estimation helpers used by revision cost aggregation.
type CostPort interface {
	UnavailableBreakdown(reason string) client.CostBreakdown
	Item(assumptions client.CostAssumptions, meta client.CostEstimateItem, usage *client.JobUsage, missingReason string) client.CostEstimateItem
	AddMeasuredUsage(dst *client.CostMeasuredUsage, src client.CostMeasuredUsage)
	Notes() []string
}

func costAvailableLine(amount float64, basis string) client.CostLine {
	return client.CostLine{Available: true, Amount: amount, Basis: basis}
}

func costUnavailableLine(reason string) client.CostLine {
	return client.CostLine{Available: false, Reason: reason}
}

type costLineAccumulator struct {
	amount    float64
	available bool
	any       bool
}

func (a *costLineAccumulator) add(l client.CostLine) {
	if !a.any {
		a.available = true
		a.any = true
	}
	a.amount += l.Amount
	a.available = a.available && l.Available
}

func (a *costLineAccumulator) line(basis string) client.CostLine {
	if !a.any {
		return costUnavailableLine("no_items")
	}
	if !a.available {
		return client.CostLine{
			Available: false,
			Amount:    a.amount,
			Basis:     "partial_sum_of_available_items",
			Reason:    "incomplete_items",
		}
	}
	return costAvailableLine(a.amount, basis)
}

func costLineDelta(left, right client.CostLine) client.CostDelta {
	if left.Available && right.Available {
		return client.CostDelta{Available: true, Amount: right.Amount - left.Amount}
	}
	reason := "both_unavailable"
	switch {
	case left.Available:
		reason = "right_unavailable"
	case right.Available:
		reason = "left_unavailable"
	}
	return client.CostDelta{Available: false, Reason: reason}
}

func comparisonCostDeltaLines(left, right client.CostBreakdown) client.CostComparison {
	return client.CostComparison{
		Total:       costLineDelta(left.Total, right.Total),
		CPUCompute:  costLineDelta(left.CPUCompute, right.CPUCompute),
		GPUCompute:  costLineDelta(left.GPUCompute, right.GPUCompute),
		Electricity: costLineDelta(left.Electricity, right.Electricity),
		Storage:     costLineDelta(left.Storage, right.Storage),
	}
}

func comparisonCostSide(side *Side, assumptions client.CostAssumptions, port CostPort) (client.RevisionComparisonCostSide, []client.DatasetGap, int) {
	out := client.RevisionComparisonCostSide{
		Items:                []client.CostEstimateItem{},
		MissingUsageJobs:     []string{},
		UnavailableProducers: []client.RevisionComparisonCostUnavailable{},
	}
	if side == nil {
		out.Estimate = port.UnavailableBreakdown("no_base")
		return out, nil, 0
	}
	gaps := []client.DatasetGap{}
	if !side.ProvOK {
		gaps = append(gaps, client.DatasetGap{
			Code: "provenance_unavailable", Subject: side.Resolved.Ref.Commit,
			Message: "revision provenance is unavailable; producer cost evidence cannot be resolved",
		})
		out.Estimate = port.UnavailableBreakdown("provenance_unavailable")
		return out, gaps, 0
	}
	producers := side.Prov.Producers
	jobProducerCount := 0
	for _, p := range producers {
		kind := p.Kind
		if kind == "" {
			kind = "job"
		}
		if kind == "job" && p.JobID != "" {
			jobProducerCount++
		}
	}
	if len(producers) > CostReportMaxItems {
		out.Truncated = true
		gaps = append(gaps, client.DatasetGap{
			Code: "cost_producers_truncated", Subject: side.Resolved.Ref.Commit,
			Message: fmt.Sprintf("producer cost aggregation stopped after %d producers", CostReportMaxItems),
		})
		producers = producers[:CostReportMaxItems]
	}
	var cpu, gpu, elec, storage, total costLineAccumulator
	for _, p := range producers {
		kind := p.Kind
		if kind == "" {
			kind = "job"
		}
		if kind != "job" || p.JobID == "" {
			id := p.JobID
			if id == "" {
				id = p.Pipeline
			}
			if id == "" {
				id = kind
			}
			reason := "producer_job_unavailable"
			code := "producer_job_unavailable"
			if kind != "job" {
				reason = "connector_usage_not_applicable"
				code = "connector_usage_not_applicable"
			}
			out.UnavailableProducers = append(out.UnavailableProducers, client.RevisionComparisonCostUnavailable{
				Kind: kind, ID: id, Pipeline: p.Pipeline, Reason: reason,
			})
			gaps = append(gaps, client.DatasetGap{
				Code: code, Subject: id,
				Message: fmt.Sprintf("producer %s has no job usage document for revision cost aggregation", id),
			})
			continue
		}
		meta := client.CostEstimateItem{
			Kind:     client.CostTargetJob,
			ID:       p.JobID,
			JobID:    p.JobID,
			Pipeline: p.Pipeline,
			State:    p.State,
			Revision: side.Resolved.Ref.Commit,
		}
		rec, recOK := side.Jobs[p.JobID]
		var item client.CostEstimateItem
		if !recOK {
			item = port.Item(assumptions, meta, nil, CostJobRecordMissingReason)
			out.MissingUsageJobs = append(out.MissingUsageJobs, p.JobID)
			gaps = append(gaps, client.DatasetGap{
				Code: "job_record_missing", Subject: p.JobID,
				Message: "producer job record is missing; usage is unavailable",
			})
		} else {
			if meta.Pipeline == "" {
				meta.Pipeline = rec.Pipeline
			}
			if meta.State == "" {
				meta.State = rec.State
			}
			if rec.Usage == nil {
				item = port.Item(assumptions, meta, nil, UsageMissingReason)
				out.MissingUsageJobs = append(out.MissingUsageJobs, p.JobID)
				gaps = append(gaps, client.DatasetGap{
					Code: UsageMissingReason, Subject: p.JobID,
					Message: "producer job has no persisted usage document",
				})
			} else {
				item = port.Item(assumptions, meta, rec.Usage, "")
				if !item.Estimate.Total.Available {
					gaps = append(gaps, client.DatasetGap{
						Code: "cost_estimate_unavailable", Subject: p.JobID,
						Message: "cost estimate is incomplete: " + item.Estimate.Total.Reason,
					})
				}
			}
		}
		if len(out.Items) >= CostReportMaxItems {
			out.Truncated = true
			gaps = append(gaps, client.DatasetGap{
				Code: "cost_items_truncated", Subject: side.Resolved.Ref.Commit,
				Message: fmt.Sprintf("cost items truncated after %d jobs", CostReportMaxItems),
			})
			continue
		}
		out.Items = append(out.Items, item)
		port.AddMeasuredUsage(&out.MeasuredUsage, item.MeasuredUsage)
		cpu.add(item.Estimate.CPUCompute)
		gpu.add(item.Estimate.GPUCompute)
		elec.add(item.Estimate.Electricity)
		storage.add(item.Estimate.Storage)
		total.add(item.Estimate.Total)
	}
	out.Estimate = client.CostBreakdown{
		CPUCompute:  cpu.line("sum_of_measured_cpu_costs"),
		GPUCompute:  gpu.line("sum_of_gpu_costs"),
		Electricity: elec.line("sum_of_electricity_costs"),
		Storage:     storage.line("sum_of_storage_costs"),
		Total:       total.line("sum_of_component_costs"),
	}
	allTotalsAvailable := len(out.Items) > 0
	for _, item := range out.Items {
		if !item.Estimate.Total.Available || !item.UsageKnown {
			allTotalsAvailable = false
		}
	}
	out.Complete = allTotalsAvailable && len(out.MissingUsageJobs) == 0 &&
		len(out.UnavailableProducers) == 0 && !out.Truncated
	sort.Strings(out.MissingUsageJobs)
	out.MissingUsageJobs = SortedSet(out.MissingUsageJobs)
	out.UnavailableProducers = comparisonSortCostUnavailable(out.UnavailableProducers)
	return out, gaps, jobProducerCount
}

func comparisonSortCostUnavailable(in []client.RevisionComparisonCostUnavailable) []client.RevisionComparisonCostUnavailable {
	out := append([]client.RevisionComparisonCostUnavailable{}, in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Pipeline < out[j].Pipeline
	})
	return out
}

func comparisonUsageDelta(base, head client.RevisionComparisonCostSide, hasBase bool) client.RevisionComparisonUsageDelta {
	out := client.RevisionComparisonUsageDelta{}
	if !hasBase {
		out.Reason = "no_base"
		return out
	}
	if base.Complete && head.Complete {
		out.Available = true
		out.CPUSeconds = head.MeasuredUsage.CPUSeconds - base.MeasuredUsage.CPUSeconds
		out.GPUSeconds = head.MeasuredUsage.GPUSeconds - base.MeasuredUsage.GPUSeconds
		out.ExecutionSeconds = head.MeasuredUsage.ExecutionSeconds - base.MeasuredUsage.ExecutionSeconds
		out.WallSeconds = head.MeasuredUsage.WallSeconds - base.MeasuredUsage.WallSeconds
		out.IncrementalStorageBytes = head.MeasuredUsage.IncrementalStorageBytes - base.MeasuredUsage.IncrementalStorageBytes
		return out
	}
	switch {
	case !base.Complete && !head.Complete:
		out.Reason = "both_unavailable"
	case !base.Complete:
		out.Reason = "left_unavailable"
	default:
		out.Reason = "right_unavailable"
	}
	return out
}

// BuildCost derives the Q6 cost/usage comparison over head and optional base
// sides under one shared assumption set.
func BuildCost(head, base *Side, assumptions client.CostAssumptions, port CostPort) client.RevisionComparisonCost {
	out := client.RevisionComparisonCost{
		Assumptions: assumptions,
		Notes:       port.Notes(),
	}
	headSide, headGaps, headJobs := comparisonCostSide(head, assumptions, port)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	if headSide.Truncated {
		out.Truncated = true
	}
	var baseSide client.RevisionComparisonCostSide
	baseJobs := 0
	if base != nil {
		var baseGaps []client.DatasetGap
		baseSide, baseGaps, baseJobs = comparisonCostSide(base, assumptions, port)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
		if baseSide.Truncated {
			out.Truncated = true
		}
	}
	addEvidence := func(side client.RevisionComparisonCostSide) {
		for _, item := range side.Items {
			if item.JobID == "" {
				continue
			}
			v := url.Values{}
			v.Set("target", "job:"+item.JobID)
			out.Evidence = append(out.Evidence, Evidence("cost-estimate", item.JobID,
				"/api/v1/cost/estimate", v))
		}
		pipelines := []string{}
		for _, item := range side.Items {
			if item.Pipeline != "" {
				pipelines = append(pipelines, item.Pipeline)
			}
		}
		for _, pipeline := range SortedSet(pipelines) {
			v := url.Values{}
			v.Set("pipeline", pipeline)
			out.Evidence = append(out.Evidence, Evidence("usage", pipeline, "/api/v1/usage", v))
		}
	}
	addEvidence(headSide)
	if base != nil {
		addEvidence(baseSide)
	}

	out.Delta.Currency = assumptions.Currency
	if base == nil {
		out.Delta.Total = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.CPUCompute = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.GPUCompute = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.Electricity = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.Storage = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.MeasuredUsage = comparisonUsageDelta(baseSide, headSide, false)
	} else {
		cmp := comparisonCostDeltaLines(baseSide.Estimate, headSide.Estimate)
		out.Delta.CostComparison = cmp
		out.Delta.Currency = assumptions.Currency
		out.Delta.MeasuredUsage = comparisonUsageDelta(baseSide, headSide, true)
	}

	switch {
	case base == nil:
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
	case headJobs == 0 && baseJobs == 0:
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_producing_jobs", "neither revision has producing jobs with usage")
	case !headSide.Complete || !baseSide.Complete:
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "cost_evidence_incomplete", "usage or cost estimate evidence is unavailable or incomplete")
	case comparisonCostChanged(out.Delta):
		out.Status = client.RevisionComparisonStatusChanged
	default:
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func comparisonCostChanged(delta client.RevisionComparisonCostDelta) bool {
	for _, d := range []client.CostDelta{delta.Total, delta.CPUCompute, delta.GPUCompute, delta.Electricity, delta.Storage} {
		if !d.Available || d.Amount != 0 {
			return true
		}
	}
	return delta.MeasuredUsage.CPUSeconds != 0 || delta.MeasuredUsage.GPUSeconds != 0 ||
		delta.MeasuredUsage.ExecutionSeconds != 0 || delta.MeasuredUsage.WallSeconds != 0 ||
		delta.MeasuredUsage.IncrementalStorageBytes != 0
}
