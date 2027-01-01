// Package resources normalizes pipeline quantities shared by placement and
// quota admission, including how per-datum requests scale with parallelism.
package resources

import (
	"math"
	"strconv"
	"strings"

	"sandman/client"
)

type Request struct {
	CPUMillis, MemoryBytes, DiskBytes int64
	GPUsPerDatum                      int
}

// Requested reads explicit requests. Hard limits do not imply a placement requirement.
func Requested(tr *client.Transform) Request {
	if tr == nil || tr.ResourceRequests == nil {
		return Request{}
	}
	r := tr.ResourceRequests
	return Request{CPUMillis: cpuMillis(r.CPU), MemoryBytes: bytes(r.Memory), DiskBytes: bytes(r.Disk), GPUsPerDatum: max(0, r.GPU)}
}

// GPUDemand returns the GPUs reserved for one pipeline job: the requested
// devices per datum multiplied by the configured worker parallelism (at
// least one worker). A nil or non-positive parallelism means one worker.
func GPUDemand(p client.Pipeline) int {
	workers := 1
	if p.Parallelism != nil && p.Parallelism.Constant > 0 {
		workers = p.Parallelism.Constant
	}
	return Requested(p.Transform).GPUsPerDatum * workers
}

// WithLimits uses CPU and memory limits for missing requests during quota admission.
func (r Request) WithLimits(limits *client.ResourceLimits) Request {
	if limits != nil {
		if r.CPUMillis == 0 {
			r.CPUMillis = cpuMillis(limits.CPU)
		}
		if r.MemoryBytes == 0 {
			r.MemoryBytes = bytes(limits.Memory)
		}
	}
	return r
}

func cpuMillis(cpu float64) int64 {
	if cpu > 0 {
		return int64(math.Round(cpu * 1000))
	}
	return 0
}

// Memory and disk quantities accept binary units with optional B or iB suffixes.
func bytes(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0
	}
	i := 0
	for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.' || s[i] == '+' || s[i] == '-') {
		i++
	}
	if i == 0 {
		return 0
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s[:i]), 64)
	if err != nil || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	unit := strings.TrimSpace(s[i:])
	unit = strings.TrimSuffix(unit, "ib")
	unit = strings.TrimSuffix(unit, "b")
	var mult float64
	switch unit {
	case "":
		mult = 1
	case "k":
		mult = 1 << 10
	case "m":
		mult = 1 << 20
	case "g":
		mult = 1 << 30
	case "t":
		mult = 1 << 40
	default:
		return 0
	}
	v := n * mult
	if v >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(v))
}
