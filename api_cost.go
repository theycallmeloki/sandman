package main

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

// costReportMaxItems bounds per-item rows in a backfill cost estimate. Summary
// counts and totals always cover every item; rows past the bound are omitted
// with Truncated set.
const costReportMaxItems = 1000

const (
	costJobRecordMissingReason = "job_record_missing"
	costItemNotExecutedReason  = "item_not_executed"
)

func (d *daemon) registerCostRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/cost/estimate", d.instrument("cost.estimate", hErr(d.costEstimateH)))
	mux.HandleFunc("GET /api/v1/cost/compare", d.instrument("cost.compare", hErr(d.costCompareH)))
}

func (d *daemon) costEstimateH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	target, err := client.ParseCostTarget(q.Get("target"))
	if err != nil {
		return err
	}
	in, err := parseCostAssumptionsQuery(q)
	if err != nil {
		return err
	}
	rep, err := d.buildCostEstimate(time.Now().UTC(), target, in)
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func (d *daemon) costCompareH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	left, err := client.ParseCostTarget(q.Get("left"))
	if err != nil {
		return fmt.Errorf("left: %w", err)
	}
	right, err := client.ParseCostTarget(q.Get("right"))
	if err != nil {
		return fmt.Errorf("right: %w", err)
	}
	in, err := parseCostAssumptionsQuery(q)
	if err != nil {
		return err
	}
	rep, err := d.buildCostCompare(time.Now().UTC(), left, right, in)
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func parseCostAssumptionsQuery(q url.Values) (client.CostAssumptionsInput, error) {
	var in client.CostAssumptionsInput
	if q.Has("currency") {
		v := q.Get("currency")
		in.Currency = &v
	}
	parse := func(name string) (*float64, error) {
		if !q.Has(name) {
			return nil, nil
		}
		raw := q.Get(name)
		v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("invalid cost assumption %s=%q: expected a finite number", name, raw)
		}
		return &v, nil
	}
	var err error
	if in.ElectricityPerKWh, err = parse("electricityPerKWh"); err != nil {
		return in, err
	}
	if in.CPUHour, err = parse("cpuHour"); err != nil {
		return in, err
	}
	if in.GPUHour, err = parse("gpuHour"); err != nil {
		return in, err
	}
	if in.StorageGBMonth, err = parse("storageGBMonth"); err != nil {
		return in, err
	}
	if in.WattsPerCPU, err = parse("wattsPerCPU"); err != nil {
		return in, err
	}
	if in.WattsPerGPU, err = parse("wattsPerGPU"); err != nil {
		return in, err
	}
	if in.BaseWatts, err = parse("baseWatts"); err != nil {
		return in, err
	}
	return in, nil
}

