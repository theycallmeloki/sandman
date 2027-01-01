package report

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/jobs/record"
)

// MaxUsageJobs bounds the per-job and missing-usage row arrays in a
// usage report. Totals and counts always cover every matched job; rows past
// the bound are omitted with Truncated set.
const MaxUsageJobs = 1000

const UsageMissingReason = "no_usage_document"

// UsageSource supplies the daemon's persisted records and historical job policy.
type UsageSource struct {
	ListJobs          func() ([]client.Job, error)
	LoadJob           func(string) (*record.Job, error)
	Historical        func(*record.Job) bool
	LoadPipelineUsage func(string) *client.PipelineUsage
	PipelineExists    func(string) bool
}

// Build computes counts and totals across every matching terminal job.
// Only the bounded job rows need copies of the measured usage.
func (s UsageSource) Build(now time.Time, rawSince, pipeline string) (client.UsageReport, error) {
	now = now.UTC()
	sinceRaw := strings.TrimSpace(rawSince)
	effectiveSince, sinceKind, err := client.ParseUsageSince(sinceRaw, now)
	if err != nil {
		return client.UsageReport{}, err
	}
	rep := client.UsageReport{
		SchemaVersion: client.UsageReportSchemaVersion,
		GeneratedAt:   now.Format(time.RFC3339Nano),
		Filters: client.UsageReportFilters{
			Since:     sinceRaw,
			SinceKind: sinceKind,
			Pipeline:  pipeline,
		},
		MissingUsage: []client.UsageReportMissing{},
		Pipelines:    []client.UsageReportPipeline{},
		Jobs:         []client.UsageReportJob{},
	}
	if sinceKind != "none" {
		rep.Filters.EffectiveSince = effectiveSince.Format(time.RFC3339Nano)
	}

	listed, err := s.ListJobs()
	if err != nil {
		return client.UsageReport{}, err
	}
	// Keep only the fields used for reporting while sorting. The full
	// execution plan and per-datum results can be large.
	rows := make([]client.UsageReportJob, 0, len(listed))
	for _, j := range listed {
		rec, lerr := s.LoadJob(j.ID)
		if lerr != nil {
			continue
		}
		if pipeline != "" && rec.Pipeline != pipeline {
			continue
		}
		if !jobs.IsTerminal(rec.State) {
			continue
		}
		if sinceKind != "none" {
			finished, perr := time.Parse(time.RFC3339Nano, rec.Finished)
			if perr != nil || finished.Before(effectiveSince) {
				continue
			}
		}
		rows = append(rows, client.UsageReportJob{
			ID:               rec.ID,
			Pipeline:         rec.Pipeline,
			State:            rec.State,
			Started:          rec.Started,
			ExecutionStarted: rec.ExecutionStarted,
			Finished:         rec.Finished,
			Version:          rec.Version,
			Historical:       s.Historical(rec),
			Manual:           rec.Manual,
			Usage:            rec.Usage,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := &rows[i], &rows[j]
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		if a.Started != b.Started {
			return a.Started < b.Started
		}
		return a.ID < b.ID
	})

	pipes := map[string]*client.UsageReportPipeline{}
	addPipeline := func(name string) *client.UsageReportPipeline {
		if row := pipes[name]; row != nil {
			return row
		}
		row := &client.UsageReportPipeline{Pipeline: name, LiveUsage: ClonePipelineUsage(s.LoadPipelineUsage(name))}
		pipes[name] = row
		return row
	}
	rep.JobsCount = len(rows)
	for _, row := range rows {
		acc := addPipeline(row.Pipeline)
		acc.JobsCount++
		if row.Historical {
			acc.HistoricalJobs++
		} else {
			acc.LiveJobs++
		}
		row.Labels = usageJobLabels(row.Usage)
		row.UsageKnown = row.Usage != nil
		if row.UsageKnown {
			acc.UsageJobs++
			accumulateUsageTotals(&acc.Totals, row.Usage, row.Labels)
			accumulateUsageTotals(&rep.Totals, row.Usage, row.Labels)
		} else {
			rep.MissingUsageCount++
			acc.MissingUsageJobs++
			row.MissingReason = UsageMissingReason
			if len(rep.MissingUsage) < MaxUsageJobs {
				rep.MissingUsage = append(rep.MissingUsage, client.UsageReportMissing{
					JobID: row.ID, Pipeline: row.Pipeline, State: row.State,
					Historical: row.Historical, Reason: UsageMissingReason,
				})
			}
		}
		if len(rep.Jobs) < MaxUsageJobs {
			row.Usage = record.CloneUsage(row.Usage)
			rep.Jobs = append(rep.Jobs, row)
		}
	}
	rep.Truncated = len(rows) > MaxUsageJobs
	rep.JobsReturned = len(rep.Jobs)
	rep.Labels = usageAggregateLabels(rep.Totals)

	// Keep a requested pipeline with no matching rows if it has a head or
	// persisted live usage, even when its job history has been pruned.
	if pipeline != "" && pipes[pipeline] == nil {
		row := addPipeline(pipeline)
		if row.LiveUsage == nil && !s.PipelineExists(pipeline) {
			delete(pipes, pipeline)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(pipes)) {
		row := pipes[name]
		row.Labels = usageAggregateLabels(row.Totals)
		rep.Pipelines = append(rep.Pipelines, *row)
	}
	return rep, nil
}

func usageJobLabels(u *client.JobUsage) client.UsageReportLabels {
	labels := client.UsageReportLabels{
		CPU: "unknown", GPU: "unknown", Energy: "unknown", Rate: "unconfigured",
	}
	if u == nil {
		return labels
	}
	if u.CPU.Measured && u.CPU.Seconds != nil {
		labels.CPU = "measured"
	}
	switch {
	case u.GPU.Measured && u.GPU.Seconds > 0 && (u.GPU.Devices > 0 || u.GPU.GPURequestPerDatum > 0):
		labels.GPU = "allocated_wall"
	case u.GPU.GPURequestPerDatum == 0 && u.GPU.Devices == 0 && u.GPU.Seconds == 0 && !u.GPU.Measured:
		labels.GPU = "not_requested"
	default:
		labels.GPU = "unknown"
	}
	if u.Rate != nil {
		labels.Rate = "configured"
	}
	return labels
}

func usageAggregateLabels(t client.UsageReportTotals) client.UsageReportLabels {
	labels := client.UsageReportLabels{
		CPU: "unknown", GPU: "unknown", Energy: "unknown", Rate: "unconfigured",
	}
	if t.CPUKnownJobs > 0 {
		if t.CPUKnownJobs == t.UsageJobs {
			labels.CPU = "measured"
		} else {
			labels.CPU = "mixed"
		}
	}
	if t.GPUAllocatedJobs > 0 {
		labels.GPU = "allocated_wall"
	} else if t.UsageJobs > 0 && t.GPURequestPerDatumMax == 0 && t.GPUDevicesMax == 0 {
		labels.GPU = "not_requested"
	}
	if t.RateConfiguredJobs > 0 {
		labels.Rate = "configured"
	}
	return labels
}

func accumulateUsageTotals(t *client.UsageReportTotals, u *client.JobUsage, labels client.UsageReportLabels) {
	t.UsageJobs++
	if u.Provenance.Measured {
		t.MeasuredJobs++
	}
	t.ExecutionSeconds += u.ExecutionSeconds
	t.WallSeconds += u.WallSeconds
	t.ProcessSeconds += u.ProcessSeconds
	t.FailedExecutionOverheadSeconds += u.FailedExecutionOverheadSeconds
	t.InputTransferredBytes += u.InputTransferredBytes
	t.CacheAvoidedTransferBytes += u.CacheAvoidedTransferBytes
	t.IncrementalStorageBytes += u.IncrementalStorageBytes
	if labels.CPU == "measured" && u.CPU.Seconds != nil {
		t.CPUSeconds += *u.CPU.Seconds
		t.CPUKnownJobs++
	} else {
		t.CPUUnknownJobs++
	}
	if labels.GPU == "allocated_wall" {
		t.GPUSeconds += u.GPU.Seconds
		t.GPUAllocatedJobs++
	}
	t.GPURequestPerDatumMax = max(t.GPURequestPerDatumMax, u.GPU.GPURequestPerDatum)
	t.GPUDevicesMax = max(t.GPUDevicesMax, u.GPU.Devices)
	if u.Rate != nil {
		t.RateConfiguredJobs++
	}
}
