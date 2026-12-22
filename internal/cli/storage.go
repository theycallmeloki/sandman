package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"sandman/client"
)

func newStorageCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "storage",
		Short:         "account for repositories, dedup savings, scratch, logs, metadata, and capacity",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				rep, err := cliClient().Storage()
				if err != nil {
					return fmt.Errorf("storage: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), StorageSchemaVersion, rep)
				}
				renderStorageReport(cmd.OutOrStdout(), rep)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON storage report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func writeJSONCommand(w io.Writer, v any) error {
	return writeJSONValue(w, v)
}

func renderStorageReport(w io.Writer, r client.StorageReport) {
	_, _ = fmt.Fprintf(w, "storage report (%s)\n", r.GeneratedAt)
	_, _ = fmt.Fprintf(w, "  repositories: %d repo(s), logical %d B, unique blobs %d B, dedup savings %d B (%d blob(s))\n",
		r.Repositories.Repos, r.Repositories.LogicalBytes, r.Repositories.UniqueBlobBytes,
		r.Repositories.DedupSavingsBytes, r.Repositories.Blobs)
	_, _ = fmt.Fprintf(w, "  job scratch:  %d B\n", r.JobScratchBytes)
	_, _ = fmt.Fprintf(w, "  logs:         %d B\n", r.LogsBytes)
	_, _ = fmt.Fprintf(w, "  metadata:     %d B\n", r.MetadataBytes)
	_, _ = fmt.Fprintf(w, "  pending deliveries: %d record(s), %d B\n", r.PendingDeliveries.Count, r.PendingDeliveries.Bytes)
	if r.ReclaimableKnown {
		_, _ = fmt.Fprintf(w, "  reclaimable:  %d B across %d object(s)\n", r.ReclaimableBytes, r.ReclaimableObjects)
	} else {
		_, _ = fmt.Fprintln(w, "  reclaimable:  unknown")
	}
	if r.Capacity.Known {
		_, _ = fmt.Fprintf(w, "  capacity:     %.1f%% used, %d B free of %d B\n",
			r.Capacity.UsedPercent, r.Capacity.FreeBytes, r.Capacity.TotalBytes)
	} else {
		_, _ = fmt.Fprintln(w, "  capacity:     unknown")
	}
	if r.Capacity.InodesKnown {
		_, _ = fmt.Fprintf(w, "  inodes:       %.1f%% used, %d free of %d\n",
			r.Capacity.UsedInodePercent, r.Capacity.FreeInodes, r.Capacity.TotalInodes)
	}
	if r.Dispositions.Root != "" || r.Dispositions.Records > 0 || r.Dispositions.Bytes > 0 {
		_, _ = fmt.Fprintf(w, "  dispositions: %d record(s) in %d commit(s), %d B (root %s)\n",
			r.Dispositions.Records, r.Dispositions.Commits, r.Dispositions.Bytes, r.Dispositions.Root)
	}
}

func newRetentionCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "retention", Short: "plan and apply state retention"}
	cmd.AddCommand(newRetentionPlanCmd(), newRetentionApplyCmd())
	return cmd
}

func newRetentionPlanCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "plan",
		Short:         "preview terminal job scratch, log, delivery, and blob retention",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				plan, err := cliClient().RetentionPlan()
				if err != nil {
					return fmt.Errorf("retention plan: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), RetentionPlanSchemaVersion, plan)
				}
				renderRetentionPlan(cmd.OutOrStdout(), plan)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON retention plan")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderRetentionPlan(w io.Writer, p client.RetentionPlan) {
	_, _ = fmt.Fprintf(w, "retention plan (%s) dry-run\n", p.GeneratedAt)
	_, _ = fmt.Fprintf(w, "  policies: jobs=%s views=%s logs=%s deliveries=%s\n",
		p.Policies.JobScratch, p.Policies.JobViews, p.Policies.Logs, p.Policies.TerminalDeliveries)
	_, _ = fmt.Fprintf(w, "  protected: %d active job(s), %d pending delivery record(s)\n", p.ActiveJobs, p.PendingDeliveries)
	for _, c := range p.Categories {
		_, _ = fmt.Fprintf(w, "  %-22s remove %d (%d B), retain %d, protect %d",
			c.Name, c.Remove, c.RemoveBytes, c.Retained, c.Protected)
		if c.Detail != "" {
			_, _ = fmt.Fprintf(w, " - %s", c.Detail)
		}
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprintf(w, "  total: %d item(s), %d B would be removed\n", p.TotalRemove, p.TotalRemoveBytes)
	for _, n := range p.Notes {
		_, _ = fmt.Fprintf(w, "  note: %s\n", n)
	}
}

func newRetentionApplyCmd() *cobra.Command {
	var asJSON, yes bool
	cmd := &cobra.Command{
		Use:           "apply",
		Short:         "apply configured retention (requires --yes)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if !yes {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("retention apply: pass --yes after reviewing `sandman retention plan`"), false)
				}
				res, err := cliClient().ApplyRetention(true)
				if err != nil {
					return fmt.Errorf("retention apply: %w", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), RetentionApplySchemaVersion, res); err != nil {
						return err
					}
				} else {
					renderRetentionApplyResult(cmd.OutOrStdout(), res)
				}
				if !res.Applied || len(res.Errors) > 0 {
					return fmt.Errorf("retention apply completed with %d error(s)", len(res.Errors))
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON apply result")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm destructive retention apply")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderRetentionApplyResult(w io.Writer, r client.RetentionApplyResult) {
	_, _ = fmt.Fprintf(w, "retention apply applied=%t removed=%d reclaimed=%d B\n", r.Applied, r.TotalRemoved, r.ReclaimedBytes)
	for _, c := range r.Categories {
		_, _ = fmt.Fprintf(w, "  %-22s remove %d (%d B), retain %d, protect %d\n",
			c.Name, c.Remove, c.RemoveBytes, c.Retained, c.Protected)
	}
	for _, s := range r.Skipped {
		_, _ = fmt.Fprintf(w, "  skipped: %s\n", s)
	}
	for _, e := range r.Errors {
		_, _ = fmt.Fprintf(w, "  error: %s\n", e)
	}
}
