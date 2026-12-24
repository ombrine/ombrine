// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package ipred implements VP9 intra prediction: the edge preparation and
// the ten predictors of the VP9 specification section 8.5.1 (bit-exact with
// libvpx vp9/common/vp9_reconintra.c + vpx_dsp/intrapred.c as used by the
// decoder, high bit depth included).
//
// Edge rules (spec 8.5.1 = libvpx build_intra_predictors under the
// decoder's invariants), with base = 1<<(bd-1):
//
//   - aboveRow[i], i < n: base-1 if !HaveAbove, else the sample at
//     (Min(MaxX, X+i), Y-1).
//   - aboveRow[i], n <= i < 2n (only D45 and D63 read these): the sample at
//     (Min(MaxX, X+i), Y-1) if HaveAbove && HaveAboveRight && n == 4,
//     otherwise aboveRow[n-1] (libvpx never uses above-right samples for
//     8x8 and larger transform blocks; base-1 when !HaveAbove).
//   - aboveRow[-1]: (Min(MaxX, X-1), Y-1) if HaveAbove && HaveLeft, base+1
//     if only HaveAbove, base-1 otherwise.
//   - leftCol[i]: (X-1, Min(MaxY, Y+i)) if HaveLeft, else base+1.
//
// libvpx's 4x4 D45 / D63 are the plain vpx_d45_predictor_4x4_c /
// vpx_d63_predictor_4x4_c (bottom-right D45 sample = aboveRow[7]), which
// equal the spec's formulas; the "d45e"/"d63e" variants are not used by the
// VP9 decoder. For n >= 8 libvpx's d45 (last row-0 sample = aboveRow[n-1])
// and d63 (rows padded with aboveRow[n-1]) also equal the spec's formulas
// because the above-right half is a replica of aboveRow[n-1] there.
//
// Predict does not allocate; edges live in small arrays on the stack.
//
// Owned by the VP9 DSP agent.
package ipred

// Pixel is a sample type: uint8 for 8-bit streams, uint16 for 10/12-bit.
type Pixel interface{ ~uint8 | ~uint16 }

// Intra modes (libvpx PREDICTION_MODE order, as coded in the bitstream).
const (
	DC_PRED   = 0
	V_PRED    = 1
	H_PRED    = 2
	D45_PRED  = 3
	D135_PRED = 4
	D117_PRED = 5
	D153_PRED = 6
	D207_PRED = 7
	D63_PRED  = 8
	TM_PRED   = 9
)

// Block describes one transform block to predict in place.
type Block struct {
	X, Y   int // top-left sample of the block in the plane
	TxSize int // 0..3: 4x4, 8x8, 16x16, 32x32
	Mode   int // DC_PRED .. TM_PRED
	// Availability as computed by the core per spec 8.5.1 / libvpx
	// vp9_predict_intra_block: HaveLeft / HaveAbove (neighbour inside the
	// tile/frame and already decoded), HaveAboveRight (have_right: the
	// above-right samples belong to an already decoded block).
	HaveLeft, HaveAbove, HaveAboveRight bool
	// MaxX/MaxY: last sample column/row of the decoded area of this plane
	// ((MiCols*8) >> subsampling) - 1; edge samples past them replicate the
	// last valid one, as in the spec.
	MaxX, MaxY int
	BitDepth   int // 8, 10, 12
}

// maxStride bounds the stride so that offset arithmetic cannot overflow.
const maxStride = 1 << 28