func costEstimateNotes() []string {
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

func costUnavailableBreakdown(reason string) client.CostBreakdown {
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
		return costUnavailableBreakdown(usageMissingReason)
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

func addCostMeasuredUsage(dst *client.CostMeasuredUsage, src client.CostMeasuredUsage) {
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

func costItemFromJobUsage(a client.CostAssumptions, item client.CostEstimateItem, u *client.JobUsage, missingReason string) client.CostEstimateItem {
	if u == nil {
		item.UsageKnown = false
		item.MissingReason = missingReason
		item.MeasuredUsage = client.CostMeasuredUsage{}
		item.Estimate = costUnavailableBreakdown(missingReason)
		return item
	}
	item.UsageKnown = true
	item.MissingReason = ""
	item.MeasuredUsage = measuredUsageFromJob(u)
	item.Estimate = estimateUsageCost(u, a)
	return item
}

func (d *daemon) buildCostEstimate(now time.Time, target client.CostTarget, in client.CostAssumptionsInput) (client.CostEstimateReport, error) {
	assumptions, err := client.ResolveCostAssumptions(in)
	if err != nil {
		return client.CostEstimateReport{}, err
	}
	now = now.UTC()
	switch target.Kind {
	case client.CostTargetJob:
		if strings.TrimSpace(target.ID) == "" {
			return client.CostEstimateReport{}, fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", target.String())
		}
		rec, err := d.loadJobRec(target.ID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return client.CostEstimateReport{}, notFound("job %q not found", target.ID)
			}
			return client.CostEstimateReport{}, err
		}
		item := costItemFromJobUsage(assumptions, client.CostEstimateItem{
			Kind:     client.CostTargetJob,
			ID:       rec.ID,
			JobID:    rec.ID,
			Pipeline: rec.Pipeline,
			State:    rec.State,
		}, rec.Usage, usageMissingReason)
		summary := client.CostEstimateSummary{
			MeasuredUsage: item.MeasuredUsage,
			Estimate:      item.Estimate,
		}
		if item.UsageKnown {
			summary.MeasuredItems = 1
		} else if item.MissingReason == usageMissingReason {
			summary.MissingUsageItems = 1
		}
		if item.Estimate.Total.Available {
			summary.EstimatedItems = 1
			summary.Complete = true
		}
		rep := client.CostEstimateReport{
			SchemaVersion: client.CostSchemaVersion,
			GeneratedAt:   now.Format(time.RFC3339Nano),
			Target:        target,
			Assumptions:   assumptions,
			ItemsCount:    1,
			ItemsReturned: 1,
			Summary:       summary,
			Items:         []client.CostEstimateItem{item},
			Notes:         costEstimateNotes(),
		}
		d.redactCostEstimateReport(&rep)
		return rep, nil
	case client.CostTargetBackfill:
		if strings.TrimSpace(target.ID) == "" {
			return client.CostEstimateReport{}, fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", target.String())
		}
		rec, err := d.inspectBackfill(target.ID)
		if err != nil {
			return client.CostEstimateReport{}, err
		}
		rep, err := d.buildBackfillCostEstimate(now, target, assumptions, rec)
		if err != nil {
			return client.CostEstimateReport{}, err
		}
		d.redactCostEstimateReport(&rep)
		return rep, nil
	default:
		return client.CostEstimateReport{}, fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", target.String())
	}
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

func (d *daemon) buildBackfillCostEstimate(now time.Time, target client.CostTarget, assumptions client.CostAssumptions, rec client.BackfillRecord) (client.CostEstimateReport, error) {
	rep := client.CostEstimateReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Target:        target,
		Assumptions:   assumptions,
		ItemsCount:    len(rec.Items),
		Items:         []client.CostEstimateItem{},
		Notes:         costEstimateNotes(),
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
			item = costItemFromJobUsage(assumptions, meta, nil, costItemNotExecutedReason)
		} else {
			job, err := d.loadJobRec(bi.JobID)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return client.CostEstimateReport{}, fmt.Errorf("cost estimate: load job %q for backfill %q: %w", bi.JobID, target.ID, err)
				}
				summary.MissingUsageItems++
				item = costItemFromJobUsage(assumptions, meta, nil, costJobRecordMissingReason)
			} else {
				if item.Pipeline == "" {
					item.Pipeline = job.Pipeline
				}
				if item.State == "" {
					item.State = job.State
				}
				if job.Usage == nil {
					summary.MissingUsageItems++
					item = costItemFromJobUsage(assumptions, item, nil, usageMissingReason)
				} else {
					item = costItemFromJobUsage(assumptions, item, job.Usage, "")
				}
			}
		}
		if item.UsageKnown {
			summary.MeasuredItems++
		}
		if item.Estimate.Total.Available {
			summary.EstimatedItems++
		}
		addCostMeasuredUsage(&summary.MeasuredUsage, item.MeasuredUsage)
		cpu.add(item.Estimate.CPUCompute)
		gpu.add(item.Estimate.GPUCompute)
		elec.add(item.Estimate.Electricity)
		storage.add(item.Estimate.Storage)
		to.add(item.Estimate.Total)
		if len(rep.Items) < costReportMaxItems {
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

func (d *daemon) buildCostCompare(now time.Time, left, right client.CostTarget, in client.CostAssumptionsInput) (client.CostCompareReport, error) {
	now = now.UTC()
	leftRep, err := d.buildCostEstimate(now, left, in)
	if err != nil {
		return client.CostCompareReport{}, err
	}
	rightRep, err := d.buildCostEstimate(now, right, in)
	if err != nil {
		return client.CostCompareReport{}, err
	}
	l, r := leftRep.Summary.Estimate, rightRep.Summary.Estimate
	rep := client.CostCompareReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   now.Format(time.RFC3339Nano),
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
	d.redactCostCompareReport(&rep)
	return rep, nil
}
