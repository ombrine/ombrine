package engine

import (
	"image"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestRAFHeavyCallbacksStillPaint: a frame that runs animation frame
// callbacks is painted (Chrome semantics), even when the callbacks are
// expensive. Before the fix, rAF time counted as rendering cost, so the
// following frames became light steps that ran the callbacks (the page
// drew its canvas or WebGL frame) but never painted: a 30 ms callback
// gave 33 rAF/s and 0 painted frames.
func TestRAFHeavyCallbacksStillPaint(t *testing.T) {
	checkRAFPainted(t, `<!doctype html><html><body style="margin:0">
<canvas id=c width=200 height=200></canvas><script>
window.a = 0; const ctx = document.getElementById("c").getContext("2d");
function A() {
  a++; const t = performance.now(); while (performance.now() - t < 20) {}
  ctx.fillStyle = "rgb(" + (a * 37 % 256) + ",0,0)"; ctx.fillRect(0, 0, 200, 200);
  requestAnimationFrame(A);
}
requestAnimationFrame(A);
</script></body></html>`)
}

// checkRAFPainted loads page (whose rAF loop counts window.a and redraws
// a canvas every frame) and requires most animation frames to be painted.
func checkRAFPainted(t *testing.T, page string) {
	var frames atomic.Int64
	s := newServer(t, map[string]string{"/p": page})
	tp := newWebPage(t, func(c *Config) {
		c.OnFrame = func(*image.RGBA, image.Rectangle) { frames.Add(1) }
	})
	tp.Navigate(s.URL + "/p")
	seq := 0
	readRAF := func() int {
		seq++
		tag := "RAF" + strconv.Itoa(seq) + ":"
		tp.Eval(`console.log("` + tag + `" + window.a)`)
		deadline := time.Now().Add(testTimeout)
		for time.Now().Before(deadline) {
			if l := tp.logs.get("log " + tag); len(l) > 0 {
				n, _ := strconv.Atoi(strings.TrimSpace(l[0]))
				return n
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("page loop unresponsive")
		return 0
	}
	time.Sleep(500 * time.Millisecond)
	r0, f0 := readRAF(), frames.Load()
	time.Sleep(1500 * time.Millisecond)
	r1, f1 := readRAF(), frames.Load()
	raf, painted := r1-r0, int(f1-f0)
	t.Logf("%d animation frames, %d painted", raf, painted)
	if raf < 5 {
		t.Skipf("only %d animation frames ran (machine too slow)", raf)
	}
	if painted < raf*6/10 {
		t.Errorf("%d animation frames ran but only %d frames were painted", raf, painted)
	}
}

// TestRAFExpensivePaintDoesNotDropFrames verifies that after parsing
// finishes, a slow render step (cost > frameInterval) does not turn the
// next rAF tick into a callbacks-only lightStep (which discards canvas/
// WebGL draws and halves presented FPS), and does not insert an artificial
// idle backoff delay when no tasks are waiting on the event loop.
func TestRAFExpensivePaintDoesNotDropFrames(t *testing.T) {
	u := imgServer(t, `<!doctype html><body><script>
function tick() { requestAnimationFrame(tick); }
requestAnimationFrame(tick);
</script>`, nil)
	tp := newTestPage(t, true)
	tp.load(u + "/p")
	tp.do(func(d *Doc) {
		p := tp.Page
		p.sched.cost = 20 * time.Millisecond
		p.sched.end = time.Now()
		p.lastFrame = time.Now().Add(-frameInterval)
		if p.wantsLightFrame() {
			t.Errorf("wantsLightFrame()=true after parsing with active rAF; would run rAF without painting")
		}
		if d := p.layoutDelay(); d > 0 {
			t.Errorf("layoutDelay()=%v with empty task queue; expected 0", d)
		}
		// With queued work waiting, backoff still yields time to tasks.
		p.post("test", func() {})
		if d := p.layoutDelay(); d <= 0 {
			t.Errorf("layoutDelay()=%v with queued tasks; expected backoff > 0", d)
		}
		p.pop()
	})
}
