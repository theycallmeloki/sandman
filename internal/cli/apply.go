package cli

// `sandman apply <file>`: plan and apply a declarative project definition
// through the control plane's existing transaction APIs. Repository creates
// are recorded and rolled back when the transaction cannot finish.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/internal/project"
)

func newApplyCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "apply <file>",
		Short: "create or update a project's repositories and pipelines atomically",
		Long: "Validate a declarative project definition (sandman.yaml) and apply it\n" +
			"to the control plane. Pipeline creates/updates are staged in one\n" +
			"transaction through the existing transaction API; missing secrets\n" +
			"block apply, concurrent drift is refused, and a failed transition\n" +
			"leaves no partial deployment. Rerunning against unchanged state is a\n" +
			"no-op. See docs/project-definition.md.",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				file := args[0]
				p, err := loadProjectForPlan(cmd, file, asJSON)
				if err != nil {
					return err
				}
				c := cliClient()
				pl, err := project.PlanLive(c, p, file)
				if err != nil {
					return fmt.Errorf("apply: %w", err)
				}
				res, err := project.ApplyPlan(c, p, pl)
				if err != nil {
					return fmt.Errorf("apply: %w", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), ProjectApplySchemaVersion, res); err != nil {
						return fmt.Errorf("apply: write JSON result: %w", err)
					}
					return nil
				}
				renderApplyResult(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON apply result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderApplyResult(w io.Writer, res *project.ApplyResult) {
	if res.NoChanges {
		_, _ = fmt.Fprintf(w, "no changes: project %s matches current state\n", res.Project)
		return
	}
	_, _ = fmt.Fprintf(w, "applied project %s", res.Project)
	if res.TransactionID != "" {
		_, _ = fmt.Fprintf(w, " in transaction %s", res.TransactionID)
	}
	_, _ = fmt.Fprintln(w)
	if len(res.CreatedRepos) == 0 {
		_, _ = fmt.Fprintln(w, "  created repos: none")
	} else {
		_, _ = fmt.Fprintf(w, "  created repos: %s\n", strings.Join(res.CreatedRepos, ", "))
	}
	_, _ = fmt.Fprintln(w, "  created pipelines:")
	if len(res.CreatedPipelines) == 0 {
		_, _ = fmt.Fprintln(w, "    (none)")
	}
	for _, ch := range res.CreatedPipelines {
		_, _ = fmt.Fprintf(w, "    %s (v%d)\n", ch.Name, ch.Version)
	}
	_, _ = fmt.Fprintln(w, "  updated pipelines:")
	if len(res.UpdatedPipelines) == 0 {
		_, _ = fmt.Fprintln(w, "    (none)")
	}
	for _, ch := range res.UpdatedPipelines {
		_, _ = fmt.Fprintf(w, "    %s (v%d -> v%d)\n", ch.Name, ch.CurrentVersion, ch.Version)
	}
}
