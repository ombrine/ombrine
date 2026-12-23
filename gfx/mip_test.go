package gfx

import (
	"image"
	"math"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

// refDownsample is the original (copy, then generic box filter) mipmap
// reduction; downsample must match it exactly.
func refDownsample(img *image.RGBA, sr image.Rectangle, level int) (*image.RGBA, mipInfo) {
	cur := image.NewRGBA(image.Rect(0, 0, sr.Dx(), sr.Dy()))
	for y := 0; y < sr.Dy(); y++ {
		so := img.PixOffset(sr.Min.X, sr.Min.Y+y)
		copy(cur.Pix[y*cur.Stride:], img.Pix[so:so+4*sr.Dx()])
	}
	kx, ky := 1, 1
	for l := 0; l < level; l++ {
		w, h := cur.Rect.Dx(), cur.Rect.Dy()
		nw, nh := (w+1)/2, (h+1)/2
		fx, fy := 2, 2
		if w == 1 {
			nw, fx = 1, 1
		}
		if h == 1 {
			nh, fy = 1, 1
		}
		if fx == 1 && fy == 1 {
			break
		}
		nxt := image.NewRGBA(image.Rect(0, 0, nw, nh))
		for y := 0; y < nh; y++ {
			for x := 0; x < nw; x++ {
				var acc [4]uint32
				cnt := uint32(0)
				for j := 0; j < fy; j++ {
					yy := min(y*fy+j, h-1)
					for i := 0; i < fx; i++ {
						xx := min(x*fx+i, w-1)
						o := yy*cur.Stride + 4*xx
						for k := 0; k < 4; k++ {
							acc[k] += uint32(cur.Pix[o+k])
						}
						cnt++
					}
				}
				o := y*nxt.Stride + 4*x
				for k := 0; k < 4; k++ {
					nxt.Pix[o+k] = uint8((acc[k] + cnt/2) / cnt)
				}
			}
		}
		cur = nxt
		kx *= fx
		ky *= fy
	}
	return cur, mipInfo{X: kx, Y: ky, Min: sr.Min}
}

func TestDownsampleMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for iter := 0; iter < 300; iter++ {
		w, h := 1+rng.Intn(70), 1+rng.Intn(70)
		img := image.NewRGBA(image.Rect(-3, 5, -3+w, 5+h))
		rng.Read(img.Pix)
		sr := image.Rect(-3+rng.Intn(w), 5+rng.Intn(h), -3+w, 5+h)
		if rng.Intn(2) == 0 {
			sr = img.Rect
		}
		level := rng.Intn(9)
		got, gk := downsample(img, sr, level, nil)
		want, wk := refDownsample(img, sr, level)
		if gk != wk || got.Rect != want.Rect {
			t.Fatalf("iter %d (%v level %d): got %v %+v, want %v %+v", iter, sr, level, got.Rect, gk, want.Rect, wk)
		}
		for y := 0; y < want.Rect.Dy(); y++ {
			g := got.Pix[y*got.Stride : y*got.Stride+4*want.Rect.Dx()]
			wnt := want.Pix[y*want.Stride : y*want.Stride+4*want.Rect.Dx()]
			for i := range wnt {
				if g[i] != wnt[i] {
					t.Fatalf("iter %d (%v level %d): row %d byte %d = %d, want %d", iter, sr, level, y, i, g[i], wnt[i])
				}
			}
		}
	}
}

