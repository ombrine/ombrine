package engine

import (
	"context"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/layout"
)

// tilePages are test pages for cached-versus-direct pixel equality.
var tilePages = map[string]string{
	"/plain": tileFiller(60, ""),
	"/effects": `<style>
body{margin:8px;font:16px sans-serif}
.box{width:300px;height:120px;margin:20px;border:3px solid #036;border-radius:14px;
  background:linear-gradient(45deg,#fc9,#9cf);box-shadow:4px 6px 12px rgba(0,0,0,.4)}
.rot{transform:rotate(7deg);opacity:.7}
.skew{transform:skewX(-12deg) scale(1.1);background:#e8f}
.ib{display:inline-block;width:90px;height:40px;background:#8c8;margin:3px;vertical-align:middle}
table{border-collapse:collapse} td{border:1px solid #444;padding:4px}
.blend{mix-blend-mode:multiply;background:#0cf;width:200px;height:60px}
</style>` + tileFiller(3, "") + tileFiller(2, `<div class="box rot">rotated</div><div class="box skew">skewed <i>italic</i></div>
<p><span class=ib></span><span class=ib></span><span class=ib></span> inline blocks</p>
<table><tr><td>a</td><td>b</td></tr><tr><td colspan=2>ccc ddd</td></tr></table>
<svg width=120 height=80><circle cx=60 cy=40 r=30 fill=tomato stroke=navy stroke-width=4></svg>`) +
		`<div class=blend>blend</div>` + tileFiller(8, ""),
	"/fixed": `<style>body{margin:0;font:15px serif}
#hdr{position:fixed;top:0;left:0;right:0;height:50px;background:rgba(20,40,80,.85);color:white;z-index:5}
#side{position:fixed;bottom:10px;right:10px;width:80px;height:80px;background:orange;border-radius:40px}
</style><div id=hdr>header <b>fixed</b></div><div id=side></div>` + tileFiller(50, ""),
	"/sticky": `<style>body{margin:0;font:15px serif}
.st{position:sticky;top:0;background:#ffd;border-bottom:2px solid #aa0;padding:6px}
</style>` + tileFiller(8, `<div class=st>sticky heading</div>`),
	"/scroller": `<style>body{margin:10px;font:14px sans-serif}
#sc{width:400px;height:200px;overflow:auto;border:2px solid #333}
#sc div{height:40px;border-bottom:1px solid #ccc;background:linear-gradient(90deg,#fff,#cdf)}
</style>` + tileFiller(5, `<div id=sc>`+strings.Repeat(`<div>row in scroller</div>`, 30)+`</div>`),
	"/forms": `<style>body{margin:8px;font:15px sans-serif}</style>` + tileFiller(3, "") +
		`<p><input id=in value="initial text"> <input id=cb type=checkbox> <select><option>one<option>two</select>
<textarea>area</textarea> <button>Button</button> <progress value=0.4></progress> <canvas width=50 height=30 style="border:1px solid"></canvas></p>` + tileFiller(6, ""),
	"/iframe": `<style>body{margin:0}</style>` + tileFiller(6, `<iframe width=400 height=150 srcdoc="<body style='background:#cfc;margin:4px'><h3>in frame</h3><p>frame text</p></body>"></iframe>`),
}

// tileFiller returns n sections of varied content, inserting extra into
// every section.
func tileFiller(n int, extra string) string {
	var b strings.Builder
	colors := []string{"#fdd", "#dfd", "#ddf", "#ffd", "#dff"}
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `<h2 id=h%d style="background:%s">Section %d</h2>`, i, colors[i%len(colors)], i)
		fmt.Fprintf(&b, `<p id=p%d>Paragraph %d with <a href="#x">a link</a>, <b>bold</b>, <u>underline</u> and some more text that wraps around the line at least once in an 800px wide viewport, hopefully twice.</p>`, i, i)
		b.WriteString(extra)
	}
	return b.String()
}

