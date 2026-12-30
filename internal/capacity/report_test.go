package capacity

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestBuildCapacityReportDeterministicAndExplicitMissing(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	empty := Snapshot{}
	rep := BuildReport(empty, now)
	rep2 := BuildReport(empty, now)
	b1, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(rep2)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("capacity report not deterministic:\n%s\n%s", b1, b2)
	}
	missing := map[string]bool{}
	for _, m := range rep.Missing {
		missing[m] = true
	}
	for _, want := range []string{"storage.capacity", "storage.reclaimable", "queue.age", "cache.stats", "gpu.inventory", "worker.availability", "quota.enforcement", "trend.history"} {
		if !missing[want] {
			t.Fatalf("missing list lacks %q: %v", want, rep.Missing)
		}
	}
	if rep.Status != "unknown" {
		t.Fatalf("empty capacity status = %q, want unknown", rep.Status)
	}
	if len(rep.Forecasts) == 0 {
		t.Fatal("expected explicit unknown forecasts")
	}
	for _, f := range rep.Forecasts {
		if f.Status != "unknown" || !strings.Contains(f.Trend, "unknown") {
			t.Fatalf("empty forecast should be explicit unknown: %+v", f)
		}
	}

	age := int64(600)
	full := Snapshot{
		QueueKnown: true, Queued: 2, Running: 1, OldestQueueAgeSeconds: &age,
		BacklogByPipeline: map[string]int{"p": 2},
		Storage:           client.StorageHealth{Known: true, TotalBytes: 1000, FreeBytes: 140, UsedPercent: 86, InodesKnown: true, UsedInodePercent: 40},
		ReclaimableKnown:  true, ReclaimableBytes: 500,
		DiskPressure: client.DiskPressureStatus{
			SchemaVersion: 1, Enabled: true, State: client.DiskPressureStateWarning,
			Config: client.DiskPressureConfig{WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80},
		},
		Cache:   client.CapacityCache{Known: true, WorkersEnabled: 1, Digests: 3, Hits: 10, Misses: 2, BytesSaved: 100},
		GPU:     client.CapacityGPU{Known: true, Total: 10, Busy: 9, Free: 1},
		Workers: client.CapacityWorkers{Known: true, Registered: 2, Live: 1, Unavailable: 1, ActiveJobs: 3},
		Quota: client.QuotaStatus{
			Enabled: true, DefaultAdmission: "refuse",
			Config:     client.QuotaConfig{Enabled: true, Fleet: client.QuotaLimits{Concurrency: 2, MemoryBytes: 1000}},
			FleetUsage: client.QuotaUsage{Concurrency: 2, MemoryBytes: 980},
		},
	}
	rep = BuildReport(full, now)
	rep2 = BuildReport(full, now)
	b1, _ = json.Marshal(rep)
	b2, _ = json.Marshal(rep2)
	if string(b1) != string(b2) {
		t.Fatalf("full capacity report not deterministic")
	}
	if rep.Status != "critical" {
		t.Fatalf("full capacity status = %q, want critical", rep.Status)
	}
	if len(rep.Missing) != 1 || rep.Missing[0] != "trend.history" {
		t.Fatalf("full missing = %v, want only trend.history", rep.Missing)
	}
	statusByKey := map[string]string{}
	for _, f := range rep.Forecasts {
		statusByKey[f.Resource+"/"+f.Metric] = f.Status
		if !strings.Contains(f.Trend, "unknown") {
			t.Fatalf("forecast trend not explicit: %+v", f)
		}
	}
	if statusByKey["storage/usedPercent"] != "warning" ||
		statusByKey["queue/oldestAgeSeconds"] != "warning" ||
		statusByKey["gpu/utilization"] != "warning" ||
		statusByKey["quota.fleet/concurrency"] != "critical" ||
		statusByKey["quota.fleet/memoryBytes"] != "critical" {
		t.Fatalf("forecast statuses = %v", statusByKey)
	}
	if len(rep.Warnings) < 5 {
		t.Fatalf("warnings = %v", rep.Warnings)
	}
}
