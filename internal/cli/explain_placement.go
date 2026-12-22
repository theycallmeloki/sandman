package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

// Placement-explain JSON error codes used when the daemon reports a
// structured placement failure that has no existing shared envelope code.
const (
	ErrorCodePlacementLegacyJob  = "placement_legacy_job"
	ErrorCodePlacementNoDecision = "placement_no_decision"
	ErrorCodePlacementUnknown    = "placement_unknown"
)

// newExplainPlacementCmd is the `sandman explain placement <job-id>`
// subcommand. The parent registers it in newExplainCmd with:
//
//	cmd.AddCommand(newExplainPlacementCmd())
func newExplainPlacementCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "placement <job-id>",
		Short:         "explain the persisted placement decision for one job",
		Args:          jsonArgs(&explainJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			report, err := cliClient().ExplainJobPlacement(args[0])
			if err != nil {
				abortExplainPlacementErr(c, err)
				return
			}
			if explainJSON {
				emitExplainJSON(c, report)
				return
			}
			printExplainJobPlacement(c.OutOrStdout(), report)
		},
	}
	cmd.Flags().BoolVar(&explainJSON, "json", false, "emit JSON")
	productFlagErrors(cmd, &explainJSON)
	return cmd
}

func abortExplainPlacementErr(c *cobra.Command, err error) {
	var pe *client.PlacementExplainError
	if errors.As(err, &pe) {
		code := pe.Code
		switch pe.Code {
		case client.PlacementExplainCodeJobNotFound:
			code = ErrorCodeNotFound
		case client.PlacementExplainCodeLegacyJob:
			code = ErrorCodePlacementLegacyJob
		case client.PlacementExplainCodeNoDecision:
			code = ErrorCodePlacementNoDecision
		case client.PlacementExplainCodeUnknown, "":
			code = ErrorCodePlacementUnknown
		}
		abortProduct(c, explainJSON, code, 1, pe.Status, "explain placement: "+pe.Error())
		return
	}
	abortProductErr(c, "explain placement", err, "", explainJSON)
}

func explainFreshnessText(f client.PlacementFreshness) string {
	var parts []string
	addAge := func(name string, age *float64) {
		if age != nil {
			parts = append(parts, fmt.Sprintf("%sAge=%.3fs", name, *age))
		}
	}
	addAge("heartbeat", f.HeartbeatAgeSeconds)
	addAge("capacity", f.CapacityAgeSeconds)
	addAge("cache", f.CacheAgeSeconds)
	addAge("health", f.HealthAgeSeconds)
	addAge("link", f.LinkAgeSeconds)
	for _, kv := range []struct{ name, value string }{
		{"capacity", f.CapacityStatus},
		{"cache", f.CacheStatus},
		{"health", f.HealthStatus},
		{"link", f.LinkStatus},
	} {
		if kv.value != "" {
			parts = append(parts, kv.name+"Status="+kv.value)
		}
	}
	if len(parts) == 0 {
		return "(none)"
	}
	return strings.Join(parts, " ")
}

