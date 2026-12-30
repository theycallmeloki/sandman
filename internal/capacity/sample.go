package capacity

import (
	"math"
	"math/bits"
	"sort"
	"time"

	"sandman/client"
)

// capacityBasisPoints converts a percentage/ratio to basis points with
// deterministic round-half-up.
func capacityRoundBasisPointsRatio(num, den int64) int64 {
	if den <= 0 {
		return 0
	}
	if num <= 0 {
		return 0
	}
	// Large storage quotas can overflow int64 before the division.
	hi, lo := bits.Mul64(uint64(num), 10000)
	divisor := uint64(den)
	if hi >= divisor {
		return math.MaxInt64
	}
	q, r := bits.Div64(hi, lo, divisor)
	if q >= math.MaxInt64 {
		return math.MaxInt64
	}
	if r >= (divisor+1)/2 {
		q++
	}
	return int64(q)
}

func capacityPercentBasisPoints(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	return int64(math.Round(v * 100))
}

// BuildSample freezes current observations and applies configured scope bounds.
func BuildSample(now time.Time, cfg client.CapacityConfig, snap Snapshot, hosts []client.CapacitySampleHost, hostsTruncated bool) client.CapacitySample {
	sample := client.CapacitySample{
		SchemaVersion: client.CapacityHistorySchemaVersion,
		CollectedAt:   now.UTC().Format(time.RFC3339Nano),
		Measurement:   client.CapacityMeasurementMeasured,
		Missing:       []string{},
		Storage: client.CapacitySampleStorage{
			Known:                       snap.Storage.Known,
			UsedPercentBasisPoints:      capacityPercentBasisPoints(snap.Storage.UsedPercent),
			TotalBytes:                  snap.Storage.TotalBytes,
			FreeBytes:                   snap.Storage.FreeBytes,
			InodesKnown:                 snap.Storage.InodesKnown,
			UsedInodePercentBasisPoints: capacityPercentBasisPoints(snap.Storage.UsedInodePercent),
			ReclaimableKnown:            snap.ReclaimableKnown,
			ReclaimableBytes:            snap.ReclaimableBytes,
		},
		Queue: client.CapacitySampleQueue{
			Known: snap.QueueKnown, Queued: snap.Queued, Running: snap.Running,
		},
		GPU: client.CapacitySampleGPU{Known: snap.GPU.Known, Total: snap.GPU.Total, Busy: snap.GPU.Busy},
		Workers: client.CapacitySampleWorkers{
			Known: snap.Workers.Known, Registered: snap.Workers.Registered, Live: snap.Workers.Live,
			Unavailable: snap.Workers.Unavailable, Drained: snap.Workers.Drained,
			ActiveJobs: snap.Workers.ActiveJobs, MaxInFlight: snap.Workers.MaxInFlight,
		},
		DiskPressure: client.CapacitySampleDiskPressure{
			Enabled: snap.DiskPressure.Enabled, State: snap.DiskPressure.State,
			AdmissionsPaused: snap.DiskPressure.PausedAdmissions,
		},
		Quota: client.CapacitySampleQuota{
			Enabled: snap.Quota.Enabled, DefaultAdmission: snap.Quota.DefaultAdmission,
			FleetUsage: snap.Quota.FleetUsage,
		},
		Hosts:  []client.CapacitySampleHost{},
		Scopes: []client.CapacitySampleScope{},
	}
	if snap.QueueKnown && snap.OldestQueueAgeSeconds != nil {
		sample.Queue.OldestAgeKnown = true
		sample.Queue.OldestAgeSeconds = *snap.OldestQueueAgeSeconds
	}
	if snap.GPU.Total > 0 {
		sample.GPU.BusyRatioBasisPoints = capacityRoundBasisPointsRatio(int64(snap.GPU.Busy), int64(snap.GPU.Total))
	}

	sample.Hosts = hosts
	scopes, scopesTruncated := capacitySampleScopes(snap.Quota, cfg.History.MaxScopes)
	sample.Scopes = scopes
	if hostsTruncated || scopesTruncated {
		sample.Truncated = true
	}
	sample.Missing = append(sample.Missing, capacitySnapshotMissing(snap)...)
	if sample.Truncated {
		sample.Missing = append(sample.Missing, "capacity.history.truncated")
	}
	sort.Strings(sample.Missing)
	sample.Missing = uniqueStrings(sample.Missing)
	if sample.Hosts == nil {
		sample.Hosts = []client.CapacitySampleHost{}
	}
	if sample.Scopes == nil {
		sample.Scopes = []client.CapacitySampleScope{}
	}
	return sample
}

