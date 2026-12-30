package main

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"sandman/client"
	jobrecord "sandman/internal/jobs/record"
)

// usageReportMaxJobs bounds the per-job and missing-usage row arrays in a
// usage report. Totals and counts always cover every matched job; rows past
// the bound are omitted with Truncated set.
const usageReportMaxJobs = 1000

const usageMissingReason = "no_usage_document"

func (d *daemon) registerUsageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/usage", d.instrument("usage.report", hErr(d.usageReportH)))
}

func (d *daemon) usageReportH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	rep, err := d.buildUsageReport(time.Now().UTC(), q.Get("since"), q.Get("pipeline"))
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

// buildUsageReport computes the deterministic usage report from persisted
// terminal job usage documents and persisted per-pipeline live usage. It
// never mutates job records or pipeline usage files.
func (d *daemon) buildUsageReport(now time.Time, rawSince, pipeline string) (client.UsageReport, error) {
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

	listed, err := d.listJobs()
	if err != nil {
		return client.UsageReport{}, err
	}
	recs := make([]*jobRec, 0, len(listed))
	for _, j := range listed {
		rec, lerr := d.loadJobRec(j.ID)
		if lerr != nil {
			continue
		}
		if pipeline != "" && rec.Pipeline != pipeline {
			continue
		}
		if !terminalJobState(rec.State) {
			continue
		}
		if sinceKind != "none" {
			finished, perr := time.Parse(time.RFC3339Nano, rec.Finished)
			if perr != nil || finished.Before(effectiveSince) {
				continue
			}
		}
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(i, j int) bool {
		a, b := recs[i], recs[j]
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		if a.Started != b.Started {
			return a.Started < b.Started
		}
		return a.ID < b.ID
	})

	type pipelineAcc struct {
		row client.UsageReportPipeline
	}
	pipes := map[string]*pipelineAcc{}
	addPipeline := func(name string) *pipelineAcc {
		if acc, ok := pipes[name]; ok {
			return acc
		}
		acc := &pipelineAcc{row: client.UsageReportPipeline{
			Pipeline:  name,
			LiveUsage: clonePipelineUsage(d.loadPipelineUsage(name)),
		}}
		pipes[name] = acc
		return acc
	}
	for _, rec := range recs {
		addPipeline(rec.Pipeline)
	}
	// An explicitly filtered pipeline with no jobs in the window still
	// appears when it exists or carries persisted live usage.
	if pipeline != "" {
		if _, ok := pipes[pipeline]; !ok {
			_, perr := d.loadPipeline(pipeline)
			if perr == nil || d.loadPipelineUsage(pipeline) != nil {
				addPipeline(pipeline)
			}
		}
	}

	rep.JobsCount = len(recs)
	for _, rec := range recs {
		acc := addPipeline(rec.Pipeline)
		historical := jobIsHistoricalRec(rec)
		acc.row.JobsCount++
		if historical {
			acc.row.HistoricalJobs++
		} else {
			acc.row.LiveJobs++
		}

		jobRow := client.UsageReportJob{
			ID:               rec.ID,
			Pipeline:         rec.Pipeline,
			State:            rec.State,
			Started:          rec.Started,
			ExecutionStarted: rec.ExecutionStarted,
			Finished:         rec.Finished,
			Version:          rec.Version,
			Historical:       historical,
			Manual:           rec.Manual,
		}
		if rec.Usage == nil {
			rep.MissingUsageCount++
			acc.row.MissingUsageJobs++
			jobRow.Labels = client.UsageReportLabels{
				CPU: "unknown", GPU: "unknown", Energy: "unknown", Rate: "unconfigured",
			}
			jobRow.UsageKnown = false
			jobRow.MissingReason = usageMissingReason
			if len(rep.MissingUsage) < usageReportMaxJobs {
				rep.MissingUsage = append(rep.MissingUsage, client.UsageReportMissing{
					JobID:      rec.ID,
					Pipeline:   rec.Pipeline,
					State:      rec.State,
					Historical: historical,
					Reason:     usageMissingReason,
				})
			} else {
				rep.Truncated = true
			}
		} else {
			usage := jobrecord.CloneUsage(rec.Usage)
			labels := usageJobLabels(usage)
			jobRow.Labels = labels
			jobRow.UsageKnown = true
			jobRow.Usage = usage
			acc.row.UsageJobs++
			accumulateUsageTotals(&acc.row.Totals, usage, labels)
			accumulateUsageTotals(&rep.Totals, usage, labels)
		}
		if len(rep.Jobs) < usageReportMaxJobs {
			rep.Jobs = append(rep.Jobs, jobRow)
		} else {
			rep.Truncated = true
		}
	}
	rep.JobsReturned = len(rep.Jobs)
	rep.Labels = usageAggregateLabels(rep.Totals)

	names := make([]string, 0, len(pipes))
	for name := range pipes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		acc := pipes[name]
		acc.row.Labels = usageAggregateLabels(acc.row.Totals)
		rep.Pipelines = append(rep.Pipelines, acc.row)
	}
	d.redactUsageReport(&rep)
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
	if u.GPU.GPURequestPerDatum > t.GPURequestPerDatumMax {
		t.GPURequestPerDatumMax = u.GPU.GPURequestPerDatum
	}
	if u.GPU.Devices > t.GPUDevicesMax {
		t.GPUDevicesMax = u.GPU.Devices
	}
	if u.Rate != nil {
		t.RateConfiguredJobs++
	}
}
