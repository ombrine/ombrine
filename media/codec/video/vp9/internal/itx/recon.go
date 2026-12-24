// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package itx

import "encoding/binary"

//go:generate go run gen.go

// fastLimit[t] is the row-pass input bound of transform t (see txCode in
// gen.go) below which pass2D needs no validity checks.
var fastLimit = [8]int32{
	fastLimitDct4, fastLimitDct8, fastLimitDct16, fastLimitDct32,
	fastLimitAdst4, fastLimitAdst8, fastLimitAdst16, 0,
}

// validRange is libvpx's HIGHBD_VALID_TXFM_MAGNITUDE_RANGE: a 1-D transform
// whose input holds a value of magnitude >= validRange outputs zeros.
const validRange = 1 << 25

// Scan kinds of vp9_scan_orders[txSize][txType].
const (
	scanDefault = 0
	scanRow     = 1 // ADST_DCT
	scanCol     = 2 // DCT_ADST
)

var scanKind = [4]uint8{scanDefault, scanRow, scanCol, scanDefault}

// region[txSize][scan] gives, for k = 1, 2, 4, ... n (index log2 k), the
// largest eob for which every non-zero coefficient lies in rows < k
// (rows[]) or columns < k (cols[]). Derived from the VP9 scan tables
// (spec section 10.5, libvpx vp9_scan.c); TestRegionTables checks them.
type region struct{ rows, cols [6]uint16 }

var regions = [4][3]region{
	{ // 4x4
		{rows: [6]uint16{1, 4, 16}, cols: [6]uint16{2, 5, 16}},
		{rows: [6]uint16{2, 7, 16}, cols: [6]uint16{1, 3, 16}},
		{rows: [6]uint16{1, 2, 16}, cols: [6]uint16{3, 7, 16}},
	},
	{ // 8x8
		{rows: [6]uint16{1, 3, 12, 64}, cols: [6]uint16{2, 5, 14, 64}},
		{rows: [6]uint16{3, 6, 18, 64}, cols: [6]uint16{1, 2, 8, 64}},
		{rows: [6]uint16{1, 2, 6, 64}, cols: [6]uint16{3, 8, 22, 64}},
	},
	{ // 16x16
		{rows: [6]uint16{1, 3, 10, 38, 256}, cols: [6]uint16{2, 5, 17, 55, 256}},
		{rows: [6]uint16{3, 8, 21, 66, 256}, cols: [6]uint16{1, 2, 6, 22, 256}},
		{rows: [6]uint16{1, 2, 5, 17, 256}, cols: [6]uint16{4, 11, 31, 85, 256}},
	},
	{ // 32x32 (default scan only)
		{rows: [6]uint16{1, 3, 9, 34, 135, 1024}, cols: [6]uint16{2, 5, 17, 62, 210, 1024}},
	},
}

// regionIndex returns log2 of the smallest power of two k with eob <= t[log2 k].
func regionIndex(t *[6]uint16, eob int) int {
	for i, v := range t {
		if eob <= int(v) {
			return i
		}
	}
	return 5
}

// pixelMax returns (1<<bd)-1 if bd is a supported depth for P.
func pixelMax[P Pixel](bd int) (int, bool) {
	if bd != 8 && bd != 10 && bd != 12 {
		return 0, false
	}
	m := 1<<bd - 1
	if int(^P(0)) < m {
		return 0, false
	}
	return m, true
}

// blockOK reports whether the n x n block at off with the given stride lies
// inside a slice of length l.
func blockOK(l, off, stride, n int) bool {
	return off >= 0 && stride >= n && stride <= l && off <= l &&
		int64(off)+int64(n-1)*int64(stride)+int64(n) <= int64(l)
}

