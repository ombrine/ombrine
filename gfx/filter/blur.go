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
	kernel []int64  // gaussian weights (sum 1<<16), offsets -k..k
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
	ker := make([]int64, 2*k+1)
	var isum int64
	for i := range w {
		ker[i] = int64(math.Round(w[i] / sum * 65536))
		isum += ker[i]
	}
	ker[k] += 65536 - isum // exact normalisation
	return blurPlan{kernel: ker, margin: k}
}

// apply1D blurs a line of n elements with interleaved nch channels (stride
// nch). Values outside the line are zero. src and tmp are scratch-swapped;
// the result is returned (it is one of src/tmp).
func (p *blurPlan) apply1D(src, tmp []uint16, n, nch int) []uint16 {
	if p.kernel != nil {
		k := (len(p.kernel) - 1) / 2
		for i := 0; i < n; i++ {
			lo, hi := i-k, i+k
			if lo < 0 {
				lo = 0
			}
			if hi > n-1 {
				hi = n - 1
			}
			for c := 0; c < nch; c++ {
				var acc int64
				for j := lo; j <= hi; j++ {
					acc += p.kernel[j-i+k] * int64(src[j*nch+c])
				}
				tmp[i*nch+c] = uint16((acc + 32768) >> 16)
			}
		}
		return tmp
	}
	for _, bx := range p.boxes {
		lo, hi := bx[0], bx[1]
		d := hi - lo + 1
		half := uint64(d / 2)
		inv := (uint64(1)<<32 + uint64(d) - 1) / uint64(d)
		for c := 0; c < nch; c++ {
			// running sum over src[i+lo .. i+hi] (zero outside [0,n))
			var sum uint64
			for j := max(lo, 0); j <= hi && j < n; j++ {
				sum += uint64(src[j*nch+c])
			}
			for i := 0; i < n; i++ {
				tmp[i*nch+c] = uint16(((sum + half) * inv) >> 32)
				if out := i + lo; out >= 0 && out < n {
					sum -= uint64(src[out*nch+c])
				}
				if in := i + hi + 1; in < n && in >= 0 {
					sum += uint64(src[in*nch+c])
				}
			}
		}
		src, tmp = tmp, src
	}
	return src
}

// applyRows blurs a 2D buffer vertically: rows of rowLen uint16 values, h rows.
// Returns the buffer holding the result.
func (p *blurPlan) applyRows(src, tmp []uint16, rowLen, h int) []uint16 {
	if rowLen*h < parallelMin || rowLen < 2*parallelCols {
		return p.applyCols(src, tmp, rowLen, h, 0, rowLen)
	}
	// columns are independent: split them between goroutines (each
	// writes only its columns of both buffers, so the buffer the result
	// ends in is the same for all)
	var res []uint16
	parallelFor(rowLen, parallelCols, func(c0, c1 int) {
		r := p.applyCols(src, tmp, rowLen, h, c0, c1)
		if c0 == 0 {
			res = r
		}
	})
	return res
}

