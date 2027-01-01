package report

import (
	"errors"
	"fmt"
	"os"
	"time"

	"sandman/client"
	"sandman/internal/jobs/record"
)

// MaxCostItems bounds per-item rows in a backfill cost estimate. Summary
// counts and totals always cover every item; rows past the bound are omitted
// with Truncated set.
const MaxCostItems = 1000

const (
	JobRecordMissingReason = "job_record_missing"
	ItemNotExecutedReason  = "item_not_executed"
)

func CostNotes() []string {
	return []string{
		"costs are estimates derived from measured job usage and the recorded assumptions; they are not provider invoices",
		"electricity is estimated as (baseWatts*executionSeconds + wattsPerCPU*measuredCPUSeconds + wattsPerGPU*allocatedGPUSeconds) / 3,600,000 kWh",
		"storage estimates one month of measured incremental output bytes at storageGBMonth per 1e9 bytes",
	}
}

func costAvailableLine(amount float64, basis string) client.CostLine {
	return client.CostLine{Available: true, Amount: amount, Basis: basis}
}

func costUnavailableLine(reason string) client.CostLine {
	return client.CostLine{Available: false, Reason: reason}
}

func UnavailableBreakdown(reason string) client.CostBreakdown {
	return client.CostBreakdown{
		CPUCompute:  costUnavailableLine(reason),
		GPUCompute:  costUnavailableLine(reason),
		Electricity: costUnavailableLine(reason),
		Storage:     costUnavailableLine(reason),
		Total:       costUnavailableLine(reason),
	}
}

// estimateUsageCost derives a monetary estimate from one persisted measured
// usage document and the resolved assumptions. Unavailable measured inputs
// make the affected components (and the total) explicitly unavailable rather
// than fabricating zero cost.
func estimateUsageCost(u *client.JobUsage, a client.CostAssumptions) client.CostBreakdown {
	if u == nil {
		return UnavailableBreakdown(UsageMissingReason)
	}
	var b client.CostBreakdown

	cpuKnown := u.CPU.Measured && u.CPU.Seconds != nil
	var cpuSeconds float64
	if cpuKnown {
		cpuSeconds = *u.CPU.Seconds
		b.CPUCompute = costAvailableLine(cpuSeconds/3600*a.CPUHour, "measured_cpu_seconds")
	} else {
		b.CPUCompute = costUnavailableLine("cpu_seconds_unavailable")
	}

	gpuRequested := u.GPU.GPURequestPerDatum > 0 || u.GPU.Devices > 0
	gpuKnown := true
	var gpuSeconds float64
	switch {
	case !gpuRequested:
		b.GPUCompute = costAvailableLine(0, "gpu_not_requested")
	case u.GPU.Measured:
		gpuSeconds = u.GPU.Seconds
		b.GPUCompute = costAvailableLine(gpuSeconds/3600*a.GPUHour, "allocated_gpu_wall_seconds")
	default:
		gpuKnown = false
		b.GPUCompute = costUnavailableLine("gpu_seconds_unavailable")
	}

	b.Storage = costAvailableLine(float64(u.IncrementalStorageBytes)/1e9*a.StorageGBMonth, "measured_incremental_storage_bytes")

	switch {
	case !cpuKnown && !gpuKnown:
		b.Electricity = costUnavailableLine("cpu_and_gpu_seconds_unavailable")
	case !cpuKnown:
		b.Electricity = costUnavailableLine("cpu_seconds_unavailable")
	case !gpuKnown:
		b.Electricity = costUnavailableLine("gpu_seconds_unavailable")
	default:
		kwh := (a.BaseWatts*u.ExecutionSeconds +
			a.WattsPerCPU*cpuSeconds +
			a.WattsPerGPU*gpuSeconds) / 3600 / 1000
		b.Electricity = costAvailableLine(kwh*a.ElectricityPerKWh, "measured_execution_cpu_gpu_seconds")
	}

	if b.CPUCompute.Available && b.GPUCompute.Available && b.Electricity.Available && b.Storage.Available {
		b.Total = costAvailableLine(
			b.CPUCompute.Amount+b.GPUCompute.Amount+b.Electricity.Amount+b.Storage.Amount,
			"sum_of_components")
	} else {
		b.Total = costUnavailableLine("incomplete_estimate")
	}
	return b
}

func measuredUsageFromJob(u *client.JobUsage) client.CostMeasuredUsage {
	if u == nil {
		return client.CostMeasuredUsage{}
	}
	m := client.CostMeasuredUsage{
		UsageJobs:               1,
		ExecutionSeconds:        u.ExecutionSeconds,
		WallSeconds:             u.WallSeconds,
		IncrementalStorageBytes: u.IncrementalStorageBytes,
	}
	if u.CPU.Measured && u.CPU.Seconds != nil {
		m.CPUSeconds = *u.CPU.Seconds
		m.CPUKnownJobs = 1
	} else {
		m.CPUUnknownJobs = 1
	}
	if u.GPU.Measured && u.GPU.Seconds > 0 && (u.GPU.Devices > 0 || u.GPU.GPURequestPerDatum > 0) {
		m.GPUSeconds = u.GPU.Seconds
		m.GPUAllocatedJobs = 1
	}
	return m
}

func AddMeasuredUsage(dst *client.CostMeasuredUsage, src client.CostMeasuredUsage) {
	dst.UsageJobs += src.UsageJobs
	dst.CPUSeconds += src.CPUSeconds
	dst.CPUKnownJobs += src.CPUKnownJobs
	dst.CPUUnknownJobs += src.CPUUnknownJobs
	dst.GPUSeconds += src.GPUSeconds
	dst.GPUAllocatedJobs += src.GPUAllocatedJobs
	dst.ExecutionSeconds += src.ExecutionSeconds
	dst.WallSeconds += src.WallSeconds
	dst.IncrementalStorageBytes += src.IncrementalStorageBytes
}

