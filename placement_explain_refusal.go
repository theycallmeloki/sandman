package main

// Deterministic placement explain projections and refusal reasons.
//
// Explain candidates carry the same factor/constraint/freshness evidence the
// scorer used; unknown metrics are sorted and unioned without fabricating
// values. Refusal texts are stable wire-visible strings naming the failed
// constraint, requested label/GPU, or explicit host override reason.

import (
	"fmt"
	"sort"
	"strconv"
)

func placementCandidateConstraints(a *placementHostAnalysis, n *placementNormalizedRequest) []PlacementConstraintResult {
	var out []PlacementConstraintResult
	out = append(out, PlacementConstraintResult{Name: "heartbeat", Status: "pass"})
	if a.healthState == "unknown" {
		out = append(out, PlacementConstraintResult{Name: "health", Status: "unknown", Observed: "unknown", Requested: "healthy or degraded"})
	} else {
		out = append(out, PlacementConstraintResult{Name: "health", Status: "pass", Observed: a.healthState})
	}
	for _, l := range n.requiredLabels {
		out = append(out, PlacementConstraintResult{Name: "label:" + l, Status: "pass"})
	}
	wantGPU := n.req.GPURequest
	if wantGPU < 0 {
		wantGPU = 0
	}
	out = append(out, PlacementConstraintResult{Name: "gpu", Status: "pass", Observed: strconv.Itoa(a.freeGPUs), Requested: strconv.Itoa(wantGPU)})
	capacity := []struct {
		name    string
		cap     int64
		res     int64
		request int64
	}{
		{"cpu", a.host.CPUCapacityMillis, a.host.ReservedCPUMillis, maxInt64(n.req.CPURequestMillis, 0)},
		{"memory", a.host.MemoryCapacityBytes, a.host.ReservedMemoryBytes, maxInt64(n.req.MemoryRequestBytes, 0)},
		{"disk", a.host.DiskCapacityBytes, a.host.ReservedDiskBytes, maxInt64(n.req.DiskRequestBytes, 0)},
	}
	for _, d := range capacity {
		c := PlacementConstraintResult{Name: d.name, Requested: strconv.FormatInt(d.request, 10)}
		if d.cap > 0 && a.metricsFresh {
			c.Status = "pass"
			c.Observed = strconv.FormatInt(d.cap-d.res, 10)
		} else {
			c.Status = "unknown"
			c.Observed = "unknown"
		}
		out = append(out, c)
	}
	for _, term := range n.hardTerms {
		out = append(out, PlacementConstraintResult{Name: "required_affinity", Status: "pass", Requested: term.Kind + ":" + term.Target})
	}
	return out
}

func placementCandidateFromEval(e *placementEval) PlacementCandidate {
	total := e.totalScore
	factors := e.factors
	unknownMetrics := append([]string(nil), e.factors.Load.UnknownMetrics...)
	if e.factors.PredictedHeadroom != nil {
		unknownMetrics = append(unknownMetrics, e.factors.PredictedHeadroom.UnknownMetrics...)
	}
	unknownMetrics = uniquePlacementStrings(unknownMetrics)
	sort.Strings(unknownMetrics)
	c := PlacementCandidate{
		Name:             e.analysis.host.Name,
		Eligible:         true,
		Selected:         e.selected,
		TotalScore:       &total,
		Rank:             e.rank,
		DecidedBy:        e.decidedBy,
		OverriddenBy:     e.overriddenBy,
		UnknownMetrics:   unknownMetrics,
		Factors:          &factors,
		Constraints:      e.constraints,
		MetricsFreshness: e.freshness,
		ConstraintStatus: "pass",
	}
	if len(unknownMetrics) > 0 {
		c.ConstraintStatus = "unknown"
	}
	return c
}

func placementWaitingReason(req PlacementRequest, requiredLabels []string) string {
	label := ""
	if len(requiredLabels) > 0 {
		label = requiredLabels[0]
	}
	gpu := req.GPURequest
	if gpu < 0 {
		gpu = 0
	}
	switch {
	case gpu > 0 && label != "":
		return fmt.Sprintf("no execution host bearing placement label %q with %d free GPUs", label, gpu)
	case gpu > 0:
		return fmt.Sprintf("no execution host with %d free GPUs", gpu)
	case label != "":
		return fmt.Sprintf("no execution host bearing placement label %q", label)
	default:
		return "no eligible execution host"
	}
}

func placementPredictionStrictRefusalReason(name, detail string) string {
	return fmt.Sprintf("no eligible execution host with known capacity prediction (%s: %s)", name, detail)
}

func placementLocalityStrictRefusalReason(name, detail string) string {
	return fmt.Sprintf("no eligible execution host with known locality/cost inputs (%s: %s)", name, detail)
}

func placementHostPinNotRegisteredReason(pin string) string {
	return fmt.Sprintf("explicit host override %q rejected: not_registered", pin)
}

func placementHostPinIneligibleReason(pin, reasonCode, detail string) string {
	reason := fmt.Sprintf("explicit host override %q rejected: %s", pin, reasonCode)
	if detail != "" {
		reason += " (" + detail + ")"
	}
	return reason
}
