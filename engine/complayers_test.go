package engine

import (
	"fmt"
	"image"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"browser/gfx"
	"browser/layout"
	"browser/platform"
)

// layersPage has fixed content overlapped by scrolling content painted
// after it (what kept bsky, cdiscount, tumblr and the verge on the main
// thread): a fixed column with a border under a positioned feed, a
// translucent fixed banner under a z-indexed header further down, a
// fixed backdrop-filter bar, and translucent overlapping cards in the
// feed (an upper scrolling layer painted on transparent pixels).
func layersPage() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:15px/18px sans-serif}
#col{position:fixed;left:0;top:0;bottom:0;width:180px;border-right:3px solid #36c;background:linear-gradient(#eef,#fee)}
#ban{position:fixed;left:150px;top:200px;width:200px;height:60px;background:rgba(250,180,0,.7);border-radius:10px}
#bar{position:fixed;right:0;bottom:0;width:150px;height:50px;background:rgba(255,255,255,.4);backdrop-filter:blur(4px);z-index:20}
#feed{position:relative;z-index:0;margin-left:120px;width:240px}
.card{position:relative;margin:8px;padding:10px;border:1px solid #888;border-radius:8px;background:rgba(255,255,255,.85);box-shadow:0 2px 5px rgba(0,0,0,.3)}
.card i{position:absolute;right:-20px;top:4px;width:40px;height:20px;background:rgba(200,0,80,.5)}
#hdr{position:relative;z-index:10;height:120px;background:rgba(30,60,90,.8);color:#fff;margin-top:300px}
</style><div id=col>column</div><div id=ban>banner</div><div id=bar>bar</div><div id=feed>`)
	for i := 0; i < 70; i++ {
		if i == 20 {
			b.WriteString(`<div id=hdr>header</div>`)
		}
		fmt.Fprintf(&b, `<div class=card>card %d with <b>bold</b> text that wraps once or twice in the feed column <i></i></div>`, i)
	}
	b.WriteString(`</div>`)
	return b.String()
}

// The tiled frames of a page needing layers in paint order equal direct
// paints, and the compositor's frames at random offsets (composited from
// the commit) equal the loop's frames at those offsets.
func TestComposeLayersRandomOffsets(t *testing.T) {
	s := newServer(t, map[string]string{"/l": layersPage(), "/b": scrollBackdropPage(), "/m": blendPage()})
	for _, path := range []string{"/l", "/b", "/m"} {
		for _, dpr := range []float64{1, 2} {
			t.Run(fmt.Sprint(path, dpr), func(t *testing.T) {
				tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
				tp.load(s.URL + path)
				rng := rand.New(rand.NewSource(int64(dpr)))
				tp.do(func(d *Doc) {
					ds, p := d.ds, d.ds.p
					tileStep(t, d, "top", true)
					if p.tiles.nScroll < 2 {
						t.Fatalf("%d scrolling layers (fallback %v), want 2 or more", p.tiles.nScroll, p.tiles.stats.fallback)
					}
					t.Logf("%d layers, %d scrolling", len(p.tiles.plan), p.tiles.nScroll)
					if path == "/m" && !slices.ContainsFunc(p.tiles.plan, func(l layout.PaintLayer) bool { return l.Blend == gfx.Multiply }) {
						t.Errorf("no multiply blend layer: %+v", p.tiles.plan)
					}
					checked := 0
					defer func() {
						if checked < 4 {
							t.Errorf("%d commits checked", checked)
						}
					}()
					for step := 0; step < 12 && !t.Failed(); step++ {
						y := float64(rng.Intn(3000))
						ds.scrollTo(0, y)
						tileStep(t, d, fmt.Sprintf("scroll %v", y), true)
						// the commit, composited at nearby offsets with bands
						cp := &p.comp
						cp.mu.Lock()
						c := cp.c
						cp.mu.Unlock()
						if c != nil && c.noFast == "scrollbar" {
							// (a horizontal scrollbar is not modelled)
							t.Logf("commit at %v declines: scrollbar", y)
							continue
						}
						if c == nil || c.noFast != "" {
							why := "none"
							if c != nil {
								why = c.noFast
							}
							t.Fatalf("no usable commit at %v: %s", y, why)
						}
						checked++
						tree := ds.layoutTree()
						for k := 0; k < 3; k++ {
							y2 := y + float64(rng.Intn(400)-200)/dpr
							y2 = min(max(y2, c.lo), c.hi)
							dst := image.NewRGBA(image.Rect(0, 0, c.w, c.h))
							if missing, _ := c.compose(dst, y2); missing {
								continue
							}
							ref := image.NewRGBA(dst.Rect)
							tree.SetScroll(nil, ds.scrollX, y2)
							ds.paintInto(ref, tree, ds.scrollX, y2, false)
							tree.SetScroll(nil, ds.scrollX, ds.scrollY)
							if n, at := countDiff(dst, ref, 2); n > 0 {
								t.Errorf("commit at %v composited at %v: %d pixels differ, first at %v: %v vs %v", y, y2, n, at, dst.RGBAAt(at.X, at.Y), ref.RGBAAt(at.X, at.Y))
							}
						}
					}
				})
			})
		}
	}
}

// scrollBackdropPage has backdrop-filter overlays inside scrolling
// content (theguardian.com's media cards: an absolutely positioned
// caption with a blurred, darkened backdrop and a mask), one of them
// under a fixed box, over images of stripes.
func scrollBackdropPage() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:15px sans-serif}
.card{position:relative;width:300px;height:220px;margin:12px;background:repeating-linear-gradient(45deg,#c33 0 10px,#fd4 10px 20px,#36c 20px 30px)}
.cap{position:absolute;left:0;right:0;bottom:0;height:90px;color:#fff;backdrop-filter:blur(6px) brightness(.5);-webkit-mask-image:linear-gradient(180deg,transparent 0,#000 30px)}
#fx{position:fixed;left:100px;top:150px;width:150px;height:40px;background:rgba(0,120,0,.6)}
</style><div id=fx>fixed</div>`)
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&b, `<div class=card><div class=cap>caption %d</div></div>`, i)
	}
	return b.String()
}

