package filter

import (
	"image"
	"image/color"
	"math"
)

// MaxStdDev caps blur standard deviations (in pixels).
const MaxStdDev = 500.0

// blurPlan describes a 1D blur along one axis: either up to three box blurs
// (Filter Effects 1 approximation, used for sigma >= 2) or an exact Gaussian
// kernel (small sigma).
type blurPlan struct {
	boxes  [][2]int // inclusive [lo, hi] offsets of each box pass
	kernel []uint32 // gaussian weights (sum 1<<16), offsets -k..k
	margin int      // total reach of the plan
}

func (p *blurPlan) none() bool { return len(p.boxes) == 0 && p.kernel == nil }

func makePlan(sigma float64) blurPlan {
	if !(sigma > 0) { // also catches NaN
		return blurPlan{}
	}
	if sigma > MaxStdDev {
		sigma = MaxStdDev
	}
	if sigma >= 2 {
		d := int(math.Floor(sigma*3*math.Sqrt(2*math.Pi)/4 + 0.5))
		var p blurPlan
		if d%2 == 1 {
			h := (d - 1) / 2
			p.boxes = [][2]int{{-h, h}, {-h, h}, {-h, h}}
			p.margin = 3 * h
		} else {
			h := d / 2
			p.boxes = [][2]int{{-h, h - 1}, {-h + 1, h}, {-h, h}}
			p.margin = 3 * h
		}
		return p
	}
	k := int(math.Ceil(3 * sigma))
	if k < 1 {
		k = 1
	}
	w := make([]float64, 2*k+1)
	var sum float64
	for i := -k; i <= k; i++ {
		v := math.Exp(-float64(i*i) / (2 * sigma * sigma))
		w[i+k] = v
		sum += v
	}
	ker := make([]uint32, 2*k+1)
	var isum int64
	for i := range w {
		v := int64(math.Round(w[i] / sum * 65536))
		if v < 0 {
			v = 0
		}
		ker[i] = uint32(v)
		isum += v
	}
	ker[k] = uint32(int64(ker[k]) + 65536 - isum) // exact normalisation
	return blurPlan{kernel: ker, margin: k}
}

