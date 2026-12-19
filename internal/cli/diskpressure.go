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

func newDiskPressureCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "disk-pressure",
		Short: "inspect, configure, and trigger safe disk-pressure reclaim",
	}
	cmd.AddCommand(newDiskPressureStatusCmd(), newDiskPressureSetCmd(), newDiskPressureReclaimCmd())
	return cmd
}

func newDiskPressureStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show disk-pressure state, thresholds, storage, alerts, and reclaim history",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().DiskPressureConfig()
				if err != nil {
					return fmt.Errorf("disk-pressure status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderDiskPressure(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON disk-pressure status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newDiskPressureSetCmd() *cobra.Command {
	var (
		asJSON bool
		file   string
	)
	cmd := &cobra.Command{
		Use:           "set --file <config.json>",
		Short:         "validate and save disk-pressure thresholds/reclaim config from JSON (or - for stdin)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return fmt.Errorf("disk-pressure set: --file is required (use - for stdin)")
				}
				var raw []byte
				var err error
				if file == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(file)
				}
				if err != nil {
					return fmt.Errorf("disk-pressure set: read config: %w", err)
				}
				dec := json.NewDecoder(strings.NewReader(string(raw)))
				dec.DisallowUnknownFields()
				var cfg client.DiskPressureConfig
				if err := dec.Decode(&cfg); err != nil {
					return fmt.Errorf("disk-pressure set: decode config: %w", err)
				}
				st, err := cliClient().SetDiskPressureConfig(cfg)
				if err != nil {
					return fmt.Errorf("disk-pressure set: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderDiskPressure(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "disk-pressure config JSON file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON disk-pressure status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newDiskPressureReclaimCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "reclaim",
		Short:         "trigger safe retention/GC reclaim and show resulting disk-pressure status",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ReclaimDiskPressure()
				if err != nil {
					return fmt.Errorf("disk-pressure reclaim: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderDiskPressure(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON disk-pressure status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderDiskPressure(w io.Writer, st client.DiskPressureStatus) {
	_, _ = fmt.Fprintf(w, "disk pressure (%s): enabled=%t state=%s pausedAdmissions=%t\n",
		st.GeneratedAt, st.Enabled, st.State, st.PausedAdmissions)
	_, _ = fmt.Fprintf(w, "  config: warning=%.0f%% critical=%.0f%% resume=%.0f%% minFreeBytes=%d reclaimMode=%s reclaimInterval=%s\n",
		st.Config.WarningPercent, st.Config.CriticalPercent, st.Config.ResumePercent,
		st.Config.MinFreeBytes, st.Config.ReclaimMode, st.Config.ReclaimInterval)
	if st.Storage.Known {
		_, _ = fmt.Fprintf(w, "  storage: used=%.1f%% free=%d total=%d\n",
			st.Storage.UsedPercent, st.Storage.FreeBytes, st.Storage.TotalBytes)
	} else {
		_, _ = fmt.Fprintf(w, "  storage: unknown\n")
	}
	if st.Reason != "" {
		_, _ = fmt.Fprintf(w, "  reason: %s\n", st.Reason)
	}
	_, _ = fmt.Fprintf(w, "  reclaim: count=%d failures=%d\n", st.ReclaimCount, st.ReclaimFailures)
	if st.LastReclaim != nil {
		_, _ = fmt.Fprintf(w, "  last reclaim: at=%s trigger=%s applied=%t removed=%d reclaimedBytes=%d error=%s\n",
			st.LastReclaim.At, st.LastReclaim.Trigger, st.LastReclaim.Applied,
			st.LastReclaim.TotalRemoved, st.LastReclaim.ReclaimedBytes, st.LastReclaim.Error)
	}
	for _, a := range st.Alerts {
		_, _ = fmt.Fprintf(w, "  alert %s: status=%s severity=%s reason=%s\n",
			a.Code, a.Status, a.Severity, a.Reason)
	}
}
