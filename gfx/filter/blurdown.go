package filter

import (
	"image"
	"math"
	"math/bits"
)

// Large blurs at a reduced resolution.
//
// The box blurs cost the same per pixel whatever the deviation, but the
// padding they need grows with it (three deviations on every side), and
// a large blur is usually applied to a layer already grown by its reach:
// a 300x400 card image under filter: blur(10rem) (lemonde.fr) blurred
// about two million padded pixels per paint. As Skia does for large
// sigmas, the input is averaged down by a power of two per axis (so that
// the reduced deviation stays at least downTargetSigma), blurred there,
// and scaled back up bilinearly. Downsampling by f adds a variance of
// about f²/12 per axis and the bilinear reconstruction about f²/6, under
// 1% of the deviation for sigma >= downTargetSigma·f: the result differs
// from the full-resolution blur by a level or two per channel, and the
// cost becomes one pass over the input plus one over the output.

const (
	// downMinSigma: smaller deviations (device px) are blurred at full
	// resolution
	downMinSigma = 32
	// downTargetSigma: the least deviation of the reduced blur
	downTargetSigma = 8
	// downMaxFactor bounds the reduction per axis
	downMaxFactor = 64
)

// downFactor returns the reduction for deviation sigma (1: none).
func downFactor(sigma float64) int {
	if !(sigma >= downMinSigma) {
		return 1
	}
	sigma = math.Min(sigma, MaxStdDev)
	f := 1
	for sigma/float64(2*f) >= downTargetSigma && f < downMaxFactor {
		f *= 2
	}
	return f
}