func add[P Pixel](dst []P, off, stride int, coef []int32, txSize, txType, eob, bd int) {
	if uint(txSize) > TX32x32 || uint(txType) > ADST_ADST || eob < 1 {
		return
	}
	maxv, ok := pixelMax[P](bd)
	if !ok {
		return
	}
	log2n := txSize + 2
	n := 1 << log2n
	if len(coef) < n*n || !blockOK(len(dst), off, stride, n) {
		return
	}
	c := coef[: n*n : n*n]
	if txSize == TX32x32 {
		txType = DCT_DCT // libvpx: 32x32 transforms are always DCT_DCT
	}
	if eob > n*n {
		eob = n * n
	}
	if txType == DCT_DCT && eob == 1 {
		addDC(dst, off, stride, c, log2n, maxv)
		c[0] = 0
		return
	}
	reg := &regions[txSize][scanKind[txType]]
	ri := regionIndex(&reg.rows, eob)
	ci := regionIndex(&reg.cols, eob)
	rowT, colT := log2n-2, log2n-2 // DCT codes; ADST adds 4 (see txCode in gen.go)
	if txType == DCT_ADST || txType == ADST_ADST {
		rowT += 4
	}
	if txType == ADST_DCT || txType == ADST_ADST {
		colT += 4
	}
	lim := fastLimit[rowT]
	ok = false
	switch log2n {
	case 2:
		var res [16]int32
		switch txType {
		case DCT_DCT:
			ok = tx4x4DctDct(c, &res, lim)
		case ADST_DCT:
			ok = tx4x4DctAdst(c, &res, lim)
		case DCT_ADST:
			ok = tx4x4AdstDct(c, &res, lim)
		default:
			ok = tx4x4AdstAdst(c, &res, lim)
		}
		if ok {
			addRes(dst, off, stride, res[:], 4, maxv)
		}
	case 3:
		var tmp [64]int32
		ok = pass2D(dst, off, stride, c, tmp[:], log2n, rowT, colT, ri, ci, lim, maxv)
	case 4:
		var tmp [256]int32
		ok = pass2D(dst, off, stride, c, tmp[:], log2n, rowT, colT, ri, ci, lim, maxv)
	default:
		var tmp [1024]int32
		ok = pass2D(dst, off, stride, c, tmp[:], log2n, rowT, colT, ri, ci, lim, maxv)
	}
	if !ok {
		slow2D(dst, off, stride, c, log2n, rowT, colT, ri, maxv)
	}
	clear(c[:n<<ri])
}

// ceilLog2 returns the smallest i with 1<<i >= v, for 1 <= v <= 32.
func ceilLog2(v int) int {
	i := 0
	for 1<<i < v {
		i++
	}
	return i
}

// pass2D runs the row pass over rows < 1<<ri (columns < 1<<ci) into tmp
// (n*n, zeroed), the column pass in place and adds the result to dst. It
// returns false, before writing dst, when a row holds a value of magnitude
// >= lim (only invalid streams): the caller then uses slow2D.
func pass2D[P Pixel](dst []P, off, stride int, c, tmp []int32, log2n, rowT, colT, ri, ci int, lim int32, maxv int) bool {
	n := 1 << log2n
	nr := 1 << ri
	last, r0 := rowsSIMD(c, tmp, n, rowT, ri, ci, lim)
	if last < -1 {
		return false
	}
	for r := r0; r < nr; r++ {
		nz, mg := row1D(rowT, ci, c[r*n:], tmp[r*n:])
		if mg >= lim {
			return false
		}
		if nz != 0 {
			last = r
		}
	}
	if last < 0 {
		return true
	}
	kr := ceilLog2(last + 1)
	if colsAddSIMD(dst, off, stride, tmp, n, colT, kr, last+1, maxv) {
		return true
	}
	for i := 0; i < n; i++ {
		col1D(colT, kr, tmp[i:], tmp[i:])
	}
	addRes(dst, off, stride, tmp, n, maxv)
	return true
}

// addRes adds the n x n residual res to dst with clipping to [0, maxv].
func addRes[P Pixel](dst []P, off, stride int, res []int32, n, maxv int) {
	if addResSIMD(dst, off, stride, res, n, maxv) {
		return
	}
	for j := 0; j < n; j++ {
		r := res[j*n : j*n+n]
		p := off + j*stride
		d := dst[p : p+len(r) : p+len(r)]
		for k, v := range r {
			x := int(d[k]) + int(v)
			if uint(x) > uint(maxv) { // rare: clip
				x = maxv &^ (x >> 63)
			}
			d[k] = P(x)
		}
	}
}

// slow2D is the 2-D transform with libvpx's per-1-D validity checks, used
// only when some coefficient is too large for pass2D's proof that no check
// can trigger (invalid streams).
func slow2D[P Pixel](dst []P, off, stride int, c []int32, log2n, rowT, colT, ri, maxv int) {
	n := 1 << log2n
	full := log2n // index of the full-size functions
	var tmp [32 * 32]int32
	nr := 1 << ri
	for r := 0; r < nr; r++ {
		row := c[r*n : r*n+n]
		if valid(row) {
			row1D(rowT, full, row, tmp[r*n:])
		}
	}
	var colv [32]int32
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			colv[j] = tmp[j*n+i]
		}
		if !valid(colv[:n]) {
			// libvpx: zero output, pixels unchanged
			for j := 0; j < n; j++ {
				tmp[j*n+i] = 0
			}
			continue
		}
		col1D(colT, full, tmp[i:], tmp[i:])
	}
	addRes(dst, off, stride, tmp[:n*n], n, maxv)
}

// valid is libvpx's !detect_invalid_highbd_input.
func valid(v []int32) bool {
	for _, x := range v {
		if x >= validRange || x <= -validRange {
			return false
		}
	}
	return true
}

