package main

import (
	"os"
	"path/filepath"

	"sandman/client"
	"sandman/internal/report"
)

func clonePipelineUsage(in *client.PipelineUsage) *client.PipelineUsage {
	return report.ClonePipelineUsage(in)
}

func (d *daemon) pipelineUsagePath(name string) string {
	return filepath.Join(d.state, "pipelines", "usage", name+".json")
}

func (d *daemon) loadPipelineUsage(name string) *client.PipelineUsage {
	if d == nil || name == "" {
		return nil
	}
	return report.LoadPipeline(d.pipelineUsagePath(name))
}

func (d *daemon) savePipelineUsage(name string, pu *client.PipelineUsage) error {
	if d == nil || name == "" || pu == nil {
		return nil
	}
	return report.SavePipeline(d.pipelineUsagePath(name), pu)
}

// accumulatePipelineUsage adds one terminal live job's usage to the
// pipeline's cumulative attribution stored separately from the pipeline
// head record. Historical/replay/backfill jobs never call this path.
func (d *daemon) accumulatePipelineUsage(name string, u *client.JobUsage) error {
	if d == nil || name == "" || u == nil {
		return nil
	}
	rt := d.runtime()
	rt.pipelineRecMu.Lock()
	defer rt.pipelineRecMu.Unlock()
	if _, err := os.Stat(d.pipelinePath(name)); err != nil {
		return nil
	}
	return d.savePipelineUsage(name, report.AddJob(d.loadPipelineUsage(name), u))
}
