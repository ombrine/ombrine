package engine

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"browser/a11y"
	"browser/layout"
	"browser/platform"
)

// hlDelays sets the delays of hidden pages: the layout is given back
// after d (the browser's timer is off: 0), a rendering step may run every
// 20 ms, images are not trimmed.
func hlDelays(t *testing.T, d time.Duration) {
	t.Helper()
	setDur(t, &hiddenTrimAfter, 0)
	setDur(t, &hiddenLayoutAfter, d)
	setDur(t, &hiddenFrameInterval, 20*time.Millisecond)
}

// hideAndDrop hides the page and waits until it gave its layout back.
func (tp *testPage) hideAndDrop() {
	tp.t.Helper()
	tp.SetVisible(false)
	tp.waitFor("the hidden page gives its layout back", func(d *Doc) bool { return tp.hl.held.Load() })
	tp.do(func(d *Doc) {
		for _, x := range tp.allDocs() {
			if x.tree != nil {
				tp.t.Errorf("document %s kept its layout tree", x.url)
			}
		}
	})
}

// showAndLayout shows the page and waits for its first rendering step.
func (tp *testPage) showAndLayout() {
	tp.t.Helper()
	tp.SetVisible(true)
	tp.waitFor("layout after show", func(d *Doc) bool {
		return !tp.hidden && d.ds.tree != nil && d.ds.treeVer == d.ds.renderVer() && d.ds.frameVer == d.ds.renderVer()
	})
	tp.idle()
}

// evalAndStep runs js and waits for the rendering step of the hidden
// page that follows the change it made.
func (tp *testPage) evalAndStep(js string) {
	tp.t.Helper()
	var end0 time.Time
	tp.do(func(*Doc) { end0 = tp.sched.end })
	tp.Eval(js)
	tp.waitFor("a rendering step of the hidden page", func(d *Doc) bool {
		return tp.sched.end != end0 && d.ds.frameVer == d.ds.renderVer()
	})
}

// hlCounts returns the page's drop and rebuild counters and the layout
// passes of its top-level document.
func (tp *testPage) hlCounts() (drops, rebuilds, layouts int) {
	tp.t.Helper()
	tp.do(func(d *Doc) { drops, rebuilds, layouts = tp.hl.drops, tp.hl.rebuilds, d.ds.layouts })
	return
}

// steps runs fn on the loop every few milliseconds for d and returns the
// number of full rendering steps that ran meanwhile.
func (tp *testPage) steps(d time.Duration, fn func(d *Doc)) int {
	tp.t.Helper()
	n := 0
	var last time.Time
	tp.do(func(*Doc) { last = tp.sched.end })
	for start := time.Now(); time.Since(start) < d; {
		tp.do(func(d *Doc) {
			if fn != nil {
				fn(d)
			}
			if tp.sched.end != last {
				last = tp.sched.end
				n++
			}
		})
		time.Sleep(5 * time.Millisecond)
	}
	return n
}

const hlPage = `<!doctype html><style>body{margin:0;font:16px/20px sans-serif}
#sc{width:200px;height:100px;overflow:auto;background:#eee}
#a{width:300px;height:50px;background:#0a0}
#t{width:100px;height:10px;background:#00f;transition:width 100s linear}
#t.w{width:1100px}
</style>
<input id=q value=init><input type=checkbox id=cb><button id=btn>go</button>
<div id=sc><div style="height:1000px">scroller</div></div>
<div id=a>hello world</div>
<div id=t></div>
<div style="height:3000px"></div>
<div id=bottom>bottom</div>
<script>
function m() {
  var a = document.getElementById('a'), r = a.getBoundingClientRect(), b = document.getElementById('bottom');
  var hit = document.elementFromPoint(20, r.top + 10);
  return [a.offsetWidth, a.offsetHeight, r.left, r.top, r.width, b.offsetTop, document.documentElement.scrollHeight,
    getComputedStyle(a).width, document.getElementById('sc').scrollTop, window.scrollY, hit && hit.id,
    document.getElementById('sc').scrollHeight].join();
}
</script>`

