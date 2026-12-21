package cli

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newUsageCmd() *cobra.Command {
	var asJSON bool
	var since, pipeline string
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "report measured resource usage totals by pipeline and job",
		Long: `Report persisted job usage attribution totals, per-pipeline rows, and
per-job rows from GET /api/v1/usage.

--since accepts an RFC3339 timestamp or a Go duration relative to the
daemon's current time (for example 24h or 2026-12-19T00:00:00Z). The report
includes terminal jobs only and, with --since, terminal jobs whose finished
timestamp is at or after the effective window start. --pipeline filters by
an exact pipeline name.

Legacy terminal jobs without a persisted usage document are reported as
explicit missing-usage gaps, never as zero measured usage. Labels distinguish
measured values from derived allocation values and explicit unknowns: CPU is
measured or unknown, GPU is allocated_wall (derived from the persisted GPU
request and measured execution window, not kernel utilization),
not_requested, or unknown, energy is unknown, and rate is configured or
unconfigured. Energy and cost/rate estimation are out of scope for this
usage report; use 'sandman cost estimate' or 'sandman cost compare' for
cost estimates derived from measured usage and recorded assumptions.`,
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(since) != "" {
					if _, _, err := client.ParseUsageSince(since, time.Now().UTC()); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("usage: %w", err), false)
					}
				}
				rep, err := cliClient().UsageReport(client.UsageQuery{Since: since, Pipeline: pipeline})
				if err != nil {
					return fmt.Errorf("usage: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), rep.SchemaVersion, rep)
				}
				var buf bytes.Buffer
				renderUsageReport(&buf, rep)
				_, _ = io.WriteString(cmd.OutOrStdout(), redactText(buf.String()))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "include terminal jobs finished since an RFC3339 timestamp or Go duration (e.g. 24h)")
	cmd.Flags().StringVar(&pipeline, "pipeline", "", "filter to one exact pipeline name")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON usage report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func usageSeconds(v float64) string {
	return strconv.FormatFloat(v, 'f', 6, 64) + "s"
}

func usageBytes(v int64) string {
	return strconv.FormatInt(v, 10) + "B"
}

