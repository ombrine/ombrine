package webapi_test

// Regression tests for Go-side copies of page data and their budgets
// (security re-audit 2026-12-24: MR-2, MR-3, W1). Each probe stays far
// below real memory pressure: the budgets are lowered for the test.

import (
	"encoding/base64"
	"runtime"
	"strconv"
	"testing"
	"time"

	"browser/media/mediatest"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// TestEncodedChunkBudget (MR-3): EncodedVideoChunk and EncodedAudioChunk
// copy their payload into Go memory; the copies are charged to the
// page's budget, so script cannot retain any number of them from one
// reused ArrayBuffer, and the charge comes back once they are collected.
func TestEncodedChunkBudget(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: "https://example.test/"})
	defer e.W.Close()
	const limit = 16 << 20
	e.W.SetNetBudgetLimitForTest(limit)
	e.Run(`
	  globalThis.src = new Uint8Array(4 << 20);
	  globalThis.keep = [];
	  globalThis.err = '';
	  for (let i = 0; i < 8; i++) {
	    try {
	      const C = i % 2 ? EncodedAudioChunk : EncodedVideoChunk;
	      keep.push(new C({type: 'key', timestamp: i, data: src}));
	    } catch (e) { err = e.name; break; }
	  }`)
	e.Expect("err", "QuotaExceededError")
	n, _ := strconv.Atoi(e.String("keep.length"))
	if n < 1 || n > limit/(4<<20) {
		t.Fatalf("%d chunks of 4 MiB retained under a %d MiB budget", n, limit>>20)
	}
	e.Expect("keep[0].byteLength", "4194304")
	if held, _, _, _, _ := e.W.NetBudgetUsageForTest(); held > limit {
		t.Fatalf("budget holds %d bytes, over its %d limit", held, limit)
	}
	// dropped chunks give their charge back
	e.Run(`keep = null`)
	ok := false
	for i := 0; i < 50 && !ok; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		ok = e.String(`(() => { try { globalThis.again = new EncodedVideoChunk({type: 'key', timestamp: 0, data: src}); return 'ok'; } catch (e) { return e.name; } })()`) == "ok"
	}
	if !ok {
		t.Fatal("the charge of collected chunks was not released")
	}
	// zero-length chunks cost nothing
	e.Expect(`new EncodedVideoChunk({type: 'delta', timestamp: 1, data: new Uint8Array(0)}).byteLength`, "0")
}

// TestWorkerNameAndQueueBytes (W1): a worker name is bounded, and the
// queue of workers waiting for a slot is bounded in bytes (names and
// script URLs) as well as in workers.
func TestWorkerNameAndQueueBytes(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{Window: webapi.Options{MaxWorkers: 1}})
	defer e.W.Close()
	max := strconv.Itoa(webapi.WorkerMaxNameForTest)
	e.Expect(`(() => { try { new Worker('data:text/javascript,', {name: 'a'.repeat(`+max+` + 1)}); return 'created'; } catch (e) { return e.name; } })()`, "QuotaExceededError")
	// the first worker takes the only slot and stays alive (idle), with
	// a name at the limit
	e.Run(`globalThis.first = new Worker('data:text/javascript,', {name: 'n'.repeat(` + max + `)});`)
	// 16 more (the worker count cap is MaxWorkers*16) with 1.5 MiB
	// script URLs: the byte cap refuses some with an error event
	e.Run(`
	  globalThis.errors = 0;
	  globalThis.ws = [];
	  const big = 'data:text/javascript,//' + 'a'.repeat(3 << 19);
	  for (let i = 0; i < 16; i++) {
	    const w = new Worker(big, {name: 'q' + i});
	    w.onerror = () => errors++;
	    ws.push(w);
	  }`)
	n, bytes := e.W.QueuedWorkersForTest()
	if bytes > webapi.WorkerQueueMaxBytesForTest {
		t.Fatalf("%d queued workers account %d bytes, over the %d cap", n, bytes, webapi.WorkerQueueMaxBytesForTest)
	}
	if n >= 16 || n < 1 {
		t.Fatalf("%d of 16 workers with 1.5 MiB script URLs queued", n)
	}
	waitJS(t, e, "errors === "+strconv.Itoa(16-n))
	if live := e.W.LiveWorkers(); live != 1 {
		t.Fatalf("%d live workers, want 1", live)
	}
}