// blurDown is GaussianBlur at a reduced resolution, or nil when the
// deviations are small (or the edge mode wraps): blur at full resolution.
func blurDown(src *image.RGBA, r image.Rectangle, sdx, sdy float64, px, py blurPlan, edge EdgeMode) *image.RGBA {
	if src == nil || edge == EdgeWrap || r.Empty() || !sizeOK(r.Dx(), r.Dy()) {
		return nil
	}
	fx, fy := downFactor(sdx), downFactor(sdy)
	if fx == 1 && fy == 1 {
		return nil
	}
	// the input that reaches r
	s := image.Rect(r.Min.X-px.margin, r.Min.Y-py.margin, r.Max.X+px.margin, r.Max.Y+py.margin).Intersect(src.Rect)
	if s.Empty() {
		if edge == EdgeNone {
			return newRGBA(r)
		}
		return nil
	}
	dw, dh := (s.Dx()+fx-1)/fx, (s.Dy()+fy-1)/fy
	small := image.NewRGBA(image.Rect(0, 0, dw, dh))
	shiftX := uint(bits.TrailingZeros(uint(fx)))
	shiftDiv := uint(bits.TrailingZeros(uint(fx * fy)))
	halfDiv := uint32(1) << (shiftDiv - 1)
	// average fx×fy blocks of s (premultiplied: averages stay so); outside
	// the input is transparent (EdgeNone: whole blocks are divided by) or
	// the edge repeated (EdgeDuplicate: the pixels present are averaged)
	down := func(j0, j1 int) {
		acc := make([]uint32, 4*dw)
		var cnt []uint32
		if edge != EdgeNone {
			cnt = make([]uint32, dw)
		}
		sw := s.Dx()
		for j := j0; j < j1; j++ {
			clear(acc)
			if cnt != nil {
				clear(cnt)
			}
			y0, y1 := s.Min.Y+j*fy, min(s.Min.Y+(j+1)*fy, s.Max.Y)
			for y := y0; y < y1; y++ {
				row := src.Pix[src.PixOffset(s.Min.X, y):src.PixOffset(s.Max.X, y)]
				if cnt == nil {
					for x := 0; x < sw; x++ {
						i := (x >> shiftX) * 4
						p := row[4*x : 4*x+4 : 4*x+4]
						acc[i] += uint32(p[0])
						acc[i+1] += uint32(p[1])
						acc[i+2] += uint32(p[2])
						acc[i+3] += uint32(p[3])
					}
				} else {
					for x := 0; x < sw; x++ {
						i := x >> shiftX
						p := row[4*x : 4*x+4 : 4*x+4]
						a := acc[4*i : 4*i+4 : 4*i+4]
						a[0] += uint32(p[0])
						a[1] += uint32(p[1])
						a[2] += uint32(p[2])
						a[3] += uint32(p[3])
						cnt[i]++
					}
				}
			}
			out := small.Pix[j*small.Stride : j*small.Stride+4*dw]
			if cnt == nil {
				for i := 0; i < 4*dw; i++ {
					out[i] = uint8((acc[i] + halfDiv) >> shiftDiv)
				}
			} else {
				for i := 0; i < dw; i++ {
					div := max(cnt[i], 1)
					h := div / 2
					o := 4 * i
					out[o] = uint8((acc[o] + h) / div)
					out[o+1] = uint8((acc[o+1] + h) / div)
					out[o+2] = uint8((acc[o+2] + h) / div)
					out[o+3] = uint8((acc[o+3] + h) / div)
				}
			}
		}
	}
	if s.Dx()*s.Dy() < parallelMin {
		down(0, dh)
	} else {
		parallelFor(dh, max(1, parallelMin/(fy*s.Dx())), down)
	}
	// small pixel i covers [s.Min.X+i·fx, s.Min.X+(i+1)·fx): the output
	// pixel x (centre x+0.5) samples it at u = (x+0.5-s.Min.X)/fx - 0.5
	type tap struct {
		i int
		w uint32 // weight of i+1, of 256
	}
	taps := func(lo, hi, o, f int) []tap {
		t := make([]tap, hi-lo)
		for x := lo; x < hi; x++ {
			u := (float64(x)+0.5-float64(o))/float64(f) - 0.5
			i := int(math.Floor(u))
			t[x-lo] = tap{i, uint32(math.Round((u - float64(i)) * 256))}
		}
		return t
	}
	tx, ty := taps(r.Min.X, r.Max.X, s.Min.X, fx), taps(r.Min.Y, r.Max.Y, s.Min.Y, fy)
	sr := image.Rect(tx[0].i, ty[0].i, tx[len(tx)-1].i+2, ty[len(ty)-1].i+2)
	sdx = math.Min(sdx, MaxStdDev)
	sdy = math.Min(sdy, MaxStdDev)
	sb := gaussianBlur(small, sr, makePlan(sdx/float64(fx)), makePlan(sdy/float64(fy)), edge)
	if sb.Rect != sr {
		return nil // (too large: the full-resolution path decides)
	}
	dst := newRGBA(r)
	if dst.Rect.Empty() {
		return dst
	}
	sw := sr.Dx()
	up := func(y0, y1 int) {
		rb := make([]uint32, 4*sw) // the row interpolated vertically (×256)
		for yy := y0; yy < y1; yy++ {
			t := ty[yy]
			r0 := sb.Pix[sb.PixOffset(sr.Min.X, t.i) : sb.PixOffset(sr.Min.X, t.i)+4*sw]
			r1 := sb.Pix[sb.PixOffset(sr.Min.X, t.i+1) : sb.PixOffset(sr.Min.X, t.i+1)+4*sw]
			wy := t.w
			for k := range rb {
				rb[k] = uint32(r0[k])*(256-wy) + uint32(r1[k])*wy
			}
			out := dst.Pix[yy*dst.Stride : yy*dst.Stride+4*r.Dx()]
			for xx, h := range tx {
				o := 4 * (h.i - sr.Min.X)
				p, q := rb[o:o+4:o+4], rb[o+4:o+8:o+8]
				wx, ix := h.w, 256-h.w
				a := (p[3]*ix + q[3]*wx + 1<<15) >> 16
				cr := min((p[0]*ix+q[0]*wx+1<<15)>>16, a)
				cg := min((p[1]*ix+q[1]*wx+1<<15)>>16, a)
				cb := min((p[2]*ix+q[2]*wx+1<<15)>>16, a)
				d := out[4*xx : 4*xx+4 : 4*xx+4]
				d[0], d[1], d[2], d[3] = uint8(cr), uint8(cg), uint8(cb), uint8(a)
			}
		}
	}
	if r.Dx()*r.Dy() < parallelMin {
		up(0, r.Dy())
	} else {
		parallelFor(r.Dy(), max(1, parallelMin/(4*r.Dx())), up)
	}
	return dst
}
