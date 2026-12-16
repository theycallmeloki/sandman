package cli

// `sandman backfill plan`: dry-run planning for historical revision
// backfills. The command reads existing commit, pipeline, and job query
// APIs only and never creates jobs or moves branches. Execution is a
// separate follow-up; see docs/backfill.md.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/internal/backfill"
)

// newBackfillCmd is the `sandman backfill` verb group. Parent registration
// belongs in dataPlaneCommands() in internal/cli/cli.go; tests construct
// this command directly until that wiring lands.
func newBackfillCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backfill",
		Short: "plan historical revision backfills (dry-run)",
	}
	cmd.AddCommand(newBackfillPlanCmd())
	return cmd
}

func newBackfillPlanCmd() *cobra.Command {
	var (
		repo              string
		branches          []string
		from              string
		to                string
		failedOnly        bool
		maxConcurrency    int
		downstreamPolicy  string
		destinationBranch string
		asJSON            bool
	)
	cmd := &cobra.Command{
		Use:   "plan [repo]",
		Short: "dry-run backfill plan with affected pipelines and estimated jobs",
		Long: "Plan a historical revision backfill without creating jobs or changing\n" +
			"branches. Selects inclusive from/to ranges on one or more branches,\n" +
			"optionally restricts to revisions with failed jobs, and previews\n" +
			"directly affected pipelines plus downstream propagation impact.\n" +
			"Execution, concurrency, progress, and cancellation are a separate\n" +
			"follow-up; see docs/backfill.md.",
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if repo != "" && repo != args[0] {
					return fmt.Errorf("backfill plan: --repo %q conflicts with positional repository %q", repo, args[0])
				}
				repo = args[0]
			}
			if strings.TrimSpace(repo) == "" {
				return fmt.Errorf("backfill plan: repository is required (pass <repo> or --repo)")
			}
			plan, err := backfill.BuildPlan(cliClient(), backfill.Request{
				Repo:              repo,
				Branches:          branches,
				From:              from,
				To:                to,
				FailedOnly:        failedOnly,
				MaxConcurrency:    maxConcurrency,
				Downstream:        downstreamPolicy,
				DestinationBranch: destinationBranch,
			})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSONCommand(cmd.OutOrStdout(), plan)
			}
			renderBackfillPlan(cmd.OutOrStdout(), plan)
			return nil
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repository whose revisions are backfilled (alternative to positional <repo>)")
	cmd.Flags().StringArrayVar(&branches, "branch", nil, "branch to select on the repository (repeatable; default master)")
	cmd.Flags().StringVar(&from, "from", "", "inclusive starting commit id (default oldest revision on each branch)")
	cmd.Flags().StringVar(&to, "to", "", "inclusive ending commit id (default branch head)")
	cmd.Flags().BoolVar(&failedOnly, "failed-only", false, "keep only revisions with at least one failed job consuming them")
	cmd.Flags().IntVar(&maxConcurrency, "max-concurrency", 1, "requested execution concurrency (>= 1; recorded for execution)")
	cmd.Flags().StringVar(&downstreamPolicy, "downstream", backfill.PolicyNone, "downstream propagation policy: none, direct, or all")
	cmd.Flags().StringVar(&destinationBranch, "destination-branch", backfill.DefaultDestinationBranch, "branch a future execution would publish to (recorded only; never created or moved by plan)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON plan")
	return cmd
}

func renderBackfillPlan(w io.Writer, p *backfill.Plan) {
	_, _ = fmt.Fprintf(w, "backfill plan: %s (dry-run)\n", p.Repo)
	_, _ = fmt.Fprintf(w, "  branches: %s\n", strings.Join(p.Branches, ", "))
	from := p.From
	if from == "" {
		from = "(oldest)"
	}
	to := p.To
	if to == "" {
		to = "(head)"
	}
	_, _ = fmt.Fprintf(w, "  range: from %s to %s\n", from, to)
	_, _ = fmt.Fprintf(w, "  selection: failed-only=%t max-concurrency=%d downstream=%s destination-branch=%s\n",
		p.FailedOnly, p.MaxConcurrency, p.DownstreamPolicy, p.DestinationBranch)
	_, _ = fmt.Fprintf(w, "  revisions: %d planned, %d skipped, %d excluded by failed-only\n",
		len(p.Revisions), len(p.SkippedRevisions), p.ExcludedRevisionCount)
	for _, r := range p.Revisions {
		line := fmt.Sprintf("    %s %s", r.Branch, r.Commit)
		if r.Description != "" {
			line += " " + r.Description
		}
		if r.FailedJobCount > 0 {
			line += fmt.Sprintf(" (failed jobs: %d)", r.FailedJobCount)
		}
		_, _ = fmt.Fprintln(w, line)
	}
	if len(p.AffectedPipelines) == 0 {
		_, _ = fmt.Fprintln(w, "  affected pipelines: none")
	} else {
		_, _ = fmt.Fprintf(w, "  affected pipelines: %d\n", len(p.AffectedPipelines))
		for _, a := range p.AffectedPipelines {
			line := fmt.Sprintf("    %s (%s, hop=%d, estimated jobs=%d", a.Name, a.Role, a.Hop, a.EstimatedJobs)
			if len(a.Branches) > 0 {
				line += ", branches=" + strings.Join(a.Branches, ",")
			}
			line += ")"
			_, _ = fmt.Fprintln(w, line)
		}
	}
	if len(p.PlannedJobs) == 0 {
		_, _ = fmt.Fprintln(w, "  planned jobs: none")
	} else {
		_, _ = fmt.Fprintf(w, "  planned jobs: %d\n", len(p.PlannedJobs))
		for _, j := range p.PlannedJobs {
			_, _ = fmt.Fprintf(w, "    %s <- %s %s\n", j.Pipeline, j.Branch, j.Revision)
		}
	}
	_, _ = fmt.Fprintf(w, "  estimated job count: %d\n", p.EstimatedJobCount)
	if len(p.SkippedRevisions) > 0 {
		_, _ = fmt.Fprintln(w, "  skipped revisions:")
		for _, s := range p.SkippedRevisions {
			_, _ = fmt.Fprintf(w, "    %s %s: %s\n", s.Branch, s.Commit, s.Reason)
		}
	}
	for _, warn := range p.Warnings {
		_, _ = fmt.Fprintf(w, "  warning: %s\n", warn)
	}
	_, _ = fmt.Fprintln(w, "  dry-run: no jobs created and no branches changed")
}
