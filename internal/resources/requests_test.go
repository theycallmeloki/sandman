package resources_test

import (
	"testing"

	"sandman/client"
	"sandman/internal/placement"
	"sandman/internal/quota"
)

func TestPlacementAndQuotaResourceAccounting(t *testing.T) {
	p := client.Pipeline{Placement: "accelerated", Parallelism: &client.Parallelism{Constant: 3}, Transform: &client.Transform{
		ResourceRequests: &client.ResourceRequests{CPU: 0.125, Disk: "1.5 GiB", GPU: 2},
		ResourceLimits:   &client.ResourceLimits{CPU: 4, Memory: "512MB"},
	}}
	placed := placement.PipelineRequest(p, 2)
	admitted := quota.PipelineRequest(p)
	if placed.CPURequestMillis != 125 || admitted.CPUMillis != 125 || placed.DiskRequestBytes != 1536<<20 || admitted.DiskBytes != 1536<<20 {
		t.Fatalf("inconsistent units: %+v %+v", placed, admitted)
	}
	if placed.MemoryRequestBytes != 0 || admitted.MemoryBytes != 512<<20 {
		t.Fatal("only quota admission should fall back to limits")
	}
	if placed.GPURequest != 2 || admitted.GPUs != 6 {
		t.Fatal("placement must use actual workers and quota must use configured parallelism")
	}
	p.Transform.ResourceRequests = nil
	if got := quota.PipelineRequest(p); got.CPUMillis != 4000 || got.MemoryBytes != 512<<20 || got.GPUs != 0 {
		t.Fatalf("limits alone: %+v", got)
	}
}
