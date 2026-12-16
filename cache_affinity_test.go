package main

import (
	"reflect"
	"testing"
	"time"

	cachepkg "sandman/internal/cache"
)

func cacheDigestFor(s string) string {
	return cachepkg.Digest([]byte(s))
}

func TestPlacementAffinityPrefersEligibleCachedWorker(t *testing.T) {
	d1 := cacheDigestFor("one")
	d2 := cacheDigestFor("two")
	r := newHostRegistry(30 * time.Second)
	r.register("hostA", "10.0.0.1:1", []string{"zone"}, nil)
	r.register("hostB", "10.0.0.2:1", []string{"zone"}, nil)
	r.reportCache(hostCacheReport{Name: "hostB", Enabled: true, Digests: []string{d1}})

	// Without hints, deterministic name order picks hostA.
	if h, _, ok := r.pickAndReserve("zone", 0); !ok || h.Name != "hostA" {
		t.Fatalf("no-hint pick = %v, %v; want hostA", h.Name, ok)
	}
	// With a hint for d1, eligible hostB is preferred.
	if h, _, ok := r.pickAndReserveFor("zone", 0, []string{d1}); !ok || h.Name != "hostB" {
		t.Fatalf("affinity pick = %v, %v; want hostB", h.Name, ok)
	}

	// More matched hints win; both hosts remain eligible on the label.
	r.reportCache(hostCacheReport{Name: "hostA", Enabled: true, Digests: []string{d1}})
	r.reportCache(hostCacheReport{Name: "hostB", Enabled: true, Digests: []string{d1, d2}})
	if h, _, ok := r.pickAndReserveFor("zone", 0, []string{d1, d2}); !ok || h.Name != "hostB" {
		t.Fatalf("multi-hint pick = %v, %v; want hostB", h.Name, ok)
	}
}

func TestPlacementAffinityNeverViolatesConstraints(t *testing.T) {
	hint := cacheDigestFor("input")

	// Placement label is a hard constraint: a cached label-less host and an
	// uncached labeled host must pick the labeled one.
	r := newHostRegistry(30 * time.Second)
	r.register("cached", "10.0.0.1:1", nil, nil)
	r.register("labeled", "10.0.0.2:1", []string{"zone"}, nil)
	r.reportCache(hostCacheReport{Name: "cached", Enabled: true, Digests: []string{hint}})
	h, g, ok := r.pickAndReserveFor("zone", 0, []string{hint})
	if !ok || h.Name != "labeled" || len(g) != 0 {
		t.Fatalf("label constraint pick = %v %v %v, want labeled", h.Name, g, ok)
	}

	// GPU capacity is a hard constraint: the cached host's only device is
	// busy, so the eligible uncached GPU host must be chosen.
	r = newHostRegistry(30 * time.Second)
	r.register("cached", "10.0.0.1:1", nil, mkGpus(0))
	r.register("free", "10.0.0.2:1", nil, mkGpus(0))
	r.reportCache(hostCacheReport{Name: "cached", Enabled: true, Digests: []string{hint}})
	// Give the other host a second device so name/free ordering alone would
	// not mask a constraint violation; busy out cached's only device.
	r.register("cached", "10.0.0.1:1", nil, mkGpus(0, 1))
	if h1, g1, ok := r.pickAndReserveFor("", 2, []string{hint}); !ok || h1.Name != "cached" || len(g1) != 2 {
		t.Fatalf("initial GPU reservation = %v %v %v, want cached [0 1]", h1.Name, g1, ok)
	}
	// Now cached has no free GPUs, free has one; request one GPU.
	if h, g, ok := r.pickAndReserveFor("", 1, []string{hint}); !ok || h.Name != "free" || len(g) != 1 || g[0] != 0 {
		t.Fatalf("GPU constraint pick = %v %v %v, want free [0]", h.Name, g, ok)
	}

	// A cached host with fewer free GPUs than requested is ineligible even
	// if another host has exactly enough free devices.
	r = newHostRegistry(30 * time.Second)
	r.register("cached", "10.0.0.1:1", nil, mkGpus(0))
	r.register("enough", "10.0.0.2:1", nil, mkGpus(0, 1))
	r.reportCache(hostCacheReport{Name: "cached", Enabled: true, Digests: []string{hint}})
	if h, g, ok := r.pickAndReserveFor("", 2, []string{hint}); !ok || h.Name != "enough" || !reflect.DeepEqual(g, []int{0, 1}) {
		t.Fatalf("GPU capacity pick = %v %v %v, want enough [0 1]", h.Name, g, ok)
	}

	// Among eligible GPU hosts, a cached host with enough free devices is
	// preferred over an uncached host with more free devices (hint breaks
	// only the tie-break, never eligibility).
	r = newHostRegistry(30 * time.Second)
	r.register("cached", "10.0.0.1:1", nil, mkGpus(0))
	r.register("spread", "10.0.0.2:1", nil, mkGpus(0, 1))
	r.reportCache(hostCacheReport{Name: "cached", Enabled: true, Digests: []string{hint}})
	if h, g, ok := r.pickAndReserveFor("", 1, []string{hint}); !ok || h.Name != "cached" || !reflect.DeepEqual(g, []int{0}) {
		t.Fatalf("eligible GPU affinity pick = %v %v %v, want cached [0]", h.Name, g, ok)
	}

	// Stale health is a hard constraint: an expired cached host is not
	// schedulable, so the live host is picked.
	r = newHostRegistry(30 * time.Second)
	r.register("cached", "10.0.0.1:1", nil, nil)
	r.register("live", "10.0.0.2:1", nil, nil)
	r.reportCache(hostCacheReport{Name: "cached", Enabled: true, Digests: []string{hint}})
	r.mu.Lock()
	r.hosts["cached"].Seen = time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	r.mu.Unlock()
	if h, _, ok := r.pickAndReserveFor("", 0, []string{hint}); !ok || h.Name != "live" {
		t.Fatalf("health constraint pick = %v, %v; want live", h.Name, ok)
	}
	if _, _, ok := r.pickAndReserveFor("zone", 0, []string{hint}); ok {
		t.Fatal("empty fleet matched placement")
	}
}

func TestAffinityHintsIgnoredWhenNoCacheConfigured(t *testing.T) {
	hint := cacheDigestFor("input")
	r := newHostRegistry(30 * time.Second)
	r.register("hostA", "10.0.0.1:1", nil, nil)
	r.register("hostB", "10.0.0.2:1", nil, nil)
	// No cache report at all: hints cannot change historical name ordering.
	if h, _, ok := r.pickAndReserveFor("", 0, []string{hint}); !ok || h.Name != "hostA" {
		t.Fatalf("pick = %v, %v; want hostA with no cache configured", h.Name, ok)
	}
	// Disabled reports are not matched either.
	r.reportCache(hostCacheReport{Name: "hostB", Enabled: false, Digests: []string{hint}})
	if h, _, ok := r.pickAndReserveFor("", 0, []string{hint}); !ok || h.Name != "hostA" {
		t.Fatalf("pick = %v, %v; want hostA with disabled cache", h.Name, ok)
	}
}
