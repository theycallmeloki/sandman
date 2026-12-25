package cli

// `sandman status <project>`: project-scoped status for a declarative
// project definition. The positional argument is the same project file
// `validate`, `plan`, and `apply` take; the project name is read from it.
// Status reads only: no state is mutated.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/internal/project"
)

func newProjectStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status <project>",
		Short: "show project deployment status, drift, pipeline health, and recent failures",
		Long: "Show the project-scoped status of a declarative project definition\n" +
			"(sandman.yaml): deployed definition and versions compared with the\n" +
			"local file, drift, per-pipeline health, queued/failed jobs with\n" +
			"explain hints, and open/interrupted transaction state. <project> is\n" +
			"the path to the project definition file; the project name is read\n" +
			"from its name field. Status only issues read requests and never\n" +
			"mutates control-plane state. See docs/guides/project-definition.md.",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				return runProjectStatus(cmd, args[0], asJSON)
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON status report")
	attachProjectContextFlags(cmd)
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// runProjectStatus executes the project-scoped status view for one project
// definition file, writing JSON or human output. It is shared so the root
// `status` command can dispatch to it when given a project argument.
func runProjectStatus(cmd *cobra.Command, file string, asJSON bool) error {
	ctxOpts, err := validateProjectContextOptions(cmd, asJSON)
	if err != nil {
		return err
	}
	p, err := loadProjectForPlan(cmd, file, asJSON)
	if err != nil {
		return err
	}
	c, ctxSummary, err := projectClientForContext(cmd, file, p.Name, ctxOpts, asJSON)
	if err != nil {
		return err
	}
	rep, err := project.StatusLive(c, p, file)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	rep.Context = ctxSummary
	if asJSON {
		if err := writeVersionedJSON(cmd.OutOrStdout(), ProjectStatusSchemaVersion, rep); err != nil {
			return fmt.Errorf("status: write JSON report: %w", err)
		}
		return nil
	}
	renderProjectStatus(cmd.OutOrStdout(), rep)
	return nil
}

