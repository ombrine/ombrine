package engine

import (
	"fmt"
	"strings"
	"testing"
)

// blitPage has what a scroll blit must repaint besides the exposed rows:
// a fixed header, a viewport-sticky bar, a box with a fixed background,
// a fixed iframe-free badge, plus ordinary content and an element
// scroller.
func blitPage(blur bool) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:14px sans-serif}
#hdr{position:fixed;top:0;left:0;right:0;height:30px;background:rgba(20,40,80,.85);color:#fff}
#badge{position:fixed;right:10px;bottom:10px;width:60px;height:24px;background:#c00;border-radius:6px}
#st{position:sticky;top:30px;background:#eef;border-bottom:1px solid #999}
.fb{height:120px;margin:10px;background:linear-gradient(#fc0,#0cf) fixed;border:2px solid #333}
.bl{filter:blur(3px);background:#9c9;height:40px}
#sc{height:80px;overflow:auto;border:1px solid #333}
</style><div id=hdr>header</div><div id=badge></div>`)
	b.WriteString(tileFiller(3, ""))
	b.WriteString(`<div id=st>sticky bar</div>`)
	for i := 0; i < 10; i++ {
		b.WriteString(tileFiller(2, ""))
		if i%3 == 1 {
			b.WriteString(`<div class=fb>fixed background</div>`)
		}
		if i == 4 {
			b.WriteString(`<div id=sc>` + tileFiller(3, "") + `</div>`)
		}
		if blur && i == 6 {
			b.WriteString(`<div class=bl>blurred</div>`)
		}
	}
	b.WriteString(`<div style="height:600px"></div>`)
	return b.String()
}

// TestScrollBlit scrolls directly painted frames (no tile cache) by
// various deltas, with content changes in between, and compares every
// frame with a full paint.
func TestScrollBlit(t *testing.T) {
	s := newServer(t, map[string]string{"/b": blitPage(false), "/blur": blitPage(true)})
	for _, sb := range []float64{0, 15} {
		for _, dpr := range []float64{1, 2} {
			for _, pg := range []string{"/b", "/blur"} {
				t.Run(fmt.Sprintf("sb%v@%v%s", sb, dpr, pg), func(t *testing.T) {
					withScrollbarSize(t, sb)
					// (reset after the page is closed: cleanups run last in, first out)
					forceDirectPaint.Store(true)
					t.Cleanup(func() { forceDirectPaint.Store(false) })
					tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
					tp.load(s.URL + pg)
					var st0 tileStats
					tp.do(func(d *Doc) {
						tileStep(t, d, "first", false)
						st0 = d.ds.p.tiles.stats
					})
					ys := []float64{40, 41, 100, 100.5, 101, 300, 290, 10, 0, 160, 700, 720, 900, 650}
					for i, y := range ys {
						if t.Failed() {
							break
						}
						tp.do(func(d *Doc) {
							switch i {
							case 5:
								d.Document().GetElementByID("p1").SetAttribute("style", "color:#c00;background:#ffc")
							case 9:
								d.Document().GetElementByID("hdr").AppendChild(d.Document().CreateTextNode(" changed"))
							case 11:
								d.ds.setElementScroll(d.Document().GetElementByID("sc"), 0, 30)
							}
							d.ds.scrollTo(0, y)
							tileStep(t, d, fmt.Sprintf("scroll %d to %v", i, y), false)
						})
					}
					var st tileStats
					tp.do(func(d *Doc) { st = d.ds.p.tiles.stats })
					t.Logf("direct %d, damaged %d, blits %d", st.direct-st0.direct, st.damaged-st0.damaged, st.blits-st0.blits)
					if pg == "/b" && st.blits-st0.blits < 4 {
						t.Errorf("%d frames shifted, want >= 4", st.blits-st0.blits)
					}
				})
			}
		}
	}
}

// overlayPage has what keeps the layer split from hoisting fixed content
// unless boxes that paint at most a border are modelled (layout
// boxInkParts): a transparent full-viewport fixed container (a portal
// root) and a bordered fixed column, both painted below positioned
// scrolling content; color: a background on the container, which must
// put the content scrolling under it into a layer of its own (layers in
// paint order).
func overlayPage(color bool) string {
	bg := ""
	if color {
		bg = "background:rgba(0,0,0,.2);"
	}
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:14px sans-serif}
#portal{position:fixed;inset:0;pointer-events:none;` + bg + `}
#col{position:fixed;top:0;bottom:0;left:200px;width:400px;border-left:1px solid #ccc;border-right:3px solid #c88;border-radius:0 8px 8px 0}
.it{position:relative;margin:6px 260px 6px 230px;height:50px;background:#def;border:1px solid #9ab}
</style><div id=portal></div><div id=col></div>`)
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, `<div class=it id=i%d>item %d</div>`, i, i)
	}
	return b.String()
}

