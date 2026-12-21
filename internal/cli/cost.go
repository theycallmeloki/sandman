package cli

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newCostCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cost",
		Short: "estimate and compare job or backfill costs from measured usage and configurable assumptions",
	}
	cmd.AddCommand(newCostEstimateCmd(), newCostCompareCmd())
	return cmd
}

type costAssumptionFlags struct {
	currency          string
	electricityPerKWh float64
	cpuHour           float64
	gpuHour           float64
	storageGBMonth    float64
	wattsPerCPU       float64
	wattsPerGPU       float64
	baseWatts         float64
}

func (f *costAssumptionFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.currency, "currency", client.DefaultCostCurrency, "currency label for the estimate (recorded; no conversion is performed)")
	cmd.Flags().Float64Var(&f.electricityPerKWh, "electricity-per-kwh", client.DefaultCostElectricityPerKWh, "electricity price per kWh")
	cmd.Flags().Float64Var(&f.cpuHour, "cpu-hour", client.DefaultCostCPUHour, "hardware price per CPU-hour")
	cmd.Flags().Float64Var(&f.gpuHour, "gpu-hour", client.DefaultCostGPUHour, "hardware price per allocated GPU-hour")
	cmd.Flags().Float64Var(&f.storageGBMonth, "storage-gb-month", client.DefaultCostStorageGBMonth, "storage price per GB-month (1e9 bytes)")
	cmd.Flags().Float64Var(&f.wattsPerCPU, "watts-per-cpu", client.DefaultCostWattsPerCPU, "CPU power draw in watts for electricity estimates")
	cmd.Flags().Float64Var(&f.wattsPerGPU, "watts-per-gpu", client.DefaultCostWattsPerGPU, "GPU power draw in watts for electricity estimates")
	cmd.Flags().Float64Var(&f.baseWatts, "base-watts", client.DefaultCostBaseWatts, "base host power draw in watts while executing")
}

func (f *costAssumptionFlags) input(cmd *cobra.Command) client.CostAssumptionsInput {
	var in client.CostAssumptionsInput
	changed := func(name string) bool { return cmd.Flags().Changed(name) }
	if changed("currency") {
		v := f.currency
		in.Currency = &v
	}
	if changed("electricity-per-kwh") {
		v := f.electricityPerKWh
		in.ElectricityPerKWh = &v
	}
	if changed("cpu-hour") {
		v := f.cpuHour
		in.CPUHour = &v
	}
	if changed("gpu-hour") {
		v := f.gpuHour
		in.GPUHour = &v
	}
	if changed("storage-gb-month") {
		v := f.storageGBMonth
		in.StorageGBMonth = &v
	}
	if changed("watts-per-cpu") {
		v := f.wattsPerCPU
		in.WattsPerCPU = &v
	}
	if changed("watts-per-gpu") {
		v := f.wattsPerGPU
		in.WattsPerGPU = &v
	}
	if changed("base-watts") {
		v := f.baseWatts
		in.BaseWatts = &v
	}
	return in
}

