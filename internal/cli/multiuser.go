package cli

// CLI verbs for one-time invitations and non-secret OIDC provider
// configuration (ADR 0016 bounded slice). Invite secrets and passwords are
// read from env/file/stdin-like sources; plaintext secrets are printed once
// on creation and never accepted as literal flags.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sandman/client"
)

func secretFromSource(envName, file string) (string, error) {
	switch {
	case envName != "" && file != "":
		return "", errors.New("set only one of --secret-env and --secret-file")
	case envName != "":
		v := os.Getenv(envName)
		if v == "" {
			return "", fmt.Errorf("environment variable %s is empty or unset", envName)
		}
		return v, nil
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read secret file: %w", err)
		}
		v := strings.TrimRight(string(raw), "\r\n")
		if v == "" {
			return "", errors.New("secret file is empty")
		}
		return v, nil
	default:
		return "", errors.New("a secret source is required (--secret-env or --secret-file)")
	}
}

func newInviteCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "invite", Short: "manage one-time invitations"}
	var (
		createJSON bool
		targetKind string
		username   string
		providerID string
		issuer     string
		subject    string
		expiresAt  string
	)
	create := &cobra.Command{
		Use:           "create",
		Short:         "create a one-time invite (secret returned once)",
		Args:          jsonArgs(&createJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, createJSON, func() error {
				res, err := cliClient().CreateInvite(client.InviteCreateRequest{
					TargetKind:     targetKind,
					TargetUsername: username,
					ProviderID:     providerID,
					Issuer:         issuer,
					Subject:        subject,
					ExpiresAt:      expiresAt,
				})
				if err != nil {
					return fmt.Errorf("invite create: %w", err)
				}
				if createJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "created invite %s (%s, expires %s)\n", res.ID, res.TargetKind, res.ExpiresAt)
				fmt.Fprintf(cmd.OutOrStdout(), "secret: %s\n", res.Secret)
				fmt.Fprintln(cmd.OutOrStdout(), "deliver it out of band: the plaintext is shown once and is never returned again")
				return nil
			})
		},
	}
	create.Flags().StringVar(&targetKind, "target-kind", client.InviteTargetLocal, "invite target kind (local or oidc)")
	create.Flags().StringVar(&username, "username", "", "local username to create on redemption")
	create.Flags().StringVar(&providerID, "provider", "", "OIDC provider id (oidc invites)")
	create.Flags().StringVar(&issuer, "issuer", "", "expected OIDC issuer (defaults to provider issuer)")
	create.Flags().StringVar(&subject, "subject", "", "expected OIDC subject (oidc invites)")
	create.Flags().StringVar(&expiresAt, "expires-at", "", "optional RFC3339 expiry (max 7 days)")
	create.Flags().BoolVar(&createJSON, "json", false, "emit the stable JSON invite result (contains plaintext once)")
	productFlagErrors(create, &createJSON)

	var listJSON bool
	list := &cobra.Command{
		Use:           "list",
		Short:         "list invite metadata (no secrets or hashes)",
		Args:          jsonArgs(&listJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, listJSON, func() error {
				out, err := cliClient().ListInvites()
				if err != nil {
					return fmt.Errorf("invite list: %w", err)
				}
				if listJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tKIND\tTARGET\tEXPIRES\tREVOKED\tREDEEMED")
				for _, inv := range out.Invites {
					target := inv.TargetUsername
					if inv.TargetKind == client.InviteTargetOIDC {
						target = inv.ProviderID + ":" + inv.Subject
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", inv.ID, inv.TargetKind, target,
						dashEmpty(inv.ExpiresAt), dashEmpty(inv.RevokedAt), dashEmpty(inv.RedeemedAt))
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit the stable JSON invite list")
	productFlagErrors(list, &listJSON)

	var revokeJSON bool
	revoke := &cobra.Command{
		Use:           "revoke <invite-id>",
		Short:         "revoke an invitation immediately",
		Args:          jsonArgs(&revokeJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, revokeJSON, func() error {
				if err := cliClient().RevokeInvite(args[0]); err != nil {
					return fmt.Errorf("invite revoke: %w", err)
				}
				if revokeJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true, "inviteId": args[0]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "revoked invite %s\n", args[0])
				return nil
			})
		},
	}
	revoke.Flags().BoolVar(&revokeJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(revoke, &revokeJSON)

	var (
		redeemJSON bool
		secretEnv  string
		secretFile string
		passEnv    string
		passFile   string
	)
	redeem := &cobra.Command{
		Use:           "redeem <invite-id>",
		Short:         "redeem a local invitation and set the new account password",
		Args:          jsonArgs(&redeemJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, redeemJSON, func() error {
				secret, err := secretFromSource(secretEnv, secretFile)
				if err != nil {
					return fmt.Errorf("invite redeem: %w", err)
				}
				password, err := passwordFromSource(passEnv, passFile)
				if err != nil {
					return fmt.Errorf("invite redeem: %w", err)
				}
				res, err := cliClient().RedeemInvite(args[0], client.InviteRedeemRequest{Secret: secret, Password: password})
				if err != nil {
					return fmt.Errorf("invite redeem: %w", err)
				}
				if redeemJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "redeemed invite for principal %s (%s)\n", res.Principal.Name, res.Principal.ID)
				return nil
			})
		},
	}
	redeem.Flags().StringVar(&secretEnv, "secret-env", "", "environment variable holding the invite secret")
	redeem.Flags().StringVar(&secretFile, "secret-file", "", "file holding the invite secret")
	redeem.Flags().StringVar(&passEnv, "password-env", "", "environment variable holding the new password")
	redeem.Flags().StringVar(&passFile, "password-file", "", "file holding the new password")
	redeem.Flags().BoolVar(&redeemJSON, "json", false, "emit the stable JSON redemption result")
	productFlagErrors(redeem, &redeemJSON)

	cmd.AddCommand(create, list, revoke, redeem)
	return cmd
}

