package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/capacity"
	"sandman/internal/placement"
	"sandman/internal/stateinventory"
)

func localityTestConfig(strict bool) client.CapacityConfig {
	cfg := capacity.DefaultConfig()
	loc := &client.CapacityLocalityConfig{
		Enabled:       true,
		Mode:          client.CapacityLocalityAdvisory,
		PreferredZone: "zone-a",
		HostZones:     map[string]string{"worker-a": "zone-a", "worker-b": "zone-b"},
	}
	if strict {
		loc.Mode = client.CapacityLocalityStrict
	}
	cfg.Scheduling = client.CapacitySchedulingConfig{
		PolicyVersion:  client.CapacitySchedulingV3,
		PredictionMode: client.CapacityPredictionAdvisory,
		Locality:       loc,
	}
	return cfg
}

func localityTestPolicy(cfg client.CapacityConfig) placement.Policy {
	return placement.PolicyForCapacity(30*time.Second, cfg)
}

func localityTestPlan(t *testing.T, c *placement.Candidate) *client.PlacementLocalityPlan {
	t.Helper()
	if c == nil || c.Factors == nil || c.Factors.Locality == nil {
		t.Fatalf("candidate %+v missing locality plan", c)
	}
	return c.Factors.Locality
}

func localityPathByName(t *testing.T, p *client.PlacementLocalityPlan, name string) client.PlacementTransferPath {
	t.Helper()
	for _, path := range p.Paths {
		if path.Name == name {
			return path
		}
	}
	t.Fatalf("locality plan missing path %q: %+v", name, p.Paths)
	return client.PlacementTransferPath{}
}

