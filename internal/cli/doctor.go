package cli

// Operational diagnostics: `sandman check` (fsck + recovery health) and
// `sandman doctor` (aggregate operational report with automation-friendly
// exit status). Both consume GET /api/v1/health, the same source of truth
// the web dashboard renders. The report contains names, counts, timestamps,
// and sizes only — never secret values or free-form failure text.

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sandman/client"
)

const doctorCriticalExitCode = 2

func newDoctorCmd() *cobra.Command {
	var jsonMode, failOnCritical bool
	cmd := &cobra.Command{
		Use:           "doctor",
		Short:         "aggregate operational health report (daemons, workers, pipelines, recovery)",
		Args:          jsonArgs(&jsonMode, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, _ []string) {
			rep, err := cliClient().Health()
			if err != nil {
				abortProductErr(c, "doctor", err, "", jsonMode)
				return
			}
			if jsonMode {
				if err := writeVersionedJSON(c.OutOrStdout(), client.HealthSchemaVersion, rep); err != nil {
					abortProduct(c, jsonMode, ErrorCodeOperation, 1, 0, "doctor: encode JSON report: "+err.Error())
					return
				}
			} else {
				renderDoctorReport(rep)
			}
			if failOnCritical && rep.Status == client.HealthStatusCritical {
				abortProduct(c, jsonMode, ErrorCodeCritical, doctorCriticalExitCode, 0, "doctor: critical conditions present")
				return
			}
		},
	}
	cmd.Flags().BoolVar(&jsonMode, "json", false, "emit the stable health report JSON")
	cmd.Flags().BoolVar(&failOnCritical, "fail-on-critical", false, "exit 2 when the report status is critical")
	productFlagErrors(cmd, &jsonMode)
	return cmd
}

func renderCheckReport(rep client.HealthReport) {
	fmt.Printf("status: %s\n", rep.Status)
	fmt.Printf("pending deliveries: %d", rep.PendingDeliveries)
	if rev := rep.OldestUndeliveredRevision; rev != nil {
		fmt.Printf(" (oldest undelivered revision: %s, %s ago)", undeliveredRevisionLabel(rev), ageLabel(rev.AgeSeconds))
	} else {
		fmt.Print(" (oldest undelivered revision: none)")
	}
	fmt.Println()
	fmt.Printf("interrupted transactions: %d\n", rep.InterruptedTransactions)
	fmt.Printf("orphaned commits: %d\n", rep.OrphanedCommits)
	fmt.Printf("stale open commits: %d\n", rep.StaleOpenCommits)
	fmt.Printf("managed commits: %d total, %d open, %d abandoned, %d retained, %d discarded (non-destructive)\n",
		rep.ManagedCommits, rep.OpenManagedCommits, rep.AbandonedCommits, rep.RetainedCommits, rep.DiscardedCommits)
	if dispositionDiagnosticsPresent(rep.ProducerDispositions) {
		fmt.Printf("dispositions: %s\n", dispositionDiagnosticsLabel(rep.ProducerDispositions))
		renderDispositionDiagnosticDetails(os.Stdout, rep.ProducerDispositions, "  ")
	}
	if oc := rep.OldestOpenCommit; oc != nil {
		fmt.Printf("  oldest stale open commit: %s@%s:%s (%s ago)\n", oc.Repo, oc.Branch, oc.CommitID, ageLabel(oc.AgeSeconds))
	}
	fmt.Printf("unavailable workers: %d\n", rep.UnavailableWorkers)
	fmt.Printf("failed metadata writes: %d\n", rep.FailedMetadataWrites)
	if ts := rep.LastMetadataWriteFailureAt; ts != nil {
		fmt.Printf("  last metadata write failure: %s\n", *ts)
	}
	if rep.Pipelines.QualityFailed > 0 || rep.Pipelines.Quarantined > 0 {
		fmt.Printf("quality: %d failed pipeline(s), %d quarantined", rep.Pipelines.QualityFailed, rep.Pipelines.Quarantined)
		if len(rep.Pipelines.QualityFailing) > 0 {
			fmt.Printf(" (%s)", strings.Join(rep.Pipelines.QualityFailing, ", "))
		}
		fmt.Println()
	}
	fmt.Printf("last successful backup: %s\n", stringOrNone(rep.LastSuccessfulBackup))
	if age := rep.LastSuccessfulBackupAgeSeconds; age != nil {
		fmt.Printf("  last backup age: %s\n", time.Duration(*age)*time.Second)
	}
	fmt.Printf("reclaimable storage: %s\n", reclaimableLabel(rep.ReclaimableStorage))
	for _, issue := range rep.Issues {
		fmt.Printf("%s: %s — %s\n", issue.Severity, issue.Code, issue.Message)
	}
}

