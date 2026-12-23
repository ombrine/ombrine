package webapi_test

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// Dromaeo-style DOM micro-benchmarks (testdata/dombench/dombench.js).
// One sub-benchmark per case; ns/op is the cost of one DOM operation.
//
//	go test ./webapi -run XXX -bench DOM/ -benchmem
//
// The same cases run under Chromium through testdata/dombench/dombench.html
// (chromium --headless --dump-dom file://.../dombench.html); set
// DOMBENCH_REPORT=1 to print this engine's numbers in the same
// "name ns/op" format (TestDOMBenchReport).

func newDOMBenchEnv(tb testing.TB) *webapitest.Env {
	src, err := os.ReadFile("testdata/dombench/dombench.js")
	if err != nil {
		tb.Fatal(err)
	}
	e := webapitest.New(tb, "<!doctype html><html><head><title>dombench</title></head><body></body></html>")
	e.Run(string(src))
	e.Run(`DOMBENCH_setup()`)
	return e
}

func domBenchNames(tb testing.TB, e *webapitest.Env) []string {
	return strings.Split(e.String(`Object.keys(DOMBENCH).join(',')`), ",")
}

func BenchmarkDOM(b *testing.B) {
	e := newDOMBenchEnv(b)
	for _, name := range domBenchNames(b, e) {
		b.Run(name, func(b *testing.B) {
			call := fmt.Sprintf("DOMBENCH_sink += DOMBENCH.%s(%%d)", name)
			e.Run(fmt.Sprintf(call, 200)) // warm-up
			b.ReportAllocs()
			b.ResetTimer()
			for done := 0; done < b.N; {
				k := min(b.N-done, 1000)
				e.Run(fmt.Sprintf(call, k))
				done += k
			}
		})
	}
}

// TestDOMBenchReport prints "name ns/op" for every case (DOMBENCH_REPORT=1).
func TestDOMBenchReport(t *testing.T) {
	if os.Getenv("DOMBENCH_REPORT") == "" {
		t.Skip("set DOMBENCH_REPORT=1")
	}
	e := newDOMBenchEnv(t)
	var lines []string
	for _, name := range domBenchNames(t, e) {
		call := fmt.Sprintf("DOMBENCH_sink += DOMBENCH.%s(%%d)", name)
		e.Run(fmt.Sprintf(call, 200))
		var samples []float64
		for r := 0; r < 5; r++ {
			n := 0
			t0 := time.Now()
			for time.Since(t0) < 60*time.Millisecond {
				e.Run(fmt.Sprintf(call, 200))
				n += 200
			}
			samples = append(samples, float64(time.Since(t0).Nanoseconds())/float64(n))
		}
		sort.Float64s(samples)
		lines = append(lines, fmt.Sprintf("%s %.1f", name, samples[len(samples)/2]))
	}
	fmt.Println(strings.Join(lines, "\n"))
}
