package engine

import (
	"testing"
	"time"
)

// SharedArrayBuffer, Atomics and shared memory end to end: exposure
// follows the page's cross-origin isolation (coi.go), dedicated workers
// of an isolated page share memory with it, Atomics.wait in a worker is
// woken by the window's Atomics.notify, and terminate() interrupts a
// worker blocked in a wait.

var coiWorkerHdr = map[string]string{"Cross-Origin-Embedder-Policy": "require-corp"}

const coiSABWorker = `onmessage = function(e) {
  var a = new Int32Array(e.data.sab);
  if (e.data.op == "wait") { postMessage("waiting"); postMessage("wait " + Atomics.wait(a, 0, 0) + " " + typeof SharedArrayBuffer); }
  else { postMessage("blocking"); Atomics.wait(a, 1, 0); postMessage("woke"); }
};`

func TestCOISharedArrayBufferExposure(t *testing.T) {
	probe := `<script>console.log('sab ' + typeof SharedArrayBuffer + ' ' + typeof Atomics + ' ' + crossOriginIsolated)</script>`
	sites := newReSites(t, map[string]reRoute{
		"A/iso":   {hdr: coiIsoHdr, body: probe},
		"A/plain": {body: probe},
		"A/coop":  {hdr: coiHdr("Cross-Origin-Opener-Policy", "same-origin"), body: probe},
		"A/ppoff": {hdr: coiMerge(coiIsoHdr, coiHdr("Permissions-Policy", "cross-origin-isolated=()")), body: probe},
	})
	for path, want := range map[string]string{
		"/iso":   "sab function object true",
		"/plain": "sab undefined object false",
		"/coop":  "sab undefined object false",
		"/ppoff": "sab undefined object false",
	} {
		tp := newWebPage(t)
		tp.load(sites.A.URL + path)
		if !reWait(tp, want) {
			t.Errorf("%s: want %q; logs %q", path, want, tp.logs.get(""))
		}
	}
}

func TestCOIWorkerAtomicsWaitNotify(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/top": {hdr: coiIsoHdr, body: `<script>
var sab = new SharedArrayBuffer(16), a = new Int32Array(sab);
var w = new Worker('/w.js');
function poke() { if (Atomics.notify(a, 0, 1) == 0) setTimeout(poke, 2) }
w.onmessage = function(e) { console.log('w ' + e.data); if (e.data == 'waiting') poke() };
w.onerror = function() { console.log('w error') };
w.postMessage({op: 'wait', sab: sab});
</script>`},
		"A/w.js": {ct: "text/javascript", hdr: coiWorkerHdr, body: coiSABWorker},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/top")
	if !reWait(tp, "w wait ok function") {
		t.Fatalf("worker not woken by notify; logs %q", tp.logs.get(""))
	}
}

func TestCOIWorkerTerminateDuringWait(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/top": {hdr: coiIsoHdr, body: `<script>
var w = new Worker('/w.js');
w.onmessage = function(e) { console.log('w ' + e.data); if (e.data == 'blocking') setTimeout(function() { w.terminate(); console.log('terminated') }, 20) };
w.postMessage({op: 'block', sab: new SharedArrayBuffer(8)});
</script>`},
		"A/w.js": {ct: "text/javascript", hdr: coiWorkerHdr, body: coiSABWorker},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/top")
	if !reWait(tp, "terminated") {
		t.Fatalf("logs %q", tp.logs.get(""))
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		live := -1
		tp.do(func(d *Doc) {
			if w, ok := d.ds.win.(*webWindow); ok {
				live = w.LiveWorkers()
			}
		})
		if live == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker blocked in Atomics.wait still live after terminate (%d); logs %q", live, tp.logs.get(""))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(tp.logs.get("log w woke")) != 0 {
		t.Error("terminated worker ran on after its wait")
	}
}