// renderProjectStatus prints the human view derived solely from the same
// StatusReport the --json mode encodes.
func renderProjectStatus(w io.Writer, r *project.StatusReport) {
	title := r.Project
	if r.File != "" {
		title += " (" + r.File + ")"
	}
	_, _ = fmt.Fprintf(w, "status: %s\n", r.Status)
	_, _ = fmt.Fprintf(w, "project: %s\n", title)
	renderContextLine(w, r.Context)
	_, _ = fmt.Fprintf(w, "operational: configuration=%s definitionSync=%t data=%s outputs=%d failing=%d\n",
		r.Operational.Configuration.State, r.Operational.Configuration.DefinitionInSync,
		r.Operational.Data.State, r.Operational.Data.PipelinesWithOutput, r.Operational.Data.PipelinesFailing)

	if len(r.Repos) == 0 {
		_, _ = fmt.Fprintln(w, "repos: none")
	} else {
		_, _ = fmt.Fprintln(w, "repos:")
		for _, repo := range r.Repos {
			state := "missing"
			if repo.Deployed {
				state = "deployed"
			}
			_, _ = fmt.Fprintf(w, "  %s: %s\n", repo.Name, state)
		}
	}

	_, _ = fmt.Fprintln(w, "pipelines:")
	if len(r.Pipelines) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	}
	for i, ps := range r.Pipelines {
		_, _ = fmt.Fprintf(w, "  %s:\n", ps.Name)
		var op *project.PipelineOperationalStatus
		if i < len(r.Operational.Pipelines) {
			op = &r.Operational.Pipelines[i]
		}
		if !ps.Deployed {
			_, _ = fmt.Fprintf(w, "    deployed: no; local change: %s (v%d)\n", ps.Change, ps.NextVersion)
		} else if ps.Change == project.ActionNoop {
			_, _ = fmt.Fprintf(w, "    deployed: v%d; local change: noop (v%d)\n", ps.CurrentVersion, ps.NextVersion)
		} else {
			fields := ""
			if len(ps.ChangedFields) > 0 {
				fields = " [" + strings.Join(ps.ChangedFields, ", ") + "]"
			}
			_, _ = fmt.Fprintf(w, "    deployed: v%d; local change: %s -> v%d%s\n",
				ps.CurrentVersion, ps.Change, ps.NextVersion, fields)
		}
		if op != nil {
			renderPipelineOperational(w, *op)
		}
		if ps.Deployed {
			line := fmt.Sprintf("    health: state=%s ready=%t stopped=%t queued=%d running=%d failed=%d",
				ps.Health.State, ps.Health.Ready, ps.Health.Stopped,
				ps.Health.Queued, ps.Health.Running, ps.Health.Failed)
			if ps.Health.Reason != "" {
				line += " reason=" + ps.Health.Reason
			}
			_, _ = fmt.Fprintln(w, line)
			if q := ps.Health.Quality; q != nil {
				qline := fmt.Sprintf("    quality: state=%s policy=%s passed=%t quarantined=%t",
					q.State, q.Policy, q.Passed, q.Quarantined)
				if q.Quarantine != nil && q.Quarantine.Commit != "" {
					qline += fmt.Sprintf(" destination=%s@%s:%s commit=%s",
						q.Quarantine.Repository, q.Quarantine.Branch, q.Quarantine.PathPrefix, q.Quarantine.Commit)
				}
				if q.Reason != "" {
					qline += " reason=" + q.Reason
				}
				_, _ = fmt.Fprintln(w, qline)
			}
			if ps.Health.LastSuccessAt != "" {
				_, _ = fmt.Fprintf(w, "    last success: %s\n", ps.Health.LastSuccessAt)
			}
			if len(ps.Health.WaitingReasons) > 0 {
				_, _ = fmt.Fprintf(w, "    waiting: %s\n", strings.Join(ps.Health.WaitingReasons, "; "))
			}
			if ps.Health.Hint != "" {
				_, _ = fmt.Fprintf(w, "    hint: %s\n", ps.Health.Hint)
			}
		}
	}

	if !r.Drift.Changed {
		_, _ = fmt.Fprintln(w, "drift: none")
	} else {
		_, _ = fmt.Fprintln(w, "drift: changed")
		if len(r.Drift.NewRepos) > 0 {
			_, _ = fmt.Fprintf(w, "  new repos: %s\n", strings.Join(r.Drift.NewRepos, ", "))
		}
		if len(r.Drift.ChangedPipelines) > 0 {
			_, _ = fmt.Fprintf(w, "  changed pipelines: %s\n", strings.Join(r.Drift.ChangedPipelines, ", "))
		}
		if len(r.Drift.MissingSecrets) > 0 {
			_, _ = fmt.Fprintf(w, "  missing secrets: %s (create them out of band before apply)\n", strings.Join(r.Drift.MissingSecrets, ", "))
		}
	}

	_, _ = fmt.Fprintf(w, "jobs: queued=%d running=%d failed=%d\n", r.Jobs.Queued, r.Jobs.Running, r.Jobs.Failed)
	if len(r.Jobs.QueuedJobs) == 0 {
		_, _ = fmt.Fprintln(w, "queued jobs: (none)")
	} else {
		_, _ = fmt.Fprintln(w, "queued jobs:")
		for _, q := range r.Jobs.QueuedJobs {
			_, _ = fmt.Fprintf(w, "  %s pipeline=%s state=%s age=%.3fs blockers=%s hint=%s\n",
				q.ID, q.Pipeline, q.State, q.QueueAgeSeconds, listOrNone(q.Blockers), q.Hint)
		}
	}
	if len(r.Jobs.RecentFailures) == 0 {
		_, _ = fmt.Fprintln(w, "recent failures: (none)")
	} else {
		_, _ = fmt.Fprintln(w, "recent failures:")
		for _, fj := range r.Jobs.RecentFailures {
			line := fmt.Sprintf("  %s pipeline=%s state=%s", fj.ID, fj.Pipeline, fj.State)
			if fj.Outcome != "" {
				line += " outcome=" + fj.Outcome
			}
			if fj.Reason != "" {
				line += " reason=" + fj.Reason
			}
			if q := fj.Quality; q != nil {
				line += " quality=" + q.State
				if q.Quarantined && q.Quarantine != nil && q.Quarantine.Commit != "" {
					line += fmt.Sprintf(" quarantine=%s@%s:%s#%s",
						q.Quarantine.Repository, q.Quarantine.Branch, q.Quarantine.PathPrefix, q.Quarantine.Commit)
				}
			}
			if fj.Finished != "" {
				line += " finished=" + fj.Finished
			}
			line += " hint=" + fj.Hint
			_, _ = fmt.Fprintln(w, line)
			if len(fj.Blockers) > 0 {
				_, _ = fmt.Fprintf(w, "    blockers: %s\n", strings.Join(fj.Blockers, "; "))
			}
			for _, fd := range fj.FailedDatums {
				_, _ = fmt.Fprintf(w, "    failed datum %s: tries=%d reason=%s\n", fd.ID, fd.Tries, fd.Reason)
			}
		}
	}
	if r.Jobs.Truncated {
		_, _ = fmt.Fprintln(w, "job lists are bounded; see explain/more specific queries for full detail")
	}

	_, _ = fmt.Fprintln(w, "transactions:")
	if len(r.Transactions.Open) == 0 {
		_, _ = fmt.Fprintln(w, "  open: none")
	} else {
		_, _ = fmt.Fprintln(w, "  open:")
		for _, tx := range r.Transactions.Open {
			ops := make([]string, 0, len(tx.Ops))
			for _, op := range tx.Ops {
				ops = append(ops, op.Kind+" "+op.Pipeline)
			}
			_, _ = fmt.Fprintf(w, "    %s state=%s ops=%s\n", tx.ID, tx.State, strings.Join(ops, ", "))
		}
	}
	_, _ = fmt.Fprintf(w, "  interrupted: %s\n", listOrNone(r.Transactions.Interrupted))
	if r.Transactions.Truncated {
		_, _ = fmt.Fprintln(w, "  transaction list is bounded")
	}
	if len(r.Warnings) > 0 {
		for _, warning := range r.Warnings {
			_, _ = fmt.Fprintf(w, "warning: %s\n", warning)
		}
	}
}

