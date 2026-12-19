package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"sandman/client"
)

func newGCCmd() *cobra.Command {
	var dryRun, asJSON, yes bool
	cmd := &cobra.Command{
		Use:           "gc",
		Short:         "inspect a read-only reclaim plan or run garbage collection",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dryRun && yes {
				return fmt.Errorf("gc: --dry-run and --yes cannot be combined")
			}
			if dryRun {
				plan, err := cliClient().GCPlan()
				if err != nil {
					return fmt.Errorf("gc --dry-run: %w", err)
				}
				if asJSON {
					return writeJSONCommand(cmd.OutOrStdout(), plan)
				}
				renderGCPlan(cmd.OutOrStdout(), plan)
				return nil
			}
			if !yes {
				return fmt.Errorf("gc requires --dry-run to inspect a reclaim plan or --yes to collect garbage")
			}
			if err := cliClient().CollectGarbage(); err != nil {
				return fmt.Errorf("gc: %w", err)
			}
			if asJSON {
				return writeJSONCommand(cmd.OutOrStdout(), map[string]bool{"ok": true})
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "gc complete")
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "emit the read-only reclaim plan without deleting anything")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON output")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm destructive garbage collection")
	return cmd
}

func renderGCPlan(w io.Writer, p client.GCPlan) {
	_, _ = fmt.Fprintf(w, "gc reclaim plan (%s, dry-run=%t)\n", p.GeneratedAt, p.DryRun)
	if p.ReclaimableKnown {
		_, _ = fmt.Fprintf(w, "  estimated reclaim: %d B across %d candidate(s) (%d blob(s) %d B, %d scratch tree(s) %d B)\n",
			p.EstimatedReclaimBytes, p.EstimatedReclaimObjects, p.EstimatedBlobObjects, p.EstimatedBlobBytes,
			p.EstimatedScratchObjects, p.EstimatedScratchBytes)
	} else {
		_, _ = fmt.Fprintln(w, "  estimated reclaim: unknown (object store or evidence reachability unavailable)")
	}
	_, _ = fmt.Fprintf(w, "  protected reachability: branch heads %d root(s)/%d blob(s), open commits %d/%d, recovery journals %d/%d, pending deliveries %d/%d, commit records %d/%d, tags %d/%d, job evidence %d/%d\n",
		p.Reachability.BranchHeads.Roots, p.Reachability.BranchHeads.ProtectedObjects,
		p.Reachability.OpenCommits.Roots, p.Reachability.OpenCommits.ProtectedObjects,
		p.Reachability.RecoveryJournals.Roots, p.Reachability.RecoveryJournals.ProtectedObjects,
		p.Reachability.PendingDeliveries.Roots, p.Reachability.PendingDeliveries.ProtectedObjects,
		p.Reachability.CommitRecords.Roots, p.Reachability.CommitRecords.ProtectedObjects,
		p.Reachability.Tags.Roots, p.Reachability.Tags.ProtectedObjects,
		p.Reachability.JobEvidence.Roots, p.Reachability.JobEvidence.ProtectedObjects)
	for _, c := range p.BlobCandidates {
		_, _ = fmt.Fprintf(w, "  blob %s %d B (%s)\n", c.SHA, c.Bytes, c.Reason)
	}
	for _, c := range p.ScratchCandidates {
		if c.Pipeline != "" {
			_, _ = fmt.Fprintf(w, "  scratch job=%s pipeline=%s %s %d B (%s)\n", c.JobID, c.Pipeline, c.Category, c.Bytes, c.Reason)
		} else {
			_, _ = fmt.Fprintf(w, "  scratch job=%s %s %d B (%s)\n", c.JobID, c.Category, c.Bytes, c.Reason)
		}
	}
	if p.ActiveJobs > 0 {
		_, _ = fmt.Fprintf(w, "  active jobs: %d (blob collection deferred)\n", p.ActiveJobs)
	}
	_, _ = fmt.Fprintf(w, "  managed commits: total=%d open=%d abandoned=%d retained=%d discarded=%d (protected non-destructively)\n",
		p.ManagedCommits, p.OpenManagedCommits, p.AbandonedCommits, p.RetainedCommits, p.DiscardedCommits)
	for _, n := range p.Notes {
		_, _ = fmt.Fprintf(w, "  note: %s\n", n)
	}
}
