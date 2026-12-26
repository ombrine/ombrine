package gfx

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"browser/internal/geom"
)

func TestSrcOverSpanSWARMatchesScalar(t *testing.T) {
	for _, n := range []int{1, 2, 3, 7, 8, 9, 15, 16, 17, 31, 32, 33, 64, 67} {
		src := make([]byte, 4*n)
		dstBase := make([]byte, 4*n)
		for i := 0; i < n; i++ {
			a := uint8(255)
			if i%13 == 4 {
				a = 0
			} else if i%11 == 3 {
				a = uint8(50 + (i*19)%200)
			}
			src[4*i] = uint8((i * 17) % int(max(a, 1)))
			src[4*i+1] = uint8((i * 31) % int(max(a, 1)))
			src[4*i+2] = uint8((i * 47) % int(max(a, 1)))
			src[4*i+3] = a
			dstBase[4*i], dstBase[4*i+1], dstBase[4*i+2], dstBase[4*i+3] = uint8(i*5), uint8(i*9), uint8(i*13), 255
		}
		got := append([]byte(nil), dstBase...)
		want := append([]byte(nil), dstBase...)

		spanRuns = true
		srcOverSpan(got, src, nil, n)
		spanRuns = false
		srcOverSpan(want, src, nil, n)
		spanRuns = true

		if !bytes.Equal(got, want) {
			t.Fatalf("n=%d: SWAR srcOverSpan diverged from scalar path", n)
		}
	}
}

func TestFillRectSolidFastMatchesGeneric(t *testing.T) {
	cases := []struct {
		name string
		clip geom.Rect
		rect geom.Rect
		col  color.NRGBA
		ga   float64
	}{
		{"opaque_exact", geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(8, 12, 40, 30), color.NRGBA{30, 40, 50, 255}, 1},
		{"opaque_larger_than_clip", geom.RectXYWH(10, 10, 32, 24), geom.RectXYWH(-5.3, -2.7, 100.4, 80.9), color.NRGBA{17, 17, 17, 255}, 1},
		{"translucent_exact", geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(4, 6, 48, 40), color.NRGBA{200, 100, 50, 128}, 0.75},
		{"fractional_inside_clip", geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(4.5, 6.25, 40.5, 30.75), color.NRGBA{90, 180, 240, 255}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bg := image.NewRGBA(image.Rect(0, 0, 64, 64))
			for i := 0; i < len(bg.Pix); i += 4 {
				bg.Pix[i], bg.Pix[i+1], bg.Pix[i+2], bg.Pix[i+3] = 20, 60, 100, 255
			}
			got := image.NewRGBA(bg.Rect)
			copy(got.Pix, bg.Pix)
			cg := NewCanvas(got)
			cg.ClipRect(tc.clip)
			cg.SetGlobalAlpha(tc.ga)
			cg.FillRect(tc.rect, tc.col)

			want := image.NewRGBA(bg.Rect)
			copy(want.Pix, bg.Pix)
			cw := NewCanvas(want)
			cw.ClipRect(tc.clip)
			cw.SetGlobalAlpha(tc.ga)
			if cv, ok := cw.rectCoverage(cw.st.ctm.TransformRect(tc.rect)); ok {
				cw.paint(cv, tc.col)
			}

			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("FillRect fast path diverged from generic rectCoverage path")
			}
		})
	}
}
