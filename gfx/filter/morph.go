package filter

import (
	"image"
	"math"
)

// MorphOp selects erode or dilate.
type MorphOp int

const (
	Erode MorphOp = iota
	Dilate
)

// MaxMorphRadius caps feMorphology radii (pixels).
const MaxMorphRadius = 1000

// Morphology implements feMorphology: per-channel min (Erode) or max
// (Dilate) of the premultiplied pixels over a (2rx+1)x(2ry+1) window, using
// the van Herk/Gil-Werman algorithm (O(1) per pixel). Pixels outside src are
// transparent black. Per Filter Effects 1, a negative radius, or both radii
// zero, disables the effect (result = input); a single zero radius gives a
// one-dimensional operation.
func Morphology(src *image.RGBA, r image.Rectangle, op MorphOp, rx, ry int) *image.RGBA {
	if rx < 0 || ry < 0 || (rx == 0 && ry == 0) {
		return Copy(src, r)
	}
	rx, ry = min(rx, MaxMorphRadius), min(ry, MaxMorphRadius)
	dst := newRGBA(r)
	if dst.Rect.Empty() || src == nil && op == Dilate {
		return dst
	}
	w, h := r.Dx(), r.Dy()
	bh := h + 2*ry
	if !sizeOK(w*4, bh) || !sizeOK(w+2*rx, 4) {
		return dst
	}
	isMax := op == Dilate
	rowLen := w * 4
	buf := make([]uint8, rowLen*bh)
	pw := w + 2*rx
	f := make([]uint8, pw*4)
	L := make([]uint8, pw*4)
	R := make([]uint8, pw*4)
	for yy := 0; yy < bh; yy++ {
		y := r.Min.Y - ry + yy
		for j := 0; j < pw; j++ {
			cr, cg, cb, ca := at(src, r.Min.X-rx+j, y, EdgeNone)
			f[j*4], f[j*4+1], f[j*4+2], f[j*4+3] = cr, cg, cb, ca
		}
		vhgw(f, L, R, buf[yy*rowLen:yy*rowLen+rowLen], w, rx, 4, isMax)
	}
	// vertical pass: treat columns; gather each column into a line
	col := make([]uint8, bh*4)
	CL := make([]uint8, bh*4)
	CR := make([]uint8, bh*4)
	out := make([]uint8, h*4)
	for x := 0; x < w; x++ {
		for yy := 0; yy < bh; yy++ {
			copy(col[yy*4:yy*4+4], buf[yy*rowLen+x*4:yy*rowLen+x*4+4])
		}
		vhgw(col, CL, CR, out, h, ry, 4, isMax)
		for y := 0; y < h; y++ {
			di := y*dst.Stride + x*4
			copy(dst.Pix[di:di+4], out[y*4:y*4+4])
		}
	}
	return dst
}

// vhgw computes out[i] = op(f[i .. i+2rad]) for i in [0,n), on interleaved
// data with nch channels. f, L, R have length (n+2rad)*nch.
func vhgw(f, L, R, out []uint8, n, rad, nch int, isMax bool) {
	if rad == 0 {
		copy(out[:n*nch], f[:n*nch])
		return
	}
	win := 2*rad + 1
	N := n + 2*rad
	op := func(a, b uint8) uint8 {
		if isMax == (a > b) {
			return a
		}
		return b
	}
	for c := 0; c < nch; c++ {
		for i := 0; i < N; i++ {
			if i%win == 0 {
				L[i*nch+c] = f[i*nch+c]
			} else {
				L[i*nch+c] = op(L[(i-1)*nch+c], f[i*nch+c])
			}
		}
		for i := N - 1; i >= 0; i-- {
			if i == N-1 || (i+1)%win == 0 {
				R[i*nch+c] = f[i*nch+c]
			} else {
				R[i*nch+c] = op(R[(i+1)*nch+c], f[i*nch+c])
			}
		}
		for i := 0; i < n; i++ {
			out[i*nch+c] = op(R[i*nch+c], L[(i+win-1)*nch+c])
		}
	}
}

// MaxConvolveKernel caps orderX*orderY for ConvolveMatrix.
const MaxConvolveKernel = 1024