func renderPipelineOperational(w io.Writer, op project.PipelineOperationalStatus) {
	_, _ = fmt.Fprintf(w, "    definition: sync=%s deployed=%t change=%s\n",
		op.DefinitionSync.State, op.DefinitionSync.Deployed, op.DefinitionSync.Change)
	if op.WorkersKnown {
		_, _ = fmt.Fprintf(w, "    workers: eligible=%s available=%s\n",
			listOrNone(op.EligibleWorkers), listOrNone(op.AvailableWorkers))
	} else {
		_, _ = fmt.Fprintln(w, "    workers: unknown")
	}
	if op.Inputs.Known {
		_, _ = fmt.Fprintf(w, "    inputs: ready=%t (%d/%d)\n",
			op.Inputs.Ready, op.Inputs.ReadyCount, op.Inputs.Total)
	} else {
		_, _ = fmt.Fprintln(w, "    inputs: unknown")
	}
	switch {
	case !op.LastRunKnown:
		_, _ = fmt.Fprintln(w, "    last run: unknown")
	case op.LastRun == nil:
		_, _ = fmt.Fprintln(w, "    last run: none")
	default:
		line := fmt.Sprintf("    last run: %s state=%s", op.LastRun.JobID, op.LastRun.State)
		if op.LastRun.Outcome != "" {
			line += " outcome=" + op.LastRun.Outcome
		}
		if op.LastRun.Reason != "" {
			line += " reason=" + op.LastRun.Reason
		}
		if op.LastRun.Finished != "" {
			line += " finished=" + op.LastRun.Finished
		}
		_, _ = fmt.Fprintln(w, line)
	}
	if !op.Output.Known {
		_, _ = fmt.Fprintln(w, "    output: unknown")
	} else if op.Output.Available {
		_, _ = fmt.Fprintf(w, "    output: available commit=%s lastSuccess=%s\n",
			op.Output.Commit, op.Output.LastSuccessAt)
	} else {
		_, _ = fmt.Fprintln(w, "    output: unavailable")
	}
	if op.Promotion.Known {
		line := fmt.Sprintf("    promotion: eligible=%t", op.Promotion.Eligible)
		if op.Promotion.Classification != "" {
			line += " classification=" + op.Promotion.Classification
		}
		_, _ = fmt.Fprintln(w, line)
	} else {
		line := "    promotion: unknown"
		if op.Promotion.Note != "" {
			line += " (" + op.Promotion.Note + ")"
		}
		_, _ = fmt.Fprintln(w, line)
	}
}

func listOrNone(values []string) string {
	if len(values) == 0 {
		return "(none)"
	}
	return strings.Join(values, ", ")
}