// TestHoistBorderOnlyFixed checks that frames under fixed boxes that
// paint at most a border come from the tile cache with one scrolling
// layer, under a translucent fixed overlay with layers in paint order,
// and match full paints.
func TestHoistBorderOnlyFixed(t *testing.T) {
	s := newServer(t, map[string]string{"/o": overlayPage(false), "/c": overlayPage(true)})
	for _, pg := range []string{"/o", "/c"} {
		t.Run(pg, func(t *testing.T) {
			tp := newTestPage(t, false, func(c *Config) {})
			tp.load(s.URL + pg)
			var st0 tileStats
			tp.do(func(d *Doc) {
				tileStep(t, d, "first", true)
				st0 = d.ds.p.tiles.stats
			})
			for i, y := range []float64{40, 100, 300, 290, 0, 700, 1200} {
				tp.do(func(d *Doc) {
					if i == 3 {
						d.Document().GetElementByID("i5").SetAttribute("style", "background:#fcc")
					}
					d.ds.scrollTo(0, y)
					tileStep(t, d, fmt.Sprintf("scroll %d to %v", i, y), true)
				})
			}
			var st tileStats
			var ns int
			tp.do(func(d *Doc) { st, ns = d.ds.p.tiles.stats, d.ds.p.tiles.nScroll })
			if want := 1 + b2i(pg == "/c"); ns != want || st.frames-st0.frames < 7 {
				t.Errorf("%d tiled frames, want 7 or more, %d scrolling layers (want %d)", st.frames-st0.frames, ns, want)
			}
		})
	}
}

// TestInertFiltersKeepTiles: blurred and drop-shadowed groups that paint
// nothing visible (hidden, a 0x0 SVG, offscreen) leave frames on the
// tile cache, and the tiled frames match full paints.
func TestInertFiltersKeepTiles(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>body{margin:0;font:14px sans-serif}</style>
<div id=hb style="filter:blur(10px);visibility:hidden;background:#f00;height:80px">hidden</div>
<svg width=0 height=0 style="position:absolute;filter:drop-shadow(0 0 6px #00f)"><rect width=40 height=40 fill=red /></svg>
<div style="position:absolute;left:-5000px;top:300px;width:200px;height:200px;filter:blur(6px);background:#0f0"></div>`)
	b.WriteString(tileFiller(30, ""))
	s := newServer(t, map[string]string{"/i": b.String()})
	tp := newTestPage(t, false, func(c *Config) {})
	tp.load(s.URL + "/i")
	tp.do(func(d *Doc) { tileStep(t, d, "first", true) })
	for i, y := range []float64{50, 120, 400, 30} {
		tp.do(func(d *Doc) {
			if i == 2 {
				// shown: the page leaves the tile cache, and frames still match
				d.Document().GetElementByID("hb").SetAttribute("style", "filter:blur(10px);background:#f00;height:80px")
			}
			d.ds.scrollTo(0, y)
			tileStep(t, d, fmt.Sprintf("scroll %d to %v", i, y), i < 2)
		})
	}
}
