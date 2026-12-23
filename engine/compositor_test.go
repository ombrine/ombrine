package engine

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/layout"
	"browser/platform"
)

// withScrollbarSize sets layout's classic scrollbar width for the test
// (0: overlay scrollbars).
func withScrollbarSize(t *testing.T, w float64) {
	old, oldThin := layout.ScrollbarSize, layout.ThinScrollbarSize
	layout.ScrollbarSize = w
	if w == 0 {
		layout.ThinScrollbarSize = 0
	}
	t.Cleanup(func() { layout.ScrollbarSize, layout.ThinScrollbarSize = old, oldThin })
}

// Compositor-side scrolling (compositor.go): frames at the new offset
// while the event loop is busy, and the cases that must still go through
// the loop.

// frameLog records the frames a page presents.
type frameLog struct {
	mu     sync.Mutex
	frames []loggedFrame
	keep   bool // keep full copies
}

type loggedFrame struct {
	at    time.Time
	probe color.RGBA
	img   *image.RGBA
}

// probeX, probeY is the device pixel the stripes tests look at.
const probeX, probeY = 400, 50

func (fl *frameLog) onFrame(img *image.RGBA, dirty image.Rectangle) {
	f := loggedFrame{at: time.Now(), probe: img.RGBAAt(probeX, probeY)}
	if fl.keep {
		f.img = image.NewRGBA(img.Rect)
		copy(f.img.Pix, img.Pix)
	}
	fl.mu.Lock()
	fl.frames = append(fl.frames, f)
	fl.mu.Unlock()
}

// waitProbe waits until a frame presented after since shows want at the
// probe and returns it.
func (fl *frameLog) waitProbe(t *testing.T, since time.Time, want color.RGBA, limit time.Duration) (loggedFrame, bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		fl.mu.Lock()
		for _, f := range fl.frames {
			if f.at.After(since) && f.probe == want {
				fl.mu.Unlock()
				return f, true
			}
		}
		fl.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}
	return loggedFrame{}, false
}

// stripeColor is the background of stripe i of stripesPage.
func stripeColor(i int) color.RGBA {
	return color.RGBA{uint8(i * 4 % 256), 200, uint8(255 - i*4%256), 255}
}

