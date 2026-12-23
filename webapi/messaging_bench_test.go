package webapi_test

import (
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// Per-task cost of the ways frameworks yield to the event loop: React's
// scheduler posts a MessageChannel message per 5 ms slice; the setTimeout(0)
// chain is the baseline. Each iteration runs 1000 tasks.
// Run with: go test ./webapi -run XXX -bench YieldTask -benchmem

func BenchmarkYieldTaskMessageChannel(b *testing.B) {
	e := webapitest.New(b, "<!doctype html><body></body>")
	e.Run(`var ch = new MessageChannel(), n = 0;
ch.port1.onmessage = function(ev) { if (++n < 1000) ch.port2.postMessage(null) };`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`n = 0; ch.port2.postMessage(null)`)
		if e.RunTasks() < 1000 {
			b.Fatal("message loop stopped early")
		}
	}
}

func BenchmarkYieldTaskWindowPostMessage(b *testing.B) {
	e := webapitest.New(b, "<!doctype html><body></body>")
	e.Run(`var n = 0;
addEventListener('message', function(ev) { if (++n < 1000) postMessage('t', '*') });`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`n = 0; postMessage('t', '*')`)
		if e.RunTasks() < 1000 {
			b.Fatal("message loop stopped early")
		}
	}
}

func BenchmarkYieldTaskSetTimeout(b *testing.B) {
	e := webapitest.New(b, "<!doctype html><body></body>")
	e.Run(`var n = 0; function f() { if (++n < 1000) setTimeout(f, 0) }`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`n = 0; setTimeout(f, 0)`)
		e.Advance(10 * time.Second) // virtual clock: nested timers clamp to 4 ms
		if e.Eval(`n`).Export() != float64(1000) {
			b.Fatal("timer chain stopped early")
		}
	}
}
