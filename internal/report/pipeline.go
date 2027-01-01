// Package report builds bounded usage and cost reports, maintains cumulative
// pipeline usage, and redacts credentials before report delivery.
package report

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"sandman/client"
	"sandman/internal/jobs/record"
)

func ClonePipelineUsage(in *client.PipelineUsage) *client.PipelineUsage {
	if in == nil {
		return nil
	}
	cp := *in
	cp.LastUsage = record.CloneUsage(in.LastUsage)
	return &cp
}

// LoadPipeline treats missing, invalid and unsupported usage documents as unknown.
func LoadPipeline(path string) *client.PipelineUsage {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pu client.PipelineUsage
	if err := json.Unmarshal(b, &pu); err != nil || pu.SchemaVersion != client.UsageSchemaVersion || pu.Jobs < 0 {
		return nil
	}
	return &pu
}

// SavePipeline atomically replaces the compact usage document.
func SavePipeline(path string, pu *client.PipelineUsage) error {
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

// AddJob adds a terminal live job, retaining a detached copy as the latest usage.
func AddJob(pu *client.PipelineUsage, u *client.JobUsage) *client.PipelineUsage {
	if u == nil {
		return pu
	}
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
	pu.GPUDevices = max(pu.GPUDevices, u.GPU.Devices)
	pu.GPURequestPerDatum = max(pu.GPURequestPerDatum, u.GPU.GPURequestPerDatum)
	pu.GPUSeconds += u.GPU.Seconds
	pu.LastUsage = record.CloneUsage(u)
	return pu
}
