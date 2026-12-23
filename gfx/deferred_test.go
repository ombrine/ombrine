package gfx

import (
	"image"
	"image/color"
	"math"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

// deferredScene draws a random scene exercising every recorded operation.
func deferredScene(c *Canvas, rng *rand.Rand, n int, src *image.RGBA) {
	W, H := float64(c.base.Rect.Dx()), float64(c.base.Rect.Dy())
	col := func() color.NRGBA {
		return color.NRGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256))}
	}
	rect := func() geom.Rect {
		x, y := rng.Float64()*W*1.2-W*0.1, rng.Float64()*H*1.2-H*0.1
		return geom.RectXYWH(x, y, rng.Float64()*W/2+1, rng.Float64()*H/2+1)
	}
	paint := func() Paint {
		switch rng.Intn(6) {
		case 0:
			g := NewLinearGradient(rng.Float64()*W, 0, rng.Float64()*W, H)
			g.AddColorStop(0, col())
			g.AddColorStop(1, col())
			return g
		case 1:
			g := NewRadialGradient(W/2, H/2, 2, W/3, H/3, W/2)
			g.AddColorStop(0, col())
			g.AddColorStop(0.6, col())
			g.AddColorStop(1, col())
			return g
		case 2:
			p := NewPattern(src, Repeat)
			p.Transform = geom.Scale(1.5, 0.7)
			return p
		}
		return col()
	}
	depth := 0
	for i := 0; i < n; i++ {
		k := rng.Intn(16)
		if sceneTrace != nil {
			sceneTrace(k)
		}
		switch k {
		case 0:
			c.Save()
			depth++
		case 1:
			if depth > 0 {
				c.Restore()
				depth--
			}
		case 2:
			switch rng.Intn(3) {
			case 0:
				c.Translate(rng.Float64()*20-10, rng.Float64()*20-10)
			case 1:
				c.Rotate(rng.Float64() - 0.5)
			case 2:
				c.SetTransform(geom.Scale(1+rng.Float64(), 1+rng.Float64()))
			}
		case 3:
			c.ClipRect(rect())
		case 4:
			p := &Path{}
			r := rect()
			p.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), CornerRadii{{X: 9, Y: 9}, {X: 9, Y: 9}, {X: 9, Y: 9}, {X: 9, Y: 9}})
			c.ClipPath(p, NonZero)
		case 5:
			c.SetGlobalAlpha(rng.Float64())
		case 6:
			ops := []CompositeOp{SourceOver, SourceOver, Multiply, Screen, SourceAtop, DestinationOver, Lighter, Xor, SourceIn, Copy, DestinationIn}
			c.SetCompositeOp(ops[rng.Intn(len(ops))])
		case 7:
			if rng.Intn(3) == 0 {
				c.SetShadow(Shadow{OffsetX: rng.Float64()*10 - 5, OffsetY: rng.Float64() * 8, Blur: rng.Float64() * 12, Color: col()})
			} else {
				c.SetShadow(Shadow{})
			}
		case 8:
			if c.LayerDepth() < 4 {
				var m *image.Alpha
				if rng.Intn(2) == 0 {
					r := rect()
					p := &Path{}
					p.Circle(r.Min.X, r.Min.Y, r.W()/2)
					m = RasterizeMask(p, geom.Identity, NonZero, image.Rect(0, 0, int(W), int(H)))
				}
				c.PushLayerWith(LayerOptions{Opacity: rng.Float64(), Op: []CompositeOp{SourceOver, Multiply, Screen}[rng.Intn(3)], Mask: m})
			}
		case 9:
			if rng.Intn(3) == 0 {
				// a filter: reads and rewrites the layer (or the base)
				img := c.Target()
				for i := range img.Pix {
					img.Pix[i] /= 2
				}
			}
			c.PopLayer()
		case 10:
			p := &Path{}
			r := rect()
			p.Ellipse(r.Min.X, r.Min.Y, r.W()/2, r.H()/2, rng.Float64(), 0, 2*math.Pi, false)
			p.Close()
			c.Fill(p, FillRule(rng.Intn(2)), paint())
		case 11:
			p := &Path{}
			p.MoveTo(rng.Float64()*W, rng.Float64()*H)
			p.CubicTo(rng.Float64()*W, rng.Float64()*H, rng.Float64()*W, rng.Float64()*H, rng.Float64()*W, rng.Float64()*H)
			var dash []float64
			if rng.Intn(2) == 0 {
				dash = []float64{5, 3}
			}
			c.Stroke(p, StrokeStyle{Width: rng.Float64() * 8, Join: LineJoin(rng.Intn(3)), Cap: LineCap(rng.Intn(3)), MiterLimit: 10, Dash: dash}, paint())
		case 12, 13:
			c.FillRect(rect(), paint())
		case 14:
			r := rect()
			c.DrawImageFilter(src, geom.RectXYWH(1, 2, 30, 20), r, Filter(rng.Intn(3)))
		case 15:
			switch rng.Intn(3) {
			case 0:
				c.ClearRect(rect())
			case 1:
				r := rect()
				p := &Path{}
				p.Circle(r.Min.X, r.Min.Y, 20)
				m := RasterizeMask(p, geom.Identity, NonZero, image.Rect(int(r.Min.X)-25, int(r.Min.Y)-25, int(r.Min.X)+25, int(r.Min.Y)+25))
				c.FillMask(m, rng.Intn(9)-4, rng.Intn(9)-4, paint())
			case 2:
				c.StrokeRect(rect(), StrokeStyle{Width: 3}, col())
			}
		}
	}
}

