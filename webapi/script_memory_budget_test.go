package webapi_test

// Go memory that script makes the bindings hold outside the JS heap is
// charged to the page's budget (docs/security-status.md: script-held memory
// outside every budget): script-built Blob/File bytes, blob URL store
// entries, queued BroadcastChannel messages, IndexedDB values staged by
// a transaction, queued Web Crypto jobs on big inputs. And Web
// Animations event dispatch stops on Stop, Close and terminated handlers.

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/gctune"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func budgetEnv(t *testing.T, u string, limit int64) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: u})
	e.W.SetNetBudgetLimitForTest(limit)
	// BroadcastChannels and blob URLs live in process-wide registries
	// keyed by origin: a window left open would receive (and be charged
	// for) the messages of the same test's next run (-count=N)
	t.Cleanup(e.W.Close)
	return e
}

func budgetHeld(e *webapitest.Env) int64 {
	held, _, _, _, _ := e.W.NetBudgetUsageForTest()
	return held
}

// settleHeld collects garbage until the page's charges are at most n.
func settleHeld(e *webapitest.Env, n int64) int64 {
	var held int64
	for i := 0; i < 50; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		if held = budgetHeld(e); held <= n {
			break
		}
	}
	return held
}

func TestBlobBytesChargedToPageBudget(t *testing.T) {
	e := budgetEnv(t, "https://a.test/", 32<<20)
	// kept blobs: the budget, not the process heap, stops the page
	e.Expect(`var keep = [], err = '';
		try { for (var i = 0; i < 64; i++) keep.push(new Blob([new Uint8Array(1 << 20)])); }
		catch (x) { err = x.name; }
		err + ':' + (keep.length >= 24 && keep.length <= 32 ? 'ok' : keep.length)`, "RangeError:ok")
	if h := budgetHeld(e); h > 32<<20 || h < 24<<20 {
		t.Fatalf("held=%d MiB, want the kept blobs charged (24..32 MiB)", h>>20)
	}
	e.Expect(`(function () { try { return new File([new Uint8Array(16 << 20)], 'f').size } catch (x) { return x.name } })()`, "RangeError") // over budget too
	// dropped blobs are collected and their charges returned; this test
	// allocates 100 MiB of temporary Blobs in a tight loop under a tiny
	// 32 MiB budget, which requires back-to-back forced collections when
	// the test binary's live heap is large enough that automatic GC does
	// not run every 32 MiB.
	oldInt := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(0)
	t.Cleanup(func() {
		gctune.SetForceGCInterval(oldInt)
		gctune.ResetForceGC()
	})
	e.Run(`keep = null`)
	e.Expect(`var n = 0; for (var i = 0; i < 100; i++) { n += new Blob([new Uint8Array(1 << 20)]).size; } n`, "104857600")
	// a small slice of a big blob copies: it neither pins nor hides the parent
	e.Run(`var big = new Blob(['x'.repeat(16 << 20)]); var small = big.slice(1, 3); big = null;`)
	e.Expect(`small.size`, "2")
	if h := settleHeld(e, 1<<20); h > 1<<20 {
		t.Fatalf("held=%d bytes after the parent was dropped, want the parent's charge returned", h)
	}
	// a big slice shares the parent's bytes (no copy, no new charge)
	e.Run(`var p = new Blob([new Uint8Array(8 << 20)]); var q = p.slice(1);`)
	if h := budgetHeld(e); h > 9<<20 {
		t.Fatalf("held=%d MiB after a large slice, want the bytes shared", h>>20)
	}
	e.Expect(`new Blob(['ab', new Uint8Array([99]), new Blob(['d']), 'e\r\nf'], {endings: 'native'}).text().then(s => window.r = s); 0`, "0")
	e.RunTasks()
	e.Expect(`r`, "abcde\nf")
}

func TestBlobURLPerPageShare(t *testing.T) {
	e := budgetEnv(t, "https://attacker.test/", 1<<30)
	e.Expect(`var b = new Blob([]), n = 0, err = '', last;
		try { for (;;) { last = URL.createObjectURL(b); n++; } } catch (x) { err = x.name; }
		err + ':' + n`, "QuotaExceededError:8192")
	v := budgetEnv(t, "https://victim.test/", 1<<30)
	v.Expect(`URL.createObjectURL(new Blob(['x'])).startsWith('blob:https://victim.test/')`, "true")
	// revoking returns the page's slots
	e.Expect(`URL.revokeObjectURL(last); URL.createObjectURL(b).length > 0`, "true")
}

