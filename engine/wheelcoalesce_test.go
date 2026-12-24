package engine

import (
	"context"
	"testing"
	"time"

	"browser/platform"
)

// Wheel events queued behind a long task are coalesced like pointer moves:
// consecutive wheel events with the same modifiers and delta mode become
// one event with the summed deltas (at the latest position). Nothing is
// merged across other input (a move, a button press, a key) or across a
// change of modifiers or delta mode.
func TestWheelCoalescing(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0">
<div id=a style="height:5000px">a</div>
<script>var ev = [];
addEventListener("wheel", function (e) {
  ev.push("wheel:" + e.deltaX + "," + e.deltaY + ":" + e.deltaMode + (e.altKey ? ":alt" : "") + "@" + e.clientX + "," + e.clientY);
});
["mousemove", "mousedown"].forEach(function (t) {
  document.addEventListener(t, function (e) { ev.push(t + "@" + e.clientX + "," + e.clientY); });
});</script>`})
	// (no smooth scrolling: this test is about coalescing; a wheel the
	// loop scrolls for itself while a compositor smooth scroll runs cuts
	// that animation short, which made the final offset depend on timing)
	tp := newWebPage(t, func(c *Config) { c.NoSmoothScroll = true })
	tp.load(s.URL + "/p")
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tp.Do(context.Background(), func(*Doc) { close(started); <-release })
	}()
	<-started
	for i := 0; i < 10; i++ {
		tp.SendInput(platform.WheelEvent{X: 100 + i, Y: 100, DY: 10})
	}
	tp.SendInput(platform.WheelEvent{X: 120, Y: 100, DX: 3, DY: 5, Mods: platform.ModAlt})
	tp.SendInput(platform.WheelEvent{X: 121, Y: 100, DX: 4, DY: 5, Mods: platform.ModAlt})
	tp.SendInput(platform.WheelEvent{X: 122, Y: 100, DY: 1, DeltaMode: platform.DeltaLine})
	tp.SendInput(platform.WheelEvent{X: 123, Y: 100, DY: 2, DeltaMode: platform.DeltaLine})
	tp.SendInput(platform.WheelEvent{X: 124, Y: 100, DY: 7})
	tp.SendInput(platform.MouseEvent{X: 130, Y: 110, Kind: platform.MouseMove})
	tp.SendInput(platform.WheelEvent{X: 130, Y: 110, DY: 20})
	tp.SendInput(platform.WheelEvent{X: 131, Y: 110, DY: 20})
	tp.SendInput(platform.MouseEvent{X: 131, Y: 110, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.WheelEvent{X: 131, Y: 110, DY: 30})
	tp.Page.mu.Lock()
	queued := tp.Page.queue.len()
	tp.Page.mu.Unlock()
	close(release)
	<-done
	if queued > 9 {
		t.Errorf("%d input tasks queued; want consecutive wheel events coalesced", queued)
	}
	tp.idle()
	// the scroll may still be landing (compositor and loop scrolls are
	// applied asynchronously): wait for it, then read the log
	wantY := 100 + 10 + 3*int(lineScroll) + 7 + 40 + 30
	deadline := time.Now().Add(testTimeout)
	for y := 0; time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		tp.do(func(d *Doc) { _, sy := d.Scroll(); y = int(sy) })
		if y == wantY {
			break
		}
	}
	tp.Eval(`console.log("ev=" + ev.join(" ") + " y=" + scrollY)`)
	tp.waitFor("event log", func(*Doc) bool { return len(tp.logs.get("log ev=")) > 0 })
	got := tp.logs.get("log ev=")[0]
	want := "wheel:0,100:0@109,100 wheel:7,10:0:alt@121,100 wheel:0,3:1@123,100 wheel:0,7:0@124,100 " +
		"mousemove@130,110 wheel:0,40:0@131,110 mousedown@131,110 wheel:0,30:0@131,110 y=" +
		itoa(wantY)
	if got != want {
		t.Errorf("events\n got %s\nwant %s", got, want)
	}
}
