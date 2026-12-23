package audioproc

import (
	"fmt"
	"testing"
	"time"
)

// BenchmarkProcessCapture measures the CPU per 10 ms frame (ns/op) with
// every stage on, in steady state with far-end speech and echo.
func BenchmarkProcessCapture(b *testing.B) {
	for _, rate := range []int{16000, 48000} {
		for _, stages := range []string{"all", "ns-agc"} {
			b.Run(fmt.Sprintf("%dk-%s", rate/1000, stages), func(b *testing.B) {
				c := allOn(rate)
				c.AutoGainControl = true
				if stages == "ns-agc" {
					c.EchoCancellation = false
				}
				o := base(rate)
				o.dur = 4
				sc := buildScenario(o)
				capt := sc.capture()
				p := mustNew(b, c)
				n := rate / 100
				frames := len(capt)/n - 1
				buf := make([]float32, n)
				for f := 0; f < 200; f++ {
					p.AnalyzeRender(sc.far[f*n : (f+1)*n])
					copy(buf, capt[f*n:])
					p.ProcessCapture(buf, 80*time.Millisecond)
				}
				f := 200
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if f >= frames {
						f = 200
					}
					p.AnalyzeRender(sc.far[f*n : (f+1)*n])
					copy(buf, capt[f*n:])
					p.ProcessCapture(buf, 80*time.Millisecond)
					f++
				}
			})
		}
	}
}