// apply1DRGBA blurs a line of n 4-channel pixels (4*n uint16 values).
// Values outside the line are zero. src and tmp are scratch-swapped; the
// buffer holding the result is returned.
func (p *blurPlan) apply1DRGBA(src, tmp []uint16, n int) []uint16 {
	if n <= 0 {
		return src
	}
	if p.kernel != nil {
		ker := p.kernel
		k := (len(ker) - 1) / 2
		leftEnd := min(k, n)
		rightStart := max(leftEnd, n-k)
		for i := 0; i < leftEnd; i++ {
			hi := min(i+k, n-1)
			var a0, a1, a2, a3 uint32
			for j := 0; j <= hi; j++ {
				w := ker[j-i+k]
				s := src[j*4 : j*4+4 : j*4+4]
				a0 += w * uint32(s[0])
				a1 += w * uint32(s[1])
				a2 += w * uint32(s[2])
				a3 += w * uint32(s[3])
			}
			d := tmp[i*4 : i*4+4 : i*4+4]
			d[0] = uint16((a0 + 32768) >> 16)
			d[1] = uint16((a1 + 32768) >> 16)
			d[2] = uint16((a2 + 32768) >> 16)
			d[3] = uint16((a3 + 32768) >> 16)
		}
		klen := len(ker)
		wc := ker[k]
		for i := leftEnd; i < rightStart; i++ {
			base := (i - k) * 4
			win := src[base : base+klen*4]
			_ = win[klen*4-1]
			cOff := k * 4
			a0 := wc * uint32(win[cOff])
			a1 := wc * uint32(win[cOff+1])
			a2 := wc * uint32(win[cOff+2])
			a3 := wc * uint32(win[cOff+3])
			for t := 0; t < k; t++ {
				w := ker[t]
				lo := t * 4
				hi := (klen - 1 - t) * 4
				a0 += w * (uint32(win[lo]) + uint32(win[hi]))
				a1 += w * (uint32(win[lo+1]) + uint32(win[hi+1]))
				a2 += w * (uint32(win[lo+2]) + uint32(win[hi+2]))
				a3 += w * (uint32(win[lo+3]) + uint32(win[hi+3]))
			}
			d := tmp[i*4 : i*4+4 : i*4+4]
			d[0] = uint16((a0 + 32768) >> 16)
			d[1] = uint16((a1 + 32768) >> 16)
			d[2] = uint16((a2 + 32768) >> 16)
			d[3] = uint16((a3 + 32768) >> 16)
		}
		for i := rightStart; i < n; i++ {
			lo := max(i-k, 0)
			var a0, a1, a2, a3 uint32
			for j := lo; j < n; j++ {
				w := ker[j-i+k]
				s := src[j*4 : j*4+4 : j*4+4]
				a0 += w * uint32(s[0])
				a1 += w * uint32(s[1])
				a2 += w * uint32(s[2])
				a3 += w * uint32(s[3])
			}
			d := tmp[i*4 : i*4+4 : i*4+4]
			d[0] = uint16((a0 + 32768) >> 16)
			d[1] = uint16((a1 + 32768) >> 16)
			d[2] = uint16((a2 + 32768) >> 16)
			d[3] = uint16((a3 + 32768) >> 16)
		}
		return tmp
	}
	for _, bx := range p.boxes {
		lo, hi := bx[0], bx[1]
		d := hi - lo + 1
		half := uint64(d / 2)
		inv := (uint64(1)<<32 + uint64(d) - 1) / uint64(d)
		var s0, s1, s2, s3 uint64
		initHi := min(hi, n-1)
		for j := max(lo, 0); j <= initHi; j++ {
			p := src[j*4 : j*4+4 : j*4+4]
			s0 += uint64(p[0])
			s1 += uint64(p[1])
			s2 += uint64(p[2])
			s3 += uint64(p[3])
		}
		leftEnd := min(max(-lo, 0), n)
		rightStart := max(leftEnd, min(n, n-hi-1))
		for i := 0; i < leftEnd; i++ {
			o := i * 4
			tmp[o] = uint16(((s0 + half) * inv) >> 32)
			tmp[o+1] = uint16(((s1 + half) * inv) >> 32)
			tmp[o+2] = uint16(((s2 + half) * inv) >> 32)
			tmp[o+3] = uint16(((s3 + half) * inv) >> 32)
			if out := i + lo; out >= 0 && out < n {
				q := src[out*4 : out*4+4 : out*4+4]
				s0 -= uint64(q[0])
				s1 -= uint64(q[1])
				s2 -= uint64(q[2])
				s3 -= uint64(q[3])
			}
			if in := i + hi + 1; in >= 0 && in < n {
				q := src[in*4 : in*4+4 : in*4+4]
				s0 += uint64(q[0])
				s1 += uint64(q[1])
				s2 += uint64(q[2])
				s3 += uint64(q[3])
			}
		}
		if cnt := rightStart - leftEnd; cnt > 0 {
			outSrc := src[(leftEnd+lo)*4 : (rightStart+lo)*4]
			inSrc := src[(leftEnd+hi+1)*4 : (rightStart+hi+1)*4]
			dst := tmp[leftEnd*4 : rightStart*4]
			lim := cnt * 4
			_ = outSrc[lim-1]
			_ = inSrc[lim-1]
			_ = dst[lim-1]
			for j := 0; j < lim; j += 4 {
				dst[j] = uint16(((s0 + half) * inv) >> 32)
				dst[j+1] = uint16(((s1 + half) * inv) >> 32)
				dst[j+2] = uint16(((s2 + half) * inv) >> 32)
				dst[j+3] = uint16(((s3 + half) * inv) >> 32)
				s0 += uint64(inSrc[j]) - uint64(outSrc[j])
				s1 += uint64(inSrc[j+1]) - uint64(outSrc[j+1])
				s2 += uint64(inSrc[j+2]) - uint64(outSrc[j+2])
				s3 += uint64(inSrc[j+3]) - uint64(outSrc[j+3])
			}
		}
		for i := rightStart; i < n; i++ {
			o := i * 4
			tmp[o] = uint16(((s0 + half) * inv) >> 32)
			tmp[o+1] = uint16(((s1 + half) * inv) >> 32)
			tmp[o+2] = uint16(((s2 + half) * inv) >> 32)
			tmp[o+3] = uint16(((s3 + half) * inv) >> 32)
			if out := i + lo; out >= 0 && out < n {
				q := src[out*4 : out*4+4 : out*4+4]
				s0 -= uint64(q[0])
				s1 -= uint64(q[1])
				s2 -= uint64(q[2])
				s3 -= uint64(q[3])
			}
			if in := i + hi + 1; in >= 0 && in < n {
				q := src[in*4 : in*4+4 : in*4+4]
				s0 += uint64(q[0])
				s1 += uint64(q[1])
				s2 += uint64(q[2])
				s3 += uint64(q[3])
			}
		}
		src, tmp = tmp, src
	}
	return src
}