// stripesPage is a 6000 px document of 100 px stripes with a fixed
// header (top left, opaque) and a semi-transparent fixed badge.
func stripesPage(extraHead, extraBody string) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><style>html,body{margin:0}.s{height:100px}</style>` + extraHead + `</head><body>`)
	b.WriteString(`<div id=hdr style="position:fixed;top:0;left:0;width:200px;height:30px;background:rgb(0,0,255)"></div>`)
	b.WriteString(`<div id=badge style="position:fixed;bottom:10px;left:10px;width:50px;height:20px;background:rgba(255,0,0,0.5);border-radius:6px"></div>`)
	for i := 0; i < 60; i++ {
		c := stripeColor(i)
		fmt.Fprintf(&b, `<div class=s id=s%d style="background:rgb(%d,%d,%d)"></div>`, i, c.R, c.G, c.B)
	}
	b.WriteString(extraBody)
	b.WriteString(`<script>window.L=[];addEventListener("scroll",function(){L.push("scroll:"+scrollY)});</script></body></html>`)
	return b.String()
}

func newCompPage(t *testing.T, html string, fl *frameLog, mod ...func(*Config)) *testPage {
	t.Helper()
	s := newServer(t, map[string]string{"/p": html})
	// (wheel scrolls jump: the tests look for the frame at the target;
	// smoothscroll_test.go turns the animation on)
	tp := newWebPage(t, append([]func(*Config){func(c *Config) { c.OnFrame = fl.onFrame; c.NoSmoothScroll = true }}, mod...)...)
	tp.load(s.URL + "/p")
	waitCommit(t, tp)
	return tp
}

// waitCommit waits until the compositor has a usable commit.
func waitCommit(t *testing.T, tp *testPage) {
	t.Helper()
	tp.waitFor("compositor commit", func(*Doc) bool {
		cp := &tp.Page.comp
		cp.mu.Lock()
		defer cp.mu.Unlock()
		return cp.c != nil && cp.c.noFast == ""
	})
}

// waitBands waits until the commit holds the bands covering device rows
// [y0, y1) (prepainted ahead of the viewport), rendering frames to let
// the prepaint go on.
func waitBands(t *testing.T, tp *testPage, y0, y1 int) {
	t.Helper()
	tp.waitFor("prepainted bands", func(d *Doc) bool {
		cp := &tp.Page.comp
		cp.mu.Lock()
		c := cp.c
		cp.mu.Unlock()
		if c != nil && c.noFast == "" {
			ok := true
			for i := y0 / tileBandDev; i <= (y1-1)/tileBandDev; i++ {
				if c.bands[i] == nil {
					ok = false
				}
			}
			if ok {
				return true
			}
		}
		d.ds.p.scrolled = true // one more frame
		return false
	})
}

// busy starts a JavaScript loop of d in a timer and returns once it runs
// (the loop goroutine is then stuck in it).
func busy(t *testing.T, tp *testPage, d time.Duration) {
	t.Helper()
	tag := fmt.Sprintf("busy%d", time.Now().UnixNano())
	tp.Eval(fmt.Sprintf(`setTimeout(function(){console.log(%q);var t=Date.now();while(Date.now()-t<%d){}console.log(%q)},0)`,
		tag, d.Milliseconds(), tag+"-done"))
	deadline := time.Now().Add(testTimeout)
	for !tp.logs.has("log "+tag) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !tp.logs.has("log " + tag) {
		t.Fatal("busy loop did not start")
	}
}

func compStatsOf(tp *testPage) compStats {
	cp := &tp.Page.comp
	cp.mu.Lock()
	defer cp.mu.Unlock()
	s := cp.stats
	s.declined = map[string]int{}
	for k, v := range cp.stats.declined {
		s.declined[k] = v
	}
	return s
}

// busyFrameLimit bounds the time from a wheel event to the frame at the
// new offset while the loop is busy (generous for loaded CI hosts and
// the race detector, still far below the busy period).
func busyFrameLimit() time.Duration {
	return min(400*time.Millisecond*raceSlowdown, 2500*time.Millisecond)
}

const busyPeriod = 3500 * time.Millisecond

// A wheel scroll while a long script runs in a timer produces a frame at
// the new offset right away; the loop applies the offset (and fires the
// scroll event) when the script is done.
func TestCompositorScrollWhileBusy(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	busy(t, tp, busyPeriod)
	start := time.Now()
	for i := 1; i <= 3; i++ {
		t0 := time.Now()
		tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
		// probe at device y 50 + scroll 100*i: stripe i
		if _, ok := fl.waitProbe(t, t0, stripeColor(i), busyFrameLimit()); !ok {
			t.Fatalf("wheel %d: no frame at the new offset within %v (stats %+v)", i, busyFrameLimit(), compStatsOf(tp))
		}
		t.Logf("wheel %d: frame after %v", i, time.Since(t0))
	}
	if time.Since(start) >= busyPeriod {
		t.Fatalf("frames took %v: not produced while the loop was busy", time.Since(start))
	}
	if st := compStatsOf(tp); st.fast != 3 || st.frames < 3 {
		t.Errorf("stats %+v: want 3 compositor scrolls and frames", st)
	}
	tp.idle()
	if got := evalJS(tp, `[scrollY, L.join()]`); got != `[300,"scroll:300"]` {
		t.Errorf("after the script: %s; want scrollY 300 and one scroll event", got)
	}
}

// The compositor frame equals the frame the loop paints at the same
// offset afterwards (fixed content composited from the viewport layer,
// the scrollbar repainted by the compositor's model).
func TestCompositorFrameMatchesLoopFrame(t *testing.T) {
	for _, scrollbar := range []float64{15, 0} {
		t.Run(fmt.Sprint("scrollbar", scrollbar), func(t *testing.T) {
			withScrollbarSize(t, scrollbar)
			fl := &frameLog{keep: true}
			tp := newCompPage(t, stripesPage("", ""), fl)
			waitBands(t, tp, 0, 1100)
			busy(t, tp, busyPeriod)
			t0 := time.Now()
			tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250})
			tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250})
			f, ok := fl.waitProbe(t, t0, stripeColor(5), busyFrameLimit())
			if !ok {
				t.Fatalf("no compositor frame (stats %+v)", compStatsOf(tp))
			}
			tp.idle()
			img, err := tp.Snapshot(false)
			if err != nil {
				t.Fatal(err)
			}
			if n, at := countDiff(f.img, img, 1); n > 0 {
				t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
			}
		})
	}
}

// Fixed content under the viewport scrollbar (a full-width header):
// the compositor's frames keep it (the scrollbar is composited over the
// viewport layer, not cut out of it) and equal the loop's.
func TestCompositorBarOverFixedHeader(t *testing.T) {
	for _, scrollbar := range []float64{15, 0} {
		t.Run(fmt.Sprint("scrollbar", scrollbar), func(t *testing.T) {
			withScrollbarSize(t, scrollbar)
			fl := &frameLog{keep: true}
			tp := newCompPage(t, stripesPage(`<style>#full{position:fixed;top:0;left:0;right:0;height:60px;background:rgba(200,0,80,.9)}</style>`, `<div id=full></div>`), fl)
			waitBands(t, tp, 0, 1100)
			busy(t, tp, busyPeriod)
			t0 := time.Now()
			tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY + 200, DY: 300})
			deadline := time.Now().Add(busyFrameLimit())
			for compStatsOf(tp).frames == 0 && time.Now().Before(deadline) {
				time.Sleep(2 * time.Millisecond)
			}
			if st := compStatsOf(tp); st.fast != 1 || st.frames == 0 {
				t.Fatalf("not scrolled by the compositor: %+v", st)
			}
			time.Sleep(10 * time.Millisecond)
			fl.mu.Lock()
			f := fl.frames[len(fl.frames)-1]
			fl.mu.Unlock()
			if !f.at.After(t0) {
				t.Fatal("no frame after the wheel")
			}
			tp.idle()
			img, err := tp.Snapshot(false)
			if err != nil {
				t.Fatal(err)
			}
			if n, at := countDiff(f.img, img, 1); n > 0 {
				t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
			}
		})
	}
}

