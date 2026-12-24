package svg

import (
	"testing"

	"browser/gfx"
)

// TestRenderDocumentAreaCap: a requested size beyond the raster limits
// renders the whole picture scaled down (aspect ratio kept), never at the
// asked size nor at the 16384×16384 per-side cap (1 GiB).
func TestRenderDocumentAreaCap(t *testing.T) {
	doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#00f"/></svg>`)
	for _, sz := range [][2]int{{1 << 30, 1}, {100000, 50}, {-5, -5}} {
		img := RenderDocument(doc, sz[0], sz[1], nil)
		w, h := img.Rect.Dx(), img.Rect.Dy()
		if w*h != 0 && !gfx.RasterFits(w, h, gfx.MaxRasterSide, gfx.MaxRasterPixels) {
			t.Errorf("RenderDocument(%d, %d) = %d×%d: beyond the limits", sz[0], sz[1], w, h)
		}
	}
	// a long strip keeps its aspect ratio and content
	img := RenderDocument(doc, 100000, 50, nil)
	if img.Rect.Dx() != 16000 || img.Rect.Dy() != 8 {
		t.Errorf("100000×50 rendered at %v, want 16000×8 (scale 0.16)", img.Rect)
	}
	if got := img.RGBAAt(img.Rect.Dx()/2, 4); got.B != 255 || got.A != 255 {
		t.Errorf("strip centre pixel %v, want blue", got)
	}
	if img := RenderDocument(nil, 1<<30, 3, nil); img.Rect.Dx() != gfx.MaxRasterSide || img.Rect.Dy() != 1 {
		t.Errorf("nil document: %v", img.Rect)
	}
}

// TestConvolveMatrixHugeOrder: orders whose product wraps an int (and
// orders beyond int) are invalid, not a panic.
func TestConvolveMatrixHugeOrder(t *testing.T) {
	for _, order := range []string{"4611686018427387904 4", "4294967296", "1e300 1", "1025 1"} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("order=%q: panic %v", order, r)
				}
			}()
			render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"><filter id="f"><feConvolveMatrix order="`+order+`"/></filter><rect width="8" height="8" fill="red" filter="url(#f)"/></svg>`, 8, 8)
		}()
	}
}