// apply1DAlpha blurs a single-channel line of n uint16 values.
func (p *blurPlan) apply1DAlpha(src, tmp []uint16, n int) []uint16 {
	if n <= 0 {
		return src
	}
	if p.kernel != nil {
		ker := p.kernel
		k := (len(ker) - 1) / 2
		leftEnd := min(k, n)
		rightStart := max(leftEnd, n-k)
		for i := 0; i < leftEnd; i++ {
			hi := min(i+k, n-1)
			var acc uint32
			for j := 0; j <= hi; j++ {
				acc += ker[j-i+k] * uint32(src[j])
			}
			tmp[i] = uint16((acc + 32768) >> 16)
		}
		klen := len(ker)
		for i := leftEnd; i < rightStart; i++ {
			var acc uint32
			win := src[i-k : i-k+klen]
			for t := 0; t < klen; t++ {
				acc += ker[t] * uint32(win[t])
			}
			tmp[i] = uint16((acc + 32768) >> 16)
		}
		for i := rightStart; i < n; i++ {
			lo := max(i-k, 0)
			var acc uint32
			for j := lo; j < n; j++ {
				acc += ker[j-i+k] * uint32(src[j])
			}
			tmp[i] = uint16((acc + 32768) >> 16)
		}
		return tmp
	}
	for _, bx := range p.boxes {
		lo, hi := bx[0], bx[1]
		d := hi - lo + 1
		half := uint64(d / 2)
		inv := (uint64(1)<<32 + uint64(d) - 1) / uint64(d)
		var sum uint64
		initHi := min(hi, n-1)
		for j := max(lo, 0); j <= initHi; j++ {
			sum += uint64(src[j])
		}
		leftEnd := min(max(-lo, 0), n)
		rightStart := max(leftEnd, min(n, n-hi-1))
		for i := 0; i < leftEnd; i++ {
			tmp[i] = uint16(((sum + half) * inv) >> 32)
			if out := i + lo; out >= 0 && out < n {
				sum -= uint64(src[out])
			}
			if in := i + hi + 1; in >= 0 && in < n {
				sum += uint64(src[in])
			}
		}
		if cnt := rightStart - leftEnd; cnt > 0 {
			outSrc := src[leftEnd+lo : rightStart+lo]
			inSrc := src[leftEnd+hi+1 : rightStart+hi+1]
			dst := tmp[leftEnd:rightStart]
			_ = outSrc[cnt-1]
			_ = inSrc[cnt-1]
			_ = dst[cnt-1]
			j := 0
			for ; j+3 < cnt; j += 4 {
				dst[j] = uint16(((sum + half) * inv) >> 32)
				sum += uint64(inSrc[j]) - uint64(outSrc[j])
				dst[j+1] = uint16(((sum + half) * inv) >> 32)
				sum += uint64(inSrc[j+1]) - uint64(outSrc[j+1])
				dst[j+2] = uint16(((sum + half) * inv) >> 32)
				sum += uint64(inSrc[j+2]) - uint64(outSrc[j+2])
				dst[j+3] = uint16(((sum + half) * inv) >> 32)
				sum += uint64(inSrc[j+3]) - uint64(outSrc[j+3])
			}
			for ; j < cnt; j++ {
				dst[j] = uint16(((sum + half) * inv) >> 32)
				sum += uint64(inSrc[j]) - uint64(outSrc[j])
			}
		}
		for i := rightStart; i < n; i++ {
			tmp[i] = uint16(((sum + half) * inv) >> 32)
			if out := i + lo; out >= 0 && out < n {
				sum -= uint64(src[out])
			}
			if in := i + hi + 1; in >= 0 && in < n {
				sum += uint64(src[in])
			}
		}
		src, tmp = tmp, src
	}
	return src
}

// applyRows blurs a 2D buffer vertically: rows of rowLen uint16 values with
// row stride rowStride, h rows. Returns the buffer holding the result.
func (p *blurPlan) applyRows(src, tmp []uint16, rowLen, rowStride, h int) []uint16 {
	if rowLen*h < parallelMin || rowLen < 2*parallelCols {
		return p.applyColsTiled(src, tmp, rowLen, rowStride, h, 0, rowLen)
	}
	// columns are independent: split them between goroutines (each
	// writes only its columns of both buffers, so the buffer the result
	// ends in is the same for all)
	var res []uint16
	parallelFor(rowLen, parallelCols, func(c0, c1 int) {
		r := p.applyColsTiled(src, tmp, rowLen, rowStride, h, c0, c1)
		if c0 == 0 {
			res = r
		}
	})
	return res
}

