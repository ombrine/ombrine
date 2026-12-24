package engine

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setImageFarQuiet(t *testing.T, d time.Duration) {
	old := imageFarQuiet.Load()
	imageFarQuiet.Store(int64(d))
	t.Cleanup(func() { imageFarQuiet.Store(old) })
}

// decodedSet returns which of the budgetPage images hold their pixels.
func decodedSet(t *testing.T, d *Doc) (set [12]bool, n int) {
	for i := range budgetColors {
		e := entryOf(d, fmt.Sprintf("i%d", i))
		if e == nil || e.state != imgOK || e.rgba == nil {
			t.Errorf("i%d: not loaded", i)
			continue
		}
		if !e.evicted {
			set[i] = true
			n++
		}
	}
	return
}

// TestImageFarTrim: the viewport of a visible page stays where it is:
// the bitmaps further than two viewports away are discarded (and their
// bytes given back), the others are untouched; scrolling brings them
// back before they show, and the trim follows the viewport.
func TestImageFarTrim(t *testing.T) {
	setImageFarQuiet(t, 150*time.Millisecond)
	const one = budgetImgSide * budgetImgSide * 4
	u := budgetPage(t) // image i at y = 600*i, viewport 800x600
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[0]) {
		t.Fatalf("pixel %v before the trim", got)
	}
	// at the top: images 0..3 are within two viewports below (y <= 1800)
	tp.waitFor("far bitmaps discarded", func(d *Doc) bool {
		_, n := decodedSet(t, d)
		return d.ds.p.mem.far.passes > 0 && n == 4
	})
	tp.do(func(d *Doc) {
		set, _ := decodedSet(t, d)
		for i, ok := range set {
			if ok != (i <= 3) {
				t.Errorf("at the top: i%d decoded=%v", i, ok)
			}
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg != 4*one {
			t.Errorf("at the top: %d bytes charged, want %d", pg, 4*one)
		}
		if e := entryOf(d, "i8"); e.rgba.Rect.Dx() != budgetImgSide || len(e.enc) == 0 {
			t.Errorf("discarded bitmap lost its size or its encoded bytes")
		}
		if bb, ok := d.Layout().BorderBox(d.Document().GetElementByID("i11")); !ok || bb.W() != budgetImgSide {
			t.Errorf("i11 box %v", bb)
		}
	})
	if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[0]) {
		t.Errorf("pixel %v after the trim", got)
	}

	// scroll down step by step: every image is there when it shows, and
	// the ones ahead (within 1.5 viewports) are decoded before they do
	for i := 1; i <= 6; i++ {
		scrollDoc(tp, float64(600*i))
		if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[i]) {
			t.Errorf("scrolled to i%d: pixel %v, want %v", i, got, rgbaOf(budgetColors[i]))
		}
	}
	tp.waitFor("decoded ahead", func(d *Doc) bool {
		set, _ := decodedSet(t, d)
		return set[7] && set[8] // 4200..5200 is within 3600+600+900
	})
	tp.do(func(d *Doc) {
		if set, _ := decodedSet(t, d); set[10] || set[11] {
			t.Errorf("decoded further ahead than needed: %v", set)
		}
	})
	// quiet at 3600: 0..3 (above 2400) and 10, 11 (below 5400) are far
	tp.waitFor("trim follows the viewport", func(d *Doc) bool {
		set, n := decodedSet(t, d)
		return n == 5 && set[4] && set[5] && set[6] && set[7] && set[8]
	})
	if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[6]) {
		t.Errorf("pixel %v after the second trim", got)
	}

	// a jump to a discarded bitmap: decoded for the frame (cheap decode)
	scrollDoc(tp, 0)
	if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[0]) {
		t.Errorf("back at the top: pixel %v", got)
	}
}

