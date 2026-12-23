package gfx

import (
	"fmt"
	"image"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

// Painting inside a union of disjoint pixel rectangles with one clip path
// gives the pixels of painting the same drawing once per rectangle (or
// group of rectangles), each clipped to its own part: embedders repaint
// far-apart damage regions separately (engine damage.go) so that effect
// layers cover each region rather than their bounding box. Nested layers
// with blend modes and opacity, masks, images, gradients and rounded
// shapes, directly and in parallel stripes.
func TestClipRegionsSeparately(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	src := randPremulImage(rng, 60, 40)
	for iter := 0; iter < 60; iter++ {
		var rects []image.Rectangle
		for i := 0; i < 2+rng.Intn(4); i++ {
			r := image.Rect(0, 0, 1+rng.Intn(120), 1+rng.Intn(80)).Add(image.Pt(rng.Intn(300), rng.Intn(220)))
			ok := true
			for _, o := range rects {
				if r.Overlaps(o) {
					ok = false
				}
			}
			if ok {
				rects = append(rects, r)
			}
		}
		type op struct {
			kind     int
			r        geom.Rect
			col      Solid
			blend    CompositeOp
			opacity  float64
			rounded  bool
			maskRect image.Rectangle
		}
		var ops []op
		for i := 0; i < 12; i++ {
			o := op{kind: rng.Intn(5), r: geom.RectXYWH(rng.Float64()*350-20, rng.Float64()*260-20, 5+rng.Float64()*200, 5+rng.Float64()*150),
				col: SolidRGBA(uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(80+rng.Intn(176))), opacity: 0.2 + 0.8*rng.Float64(),
				blend: []CompositeOp{SourceOver, SourceOver, Multiply, Screen, Luminosity}[rng.Intn(5)], rounded: rng.Intn(2) == 0}
			if rng.Intn(4) == 0 {
				o.maskRect = image.Rect(rng.Intn(200), rng.Intn(150), 100+rng.Intn(300), 80+rng.Intn(220))
			}
			ops = append(ops, o)
		}
		scale := []float64{1, 1.5, 2}[rng.Intn(3)]
		bg := randPremulImage(rng, 400, 300)
		for i := 3; i < len(bg.Pix); i += 4 {
			bg.Pix[i] = 255 // an opaque page
		}
		paint := func(img *image.RGBA, clip []image.Rectangle, workers int) {
			c := NewCanvas(img)
			c.BeginParallel(workers)
			if len(clip) == 1 {
				r := clip[0]
				c.ClipRect(geom.Rect{Min: geom.Pt(float64(r.Min.X), float64(r.Min.Y)), Max: geom.Pt(float64(r.Max.X), float64(r.Max.Y))})
			} else {
				var p Path
				for _, r := range clip {
					p.Rect(float64(r.Min.X), float64(r.Min.Y), float64(r.Dx()), float64(r.Dy()))
				}
				c.ClipPath(&p, NonZero)
			}
			c.SetTransform(geom.Scale(scale, scale))
			depth := 0
			for _, o := range ops {
				switch o.kind {
				case 0:
					var m *image.Alpha
					if !o.maskRect.Empty() {
						m = image.NewAlpha(o.maskRect)
						for i := range m.Pix {
							m.Pix[i] = uint8(i * 7)
						}
					}
					c.PushLayerWith(LayerOptions{Opacity: o.opacity, Op: o.blend, Mask: m})
					depth++
				case 1:
					if depth > 0 {
						c.PopLayer()
						depth--
					}
				case 2:
					if o.rounded {
						var p Path
						p.RoundRect(o.r.Min.X, o.r.Min.Y, o.r.W(), o.r.H(), CornerRadii{{X: 9, Y: 9}, {X: 3, Y: 12}, {X: 20, Y: 5}, {}})
						c.Fill(&p, NonZero, o.col)
					} else {
						c.FillRect(o.r, o.col)
					}
				case 3:
					g := NewLinearGradient(o.r.Min.X, o.r.Min.Y, o.r.Max.X, o.r.Max.Y)
					g.AddColorStop(0, o.col)
					g.AddColorStop(1, SolidRGBA(0, 0, 80, 200))
					c.FillRect(o.r, g)
				case 4:
					c.DrawImageFilter(src, geom.RectXYWH(0, 0, 60, 40), o.r, FilterBilinear)
				}
			}
			for ; depth > 0; depth-- {
				c.PopLayer()
			}
			c.Flush()
		}
		fresh := func() *image.RGBA {
			img := image.NewRGBA(bg.Rect)
			copy(img.Pix, bg.Pix)
			return img
		}
		want := fresh()
		paint(want, rects, 1)
		for _, workers := range []int{1, 8} {
			got := fresh()
			// the first rectangle alone, the others together
			paint(got, rects[:1], workers)
			if len(rects) > 1 {
				paint(got, rects[1:], workers)
			}
			for i := range want.Pix {
				if want.Pix[i] != got.Pix[i] {
					t.Fatalf("%s: byte %d (x %d y %d) differs: %d vs %d", fmt.Sprintf("iter %d workers %d", iter, workers), i, (i/4)%want.Stride, i/want.Stride, want.Pix[i], got.Pix[i])
				}
			}
		}
	}
}
