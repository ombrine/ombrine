package engine

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/platform"
)

// TestImageScrollOpacityHiddenGallery reproduces scrolling a grid of cards
// whose galleries stack many opacity:0 slides behind one active slide
// (the pattern used on property listing grids). The hidden slides must not
// starve the image budget and leave visible active slides blank when
// scrolling down and back up, and activating a hidden slide later must
// decode and display it.
func TestImageScrollOpacityHiddenGallery(t *testing.T) {
	const (
		cards         = 24
		slidesPerCard = 10
		oneImg        = budgetImgSide * budgetImgSide * 4
		// Budget holds 28 decoded images (ample for all 24 active slides,
		// far below all 240 slides combined).
		budget = 28*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{}
	activeColors := make([]color.NRGBA, cards)
	slide1Colors := make([]color.NRGBA, cards)
	var html strings.Builder
	html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:14px;padding:14px}
.card{display:flex;flex-direction:column;height:240px;background:#fff;overflow:hidden}
.gallery{position:relative;width:100%;height:150px;overflow:hidden;background:#f0f0f0}
.slide{position:absolute;inset:0;width:100%;height:100%;object-fit:cover;opacity:0}
.slide.active{opacity:1}
</style><div class=grid>`)
	for c := 0; c < cards; c++ {
		// Distinct non-grey colors for each card's active slide and slide 1.
		ac := color.NRGBA{uint8(40 + (c*37)%180), uint8(30 + (c*73)%180), uint8(20 + (c*113)%180), 255}
		activeColors[c] = ac
		s1c := color.NRGBA{uint8(200 - (c*19)%140), uint8(210 - (c*41)%140), uint8(40 + (c*59)%160), 255}
		slide1Colors[c] = s1c
		fmt.Fprintf(&html, `<div class=card id=c%d><div class=gallery>`, c)
		for s := 0; s < slidesPerCard; s++ {
			path := fmt.Sprintf("/i/c%d_s%d.png", c, s)
			col := color.NRGBA{uint8((c*13 + s*29) % 200), uint8((c*31 + s*17) % 200), uint8((c*7 + s*53) % 200), 255}
			if s == 0 {
				col = ac
			} else if s == 1 {
				col = s1c
			}
			files[path] = solidPNG(t, budgetImgSide, budgetImgSide, col)
			cls := "slide"
			loading := "lazy"
			if s == 0 {
				cls = "slide active"
				loading = "eager"
			}
			fmt.Fprintf(&html, `<img id=img_%d_%d class="%s" src="%s" loading="%s">`, c, s, cls, path, loading)
		}
		html.WriteString(`</div></div>`)
	}
	html.WriteString(`</div>`)

	u := imgServer(t, html.String(), files)
	tp := newTestPage(t, true)
	tp.load(u + "/p")

	// Check every card whose gallery center is currently inside the viewport.
	checkVisible := func(when string) {
		t.Helper()
		tp.idle()
		tp.waitFor(when+" decodes settled", func(d *Doc) bool {
			for _, e := range d.ds.images {
				if e.decoding {
					return false
				}
			}
			return !d.ds.p.dirty && !d.ds.p.scrolled
		})
		type probe struct {
			card int
			x, y int
			want color.RGBA
		}
		var probes []probe
		tp.do(func(d *Doc) {
			ds := d.ds
			tr := ds.layoutTree()
			vp := ds.viewport()
			for c := 0; c < cards; c++ {
				img := ds.doc.GetElementByID(fmt.Sprintf("img_%d_0", c))
				r, ok := tr.BorderBox(img)
				if !ok {
					continue
				}
				cx := (r.Min.X+r.Max.X)/2 - ds.scrollX
				cy := (r.Min.Y+r.Max.Y)/2 - ds.scrollY
				if cx >= 5 && cx < vp.W-5 && cy >= 5 && cy < vp.H-5 {
					probes = append(probes, probe{c, int(cx), int(cy), rgbaOf(activeColors[c])})
				}
			}
		})
		if len(probes) == 0 {
			t.Fatalf("%s: found no visible cards", when)
		}
		var frame *image.RGBA
		tp.ReadFrame(func(img *image.RGBA, _ image.Rectangle) {
			if img != nil {
				frame = image.NewRGBA(img.Rect)
				copy(frame.Pix, img.Pix)
			}
		})
		if frame == nil {
			t.Fatalf("%s: no presented frame", when)
		}
		for _, pr := range probes {
			if got := frame.RGBAAt(pr.x, pr.y); got != pr.want {
				t.Errorf("%s: card %d at (%d,%d) got %v, want %v", when, pr.card, pr.x, pr.y, got, pr.want)
			}
		}
	}

	// Scroll down through the whole grid, then back up to the top.
	stops := []float64{0, 400, 800, 1200, 1500, 1000, 500, 0}
	for i, y := range stops {
		scrollDoc(tp, y)
		checkVisible(fmt.Sprintf("stop %d (y=%.0f)", i, y))
	}

	// Also exercise real wheel scrolling through the compositor down and back up.
	for step := 0; step < 5; step++ {
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 300})
		checkVisible(fmt.Sprintf("wheel down %d", step))
	}
	for step := 0; step < 5; step++ {
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: -300})
		checkVisible(fmt.Sprintf("wheel up %d", step))
	}

	// Verify budget was never exceeded.
	tp.do(func(d *Doc) {
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg > budget || pg < 0 {
			t.Errorf("page image bytes %d exceeds budget %d", pg, budget)
		}
	})

	// Activating a previously opacity:0 slide on card 0 must decode and show it.
	scrollDoc(tp, 0)
	tp.do(func(d *Doc) {
		doc := d.Document()
		doc.GetElementByID("img_0_0").SetAttribute("class", "slide")
		doc.GetElementByID("img_0_1").SetAttribute("class", "slide active")
	})
	var cx, cy int
	tp.do(func(d *Doc) {
		r, _ := d.Layout().BorderBox(d.Document().GetElementByID("img_0_1"))
		cx = int((r.Min.X+r.Max.X)/2 - d.ds.scrollX)
		cy = int((r.Min.Y+r.Max.Y)/2 - d.ds.scrollY)
	})
	tp.waitPixel("activated slide 1", cx, cy, rgbaOf(slide1Colors[0]))
}

// TestImageScrollAsyncRedecodeTiled exercises the same gallery scroll
// with every re-decode forced onto worker goroutines (syncDecodeMax = 0),
// matching large JPEG photos whose decode estimate exceeds syncDecodeMax.
func TestImageScrollAsyncRedecodeTiled(t *testing.T) {
	setBudget(t, syncDecodeMax, 0)
	TestImageScrollOpacityHiddenGallery(t)
}

// TestImageScrollVisibilityAndAncestorOpacity checks that visibility:hidden
// images and images under an opacity:0 ancestor do not starve visible images
// of budget, while display:contents ancestors with opacity:0 do not hide
// their children.
func TestImageScrollVisibilityAndAncestorOpacity(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		// Fits only 3 decoded images (the 3 visible ones), not the 10 hidden ones.
		budget = 3*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{}
	var html strings.Builder
	html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
.vis-hid{visibility:hidden;position:absolute;top:0;left:0;width:100px;height:100px}
.anc-zero{opacity:0;position:absolute;top:0;left:0}
.anc-zero img{width:100px;height:100px}
.contents-zero{display:contents;opacity:0}
.vh-parent{visibility:hidden}
.vh-child{visibility:visible;display:block;width:100px;height:100px}
.op-filter{opacity:0;filter:blur(1px);display:block;width:100px;height:100px}
.shown{display:block;width:100px;height:100px}
</style>`)
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("/i/vh%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[(i+4)%len(budgetColors)])
		fmt.Fprintf(&html, `<img class=vis-hid src="%s">`, p)
	}
	html.WriteString(`<div class=anc-zero>`)
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("/i/az%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[(i+6)%len(budgetColors)])
		fmt.Fprintf(&html, `<img src="%s">`, p)
	}
	html.WriteString(`</div>`)
	files["/i/v0.png"] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[0])
	files["/i/v1.png"] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[1])
	files["/i/v2.png"] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[2])
	files["/i/vf.png"] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[3])
	html.WriteString(`<img id=v0 class=shown src="/i/v0.png">`)
	html.WriteString(`<div class=contents-zero><img id=v1 class=shown src="/i/v1.png"></div>`)
	html.WriteString(`<div class=vh-parent><img id=v2 class=vh-child src="/i/v2.png"></div>`)
	html.WriteString(`<img id=vf class=op-filter src="/i/vf.png">`)

	u := imgServer(t, html.String(), files)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.waitPixel("visible v0", 50, 50, rgbaOf(budgetColors[0]))
	tp.waitPixel("visible v1 under display:contents opacity:0", 50, 150, rgbaOf(budgetColors[1]))
	tp.waitPixel("visible v2 under visibility:hidden parent", 50, 250, rgbaOf(budgetColors[2]))
	tp.do(func(d *Doc) {
		vf := d.Document().GetElementByID("vf")
		r, ok := d.Layout().BorderBox(vf)
		if !ok || !d.ds.imgPaintable(vf, r) {
			t.Errorf("opacity:0 with filter must remain paintable (ok=%v)", ok)
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg > budget {
			t.Errorf("page image bytes %d exceeds budget %d", pg, budget)
		}
	})
}

