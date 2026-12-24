package gfx

import (
	"fmt"
	"image"
	"testing"

	"browser/internal/geom"
)

func clipRoundRect(x, y, w, h, r float64) *Path {
	p := new(Path)
	p.MoveTo(x+r, y)
	p.LineTo(x+w-r, y)
	p.QuadTo(x+w, y, x+w, y+r)
	p.LineTo(x+w, y+h-r)
	p.QuadTo(x+w, y+h, x+w-r, y+h)
	p.LineTo(x+r, y+h)
	p.QuadTo(x, y+h, x, y+h-r)
	p.LineTo(x, y+r)
	p.QuadTo(x, y, x+r, y)
	p.Close()
	return p
}

func sameClipPixels(t *testing.T, what string, got, want *image.RGBA) {
	t.Helper()
	for i := range want.Pix {
		if got.Pix[i] != want.Pix[i] {
			t.Fatalf("%s: pixel byte %d is %d, unshared canvas %d", what, i, got.Pix[i], want.Pix[i])
		}
	}
}

// A rectangle clip path takes the mask-free rectangle paths and paints
// what the generic rasterizer paints: the same rectangle with its top
// edge split in two (horizontal edges add no coverage) is not recognized.
func TestClipPathRect(t *testing.T) {
	rect := func(x0, y0, x1, y1 float64, down, split, back bool) *Path {
		p := new(Path)
		p.MoveTo(x0, y0)
		if down {
			p.LineTo(x0, y1)
			p.LineTo(x1, y1)
			p.LineTo(x1, y0)
		} else {
			if split {
				p.LineTo((x0+x1)/2, y0)
			}
			p.LineTo(x1, y0)
			p.LineTo(x1, y1)
			p.LineTo(x0, y1)
		}
		if back {
			p.LineTo(x0, y0)
		}
		p.Close()
		return p
	}
	if _, n := pathRects(rect(1, 2, 3, 4, false, true, false)); n != 0 {
		t.Fatal("split rectangle recognized")
	}
	for _, m := range []geom.Matrix{
		{A: 1, D: 1},
		{A: 2.625, D: 2.625, E: 0.3, F: -1.7},
		{A: -1.5, D: 1.25, E: 300, F: 4.5},
	} {
		for _, r := range [][4]float64{{10, 12, 90, 70}, {10.3, 12.6, 90.45, 70.1}, {-20, -5.5, 400, 300}} {
			for _, round := range []bool{false, true} {
				paint := func(p *Path) *image.RGBA {
					img := image.NewRGBA(image.Rect(0, 0, 200, 160))
					c := NewCanvas(img)
					c.SetTransform(m)
					if round {
						c.ClipPath(clipRoundRect(15, 15, 80, 60, 14), NonZero)
					}
					c.ClipPath(p, EvenOdd)
					c.FillRect(geom.Rect{Max: geom.Pt(400, 300)}, SolidRGBA(20, 120, 220, 255))
					return img
				}
				want := paint(rect(r[0], r[1], r[2], r[3], false, true, false))
				for _, v := range []struct{ down, back bool }{{false, false}, {true, false}, {false, true}} {
					p := rect(r[0], r[1], r[2], r[3], v.down, false, v.back)
					if _, n := pathRects(p); n != 1 {
						t.Fatalf("rectangle %v (down %v, back %v) not recognized", r, v.down, v.back)
					}
					sameClipPixels(t, fmt.Sprintf("m %v rect %v round %v %+v", m, r, round, v), paint(p), want)
				}
				pr := new(Path)
				pr.Rect(r[0], r[1], r[2]-r[0], r[3]-r[1])
				if _, n := pathRects(pr); n != 1 {
					t.Fatal("Path.Rect not recognized")
				}
			}
		}
	}
}

// A clip path of several rectangles (a repaint's dirty regions) takes
// clipRectAA's row bands, with the same pixels as the generic rasterizer,
// also when the rectangles overlap (both fill rules) and inside a curved
// clip (generic: the bands need an unmasked clip).
func TestClipPathRects(t *testing.T) {
	rects := [][4]float64{{10, 12, 60, 40}, {30.5, 20.25, 90, 70.75}, {5, 80, 150, 81.5}, {100.2, 5.1, 140, 120}}
	build := func(split bool) *Path {
		p := new(Path)
		for i, r := range rects {
			if split && i == 0 {
				p.MoveTo(r[0], r[1])
				p.LineTo((r[0]+r[2])/2, r[1])
				p.LineTo(r[2], r[1])
				p.LineTo(r[2], r[3])
				p.LineTo(r[0], r[3])
				p.Close()
				continue
			}
			p.Rect(r[0], r[1], r[2]-r[0], r[3]-r[1])
		}
		return p
	}
	if _, n := pathRects(build(false)); n != len(rects) {
		t.Fatalf("pathRects found %d rectangles, want %d", n, len(rects))
	}
	for _, m := range []geom.Matrix{{A: 1, D: 1}, {A: 2.625, D: 2.625, E: 0.3, F: -1.7}, {A: 1.5, D: -1.25, E: 3, F: 190.5}} {
		for _, rule := range []FillRule{NonZero, EvenOdd} {
			for _, outer := range []int{0, 1, 2} {
				paint := func(p *Path) *image.RGBA {
					img := image.NewRGBA(image.Rect(0, 0, 400, 300))
					c := NewCanvas(img)
					c.SetTransform(m)
					switch outer {
					case 1:
						c.ClipRect(geom.Rect{Min: geom.Pt(12.5, 8.25), Max: geom.Pt(130, 75.5)})
					case 2:
						c.ClipPath(clipRoundRect(15, 15, 80, 60, 14), NonZero)
					}
					c.ClipPath(p, rule)
					c.FillRect(geom.Rect{Max: geom.Pt(400, 300)}, SolidRGBA(220, 40, 90, 255))
					return img
				}
				name := fmt.Sprintf("m %v rule %v outer %d", m, rule, outer)
				sameClipPixels(t, name, paint(build(false)), paint(build(true)))
			}
		}
	}
	many := new(Path)
	for i := 0; i <= maxClipRects; i++ {
		many.Rect(float64(i), 0, 0.5, 10)
	}
	if _, n := pathRects(many); n != 0 {
		t.Fatalf("pathRects took %d rectangles, bound %d", n, maxClipRects)
	}
}