// Predict builds the above/left edges from the already reconstructed
// samples of buf (row stride `stride`, the current frame's plane before
// loop filtering) with the spec's unavailable-edge rules (base value
// (1<<(bd-1))-1 above, +1 left, ...), then writes the n x n prediction
// (n = 4 << TxSize) at (X, Y). The block may extend past MaxX/MaxY (the
// plane buffer has room for whole 64x64 superblocks). Invalid parameters
// or out-of-range addressing: returns without writing.
//
// HaveAboveRight is the spec's notOnRight / libvpx's have_right; it only
// matters for 4x4 blocks (see the package comment). Requirements checked:
// BitDepth 8 for uint8 samples, 8/10/12 for uint16; X, Y >= 0; X+n <=
// stride; 0 <= MaxX < stride; MaxY >= 0; X >= 1 when HaveLeft and Y >= 1
// when HaveAbove (for the modes that read those edges); every sample read
// or written inside buf.
func Predict[P Pixel](buf []P, stride int, b *Block) {
	if b == nil || uint(b.TxSize) > 3 || uint(b.Mode) > TM_PRED {
		return
	}
	maxV, ok := pixelMax[P](b.BitDepth)
	if !ok {
		return
	}
	n := 4 << b.TxSize
	x, y := b.X, b.Y
	if stride < 1 || stride > maxStride || x < 0 || y < 0 || x > stride-n || y > maxStride ||
		b.MaxX < 0 || b.MaxX >= stride || b.MaxY < 0 || b.MaxY > maxStride {
		return
	}
	dstOff := y*stride + x
	if dstOff+(n-1)*stride+n > len(buf) {
		return
	}
	mode := b.Mode
	needLeft, needAbove := true, true
	switch mode {
	case V_PRED, D45_PRED, D63_PRED:
		needLeft = false
	case H_PRED, D207_PRED:
		needAbove = false
	case DC_PRED:
		needLeft, needAbove = b.HaveLeft, b.HaveAbove
	}
	base := 1 << (b.BitDepth - 1)

	var left [32]P
	if needLeft {
		if b.HaveLeft {
			if x < 1 {
				return
			}
			// Rows read are <= y+n-1 and column x-1 < stride: inside the
			// destination area checked above.
			o := y*stride + x - 1
			if y+n-1 <= b.MaxY {
				for i := 0; i < n; i++ {
					left[i] = buf[o]
					o += stride
				}
			} else {
				for i := 0; i < n; i++ {
					left[i] = buf[min(b.MaxY, y+i)*stride+x-1]
				}
			}
		} else {
			v := P(base + 1)
			for i := 0; i < n; i++ {
				left[i] = v
			}
		}
	}

	// edge[0] is aboveRow[-1], edge[1+i] is aboveRow[i].
	var edge [1 + 64]P
	if needAbove {
		cnt := n
		if mode == D45_PRED || mode == D63_PRED {
			cnt = 2 * n
		}
		if b.HaveAbove {
			if y < 1 {
				return
			}
			// Row y-1, columns <= MaxX < stride: before dstOff.
			row := (y - 1) * stride
			if x+n-1 <= b.MaxX {
				copy(edge[1:1+n], buf[row+x:row+x+n])
			} else {
				for i := 0; i < n; i++ {
					edge[1+i] = buf[row+min(b.MaxX, x+i)]
				}
			}
			if cnt > n {
				if b.HaveAboveRight && n == 4 {
					for i := n; i < cnt; i++ {
						edge[1+i] = buf[row+min(b.MaxX, x+i)]
					}
				} else {
					v := edge[n]
					for i := n; i < cnt; i++ {
						edge[1+i] = v
					}
				}
			}
			switch {
			case mode != TM_PRED && mode != D117_PRED && mode != D135_PRED && mode != D153_PRED:
				// aboveRow[-1] unused.
			case b.HaveLeft:
				if x < 1 {
					return
				}
				edge[0] = buf[row+min(b.MaxX, x-1)]
			default:
				edge[0] = P(base + 1)
			}
		} else {
			v := P(base - 1)
			for i := 0; i <= cnt; i++ {
				edge[i] = v
			}
		}
	}

	dst := buf[dstOff : dstOff+(n-1)*stride+n]
	above := edge[1 : 1+2*n]
	l := left[:n]
	switch mode {
	case DC_PRED:
		predDC(dst, stride, n, above[:n], l, b.HaveAbove, b.HaveLeft, base)
	case V_PRED:
		for i := 0; i < n; i++ {
			copy(dst[i*stride:i*stride+n], above[:n])
		}
	case H_PRED:
		if d8, ok := any(dst).([]uint8); ok {
			predH8(d8, stride, n, any(l).([]uint8))
			return
		}
		for i := 0; i < n; i++ {
			fill(dst[i*stride:i*stride+n], l[i])
		}
	case TM_PRED:
		if d8, ok := any(dst).([]uint8); ok && n >= 8 {
			predTM8(d8, stride, n, any(above).([]uint8), any(l).([]uint8), int(edge[0]))
			return
		}
		predTM(dst, stride, n, above[:n], l, int(edge[0]), maxV)
	case D45_PRED:
		predD45(dst, stride, n, above)
	case D63_PRED:
		predD63(dst, stride, n, above)
	case D207_PRED:
		predD207(dst, stride, n, l)
	case D117_PRED:
		predD117(dst, stride, n, above[:n], l, edge[0])
	case D135_PRED:
		predD135(dst, stride, n, above[:n], l, edge[0])
	case D153_PRED:
		predD153(dst, stride, n, above[:n], l, edge[0])
	}
}

