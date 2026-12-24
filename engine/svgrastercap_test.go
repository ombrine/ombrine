package engine

import (
	"image/color"
	"net/url"
	"testing"

	"browser/dom"
	"browser/gfx"
)

// TestSVGRasterHugeCSSSize: CSS sizes and transforms that ask for SVG
// image rasters of billions of device pixels (re-audit P1: a background
// with background-size 1e6 px and an <img> of 1e6 px, both under
// scale(3600)) get rasters within the gfx limits, admitted through the
// image budget before they are allocated: with a 4 MiB page budget the
// raster is rendered smaller (not cached) and drawn scaled, and the page
// stays within its budget.
func TestSVGRasterHugeCSSSize(t *testing.T) {
	old := pageImageBudget.Load()
	pageImageBudget.Store(4 << 20)
	t.Cleanup(func() { pageImageBudget.Store(old) })
	svgURL := "data:image/svg+xml," + url.PathEscape(paintCacheSVG)
	blue := color.RGBA{0, 0, 255, 255}
	for name, body := range map[string]string{
		"background": `<div style="width:1px;height:1px;transform:scale(3600);transform-origin:0 0;
			background:url('` + svgURL + `') no-repeat 0 0/1000000px 1000000px"></div>`,
		"img": `<img src="` + svgURL + `" style="display:block;width:1000000px;height:1000000px;
			transform:scale(3600);transform-origin:0 0">`,
	} {
		t.Run(name, func(t *testing.T) {
			u := imgServer(t, `<!doctype html><style>body{margin:0}</style>`+body, nil)
			tp := newTestPage(t, false)
			tp.load(u + "/p")
			if got := tp.pixel(100, 100); got != blue {
				t.Errorf("pixel %v, want the SVG's blue drawn scaled", got)
			}
			tp.do(func(d *Doc) {
				for k := range d.ds.pcache.svgs {
					if !gfx.RasterFits(k.w, k.h, gfx.MaxRasterSide, gfx.MaxRasterPixels) {
						t.Errorf("cached SVG raster %d×%d beyond the limits", k.w, k.h)
					}
				}
				if pg, _, _ := d.ds.p.imageBudgetStats(); pg < 0 || pg > 4<<20 {
					t.Errorf("page image bytes %d outside [0, 4 MiB]", pg)
				}
			})
		})
	}
}

// TestSVGRasterSizeRefit: engine's svgRaster refits a size beyond the
// limits itself (whatever the caller asks), and a raster that does not fit
// the page budget is rendered smaller, never allocated at the asked size.
func TestSVGRasterSizeRefit(t *testing.T) {
	svgURL := "data:image/svg+xml," + url.PathEscape(paintCacheSVG)
	u := imgServer(t, `<!doctype html><img id=s src="`+svgURL+`">`, nil)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.do(func(d *Doc) {
		var doc *dom.Document
		for _, e := range d.ds.images {
			if e.svg != nil {
				doc = e.svg
			}
		}
		if doc == nil {
			t.Fatal("SVG image not loaded")
		}
		// 1 MiB free in the page budget
		old := pageImageBudget.Load()
		pageImageBudget.Store(d.ds.p.mem.imgBytes.Load() + 1<<20)
		defer pageImageBudget.Store(old)
		for _, sz := range [][2]int{{1 << 40, 1 << 40}, {1 << 62, 3}, {2048, 2048}, {-1, 5}, {0, 0}} {
			r := d.ds.svgRaster(doc, sz[0], sz[1])
			switch {
			case sz[0] <= 0 || sz[1] <= 0:
				if r != nil {
					t.Errorf("svgRaster(%d, %d) = %v, want nil", sz[0], sz[1], r.Rect)
				}
			case r == nil:
				t.Errorf("svgRaster(%d, %d) = nil, want a reduced raster", sz[0], sz[1])
			case !gfx.RasterFits(r.Rect.Dx(), r.Rect.Dy(), gfx.MaxRasterSide, gfx.MaxRasterPixels) || len(r.Pix) > 1<<20:
				t.Errorf("svgRaster(%d, %d) = %v (%d bytes): beyond the limits or the budget", sz[0], sz[1], r.Rect, len(r.Pix))
			}
		}
	})
}