// The layout tree and what was derived from it are gone after the delay,
// and nothing keeps the tree: it is collected, and the heap of a large
// page shrinks.
func TestHiddenLayoutDropFreesTree(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("slow under the race detector")
	}
	hlDelays(t, time.Hour)
	var b strings.Builder
	b.WriteString(`<!doctype html><style>body{margin:0}.r{height:20px;border-bottom:1px solid #ccc}.r b{color:#a00}</style><div id=top>top</div>`)
	for i := 0; i < 12000; i++ {
		fmt.Fprintf(&b, `<div class=r><span>row %d</span> <b>bold</b> <i>text of the row</i></div>`, i)
	}
	u := imgServer(t, b.String(), nil)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	// what a person does: scroll, move the pointer (hit test, wheel
	// regions, tiled and direct paints)
	tp.SendInput(platform.WheelEvent{X: 100, Y: 100, DY: 240})
	tp.waitFor("scrolled", func(d *Doc) bool { return d.ds.scrollY > 0 })
	tp.moveSync(120, 130, 0)
	tp.idle()
	if _, err := tp.Snapshot(false); err != nil {
		t.Fatal(err)
	}
	var wt weak.Pointer[layout.Tree]
	tp.do(func(d *Doc) {
		if d.ds.tree == nil {
			t.Fatal("no layout tree")
		}
		wt = weak.Make(d.ds.tree)
		// a frame painted directly is described for the next one, with
		// its tree and display items (hiding the page only marks the
		// description invalid)
		tp.recordDirect(d.ds, d.ds.tree)
		tp.recordDirect(d.ds, d.ds.tree)
		if tp.direct.tree == nil {
			t.Error("recordDirect did not describe the frame (test setup)")
		}
	})
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	// hidden first, so that the frame and band buffers are not counted
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	before := heap()
	tp.do(func(d *Doc) {
		if !tp.dropHiddenLayout(true) || d.ds.tree != nil {
			t.Error("the hidden page did not give its layout back")
		}
		if tp.direct.tree != nil || tp.direct.items != nil || d.ds.wheel.tree != nil || d.ds.in.hitMemo.t != nil {
			t.Error("the page's paint or input state still names the tree")
		}
	})
	deadline := time.Now().Add(testTimeout)
	for wt.Value() != nil && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
	}
	if wt.Value() != nil {
		t.Fatal("the layout tree of the hidden page is still reachable after the drop")
	}
	after := heap()
	t.Logf("live heap: %d KB before, %d KB after the drop", before>>10, after>>10)
	if before < after+(8<<20) {
		t.Errorf("live heap %d KB before the drop, %d KB after: want at least 8 MB less (36000 boxes)", before>>10, after>>10)
	}
	if drops, rebuilds, _ := tp.hlCounts(); drops != 1 || rebuilds != 0 {
		t.Errorf("drops %d, rebuilds %d, want 1, 0", drops, rebuilds)
	}
	tp.showAndLayout()
	runtime.KeepAlive(tp)
}

// A script layout query in a hidden page that gave its layout back
// returns what it returned before; it costs one layout, and the page is
// not dropped again while it stays hidden, by the timer or by memory
// pressure.
func TestHiddenLayoutScriptDemand(t *testing.T) {
	hlDelays(t, 60*time.Millisecond)
	s := newServer(t, map[string]string{"/p": hlPage})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.Eval(`window.scrollTo(0, 500); document.getElementById('sc').scrollTop = 300`)
	tp.idle()
	before := evalJS(tp, "m()")
	if !strings.Contains(before, ",300,500,") {
		t.Fatalf("measurements before hiding: %s", before)
	}
	tp.hideAndDrop()
	_, _, l0 := tp.hlCounts()
	after := evalJS(tp, "m()")
	if after != before {
		t.Errorf("measurements of the hidden page after the drop:\n got %s\nwant %s", after, before)
	}
	drops, rebuilds, l1 := tp.hlCounts()
	if drops != 1 || rebuilds != 1 || l1 != l0+1 {
		t.Errorf("after a script query: drops %d, rebuilds %d, layouts +%d; want 1, 1, +1", drops, rebuilds, l1-l0)
	}
	tp.do(func(d *Doc) {
		if tp.hl.held.Load() || !tp.hl.backoff || d.ds.tree == nil {
			t.Errorf("held %v, backoff %v, tree %v after a demand", tp.hl.held.Load(), tp.hl.backoff, d.ds.tree != nil)
		}
	})
	// a page that keeps measuring pays nothing more: the tree is kept,
	// and unchanged documents are not laid out again
	for i := 0; i < 5; i++ {
		if got := evalJS(tp, "m()"); got != before {
			t.Errorf("query %d: %s, want %s", i, got, before)
		}
	}
	time.Sleep(4 * 60 * time.Millisecond)
	tp.do(func(*Doc) {
		// (the timer of a page hidden once fires once: as if it were
		// only due now, after memory pressure and a demand)
		if tp.dropHiddenLayout(false) {
			t.Error("the timer dropped the layout again after a demand in the same hidden period")
		}
	})
	tp.TrimMemory(true) // (within hiddenLayoutPressureGap)
	tp.do(func(*Doc) {})
	drops, rebuilds, l2 := tp.hlCounts()
	if drops != 1 || rebuilds != 1 || l2 != l1 {
		t.Errorf("after more queries, the delay again and memory pressure: drops %d, rebuilds %d, layouts +%d; want 1, 1, +0", drops, rebuilds, l2-l1)
	}
	// shown and hidden again: a new period
	tp.showAndLayout()
	tp.hideAndDrop()
	if drops, _, _ := tp.hlCounts(); drops != 2 {
		t.Errorf("drops %d after the page was shown and hidden again, want 2", drops)
	}
}

