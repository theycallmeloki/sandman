package cli

// `sandman plan <file>`: dry-run desired-vs-actual comparison for a
// declarative project definition. Planning reads live state only and never
// mutates the control plane. `sandman apply <file>` applies the same plan.

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/project"
)

func newPlanCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "plan <file>",
		Short: "dry-run plan comparing a project definition with live state",
		Long: "Compare a declarative project definition (sandman.yaml) with live\n" +
			"control-plane state without mutating anything. Reports new repositories,\n" +
			"pipeline creates/updates with versions, missing secrets, resource\n" +
			"requirements, affected downstream pipelines, and likely reprocessing.\n" +
			"See docs/guides/project-definition.md.",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				ctxOpts, err := validateProjectContextOptions(cmd, asJSON)
				if err != nil {
					return err
				}
				file := args[0]
				p, err := loadProjectForPlan(cmd, file, asJSON)
				if err != nil {
					return err
				}
				c, ctxSummary, err := projectClientForContext(cmd, file, p.Name, ctxOpts, asJSON)
				if err != nil {
					return err
				}
				pl, err := project.PlanLive(c, p, file)
				if err != nil {
					return fmt.Errorf("plan: %w", err)
				}
				pl.Context = ctxSummary
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), ProjectPlanSchemaVersion, pl); err != nil {
						return fmt.Errorf("plan: write JSON plan: %w", err)
					}
					return nil
				}
				renderPlan(cmd.OutOrStdout(), pl)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON plan")
	attachProjectContextFlags(cmd)
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func loadProjectForPlan(cmd *cobra.Command, file string, jsonMode bool) (*project.Project, error) {
	p, rep := project.ParseFile(file)
	if rep.Valid {
		return p, nil
	}
	if jsonMode {
		return nil, failProduct(cmd, true, ErrorCodeValidation, 1, 0,
			fmt.Errorf("%w: %s: %d error(s)", project.ErrInvalid, file, len(rep.Diagnostics)), true)
	}
	for _, d := range rep.Diagnostics {
		loc := file
		if d.Line > 0 {
			loc = file + ":" + strconv.Itoa(d.Line)
		}
		if d.Path != "" {
			loc += ": " + d.Path
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "sandman: %s: %s\n", loc, d.Message)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "sandman: %s: %d error(s)\n", file, len(rep.Diagnostics))
	return nil, failProduct(cmd, false, ErrorCodeValidation, 1, 0, project.ErrInvalid, true)
}

func renderPlan(w io.Writer, pl *project.Plan) {
	title := pl.Project
	if pl.File != "" {
		title += " (" + pl.File + ")"
	}
	_, _ = fmt.Fprintf(w, "plan: %s\n", title)
	renderContextLine(w, pl.Context)

	if len(pl.NewRepos) == 0 {
		_, _ = fmt.Fprintln(w, "new repos: none")
	} else {
		_, _ = fmt.Fprintf(w, "new repos: %s\n", strings.Join(pl.NewRepos, ", "))
	}

	_, _ = fmt.Fprintln(w, "pipelines:")
	if len(pl.Pipelines) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	}
	for _, ch := range pl.Pipelines {
		switch ch.Action {
		case project.ActionCreate:
			_, _ = fmt.Fprintf(w, "  create %s (v%d)\n", ch.Name, ch.Version)
		case project.ActionUpdate:
			_, _ = fmt.Fprintf(w, "  update %s (v%d -> v%d): %s\n", ch.Name, ch.CurrentVersion, ch.Version, strings.Join(ch.ChangedFields, ", "))
		default:
			_, _ = fmt.Fprintf(w, "  noop %s (v%d)\n", ch.Name, ch.Version)
		}
	}

	if len(pl.MissingSecrets) == 0 {
		_, _ = fmt.Fprintln(w, "missing secrets: none")
	} else {
		_, _ = fmt.Fprintf(w, "missing secrets: %s (create them out of band before apply)\n", strings.Join(pl.MissingSecrets, ", "))
	}

	_, _ = fmt.Fprintln(w, "resource requirements:")
	if len(pl.Resources) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	}
	for _, r := range pl.Resources {
		line := "  " + r.Name
		if len(r.Pipelines) > 0 {
			line += " (pipelines: " + strings.Join(r.Pipelines, ", ") + ")"
		}
		if req := formatResourceRequests(r.Requests); req != "" {
			line += " requests: " + req
		}
		if lim := formatResourceLimits(r.Limits); lim != "" {
			line += " limits: " + lim
		}
		_, _ = fmt.Fprintln(w, line)
	}

	if len(pl.AffectedDownstreamPipelines) == 0 {
		_, _ = fmt.Fprintln(w, "affected downstream pipelines: none")
	} else {
		_, _ = fmt.Fprintf(w, "affected downstream pipelines: %s\n", strings.Join(pl.AffectedDownstreamPipelines, ", "))
	}

	_, _ = fmt.Fprintln(w, "likely reprocessing:")
	if len(pl.LikelyReprocessing) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	}
	for _, r := range pl.LikelyReprocessing {
		_, _ = fmt.Fprintf(w, "  %s: %s\n", r.Pipeline, r.Reason)
	}

	if pl.NoChanges {
		_, _ = fmt.Fprintln(w, "no changes")
	}
}

func formatResourceRequests(r *client.ResourceRequests) string {
	if r == nil {
		return ""
	}
	var parts []string
	if r.CPU != 0 {
		parts = append(parts, "cpu="+strconv.FormatFloat(r.CPU, 'f', -1, 64))
	}
	if r.Memory != "" {
		parts = append(parts, "memory="+r.Memory)
	}
	if r.Disk != "" {
		parts = append(parts, "disk="+r.Disk)
	}
	if r.GPU != 0 {
		parts = append(parts, "gpu="+strconv.Itoa(r.GPU))
	}
	return strings.Join(parts, " ")
}

func formatResourceLimits(l *client.ResourceLimits) string {
	if l == nil {
		return ""
	}
	var parts []string
	if l.CPU != 0 {
		parts = append(parts, "cpu="+strconv.FormatFloat(l.CPU, 'f', -1, 64))
	}
	if l.Memory != "" {
		parts = append(parts, "memory="+l.Memory)
	}
	return strings.Join(parts, " ")
}