func printExplainPlacementFactors(w io.Writer, f *client.PlacementFactors) {
	if f == nil {
		return
	}
	load := f.Load
	unknown := explainList(load.UnknownMetrics)
	fmt.Fprintf(w, "    load: points=%d/%d utilization=%s basisPoints=%d maxDimension=%s inFlight=%d maxInFlight=%d fallback=%t unknown=%s\n",
		load.Points, load.Weight, load.Utilization, load.UtilizationBasisPoints,
		load.MaxDimension, load.InFlight, load.MaxInFlight, load.Fallback, unknown)
	if len(load.Dimensions) > 0 {
		names := make([]string, 0, len(load.Dimensions))
		for name := range load.Dimensions {
			names = append(names, name)
		}
		// Map order is not part of the JSON contract, but human output stays
		// deterministic: sort by the fixed dimension order.
		order := map[string]int{"cpu": 0, "memory": 1, "disk": 2, "gpu": 3, "slots": 4}
		sorted := make([]string, 0, len(names))
		for _, fixed := range []string{"cpu", "memory", "disk", "gpu", "slots"} {
			for _, name := range names {
				if name == fixed {
					sorted = append(sorted, name)
				}
			}
		}
		for _, name := range names {
			if _, ok := order[name]; !ok {
				sorted = append(sorted, name)
			}
		}
		for _, name := range sorted {
			dim := load.Dimensions[name]
			if !dim.Known {
				fmt.Fprintf(w, "      dim %s: unknown\n", name)
				continue
			}
			fmt.Fprintf(w, "      dim %s: used=%d request=%d capacity=%d ratio=%s basisPoints=%d\n",
				name, dim.Used, dim.Request, dim.Capacity, dim.Ratio, dim.RatioBasisPoints)
		}
	}
	fmt.Fprintf(w, "    cache: points=%d/%d inputBytes=%d cachedBytes=%d cachedPercent=%.2f status=%s\n",
		f.Cache.Points, f.Cache.Weight, f.Cache.InputBytes, f.Cache.CachedBytes, f.Cache.CachedPercent, f.Cache.CacheStatus)
	fmt.Fprintf(w, "    transfer: points=%d/%d uncachedBytes=%d seconds=%.6f secondsExact=%s rateSource=%s estimateSource=%s hostRate=%d sourceRate=%d stale=%t\n",
		f.Transfer.Points, f.Transfer.Weight, f.Transfer.UncachedBytes, f.Transfer.Seconds, f.Transfer.SecondsExact,
		f.Transfer.RateSource, f.Transfer.EstimateSource, f.Transfer.HostRateBytesPerSec, f.Transfer.SourceRateBytesPerSec, f.Transfer.Stale)
	if f.Transfer.Measurement != "" {
		fmt.Fprintf(w, "      modeled: measurement=%s transferBytes=%d controlPlaneBytes=%d bytesSaved=%d seconds=%.6f secondsExact=%s\n",
			f.Transfer.Measurement, f.Transfer.ModeledTransferBytes, f.Transfer.ModeledControlPlaneBytes,
			f.Transfer.ModeledBytesSaved, f.Transfer.ModeledSeconds, f.Transfer.ModeledSecondsExact)
	}
	if p := f.Locality; p != nil {
		printExplainLocalityPlan(w, p)
	}
	fmt.Fprintf(w, "    queue: points=%d/%d inFlight=%d waitingOnHost=%d maxInFlight=%d concurrencyKnown=%t pendingAhead=%d duration=%.6fs source=%s delay=%.6fs\n",
		f.Queue.Points, f.Queue.Weight, f.Queue.InFlight, f.Queue.WaitingOnHost, f.Queue.MaxInFlight,
		f.Queue.ConcurrencyKnown, f.Queue.PendingAhead, f.Queue.EstimatedDurationSeconds,
		f.Queue.DurationSource, f.Queue.QueueDelaySeconds)
	fmt.Fprintf(w, "    history: points=%d/%d samples=%d source=%s median=%.6fs\n",
		f.History.Points, f.History.Weight, f.History.Samples, f.History.Source, f.History.MedianSeconds)
	fmt.Fprintf(w, "    health: points=%d/%d state=%s rank=%d stale=%t reportedAt=%s\n",
		f.Health.Points, f.Health.Weight, f.Health.State, f.Health.Rank, f.Health.Stale, f.Health.ReportedAt)
	fmt.Fprintf(w, "    affinity: points=%d/%d satisfied=%d total=%d ratio=%.4f\n",
		f.Affinity.Points, f.Affinity.Weight, f.Affinity.Satisfied, f.Affinity.Total, f.Affinity.Ratio)
	if p := f.PredictedHeadroom; p != nil {
		fmt.Fprintf(w, "    predictedHeadroom: status=%s points=%d/%d estimateSource=%s currentSource=%s predictionMode=%s reason=%s samples=%d windowSeconds=%.0f horizonSeconds=%.0f effectiveHorizonSeconds=%.3f predicted=%s basisPoints=%d currentBasisPoints=%d\n",
			p.Status, p.Points, p.Weight, p.EstimateSource, p.CurrentSource, p.PredictionMode, p.Reason,
			p.SamplesUsed, p.WindowSeconds, p.HorizonSeconds, p.EffectiveHorizonSeconds,
			p.PredictedUtilization, p.PredictedUtilizationBasisPoints, p.CurrentUtilizationBasisPoints)
		if len(p.UnknownMetrics) > 0 {
			fmt.Fprintf(w, "      unknown metrics: %s\n", explainList(p.UnknownMetrics))
		}
		if len(p.Dimensions) > 0 {
			for _, dim := range []string{"cpu", "memory", "disk", "gpu", "slots"} {
				d, ok := p.Dimensions[dim]
				if !ok {
					continue
				}
				if !d.Known {
					fmt.Fprintf(w, "      predicted dim %s: unknown reason=%s\n", dim, d.Reason)
					continue
				}
				fmt.Fprintf(w, "      predicted dim %s: currentBasisPoints=%d predictedBasisPoints=%d slope=%s exact=%s samples=%d estimate=%s negativeSlopeNotApplied=%t\n",
					dim, d.CurrentUtilizationBasisPoints, d.PredictedUtilizationBasisPoints,
					d.SlopePerUnitSeconds, d.SlopeExact, d.Samples, d.Estimate, d.NegativeSlopeNotApplied)
			}
		}
	}
	for _, term := range f.Affinity.Terms {
		fmt.Fprintf(w, "      term %s:%s satisfied=%t\n", term.Kind, term.Target, term.Satisfied)
	}
}