func renderUsageReport(w io.Writer, rep client.UsageReport) {
	_, _ = fmt.Fprintf(w, "usage report (%s): jobs=%d returned=%d usageJobs=%d missingUsage=%d truncated=%t\n",
		rep.GeneratedAt, rep.JobsCount, rep.JobsReturned, rep.Totals.UsageJobs, rep.MissingUsageCount, rep.Truncated)
	since := rep.Filters.Since
	if since == "" {
		since = "none"
	}
	effective := rep.Filters.EffectiveSince
	if effective == "" {
		effective = "none"
	}
	pipeline := rep.Filters.Pipeline
	if pipeline == "" {
		pipeline = "all"
	}
	_, _ = fmt.Fprintf(w, "  filters: since=%s sinceKind=%s effectiveSince=%s pipeline=%s\n",
		since, rep.Filters.SinceKind, effective, pipeline)
	_, _ = fmt.Fprintf(w, "  labels: cpu=%s gpu=%s energy=%s rate=%s\n",
		rep.Labels.CPU, rep.Labels.GPU, rep.Labels.Energy, rep.Labels.Rate)
	renderUsageTotals(w, "  totals", rep.Totals)
	for _, pl := range rep.Pipelines {
		_, _ = fmt.Fprintf(w, "  pipeline %s: jobs=%d usageJobs=%d missingUsage=%d liveJobs=%d historicalJobs=%d labels[cpu=%s gpu=%s energy=%s rate=%s]\n",
			pl.Pipeline, pl.JobsCount, pl.UsageJobs, pl.MissingUsageJobs, pl.LiveJobs, pl.HistoricalJobs,
			pl.Labels.CPU, pl.Labels.GPU, pl.Labels.Energy, pl.Labels.Rate)
		renderUsageTotals(w, "    totals", pl.Totals)
		if pl.LiveUsage == nil {
			_, _ = fmt.Fprintln(w, "    liveUsage (persisted live jobs only): none")
		} else {
			lu := pl.LiveUsage
			_, _ = fmt.Fprintf(w, "    liveUsage (persisted live jobs only): jobs=%d execution=%s wall=%s process=%s cpu=%s cpuKnownJobs=%d gpuAllocated=%s gpuRequestPerDatum=%d gpuDevices=%d failedOverhead=%s input=%s cacheAvoided=%s incrementalStorage=%s\n",
				lu.Jobs, usageSeconds(lu.ExecutionSeconds), usageSeconds(lu.WallSeconds), usageSeconds(lu.ProcessSeconds),
				usageSeconds(lu.CPUSeconds), lu.CPUKnownJobs, usageSeconds(lu.GPUSeconds),
				lu.GPURequestPerDatum, lu.GPUDevices, usageSeconds(lu.FailedExecutionOverheadSeconds),
				usageBytes(lu.InputTransferredBytes), usageBytes(lu.CacheAvoidedTransferBytes),
				usageBytes(lu.IncrementalStorageBytes))
		}
	}
	for _, j := range rep.Jobs {
		_, _ = fmt.Fprintf(w, "  job %s pipeline=%s state=%s historical=%t manual=%t usage=%s labels[cpu=%s gpu=%s energy=%s rate=%s]\n",
			j.ID, j.Pipeline, j.State, j.Historical, j.Manual, usageLabel(j.UsageKnown),
			j.Labels.CPU, j.Labels.GPU, j.Labels.Energy, j.Labels.Rate)
		if !j.UsageKnown || j.Usage == nil {
			_, _ = fmt.Fprintf(w, "    reason=%s\n", j.MissingReason)
			continue
		}
		u := j.Usage
		cpu := "unknown"
		if j.Labels.CPU == "measured" && u.CPU.Seconds != nil {
			cpu = usageSeconds(*u.CPU.Seconds)
		}
		gpu := "unknown"
		switch j.Labels.GPU {
		case "allocated_wall":
			gpu = usageSeconds(u.GPU.Seconds)
		case "not_requested":
			gpu = usageSeconds(0)
		}
		_, _ = fmt.Fprintf(w, "    execution=%s wall=%s process=%s cpu=%s gpuAllocated=%s failedOverhead=%s input=%s cacheAvoided=%s incrementalStorage=%s\n",
			usageSeconds(u.ExecutionSeconds), usageSeconds(u.WallSeconds), usageSeconds(u.ProcessSeconds),
			cpu, gpu, usageSeconds(u.FailedExecutionOverheadSeconds),
			usageBytes(u.InputTransferredBytes), usageBytes(u.CacheAvoidedTransferBytes),
			usageBytes(u.IncrementalStorageBytes))
	}
	if rep.MissingUsageCount > 0 {
		_, _ = fmt.Fprintf(w, "  missing usage: %d\n", rep.MissingUsageCount)
		for _, m := range rep.MissingUsage {
			_, _ = fmt.Fprintf(w, "    job %s pipeline=%s state=%s historical=%t reason=%s\n",
				m.JobID, m.Pipeline, m.State, m.Historical, m.Reason)
		}
	}
	if rep.Truncated {
		_, _ = fmt.Fprintln(w, "  truncated: true (job/missing rows bounded; totals cover all matched jobs)")
	}
}

func usageLabel(known bool) string {
	if known {
		return "present"
	}
	return "missing"
}

func renderUsageTotals(w io.Writer, prefix string, t client.UsageReportTotals) {
	_, _ = fmt.Fprintf(w, "%s: usageJobs=%d measuredJobs=%d execution=%s wall=%s process=%s cpu=%s cpuKnownJobs=%d cpuUnknownJobs=%d gpuAllocated=%s gpuAllocatedJobs=%d gpuRequestPerDatumMax=%d gpuDevicesMax=%d failedOverhead=%s input=%s cacheAvoided=%s incrementalStorage=%s rateConfiguredJobs=%d\n",
		prefix, t.UsageJobs, t.MeasuredJobs,
		usageSeconds(t.ExecutionSeconds), usageSeconds(t.WallSeconds), usageSeconds(t.ProcessSeconds),
		usageSeconds(t.CPUSeconds), t.CPUKnownJobs, t.CPUUnknownJobs,
		usageSeconds(t.GPUSeconds), t.GPUAllocatedJobs, t.GPURequestPerDatumMax, t.GPUDevicesMax,
		usageSeconds(t.FailedExecutionOverheadSeconds),
		usageBytes(t.InputTransferredBytes), usageBytes(t.CacheAvoidedTransferBytes),
		usageBytes(t.IncrementalStorageBytes), t.RateConfiguredJobs)
}
