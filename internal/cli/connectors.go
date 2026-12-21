package cli

// `sandman connector`: validate/create/list/inspect/status/run/runs/pause/
// resume/reset-checkpoint/delete source connector declarations (ADR 0008).
// Declarations are strict YAML or JSON with secret references only; local
// validate never contacts the daemon, and every daemon-facing verb uses the
// shared client package and JSON error envelope.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"sandman/client"
	"sandman/internal/connectors"
)

func newConnectorCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "connector",
		Short: "validate and manage source connector definitions, secret bindings, and sync runs",
	}
	cmd.AddCommand(
		newConnectorValidateCmd(),
		newConnectorCreateCmd(),
		newConnectorUpdateCmd(),
		newConnectorListCmd(),
		newConnectorInspectCmd(),
		newConnectorStatusCmd(),
		newConnectorRunCmd(),
		newConnectorRunsCmd(),
		newConnectorPauseCmd(),
		newConnectorResumeCmd(),
		newConnectorResetCheckpointCmd(),
		newConnectorDeleteCmd(),
	)
	return cmd
}

func connectorParseFile(file string) (*client.Connector, *client.ConnectorReport) {
	if file == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return &client.Connector{}, &client.ConnectorReport{
				SchemaVersion: client.ConnectorSchemaVersion,
				Valid:         false,
				Diagnostics:   []client.ConnectorDiagnostic{{Code: connectors.DiagIO, Message: fmt.Sprintf("cannot read connector declaration: %v", err)}},
			}
		}
		decl, rep := connectors.Parse("-", data)
		return decl, rep
	}
	return connectors.ParseFile(file)
}

func reportConnectorDiagnostics(w io.Writer, file string, rep *client.ConnectorReport) {
	for _, d := range rep.Diagnostics {
		loc := file
		if d.Line > 0 {
			loc += ":" + strconv.Itoa(d.Line)
		}
		if d.Path != "" {
			loc += ": " + d.Path
		}
		fmt.Fprintf(w, "sandman: connector: %s: %s: %s\n", loc, d.Code, d.Message)
	}
}

func connectorValidationFailure(cmd *cobra.Command, asJSON bool, file string, rep *client.ConnectorReport) error {
	msg := fmt.Sprintf("connector declaration %s is invalid (%d error(s))", file, len(rep.Diagnostics))
	if len(rep.Diagnostics) > 0 {
		msg += ": " + rep.Diagnostics[0].Code + ": " + rep.Diagnostics[0].Message
	}
	if asJSON {
		return failProduct(cmd, true, ErrorCodeValidation, 1, 0, errors.New(msg), false)
	}
	reportConnectorDiagnostics(cmd.ErrOrStderr(), file, rep)
	return failProduct(cmd, false, ErrorCodeValidation, 1, 0, errors.New(msg), true)
}

func newConnectorValidateCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "validate <file>",
		Short:         "validate a connector declaration locally (strict schema; no daemon required)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				file := args[0]
				_, rep := connectorParseFile(file)
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, rep); err != nil {
						return fmt.Errorf("connector validate: write JSON report: %w", err)
					}
				} else if rep.Valid {
					fmt.Fprintf(cmd.OutOrStdout(), "ok: %s\n", file)
					fmt.Fprintf(cmd.OutOrStdout(), "  name:               %s\n", rep.Name)
					fmt.Fprintf(cmd.OutOrStdout(), "  sourceType:         %s\n", rep.SourceType)
					fmt.Fprintf(cmd.OutOrStdout(), "  specHash:           %s\n", rep.SpecHash)
					fmt.Fprintf(cmd.OutOrStdout(), "  sourceIdentityHash: %s\n", rep.SourceIdentityHash)
				} else {
					reportConnectorDiagnostics(cmd.ErrOrStderr(), file, rep)
				}
				if !rep.Valid {
					if asJSON {
						return failProduct(cmd, true, ErrorCodeValidation, 1, 0,
							fmt.Errorf("connector declaration %s is invalid (%d error(s))", file, len(rep.Diagnostics)), true)
					}
					return failProduct(cmd, false, ErrorCodeValidation, 1, 0,
						errors.New("invalid connector declaration"), true)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON validation report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorCreateCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "create <file>",
		Short:         "validate and create a connector from a YAML/JSON declaration",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				file := args[0]
				decl, rep := connectorParseFile(file)
				if !rep.Valid {
					return connectorValidationFailure(cmd, asJSON, file, rep)
				}
				info, err := cliClient().CreateConnector(*decl)
				if err != nil {
					return fmt.Errorf("connector create: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, info)
				}
				renderConnectorInfo(cmd.OutOrStdout(), info)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorUpdateCmd() *cobra.Command {
	var (
		asJSON         bool
		idempotencyKey string
	)
	cmd := &cobra.Command{
		Use:           "update <name> <file>",
		Short:         "validate and update a connector, archiving a new immutable version",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				name, file := args[0], args[1]
				decl, rep := connectorParseFile(file)
				if !rep.Valid {
					return connectorValidationFailure(cmd, asJSON, file, rep)
				}
				if decl.Name == "" {
					decl.Name = name
				}
				info, err := cliClient().UpdateConnector(name, *decl, idempotencyKey)
				if err != nil {
					return fmt.Errorf("connector update: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, info)
				}
				renderConnectorInfo(cmd.OutOrStdout(), info)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector document")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key for retried updates")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list connector definitions",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				list, err := cliClient().ListConnectors()
				if err != nil {
					return fmt.Errorf("connector list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, list)
				}
				if len(list.Connectors) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "no connectors")
					return nil
				}
				rows := make([][]string, 0, len(list.Connectors))
				for _, c := range list.Connectors {
					state := "enabled"
					if c.Paused {
						state = "paused"
					}
					rows = append(rows, []string{
						c.Name, strconv.Itoa(c.Version), c.SourceType,
						c.Definition.Target.Repository + "@" + c.Definition.Target.Branch,
						state, c.SpecHash[:min(12, len(c.SpecHash))],
					})
				}
				table([]string{"NAME", "VERSION", "SOURCE", "TARGET", "STATE", "SPEC"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "inspect <name>",
		Short:         "show a connector definition and immutable version metadata",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				info, err := cliClient().InspectConnector(args[0])
				if err != nil {
					return fmt.Errorf("connector inspect: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, info)
				}
				renderConnectorInfo(cmd.OutOrStdout(), info)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status <name>",
		Short:         "show redacted connector state, checkpoint summary, run history pointers, and secret resolution outcomes",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ConnectorStatus(args[0])
				if err != nil {
					return fmt.Errorf("connector status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, st)
				}
				renderConnectorStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector status")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorRunCmd() *cobra.Command {
	var (
		asJSON         bool
		wait           bool
		timeout        string
		idempotencyKey string
	)
	cmd := &cobra.Command{
		Use:           "run <name>",
		Short:         "accept and execute a manual connector sync run",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if timeout != "" {
					d, err := time.ParseDuration(timeout)
					if err != nil || d <= 0 {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
							fmt.Errorf("connector run: invalid --timeout %q", timeout), false)
					}
				}
				run, err := cliClient().RunConnector(args[0], client.ConnectorRunRequest{
					IdempotencyKey: idempotencyKey,
					Wait:           wait,
					Timeout:        timeout,
				})
				if err != nil {
					return fmt.Errorf("connector run: %w", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, run); err != nil {
						return err
					}
				} else {
					renderConnectorRun(cmd.OutOrStdout(), run)
				}
				if run.State == "failed" || run.State == "cancelled" {
					msg := fmt.Sprintf("connector run %s %s", run.RunID, run.State)
					if run.Error != nil && run.Error.Message != "" {
						msg += ": " + run.Error.Code + ": " + run.Error.Message
					}
					return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0, errors.New(msg), false)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON run record")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the run to reach a terminal state")
	cmd.Flags().StringVar(&timeout, "timeout", "", "run timeout override (for example 5m)")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key for retried manual runs")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorRunsCmd() *cobra.Command {
	var (
		asJSON bool
		limit  int
	)
	cmd := &cobra.Command{
		Use:           "runs <name>",
		Short:         "list durable connector sync runs (newest first)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if limit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("connector runs: --limit must be non-negative"), false)
				}
				list, err := cliClient().ConnectorRuns(args[0], limit)
				if err != nil {
					return fmt.Errorf("connector runs: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, list)
				}
				if len(list.Runs) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "no runs")
					return nil
				}
				rows := make([][]string, 0, len(list.Runs))
				for _, r := range list.Runs {
					errText := ""
					if r.Error != nil {
						errText = r.Error.Code
					}
					rows = append(rows, []string{r.RunID, r.Trigger, r.State, r.TargetCommit, errText, r.CreatedAt})
				}
				table([]string{"RUN", "TRIGGER", "STATE", "TARGET COMMIT", "ERROR", "CREATED"}, rows)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON run list")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum runs to list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorPauseCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "pause <name>",
		Short:         "pause scheduled and manual connector admissions",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				info, err := cliClient().PauseConnector(args[0])
				if err != nil {
					return fmt.Errorf("connector pause: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, info)
				}
				renderConnectorInfo(cmd.OutOrStdout(), info)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorResumeCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "resume <name>",
		Short:         "resume a paused connector",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				info, err := cliClient().ResumeConnector(args[0])
				if err != nil {
					return fmt.Errorf("connector resume: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, info)
				}
				renderConnectorInfo(cmd.OutOrStdout(), info)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorResetCheckpointCmd() *cobra.Command {
	var (
		asJSON  bool
		confirm bool
	)
	cmd := &cobra.Command{
		Use:           "reset-checkpoint <name> --confirm",
		Short:         "clear a connector checkpoint and manifest references (requires --confirm; no active run)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if !confirm {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("connector reset-checkpoint: --confirm is required"), false)
				}
				st, err := cliClient().ResetConnectorCheckpoint(args[0], true)
				if err != nil {
					return fmt.Errorf("connector reset-checkpoint: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, st)
				}
				renderConnectorStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON connector status")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm the checkpoint reset")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newConnectorDeleteCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "delete <name>",
		Short:         "delete a connector definition and its state (produced commits remain)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if err := cliClient().DeleteConnector(args[0]); err != nil {
					return fmt.Errorf("connector delete: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ConnectorSchemaVersion, map[string]string{"ok": "true"})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "deleted connector %s\n", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit a stable JSON success document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderConnectorInfo(w io.Writer, info client.ConnectorInfo) {
	state := "enabled"
	if info.Paused {
		state = "paused"
	}
	fmt.Fprintf(w, "connector %s: version=%d source=%s target=%s@%s state=%s\n",
		info.Name, info.Version, info.SourceType, info.Definition.Target.Repository, info.Definition.Target.Branch, state)
	if info.Description != "" {
		fmt.Fprintf(w, "  description: %s\n", info.Description)
	}
	fmt.Fprintf(w, "  specHash: %s\n", info.SpecHash)
	fmt.Fprintf(w, "  sourceIdentityHash: %s\n", info.SourceIdentityHash)
	if info.Definition.Target.PathPrefix != "" || info.Definition.Target.ManifestPath != "" {
		fmt.Fprintf(w, "  pathPrefix: %s manifestPath: %s\n", info.Definition.Target.PathPrefix, info.Definition.Target.ManifestPath)
	}
}

func renderConnectorStatus(w io.Writer, st client.ConnectorStatus) {
	fmt.Fprintf(w, "connector %s: state=%s enabled=%t paused=%t version=%d source=%s target=%s@%s\n",
		st.Name, st.State, st.Enabled, st.Paused, st.Version, st.SourceType, st.Target.Repository, st.Target.Branch)
	fmt.Fprintf(w, "  specHash: %s\n", st.SpecHash)
	if st.Schedule.Mode != "" {
		fmt.Fprintf(w, "  schedule: mode=%s interval=%s cron=%s timezone=%s nextRunAt=%s\n",
			st.Schedule.Mode, st.Schedule.Interval, st.Schedule.Cron, st.Schedule.Timezone, st.Schedule.NextRunAt)
	}
	if st.ActiveRunID != "" {
		fmt.Fprintf(w, "  active run: %s phase=%s\n", st.ActiveRunID, st.ActivePhase)
	}
	if st.LastSuccessRunID != "" {
		fmt.Fprintf(w, "  last success: %s at %s\n", st.LastSuccessRunID, st.LastSuccessAt)
	}
	if st.LastFailureRunID != "" {
		fmt.Fprintf(w, "  last failure: %s at %s consecutiveFailures=%d\n", st.LastFailureRunID, st.LastFailureAt, st.ConsecutiveFailures)
	}
	if st.Checkpoint.CommittedHead != "" || st.Checkpoint.CommittedManifestDigest != "" {
		fmt.Fprintf(w, "  checkpoint: head=%s manifest=%s\n", st.Checkpoint.CommittedHead, st.Checkpoint.CommittedManifestDigest)
		if len(st.Checkpoint.CursorMetadata) > 0 {
			keys := make([]string, 0, len(st.Checkpoint.CursorMetadata))
			for k := range st.Checkpoint.CursorMetadata {
				keys = append(keys, k)
			}
			sortStrings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, k+"="+st.Checkpoint.CursorMetadata[k])
			}
			fmt.Fprintf(w, "  cursor metadata: %s\n", strings.Join(parts, " "))
		}
	}
	if st.BlockedReason != nil {
		fmt.Fprintf(w, "  blocked: %s: %s\n", st.BlockedReason.Code, st.BlockedReason.Message)
	}
	if st.LastError != nil {
		fmt.Fprintf(w, "  last error: %s: %s\n", st.LastError.Code, st.LastError.Message)
	}
	for _, sec := range st.Secrets {
		fmt.Fprintf(w, "  secret %s (%s): outcome=%s resolved=%t\n", sec.Name, sec.Field, sec.Outcome, sec.Resolved)
	}
	for _, warn := range st.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", warn)
	}
}

func renderConnectorRun(w io.Writer, r client.ConnectorRun) {
	fmt.Fprintf(w, "connector run %s (%s): state=%s defVersion=%d trigger=%s\n", r.RunID, r.Connector, r.State, r.DefinitionVersion, r.Trigger)
	if r.TargetCommit != "" {
		fmt.Fprintf(w, "  target commit: %s (head %s -> %s)\n", r.TargetCommit, r.BranchHeadBefore, r.BranchHeadAfter)
	}
	fmt.Fprintf(w, "  counts: listed=%d unchanged=%d added=%d modified=%d deleted=%d rows=%d files=%d bytes=%d\n",
		r.Counts.Listed, r.Counts.Unchanged, r.Counts.Added, r.Counts.Modified, r.Counts.Deleted, r.Counts.Rows, r.Counts.Files, r.Counts.Bytes)
	if r.Error != nil {
		fmt.Fprintf(w, "  error: %s: %s (retryable=%t)\n", r.Error.Code, r.Error.Message, r.Error.Retryable)
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
