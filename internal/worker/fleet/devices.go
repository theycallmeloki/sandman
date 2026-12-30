package fleet

import (
	"slices"
	"sort"
)

// Devices maps a host to its reserved GPU indices. Scored and label-based
// placement share the same inventory and allocation order.
type Devices map[string]map[int]bool

// Reconcile drops reservations for devices no longer advertised.
func (b Devices) Reconcile(h *Host) {
	if len(b[h.Name]) == 0 {
		return
	}
	keep := map[int]bool{}
	for _, g := range h.Gpus {
		if b[h.Name][g.Index] {
			keep[g.Index] = true
		}
	}
	if len(keep) == 0 {
		delete(b, h.Name)
	} else {
		b[h.Name] = keep
	}
}

func (b Devices) free(h *Host) []int {
	var free []int
	for _, g := range h.Gpus {
		if !b[h.Name][g.Index] {
			free = append(free, g.Index)
		}
	}
	sort.Ints(free)
	return slices.Compact(free)
}

func (b Devices) Reserve(h *Host, want int) ([]int, bool) {
	if want <= 0 {
		return nil, true
	}
	free := b.free(h)
	if len(free) < want {
		return nil, false
	}
	return b.reserve(h.Name, free[:want]), true
}

func (b Devices) reserve(name string, indices []int) []int {
	if len(indices) == 0 {
		return nil
	}
	if b[name] == nil {
		b[name] = make(map[int]bool)
	}
	for _, id := range indices {
		b[name][id] = true
	}
	return indices
}

func (b Devices) Release(name string, indices []int) {
	for _, id := range indices {
		delete(b[name], id)
	}
	if len(b[name]) == 0 {
		delete(b, name)
	}
}

// PickAndReserve prioritizes cache hits, then free GPU capacity for GPU
// requests, then name. Affinity never relaxes a hard placement constraint.
func (b Devices) PickAndReserve(hosts map[string]*Host, eligible func(*Host) bool, label string, want int, affinity []string) (Host, []int, bool) {
	hints := make(map[string]bool, len(affinity))
	for _, digest := range affinity {
		if digest != "" {
			hints[digest] = true
		}
	}
	var best *Host
	var devices []int
	bestHits := 0
	want = max(0, want)
	for _, h := range hosts {
		if !eligible(h) || (label != "" && !slices.Contains(h.Labels, label)) {
			continue
		}
		var free []int
		if want > 0 {
			free = b.free(h)
			if len(free) < want {
				continue
			}
		}
		hits := 0
		if h.CacheEnabled {
			for digest := range hints {
				if h.HasCachedDigest(digest) {
					hits++
				}
			}
		}
		if best == nil || hits > bestHits || hits == bestHits && (len(free) > len(devices) || len(free) == len(devices) && h.Name < best.Name) {
			best, bestHits, devices = h, hits, free
		}
	}
	if best == nil {
		return Host{}, nil, false
	}
	return best.Clone(), b.reserve(best.Name, devices[:want]), true
}
