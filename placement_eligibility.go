package main

// Placement eligibility: hard constraints and refusal evidence.
//
// Eligibility checks are pure and fail closed on missing/stale freshness,
// missing capacity, unsatisfied required affinity, and explicit avoids.
// Administrative overrides (disable/drain) are applied by EvaluatePlacement
// before these constraints; both can only shrink the eligible set.

import (
	"fmt"
	"strconv"
	"strings"
)

type placementFailure struct {
	Name      string
	Detail    string
	Observed  string
	Requested string
	Source    string
}

func placementHostHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func placementTermSatisfied(h PlacementHost, term PlacementAffinityTerm, refs map[string]string) bool {
	switch term.Kind {
	case "prefer_host":
		return h.Name == term.Target
	case "avoid_host":
		return h.Name != term.Target
	case "prefer_label":
		return placementHostHasLabel(h.Labels, term.Target)
	case "avoid_label":
		return !placementHostHasLabel(h.Labels, term.Target)
	case "colocate":
		ref := refs[term.Target]
		return ref != "" && h.Name == ref
	case "spread":
		ref := refs[term.Target]
		return ref == "" || h.Name != ref
	default:
		return false
	}
}

func placementTermIsAvoid(kind string) bool {
	return kind == "avoid_host" || kind == "avoid_label"
}

func checkPlacementHard(a *placementHostAnalysis, n *placementNormalizedRequest, policy PlacementPolicy) []placementFailure {
	var fs []placementFailure
	h := a.host

	if !a.heartbeatFresh {
		detail := "heartbeat missing"
		observed := "missing"
		if a.heartbeatAgeKnown {
			detail = fmt.Sprintf("heartbeat age %s > ttl %s", placementDurationText(a.heartbeatAge), placementDurationText(policy.HeartbeatTTL))
			observed = placementDurationText(a.heartbeatAge)
		}
		fs = append(fs, placementFailure{Name: "stale_heartbeat", Detail: detail, Observed: observed, Requested: placementDurationText(policy.HeartbeatTTL)})
	}
	if a.healthState == "unhealthy" {
		fs = append(fs, placementFailure{Name: "unhealthy", Detail: "worker reported health unhealthy", Observed: "unhealthy", Requested: "healthy or degraded"})
	}

	var missingLabels []string
	for _, want := range n.requiredLabels {
		if !placementHostHasLabel(h.Labels, want) {
			missingLabels = append(missingLabels, want)
		}
	}
	if len(missingLabels) > 0 {
		source := ""
		if len(n.requireLabels) > 0 {
			for _, l := range missingLabels {
				for _, rl := range n.requireLabels {
					if l == rl {
						source = "job"
					}
				}
			}
		}
		fs = append(fs, placementFailure{
			Name:      "label_mismatch",
			Detail:    "missing required placement label(s): " + strings.Join(missingLabels, ", "),
			Observed:  strings.Join(placementNormalizeLabels(h.Labels), ","),
			Requested: strings.Join(n.requiredLabels, ","),
			Source:    source,
		})
	}

	wantGPU := n.req.GPURequest
	if wantGPU < 0 {
		wantGPU = 0
	}
	if a.freeGPUs < wantGPU {
		fs = append(fs, placementFailure{
			Name:      "insufficient_gpus",
			Detail:    fmt.Sprintf("requires %d free GPUs; worker has %d of %d free", wantGPU, a.freeGPUs, len(h.Gpus)),
			Observed:  strconv.Itoa(a.freeGPUs),
			Requested: strconv.Itoa(wantGPU),
		})
	}

	type capacityDim struct {
		name     string
		cap      int64
		reserved int64
		request  int64
	}
	dims := []capacityDim{
		{name: "cpu", cap: h.CPUCapacityMillis, reserved: h.ReservedCPUMillis, request: maxInt64(n.req.CPURequestMillis, 0)},
		{name: "memory", cap: h.MemoryCapacityBytes, reserved: h.ReservedMemoryBytes, request: maxInt64(n.req.MemoryRequestBytes, 0)},
		{name: "disk", cap: h.DiskCapacityBytes, reserved: h.ReservedDiskBytes, request: maxInt64(n.req.DiskRequestBytes, 0)},
	}
	for _, d := range dims {
		if d.cap <= 0 || !a.metricsFresh {
			continue
		}
		remaining := d.cap - d.reserved
		if d.request > 0 && remaining < d.request {
			fs = append(fs, placementFailure{
				Name:      "insufficient_" + d.name,
				Detail:    fmt.Sprintf("remaining %s %d < requested %d", d.name, remaining, d.request),
				Observed:  strconv.FormatInt(remaining, 10),
				Requested: strconv.FormatInt(d.request, 10),
			})
		}
	}
	if n.req.RequireCapacity {
		var stale, missing []string
		for _, d := range dims {
			if d.request <= 0 {
				continue
			}
			if d.cap <= 0 {
				missing = append(missing, d.name)
			} else if !a.metricsFresh {
				stale = append(stale, d.name)
			}
		}
		if len(stale) > 0 {
			fs = append(fs, placementFailure{Name: "capacity_stale", Detail: "capacity metric stale for " + strings.Join(stale, ", "), Observed: "stale", Requested: "fresh capacity"})
		} else if len(missing) > 0 {
			fs = append(fs, placementFailure{Name: "capacity_unknown", Detail: "capacity unknown for " + strings.Join(missing, ", "), Observed: "unknown", Requested: "advertised capacity"})
		}
	}

	for _, term := range n.hardTerms {
		if placementTermSatisfied(h, term, n.referenceHosts) {
			continue
		}
		name := "required_affinity_violated"
		if placementTermIsAvoid(term.Kind) {
			name = "required_anti_affinity_violated"
		}
		fs = append(fs, placementFailure{
			Name:      name,
			Detail:    fmt.Sprintf("required affinity %s:%s not satisfied", term.Kind, term.Target),
			Observed:  h.Name,
			Requested: term.Kind + ":" + term.Target,
		})
	}

	if _, avoid := n.avoidSet[h.Name]; avoid {
		fs = append(fs, placementFailure{
			Name:      "avoid_host",
			Detail:    "host is listed in avoidHosts",
			Observed:  h.Name,
			Requested: strings.Join(n.avoidList, ","),
			Source:    "job",
		})
	}
	return fs
}

func placementRejectedFromFailures(name string, fs []placementFailure) PlacementRejectedCandidate {
	r := PlacementRejectedCandidate{Name: name, Reasons: make([]string, 0, len(fs))}
	for _, f := range fs {
		r.Reasons = append(r.Reasons, f.Name)
	}
	if len(fs) > 0 {
		f := fs[0]
		r.FailedConstraint = f.Name
		r.Observed = f.Observed
		r.Requested = f.Requested
		r.OverrideSource = f.Source
		r.Detail = f.Detail
	}
	return r
}