func TestPlacementLocalityPolicyV3CachePlanAndReduction(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("locality-cache-input")
	const inputSize = int64(100 * placementTestMiB)
	baselineHost := func(name string, cache bool) placement.Host {
		return placementTestHost(at, placement.Host{
			Name: name, Labels: []string{"batch"},
			CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
			MaxInFlight: 4, LinkBytesPerSec: 100 * placementTestMiB,
			CacheEnabled: cache, CacheDigests: []string{digest},
			Health: "healthy",
		})
	}
	hosts := []placement.Host{baselineHost("plain", false), baselineHost("cached", true)}
	req := placement.Request{
		JobID: "job-locality-cache", Pipeline: "pipe", RequiredLabels: []string{"batch"},
		InputFiles: []placement.InputFile{{Digest: digest, SizeBytes: inputSize}},
	}
	cfg := localityTestConfig(false)
	cfg.Scheduling.Locality.PreferredZone = ""
	cfg.Scheduling.Locality.HostZones = nil
	policy := localityTestPolicy(cfg)
	dec := placement.Evaluate(hosts, req, at, policy)
	if dec.ScoringPolicyVersion != placement.PolicyVersionV3 || dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "cached" {
		t.Fatalf("v3 cache decision = mode %s chosen %+v", dec.Mode, dec.Chosen)
	}
	cached := placementCandidateByName(t, dec, "cached")
	plain := placementCandidateByName(t, dec, "plain")
	cp := localityTestPlan(t, &cached)
	pp := localityTestPlan(t, &plain)
	if cp.Measurement != placement.LocalityMeasurementModeled || cp.Observed || !strings.Contains(cp.Caveat, "not an observed transfer measurement") {
		t.Fatalf("modeled labels = %+v", cp)
	}
	if cp.PolicyVersion != placement.LocalityCostModelPolicyV1 || len(cp.Paths) != 3 {
		t.Fatalf("plan bounded paths = %+v", cp)
	}
	cachePath := localityPathByName(t, cp, "worker_cache")
	if cachePath.Status != "planned" || cachePath.Bytes != inputSize || cachePath.TransferBytes != 0 {
		t.Fatalf("cache path = %+v", cachePath)
	}
	controlPath := localityPathByName(t, cp, "control_plane_stream")
	if controlPath.Status != "fallback" || controlPath.Bytes != 0 || controlPath.TransferBytes != 0 || controlPath.Reason != "not_needed" {
		t.Fatalf("cached control path = %+v", controlPath)
	}
	if cp.BaselineBytes != inputSize || cp.ModeledBytes != 0 || cp.ModeledBytesSaved != inputSize ||
		cp.ModeledControlPlaneBytes != 0 || cp.ModeledControlPlaneBytesSaved != inputSize ||
		cp.ModeledBytesReductionBasisPoints != 10000 || cp.ModeledTimeReductionBasisPoints != 10000 ||
		cp.ModeledSecondsSaved <= 0 || cp.BaselineSeconds != 1 || cp.ModeledSeconds != 0 {
		t.Fatalf("cache reduction plan = %+v", cp)
	}
	if pp.Inputs.CacheHint != "disabled" || pp.Inputs.ObjectStoreHint != "disabled" ||
		localityPathByName(t, pp, "worker_cache").Reason != "cache_disabled" ||
		localityPathByName(t, pp, "control_plane_stream").Status != "planned" ||
		pp.ModeledBytesSaved != 0 || pp.ModeledSecondsSaved != 0 ||
		pp.ModeledControlPlaneBytes != inputSize {
		t.Fatalf("plain failure-conservative plan = %+v", pp)
	}
	// Transfer factor carries the modeled cost evidence and uses the modeled
	// seconds for scoring.
	if cached.Factors.Transfer.Measurement != placement.LocalityMeasurementModeled ||
		cached.Factors.Transfer.ModeledBytesSaved != inputSize ||
		cached.Factors.Transfer.Seconds != 0 ||
		cached.Factors.Transfer.Points != 150 {
		t.Fatalf("cached transfer factor = %+v", cached.Factors.Transfer)
	}
	// No input digest leaks into persisted explain JSON, and v1 remains
	// byte-shape compatible (no locality evidence).
	raw, _ := json.Marshal(dec)
	text := string(raw)
	for _, want := range []string{
		`"scoringPolicyVersion":"placement-policy-v3"`,
		`"measurement":"modeled"`, `"observed":false`, `"locality"`,
		`"worker_cache"`, `"modeledBytesSaved"`, `"caveat"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("v3 JSON missing %s: %s", want, text)
		}
	}
	if strings.Contains(text, digest) {
		t.Fatalf("v3 decision leaked input digest: %s", text)
	}
	v1Policy := placement.PolicyForCapacity(30*time.Second, capacity.DefaultConfig())
	if v1Policy.Version != placement.PolicyVersionV1 || v1Policy.LocalityEnabled {
		t.Fatalf("default policy changed: %+v", v1Policy)
	}
	v1 := placement.Evaluate(hosts, req, at, v1Policy)
	v1Raw, _ := json.Marshal(v1)
	if strings.Contains(string(v1Raw), `"locality"`) || strings.Contains(string(v1Raw), `"measurement":"modeled"`) {
		t.Fatalf("default v1 placement shape changed: %s", v1Raw)
	}
	if v1.ScoringPolicyVersion != placement.PolicyVersionV1 || v1.Chosen == nil || v1.Chosen.Name != "cached" {
		t.Fatalf("v1 decision = %+v", v1)
	}
}

func TestPlacementLocalityPolicyV3SharedStoreHintAndLocalityTieBreak(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("locality-shared-input")
	const inputSize = int64(100 * placementTestMiB)
	host := func(name string) placement.Host {
		return placementTestHost(at, placement.Host{
			Name: name, Labels: []string{"batch"},
			LinkBytesPerSec: 100 * placementTestMiB, Health: "healthy",
		})
	}
	cfg := localityTestConfig(false)
	cfg.Scheduling.Locality.PreferredZone = ""
	cfg.Scheduling.Locality.HostZones = nil
	req := placement.Request{
		JobID: "job-locality-shared", Pipeline: "pipe", RequiredLabels: []string{"batch"},
		InputFiles: []placement.InputFile{{Digest: digest, SizeBytes: inputSize}},
		ObjectStore: &placement.ObjectStoreHint{
			Enabled: true, Available: true, CoverageKnown: true,
			CoveredDigests: []string{digest}, Source: "configured",
			ObservedAt: at, ReadRateBytesPerSec: 500 * placementTestMiB,
		},
	}
	dec := placement.Evaluate([]placement.Host{host("worker-a")}, req, at, localityTestPolicy(cfg))
	if dec.Chosen == nil || dec.Chosen.Name != "worker-a" {
		t.Fatalf("shared chosen = %+v", dec.Chosen)
	}
	p := localityTestPlan(t, dec.Chosen)
	shared := localityPathByName(t, p, "shared_object_store")
	if p.Inputs.ObjectStoreHint != "available" || shared.Status != "planned" ||
		shared.Bytes != inputSize || shared.TransferBytes != inputSize ||
		shared.RateBytesPerSec != 500*placementTestMiB || shared.RateSource != "configured" ||
		shared.SecondsExact != "1/5" || shared.EstimateSource != placement.LocalityMeasurementModeled {
		t.Fatalf("shared path = %+v inputs=%+v", shared, p.Inputs)
	}
	control := localityPathByName(t, p, "control_plane_stream")
	if control.Status != "fallback" || control.Bytes != 0 {
		t.Fatalf("shared control path = %+v", control)
	}
	if p.ModeledControlPlaneBytes != 0 || p.ModeledControlPlaneBytesSaved != inputSize ||
		p.ModeledBytes != inputSize || p.ModeledBytesSaved != 0 ||
		p.BaselineSeconds != 1 || p.ModeledSeconds != 0.2 ||
		p.ModeledSecondsSavedExact != "4/5" || p.ModeledTimeReductionBasisPoints != 8000 {
		t.Fatalf("shared cost model = %+v", p)
	}

	// Locality hint tie-break: equal scores, matching fresh configured zone
	// wins deterministically over the lexicographically earlier host.
	cfg = localityTestConfig(false)
	policy := localityTestPolicy(cfg)
	emptyReq := placement.Request{
		JobID: "job-locality-zone", Pipeline: "pipe", RequiredLabels: []string{"batch"},
		LocalityHints: []placement.LocalityHint{
			{Kind: "host_zone", Host: "worker-a", Zone: "zone-a", Source: "configured"},
			{Kind: "host_zone", Host: "worker-b", Zone: "zone-b", Source: "configured"},
		},
	}
	tie := placement.Evaluate([]placement.Host{host("worker-b"), host("worker-a")}, emptyReq, at, policy)
	if tie.Chosen == nil || tie.Chosen.Name != "worker-a" || tie.Chosen.DecidedBy != placementDecidedByLocality {
		t.Fatalf("locality tie chosen = %+v", tie.Chosen)
	}
	if !tie.TieBreak.Applied || tie.TieBreak.Step != placementDecidedByLocality ||
		tie.TieBreak.WinnerValues == nil || !tie.TieBreak.WinnerValues.LocalityMatch ||
		tie.TieBreak.RunnerValues == nil || tie.TieBreak.RunnerValues.LocalityMatch {
		t.Fatalf("locality tieBreak = %+v", tie.TieBreak)
	}
	zoneA := placementCandidateByName(t, tie, "worker-a")
	zoneB := placementCandidateByName(t, tie, "worker-b")
	if localityTestPlan(t, &zoneA).Inputs.LocalityHint != "matched" ||
		localityTestPlan(t, &zoneA).Inputs.LocalityZone != "zone-a" ||
		localityTestPlan(t, &zoneB).Inputs.LocalityHint != "unmatched" {
		t.Fatalf("locality inputs a=%+v b=%+v", localityTestPlan(t, &zoneA).Inputs, localityTestPlan(t, &zoneB).Inputs)
	}
	// Reverse host and hint insertion order: identical JSON.
	revReq := emptyReq
	revReq.LocalityHints = []placement.LocalityHint{emptyReq.LocalityHints[1], emptyReq.LocalityHints[0]}
	rev := placement.Evaluate([]placement.Host{host("worker-a"), host("worker-b")}, revReq, at, policy)
	b1, _ := json.Marshal(tie)
	b2, _ := json.Marshal(rev)
	if string(b1) != string(b2) {
		t.Fatalf("locality decision depends on input order:\n%s\n%s", b1, b2)
	}

	// A measured hint must be fresh; a stale measured hint never overrides
	// the configured zone or grants a match.
	staleReq := emptyReq
	staleReq.LocalityHints = []placement.LocalityHint{
		{Kind: "host_zone", Host: "worker-b", Zone: "zone-a", Source: "measured", ObservedAt: at.Add(-5 * time.Minute)},
	}
	stale := placement.Evaluate([]placement.Host{host("worker-b"), host("worker-a")}, staleReq, at, policy)
	if stale.Chosen == nil || stale.Chosen.Name != "worker-a" {
		t.Fatalf("stale measured locality chosen = %+v", stale.Chosen)
	}
	if got := func() string {
		c := placementCandidateByName(t, stale, "worker-b")
		return localityTestPlan(t, &c).Inputs.LocalityHint
	}(); got != "unmatched" {
		t.Fatalf("stale measured locality must not override configured zone: status = %q", got)
	}
}

func TestPlacementLocalityPolicyV3FailClosedAndStrictRefusal(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("locality-failclosed-input")
	const inputSize = int64(10 * placementTestMiB)
	req := placement.Request{
		JobID: "job-locality-fail", Pipeline: "pipe", RequiredLabels: []string{"batch"},
		InputFiles: []placement.InputFile{{Digest: digest, SizeBytes: inputSize}},
	}
	advisory := localityTestConfig(false)
	advisory.Scheduling.Locality.PreferredZone = ""
	advisory.Scheduling.Locality.HostZones = nil
	strict := localityTestConfig(true)
	strict.Scheduling.Locality.PreferredZone = ""
	strict.Scheduling.Locality.HostZones = nil

	t.Run("stale cache degrades to control-plane without optimistic savings", func(t *testing.T) {
		host := placementTestHost(at, placement.Host{
			Name: "stale-cache", Labels: []string{"batch"}, LinkBytesPerSec: 100 * placementTestMiB,
			CacheEnabled: true, CacheDigests: []string{digest},
			CacheReportedAt: at.Add(-5 * time.Minute), Health: "healthy",
		})
		dec := placement.Evaluate([]placement.Host{host}, req, at, localityTestPolicy(advisory))
		if dec.Chosen == nil || dec.Chosen.Name != "stale-cache" {
			t.Fatalf("advisory stale cache decision = %+v", dec)
		}
		p := localityTestPlan(t, dec.Chosen)
		if p.Inputs.CacheHint != "stale" || localityPathByName(t, p, "worker_cache").Status != "unavailable" ||
			localityPathByName(t, p, "worker_cache").Reason != "cache_stale" ||
			localityPathByName(t, p, "control_plane_stream").Status != "planned" ||
			p.ModeledBytesSaved != 0 || p.ModeledSecondsSaved != 0 ||
			dec.Chosen.Factors.Cache.CacheStatus != "stale" || dec.Chosen.Factors.Cache.CachedBytes != 0 {
			t.Fatalf("stale cache plan = %+v factor=%+v", p, dec.Chosen.Factors.Cache)
		}
		// Strict mode refuses a stale cache report instead of assuming a miss.
		sdec := placement.Evaluate([]placement.Host{host}, req, at, localityTestPolicy(strict))
		if sdec.Mode != "unplaceable" || sdec.Chosen != nil || len(sdec.RejectedCandidates) != 1 ||
			sdec.RejectedCandidates[0].FailedConstraint != "locality_stale" ||
			!strings.Contains(sdec.WaitingReason, "locality_stale") {
			t.Fatalf("strict stale cache = %+v", sdec)
		}
	})

	t.Run("stale and missing link rates fail closed", func(t *testing.T) {
		stale := placementTestHost(at, placement.Host{
			Name: "stale-link", Labels: []string{"batch"}, LinkBytesPerSec: 500 * placementTestMiB,
			MetricsReportedAt: at.Add(-5 * time.Minute), Health: "healthy",
		})
		dec := placement.Evaluate([]placement.Host{stale}, req, at, localityTestPolicy(advisory))
		if dec.Chosen == nil {
			t.Fatalf("advisory stale link decision = %+v", dec)
		}
		p := localityTestPlan(t, dec.Chosen)
		if p.Inputs.WorkerHint != "stale" || !p.Inputs.BaselineRateStale ||
			p.Inputs.BaselineRateSource != "default" || p.Inputs.BaselineRateBytesPerSec != 100*placementTestMiB ||
			localityPathByName(t, p, "control_plane_stream").Reason != "host_rate_stale_default_used" ||
			dec.Chosen.Factors.Transfer.RateSource != "default" || !dec.Chosen.Factors.Transfer.Stale {
			t.Fatalf("stale link plan = %+v transfer=%+v", p, dec.Chosen.Factors.Transfer)
		}
		sdec := placement.Evaluate([]placement.Host{stale}, req, at, localityTestPolicy(strict))
		if sdec.Mode != "unplaceable" || len(sdec.RejectedCandidates) != 1 ||
			sdec.RejectedCandidates[0].FailedConstraint != "locality_stale" ||
			sdec.RejectedCandidates[0].Observed != "stale" || sdec.RejectedCandidates[0].Requested != "fresh link metric" {
			t.Fatalf("strict stale link = %+v", sdec)
		}
		missing := placementTestHost(at, placement.Host{Name: "missing-link", Labels: []string{"batch"}, Health: "healthy"})
		sdec = placement.Evaluate([]placement.Host{missing}, req, at, localityTestPolicy(strict))
		if sdec.Mode != "unplaceable" || len(sdec.RejectedCandidates) != 1 ||
			sdec.RejectedCandidates[0].FailedConstraint != "locality_unknown" ||
			sdec.RejectedCandidates[0].Observed != "unknown" {
			t.Fatalf("strict missing link = %+v", sdec)
		}
	})

	t.Run("stale or invalid locality hints refuse in strict mode", func(t *testing.T) {
		host := placementTestHost(at, placement.Host{
			Name: "worker-a", Labels: []string{"batch"}, LinkBytesPerSec: 100 * placementTestMiB, Health: "healthy",
		})
		cfg := localityTestConfig(true)
		cfg.Scheduling.Locality.HostZones = nil
		cfg.Scheduling.Locality.PreferredZone = "zone-a"
		policy := localityTestPolicy(cfg)
		staleReq := req
		staleReq.LocalityHints = []placement.LocalityHint{{
			Kind: "host_zone", Host: "worker-a", Zone: "zone-a", Source: "measured", ObservedAt: at.Add(-5 * time.Minute),
		}}
		dec := placement.Evaluate([]placement.Host{host}, staleReq, at, policy)
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 ||
			dec.RejectedCandidates[0].FailedConstraint != "locality_stale" {
			t.Fatalf("strict stale locality = %+v", dec)
		}
		invalidReq := req
		invalidReq.LocalityHints = []placement.LocalityHint{{
			Kind: "host_zone", Host: "worker-a", Zone: "zone-a", Source: "gossip",
		}}
		dec = placement.Evaluate([]placement.Host{host}, invalidReq, at, policy)
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 ||
			dec.RejectedCandidates[0].FailedConstraint != "locality_unknown" {
			t.Fatalf("strict invalid locality = %+v", dec)
		}
		// Advisory mode ignores stale hints fail-closed and never grants a
		// locality match.
		advisoryCfg := localityTestConfig(false)
		advisoryCfg.Scheduling.Locality.HostZones = nil
		advisoryCfg.Scheduling.Locality.PreferredZone = "zone-a"
		adec := placement.Evaluate([]placement.Host{host}, staleReq, at, localityTestPolicy(advisoryCfg))
		if adec.Chosen == nil || localityTestPlan(t, adec.Chosen).Inputs.LocalityHint != "stale" ||
			localityTestPlan(t, adec.Chosen).LocalityMatch {
			t.Fatalf("advisory stale locality = %+v", adec)
		}
	})

	t.Run("object-store hint unknown, stale, slower, or uncovered falls back", func(t *testing.T) {
		host := placementTestHost(at, placement.Host{
			Name: "worker-a", Labels: []string{"batch"}, LinkBytesPerSec: 100 * placementTestMiB,
			CacheEnabled: true, CacheDigests: []string{digest}, Health: "healthy",
		})
		cases := []struct {
			name   string
			hint   *placement.ObjectStoreHint
			status string
			reason string
		}{
			{"coverage_unknown", &placement.ObjectStoreHint{Enabled: true, Available: true, CoverageKnown: false, Source: "configured", ObservedAt: at, ReadRateBytesPerSec: 500 * placementTestMiB}, "unknown", "coverage_unknown"},
			{"stale_hint", &placement.ObjectStoreHint{Enabled: true, Available: true, CoverageKnown: true, CoveredDigests: []string{digest}, Source: "measured", ObservedAt: at.Add(-5 * time.Minute), ReadRateBytesPerSec: 500 * placementTestMiB}, "stale", "hint_stale"},
			{"unavailable", &placement.ObjectStoreHint{Enabled: true, Available: false, Source: "configured", ObservedAt: at, Reason: "worker_direct_read_unsupported"}, "unavailable", "worker_direct_read_unsupported"},
			{"missing_rate", &placement.ObjectStoreHint{Enabled: true, Available: true, CoverageKnown: true, CoveredDigests: []string{digest}, Source: "configured", ObservedAt: at}, "unknown", "rate_unknown"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := req
				r.ObjectStore = tc.hint
				// Disable cache so the control-plane path carries the bytes.
				h := host
				h.CacheEnabled = false
				h.CacheDigests = nil
				dec := placement.Evaluate([]placement.Host{h}, r, at, localityTestPolicy(advisory))
				if dec.Chosen == nil {
					t.Fatalf("advisory %s decision = %+v", tc.name, dec)
				}
				p := localityTestPlan(t, dec.Chosen)
				shared := localityPathByName(t, p, "shared_object_store")
				if p.Inputs.ObjectStoreHint != tc.status || shared.Status != "unavailable" ||
					shared.Reason != tc.reason || p.ModeledControlPlaneBytes != inputSize ||
					p.ModeledControlPlaneBytesSaved != 0 || p.ModeledSecondsSaved != 0 {
					t.Fatalf("object-store %s plan = %+v path=%+v", tc.name, p, shared)
				}
				if tc.status != "unavailable" {
					sdec := placement.Evaluate([]placement.Host{h}, r, at, localityTestPolicy(strict))
					wantCode := "locality_unknown"
					if tc.status == "stale" {
						wantCode = "locality_stale"
					}
					if sdec.Mode != "unplaceable" || len(sdec.RejectedCandidates) != 1 ||
						sdec.RejectedCandidates[0].FailedConstraint != wantCode {
						t.Fatalf("strict %s = %+v want %s", tc.name, sdec, wantCode)
					}
				}
			})
		}
		// A covered, fresh hint slower than the control-plane baseline is
		// rejected fail-closed rather than regressing modeled time.
		r := req
		r.ObjectStore = &placement.ObjectStoreHint{
			Enabled: true, Available: true, CoverageKnown: true, CoveredDigests: []string{digest},
			Source: "configured", ObservedAt: at, ReadRateBytesPerSec: 50 * placementTestMiB,
		}
		h := host
		h.CacheEnabled = false
		dec := placement.Evaluate([]placement.Host{h}, r, at, localityTestPolicy(advisory))
		p := localityTestPlan(t, dec.Chosen)
		if shared := localityPathByName(t, p, "shared_object_store"); shared.Status != "unavailable" ||
			shared.Reason != "slower_than_baseline" || p.ModeledControlPlaneBytes != inputSize {
			t.Fatalf("slower shared path = %+v", shared)
		}
	})

	t.Run("hard constraints still precede strict locality refusal", func(t *testing.T) {
		drained := placementTestHost(at, placement.Host{
			Name: "drained", Labels: []string{"batch"}, LinkBytesPerSec: 100 * placementTestMiB,
			Health: "healthy", Drained: true,
		})
		dec := placement.Evaluate([]placement.Host{drained}, req, at, localityTestPolicy(strict))
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 ||
			dec.RejectedCandidates[0].FailedConstraint != "admin_drained" {
			t.Fatalf("drained strict decision = %+v", dec)
		}
		// Explicit pin cannot bypass a strict locality refusal.
		pinReq := req
		pinReq.HostPin = "missing-link"
		missing := placementTestHost(at, placement.Host{Name: "missing-link", Labels: []string{"batch"}, Health: "healthy"})
		pdec := placement.Evaluate([]placement.Host{missing}, pinReq, at, localityTestPolicy(strict))
		if pdec.Mode != "unplaceable" || len(pdec.RejectedCandidates) != 1 ||
			pdec.RejectedCandidates[0].FailedConstraint != "locality_unknown" {
			t.Fatalf("strict pin decision = %+v", pdec)
		}
	})
}

func TestPlacementLocalityPolicyV3ConfigValidationAndRuntimeHint(t *testing.T) {
	valid := localityTestConfig(false)
	if _, err := capacity.NormalizeConfig(&valid); err != nil {
		t.Fatalf("valid v3 config rejected: %v", err)
	}
	if valid.Scheduling.Locality.Mode != client.CapacityLocalityAdvisory {
		t.Fatalf("locality mode default = %q", valid.Scheduling.Locality.Mode)
	}
	invalid := []struct {
		name string
		mut  func(*client.CapacityConfig)
	}{
		{"v3_without_locality", func(c *client.CapacityConfig) { c.Scheduling.Locality = nil }},
		{"v3_disabled_locality", func(c *client.CapacityConfig) { c.Scheduling.Locality.Enabled = false }},
		{"v1_with_enabled_locality", func(c *client.CapacityConfig) { c.Scheduling.PolicyVersion = client.CapacitySchedulingV1 }},
		{"v2_with_enabled_locality", func(c *client.CapacityConfig) {
			c.History.Enabled = true
			c.Scheduling.PolicyVersion = client.CapacitySchedulingV2
		}},
		{"invalid_mode", func(c *client.CapacityConfig) { c.Scheduling.Locality.Mode = "lenient" }},
		{"preferred_zone_too_long", func(c *client.CapacityConfig) { c.Scheduling.Locality.PreferredZone = strings.Repeat("z", 129) }},
		{"empty_zone", func(c *client.CapacityConfig) { c.Scheduling.Locality.HostZones = map[string]string{"w": " "} }},
		{"too_many_hosts", func(c *client.CapacityConfig) {
			zones := map[string]string{}
			for i := 0; i < 257; i++ {
				zones[string(rune('a'+i%26))+strings.Repeat("x", 0)+string(rune('a'+i/26))] = "zone"
			}
			c.Scheduling.Locality.HostZones = zones
		}},
		{"strict_prediction_v3", func(c *client.CapacityConfig) { c.Scheduling.PredictionMode = client.CapacityPredictionStrict }},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			cfg := localityTestConfig(false)
			tc.mut(&cfg)
			if _, err := capacity.NormalizeConfig(&cfg); err == nil {
				t.Fatalf("invalid config %s accepted: %+v", tc.name, cfg.Scheduling)
			}
		})
	}
	// Config persists through the existing capacity root (no new state root)
	// and survives a daemon restart with locality hints intact.
	state := t.TempDir()
	d := &daemon{state: state}
	saved, err := d.setCapacityConfig(valid)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Scheduling.PolicyVersion != client.CapacitySchedulingV3 ||
		saved.Scheduling.Locality == nil || !saved.Scheduling.Locality.Enabled ||
		saved.Scheduling.Locality.HostZones["worker-a"] != "zone-a" {
		t.Fatalf("saved config = %+v", saved)
	}
	if _, err := os.Stat(filepath.Join(state, stateinventory.RootCapacity, capacity.ConfigFileName)); err != nil {
		t.Fatalf("capacity config not persisted: %v", err)
	}
	restarted := &daemon{state: state}
	got, err := restarted.capacityConfig()
	if err != nil || got.Scheduling.Locality == nil || got.Scheduling.Locality.PreferredZone != "zone-a" {
		t.Fatalf("restarted config = %+v err=%v", got, err)
	}

	// Runtime object-store hint: disabled by default; an enabled mirror is
	// still fail-closed unavailable because no worker direct-read transport
	// exists in this tree.
	d2 := &daemon{state: t.TempDir()}
	hint := d2.placementObjectStoreHint(placementTestClock())
	if hint.Enabled || hint.Available {
		t.Fatalf("default object-store hint = %+v", hint)
	}
	root := t.TempDir()
	if _, err := d2.setObjectStoreConfig(client.ObjectStoreConfig{
		SchemaVersion: 1, Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: root,
	}); err != nil {
		t.Fatal(err)
	}
	hint = d2.placementObjectStoreHint(placementTestClock())
	if !hint.Enabled || hint.Available || hint.Source != "configured" ||
		hint.Reason != "worker_direct_read_unsupported" {
		t.Fatalf("enabled object-store hint = %+v", hint)
	}
}

func TestExplainPlacementV3LocalityPlanAndRefusal(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("explain-v3-input")
	host := placementTestHost(at, placement.Host{
		Name: "worker-a", Labels: []string{"batch"}, LinkBytesPerSec: 100 * placementTestMiB,
		CacheEnabled: true, CacheDigests: []string{digest}, Health: "healthy",
	})
	req := placement.Request{
		JobID: "job-v3-explain", Pipeline: "pipe", RequiredLabels: []string{"batch"},
		InputFiles: []placement.InputFile{{Digest: digest, SizeBytes: 100 * placementTestMiB}},
	}
	cfg := localityTestConfig(false)
	cfg.Scheduling.Locality.PreferredZone = "zone-a"
	dec := placement.Evaluate([]placement.Host{host}, req, at, localityTestPolicy(cfg))
	d := newExplainTestDaemon(t)
	placementExplainSaveDecision(t, d, "job-v3-explain", dec)
	// Registering a worker with an address after dispatch must not alter or
	// leak into the stored decision.
	d.hosts.register("worker-a", "10.9.9.9:9999", []string{"batch"}, nil)
	got, err := d.explainPlacement("job-v3-explain")
	if err != nil {
		t.Fatalf("explain v3: %v", err)
	}
	before, _ := json.Marshal(dec)
	after, _ := json.Marshal(got.PlacementDecision)
	if string(before) != string(after) {
		t.Fatalf("explain changed stored v3 decision")
	}
	plan := localityTestPlan(t, got.PlacementDecision.Chosen)
	if plan.Measurement != placement.LocalityMeasurementModeled || plan.Observed ||
		!strings.Contains(plan.Caveat, "not an observed") ||
		plan.ModeledBytesSaved != 100*placementTestMiB ||
		plan.ModeledBytesReductionBasisPoints != 10000 ||
		plan.Inputs.LocalityHint != "matched" {
		t.Fatalf("explained plan = %+v", plan)
	}
	raw, _ := json.Marshal(got)
	text := string(raw)
	for _, want := range []string{
		`"scoringPolicyVersion":"placement-policy-v3"`, `"locality"`, `"paths"`,
		`"measurement":"modeled"`, `"observed":false`, `"localityMatch":true`,
		`"modeledBytesSaved"`, `"caveat"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("explain JSON missing %s: %s", want, text)
		}
	}
	if strings.Contains(text, digest) || strings.Contains(text, "10.9.9.9") {
		t.Fatalf("explain leaked digest or address: %s", text)
	}
	if reason := placement.ValidateDecision(got.PlacementDecision); reason != "" {
		t.Fatalf("v3 explain validation rejected decision: %s", reason)
	}

	// Strict refusal is persisted and rendered with deterministic reasons.
	strictCfg := localityTestConfig(true)
	strictCfg.Scheduling.Locality.HostZones = nil
	strictCfg.Scheduling.Locality.PreferredZone = "zone-a"
	strictDec := placement.Evaluate([]placement.Host{placementTestHost(at, placement.Host{
		Name: "worker-a", Labels: []string{"batch"}, Health: "healthy",
	})}, req, at, localityTestPolicy(strictCfg))
	placementExplainSaveDecision(t, d, "job-v3-refused", strictDec)
	refused, err := d.explainPlacement("job-v3-refused")
	if err != nil {
		t.Fatalf("explain refused: %v", err)
	}
	if refused.PlacementDecision.Mode != "unplaceable" ||
		len(refused.PlacementDecision.RejectedCandidates) != 1 ||
		refused.PlacementDecision.RejectedCandidates[0].FailedConstraint != "locality_unknown" ||
		!strings.Contains(refused.PlacementDecision.WaitingReason, "locality_unknown") {
		t.Fatalf("explained refusal = %+v", refused.PlacementDecision)
	}
}
