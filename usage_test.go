package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"sandman/client"
	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/store"
)

func TestJobAndPipelineUsageAttribution(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "hello"})
	p := client.Pipeline{
		Name: "usage-pipe",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf output > "${OUT}/out.txt"`},
		},
		Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	j1 := rpTriggerAndWait(t, d, p.Name, c1)
	if j1.State != stateSuccess {
		t.Fatalf("first job state = %s (%s)", j1.State, j1.Reason)
	}
	if j1.Usage == nil || j1.Usage.SchemaVersion != client.UsageSchemaVersion {
		t.Fatalf("first job usage = %+v", j1.Usage)
	}
	u1 := j1.Usage
	if !u1.Provenance.Measured || len(u1.Provenance.Sources) == 0 {
		t.Fatalf("provenance = %+v", u1.Provenance)
	}
	if !u1.CPU.Measured || u1.CPU.Seconds == nil || u1.CPU.Source != "runner_process_cpu_time" {
		t.Fatalf("cpu usage = %+v", u1.CPU)
	}
	if u1.CPU.ProcessSeconds <= 0 || u1.ProcessSeconds != u1.CPU.ProcessSeconds || u1.WallSeconds <= 0 {
		t.Fatalf("timing usage = %+v", u1)
	}
	if u1.InputTransferredBytes != 5 || u1.CacheAvoidedTransferBytes != 0 || u1.IncrementalStorageBytes != 6 {
		t.Fatalf("transfer/storage usage = input=%d cache=%d storage=%d",
			u1.InputTransferredBytes, u1.CacheAvoidedTransferBytes, u1.IncrementalStorageBytes)
	}
	if u1.FailedExecutionOverheadSeconds != 0 {
		t.Fatalf("failed overhead = %v, want 0", u1.FailedExecutionOverheadSeconds)
	}
	if u1.Hardware.PipelineVersion != 1 || u1.Hardware.Worker == "" || u1.Hardware.Image != "alpine:3.21" {
		t.Fatalf("hardware = %+v", u1.Hardware)
	}
	if u1.Rate != nil {
		t.Fatalf("rate = %+v, want nil (not configured)", u1.Rate)
	}
	if len(u1.Provenance.Notes) == 0 {
		t.Fatal("usage notes missing measured caveats")
	}

	// Detached job record and pipeline attribution expose the persisted docs.
	reloaded, err := d.loadJobRec(j1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Usage == nil || !reflect.DeepEqual(reloaded.Usage, u1) {
		t.Fatalf("reloaded usage = %+v, want %+v", reloaded.Usage, u1)
	}
	pl, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Usage == nil || pl.Usage.SchemaVersion != client.UsageSchemaVersion || pl.Usage.Jobs != 1 {
		t.Fatalf("pipeline usage after first job = %+v", pl.Usage)
	}
	if pl.Usage.InputTransferredBytes != 5 || pl.Usage.IncrementalStorageBytes != 6 || pl.Usage.CPUKnownJobs != 1 {
		t.Fatalf("pipeline usage totals = %+v", pl.Usage)
	}
	if pl.Usage.LastUsage == nil || !reflect.DeepEqual(pl.Usage.LastUsage, u1) {
		t.Fatalf("pipeline last usage = %+v", pl.Usage.LastUsage)
	}
	if info := pl.info(); info.Usage == nil || info.Usage.Jobs != 1 {
		t.Fatalf("pipeline info usage = %+v", info.Usage)
	}

	// Terminal job.json is persisted before settlement's best-effort dedup
	// write; wait for cleanup before triggering the next commit.
	waitForJobCleanup(t, d, "first usage job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)

	// Second job: a.txt is unchanged (cache-avoided), b.txt is processed.
	c2 := ibCommit(t, st, "in", "master", map[string]string{"b.txt": "world!"})
	j2 := rpTriggerAndWait(t, d, p.Name, c2)
	if j2.State != stateSuccess {
		t.Fatalf("second job state = %s (%s)", j2.State, j2.Reason)
	}
	u2 := j2.Usage
	if u2 == nil || u2.InputTransferredBytes != 6 || u2.CacheAvoidedTransferBytes != 5 || u2.IncrementalStorageBytes != 6 {
		t.Fatalf("second job usage = %+v", u2)
	}
	pl, err = d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Usage == nil || pl.Usage.Jobs != 2 || pl.Usage.InputTransferredBytes != 11 ||
		pl.Usage.CacheAvoidedTransferBytes != 5 || pl.Usage.IncrementalStorageBytes != 12 {
		t.Fatalf("pipeline usage after second job = %+v", pl.Usage)
	}
}

type noCPURunner struct{}

func (noCPURunner) Run(JobSpec) RunResult { return RunResult{} }
func (noCPURunner) Kill(string) error     { return nil }

func TestFailedJobUsageRecordsFailureOverhead(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name: "usage-failed",
		Transform: &client.Transform{
			Image: "alpine:3.21", Cmd: []string{"sh", "-c", "exit 7"},
		},
		Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	job := rpTriggerAndWait(t, d, p.Name, cm)
	if job.State != stateFailure {
		t.Fatalf("job state = %s (%s), want failure", job.State, job.Reason)
	}
	if job.Usage == nil || job.Usage.FailedExecutionOverheadSeconds <= 0 || job.Usage.ProcessSeconds <= 0 {
		t.Fatalf("failed job usage = %+v", job.Usage)
	}
	if job.Usage.InputTransferredBytes != 1 || job.Usage.IncrementalStorageBytes != 0 {
		t.Fatalf("failed job transfer/storage = %+v", job.Usage)
	}
	pl, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Usage == nil || pl.Usage.Jobs != 1 || pl.Usage.FailedExecutionOverheadSeconds <= 0 {
		t.Fatalf("failed job pipeline usage = %+v", pl.Usage)
	}
	waitForJobCleanup(t, d, "failed usage job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)
}

func TestComputeJobUsageGPUAttribution(t *testing.T) {
	digest := "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	cpu := 0.25
	rec := &jobRec{
		ID:       "usage-gpu",
		Pipeline: "gpu-pipe",
		State:    stateSuccess,
		Started:  "2026-12-19T10:00:00Z",
		// Execution window is exactly 10s; wall is 11s.
		ExecutionStarted: "2026-12-19T10:00:01Z",
		Finished:         "2026-12-19T10:00:11Z",
		Version:          3,
		Worker:           "gpu-worker",
		WorkerKind:       "worker",
		WorkerLabels:     []string{"gpu", "zone-a"},
		Image:            "alpine:3.21",
		ImageDigest:      &digest,
		PlacementDecision: &client.PlacementDecision{
			Constraints: client.PlacementConstraints{GPURequest: 2},
		},
		DatumResults: map[string]datumState{
			"d1": {
				Outcome:     stateSuccess,
				ProcessTime: 2,
				CPUSeconds:  &cpu,
				InputFiles:  []fileRef{{Path: "in.txt", Hash: "h1", Size: 4}},
				Files:       []fileRef{{Path: "out.txt", Hash: "h2", Size: 10}},
			},
		},
		DatumStates: map[string]string{"d1": stateSuccess},
	}
	u := jobrecord.ComputeUsage(rec)
	if u == nil {
		t.Fatal("usage missing")
	}
	if u.ExecutionSeconds != 10 || u.WallSeconds != 11 || u.ProcessSeconds != 2 {
		t.Fatalf("timing = exec=%v wall=%v process=%v", u.ExecutionSeconds, u.WallSeconds, u.ProcessSeconds)
	}
	if u.GPU.GPURequestPerDatum != 2 || u.GPU.Devices != 2 || u.GPU.Seconds != 20 || !u.GPU.Measured {
		t.Fatalf("gpu usage = %+v", u.GPU)
	}
	if u.CPU.Seconds == nil || *u.CPU.Seconds != 0.25 || !u.CPU.Measured {
		t.Fatalf("cpu usage = %+v", u.CPU)
	}
	if u.InputTransferredBytes != 4 || u.IncrementalStorageBytes != 10 {
		t.Fatalf("bytes = input=%d storage=%d", u.InputTransferredBytes, u.IncrementalStorageBytes)
	}
	if u.Hardware.Worker != "gpu-worker" || u.Hardware.PipelineVersion != 3 ||
		u.Hardware.ImageDigest == nil || *u.Hardware.ImageDigest != digest ||
		!reflect.DeepEqual(u.Hardware.WorkerLabels, []string{"gpu", "zone-a"}) {
		t.Fatalf("hardware = %+v", u.Hardware)
	}
	if u.Rate != nil {
		t.Fatalf("rate = %+v, want nil", u.Rate)
	}
	foundGPU := false
	for _, src := range u.Provenance.Sources {
		if src == "placement_gpu_request" {
			foundGPU = true
		}
	}
	if !foundGPU {
		t.Fatalf("provenance sources = %v, missing placement_gpu_request", u.Provenance.Sources)
	}
}

func TestUsageCPUUnknownIsExplicit(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		state: state, name: "usage-unknown", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: noCPURunner{},
		running: map[string]*runningJob{},
	}
	if err := d.store.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, d.store, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "usage-unknown-pipe",
		Transform: &client.Transform{Cmd: []string{"true"}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	job := rpTriggerAndWait(t, d, p.Name, cm)
	if job.Usage == nil {
		t.Fatal("usage missing")
	}
	if job.Usage.CPU.Seconds != nil || job.Usage.CPU.Measured || job.Usage.CPU.Source != "unavailable" {
		t.Fatalf("unknown cpu attribution = %+v", job.Usage.CPU)
	}
	foundNote := false
	for _, note := range job.Usage.Provenance.Notes {
		if note == "cpu seconds unavailable from the execution backend" {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("unknown cpu note missing: %+v", job.Usage.Provenance.Notes)
	}
	if job.Usage.Rate != nil {
		t.Fatalf("unconfigured rate = %+v, want nil", job.Usage.Rate)
	}
	waitForJobCleanup(t, d, "usage unknown job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)
}