// Without a demand the hidden page is not laid out again, whatever its
// scripts do to the document; its styles are still brought up to date
// (a transition starts and fires its events).
func TestHiddenLayoutNoRebuildWithoutDemand(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newServer(t, map[string]string{"/p": hlPage + `<script>
document.getElementById('t').addEventListener('transitionrun', function () { console.log('ev:run') });
</script>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.hideAndDrop()
	_, _, l0 := tp.hlCounts()
	i := 0
	n := tp.steps(400*time.Millisecond, func(d *Doc) {
		i++
		doc := d.Document()
		doc.GetElementByID("a").SetTextContent("text " + strconv.Itoa(i))
		el := doc.CreateElement("p")
		el.SetTextContent("more")
		doc.Body().AppendChild(el)
		if i == 3 {
			doc.GetElementByID("t").SetAttribute("class", "w")
		}
	})
	if n < 3 {
		t.Fatalf("%d rendering steps in 400 ms (one every 20 ms wanted)", n)
	}
	drops, rebuilds, l1 := tp.hlCounts()
	if drops != 1 || rebuilds != 0 || l1 != l0 {
		t.Errorf("%d rendering steps of a changing hidden page: drops %d, rebuilds %d, layouts +%d; want 1, 0, +0", n, drops, rebuilds, l1-l0)
	}
	tp.do(func(d *Doc) {
		if !tp.hl.held.Load() || d.ds.tree != nil {
			t.Errorf("held %v, tree %v", tp.hl.held.Load(), d.ds.tree != nil)
		}
	})
	tp.waitFor("transitionrun in the hidden page", func(*Doc) bool { return len(tp.logs.get("log ev:run")) == 1 })
	if _, rebuilds, _ := tp.hlCounts(); rebuilds != 0 {
		t.Errorf("the transition's start laid out (%d rebuilds)", rebuilds)
	}
	tp.showAndLayout()
	if got := evalJS(tp, "document.getElementById('a').textContent"); got != strconv.Quote("text "+strconv.Itoa(i)) {
		t.Errorf("text after show: %s", got)
	}
}

func frameCopy(tp *testPage) *image.RGBA {
	var out *image.RGBA
	tp.ReadFrame(func(img *image.RGBA, _ image.Rectangle) {
		if img != nil {
			out = image.NewRGBA(img.Rect)
			copy(out.Pix, img.Pix)
		}
	})
	return out
}

// Showing the page again gives the frame it showed before it was hidden,
// and scroll offsets, focus, form values and the selection survive.
func TestHiddenLayoutShowRestores(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newServer(t, map[string]string{"/p": hlPage})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.click("q")
	tp.typeText("abc")
	tp.click("cb")
	tp.Eval(`document.getElementById('btn').focus();
var r = document.createRange(), a = document.getElementById('a').firstChild; r.setStart(a, 2); r.setEnd(a, 8);
getSelection().removeAllRanges(); getSelection().addRange(r);
document.getElementById('sc').scrollTop = 300; window.scrollTo(0, 40)`)
	tp.idle()
	const state = `[window.scrollY, document.getElementById('sc').scrollTop, document.activeElement.id,
document.getElementById('q').value, document.getElementById('cb').checked, String(getSelection()), m()].join('|')`
	st0 := evalJS(tp, state)
	if !strings.HasPrefix(st0, `"40|300|btn|`) || !strings.Contains(st0, "abc") || !strings.Contains(st0, "|true|llo wo|") {
		t.Fatalf("state before hiding: %s", st0)
	}
	tp.idle()
	snap0, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	var frame0 *image.RGBA
	tp.waitFor("a frame", func(*Doc) bool { frame0 = frameCopy(tp); return frame0 != nil })

	tp.hideAndDrop()
	if frameCopy(tp) != nil {
		t.Error("the hidden page has a frame")
	}
	tp.showAndLayout()
	if drops, rebuilds, _ := tp.hlCounts(); drops != 1 || rebuilds != 0 {
		t.Errorf("drops %d, rebuilds %d, want 1, 0 (showing the page is no demand)", drops, rebuilds)
	}
	snap1, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(snap0.Pix, snap1.Pix) {
		t.Errorf("the snapshot after show differs from the one before hiding (%d pixels)", diffPixels(snap0, snap1))
	}
	var frame1 *image.RGBA
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if frame1 = frameCopy(tp); frame1 != nil && bytes.Equal(frame0.Pix, frame1.Pix) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if frame1 == nil {
		t.Fatal("no frame after show")
	}
	if !bytes.Equal(frame0.Pix, frame1.Pix) {
		t.Errorf("the frame after show differs from the frame before hiding (%d pixels)", diffPixels(frame0, frame1))
	}
	if st1 := evalJS(tp, state); st1 != st0 {
		t.Errorf("state after show:\n got %s\nwant %s", st1, st0)
	}
}

func diffPixels(a, b *image.RGBA) int {
	if a.Rect != b.Rect {
		return -1
	}
	n := 0
	for i := 0; i+3 < len(a.Pix); i += 4 {
		if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] || a.Pix[i+3] != b.Pix[i+3] {
			n++
		}
	}
	return n
}

