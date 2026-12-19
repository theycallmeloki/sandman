package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newCapacityCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "capacity",
		Short: "capacity-planning reports for storage, queue, workers, GPU, cache, and quotas",
	}
	cmd.AddCommand(newCapacityReportCmd())
	return cmd
}

func newCapacityReportCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "report",
		Short:         "generate the deterministic capacity-planning report",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				rep, err := cliClient().Capacity()
				if err != nil {
					return fmt.Errorf("capacity report: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), rep.SchemaVersion, rep)
				}
				renderCapacityReport(cmd.OutOrStdout(), rep)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON capacity report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderCapacityReport(w io.Writer, rep client.CapacityReport) {
	_, _ = fmt.Fprintf(w, "capacity report (%s): status=%s\n", rep.GeneratedAt, rep.Status)
	_, _ = fmt.Fprintf(w, "  usage: activeJobs=%d fleet(concurrency=%d cpuMillis=%d memoryBytes=%d diskBytes=%d gpus=%d)\n",
		rep.Usage.ActiveJobs, rep.Usage.Fleet.Concurrency, rep.Usage.Fleet.CPUMillis,
		rep.Usage.Fleet.MemoryBytes, rep.Usage.Fleet.DiskBytes, rep.Usage.Fleet.GPUs)
	_, _ = fmt.Fprintf(w, "  queue: known=%t queued=%d running=%d", rep.Queue.Known, rep.Queue.Queued, rep.Queue.Running)
	if rep.Queue.OldestAgeSeconds != nil {
		_, _ = fmt.Fprintf(w, " oldestAgeSeconds=%d", *rep.Queue.OldestAgeSeconds)
	}
	_, _ = fmt.Fprintln(w)
	if rep.Disk.Known {
		_, _ = fmt.Fprintf(w, "  disk: used=%.1f%% free=%d total=%d diskPressureState=%s admissionsPaused=%t reclaimable=%d\n",
			rep.Disk.UsedPercent, rep.Disk.FreeBytes, rep.Disk.TotalBytes, rep.Disk.DiskPressureState,
			rep.Disk.AdmissionsPaused, rep.Disk.ReclaimableBytes)
	} else {
		_, _ = fmt.Fprintf(w, "  disk: unknown\n")
	}
	_, _ = fmt.Fprintf(w, "  gpu: known=%t total=%d busy=%d free=%d\n", rep.GPU.Known, rep.GPU.Total, rep.GPU.Busy, rep.GPU.Free)
	_, _ = fmt.Fprintf(w, "  cache: known=%t workers=%d digests=%d hits=%d misses=%d bytesSaved=%d\n",
		rep.Cache.Known, rep.Cache.WorkersEnabled, rep.Cache.Digests, rep.Cache.Hits, rep.Cache.Misses, rep.Cache.BytesSaved)
	_, _ = fmt.Fprintf(w, "  workers: known=%t registered=%d live=%d unavailable=%d drained=%d activeJobs=%d\n",
		rep.Workers.Known, rep.Workers.Registered, rep.Workers.Live, rep.Workers.Unavailable,
		rep.Workers.Drained, rep.Workers.ActiveJobs)
	_, _ = fmt.Fprintf(w, "  quota: enabled=%t defaultAdmission=%s overrides=%d\n",
		rep.Quota.Enabled, rep.Quota.DefaultAdmission, rep.Quota.OverrideCount)
	for _, f := range rep.Forecasts {
		_, _ = fmt.Fprintf(w, "  forecast %s/%s: status=%s current=%g threshold=%g horizon=%s trend=%s (%s)\n",
			f.Resource, f.Metric, f.Status, f.Current, f.Threshold, f.Horizon, f.Trend, f.Reason)
	}
	for _, wmsg := range rep.Warnings {
		_, _ = fmt.Fprintf(w, "  warning: %s\n", wmsg)
	}
	for _, m := range rep.Missing {
		_, _ = fmt.Fprintf(w, "  missing: %s\n", m)
	}
}
