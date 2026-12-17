//go:build unix

package main

import (
	"syscall"
	"time"
)

// readProcessCPUTime returns this process's cumulative user and system CPU
// time from getrusage(RUSAGE_SELF). It reports ok=false if the platform call
// fails, so benchmarks can omit CPU metrics rather than fabricate them.
func readProcessCPUTime() (user, system time.Duration, ok bool) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, 0, false
	}
	return timevalDuration(ru.Utime), timevalDuration(ru.Stime), true
}

func timevalDuration(tv syscall.Timeval) time.Duration {
	return time.Duration(tv.Sec)*time.Second + time.Duration(tv.Usec)*time.Microsecond
}
