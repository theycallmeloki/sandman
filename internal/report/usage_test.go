package report

import (
	"encoding/base64"
	"math"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/jobs/record"
)

func TestUsageRedactionLeavesSourceRecordsIntact(t *testing.T) {
	const user, password, token = "alice", "shared-value", "shared-value-and-more"
	wire := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
	usage := &client.JobUsage{
		Hardware:   client.UsageHardware{Worker: token, WorkerLabels: []string{password}, ImageDigest: &wire},
		Provenance: client.UsageProvenance{Sources: []string{wire}},
		Rate:       &client.UsageRate{Source: token},
	}
	source := UsageSource{
		ListJobs: func() ([]client.Job, error) { return []client.Job{{ID: "j"}}, nil },
		LoadJob: func(id string) (*record.Job, error) {
			return &record.Job{ID: id, State: "success", Pipeline: "p", Usage: usage}, nil
		},
		Historical:        func(*record.Job) bool { return false },
		LoadPipelineUsage: func(string) *client.PipelineUsage { return &client.PipelineUsage{LastUsage: usage} },
	}
	rep, err := source.Build(time.Now(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	NewRedactor(user, password, token).Usage(&rep)
	for _, u := range []*client.JobUsage{rep.Jobs[0].Usage, rep.Pipelines[0].LiveUsage.LastUsage} {
		if u.Hardware.Worker != events.Redacted || u.Hardware.WorkerLabels[0] != events.Redacted ||
			*u.Hardware.ImageDigest != events.Redacted || u.Provenance.Sources[0] != events.Redacted || u.Rate.Source != events.Redacted {
			t.Fatal("sensitive nested fields remain in report")
		}
	}
	if usage.Hardware.WorkerLabels[0] != password || usage.Provenance.Sources[0] != wire || usage.Rate.Source != token {
		t.Fatal("redaction changed source data")
	}
}

func TestPipelineUsagePreservesLastSuccessfulWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage", "pipeline.json")
	first := &client.JobUsage{CPU: client.UsageCPU{Seconds: new(1.25)}, GPU: client.UsageGPU{Devices: 2, Seconds: 3}}
	latest := &client.JobUsage{GPU: client.UsageGPU{Devices: 1, Seconds: 2}, ExecutionSeconds: 4}
	total := AddJob(AddJob(nil, first), latest)
	latest.ExecutionSeconds = 5
	if total.Jobs != 2 || total.CPUKnownJobs != 1 || total.CPUSeconds != 1.25 || total.GPUDevices != 2 || total.GPUSeconds != 5 || total.LastUsage.ExecutionSeconds != 4 {
		t.Fatalf("unexpected totals: %+v", total)
	}
	if err := SavePipeline(path, total); err != nil {
		t.Fatal(err)
	}
	failed := ClonePipelineUsage(total)
	failed.WallSeconds = math.NaN()
	if err := SavePipeline(path, failed); err == nil {
		t.Fatal("expected marshal error")
	}
	if got := LoadPipeline(path); got == nil || got.Jobs != 2 || got.CPUSeconds != 1.25 || got.LastUsage.ExecutionSeconds != 4 {
		t.Fatalf("failed save lost totals: %+v", got)
	}
}

func TestCompareRedactsDefaultedAssumptions(t *testing.T) {
	const token = "private-value"
	assumptions := client.CostAssumptions{Defaulted: []string{token}}
	rep := client.CostCompareReport{Assumptions: assumptions, Left: client.CostEstimateReport{Notes: []string{token}}, Right: client.CostEstimateReport{Notes: []string{token}}}
	NewRedactor("", "", token).Compare(&rep)
	for _, fields := range [][]string{rep.Assumptions.Defaulted, rep.Left.Notes, rep.Right.Notes} {
		if !reflect.DeepEqual(fields, []string{events.Redacted}) {
			t.Fatal("comparison contains credentials")
		}
	}
}