func printExplainLocalityPlan(w io.Writer, p *client.PlacementLocalityPlan) {
	fmt.Fprintf(w, "    locality: policy=%s measurement=%s observed=%t inputBytes=%d baselineBytes=%d modeledBytes=%d bytesSaved=%d controlPlaneBytes=%d controlPlaneBytesSaved=%d bytesReductionBasisPoints=%d\n",
		p.PolicyVersion, p.Measurement, p.Observed, p.InputBytes, p.BaselineBytes, p.ModeledBytes,
		p.ModeledBytesSaved, p.ModeledControlPlaneBytes, p.ModeledControlPlaneBytesSaved, p.ModeledBytesReductionBasisPoints)
	fmt.Fprintf(w, "      time: baselineSeconds=%.6f baselineExact=%s modeledSeconds=%.6f modeledExact=%s secondsSaved=%.6f secondsSavedExact=%s timeReductionBasisPoints=%d localityMatch=%t zone=%s\n",
		p.BaselineSeconds, p.BaselineSecondsExact, p.ModeledSeconds, p.ModeledSecondsExact,
		p.ModeledSecondsSaved, p.ModeledSecondsSavedExact, p.ModeledTimeReductionBasisPoints,
		p.LocalityMatch, p.Inputs.LocalityZone)
	fmt.Fprintf(w, "      inputs: workerHint=%s cacheHint=%s objectStoreHint=%s objectStoreReason=%s localityHint=%s localitySource=%s preferredZone=%s baselineRate=%d baselineRateSource=%s baselineRateStale=%t\n",
		p.Inputs.WorkerHint, p.Inputs.CacheHint, p.Inputs.ObjectStoreHint, p.Inputs.ObjectStoreReason,
		p.Inputs.LocalityHint, p.Inputs.LocalitySource, p.Inputs.PreferredZone,
		p.Inputs.BaselineRateBytesPerSec, p.Inputs.BaselineRateSource, p.Inputs.BaselineRateStale)
	for _, path := range p.Paths {
		fmt.Fprintf(w, "      path %s: status=%s reason=%s bytes=%d transferBytes=%d rate=%d rateSource=%s seconds=%.6f secondsExact=%s estimateSource=%s\n",
			path.Name, path.Status, path.Reason, path.Bytes, path.TransferBytes, path.RateBytesPerSec,
			path.RateSource, path.EstimatedSeconds, path.SecondsExact, path.EstimateSource)
	}
	fmt.Fprintf(w, "      caveat: %s\n", p.Caveat)
}