// A snapshot of the hidden page is a demand: it shows the page as it was.
func TestHiddenLayoutSnapshotDemand(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newServer(t, map[string]string{"/p": hlPage})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.idle()
	snap0, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	tp.hideAndDrop()
	snap1, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(snap0.Pix, snap1.Pix) {
		t.Errorf("the snapshot of the hidden page differs (%d pixels)", diffPixels(snap0, snap1))
	}
	if drops, rebuilds, _ := tp.hlCounts(); drops != 1 || rebuilds != 1 {
		t.Errorf("drops %d, rebuilds %d, want 1, 1", drops, rebuilds)
	}
}

// Observers and lazy images that became due while the page had no layout
// are not lost: nothing is delivered while it is hidden, and the first
// rendering step after show delivers them.
func TestHiddenLayoutObserversAfterShow(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	c := budgetColors[1]
	u := imgServer(t, `<!doctype html><style>body{margin:0}</style>
<div id=box style="width:100px;height:50px;background:#00f"></div><div id=far style="margin-top:3000px;height:10px"></div>
<script>
var io = new IntersectionObserver(function (es) { es.forEach(function (e) { console.log('io:' + e.target.id + ':' + e.isIntersecting) }) });
var ro = new ResizeObserver(function (es) { es.forEach(function (e) { console.log('ro:' + e.target.id + ':' + e.contentRect.width) }) });
ro.observe(document.getElementById('box'));
</script>`, map[string][]byte{"/i/a.png": solidPNG(t, 40, 40, c)})
	tp := newWebPage(t)
	tp.load(u + "/p")
	tp.waitFor("the first resize observation", func(*Doc) bool { return len(tp.logs.get("log ro:box:100")) == 1 })
	tp.hideAndDrop()
	var end0 time.Time
	tp.do(func(*Doc) { end0 = tp.sched.end })
	tp.Eval(`io.observe(document.getElementById('box')); io.observe(document.getElementById('far'));
document.getElementById('box').style.width = '200px';
var im = document.createElement('img'); im.id = 'lz'; im.loading = 'lazy'; im.src = '/i/a.png';
im.onload = function () { console.log('img:load') };
document.body.insertBefore(im, document.getElementById('far'));`)
	tp.waitFor("a rendering step of the hidden page after its document changed", func(d *Doc) bool {
		return tp.sched.end != end0 && d.ds.frameVer == d.ds.renderVer()
	})
	tp.steps(200*time.Millisecond, nil)
	if got := tp.logs.get("log io:"); len(got) != 0 {
		t.Errorf("intersection observations delivered to the hidden page without layout: %v", got)
	}
	if got := tp.logs.get("log ro:"); len(got) != 1 {
		t.Errorf("resize observations delivered to the hidden page without layout: %v", got)
	}
	if got := tp.logs.get("log img:"); len(got) != 0 {
		t.Errorf("the lazy image loaded in the hidden page without layout: %v", got)
	}
	tp.do(func(d *Doc) {
		if _, ok := d.ds.lazy.pending[d.Document().GetElementByID("lz")]; !ok {
			t.Error("the lazy image is not pending")
		}
	})
	if drops, rebuilds, _ := tp.hlCounts(); drops != 1 || rebuilds != 0 {
		t.Errorf("drops %d, rebuilds %d, want 1, 0 (observing is no demand)", drops, rebuilds)
	}
	tp.SetVisible(true)
	tp.waitFor("observations after show", func(*Doc) bool {
		return len(tp.logs.get("log io:box:true")) == 1 && len(tp.logs.get("log io:far:false")) == 1 &&
			len(tp.logs.get("log ro:box:200")) == 1 && len(tp.logs.get("log img:load")) == 1
	})
	tp.idle()
	if got := tp.logs.get("log ro:"); len(got) != 2 {
		t.Errorf("resize observations: %v, want two", got)
	}
	tp.waitPixel("the lazy image is painted", 10, 60, rgbaOf(c))
}

