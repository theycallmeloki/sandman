package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/project"
	wsmodel "sandman/internal/workspace"
)

const WorkspaceSchemaVersion = 1

func newWorkspaceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "workspace",
		Short: "manage workspaces, environments, and resource ownership",
	}
	cmd.AddCommand(
		newWorkspaceValidateCmd(),
		newWorkspacePlanCmd(),
		newWorkspaceApplyCmd(),
		newWorkspaceListCmd(),
		newWorkspaceShowCmd(),
		newWorkspaceStatusCmd(),
		newWorkspaceDeleteCmd(),
		newWorkspaceAdoptCmd(),
		newWorkspaceOwnerCmd(),
		newWorkspaceMigrateContextsCmd(),
		newWorkspaceHealthCmd(),
	)
	return cmd
}

func readWorkspaceInput(cmd *cobra.Command, file string) (client.Workspace, error) {
	if strings.TrimSpace(file) == "" {
		return client.Workspace{}, errors.New("a workspace definition file is required (use - for stdin)")
	}
	if file == "-" {
		data, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return client.Workspace{}, fmt.Errorf("read workspace definition: %w", err)
		}
		return wsmodel.Parse(data)
	}
	return wsmodel.ParseFile(file)
}

func workspaceFileArg(args []string, fileFlag string) (string, error) {
	if len(args) == 1 {
		if fileFlag != "" && fileFlag != args[0] {
			return "", fmt.Errorf("both a file argument and --file were given with different paths")
		}
		return args[0], nil
	}
	if strings.TrimSpace(fileFlag) != "" {
		return fileFlag, nil
	}
	return "", fmt.Errorf("a workspace definition file is required")
}