// applyColsTiled processes columns [c0, c1) in L1-cache-sized strips so the
// running sums stay stack-allocated and L1-hot.
func (p *blurPlan) applyColsTiled(src, tmp []uint16, rowLen, rowStride, h, c0, c1 int) []uint16 {
	const strip = 64
	var res []uint16
	for s := c0; s < c1; s += strip {
		e := min(s+strip, c1)
		r := p.applyCols(src, tmp, rowStride, h, s, e)
		if s == c0 {
			res = r
		}
	}
	return res
}

// applyCols is applyRows for columns [c0, c1) (c1-c0 <= 64) of every row.
func (p *blurPlan) applyCols(src, tmp []uint16, rowStride, h, c0, c1 int) []uint16 {
	n := c1 - c0
	if n <= 0 || h <= 0 {
		return src
	}
	if p.kernel != nil {
		ker := p.kernel
		k := (len(ker) - 1) / 2
		wc := ker[k]
		var accBuf [64]uint32
		acc := accBuf[:n]
		for y := 0; y < h; y++ {
			rowC := src[y*rowStride+c0 : y*rowStride+c1]
			_ = rowC[n-1]
			_ = acc[n-1]
			i := 0
			for ; i+3 < n; i += 4 {
				acc[i] = wc * uint32(rowC[i])
				acc[i+1] = wc * uint32(rowC[i+1])
				acc[i+2] = wc * uint32(rowC[i+2])
				acc[i+3] = wc * uint32(rowC[i+3])
			}
			for ; i < n; i++ {
				acc[i] = wc * uint32(rowC[i])
			}
			for j := 1; j <= k; j++ {
				w := ker[k-j]
				ya, yb := y-j, y+j
				inA, inB := ya >= 0, yb < h
				switch {
				case inA && inB:
					ra := src[ya*rowStride+c0 : ya*rowStride+c1]
					rb := src[yb*rowStride+c0 : yb*rowStride+c1]
					_ = ra[n-1]
					_ = rb[n-1]
					i := 0
					for ; i+3 < n; i += 4 {
						acc[i] += w * (uint32(ra[i]) + uint32(rb[i]))
						acc[i+1] += w * (uint32(ra[i+1]) + uint32(rb[i+1]))
						acc[i+2] += w * (uint32(ra[i+2]) + uint32(rb[i+2]))
						acc[i+3] += w * (uint32(ra[i+3]) + uint32(rb[i+3]))
					}
					for ; i < n; i++ {
						acc[i] += w * (uint32(ra[i]) + uint32(rb[i]))
					}
				case inA:
					ra := src[ya*rowStride+c0 : ya*rowStride+c1]
					_ = ra[n-1]
					for i := 0; i < n; i++ {
						acc[i] += w * uint32(ra[i])
					}
				case inB:
					rb := src[yb*rowStride+c0 : yb*rowStride+c1]
					_ = rb[n-1]
					for i := 0; i < n; i++ {
						acc[i] += w * uint32(rb[i])
					}
				}
			}
			out := tmp[y*rowStride+c0 : y*rowStride+c1]
			_ = out[n-1]
			i = 0
			for ; i+3 < n; i += 4 {
				out[i] = uint16((acc[i] + 32768) >> 16)
				out[i+1] = uint16((acc[i+1] + 32768) >> 16)
				out[i+2] = uint16((acc[i+2] + 32768) >> 16)
				out[i+3] = uint16((acc[i+3] + 32768) >> 16)
			}
			for ; i < n; i++ {
				out[i] = uint16((acc[i] + 32768) >> 16)
			}
		}
		return tmp
	}
	var sumBuf [64]uint32
	sum := sumBuf[:n]
	for _, bx := range p.boxes {
		lo, hi := bx[0], bx[1]
		d := hi - lo + 1
		half := uint64(d / 2)
		inv := (uint64(1)<<32 + uint64(d) - 1) / uint64(d)
		clear(sum)
		for j := max(lo, 0); j <= hi && j < h; j++ {
			row := src[j*rowStride+c0 : j*rowStride+c1]
			for i, v := range row {
				sum[i] += uint32(v)
			}
		}
		for y := 0; y < h; y++ {
			out := tmp[y*rowStride+c0 : y*rowStride+c1]
			o, in := y+lo, y+hi+1
			if o >= 0 && o < h && in >= 0 && in < h {
				ro := src[o*rowStride+c0 : o*rowStride+c1]
				ri := src[in*rowStride+c0 : in*rowStride+c1]
				_ = out[n-1]
				_ = ro[n-1]
				_ = ri[n-1]
				_ = sum[n-1]
				i := 0
				for ; i+3 < n; i += 4 {
					v0, v1, v2, v3 := sum[i], sum[i+1], sum[i+2], sum[i+3]
					out[i] = uint16(((uint64(v0) + half) * inv) >> 32)
					out[i+1] = uint16(((uint64(v1) + half) * inv) >> 32)
					out[i+2] = uint16(((uint64(v2) + half) * inv) >> 32)
					out[i+3] = uint16(((uint64(v3) + half) * inv) >> 32)
					sum[i] = v0 - uint32(ro[i]) + uint32(ri[i])
					sum[i+1] = v1 - uint32(ro[i+1]) + uint32(ri[i+1])
					sum[i+2] = v2 - uint32(ro[i+2]) + uint32(ri[i+2])
					sum[i+3] = v3 - uint32(ro[i+3]) + uint32(ri[i+3])
				}
				for ; i < n; i++ {
					v := sum[i]
					out[i] = uint16(((uint64(v) + half) * inv) >> 32)
					sum[i] = v - uint32(ro[i]) + uint32(ri[i])
				}
			} else {
				for i := range out {
					out[i] = uint16(((uint64(sum[i]) + half) * inv) >> 32)
				}
				if o >= 0 && o < h {
					ro := src[o*rowStride+c0 : o*rowStride+c1]
					for i, v := range ro {
						sum[i] -= uint32(v)
					}
				}
				if in >= 0 && in < h {
					ri := src[in*rowStride+c0 : in*rowStride+c1]
					for i, v := range ri {
						sum[i] += uint32(v)
					}
				}
			}
		}
		src, tmp = tmp, src
	}
	return src
}

