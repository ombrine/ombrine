package ui

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/platform"
)

// TestUICtrlWheelGoesToPage: Ctrl+wheel is dispatched to the page first;
// the browser zooms only if the page did not cancel it (a non-passive
// listener), or did not answer in time.
func TestUICtrlWheelGoesToPage(t *testing.T) {
	old := wheelZoomTimeout
	wheelZoomTimeout = 5 * time.Second // a loaded test machine must not time out
	t.Cleanup(func() { wheelZoomTimeout = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>w0</title><body style="margin:0">
<div id=c style="height:200px">c</div><div id=busy style="height:100px">busy</div>
<script>var n = 0;
document.getElementById("c").addEventListener("wheel", function (e) {
  if (e.ctrlKey) e.preventDefault();
  document.title = "w" + (++n);
}, {passive: false});
document.getElementById("busy").addEventListener("wheel", function (e) {
  var end = Date.now() + 1500; while (Date.now() < end) {}
  e.preventDefault();
  document.title = "busy";
}, {passive: false});
addEventListener("wheel", function (e) { e.preventDefault(); });
</script>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("w0")
	var base float64
	h.call(func() { base = h.b.cur().zoom })
	zoom := func() (z float64) {
		h.call(func() { z = h.b.cur().zoom / base })
		return
	}
	ch := int(chromeH)
	// canceled by the page: no browser zoom
	h.win.Inject(platform.WheelEvent{X: 100, Y: ch + 50, DY: -48, Mods: platform.ModCtrl})
	h.waitTitle("w1")
	// not canceled (only a default-passive window listener): one zoom step
	h.win.Inject(platform.WheelEvent{X: 100, Y: ch + 400, DY: -48, Mods: platform.ModCtrl})
	waitUntil(t, "zoom after an uncanceled Ctrl+wheel", func() bool { return zoom() != 1 })
	if z := zoom(); math.Abs(z-1.1) > 1e-9 {
		t.Fatalf("zoom %v after one canceled and one uncanceled Ctrl+wheel, want 1.1", z)
	}
	// small deltas (trackpad pinch) accumulate into one step
	for i := 0; i < 3; i++ {
		h.win.Inject(platform.WheelEvent{X: 100, Y: ch + 400, DY: 5, Mods: platform.ModCtrl})
	}
	h.win.Inject(platform.WheelEvent{X: 100, Y: ch + 50, DY: 5, Mods: platform.ModCtrl}) // canceled: resets
	h.waitTitle("w2")
	for i := 0; i < 4; i++ {
		h.win.Inject(platform.WheelEvent{X: 100, Y: ch + 400, DY: 5, Mods: platform.ModCtrl})
	}
	waitUntil(t, "zoom out after accumulated small deltas", func() bool { return zoom() != 1.1 })
	if z := zoom(); math.Abs(z-1) > 1e-9 {
		t.Fatalf("zoom %v, want 1 (one step out)", z)
	}
	// a page too busy to answer in time: the browser zooms anyway
	h.call(func() { wheelZoomTimeout = 100 * time.Millisecond })
	start := time.Now()
	h.win.Inject(platform.WheelEvent{X: 100, Y: ch + 250, DY: -48, Mods: platform.ModCtrl})
	waitUntil(t, "zoom while the page is busy", func() bool { return zoom() != 1 })
	if d := time.Since(start); d > 1400*time.Millisecond {
		t.Errorf("zoom waited %v for a busy page", d)
	}
	h.waitTitle("busy")
}

// TestUICtrlWheelOverChromeIgnored: Ctrl+wheel over the tab strip or
// toolbar must be ignored (matching Chromium), while Ctrl+wheel over the
// page still zooms.
func TestUICtrlWheelOverChromeIgnored(t *testing.T) {
	old := wheelZoomTimeout
	wheelZoomTimeout = 5 * time.Second
	t.Cleanup(func() { wheelZoomTimeout = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>chrome-wheel</title><body style="margin:0">hi</body>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("chrome-wheel")
	var base float64
	h.call(func() { base = h.b.cur().zoom })
	zoom := func() (z float64) {
		h.call(func() { z = h.b.cur().zoom / base })
		return
	}
	// Tab strip and toolbar: must not zoom or accumulate delta. Follow with
	// a page Ctrl+wheel on the same FIFO event stream so we know all three
	// events were processed: zoom must step exactly once (to 1.1), not 2-3x.
	h.win.Inject(platform.WheelEvent{X: 100, Y: 10, DY: -48, Mods: platform.ModCtrl})
	h.win.Inject(platform.WheelEvent{X: 100, Y: int(tabH) + 10, DY: -48, Mods: platform.ModCtrl})
	h.win.Inject(platform.WheelEvent{X: 100, Y: int(chromeH) + 50, DY: -48, Mods: platform.ModCtrl})
	waitUntil(t, "zoom over page", func() bool { return zoom() != 1 })
	var acc float64
	h.call(func() { acc = h.b.zoomAcc })
	if z := zoom(); math.Abs(z-1.1) > 1e-9 {
		t.Fatalf("zoom after chrome+chrome+page Ctrl+wheel = %v, want 1.1 (chrome wheels must be ignored)", z)
	}
	if acc != 0 {
		t.Fatalf("zoomAcc = %v, want 0", acc)
	}
}
