package gfx

import (
	"image"
	"image/color"
	"testing"

	"browser/internal/geom"
)

func benchFull(b *testing.B, f func(c *Canvas)) {
	c, _ := newCanvas(1280, 800)
	c.FillRect(geom.RectXYWH(0, 0, 1280, 800), color.NRGBA{204, 204, 204, 255})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f(c)
	}
}

// BenchmarkClearRectFull clears a whole 1280×800 canvas (canvas apps clear
// every frame).
func BenchmarkClearRectFull(b *testing.B) {
	benchFull(b, func(c *Canvas) { c.ClearRect(geom.RectXYWH(0, 0, 1280, 800)) })
}

func BenchmarkClearRectFrac(b *testing.B) {
	benchFull(b, func(c *Canvas) { c.ClearRect(geom.RectXYWH(0.5, 0.5, 1279, 799)) })
}

func BenchmarkFillRectOpaqueFull(b *testing.B) {
	benchFull(b, func(c *Canvas) { c.FillRect(geom.RectXYWH(0, 0, 1280, 800), color.NRGBA{255, 255, 255, 255}) })
}

func BenchmarkFillRectAlphaFull(b *testing.B) {
	benchFull(b, func(c *Canvas) { c.FillRect(geom.RectXYWH(0, 0, 1280, 800), color.NRGBA{0, 0, 0, 26}) })
}

func BenchmarkDrawImage1to1(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	for i := range src.Pix {
		src.Pix[i] = uint8(i)
	}
	for i := 3; i < len(src.Pix); i += 4 {
		src.Pix[i] = 255
	}
	benchFull(b, func(c *Canvas) {
		c.DrawImage(src, geom.RectXYWH(0, 0, 1280, 800), geom.RectXYWH(0, 0, 1280, 800), true)
	})
}

func BenchmarkDrawImage1to1Alpha(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	for i := range src.Pix {
		src.Pix[i] = uint8(i) & 0x7f
	}
	benchFull(b, func(c *Canvas) {
		c.DrawImage(src, geom.RectXYWH(0, 0, 1280, 800), geom.RectXYWH(0, 0, 1280, 800), true)
	})
}

func TestSrcOverSolidRunMatchesPerPixel(t *testing.T) {
	rnd := uint32(1)
	next := func() uint8 { rnd = rnd*1664525 + 1013904223; return uint8(rnd >> 24) }
	for iter := 0; iter < 200; iter++ {
		a := next()
		c := premul{mul255(uint32(next()), uint32(a)), mul255(uint32(next()), uint32(a)), mul255(uint32(next()), uint32(a)), a}
		n := 1 + int(next())%37
		dst := make([]uint8, 4*n)
		for i := range dst {
			dst[i] = next()
		}
		want := append([]uint8(nil), dst...)
		s := unpack4(c[:])
		for i := 0; i < n; i++ {
			d := want[4*i : 4*i+4]
			pack4(d, s+mul4(unpack4(d), 255-uint64(a)))
		}
		srcOverSolidRun(dst, c, n)
		for i := range dst {
			if dst[i] != want[i] {
				t.Fatalf("iter %d: byte %d = %d, want %d (color %v)", iter, i, dst[i], want[i], c)
			}
		}
	}
}

func TestClearSpanMatchesGeneric(t *testing.T) {
	rnd := uint32(7)
	next := func() uint8 { rnd = rnd*1664525 + 1013904223; return uint8(rnd >> 24) }
	for iter := 0; iter < 200; iter++ {
		n := 1 + int(next())%40
		dst := make([]uint8, 4*n)
		for i := range dst {
			dst[i] = next()
		}
		m := make([]uint8, n)
		for i := range m {
			switch next() % 3 {
			case 0:
				m[i] = 0
			case 1:
				m[i] = 255
			default:
				m[i] = next()
			}
		}
		want := append([]uint8(nil), dst...)
		blendGeneric(Clear, want, premul{}, nil, m, n)
		clearSpan(dst, m, n)
		for i := range dst {
			if dst[i] != want[i] {
				t.Fatalf("iter %d: byte %d = %d, want %d", iter, i, dst[i], want[i])
			}
		}
	}
}

// TestClearRectFastMatchesGeneric checks the direct clearRect path against
// the coverage path for integral, near-integral and fractional rectangles
// under translations, scales and rectangular clips.
func TestClearRectFastMatchesGeneric(t *testing.T) {
	rects := []geom.Rect{
		geom.RectXYWH(0, 0, 64, 48), geom.RectXYWH(3, 5, 20, 11), geom.RectXYWH(-10, -10, 30, 30),
		geom.RectXYWH(10, 10, -5, -7), geom.RectXYWH(2.5, 3, 10, 10), geom.RectXYWH(1.0000001, 2, 9.9999999, 3),
		geom.RectXYWH(60, 40, 100, 100), geom.RectXYWH(5, 5, 0.25, 10),
	}
	mats := []geom.Matrix{geom.Identity, geom.Translate(1, 2), geom.Translate(0.5, 0), geom.Scale(2, 0.5), geom.Scale(-1, 1).Mul(geom.Translate(-40, 0))}
	clips := []*geom.Rect{nil, {Min: geom.Point{X: 4, Y: 6}, Max: geom.Point{X: 30, Y: 20}}, {Min: geom.Point{X: 4.5, Y: 6}, Max: geom.Point{X: 30, Y: 20}}}
	fill := func(img *image.RGBA) {
		for i := range img.Pix {
			img.Pix[i] = uint8(i*7) | 0x80
		}
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	for ri, r := range rects {
		for mi, m := range mats {
			for ci, cl := range clips {
				a, ai := newCanvas(64, 48)
				b, bi := newCanvas(64, 48)
				fill(ai)
				fill(bi)
				for _, c := range []*Canvas{a, b} {
					if cl != nil {
						c.ClipRect(*cl)
					}
					c.SetTransform(m)
				}
				a.ClearRect(r)
				saved := b.st
				b.st.alpha, b.st.op = 1, Clear
				b.FillRect(r, color.NRGBA{0, 0, 0, 255})
				b.st = saved
				for i := range ai.Pix {
					if ai.Pix[i] != bi.Pix[i] {
						t.Fatalf("rect %d mat %d clip %d: byte %d (px %d,%d) = %d, want %d", ri, mi, ci, i, (i/4)%64, i/4/64, ai.Pix[i], bi.Pix[i])
					}
				}
			}
		}
	}
}