// GaussianBlur implements feGaussianBlur. Each axis is blurred
// independently: three box blurs (Filter Effects 1 §feGaussianBlur) for
// sigma >= 2, an exact Gaussian kernel otherwise; a zero deviation on one
// axis blurs only the other axis. Per Filter Effects 1, if both deviations
// are zero (or negative / NaN) the effect is disabled and the result is the
// input (copied into r). Deviations are capped at MaxStdDev. The cost per
// pixel is independent of sigma.
func GaussianBlur(src *image.RGBA, r image.Rectangle, stdDevX, stdDevY float64, edge EdgeMode) *image.RGBA {
	px, py := makePlan(stdDevX), makePlan(stdDevY)
	if px.none() && py.none() {
		return Copy(src, r)
	}
	if out := blurDown(src, r, stdDevX, stdDevY, px, py, edge); out != nil {
		return out // (large deviations: at a reduced resolution, blurdown.go)
	}
	return gaussianBlur(src, r, px, py, edge)
}

// loadPaddedRow fills line (4*pw uint16 values, scaled by 256) from row sy of
// src starting at x0 = r.Min.X - mx according to edge.
func loadPaddedRow(line []uint16, src *image.RGBA, sy, x0, pw int, edge EdgeMode) {
	sMinX, sMaxX := src.Rect.Min.X, src.Rect.Max.X
	if sMaxX <= sMinX {
		clear(line)
		return
	}
	rowOff := (sy - src.Rect.Min.Y) * src.Stride
	if edge == EdgeWrap {
		for xx := 0; xx < pw; xx++ {
			sx, _ := mapCoord(x0+xx, sMinX, sMaxX, EdgeWrap)
			si := rowOff + (sx-sMinX)*4
			p := src.Pix[si : si+4 : si+4]
			o := xx * 4
			line[o] = uint16(p[0]) << 8
			line[o+1] = uint16(p[1]) << 8
			line[o+2] = uint16(p[2]) << 8
			line[o+3] = uint16(p[3]) << 8
		}
		return
	}
	// Contiguous interior [inLo, inHi) in line coordinates where x0+xx is in [sMinX, sMaxX).
	inLo := int(max(int64(0), min(int64(pw), int64(sMinX)-int64(x0))))
	inHi := int(max(int64(0), min(int64(pw), int64(sMaxX)-int64(x0))))
	if inLo >= inHi {
		if edge == EdgeNone {
			clear(line)
			return
		}
		// Entire padded row lies to one side of src: clamp to nearest edge pixel.
		ex := sMinX
		if x0 >= sMaxX {
			ex = sMaxX - 1
		}
		si := rowOff + (ex-sMinX)*4
		c0, c1, c2, c3 := uint16(src.Pix[si])<<8, uint16(src.Pix[si+1])<<8, uint16(src.Pix[si+2])<<8, uint16(src.Pix[si+3])<<8
		for o := 0; o < pw*4; o += 4 {
			line[o], line[o+1], line[o+2], line[o+3] = c0, c1, c2, c3
		}
		return
	}
	if inLo > 0 {
		if edge == EdgeNone {
			clear(line[:inLo*4])
		} else {
			p := src.Pix[rowOff : rowOff+4 : rowOff+4]
			c0, c1, c2, c3 := uint16(p[0])<<8, uint16(p[1])<<8, uint16(p[2])<<8, uint16(p[3])<<8
			for o := 0; o < inLo*4; o += 4 {
				line[o], line[o+1], line[o+2], line[o+3] = c0, c1, c2, c3
			}
		}
	}
	cnt := inHi - inLo
	sp := src.Pix[rowOff+(x0+inLo-sMinX)*4 : rowOff+(x0+inHi-sMinX)*4]
	dp := line[inLo*4 : inHi*4]
	lim := cnt * 4
	_ = sp[lim-1]
	_ = dp[lim-1]
	for o := 0; o < lim; o += 4 {
		dp[o] = uint16(sp[o]) << 8
		dp[o+1] = uint16(sp[o+1]) << 8
		dp[o+2] = uint16(sp[o+2]) << 8
		dp[o+3] = uint16(sp[o+3]) << 8
	}
	if inHi < pw {
		if edge == EdgeNone {
			clear(line[inHi*4 : pw*4])
		} else {
			si := rowOff + (sMaxX-1-sMinX)*4
			p := src.Pix[si : si+4 : si+4]
			c0, c1, c2, c3 := uint16(p[0])<<8, uint16(p[1])<<8, uint16(p[2])<<8, uint16(p[3])<<8
			for o := inHi * 4; o < pw*4; o += 4 {
				line[o], line[o+1], line[o+2], line[o+3] = c0, c1, c2, c3
			}
		}
	}
}

