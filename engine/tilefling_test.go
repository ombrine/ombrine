package engine

import (
	"fmt"
	"image"
	"image/color"
	"math/rand"
	"testing"
	"time"

	"browser/platform"
)

// Raster priorities during a fling (tilefling.go), the background fill
// of missing bands and touch scrolls at a fractional device pixel ratio.

// setFlingVelocity makes the compositor look as if it was scrolling at v
// device px/s.
func setFlingVelocity(tp *testPage, v float64) {
	cp := &tp.Page.comp
	cp.mu.Lock()
	cp.vel, cp.movedAt, cp.velAt, cp.touchAt = v, time.Now(), time.Now(), time.Now()
	cp.mu.Unlock()
}

// A fling step paints the bands visible where the compositor is going,
// leading edge first, and low bands ahead of the viewport that full
// bands do not cover.
func TestFlingPlanPriorities(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	h := tp.devH
	for _, v := range []float64{20000, -20000} {
		start := 2000
		if v < 0 {
			start = 4000
		}
		tp.do(func(d *Doc) {
			d.ds.scrollTo(0, float64(start))
		})
		waitCommit(t, tp)
		setFlingVelocity(tp, v)
		var fs flingStep
		var ok bool
		var verified []bool
		tp.do(func(d *Doc) {
			p := d.ds.p
			// only the visible bands rasterized, no low bands
			tc := &p.tiles
			first, last := int(d.ds.scrollY)/tileBandDev, (int(d.ds.scrollY)+h-1)/tileBandDev
			for k := range tc.bands {
				if _, i := bandOf(k); i < first || i > last {
					delete(tc.bands, k)
				}
			}
			tc.low = nil
			tc.fling.step = 0.1
			_, docH := d.ds.tree.DocumentSize()
			fs, ok = p.flingPlan(d.ds, d.ds.tree, h, int(docH*p.dpr), time.Now())
			for _, i := range fs.full {
				verified = append(verified, p.tiles.verified(i, d.ds.tree, d.ds.elemScrollGen))
			}
			for _, j := range fs.low {
				if p.tiles.lowCovered(j, int(docH*p.dpr)) {
					t.Errorf("v %v: low band %d planned though full bands cover it", v, j)
				}
			}
		})
		if !ok {
			t.Fatalf("v %v: no fling step at that velocity", v)
		}
		if v > 0 && !(fs.yp > fs.ycomp) || v < 0 && !(fs.yp < fs.ycomp) {
			t.Errorf("v %v: predicted offset %v not ahead of %v", v, fs.yp, fs.ycomp)
		}
		if len(fs.full) == 0 {
			t.Fatalf("v %v: no full band planned", v)
		}
		first := int(min(fs.ycomp, fs.yp)) / tileBandDev
		last := (int(max(fs.ycomp, fs.yp)) + h - 1) / tileBandDev
		for k, i := range fs.full {
			if i < first || i > last {
				t.Errorf("v %v: band %d not visible on the way to the predicted offset (%d..%d)", v, i, first, last)
			}
			if verified[k] {
				t.Errorf("v %v: band %d planned though up to date", v, i)
			}
			if k > 0 && (v > 0 && i >= fs.full[k-1] || v < 0 && i <= fs.full[k-1]) {
				t.Errorf("v %v: bands %v not leading edge first", v, fs.full)
			}
		}
		for k := 1; k < len(fs.low); k++ {
			if v > 0 && fs.low[k] <= fs.low[k-1] || v < 0 && fs.low[k] >= fs.low[k-1] {
				t.Errorf("v %v: low bands %v not nearest first in the scroll direction", v, fs.low)
			}
		}
	}
	// slow scrolls are normal frames
	setFlingVelocity(tp, flingMinSpeed/2)
	tp.do(func(d *Doc) {
		if _, ok := d.ds.p.flingPlan(d.ds, d.ds.tree, h, 100000, time.Now()); ok {
			t.Error("fling step at half the minimum speed")
		}
	})
}