// TestMSEPageBudget (MR-2): the SourceBuffers of every MediaSource of a
// page share one budget; past it appendBuffer throws QuotaExceededError,
// and detaching a MediaSource gives its bytes back.
func TestMSEPageBudget(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body></body>`)
	defer e.W.Close()
	spec := mediatest.Spec{Video: true, Audio: true, W: 16, H: 16, FPS: 10, Duration: 2 * time.Second}
	init := base64.StdEncoding.EncodeToString(mediatest.Header(spec))
	seg := mediatest.EncodeSamples(spec.Samples(0, time.Second))
	e.Run(mediaLog + `
	  function b64(s) { const b = atob(s); const u = new Uint8Array(b.length); for (let i = 0; i < b.length; i++) u[i] = b.charCodeAt(i); return u; }
	  globalThis.init = b64('` + init + `');
	  globalThis.seg = b64('` + base64.StdEncoding.EncodeToString(seg) + `');
	  globalThis.R = {ok: [], quota: [], other: ''};
	  globalThis.mss = []; globalThis.vids = []; globalThis.sbs = [];
	  // attach a MediaSource, append the init segment, then (when go)
	  // one second of media
	  globalThis.openMS = function (i) {
	    return new Promise(res => {
	      const ms = new MediaSource();
	      const v = document.createElement('video');
	      v.muted = true;
	      document.body.append(v);
	      mss.push(ms); vids.push(v);
	      ms.addEventListener('sourceopen', () => {
	        const sb = ms.addSourceBuffer('video/x-fake; codecs="fakev,fakea"');
	        sbs.push(sb);
	        sb.addEventListener('updateend', () => res(sb), {once: true});
	        sb.appendBuffer(init);
	      }, {once: true});
	      v.src = URL.createObjectURL(ms);
	    });
	  };
	  globalThis.media = function (i) {
	    return new Promise(res => {
	      const sb = sbs[i];
	      try {
	        sb.appendBuffer(seg);
	        sb.addEventListener('updateend', () => { R.ok.push(i); res(); }, {once: true});
	      } catch (e) {
	        if (e.name === 'QuotaExceededError') R.quota.push(i); else R.other += e.name;
	        res();
	      }
	    });
	  };
	  globalThis.step = 0;
	  (async () => { await openMS(0); await media(0); step = 1; })();
	`)
	waitJS(t, e, "step === 1")
	e.Expect("R.ok.join()", "0")
	// the first player's frames (payload plus per-frame overhead) set
	// the scale: the budget holds two of them, not three
	one := e.W.MSEBudgetUsedForTest()
	if one < int64(len(seg)) {
		t.Fatalf("one second of media charges %d bytes, less than its %d bytes", one, len(seg))
	}
	limit := 2*one + int64(len(seg))/2
	e.W.SetMSEBudgetLimitForTest(limit)
	e.Run(`(async () => { for (let i = 1; i < 4; i++) { await openMS(i); await media(i); } step = 2; })();`)
	waitJS(t, e, "step === 2")
	e.Expect("[R.ok.join(), R.quota.join(), R.other].join('|')", "0,1|2,3|")
	if used := e.W.MSEBudgetUsedForTest(); used > limit {
		t.Fatalf("MSE budget holds %d bytes, over its %d limit", used, limit)
	}
	// detaching the first MediaSource releases its frames
	e.Run(`vids[0].removeAttribute('src'); vids[0].load();`)
	waitJS(t, e, "mss[0].readyState === 'closed'")
	if used := e.W.MSEBudgetUsedForTest(); used > limit-one/2 {
		t.Fatalf("detach left %d bytes charged (one player: %d)", used, one)
	}
	e.Run(`step = 0; media(2).then(() => step = 3);`)
	waitJS(t, e, "step === 3")
	e.Expect("R.ok.join()", "0,1,2")
}
