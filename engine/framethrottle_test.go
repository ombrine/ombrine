package engine

import (
	"encoding/json"
	"image"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// throttleChild counts its animation frames and posts the count of each
// second to its parent, tagged with its query string.
const throttleChild = `<!doctype html><body><script>
var n = 0; function f() { n++; requestAnimationFrame(f); } requestAnimationFrame(f);
setInterval(function () { parent.postMessage(JSON.stringify({id: location.search.slice(1), n: n}), "*"); n = 0; }, 1000);
</script></body>`

// throttleParent keeps the latest per-second count of every frame in R.
const throttleParent = `<!doctype html><html><body style="margin:0;height:4000px">
<style>iframe{width:50px;height:50px;border:0}</style>
<script>window.R = {}; addEventListener("message", function (e) { var d = JSON.parse(e.data); R[d.id] = d.n; });</script>
`

// readThrottleCounts returns the page's R (frame id → animation frames
// in its last whole second).
func readThrottleCounts(t *testing.T, tp *testPage, seq *int) map[string]int {
	t.Helper()
	*seq++
	tag := "R" + strconv.Itoa(*seq) + ":"
	tp.Eval(`console.log("` + tag + `" + JSON.stringify(window.R))`)
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if l := tp.logs.get("log " + tag); len(l) > 0 {
			var m map[string]int
			if err := json.Unmarshal([]byte(strings.TrimSpace(l[0])), &m); err != nil {
				t.Fatalf("bad counts %q: %v", l[0], err)
			}
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("page loop unresponsive")
	return nil
}

// TestHiddenCrossOriginFramesThrottled: requestAnimationFrame stops in a
// cross-origin frame whose element is display: none or entirely outside
// the viewport, as Chromium throttles their rendering, and resumes when
// the frame is scrolled into view; visible, visibility: hidden and
// same-origin frames keep running (testdata/oracle/js/raf-throttle-
// hidden-frames checks the same against Chromium).
func TestHiddenCrossOriginFramesThrottled(t *testing.T) {
	sc := newServer(t, map[string]string{"/c": throttleChild})
	cross := "http://localhost:" + sc.URL[strings.LastIndexByte(sc.URL, ':')+1:] + "/c"
	s := newServer(t, map[string]string{"/c": throttleChild, "/p": throttleParent +
		`<iframe src="` + cross + `?visible"></iframe>` +
		`<iframe style="display:none" src="` + cross + `?displaynone"></iframe>` +
		`<iframe style="position:absolute;left:0;top:3000px" src="` + cross + `?offscreen"></iframe>` +
		`<iframe style="visibility:hidden" src="` + cross + `?hidden"></iframe>` +
		`<iframe style="display:none" src="/c?samedisplaynone"></iframe>` +
		`</body></html>`})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/p")
	seq := 0
	time.Sleep(2500 * time.Millisecond)
	m := readThrottleCounts(t, tp, &seq)
	t.Logf("animation frames per second: %v", m)
	if m["visible"] < 10 {
		t.Skipf("only %d animation frames per second in a visible frame (machine too slow)", m["visible"])
	}
	for _, id := range []string{"hidden", "samedisplaynone"} {
		if m[id] < 10 {
			t.Errorf("%s frame: %d animation frames per second, want it running", id, m[id])
		}
	}
	for _, id := range []string{"displaynone", "offscreen"} {
		if m[id] > 2 {
			t.Errorf("%s cross-origin frame: %d animation frames per second, want it throttled", id, m[id])
		}
	}
	// scrolled into view: the offscreen frame runs again
	tp.Eval(`scrollTo(0, 2900)`)
	time.Sleep(2200 * time.Millisecond)
	m = readThrottleCounts(t, tp, &seq)
	t.Logf("after scrolling: %v", m)
	if m["offscreen"] < 10 {
		t.Errorf("offscreen frame scrolled into view: %d animation frames per second, want it running", m["offscreen"])
	}
	if m["displaynone"] > 2 {
		t.Errorf("display:none frame: %d animation frames per second after scrolling", m["displaynone"])
	}
}

// TestHiddenCrossOriginFramesNoRendering: a page whose only animation
// loops run in hidden cross-origin frames stops rendering (no rendering
// steps, no frames delivered) once the frames are throttled: an ad
// frame below the fold no longer keeps an idle page at the frame rate.
func TestHiddenCrossOriginFramesNoRendering(t *testing.T) {
	var frames atomic.Int64
	sc := newServer(t, map[string]string{
		"/c": `<!doctype html><body><div id=d style="width:20px;height:20px;background:red"></div><script>
var n = 0; function f() { n++; d.style.marginLeft = (n % 20) + "px"; requestAnimationFrame(f); } requestAnimationFrame(f);
</script></body>`,
	})
	cross := "http://localhost:" + sc.URL[strings.LastIndexByte(sc.URL, ':')+1:] + "/c"
	srv2 := newServer(t, map[string]string{"/p": `<!doctype html><body style="margin:0;height:4000px">
<iframe style="display:none" src="` + cross + `?a"></iframe>
<iframe style="position:absolute;top:3000px" src="` + cross + `?b"></iframe></body>`})
	tp := newWebPage(t, func(c *Config) {
		c.OnFrame = func(*image.RGBA, image.Rectangle) { frames.Add(1) }
	})
	tp.Navigate(srv2.URL + "/p")
	time.Sleep(1500 * time.Millisecond)
	f0 := frames.Load()
	var steps0 uint64
	tp.do(func(d *Doc) { steps0 = d.ds.p.paintSeq })
	time.Sleep(1500 * time.Millisecond)
	var steps1 uint64
	tp.do(func(d *Doc) { steps1 = d.ds.p.paintSeq })
	f1 := frames.Load()
	t.Logf("%d frames, %d painting steps in 1.5 s", f1-f0, steps1-steps0)
	if steps1-steps0 > 5 || f1-f0 > 5 {
		t.Errorf("idle page with only hidden cross-origin animation frames: %d painting steps, %d frames in 1.5 s", steps1-steps0, f1-f0)
	}
}