func pixelMax[P Pixel](bd int) (int, bool) {
	var z P
	switch bd {
	case 8:
		return 255, true
	case 10, 12:
		if ^z > 255 { // 16-bit samples
			return 1<<bd - 1, true
		}
	}
	return 0, false
}

func avg2[P Pixel](a, b P) P    { return P((uint(a) + uint(b) + 1) >> 1) }
func avg3[P Pixel](a, b, c P) P { return P((uint(a) + 2*uint(b) + uint(c) + 2) >> 2) }

func fill[P Pixel](d []P, v P) {
	for i := range d {
		d[i] = v
	}
}

// fillBlock fills the n x n block with v: one row by a loop, the others by
// copy.
func fillBlock[P Pixel](dst []P, stride, n int, v P) {
	row0 := dst[:n]
	fill(row0, v)
	for i := 1; i < n; i++ {
		copy(dst[i*stride:i*stride+n], row0)
	}
}

func predDC[P Pixel](dst []P, stride, n int, above, left []P, haveAbove, haveLeft bool, base int) {
	sum := uint(0)
	var v uint
	switch {
	case haveAbove && haveLeft:
		for i := range n {
			sum += uint(above[i]) + uint(left[i])
		}
		v = (sum + uint(n)) / uint(2*n)
	case haveAbove:
		for _, a := range above[:n] {
			sum += uint(a)
		}
		v = (sum + uint(n>>1)) / uint(n)
	case haveLeft:
		for _, a := range left[:n] {
			sum += uint(a)
		}
		v = (sum + uint(n>>1)) / uint(n)
	default:
		v = uint(base)
	}
	fillBlock(dst, stride, n, P(v))
}

func predTM[P Pixel](dst []P, stride, n int, above, left []P, tl, maxV int) {
	above = above[:n]
	for i := 0; i < n; i++ {
		d := dst[i*stride : i*stride+n]
		d = d[:len(above)]
		off := int(left[i]) - tl
		for j := range d {
			v := int(above[j]) + off
			if uint(v) > uint(maxV) {
				if v < 0 {
					v = 0
				} else {
					v = maxV
				}
			}
			d[j] = P(v)
		}
	}
}

// predD45: pred[i][j] = e[i+j] with e[k] = AVG3(a[k], a[k+1], a[k+2]) for
// k < 2n-2 and e[2n-2] = a[2n-1].
func predD45[P Pixel](dst []P, stride, n int, above []P) {
	var e [63]P
	a := above[:2*n]
	for k := 0; k < 2*n-2; k++ {
		e[k] = avg3(a[k], a[k+1], a[k+2])
	}
	e[2*n-2] = a[2*n-1]
	for i := 0; i < n; i++ {
		copy(dst[i*stride:i*stride+n], e[i:i+n])
	}
}