// blendPage has groups with mix-blend-mode: multiply (amazon's product
// images) painted after a translucent fixed bar that sweeps over them as
// the page scrolls, over a patterned page.
func blendPage() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:15px sans-serif;background:repeating-linear-gradient(0deg,#fff 0 30px,#cde 30px 60px)}
#bar{position:fixed;top:0;left:0;right:0;height:50px;background:rgba(0,0,200,.5)}
.card{height:130px;margin:10px;background:#fd4}
.img{mix-blend-mode:multiply;width:110px;height:110px;margin:10px;background:repeating-linear-gradient(45deg,#c33 0 10px,#fff 10px 20px,#36c 20px 30px)}
</style><div id=bar>bar</div>`)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, `<div class=card><div class=img></div>card %d</div>`, i)
	}
	return b.String()
}

// overRow is source-over with gfx's arithmetic.
func TestOverRow(t *testing.T) {
	d := []uint8{10, 20, 30, 255, 200, 100, 50, 255, 1, 2, 3, 4}
	s := []uint8{0, 0, 0, 0, 64, 0, 0, 128, 255, 255, 255, 255}
	overRow(d, s)
	want := []uint8{10, 20, 30, 255, 164, 50, 25, 255, 255, 255, 255, 255}
	for i := range want {
		if d[i] != want[i] {
			t.Fatalf("got %v, want %v", d, want)
		}
	}
}

// A quiet page's band cache is trimmed to the bands around the viewport
// (and the commit with it); frames and compositor frames there still
// have every band.
func TestTileTrimQuiet(t *testing.T) {
	fl := &frameLog{keep: true}
	tp := newCompPage(t, stripesPage("", ""), fl)
	tp.do(func(d *Doc) {
		ds, p := d.ds, d.ds.p
		for _, y := range []float64{0, 1500, 3000, 4500, 2000} {
			ds.scrollTo(0, y)
			tileStep(t, d, fmt.Sprintf("scroll %v", y), true)
		}
		tc := &p.tiles
		before := len(tc.bands)
		tc.trim.last = time.Now().Add(-2 * tileTrimQuiet)
		p.trimTiles()
		first, last := tc.syDev/tileBandDev, (tc.syDev+p.devH-1)/tileBandDev
		for key := range tc.bands {
			if _, i := bandOf(key); i < first-prepaintIdleAhead || i > last+prepaintIdleAhead {
				t.Errorf("band %d kept (viewport bands %d-%d)", i, first, last)
			}
		}
		cp := &p.comp
		cp.mu.Lock()
		c := cp.c
		cp.mu.Unlock()
		for i := range c.bands {
			if i < first-prepaintIdleAhead || i > last+prepaintIdleAhead {
				t.Errorf("commit band %d kept", i)
			}
		}
		t.Logf("bands %d -> %d", before, len(tc.bands))
		if len(tc.bands) >= before {
			t.Errorf("nothing trimmed: %d bands", before)
		}
		dst := image.NewRGBA(image.Rect(0, 0, c.w, c.h))
		if missing, _ := c.compose(dst, ds.scrollY); missing {
			t.Error("trimmed commit misses viewport bands")
		}
		tileStep(t, d, "after the trim", true)
		ds.scrollTo(0, 0)
		tileStep(t, d, "back to the top", true)
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// An idle page paints low-resolution bands further out than its
// prepainted bands; the compositor shows them, scaled up, where it has no
// band (instead of white).
func TestCompositorLowResFill(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	var c *compCommit
	tp.waitFor("low bands", func(d *Doc) bool {
		cp := &d.ds.p.comp
		cp.mu.Lock()
		c = cp.c
		cp.mu.Unlock()
		if c != nil && c.noFast == "" && c.low[0] != nil && c.low[4] != nil {
			return true
		}
		d.ds.p.scrolled = true // one more frame
		return false
	})
	// the commit without its bands past the first screen
	nc := *c
	nc.bands, nc.stale = map[int]*image.RGBA{0: c.bands[0], 1: c.bands[1], 2: c.bands[2]}, nil
	dst := image.NewRGBA(image.Rect(0, 0, c.w, c.h))
	const y = 4000
	missing, stale := nc.compose(dst, y)
	if missing || !stale {
		t.Fatalf("missing %v stale %v, want false true", missing, stale)
	}
	for row := 50; row < c.h; row += 100 {
		got, want := dst.RGBAAt(probeX, row), stripeColor((y+row)/100)
		if absd(got.R, want.R) > 8 || absd(got.G, want.G) > 8 || absd(got.B, want.B) > 8 {
			t.Errorf("row %d: %v, want about %v", row, got, want)
		}
	}
}

// The compositor scrolls a page with a horizontal viewport scrollbar
// (layout's pixels of it composited as captured: they do not depend on
// the vertical offset) and its frame equals the loop's.
func TestCompositorHorizontalBar(t *testing.T) {
	for _, scrollbar := range []float64{15, 0} {
		t.Run(fmt.Sprint("scrollbar", scrollbar), func(t *testing.T) {
			withScrollbarSize(t, scrollbar)
			fl := &frameLog{keep: true}
			tp := newCompPage(t, stripesPage("", `<div style="width:3000px;height:10px"></div>`), fl)
			waitBands(t, tp, 0, 1100)
			var hbar bool
			tp.do(func(d *Doc) { hbar = d.ds.p.vlLast.bar.hbar != nil })
			if !hbar {
				t.Fatal("no horizontal scrollbar captured")
			}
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

// A wheel scroll from a fractional offset (scrollTo with fractions)
// lands on the nearest device pixel on the compositor instead of
// declining.
func TestCompositorFractionalOffset(t *testing.T) {
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	tp.Eval(`scrollTo(0, 100.5)`)
	tp.idle()
	waitCommit(t, tp)
	busy(t, tp, busyPeriod)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
	// probe at device y 50 + 200 or 201: stripe 2
	if _, ok := fl.waitProbe(t, t0, stripeColor(2), busyFrameLimit()); !ok {
		t.Fatalf("no compositor frame at the new offset (stats %+v)", compStatsOf(tp))
	}
	if st := compStatsOf(tp); st.fast != 1 || st.declined["fractional"] != 0 {
		t.Errorf("stats %+v: want 1 compositor scroll, no fractional decline", st)
	}
	tp.idle()
	// (the commit was made at the offset painted, 100: the loop adds the
	// compositor's delta to its exact offset)
	if got := evalJS(tp, `scrollY`); got != `200.5` && got != `201` {
		t.Errorf("scrollY %s after the script, want 200.5", got)
	}
}

// Fixed content painted below a group with a blended box inside further
// down: over the whole scroll range the group would go into a layer above
// the fixed content (where the nested blend cannot be composited), so the
// plan holds over a few viewports around the offset and the compositor
// keeps to them.
func TestTileLayersRestrictedRange(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>body{margin:0}.s{height:100px}</style>` +
		`<div style="position:fixed;top:0;left:0;right:0;height:40px;background:rgba(0,0,200,.8)"></div>`)
	for i := 0; i < 40; i++ {
		c := stripeColor(i)
		fmt.Fprintf(&b, `<div class=s style="background:rgb(%d,%d,%d)"></div>`, c.R, c.G, c.B)
	}
	// (a blend nested in a group: no blend layer for it)
	b.WriteString(`<div style="position:relative;height:80px;opacity:.9"><div style="height:80px;background:#c8a;mix-blend-mode:multiply"></div></div><div style="height:600px"></div>`)
	s := newServer(t, map[string]string{"/p": b.String()})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		ds, p := d.ds, d.ds.p
		for _, y := range []float64{0, 2000, 3900, 4000, 120} {
			ds.scrollTo(0, y)
			// (at 4000 the fixed box is over the blended one: painted
			// directly)
			f0 := p.tiles.stats.frames
			tileStep(t, d, fmt.Sprintf("scroll %v", y), y != 4000)
			if p.tiles.stats.frames == f0 {
				continue
			}
			_, sh, _, ch := ds.layoutTree().ScrollInfo(nil)
			tc := &p.tiles
			if !(tc.planLo <= ds.scrollY && ds.scrollY <= tc.planHi) || tc.planHi-tc.planLo > 3*ch || tc.planHi >= sh-ch && tc.planLo == 0 {
				t.Errorf("scroll %v: plan range [%v, %v] (viewport %v, max %v)", y, tc.planLo, tc.planHi, ch, sh-ch)
			}
			p.comp.mu.Lock()
			if c := p.comp.c; c != nil && c.noFast == "" && (c.lo < tc.planLo || c.hi > tc.planHi) {
				t.Errorf("scroll %v: compositor range [%v, %v] beyond the plan's [%v, %v]", y, c.lo, c.hi, tc.planLo, tc.planHi)
			}
			p.comp.mu.Unlock()
		}
	})
}