// countDiff counts the pixels whose channels differ by more than tol.
func countDiff(a, b *image.RGBA, tol int) (int, image.Point) {
	n := 0
	var first image.Point
	if a.Rect != b.Rect {
		return a.Rect.Dx() * a.Rect.Dy(), image.Point{}
	}
	for y := a.Rect.Min.Y; y < a.Rect.Max.Y; y++ {
		for x := a.Rect.Min.X; x < a.Rect.Max.X; x++ {
			p, q := a.RGBAAt(x, y), b.RGBAAt(x, y)
			if absd(p.R, q.R) > tol || absd(p.G, q.G) > tol || absd(p.B, q.B) > tol || absd(p.A, q.A) > tol {
				if n == 0 {
					first = image.Pt(x, y)
				}
				n++
			}
		}
	}
	return n, first
}

func absd(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

// The wheel event of a compositor scroll reaches the page afterwards,
// not cancelable (passive listeners only), with the summed deltas of the
// events coalesced while the loop was busy.
func TestCompositorAsyncWheelEvent(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<script>window.W=[];addEventListener("wheel",function(e){W.push(e.deltaY+":"+e.cancelable+":"+e.clientX)});
document.getElementById("s3").addEventListener("wheel",function(e){W.push("s3passive")},{passive:true});</script>`), fl)
	busy(t, tp, time.Second)
	for i := 0; i < 4; i++ {
		tp.SendInput(platform.WheelEvent{X: probeX + i, Y: probeY, DY: 25})
	}
	tp.idle()
	if got := evalJS(tp, `[W.join(), scrollY]`); got != `["100:false:403",100]` {
		t.Errorf("wheel events %s; want one non-cancelable event with the summed delta", got)
	}
	if st := compStatsOf(tp); st.fast != 4 {
		t.Errorf("stats %+v: want 4 compositor scrolls", st)
	}
}

// A non-passive wheel listener on the target chain blocks: the event goes
// through the loop, is cancelable and preventDefault stops the scroll.
// Elsewhere on the page the compositor still scrolls.
func TestCompositorBlockingListener(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<script>window.B=[];
document.getElementById("s2").addEventListener("wheel",function(e){B.push(e.cancelable);e.preventDefault()},{passive:false});</script>`), fl)
	// s2 spans document y 200-300: the pointer at y 250
	tp.SendInput(platform.WheelEvent{X: probeX, Y: 250, DY: 100})
	tp.idle()
	if got := evalJS(tp, `[B.join(), scrollY]`); got != `["true",0]` {
		t.Errorf("over the blocking listener: %s; want a cancelable event and no scroll", got)
	}
	st := compStatsOf(tp)
	if st.fast != 0 || st.declined["region"] != 1 {
		t.Errorf("stats %+v: want the region to decline", st)
	}
	waitCommit(t, tp)
	tp.SendInput(platform.WheelEvent{X: probeX, Y: 50, DY: 100})
	tp.idle()
	if got := evalJS(tp, `[B.join(), scrollY]`); got != `["true",100]` {
		t.Errorf("outside the listener's box: %s; want a scroll", got)
	}
	if st := compStatsOf(tp); st.fast != 1 {
		t.Errorf("stats %+v: want one compositor scroll", st)
	}
}

