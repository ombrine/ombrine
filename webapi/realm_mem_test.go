package webapi_test

import (
	"runtime"
	"testing"

	"browser/webapi/webapitest"
)

// A realm defines thousands of Web API attributes and operations; their
// function objects are created on first use (binding.go lazyMember,
// js/lazyprop.go). These guards fail if realm creation goes back to
// creating them eagerly: every tab, frame and worker pays that cost.

// Measured 2026-12-24: 1265 native functions and 2.4 MB of heap per
// window (about 14 000 functions and 6.4 MB when every member was created
// eagerly).
const (
	maxRealmNativeFuncs = 2500
	maxRealmHeapBytes   = 3 << 20
	maxRealmJSEstimate  = 3 << 20
)

func TestRealmCreatesFewNativeFunctions(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><p>x")
	rt := e.W.Runtime()
	if n := rt.NativeFunctionCount(); n > maxRealmNativeFuncs {
		t.Errorf("a fresh window created %d native function objects, want at most %d (members defined eagerly?)", n, maxRealmNativeFuncs)
	} else {
		t.Logf("fresh window: %d native function objects", n)
	}
	if n := rt.MeasureMemory(); n > maxRealmJSEstimate {
		t.Errorf("a fresh window's JS heap is estimated at %d bytes, want at most %d", n, maxRealmJSEstimate)
	} else {
		t.Logf("fresh window: JS heap estimate %d bytes", n)
	}
	// using members creates their functions, once
	before := rt.NativeFunctionCount()
	e.Run(`for (var i = 0; i < 3; i++) { document.body.appendChild(document.createElement("div")).id = "a" + i; document.body.firstChild.textContent; }`)
	used := rt.NativeFunctionCount() - before
	if used == 0 || used > 40 {
		t.Errorf("using 6 members created %d native functions", used)
	}
}

func TestRealmHeapBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates several windows")
	}
	webapitest.New(t, "<!doctype html><p>x") // one-time process state (tables, caches)
	const n = 6
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	envs := make([]*webapitest.Env, n)
	for i := range envs {
		envs[i] = webapitest.New(t, "<!doctype html><p>x")
	}
	per := (int64(heap()) - int64(before)) / n
	runtime.KeepAlive(envs)
	if per > maxRealmHeapBytes {
		t.Errorf("a fresh window keeps %d bytes of heap, want at most %d", per, maxRealmHeapBytes)
	} else {
		t.Logf("fresh window: %d bytes of heap", per)
	}
}
