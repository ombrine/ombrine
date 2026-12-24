package engine

import (
	"fmt"
	"image"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"browser/platform"
)

// tileMutPage has the shapes the tile cache treats specially: a fixed
// flyout inside a header stacking context with header content painted
// after it (viewport content hoisted over the scrolling layer), a fixed
// footer, a scroller, transforms, shadows, opacity groups, hover rules
// and inline content.
func tileMutPage(n int, overlap bool) string {
	fly := `bottom:10px;right:10px;width:120px;height:40px`
	if overlap {
		fly = `top:20px;left:40px;width:200px;height:40px` // under the header links painted after it, at scroll 0
	}
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:15px sans-serif}
#hdr{position:relative;z-index:3;height:70px;background:#234;color:#fff;display:flex;align-items:center;gap:12px;padding:0 12px}
#fly{position:fixed;` + fly + `;background:rgba(250,200,80,.9);border-radius:6px}
#hdr a{color:#fff;position:relative}#hdr a:hover{color:#fc0;text-decoration:underline}
.card{margin:10px;padding:8px;border:1px solid #ccc;border-radius:8px;background:#fff}
.card:hover{background:#eef;box-shadow:0 2px 6px rgba(0,0,0,.3)}
.card.x{outline:2px solid #c00}
.t{transform:rotate(3deg)}.o{opacity:.6}
#sc{height:120px;overflow:auto;border:1px solid #999;margin:10px}
#sc p{margin:4px;background:#efe}
#foot{position:fixed;left:0;bottom:0;width:200px;height:24px;background:#333;color:#fff}
</style><div id=hdr><a href="#a" id=l0>Home</a><div id=fly>flyout</div><a href="#b" id=l1>Deals</a><span id=hs>Hello</span><a href="#c" id=l2>Cart</a></div>`)
	b.WriteString(`<div id=foot>footer</div><div id=sc>` + strings.Repeat(`<p>scroller row</p>`, 12) + `</div>`)
	b.WriteString(`<p><input id=in value="text"> <input id=cb type=checkbox> <input id=rg type=range value=20> <meter id=mt value=.3></meter> <input id=ph placeholder="placeholder"> <canvas id=cv width=40 height=20></canvas>
<svg id=sv width=60 height=30><circle id=svc cx=15 cy=15 r=10 fill="#c00"/><text x=30 y=20 id=svt>s</text></svg></p>`)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `<div class=card id=c%d><b>Card %d</b> with <a href="#x%d">a link</a> and text that wraps around the line in a narrow viewport <span id=s%d>span</span></div>`, i, i, i, i)
	}
	return b.String()
}

// TestTileCacheRandomMutations runs random sequences of paint-only and
// layout changes, hovers, element and viewport scrolls, comparing every
// tiled frame with a direct paint of the same state
// (TILE_RAND_SEED, TILE_RAND_STEPS vary the runs).
func TestTileCacheRandomMutations(t *testing.T) {
	s := newServer(t, map[string]string{"/p": tileMutPage(30, false), "/o": tileMutPage(30, true)})
	steps := 40
	if v, err := strconv.Atoi(os.Getenv("TILE_RAND_STEPS")); err == nil && v > 0 {
		steps = v
	}
	base, _ := strconv.ParseInt(os.Getenv("TILE_RAND_SEED"), 10, 64)
	// runs 3-5 replay runs 0-2 with the tile cache off: frames are painted
	// directly, repainting only what changed (damage.go)
	for run, path := range []string{"/p", "/o", "/p", "/p", "/o", "/p"} {
		// (not 1.5: gfx/text rounds glyph baselines at half device pixels
		// away from zero, so a glyph crossing a band's top edge can land
		// one pixel off there: see gfx/TODO.md)
		dpr := 1.0
		if run%3 == 2 {
			dpr = 2
		}
		direct := run >= 3
		name := fmt.Sprintf("%s@%v", path, dpr)
		if direct {
			name += "/direct"
		}
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewSource(base + int64(run%3)))
			tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
			forceDirectPaint.Store(direct)
			defer forceDirectPaint.Store(false)
			tp.load(s.URL + path)
			if direct {
				defer func() {
					var st tileStats
					tp.do(func(d *Doc) { st = d.ds.p.tiles.stats })
					t.Logf("%d direct frames, %d damaged, %d region pixels", st.direct, st.damaged, st.regionPixels)
					if st.damaged == 0 {
						t.Error("no frame repainted only what changed")
					}
				}()
			}
			var log []string
			fail := func() {
				if t.Failed() {
					t.Logf("steps:\n  %s", strings.Join(log, "\n  "))
				}
			}
			defer fail()
			for i := 0; i < steps && !t.Failed(); i++ {
				tp.do(func(d *Doc) {
					ds, p := d.ds, d.ds.p
					doc := d.Document()
					el := func(id string) func(f func()) {
						return func(f func()) {
							if doc.GetElementByID(id) != nil {
								f()
							}
						}
					}
					card := fmt.Sprintf("c%d", rng.Intn(30))
					var what string
					switch rng.Intn(13) {
					case 11, 12:
						switch rng.Intn(8) {
						case 5:
							el("svc")(func() {
								doc.GetElementByID("svc").SetAttribute("fill", []string{"#c00", "#0a0", "blue", "currentColor"}[rng.Intn(4)])
							})
						case 6:
							el("svt")(func() { doc.GetElementByID("svt").AppendChild(doc.CreateTextNode("t")) })
						case 7:
							el("sv")(func() {
								doc.GetElementByID("sv").SetAttribute("style", []string{"color:#06c", "color:#a50", ""}[rng.Intn(3)])
							})
						case 0:
							el("in")(func() { doc.GetElementByID("in").SetValue(fmt.Sprintf("v%d", rng.Intn(100))) })
						case 1:
							el("cb")(func() { e := doc.GetElementByID("cb"); e.SetChecked(!e.Checked()) })
						case 2:
							el("rg")(func() { doc.GetElementByID("rg").SetValue(fmt.Sprint(rng.Intn(100))) })
						case 3:
							el("mt")(func() { doc.GetElementByID("mt").SetAttribute("value", fmt.Sprintf(".%d", rng.Intn(10))) })
						case 4:
							el("ph")(func() { doc.GetElementByID("ph").SetValue([]string{"", "typed"}[rng.Intn(2)]) })
						}
						what = "form state"
					case 0, 1:
						y := []float64{0, 40, 256, 300, 1000, 1001, 2000}[rng.Intn(7)]
						ds.scrollTo(0, y)
						what = fmt.Sprintf("scroll %v", y)
					case 2:
						v := []string{"background:#fdd", "color:#06c", "box-shadow:4px 4px 8px #000", "transform:translateX(7px)", "opacity:.5", ""}[rng.Intn(6)]
						el(card)(func() { doc.GetElementByID(card).SetAttribute("style", v) })
						what = card + ".style=" + v
					case 3:
						el(card)(func() {
							e := doc.GetElementByID(card)
							if e.HasAttribute("class") && strings.Contains(attr(e, "class"), " ") {
								e.SetAttribute("class", "card")
							} else {
								e.SetAttribute("class", "card "+[]string{"x", "t", "o"}[rng.Intn(3)])
							}
						})
						what = card + " class toggle"
					case 4:
						sp := fmt.Sprintf("s%d", rng.Intn(30))
						el(sp)(func() {
							doc.GetElementByID(sp).AppendChild(doc.CreateTextNode(" more words"))
						})
						what = sp + " text"
					case 5, 6:
						x, y := 10+rng.Intn(780), 5+rng.Intn(590)
						p.handleInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
						what = fmt.Sprintf("hover %d,%d", x, y)
					case 7:
						if sc := doc.GetElementByID("sc"); sc != nil {
							ds.setElementScroll(sc, 0, float64(rng.Intn(200)))
						}
						what = "element scroll"
					case 8:
						v := []string{"bottom:10px;right:10px;width:120px;height:40px", "top:5px;right:200px;width:150px;height:60px", "display:none", "top:300px;left:100px;width:300px;height:50px"}[rng.Intn(4)]
						el("fly")(func() { doc.GetElementByID("fly").SetAttribute("style", v) })
						what = "fly.style=" + v
					case 9:
						el("hs")(func() {
							doc.GetElementByID("hs").SetAttribute("style", []string{"color:#f99", "padding:0 20px", ""}[rng.Intn(3)])
						})
						what = "header span style"
					case 10:
						el(card)(func() {
							e := doc.GetElementByID(card)
							e.Parent.RemoveChild(e)
						})
						what = "remove " + card
					}
					log = append(log, what)
					tileStep(t, d, fmt.Sprintf("step %d (%s)", i, what), false)
				})
			}
		})
	}
}

func attr(n interface {
	GetAttribute(string) (string, bool)
}, name string) string {
	v, _ := n.GetAttribute(name)
	return v
}

// TestTileCacheHoistedFixed checks that a fixed box painted inside a
// header stacking context, with header content after it, does not force
// direct painting: hoisted over the scrolling layer when nothing overlaps
// it, in layers in paint order when header content does (frames equal to
// direct paints either way).
func TestTileCacheHoistedFixed(t *testing.T) {
	s := newServer(t, map[string]string{"/p": tileMutPage(30, false), "/o": tileMutPage(30, true)})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		ds := d.ds
		for _, y := range []float64{0, 300, 1000} {
			ds.scrollTo(0, y)
			tileStep(t, d, fmt.Sprintf("scroll %v", y), true)
		}
		if n := d.ds.p.tiles.nScroll; n != 1 {
			t.Errorf("%d scrolling layers without an overlap, want 1", n)
		}
	})
	tp = newTestPage(t, false)
	tp.load(s.URL + "/o")
	tp.do(func(d *Doc) {
		ds, p := d.ds, d.ds.p
		for _, y := range []float64{0, 1000, 10, 300} {
			ds.scrollTo(0, y)
			tileStep(t, d, fmt.Sprintf("overlapped, scroll %v", y), true)
		}
		if n := p.tiles.nScroll; n < 2 {
			t.Errorf("%d scrolling layers with the fixed box under later header content, want 2", n)
		}
	})
}

// TestTileBandAddDirty checks the band dirty regions: at most
// maxDirtyRects, pairwise disjoint, covering every added rectangle.
func TestTileBandAddDirty(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for run := 0; run < 200; run++ {
		var b tileBand
		var added []image.Rectangle
		for n := rng.Intn(30); n > 0; n-- {
			x, y := rng.Intn(800), rng.Intn(256)
			r := image.Rect(x, y, x+1+rng.Intn(120), y+1+rng.Intn(60))
			added = append(added, r)
			b.addDirty(r)
			if len(b.dirty) > maxDirtyRects {
				t.Fatalf("%d regions", len(b.dirty))
			}
		}
		for i, d := range b.dirty {
			for j := i + 1; j < len(b.dirty); j++ {
				if d.Overlaps(b.dirty[j]) {
					t.Fatalf("regions %v and %v overlap", d, b.dirty[j])
				}
			}
		}
		for _, r := range added {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					in := false
					for _, d := range b.dirty {
						if (image.Point{x, y}).In(d) {
							in = true
							break
						}
					}
					if !in {
						t.Fatalf("pixel %d,%d of %v not covered by %v", x, y, r, b.dirty)
					}
				}
			}
		}
	}
}