// An animated image in the scrolling content redraws its frames without
// the compositor capturing the viewport layer again (it is not in it).
func TestAnimatedImageKeepsCompositorCapture(t *testing.T) {
	fl := &frameLog{}
	url := imgServer(t, stripesPage("", `<img src="/i/a.gif" style="position:absolute;top:150px;left:300px;width:40px;height:40px">`),
		map[string][]byte{"/i/a.gif": animatedGIF(t, 8, 8, 6)})
	tp := newWebPage(t, func(c *Config) { c.OnFrame = fl.onFrame; c.NoSmoothScroll = true })
	tp.load(url + "/p")
	waitCommit(t, tp)
	capture := func() (vl *image.RGBA, frames int) {
		tp.do(func(d *Doc) {
			vc := &d.ds.p.vlLast
			if vl = vc.vl; vl == nil && len(vc.vls) > 0 {
				vl = vc.vls[0].img
			}
			frames = d.ds.p.tiles.stats.frames
		})
		return
	}
	vl0, f0 := capture()
	if vl0 == nil {
		t.Fatal("no viewport layer capture")
	}
	time.Sleep(450 * time.Millisecond)
	vl, f := capture()
	if f-f0 < 2 {
		t.Fatalf("the animated image rendered %d tiled frames", f-f0)
	}
	if vl != vl0 {
		t.Error("an animated image of the scrolling content captured the viewport layer again")
	}
}

