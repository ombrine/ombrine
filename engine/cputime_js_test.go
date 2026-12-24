//go:build !unix

package engine

import "time"

// cpuTime: no getrusage outside Unix (Windows, js/wasm); benchmarks report 0 cpu-ns/op.
func cpuTime() time.Duration { return 0 }