func readProviderFile(path string) (client.OIDCProvider, error) {
	var p client.OIDCProvider
	raw, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, err
	}
	return p, nil
}

func newProviderCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "provider", Short: "manage non-secret OIDC provider configuration"}
	var createJSON bool
	var createFile string
	create := &cobra.Command{
		Use:           "create",
		Short:         "create a provider from a JSON configuration file (secret-ref only)",
		Args:          jsonArgs(&createJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, createJSON, func() error {
				if createFile == "" {
					return fmt.Errorf("provider create: --file is required")
				}
				p, err := readProviderFile(createFile)
				if err != nil {
					return fmt.Errorf("provider create: %w", err)
				}
				out, err := cliClient().CreateOIDCProvider(p)
				if err != nil {
					return fmt.Errorf("provider create: %w", err)
				}
				if createJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "created provider %s (%s)\n", out.ID, out.IssuerURL)
				return nil
			})
		},
	}
	create.Flags().StringVar(&createFile, "file", "", "JSON provider configuration file (no client secret values)")
	create.Flags().BoolVar(&createJSON, "json", false, "emit the stable JSON provider")
	productFlagErrors(create, &createJSON)

	var updateJSON bool
	var updateFile string
	update := &cobra.Command{
		Use:           "update <id>",
		Short:         "replace provider configuration from a JSON file",
		Args:          jsonArgs(&updateJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, updateJSON, func() error {
				if updateFile == "" {
					return fmt.Errorf("provider update: --file is required")
				}
				p, err := readProviderFile(updateFile)
				if err != nil {
					return fmt.Errorf("provider update: %w", err)
				}
				out, err := cliClient().UpdateOIDCProvider(args[0], p)
				if err != nil {
					return fmt.Errorf("provider update: %w", err)
				}
				if updateJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "updated provider %s (enabled=%v)\n", out.ID, out.Enabled)
				return nil
			})
		},
	}
	update.Flags().StringVar(&updateFile, "file", "", "JSON provider configuration file (no client secret values)")
	update.Flags().BoolVar(&updateJSON, "json", false, "emit the stable JSON provider")
	productFlagErrors(update, &updateJSON)

	var listJSON bool
	list := &cobra.Command{
		Use:           "list",
		Short:         "list non-secret provider configuration",
		Args:          jsonArgs(&listJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, listJSON, func() error {
				out, err := cliClient().ListOIDCProviders()
				if err != nil {
					return fmt.Errorf("provider list: %w", err)
				}
				if listJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tNAME\tENABLED\tPROVISIONING\tISSUER")
				for _, p := range out.Providers {
					fmt.Fprintf(tw, "%s\t%s\t%v\t%s\t%s\n", p.ID, dashEmpty(p.Name), p.Enabled, p.ProvisioningMode, p.IssuerURL)
				}
				_ = tw.Flush()
				return nil
			})
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit the stable JSON provider list")
	productFlagErrors(list, &listJSON)

	var showJSON bool
	show := &cobra.Command{
		Use:           "show <id>",
		Short:         "show one provider (metadata only)",
		Args:          jsonArgs(&showJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, showJSON, func() error {
				p, err := cliClient().GetOIDCProvider(args[0])
				if err != nil {
					return fmt.Errorf("provider show: %w", err)
				}
				if showJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, p)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s (%s)\n  enabled: %v\n  provisioning: %s\n  issuer: %s\n  client id: %s\n",
					p.ID, p.Name, p.Enabled, p.ProvisioningMode, p.IssuerURL, p.ClientID)
				return nil
			})
		},
	}
	show.Flags().BoolVar(&showJSON, "json", false, "emit the stable JSON provider")
	productFlagErrors(show, &showJSON)

	toggle := func(enable bool) *cobra.Command {
		var asJSON bool
		use := "disable"
		short := "disable a provider and revoke its sessions"
		if enable {
			use = "enable"
			short = "enable a disabled provider"
		}
		c := &cobra.Command{
			Use:           use + " <id>",
			Short:         short,
			Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
			SilenceUsage:  true,
			SilenceErrors: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runProduct(cmd, asJSON, func() error {
					p, err := cliClient().GetOIDCProvider(args[0])
					if err != nil {
						return fmt.Errorf("provider %s: %w", use, err)
					}
					p.Enabled = enable
					out, err := cliClient().UpdateOIDCProvider(args[0], p)
					if err != nil {
						return fmt.Errorf("provider %s: %w", use, err)
					}
					if asJSON {
						return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, out)
					}
					fmt.Fprintf(cmd.OutOrStdout(), "provider %s enabled=%v\n", out.ID, out.Enabled)
					return nil
				})
			},
		}
		c.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON provider")
		productFlagErrors(c, &asJSON)
		return c
	}

	var deleteJSON bool
	del := &cobra.Command{
		Use:           "delete <id>",
		Short:         "delete a provider, revoke its sessions, and tombstone its links",
		Args:          jsonArgs(&deleteJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, deleteJSON, func() error {
				if err := cliClient().DeleteOIDCProvider(args[0]); err != nil {
					return fmt.Errorf("provider delete: %w", err)
				}
				if deleteJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), IdentitySchemaVersion, map[string]any{"ok": true, "providerId": args[0]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "deleted provider %s\n", args[0])
				return nil
			})
		},
	}
	del.Flags().BoolVar(&deleteJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(del, &deleteJSON)

	cmd.AddCommand(create, update, list, show, toggle(false), toggle(true), del)
	return cmd
}
