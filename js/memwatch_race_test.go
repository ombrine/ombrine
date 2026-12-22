//go:build race

package js

import (
	"testing"
	"time"
)

// Reproducer for the race filed in TODO.md ("Race/flake findings (lab)"):
// the memory walker reflects over the Runtime, reaches rt.memWatch and reads
// memWatch.t (memacct.go rv: IsNil/Pointer on the *time.Timer field) while
// the watcher's timer goroutine reassigns it under memWatch.mu
// (runtime.go startMemWatch tick: w.t = time.AfterFunc(...)). Only built
// with -race; it fails ("race detected during execution of test") until
// the walker stops descending into *memWatch.
func TestRaceMemWalkerVsMemWatchTimer(t *testing.T) {
	for i := 0; i < 3; i++ {
		rt := New()
		rt.SetMemoryLimit(64 << 20)
		rt.SetTimeLimit(30 * time.Second)
		// uncharged growth (rope flattening): the watcher requests walks
		// while its own timer keeps rescheduling itself
		_, err := rt.RunScript("flat.js", `var a = []; for (var i = 0;; i++) { var s = "abcdefghijklmnop".repeat(50) + i; s.charCodeAt(3); a.push(s) }`)
		if !isInterrupted(err) {
			t.Fatalf("want termination, got %v", err)
		}
	}
}
