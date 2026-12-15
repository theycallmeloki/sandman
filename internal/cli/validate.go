package cli

// `sandman validate <file>`: strict local validation of a declarative
// project definition (sandman.yaml). It never contacts the control plane:
// the same file can be checked in CI before any daemon is running.

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
	"sandman/internal/project"
)

// newValidateCmd is registered by the parent command tree alongside the
// other local verbs (see docs/project-definition.md).
func newValidateCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "validate <file>",
		Short: "validate a declarative project definition (sandman.yaml)",
		Long: "Validate a project definition file locally (no daemon required).\n" +
			"Checks the schema strictly: unknown fields, missing required fields,\n" +
			"duplicate names, unresolved input/image/resource/secret references,\n" +
			"malformed resource/GPU quantities and secret references, and rejects\n" +
			"literal secret values. See docs/project-definition.md.",
		Args:          cobra.ExactArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			file := args[0]
			rep := project.ValidateFile(file)
			if asJSON {
				b, err := json.MarshalIndent(rep, "", "  ")
				if err != nil {
					return fmt.Errorf("validate: encode JSON report: %w", err)
				}
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
					return fmt.Errorf("validate: write JSON report: %w", err)
				}
			} else if rep.Valid {
				fmt.Fprintf(cmd.OutOrStdout(), "ok: %s\n", file)
				fmt.Fprintf(cmd.OutOrStdout(), "  project:   %s (%s)\n", rep.ProjectName, rep.APIVersion)
				fmt.Fprintf(cmd.OutOrStdout(), "  repos:     %d\n", rep.Summary.Repos)
				fmt.Fprintf(cmd.OutOrStdout(), "  inputs:    %d\n", rep.Summary.Inputs)
				fmt.Fprintf(cmd.OutOrStdout(), "  images:    %d\n", rep.Summary.Images)
				fmt.Fprintf(cmd.OutOrStdout(), "  resources: %d\n", rep.Summary.Resources)
				fmt.Fprintf(cmd.OutOrStdout(), "  secrets:   %d\n", rep.Summary.Secrets)
				fmt.Fprintf(cmd.OutOrStdout(), "  pipelines: %d\n", rep.Summary.Pipelines)
			} else {
				for _, d := range rep.Diagnostics {
					loc := file
					if d.Line > 0 {
						loc = file + ":" + strconv.Itoa(d.Line)
					}
					if d.Path != "" {
						loc += ": " + d.Path
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "sandman: validate: %s: %s\n", loc, d.Message)
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "sandman: validate: %s: %d error(s)\n", file, len(rep.Diagnostics))
			}
			if !rep.Valid {
				return project.ErrInvalid
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON validation report")
	return cmd
}