// TestImageScrollBudgetJumpUnpinsOffscreen checks that a single paint pass
// after jumping from one viewport of images to another whose combined
// decoded size exceeds the budget (while each viewport alone fits) evicts
// the now-offscreen tick-1 images instead of leaving newly visible images
// blank.
func TestImageScrollBudgetJumpUnpinsOffscreen(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		// Holds 6 images: each viewport has 4 (fits), both together have 8 (exceeds).
		budget = 6*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{}
	var html strings.Builder
	html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
.row{display:flex;gap:10px;padding:10px}
img{width:150px;height:150px;display:block;background:#f0f0f0}
.spacer{height:3000px}
</style><div class=row>`)
	for i := 0; i < 4; i++ {
		p := fmt.Sprintf("/i/top%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[i])
		fmt.Fprintf(&html, `<img id=t%d src="%s">`, i, p)
	}
	html.WriteString(`</div><div class=spacer></div><div class=row>`)
	for i := 0; i < 4; i++ {
		p := fmt.Sprintf("/i/bot%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[4+i])
		fmt.Fprintf(&html, `<img id=b%d src="%s">`, i, p)
	}
	html.WriteString(`</div>`)

	u := imgServer(t, html.String(), files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	// Render a single direct paint at top, jump straight to bottom, and render
	// a single direct paint (tick advances by 1): all 4 bottom images must paint.
	checkSinglePaint := func(when string, scrollY float64, prefix string, colorBase int) {
		t.Helper()
		tp.do(func(d *Doc) {
			ds := d.ds
			ds.scrollTo(0, scrollY)
			tr := ds.layoutTree()
			f := ds.p.paintFrame(ds, tr)
			for i := 0; i < 4; i++ {
				r, ok := tr.BorderBox(ds.doc.GetElementByID(fmt.Sprintf("%s%d", prefix, i)))
				if !ok {
					t.Fatalf("%s: missing box %s%d", when, prefix, i)
				}
				x, y := int((r.Min.X+r.Max.X)/2-ds.scrollX), int((r.Min.Y+r.Max.Y)/2-ds.scrollY)
				want := rgbaOf(budgetColors[colorBase+i])
				if got := f.RGBAAt(x, y); got != want {
					t.Errorf("%s: %s%d at (%d,%d) got %v, want %v", when, prefix, i, x, y, got, want)
				}
			}
			if pg, _, _ := ds.p.imageBudgetStats(); pg > budget {
				t.Errorf("%s: page image bytes %d exceeds budget %d", when, pg, budget)
			}
		})
	}

	checkSinglePaint("top", 0, "t", 0)
	checkSinglePaint("jump to bottom", 3000, "b", 4)
	checkSinglePaint("jump back to top", 0, "t", 0)
}

// TestImageRedecodeDirectPaintAndFixedLayer checks that finishing an async
// re-decode invalidates both the direct-paint damage cache (damage.go) and
// the tiled viewport-layer cache (position:fixed images).
func TestImageRedecodeDirectPaintAndFixedLayer(t *testing.T) {
	t.Run("direct-damage", func(t *testing.T) {
		setBudget(t, syncDecodeMax, 0)
		oldDirect := forceDirectPaint.Swap(true)
		t.Cleanup(func() { forceDirectPaint.Store(oldDirect) })

		c := budgetColors[2]
		u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block;width:200px;height:200px}</style><img id=a src="/i/a.png">`,
			map[string][]byte{"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, c)})
		tp := newTestPage(t, false)
		tp.load(u + "/p")
		tp.waitFor("initial direct frame", func(d *Doc) bool {
			return d.ds.p.frame != nil && d.ds.p.frame.RGBAAt(50, 50) == rgbaOf(c)
		})
		// Evict the image and render one frame (which records p.direct with
		// the placeholder and queues an async worker re-decode).
		tp.do(func(d *Doc) {
			e := entryOf(d, "a")
			e.lastUse = 0
			d.ds.evictImage(e)
			d.ds.p.direct.valid = false
			d.ds.p.dirty = true
			d.ds.p.renderStep()
		})
		// Once the async re-decode completes, p.frame must repaint the image
		// instead of keeping the stale direct-damage buffer.
		tp.waitFor("direct frame repainted after async redecode", func(d *Doc) bool {
			return d.ds.p.frame != nil && d.ds.p.frame.RGBAAt(50, 50) == rgbaOf(c)
		})
	})

	t.Run("fixed-viewport-layer", func(t *testing.T) {
		setBudget(t, syncDecodeMax, 0)
		c := budgetColors[3]
		u := imgServer(t, `<!doctype html><style>
body{margin:0}
#hdr{position:fixed;top:0;left:0;width:200px;height:200px}
#hdr img{display:block;width:200px;height:200px}
.tall{height:2400px}
</style><div id=hdr><img id=a src="/i/a.png"></div><div class=tall></div>`,
			map[string][]byte{"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, c)})
		tp := newTestPage(t, false)
		tp.load(u + "/p")
		tp.waitFor("initial fixed header frame", func(d *Doc) bool {
			return d.ds.p.frame != nil && d.ds.p.frame.RGBAAt(50, 50) == rgbaOf(c)
		})
		// Evict the fixed header image and render a tiled frame so vpc/vlLast
		// capture the placeholder while the worker re-decodes.
		tp.do(func(d *Doc) {
			e := entryOf(d, "a")
			e.lastUse = 0
			d.ds.evictImage(e)
			d.ds.p.vpc.invalidate()
			d.ds.p.vlLast.valid = false
			d.ds.p.dirty = true
			d.ds.p.renderStep()
		})
		tp.waitFor("fixed header repainted after async redecode", func(d *Doc) bool {
			return d.ds.p.frame != nil && d.ds.p.frame.RGBAAt(50, 50) == rgbaOf(c) &&
				!d.ds.p.dirty && !d.ds.p.scrolled && !entryOf(d, "a").evicted
		})
		// Scrolling exercises the cached viewport-layer bitmap (p.vlLast): if
		// imageRedecoded failed to invalidate p.vpc/p.vlLast, scrollOnly would
		// composite the stale blank placeholder over the fixed header again.
		tp.do(func(d *Doc) {
			d.ds.scrollTo(0, 300)
			d.ds.p.scrolled = true
			d.ds.p.renderStep()
			if got := d.ds.p.frame.RGBAAt(50, 50); got != rgbaOf(c) {
				t.Errorf("after scroll following async redecode: fixed header pixel = %v, want %v", got, rgbaOf(c))
			}
		})
	})
}

// TestImagePartialPaintPreservesVisibleImages checks that sub-viewport
// partial paints (damage.go paintDevRects, render.go paintRegion,
// companim.go captureCompAnimUnder) neither set markedTick for the whole
// viewport nor advance tick past visible images elsewhere on screen.
func TestImagePartialPaintPreservesVisibleImages(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		budget = 3*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{
		"/i/ev.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[0]),
		"/i/b0.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[1]),
		"/i/b1.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[2]),
		"/i/b2.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[3]),
	}
	// Viewport is 800x600 (m = 300). ev sits at y=0..40; b0..b2 sit at
	// y=450..550, strictly below 40+300=340 so a partial paint of y=0..40
	// does not cover them.
	html := `<!doctype html><style>
body{margin:0;background:#fff}
#ev{position:absolute;top:0;left:0;width:40px;height:40px;opacity:0}
.bot{position:absolute;top:450px;width:100px;height:100px}
#b0{left:0}#b1{left:120px}#b2{left:240px}
@keyframes spin{100%{transform:rotate(360deg)}}
#spin{position:absolute;top:0;left:60px;width:30px;height:30px;background:#090;animation:spin 2s linear infinite}
</style>
<img id=ev src="/i/ev.png">
<div id=spin></div>
<img id=b0 class=bot src="/i/b0.png">
<img id=b1 class=bot src="/i/b1.png">
<img id=b2 class=bot src="/i/b2.png">`

	u := imgServer(t, html, files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	tp.do(func(d *Doc) {
		ds := d.ds
		tr := ds.layoutTree()
		// Ensure b0..b2 hold pixels and ev is evicted before the full paint.
		ev := entryOf(d, "ev")
		ds.evictImage(ev)
		ds.p.paintFrame(ds, tr)
		for _, id := range []string{"b0", "b1", "b2"} {
			if entryOf(d, id).evicted {
				t.Fatalf("after full paint: %s unexpectedly evicted", id)
			}
		}
		tickBefore := ds.p.mem.tick

		// Reveal ev at y=0..40 and run multiple sub-viewport partial paints
		// covering only y=0..40 (as paintDevRects / paintRegion /
		// captureCompAnimUnder do).
		ds.doc.GetElementByID("ev").SetAttribute("style", "opacity:1")
		tr = ds.layoutTree()
		for pass := 0; pass < 3; pass++ {
			ds.prepareImages(geom.RectXYWH(0, 0, 100, 40))
		}
		if ds.p.mem.tick != tickBefore {
			t.Errorf("sub-viewport partial paint advanced tick from %d to %d", tickBefore, ds.p.mem.tick)
		}
		for _, id := range []string{"b0", "b1", "b2"} {
			if entryOf(d, id).evicted {
				t.Errorf("sub-viewport partial paint evicted visible bottom image %s", id)
			}
		}

		// Also exercise captureCompAnimUnder on the small spinner at y=0..30.
		ds.p.captureCompAnimUnder(ds, tr, image.Rect(50, 0, 100, 40), nil)
		for _, id := range []string{"b0", "b1", "b2"} {
			if entryOf(d, id).evicted {
				t.Errorf("captureCompAnimUnder evicted visible bottom image %s", id)
			}
		}
		if pg, _, _ := ds.p.imageBudgetStats(); pg > budget {
			t.Errorf("page image bytes %d exceeds budget %d", pg, budget)
		}
	})
}

// TestImageLightModeMarginDoesNotEvictVisible checks that when prepareImages
// enters light mode (imgBytes <= budget/2) with wantBytes == 0 and evicted
// images in the half-viewport margin whose total crosses the budget, the
// margin decodes do not evict currently visible images right before paint.
func TestImageLightModeMarginDoesNotEvictVisible(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		// 4 visible images = 40% of budget (<= 50% -> light mode).
		// 8 evicted margin images (8*oneImg) cross the 10*oneImg budget.
		budget = 10*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{}
	var html strings.Builder
	html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
.vis{position:absolute;top:0;width:100px;height:100px}
.mar{position:absolute;top:650px;width:80px;height:80px}
</style>`)
	for i := 0; i < 4; i++ {
		p := fmt.Sprintf("/i/v%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[i])
		fmt.Fprintf(&html, `<img id=v%d class=vis style="left:%dpx" src="%s">`, i, i*120, p)
	}
	for i := 0; i < 8; i++ {
		p := fmt.Sprintf("/i/m%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[4+i])
		fmt.Fprintf(&html, `<img id=m%d class=mar style="left:%dpx" src="%s">`, i, i*90, p)
	}

	u := imgServer(t, html.String(), files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	tp.do(func(d *Doc) {
		ds := d.ds
		tr := ds.layoutTree()
		// Start from a light-mode state: v0..v3 decoded with stale lastUse=0,
		// m0..m7 evicted in the half-viewport margin (y=650..730 in 800x600).
		for i := 0; i < 8; i++ {
			e := entryOf(d, fmt.Sprintf("m%d", i))
			e.lastUse = 0
			ds.evictImage(e)
		}
		for i := 0; i < 4; i++ {
			e := entryOf(d, fmt.Sprintf("v%d", i))
			if e.evicted {
				if !ds.redecode(e, false, true) {
					t.Fatalf("setup: could not decode v%d", i)
				}
			}
			e.lastUse = 0
		}
		ds.p.mem.markedTick = 0
		if pg, _, _ := ds.p.imageBudgetStats(); pg > budget/2 {
			t.Fatalf("setup: expected light mode (imgBytes=%d <= %d)", pg, budget/2)
		}

		f := ds.p.paintFrame(ds, tr)
		for i := 0; i < 4; i++ {
			id := fmt.Sprintf("v%d", i)
			if entryOf(d, id).evicted {
				t.Errorf("light-mode margin decode evicted visible image %s", id)
			}
			if got := f.RGBAAt(i*120+50, 50); got != rgbaOf(budgetColors[i]) {
				t.Errorf("visible %s painted %v, want %v", id, got, rgbaOf(budgetColors[i]))
			}
		}
		if pg, _, _ := ds.p.imageBudgetStats(); pg > budget {
			t.Errorf("page image bytes %d exceeds budget %d", pg, budget)
		}
	})
}

// TestImagePrepareSubtreeImagesCompAnim checks prepareSubtreeImages for
// compositor animation sprites:
//   - opacity:0 images inside an animated container are skipped (neither
//     blocking capture nor evicting visible images),
//   - Shadow DOM <img> elements are descended into via the flat tree,
//   - wide hostile DOMs (>4096 children) are bounded and return false rather
//     than capturing potentially blank sprites.
func TestImagePrepareSubtreeImagesCompAnim(t *testing.T) {
	t.Run("opacity-zero-skipped", func(t *testing.T) {
		const (
			oneImg = budgetImgSide * budgetImgSide * 4
			budget = 3*oneImg + 1000
		)
		setBudget(t, &pageImageBudget, budget)
		setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

		files := map[string][]byte{
			"/i/vis.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[0]),
			"/i/b0.png":  solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[1]),
			"/i/b1.png":  solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[2]),
		}
		var html strings.Builder
		html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
#anim{position:relative;width:100px;height:100px}
.slide{position:absolute;inset:0;width:100px;height:100px;opacity:0}
.slide.active{opacity:1}
.bot{position:absolute;top:450px;width:100px;height:100px}
#b0{left:0}#b1{left:120px}
</style><div id=anim><img id=vis class="slide active" src="/i/vis.png">`)
		for i := 0; i < 6; i++ {
			p := fmt.Sprintf("/i/hid%d.png", i)
			files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[3+i])
			fmt.Fprintf(&html, `<img id=hid%d class=slide src="%s">`, i, p)
		}
		html.WriteString(`</div><img id=b0 class=bot src="/i/b0.png"><img id=b1 class=bot src="/i/b1.png">`)

		u := imgServer(t, html.String(), files)
		tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
		tp.load(u + "/p")

		tp.do(func(d *Doc) {
			ds := d.ds
			tr := ds.layoutTree()
			for i := 0; i < 6; i++ {
				e := entryOf(d, fmt.Sprintf("hid%d", i))
				e.lastUse = 0
				ds.evictImage(e)
			}
			ds.p.paintFrame(ds, tr)
			animNode := ds.doc.GetElementByID("anim")
			if !ds.prepareSubtreeImages(animNode) {
				t.Errorf("prepareSubtreeImages returned false due to opacity:0 slides")
			}
			for _, id := range []string{"vis", "b0", "b1"} {
				if entryOf(d, id).evicted {
					t.Errorf("prepareSubtreeImages evicted visible image %s", id)
				}
			}
			for i := 0; i < 6; i++ {
				e := entryOf(d, fmt.Sprintf("hid%d", i))
				if !e.evicted {
					t.Errorf("opacity:0 hid%d was decoded by prepareSubtreeImages", i)
				}
				if e.lastUse != 0 {
					t.Errorf("opacity:0 hid%d was pinned (lastUse=%d)", i, e.lastUse)
				}
			}
		})
	})

	t.Run("shadow-dom", func(t *testing.T) {
		setBudget(t, syncDecodeMax, 0)
		u := imgServer(t, `<!doctype html><style>body{margin:0}</style><div id=host></div>`,
			map[string][]byte{"/i/s.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[4])})
		tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
		tp.load(u + "/p")

		var shadowImg *dom.Node
		tp.do(func(d *Doc) {
			host := d.Document().GetElementByID("host")
			sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
			if err != nil {
				t.Fatalf("AttachShadow: %v", err)
			}
			shadowImg = d.Document().CreateElement("img")
			shadowImg.SetAttribute("src", "/i/s.png")
			shadowImg.SetAttribute("style", "display:block;width:100px;height:100px")
			sr.AppendChild(shadowImg)
		})
		tp.waitFor("shadow img loaded", func(d *Doc) bool {
			u, ok := d.ds.imgNodes[shadowImg]
			if !ok {
				return false
			}
			e := d.ds.images[u]
			return e != nil && e.state == imgOK
		})
		tp.do(func(d *Doc) {
			ds := d.ds
			ds.layoutTree()
			e := ds.images[ds.imgNodes[shadowImg]]
			e.lastUse = 0
			ds.evictImage(e)
			host := ds.doc.GetElementByID("host")
			if ds.prepareSubtreeImages(host) {
				t.Errorf("prepareSubtreeImages returned true while shadow <img> was still evicted")
			}
			if !e.decoding {
				t.Errorf("prepareSubtreeImages did not queue async redecode for shadow <img>")
			}
		})
		tp.waitFor("shadow img redecoded", func(d *Doc) bool {
			e := d.ds.images[d.ds.imgNodes[shadowImg]]
			return !e.evicted && !e.decoding
		})
		tp.do(func(d *Doc) {
			if !d.ds.prepareSubtreeImages(d.Document().GetElementByID("host")) {
				t.Errorf("prepareSubtreeImages returned false after shadow <img> decoded")
			}
		})
	})

	t.Run("wide-dom-bounded", func(t *testing.T) {
		setBudget(t, syncDecodeMax, 0)
		u := imgServer(t, `<!doctype html><style>body{margin:0}</style><div id=wide></div>`,
			map[string][]byte{"/i/w.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[5])})
		tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
		tp.load(u + "/p")

		var firstImg *dom.Node
		tp.do(func(d *Doc) {
			wide := d.Document().GetElementByID("wide")
			// Place the <img> first so on a LIFO DFS stack it sits behind all
			// 5000 later siblings and is skipped if a walk truncates at 4096.
			firstImg = d.Document().CreateElement("img")
			firstImg.SetAttribute("src", "/i/w.png")
			firstImg.SetAttribute("style", "display:block;width:50px;height:50px")
			wide.AppendChild(firstImg)
			for i := 0; i < 5000; i++ {
				wide.AppendChild(d.Document().CreateElement("span"))
			}
		})
		tp.waitFor("wide img loaded", func(d *Doc) bool {
			u, ok := d.ds.imgNodes[firstImg]
			if !ok {
				return false
			}
			e := d.ds.images[u]
			return e != nil && e.state == imgOK
		})
		tp.do(func(d *Doc) {
			ds := d.ds
			ds.layoutTree()
			e := ds.images[ds.imgNodes[firstImg]]
			e.lastUse = 0
			ds.evictImage(e)
			if ds.prepareSubtreeImages(ds.doc.GetElementByID("wide")) {
				t.Errorf("prepareSubtreeImages returned true on truncated >4096-node subtree")
			}
		})
	})
}

// TestImageModalDialogUnderOpacityZero checks that an <img> inside a top-layer
// modal <dialog> nested under an opacity:0 ancestor is treated as paintable
// (decoded, painted, and kept during quiet-time trimming), while a modal
// dialog that itself has opacity:0 remains non-paintable.
func TestImageModalDialogUnderOpacityZero(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		budget = 2*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{
		"/i/modal.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[1]),
		"/i/mzero.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[2]),
	}
	html := `<!doctype html><style>
body{margin:0;background:#fff}
.hide{opacity:0}
dialog{margin:0;padding:0;border:none;left:0;top:0}
img{display:block;width:120px;height:120px}
</style>
<div class=hide>
  <dialog id=dlg><img id=m src="/i/modal.png"></dialog>
  <dialog id=dlg0 style="opacity:0"><img id=m0 src="/i/mzero.png"></dialog>
</div>`

	u := imgServer(t, html, files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	tp.do(func(d *Doc) {
		ds := d.ds
		dlg0 := ds.doc.GetElementByID("dlg0")
		dlg0.SetAttribute("open", "")
		dlg0.SetModal(true)
		tr := ds.layoutTree()
		m0Node := ds.doc.GetElementByID("m0")
		if r0, ok0 := tr.BorderBox(m0Node); ok0 && ds.imgPaintable(m0Node, r0) {
			t.Errorf("<img> inside opacity:0 modal dialog should not be paintable")
		}
		dlg0.SetModal(false)
		dlg0.RemoveAttribute("open")

		dlg := ds.doc.GetElementByID("dlg")
		dlg.SetAttribute("open", "")
		dlg.SetModal(true)
		tr = ds.layoutTree()
		mNode := ds.doc.GetElementByID("m")
		r, ok := tr.BorderBox(mNode)
		if !ok || !ds.imgPaintable(mNode, r) {
			t.Fatalf("modal dialog <img> under opacity:0 ancestor should be paintable (ok=%v)", ok)
		}

		// Evict the modal image and paint a frame: it must re-decode and paint.
		me := entryOf(d, "m")
		me.lastUse = 0
		ds.evictImage(me)
		f := ds.p.paintFrame(ds, tr)
		if me.evicted {
			t.Errorf("evicted modal dialog <img> was not re-decoded by prepareImages")
		}
		cx, cy := int((r.Min.X+r.Max.X)/2), int((r.Min.Y+r.Max.Y)/2)
		if got := f.RGBAAt(cx, cy); got != rgbaOf(budgetColors[1]) {
			t.Errorf("modal dialog <img> pixel at (%d,%d) = %v, want %v", cx, cy, got, rgbaOf(budgetColors[1]))
		}

		// Quiet-time trim must not evict the visible modal dialog image.
		ds.evictFarStills(imageFarViewports)
		if me.evicted {
			t.Errorf("evictFarStills evicted visible modal dialog <img>")
		}
	})
}

// TestImageRedecodedBatchesViewportCheck verifies that imageRedecoded skips
// ViewportImagesIn when no viewport cache is valid, batches the viewport
// intersection check to a single O(M) pass for repeated URLs, and still
// invalidates vpc/vlLast when any instance lies in a position:fixed layer.
func TestImageRedecodedBatchesViewportCheck(t *testing.T) {
	t.Run("repeated-url-fast", func(t *testing.T) {
		const nImgs = 2000
		files := map[string][]byte{
			"/i/a.png": solidPNG(t, 16, 16, budgetColors[0]),
		}
		var html strings.Builder
		html.WriteString(`<!doctype html><style>body{margin:0}img{display:inline-block;width:8px;height:8px}</style>`)
		for i := 0; i < nImgs; i++ {
			html.WriteString(`<img src="/i/a.png">`)
		}
		u := imgServer(t, html.String(), files)
		tp := newTestPage(t, false)
		tp.load(u + "/p")

		tp.do(func(d *Doc) {
			ds := d.ds
			ds.layoutTree()
			var e *imgEntry
			for _, ent := range ds.images {
				e = ent
				break
			}
			if e == nil {
				t.Fatal("missing image entry")
			}
			// Without batching, 10 * 2000 * ~2000 display-list scans take
			// hundreds of ms; with a single batched check per call, 10 calls
			// take only a couple of ms.
			t0 := time.Now()
			for i := 0; i < 10; i++ {
				ds.p.vpc.valid = true
				ds.p.vlLast.valid = true
				ds.imageRedecoded(e, true)
			}
			elapsed := time.Since(t0)
			if !ds.p.vpc.valid || !ds.p.vlLast.valid {
				t.Errorf("non-fixed repeated URL unexpectedly invalidated vpc/vlLast")
			}
			limit := 80 * time.Millisecond * raceSlowdown
			if elapsed > limit {
				t.Errorf("10x imageRedecoded over %d repeated <img>s took %v (want <= %v)", nImgs, elapsed, limit)
			}
		})
	})

	t.Run("repeated-url-with-fixed-invalidates", func(t *testing.T) {
		files := map[string][]byte{
			"/i/a.png": solidPNG(t, 16, 16, budgetColors[1]),
		}
		html := `<!doctype html><style>body{margin:0}img{width:20px;height:20px}#fx{position:fixed;top:0;left:0}</style>
<img id=fx src="/i/a.png"><img src="/i/a.png"><img src="/i/a.png">`
		u := imgServer(t, html, files)
		tp := newTestPage(t, false)
		tp.load(u + "/p")
		tp.do(func(d *Doc) {
			ds := d.ds
			ds.layoutTree()
			e := entryOf(d, "fx")
			ds.p.vpc.valid = true
			ds.p.vlLast.valid = true
			ds.imageRedecoded(e, true)
			if ds.p.vpc.valid || ds.p.vlLast.valid {
				t.Errorf("fixed instance of repeated URL failed to invalidate vpc/vlLast")
			}
		})
	})
}

// TestImageFirstPassMarginNoThrash verifies that on the very first paint pass
// (starting from tick == 0), margin images receive a non-zero tick-1 stamp so
// they do not evict each other within the same pass.
func TestImageFirstPassMarginNoThrash(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		budget = 2*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{}
	var html strings.Builder
	html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
img{position:absolute;left:0;width:40px;height:20px}
</style>`)
	// 6 margin images below the 600px viewport, ordered nearest to farthest
	// (all within the half-viewport margin 600..900).
	for i := 0; i < 6; i++ {
		p := fmt.Sprintf("/i/m%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[i])
		fmt.Fprintf(&html, `<img id=m%d style="top:%dpx" src="%s">`, i, 610+i*30, p)
	}

	u := imgServer(t, html.String(), files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	tp.do(func(d *Doc) {
		ds := d.ds
		tr := ds.layoutTree()
		for i := 0; i < 6; i++ {
			e := entryOf(d, fmt.Sprintf("m%d", i))
			e.lastUse = 0
			ds.evictImage(e)
		}
		// Reset to initial pre-first-paint tick == 0.
		ds.p.mem.tick = 0
		ds.p.mem.markedTick = 0
		before := rasterDecodes.Load()
		ds.p.paintFrame(ds, tr)
		decodes := rasterDecodes.Load() - before

		if decodes != 2 {
			t.Errorf("first-pass margin decodes = %d, want 2 (no intra-pass thrash)", decodes)
		}
		if entryOf(d, "m0").evicted || entryOf(d, "m1").evicted {
			t.Errorf("nearest margin images m0/m1 should remain decoded (m0.evicted=%v m1.evicted=%v)",
				entryOf(d, "m0").evicted, entryOf(d, "m1").evicted)
		}
		if pg, _, _ := ds.p.imageBudgetStats(); pg > budget {
			t.Errorf("page image bytes %d exceeds budget %d", pg, budget)
		}
	})
}

// TestImageRedecodeFailCacheAllowPrev checks that redecodeIn caches failures
// for allowPrev == true (failPrev) while still allowing an allowPrev == true
// call to retry after an allowPrev == false failure in the same tick.
func TestImageRedecodeFailCacheAllowPrev(t *testing.T) {
	const (
		oneImg = budgetImgSide * budgetImgSide * 4
		budget = 2*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{
		"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[0]),
		"/i/b.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[1]),
		"/i/c.png": solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[2]),
	}
	html := `<!doctype html><style>body{margin:0}img{display:block;width:100px;height:100px}</style>
<img id=a src="/i/a.png"><img id=b src="/i/b.png"><img id=c src="/i/c.png">`
	u := imgServer(t, html, files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	tp.do(func(d *Doc) {
		ds := d.ds
		a, b, c := entryOf(d, "a"), entryOf(d, "b"), entryOf(d, "c")
		ds.evictImage(c)
		if a.evicted {
			ds.redecode(a, false, true)
		}
		if b.evicted {
			ds.redecode(b, false, true)
		}
		ds.p.mem.tick = 10
		ds.p.mem.markedTick = 10
		a.lastUse = 10
		b.lastUse = 9 // tick-1: evictable only with allowPrev == true

		// First attempt with allowPrev == false fails (b is pinned for !allowPrev).
		if ds.redecodeIn(c, false, true, true, false, true) {
			t.Fatalf("allowPrev=false unexpectedly evicted tick-1 entry")
		}
		if !c.failed {
			t.Fatalf("expected c.failed=true after failed redecodeIn")
		}
		// Upgrading to allowPrev == true in the same tick must retry and succeed.
		if !ds.redecodeIn(c, false, true, true, true, true) {
			t.Fatalf("allowPrev=true did not retry after allowPrev=false failure")
		}
		if !b.evicted || c.evicted {
			t.Fatalf("expected b evicted and c decoded (b=%v c=%v)", b.evicted, c.evicted)
		}

		// Now both a and c are pinned at tick=10; b failing with allowPrev=true
		// must record the allowPrev failure so a repeated allowPrev=true call in
		// the same (relGen, tick) hits the retry gate without re-scanning.
		a.lastUse = 10
		c.lastUse = 10
		if ds.redecodeIn(b, false, true, true, true, true) {
			t.Fatalf("b unexpectedly decoded while budget full of tick=10 images")
		}
		if !b.failed {
			t.Fatalf("expected b.failed=true after failed allowPrev=true redecodeIn")
		}
		// Unpin a without advancing tick or relGen: the per-pass failure cache
		// must short-circuit before calling makeImageRoomIn again.
		a.lastUse = 0
		if ds.redecodeIn(b, false, true, true, true, true) {
			t.Errorf("repeated allowPrev=true call in same (relGen, tick) bypassed failure cache")
		}
		if a.evicted {
			t.Errorf("repeated allowPrev=true call ran makeImageRoomIn and evicted a")
		}
	})
}

// TestImageScrollActiveExceedsBudgetBoundedDecodes exercises scrolling a long
// gallery where even the active visible slides combined exceed the image
// budget (while each single viewport fits), verifying zero blank cards and
// bounded total decodes (no thrashing).
func TestImageScrollActiveExceedsBudgetBoundedDecodes(t *testing.T) {
	const (
		cards         = 24
		slidesPerCard = 5
		oneImg        = budgetImgSide * budgetImgSide * 4
		// Holds 10 images: fits one viewport (~6 cards) + margin, far below
		// 24 active slides and 120 total slides.
		budget = 10*oneImg + 1000
	)
	setBudget(t, &pageImageBudget, budget)
	setBudget(t, syncDecodeMax, syncDecodeMax.Load()*int64(raceSlowdown))

	files := map[string][]byte{}
	activeColors := make([]color.NRGBA, cards)
	var html strings.Builder
	html.WriteString(`<!doctype html><style>
body{margin:0;background:#fff}
.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:14px;padding:14px}
.card{height:240px;background:#fff;overflow:hidden}
.gallery{position:relative;width:100%;height:150px;overflow:hidden;background:#f0f0f0}
.slide{position:absolute;inset:0;width:100%;height:100%;opacity:0}
.slide.active{opacity:1}
</style><div class=grid>`)
	for c := 0; c < cards; c++ {
		ac := color.NRGBA{uint8(40 + (c*37)%180), uint8(30 + (c*73)%180), uint8(20 + (c*113)%180), 255}
		activeColors[c] = ac
		fmt.Fprintf(&html, `<div class=card><div class=gallery>`)
		for s := 0; s < slidesPerCard; s++ {
			path := fmt.Sprintf("/i/t%d_%d.png", c, s)
			col := color.NRGBA{uint8((c*17 + s*41) % 200), uint8((c*29 + s*13) % 200), 100, 255}
			cls := "slide"
			if s == 0 {
				col = ac
				cls = "slide active"
			}
			files[path] = solidPNG(t, budgetImgSide, budgetImgSide, col)
			fmt.Fprintf(&html, `<img id=timg_%d_%d class="%s" src="%s">`, c, s, cls, path)
		}
		html.WriteString(`</div></div>`)
	}
	html.WriteString(`</div>`)

	u := imgServer(t, html.String(), files)
	tp := newTestPage(t, false, func(c *Config) { c.NoTileCache = true })
	tp.load(u + "/p")

	beforeDecodes := rasterDecodes.Load()
	stops := []float64{0, 500, 1000, 1500, 1000, 500, 0}
	for si, y := range stops {
		tp.do(func(d *Doc) {
			ds := d.ds
			ds.scrollTo(0, y)
			tr := ds.layoutTree()
			f := ds.p.paintFrame(ds, tr)
			vp := ds.viewport()
			checked := 0
			for c := 0; c < cards; c++ {
				img := ds.doc.GetElementByID(fmt.Sprintf("timg_%d_0", c))
				r, ok := tr.BorderBox(img)
				if !ok {
					continue
				}
				cx := (r.Min.X+r.Max.X)/2 - ds.scrollX
				cy := (r.Min.Y+r.Max.Y)/2 - ds.scrollY
				if cx >= 5 && cx < vp.W-5 && cy >= 5 && cy < vp.H-5 {
					checked++
					if got := f.RGBAAt(int(cx), int(cy)); got != rgbaOf(activeColors[c]) {
						t.Errorf("stop %d (y=%.0f): card %d got %v, want %v", si, y, c, got, rgbaOf(activeColors[c]))
					}
				}
			}
			if checked == 0 {
				t.Fatalf("stop %d (y=%.0f): no visible cards", si, y)
			}
			if pg, _, _ := ds.p.imageBudgetStats(); pg > budget || pg < 0 {
				t.Errorf("stop %d: page image bytes %d exceeds budget %d", si, pg, budget)
			}
		})
	}
	if decodes := rasterDecodes.Load() - beforeDecodes; decodes > 80 {
		t.Errorf("scroll down+up across 24 active cards performed %d decodes (want <= 80, no thrashing)", decodes)
	}
}

// TestImageFarTrimEvictsOpacityZero verifies that quiet-time trimming
// (imagetrim.go) discards decoded bitmaps of opacity:0 images even when
// their box lies inside the viewport, while keeping visible images and
// display:none images intact.
func TestImageFarTrimEvictsOpacityZero(t *testing.T) {
	setImageFarQuiet(t, 100*time.Millisecond)
	files := map[string][]byte{
		"/i/vis.png":  solidPNG(t, 200, 200, budgetColors[0]),
		"/i/op0.png":  solidPNG(t, 200, 200, budgetColors[1]),
		"/i/none.png": solidPNG(t, 200, 200, budgetColors[2]),
	}
	u := imgServer(t, `<!doctype html><style>body{margin:0}</style>
<img id=vis src="/i/vis.png" style="display:block">
<img id=op0 src="/i/op0.png" style="display:block;opacity:0">
<img id=none src="/i/none.png" style="display:none">`, files)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.pixel(10, 10)
	tp.waitFor("opacity:0 trimmed while visible and display:none kept", func(d *Doc) bool {
		return d.ds.p.mem.far.passes >= 1 && entryOf(d, "op0").evicted
	})
	tp.do(func(d *Doc) {
		if entryOf(d, "vis").evicted {
			t.Errorf("visible image was trimmed")
		}
		if entryOf(d, "none").evicted {
			t.Errorf("display:none image was trimmed")
		}
	})
}