// An explicit passive:false wheel listener on the window makes every
// wheel event blocking.
func TestCompositorBlockingWindowListener(t *testing.T) {
	fl := &frameLog{}
	s := newServer(t, map[string]string{"/p": stripesPage("", `<script>window.B=[];
addEventListener("wheel",function(e){B.push(e.cancelable);if(B.length==1)e.preventDefault()},{passive:false});</script>`)})
	tp := newWebPage(t, func(c *Config) { c.OnFrame = fl.onFrame })
	tp.load(s.URL + "/p")
	tp.SendInput(platform.WheelEvent{X: probeX, Y: 50, DY: 100})
	tp.idle()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: 50, DY: 100})
	tp.idle()
	if got := evalJS(tp, `[B.join(), scrollY]`); got != `["true,true",100]` {
		t.Errorf("got %s; want two cancelable events, the first canceled", got)
	}
	if st := compStatsOf(tp); st.fast != 0 || st.declined["blocking listener"] == 0 {
		t.Errorf("stats %+v: want no compositor scroll", st)
	}
}

// A blocking wheel event the page does not cancel is scrolled by the
// compositor as soon as the loop has dispatched it (Chromium: the main
// thread acknowledges, the compositor scrolls), not after the loop's
// next rendering step, which runs the page's animation frame callbacks
// first: bing.com's busy rAF work made every notch cost two frames.
func TestCompositorBlockingListenerAck(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<script>window.B=[];
addEventListener("wheel",function(e){B.push(e.cancelable);if(B.length==1)requestAnimationFrame(function(){var t=Date.now();while(Date.now()-t<3000){}})},{passive:false});</script>`), fl)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
	if _, ok := fl.waitProbe(t, t0, stripeColor(1), busyFrameLimit()); !ok {
		t.Fatalf("no frame at the new offset within %v (stats %+v)", busyFrameLimit(), compStatsOf(tp))
	}
	t.Logf("frame after %v", time.Since(t0))
	// the loop is now in the busy animation frame callback: the next
	// notch continues the scroll sequence (latched), not cancelable
	t1 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
	if _, ok := fl.waitProbe(t, t1, stripeColor(2), busyFrameLimit()); !ok {
		t.Fatalf("latched wheel: no frame at the new offset within %v (stats %+v)", busyFrameLimit(), compStatsOf(tp))
	}
	tp.idle()
	if got := evalJS(tp, `[B.join(), scrollY, L[L.length-1]]`); got != `["true,false",200,"scroll:200"]` {
		t.Errorf("got %s; want a cancelable then a non-cancelable event, scrollY 200", got)
	}
	if st := compStatsOf(tp); st.fast != 0 || st.acked != 2 {
		t.Errorf("stats %+v: want two acknowledged compositor scrolls", st)
	}
	// after the latch a new sequence starts blocking again
	time.Sleep(wheelLatch + 50*time.Millisecond)
	waitCommit(t, tp)
	evalJS(tp, `(B=[]).length`)
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
	tp.idle()
	if got := evalJS(tp, `[B.join(), scrollY]`); got != `["true",300]` {
		t.Errorf("new sequence: got %s; want a cancelable event", got)
	}
}

// A wheel over a nested scroll container goes through the loop, which
// scrolls the container (and chains to the viewport at its end).
func TestCompositorNestedScroller(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl, func(c *Config) {})
	tp.Eval(`var d=document.createElement("div");d.id="sc";d.style.cssText="position:absolute;left:300px;top:20px;width:200px;height:100px;overflow:auto;background:white";
d.innerHTML='<div style="height:400px">x</div>';document.body.appendChild(d)`)
	tp.idle()
	waitCommit(t, tp)
	tp.SendInput(platform.WheelEvent{X: 350, Y: 60, DY: 100})
	tp.idle()
	if got := evalJS(tp, `[document.getElementById("sc").scrollTop, scrollY]`); got != `[100,0]` {
		t.Errorf("got %s; want the nested scroller scrolled", got)
	}
	if st := compStatsOf(tp); st.fast != 0 || st.declined["region"] == 0 {
		t.Errorf("stats %+v: want the region to decline", st)
	}
}

// A vertical wheel over a horizontal scroller (a carousel) chains to the
// root: the compositor scrolls it; with overscroll-behavior-y: contain
// the loop keeps it (nothing scrolls).
func TestCompositorHorizontalScroller(t *testing.T) {
	for _, contain := range []bool{false, true} {
		t.Run(fmt.Sprint("contain", contain), func(t *testing.T) {
			fl := &frameLog{}
			tp := newCompPage(t, stripesPage("", ""), fl, func(c *Config) {})
			ob := ""
			if contain {
				ob = "overscroll-behavior-y:contain;"
			}
			tp.Eval(`var d=document.createElement("div");d.id="sc";d.style.cssText="position:absolute;left:300px;top:20px;width:200px;height:100px;overflow-x:auto;overflow-y:hidden;` + ob + `background:white";
d.innerHTML='<div style="width:900px;height:80px">x</div>';document.body.appendChild(d)`)
			tp.idle()
			waitCommit(t, tp)
			tp.SendInput(platform.WheelEvent{X: 350, Y: 60, DY: 100})
			tp.idle()
			want, fast := `[0,100]`, 1
			if contain {
				want, fast = `[0,0]`, 0
			}
			if got := evalJS(tp, `[document.getElementById("sc").scrollLeft, scrollY]`); got != want {
				t.Errorf("got %s; want %s", got, want)
			}
			if st := compStatsOf(tp); st.fast != fast {
				t.Errorf("stats %+v: want %d compositor scrolls", st, fast)
			}
		})
	}
}

// Viewport-sticky content depends on the scroll offset: the compositor
// A sticky header stuck to the top of the viewport stays put over the
// offsets scrolled: the compositor scrolls under it, and its frame is
// the loop's.
func TestCompositorStickyHeader(t *testing.T) {
	fl := &frameLog{keep: true}
	page := strings.Replace(stripesPage("", ""), "<body>", `<body><div style="position:sticky;top:0;width:300px;height:20px;background:black;z-index:1"></div>`, 1)
	tp := newCompPage(t, page, fl)
	waitBands(t, tp, 0, 1100)
	busy(t, tp, busyPeriod)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250})
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250})
	f, ok := fl.waitProbe(t, t0, stripeColor(5), busyFrameLimit()) // document y 550
	if !ok {
		t.Fatalf("no compositor frame (stats %+v)", compStatsOf(tp))
	}
	tp.idle()
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if n, at := countDiff(f.img, img, 1); n > 0 {
		t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
	}
	if got := img.RGBAAt(250, 10); got != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("sticky header pixel %v; want black", got)
	}
}

// Offsets where a sticky element would move relative to the viewport are
// left to the loop: within the range of the commit the compositor
// scrolls, beyond it the event goes through the loop.
func TestCompositorStickyRange(t *testing.T) {
	fl := &frameLog{}
	page := strings.Replace(stripesPage("", ""), `<div class=s id=s16`, `<div style="height:300px"><div style="position:sticky;top:0;height:20px;background:black"></div></div><div class=s id=s16`, 1)
	tp := newCompPage(t, page, fl)
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250}) // the element stays below the viewport
	tp.idle()
	waitCommit(t, tp)
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 1250}) // it would show
	tp.idle()
	if got := evalJS(tp, `scrollY`); got != `1500` {
		t.Errorf("scrollY %s; want 1500", got)
	}
	if st := compStatsOf(tp); st.fast != 1 || st.declined["sticky range"] != 1 {
		t.Errorf("stats %+v: want one compositor scroll, then one declined", st)
	}
}

// After a compositor scroll, the next click is hit-tested at the offset
// the user saw.
func TestCompositorHitTestAfterScroll(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<script>window.C=[];document.addEventListener("click",function(e){C.push(e.target.id)});</script>`), fl)
	busy(t, tp, time.Second)
	tp.SendInput(platform.WheelEvent{X: probeX, Y: 150, DY: 300})
	tp.clickAt(probeX, 150) // document y 450: stripe 4
	tp.idle()
	if got := evalJS(tp, `[C.join(), scrollY]`); got != `["s4",300]` {
		t.Errorf("got %s; want the click on s4 after the scroll", got)
	}
}

