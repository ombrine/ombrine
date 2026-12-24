//go:build !(js && wasm)

package gfx

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// cpuTime reports user+system CPU time of fn over n runs, which is far more
// stable than wall time on a loaded machine. Enabled with GFX_CPUTIME=1.
func cpuTime(t *testing.T, name string, n int, fn func()) {
	var a, b syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &a)
	for i := 0; i < n; i++ {
		fn()
	}
	syscall.Getrusage(syscall.RUSAGE_SELF, &b)
	d := time.Duration(syscall.TimevalToNsec(b.Utime)-syscall.TimevalToNsec(a.Utime)) +
		time.Duration(syscall.TimevalToNsec(b.Stime)-syscall.TimevalToNsec(a.Stime))
	t.Logf("%-28s %v/op (cpu)", name, d/time.Duration(n))
}

func TestCPUTime(t *testing.T) {
	if os.Getenv("GFX_CPUTIME") == "" {
		t.Skip("set GFX_CPUTIME=1")
	}
	for _, bm := range []struct {
		name string
		fn   func(*testing.B)
	}{{"PageRects", BenchmarkPageRects}, {"FillCircle", BenchmarkFillCircle}, {"StrokeCurve", BenchmarkStrokeCurve},
		{"LinearGradientFullscreen", BenchmarkLinearGradientFullscreen}} {
		b := &testing.B{N: 1}
		bm.fn(b) // warm up
		cpuTime(t, bm.name, 20, func() { bm.fn(&testing.B{N: 1}) })
	}
}
