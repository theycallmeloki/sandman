//go:build linux

package hoststats

import "os"

// Host sampling on Linux: the kernel's own accounting under /proc.

// ReadCPU samples host-wide cpu ticks from /proc/stat.
func ReadCPU() CPUSample {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return CPUSample{}
	}
	return parseProcStat(b)
}

// ReadMemory reads host memory totals from /proc/meminfo (kB -> bytes).
// used = MemTotal - MemAvailable, the kernel's honest "in use" figure.
// A host that cannot be read reports (0, 0), never a fabricated figure.
func ReadMemory() (total, used uint64) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	return parseMeminfo(b)
}
