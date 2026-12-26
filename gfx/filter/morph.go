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
	if rx == 0 {
		horizCopy := func(yLo, yHi int) {
			for yy := yLo; yy < yHi; yy++ {
				y := r.Min.Y - ry + yy
				if src != nil && y >= src.Rect.Min.Y && y < src.Rect.Max.Y {
					x0 := max(r.Min.X, src.Rect.Min.X)
					x1 := min(r.Max.X, src.Rect.Max.X)
					if x1 > x0 {
						si := src.PixOffset(x0, y)
						di := yy*rowLen + (x0-r.Min.X)*4
						copy(buf[di:di+(x1-x0)*4], src.Pix[si:si+(x1-x0)*4])
					}
				}
			}
		}
		if bh*w >= parallelMin {
			parallelFor(bh, max(1, parallelMin/max(w, 1)), horizCopy)
		} else {
			horizCopy(0, bh)
		}
	} else {
		// Horizontal block-based van Herk/Gil-Werman: each worker allocates
		// only O(rx) scratch (at most 3*(2*MaxMorphRadius+1)*4 ~ 24 KiB)
		// regardless of image width, keeping scratch in L1 cache and
		// preventing large temporary allocations on wide-thin regions.
		winX := 2*rx + 1
		nx := w + 2*rx
		horiz := func(yLo, yHi int) {
			cur := make([]uint8, winX*4)
			next := make([]uint8, winX*4)
			R := make([]uint8, winX*4)
			for yy := yLo; yy < yHi; yy++ {
				y := r.Min.Y - ry + yy
				out := buf[yy*rowLen : yy*rowLen+rowLen]
				hasRow := src != nil && y >= src.Rect.Min.Y && y < src.Rect.Max.Y
				loadBlock := func(dst []uint8, t0, m int) {
					clear(dst[:m*4])
					if !hasRow {
						return
					}
					sx0 := r.Min.X - rx + t0
					x0 := max(sx0, src.Rect.Min.X)
					x1 := min(sx0+m, src.Rect.Max.X)
					if x1 > x0 {
						si := src.PixOffset(x0, y)
						di := (x0 - sx0) * 4
						copy(dst[di:di+(x1-x0)*4], src.Pix[si:si+(x1-x0)*4])
					}
				}
				loadBlock(cur, 0, winX)
				for xStart := 0; xStart < w; xStart += winX {
					blockW := min(winX, w-xStart)
					copy(R[(winX-1)*4:winX*4], cur[(winX-1)*4:winX*4])
					if isMax {
						for k := winX - 2; k >= 0; k-- {
							c := R[k*4 : k*4+4]
							n := R[(k+1)*4 : (k+1)*4+4]
							s := cur[k*4 : k*4+4]
							c[0] = max(n[0], s[0])
							c[1] = max(n[1], s[1])
							c[2] = max(n[2], s[2])
							c[3] = max(n[3], s[3])
						}
					} else {
						for k := winX - 2; k >= 0; k-- {
							c := R[k*4 : k*4+4]
							n := R[(k+1)*4 : (k+1)*4+4]
							s := cur[k*4 : k*4+4]
							c[0] = min(n[0], s[0])
							c[1] = min(n[1], s[1])
							c[2] = min(n[2], s[2])
							c[3] = min(n[3], s[3])
						}
					}
					copy(out[xStart*4:xStart*4+4], R[0:4])
					if blockW == 1 {
						break
					}
					nextT0 := xStart + winX
					nextM := min(winX, nx-nextT0)
					loadBlock(next, nextT0, nextM)
					a0, a1, a2, a3 := next[0], next[1], next[2], next[3]
					if isMax {
						o := out[(xStart+1)*4 : (xStart+1)*4+4]
						o[0] = max(R[4], a0)
						o[1] = max(R[5], a1)
						o[2] = max(R[6], a2)
						o[3] = max(R[7], a3)
						for k := 2; k < blockW; k++ {
							p := next[(k-1)*4 : k*4]
							a0 = max(a0, p[0])
							a1 = max(a1, p[1])
							a2 = max(a2, p[2])
							a3 = max(a3, p[3])
							rk := R[k*4 : k*4+4]
							ok := out[(xStart+k)*4 : (xStart+k)*4+4]
							ok[0] = max(rk[0], a0)
							ok[1] = max(rk[1], a1)
							ok[2] = max(rk[2], a2)
							ok[3] = max(rk[3], a3)
						}
					} else {
						o := out[(xStart+1)*4 : (xStart+1)*4+4]
						o[0] = min(R[4], a0)
						o[1] = min(R[5], a1)
						o[2] = min(R[6], a2)
						o[3] = min(R[7], a3)
						for k := 2; k < blockW; k++ {
							p := next[(k-1)*4 : k*4]
							a0 = min(a0, p[0])
							a1 = min(a1, p[1])
							a2 = min(a2, p[2])
							a3 = min(a3, p[3])
							rk := R[k*4 : k*4+4]
							ok := out[(xStart+k)*4 : (xStart+k)*4+4]
							ok[0] = min(rk[0], a0)
							ok[1] = min(rk[1], a1)
							ok[2] = min(rk[2], a2)
							ok[3] = min(rk[3], a3)
						}
					}
					cur, next = next, cur
				}
			}
		}
		if bh*pw >= parallelMin {
			parallelFor(bh, max(1, parallelMin/max(pw, 1)), horiz)
		} else {
			horiz(0, bh)
		}
	}
	if ry == 0 {
		for y := 0; y < h; y++ {
			copy(dst.Pix[y*dst.Stride:y*dst.Stride+rowLen], buf[y*rowLen:y*rowLen+rowLen])
		}
		return dst
	}
	// Vertical pass: process up to 16-pixel (64-byte) horizontal strips in
	// vertical blocks of win = 2*ry+1 rows, parallelized across strips.
	// Per-worker scratch is O(ry * min(16, w)) <= 125 KiB regardless of h,
	// avoiding huge allocations on thin-tall filter regions.
	const stripW = 16
	maxSW := min(stripW, w)
	nStrips := (w + stripW - 1) / stripW
	win := 2*ry + 1
	vert := func(sLo, sHi int) {
		R := make([]uint8, win*maxSW*4)
		acc := make([]uint8, maxSW*4)
		for s := sLo; s < sHi; s++ {
			x0 := s * stripW
			sw := min(stripW, w-x0)
			nb := sw * 4
			xOff := x0 * 4
			for yStart := 0; yStart < h; yStart += win {
				blockH := min(win, h-yStart)
				lastRow := yStart + win - 1
				copy(R[(win-1)*nb:win*nb], buf[lastRow*rowLen+xOff:lastRow*rowLen+xOff+nb])
				if isMax {
					for k := win - 2; k >= 0; k-- {
						srcRow := buf[(yStart+k)*rowLen+xOff : (yStart+k)*rowLen+xOff+nb]
						curR := R[k*nb : (k+1)*nb]
						nextR := R[(k+1)*nb : (k+2)*nb]
						for j := 0; j < nb; j++ {
							curR[j] = max(nextR[j], srcRow[j])
						}
					}
				} else {
					for k := win - 2; k >= 0; k-- {
						srcRow := buf[(yStart+k)*rowLen+xOff : (yStart+k)*rowLen+xOff+nb]
						curR := R[k*nb : (k+1)*nb]
						nextR := R[(k+1)*nb : (k+2)*nb]
						for j := 0; j < nb; j++ {
							curR[j] = min(nextR[j], srcRow[j])
						}
					}
				}
				copy(dst.Pix[yStart*dst.Stride+xOff:yStart*dst.Stride+xOff+nb], R[0:nb])
				if blockH == 1 {
					continue
				}
				copy(acc[:nb], buf[(yStart+win)*rowLen+xOff:(yStart+win)*rowLen+xOff+nb])
				d1 := dst.Pix[(yStart+1)*dst.Stride+xOff : (yStart+1)*dst.Stride+xOff+nb]
				r1 := R[nb : 2*nb]
				if isMax {
					for j := 0; j < nb; j++ {
						d1[j] = max(r1[j], acc[j])
					}
					for k := 2; k < blockH; k++ {
						srcRow := buf[(yStart+win+k-1)*rowLen+xOff : (yStart+win+k-1)*rowLen+xOff+nb]
						rRow := R[k*nb : (k+1)*nb]
						dRow := dst.Pix[(yStart+k)*dst.Stride+xOff : (yStart+k)*dst.Stride+xOff+nb]
						for j := 0; j < nb; j++ {
							a := max(acc[j], srcRow[j])
							acc[j] = a
							dRow[j] = max(rRow[j], a)
						}
					}
				} else {
					for j := 0; j < nb; j++ {
						d1[j] = min(r1[j], acc[j])
					}
					for k := 2; k < blockH; k++ {
						srcRow := buf[(yStart+win+k-1)*rowLen+xOff : (yStart+win+k-1)*rowLen+xOff+nb]
						rRow := R[k*nb : (k+1)*nb]
						dRow := dst.Pix[(yStart+k)*dst.Stride+xOff : (yStart+k)*dst.Stride+xOff+nb]
						for j := 0; j < nb; j++ {
							a := min(acc[j], srcRow[j])
							acc[j] = a
							dRow[j] = min(rRow[j], a)
						}
					}
				}
			}
		}
	}
	if w*bh >= parallelMin {
		parallelFor(nStrips, max(1, parallelCols/stripW), vert)
	} else {
		vert(0, nStrips)
	}
	return dst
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