// A viewport layer that changes every frame is captured at most every
// vlChurnGap when its capture is costly (the commits between decline
// compositor scrolls) unless the user scrolls; once it stops changing, a
// frame after the gap captures it again.
func TestViewportLayerChurn(t *testing.T) {
	old := vlCaptureCheap
	vlCaptureCheap = -1 // (every capture counts as costly)
	t.Cleanup(func() { vlCaptureCheap = old })
	fl := &frameLog{}
	anim := `<style>@keyframes hue{to{background:rgb(0,200,0)}}#hdr{animation:hue .5s linear infinite alternate}</style>`
	tp := newCompPage(t, stripesPage(anim, ""), fl)
	seen := false
	for deadline := time.Now().Add(2 * time.Second); !seen && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		cp := &tp.Page.comp
		cp.mu.Lock()
		seen = cp.c != nil && cp.c.noFast == "viewport layer animating"
		cp.mu.Unlock()
	}
	if !seen {
		t.Fatal("no commit declined for a churning viewport layer")
	}
	// while the user scrolls, every frame captures it (the compositor
	// keeps scrolling)
	counts := func() (held, usable int) {
		cp := &tp.Page.comp
		cp.mu.Lock()
		defer cp.mu.Unlock()
		return cp.stats.commits["viewport layer animating"], cp.stats.commits[""]
	}
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 10})
	time.Sleep(50 * time.Millisecond)
	held0, usable0 := counts()
	time.Sleep(vlScrollIdle / 2)
	if held, usable := counts(); held != held0 || usable < usable0+3 {
		t.Errorf("while scrolling: %d commits held, %d usable (want 0, 3 or more)", held-held0, usable-usable0)
	}
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("hdr").SetAttribute("style", "position:fixed;top:0;left:0;width:200px;height:30px;background:rgb(0,0,255);animation:none")
	})
	waitCommit(t, tp) // (the frame scheduled after the gap)
}