// gaussianBlur is GaussianBlur at full resolution.
func gaussianBlur(src *image.RGBA, r image.Rectangle, px, py blurPlan, edge EdgeMode) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() || src == nil {
		return dst
	}
	if edge == EdgeNone {
		reach := image.Rect(src.Rect.Min.X-px.margin, src.Rect.Min.Y-py.margin, src.Rect.Max.X+px.margin, src.Rect.Max.Y+py.margin)
		if reach.Intersect(r).Empty() {
			return dst
		}
	}
	w, h := r.Dx(), r.Dy()
	mx, my := px.margin, py.margin
	pw, ph := w+2*mx, h+2*my
	if !sizeOK(pw, ph) || !sizeOK(w*4, ph) {
		return dst
	}
	rowLen := w * 4
	rowStride := rowLen
	// Avoid power-of-two L1 cache set aliasing in vertical passes (e.g. w=512 -> 4096 B).
	if rowStride >= 256 && rowStride%64 == 0 {
		rowStride += 16
	}
	if !sizeOK(rowStride, ph) {
		return dst
	}
	// pooled (zeroed) temporaries: filters re-run on every repaint of
	// their group
	bufA := getU16(rowStride * ph)
	bufB := getU16(rowStride * ph)
	defer putU16(bufA)
	defer putU16(bufB)
	x0 := r.Min.X - mx
	rows := func(y0, y1 int) {
		line := make([]uint16, pw*4)
		ltmp := make([]uint16, pw*4)
		for yy := y0; yy < y1; yy++ {
			y := r.Min.Y - my + yy
			sy, ok := mapCoord(y, src.Rect.Min.Y, src.Rect.Max.Y, edge)
			if !ok {
				// Row outside the source (edgeMode none): it blurs to zero and
				// bufA is already zeroed. Skipping these keeps huge deviations on
				// small inputs cheap (the padding is ~3*sigma rows each side).
				continue
			}
			loadPaddedRow(line, src, sy, x0, pw, edge)
			res := line
			if !px.none() {
				res = px.apply1DRGBA(line, ltmp, pw)
			}
			copy(bufA[yy*rowStride:yy*rowStride+rowLen], res[mx*4:mx*4+rowLen])
			// apply1DRGBA may have swapped buffers; keep line/ltmp distinct
			if &res[0] == &ltmp[0] {
				line, ltmp = ltmp, line
			}
		}
	}
	if rowLen*ph < parallelMin {
		rows(0, ph)
	} else {
		parallelFor(ph, max(1, parallelMin/(4*pw)), rows)
	}
	res := bufA
	if !py.none() {
		res = py.applyRows(bufA, bufB, rowLen, rowStride, ph)
	}
	finish := func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := res[(y+my)*rowStride : (y+my)*rowStride+rowLen]
			di := y * dst.Stride
			out := dst.Pix[di : di+rowLen]
			_ = row[rowLen-1]
			_ = out[rowLen-1]
			for i := 0; i < rowLen; i += 4 {
				a := uint8((row[i+3] + 128) >> 8)
				cr := uint8((row[i] + 128) >> 8)
				cg := uint8((row[i+1] + 128) >> 8)
				cb := uint8((row[i+2] + 128) >> 8)
				out[i], out[i+1], out[i+2], out[i+3] = min(cr, a), min(cg, a), min(cb, a), a
			}
		}
	}
	if rowLen*h < parallelMin {
		finish(0, h)
	} else {
		parallelFor(h, max(1, parallelMin/rowLen), finish)
	}
	return dst
}