// A click queued before a wheel event (the loop is busy) keeps the
// compositor from scrolling past it: the click hits what was under the
// pointer when it was made.
func TestCompositorKeepsQueuedClickOrder(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<script>window.C=[];document.addEventListener("click",function(e){C.push(e.target.id)});</script>`), fl)
	busy(t, tp, time.Second)
	tp.clickAt(probeX, 150) // stripe 1
	tp.SendInput(platform.WheelEvent{X: probeX, Y: 150, DY: 300})
	tp.idle()
	if got := evalJS(tp, `[C.join(), scrollY]`); got != `["s1",300]` {
		t.Errorf("got %s; want the click on s1, then the scroll", got)
	}
	if st := compStatsOf(tp); st.fast != 0 {
		t.Errorf("stats %+v: the compositor scrolled past a queued click", st)
	}
}

// Dragging the viewport scrollbar thumb scrolls while the loop is busy.
func TestCompositorScrollbarDragWhileBusy(t *testing.T) {
	withScrollbarSize(t, 15)
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	busy(t, tp, busyPeriod)
	// thumb: track 600, document 6000 -> thumb 60 px at the top
	x := 800 - 5
	tp.SendInput(platform.MouseEvent{X: x, Y: 30, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	t0 := time.Now()
	// 54 px of thumb travel = 54 * (6000-600)/(600-60) = 540 px of scroll
	tp.SendInput(platform.MouseEvent{X: x, Y: 84, Kind: platform.MouseMove, Buttons: 1})
	if _, ok := fl.waitProbe(t, t0, stripeColor(5), busyFrameLimit()); !ok {
		t.Fatalf("no frame at the dragged offset (stats %+v)", compStatsOf(tp))
	}
	tp.SendInput(platform.MouseEvent{X: x, Y: 84, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.idle()
	if got := evalJS(tp, `scrollY`); got != `540` {
		t.Errorf("scrollY %s; want 540", got)
	}
}

// Bands outside what the loop rasterized show as white until the loop
// catches up; then the frame is complete.
func TestCompositorCheckerboardThenFill(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	busy(t, tp, time.Second)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 4000})
	if _, ok := fl.waitProbe(t, t0, color.RGBA{255, 255, 255, 255}, busyFrameLimit()); !ok {
		t.Fatalf("no checkerboard frame (stats %+v)", compStatsOf(tp))
	}
	if _, ok := fl.waitProbe(t, t0, stripeColor(40), testTimeout); !ok {
		t.Fatalf("the loop did not fill the missing bands")
	}
	if st := compStatsOf(tp); st.checker == 0 {
		t.Errorf("stats %+v: want a checkerboard frame", st)
	}
}

// Disabled by Config.NoThreadedScroll: the wheel waits for the loop.
func TestCompositorDisabled(t *testing.T) {
	fl := &frameLog{}
	s := newServer(t, map[string]string{"/p": stripesPage("", "")})
	tp := newWebPage(t, func(c *Config) { c.OnFrame = fl.onFrame; c.NoThreadedScroll = true })
	tp.load(s.URL + "/p")
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
	tp.idle()
	if st := compStatsOf(tp); st.fast != 0 {
		t.Errorf("stats %+v", st)
	}
	if got := evalJS(tp, `scrollY`); got != `100` {
		t.Errorf("scrollY %s", got)
	}
}

// Stress: wheel events from several goroutines while script mutates the
// document, scrolls programmatically and the page repaints (run with
// -race).
func TestCompositorStress(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<script>var k=0;var iv=setInterval(function(){
var s=document.getElementById("s"+(k%60));s.style.background="rgb("+(k%256)+",0,0)";k++;
if(k%7==0)scrollTo(0,(k*37)%3000);var t=Date.now();while(Date.now()-t<8){}},20);</script>`), fl)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*time.Duration(min(raceSlowdown, 3)))
	defer cancel()
	var wg sync.WaitGroup
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ctx.Err() == nil && i < 400; i++ {
				dy := float64(40 + 10*g)
				if i%3 == 0 {
					dy = -dy
				}
				tp.SendInput(platform.WheelEvent{X: 100 + g, Y: 100, DY: dy})
				if i%5 == 0 {
					tp.SendInput(platform.MouseEvent{X: 100, Y: 100 + i%50, Kind: platform.MouseMove})
				}
				if i%50 == 0 {
					tp.SendInput(platform.MouseEvent{X: 795, Y: 30, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
					tp.SendInput(platform.MouseEvent{X: 795, Y: 60 + i%100, Kind: platform.MouseMove, Buttons: 1})
					tp.SendInput(platform.MouseEvent{X: 795, Y: 60, Kind: platform.MouseUp, Button: platform.ButtonLeft})
				}
				time.Sleep(2 * time.Millisecond)
			}
		}(g)
	}
	wg.Wait()
	tp.Eval(`clearInterval(iv)`)
	tp.idle()
	got := evalJS(tp, `scrollY >= 0 && scrollY <= 5400`)
	if got != "true" {
		t.Errorf("scrollY out of range: %s", got)
	}
	t.Logf("stats %+v", compStatsOf(tp))
}