func newWorkspaceValidateCmd() *cobra.Command {
	var asJSON bool
	var fileFlag string
	cmd := &cobra.Command{
		Use:           "validate [<file>]",
		Short:         "validate a workspace definition offline",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				file, err := workspaceFileArg(args, fileFlag)
				if err != nil {
					return fmt.Errorf("workspace validate: %w", err)
				}
				def, err := readWorkspaceInput(cmd, file)
				if err != nil {
					if asJSON {
						return failProduct(cmd, true, ErrorCodeValidation, 1, 0, fmt.Errorf("workspace validate: %s: %w", file, err), false)
					}
					return fmt.Errorf("workspace validate: %s: %w", file, err)
				}
				report := struct {
					SchemaVersion int              `json:"schemaVersion"`
					Valid         bool             `json:"valid"`
					File          string           `json:"file"`
					Workspace     client.Workspace `json:"workspace"`
					Environments  []string         `json:"environments"`
				}{
					SchemaVersion: WorkspaceSchemaVersion,
					Valid:         true,
					File:          file,
					Workspace:     def,
					Environments:  sortedEnvironmentNames(def),
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, report)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "ok: %s\n", file)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  workspace:    %s (%s)\n", def.Name, def.APIVersion)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  environments: %d (%s)\n", len(def.Environments), strings.Join(report.Environments, ", "))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&fileFlag, "file", "", "workspace definition file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON validation report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspacePlanCmd() *cobra.Command {
	var asJSON bool
	var fileFlag string
	cmd := &cobra.Command{
		Use:           "plan [<file>]",
		Short:         "show how applying a workspace definition would change control-plane state",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				file, err := workspaceFileArg(args, fileFlag)
				if err != nil {
					return fmt.Errorf("workspace plan: %w", err)
				}
				def, err := readWorkspaceInput(cmd, file)
				if err != nil {
					if asJSON {
						return failProduct(cmd, true, ErrorCodeValidation, 1, 0, fmt.Errorf("workspace plan: %s: %w", file, err), false)
					}
					return fmt.Errorf("workspace plan: %s: %w", file, err)
				}
				hash := wsmodel.CanonicalHash(def)
				action := "create"
				currentVersion := 0
				nextVersion := 1
				existing, err := cliClient().GetWorkspace(def.Name)
				if err == nil {
					currentVersion = existing.Version
					nextVersion = existing.Version + 1
					if existing.ContentHash == hash {
						action = "unchanged"
						nextVersion = existing.Version
					} else {
						action = "update"
					}
				} else if !client.IsNotFound(err) {
					return fmt.Errorf("workspace plan: %w", err)
				}
				type planReport struct {
					SchemaVersion  int      `json:"schemaVersion"`
					File           string   `json:"file"`
					Name           string   `json:"name"`
					Action         string   `json:"action"`
					CurrentVersion int      `json:"currentVersion,omitempty"`
					NextVersion    int      `json:"nextVersion"`
					ContentHash    string   `json:"contentHash"`
					Environments   []string `json:"environments"`
				}
				rep := planReport{
					SchemaVersion:  WorkspaceSchemaVersion,
					File:           file,
					Name:           def.Name,
					Action:         action,
					CurrentVersion: currentVersion,
					NextVersion:    nextVersion,
					ContentHash:    hash,
					Environments:   sortedEnvironmentNames(def),
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, rep)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "plan: workspace %s (%s, version %d)\n", def.Name, action, nextVersion)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  environments: %s\n", strings.Join(rep.Environments, ", "))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&fileFlag, "file", "", "workspace definition file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON plan document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceApplyCmd() *cobra.Command {
	var asJSON bool
	var fileFlag string
	cmd := &cobra.Command{
		Use:           "apply [<file>]",
		Short:         "validate and apply a workspace definition idempotently",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				file, err := workspaceFileArg(args, fileFlag)
				if err != nil {
					return fmt.Errorf("workspace apply: %w", err)
				}
				def, err := readWorkspaceInput(cmd, file)
				if err != nil {
					if asJSON {
						return failProduct(cmd, true, ErrorCodeValidation, 1, 0, fmt.Errorf("workspace apply: %s: %w", file, err), false)
					}
					return fmt.Errorf("workspace apply: %s: %w", file, err)
				}
				detail, err := cliClient().PutWorkspace(def)
				if err != nil {
					return fmt.Errorf("workspace apply: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, detail)
				}
				if detail.Idempotent {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "unchanged: workspace %s is already at version %d\n", detail.Name, detail.Version)
					return nil
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "applied workspace %s (version %d)\n", detail.Name, detail.Version)
				renderWorkspaceDetail(cmd.OutOrStdout(), detail)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&fileFlag, "file", "", "workspace definition file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON workspace result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list workspaces and their owned resources",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				list, err := cliClient().ListWorkspaces()
				if err != nil {
					return fmt.Errorf("workspace list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, list)
				}
				if len(list.Workspaces) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "no workspaces")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tVERSION\tDEFAULT\tENVS\tREPOS\tPIPELINES\tDEPLOYMENTS")
				for _, ws := range list.Workspaces {
					defaultEnv := ws.DefaultEnvironment
					if defaultEnv == "" {
						defaultEnv = "-"
					}
					fmt.Fprintf(tw, "%s\tv%d\t%s\t%d\t%d\t%d\t%d\n",
						ws.Name, ws.Version, defaultEnv, len(ws.Environments),
						len(ws.Ownership.Repos), len(ws.Ownership.Pipelines), len(ws.Ownership.Deployments))
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON workspace list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceShowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "show <name>",
		Short:         "show one workspace definition, environments, and ownership",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				detail, err := cliClient().GetWorkspace(args[0])
				if err != nil {
					return fmt.Errorf("workspace show: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, detail)
				}
				renderWorkspaceDetail(cmd.OutOrStdout(), detail)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON workspace document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status [<name>]",
		Short:         "summarize workspace ownership and environment health scope",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if len(args) == 1 {
					detail, err := cliClient().GetWorkspace(args[0])
					if err != nil {
						return fmt.Errorf("workspace status: %w", err)
					}
					if asJSON {
						return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, detail)
					}
					renderWorkspaceDetail(cmd.OutOrStdout(), detail)
					return nil
				}
				list, err := cliClient().ListWorkspaces()
				if err != nil {
					return fmt.Errorf("workspace status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, list)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "workspaces: %d\n", len(list.Workspaces))
				for _, ws := range list.Workspaces {
					owned := len(ws.Ownership.Repos) + len(ws.Ownership.Pipelines) + len(ws.Ownership.Deployments)
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  %s v%d: environments=%d owned=%d\n",
						ws.Name, ws.Version, len(ws.Environments), owned)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON workspace status")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceDeleteCmd() *cobra.Command {
	var asJSON bool
	var detach bool
	cmd := &cobra.Command{
		Use:           "delete <name>",
		Short:         "delete an empty explicit workspace (the default workspace is protected)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if err := cliClient().DeleteWorkspace(args[0], detach); err != nil {
					return fmt.Errorf("workspace delete: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, map[string]any{
						"schemaVersion": WorkspaceSchemaVersion,
						"deleted":       args[0],
						"detached":      detach,
					})
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "deleted workspace %s\n", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit a JSON result")
	cmd.Flags().BoolVar(&detach, "detach", false, "release owned resources back to the implicit default owner without deleting data")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceAdoptCmd() *cobra.Command {
	var (
		asJSON          bool
		environment     string
		repos           []string
		pipelines       []string
		deployments     []string
		fromWorkspace   string
		fromEnvironment string
	)
	cmd := &cobra.Command{
		Use:           "adopt <workspace>",
		Short:         "move existing repository/pipeline/deployment ownership to a workspace environment",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(environment) == "" {
					return fmt.Errorf("workspace adopt: --environment is required")
				}
				req := client.WorkspaceAdoptRequest{
					Environment: environment,
					Repos:       append([]string(nil), repos...),
					Pipelines:   append([]string(nil), pipelines...),
					Deployments: append([]string(nil), deployments...),
				}
				if fromWorkspace != "" || fromEnvironment != "" {
					if fromWorkspace == "" || fromEnvironment == "" {
						return fmt.Errorf("workspace adopt: --from-workspace and --from-environment must be given together")
					}
					req.ExpectedOwner = &client.WorkspaceOwner{Workspace: fromWorkspace, Environment: fromEnvironment}
				}
				res, err := cliClient().AdoptWorkspaceResources(args[0], req)
				if err != nil {
					return fmt.Errorf("workspace adopt: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, res)
				}
				if res.Idempotent {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "unchanged: resources already owned by %s/%s\n", args[0], res.Environment)
					return nil
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "adopted resources into %s/%s\n", args[0], res.Environment)
				if len(res.Repos) > 0 {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  repos: %s\n", strings.Join(res.Repos, ", "))
				}
				if len(res.Pipelines) > 0 {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  pipelines: %s\n", strings.Join(res.Pipelines, ", "))
				}
				if len(res.Deployments) > 0 {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  deployments: %s\n", strings.Join(res.Deployments, ", "))
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&environment, "environment", "", "target environment within the workspace")
	cmd.Flags().StringSliceVar(&repos, "repo", nil, "repository name to adopt (repeatable or comma-separated)")
	cmd.Flags().StringSliceVar(&pipelines, "pipeline", nil, "pipeline name to adopt (repeatable or comma-separated)")
	cmd.Flags().StringSliceVar(&deployments, "deployment", nil, "deployment name to adopt (repeatable or comma-separated)")
	cmd.Flags().StringVar(&fromWorkspace, "from-workspace", "", "expected prior owner workspace precondition")
	cmd.Flags().StringVar(&fromEnvironment, "from-environment", "", "expected prior owner environment precondition")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON adopt result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceOwnerCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "owner <kind> <name>",
		Short:         "resolve the owning workspace/environment of a repository, pipeline, or deployment",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				rec, err := cliClient().GetWorkspaceResourceOwner(args[0], args[1])
				if err != nil {
					return fmt.Errorf("workspace owner: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, rec)
				}
				suffix := ""
				if rec.Implicit {
					suffix = " (implicit)"
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s %s: %s/%s%s\n", rec.Kind, rec.Name, rec.Owner.Workspace, rec.Owner.Environment, suffix)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON ownership record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newWorkspaceHealthCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "health <workspace> <environment>",
		Short:         "show derived read-only health for one workspace environment",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				rep, err := cliClient().GetWorkspaceEnvironmentHealth(args[0], args[1])
				if err != nil {
					return fmt.Errorf("workspace health: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, rep)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "workspace %s/%s: %s (enabled=%t)\n", rep.Workspace, rep.Environment, rep.Status, rep.Enabled)
				if rep.Owner != "" {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  owner: %s\n", rep.Owner)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  pipelines: total=%d running=%d failed=%d crashed=%d failing=%s\n",
					rep.Pipelines.Total, rep.Pipelines.Running, rep.Pipelines.Failed, rep.Pipelines.Crashed, strings.Join(rep.Pipelines.Failing, ","))
				age := int64(0)
				if rep.Queue.OldestAgeSeconds != nil {
					age = *rep.Queue.OldestAgeSeconds
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  queue: queued=%d oldestAgeSeconds=%d\n", rep.Queue.Queued, age)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  deliveries: pending=%d quotaActive=%d quotaWaiting=%d\n",
					rep.PendingDeliveries, rep.QuotaActiveJobs, rep.QuotaWaitingJobs)
				if rep.Approvals != nil {
					age := "unknown"
					if rep.Approvals.OldestPendingAgeSeconds != nil {
						age = fmt.Sprintf("%ds", *rep.Approvals.OldestPendingAgeSeconds)
					}
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  approvals: pending=%d approved=%d consumed=%d expired=%d invalidated=%d oldestPendingAge=%s\n",
						rep.Approvals.Pending, rep.Approvals.Approved, rep.Approvals.Consumed,
						rep.Approvals.Expired, rep.Approvals.Invalidated, age)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  alerts: %d, issues: %d\n", len(rep.Alerts), len(rep.Issues))
				for _, a := range rep.Alerts {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "    %s %s: %s\n", a.Code, a.Status, a.Reason)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON environment health report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// contextMigrationReport is the stable JSON document emitted by
// `sandman workspace migrate-contexts`.
type contextMigrationReport struct {
	SchemaVersion int                           `json:"schemaVersion"`
	DryRun        bool                          `json:"dryRun"`
	Action        string                        `json:"action"`
	Changed       bool                          `json:"changed"`
	Workspace     string                        `json:"workspace"`
	Project       string                        `json:"project,omitempty"`
	ContextsFile  string                        `json:"contextsFile"`
	BindingsFile  string                        `json:"bindingsFile"`
	Contexts      []string                      `json:"contexts"`
	Environments  map[string]string             `json:"environments"`
	Bindings      *project.WorkspaceBindings    `json:"bindings"`
	Applied       []contextMigrationApplyResult `json:"applied,omitempty"`
}

type contextMigrationApplyResult struct {
	Context     string `json:"context"`
	Environment string `json:"environment"`
	Workspace   string `json:"workspace"`
	Version     int    `json:"version,omitempty"`
	Idempotent  bool   `json:"idempotent,omitempty"`
}

func newWorkspaceMigrateContextsCmd() *cobra.Command {
	var (
		asJSON        bool
		contextsFile  string
		bindingsFile  string
		workspace     string
		envMaps       []string
		force         bool
		dryRun        bool
		applyToServer bool
	)
	cmd := &cobra.Command{
		Use:           "migrate-contexts [<sandman.yaml>]",
		Short:         "generate .sandman/workspace.yaml bindings from .sandman/contexts.yaml",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				projectFile := "sandman.yaml"
				if len(args) == 1 {
					projectFile = args[0]
				}
				projectName := ""
				if p, rep := project.ParseFile(projectFile); rep.Valid && p != nil {
					projectName = p.Name
				} else if _, statErr := os.Stat(projectFile); statErr == nil {
					return fmt.Errorf("workspace migrate-contexts: project file %s is invalid", projectFile)
				}
				wsName := workspace
				if wsName == "" {
					wsName = projectName
				}
				if wsName == "" {
					return fmt.Errorf("workspace migrate-contexts: pass --workspace or provide a valid project file")
				}
				if contextsFile == "" {
					contextsFile = project.DefaultContextsPath(projectFile)
				}
				if bindingsFile == "" {
					bindingsFile = project.DefaultWorkspaceBindingsPath(projectFile)
				}
				envMap := map[string]string{}
				for _, raw := range envMaps {
					old, newName, ok := strings.Cut(raw, "=")
					if !ok || old == "" || newName == "" {
						return fmt.Errorf("workspace migrate-contexts: --environment-map must be old=new, got %q", raw)
					}
					envMap[old] = newName
				}
				doc, err := project.LoadContextsFile(contextsFile)
				if err != nil {
					return fmt.Errorf("workspace migrate-contexts: %w", err)
				}
				bindings, conflicts, err := project.BuildWorkspaceBindings(doc, wsName, projectName, envMap)
				if err != nil {
					if len(conflicts) > 0 {
						return fmt.Errorf("workspace migrate-contexts: %w", err)
					}
					return fmt.Errorf("workspace migrate-contexts: %w", err)
				}
				action := "create"
				changed := true
				existingBytes, readErr := os.ReadFile(bindingsFile)
				if readErr == nil {
					existing, perr := project.ParseWorkspaceBindings(bindingsFile, existingBytes)
					if perr != nil {
						return fmt.Errorf("workspace migrate-contexts: %w", perr)
					}
					desiredBytes, _ := project.WorkspaceBindingsYAML(*bindings)
					if string(existingBytes) == string(desiredBytes) {
						action = "unchanged"
						changed = false
					} else {
						if existing.Workspace != bindings.Workspace && !force {
							return fmt.Errorf("workspace migrate-contexts: %s already binds workspace %q; pass --force to replace it with %q", bindingsFile, existing.Workspace, bindings.Workspace)
						}
						if !force {
							return fmt.Errorf("workspace migrate-contexts: %s already exists with different bindings; pass --force to update", bindingsFile)
						}
						action = "update"
					}
				} else if !errors.Is(readErr, os.ErrNotExist) {
					return fmt.Errorf("workspace migrate-contexts: read %s: %w", bindingsFile, readErr)
				}
				rep := contextMigrationReport{
					SchemaVersion: WorkspaceSchemaVersion,
					DryRun:        dryRun,
					Action:        action,
					Changed:       changed && !dryRun,
					Workspace:     bindings.Workspace,
					Project:       projectName,
					ContextsFile:  contextsFile,
					BindingsFile:  bindingsFile,
					Contexts:      doc.ContextNames(),
					Environments:  map[string]string{},
					Bindings:      bindings,
				}
				for _, envName := range bindings.EnvironmentNames() {
					rep.Environments[envName] = bindings.Environments[envName].Context
				}
				if !dryRun && changed {
					if err := project.WriteWorkspaceBindingsFile(bindingsFile, *bindings); err != nil {
						return fmt.Errorf("workspace migrate-contexts: %w", err)
					}
				}
				if applyToServer && !dryRun {
					applied, err := applyWorkspaceBindingsToContexts(contextsFile, projectName, *bindings)
					if err != nil {
						return fmt.Errorf("workspace migrate-contexts: %w", err)
					}
					rep.Applied = applied
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), WorkspaceSchemaVersion, rep)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "migrate-contexts: workspace %s (%s, dryRun=%t)\n", bindings.Workspace, action, dryRun)
				for _, envName := range bindings.EnvironmentNames() {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  %s -> context %s\n", envName, bindings.Environments[envName].Context)
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  contexts file: %s (unchanged)\n", contextsFile)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  bindings file: %s\n", bindingsFile)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON migration plan/result")
	cmd.Flags().StringVar(&contextsFile, "contexts-file", "", "path to contexts file (default .sandman/contexts.yaml beside the project file)")
	cmd.Flags().StringVar(&bindingsFile, "bindings-file", "", "path to workspace bindings file (default .sandman/workspace.yaml)")
	cmd.Flags().StringVar(&workspace, "workspace", "", "workspace name (default project name)")
	cmd.Flags().StringArrayVar(&envMaps, "environment-map", nil, "map a context name to a different environment (old=new, repeatable)")
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing bindings file with different bindings")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the migration plan without writing files or applying to daemons")
	cmd.Flags().BoolVar(&applyToServer, "apply", false, "create/update the workspace definition on each bound control plane")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func applyWorkspaceBindingsToContexts(contextsFile, projectName string, bindings project.WorkspaceBindings) ([]contextMigrationApplyResult, error) {
	def := client.Workspace{
		APIVersion:   client.WorkspaceAPIVersion,
		Kind:         client.WorkspaceKind,
		Name:         bindings.Workspace,
		Environments: map[string]client.WorkspaceEnvironment{},
	}
	envNames := bindings.EnvironmentNames()
	for _, envName := range envNames {
		kind := "custom"
		switch envName {
		case "dev":
			kind = "development"
		case "staging":
			kind = "staging"
		case "prod":
			kind = "production"
		}
		def.Environments[envName] = client.WorkspaceEnvironment{Kind: kind}
	}
	if _, ok := def.Environments["dev"]; ok {
		def.DefaultEnvironment = "dev"
	} else if len(envNames) > 0 {
		def.DefaultEnvironment = envNames[0]
	}
	var results []contextMigrationApplyResult
	for _, envName := range envNames {
		ctxName := bindings.Environments[envName].Context
		resolved, err := project.ResolveContext(contextsFile, ctxName, projectName)
		if err != nil {
			return results, err
		}
		var c *client.Client
		if resolved.AuthConfigured {
			c = client.New(resolved.Address, client.WithBasicAuth(resolved.AuthUser, resolved.AuthPassword))
		} else {
			c = client.New(resolved.Address)
		}
		detail, err := c.PutWorkspace(def)
		if err != nil {
			return results, err
		}
		results = append(results, contextMigrationApplyResult{
			Context: ctxName, Environment: envName, Workspace: detail.Name,
			Version: detail.Version, Idempotent: detail.Idempotent,
		})
	}
	return results, nil
}

func sortedEnvironmentNames(def client.Workspace) []string {
	out := make([]string, 0, len(def.Environments))
	for name := range def.Environments {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func renderWorkspaceDetail(w io.Writer, detail client.WorkspaceDetail) {
	_, _ = fmt.Fprintf(w, "workspace %s (version %d, hash %s)\n", detail.Name, detail.Version, detail.ContentHash)
	if detail.DisplayName != "" {
		_, _ = fmt.Fprintf(w, "  displayName: %s\n", detail.DisplayName)
	}
	if detail.DefaultEnvironment != "" {
		_, _ = fmt.Fprintf(w, "  defaultEnvironment: %s\n", detail.DefaultEnvironment)
	}
	for _, envName := range sortedEnvironmentNames(detail.Workspace) {
		env := detail.Environments[envName]
		_, _ = fmt.Fprintf(w, "  environment %s (%s)\n", envName, env.Kind)
		if len(env.Repos) > 0 {
			_, _ = fmt.Fprintf(w, "    repos: %s\n", strings.Join(env.Repos, ", "))
		}
		if len(env.Pipelines) > 0 {
			_, _ = fmt.Fprintf(w, "    pipelines: %s\n", strings.Join(env.Pipelines, ", "))
		}
		for _, dep := range env.Deployments {
			_, _ = fmt.Fprintf(w, "    deployment %s -> project %s\n", dep.Name, dep.Project)
		}
		if env.Policies != nil {
			policySummary := renderWorkspacePolicySummary(env.Policies)
			if policySummary != "" {
				_, _ = fmt.Fprintf(w, "    policies: %s\n", policySummary)
			}
		}
	}
	renderOwnershipLine(w, detail.Ownership)
}

func renderWorkspacePolicySummary(p *client.WorkspacePolicies) string {
	var parts []string
	if p.Promotion != nil && p.Promotion.ValidationPolicy != "" {
		parts = append(parts, "promotion="+p.Promotion.ValidationPolicy)
	}
	if p.Promotion != nil && len(p.Promotion.ApprovalStages) > 0 {
		parts = append(parts, fmt.Sprintf("approvalStages=%d", len(p.Promotion.ApprovalStages)))
	}
	if p.Promotion != nil && len(p.Promotion.RiskGates) > 0 {
		parts = append(parts, fmt.Sprintf("riskGates=%d", len(p.Promotion.RiskGates)))
	}
	if p.Contracts != nil && p.Contracts.Enforcement != "" {
		parts = append(parts, "contracts="+p.Contracts.Enforcement)
	}
	if p.Branches != nil && len(p.Branches.ProtectedBranches) > 0 {
		parts = append(parts, "protectedBranches="+strings.Join(p.Branches.ProtectedBranches, ","))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func renderOwnershipLine(w io.Writer, own client.WorkspaceOwnership) {
	_, _ = fmt.Fprintf(w, "  ownership: repos=%d pipelines=%d deployments=%d\n",
		len(own.Repos), len(own.Pipelines), len(own.Deployments))
	renderOwners := func(label string, m map[string]client.WorkspaceOwner) {
		if len(m) == 0 {
			return
		}
		names := make([]string, 0, len(m))
		for name := range m {
			names = append(names, name)
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, name := range names {
			owner := m[name]
			parts = append(parts, fmt.Sprintf("%s=%s/%s", name, owner.Workspace, owner.Environment))
		}
		_, _ = fmt.Fprintf(w, "    %s: %s\n", label, strings.Join(parts, ", "))
	}
	renderOwners("repos", own.Repos)
	renderOwners("pipelines", own.Pipelines)
	renderOwners("deployments", own.Deployments)
}
