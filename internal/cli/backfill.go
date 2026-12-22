package cli

// `sandman backfill`: historical revision backfill planning and execution.
// `plan` is the read-only dry-run; `execute` accepts a durable backfill
// request in the control plane and follows its progress; `status` and
// `cancel` inspect and gracefully cancel a running backfill. See
// docs/guides/backfill.md for the execution contract.

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/backfill"
)

// newBackfillCmd is the `sandman backfill` verb group. Parent registration
// belongs in dataPlaneCommands() in internal/cli/cli.go.
func newBackfillCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backfill",
		Short: "plan, execute, inspect, and cancel historical revision backfills",
	}
	cmd.AddCommand(newBackfillPlanCmd(), newBackfillExecuteCmd(), newBackfillStatusCmd(), newBackfillCancelCmd())
	return cmd
}

type backfillFlags struct {
	repo              string
	branches          []string
	from              string
	to                string
	failedOnly        bool
	maxConcurrency    int
	downstreamPolicy  string
	destinationBranch string
	failurePolicy     string
	inputPolicy       string
	inputBindings     []string
}

func (f *backfillFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.repo, "repo", "", "repository whose revisions are backfilled (alternative to positional <repo>)")
	cmd.Flags().StringArrayVar(&f.branches, "branch", nil, "branch to select on the repository (repeatable; default master)")
	cmd.Flags().StringVar(&f.from, "from", "", "inclusive starting commit id (default oldest revision on each branch)")
	cmd.Flags().StringVar(&f.to, "to", "", "inclusive ending commit id (default branch head)")
	cmd.Flags().BoolVar(&f.failedOnly, "failed-only", false, "keep only revisions with at least one failed job consuming them")
	cmd.Flags().IntVar(&f.maxConcurrency, "max-concurrency", 1, "maximum number of in-flight backfill jobs (>= 1)")
	cmd.Flags().StringVar(&f.downstreamPolicy, "downstream", backfill.PolicyNone, "downstream impact policy: none, direct, or all")
	cmd.Flags().StringVar(&f.destinationBranch, "destination-branch", backfill.DefaultDestinationBranch, "branch backfill outputs publish to in each affected pipeline's output repo")
	cmd.Flags().StringVar(&f.failurePolicy, "failure-policy", backfill.FailureContinue, "failed revision policy: continue unrelated work or stop new dispatch")
	cmd.Flags().StringVar(&f.inputPolicy, "input-policy", "", "historical input-resolution policy: original (default) or explicit")
	cmd.Flags().StringArrayVar(&f.inputBindings, "input", nil, "explicit non-selected input revision as repo[@branch]=commit (repeatable; explicit policy)")
	cmd.Flags().StringArrayVar(&f.inputBindings, "input-binding", nil, "alias for --input")
}

func parseBackfillInputBindings(specs []string) ([]client.BackfillInputBinding, error) {
	out := make([]client.BackfillInputBinding, 0, len(specs))
	for _, raw := range specs {
		s := strings.TrimSpace(raw)
		if s == "" {
			return nil, fmt.Errorf("empty input binding (use repo[@branch]=commit)")
		}
		eq := strings.LastIndexByte(s, '=')
		if eq <= 0 || eq == len(s)-1 {
			return nil, fmt.Errorf("invalid input binding %q (use repo[@branch]=commit)", raw)
		}
		left := strings.TrimSpace(s[:eq])
		commit := strings.TrimSpace(s[eq+1:])
		repo := left
		branch := backfill.DefaultBranch
		if at := strings.LastIndexByte(left, '@'); at >= 0 {
			repo = strings.TrimSpace(left[:at])
			branch = strings.TrimSpace(left[at+1:])
		}
		if repo == "" {
			return nil, fmt.Errorf("input binding %q is missing repo", raw)
		}
		if branch == "" {
			branch = backfill.DefaultBranch
		}
		if commit == "" {
			return nil, fmt.Errorf("input binding %q is missing commit", raw)
		}
		out = append(out, client.BackfillInputBinding{Repo: repo, Branch: branch, Commit: commit, Source: "explicit"})
	}
	return out, nil
}

func (f *backfillFlags) resolveRepo(args []string) (string, error) {
	repo := f.repo
	if len(args) == 1 {
		if repo != "" && repo != args[0] {
			return "", fmt.Errorf("--repo %q conflicts with positional repository %q", repo, args[0])
		}
		repo = args[0]
	}
	if strings.TrimSpace(repo) == "" {
		return "", fmt.Errorf("repository is required (pass <repo> or --repo)")
	}
	return repo, nil
}

func (f *backfillFlags) request(repo string) (backfill.Request, error) {
	bindings, err := parseBackfillInputBindings(f.inputBindings)
	if err != nil {
		return backfill.Request{}, err
	}
	return backfill.Request{
		Repo:              repo,
		Branches:          f.branches,
		From:              f.from,
		To:                f.to,
		FailedOnly:        f.failedOnly,
		MaxConcurrency:    f.maxConcurrency,
		Downstream:        f.downstreamPolicy,
		DestinationBranch: f.destinationBranch,
		FailurePolicy:     f.failurePolicy,
		InputPolicy:       f.inputPolicy,
		InputBindings:     bindings,
	}, nil
}

