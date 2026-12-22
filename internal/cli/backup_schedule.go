package cli

// `sandman backup-schedule`: configure, inspect, and manually run automated
// scheduled backups. Parent registration belongs in dataPlaneCommands() in
// internal/cli/cli.go (add newBackupScheduleCmd()).
//
//   sandman backup-schedule status [--json]
//   sandman backup-schedule set [--enabled|--disabled] [--interval 24h]
//       [--retention-count 7] [--retention-age 720h]
//       [--max-total-bytes 10737418240] [--verify=true|false] [--json]
//   sandman backup-schedule run-now [--json]
//
// See docs/operations/backup.md for the schedule contract and runbook notes.

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/backup"
)

func newBackupScheduleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup-schedule",
		Short: "configure, inspect, and run automated scheduled backups",
	}
	cmd.AddCommand(newBackupScheduleStatusCmd(), newBackupScheduleSetCmd(), newBackupScheduleRunNowCmd())
	return cmd
}

func newBackupScheduleStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show schedule config, durable run state, artifacts, and failure alert",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().BackupScheduleStatus()
				if err != nil {
					return fmt.Errorf("backup-schedule status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.BackupScheduleSchemaVersion, st)
				}
				renderBackupScheduleStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON schedule status")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newBackupScheduleSetCmd() *cobra.Command {
	var (
		asJSON         bool
		enabled        bool
		disabled       bool
		interval       string
		retentionCount int
		retentionAge   string
		maxTotalBytes  int64
		verify         bool
	)
	cmd := &cobra.Command{
		Use:           "set",
		Short:         "validate and save the scheduled backup configuration",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				enabledChanged := cmd.Flags().Changed("enabled")
				disabledChanged := cmd.Flags().Changed("disabled")
				if enabledChanged && disabledChanged {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("backup-schedule set: --enabled and --disabled are mutually exclusive"), false)
				}
				// Start from the current config when available so partial
				// updates preserve unspecified options; fall back to the
				// strict defaults when the daemon's config is unreadable so
				// an operator can repair it by supplying the options.
				cfg := backup.DefaultScheduleConfig()
				if st, err := cliClient().BackupScheduleStatus(); err == nil {
					cfg = st.Config
				}
				if enabledChanged {
					cfg.Enabled = enabled
				}
				if disabledChanged {
					cfg.Enabled = false
				}
				if cmd.Flags().Changed("interval") {
					cfg.Interval = interval
				}
				if cmd.Flags().Changed("retention-count") {
					cfg.RetentionCount = retentionCount
				}
				if cmd.Flags().Changed("retention-age") {
					cfg.RetentionAge = retentionAge
				}
				if cmd.Flags().Changed("max-total-bytes") {
					cfg.MaxTotalBytes = maxTotalBytes
				}
				if cmd.Flags().Changed("verify") {
					cfg.Verify = verify
				}
				if err := backup.ValidateScheduleConfig(cfg); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0,
						fmt.Errorf("backup-schedule set: invalid configuration: %w", err), false)
				}
				st, err := cliClient().SetBackupSchedule(cfg)
				if err != nil {
					return fmt.Errorf("backup-schedule set: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.BackupScheduleSchemaVersion, st)
				}
				renderBackupScheduleStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON schedule status")
	cmd.Flags().BoolVar(&enabled, "enabled", false, "enable scheduled backups")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "disable scheduled backups")
	cmd.Flags().StringVar(&interval, "interval", backup.DefaultScheduleInterval.String(), "time between scheduled backups (Go duration)")
	cmd.Flags().IntVar(&retentionCount, "retention-count", backup.DefaultScheduleRetentionCount, "maximum retained scheduled artifacts (1..1000)")
	cmd.Flags().StringVar(&retentionAge, "retention-age", backup.DefaultScheduleRetentionAge.String(), "maximum age of retained scheduled artifacts (Go duration)")
	cmd.Flags().Int64Var(&maxTotalBytes, "max-total-bytes", backup.DefaultScheduleMaxTotalBytes, "retained scheduled artifact byte cap (0 disables the byte cap)")
	cmd.Flags().BoolVar(&verify, "verify", true, "verify each produced archive with the backup verifier before publishing")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newBackupScheduleRunNowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "run-now",
		Short:         "run a verified backup immediately and report the result",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				res, err := cliClient().RunBackupSchedule()
				if err != nil {
					return fmt.Errorf("backup-schedule run-now: %w", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.BackupScheduleSchemaVersion, res); err != nil {
						return err
					}
				} else {
					renderBackupScheduleRun(cmd.OutOrStdout(), res)
				}
				if res.Status != "success" {
					msg := res.Error
					if msg == "" {
						msg = res.FailureCode
					}
					if msg == "" {
						msg = "backup run failed"
					}
					return fmt.Errorf("backup-schedule run-now: %s", msg)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON run result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderBackupScheduleStatus(w io.Writer, st client.BackupScheduleStatus) {
	cfg := st.Config
	_, _ = fmt.Fprintf(w, "backup schedule (%s)\n", st.GeneratedAt)
	_, _ = fmt.Fprintf(w, "  config: enabled=%t interval=%s retentionCount=%d retentionAge=%s maxTotalBytes=%d verify=%t\n",
		cfg.Enabled, cfg.Interval, cfg.RetentionCount, cfg.RetentionAge, cfg.MaxTotalBytes, cfg.Verify)
	_, _ = fmt.Fprintf(w, "  running: %t\n", st.Running)
	if st.NextRunAt != "" {
		_, _ = fmt.Fprintf(w, "  next run: %s\n", st.NextRunAt)
	}
	if st.LastRunAt != "" {
		_, _ = fmt.Fprintf(w, "  last run: %s status=%s trigger=%s durationMs=%d\n",
			st.LastRunAt, st.LastRunStatus, st.LastRunTrigger, st.LastDurationMs)
	}
	if st.LastSuccessAt != "" {
		_, _ = fmt.Fprintf(w, "  last success: %s artifact=%s bytes=%d verification=%s\n",
			st.LastSuccessAt, st.LastArtifact, st.LastArtifactBytes, st.LastVerification)
	}
	if st.LastVerification == "failed" || st.ConsecutiveFailures > 0 {
		_, _ = fmt.Fprintf(w, "  failures: consecutive=%d code=%s reason=%s\n",
			st.ConsecutiveFailures, st.LastFailureCode, st.LastFailureReason)
	}
	if st.LastPruned > 0 {
		_, _ = fmt.Fprintf(w, "  pruned: %d artifact(s)\n", st.LastPruned)
	}
	_, _ = fmt.Fprintf(w, "  alert: %s (%s) - %s\n", st.Alert.Status, st.Alert.Severity, st.Alert.Reason)
	_, _ = fmt.Fprintf(w, "  artifacts: %d retained\n", len(st.Artifacts))
	for _, a := range st.Artifacts {
		_, _ = fmt.Fprintf(w, "    %s %d B %s\n", a.Name, a.Bytes, a.ModifiedAt)
	}
	if n := len(st.Runs); n > 0 {
		_, _ = fmt.Fprintf(w, "  recent runs: %d recorded\n", n)
		start := 0
		if n > 5 {
			start = n - 5
		}
		for _, r := range st.Runs[start:] {
			line := fmt.Sprintf("    %s trigger=%s status=%s verification=%s artifact=%s",
				r.FinishedAt, r.Trigger, r.Status, r.Verification, r.Artifact)
			if r.FailureCode != "" {
				line += " code=" + r.FailureCode
			}
			_, _ = fmt.Fprintln(w, line)
		}
	}
}

func renderBackupScheduleRun(w io.Writer, res client.BackupScheduleRunResult) {
	_, _ = fmt.Fprintf(w, "backup run %s: trigger=%s status=%s durationMs=%d\n",
		res.FinishedAt, res.Trigger, res.Status, res.DurationMS)
	if res.Artifact != "" {
		_, _ = fmt.Fprintf(w, "  artifact: %s (%d B) verification=%s\n", res.Artifact, res.ArtifactBytes, res.Verification)
	} else if res.Verification != "" {
		_, _ = fmt.Fprintf(w, "  verification: %s\n", res.Verification)
	}
	if res.Pruned > 0 {
		_, _ = fmt.Fprintf(w, "  pruned: %d artifact(s)\n", res.Pruned)
	}
	if res.FailureCode != "" || res.Error != "" {
		_, _ = fmt.Fprintf(w, "  failure: code=%s error=%s\n", res.FailureCode, res.Error)
	}
	if res.ConsecutiveFailures > 0 {
		_, _ = fmt.Fprintf(w, "  consecutive failures: %d\n", res.ConsecutiveFailures)
	}
	if res.NextRunAt != "" {
		_, _ = fmt.Fprintf(w, "  next run: %s\n", res.NextRunAt)
	}
}
