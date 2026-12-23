// Package ipred implements AV1 intra prediction: the intra prediction
// process of spec section 7.11.2 (edge preparation, Paeth, recursive
// filter-intra, directional prediction with corner filter, edge filter and
// edge upsampling, DC and the smooth predictors) and predict chroma from
// luma (7.11.5). Palette prediction (7.11.4) lives in the core decoder.
//
// Variable names follow the specification. Samples are uint16 for every bit
// depth; a plane is a flat slice addressed as buf[y*stride+x].
//
// Every entry point validates its parameters against the slice lengths
// before touching memory, so a corrupt stream yields garbage pixels or no
// prediction at all, never a panic.
package ipred

import (
	"math"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Params carries the inputs of the spec's predict_intra call plus the global
// state it reads.
type Params struct {
	Plane                                              int // 0 = luma
	X, Y                                               int // top-left sample of the transform block in the plane
	HaveLeft, HaveAbove, HaveAboveRight, HaveBelowLeft bool
	// Mode is DC_PRED..PAETH_PRED (for chroma: UVMode; UV_CFL_PRED blocks
	// are predicted with DC_PRED by the caller and then PredictCfL is
	// applied).
	Mode         int
	Log2W, Log2H int // size of the region to predict (2..6 each)
	// MaxX and MaxY are the largest valid sample coordinates of the plane,
	// as computed in 7.11.2 from MiCols/MiRows and the subsampling.
	MaxX, MaxY      int
	BitDepth        int  // 8, 10 or 12
	UseFilterIntra  bool // use_filter_intra; only honoured when Plane == 0
	FilterIntraMode int  // filter_intra_mode
	AngleDelta      int  // AngleDeltaY (plane 0) or AngleDeltaUV, -3..3
	// EnableIntraEdgeFilter is enable_intra_edge_filter from the sequence
	// header.
	EnableIntraEdgeFilter bool
	// FilterType is the result of get_filter_type(plane) (7.11.2.8),
	// computed by the caller (0 or 1).
	FilterType int
}

const (
	// edgeOff is the array index of AboveRow[0] / LeftCol[0]. Indices down
	// to -2 are used (upsampling writes buf[-2]).
	edgeOff = 16
	// edgeLen covers indices -edgeOff .. w+h (w+h <= 128) with room to
	// spare; the largest index read is w+h-1 (directional maxBaseX).
	edgeLen = edgeOff + 128 + 16

	// maxCoord bounds every coordinate and stride: AV1 frames are at most
	// 65536 samples per side, plus the core's padding. It must not be
	// smaller than any plane the core allocates, or blocks of a valid
	// frame would silently not be predicted. Index products are checked
	// separately (fitsIndex), for 32-bit platforms.
	maxCoord = 1 << 17
)

// Predictor holds reusable scratch buffers. The zero value is ready to use.
// A Predictor must not be used by several goroutines at once.
type Predictor struct {
	above [edgeLen]uint16 // AboveRow[i] is above[edgeOff+i]
	left  [edgeLen]uint16 // LeftCol[i] is left[edgeOff+i]
	edge  [edgeLen]uint16 // copy of an edge for the edge filter / upsampler
	col   [64]int32       // per-column base/shift for zone 3
}

func clip1(v, maxV int) uint16 {
	if v < 0 {
		return 0
	}
	if v > maxV {
		return uint16(maxV)
	}
	return uint16(v)
}

func round2Signed(x int, n uint) int {
	if x >= 0 {
		return (x + (1 << (n - 1))) >> n
	}
	return -((-x + (1 << (n - 1))) >> n)
}

func validBitDepth(bd int) bool { return bd == 8 || bd == 10 || bd == 12 }

// fitsIndex reports whether rows*stride (both non-negative) fits an int,
// so that sample indices up to it cannot overflow. A plane that large
// cannot exist, so this never rejects a real block.
func fitsIndex(rows, stride int) bool {
	return uint64(rows)*uint64(stride) <= uint64(math.MaxInt)
}

// Predict writes the w x h prediction into buf (the whole plane,
// CurrFrame[plane]; sample (x,y) is buf[y*stride+x]). It reads the already
// reconstructed neighbours from buf exactly as the spec does. Parameters
// that could not come from a conformant stream, or that would read or write
// outside buf, make Predict return without writing anything.
func (p *Predictor) Predict(buf []uint16, stride int, prm *Params) {
	if prm == nil {
		return
	}
	log2W, log2H := prm.Log2W, prm.Log2H
	if log2W < 2 || log2W > 6 || log2H < 2 || log2H > 6 {
		return
	}
	mode := prm.Mode
	if mode < DC_PRED || mode > PAETH_PRED || !validBitDepth(prm.BitDepth) {
		return
	}
	w, h := 1<<log2W, 1<<log2H
	x, y := prm.X, prm.Y
	maxX, maxY := prm.MaxX, prm.MaxY
	haveLeft, haveAbove := prm.HaveLeft, prm.HaveAbove
	if stride <= 0 || stride > maxCoord || x < 0 || y < 0 || maxX < x || maxY < y ||
		maxX > maxCoord || maxY > maxCoord || (haveLeft && x == 0) || (haveAbove && y == 0) ||
		!fitsIndex(maxY+2*64, stride) {
		return
	}
	aboveLimit := x + w - 1
	if prm.HaveAboveRight {
		aboveLimit += w
	}
	aboveLimit = min(aboveLimit, maxX)
	leftLimit := y + h - 1
	if prm.HaveBelowLeft {
		leftLimit += h
	}
	leftLimit = min(leftLimit, maxY)
	// Highest index touched: the bottom-right output sample, the end of the
	// above row and the bottom of the left column.
	last := (y+h-1)*stride + x + w - 1
	if haveAbove {
		last = max(last, (y-1)*stride+aboveLimit)
	}
	if haveLeft {
		last = max(last, leftLimit*stride+x-1)
	}
	if last >= len(buf) {
		return
	}

	maxV := 1<<prm.BitDepth - 1
	half := 1 << (prm.BitDepth - 1)
	n := w + h
	o := edgeOff

	// AboveRow[0..n-1].
	above := p.above[o : o+n]
	switch {
	case haveAbove:
		row := (y - 1) * stride
		cnt := min(n, aboveLimit-x+1)
		copy(above, buf[row+x:row+x+cnt])
		fill16(above[cnt:], buf[row+aboveLimit])
	case haveLeft:
		fill16(above, buf[y*stride+x-1])
	default:
		fill16(above, uint16(half-1))
	}
	// LeftCol[0..n-1].
	left := p.left[o : o+n]
	switch {
	case haveLeft:
		pos := y*stride + x - 1
		cnt := min(n, leftLimit-y+1)
		for i := 0; i < cnt; i++ {
			left[i] = buf[pos]
			pos += stride
		}
		fill16(left[cnt:], buf[leftLimit*stride+x-1])
	case haveAbove:
		fill16(left, buf[(y-1)*stride+x])
	default:
		fill16(left, uint16(half+1))
	}
	// AboveRow[-1] and LeftCol[-1].
	var corner uint16
	switch {
	case haveAbove && haveLeft:
		corner = buf[(y-1)*stride+x-1]
	case haveAbove:
		corner = buf[(y-1)*stride+x]
	case haveLeft:
		corner = buf[y*stride+x-1]
	default:
		corner = uint16(half)
	}
	p.above[o-1] = corner
	p.left[o-1] = corner

	switch {
	case prm.Plane == 0 && prm.UseFilterIntra:
		if prm.FilterIntraMode < 0 || prm.FilterIntraMode >= INTRA_FILTER_MODES {
			return
		}
		p.recursive(buf, stride, x, y, w, h, prm.FilterIntraMode, maxV)
	case mode >= V_PRED && mode <= D67_PRED:
		if prm.AngleDelta < -MAX_ANGLE_DELTA || prm.AngleDelta > MAX_ANGLE_DELTA {
			return
		}
		p.directional(buf, stride, prm, w, h, maxV)
	case mode == SMOOTH_PRED:
		p.smooth(buf, stride, x, y, w, h)
	case mode == SMOOTH_V_PRED:
		p.smoothV(buf, stride, x, y, w, h)
	case mode == SMOOTH_H_PRED:
		p.smoothH(buf, stride, x, y, w, h)
	case mode == DC_PRED:
		p.dc(buf, stride, x, y, log2W, log2H, haveLeft, haveAbove, maxV, half)
	default: // PAETH_PRED
		p.paeth(buf, stride, x, y, w, h)
	}
}

func fill16(s []uint16, v uint16) {
	for i := range s {
		s[i] = v
	}
}

// fillBlock sets the w x h block at (x,y) to v.
func fillBlock(buf []uint16, stride, x, y, w, h int, v uint16) {
	pos := y*stride + x
	first := buf[pos : pos+w]
	fill16(first, v)
	for i := 1; i < h; i++ {
		pos += stride
		copy(buf[pos:pos+w], first)
	}
}

// dc is the DC intra prediction process (7.11.2.5).
func (p *Predictor) dc(buf []uint16, stride, x, y, log2W, log2H int, haveLeft, haveAbove bool, maxV, half int) {
	w, h := 1<<log2W, 1<<log2H
	o := edgeOff
	var avg int
	switch {
	case haveLeft && haveAbove:
		sum := 0
		for _, v := range p.left[o : o+h] {
			sum += int(v)
		}
		for _, v := range p.above[o : o+w] {
			sum += int(v)
		}
		sum += (w + h) >> 1
		if w == h {
			avg = sum >> (log2W + 1)
		} else {
			avg = sum / (w + h)
		}
	case haveLeft:
		sum := 0
		for _, v := range p.left[o : o+h] {
			sum += int(v)
		}
		avg = int(clip1((sum+(h>>1))>>log2H, maxV))
	case haveAbove:
		sum := 0
		for _, v := range p.above[o : o+w] {
			sum += int(v)
		}
		avg = int(clip1((sum+(w>>1))>>log2W, maxV))
	default:
		avg = half
	}
	fillBlock(buf, stride, x, y, w, h, uint16(avg))
}

// paeth is the basic intra prediction process (7.11.2.2).
func (p *Predictor) paeth(buf []uint16, stride, x, y, w, h int) {
	o := edgeOff
	tl := int(p.above[o-1])
	above := p.above[o : o+w]
	left := p.left[o : o+h]
	pos := y*stride + x
	for i := 0; i < h; i++ {
		l := int(left[i])
		row := buf[pos : pos+w]
		for j := range row {
			a := int(above[j])
			base := a + l - tl
			pLeft := abs(base - l)
			pTop := abs(base - a)
			pTopLeft := abs(base - tl)
			switch {
			case pLeft <= pTop && pLeft <= pTopLeft:
				row[j] = uint16(l)
			case pTop <= pTopLeft:
				row[j] = uint16(a)
			default:
				row[j] = uint16(tl)
			}
		}
		pos += stride
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// smooth is the SMOOTH_PRED case of 7.11.2.6.
func (p *Predictor) smooth(buf []uint16, stride, x, y, w, h int) {
	o := edgeOff
	wX := smWeights[w : 2*w]
	wY := smWeights[h : 2*h]
	above := p.above[o : o+w]
	left := p.left[o : o+h]
	bottom := int(left[h-1])
	right := int(above[w-1])
	pos := y*stride + x
	for i := 0; i < h; i++ {
		wy := int(wY[i])
		rowC := (256-wy)*bottom + 256 // includes the Round2 rounding term
		l := int(left[i])
		row := buf[pos : pos+w]
		for j := range row {
			wx := int(wX[j])
			v := wy*int(above[j]) + rowC + wx*l + (256-wx)*right
			row[j] = uint16(v >> 9)
		}
		pos += stride
	}
}

// smoothV is the SMOOTH_V_PRED case of 7.11.2.6.
func (p *Predictor) smoothV(buf []uint16, stride, x, y, w, h int) {
	o := edgeOff
	wY := smWeights[h : 2*h]
	above := p.above[o : o+w]
	bottom := int(p.left[o+h-1])
	pos := y*stride + x
	for i := 0; i < h; i++ {
		wy := int(wY[i])
		rowC := (256-wy)*bottom + 128
		row := buf[pos : pos+w]
		for j := range row {
			row[j] = uint16((wy*int(above[j]) + rowC) >> 8)
		}
		pos += stride
	}
}

// smoothH is the SMOOTH_H_PRED case of 7.11.2.6.
func (p *Predictor) smoothH(buf []uint16, stride, x, y, w, h int) {
	o := edgeOff
	wX := smWeights[w : 2*w]
	left := p.left[o : o+h]
	right := int(p.above[o+w-1])
	// Per-column constant part: (256 - wX[j]) * right + 128.
	var colC [64]int32
	for j := 0; j < w; j++ {
		colC[j] = int32((256-int(wX[j]))*right + 128)
	}
	cc := colC[:w]
	pos := y*stride + x
	for i := 0; i < h; i++ {
		l := int(left[i])
		row := buf[pos : pos+w]
		for j := range row {
			row[j] = uint16((int(wX[j])*l + int(cc[j])) >> 8)
		}
		pos += stride
	}
}

// recursive is the recursive intra prediction process (7.11.2.3). The
// prediction is written straight into buf; later 4x2 blocks read the
// already predicted samples back from buf, as the spec reads pred.
func (p *Predictor) recursive(buf []uint16, stride, x, y, w, h, filterMode, maxV int) {
	o := edgeOff
	taps := &Intra_Filter_Taps[filterMode]
	w4, h2 := w>>2, h>>1
	var pv [7]int
	for i2 := 0; i2 < h2; i2++ {
		r0 := (y+2*i2)*stride + x // first output row of this 4x2 row
		r1 := r0 + stride
		for j4 := 0; j4 < w4; j4++ {
			c := j4 << 2
			if i2 == 0 {
				for i := 0; i < 5; i++ {
					pv[i] = int(p.above[o+c+i-1])
				}
			} else {
				up := r0 - stride + c
				if j4 == 0 {
					pv[0] = int(p.left[o+(i2<<1)-1])
				} else {
					pv[0] = int(buf[up-1])
				}
				src := buf[up : up+4]
				pv[1], pv[2], pv[3], pv[4] = int(src[0]), int(src[1]), int(src[2]), int(src[3])
			}
			if j4 == 0 {
				pv[5] = int(p.left[o+(i2<<1)])
				pv[6] = int(p.left[o+(i2<<1)+1])
			} else {
				pv[5] = int(buf[r0+c-1])
				pv[6] = int(buf[r1+c-1])
			}
			out0 := buf[r0+c : r0+c+4]
			out1 := buf[r1+c : r1+c+4]
			for k := 0; k < 8; k++ {
				t := &taps[k]
				pr := t[0]*pv[0] + t[1]*pv[1] + t[2]*pv[2] + t[3]*pv[3] +
					t[4]*pv[4] + t[5]*pv[5] + t[6]*pv[6]
				v := clip1(round2Signed(pr, INTRA_FILTER_SCALE_BITS), maxV)
				if k < 4 {
					out0[k] = v
				} else {
					out1[k-4] = v
				}
			}
		}
	}
}