// A fast touch fling while the loop is mostly busy: the compositor
// shows its frames, fling raster steps run, and every step commits
// (nothing is presented from the stale loop frame).
func TestFlingRasterSteps(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	for i := 0; i < 40; i++ {
		tp.TouchScroll(probeX, 300, 0, 60)
		time.Sleep(4 * time.Millisecond)
	}
	tp.idle()
	var steps int
	var st ScrollStats
	tp.do(func(d *Doc) {
		steps = d.ds.p.tiles.stats.flingSteps
		st = d.ScrollStats()
	})
	if st.CompositorScrolls == 0 {
		t.Fatalf("no compositor scroll: %s", st)
	}
	if steps == 0 {
		t.Logf("no fling step (the loop kept up): %s", st)
	}
	var y float64
	tp.do(func(d *Doc) { _, y = d.Scroll() })
	if y != 40*60 {
		t.Errorf("scrollY %v, want %v", y, 40*60)
	}
	// the last frame is complete: the loop paints what is missing
	tp.waitFor("complete frame", func(d *Doc) bool {
		cp := &d.ds.p.comp
		cp.mu.Lock()
		defer cp.mu.Unlock()
		return cp.stats.shownFrac == 0
	})
}

// Missing bands are shown in the page's background colour, as Chromium
// does, not white.
func TestCheckerboardPageBackground(t *testing.T) {
	old := lowFill
	lowFill = false
	t.Cleanup(func() { lowFill = old })
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage(`<style>html{background:rgb(10,20,30)}</style>`, ""), fl)
	busy(t, tp, time.Second)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 4000})
	if _, ok := fl.waitProbe(t, t0, color.RGBA{10, 20, 30, 255}, busyFrameLimit()); !ok {
		t.Fatalf("no checkerboard frame in the background colour (stats %+v)", compStatsOf(tp))
	}
	if _, ok := fl.waitProbe(t, t0, stripeColor(40), testTimeout); !ok {
		t.Fatalf("the loop did not fill the missing bands")
	}
	if st := compStatsOf(tp); st.checker == 0 || st.missRows == 0 {
		t.Errorf("stats %+v: want a checkerboard frame and missing rows", st)
	}
}

// The canvas colour follows background propagation: the root's, else
// the body's, over white.
func TestCanvasColor(t *testing.T) {
	for _, c := range []struct {
		style string
		want  [4]uint8
	}{
		{``, [4]uint8{255, 255, 255, 255}},
		{`html{background:rgb(1,2,3)}body{background:red}`, [4]uint8{1, 2, 3, 255}},
		{`body{background:rgb(0,128,0)}`, [4]uint8{0, 128, 0, 255}},
		{`html{background:rgba(0,0,0,0.5)}`, [4]uint8{127, 127, 127, 255}},
	} {
		s := newServer(t, map[string]string{"/p": `<!doctype html><style>` + c.style + `</style><p>x`})
		tp := newTestPage(t, false)
		tp.load(s.URL + "/p")
		tp.do(func(d *Doc) {
			if got := d.ds.canvasColor(); got != c.want {
				t.Errorf("%q: %v, want %v", c.style, got, c.want)
			}
		})
	}
}

// Touch scrolls at a fractional device pixel ratio are scrolled by the
// compositor (they used to land between device pixels and be declined
// as "fractional", leaving flings to the loop).
func TestTouchScrollFractionalDPR(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl, func(c *Config) { c.DPR = 2.625; c.Width, c.Height = 1081, 2401 })
	busy(t, tp, 1500*time.Millisecond)
	for i := 0; i < 20; i++ {
		tp.TouchScroll(500, 1200, 0, 37)
	}
	st := compStatsOf(tp)
	cp := &tp.Page.comp
	cp.mu.Lock()
	declined := len(cp.stats.touchDeclined)
	reasons := cp.stats.touchDeclined
	cp.mu.Unlock()
	if declined > 0 {
		t.Errorf("touch scrolls declined: %v", reasons)
	}
	if st.acked == 0 {
		t.Errorf("no touch scroll taken by the compositor (stats %+v)", st)
	}
	tp.idle()
	var y float64
	tp.do(func(d *Doc) { _, y = d.Scroll() })
	if want := 20 * 37 / 2.625; y < want-1 || y > want+1 {
		t.Errorf("scrollY %v, want about %v", y, want)
	}
}

// fillRowColor fills whole pixels; zero is white.
func TestFillRowColor(t *testing.T) {
	row := make([]uint8, 4*37)
	fillRowColor(row, [4]uint8{1, 2, 3, 255})
	for i := 0; i < len(row); i += 4 {
		if row[i] != 1 || row[i+1] != 2 || row[i+2] != 3 || row[i+3] != 255 {
			t.Fatalf("pixel %d: %v", i/4, row[i:i+4])
		}
	}
	fillRowColor(row, [4]uint8{})
	for _, b := range row {
		if b != 0xff {
			t.Fatal("zero colour is not white")
		}
	}
}

