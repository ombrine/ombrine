package layout

import (
	"fmt"
	"image"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

type canvasRes struct {
	resource.Null
	img    *image.RGBA
	opaque bool
}

func (r *canvasRes) Canvas(*dom.Node) *image.RGBA { return r.img }
func (r *canvasRes) CanvasOpaque(*dom.Node) (bool, int, int) {
	if !r.opaque || r.img == nil {
		return false, 0, 0
	}
	return true, r.img.Rect.Dx(), r.img.Rect.Dy()
}

func TestCanvasOcclusionPixels(t *testing.T) {
	const page = `<body style="margin:0;background:#1e1e1e">
<div style="height:24px;background:#262626">header</div>
<div style="position:relative;margin:8px 16px;width:%[1]vpx;height:%[2]vpx;background:#000">
  <div style="position:absolute;inset:0;background:linear-gradient(90deg,#c33,#36c)"></div>
  <canvas id=c width=160 height=90 style="display:block;width:100%%;height:100%%;%[3]s"></canvas>
  <div style="position:absolute;left:12px;right:12px;bottom:0;height:16px;opacity:.5;background:#00f"></div>
</div></body>`

	for _, tc := range []struct {
		name  string
		w, h  float64
		extra string
		occl  bool
	}{
		{"opaque_exact", 160, 90, "", true},
		{"opaque_contain", 160, 120, "object-fit:contain", true},
		{"opacity_declines", 160, 90, "opacity:.8", false},
		{"rounded_declines", 160, 90, "border-radius:8px", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fmt.Sprintf(page, tc.w, tc.h, tc.extra)
			cr := &canvasRes{img: pattern(160, 90), opaque: true}
			doc := html.ParseString(src, html.ParseOptions{})
			tr := Layout(doc, style.NewResolver(doc), cr, Viewport{W: 240, H: 200, DPR: 1})
			regions := []geom.Rect{
				geom.RectXYWH(0, 0, 240, 200),
				geom.RectXYWH(15, 31, tc.w+2, tc.h+2),
				geom.RectXYWH(40, 50, 40, 40),
			}
			used := 0
			for _, r := range regions {
				paint := func(opaque bool) *image.RGBA {
					cr.opaque = opaque
					img := image.NewRGBA(image.Rect(0, 0, 240, 200))
					for i := range img.Pix {
						img.Pix[i] = 0x55
					}
					c := gfx.NewCanvas(img)
					c.ClipRect(r)
					n := occludedPaints.Load()
					tr.Paint(c, r)
					if occludedPaints.Load() != n {
						used++
					}
					return img
				}
				want, got := paint(false), paint(true)
				if md, n := maxDiff(got, want, 0); n != 0 {
					t.Errorf("region %v: occluded canvas paint differs: max %d, %d pixels", r, md, n)
				}
			}
			if tc.occl && used == 0 {
				t.Errorf("canvas occlusion never used")
			}
			if !tc.occl && used != 0 {
				t.Errorf("canvas occlusion used %d times, want 0", used)
			}
		})
	}
}