// ConvolveMatrix implements feConvolveMatrix. kernel is row-major with
// orderX*orderY entries; it is applied rotated 180° as in the spec. A zero
// divisor means "sum of kernel, or 1 if that is zero". Without
// preserveAlpha the convolution is on premultiplied values and the result
// is alpha = sumA/divisor + bias, color = sumC/divisor + bias*alpha; with
// preserveAlpha it is on unpremultiplied colors (color = sum/divisor + bias)
// and the source alpha is kept. Invalid parameters (bad order, kernel
// length, target) make the primitive a pass-through. Use EdgeDuplicate for
// the spec default edgeMode.
func ConvolveMatrix(src *image.RGBA, r image.Rectangle, orderX, orderY int, kernel []float64, divisor, bias float64, targetX, targetY int, edge EdgeMode, preserveAlpha bool) *image.RGBA {
	// orders are bounded one by one first: their product must not wrap
	if orderX < 1 || orderY < 1 || orderX > MaxConvolveKernel || orderY > MaxConvolveKernel ||
		orderX*orderY > MaxConvolveKernel || len(kernel) != orderX*orderY ||
		targetX < 0 || targetX >= orderX || targetY < 0 || targetY >= orderY {
		return Copy(src, r)
	}
	dst := newRGBA(r)
	if dst.Rect.Empty() {
		return dst
	}
	if int64(r.Dx())*int64(r.Dy())*int64(len(kernel)) > 1<<31 {
		return dst
	}
	k := make([]float64, len(kernel))
	var ksum float64
	for i, v := range kernel {
		if v != v || math.IsInf(v, 0) {
			v = 0
		}
		k[i] = v
		ksum += v
	}
	if divisor == 0 || divisor != divisor || math.IsInf(divisor, 0) {
		divisor = ksum
		if divisor == 0 {
			divisor = 1
		}
	}
	if bias != bias || math.IsInf(bias, 0) {
		bias = 0
	}
	// cache source as float (unpremultiplied if preserveAlpha) over the needed area
	area := image.Rect(r.Min.X-targetX, r.Min.Y-targetY, r.Max.X+orderX-1-targetX, r.Max.Y+orderY-1-targetY)
	aw, ah := area.Dx(), area.Dy()
	if aw <= 0 || ah <= 0 || int64(aw)*int64(ah) > int64(MaxPixels)/4 { // 4 floats a pixel
		return dst
	}
	fs := make([]float32, aw*ah*4)
	for y := 0; y < ah; y++ {
		for x := 0; x < aw; x++ {
			cr, cg, cb, ca := at(src, area.Min.X+x, area.Min.Y+y, edge)
			i := (y*aw + x) * 4
			if preserveAlpha {
				ur, ug, ub, ua := unpremul(cr, cg, cb, ca)
				fs[i], fs[i+1], fs[i+2], fs[i+3] = float32(ur), float32(ug), float32(ub), float32(ua)
			} else {
				fs[i], fs[i+1], fs[i+2], fs[i+3] = float32(cr)/255, float32(cg)/255, float32(cb)/255, float32(ca)/255
			}
		}
	}
	n := orderX * orderY
	for y := 0; y < r.Dy(); y++ {
		for x := 0; x < r.Dx(); x++ {
			var s [4]float64
			for i := 0; i < orderY; i++ {
				row := (y+i)*aw + x
				for j := 0; j < orderX; j++ {
					kv := k[n-1-(i*orderX+j)]
					if kv == 0 {
						continue
					}
					p := fs[(row+j)*4 : (row+j)*4+4]
					s[0] += kv * float64(p[0])
					s[1] += kv * float64(p[1])
					s[2] += kv * float64(p[2])
					s[3] += kv * float64(p[3])
				}
			}
			di := y*dst.Stride + x*4
			if preserveAlpha {
				ci := ((y+targetY)*aw + x + targetX) * 4
				a := float64(fs[ci+3])
				o0, o1, o2, o3 := premul8(s[0]/divisor+bias, s[1]/divisor+bias, s[2]/divisor+bias, a)
				dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2], dst.Pix[di+3] = o0, o1, o2, o3
			} else {
				a := clamp01(s[3]/divisor + bias)
				a8 := to8(a)
				dst.Pix[di+3] = a8
				for c := 0; c < 3; c++ {
					dst.Pix[di+c] = min(to8(s[c]/divisor+bias*a), a8)
				}
			}
		}
	}
	return dst
}

// DisplacementMap implements feDisplacementMap: the result pixel at (x,y)
// is in sampled (nearest neighbour) at
// (x + scale*(XC(x,y)-0.5), y + scale*(YC(x,y)-0.5)), where XC/YC are
// unpremultiplied channels of in2. scale is in pixels.
func DisplacementMap(in, in2 *image.RGBA, r image.Rectangle, scale float64, xCh, yCh Channel) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() || in == nil {
		return dst
	}
	if scale != scale || math.IsInf(scale, 0) {
		scale = 0
	}
	ch := func(c Channel, p [4]float64) float64 {
		if c < ChannelR || c > ChannelA {
			c = ChannelA
		}
		return p[c]
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		for x := r.Min.X; x < r.Max.X; x++ {
			mr, mg, mb, ma := at(in2, x, y, EdgeNone)
			ur, ug, ub, ua := unpremul(mr, mg, mb, ma)
			p := [4]float64{ur, ug, ub, ua}
			sx := float64(x) + 0.5 + scale*(ch(xCh, p)-0.5)
			sy := float64(y) + 0.5 + scale*(ch(yCh, p)-0.5)
			if sx > -1<<30 && sx < 1<<30 && sy > -1<<30 && sy < 1<<30 {
				cr, cg, cb, ca := at(in, int(math.Floor(sx)), int(math.Floor(sy)), EdgeNone)
				dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2], dst.Pix[di+3] = cr, cg, cb, ca
			}
			di += 4
		}
	}
	return dst
}
