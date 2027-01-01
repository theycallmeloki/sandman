package worker

import (
	"os/exec"
	"strconv"
	"strings"

	"sandman/client"
)

// DetectGPUs enumerates the worker's NVIDIA GPUs via nvidia-smi and
// returns the devices the operator made schedulable (every detected
// device when the filter is empty). A host without the NVIDIA driver or
// toolkit advertises no GPUs, and GPU pipelines are simply never placed
// there. Enumerated once at startup: device topology is static for the
// process's lifetime.
func DetectGPUs(filter []string) []client.GpuInfo {
	out, err := exec.Command("nvidia-smi",
		"--query-gpu=index,name,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	return parseGPUs(string(out), filter)
}

func parseGPUs(out string, filter []string) []client.GpuInfo {
	filtered := map[int]bool{}
	for _, f := range filter {
		if i, err := strconv.Atoi(f); err == nil {
			filtered[i] = true
		}
	}
	var gpus []client.GpuInfo
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		// "0, NVIDIA GeForce RTX 3090, 24576"
		parts := strings.SplitN(line, ",", 3)
		if len(parts) != 3 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		if len(filtered) > 0 && !filtered[idx] {
			continue
		}
		mem, _ := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		gpus = append(gpus, client.GpuInfo{Index: idx, Name: strings.TrimSpace(parts[1]), MemoryMiB: mem})
	}
	return gpus
}