func renderDoctorReport(rep client.HealthReport) {
	fmt.Printf("daemon      %s %s @ %s\n", rep.Daemon.Name, rep.Daemon.Version, addr)
	fmt.Printf("status      %s\n", rep.Status)
	fmt.Printf("hosts       %d registered, %d live, %d unavailable (%d GPU)\n",
		rep.Hosts.Registered, rep.Hosts.Live, rep.Hosts.Unavailable, rep.Hosts.GPUs)
	fmt.Printf("pipelines   %d total (%s)\n", rep.Pipelines.Total, pipelineStateSummary(rep.Pipelines))
	if len(rep.Pipelines.Failing) > 0 {
		fmt.Printf("  failing   %s\n", strings.Join(rep.Pipelines.Failing, ", "))
	}
	fmt.Printf("quality     %d failed pipeline(s), %d quarantined\n", rep.Pipelines.QualityFailed, rep.Pipelines.Quarantined)
	if len(rep.Pipelines.QualityFailing) > 0 {
		fmt.Printf("  quality   %s\n", strings.Join(rep.Pipelines.QualityFailing, ", "))
	}
	fmt.Printf("deliveries  %d pending (commit %d, trigger %d)", rep.PendingDeliveries,
		rep.PendingCommitDeliveries, rep.PendingTriggerDeliveries)
	if rev := rep.OldestUndeliveredRevision; rev != nil {
		fmt.Printf("; oldest undelivered %s (%s ago)", undeliveredRevisionLabel(rev), ageLabel(rev.AgeSeconds))
	}
	fmt.Println()
	fmt.Printf("recovery    %d interrupted transaction(s), %d orphaned commit(s), %d stale open commit(s)\n",
		rep.InterruptedTransactions, rep.OrphanedCommits, rep.StaleOpenCommits)
	if oc := rep.OldestOpenCommit; oc != nil {
		fmt.Printf("  oldest open commit: %s@%s:%s (%s ago)\n", oc.Repo, oc.Branch, oc.CommitID, ageLabel(oc.AgeSeconds))
	}
	fmt.Printf("managed     %d commit(s): %d open, %d abandoned, %d retained, %d discarded (non-destructive)\n",
		rep.ManagedCommits, rep.OpenManagedCommits, rep.AbandonedCommits, rep.RetainedCommits, rep.DiscardedCommits)
	if dispositionDiagnosticsPresent(rep.ProducerDispositions) {
		fmt.Printf("dispositions %s\n", dispositionDiagnosticsLabel(rep.ProducerDispositions))
		renderDispositionDiagnosticDetails(os.Stdout, rep.ProducerDispositions, "  ")
	}
	fmt.Printf("workers     %d unavailable\n", rep.UnavailableWorkers)
	fmt.Printf("metadata    %d failed write(s)", rep.FailedMetadataWrites)
	if ts := rep.LastMetadataWriteFailureAt; ts != nil {
		fmt.Printf("; last failure %s", *ts)
	}
	fmt.Println()
	if rep.LastSuccessfulBackup == nil {
		fmt.Println("backup      none recorded")
	} else {
		fmt.Printf("backup      %s", *rep.LastSuccessfulBackup)
		if age := rep.LastSuccessfulBackupAgeSeconds; age != nil {
			fmt.Printf(" (%s ago)", time.Duration(*age)*time.Second)
		}
		fmt.Println()
	}
	if rep.CapacityHistoryStatus != "" {
		fmt.Printf("capacity-history status=%s enabled=%t samples=%d dropped=%d truncated=%t",
			rep.CapacityHistoryStatus, rep.CapacityHistoryEnabled,
			rep.CapacityHistorySamplesTotal, rep.CapacityHistoryDroppedTotal, rep.CapacityHistoryTruncated)
		if rep.CapacityHistoryLastSampleAt != nil {
			fmt.Printf(" lastSampleAt=%s", *rep.CapacityHistoryLastSampleAt)
		}
		if rep.CapacityHistoryAgeSeconds != nil {
			fmt.Printf(" age=%s", time.Duration(*rep.CapacityHistoryAgeSeconds)*time.Second)
		}
		if rep.CapacityHistoryLastErrorCode != "" {
			fmt.Printf(" lastErrorCode=%s", rep.CapacityHistoryLastErrorCode)
		}
		fmt.Println()
	}
	fmt.Printf("storage     reclaimable %s", reclaimableLabel(rep.ReclaimableStorage))
	if rep.Storage.Known {
		fmt.Printf("; filesystem %.1f%% used (%s free of %s)",
			rep.Storage.UsedPercent, formatBytes(rep.Storage.FreeBytes), formatBytes(rep.Storage.TotalBytes))
	} else {
		fmt.Print("; filesystem capacity unknown")
	}
	fmt.Println()
	for _, issue := range rep.Issues {
		fmt.Printf("%s: %s — %s\n", issue.Severity, issue.Code, issue.Message)
	}
}

func pipelineStateSummary(p client.PipelinesHealth) string {
	parts := make([]string, 0, 7)
	add := func(n int, label string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, label))
		}
	}
	add(p.Running, "running")
	add(p.Stopped, "stopped")
	add(p.Failed, "failed")
	add(p.Crashed, "crashed")
	add(p.Standby, "standby")
	add(p.Paused, "paused")
	add(p.Other, "other")
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func undeliveredRevisionLabel(rev *client.UndeliveredRevision) string {
	if rev == nil {
		return "none"
	}
	if rev.Kind == "trigger" {
		return fmt.Sprintf("trigger delivery %s (commit %s)", rev.DeliveryID, rev.CommitID)
	}
	return fmt.Sprintf("%s@%s:%s", rev.Repo, rev.Branch, rev.CommitID)
}

func ageLabel(seconds int64) string {
	if seconds <= 0 {
		return "0s"
	}
	return (time.Duration(seconds) * time.Second).String()
}

func stringOrNone(s *string) string {
	if s == nil || *s == "" {
		return "none (never recorded)"
	}
	return *s
}

func reclaimableLabel(r client.ReclaimableStorage) string {
	if !r.Known {
		return "unknown"
	}
	return fmt.Sprintf("%s (%d object(s))", formatBytes(r.Bytes), r.Objects)
}

func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