// tileStep compares the tiled frame with a direct paint of the same state.
func tileStep(t *testing.T, d *Doc, what string, wantTiled bool) {
	t.Helper()
	p := d.ds.p
	before := p.tiles.stats.frames
	p.dirty = true
	p.renderStep()
	tiled := p.tiles.stats.frames > before
	if wantTiled && !tiled {
		t.Errorf("%s: frame not painted from the tile cache (fallback %v)", what, p.tiles.stats.fallback)
	}
	ds := p.cur
	tree := ds.layoutTree()
	ref := image.NewRGBA(p.frame.Rect)
	// (a fractional offset is painted at the nearest device pixel)
	sx, sy := ds.scrollX, ds.scrollY
	if x, y, ok := p.snapScroll(ds, tree); ok {
		sx, sy = x, y
		tree.SetScroll(nil, x, y)
		defer tree.SetScroll(nil, ds.scrollX, ds.scrollY)
	}
	ds.paintInto(ref, tree, sx, sy, true)
	// (upper scrolling layers of layers in paint order are composited
	// from transparent bands: translucent content overlapping there
	// rounds a level or two differently)
	tol := 0
	if tiled && p.tiles.nScroll > 1 {
		tol = 2
	}
	if n, at := countDiff(p.frame, ref, tol); n > 0 {
		t.Errorf("%s (scroll %v,%v tiled=%v): %d pixels differ, first at %v: got %v want %v", what, sx, sy, tiled, n, at, p.frame.RGBAAt(at.X, at.Y), ref.RGBAAt(at.X, at.Y))
	}
}

func pixelDiff(a, b *image.RGBA) (int, image.Point) {
	n := 0
	var first image.Point
	for y := 0; y < a.Rect.Dy(); y++ {
		for x := 0; x < a.Rect.Dx(); x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				if n == 0 {
					first = image.Pt(x, y)
				}
				n++
			}
		}
	}
	return n, first
}

func TestTileCachePixelEquality(t *testing.T) {
	s := newServer(t, tilePages)
	for _, dpr := range []float64{1, 1.5} {
		for _, path := range []string{"/plain", "/effects", "/fixed", "/sticky", "/scroller", "/iframe", "/forms"} {
			t.Run(fmt.Sprintf("%s@%v", strings.TrimPrefix(path, "/"), dpr), func(t *testing.T) {
				tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
				tp.load(s.URL + path)
				// the stick page interleaves sticky content with scrolling
				// content: it is painted directly (still compared)
				want := path != "/sticky"
				tp.do(func(d *Doc) {
					ds := d.ds
					for _, y := range []float64{0, 100, 358, 1000, 1002, 40, 2500, 1e6, 600} {
						ds.scrollTo(0, y)
						tileStep(t, d, fmt.Sprintf("scroll %v", y), want)
					}
					doc := d.Document()
					// style mutation
					if h := doc.GetElementByID("h2"); h != nil {
						h.SetAttribute("style", "background:#c00;color:white")
					}
					tileStep(t, d, "style mutation", want)
					ds.scrollTo(0, 300)
					tileStep(t, d, "scroll after mutation", want)
					// text mutation
					if p := doc.GetElementByID("p3"); p != nil {
						p.AppendChild(doc.CreateTextNode(" appended words that change the line breaks"))
					}
					tileStep(t, d, "text mutation", want)
					// selection of a paragraph, then of another one
					for _, id := range []string{"p1", "p2"} {
						if p := doc.GetElementByID(id); p != nil {
							r := doc.CreateRange()
							r.SelectNodeContents(p)
							doc.Selection().RemoveAllRanges()
							doc.Selection().AddRange(r)
						}
						tileStep(t, d, "selection "+id, want)
					}
					doc.Selection().RemoveAllRanges()
					tileStep(t, d, "selection cleared", want)
					// element scroll
					if sc := doc.GetElementByID("sc"); sc != nil {
						ds.setElementScroll(sc, 0, 137)
						tileStep(t, d, "element scroll", want)
					}
					// form control state
					if in := doc.GetElementByID("in"); in != nil {
						in.SetValue("changed value")
						doc.GetElementByID("cb").SetChecked(true)
						tileStep(t, d, "form state", want)
					}
					// removal shifts everything below
					if h := doc.GetElementByID("h1"); h != nil {
						h.Parent.RemoveChild(h)
					}
					tileStep(t, d, "removal", want)
					ds.scrollTo(0, 0)
					tileStep(t, d, "back to top", want)
				})
			})
		}
	}
}

