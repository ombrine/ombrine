package engine

import (
	"runtime"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"
)

func setDur(t *testing.T, v *time.Duration, d time.Duration) {
	t.Helper()
	old := *v
	*v = d
	t.Cleanup(func() { *v = old })
}

// A hidden page runs no animation frame callbacks; they run when it is
// shown again.
func TestHiddenPageNoAnimationFrames(t *testing.T) {
	setDur(t, &hiddenTrimAfter, 0)
	u := imgServer(t, `<!doctype html><body><script>
var n = 0;
function tick() { n++; requestAnimationFrame(tick); }
requestAnimationFrame(tick);
</script>`, nil)
	tp := newTestPage(t, true)
	tp.load(u + "/p")
	count := func() (n int) {
		tp.do(func(d *Doc) {
			rt := d.ds.win.(*stubWindow).rt
			v, _ := rt.RunScript("t", "n")
			f, _ := rt.ToNumber(v)
			n = int(f)
		})
		return n
	}
	waitCount := func(what string, min int) {
		t.Helper()
		deadline := time.Now().Add(testTimeout)
		for count() < min {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitCount("no animation frames while visible", 3)
	tp.SetVisible(false)
	tp.do(func(*Doc) {}) // the visibility task ran
	n0 := count()
	time.Sleep(300 * time.Millisecond)
	if n1 := count(); n1 > n0+1 { // (one callback may have been running)
		t.Fatalf("hidden page ran %d animation frames in 300 ms", n1-n0)
	}
	tp.do(func(d *Doc) {
		if tp.wantsLightFrame() {
			t.Error("hidden page wants light frames")
		}
		if !d.ds.win.HasAnimationFrameCallbacks() {
			t.Error("the callback is no longer queued")
		}
	})
	tp.SetVisible(true)
	waitCount("no animation frames after the page was shown again", count()+3)
}

// A hidden page whose document keeps changing is laid out at most once
// per hiddenFrameInterval, and catches up when shown.
func TestHiddenPageRenderRate(t *testing.T) {
	setDur(t, &hiddenTrimAfter, 0)
	setDur(t, &hiddenFrameInterval, 200*time.Millisecond)
	u := imgServer(t, `<!doctype html><body><div id=a>0</div>`, nil)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	steps := 0
	var last time.Time
	tp.do(func(d *Doc) { last = tp.sched.end })
	start := time.Now()
	for i := 0; time.Since(start) < 900*time.Millisecond; i++ {
		tp.do(func(d *Doc) {
			d.Document().GetElementByID("a").SetTextContent(time.Now().String())
			if tp.sched.end != last {
				last = tp.sched.end
				steps++
			}
		})
		time.Sleep(5 * time.Millisecond)
	}
	// 900 ms at one step per 200 ms: 4 or 5 (the first may be due at once)
	if steps > 6 {
		t.Fatalf("hidden page ran %d rendering steps in 900 ms (interval 200 ms)", steps)
	}
	if steps == 0 {
		t.Fatal("hidden page ran no rendering step although its document changes")
	}
	tp.SetVisible(true)
	tp.waitFor("layout after show", func(d *Doc) bool { return d.ds.tree != nil && d.ds.treeVer == d.ds.renderVer() })
}

// A page hidden for hiddenTrimAfter drops its decoded still images and
// decodes them again when shown; images that arrive meanwhile stay
// undecoded.
func TestHiddenPageTrim(t *testing.T) {
	setDur(t, &hiddenTrimAfter, 50*time.Millisecond)
	c := budgetColors[1]
	u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block}</style><img id=a src="/i/a.png">`,
		map[string][]byte{
			"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, c),
			"/i/b.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[2]),
		})
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.waitPixel("image", 10, 10, rgbaOf(c))
	var before int64
	tp.do(func(d *Doc) { before = tp.mem.imgBytes.Load() })
	if before < int64(4*budgetImgSide*budgetImgSide) {
		t.Fatalf("decoded bytes %d before hiding", before)
	}
	tp.SetVisible(false)
	tp.waitFor("trim", func(d *Doc) bool { return entryOf(d, "a").evicted })
	tp.do(func(d *Doc) {
		if n := tp.mem.imgBytes.Load(); n != 0 {
			t.Errorf("hidden page still holds %d decoded image bytes", n)
		}
		if !tp.hidTrimmed.Load() {
			t.Error("hidTrimmed not set")
		}
		img := d.Document().CreateElement("img")
		img.SetAttribute("id", "b")
		img.SetAttribute("src", "/i/b.png")
		d.Document().Body().AppendChild(img)
	})
	tp.waitFor("second image arrived", func(d *Doc) bool {
		e := entryOf(d, "b")
		return e != nil && e.state == imgOK
	})
	tp.do(func(d *Doc) {
		if e := entryOf(d, "b"); !e.evicted || e.cost != 0 {
			t.Errorf("image that arrived in a trimmed hidden page was decoded (cost %d)", e.cost)
		}
		if n := tp.mem.imgBytes.Load(); n != 0 {
			t.Errorf("hidden page holds %d decoded image bytes after an image arrived", n)
		}
	})
	tp.SetVisible(true)
	tp.waitPixel("image shown again", 10, 10, rgbaOf(c))
	tp.waitPixel("second image shown", 10, budgetImgSide+10, rgbaOf(budgetColors[2]))
	tp.do(func(d *Doc) {
		if tp.hidTrimmed.Load() {
			t.Error("hidTrimmed still set on a visible page")
		}
	})
}

// A pending trim timer does not keep a closed page alive and a stale one
// (the page was shown and hidden again) does nothing.
func TestHiddenTrimStaleTimer(t *testing.T) {
	setDur(t, &hiddenTrimAfter, 150*time.Millisecond)
	c := budgetColors[1]
	u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block}</style><img id=a src="/i/a.png">`,
		map[string][]byte{"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, c)})
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.waitPixel("image", 10, 10, rgbaOf(c))
	tp.SetVisible(false)
	tp.do(func(*Doc) {})
	time.Sleep(100 * time.Millisecond)
	tp.SetVisible(true) // the first timer is stale now
	tp.do(func(*Doc) {})
	time.Sleep(100 * time.Millisecond) // it fires here
	tp.do(func(d *Doc) {
		if entryOf(d, "a").evicted || tp.hidTrimmed.Load() {
			t.Error("a visible page was trimmed by a stale timer")
		}
	})
	runtime.KeepAlive(tp)
}

// The decodes of one paint pass on the event loop are bounded together.
func TestSyncDecodeRoom(t *testing.T) {
	m := &pageMem{tick: 5}
	if !m.syncRoom() {
		t.Fatal("no room in a fresh pass")
	}
	m.syncSpent += time.Duration(syncDecodeMax.Load())
	if m.syncRoom() {
		t.Fatal("room left after syncDecodeMax of decoding")
	}
	m.tick++
	if !m.syncRoom() {
		t.Fatal("the next pass has no room")
	}
}

// Discarded images are decoded again in the order the user sees them:
// those on screen first, top to bottom, then the nearest in the margin
// (the event-loop decodes of a pass are bounded, so the order decides
// which images show at once).
func TestWantOrderVisibleFirst(t *testing.T) {
	const scrollY, vh = 1000.0, 800.0
	type box struct{ top, bottom float64 }
	boxes := []box{
		{2000, 2100}, // below the viewport, in the margin
		{1700, 1900}, // on screen, cut by the bottom edge
		{600, 700},   // above, in the margin
		{1000, 1200}, // on screen, top
		{900, 1050},  // on screen, cut by the top edge
		{1850, 1990}, // just below
	}
	w := &wantSort{}
	for i, b := range boxes {
		w.e = append(w.e, &imgEntry{url: strconv.Itoa(i)})
		w.y = append(w.y, wantOrder(b.top, b.bottom, scrollY, vh))
	}
	sort.Sort(w)
	var got []int
	for _, e := range w.e {
		n, _ := strconv.Atoi(e.url)
		got = append(got, n)
	}
	want := []int{4, 3, 1, 5, 0, 2}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