func TestBroadcastChannelQueueCharged(t *testing.T) {
	e := budgetEnv(t, "https://a.test/", 32<<20)
	// the receiver is this window: nothing is delivered while the script runs
	e.Run(`var got = 0, rx = new BroadcastChannel('c'), tx = new BroadcastChannel('c');
		rx.onmessage = () => got++;
		var buf = new Uint8Array(8 << 20);
		for (var i = 0; i < 10; i++) tx.postMessage(buf);`)
	if h := budgetHeld(e); h > 32<<20 {
		t.Fatalf("held=%d MiB over the 32 MiB budget", h>>20)
	}
	dropped := 0
	for _, l := range e.Log {
		if strings.Contains(l.Text, "BroadcastChannel.postMessage: the message was dropped") {
			dropped++
		}
	}
	if dropped == 0 {
		t.Fatalf("no message dropped: the queue is not bounded")
	}
	e.RunTasks()
	e.Expect(`got > 0 && got < 10`, "true")
	if h := budgetHeld(e); h > 1<<20 {
		t.Fatalf("held=%d bytes after delivery, want the queue's charge returned", h)
	}
}

func TestIDBStagedValuesCharged(t *testing.T) {
	e := budgetEnv(t, "https://a.test/", 24<<20)
	e.Run(`var res = '', puts = 0;
		var req = indexedDB.open('staged', 1);
		req.onupgradeneeded = () => req.result.createObjectStore('s');
		req.onsuccess = () => {
			var tx = req.result.transaction('s', 'readwrite'), s = tx.objectStore('s');
			var v = new Uint8Array(4 << 20);
			try { for (var i = 0; i < 16; i++) { s.put(v, i); puts++; } } catch (x) { res = x.name; }
			tx.oncomplete = () => res += ':complete';
			tx.onabort = () => res += ':abort';
		};`)
	if !e.WaitJS(5*time.Second, `res.indexOf(':') >= 0`) {
		t.Fatalf("transaction did not finish: res=%s", e.String(`res`))
	}
	e.Expect(`res + ':' + (puts >= 3 && puts < 6)`, "QuotaExceededError:complete:true")
	if h := budgetHeld(e); h > 1<<20 {
		t.Fatalf("held=%d bytes after the transaction ended, want the staged charge returned", h)
	}
}

func TestSubtleQueuedJobsCharged(t *testing.T) {
	if testing.Short() {
		t.Skip("hashes 100 MiB")
	}
	e := budgetEnv(t, "https://a.test/", 64<<20)
	// jobs that do not fit the budget run at once (backpressure), none fails
	e.Run(`var ok = 0, failed = 0, data = new Uint8Array((16 << 20) + 1);
		for (var i = 0; i < 6; i++) crypto.subtle.digest('SHA-256', data).then(() => ok++, x => failed++);`)
	if h := budgetHeld(e); h > 64<<20 {
		t.Fatalf("held=%d MiB over the 64 MiB budget", h>>20)
	}
	if !e.WaitJS(20*time.Second, `ok + failed === 6`) {
		t.Fatalf("jobs did not settle: ok=%s failed=%s", e.String(`ok`), e.String(`failed`))
	}
	e.Expect(`ok`, "6")
	if h := budgetHeld(e); h != 0 {
		t.Fatalf("held=%d bytes after the jobs settled", h)
	}
}

func TestWAAPIEventDispatchStops(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><div id=d></div></body>`,
		webapitest.Options{Window: webapi.Options{TimeLimit: 300 * time.Millisecond}})
	e.Host.T = nil // terminated handlers are expected
	e.Run(`var started = 0;
		for (var i = 0; i < 50; i++) { var an = d.animate({opacity: [0, 1]}, {duration: 1}); an.onfinish = function () { started++; while (1) {} }; }`)
	e.Advance(10 * time.Millisecond)
	e.Frame()
	e.Advance(10 * time.Millisecond)
	t0 := time.Now()
	e.Frame()
	if d := time.Since(t0); d > 3*time.Second {
		t.Fatalf("one frame took %v: the dispatch went on after a terminated handler", d)
	}
	e.Expect(`started`, "1")
	e.Frame()
	e.Expect(`started`, "2") // the rest goes out with the next frames
	e.W.Close()
	e.Frame()
	if n := e.String(`started`); n != "2" {
		t.Fatalf("handlers ran after Close: started=%s", n)
	}
}

func TestWAAPIEventDispatchPassBudget(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`var fired = 0;
		for (var i = 0; i < 40; i++) { var an = d.animate({opacity: [0, 1]}, {duration: 1}); an.onfinish = function () { fired++; for (var j = 0; j < 3e5; j++) {} }; }`)
	e.Advance(10 * time.Millisecond)
	e.Frame()
	e.Advance(10 * time.Millisecond)
	e.Frame()
	first := e.String(`fired`)
	if first == "40" || first == "0" {
		t.Fatalf("first frame fired %s of 40 events, want a bounded pass", first)
	}
	for i := 0; i < 40 && e.String(`fired`) != "40"; i++ {
		e.Frame()
	}
	e.Expect(`fired`, "40")
	noErrors(t, e)
}