// addDC is vpx_highbd_idctNxN_1_add: the DC-only DCT_DCT block.
func addDC[P Pixel](dst []P, off, stride int, c []int32, log2n, maxv int) {
	n := 1 << log2n
	o := int64(int32((int64(c[0])*11585 + 8192) >> 14))
	o = int64(int32((o*11585 + 8192) >> 14))
	shift := min(6, log2n+2)
	a1 := int(int32(o+1<<(shift-1)) >> shift)
	if a1 == 0 {
		return
	}
	if addDCSIMD(dst, off, stride, n, a1, maxv) {
		return
	}
	if d8, ok := any(dst).([]uint8); ok && n >= 8 {
		addConst8(d8, off, stride, n, a1)
		return
	}
	for r := 0; r < n; r++ {
		p := off + r*stride
		d := dst[p : p+n : p+n]
		for k := range d {
			d[k] = P(min(max(int(d[k])+a1, 0), maxv))
		}
	}
}

// addConst8 adds a1 to the n x n (n a multiple of 8) 8-bit block with
// saturation, eight samples at a time.
func addConst8(dst []uint8, off, stride, n, a1 int) {
	const lo7, hi = 0x7f7f7f7f7f7f7f7f, 0x8080808080808080
	inv := uint64(0)
	if a1 < 0 {
		// x - b saturated at 0 is ^satadd(^x, b)
		a1, inv = -a1, ^uint64(0)
	}
	if a1 >= 255 {
		v := uint8(^inv) // all samples saturate
		for r := 0; r < n; r++ {
			p := off + r*stride
			d := dst[p : p+n : p+n]
			for k := range d {
				d[k] = v
			}
		}
		return
	}
	a := uint64(a1) * 0x0101010101010101
	for r := 0; r < n; r++ {
		p := off + r*stride
		d := dst[p : p+n : p+n]
		for k := 0; k+8 <= len(d); k += 8 {
			x := binary.LittleEndian.Uint64(d[k:]) ^ inv
			t := (x & lo7) + (a & lo7)
			sum := t ^ ((x ^ a) & hi)
			carry := ((x & a) | ((x | a) &^ sum)) & hi
			sum |= (carry >> 7) * 0xff
			binary.LittleEndian.PutUint64(d[k:], sum^inv)
		}
	}
}

// clipAdd is libvpx's highbd_clip_pixel_add with the int32 arithmetic of C.
func clipAdd[P Pixel](d P, trans int64, maxv int) P {
	v := int(int32(int32(d) + int32(trans)))
	return P(min(max(v, 0), maxv))
}

func addWHT[P Pixel](dst []P, off, stride int, coef []int32, eob, bd int) {
	if eob < 1 {
		return
	}
	maxv, ok := pixelMax[P](bd)
	if !ok || len(coef) < 16 || !blockOK(len(dst), off, stride, 4) {
		return
	}
	c := coef[:16:16]
	if eob == 1 {
		// vpx_highbd_iwht4x4_1_add_c
		a1 := int64(c[0] >> 2)
		e1 := a1 >> 1
		a1 -= e1
		var tmp [4]int32
		tmp[0] = int32(a1)
		tmp[1], tmp[2], tmp[3] = int32(e1), int32(e1), int32(e1)
		for i := 0; i < 4; i++ {
			e := int64(tmp[i] >> 1)
			a := int64(tmp[i]) - e
			p := off + i
			dst[p] = clipAdd(dst[p], a, maxv)
			dst[p+stride] = clipAdd(dst[p+stride], e, maxv)
			dst[p+2*stride] = clipAdd(dst[p+2*stride], e, maxv)
			dst[p+3*stride] = clipAdd(dst[p+3*stride], e, maxv)
		}
		clear(c)
		return
	}
	// vpx_highbd_iwht4x4_16_add_c
	var out [16]int32
	for i := 0; i < 4; i++ {
		ip := c[4*i : 4*i+4 : 4*i+4]
		a1 := int64(ip[0] >> 2)
		c1 := int64(ip[1] >> 2)
		d1 := int64(ip[2] >> 2)
		b1 := int64(ip[3] >> 2)
		a1 += c1
		d1 -= b1
		e1 := (a1 - d1) >> 1
		b1 = e1 - b1
		c1 = e1 - c1
		a1 -= b1
		d1 += c1
		out[4*i], out[4*i+1], out[4*i+2], out[4*i+3] = int32(a1), int32(b1), int32(c1), int32(d1)
	}
	for i := 0; i < 4; i++ {
		a1 := int64(out[i])
		c1 := int64(out[4+i])
		d1 := int64(out[8+i])
		b1 := int64(out[12+i])
		a1 += c1
		d1 -= b1
		e1 := (a1 - d1) >> 1
		b1 = e1 - b1
		c1 = e1 - c1
		a1 -= b1
		d1 += c1
		p := off + i
		dst[p] = clipAdd(dst[p], int64(int32(a1)), maxv)
		dst[p+stride] = clipAdd(dst[p+stride], int64(int32(b1)), maxv)
		dst[p+2*stride] = clipAdd(dst[p+2*stride], int64(int32(c1)), maxv)
		dst[p+3*stride] = clipAdd(dst[p+3*stride], int64(int32(d1)), maxv)
	}
	clear(c)
}
