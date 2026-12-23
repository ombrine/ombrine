package gfx

import (
	"image"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

// Painting is invariant under whole-pixel vertical translation: the
// engine's tile cache paints a band with a translated canvas and must get
// the pixels a direct paint of the viewport gets (fills, rect and rounded
// clips, smoothed image draws).
func TestPaintTranslationInvariant(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	rr := CornerRadii{{X: 8, Y: 8}, {X: 8, Y: 8}, {X: 8, Y: 8}, {X: 8, Y: 8}}
	for i := 0; i < 300; i++ {
		src := image.NewRGBA(image.Rect(0, 0, 20+rng.Intn(300), 20+rng.Intn(300)))
		rng.Read(src.Pix)
		for k := 3; k < len(src.Pix); k += 4 {
			src.Pix[k] = 255
		}
		x, y := rng.Float64()*50, rng.Float64()*50+20
		w, h := rng.Float64()*60+5, rng.Float64()*60+5
		const dy = 256
		a := image.NewRGBA(image.Rect(0, 0, 128, 128))
		b := image.NewRGBA(image.Rect(0, 0, 128, 128))
		ca, cb := NewCanvas(a), NewCanvas(b)
		cb.SetTransform(geom.Matrix{A: 1, D: 1, F: -dy})
		r := geom.RectXYWH(x, y, w, h)
		at := func(r geom.Rect) geom.Rect { return geom.Rect{Min: geom.Pt(r.Min.X, r.Min.Y+dy), Max: geom.Pt(r.Max.X, r.Max.Y+dy)} }
		ca.FillRect(r, SolidRGBA(255, 0, 0, 255))
		cb.FillRect(at(r), SolidRGBA(255, 0, 0, 255))
		cr := geom.RectXYWH(x+rng.Float64()*5, y+rng.Float64()*5, w-rng.Float64()*10, h-rng.Float64()*10)
		ca.ClipRect(cr)
		cb.ClipRect(at(cr))
		if i%2 == 0 {
			p, q := NewPath(), NewPath()
			p.RoundRect(x+1.3, y+0.7, w-2, h-2, rr)
			q.RoundRect(x+1.3, y+0.7+dy, w-2, h-2, rr)
			ca.ClipPath(p, NonZero)
			cb.ClipPath(q, NonZero)
		}
		sr := geom.RectXYWH(0, 0, float64(src.Rect.Dx()), float64(src.Rect.Dy()))
		dr := geom.RectXYWH(x+rng.Float64()*3, y+rng.Float64()*3, w, h)
		ca.DrawImage(src, sr, dr, true)
		cb.DrawImage(src, sr, at(dr), true)
		p, q := NewPath(), NewPath()
		p.RoundRect(x, y, w, h, rr)
		q.RoundRect(x, y+dy, w, h, rr)
		ca.Fill(p, NonZero, SolidRGBA(0, 128, 0, 128))
		cb.Fill(q, NonZero, SolidRGBA(0, 128, 0, 128))
		for k := range a.Pix {
			if a.Pix[k] != b.Pix[k] {
				t.Fatalf("case %d: pixel %d differs: %v vs %v", i, k/4, a.Pix[k], b.Pix[k])
			}
		}
	}
}
