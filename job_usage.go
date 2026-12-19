package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
)

// computeJobUsage derives a deterministic usage attribution document from
// durable job evidence. Every numeric field is measured or explicitly
// derived from measured values and labeled in Provenance; unavailable data
// (for example container CPU time or monetary rates) stays explicit
// null/false rather than fabricated.
func computeJobUsage(rec *jobRec) *client.JobUsage {
	if rec == nil {
		return nil
	}
	parse := func(s string) (time.Time, bool) {
		if s == "" {
			return time.Time{}, false
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	seconds := func(a, b time.Time, okA, okB bool) float64 {
		if !okA || !okB || b.Before(a) {
			return 0
		}
		return b.Sub(a).Seconds()
	}
	started, okStarted := parse(rec.Started)
	startedExec, okStartedExec := parse(rec.ExecutionStarted)
	finished, okFinished := parse(rec.Finished)
	wallSeconds := seconds(started, finished, okStarted, okFinished)
	executionSeconds := 0.0
	if okStartedExec && okFinished {
		executionSeconds = seconds(startedExec, finished, true, true)
	}
	var processSeconds, failedProcessSeconds float64
	var inputBytes, cacheAvoidedBytes int64
	var cpuSeconds float64
	cpuMeasured := false
	outputBlobs := map[string]uint64{}
	ids := make([]string, 0, len(rec.DatumResults))
	for id := range rec.DatumResults {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	fileRefBytes := false
	for _, id := range ids {
		st := rec.DatumResults[id]
		// A skipped datum carries the prior job's output/process evidence in
		// DatumResults; this job neither executed it nor wrote its blobs.
		// rec.DatumStates is the authoritative per-job skip classification.
		skipped := rec.DatumStates[id] == stateSkipped || st.Outcome == stateSkipped
		if skipped {
			for _, f := range st.InputFiles {
				fileRefBytes = true
				cacheAvoidedBytes += int64(f.Size)
			}
			continue
		}
		if st.ProcessTime > 0 {
			processSeconds += st.ProcessTime
			if st.Outcome == stateFailed {
				failedProcessSeconds += st.ProcessTime
			}
		}
		if st.CPUSeconds != nil {
			cpuSeconds += *st.CPUSeconds
			cpuMeasured = true
		}
		for _, f := range st.InputFiles {
			fileRefBytes = true
			inputBytes += int64(f.Size)
		}
		for _, f := range st.Files {
			fileRefBytes = true
			if cur, ok := outputBlobs[f.Hash]; !ok || f.Size > cur {
				outputBlobs[f.Hash] = f.Size
			}
		}
	}
	var outputBytes int64
	for _, size := range outputBlobs {
		outputBytes += int64(size)
	}
	gpuRequest := 0
	if rec.PlacementDecision != nil {
		gpuRequest = rec.PlacementDecision.Constraints.GPURequest
	} else if rec.Transform != nil && rec.Transform.ResourceRequests != nil {
		gpuRequest = rec.Transform.ResourceRequests.GPU
	}
	gpuSeconds := executionSeconds * float64(gpuRequest)
	sources := []string{"durable_job_record"}
	notes := []string{
		"incremental storage reports unique output blob bytes referenced by the job; shared pre-existing blobs are not subtracted",
		"rate metadata is not configured; usage records physical quantities only",
	}
	if okStarted && okFinished {
		sources = append(sources, "job_timestamps")
	}
	if len(ids) > 0 {
		sources = append(sources, "datum_process_time")
	}
	if fileRefBytes {
		sources = append(sources, "datum_file_refs")
	}
	if cpuMeasured {
		sources = append(sources, "runner_cpu_time")
	} else {
		notes = append(notes, "cpu seconds unavailable from the execution backend")
	}
	if gpuRequest > 0 {
		sources = append(sources, "placement_gpu_request")
		notes = append(notes, "gpu seconds are allocated GPU wall-seconds derived from the placement GPU request and measured execution window, not hardware kernel utilization")
	}
	sort.Strings(sources)
	labels := append([]string{}, rec.WorkerLabels...)
	sort.Strings(labels)
	usage := &client.JobUsage{
		SchemaVersion: client.UsageSchemaVersion,
		Provenance: client.UsageProvenance{
			Measured: len(sources) > 0,
			Sources:  sources,
			Notes:    notes,
		},
		CPU: client.UsageCPU{
			ProcessSeconds: processSeconds,
			Measured:       cpuMeasured,
			Source:         "runner_process_cpu_time",
		},
		GPU: client.UsageGPU{
			GPURequestPerDatum: gpuRequest,
			Devices:            gpuRequest,
			Seconds:            gpuSeconds,
			Measured:           gpuRequest > 0 && executionSeconds > 0,
			Source:             "allocated_gpu_wall_from_placement_request",
		},
		ExecutionSeconds:               executionSeconds,
		WallSeconds:                    wallSeconds,
		ProcessSeconds:                 processSeconds,
		FailedExecutionOverheadSeconds: failedProcessSeconds,
		InputTransferredBytes:          inputBytes,
		CacheAvoidedTransferBytes:      cacheAvoidedBytes,
		IncrementalStorageBytes:        outputBytes,
		Hardware: client.UsageHardware{
			Worker:          rec.Worker,
			WorkerKind:      rec.WorkerKind,
			WorkerLabels:    labels,
			Image:           rec.Image,
			ImageDigest:     cloneStringPtr(rec.ImageDigest),
			PipelineVersion: rec.Version,
		},
		Rate: nil,
	}
	if cpuMeasured {
		usage.CPU.Seconds = &cpuSeconds
	} else {
		usage.CPU.Source = "unavailable"
	}
	return usage
}

func cloneStringPtr(in *string) *string {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneJobUsage(in *client.JobUsage) *client.JobUsage {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Provenance.Sources = append([]string{}, in.Provenance.Sources...)
	cp.Provenance.Notes = append([]string{}, in.Provenance.Notes...)
	if in.CPU.Seconds != nil {
		v := *in.CPU.Seconds
		cp.CPU.Seconds = &v
	}
	cp.Hardware.WorkerLabels = append([]string{}, in.Hardware.WorkerLabels...)
	cp.Hardware.ImageDigest = cloneStringPtr(in.Hardware.ImageDigest)
	if in.Rate != nil {
		r := *in.Rate
		cp.Rate = &r
	}
	return &cp
}

func clonePipelineUsage(in *client.PipelineUsage) *client.PipelineUsage {
	if in == nil {
		return nil
	}
	cp := *in
	cp.LastUsage = cloneJobUsage(in.LastUsage)
	return &cp
}

func (d *daemon) pipelineUsagePath(name string) string {
	return filepath.Join(d.state, "pipelines", "usage", name+".json")
}

func (d *daemon) loadPipelineUsage(name string) *client.PipelineUsage {
	if d == nil || name == "" {
		return nil
	}
	b, err := os.ReadFile(d.pipelineUsagePath(name))
	if err != nil {
		return nil
	}
	var pu client.PipelineUsage
	if err := json.Unmarshal(b, &pu); err != nil || pu.SchemaVersion != client.UsageSchemaVersion || pu.Jobs < 0 {
		return nil
	}
	return &pu
}

func (d *daemon) savePipelineUsage(name string, pu *client.PipelineUsage) error {
	if d == nil || name == "" || pu == nil {
		return nil
	}
	path := d.pipelineUsagePath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create pipeline usage dir: %w", err)
	}
	body, err := json.Marshal(pu)
	if err != nil {
		return fmt.Errorf("marshal pipeline usage: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create pipeline usage temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(body); err != nil {
		cleanup()
		return fmt.Errorf("write pipeline usage: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync pipeline usage: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close pipeline usage: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace pipeline usage: %w", err)
	}
	return nil
}

// accumulatePipelineUsage adds one terminal live job's usage to the
// pipeline's cumulative attribution stored separately from the pipeline
// head record. Historical/replay/backfill jobs never call this path.
func (d *daemon) accumulatePipelineUsage(name string, u *client.JobUsage) error {
	if d == nil || name == "" || u == nil {
		return nil
	}
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if _, err := os.Stat(d.pipelinePath(name)); err != nil {
		return nil
	}
	pu := d.loadPipelineUsage(name)
	if pu == nil {
		pu = &client.PipelineUsage{SchemaVersion: client.UsageSchemaVersion}
	}
	pu.Jobs++
	pu.ExecutionSeconds += u.ExecutionSeconds
	pu.WallSeconds += u.WallSeconds
	pu.ProcessSeconds += u.ProcessSeconds
	pu.FailedExecutionOverheadSeconds += u.FailedExecutionOverheadSeconds
	pu.InputTransferredBytes += u.InputTransferredBytes
	pu.CacheAvoidedTransferBytes += u.CacheAvoidedTransferBytes
	pu.IncrementalStorageBytes += u.IncrementalStorageBytes
	if u.CPU.Seconds != nil {
		pu.CPUSeconds += *u.CPU.Seconds
		pu.CPUKnownJobs++
	}
	if u.GPU.Devices > pu.GPUDevices {
		pu.GPUDevices = u.GPU.Devices
	}
	if u.GPU.GPURequestPerDatum > pu.GPURequestPerDatum {
		pu.GPURequestPerDatum = u.GPU.GPURequestPerDatum
	}
	pu.GPUSeconds += u.GPU.Seconds
	pu.LastUsage = cloneJobUsage(u)
	return d.savePipelineUsage(name, pu)
}
