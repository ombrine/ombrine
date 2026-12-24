package layout

import (
	"image"
	"image/color"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// svgCapProvider serves one SVG image document for every URL.
type svgCapProvider struct {
	resource.Null
	doc *dom.Document
}

func (p svgCapProvider) SVGImage(string) (*dom.Document, bool) { return p.doc, true }

type svgRasterReq struct{ w, h int }

// paintWithSVGRecorder lays out and paints src on a 200×200 canvas with
// the SVG image hook replaced by a recorder that returns a 1×1 red
// raster whatever size is asked (so nothing large is ever allocated, with
// or without the size caps).
func paintWithSVGRecorder(t *testing.T, src string) (*Tree, []svgRasterReq, *image.RGBA) {
	t.Helper()
	var reqs []svgRasterReq
	old := RenderSVGDocument
	RenderSVGDocument = func(_ *dom.Document, w, h int, _ resource.Provider) *image.RGBA {
		reqs = append(reqs, svgRasterReq{w, h})
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.SetRGBA(0, 0, color.RGBA{255, 0, 0, 255})
		return img
	}
	t.Cleanup(func() { RenderSVGDocument = old })
	doc := html.ParseString(src, html.ParseOptions{})
	svgDoc := html.ParseString(`<svg width=1 height=1></svg>`, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), svgCapProvider{doc: svgDoc}, Viewport{W: 200, H: 200, DPR: 1})
	out := image.NewRGBA(image.Rect(0, 0, 200, 200))
	tr.Paint(gfx.NewCanvas(out), geom.RectXYWH(0, 0, 200, 200))
	return tr, reqs, out
}

// checkSVGRasterReqs: the hook was called (the image is drawn scaled down,
// not dropped), only with sizes within the raster caps, and the result
// covers the canvas.
func checkSVGRasterReqs(t *testing.T, reqs []svgRasterReq, out *image.RGBA) {
	t.Helper()
	if len(reqs) == 0 {
		t.Fatal("SVG image never rasterized: want it rendered scaled down")
	}
	for _, r := range reqs {
		if !gfx.RasterFits(r.w, r.h, gfx.MaxRasterSide, maxMaskPixels) {
			t.Errorf("SVG raster requested at %d×%d: beyond %d a side or %d pixels",
				r.w, r.h, gfx.MaxRasterSide, maxMaskPixels)
		}
	}
	if got := out.RGBAAt(100, 100); got != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("pixel (100,100) = %v, want the (scaled) SVG raster's red", got)
	}
}

// TestSVGBackgroundHugeSizeCapped is the re-audit reproducer for CSS
// background SVGs: background-size 1e6 px under scale(3600) asked the SVG
// hook for a 3.6e9×3.6e9 raster (the w*h guard wrapped negative), and the
// cache charged a wrapped 4*w*h.
func TestSVGBackgroundHugeSizeCapped(t *testing.T) {
	tr, reqs, out := paintWithSVGRecorder(t, `<html><body style="margin:0"><div style="width:1px;height:1px;
		transform:scale(3600);transform-origin:0 0;background-image:url('x.svg');
		background-size:1000000px 1000000px;background-repeat:no-repeat"></div></body></html>`)
	checkSVGRasterReqs(t, reqs, out)
	// the layout raster cache charges the bytes it holds (4 per 1×1
	// raster here), never a wrapped product of the requested size
	if tr.svgCacheBytes < 0 || tr.svgCacheBytes > maxSVGCacheBytes {
		t.Errorf("svg cache bytes %d outside [0, %d]", tr.svgCacheBytes, maxSVGCacheBytes)
	}
	sum := 0
	for _, img := range tr.svgCache {
		sum += len(img.Pix)
	}
	if sum != tr.svgCacheBytes {
		t.Errorf("svg cache bytes %d, cached rasters hold %d", tr.svgCacheBytes, sum)
	}
}

// TestSVGImgHugeCSSSizeCapped is the re-audit reproducer for <img
// src=x.svg>: CSS width/height 1e6 px under scale(3600), and a size alone
// at 4e4 px (1.6e9 device pixels, no wrap, beyond the area cap).
func TestSVGImgHugeCSSSizeCapped(t *testing.T) {
	for _, style := range []string{
		"width:1000000px;height:1000000px;transform:scale(3600);transform-origin:0 0",
		"width:40000px;height:40000px",
		"width:1000000px;height:1px;transform:scale(3600,1e6);transform-origin:0 0",
	} {
		t.Run(style, func(t *testing.T) {
			_, reqs, out := paintWithSVGRecorder(t, `<html><body style="margin:0"><img src="x.svg" style="display:block;`+style+`"></body></html>`)
			checkSVGRasterReqs(t, reqs, out)
		})
	}
}

