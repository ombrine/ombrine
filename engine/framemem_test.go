package engine

import (
	"image"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// liveFrameBuffers counts the live heap objects of the size of a w×h
// RGBA frame by allocation site (the heap profile of the last GC; frames
// are sampled with near certainty at the rate the test sets).
func liveFrameBuffers(w, h int) (n int, sites map[string]int) {
	runtime.GC()
	runtime.GC()
	fb := int64(4 * w * h)
	cnt, _ := runtime.MemProfile(nil, false)
	recs := make([]runtime.MemProfileRecord, cnt+64)
	cnt, _ = runtime.MemProfile(recs, false)
	sites = map[string]int{}
	for _, r := range recs[:cnt] {
		objs := r.InUseObjects()
		if objs <= 0 {
			continue
		}
		// (large objects round up to whole pages)
		if avg := r.InUseBytes() / objs; avg < fb || avg > fb+64<<10 {
			continue
		}
		n += int(objs)
		fr := runtime.CallersFrames(r.Stack())
		var fns []string
		for {
			f, more := fr.Next()
			if strings.HasPrefix(f.Function, "browser/engine.") {
				fns = append(fns, strings.TrimPrefix(f.Function, "browser/engine."))
			}
			if !more || len(fns) == 2 {
				break
			}
		}
		sites[strings.Join(fns, " < ")] += int(objs)
	}
	return n, sites
}

// One visible and three hidden pages, each scrolled by the compositor
// (frame, presented copy, compositor buffer, viewport layer capture):
// the hidden pages keep no viewport-sized buffer, the visible one at most
// its frame, the presented copy and the compositor's buffer.
func TestFrameBuffersHiddenPages(t *testing.T) {
	if testing.Short() {
		t.Skip("heap profile")
	}
	old := runtime.MemProfileRate
	runtime.MemProfileRate = 64 << 10
	defer func() { runtime.MemProfileRate = old }()
	const w, h = 1203, 1601 // (a size no other test uses)
	var pages []*testPage
	for i := 0; i < 4; i++ {
		fl := &frameLog{}
		tp := newCompPage(t, stripesPage("", ""), fl, func(c *Config) { c.Width, c.Height = w, h })
		t0 := time.Now()
		tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
		if _, ok := fl.waitProbe(t, t0, stripeColor(1), 5*time.Second); !ok {
			t.Fatalf("page %d: no frame at the new offset (stats %+v)", i, compStatsOf(tp))
		}
		tp.idle()
		pages = append(pages, tp)
	}
	if st := compStatsOf(pages[3]); st.frames == 0 {
		t.Logf("visible page: no compositor frame (stats %+v)", st)
	}
	for _, tp := range pages[:3] {
		tp.SetVisible(false)
	}
	for _, tp := range pages {
		tp.idle()
	}
	frames.drop() // (the pool holds what the hidden pages dropped, for a while)
	n, sites := liveFrameBuffers(w, h)
	t.Logf("frame-sized buffers (%.1f MB each): %d %v", float64(4*w*h)/1e6, n, sites)
	if n > 3 {
		t.Errorf("%d frame-sized buffers live with 1 visible and 3 hidden pages, want at most 3: %v", n, sites)
	}
	for i, tp := range pages[:3] {
		tp.ReadFrame(func(img *image.RGBA, _ image.Rectangle) {
			if img != nil {
				t.Errorf("hidden page %d: ReadFrame has a frame", i)
			}
		})
	}
	// shown again: a whole frame
	pages[0].SetVisible(true)
	pages[0].waitFor("frame after SetVisible(true)", func(*Doc) bool {
		ok := false
		pages[0].ReadFrame(func(img *image.RGBA, ch image.Rectangle) {
			ok = img != nil && img.Rect == image.Rect(0, 0, w, h)
		})
		return ok
	})
}

// ReadFrame hands out the presented frame and what changed in it since
// the previous call.
func TestReadFrameChanged(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", `<div id=box style="position:absolute;left:300px;top:200px;width:40px;height:30px;background:red"></div>`), fl)
	var first image.Rectangle
	tp.ReadFrame(func(img *image.RGBA, ch image.Rectangle) {
		if img == nil {
			t.Fatal("no frame")
		}
		first = ch
	})
	if first != image.Rect(0, 0, 800, 600) {
		t.Errorf("first ReadFrame changed %v, want the whole frame", first)
	}
	tp.ReadFrame(func(img *image.RGBA, ch image.Rectangle) {
		if !ch.Empty() {
			t.Errorf("second ReadFrame changed %v, want nothing", ch)
		}
	})
	evalJS(tp, `document.getElementById("box").style.background="lime"`)
	tp.idle()
	tp.ReadFrame(func(img *image.RGBA, ch image.Rectangle) {
		if !image.Pt(310, 210).In(ch) || ch.Dx() > 200 || ch.Dy() > 200 {
			t.Errorf("after a box repaint: changed %v", ch)
		}
		if c := img.RGBAAt(310, 210); c.G < 200 || c.R > 50 {
			t.Errorf("pixel %v, want lime", c)
		}
	})
}

// The frame pool reuses a buffer of the same size, never hands one out
// twice and forgets buffers once idle.
func TestFramePool(t *testing.T) {
	var fp framePool
	a := fp.get(10, 10)
	a.Pix[0] = 7
	fp.put(a)
	fp.put(a)
	if n, _ := fp.held(); n != 1 {
		t.Fatalf("held %d after putting one buffer twice", n)
	}
	if b := fp.get(10, 11); b == a {
		t.Fatal("other size reused")
	}
	b := fp.get(10, 10)
	if b != a || b.Pix[0] != 0 {
		t.Fatalf("same size: reused %v, cleared %v", b == a, b.Pix[0] == 0)
	}
	if c := fp.get(10, 10); c == a {
		t.Fatal("handed out twice")
	}
	for i := 0; i < framePoolMax+2; i++ {
		fp.put(fp.get(5+i, 5))
	}
	if n, _ := fp.held(); n != framePoolMax {
		t.Fatalf("held %d, want at most %d", n, framePoolMax)
	}
	fp.mu.Lock()
	for i := range fp.free {
		fp.free[i].at = time.Now().Add(-framePoolIdle - time.Second)
	}
	fp.mu.Unlock()
	fp.expire()
	if n, bytes := fp.held(); n != 0 || bytes != 0 {
		t.Fatalf("after expiry: %d buffers, %d bytes", n, bytes)
	}
}