// predD63: even rows i take e0[i/2+j] = AVG2(a[k], a[k+1]), odd rows
// e1[i/2+j] = AVG3(a[k], a[k+1], a[k+2]).
func predD63[P Pixel](dst []P, stride, n int, above []P) {
	var e0, e1 [48]P
	a := above[:2*n]
	m := n + n/2 - 1 // entries needed: i/2 + j <= (n-1)/2 + n-1
	for k := 0; k < m; k++ {
		e0[k] = avg2(a[k], a[k+1])
		e1[k] = avg3(a[k], a[k+1], a[k+2])
	}
	for i := 0; i < n; i++ {
		e := e0[i/2 : i/2+n]
		if i&1 != 0 {
			e = e1[i/2 : i/2+n]
		}
		copy(dst[i*stride:i*stride+n], e)
	}
}

// predD207: pred[i][2m] = c0[i+m], pred[i][2m+1] = c1[i+m] (both columns
// continue with leftCol[n-1] past row n-1); interleaved into e so that row
// i is e[2i : 2i+n].
func predD207[P Pixel](dst []P, stride, n int, left []P) {
	var e [2 * (32 + 16)]P
	l := left[:n]
	last := l[n-1]
	for r := 0; r < n-2; r++ {
		e[2*r] = avg2(l[r], l[r+1])
		e[2*r+1] = avg3(l[r], l[r+1], l[r+2])
	}
	e[2*(n-2)] = avg2(l[n-2], l[n-1])
	e[2*(n-2)+1] = avg3(l[n-2], l[n-1], l[n-1])
	for k := 2 * (n - 1); k < 2*(n-1)+n; k++ {
		e[k] = last
	}
	for i := 0; i < n; i++ {
		copy(dst[i*stride:i*stride+n], e[2*i:2*i+n])
	}
}

func predD117[P Pixel](dst []P, stride, n int, above, left []P, tl P) {
	a := above[:n]
	l := left[:n]
	r0 := dst[:n]
	r0[0] = avg2(tl, a[0])
	for j := 1; j < n; j++ {
		r0[j] = avg2(a[j-1], a[j])
	}
	r1 := dst[stride : stride+n]
	r1[0] = avg3(l[0], tl, a[0])
	r1[1] = avg3(tl, a[0], a[1])
	for j := 2; j < n; j++ {
		r1[j] = avg3(a[j-2], a[j-1], a[j])
	}
	for i := 2; i < n; i++ {
		d := dst[i*stride : i*stride+n]
		if i == 2 {
			d[0] = avg3(tl, l[0], l[1])
		} else {
			d[0] = avg3(l[i-3], l[i-2], l[i-1])
		}
		copy(d[1:], dst[(i-2)*stride:(i-2)*stride+n-1])
	}
}

func predD135[P Pixel](dst []P, stride, n int, above, left []P, tl P) {
	// border[k], k = 0..2n-2, runs from the bottom-left to the top-right;
	// row i is border[n-1-i : 2n-1-i].
	var border [63]P
	a := above[:n]
	l := left[:n]
	for i := 0; i < n-2; i++ {
		border[i] = avg3(l[n-3-i], l[n-2-i], l[n-1-i])
	}
	border[n-2] = avg3(tl, l[0], l[1])
	border[n-1] = avg3(l[0], tl, a[0])
	border[n] = avg3(tl, a[0], a[1])
	for i := 0; i < n-2; i++ {
		border[n+1+i] = avg3(a[i], a[i+1], a[i+2])
	}
	for i := 0; i < n; i++ {
		copy(dst[i*stride:i*stride+n], border[n-1-i:2*n-1-i])
	}
}

func predD153[P Pixel](dst []P, stride, n int, above, left []P, tl P) {
	a := above[:n]
	l := left[:n]
	r0 := dst[:n]
	r0[0] = avg2(tl, l[0])
	r0[1] = avg3(l[0], tl, a[0])
	r0[2] = avg3(tl, a[0], a[1])
	for j := 3; j < n; j++ {
		r0[j] = avg3(a[j-3], a[j-2], a[j-1])
	}
	for i := 1; i < n; i++ {
		d := dst[i*stride : i*stride+n]
		d[0] = avg2(l[i-1], l[i])
		if i == 1 {
			d[1] = avg3(tl, l[0], l[1])
		} else {
			d[1] = avg3(l[i-2], l[i-1], l[i])
		}
		copy(d[2:], dst[(i-1)*stride:(i-1)*stride+n-2])
	}
}