// Drawing a reduced image through a window of its mipmap (only the part
// around the clip box) is pixel-identical to reducing the whole image.
func TestMipWindowPixelEquality(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	src := image.NewRGBA(image.Rect(0, 0, 900, 700))
	rng.Read(src.Pix)
	for i := 0; i < len(src.Pix); i += 4 { // premultiplied
		a := src.Pix[i+3]
		for k := 0; k < 3; k++ {
			src.Pix[i+k] = mul255(uint32(src.Pix[i+k]), uint32(a))
		}
	}
	defer func() { mipWindowing = true }()
	windowed := 0
	for iter := 0; iter < 120; iter++ {
		scale := 0.04 + rng.Float64()*0.42
		var m geom.Matrix
		switch rng.Intn(4) {
		case 0:
			m = geom.Translate(rng.Float64()*40-20, rng.Float64()*40-20)
		case 1:
			m = geom.Translate(float64(rng.Intn(40)-20), float64(rng.Intn(40)-20))
		case 2:
			m = geom.Rotate(rng.Float64() - 0.5).Mul(geom.Translate(10, 5))
		default:
			m = geom.Scale(1.5, 1.5).Mul(geom.Translate(-rng.Float64()*30, -rng.Float64()*30))
		}
		srcR := geom.RectXYWH(0, 0, 900, 700)
		if rng.Intn(3) == 0 {
			srcR = geom.RectXYWH(float64(rng.Intn(300)), float64(rng.Intn(200))+0.5, 400+rng.Float64()*100, 300)
		}
		dstR := geom.RectXYWH(rng.Float64()*20-10, rng.Float64()*20-10, srcR.W()*scale, srcR.H()*scale)
		clip := geom.RectXYWH(float64(rng.Intn(150)), float64(rng.Intn(120)), float64(5+rng.Intn(120)), float64(5+rng.Intn(100)))
		if rng.Intn(2) == 0 {
			clip.Min.X += 0.3
			clip.Max.Y += 0.6
		}
		filter := []Filter{FilterBilinear, FilterBicubic}[rng.Intn(2)]
		alpha := []float64{1, 1, 1, 0.7}[rng.Intn(4)]
		var out [2]*image.RGBA
		for k, on := range []bool{true, false} {
			mipWindowing = on
			img := image.NewRGBA(image.Rect(0, 0, 260, 220))
			c := NewCanvas(img)
			c.ClipRect(clip)
			c.SetTransform(m)
			c.SetGlobalAlpha(alpha)
			c.DrawImageFilter(src, srcR, dstR, filter)
			out[k] = img
		}
		for i := range out[0].Pix {
			if out[0].Pix[i] != out[1].Pix[i] {
				t.Fatalf("iter %d: byte %d differs: %d vs %d (scale %.3f clip %v m %v)", iter, i, out[0].Pix[i], out[1].Pix[i], scale, clip, m)
			}
		}
		mipWindowing = true
		c := NewCanvas(image.NewRGBA(image.Rect(0, 0, 260, 220)))
		c.ClipRect(clip)
		c.SetTransform(m)
		sx := dstR.W() / srcR.W()
		full := m.Mul(geom.Matrix{A: sx, D: dstR.H() / srcR.H(), E: dstR.Min.X - srcR.Min.X*sx, F: dstR.Min.Y - srcR.Min.Y*dstR.H()/srcR.H()})
		if s := math.Sqrt(math.Abs(full.Det())); s < 0.5 {
			lvl := 0
			for s < 0.5 {
				s *= 2
				lvl++
			}
			sr := image.Rect(int(math.Floor(srcR.Min.X)), int(math.Floor(srcR.Min.Y)), int(math.Ceil(srcR.Max.X)), int(math.Ceil(srcR.Max.Y))).Intersect(src.Rect)
			if w, _, ok := c.mipWindow(full, sr, lvl); ok && !w.Empty() {
				windowed++
			}
		}
	}
	if windowed < 30 {
		t.Errorf("only %d of 120 draws used a mipmap window", windowed)
	}
}

// The bilinear fast path (all taps inside the image) returns what the
// texel-based computation returns, for every repeat and clamp mode.
func TestBilinearFastPathMatchesTexel(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	img := image.NewRGBA(image.Rect(3, -2, 40, 30))
	rng.Read(img.Pix)
	ref := func(s *patternShader, u, v float64) [4]uint32 {
		u -= 0.5
		v -= 0.5
		fu, fv := math.Floor(u), math.Floor(v)
		ix, iy := int(fu), int(fv)
		wx := uint32((u - fu) * 256)
		wy := uint32((v - fv) * 256)
		var out [4]uint32
		var px [4][4]uint32
		px[0][0], px[0][1], px[0][2], px[0][3] = s.texel(ix, iy)
		px[1][0], px[1][1], px[1][2], px[1][3] = s.texel(ix+1, iy)
		px[2][0], px[2][1], px[2][2], px[2][3] = s.texel(ix, iy+1)
		px[3][0], px[3][1], px[3][2], px[3][3] = s.texel(ix+1, iy+1)
		w := [4]uint32{(256 - wx) * (256 - wy), wx * (256 - wy), (256 - wx) * wy, wx * wy}
		for k := 0; k < 4; k++ {
			out[k] = (px[0][k]*w[0] + px[1][k]*w[1] + px[2][k]*w[2] + px[3][k]*w[3] + 32768) >> 16
		}
		return out
	}
	for _, p := range []*Pattern{
		{Image: img, Repeat: NoRepeat},
		{Image: img, Repeat: Repeat},
		{Image: img, Repeat: RepeatX, Rect: image.Rect(5, 0, 30, 20)},
		{Image: img, Repeat: NoRepeat, Rect: image.Rect(5, 0, 30, 20), clampEdges: true},
		{Image: img, Repeat: NoRepeat, Rect: image.Rect(0, -5, 50, 40), clampEdges: true, windowed: true},
	} {
		s := p.shader(geom.Identity).(*patternShader)
		for i := 0; i < 20000; i++ {
			u, v := rng.Float64()*60-10, rng.Float64()*50-10
			r, g, b, a := s.bilinear(u, v)
			if got, want := [4]uint32{r, g, b, a}, ref(s, u, v); got != want {
				t.Fatalf("pattern %+v at (%v,%v): %v, want %v", p, u, v, got, want)
			}
		}
	}
}
