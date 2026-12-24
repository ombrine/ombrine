package webapi_test

import (
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

func TestFinalAuditMemoryCrossWindow(t *testing.T) {
	a := newScriptletEnv(t, `<!doctype html>`, nil)
	a.Run(`window.keep=new ArrayBuffer(32*1024*1024)`)
	a.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
	b := newScriptletEnv(t, `<!doctype html>`, nil, func(o *webapitest.Options) { o.URL = "https://other.test/" })
	b.Expect(`performance.memory.usedJSHeapSize`, "10000000")
}

func TestMemoryInfoCrossOriginBothOrders(t *testing.T) {
	t.Run("large_then_small", func(t *testing.T) {
		a := webapitest.New(t, `<!doctype html>`, webapitest.Options{URL: "https://origin-a.test/"})
		defer a.W.Close()
		b := webapitest.New(t, `<!doctype html>`, webapitest.Options{URL: "https://origin-b.test/"})
		defer b.W.Close()

		a.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
		a.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
		b.Expect(`performance.memory.usedJSHeapSize`, "10000000")
	})

	t.Run("small_then_large", func(t *testing.T) {
		b := webapitest.New(t, `<!doctype html>`, webapitest.Options{URL: "https://origin-b.test/"})
		defer b.W.Close()
		a := webapitest.New(t, `<!doctype html>`, webapitest.Options{URL: "https://origin-a.test/"})
		defer a.W.Close()

		b.Expect(`performance.memory.usedJSHeapSize`, "10000000")
		a.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
		a.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
		b.Expect(`performance.memory.usedJSHeapSize`, "10000000")
	})
}

func TestMemoryInfoRegularPrivateBothOrders(t *testing.T) {
	newProfileWin := func(t *testing.T, ns string) *webapitest.Env {
		t.Helper()
		e := webapitest.New(t, `<!doctype html>`, webapitest.Options{
			URL:    "https://same-origin.test/",
			Window: webapi.Options{StorageNamespace: ns},
		})
		t.Cleanup(e.W.Close)
		return e
	}

	t.Run("regular_large_then_private_small", func(t *testing.T) {
		reg := newProfileWin(t, "")
		priv := newProfileWin(t, "mem:1")
		reg.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
		reg.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
		priv.Expect(`performance.memory.usedJSHeapSize`, "10000000")
	})

	t.Run("private_large_then_regular_small", func(t *testing.T) {
		priv := newProfileWin(t, "mem:2")
		reg := newProfileWin(t, "")
		priv.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
		priv.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
		reg.Expect(`performance.memory.usedJSHeapSize`, "10000000")
	})

	t.Run("regular_small_then_private_large", func(t *testing.T) {
		reg := newProfileWin(t, "")
		priv := newProfileWin(t, "mem:3")
		reg.Expect(`performance.memory.usedJSHeapSize`, "10000000")
		priv.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
		priv.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
		reg.Expect(`performance.memory.usedJSHeapSize`, "10000000")
	})

	t.Run("private_small_then_regular_large", func(t *testing.T) {
		priv := newProfileWin(t, "mem:4")
		reg := newProfileWin(t, "")
		priv.Expect(`performance.memory.usedJSHeapSize`, "10000000")
		reg.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
		reg.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")
		priv.Expect(`performance.memory.usedJSHeapSize`, "10000000")
	})
}

func TestMemoryInfoPerWindowRefreshAndCloseCleanup(t *testing.T) {
	e := webapitest.New(t, `<!doctype html>`, webapitest.Options{URL: "https://cache.test/"})
	e.Expect(`performance.memory.usedJSHeapSize`, "10000000")

	// Within the 20-minute window, the owning window keeps its cached bucket.
	e.Run(`window.keep = new ArrayBuffer(32 * 1024 * 1024)`)
	e.Expect(`performance.memory.usedJSHeapSize`, "10000000")

	// After 20 minutes, the owning window refreshes its own measurement.
	e.Advance(20 * time.Minute)
	e.Expect(`performance.memory.usedJSHeapSize > 30000000`, "true")

	// Closing the window clears the cached measurement.
	e.W.Close()
	if got := e.W.Closed(); !got {
		t.Fatal("window not closed")
	}
	// A fresh window created afterward starts cleanly without stale cache.
	fresh := webapitest.New(t, `<!doctype html>`, webapitest.Options{URL: "https://cache.test/"})
	defer fresh.W.Close()
	fresh.Expect(`performance.memory.usedJSHeapSize`, "10000000")
}