func CostItem(a client.CostAssumptions, item client.CostEstimateItem, u *client.JobUsage, missingReason string) client.CostEstimateItem {
	if u == nil {
		item.UsageKnown = false
		item.MissingReason = missingReason
		item.MeasuredUsage = client.CostMeasuredUsage{}
		item.Estimate = UnavailableBreakdown(missingReason)
		return item
	}
	item.UsageKnown = true
	item.MissingReason = ""
	item.MeasuredUsage = measuredUsageFromJob(u)
	item.Estimate = estimateUsageCost(u, a)
	return item
}

func JobEstimate(now time.Time, target client.CostTarget, assumptions client.CostAssumptions, rec *record.Job) client.CostEstimateReport {
	item := CostItem(assumptions, client.CostEstimateItem{
		Kind:     client.CostTargetJob,
		ID:       rec.ID,
		JobID:    rec.ID,
		Pipeline: rec.Pipeline,
		State:    rec.State,
	}, rec.Usage, UsageMissingReason)
	summary := client.CostEstimateSummary{
		MeasuredUsage: item.MeasuredUsage,
		Estimate:      item.Estimate,
	}
	if item.UsageKnown {
		summary.MeasuredItems = 1
	} else if item.MissingReason == UsageMissingReason {
		summary.MissingUsageItems = 1
	}
	if item.Estimate.Total.Available {
		summary.EstimatedItems = 1
		summary.Complete = true
	}
	rep := client.CostEstimateReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Target:        target,
		Assumptions:   assumptions,
		ItemsCount:    1,
		ItemsReturned: 1,
		Summary:       summary,
		Items:         []client.CostEstimateItem{item},
		Notes:         CostNotes(),
	}

	return rep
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

// BackfillEstimate aggregates every item but returns at most MaxCostItems rows.
func BackfillEstimate(now time.Time, target client.CostTarget, assumptions client.CostAssumptions, rec client.BackfillRecord, loadJob func(string) (*record.Job, error)) (client.CostEstimateReport, error) {
	rep := client.CostEstimateReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Target:        target,
		Assumptions:   assumptions,
		ItemsCount:    len(rec.Items),
		Items:         []client.CostEstimateItem{},
		Notes:         CostNotes(),
	}
	var (
		summary                     client.CostEstimateSummary
		cpu, gpu, elec, storage, to costLineAccumulator
	)
	for _, bi := range rec.Items {
		meta := client.CostEstimateItem{
			Kind:     client.CostTargetJob,
			ID:       bi.JobID,
			JobID:    bi.JobID,
			Pipeline: bi.Pipeline,
			State:    bi.State,
			Revision: bi.Revision,
			Branch:   bi.Branch,
		}
		item := meta
		if bi.JobID == "" {
			summary.NotExecutedItems++
			item = CostItem(assumptions, meta, nil, ItemNotExecutedReason)
		} else {
			job, err := loadJob(bi.JobID)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return client.CostEstimateReport{}, fmt.Errorf("cost estimate: load job %q for backfill %q: %w", bi.JobID, target.ID, err)
				}
				summary.MissingUsageItems++
				item = CostItem(assumptions, meta, nil, JobRecordMissingReason)
			} else {
				if item.Pipeline == "" {
					item.Pipeline = job.Pipeline
				}
				if item.State == "" {
					item.State = job.State
				}
				if job.Usage == nil {
					summary.MissingUsageItems++
					item = CostItem(assumptions, item, nil, UsageMissingReason)
				} else {
					item = CostItem(assumptions, item, job.Usage, "")
				}
			}
		}
		if item.UsageKnown {
			summary.MeasuredItems++
		}
		if item.Estimate.Total.Available {
			summary.EstimatedItems++
		}
		AddMeasuredUsage(&summary.MeasuredUsage, item.MeasuredUsage)
		cpu.add(item.Estimate.CPUCompute)
		gpu.add(item.Estimate.GPUCompute)
		elec.add(item.Estimate.Electricity)
		storage.add(item.Estimate.Storage)
		to.add(item.Estimate.Total)
		if len(rep.Items) < MaxCostItems {
			rep.Items = append(rep.Items, item)
		} else {
			rep.Truncated = true
		}
	}
	summary.Complete = rep.ItemsCount > 0 && summary.EstimatedItems == rep.ItemsCount
	summary.Estimate = client.CostBreakdown{
		CPUCompute:  cpu.line("sum_of_measured_cpu_costs"),
		GPUCompute:  gpu.line("sum_of_gpu_costs"),
		Electricity: elec.line("sum_of_electricity_costs"),
		Storage:     storage.line("sum_of_storage_costs"),
		Total:       to.line("sum_of_component_costs"),
	}
	rep.Summary = summary
	rep.ItemsReturned = len(rep.Items)
	return rep, nil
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

func Compare(now time.Time, leftRep, rightRep client.CostEstimateReport) client.CostCompareReport {
	l, r := leftRep.Summary.Estimate, rightRep.Summary.Estimate
	rep := client.CostCompareReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Assumptions:   leftRep.Assumptions,
		Left:          leftRep,
		Right:         rightRep,
		Comparison: client.CostComparison{
			Currency:    leftRep.Assumptions.Currency,
			Total:       costLineDelta(l.Total, r.Total),
			CPUCompute:  costLineDelta(l.CPUCompute, r.CPUCompute),
			GPUCompute:  costLineDelta(l.GPUCompute, r.GPUCompute),
			Electricity: costLineDelta(l.Electricity, r.Electricity),
			Storage:     costLineDelta(l.Storage, r.Storage),
		},
	}

	return rep
}
