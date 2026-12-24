//go:build unix

package engine

import (
	"syscall"
	"time"
)

// cpuTime returns the process CPU time (user+system). Benchmarks report
// it per op as "cpu-ns/op" next to wall time, which is more stable on a
// loaded machine (it includes the GC's background workers).
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
