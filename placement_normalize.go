package main

// Deterministic request normalization for placement scoring.
//
// Labels, host lists, affinity terms, and inputs are trimmed, deduplicated,
// and sorted so map/slice insertion order never leaks into decisions.

import (
	"fmt"
	"sort"
	"strings"
)

type placementInput struct {
	Digest    string
	SizeBytes int64
}

type placementNormalizedRequest struct {
	req            PlacementRequest
	requiredLabels []string
	requireLabels  []string
	avoidList      []string
	avoidSet       map[string]struct{}
	hardTerms      []PlacementAffinityTerm
	softTerms      []PlacementAffinityTerm
	inputs         []placementInput
	inputBytes     int64
	referenceHosts map[string]string
}

func placementNormalizeLabels(in []string) []string {
	set := map[string]struct{}{}
	var out []string
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if _, ok := set[l]; ok {
			continue
		}
		set[l] = struct{}{}
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

func placementNormalizeHostList(in []string) []string {
	return placementNormalizeLabels(in)
}

func placementCanonicalKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	k = strings.ReplaceAll(k, "-", "_")
	switch k {
	case "host", "prefer_host", "preferred_host", "required_host":
		return "prefer_host"
	case "avoid_host", "avoidhost", "anti_host", "anti_affinity_host":
		return "avoid_host"
	case "label", "prefer_label", "preferred_label", "required_label":
		return "prefer_label"
	case "avoid_label", "avoidlabel", "anti_label":
		return "avoid_label"
	case "colocate", "co_locate", "colocated":
		return "colocate"
	case "spread":
		return "spread"
	default:
		return k
	}
}

func placementNormalizeTerms(in []PlacementAffinityTerm) []PlacementAffinityTerm {
	type key struct{ kind, target string }
	seen := map[key]struct{}{}
	var out []PlacementAffinityTerm
	for _, t := range in {
		t.Kind = placementCanonicalKind(t.Kind)
		t.Target = strings.TrimSpace(t.Target)
		if t.Kind == "" || t.Target == "" {
			continue
		}
		k := key{t.Kind, t.Target}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func placementBuildInputs(files []PlacementInputFile) ([]placementInput, int64) {
	seen := map[string]int64{}
	for i, f := range files {
		if f.SizeBytes < 0 {
			continue
		}
		key := f.Digest
		if key == "" {
			key = fmt.Sprintf("#%d", i)
		}
		if prev, ok := seen[key]; !ok || f.SizeBytes > prev {
			seen[key] = f.SizeBytes
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]placementInput, 0, len(keys))
	var total int64
	for _, k := range keys {
		in := placementInput{SizeBytes: seen[k]}
		if !strings.HasPrefix(k, "#") {
			in.Digest = k
		}
		out = append(out, in)
		total += in.SizeBytes
	}
	return out, total
}

func placementNormalizeRequest(req PlacementRequest) placementNormalizedRequest {
	requireLabels := placementNormalizeLabels(req.RequireLabels)
	combined := append(append([]string{}, req.RequiredLabels...), requireLabels...)
	requiredLabels := placementNormalizeLabels(combined)
	avoidList := placementNormalizeHostList(req.AvoidHosts)
	avoidSet := map[string]struct{}{}
	for _, h := range avoidList {
		avoidSet[h] = struct{}{}
	}
	inputs, inputBytes := placementBuildInputs(req.InputFiles)
	refs := make(map[string]string, len(req.ReferenceHosts))
	for k, v := range req.ReferenceHosts {
		refs[k] = v
	}
	return placementNormalizedRequest{
		req:            req,
		requiredLabels: requiredLabels,
		requireLabels:  requireLabels,
		avoidList:      avoidList,
		avoidSet:       avoidSet,
		hardTerms:      placementNormalizeTerms(req.RequiredAffinity),
		softTerms:      placementNormalizeTerms(req.SoftAffinity),
		inputs:         inputs,
		inputBytes:     inputBytes,
		referenceHosts: refs,
	}
}

func placementIsLocalDefault(n *placementNormalizedRequest) bool {
	return len(n.requiredLabels) == 0 && n.req.GPURequest <= 0 && strings.TrimSpace(n.req.HostPin) == ""
}