// A CSS animation and a transition running when the page is hidden are
// where they should be when it is shown again, and no event was fired
// because the layout went away and came back.
func TestHiddenLayoutAnimationsKeepRunning(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newServer(t, map[string]string{"/p": `<!doctype html><style>body{margin:0}
@keyframes g{from{width:0px}to{width:1000px}}
#an{height:10px;background:#0a0;animation:g 100s linear}
#tr{height:10px;width:100px;background:#00f;transition:width 100s linear}
#tr.w{width:1100px}
</style><div id=an></div><div id=tr></div><script>
var ev = [];
['animationstart','animationiteration','animationend','animationcancel','transitionrun','transitionstart','transitionend','transitioncancel'].forEach(function (n) {
  document.addEventListener(n, function (e) { ev.push(n + ':' + e.target.id) });
});
function w(id) { return parseFloat(getComputedStyle(document.getElementById(id)).width) }
</script>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.Eval(`w('tr'); document.getElementById('tr').className = 'w'`)
	want := `"animationstart:an,transitionrun:tr,transitionstart:tr"`
	deadline := time.Now().Add(testTimeout)
	for evalJS(tp, "ev.join()") != want && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := evalJS(tp, "ev.join()"); got != want {
		t.Fatalf("events before hiding: %s, want %s", got, want)
	}
	parse := func(s string) (an, tr float64) {
		s = strings.Trim(s, `"`)
		a, b, _ := strings.Cut(s, ",")
		an, _ = strconv.ParseFloat(a, 64)
		tr, _ = strconv.ParseFloat(b, 64)
		return
	}
	t0 := time.Now()
	an0, tr0 := parse(evalJS(tp, "[w('an'), w('tr')].join()"))
	tp.hideAndDrop()
	tp.steps(400*time.Millisecond, nil)
	if drops, rebuilds, _ := tp.hlCounts(); drops != 1 || rebuilds != 0 {
		t.Errorf("drops %d, rebuilds %d, want 1, 0 (running animations are no demand)", drops, rebuilds)
	}
	tp.showAndLayout()
	an1, tr1 := parse(evalJS(tp, "[w('an'), w('tr')].join()"))
	el := time.Since(t0).Seconds()
	// both move 10 px a second; the two readings are at most a few
	// frames away from t0 and from now
	for _, c := range []struct {
		name   string
		v0, v1 float64
	}{{"animation", an0, an1}, {"transition", tr0, tr1}} {
		d := c.v1 - c.v0
		if d < 10*el-25 || d > 10*el+5 || d < 3 {
			t.Errorf("%s: width went from %.1f to %.1f px in %.2f s, want about %.0f px more", c.name, c.v0, c.v1, el, 10*el)
		}
	}
	if got := evalJS(tp, "ev.join()"); got != want {
		t.Errorf("events after show: %s, want %s (none added)", got, want)
	}
	if got := evalJS(tp, "document.getAnimations().length"); got != "2" {
		t.Errorf("%s animations after show, want 2", got)
	}
}

// Frames give their layout back with the page; a query in a frame lays
// out that frame at once and the rest of the page at the next rendering
// step.
func TestHiddenLayoutFrames(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><style>body{margin:0}iframe{border:0;width:300px;height:200px;display:block}</style>
<div id=a style="height:40px;background:#0a0"></div><iframe id=f src="/f"></iframe>`,
		"/f": `<!doctype html><body style="margin:0;background:#00f"><div id=x style="width:120px;height:30px;background:#f00"></div>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitPixel("the frame is painted", 200, 150, rgbaOf(budgetColors[2]))
	const q = `(function () { var x = frames[0].document.getElementById('x'), r = x.getBoundingClientRect(); return [x.offsetWidth, r.top, r.height, frames[0].innerWidth].join() })()`
	before := evalJS(tp, q)
	if before != `"120,0,30,300"` {
		t.Fatalf("frame measurements: %s", before)
	}
	tp.do(func(d *Doc) {
		if n := len(tp.allDocs()); n != 2 {
			t.Fatalf("%d documents", n)
		}
	})
	tp.hideAndDrop()
	if got := evalJS(tp, q); got != before {
		t.Errorf("frame measurements after the drop: %s, want %s", got, before)
	}
	tp.do(func(d *Doc) {
		docs := tp.allDocs()
		if docs[1].tree == nil {
			t.Error("the frame asked about has no layout")
		}
		if tp.hl.rebuilds != 1 || tp.hl.held.Load() {
			t.Errorf("rebuilds %d, held %v", tp.hl.rebuilds, tp.hl.held.Load())
		}
	})
	tp.waitFor("the layout of the parent, still hidden", func(d *Doc) bool { return tp.hidden && d.ds.tree != nil })
	// the other way round: a timer of the parent measures it (nothing
	// changes, so no rendering step is wanted for another reason), and
	// the frame is laid out by the next rendering step
	tp.showAndLayout()
	tp.hideAndDrop()
	tp.Eval(`setTimeout(function () { window.h = document.getElementById('a').offsetHeight }, 0)`)
	tp.waitFor("the timer's query", func(d *Doc) bool { return tp.hl.rebuilds == 2 })
	tp.waitFor("the layout of the frame, still hidden", func(d *Doc) bool {
		docs := tp.allDocs()
		return tp.hidden && len(docs) == 2 && docs[1].tree != nil
	})
	if got := evalJS(tp, "window.h"); got != "40" {
		t.Errorf("offsetHeight %s, want 40", got)
	}
	tp.do(func(d *Doc) {
		if tp.hl.rebuilds != 2 || tp.hl.drops != 2 {
			t.Errorf("drops %d, rebuilds %d, want 2, 2", tp.hl.drops, tp.hl.rebuilds)
		}
	})
	tp.showAndLayout()
	tp.waitPixel("the frame is painted after show", 200, 150, rgbaOf(budgetColors[2]))
	tp.waitPixel("its content too", 10, 50, rgbaOf(budgetColors[0]))
}

// Printing a hidden page that gave its layout back works (a demand), and
// a print session keeps the layout.
func TestHiddenLayoutPrint(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newServer(t, map[string]string{"/p": hlPage})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	ref, info0, err := tp.PrintToPDF(ctx, PrintSettings{})
	if err != nil {
		t.Fatal(err)
	}
	tp.hideAndDrop()
	out, info1, err := tp.PrintToPDF(ctx, PrintSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out, []byte("%PDF")) || info1.Pages != info0.Pages || info1.Pages < 2 || len(out) < len(ref)/2 {
		t.Errorf("printed %d bytes, %d pages from the hidden page; %d bytes, %d pages before", len(out), info1.Pages, len(ref), info0.Pages)
	}
	tp.showAndLayout()
	// a print session: no drop while it is open
	tp.BeginPrint()
	tp.do(func(*Doc) {})
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	time.Sleep(200 * time.Millisecond)
	tp.do(func(d *Doc) {
		if tp.hl.held.Load() || tp.hl.drops != 1 {
			t.Errorf("the page gave its layout back during a print session (held %v, drops %d)", tp.hl.held.Load(), tp.hl.drops)
		}
	})
	tp.EndPrint()
	tp.do(func(*Doc) {})
}

// Going back to a document in the back/forward cache works after the
// page gave its layout back, shown again or still hidden (the cached
// documents keep theirs: they leave the cache by themselves).
func TestHiddenLayoutBFCache(t *testing.T) {
	hlDelays(t, 50*time.Millisecond)
	s := newBFServer(t, bfPages(`<div id=mark style="position:absolute;top:1000px;left:0;width:50px;height:50px;background:#f00"></div>`))
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.Eval(`window.scrollTo(0, 990)`)
	tp.idle()
	tp.waitPixel("the mark", 10, 20, rgbaOf(budgetColors[0]))
	tp.Navigate(s.URL + "/b")
	tp.waitFor("b", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.ds.loadFired })
	tp.idle()
	if bfLen(tp) != 1 {
		t.Skipf("the first page is not in the back/forward cache (%d entries)", bfLen(tp))
	}
	tp.hideAndDrop()
	tp.showAndLayout()
	tp.goBackTo("/a")
	if got := evalJS(tp, "L.join()"); !strings.Contains(got, "show:true") {
		t.Errorf("not restored from the back/forward cache: %s", got)
	}
	if got := evalJS(tp, "window.scrollY"); got != "990" {
		t.Errorf("scrollY %s after going back, want 990", got)
	}
	tp.waitPixel("the mark after going back", 10, 20, rgbaOf(budgetColors[0]))
	// going back in a page that is hidden and has no layout
	tp.Navigate(s.URL + "/b")
	tp.waitFor("b again", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") && d.ds.loadFired })
	tp.idle()
	tp.hideAndDrop()
	tp.goBackTo("/a")
	tp.steps(100*time.Millisecond, nil)
	tp.do(func(d *Doc) {
		if !tp.hl.held.Load() || tp.hl.rebuilds != 0 || d.ds.tree != nil {
			t.Errorf("going back in the hidden page: held %v, rebuilds %d, tree %v; want true, 0, false", tp.hl.held.Load(), tp.hl.rebuilds, d.ds.tree != nil)
		}
	})
	tp.showAndLayout()
	tp.waitPixel("the mark after going back hidden", 10, 20, rgbaOf(budgetColors[0]))
}

// Memory pressure drops the layout of a hidden page at once, at both
// levels the ui reports, and never that of a visible page. A page that
// measures itself lays out once and is left alone by further reports
// for hiddenLayoutPressureGap.
func TestHiddenLayoutTrimMemory(t *testing.T) {
	if hiddenLayoutAfter > 0 {
		// (hiddenlayout.go says what it costs to show such a tab)
		t.Errorf("hidden pages give their layout back after %v without memory pressure", hiddenLayoutAfter)
	}
	hlDelays(t, 0)
	setDur(t, &hiddenLayoutPressureGap, time.Hour)
	s := newServer(t, map[string]string{"/p": hlPage})
	for _, images := range []bool{false, true} {
		tp := newWebPage(t)
		tp.load(s.URL + "/p")
		tp.TrimMemory(images)
		tp.do(func(d *Doc) {
			if tp.dropHiddenLayout(true) || tp.dropHiddenLayout(false) || tp.hl.held.Load() || tp.hl.drops != 0 || d.ds.tree == nil {
				t.Errorf("TrimMemory(%v) dropped the layout of a visible page", images)
			}
		})
		before := evalJS(tp, "m()")
		tp.SetVisible(false)
		tp.do(func(*Doc) {})
		// the timer is off: a hidden page keeps its layout
		time.Sleep(100 * time.Millisecond)
		tp.do(func(d *Doc) {
			if tp.hl.held.Load() || tp.hl.drops != 0 || d.ds.tree == nil {
				t.Error("a hidden page gave its layout back without memory pressure")
			}
		})
		tp.TrimMemory(images)
		tp.do(func(d *Doc) {
			if !tp.hl.held.Load() || tp.hl.drops != 1 || d.ds.tree != nil {
				t.Errorf("TrimMemory(%v) on a hidden page: held %v, drops %d, tree %v", images, tp.hl.held.Load(), tp.hl.drops, d.ds.tree != nil)
			}
		})
		if after := evalJS(tp, "m()"); after != before {
			t.Errorf("measurements after the drop: %s, want %s", after, before)
		}
		// more reports: nothing within the gap
		_, _, l0 := tp.hlCounts()
		for i := 0; i < 3; i++ {
			tp.TrimMemory(images)
			if got := evalJS(tp, "m()"); got != before {
				t.Errorf("measurements: %s, want %s", got, before)
			}
		}
		drops, rebuilds, l1 := tp.hlCounts()
		if drops != 1 || rebuilds != 1 || l1 != l0 {
			t.Errorf("reports within the gap: drops %d, rebuilds %d, layouts +%d; want 1, 1, +0", drops, rebuilds, l1-l0)
		}
		// after the gap: one drop per report, one layout per drop
		hiddenLayoutPressureGap = 0
		for i := 0; i < 2; i++ {
			tp.TrimMemory(images)
			tp.do(func(*Doc) {})
			if got := evalJS(tp, "m()"); got != before {
				t.Errorf("measurements: %s, want %s", got, before)
			}
		}
		drops, rebuilds, l2 := tp.hlCounts()
		if drops != 3 || rebuilds != 3 || l2 != l1+2 {
			t.Errorf("two reports after the gap: drops %d, rebuilds %d, layouts +%d; want 3, 3, +2", drops, rebuilds, l2-l1)
		}
		hiddenLayoutPressureGap = time.Hour
	}
}

// The chores of a rendering step that would ask for the layout wait
// while it is held: the accessibility tree is brought up to date when
// the page is shown, and a text-mode client is not told of a new frame
// (it would ask for the text grid, which is laid out). A page whose find
// bar is open keeps its layout: the matches are positions in it.
func TestHiddenLayoutChores(t *testing.T) {
	hlDelays(t, 0)
	setDur(t, &hiddenLayoutPressureGap, 0)
	s := newServer(t, map[string]string{"/p": hlPage})

	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	hub := a11y.NewHub()
	hub.SetActive(true)
	m := hub.NewTree()
	tp.SetAccessibility(m)
	defer tp.SetAccessibility(nil)
	named := func(name string) func() bool {
		return func() bool {
			_, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleButton && n.Name == name })
			return ok
		}
	}
	a11yWait(t, "the accessibility tree", named("go"))
	tp.Find("hello", FindOptions{})
	tp.waitFor("find", func(*Doc) bool { return tp.findSt.on })
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	tp.TrimMemory(false)
	tp.do(func(d *Doc) {
		if tp.hl.held.Load() || tp.hl.drops != 0 || d.ds.tree == nil {
			t.Error("a page with its find bar open gave its layout back")
		}
	})
	tp.StopFind(false)
	tp.waitFor("find closed", func(*Doc) bool { return !tp.findSt.on })
	tp.TrimMemory(false)
	tp.waitFor("drop", func(*Doc) bool { return tp.hl.held.Load() })
	tp.evalAndStep(`var b = document.createElement('button'); b.textContent = 'added'; document.body.insertBefore(b, document.body.firstChild)`)
	tp.steps(8*a11yMinInterval, nil) // (accessibility updates are spaced)
	tp.do(func(d *Doc) {
		if !tp.hl.held.Load() || tp.hl.rebuilds != 0 || d.ds.tree != nil {
			t.Errorf("an accessibility update laid out the hidden page: held %v, rebuilds %d, tree %v", tp.hl.held.Load(), tp.hl.rebuilds, d.ds.tree != nil)
		}
	})
	if named("added")() {
		t.Error("the accessibility tree of the hidden page was updated without layout")
	}
	tp.showAndLayout()
	a11yWait(t, "the new button in the accessibility tree after show", named("added"))
	if b, _ := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleButton && n.Name == "go" }); b.Bounds.W() < 10 {
		t.Errorf("button bounds after show: %+v", b.Bounds)
	}

	// text mode
	var told atomic.Int32
	tt := newWebPage(t, func(c *Config) {
		c.Fonts = TextFonts()
		c.TextMode = true
		c.OnTextFrame = func() { told.Add(1) }
	})
	tt.load(s.URL + "/p")
	tt.idle()
	tt.SetVisible(false)
	tt.do(func(*Doc) {})
	tt.TrimMemory(false)
	tt.waitFor("drop", func(*Doc) bool { return tt.hl.held.Load() })
	n0 := told.Load()
	tt.evalAndStep(`document.getElementById('a').textContent = 'changed'`)
	if n := told.Load(); n != n0 {
		t.Errorf("the text-mode client was told of %d frames of a hidden page without layout", n-n0)
	}
	tt.do(func(d *Doc) {
		if !tt.hl.held.Load() || tt.hl.rebuilds != 0 {
			t.Errorf("text mode: held %v, rebuilds %d", tt.hl.held.Load(), tt.hl.rebuilds)
		}
	})
	tt.SetVisible(true)
	tt.waitFor("the text frame after show", func(*Doc) bool { return told.Load() > n0 })
}

