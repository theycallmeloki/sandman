package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"sandman/client"
	jobrecord "sandman/internal/jobs/record"
)

func clonePipelineUsage(in *client.PipelineUsage) *client.PipelineUsage {
	if in == nil {
		return nil
	}
	cp := *in
	cp.LastUsage = jobrecord.CloneUsage(in.LastUsage)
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
	pu.LastUsage = jobrecord.CloneUsage(u)
	return d.savePipelineUsage(name, pu)
}