// TestSVGRasterCacheCounterBounded: the cache counter charges the bytes
// of the returned rasters and stays within [0, maxSVGCacheBytes] however
// many rasters are added (it is compared by subtraction, so it cannot
// wrap).
func TestSVGRasterCacheCounterBounded(t *testing.T) {
	old := RenderSVGDocument
	t.Cleanup(func() { RenderSVGDocument = old })
	RenderSVGDocument = func(_ *dom.Document, w, h int, _ resource.Provider) *image.RGBA {
		if w > 2048 || h > 2048 { // a budget-reduced raster: not cached
			return image.NewRGBA(image.Rect(0, 0, 1, 1))
		}
		return image.NewRGBA(image.Rect(0, 0, w, h))
	}
	doc := dom.NewDocument()
	tr := &Tree{}
	for i := 1; i <= 64; i++ {
		side := float64(int(1)<<(i%12)) - 0.5 // up to 2048×2048: 16 MiB
		tr.svgRaster(doc, side, side)
		if tr.svgCacheBytes < 0 || tr.svgCacheBytes > maxSVGCacheBytes {
			t.Fatalf("after %d rasters: cache bytes %d outside [0, %d]", i, tr.svgCacheBytes, maxSVGCacheBytes)
		}
		sum := 0
		for _, img := range tr.svgCache {
			sum += len(img.Pix)
		}
		if sum != tr.svgCacheBytes {
			t.Fatalf("after %d rasters: cache bytes %d, cached rasters hold %d", i, tr.svgCacheBytes, sum)
		}
	}
	// a raster smaller than asked is drawn but not cached
	n := len(tr.svgCache)
	if tr.svgRaster(doc, 1e9, 1e9) == nil || len(tr.svgCache) != n {
		t.Errorf("reduced raster: cached rasters %d, want %d", len(tr.svgCache), n)
	}
	// near the limit, a raster that does not fit resets the cache
	tr.svgCacheBytes = maxSVGCacheBytes - 3
	tr.svgRaster(doc, 2.5, 0.5) // 3×1, not cached yet
	if tr.svgCacheBytes != 12 || len(tr.svgCache) != 1 {
		t.Errorf("after reset: cache bytes %d (%d rasters), want 12 (1)", tr.svgCacheBytes, len(tr.svgCache))
	}
}

// paintPlain lays out and paints src on a 200×200 canvas.
func paintPlain(t *testing.T, src string) (*Tree, *image.RGBA) {
	t.Helper()
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 200, H: 200, DPR: 1})
	out := image.NewRGBA(image.Rect(0, 0, 200, 200))
	tr.Paint(gfx.NewCanvas(out), geom.RectXYWH(0, 0, 200, 200))
	return tr, out
}

// TestGradientTileHugeScale: a repeated gradient tile of 4e5 CSS px under
// scale(10000) asked for a 4e9×4e9 raster; iw*ih wrapped negative, passed
// the 4 Mpx check and image.NewRGBA panicked (caught by paintLayer: the
// background vanished). The tile is now rendered scaled down.
func TestGradientTileHugeScale(t *testing.T) {
	tr, out := paintPlain(t, `<html><body style="margin:0"><div style="width:500000px;height:500000px;
		transform:scale(10000);transform-origin:0 0;
		background:linear-gradient(red,red) 0 0/400000px 400000px repeat"></div></body></html>`)
	if tr.err != nil {
		t.Fatalf("paint: %v", tr.err)
	}
	if got := out.RGBAAt(100, 100); got != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("pixel (100,100) = %v, want the gradient's red", got)
	}
}

// TestShadowHugeBlurScale: a box-shadow blur of 2000 px under
// scale(1e6) made the blur mask bounds about 6e9 px a side; their int
// product wrapped and image.NewAlpha panicked (caught by paintLayer).
func TestShadowHugeBlurScale(t *testing.T) {
	for _, st := range []string{
		"transform:scale(1000000);box-shadow:0 0 2000px red",
		"transform:scale(1000000);box-shadow:10px 10px 1000px 5px blue",
		"transform:scale(1e30);box-shadow:0 0 1e6px red",
	} {
		tr, _ := paintPlain(t, `<html><body style="margin:0"><div style="width:100px;height:100px;transform-origin:0 0;`+st+`"></div></body></html>`)
		if tr.err != nil {
			t.Errorf("%s: paint: %v", st, tr.err)
		}
	}
}