// LayoutPending is true from SetVisible(true) on a page without layout
// until its first frame, and only then.
func TestHiddenLayoutPending(t *testing.T) {
	hlDelays(t, 0)
	s := newServer(t, map[string]string{"/p": hlPage})
	// awaited counts the frames handed over while LayoutPending was true
	var page atomic.Pointer[testPage]
	var awaited atomic.Int32
	tp := newWebPage(t, func(c *Config) {
		c.OnFrame = func(*image.RGBA, image.Rectangle) {
			if tp := page.Load(); tp != nil && tp.LayoutPending() {
				awaited.Add(1)
			}
		}
	})
	page.Store(tp)
	tp.load(s.URL + "/p")
	// a hidden page that kept its layout: never pending
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	tp.SetVisible(true)
	if tp.LayoutPending() {
		t.Error("LayoutPending for a page that kept its layout")
	}
	tp.showAndLayout()
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	tp.TrimMemory(false)
	tp.waitFor("drop", func(*Doc) bool { return tp.hl.held.Load() })
	if tp.LayoutPending() {
		t.Error("LayoutPending for a hidden page")
	}
	// hold the loop: the flag is set by the call, before the page hears
	// of it, and no frame can come meanwhile
	in, gate := make(chan struct{}), make(chan struct{})
	go tp.Do(context.Background(), func(*Doc) { close(in); <-gate })
	<-in
	tp.SetVisible(true)
	pending := tp.LayoutPending()
	close(gate)
	if !pending {
		t.Error("LayoutPending is false right after SetVisible(true) on a page without layout")
	}
	tp.waitFor("the first frame", func(*Doc) bool { return frameCopy(tp) != nil })
	if tp.LayoutPending() {
		t.Error("LayoutPending after the first frame")
	}
	if n := awaited.Load(); n != 1 {
		t.Errorf("%d frames were handed over while LayoutPending, want 1", n)
	}
	// shown and hidden again before any frame
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	setDur(t, &hiddenLayoutPressureGap, 0)
	tp.TrimMemory(false)
	tp.waitFor("second drop", func(*Doc) bool { return tp.hl.held.Load() })
	in, gate = make(chan struct{}), make(chan struct{})
	go tp.Do(context.Background(), func(*Doc) { close(in); <-gate })
	<-in
	tp.SetVisible(true)
	tp.SetVisible(false)
	close(gate)
	tp.do(func(*Doc) {})
	tp.do(func(*Doc) {})
	if tp.LayoutPending() {
		t.Error("LayoutPending for a page hidden again")
	}
	// memory pressure and the switch to the tab at the same moment: the
	// layout goes after SetVisible looked, and the page says so itself
	tp.waitFor("hidden with a layout", func(d *Doc) bool { return tp.hidden && !tp.hl.held.Load() && d.ds.tree != nil })
	in, gate = make(chan struct{}), make(chan struct{})
	go tp.Do(context.Background(), func(*Doc) { close(in); <-gate })
	<-in
	tp.TrimMemory(false)
	tp.SetVisible(true)
	early := tp.LayoutPending()
	close(gate)
	if early {
		t.Error("LayoutPending before the layout was dropped")
	}
	tp.waitFor("its frame", func(*Doc) bool { return frameCopy(tp) != nil })
	if tp.LayoutPending() {
		t.Error("LayoutPending after the frame")
	}
	if drops, _, _ := tp.hlCounts(); drops != 3 {
		t.Errorf("drops %d, want 3", drops)
	}
	if n := awaited.Load(); n != 2 {
		t.Errorf("%d frames were handed over while LayoutPending, want 2 (the page did not say that its layout was dropped as it was shown)", n)
	}
}

