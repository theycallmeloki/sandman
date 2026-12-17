package execution

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlanRejectsEveryUnsafeHistoricalSideEffectAndCacheOverride(t *testing.T) {
	base := testBuildInput(ModeReplay)
	build := func(t *testing.T) Plan {
		t.Helper()
		p, err := BuildReplayPlan(base)
		if err != nil {
			t.Fatalf("replay fixture: %v", err)
		}
		return p
	}
	sideEffectCases := []struct {
		name   string
		mutate func(*SideEffects)
	}{
		{"egress", func(s *SideEffects) { s.Egress = true }},
		{"downstream", func(s *SideEffects) { s.Downstream = true }},
		{"liveDedup", func(s *SideEffects) { s.LiveDedup = true }},
		{"stats", func(s *SideEffects) { s.Stats = true }},
		{"health", func(s *SideEffects) { s.Health = true }},
	}
	for _, tc := range sideEffectCases {
		t.Run("historical-"+tc.name, func(t *testing.T) {
			p := build(t)
			tc.mutate(&p.SideEffects)
			if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "must disable egress, downstream, liveDedup, stats, and health") {
				t.Fatalf("Validate error = %v, want historical shape rejection", err)
			}
		})
	}
	cacheCases := []struct {
		name   string
		mutate func(*Plan)
		want   string
	}{
		{"cache-live", func(p *Plan) { p.CachePolicy.Mode = CachePolicyLive }, `cachePolicy.mode "live" must be "isolated-historical"`},
		{"cache-none", func(p *Plan) { p.CachePolicy.Mode = CachePolicyNone }, `cachePolicy.mode "none" must be "isolated-historical"`},
		{"cache-unknown", func(p *Plan) { p.CachePolicy.Mode = "mystery" }, `cachePolicy.mode "mystery" must be "isolated-historical"`},
		{"cache-empty-namespace", func(p *Plan) { p.CachePolicy.Namespace = "" }, `cachePolicy.namespace "" must be "replay-job-orig-1"`},
		{"cache-wrong-namespace", func(p *Plan) { p.CachePolicy.Namespace = "live" }, `cachePolicy.namespace "live" must be "replay-job-orig-1"`},
	}
	for _, tc := range cacheCases {
		t.Run("historical-"+tc.name, func(t *testing.T) {
			p := build(t)
			tc.mutate(&p)
			if err := p.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}

	// Strict parsing rejects a serialized historical plan that enables a
	// live side effect or points at the live cache policy.
	valid, err := BuildReplayPlan(base)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(map[string]any){
		func(obj map[string]any) {
			obj["sideEffects"].(map[string]any)["egress"] = true
		},
		func(obj map[string]any) {
			obj["sideEffects"].(map[string]any)["liveDedup"] = true
		},
		func(obj map[string]any) {
			obj["cachePolicy"].(map[string]any)["mode"] = CachePolicyLive
		},
	} {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		mutate(obj)
		b, _ := json.Marshal(obj)
		if _, err := ParsePlan(b); err == nil {
			t.Fatalf("ParsePlan accepted unsafe historical plan: %s", b)
		}
	}
}

func TestPlanRejectsLiveSideEffectOverridesFromModeDefaults(t *testing.T) {
	modes := []PlanMode{ModeNormal, ModeManual, ModeTransaction, ModeService, ModeSpout}
	for _, mode := range modes {
		t.Run(string(mode), func(t *testing.T) {
			base := testBuildInput(mode)
			p, err := BuildPlan(mode, base)
			if err != nil {
				t.Fatalf("fixture %s: %v", mode, err)
			}
			want := p.SideEffects
			fields := []struct {
				name string
				set  func(*SideEffects, bool)
			}{
				{"egress", func(s *SideEffects, v bool) { s.Egress = v }},
				{"downstream", func(s *SideEffects, v bool) { s.Downstream = v }},
				{"liveDedup", func(s *SideEffects, v bool) { s.LiveDedup = v }},
				{"stats", func(s *SideEffects, v bool) { s.Stats = v }},
				{"health", func(s *SideEffects, v bool) { s.Health = v }},
			}
			for _, f := range fields {
				bad := p
				cur := map[string]bool{
					"egress": want.Egress, "downstream": want.Downstream, "liveDedup": want.LiveDedup,
					"stats": want.Stats, "health": want.Health,
				}[f.name]
				f.set(&bad.SideEffects, !cur)
				if err := bad.Validate(); err == nil {
					t.Fatalf("%s %s override validated: %+v", mode, f.name, bad.SideEffects)
				}
			}
			bad := p
			bad.CachePolicy.Namespace = "isolated"
			if err := bad.Validate(); err == nil {
				t.Fatalf("%s live plan accepted a cache namespace", mode)
			}
		})
	}
}
