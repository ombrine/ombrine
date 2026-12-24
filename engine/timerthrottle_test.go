package engine

import (
	"testing"
	"time"
)

// jsNum evaluates expr in the top document on the loop (webWin:
// worker_test.go).
func jsNum(tp *testPage, expr string) float64 {
	tp.t.Helper()
	var n float64
	tp.do(func(d *Doc) {
		w := webWin(d)
		if w == nil {
			tp.t.Fatal("no webapi window")
		}
		v, err := w.Eval(expr)
		if err != nil {
			tp.t.Fatalf("%s: %v", expr, err)
		}
		n, _ = w.Runtime().ToNumber(v)
	})
	return n
}

func throttleMode(tp *testPage) string {
	var m string
	tp.do(func(d *Doc) { m = webWin(d).TimerThrottling() })
	return m
}

// A hidden page's timers run at 1 s wake-ups (webapi/timerthrottle.go),
// not when the page made sound in the last 30 s; showing the page brings
// them back at once; a document created in a hidden tab is hidden.
func TestTimerThrottleHiddenPage(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body><div id=d></div><script>var runs = 0, last = 0;
setInterval(function(){ runs++; last = Date.now(); document.getElementById("d").textContent = runs }, 16)</script>`,
		"/q": `<!doctype html><body>q`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	time.Sleep(300 * time.Millisecond)
	if n := jsNum(tp, "runs"); n < 5 {
		t.Fatalf("visible page: %v interval runs in 300 ms", n)
	}
	tp.SetVisible(false)
	if m := throttleMode(tp); m != "basic" {
		t.Errorf("hidden page throttling %q, want basic", m)
	}
	time.Sleep(1100 * time.Millisecond) // the wake-up of the second being
	n0 := jsNum(tp, "runs")
	time.Sleep(3 * time.Second)
	n1 := jsNum(tp, "runs")
	if d := n1 - n0; d < 2 || d > 4 {
		t.Errorf("hidden page: %v runs of a 16 ms interval in 3 s, want 3 (one a second)", d)
	}
	if ms := int64(jsNum(tp, "last")) % 1000; ms > 150 {
		t.Errorf("hidden page: last run %d ms after a whole second, want aligned wake-ups", ms)
	}

	// sound: no throttling (Chromium: 30 s after the last sound)
	tp.do(func(d *Doc) { d.ds.p.audio.lastLoud.Store(time.Now().UnixNano()) })
	if m := throttleMode(tp); m != "" {
		t.Errorf("audible hidden page throttling %q, want none", m)
	}
	time.Sleep(1200 * time.Millisecond) // a pending wake-up may come first
	n0 = jsNum(tp, "runs")
	time.Sleep(time.Second)
	if d := jsNum(tp, "runs") - n0; d < 15 {
		t.Errorf("audible hidden page: %v runs of a 16 ms interval in 1 s", d)
	}
	var rt bool
	tp.do(func(d *Doc) { rt = d.ds.p.realtimeActive() })
	if !rt {
		t.Error("realtimeActive false for a page that just made sound")
	}
	tp.do(func(d *Doc) { d.ds.p.audio.lastLoud.Store(time.Now().Add(-31 * time.Second).UnixNano()) })
	if m := throttleMode(tp); m == "" {
		t.Error("hidden page 31 s after sound not throttled")
	}

	// shown again: due timers run promptly
	tp.SetVisible(true)
	time.Sleep(200 * time.Millisecond)
	n0 = jsNum(tp, "runs")
	time.Sleep(300 * time.Millisecond)
	if d := jsNum(tp, "runs") - n0; d < 5 {
		t.Errorf("visible again: %v runs of a 16 ms interval in 300 ms", d)
	}

	// a navigation in a hidden tab: the new document is hidden from the
	// start, with the page's hide time
	tp.SetVisible(false)
	tp.load(s.URL + "/q")
	if v := jsNum(tp, `document.visibilityState == "hidden" ? 1 : 0`); v != 1 {
		t.Error("document created in a hidden tab is not hidden")
	}
	if m := throttleMode(tp); m == "" {
		t.Error("document created in a hidden tab is not throttled")
	}
}