// A stale timer (the page was shown, or shown and hidden again) drops
// nothing, a pending one does not keep a closed page alive, and a page
// that is still loading is given time.
func TestHiddenLayoutTimers(t *testing.T) {
	hlDelays(t, 150*time.Millisecond)
	s := newServer(t, map[string]string{
		"/p":       hlPage,
		"/slow":    `<!doctype html><body><div id=a>a</div><script src="/slow.js"></script>`,
		"/slow.js": "delay:400ms\nwindow.done = 1",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	time.Sleep(100 * time.Millisecond)
	tp.SetVisible(true) // the first timer is stale now
	tp.do(func(*Doc) {})
	tp.SetVisible(false) // hidden again: 150 ms from here
	tp.do(func(*Doc) {})
	time.Sleep(100 * time.Millisecond) // the first timer fires here
	tp.do(func(d *Doc) {
		if tp.hl.held.Load() || tp.hl.drops != 0 {
			t.Error("a stale timer dropped the layout")
		}
	})
	tp.waitFor("the second timer", func(*Doc) bool { return tp.hl.held.Load() })
	tp.showAndLayout()

	// loading: the drop waits for the load event (while tries are left)
	old := hiddenLayoutTries
	hiddenLayoutTries = 1000
	t.Cleanup(func() { hiddenLayoutTries = old })
	tp.SetVisible(false)
	tp.Navigate(s.URL + "/slow")
	tp.waitFor("drop", func(d *Doc) bool {
		if tp.hl.held.Load() && !d.ds.loadFired {
			t.Error("the layout of a loading page was dropped")
		}
		return tp.hl.held.Load()
	})
	tp.do(func(d *Doc) {
		if !strings.HasSuffix(d.URL(), "/slow") {
			t.Errorf("dropped at %s", d.URL())
		}
	})
	runtime.KeepAlive(tp)
}