// BlurAlpha blurs an alpha mask in place with a Gaussian of the given
// deviation (three box blurs for sigma >= 2). Values outside the mask bounds
// are treated as zero, so callers should pad the mask by ~3*sigma.
func BlurAlpha(a *image.Alpha, sigma float64) {
	if a == nil || a.Rect.Empty() {
		return
	}
	p := makePlan(sigma)
	if p.none() {
		return
	}
	blurAlphaFull(a, p)
}

func blurAlphaFull(a *image.Alpha, p blurPlan) {
	w, h := a.Rect.Dx(), a.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	rowStride := w
	if rowStride >= 256 && rowStride%64 == 0 {
		rowStride += 16
	}
	if !sizeOK(rowStride, h) {
		return
	}
	buf := getU16(rowStride * h)
	tmp := getU16(rowStride * h)
	defer putU16(buf)
	defer putU16(tmp)
	rows := func(y0, y1 int) {
		line := make([]uint16, w)
		ltmp := make([]uint16, w)
		for y := y0; y < y1; y++ {
			row := a.Pix[y*a.Stride : y*a.Stride+w]
			for x, v := range row {
				line[x] = uint16(v) << 8
			}
			res := p.apply1DAlpha(line, ltmp, w)
			copy(buf[y*rowStride:y*rowStride+w], res)
			if &res[0] == &ltmp[0] {
				line, ltmp = ltmp, line
			}
		}
	}
	if w*h < parallelMin {
		rows(0, h)
	} else {
		parallelFor(h, max(1, parallelMin/(4*w)), rows)
	}
	res := p.applyRows(buf, tmp, w, rowStride, h)
	finish := func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := a.Pix[y*a.Stride : y*a.Stride+w]
			src := res[y*rowStride : y*rowStride+w]
			_ = row[w-1]
			_ = src[w-1]
			x := 0
			for ; x+3 < w; x += 4 {
				row[x] = uint8((src[x] + 128) >> 8)
				row[x+1] = uint8((src[x+1] + 128) >> 8)
				row[x+2] = uint8((src[x+2] + 128) >> 8)
				row[x+3] = uint8((src[x+3] + 128) >> 8)
			}
			for ; x < w; x++ {
				row[x] = uint8((src[x] + 128) >> 8)
			}
		}
	}
	if w*h < parallelMin {
		finish(0, h)
	} else {
		parallelFor(h, max(1, parallelMin/w), finish)
	}
}

// BlurMargin returns how far (in pixels) a blur of the given deviation
// spreads, i.e. how much callers should pad regions for shadows/blurs.
func BlurMargin(sigma float64) int {
	p := makePlan(sigma)
	return p.margin
}

