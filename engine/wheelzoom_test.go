package engine

import (
	"testing"
	"time"

	"browser/platform"
)

// A zoom wheel event (Ctrl+wheel, trackpad pinch) reaches the page as a
// cancelable wheel event with ctrlKey; SendZoomWheel reports whether the
// page canceled it, and it never scrolls. preventDefault in wheel
// listeners on window/document/root/body registered without passive is
// ignored (default passive), unless they were added with passive:false.
func TestZoomWheelDeliveredToPage(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0">
<div id=c style="height:200px">c</div><div id=d style="height:200px">d</div><div style="height:5000px"></div>
<script>var ev = [], cancelDoc = false;
document.getElementById("c").addEventListener("wheel", function (e) {
  if (e.ctrlKey) e.preventDefault();
  ev.push("c:" + e.ctrlKey + ":" + e.cancelable + ":" + e.defaultPrevented);
}, {passive: false});
addEventListener("wheel", function (e) { e.preventDefault(); ev.push("win:" + e.target.id + ":" + e.defaultPrevented); });
document.body.onwheel = function (e) { e.preventDefault(); ev.push("body:" + e.defaultPrevented); };
document.addEventListener("wheel", function (e) { if (cancelDoc) e.preventDefault(); }, {passive: false});
</script>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	send := func(x, y int, dy float64) bool {
		t.Helper()
		ch := make(chan bool, 1)
		tp.SendZoomWheel(platform.WheelEvent{X: x, Y: y, DY: dy, Mods: platform.ModCtrl}, func(c bool) { ch <- c })
		select {
		case c := <-ch:
			return c
		case <-time.After(10 * time.Second):
			t.Fatal("SendZoomWheel: no answer")
			return false
		}
	}
	if !send(50, 50, -100) {
		t.Error("wheel over #c (non-passive listener cancels it) reported not canceled")
	}
	if send(50, 300, -100) {
		t.Error("wheel over #d (only default-passive listeners) reported canceled")
	}
	// a plain Ctrl+wheel through SendInput is dispatched without scrolling
	tp.SendInput(platform.WheelEvent{X: 50, Y: 300, DY: 300, Mods: platform.ModCtrl})
	tp.idle()
	tp.Eval(`cancelDoc = true`)
	tp.idle() // input tasks run before dom-manipulation ones
	if !send(50, 300, 100) {
		t.Error("document listener with passive:false did not cancel")
	}
	tp.Eval(`console.log("ev=" + ev.join(" ") + " y=" + scrollY)`)
	tp.waitFor("event log", func(*Doc) bool { return len(tp.logs.get("log ev=")) > 0 })
	got := tp.logs.get("log ev=")[0]
	want := "c:true:true:true body:true win:c:true " + // canceled by #c's listener
		"body:false win:d:false " + // SendZoomWheel over #d: default-passive listeners cannot cancel
		"body:false win:d:false " + // SendInput Ctrl+wheel: no scroll
		"body:false win:d:true y=0" // document listener with passive:false cancels
	if got != want {
		t.Errorf("events\n got %s\nwant %s", got, want)
	}
}

// A page that is closed answers a zoom wheel at once (not canceled).
func TestZoomWheelClosedPage(t *testing.T) {
	tp := newWebPage(t)
	tp.Close()
	ch := make(chan bool, 1)
	tp.SendZoomWheel(platform.WheelEvent{DY: -100, Mods: platform.ModCtrl}, func(c bool) { ch <- c })
	select {
	case c := <-ch:
		if c {
			t.Error("closed page reported canceled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer from a closed page")
	}
}

// Pointer events report detail 0 (Pointer Events 3); mousedown, mouseup
// and click carry the click count. got/lostpointercapture are
// PointerEvents too.
func TestPointerEventDetailZero(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0">
<div id=b style="height:100px">b</div>
<script>var ev = [], b = document.getElementById("b");
["pointerdown", "pointerup", "mousedown", "mouseup", "click"].forEach(function (t) {
  b.addEventListener(t, function (e) { ev.push(t + ":" + e.detail); });
});
b.addEventListener("pointerdown", function (e) { b.setPointerCapture(e.pointerId); });
b.addEventListener("gotpointercapture", function (e) { ev.push("got:" + e.detail + ":" + (e instanceof PointerEvent)); });
</script>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	for i := 0; i < 2; i++ {
		tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	tp.idle()
	tp.Eval(`console.log("ev=" + ev.join(" "))`)
	tp.waitFor("event log", func(*Doc) bool { return len(tp.logs.get("log ev=")) > 0 })
	got := tp.logs.get("log ev=")[0]
	want := "pointerdown:0 mousedown:1 got:0:true pointerup:0 mouseup:1 click:1 " +
		"pointerdown:0 mousedown:2 got:0:true pointerup:0 mouseup:2 click:2"
	if got != want {
		t.Errorf("events\n got %s\nwant %s", got, want)
	}
}
