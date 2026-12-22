package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newObjectStoreCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "object-store",
		Short: "inspect, configure, migrate, verify, and roll back the opt-in shared object-store mirror",
	}
	cmd.AddCommand(
		newObjectStoreStatusCmd(),
		newObjectStoreConfigCmd(),
		newObjectStoreSetCmd(),
		newObjectStoreMigrateCmd(),
		newObjectStoreVerifyCmd(),
		newObjectStoreRollbackCmd(),
	)
	return cmd
}

func newObjectStoreStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show effective object-store config and resumable migration journal status",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ObjectStoreStatus()
				if err != nil {
					return fmt.Errorf("object-store status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ObjectStoreSchemaVersion, st)
				}
				renderObjectStoreStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON object-store status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newObjectStoreConfigCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "config",
		Short:         "show the effective object-store configuration",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ObjectStoreConfig()
				if err != nil {
					return fmt.Errorf("object-store config: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ObjectStoreSchemaVersion, st)
				}
				renderObjectStoreStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON object-store configuration document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newObjectStoreSetCmd() *cobra.Command {
	var (
		asJSON bool
		file   string
	)
	cmd := &cobra.Command{
		Use:           "set --file <config.json>",
		Short:         "validate and save the opt-in object-store config from JSON (or - for stdin)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return fmt.Errorf("object-store set: --file is required (use - for stdin)")
				}
				var raw []byte
				var err error
				if file == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(file)
				}
				if err != nil {
					return fmt.Errorf("object-store set: read config: %w", err)
				}
				dec := json.NewDecoder(strings.NewReader(string(raw)))
				dec.DisallowUnknownFields()
				var cfg client.ObjectStoreConfig
				if err := dec.Decode(&cfg); err != nil {
					return fmt.Errorf("object-store set: decode config: %w", err)
				}
				st, err := cliClient().SetObjectStoreConfig(cfg)
				if err != nil {
					return fmt.Errorf("object-store set: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ObjectStoreSchemaVersion, st)
				}
				renderObjectStoreStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "object-store config JSON file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON object-store status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newObjectStoreMigrateCmd() *cobra.Command {
	var (
		asJSON     bool
		maxObjects int
		repair     bool
	)
	cmd := &cobra.Command{
		Use:           "migrate",
		Short:         "copy/resume existing local CAS objects into the configured shared mirror",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if maxObjects < 0 {
					return fmt.Errorf("object-store migrate: --max-objects must be non-negative")
				}
				res, err := cliClient().MigrateObjectStore(client.ObjectStoreMigrateRequest{MaxObjects: maxObjects, Repair: repair})
				if err != nil {
					return fmt.Errorf("object-store migrate: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ObjectStoreSchemaVersion, res)
				}
				renderObjectStoreMigrate(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().IntVar(&maxObjects, "max-objects", 0, "maximum local objects to process this invocation (0 = all remaining)")
	cmd.Flags().BoolVar(&repair, "repair", false, "explicitly replace corrupt derived mirror objects from verified local CAS")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON migration result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newObjectStoreVerifyCmd() *cobra.Command {
	var (
		asJSON      bool
		after       string
		maxObjects  int
		checkExtras bool
	)
	cmd := &cobra.Command{
		Use:           "verify",
		Short:         "verify mirror objects against authoritative local CAS digests and exact sizes",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if maxObjects < 0 {
					return fmt.Errorf("object-store verify: --max-objects must be non-negative")
				}
				res, err := cliClient().VerifyObjectStore(client.ObjectStoreVerifyRequest{
					After:       after,
					MaxObjects:  maxObjects,
					CheckExtras: checkExtras,
				})
				if err != nil {
					return fmt.Errorf("object-store verify: %w", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.ObjectStoreSchemaVersion, res); err != nil {
						return err
					}
				} else {
					renderObjectStoreVerify(cmd.OutOrStdout(), res)
				}
				if !res.OK() {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0,
						fmt.Errorf("object-store verify: checked=%d verified=%d missing=%d corrupt=%d extra=%d complete=%t",
							res.Checked, res.Verified, res.MissingCount, res.CorruptCount, res.ExtraCount, res.Complete), false)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&after, "after", "", "exclusive lowercase SHA-256 cursor for a bounded scan")
	cmd.Flags().IntVar(&maxObjects, "max-objects", 0, "maximum local objects to verify this invocation (0 = all)")
	cmd.Flags().BoolVar(&checkExtras, "check-extras", false, "also report derived mirror keys absent from local CAS")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON verification result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newObjectStoreRollbackCmd() *cobra.Command {
	var (
		asJSON     bool
		prune      bool
		after      string
		maxObjects int
	)
	cmd := &cobra.Command{
		Use:           "rollback",
		Short:         "mark the derived mirror migration rolled back and optionally prune stale derived keys",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if maxObjects < 0 {
					return fmt.Errorf("object-store rollback: --max-objects must be non-negative")
				}
				res, err := cliClient().RollbackObjectStore(client.ObjectStoreRollbackRequest{
					Prune:      prune,
					After:      after,
					MaxObjects: maxObjects,
				})
				if err != nil {
					return fmt.Errorf("object-store rollback: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ObjectStoreSchemaVersion, res)
				}
				renderObjectStoreRollback(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&prune, "prune", false, "remove derived mirror keys absent from local CAS (local CAS is never modified)")
	cmd.Flags().StringVar(&after, "after", "", "exclusive lowercase SHA-256 cursor for bounded pruning")
	cmd.Flags().IntVar(&maxObjects, "max-objects", 0, "maximum mirror keys to inspect while pruning (0 = all)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON rollback result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderObjectStoreStatus(w io.Writer, st client.ObjectStoreStatus) {
	_, _ = fmt.Fprintf(w, "object store: enabled=%t configured=%t backend=%s root=%s\n",
		st.Enabled, st.Configured, st.Config.Backend, st.Config.Root)
	if st.JournalError != "" {
		_, _ = fmt.Fprintf(w, "  journal error: %s\n", st.JournalError)
		return
	}
	if st.Journal == nil {
		_, _ = fmt.Fprintln(w, "  migration: none")
		return
	}
	j := st.Journal
	_, _ = fmt.Fprintf(w, "  migration: state=%s cursor=%s scanned=%d copied=%d skipped=%d verified=%d failed=%d lastError=%s\n",
		j.State, j.Cursor, j.Scanned, j.Copied, j.Skipped, j.Verified, j.Failed, j.LastError)
}

func renderObjectStoreMigrate(w io.Writer, res client.ObjectStoreMigrateResult) {
	j := res.Journal
	_, _ = fmt.Fprintf(w, "object-store migrate: state=%s done=%t cursor=%s scanned=%d copied=%d skipped=%d verified=%d failed=%d lastError=%s\n",
		j.State, res.Done, j.Cursor, j.Scanned, j.Copied, j.Skipped, j.Verified, j.Failed, j.LastError)
}

func renderObjectStoreVerify(w io.Writer, res client.ObjectStoreVerifyResult) {
	_, _ = fmt.Fprintf(w, "object-store verify: ok=%t complete=%t checked=%d verified=%d missing=%d corrupt=%d extra=%d\n",
		res.OK(), res.Complete, res.Checked, res.Verified, res.MissingCount, res.CorruptCount, res.ExtraCount)
}

func renderObjectStoreRollback(w io.Writer, res client.ObjectStoreRollbackResult) {
	_, _ = fmt.Fprintf(w, "object-store rollback: state=%s pruneScanned=%d pruneRemoved=%d pruneComplete=%t\n",
		res.Journal.State, res.Prune.Scanned, res.Prune.Removed, res.Prune.Complete)
}
