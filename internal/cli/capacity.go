package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newCapacityCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "capacity",
		Short: "capacity-planning reports, bounded history, configuration, and manual sampling",
	}
	cmd.AddCommand(newCapacityReportCmd(), newCapacityHistoryCmd(), newCapacityConfigCmd(), newCapacitySetCmd(), newCapacitySampleCmd())
	return cmd
}

func newCapacityReportCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "report",
		Short:         "generate the deterministic capacity-planning report",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				rep, err := cliClient().Capacity()
				if err != nil {
					return fmt.Errorf("capacity report: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), rep.SchemaVersion, rep)
				}
				renderCapacityReport(cmd.OutOrStdout(), rep)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON capacity report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newCapacityHistoryCmd() *cobra.Command {
	var asJSON bool
	var since, until, scope string
	var limit int
	cmd := &cobra.Command{
		Use:           "history",
		Short:         "query bounded stored capacity history samples",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if limit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("capacity history: --limit must be positive"), false)
				}
				resp, err := cliClient().CapacityHistory(client.CapacityHistoryQuery{
					Since: since, Until: until, Scope: scope, Limit: limit,
				})
				if err != nil {
					return fmt.Errorf("capacity history: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), resp.SchemaVersion, resp)
				}
				renderCapacityHistory(cmd.OutOrStdout(), resp)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "start time (RFC3339 or Go duration relative to now)")
	cmd.Flags().StringVar(&until, "until", "", "end time (RFC3339 or Go duration relative to now)")
	cmd.Flags().StringVar(&scope, "scope", "", "ownership scope filter (fleet, workspace/<name>, environment/<ws>/<env>, project/<name>, pipeline/<name>, host/<name>)")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum points (default 500, max 5000)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON history response")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newCapacityConfigCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "config",
		Short:         "show the effective capacity history/forecast/scheduling config",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				cfg, err := cliClient().CapacityConfig()
				if err != nil {
					return fmt.Errorf("capacity config: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), cfg.SchemaVersion, cfg)
				}
				renderCapacityConfig(cmd.OutOrStdout(), cfg)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON config")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newCapacitySetCmd() *cobra.Command {
	var asJSON bool
	var file string
	cmd := &cobra.Command{
		Use:           "set",
		Short:         "validate and atomically replace the full capacity config from a JSON file ('-' for stdin)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("capacity set: --file is required"), false)
				}
				var raw []byte
				var err error
				if file == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(file)
				}
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("capacity set: read %s: %w", file, err), false)
				}
				cfg, err := decodeStrictCapacityConfigCLI(raw)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0, fmt.Errorf("capacity set: %w", err), false)
				}
				saved, err := cliClient().SetCapacityConfig(cfg)
				if err != nil {
					return fmt.Errorf("capacity set: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), saved.SchemaVersion, saved)
				}
				renderCapacityConfig(cmd.OutOrStdout(), saved)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "path to a full capacity config JSON document ('-' reads stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the saved JSON config")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newCapacitySampleCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "sample",
		Short:         "capture one manual capacity history sample (requires history.enabled=true)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				res, err := cliClient().CapacitySample()
				if err != nil {
					return fmt.Errorf("capacity sample: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), res.SchemaVersion, res)
				}
				renderCapacitySampleResult(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stored sample metadata JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func decodeStrictCapacityConfigCLI(raw []byte) (client.CapacityConfig, error) {
	var cfg client.CapacityConfig
	if len(bytes.TrimSpace(raw)) == 0 {
		return cfg, fmt.Errorf("config document is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("invalid config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return cfg, fmt.Errorf("invalid config: unexpected trailing data")
	}
	return cfg, nil
}

func renderCapacityConfig(w io.Writer, cfg client.CapacityConfig) {
	_, _ = fmt.Fprintf(w, "capacity config (schemaVersion=%d)\n", cfg.SchemaVersion)
	_, _ = fmt.Fprintf(w, "  history: enabled=%t sampleInterval=%s maxAge=%s maxBytes=%d segmentBytes=%d maxScopes=%d maxHosts=%d\n",
		cfg.History.Enabled, cfg.History.SampleInterval, cfg.History.MaxAge, cfg.History.MaxBytes,
		cfg.History.SegmentBytes, cfg.History.MaxScopes, cfg.History.MaxHosts)
	_, _ = fmt.Fprintf(w, "  forecast: window=%s horizon=%s minSamples=%d\n",
		cfg.Forecast.Window, cfg.Forecast.Horizon, cfg.Forecast.MinSamples)
	_, _ = fmt.Fprintf(w, "  scheduling: policyVersion=%s predictionMode=%s\n",
		cfg.Scheduling.PolicyVersion, cfg.Scheduling.PredictionMode)
	if loc := cfg.Scheduling.Locality; loc != nil {
		_, _ = fmt.Fprintf(w, "  locality: enabled=%t mode=%s preferredZone=%s hostZones=%d\n",
			loc.Enabled, loc.Mode, loc.PreferredZone, len(loc.HostZones))
	} else {
		_, _ = fmt.Fprintf(w, "  locality: enabled=false mode=%s\n", client.CapacityLocalityAdvisory)
	}
}

func renderCapacitySampleResult(w io.Writer, res client.CapacitySampleResult) {
	_, _ = fmt.Fprintf(w, "capacity sample: collectedAt=%s trigger=%s measurement=%s sizeBytes=%d segment=%d truncated=%t\n",
		res.CollectedAt, res.Trigger, res.Measurement, res.SizeBytes, res.Segment, res.Truncated)
	for _, m := range res.Missing {
		_, _ = fmt.Fprintf(w, "  missing: %s\n", m)
	}
}

func renderCapacityHistory(w io.Writer, resp client.CapacityHistoryResponse) {
	_, _ = fmt.Fprintf(w, "capacity history (%s): points=%d limit=%d truncated=%t sampleInterval=%s\n",
		resp.GeneratedAt, len(resp.Points), resp.Limit, resp.Truncated, resp.SampleInterval)
	if resp.Since != "" || resp.Until != "" || resp.Scope != "" {
		_, _ = fmt.Fprintf(w, "  filter: since=%s until=%s scope=%s\n", resp.Since, resp.Until, resp.Scope)
	}
	for _, p := range resp.Points {
		storage := "unknown"
		if p.Storage.Known {
			storage = fmt.Sprintf("%.2f%%", float64(p.Storage.UsedPercentBasisPoints)/100)
		}
		queueAge := "unknown"
		if p.Queue.Known && p.Queue.OldestAgeKnown {
			queueAge = fmt.Sprintf("%ds", p.Queue.OldestAgeSeconds)
		}
		gpuRatio := "unknown"
		if p.GPU.Known && p.GPU.Total > 0 {
			gpuRatio = fmt.Sprintf("%.2f%%", float64(p.GPU.BusyRatioBasisPoints)/100)
		}
		_, _ = fmt.Fprintf(w, "  point %s trigger=%s measurement=%s storage=%s inodes=%t queueOldest=%s gpuBusy=%s workers=%d/%d drained=%d truncated=%t\n",
			p.CollectedAt, p.Trigger, p.Measurement, storage, p.Storage.InodesKnown, queueAge, gpuRatio,
			p.Workers.Live, p.Workers.Registered, p.Workers.Drained, p.Truncated)
		for _, sc := range p.Scopes {
			label := sc.Scope
			if sc.Name != "" {
				label += "/" + sc.Name
			}
			_, _ = fmt.Fprintf(w, "    scope %s: concurrency=%d/%d cpuMillis=%d/%d memoryBytes=%d/%d diskBytes=%d/%d gpus=%d/%d\n",
				label, sc.Usage.Concurrency, sc.Limits.Concurrency, sc.Usage.CPUMillis, sc.Limits.CPUMillis,
				sc.Usage.MemoryBytes, sc.Limits.MemoryBytes, sc.Usage.DiskBytes, sc.Limits.DiskBytes,
				sc.Usage.GPUs, sc.Limits.GPUs)
		}
		for _, h := range p.Hosts {
			_, _ = fmt.Fprintf(w, "    host %s: live=%t drained=%t health=%s gpus=%d/%d inFlight=%d\n",
				h.Name, h.Live, h.Drained, h.Health, h.GpuBusy, h.Gpus, h.InFlight)
		}
	}
	for _, gap := range resp.Gaps {
		_, _ = fmt.Fprintf(w, "  gap: after=%s before=%s gapSeconds=%.0f\n", gap.After, gap.Before, gap.GapSeconds)
	}
	for _, m := range resp.Missing {
		_, _ = fmt.Fprintf(w, "  missing: %s\n", m)
	}
}

func renderCapacityReport(w io.Writer, rep client.CapacityReport) {
	_, _ = fmt.Fprintf(w, "capacity report (%s): status=%s forecastPolicyVersion=%s projectedStatus=%s\n",
		rep.GeneratedAt, rep.Status, rep.ForecastPolicyVersion, rep.ProjectedStatus)
	_, _ = fmt.Fprintf(w, "  history: schemaVersion=%d configured=%t enabled=%t status=%s known=%t samples=%d totalSamples=%d window=%s interval=%s gaps=%d truncated=%t missing=%s\n",
		rep.History.SchemaVersion, rep.History.Configured, rep.History.Enabled, rep.History.Status,
		rep.History.Known, rep.History.Samples, rep.History.TotalSamples, rep.History.Window,
		rep.History.SampleInterval, rep.History.Gaps, rep.History.Truncated, explainList(rep.History.Missing))
	if rep.History.LastSampleAt != "" {
		_, _ = fmt.Fprintf(w, "    lastSampleAt=%s", rep.History.LastSampleAt)
		if rep.History.LastSampleAgeSeconds != nil {
			_, _ = fmt.Fprintf(w, " ageSeconds=%d", *rep.History.LastSampleAgeSeconds)
		}
		_, _ = fmt.Fprintln(w)
	}
	if rep.History.RetentionWarning != "" {
		_, _ = fmt.Fprintf(w, "    retentionWarning: %s\n", rep.History.RetentionWarning)
	}
	_, _ = fmt.Fprintf(w, "  usage: activeJobs=%d fleet(concurrency=%d cpuMillis=%d memoryBytes=%d diskBytes=%d gpus=%d)\n",
		rep.Usage.ActiveJobs, rep.Usage.Fleet.Concurrency, rep.Usage.Fleet.CPUMillis,
		rep.Usage.Fleet.MemoryBytes, rep.Usage.Fleet.DiskBytes, rep.Usage.Fleet.GPUs)
	_, _ = fmt.Fprintf(w, "  queue: known=%t queued=%d running=%d", rep.Queue.Known, rep.Queue.Queued, rep.Queue.Running)
	if rep.Queue.OldestAgeSeconds != nil {
		_, _ = fmt.Fprintf(w, " oldestAgeSeconds=%d", *rep.Queue.OldestAgeSeconds)
	}
	_, _ = fmt.Fprintln(w)
	if rep.Disk.Known {
		_, _ = fmt.Fprintf(w, "  disk: used=%.1f%% free=%d total=%d diskPressureState=%s admissionsPaused=%t reclaimable=%d\n",
			rep.Disk.UsedPercent, rep.Disk.FreeBytes, rep.Disk.TotalBytes, rep.Disk.DiskPressureState,
			rep.Disk.AdmissionsPaused, rep.Disk.ReclaimableBytes)
	} else {
		_, _ = fmt.Fprintf(w, "  disk: unknown\n")
	}
	_, _ = fmt.Fprintf(w, "  gpu: known=%t total=%d busy=%d free=%d\n", rep.GPU.Known, rep.GPU.Total, rep.GPU.Busy, rep.GPU.Free)
	_, _ = fmt.Fprintf(w, "  cache: known=%t workers=%d digests=%d hits=%d misses=%d bytesSaved=%d\n",
		rep.Cache.Known, rep.Cache.WorkersEnabled, rep.Cache.Digests, rep.Cache.Hits, rep.Cache.Misses, rep.Cache.BytesSaved)
	_, _ = fmt.Fprintf(w, "  workers: known=%t registered=%d live=%d unavailable=%d drained=%d activeJobs=%d\n",
		rep.Workers.Known, rep.Workers.Registered, rep.Workers.Live, rep.Workers.Unavailable,
		rep.Workers.Drained, rep.Workers.ActiveJobs)
	_, _ = fmt.Fprintf(w, "  quota: enabled=%t defaultAdmission=%s overrides=%d\n",
		rep.Quota.Enabled, rep.Quota.DefaultAdmission, rep.Quota.OverrideCount)
	for _, f := range rep.Forecasts {
		_, _ = fmt.Fprintf(w, "  forecast %s/%s: status=%s projectedStatus=%s currentSource=%s current=%g threshold=%g horizon=%s trend=%s (%s)\n",
			f.Resource, f.Metric, f.Status, f.ProjectedStatus, f.CurrentSource, f.Current, f.Threshold,
			f.Horizon, f.Trend, f.Reason)
		if f.Projection != nil {
			p := f.Projection
			line := fmt.Sprintf("    projection policy=%s status=%s estimate=%s source=%s samples=%d windowSeconds=%d horizonSeconds=%d slope=%g direction=%s thresholdCrossing=%t",
				p.PolicyVersion, p.Status, p.Estimate, p.Source, p.SamplesUsed, p.WindowSeconds, p.HorizonSeconds,
				p.SlopePerUnitSeconds, p.Direction, p.ThresholdCrossing)
			if p.ProjectedValue != nil {
				line += fmt.Sprintf(" projectedValue=%g", *p.ProjectedValue)
			}
			if p.EtaSeconds != nil {
				line += fmt.Sprintf(" etaSeconds=%d", *p.EtaSeconds)
			}
			if p.Reason != "" {
				line += " reason=" + p.Reason
			}
			if p.LimitChangedDuringWindow {
				line += " limitChangedDuringWindow=true"
			}
			_, _ = fmt.Fprintln(w, line)
			for _, lim := range p.Limitations {
				_, _ = fmt.Fprintf(w, "      limitation: %s\n", lim)
			}
		}
	}
	for _, wmsg := range rep.Warnings {
		_, _ = fmt.Fprintf(w, "  warning: %s\n", wmsg)
	}
	for _, m := range rep.Missing {
		_, _ = fmt.Fprintf(w, "  missing: %s\n", m)
	}
	if rep.Diagnosis.SchemaVersion > 0 {
		_, _ = fmt.Fprintf(w, "  diagnosis: status=%s findings=%d missing=%s truncated=%t\n",
			rep.Diagnosis.Status, len(rep.Diagnosis.Findings), explainList(rep.Diagnosis.Missing), rep.Diagnosis.Truncated)
		for _, f := range rep.Diagnosis.Findings {
			_, _ = fmt.Fprintf(w, "    finding %s severity=%s scope=%s source=%s", f.Code, f.Severity, f.Scope, f.Source)
			if f.AffectedCount > 0 {
				_, _ = fmt.Fprintf(w, " affected=%d", f.AffectedCount)
			}
			if len(f.AdvisoryActions) > 0 {
				_, _ = fmt.Fprintf(w, " actions=%s", strings.Join(f.AdvisoryActions, ","))
			}
			if len(f.Missing) > 0 {
				_, _ = fmt.Fprintf(w, " missing=%s", strings.Join(f.Missing, ","))
			}
			_, _ = fmt.Fprintln(w)
			if len(f.Evidence) > 0 {
				keys := make([]string, 0, len(f.Evidence))
				for k := range f.Evidence {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				parts := make([]string, 0, len(keys))
				for _, k := range keys {
					parts = append(parts, fmt.Sprintf("%s=%v", k, f.Evidence[k]))
				}
				_, _ = fmt.Fprintf(w, "      evidence: %s\n", strings.Join(parts, " "))
			}
			if len(f.AffectedNames) > 0 {
				_, _ = fmt.Fprintf(w, "      names: %s\n", strings.Join(f.AffectedNames, ","))
			}
		}
	}
}