// TestTileCacheReuse checks that scrolling back reuses bands and that a
// local mutation repaints only the bands it touches.
func TestTileCacheReuse(t *testing.T) {
	s := newServer(t, tilePages)
	old, oldPre := tileBudget, prepaintOn
	tileBudget = 12 * 800 * tileBandDev * 4 // 12 bands
	prepaintOn = false                      // (counts band paints)
	t.Cleanup(func() { tileBudget, prepaintOn = old, oldPre })
	tp := newTestPage(t, false)
	tp.load(s.URL + "/plain")
	tp.do(func(d *Doc) {
		ds, p := d.ds, d.ds.p
		ds.scrollTo(0, 0)
		tileStep(t, d, "top", true)
		ds.scrollTo(0, 1500)
		tileStep(t, d, "down", true)
		st := p.tiles.stats
		ds.scrollTo(0, 0)
		tileStep(t, d, "top again", true)
		if p.tiles.stats.bandsPainted != st.bandsPainted {
			t.Errorf("scrolling back repainted %d bands", p.tiles.stats.bandsPainted-st.bandsPainted)
		}
		for y := 0.0; y < 9000; y += 700 {
			ds.scrollTo(0, y)
			tileStep(t, d, "long scroll", true)
			if p.tiles.bytes > tileBudget {
				t.Fatalf("tile cache uses %d bytes", p.tiles.bytes)
			}
		}
		ds.scrollTo(0, 0)
		tileStep(t, d, "top", true)
		st = p.tiles.stats
		d.Document().GetElementByID("p0").SetAttribute("style", "color:red")
		tileStep(t, d, "mutation", true)
		// (a band whose items changed is repainted in part: a region)
		if n := p.tiles.stats.bandsPainted + p.tiles.stats.regionsPainted - st.bandsPainted - st.regionsPainted; n < 1 || n > 2 {
			t.Errorf("local mutation repainted %d bands or regions, want 1-2", n)
		}
	})
}

// BenchmarkScrollFrame measures one scroll frame of 40 CSS px (wheel
// step) on a long page with the tile cache and with direct painting.
func BenchmarkScrollFrame(b *testing.B) {
	pages := map[string]string{
		"/text":    tileFiller(150, ""),
		"/effects": tilePages["/effects"] + tileFiller(80, ""),
	}
	for _, mode := range []struct {
		name, page string
		noTiles    bool
	}{{"text/tiled", "/text", false}, {"text/direct", "/text", true}, {"effects/tiled", "/effects", false}, {"effects/direct", "/effects", true}} {
		b.Run(mode.name, func(b *testing.B) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				io.WriteString(w, pages[r.URL.Path])
			}))
			defer s.Close()
			p := NewPage(Config{Width: 1280, Height: 800, NoTileCache: mode.noTiles, OnFrame: func(*image.RGBA, image.Rectangle) {}})
			defer p.Close()
			p.Navigate(s.URL + mode.page)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = p.WaitIdle(ctx)
			b.ResetTimer()
			p.Do(ctx, func(d *Doc) {
				ds := d.ds
				_, h := ds.layoutTree().DocumentSize()
				y := 0.0
				for i := 0; i < b.N; i++ {
					y += 40
					if y > h-800 {
						y = 0
					}
					ds.scrollTo(0, y)
					p.renderStep()
				}
			})
		})
	}
}

// BenchmarkBandHashes measures hashing the display list of the stress page
// after a relayout (cold style-hash memo).
func BenchmarkBandHashes(b *testing.B) {
	doc := benchParse(stressPage(benchCards))
	r := benchResolver(doc)
	prov := newBenchProvider()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		r.InvalidateStyles()
		t := layout.Layout(doc, r, prov, benchVP)
		b.StartTimer()
		_ = t.BandHashes(256)
	}
}

// BenchmarkBandHashesVisible hashes the four bands of a 1280x800 viewport
// in the middle of the stress page (what a relayout comparison costs).
func BenchmarkBandHashesVisible(b *testing.B) {
	doc := benchParse(stressPage(benchCards))
	r := benchResolver(doc)
	prov := newBenchProvider()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		r.InvalidateStyles()
		t := layout.Layout(doc, r, prov, benchVP)
		b.StartTimer()
		_ = t.BandHashesFor(256, []int{8, 9, 10, 11})
	}
}