var sceneTrace func(int)

func deferredSrc() *image.RGBA {
	src := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 40; x++ {
			a := uint8(128 + x*3)
			src.Pix[src.PixOffset(x, y)+0] = uint8(x*6) * a / 255
			src.Pix[src.PixOffset(x, y)+1] = uint8(y*8) * a / 255
			src.Pix[src.PixOffset(x, y)+2] = 90 * a / 255
			src.Pix[src.PixOffset(x, y)+3] = a
		}
	}
	return src
}

// TestDeferredMatchesDirect compares deferred, striped rendering with
// direct rendering of random scenes.
func TestDeferredMatchesDirect(t *testing.T) {
	old := minParallelCost
	minParallelCost = 0
	defer func() { minParallelCost = old }()
	src := deferredSrc()
	worst, diffs := 0, 0
	for seed := int64(0); seed < 500; seed++ {
		w, h := 160+int(seed%7)*13, 140+int(seed%5)*29
		a := image.NewRGBA(image.Rect(0, 0, w, h))
		b := image.NewRGBA(image.Rect(0, 0, w, h))
		ca, cb := NewCanvas(a), NewCanvas(b)
		deferredScene(ca, rand.New(rand.NewSource(seed)), 120, src)
		cb.BeginParallel(4)
		deferredScene(cb, rand.New(rand.NewSource(seed)), 120, src)
		if seed%3 == 0 {
			_ = cb.Target() // switches to direct mode midway (at the end here)
		}
		cb.Flush()
		if cb.Recording() {
			t.Fatal("still recording after Flush")
		}
		if ca.SaveDepth() != cb.SaveDepth() || ca.LayerDepth() != cb.LayerDepth() || ca.Transform() != cb.Transform() {
			t.Fatalf("seed %d: state differs", seed)
		}
		for i := range a.Pix {
			if d := int(a.Pix[i]) - int(b.Pix[i]); d != 0 {
				diffs++
				if d < 0 {
					d = -d
				}
				worst = max(worst, d)
			}
		}
	}
	t.Logf("differing channels: %d, worst %d", diffs, worst)
	if diffs > 0 {
		t.Fatalf("deferred rendering differs: %d channels, worst %d", diffs, worst)
	}
}

