package capacity

import (
	"sort"

	"sandman/client"
	"sandman/internal/placement"
)

func placementRatioBasisPoints(used, capacity int64) int {
	if capacity <= 0 || used <= 0 {
		return 0
	}
	bp := capacityRoundBasisPointsRatio(used, capacity)
	if bp > 10000 {
		bp = 10000
	}
	return int(bp)
}

func PlacementHistory(samples []client.CapacitySample) []placement.HistorySample {
	out := make([]placement.HistorySample, 0, len(samples))
	for _, s := range samples {
		at := parseCapacityTime(s.CollectedAt)
		if at.IsZero() {
			continue
		}
		ps := placement.HistorySample{At: at, Hosts: []placement.HostSample{}}
		for _, h := range s.Hosts {
			hs := placement.HostSample{Name: h.Name}
			if h.Live {
				if h.CPUCapacityMillis > 0 {
					hs.CPUKnown = true
					hs.CPURatioBP = placementRatioBasisPoints(h.ReservedCPUMillis, h.CPUCapacityMillis)
				}
				if h.MemoryCapacityBytes > 0 {
					hs.MemoryKnown = true
					hs.MemoryRatioBP = placementRatioBasisPoints(h.ReservedMemoryBytes, h.MemoryCapacityBytes)
				}
				if h.DiskCapacityBytes > 0 {
					hs.DiskKnown = true
					hs.DiskRatioBP = placementRatioBasisPoints(h.ReservedDiskBytes, h.DiskCapacityBytes)
				}
				if h.Gpus > 0 {
					hs.GPUKnown = true
					hs.GPURatioBP = placementRatioBasisPoints(int64(h.GpuBusy), int64(h.Gpus))
				}
				if h.MaxInFlight > 0 {
					hs.SlotsKnown = true
					hs.SlotsRatioBP = placementRatioBasisPoints(int64(h.InFlight), int64(h.MaxInFlight))
				}
			}
			ps.Hosts = append(ps.Hosts, hs)
		}
		sort.Slice(ps.Hosts, func(i, j int) bool { return ps.Hosts[i].Name < ps.Hosts[j].Name })
		out = append(out, ps)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}
