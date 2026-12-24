package windows

import (
	"image"

	"browser/internal/brand"
)

// iconPixels resamples src to n×n (box filter when shrinking, nearest
// when enlarging) and returns straight-alpha BGRA pixels, top-down.
func iconPixels(src image.Image, n int) []byte {
	b := src.Bounds()
	out := make([]byte, n*n*4)
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return out
	}
	for y := 0; y < n; y++ {
		y0 := b.Min.Y + y*sh/n
		y1 := max(b.Min.Y+(y+1)*sh/n, y0+1)
		for x := 0; x < n; x++ {
			x0 := b.Min.X + x*sw/n
			x1 := max(b.Min.X+(x+1)*sw/n, x0+1)
			var r, g, bl, a, cnt uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA() // premultiplied, 16-bit
					r += uint64(cr)
					g += uint64(cg)
					bl += uint64(cb)
					a += uint64(ca)
					cnt++
				}
			}
			r, g, bl, a = r/cnt, g/cnt, bl/cnt, a/cnt
			o := (y*n + x) * 4
			if a > 0 {
				out[o+0] = uint8(min(255, bl*255/a))
				out[o+1] = uint8(min(255, g*255/a))
				out[o+2] = uint8(min(255, r*255/a))
			}
			out[o+3] = uint8(a >> 8)
		}
	}
	return out
}

// defaultIconPixels returns the built-in icon, the product logo, at size
// n as straight-alpha BGRA: the logo's own rendering when n is one of
// its sizes (16 = the dedicated small drawing, 24, 32, 48, 64, ...), else
// the next larger one scaled down.
func defaultIconPixels(n int) []byte {
	src := brand.IconAtLeast(n)
	if src == nil {
		return make([]byte, n*n*4)
	}
	return iconPixels(src, n)
}
