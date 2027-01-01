package report

import (
	"math"
	"testing"

	"sandman/client"
)

func costApprox(a, b float64) bool {
	return math.Abs(a-b) <= 1e-9
}

func TestEstimateUsageCostUnitsAndUnknownGPU(t *testing.T) {
	a, err := client.ResolveCostAssumptions(client.CostAssumptionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	u := &client.JobUsage{
		CPU: client.UsageCPU{Seconds: new(3600.0), Measured: true},
		GPU: client.UsageGPU{
			GPURequestPerDatum: 1, Devices: 1, Seconds: 3600, Measured: true,
		},
		ExecutionSeconds:        3600,
		IncrementalStorageBytes: 1_000_000_000,
	}
	b := estimateUsageCost(u, a)
	wantCPU := 0.10     // 3600 s = 1 CPU-hour at the 0.10/h default
	wantGPU := 0.50     // 3600 allocated s = 1 GPU-hour at the 0.50/h default
	wantElec := 0.05625 // (50+25+300)*3600/3_600_000 kWh * 0.15/kWh
	wantStorage := 0.02 // 1e9 bytes = 1 GB-month at 0.02
	if !b.CPUCompute.Available || !costApprox(b.CPUCompute.Amount, wantCPU) {
		t.Fatalf("cpu compute = %+v, want %v", b.CPUCompute, wantCPU)
	}
	if !b.GPUCompute.Available || !costApprox(b.GPUCompute.Amount, wantGPU) ||
		b.GPUCompute.Basis != "allocated_gpu_wall_seconds" {
		t.Fatalf("gpu compute = %+v, want %v", b.GPUCompute, wantGPU)
	}
	if !b.Electricity.Available || !costApprox(b.Electricity.Amount, wantElec) {
		t.Fatalf("electricity = %+v, want %v", b.Electricity, wantElec)
	}
	if !b.Storage.Available || !costApprox(b.Storage.Amount, wantStorage) ||
		b.Storage.Basis != "measured_incremental_storage_bytes" {
		t.Fatalf("storage = %+v, want %v", b.Storage, wantStorage)
	}
	if !b.Total.Available || !costApprox(b.Total.Amount, wantCPU+wantGPU+wantElec+wantStorage) {
		t.Fatalf("total = %+v", b.Total)
	}

	// Allocated GPU seconds exist but are unmeasured: GPU compute, electricity,
	// and total are explicitly unavailable; measured CPU/storage remain visible.
	uUnknownGPU := *u
	uUnknownGPU.GPU = client.UsageGPU{GPURequestPerDatum: 1, Devices: 1, Measured: false}
	bu := estimateUsageCost(&uUnknownGPU, a)
	if !bu.CPUCompute.Available || bu.GPUCompute.Available ||
		bu.GPUCompute.Reason != "gpu_seconds_unavailable" ||
		bu.Electricity.Available || bu.Electricity.Reason != "gpu_seconds_unavailable" ||
		!bu.Storage.Available || bu.Total.Available || bu.Total.Reason != "incomplete_estimate" {
		t.Fatalf("unknown gpu breakdown = %+v", bu)
	}
	mu := measuredUsageFromJob(&uUnknownGPU)
	if mu.UsageJobs != 1 || mu.CPUKnownJobs != 1 || mu.CPUSeconds != 3600 ||
		mu.GPUAllocatedJobs != 0 || mu.GPUSeconds != 0 {
		t.Fatalf("unknown gpu measured usage = %+v", mu)
	}

	// Both CPU and GPU unknown make electricity unavailable with the combined
	// reason; CPU compute is unavailable too.
	uBothUnknown := uUnknownGPU
	uBothUnknown.CPU = client.UsageCPU{Measured: false}
	bb := estimateUsageCost(&uBothUnknown, a)
	if bb.CPUCompute.Available || bb.Electricity.Available ||
		bb.Electricity.Reason != "cpu_and_gpu_seconds_unavailable" ||
		!bb.Storage.Available || bb.Total.Available {
		t.Fatalf("both unknown breakdown = %+v", bb)
	}
}