// TestDeferredTargetMidway reads the target while recording with layers
// open: the canvas must rasterize, adopt real layers and continue directly.
func TestDeferredTargetMidway(t *testing.T) {
	a := image.NewRGBA(image.Rect(0, 0, 200, 200))
	b := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw := func(c *Canvas, read bool) {
		c.FillRect(geom.RectXYWH(10, 10, 150, 150), color.NRGBA{200, 0, 0, 255})
		c.PushLayer(0.5)
		c.FillRect(geom.RectXYWH(50, 50, 100, 100), color.NRGBA{0, 0, 200, 255})
		if read {
			tg := c.Target()
			if tg == c.base || tg.Rect.Empty() {
				t.Fatal("Target did not return the layer")
			}
		}
		c.FillRect(geom.RectXYWH(80, 20, 30, 170), color.NRGBA{0, 200, 0, 255})
		c.PopLayer()
	}
	ca, cb := NewCanvas(a), NewCanvas(b)
	draw(ca, false)
	cb.BeginParallel(4)
	draw(cb, true)
	if !cb.Recording() {
		t.Fatal("recording did not resume after the layer was popped")
	}
	cb.Flush()
	if cb.Recording() {
		t.Fatal("still recording after Flush")
	}
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			t.Fatalf("pixel %d differs: %d vs %d", i, a.Pix[i], b.Pix[i])
		}
	}
}

// TestLazyClipMatchesEager compares lazy path clips with eagerly
// rasterized ones on random scenes.
func TestLazyClipMatchesEager(t *testing.T) {
	old := lazyMinArea
	defer func() { lazyMinArea = old }()
	src := deferredSrc()
	diffs, worst := 0, 0
	for seed := int64(0); seed < 200; seed++ {
		w, h := 220, 180
		a := image.NewRGBA(image.Rect(0, 0, w, h))
		b := image.NewRGBA(image.Rect(0, 0, w, h))
		lazyMinArea = 1 << 62
		deferredScene(NewCanvas(a), rand.New(rand.NewSource(seed)), 150, src)
		lazyMinArea = 1
		deferredScene(NewCanvas(b), rand.New(rand.NewSource(seed)), 150, src)
		for i := range a.Pix {
			if d := int(a.Pix[i]) - int(b.Pix[i]); d != 0 {
				diffs++
				worst = max(worst, d, -d)
			}
		}
	}
	t.Logf("differing channels: %d, worst %d", diffs, worst)
	if worst > 1 || diffs > 50 {
		t.Fatalf("lazy clips differ: %d channels, worst %d", diffs, worst)
	}
}

// TestBilinearRowMatches compares the axis-aligned bilinear row path
// with per-pixel bilinear sampling.
func TestBilinearRowMatches(t *testing.T) {
	src := deferredSrc()
	rng := rand.New(rand.NewSource(3))
	for k := 0; k < 300; k++ {
		p := &Pattern{Image: src, Repeat: RepeatMode(rng.Intn(4)), Filter: FilterBilinear,
			Transform:  geom.Matrix{A: 0.3 + rng.Float64()*3, D: 0.3 + rng.Float64()*3, E: rng.Float64()*40 - 20, F: rng.Float64()*40 - 20},
			clampEdges: rng.Intn(2) == 0}
		if rng.Intn(3) == 0 {
			p.Rect = image.Rect(2, 3, 35, 27)
		}
		sh := p.shader(geom.Identity).(*patternShader)
		n := 120
		a, b := make([]uint8, 4*n), make([]uint8, 4*n)
		for y := -10; y < 110; y += 3 {
			x := rng.Intn(40) - 20
			sh.shade(x, y, n, a)
			px, py := float64(x)+0.5, float64(y)+0.5
			u := sh.inv.A*px + sh.inv.C*py + sh.inv.E - float64(sh.rx0)
			v := sh.inv.B*px + sh.inv.D*py + sh.inv.F - float64(sh.ry0)
			for i := 0; i < n; i++ {
				r, g, bb, al := sh.bilinear(u, v)
				b[4*i], b[4*i+1], b[4*i+2], b[4*i+3] = uint8(r), uint8(g), uint8(bb), uint8(al)
				u += sh.inv.A
			}
			for i := range a {
				if a[i] != b[i] {
					t.Fatalf("case %d row %d: byte %d %d != %d", k, y, i, a[i], b[i])
				}
			}
		}
	}
}
