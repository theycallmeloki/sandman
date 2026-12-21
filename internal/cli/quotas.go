package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newQuotasCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quotas",
		Short: "inspect and configure fleet/project/pipeline resource quotas",
	}
	cmd.AddCommand(newQuotasStatusCmd(), newQuotasSetCmd())
	return cmd
}

func newQuotasStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show quota config, active accounting, waiting jobs, and diagnostics",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().QuotaStatus()
				if err != nil {
					return fmt.Errorf("quotas status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderQuotaStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON quota status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newQuotasSetCmd() *cobra.Command {
	var (
		asJSON bool
		file   string
	)
	cmd := &cobra.Command{
		Use:           "set --file <config.json>",
		Short:         "validate and save quota configuration from a JSON file (or - for stdin)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return fmt.Errorf("quotas set: --file is required (use - for stdin)")
				}
				var raw []byte
				var err error
				if file == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(file)
				}
				if err != nil {
					return fmt.Errorf("quotas set: read config: %w", err)
				}
				dec := json.NewDecoder(strings.NewReader(string(raw)))
				dec.DisallowUnknownFields()
				var cfg client.QuotaConfig
				if err := dec.Decode(&cfg); err != nil {
					return fmt.Errorf("quotas set: decode config: %w", err)
				}
				st, err := cliClient().SetQuotas(cfg)
				if err != nil {
					return fmt.Errorf("quotas set: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderQuotaStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "quota config JSON file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON quota status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderQuotaStatus(w io.Writer, st client.QuotaStatus) {
	_, _ = fmt.Fprintf(w, "quotas (%s): enabled=%t defaultAdmission=%s\n",
		st.GeneratedAt, st.Enabled, st.DefaultAdmission)
	_, _ = fmt.Fprintf(w, "  fleet usage: cpuMillis=%d memoryBytes=%d diskBytes=%d concurrency=%d gpus=%d\n",
		st.FleetUsage.CPUMillis, st.FleetUsage.MemoryBytes, st.FleetUsage.DiskBytes,
		st.FleetUsage.Concurrency, st.FleetUsage.GPUs)
	for _, name := range sortedQuotaUsageKeys(st.ProjectUsage) {
		u := st.ProjectUsage[name]
		_, _ = fmt.Fprintf(w, "  project %s: cpuMillis=%d memoryBytes=%d diskBytes=%d concurrency=%d gpus=%d\n",
			name, u.CPUMillis, u.MemoryBytes, u.DiskBytes, u.Concurrency, u.GPUs)
	}
	for _, name := range sortedQuotaUsageKeys(st.PipelineUsage) {
		u := st.PipelineUsage[name]
		_, _ = fmt.Fprintf(w, "  pipeline %s: cpuMillis=%d memoryBytes=%d diskBytes=%d concurrency=%d gpus=%d\n",
			name, u.CPUMillis, u.MemoryBytes, u.DiskBytes, u.Concurrency, u.GPUs)
	}
	for _, name := range sortedQuotaUsageKeys(st.WorkspaceUsage) {
		u := st.WorkspaceUsage[name]
		_, _ = fmt.Fprintf(w, "  workspace %s: cpuMillis=%d memoryBytes=%d diskBytes=%d concurrency=%d gpus=%d\n",
			name, u.CPUMillis, u.MemoryBytes, u.DiskBytes, u.Concurrency, u.GPUs)
	}
	for _, name := range sortedQuotaUsageKeys(st.EnvironmentUsage) {
		u := st.EnvironmentUsage[name]
		_, _ = fmt.Fprintf(w, "  environment %s: cpuMillis=%d memoryBytes=%d diskBytes=%d concurrency=%d gpus=%d\n",
			name, u.CPUMillis, u.MemoryBytes, u.DiskBytes, u.Concurrency, u.GPUs)
	}
	_, _ = fmt.Fprintf(w, "  active jobs: %d, waiting jobs: %d, diagnostics: %d\n",
		len(st.ActiveJobs), len(st.WaitingJobs), len(st.Diagnostics))
	for _, d := range st.Diagnostics {
		scope := d.Scope
		if d.Name != "" {
			scope += "/" + d.Name
		}
		_, _ = fmt.Fprintf(w, "  diag: %s %s limit=%d usage=%d requested=%d admission=%s\n",
			scope, d.Dimension, d.Limit, d.Usage, d.Requested, d.Admission)
	}
}

func sortedQuotaUsageKeys(m map[string]client.QuotaUsage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