// applyCols is applyRows for columns [c0, c1) of every row.
func (p *blurPlan) applyCols(src, tmp []uint16, rowLen, h, c0, c1 int) []uint16 {
	n := c1 - c0
	if p.kernel != nil {
		k := (len(p.kernel) - 1) / 2
		acc := make([]int64, n)
		for y := 0; y < h; y++ {
			for i := range acc {
				acc[i] = 0
			}
			for j := -k; j <= k; j++ {
				yy := y + j
				if yy < 0 || yy >= h {
					continue
				}
				w := p.kernel[j+k]
				row := src[yy*rowLen+c0 : yy*rowLen+c1]
				for i, v := range row {
					acc[i] += w * int64(v)
				}
			}
			out := tmp[y*rowLen+c0 : y*rowLen+c1]
			for i := range out {
				out[i] = uint16((acc[i] + 32768) >> 16)
			}
		}
		return tmp
	}
	sum := make([]uint64, n)
	for _, bx := range p.boxes {
		lo, hi := bx[0], bx[1]
		d := hi - lo + 1
		half := uint64(d / 2)
		inv := (uint64(1)<<32 + uint64(d) - 1) / uint64(d)
		for i := range sum {
			sum[i] = 0
		}
		for j := max(lo, 0); j <= hi && j < h; j++ {
			row := src[j*rowLen+c0 : j*rowLen+c1]
			for i, v := range row {
				sum[i] += uint64(v)
			}
		}
		for y := 0; y < h; y++ {
			out := tmp[y*rowLen+c0 : y*rowLen+c1]
			o, in := y+lo, y+hi+1
			switch {
			case o >= 0 && o < h && in >= 0 && in < h:
				ro := src[o*rowLen+c0 : o*rowLen+c1]
				ri := src[in*rowLen+c0 : in*rowLen+c1]
				for i := range out {
					v := sum[i]
					out[i] = uint16(((v + half) * inv) >> 32)
					sum[i] = v - uint64(ro[i]) + uint64(ri[i])
				}
			default:
				for i := range out {
					out[i] = uint16(((sum[i] + half) * inv) >> 32)
				}
				if o >= 0 && o < h {
					ro := src[o*rowLen+c0 : o*rowLen+c1]
					for i, v := range ro {
						sum[i] -= uint64(v)
					}
				}
				if in >= 0 && in < h {
					ri := src[in*rowLen+c0 : in*rowLen+c1]
					for i, v := range ri {
						sum[i] += uint64(v)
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
	// pooled (zeroed) temporaries: filters re-run on every repaint of
	// their group
	bufA := getU16(rowLen * ph)
	bufB := getU16(rowLen * ph)
	defer putU16(bufA)
	defer putU16(bufB)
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
			// build padded row
			for i := range line {
				line[i] = 0
			}
			{
				for xx := 0; xx < pw; xx++ {
					x := r.Min.X - mx + xx
					sx, ok := mapCoord(x, src.Rect.Min.X, src.Rect.Max.X, edge)
					if !ok {
						continue
					}
					si := (sy-src.Rect.Min.Y)*src.Stride + (sx-src.Rect.Min.X)*4
					p := src.Pix[si : si+4 : si+4]
					line[xx*4] = uint16(p[0]) * 257
					line[xx*4+1] = uint16(p[1]) * 257
					line[xx*4+2] = uint16(p[2]) * 257
					line[xx*4+3] = uint16(p[3]) * 257
				}
			}
			res := line
			if !px.none() {
				res = px.apply1D(line, ltmp, pw, 4)
			}
			copy(bufA[yy*rowLen:yy*rowLen+rowLen], res[mx*4:mx*4+rowLen])
			// apply1D may have swapped buffers; keep line/ltmp distinct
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
		res = py.applyRows(bufA, bufB, rowLen, ph)
	}
	for y := 0; y < h; y++ {
		row := res[(y+my)*rowLen : (y+my)*rowLen+rowLen]
		di := y * dst.Stride
		out := dst.Pix[di : di+rowLen]
		for i := 0; i < rowLen; i += 4 {
			a := uint8((uint32(row[i+3])*255 + 32767) / 65535)
			cr := uint8((uint32(row[i])*255 + 32767) / 65535)
			cg := uint8((uint32(row[i+1])*255 + 32767) / 65535)
			cb := uint8((uint32(row[i+2])*255 + 32767) / 65535)
			out[i], out[i+1], out[i+2], out[i+3] = min(cr, a), min(cg, a), min(cb, a), a
		}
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
	w, h := a.Rect.Dx(), a.Rect.Dy()
	buf := getU16(w * h)
	tmp := getU16(w * h)
	defer putU16(buf)
	defer putU16(tmp)
	rows := func(y0, y1 int) {
		line := make([]uint16, w)
		ltmp := make([]uint16, w)
		for y := y0; y < y1; y++ {
			row := a.Pix[y*a.Stride : y*a.Stride+w]
			for x, v := range row {
				line[x] = uint16(v) * 257
			}
			res := p.apply1D(line, ltmp, w, 1)
			copy(buf[y*w:y*w+w], res)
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
	res := p.applyRows(buf, tmp, w, h)
	for y := 0; y < h; y++ {
		row := a.Pix[y*a.Stride : y*a.Stride+w]
		src := res[y*w : y*w+w]
		for x := range row {
			row[x] = uint8((uint32(src[x])*255 + 32767) / 65535)
		}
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
	ox, oy := roundOff(dx), roundOff(dy)
	if !okShift(r, ox, oy) {
		return dst
	}
	m := BlurMargin(stdDev)
	// shadow sample area in source coordinates
	sr := r.Sub(image.Pt(ox, oy))
	ar := sr.Inset(-m)
	var mask *image.Alpha
	if sizeOK(ar.Dx(), ar.Dy()) {
		mask = image.NewAlpha(ar)
		in := ar.Intersect(src.Rect)
		for y := in.Min.Y; y < in.Max.Y; y++ {
			si := src.PixOffset(in.Min.X, y)
			mi := mask.PixOffset(in.Min.X, y)
			for x := in.Min.X; x < in.Max.X; x++ {
				mask.Pix[mi] = src.Pix[si+3]
				si += 4
				mi++
			}
		}
		BlurAlpha(mask, stdDev)
	}
	cr, cg, cb, ca := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255, float64(c.A)/255
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		for x := r.Min.X; x < r.Max.X; x++ {
			var sa float64
			if mask != nil {
				sa = float64(mask.AlphaAt(x-ox, y-oy).A) / 255 * ca
			}
			// shadow premultiplied
			shR, shG, shB, shA := cr*sa, cg*sa, cb*sa, sa
			pr, pg, pb, pa := at(src, x, y, EdgeNone)
			fa := float64(pa) / 255
			dst.Pix[di] = to8(float64(pr)/255 + shR*(1-fa))
			dst.Pix[di+1] = to8(float64(pg)/255 + shG*(1-fa))
			dst.Pix[di+2] = to8(float64(pb)/255 + shB*(1-fa))
			dst.Pix[di+3] = to8(fa + shA*(1-fa))
			di += 4
		}
	}
	return dst
}
