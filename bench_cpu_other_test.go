//go:build !unix

package main

import "time"

// readProcessCPUTime is unavailable on non-unix platforms; benchmarks omit CPU
// metrics instead of reporting zero as a measurement.
func readProcessCPUTime() (user, system time.Duration, ok bool) {
	return 0, 0, false
}
