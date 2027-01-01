package fleet

import (
	"slices"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/cache"
)

func TestHeartbeatAndCacheSnapshots(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	h := Host{Drained: true, DrainCancelledJobs: []string{"job"}, Health: "healthy"}
	reg := Registration{Name: "node", Labels: []string{"fast"}, Capabilities: []string{"streamInputs"}, Gpus: []client.GpuInfo{{Index: 2}}}
	h.Refresh(reg, false, "", now)
	digest := cache.Digest([]byte("contents"))
	h.ApplyCache(CacheReport{Enabled: true, Digests: []string{digest, digest, "invalid"}, Hits: 3}, now.Add(time.Minute))
	if h.Live(now.Add(time.Minute), time.Minute) {
		t.Fatal("a cache update must not extend the heartbeat")
	}
	h.Refresh(reg, false, "", now.Add(time.Minute))
	if !h.Live(now.Add(time.Minute), time.Minute) || !h.Drained || h.Health != "healthy" || !h.HasCachedDigest(digest) || len(h.CacheDigests) != 1 {
		t.Fatalf("heartbeat lost state: %+v", h)
	}
	reg.Labels[0] = "changed"
	reg.Gpus[0].Index = 1
	reg.Capabilities[0] = "changed"
	if h.Labels[0] != "fast" || h.Gpus[0].Index != 2 || h.Capabilities[0] != "streamInputs" {
		t.Fatal("registration retained caller slices")
	}
	snapshot := h.Clone()
	snapshot.Labels[0] = "slow"
	snapshot.Gpus[0].Busy = true
	snapshot.DrainCancelledJobs[0] = "other"
	snapshot.Capabilities[0] = "other"
	snapshot.CacheStats.Hits++
	snapshot.CacheDigests[0] = "other"
	if h.Labels[0] != "fast" || h.Gpus[0].Busy || h.DrainCancelledJobs[0] != "job" || h.Capabilities[0] != "streamInputs" || h.CacheStats.Hits != 3 || h.CacheDigests[0] != digest {
		t.Fatal("snapshot modified the registered host")
	}
	h.ApplyCache(CacheReport{}, now)
	if h.HasCachedDigest(digest) || !snapshot.HasCachedDigest(digest) {
		t.Fatal("cache index was not replaced independently")
	}
}

func TestSharedDeviceReservations(t *testing.T) {
	h := &Host{Name: "a", Gpus: []client.GpuInfo{{Index: 4}, {Index: 1}, {Index: 1}}}
	busy := Devices{}
	if _, ok := busy.Reserve(h, 3); ok || len(busy) != 0 {
		t.Fatal("duplicate index counted as additional capacity")
	}
	first, ok := busy.Reserve(h, 1)
	if !ok || !slices.Equal(first, []int{1}) {
		t.Fatalf("first reservation: %v", first)
	}
	hosts := map[string]*Host{"a": h}
	_, second, ok := busy.PickAndReserve(hosts, func(*Host) bool { return true }, "", 1, nil)
	if !ok || !slices.Equal(second, []int{4}) {
		t.Fatalf("second reservation: %v", second)
	}
	h.Gpus = []client.GpuInfo{{Index: 4}}
	busy.Reconcile(h)
	if busy["a"][1] || !busy["a"][4] {
		t.Fatalf("heartbeat reservations: %v", busy)
	}
	busy.Release(h.Name, second)
	if len(busy) != 0 {
		t.Fatalf("orphaned reservation: %v", busy)
	}
}