// TestImageFarTrimCapture: paint that is not a frame of the viewport gets
// the discarded bitmaps too, also when decoding them is not short: a
// full-page snapshot and a print.
func TestImageFarTrimCapture(t *testing.T) {
	setImageFarQuiet(t, 150*time.Millisecond)
	setBudget(t, syncDecodeMax, 0) // no decode counts as short
	u := budgetPage(t)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	trimmed := func(d *Doc) bool {
		_, n := decodedSet(t, d)
		return n == 4
	}
	tp.waitFor("far bitmaps discarded", trimmed)
	var snap *image.RGBA
	tp.do(func(d *Doc) { snap = d.ds.p.snapshot(true) })
	if snap == nil || snap.Rect.Dy() < 600*len(budgetColors) {
		t.Fatalf("no full snapshot")
	}
	for i, c := range budgetColors {
		if got := snap.RGBAAt(200, 600*i+200); got != rgbaOf(c) {
			t.Errorf("full snapshot: i%d is %v, want %v", i, got, rgbaOf(c))
		}
	}

	tp.waitFor("discarded again", trimmed)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	pages, _, err := tp.PrintPreview(ctx, PrintSettings{Background: true}, 0.25, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[color.RGBA]bool{}
	for _, pg := range pages {
		for i := 0; i+3 < len(pg.Pix); i += 4 {
			seen[color.RGBA{pg.Pix[i], pg.Pix[i+1], pg.Pix[i+2], pg.Pix[i+3]}] = true
		}
	}
	for i, c := range budgetColors {
		if !seen[rgbaOf(c)] {
			t.Errorf("print: i%d (%v) is not on any page", i, c)
		}
	}
}

// TestImageFarTrimKeeps: animations, images used by CSS, images without
// a box, images that also show near the viewport and tiny bitmaps are
// not discarded; a viewport that just moved is not trimmed.
func TestImageFarTrimKeeps(t *testing.T) {
	setImageFarQuiet(t, 100*time.Millisecond)
	files := map[string][]byte{
		"/i/far.png":  solidPNG(t, 200, 200, color.NRGBA{255, 0, 0, 255}),
		"/i/bg.png":   solidPNG(t, 200, 200, color.NRGBA{0, 255, 0, 255}),
		"/i/both.png": solidPNG(t, 200, 200, color.NRGBA{0, 0, 255, 255}),
		"/i/tiny.png": solidPNG(t, 16, 16, color.NRGBA{9, 9, 9, 255}),
		"/i/js.png":   solidPNG(t, 200, 200, color.NRGBA{7, 7, 7, 255}),
		"/i/a.gif":    animatedGIF(t, 100, 100, 4),
	}
	u := imgServer(t, `<!doctype html><style>body{margin:0}</style>
<img id=near src="/i/both.png" style="display:block">
<div style="height:8000px"></div>
<img id=far src="/i/far.png" style="display:block">
<img id=both src="/i/both.png" style="display:block">
<img id=tiny src="/i/tiny.png" style="display:block">
<img id=anim src="/i/a.gif" style="display:block">
<div id=bg style="height:200px;background:url(/i/bg.png)"></div>
<img id=hid src="/i/js.png" style="display:none">`, files)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.waitFor("loaded", func(d *Doc) bool {
		n := 0
		for _, e := range d.ds.images {
			if e.state == imgOK {
				n++
			}
		}
		return n >= 5
	})
	// paint the far end once, so that the background image is used
	scrollDoc(tp, 8200)
	tp.pixel(10, 10)
	tp.waitFor("all loaded", func(d *Doc) bool {
		n := 0
		for _, e := range d.ds.images {
			if e.state == imgOK {
				n++
			}
		}
		return n == 6
	})
	scrollDoc(tp, 0)
	tp.pixel(10, 10)
	tp.waitFor("trimmed", func(d *Doc) bool {
		e := entryOf(d, "far")
		return d.ds.p.mem.far.passes >= 1 && e != nil && e.evicted
	})
	tp.do(func(d *Doc) {
		for _, e := range d.ds.images {
			if e.evicted != (e == entryOf(d, "far")) {
				t.Errorf("%s: discarded=%v", e.url, e.evicted)
			}
		}
		if ft := d.ds.p.mem.far; ft.n < 1 || ft.bytes < 200*200*4 {
			t.Errorf("discarded: %d bitmaps, %d bytes", ft.n, ft.bytes)
		}
	})

	// shown again: decoded again
	scrollDoc(tp, 8200)
	tp.pixel(10, 10)
	tp.do(func(d *Doc) {
		if entryOf(d, "far").evicted {
			t.Errorf("not decoded again when shown")
		}
	})
	// a viewport that just moved is not trimmed: the check waits
	scrollDoc(tp, 0)
	tp.do(func(d *Doc) {
		p := d.ds.p
		p.renderStep()
		p.mem.far.moved = time.Now().Add(time.Hour) // (whatever the machine's load)
		passes := p.mem.far.passes
		p.trimFarImages()
		if p.mem.far.passes != passes || entryOf(d, "far").evicted {
			t.Errorf("trimmed a viewport that just moved")
		}
		p.mem.far.moved = time.Now()
	})
}

// noisePNG is a w x h image that does not compress to nothing (a decode
// costs what a photo's does).
func noisePNG(tb testing.TB, w, h int, seed uint32) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	x := seed*2654435761 + 1
	for i := 0; i < len(img.Pix); i += 4 {
		x = x*1664525 + 1013904223
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = uint8(x>>24), uint8(x>>16), uint8(i/4%w), 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// BenchmarkScrollFrameImages measures one scroll frame of 40 CSS px down
// a page of 400 thumbnails (120x120, four a row): with every bitmap kept,
// and with the bitmaps far from the viewport discarded before each sweep
// (what the quiet-time trim leaves), so that scrolling decodes them again.
func BenchmarkScrollFrameImages(b *testing.B) {
	const n = 400
	files := map[string][]byte{}
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{margin:0}img{width:120px;height:120px;margin:5px;float:left}p{clear:both}</style>`)
	for i := 0; i < n; i++ {
		if i%4 == 0 {
			sb.WriteString("<p>row</p>")
		}
		name := fmt.Sprintf("/i/%d.png", i)
		files[name] = noisePNG(b, 120, 120, uint32(i))
		fmt.Fprintf(&sb, `<img src="%s">`, name)
	}
	page := sb.String()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f, ok := files[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "image/png")
			w.Write(f)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, page)
	}))
	defer s.Close()
	old := imageFarQuiet.Load()
	imageFarQuiet.Store(0) // (the benchmark discards by hand)
	defer imageFarQuiet.Store(old)
	for _, mode := range []string{"kept", "trimmed"} {
		b.Run(mode, func(b *testing.B) {
			p := NewPage(Config{Width: 1280, Height: 800, OnFrame: func(*image.RGBA, image.Rectangle) {}})
			defer p.Close()
			p.Navigate(s.URL + "/")
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			_ = p.WaitIdle(ctx)
			var h float64
			p.Do(ctx, func(d *Doc) {
				_, h = d.ds.layoutTree().DocumentSize()
				loaded := 0
				for _, e := range d.ds.images {
					if e.state == imgOK && e.rgba != nil {
						loaded++
					}
				}
				if loaded != n || h < 5000 {
					b.Fatalf("%d images loaded, document height %v", loaded, h)
				}
			})
			y, discarded, late := 0.0, 0, 0
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// (a task per frame: the worker decodes install in between)
				p.Do(ctx, func(d *Doc) {
					ds := d.ds
					y += 40
					if y > h-800 || i == 0 {
						y = 0
						ds.scrollTo(0, y)
						p.renderStep()
						if mode == "trimmed" {
							k, _ := ds.evictFarStills(imageFarViewports)
							discarded += k
						}
						return
					}
					ds.scrollTo(0, y)
					p.renderStep()
					// bitmaps in the viewport that the frame did not have
					for node, u := range ds.imgNodes {
						if e := ds.images[u]; e != nil && e.evicted {
							if r, ok := ds.tree.BorderBox(node); ok && r.Max.Y > y && r.Min.Y < y+800 {
								late++
							}
						}
					}
				})
			}
			b.StopTimer()
			b.ReportMetric(float64(discarded)/float64(b.N), "discarded/op")
			b.ReportMetric(float64(late)/float64(b.N), "late/op")
		})
	}
}
