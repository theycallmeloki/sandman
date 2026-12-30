package drain

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"sandman/client"
)

func TestPolicyRedrainAndCancellation(t *testing.T) {
	now := time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC)
	policy, err := Parse(client.WorkerDrainRequest{Timeout: "60s", Reason: " maintenance "})
	if err != nil {
		t.Fatal(err)
	}
	first, changed := policy.Apply(nil, now)
	if !changed || first.Timeout != "1m0s" || first.Reason != "maintenance" || first.CancelPolicy != client.WorkerDrainPolicyCancel {
		t.Fatalf("initial drain %+v", first)
	}
	deadline := now.Add(time.Minute)
	if first.CancellationDue("", deadline) || first.CancellationDue(first.Deadline, now) || !first.CancellationDue(first.Deadline, deadline) {
		t.Fatal("expected exact deadline match")
	}
	first.CancelledAt = first.Deadline
	first.CancelledJobs = []string{"one"}
	unchanged, changed := (Policy{}).Apply(first, deadline)
	if changed || unchanged.Deadline != first.Deadline || unchanged.CancellationDue(first.Deadline, deadline) {
		t.Fatal("empty re-drain changed cancellation")
	}
	immediate, err := Parse(client.WorkerDrainRequest{Cancel: true})
	if err != nil {
		t.Fatal(err)
	}
	next, changed := immediate.Apply(first, deadline)
	if !changed || next.DrainedAt != first.DrainedAt || next.Timeout != "" || next.CancelledAt != "" || len(next.CancelledJobs) > 0 || !next.CancellationDue("", deadline) || next.CancellationDue(first.Deadline, deadline) {
		t.Fatalf("immediate drain %+v", next)
	}
}

func TestUpdatePublishesOnlyCommittedMarks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	states := map[string]*State{}
	for _, name := range []string{"z", "a"} {
		_, out, changed, err := Update(path, states, name, func(*State) (*State, bool) { return &State{CancelledJobs: []string{"job"}}, true })
		if err != nil || !changed {
			t.Fatalf("update %s: %v", name, err)
		}
		out.CancelledJobs[0] = "changed"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted File
	if err = json.Unmarshal(b, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.Drains) != 2 || persisted.Drains[0].Host != "a" || persisted.Drains[1].Host != "z" {
		t.Fatalf("order %+v", persisted)
	}
	// An existing directory blocks the final rename.
	_, _, changed, err := Update(dir, states, "a", func(prev *State) (*State, bool) {
		prev.CancelledJobs[0] = "partial"
		return nil, true
	})
	if err == nil || changed || states["a"] == nil || states["a"].CancelledJobs[0] != "job" {
		t.Fatalf("failed publish changed state: %v, %v", states, err)
	}
	loaded, err := Load(path)
	if err != nil || loaded["a"] == nil || loaded["a"].CancelledJobs[0] != "job" {
		t.Fatalf("reload %+v: %v", loaded, err)
	}
}

func TestLoadOlderAndUnsupportedSchemas(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"drains":[{"host":"  "},{"host":"worker","cancelPolicy":"other","deadline":"bad","cancelledJobs":["z","a"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st := loaded["worker"]
	if len(loaded) != 1 || st == nil || st.CancelPolicy != client.WorkerDrainPolicyWait || st.Deadline != "" || !slices.Equal(st.CancelledJobs, []string{"a", "z"}) {
		t.Fatalf("loaded %+v", loaded)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":999}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("future schema accepted")
	}
}

func TestQueueCountsAllJobsBeforeTruncation(t *testing.T) {
	now := time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC)
	hosts := map[string]Host{
		"live":    {Live: true, Registered: true, Labels: []string{"gpu"}, GPUCount: 1},
		"offline": {Drain: &State{}},
		"drained": {Registered: true, Live: true, Labels: []string{"gpu"}, GPUCount: 1, Drain: &State{Deadline: now.Format(time.RFC3339Nano)}},
	}
	leases := map[string][]client.WorkerDrainLease{"drained": {{JobID: "b", GPUs: []int{0}}, {JobID: "a", CPUMillis: 500}}}
	status := Status(now, hosts, leases)
	h := &status.Hosts[0]
	if h.Name != "drained" || h.State != client.WorkerDrainStateDraining || !h.TimedOut || h.Schedulable || h.Leases[0].JobID != "a" || h.ReservedGPUs != 1 || h.ReservedCPUMillis != 500 || status.DrainedHosts != 2 || status.LeaseCount != 2 {
		t.Fatalf("status %+v", status)
	}
	jobs := []WaitingJob{{ID: "pin", State: "unplaced", Pin: "offline", Label: "other", Started: "invalid"}}
	for i := 0; i < 101; i++ {
		jobs = append(jobs, WaitingJob{ID: fmt.Sprint(i), Label: "gpu", GPURequest: 1, State: "queued", Started: now.Add(-time.Duration(i) * time.Second).Format(time.RFC3339Nano)})
	}
	q := Queue(now, status.Hosts, jobs)
	if !q.Truncated || len(q.Jobs) != 100 || q.Queued != 101 || q.Unplaced != 1 || q.WaitingOnDrained != 102 || h.WaitingJobs != 101 || status.Hosts[2].WaitingJobs != 1 || q.OldestAgeSeconds == nil || *q.OldestAgeSeconds != 100 || q.Jobs[0].ID != "100" {
		t.Fatalf("queue counts %+v hosts %+v", q, status.Hosts)
	}
}