func newBackfillPlanCmd() *cobra.Command {
	var f backfillFlags
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "plan [repo]",
		Short: "dry-run backfill plan with affected pipelines and estimated jobs",
		Long: "Plan a historical revision backfill without creating jobs or changing\n" +
			"branches. Selects inclusive from/to ranges on one or more branches,\n" +
			"optionally restricts to revisions with failed jobs, and previews\n" +
			"directly affected pipelines plus downstream propagation impact.\n" +
			"Execution is `sandman backfill execute`; see docs/guides/backfill.md.",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				repo, err := f.resolveRepo(args)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("backfill plan: %w", err), false)
				}
				req, err := f.request(repo)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("backfill plan: %w", err), false)
				}
				plan, err := backfill.BuildPlan(cliClient(), req)
				if err != nil {
					var pairing *backfill.InputPairingError
					if errors.As(err, &pairing) {
						return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0, err, false)
					}
					return err
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), backfill.SchemaVersion, plan)
				}
				renderBackfillPlan(cmd.OutOrStdout(), plan)
				return nil
			})
		},
	}
	f.add(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON plan")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newBackfillExecuteCmd() *cobra.Command {
	var f backfillFlags
	var asJSON, wait bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "execute [repo]",
		Short: "accept and execute a durable historical revision backfill",
		Long: "Accept a backfill request as a durable control-plane record and execute\n" +
			"its planned jobs with bounded concurrency. Each job is pinned to the\n" +
			"selected revision's immutable commit and publishes to the destination\n" +
			"branch in its pipeline's output repository; source branches and normal\n" +
			"pipeline output branches are never modified.",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				repo, err := f.resolveRepo(args)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("backfill execute: %w", err), false)
				}
				if f.maxConcurrency < 1 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("backfill execute: max concurrency must be >= 1 (got %d)", f.maxConcurrency), false)
				}
				bfReq, err := f.request(repo)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("backfill execute: %w", err), false)
				}
				req, err := backfillRequest(bfReq)
				if err != nil {
					return fmt.Errorf("backfill execute: %w", err)
				}
				c := cliClient()
				rec, err := c.CreateBackfill(req)
				if err != nil {
					return fmt.Errorf("backfill execute: %w", err)
				}
				if !wait || backfillTerminalState(rec.State) {
					if asJSON {
						if err := writeVersionedJSON(cmd.OutOrStdout(), client.BackfillSchemaVersion, rec); err != nil {
							return err
						}
					} else {
						renderBackfillRecord(cmd.OutOrStdout(), rec)
					}
					return backfillExitError(rec)
				}
				rec, err = waitForBackfill(cmd, c, rec, timeout, asJSON)
				if err != nil {
					return fmt.Errorf("backfill execute: %w", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.BackfillSchemaVersion, rec); err != nil {
						return err
					}
				} else {
					renderBackfillRecord(cmd.OutOrStdout(), rec)
				}
				return backfillExitError(rec)
			})
		},
	}
	f.add(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the final JSON backfill record")
	cmd.Flags().BoolVar(&wait, "wait", true, "wait for the backfill to reach a terminal state")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "maximum time to wait for the backfill to finish")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newBackfillStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status <backfill-id>",
		Short:         "show durable backfill progress and item states",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				rec, err := cliClient().GetBackfill(args[0])
				if err != nil {
					return fmt.Errorf("backfill status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.BackfillSchemaVersion, rec)
				}
				renderBackfillRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON backfill record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newBackfillCancelCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "cancel <backfill-id>",
		Short:         "gracefully cancel a backfill (stop new dispatch; report running jobs)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				rec, err := cliClient().CancelBackfill(args[0])
				if err != nil {
					return fmt.Errorf("backfill cancel: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.BackfillSchemaVersion, rec)
				}
				renderBackfillRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON backfill record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func backfillRequest(r backfill.Request) (client.BackfillRequest, error) {
	if r.MaxConcurrency < 1 {
		return client.BackfillRequest{}, fmt.Errorf("max concurrency must be >= 1 (got %d)", r.MaxConcurrency)
	}
	if r.DestinationBranch == "" {
		r.DestinationBranch = backfill.DefaultDestinationBranch
	}
	if r.FailurePolicy == "" {
		r.FailurePolicy = backfill.FailureContinue
	}
	if r.InputPolicy == "" && len(r.InputBindings) > 0 {
		r.InputPolicy = backfill.InputPolicyExplicit
	}
	return client.BackfillRequest{
		Repo:              r.Repo,
		Branches:          r.Branches,
		From:              r.From,
		To:                r.To,
		FailedOnly:        r.FailedOnly,
		MaxConcurrency:    r.MaxConcurrency,
		DownstreamPolicy:  r.Downstream,
		DestinationBranch: r.DestinationBranch,
		FailurePolicy:     r.FailurePolicy,
		InputPolicy:       r.InputPolicy,
		InputBindings:     r.InputBindings,
	}, nil
}

func backfillTerminalState(state string) bool {
	switch state {
	case client.BackfillStateSucceeded, client.BackfillStateFailed, client.BackfillStateCancelled:
		return true
	}
	return false
}

func backfillExitError(rec client.BackfillRecord) error {
	if rec.State == client.BackfillStateFailed {
		return fmt.Errorf("backfill %s failed: success=%d failure=%d killed=%d skipped=%d",
			rec.ID, rec.Progress.Success, rec.Progress.Failure, rec.Progress.Killed, rec.Progress.Skipped)
	}
	return nil
}

func waitForBackfill(cmd *cobra.Command, c *client.Client, rec client.BackfillRecord, timeout time.Duration, asJSON bool) (client.BackfillRecord, error) {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	last := ""
	out := cmd.OutOrStdout()
	for {
		if backfillTerminalState(rec.State) {
			return rec, nil
		}
		line := backfillProgressLine(rec)
		if !asJSON && line != last {
			_, _ = fmt.Fprintln(out, line)
			last = line
		}
		if time.Now().After(deadline) {
			return rec, fmt.Errorf("backfill %s did not finish within %s (state %s)", rec.ID, timeout, rec.State)
		}
		select {
		case <-cmd.Context().Done():
			return rec, cmd.Context().Err()
		case <-ticker.C:
		}
		next, err := c.GetBackfill(rec.ID)
		if err != nil {
			return rec, err
		}
		rec = next
	}
}

func backfillProgressLine(r client.BackfillRecord) string {
	p := r.Progress
	line := fmt.Sprintf("backfill %s: state=%s total=%d pending=%d running=%d success=%d failure=%d killed=%d skipped=%d",
		r.ID, r.State, p.Total, p.Pending, p.Running, p.Success, p.Failure, p.Killed, p.Skipped)
	if len(p.RunningJobs) > 0 {
		line += " running-jobs=" + strings.Join(p.RunningJobs, ",")
	}
	return line
}

func renderBackfillRecord(w io.Writer, r client.BackfillRecord) {
	_, _ = fmt.Fprintf(w, "backfill %s: %s\n", r.ID, r.State)
	_, _ = fmt.Fprintf(w, "  repo: %s branches=%s range=%s..%s\n", r.Repo, strings.Join(r.Branches, ","), rangeLabel(r.From), rangeLabel(r.To))
	_, _ = fmt.Fprintln(w, "  "+backfillProgressLine(r))
	if r.CancelRequested {
		_, _ = fmt.Fprintln(w, "  cancellation requested (running jobs are reported, not killed)")
	}
	if len(r.Warnings) > 0 {
		for _, warn := range r.Warnings {
			_, _ = fmt.Fprintf(w, "  warning: %s\n", warn)
		}
	}
	for _, it := range r.Items {
		line := fmt.Sprintf("  - %s <- %s@%s -> %s state=%s", it.Pipeline, it.Revision, it.Branch, it.DestinationBranch, it.State)
		if it.PipelineVersion > 0 {
			line += fmt.Sprintf(" version=%d", it.PipelineVersion)
		}
		if it.InputPolicy != "" {
			line += " input-policy=" + it.InputPolicy
		}
		if it.JobID != "" {
			line += " job=" + it.JobID
		}
		if it.OutputCommit != "" {
			line += " output=" + it.OutputCommit
		}
		if len(it.Provenance) > 0 {
			line += " provenance=" + strings.Join(it.Provenance, ",")
		}
		if it.Reason != "" {
			line += " reason=" + it.Reason
		}
		_, _ = fmt.Fprintln(w, line)
	}
}

func rangeLabel(v string) string {
	if v == "" {
		return "(default)"
	}
	return v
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
	_, _ = fmt.Fprintf(w, "  selection: failed-only=%t max-concurrency=%d downstream=%s destination-branch=%s failure-policy=%s input-policy=%s\n",
		p.FailedOnly, p.MaxConcurrency, p.DownstreamPolicy, p.DestinationBranch, p.FailurePolicy, firstNonEmptyString(p.InputPolicy, backfill.InputPolicyOriginal))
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
			line := fmt.Sprintf("    %s <- %s %s version=%d", j.Pipeline, j.Branch, j.Revision, j.PipelineVersion)
			if len(j.InputBindings) > 0 {
				parts := make([]string, 0, len(j.InputBindings))
				for _, b := range j.InputBindings {
					parts = append(parts, fmt.Sprintf("%s@%s=%s", b.Repo, b.Branch, b.Commit))
				}
				line += " inputs=" + strings.Join(parts, ",")
			}
			_, _ = fmt.Fprintln(w, line)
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

func firstNonEmptyString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
