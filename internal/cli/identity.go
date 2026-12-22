package cli

// CLI verbs for project-scoped identity, roles, service accounts, tokens,
// and sessions. Credentials are never accepted as literal flags: passwords
// come from an environment variable or file, and token plaintext is shown
// exactly once at creation/rotation.

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sandman/client"
)

const IdentitySchemaVersion = client.IdentitySchemaVersion

func newAccessCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "access", Short: "inspect principals and manage scoped role bindings"}
	cmd.AddCommand(newAccessWhoAmICmd(), newAccessListCmd(), newAccessGrantCmd(), newAccessRevokeCmd())
	return cmd
}

func newAccessWhoAmICmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "whoami",
		Short:         "show the authenticated principal and effective roles",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				who, err := cliClient().WhoAmI()
				if err != nil {
					return fmt.Errorf("access whoami: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, who)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "principal: %s (%s, %s)\n", who.PrincipalID, who.Kind, who.AuthMethod)
				fmt.Fprintf(cmd.OutOrStdout(), "auth mode: %s\n", who.AuthMode)
				if len(who.Roles) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "roles: none")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ROLE\tSCOPE\tEXPIRES")
				for _, r := range who.Roles {
					scope := "-"
					if r.Instance {
						scope = "instance"
					} else if r.Scope.Workspace != "" {
						scope = r.Scope.Workspace
						if r.Scope.Environment != "" {
							scope += "/" + r.Scope.Environment
						}
						if r.Scope.Project != "" {
							scope += "/" + r.Scope.Project
						}
					}
					exp := r.ExpiresAt
					if exp == "" {
						exp = "-"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Role, scope, exp)
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON whoami document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newAccessListCmd() *cobra.Command {
	var asJSON bool
	var workspace string
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list instance or workspace role bindings",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if workspace != "" {
					access, err := cliClient().GetWorkspaceAccess(workspace)
					if err != nil {
						return fmt.Errorf("access list: %w", err)
					}
					if asJSON {
						return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, access)
					}
					tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
					fmt.Fprintln(tw, "ID\tPRINCIPAL\tROLE\tSCOPE\tEXPIRES")
					for _, b := range access.Bindings {
						fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", b.ID, b.PrincipalID, b.Role, formatScope(b.Scope), dashEmpty(b.ExpiresAt))
					}
					_ = tw.Flush()
					return nil
				}
				access, err := cliClient().GetInstanceAccess()
				if err != nil {
					return fmt.Errorf("access list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, access)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tPRINCIPAL\tROLE\tEXPIRES")
				for _, b := range access.Bindings {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", b.ID, b.PrincipalID, b.Role, dashEmpty(b.ExpiresAt))
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&workspace, "workspace", "", "list bindings for one workspace")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON access document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func formatScope(scope client.AccessScope) string {
	if scope.Workspace == "" {
		return "instance"
	}
	out := scope.Workspace
	if scope.Environment != "" {
		out += "/" + scope.Environment
	}
	if scope.Project != "" {
		out += "/" + scope.Project
	}
	return out
}

func dashEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newAccessGrantCmd() *cobra.Command {
	var (
		asJSON      bool
		principal   string
		role        string
		workspace   string
		environment string
		project     string
		expiresAt   string
	)
	cmd := &cobra.Command{
		Use:           "grant",
		Short:         "grant a scoped role binding",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(principal) == "" || strings.TrimSpace(role) == "" {
					return fmt.Errorf("access grant: --principal and --role are required")
				}
				if workspace == "" {
					if environment != "" || project != "" {
						return fmt.Errorf("access grant: --environment and --project require --workspace")
					}
					b, err := cliClient().AddInstanceBinding(client.InstanceAccessGrant{
						PrincipalID: principal,
						Role:        role,
						ExpiresAt:   expiresAt,
					})
					if err != nil {
						return fmt.Errorf("access grant: %w", err)
					}
					if asJSON {
						return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, b)
					}
					fmt.Fprintf(cmd.OutOrStdout(), "granted %s on instance to %s (binding %s)\n", b.Role, b.PrincipalID, b.ID)
					return nil
				}
				current, err := cliClient().GetWorkspaceAccess(workspace)
				if err != nil {
					return fmt.Errorf("access grant: %w", err)
				}
				binding := client.AccessBinding{
					PrincipalID: principal,
					Role:        role,
					Scope:       client.AccessScope{Workspace: workspace, Environment: environment, Project: project},
					ExpiresAt:   expiresAt,
				}
				bindings := append(append([]client.AccessBinding(nil), current.Bindings...), binding)
				version := current.Version
				updated, err := cliClient().PutWorkspaceAccess(workspace, client.WorkspaceAccessUpdate{
					ExpectedVersion: &version,
					Bindings:        bindings,
				})
				if err != nil {
					return fmt.Errorf("access grant: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, updated)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "granted %s on %s to %s (workspace access version %d)\n", role, formatScope(binding.Scope), principal, updated.Version)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&principal, "principal", "", "principal id to grant")
	cmd.Flags().StringVar(&role, "role", "", "role to grant (owner, admin, editor, operator, viewer, instance-admin, instance-auditor)")
	cmd.Flags().StringVar(&workspace, "workspace", "", "workspace scope (omit for an instance binding)")
	cmd.Flags().StringVar(&environment, "environment", "", "optional environment scope")
	cmd.Flags().StringVar(&project, "project", "", "optional project scope")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "optional RFC3339 expiry")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON binding result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newAccessRevokeCmd() *cobra.Command {
	var (
		asJSON    bool
		id        string
		workspace string
	)
	cmd := &cobra.Command{
		Use:           "revoke",
		Short:         "revoke a role binding by id",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(id) == "" {
					return fmt.Errorf("access revoke: --id is required")
				}
				if workspace == "" {
					if err := cliClient().DeleteInstanceBinding(id); err != nil {
						return fmt.Errorf("access revoke: %w", err)
					}
				} else {
					current, err := cliClient().GetWorkspaceAccess(workspace)
					if err != nil {
						return fmt.Errorf("access revoke: %w", err)
					}
					kept := make([]client.AccessBinding, 0, len(current.Bindings))
					found := false
					for _, b := range current.Bindings {
						if b.ID == id {
							found = true
							continue
						}
						kept = append(kept, b)
					}
					if !found {
						return fmt.Errorf("access revoke: binding %q not found in workspace %q", id, workspace)
					}
					version := current.Version
					if _, err := cliClient().PutWorkspaceAccess(workspace, client.WorkspaceAccessUpdate{
						ExpectedVersion: &version,
						Bindings:        kept,
					}); err != nil {
						return fmt.Errorf("access revoke: %w", err)
					}
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"revoked": id})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "revoked binding %s\n", id)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "binding id to revoke")
	cmd.Flags().StringVar(&workspace, "workspace", "", "workspace the binding belongs to (omit for instance bindings)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newUserCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "user", Short: "manage local operator principals"}
	var createJSON bool
	var displayName, description, passwordEnv, passwordFile, ownerWorkspace string
	create := &cobra.Command{
		Use:           "create <name>",
		Short:         "create a local operator principal with a password",
		Args:          jsonArgs(&createJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, createJSON, func() error {
				password, err := passwordFromSource(passwordEnv, passwordFile)
				if err != nil {
					return fmt.Errorf("user create: %w", err)
				}
				p, err := cliClient().CreatePrincipal(client.CreatePrincipalRequest{
					Kind:           client.PrincipalKindOperator,
					Name:           args[0],
					DisplayName:    displayName,
					Description:    description,
					Password:       password,
					OwnerWorkspace: ownerWorkspace,
				})
				if err != nil {
					return fmt.Errorf("user create: %w", err)
				}
				if createJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "created operator %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	create.Flags().StringVar(&displayName, "display-name", "", "display name")
	create.Flags().StringVar(&description, "description", "", "description")
	create.Flags().StringVar(&passwordEnv, "password-env", "", "environment variable holding the password")
	create.Flags().StringVar(&passwordFile, "password-file", "", "file holding the password")
	create.Flags().StringVar(&ownerWorkspace, "owner-workspace", "", "unsupported for operators; must be empty")
	create.Flags().BoolVar(&createJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(create, &createJSON)

	var rotateJSON bool
	var rotateEnv, rotateFile string
	rotate := &cobra.Command{
		Use:           "password <id>",
		Short:         "rotate a local operator password and revoke its sessions",
		Args:          jsonArgs(&rotateJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, rotateJSON, func() error {
				password, err := passwordFromSource(rotateEnv, rotateFile)
				if err != nil {
					return fmt.Errorf("user password: %w", err)
				}
				if err := cliClient().RotatePassword(args[0], password); err != nil {
					return fmt.Errorf("user password: %w", err)
				}
				if rotateJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true, "principalId": args[0]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "rotated password for %s\n", args[0])
				return nil
			})
		},
	}
	rotate.Flags().StringVar(&rotateEnv, "password-env", "", "environment variable holding the new password")
	rotate.Flags().StringVar(&rotateFile, "password-file", "", "file holding the new password")
	rotate.Flags().BoolVar(&rotateJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(rotate, &rotateJSON)

	var disableJSON bool
	disable := &cobra.Command{
		Use:           "disable <id>",
		Short:         "disable a principal and revoke its sessions and tokens",
		Args:          jsonArgs(&disableJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, disableJSON, func() error {
				p, err := cliClient().DisablePrincipal(args[0])
				if err != nil {
					return fmt.Errorf("user disable: %w", err)
				}
				if disableJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "disabled principal %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	disable.Flags().BoolVar(&disableJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(disable, &disableJSON)

	var enableJSON bool
	enable := &cobra.Command{
		Use:           "enable <id>",
		Short:         "enable a disabled principal",
		Args:          jsonArgs(&enableJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, enableJSON, func() error {
				p, err := cliClient().EnablePrincipal(args[0])
				if err != nil {
					return fmt.Errorf("user enable: %w", err)
				}
				if enableJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "enabled principal %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	enable.Flags().BoolVar(&enableJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(enable, &enableJSON)

	var listJSON bool
	list := &cobra.Command{
		Use:           "list",
		Short:         "list principals visible to the caller",
		Args:          jsonArgs(&listJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, listJSON, func() error {
				out, err := cliClient().ListPrincipals()
				if err != nil {
					return fmt.Errorf("user list: %w", err)
				}
				if listJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tKIND\tNAME\tSTATUS")
				for _, p := range out.Principals {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.ID, p.Kind, p.Name, p.Status)
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit the stable JSON principal list")
	productFlagErrors(list, &listJSON)

	var suspendJSON bool
	var suspendReason string
	suspend := &cobra.Command{
		Use:           "suspend <id>",
		Short:         "suspend a principal, revoking its sessions and tokens",
		Args:          jsonArgs(&suspendJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, suspendJSON, func() error {
				p, err := cliClient().SuspendPrincipal(args[0], client.PrincipalLifecycleRequest{Reason: suspendReason})
				if err != nil {
					return fmt.Errorf("user suspend: %w", err)
				}
				if suspendJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "suspended principal %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	suspend.Flags().StringVar(&suspendReason, "reason", "", "bounded suspension reason marker")
	suspend.Flags().BoolVar(&suspendJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(suspend, &suspendJSON)

	var restoreJSON bool
	restore := &cobra.Command{
		Use:           "restore <id>",
		Short:         "restore a suspended (or explicitly deleted) principal",
		Args:          jsonArgs(&restoreJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, restoreJSON, func() error {
				p, err := cliClient().RestorePrincipal(args[0])
				if err != nil {
					return fmt.Errorf("user restore: %w", err)
				}
				if restoreJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "restored principal %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	restore.Flags().BoolVar(&restoreJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(restore, &restoreJSON)

	var deleteJSON bool
	deleteCmd := &cobra.Command{
		Use:           "delete <id>",
		Short:         "tombstone-delete a principal, remove bindings, and revoke credentials",
		Args:          jsonArgs(&deleteJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, deleteJSON, func() error {
				p, err := cliClient().DeletePrincipal(args[0])
				if err != nil {
					return fmt.Errorf("user delete: %w", err)
				}
				if deleteJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "deleted principal %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	deleteCmd.Flags().BoolVar(&deleteJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(deleteCmd, &deleteJSON)

	var identitiesJSON bool
	identities := &cobra.Command{
		Use:           "identities <id>",
		Short:         "list verified OIDC identity links for a principal",
		Args:          jsonArgs(&identitiesJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, identitiesJSON, func() error {
				out, err := cliClient().ListPrincipalIdentities(args[0])
				if err != nil {
					return fmt.Errorf("user identities: %w", err)
				}
				if identitiesJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tPROVIDER\tSUBJECT\tTOMBSTONED")
				for _, l := range out.Links {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", l.ID, l.ProviderID, l.Subject, dashEmpty(l.TombstonedAt))
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	identities.Flags().BoolVar(&identitiesJSON, "json", false, "emit the stable JSON identity-link list")
	productFlagErrors(identities, &identitiesJSON)

	var unlinkJSON bool
	unlink := &cobra.Command{
		Use:           "unlink <id> <link-id>",
		Short:         "unlink and tombstone a verified OIDC identity link",
		Args:          jsonArgs(&unlinkJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, unlinkJSON, func() error {
				if err := cliClient().UnlinkPrincipalIdentity(args[0], args[1]); err != nil {
					return fmt.Errorf("user unlink: %w", err)
				}
				if unlinkJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true, "linkId": args[1]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "unlinked identity %s from %s\n", args[1], args[0])
				return nil
			})
		},
	}
	unlink.Flags().BoolVar(&unlinkJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(unlink, &unlinkJSON)

	cmd.AddCommand(create, rotate, disable, enable, suspend, restore, deleteCmd, identities, unlink, list)
	return cmd
}

func passwordFromSource(envName, file string) (string, error) {
	switch {
	case envName != "" && file != "":
		return "", errors.New("set only one of --password-env and --password-file")
	case envName != "":
		v := os.Getenv(envName)
		if v == "" {
			return "", fmt.Errorf("environment variable %s is empty or unset", envName)
		}
		return v, nil
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read password file: %w", err)
		}
		v := strings.TrimRight(string(raw), "\r\n")
		if v == "" {
			return "", errors.New("password file is empty")
		}
		return v, nil
	default:
		return "", errors.New("a password source is required (--password-env or --password-file)")
	}
}

func newServiceAccountCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "service-account", Short: "manage service account principals"}
	var createJSON bool
	var displayName, description, ownerWorkspace string
	create := &cobra.Command{
		Use:           "create <name>",
		Short:         "create a service account principal",
		Args:          jsonArgs(&createJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, createJSON, func() error {
				p, err := cliClient().CreateServiceAccount(client.CreatePrincipalRequest{
					Name:           args[0],
					DisplayName:    displayName,
					Description:    description,
					OwnerWorkspace: ownerWorkspace,
				})
				if err != nil {
					return fmt.Errorf("service-account create: %w", err)
				}
				if createJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "created service account %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	create.Flags().StringVar(&displayName, "display-name", "", "display name")
	create.Flags().StringVar(&description, "description", "", "description")
	create.Flags().StringVar(&ownerWorkspace, "owner-workspace", "", "workspace that owns the service account (omit for instance scope)")
	create.Flags().BoolVar(&createJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(create, &createJSON)

	var listJSON bool
	list := &cobra.Command{
		Use:           "list",
		Short:         "list service accounts",
		Args:          jsonArgs(&listJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, listJSON, func() error {
				out, err := cliClient().ListServiceAccounts()
				if err != nil {
					return fmt.Errorf("service-account list: %w", err)
				}
				if listJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tOWNER")
				for _, p := range out.Principals {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.ID, p.Name, p.Status, dashEmpty(p.OwnerWorkspace))
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit the stable JSON service account list")
	productFlagErrors(list, &listJSON)

	var showJSON bool
	show := &cobra.Command{
		Use:           "show <id>",
		Short:         "show one service account (metadata only)",
		Args:          jsonArgs(&showJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, showJSON, func() error {
				p, err := cliClient().GetServiceAccount(args[0])
				if err != nil {
					return fmt.Errorf("service-account show: %w", err)
				}
				if showJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s (%s)\n  status: %s\n  owner: %s\n", p.ID, p.Name, p.Status, dashEmpty(p.OwnerWorkspace))
				return nil
			})
		},
	}
	show.Flags().BoolVar(&showJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(show, &showJSON)

	var disableJSON bool
	disable := &cobra.Command{
		Use:           "disable <id>",
		Short:         "disable a service account and revoke all its tokens",
		Args:          jsonArgs(&disableJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, disableJSON, func() error {
				p, err := cliClient().DisableServiceAccount(args[0])
				if err != nil {
					return fmt.Errorf("service-account disable: %w", err)
				}
				if disableJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "disabled service account %s (%s)\n", p.Name, p.ID)
				return nil
			})
		},
	}
	disable.Flags().BoolVar(&disableJSON, "json", false, "emit the stable JSON principal")
	productFlagErrors(disable, &disableJSON)

	cmd.AddCommand(create, list, show, disable)
	return cmd
}

func tokenNarrowingFromFlags(role, workspace, environment, project string) *client.TokenNarrowing {
	if strings.TrimSpace(role) == "" && strings.TrimSpace(workspace) == "" &&
		strings.TrimSpace(environment) == "" && strings.TrimSpace(project) == "" {
		return nil
	}
	if strings.TrimSpace(role) == "" {
		return nil
	}
	return &client.TokenNarrowing{Bindings: []client.TokenBinding{{
		Role:  role,
		Scope: client.AccessScope{Workspace: workspace, Environment: environment, Project: project},
	}}}
}

func newTokenCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "token", Short: "manage service account API tokens"}
	var (
		createJSON     bool
		label          string
		description    string
		expiresAt      string
		overlapSeconds int
		role           string
		workspace      string
		environment    string
		project        string
	)
	create := &cobra.Command{
		Use:           "create <service-account-id>",
		Short:         "create a service token (plaintext returned once)",
		Args:          jsonArgs(&createJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, createJSON, func() error {
				res, err := cliClient().CreateServiceToken(args[0], client.ServiceTokenRequest{
					Label:       label,
					Description: description,
					ExpiresAt:   expiresAt,
					Narrowing:   tokenNarrowingFromFlags(role, workspace, environment, project),
				})
				if err != nil {
					return fmt.Errorf("token create: %w", err)
				}
				if createJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "created token %s (prefix %s)\n", res.ID, res.Prefix)
				fmt.Fprintf(cmd.OutOrStdout(), "token: %s\n", res.Token)
				fmt.Fprintln(cmd.OutOrStdout(), "store it now: the plaintext is shown once and is never returned again")
				return nil
			})
		},
	}
	create.Flags().StringVar(&label, "label", "", "token label")
	create.Flags().StringVar(&description, "description", "", "token description")
	create.Flags().StringVar(&expiresAt, "expires-at", "", "optional RFC3339 expiry")
	create.Flags().StringVar(&role, "role", "", "optional narrowing role")
	create.Flags().StringVar(&workspace, "workspace", "", "optional narrowing workspace")
	create.Flags().StringVar(&environment, "environment", "", "optional narrowing environment")
	create.Flags().StringVar(&project, "project", "", "optional narrowing project")
	create.Flags().BoolVar(&createJSON, "json", false, "emit the stable JSON token creation result (contains plaintext once)")
	productFlagErrors(create, &createJSON)

	var listJSON bool
	list := &cobra.Command{
		Use:           "list <service-account-id>",
		Short:         "list service token metadata (no secrets or hashes)",
		Args:          jsonArgs(&listJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, listJSON, func() error {
				out, err := cliClient().ListServiceTokens(args[0])
				if err != nil {
					return fmt.Errorf("token list: %w", err)
				}
				if listJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tPREFIX\tLABEL\tCREATED\tEXPIRES\tREVOKED")
				for _, t := range out.Tokens {
					fmt.Fprintf(tw, "%s\t%s…\t%s\t%s\t%s\t%s\n", t.ID, t.Prefix,
						dashEmpty(t.Label), dashEmpty(t.CreatedAt), dashEmpty(t.ExpiresAt), dashEmpty(t.RevokedAt))
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit the stable JSON token list")
	productFlagErrors(list, &listJSON)

	var revokeJSON bool
	revoke := &cobra.Command{
		Use:           "revoke <service-account-id> <token-id>",
		Short:         "revoke a service token immediately",
		Args:          jsonArgs(&revokeJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, revokeJSON, func() error {
				if err := cliClient().RevokeServiceToken(args[0], args[1]); err != nil {
					return fmt.Errorf("token revoke: %w", err)
				}
				if revokeJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true, "tokenId": args[1]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "revoked token %s\n", args[1])
				return nil
			})
		},
	}
	revoke.Flags().BoolVar(&revokeJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(revoke, &revokeJSON)

	var rotateJSON bool
	var rotateLabel, rotateExpires string
	rotate := &cobra.Command{
		Use:           "rotate <service-account-id> <token-id>",
		Short:         "rotate a service token (plaintext returned once; old token revoked unless overlap is set)",
		Args:          jsonArgs(&rotateJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, rotateJSON, func() error {
				res, err := cliClient().RotateServiceToken(args[0], args[1], client.ServiceTokenRequest{
					Label:          rotateLabel,
					ExpiresAt:      rotateExpires,
					OverlapSeconds: overlapSeconds,
				})
				if err != nil {
					return fmt.Errorf("token rotate: %w", err)
				}
				if rotateJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "rotated token %s -> %s (prefix %s)\n", res.ReplacedTokenID, res.ID, res.Prefix)
				fmt.Fprintf(cmd.OutOrStdout(), "token: %s\n", res.Token)
				return nil
			})
		},
	}
	rotate.Flags().StringVar(&rotateLabel, "label", "", "replacement token label (defaults to old label)")
	rotate.Flags().StringVar(&rotateExpires, "expires-at", "", "optional replacement expiry")
	rotate.Flags().IntVar(&overlapSeconds, "overlap-seconds", 0, "seconds the old token remains valid after rotation (0 revokes immediately)")
	rotate.Flags().BoolVar(&rotateJSON, "json", false, "emit the stable JSON token creation result (contains plaintext once)")
	productFlagErrors(rotate, &rotateJSON)

	cmd.AddCommand(create, list, revoke, rotate)
	return cmd
}

func newSessionCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "session", Short: "manage ephemeral local sessions"}
	var createJSON bool
	create := &cobra.Command{
		Use:           "create",
		Short:         "create an ephemeral local session for the authenticated principal",
		Args:          jsonArgs(&createJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, createJSON, func() error {
				sess, err := cliClient().CreateSession()
				if err != nil {
					return fmt.Errorf("session create: %w", err)
				}
				if createJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, sess)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "session: %s (expires %s)\n", sess.ID, sess.ExpiresAt)
				fmt.Fprintf(cmd.OutOrStdout(), "token: %s\n", sess.Token)
				return nil
			})
		},
	}
	create.Flags().BoolVar(&createJSON, "json", false, "emit the stable JSON session (contains plaintext once)")
	productFlagErrors(create, &createJSON)

	var deleteJSON bool
	del := &cobra.Command{
		Use:           "revoke <session-id>",
		Short:         "revoke a local session",
		Args:          jsonArgs(&deleteJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, deleteJSON, func() error {
				if err := cliClient().DeleteSession(args[0]); err != nil {
					return fmt.Errorf("session revoke: %w", err)
				}
				if deleteJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true, "sessionId": args[0]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "revoked session %s\n", args[0])
				return nil
			})
		},
	}
	del.Flags().BoolVar(&deleteJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(del, &deleteJSON)

	var listJSON bool
	list := &cobra.Command{
		Use:           "list",
		Short:         "list session metadata for the caller (instance admins may filter by principal)",
		Args:          jsonArgs(&listJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, listJSON, func() error {
				out, err := cliClient().ListSessions()
				if err != nil {
					return fmt.Errorf("session list: %w", err)
				}
				if listJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tPRINCIPAL\tAUTH\tCOOKIE\tEXPIRES\tCURRENT")
				for _, s := range out.Sessions {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%s\t%v\n", s.ID, s.PrincipalID, s.AuthMethod, s.Cookie, dashEmpty(s.ExpiresAt), s.Current)
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit the stable JSON session list")
	productFlagErrors(list, &listJSON)

	var rotateJSON bool
	rotate := &cobra.Command{
		Use:           "rotate <session-id>",
		Short:         "rotate a session secret (old credential is invalidated immediately)",
		Args:          jsonArgs(&rotateJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, rotateJSON, func() error {
				res, err := cliClient().RotateSession(args[0])
				if err != nil {
					return fmt.Errorf("session rotate: %w", err)
				}
				if rotateJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "rotated session %s (version %d)\n", res.ID, res.Version)
				if res.Token != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "token: %s\n", res.Token)
				}
				return nil
			})
		},
	}
	rotate.Flags().BoolVar(&rotateJSON, "json", false, "emit the stable JSON session rotation result (contains plaintext once for Bearer sessions)")
	productFlagErrors(rotate, &rotateJSON)

	var logoutJSON bool
	logout := &cobra.Command{
		Use:           "logout",
		Short:         "revoke all local sessions for the authenticated principal",
		Args:          jsonArgs(&logoutJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, logoutJSON, func() error {
				if err := cliClient().LogoutAll(); err != nil {
					return fmt.Errorf("session logout: %w", err)
				}
				if logoutJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true})
				}
				fmt.Fprintln(cmd.OutOrStdout(), "revoked all local sessions")
				return nil
			})
		},
	}
	logout.Flags().BoolVar(&logoutJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(logout, &logoutJSON)

	cmd.AddCommand(create, list, rotate, logout, del)
	return cmd
}