func newCostEstimateCmd() *cobra.Command {
	var asJSON bool
	var jobID, backfillID string
	var assumptions costAssumptionFlags
	cmd := &cobra.Command{
		Use:   "estimate",
		Short: "estimate a job or backfill cost from measured usage and recorded assumptions",
		Long: `Estimate the cost of one job or backfill from its persisted measured
usage documents and configurable electricity/hardware/storage assumptions.

Pass exactly one of --job <id> or --backfill <id>. Estimates are derived
values: the report keeps measured usage (from terminal job usage documents)
separate from the cost estimate, records the effective assumptions, and
lists which assumption fields used documented reference defaults. Missing
usage or unmeasured CPU/GPU inputs make the affected components explicitly
unavailable rather than zero.`,
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				jobID = strings.TrimSpace(jobID)
				backfillID = strings.TrimSpace(backfillID)
				if (jobID == "") == (backfillID == "") {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("cost estimate: pass exactly one of --job <id> or --backfill <id>"), false)
				}
				target := client.CostTarget{Kind: client.CostTargetJob, ID: jobID}
				if backfillID != "" {
					target = client.CostTarget{Kind: client.CostTargetBackfill, ID: backfillID}
				}
				in := assumptions.input(cmd)
				if _, err := client.ResolveCostAssumptions(in); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("cost estimate: %w", err), false)
				}
				rep, err := cliClient().CostEstimate(client.CostEstimateQuery{Target: target, Assumptions: in})
				if err != nil {
					return fmt.Errorf("cost estimate: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), rep.SchemaVersion, rep)
				}
				var buf bytes.Buffer
				renderCostEstimateReport(&buf, rep)
				_, _ = io.WriteString(cmd.OutOrStdout(), redactText(buf.String()))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&jobID, "job", "", "estimate one job by id")
	cmd.Flags().StringVar(&backfillID, "backfill", "", "estimate one backfill record by id")
	assumptions.add(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON cost estimate report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newCostCompareCmd() *cobra.Command {
	var asJSON bool
	var assumptions costAssumptionFlags
	cmd := &cobra.Command{
		Use:   "compare <left-target> <right-target>",
		Short: "compare costs of two jobs or backfills under one set of assumptions",
		Long: `Compare two targets using the same measured-usage-derived cost estimate
and the same configurable assumptions.

Targets use the form job:<id> or backfill:<id>. The comparison reports
right-minus-left component deltas and marks a delta unavailable when either
side's estimate component is unavailable instead of treating unknown cost as
zero.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				left, err := client.ParseCostTarget(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("cost compare: %w", err), false)
				}
				right, err := client.ParseCostTarget(args[1])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("cost compare: %w", err), false)
				}
				in := assumptions.input(cmd)
				if _, err := client.ResolveCostAssumptions(in); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("cost compare: %w", err), false)
				}
				rep, err := cliClient().CostCompare(left, right, in)
				if err != nil {
					return fmt.Errorf("cost compare: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), rep.SchemaVersion, rep)
				}
				var buf bytes.Buffer
				renderCostCompareReport(&buf, rep)
				_, _ = io.WriteString(cmd.OutOrStdout(), redactText(buf.String()))
				return nil
			})
		},
	}
	assumptions.add(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON cost comparison report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func costAssumptionsText(a client.CostAssumptions) string {
	defaulted := "none"
	if len(a.Defaulted) > 0 {
		defaulted = strings.Join(a.Defaulted, ",")
	}
	return fmt.Sprintf("currency=%s electricityPerKWh=%g cpuHour=%g gpuHour=%g storageGBMonth=%g wattsPerCPU=%g wattsPerGPU=%g baseWatts=%g source=%s defaulted=%s",
		a.Currency, a.ElectricityPerKWh, a.CPUHour, a.GPUHour, a.StorageGBMonth,
		a.WattsPerCPU, a.WattsPerGPU, a.BaseWatts, a.Source, defaulted)
}

func costMeasuredUsageText(m client.CostMeasuredUsage) string {
	return fmt.Sprintf("usageJobs=%d cpuSeconds=%.6fs cpuKnownJobs=%d cpuUnknownJobs=%d gpuSeconds=%.6fs gpuAllocatedJobs=%d executionSeconds=%.6fs wallSeconds=%.6fs incrementalStorageBytes=%d",
		m.UsageJobs, m.CPUSeconds, m.CPUKnownJobs, m.CPUUnknownJobs,
		m.GPUSeconds, m.GPUAllocatedJobs, m.ExecutionSeconds, m.WallSeconds, m.IncrementalStorageBytes)
}

func costLineText(l client.CostLine) string {
	s := fmt.Sprintf("available=%t amount=%.8f", l.Available, l.Amount)
	if l.Basis != "" {
		s += " basis=" + l.Basis
	}
	if l.Reason != "" {
		s += " reason=" + l.Reason
	}
	return s
}

func renderCostBreakdown(w io.Writer, indent string, b client.CostBreakdown, currency string) {
	_, _ = fmt.Fprintf(w, "%sestimate: complete=%t currency=%s total=%.8f\n", indent, b.Total.Available, currency, b.Total.Amount)
	_, _ = fmt.Fprintf(w, "%s  total: %s\n", indent, costLineText(b.Total))
	_, _ = fmt.Fprintf(w, "%s  cpuCompute: %s\n", indent, costLineText(b.CPUCompute))
	_, _ = fmt.Fprintf(w, "%s  gpuCompute: %s\n", indent, costLineText(b.GPUCompute))
	_, _ = fmt.Fprintf(w, "%s  electricity: %s\n", indent, costLineText(b.Electricity))
	_, _ = fmt.Fprintf(w, "%s  storage: %s\n", indent, costLineText(b.Storage))
}

func renderCostEstimateReport(w io.Writer, rep client.CostEstimateReport) {
	_, _ = fmt.Fprintf(w, "cost estimate (%s): target=%s currency=%s\n", rep.GeneratedAt, rep.Target.String(), rep.Assumptions.Currency)
	_, _ = fmt.Fprintf(w, "  assumptions: %s\n", costAssumptionsText(rep.Assumptions))
	for _, note := range rep.Notes {
		_, _ = fmt.Fprintf(w, "  note: %s\n", note)
	}
	_, _ = fmt.Fprintf(w, "  summary: items=%d returned=%d measuredItems=%d estimatedItems=%d missingUsageItems=%d notExecutedItems=%d complete=%t truncated=%t\n",
		rep.ItemsCount, rep.ItemsReturned, rep.Summary.MeasuredItems, rep.Summary.EstimatedItems,
		rep.Summary.MissingUsageItems, rep.Summary.NotExecutedItems, rep.Summary.Complete, rep.Truncated)
	_, _ = fmt.Fprintf(w, "  measured usage: %s\n", costMeasuredUsageText(rep.Summary.MeasuredUsage))
	renderCostBreakdown(w, "  ", rep.Summary.Estimate, rep.Assumptions.Currency)
	for _, it := range rep.Items {
		label := it.Kind
		if it.ID != "" {
			label += ":" + it.ID
		}
		line := fmt.Sprintf("  item %s", label)
		if it.Pipeline != "" {
			line += " pipeline=" + it.Pipeline
		}
		if it.State != "" {
			line += " state=" + it.State
		}
		if it.Revision != "" {
			line += " revision=" + it.Revision
		}
		if it.Branch != "" {
			line += " branch=" + it.Branch
		}
		if it.UsageKnown {
			line += " usage=present"
		} else {
			line += " usage=missing"
			if it.MissingReason != "" {
				line += " reason=" + it.MissingReason
			}
		}
		_, _ = fmt.Fprintln(w, line)
		_, _ = fmt.Fprintf(w, "    measured usage: %s\n", costMeasuredUsageText(it.MeasuredUsage))
		renderCostBreakdown(w, "    ", it.Estimate, rep.Assumptions.Currency)
	}
}

func costDeltaText(d client.CostDelta) string {
	s := fmt.Sprintf("available=%t amount=%.8f", d.Available, d.Amount)
	if d.Reason != "" {
		s += " reason=" + d.Reason
	}
	return s
}

func renderCostCompareReport(w io.Writer, rep client.CostCompareReport) {
	_, _ = fmt.Fprintf(w, "cost compare (%s): currency=%s\n", rep.GeneratedAt, rep.Assumptions.Currency)
	_, _ = fmt.Fprintf(w, "  assumptions: %s\n", costAssumptionsText(rep.Assumptions))
	for _, side := range []struct {
		label string
		rep   client.CostEstimateReport
	}{{"left", rep.Left}, {"right", rep.Right}} {
		_, _ = fmt.Fprintf(w, "  %s target=%s: items=%d measuredItems=%d estimatedItems=%d missingUsageItems=%d notExecutedItems=%d complete=%t\n",
			side.label, side.rep.Target.String(), side.rep.ItemsCount,
			side.rep.Summary.MeasuredItems, side.rep.Summary.EstimatedItems,
			side.rep.Summary.MissingUsageItems, side.rep.Summary.NotExecutedItems, side.rep.Summary.Complete)
		_, _ = fmt.Fprintf(w, "  %s measured usage: %s\n", side.label, costMeasuredUsageText(side.rep.Summary.MeasuredUsage))
		renderCostBreakdown(w, "  "+side.label+" ", side.rep.Summary.Estimate, side.rep.Assumptions.Currency)
	}
	_, _ = fmt.Fprintf(w, "  delta (right-left): total %s\n", costDeltaText(rep.Comparison.Total))
	_, _ = fmt.Fprintf(w, "    cpuCompute: %s\n", costDeltaText(rep.Comparison.CPUCompute))
	_, _ = fmt.Fprintf(w, "    gpuCompute: %s\n", costDeltaText(rep.Comparison.GPUCompute))
	_, _ = fmt.Fprintf(w, "    electricity: %s\n", costDeltaText(rep.Comparison.Electricity))
	_, _ = fmt.Fprintf(w, "    storage: %s\n", costDeltaText(rep.Comparison.Storage))
}
