package cli

// `sandman apply <file>`: plan and apply a declarative project definition
// through the control plane's idempotent deployment transaction API.
// Missing repositories are created by the server inside the authoritative
// transaction, and the deployment outcome is durable so a retry after a
// lost response discovers the original result instead of compensating it.

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/internal/project"
)

func newApplyCmd() *cobra.Command {
	var asJSON bool
	var idempotencyKey string
	cmd := &cobra.Command{
		Use:   "apply <file>",
		Short: "create or update a project's repositories and pipelines atomically",
		Long: "Validate a declarative project definition (sandman.yaml) and apply it\n" +
			"to the control plane. Missing repositories and pipeline creates/updates\n" +
			"are applied atomically in one server-side deployment transaction;\n" +
			"missing secrets block apply, concurrent drift is refused, and a definite\n" +
			"rejection leaves no partial deployment. An ambiguous or lost response\n" +
			"never deletes deployed repositories: retry with the same\n" +
			"--idempotency-key to discover the original deployment result. Rerunning\n" +
			"against unchanged state is a no-op. See docs/guides/project-definition.md.",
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
					return fmt.Errorf("apply: %w", err)
				}
				applyOpts := project.ApplyOptions{IdempotencyKey: idempotencyKey}
				if ctxSummary != nil {
					applyOpts.Workspace = ctxSummary.Workspace
					applyOpts.Environment = ctxSummary.Environment
				}
				res, err := project.ApplyPlanWithOptions(c, p, pl, applyOpts)
				if err != nil {
					var missing *project.MissingSecretsError
					if errors.As(err, &missing) && ctxSummary != nil {
						return fmt.Errorf("apply: %w (create them with `sandman secret create <name> <json-file> --context %s`)", err, ctxSummary.Name)
					}
					return fmt.Errorf("apply: %w", err)
				}
				res.Context = ctxSummary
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
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "persistent deployment key used to retry/discover an existing outcome")
	attachProjectContextFlags(cmd)
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderApplyResult(w io.Writer, res *project.ApplyResult) {
	if res.NoChanges {
		_, _ = fmt.Fprintf(w, "no changes: project %s matches current state\n", res.Project)
		renderContextLine(w, res.Context)
		return
	}
	_, _ = fmt.Fprintf(w, "applied project %s", res.Project)
	if res.TransactionID != "" {
		_, _ = fmt.Fprintf(w, " in transaction %s", res.TransactionID)
	}
	_, _ = fmt.Fprintln(w)
	renderContextLine(w, res.Context)
	if res.Replayed {
		_, _ = fmt.Fprintln(w, "  replayed existing deployment outcome")
	}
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