// composeLow (rows of one low row copied) matches scaling each row.
func TestComposeLowRows(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 50; n++ {
		w := 1 + r.Intn(300)
		lw := (w + lowScale - 1) / lowScale
		b := image.NewRGBA(image.Rect(0, 0, lw, tileBandDev))
		r.Read(b.Pix)
		h := 1 + r.Intn(600)
		j := r.Intn(3)
		sy := j*lowBandDev + r.Intn(lowBandDev)
		row, cnt := r.Intn(h), 0
		cnt = 1 + r.Intn(h-row)
		got := image.NewRGBA(image.Rect(0, 0, w, h))
		want := image.NewRGBA(image.Rect(0, 0, w, h))
		composeLow(got, b, j, sy, row, cnt)
		for k := 0; k < cnt; k++ {
			ly := (sy + row + k - j*lowBandDev) / lowScale
			if ly < 0 || ly >= b.Rect.Dy() {
				continue
			}
			for x := 0; x < w; x++ {
				copy(want.Pix[(row+k)*want.Stride+4*x:], b.Pix[ly*b.Stride+4*(x/lowScale):ly*b.Stride+4*(x/lowScale)+4])
			}
		}
		for i := range got.Pix {
			if got.Pix[i] != want.Pix[i] {
				t.Fatalf("case %d (w %d sy %d row %d n %d): pixel byte %d differs", n, w, sy, row, cnt, i)
			}
		}
	}
}

// An animation dirtying the band just below the viewport every frame
// does not keep the idle prepaint from reaching the bands further
// ahead.
func TestPrepaintPastAnimatedBand(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage(`<style>@keyframes k{from{background:red}to{background:blue}}#a{animation:k .2s infinite alternate}</style>`,
		`<div id=a style="position:absolute;top:620px;left:0;width:300px;height:40px"></div>`), fl)
	last := (tp.devH - 1) / tileBandDev
	tp.waitFor("bands ahead prepainted", func(d *Doc) bool {
		tc := &d.ds.p.tiles
		for i := last + 1; i <= last+prepaintIdleAhead; i++ {
			if !tc.rasterized(i) {
				d.ds.p.scrolled = true // (more frames)
				return false
			}
		}
		return true
	})
}

// TestPartialPresentAfterTouchFling: fling raster steps present no loop
// frame (the compositor presents); once the fling is over, the loop's
// frames and what the ui shows agree again (no presented pixel stale,
// the next loop frame compared in full).
func TestPartialPresentAfterTouchFling(t *testing.T) {
	m := &presentMirror{}
	fl := &frameLog{}
	anim := `<style>@keyframes spin{to{transform:rotate(360deg)}}#sp{width:30px;height:30px;background:#06c;animation:spin 1s linear infinite}</style>`
	tp := newCompPage(t, stripesPage(anim, `<div style="height:60px;overflow:hidden;padding:10px"><div id=sp></div></div>`), fl,
		func(c *Config) {
			c.OnFrame = func(f *image.RGBA, r image.Rectangle) { m.onFrame(f, r); fl.onFrame(f, r) }
		})
	waitBands(t, tp, 0, 1100)
	steps0 := 0
	tp.do(func(d *Doc) { steps0 = d.ds.p.tiles.stats.flingSteps })
	for i := 0; i < 40; i++ {
		tp.TouchScroll(probeX, 300, 0, 80)
		time.Sleep(8 * time.Millisecond)
		if i%4 == 3 {
			tp.do(func(d *Doc) {
				setFlingVelocity(tp, 10000) // (a fling step, whatever the timing)
				d.ds.p.scrolled = true
				d.ds.p.renderStep()
			})
		}
	}
	time.Sleep(2 * velIdle) // the fling is over
	tp.idle()
	for i := 0; i < 6; i++ {
		time.Sleep(30 * time.Millisecond)
		tp.do(func(d *Doc) {
			d.ds.p.renderStep()
			m.check(t, d.ds.p, fmt.Sprintf("after the fling %d", i))
		})
	}
	tp.do(func(d *Doc) {
		if d.ds.p.tiles.stats.flingSteps == steps0 {
			t.Error("no fling raster step")
		}
	})
	m.mu.Lock()
	bad := m.bad
	m.mu.Unlock()
	for _, b := range bad {
		t.Error(b)
	}
}
