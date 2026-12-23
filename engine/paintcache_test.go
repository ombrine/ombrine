package engine

import (
	"image/color"
	"net/url"
	"testing"
)

const paintCacheSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="50" height="50"><rect width="50" height="50" fill="#0000ff"/></svg>`

// TestPaintCacheReuse: a downscaled photo, an <img src=x.svg> and a CSS
// background SVG are reduced / rasterized once and reused by later paints;
// the cached bytes are charged to the image budget and released when the
// source bitmap is discarded or the budget needs room.
func TestPaintCacheReuse(t *testing.T) {
	svgURL := "data:image/svg+xml," + url.PathEscape(paintCacheSVG)
	red := color.NRGBA{255, 0, 0, 255}
	u := imgServer(t, `<!doctype html><style>body{margin:0}img,div{display:block}</style>
		<img id=big src="/i/big.png" style="width:100px;height:100px">
		<img id=s src="`+svgURL+`" style="width:50px;height:50px">
		<div id=bg style="width:60px;height:60px;background:url('`+svgURL+`') 0 0/30px 30px"></div>`,
		map[string][]byte{"/i/big.png": solidPNG(t, 800, 800, red)})
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	if got := tp.pixel(50, 50); got != rgbaOf(red) {
		t.Fatalf("photo pixel %v", got)
	}
	blue := color.RGBA{0, 0, 255, 255}
	if got := tp.pixel(25, 125); got != blue {
		t.Fatalf("svg img pixel %v", got)
	}
	if got := tp.pixel(45, 170); got != blue {
		t.Fatalf("svg background pixel %v", got)
	}
	type snap struct {
		mips, svgs, scaled int
		bytes              int64
		imgs               map[svgRasterKey]any
	}
	take := func(d *Doc) snap {
		pc := &d.ds.pcache
		s := snap{len(pc.mips), len(pc.svgs), len(pc.scaled), pc.bytes, map[svgRasterKey]any{}}
		for k, e := range pc.svgs {
			s.imgs[k] = e.img
		}
		return s
	}
	var first snap
	tp.do(func(d *Doc) {
		first = take(d)
		if first.mips < 1 || first.svgs < 2 || first.scaled < 1 {
			t.Fatalf("after paint: %s, want a reduction, a resampled photo and two SVG rasters", d.ds.paintCacheStats())
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg < first.bytes+800*800*4 {
			t.Errorf("page image bytes %d do not include the cache (%d)", pg, first.bytes)
		}
	})
	// repaint from scratch (new layout tree, no tiles): nothing new is made
	tp.do(func(d *Doc) {
		d.ds.resGen++  // relayout
		d.ds.loadGen++ // invalidates SVG rasters: they are made again once
		d.ds.p.tiles.reset()
	})
	tp.pixel(0, 0)
	tp.do(func(d *Doc) { first = take(d); d.ds.p.tiles.reset() })
	tp.pixel(0, 0)
	tp.pixel(0, 0)
	tp.do(func(d *Doc) {
		now := take(d)
		if now.mips != first.mips || now.svgs != first.svgs || now.scaled != first.scaled || now.bytes != first.bytes {
			t.Errorf("repaint changed the cache: %+v -> %+v", first, now)
		}
		for k, img := range first.imgs {
			if now.imgs[k] != img {
				t.Errorf("SVG raster %dx%d rendered again", k.w, k.h)
			}
		}
		// discarding the photo's bitmap drops its reductions
		pg0, _, _ := d.ds.p.imageBudgetStats()
		e := entryOf(d, "big")
		e.lastUse = 0
		d.ds.evictImage(e)
		if n := len(d.ds.pcache.mips) + len(d.ds.pcache.scaled); n != 0 {
			t.Errorf("%d reductions or resampled copies left after the source was discarded", n)
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg != pg0-800*800*4-(first.bytes-d.ds.pcache.bytes) {
			t.Errorf("bytes after discard %d (before %d)", pg, pg0)
		}
		// a budget request drops cached paint first
		if !d.ds.p.makeImageRoom(pageImageBudget.Load(), nil) && d.ds.pcache.bytes != 0 {
			t.Errorf("makeImageRoom kept cached paint: %s", d.ds.paintCacheStats())
		}
		if d.ds.pcache.bytes != 0 || len(d.ds.pcache.svgs) != 0 {
			t.Errorf("after makeImageRoom: %s", d.ds.paintCacheStats())
		}
	})
	// and everything still paints
	if got := tp.pixel(50, 50); got != rgbaOf(red) {
		t.Errorf("photo pixel after discard %v", got)
	}
	if got := tp.pixel(25, 125); got != blue {
		t.Errorf("svg img pixel after trim %v", got)
	}
}

// TestPaintCacheBounded: the cache never holds more than paintCacheMax
// bytes.
func TestPaintCacheBounded(t *testing.T) {
	old := paintCacheMax
	paintCacheMax = 200 << 10
	t.Cleanup(func() { paintCacheMax = old })
	svgURL := "data:image/svg+xml," + url.PathEscape(paintCacheSVG)
	html := `<!doctype html><style>body{margin:0}img{display:block}</style>`
	for i := 0; i < 30; i++ {
		html += `<img src="` + svgURL + `" style="width:` + itoa(40+i) + `px;height:` + itoa(40+i) + `px">`
	}
	u := imgServer(t, html, nil)
	tp := newTestPage(t, false, func(c *Config) { c.Height = 4000 })
	tp.load(u + "/p")
	tp.pixel(0, 0)
	tp.do(func(d *Doc) {
		pc := &d.ds.pcache
		if pc.bytes > paintCacheMax || pc.bytes <= 0 {
			t.Errorf("cache bytes %d, max %d (%s)", pc.bytes, paintCacheMax, d.ds.paintCacheStats())
		}
		var sum int64
		for _, e := range pc.svgs {
			sum += e.cost
		}
		if sum != pc.bytes {
			t.Errorf("entry costs %d, accounted %d", sum, pc.bytes)
		}
	})
}