// DropShadow implements feDropShadow: the alpha of src is blurred with
// stdDev, offset by (dx, dy) (rounded to whole pixels), colored with c and
// composited under src.
func DropShadow(src *image.RGBA, r image.Rectangle, dx, dy, stdDev float64, c color.NRGBA) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() || src == nil {
		return dst
	}
	if c.A == 0 {
		copyRegion(dst, src)
		return dst
	}
	ox, oy := roundOff(dx), roundOff(dy)
	if !okShift(r, ox, oy) {
		return dst
	}
	m := BlurMargin(stdDev)
	// shadow sample area in source coordinates
	sr := r.Sub(image.Pt(ox, oy))
	ar := sr.Inset(-m)
	var mask *image.Alpha
	var maskBuf []uint8
	inMask := ar.Intersect(src.Rect)
	if !inMask.Empty() && sizeOK(ar.Dx(), ar.Dy()) {
		aw, ah := ar.Dx(), ar.Dy()
		maskBuf = getU8(aw * ah)
		defer putU8(maskBuf)
		mask = &image.Alpha{Pix: maskBuf, Stride: aw, Rect: ar}
		for y := inMask.Min.Y; y < inMask.Max.Y; y++ {
			sp := src.Pix[src.PixOffset(inMask.Min.X, y):src.PixOffset(inMask.Max.X, y)]
			mp := mask.Pix[mask.PixOffset(inMask.Min.X, y):mask.PixOffset(inMask.Max.X, y)]
			w := inMask.Dx()
			_ = mp[w-1]
			_ = sp[w*4-1]
			for x := 0; x < w; x++ {
				mp[x] = sp[x*4+3]
			}
		}
		BlurAlpha(mask, stdDev)
	}
	// Precompute premultiplied shadow RGBA for every 8-bit blurred alpha value.
	var shLUT [256][4]uint8
	cr, cg, cb, ca := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255, float64(c.A)/255
	for i := 1; i < 256; i++ {
		sa := float64(i) / 255 * ca
		shLUT[i] = [4]uint8{to8(cr * sa), to8(cg * sa), to8(cb * sa), to8(sa)}
	}
	srcRect := src.Rect
	comp := func(y0, y1 int) {
		w := r.Dx()
		for y := y0; y < y1; y++ {
			dp := dst.Pix[dst.PixOffset(r.Min.X, y) : dst.PixOffset(r.Min.X, y)+w*4]
			hasSrcY := y >= srcRect.Min.Y && y < srcRect.Max.Y
			var sp []uint8
			if hasSrcY {
				sp = src.Pix[(y-srcRect.Min.Y)*src.Stride:]
			}
			var mp []uint8
			if mask != nil && y-oy >= ar.Min.Y && y-oy < ar.Max.Y {
				mp = mask.Pix[(y-oy-ar.Min.Y)*mask.Stride:]
			}
			for xx := 0; xx < w; xx++ {
				x := r.Min.X + xx
				var pr, pg, pb, pa uint8
				if hasSrcY && x >= srcRect.Min.X && x < srcRect.Max.X {
					si := (x - srcRect.Min.X) * 4
					pr, pg, pb, pa = sp[si], sp[si+1], sp[si+2], sp[si+3]
				}
				di := xx * 4
				if pa == 255 {
					dp[di], dp[di+1], dp[di+2], dp[di+3] = pr, pg, pb, 255
					continue
				}
				var ma uint8
				if mp != nil {
					if mx := x - ox - ar.Min.X; mx >= 0 && mx < ar.Dx() {
						ma = mp[mx]
					}
				}
				if pa == 0 {
					if ma != 0 {
						sh := shLUT[ma]
						dp[di], dp[di+1], dp[di+2], dp[di+3] = sh[0], sh[1], sh[2], sh[3]
					}
					continue
				}
				if ma == 0 {
					dp[di], dp[di+1], dp[di+2], dp[di+3] = pr, pg, pb, pa
					continue
				}
				sh := shLUT[ma]
				ia := uint8(255 - pa)
				dp[di] = addSat8(pr, mul8(sh[0], ia))
				dp[di+1] = addSat8(pg, mul8(sh[1], ia))
				dp[di+2] = addSat8(pb, mul8(sh[2], ia))
				dp[di+3] = addSat8(pa, mul8(sh[3], ia))
			}
		}
	}
	if r.Dx()*r.Dy()*4 < parallelMin {
		comp(r.Min.Y, r.Max.Y)
	} else {
		parallelFor(r.Dy(), max(1, parallelMin/(4*r.Dx())), func(lo, hi int) {
			comp(r.Min.Y+lo, r.Min.Y+hi)
		})
	}
	return dst
}

func addSat8(a, b uint8) uint8 {
	s := uint16(a) + uint16(b)
	if s > 255 {
		return 255
	}
	return uint8(s)
}