func printExplainJobPlacement(w io.Writer, r client.ExplainJobPlacement) {
	fmt.Fprintf(w, "placement job %s\n", r.JobID)
	fmt.Fprintf(w, "  pipeline: %s\n", r.Pipeline)
	fmt.Fprintf(w, "  job state: %s\n", r.JobState)
	if r.Worker != "" || r.WorkerKind != "" {
		fmt.Fprintf(w, "  worker: %s (%s)\n", r.Worker, r.WorkerKind)
	}
	d := r.PlacementDecision
	if d == nil {
		explainPrintln(w, "  decision: (none)")
		return
	}
	fmt.Fprintf(w, "  mode: %s policy=%s schemaVersion=%d\n", d.Mode, d.ScoringPolicyVersion, d.SchemaVersion)
	fmt.Fprintf(w, "  evaluated at: %s\n", d.EvaluatedAt)
	weightLine := fmt.Sprintf("  weights: load=%d cache=%d transfer=%d queue=%d history=%d health=%d affinity=%d",
		d.Weights.Load, d.Weights.Cache, d.Weights.Transfer, d.Weights.Queue,
		d.Weights.History, d.Weights.Health, d.Weights.Affinity)
	if d.Weights.PredictedHeadroom > 0 {
		weightLine += fmt.Sprintf(" predictedHeadroom=%d", d.Weights.PredictedHeadroom)
	}
	explainPrintln(w, weightLine)
	fmt.Fprintf(w, "  constraints: labels=%s gpuRequest=%d cpuRequestMillis=%d memoryRequestBytes=%d diskRequestBytes=%d requireCapacity=%t unknown=%s\n",
		explainList(d.Constraints.RequiredLabels), d.Constraints.GPURequest, d.Constraints.CPURequestMillis,
		d.Constraints.MemoryRequestBytes, d.Constraints.DiskRequestBytes, d.Constraints.RequireCapacity,
		explainList(d.Constraints.UnknownMetrics))
	if len(d.Overrides) == 0 {
		explainPrintln(w, "  overrides: (none)")
	} else {
		explainPrintln(w, "  overrides:")
		for _, o := range d.Overrides {
			reason := o.Reason
			if reason == "" {
				reason = "(none)"
			}
			fmt.Fprintf(w, "    - source=%s type=%s value=%s applied=%t reason=%s\n",
				o.Source, o.Type, o.Value, o.Applied, reason)
		}
	}
	if d.Chosen == nil {
		explainPrintln(w, "  chosen: (none)")
	} else {
		ch := d.Chosen
		score := "unavailable"
		if ch.TotalScore != nil {
			score = fmt.Sprintf("%d", *ch.TotalScore)
		}
		fmt.Fprintf(w, "  chosen: host=%s totalScore=%s rank=%d decidedBy=%s constraintStatus=%s\n",
			ch.Name, score, ch.Rank, ch.DecidedBy, ch.ConstraintStatus)
		if ch.OverriddenBy != "" {
			fmt.Fprintf(w, "    overriddenBy: %s\n", ch.OverriddenBy)
		}
		if len(ch.UnknownMetrics) > 0 {
			fmt.Fprintf(w, "    unknown metrics: %s\n", explainList(ch.UnknownMetrics))
		}
		fmt.Fprintf(w, "    freshness: %s\n", explainFreshnessText(ch.MetricsFreshness))
		explainPrintln(w, "    factors:")
		printExplainPlacementFactors(w, ch.Factors)
		for _, c := range ch.Constraints {
			line := fmt.Sprintf("    constraint %s: status=%s", c.Name, c.Status)
			if c.Observed != "" {
				line += " observed=" + c.Observed
			}
			if c.Requested != "" {
				line += " requested=" + c.Requested
			}
			if c.Reason != "" {
				line += " reason=" + c.Reason
			}
			explainPrintln(w, line)
		}
	}
	tb := d.TieBreak
	if tb.Applied {
		fmt.Fprintf(w, "  tie break: applied=true step=%s winner=%s runnerUp=%s\n", tb.Step, tb.Winner, tb.RunnerUp)
	} else {
		explainPrintln(w, "  tie break: applied=false")
	}
	if len(d.Candidates) == 0 {
		explainPrintln(w, "  candidates: (none)")
	} else {
		fmt.Fprintf(w, "  candidates: %d\n", len(d.Candidates))
		for _, c := range d.Candidates {
			score := "none"
			if c.TotalScore != nil {
				score = fmt.Sprintf("%d", *c.TotalScore)
			}
			line := fmt.Sprintf("    - %s eligible=%t selected=%t score=%s rank=%d constraintStatus=%s",
				c.Name, c.Eligible, c.Selected, score, c.Rank, c.ConstraintStatus)
			if c.DecidedBy != "" {
				line += " decidedBy=" + c.DecidedBy
			}
			if c.OverriddenBy != "" {
				line += " overriddenBy=" + c.OverriddenBy
			}
			explainPrintln(w, line)
			if c.Eligible && c.Factors != nil {
				printExplainPlacementFactors(w, c.Factors)
			}
		}
	}
	if len(d.RejectedCandidates) == 0 {
		explainPrintln(w, "  rejected candidates: (none)")
	} else {
		fmt.Fprintf(w, "  rejected candidates: %d\n", len(d.RejectedCandidates))
		for _, rj := range d.RejectedCandidates {
			line := fmt.Sprintf("    - %s failedConstraint=%s reasons=%s",
				rj.Name, rj.FailedConstraint, explainList(rj.Reasons))
			if rj.Observed != "" {
				line += " observed=" + rj.Observed
			}
			if rj.Requested != "" {
				line += " requested=" + rj.Requested
			}
			if rj.OverrideSource != "" {
				line += " overrideSource=" + rj.OverrideSource
			}
			if rj.Detail != "" {
				line += " detail=" + rj.Detail
			}
			explainPrintln(w, line)
		}
	}
	if d.MetricsFreshness != nil {
		fmt.Fprintf(w, "  metrics freshness: %s\n", explainFreshnessText(*d.MetricsFreshness))
	}
	if d.WaitingReason != "" {
		fmt.Fprintf(w, "  waiting reason: %s\n", d.WaitingReason)
	}
}