func capacitySnapshotMissing(snap Snapshot) []string {
	var out []string
	if !snap.Storage.Known {
		out = append(out, "storage.capacity")
	}
	if !snap.ReclaimableKnown {
		out = append(out, "storage.reclaimable")
	}
	if !snap.QueueKnown {
		out = append(out, "queue.age")
	}
	if !snap.Cache.Known {
		out = append(out, "cache.stats")
	}
	if !snap.GPU.Known {
		out = append(out, "gpu.inventory")
	}
	if !snap.Workers.Known {
		out = append(out, "worker.availability")
	}
	if !snap.Quota.Enabled {
		out = append(out, "quota.enforcement")
	}
	return out
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := append([]string(nil), in...)
	sort.Strings(out)
	j := 0
	for _, s := range out {
		if j == 0 || out[j-1] != s {
			out[j] = s
			j++
		}
	}
	return out[:j]
}

// effectiveCapacityQuotaLimits resolves the current effective limits for a
// scope using admission's fleet -> workspace -> environment -> project ->
// pipeline precedence and overrides.
func effectiveCapacityQuotaLimits(q client.QuotaStatus, scope, name string) (client.QuotaLimits, bool) {
	var limits client.QuotaLimits
	exists := false
	switch scope {
	case "fleet":
		limits, exists = q.Config.Fleet, true
	case "workspace":
		if l, ok := q.WorkspaceLimits[name]; ok {
			limits, exists = l, true
		} else if l, ok := q.Config.Workspaces[name]; ok {
			limits, exists = l, true
		}
	case "environment":
		if l, ok := q.EnvironmentLimits[name]; ok {
			limits, exists = l, true
		} else if l, ok := q.Config.Environments[name]; ok {
			limits, exists = l, true
		}
	case "project":
		if l, ok := q.Config.Projects[name]; ok {
			limits, exists = l, true
		}
	case "pipeline":
		if l, ok := q.Config.Pipelines[name]; ok {
			limits, exists = l, true
		}
	}
	bestPriority := -1

	for _, o := range q.Config.Overrides {
		if o.Scope != scope {
			continue
		}
		if scope != "fleet" && o.Name != name {
			continue
		}
		// Matching overrides already share the same scope. The first wins ties.
		if o.Priority > bestPriority {
			limits, exists = o.Limits, true
			bestPriority = o.Priority
		}
	}
	return limits, exists
}

func quotaUsageForScope(q client.QuotaStatus, scope, name string) client.QuotaUsage {
	switch scope {
	case "fleet":
		return q.FleetUsage
	case "workspace":
		return q.WorkspaceUsage[name]
	case "environment":
		return q.EnvironmentUsage[name]
	case "project":
		return q.ProjectUsage[name]
	case "pipeline":
		return q.PipelineUsage[name]
	default:
		return client.QuotaUsage{}
	}
}

func capacitySampleScopes(q client.QuotaStatus, maxScopes int) ([]client.CapacitySampleScope, bool) {
	type key struct{ scope, name string }
	keys := []key{{"fleet", ""}}
	addSorted := func(scope string, names map[string]client.QuotaLimits) {
		arr := make([]string, 0, len(names))
		for n := range names {
			arr = append(arr, n)
		}
		sort.Strings(arr)
		for _, n := range arr {
			keys = append(keys, key{scope, n})
		}
	}
	addSorted("workspace", q.Config.Workspaces)
	addSorted("workspace", q.WorkspaceLimits)
	addSorted("environment", q.Config.Environments)
	addSorted("environment", q.EnvironmentLimits)
	addSorted("project", q.Config.Projects)
	addSorted("pipeline", q.Config.Pipelines)
	// Deduplicate and sort deterministically by (scope, name), keeping fleet
	// first for stable reports.
	seen := map[key]bool{}
	var uniq []key
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		uniq = append(uniq, k)
	}
	sort.Slice(uniq, func(i, j int) bool {
		if (uniq[i].scope == "fleet") != (uniq[j].scope == "fleet") {
			return uniq[i].scope == "fleet"
		}
		if uniq[i].scope != uniq[j].scope {
			return uniq[i].scope < uniq[j].scope
		}
		return uniq[i].name < uniq[j].name
	})
	truncated := false
	if maxScopes > 0 && len(uniq) > maxScopes {
		uniq = uniq[:maxScopes]
		truncated = true
	}
	out := make([]client.CapacitySampleScope, 0, len(uniq))
	for _, k := range uniq {
		limits, _ := effectiveCapacityQuotaLimits(q, k.scope, k.name)
		out = append(out, client.CapacitySampleScope{
			Scope: k.scope, Name: k.name, Limits: limits,
			Usage: quotaUsageForScope(q, k.scope, k.name),
		})
	}
	return out, truncated
}
