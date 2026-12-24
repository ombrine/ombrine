// Derived from libwebp, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Reconstruction: intra prediction into a small work buffer laid out like
// libwebp's (stride bps, with a border row above and a border column to the
// left), followed by the inverse transform of the residuals, then a copy
// into the frame planes. Prediction reads unfiltered neighbours from the
// frame planes; the loop filter runs over the whole frame afterwards.

const bps = 32

const (
	yOff  = bps + 8 // origin of the 16x16 luma block in ywork
	uvOff = bps + 8 // origin of the 8x8 chroma blocks in uwork/vwork
)

var kScan = [16]int{
	0 + 0*bps, 4 + 0*bps, 8 + 0*bps, 12 + 0*bps,
	0 + 4*bps, 4 + 4*bps, 8 + 4*bps, 12 + 4*bps,
	0 + 8*bps, 4 + 8*bps, 8 + 8*bps, 12 + 8*bps,
	0 + 12*bps, 4 + 12*bps, 8 + 12*bps, 12 + 12*bps,
}

func clip8(v int) uint8 {
	if v&^0xff == 0 {
		return uint8(v)
	}
	if v < 0 {
		return 0
	}
	return 255
}

func mul1(a int) int { return (a*20091)>>16 + a }
func mul2(a int) int { return (a * 35468) >> 16 }

// transformOne adds the inverse DCT of in to the 4x4 block at dst[0:].
func transformOne(in []int16, dst []byte) {
	var c [16]int
	_ = in[15]
	for i := 0; i < 4; i++ {
		a := int(in[i]) + int(in[8+i])
		b := int(in[i]) - int(in[8+i])
		cc := mul2(int(in[4+i])) - mul1(int(in[12+i]))
		dd := mul1(int(in[4+i])) + mul2(int(in[12+i]))
		c[4*i+0] = a + dd
		c[4*i+1] = b + cc
		c[4*i+2] = b - cc
		c[4*i+3] = a - dd
	}
	_ = dst[3*bps+3]
	for i := 0; i < 4; i++ {
		dc := c[i] + 4
		a := dc + c[8+i]
		b := dc - c[8+i]
		cc := mul2(c[4+i]) - mul1(c[12+i])
		dd := mul1(c[4+i]) + mul2(c[12+i])
		row := dst[i*bps : i*bps+4]
		row[0] = clip8(int(row[0]) + (a+dd)>>3)
		row[1] = clip8(int(row[1]) + (b+cc)>>3)
		row[2] = clip8(int(row[2]) + (b-cc)>>3)
		row[3] = clip8(int(row[3]) + (a-dd)>>3)
	}
}

func avg3(a, b, c uint8) uint8 { return uint8((int(a) + 2*int(b) + int(c) + 2) >> 2) }
func avg2(a, b uint8) uint8    { return uint8((int(a) + int(b) + 1) >> 1) }

func trueMotion(buf []byte, off, size int) {
	tl := int(buf[off-bps-1])
	for y := 0; y < size; y++ {
		l := int(buf[off+y*bps-1]) - tl
		row := buf[off+y*bps : off+y*bps+size]
		top := buf[off-bps : off-bps+size]
		for x := range row {
			row[x] = clip8(int(top[x]) + l)
		}
	}
}

func fill(buf []byte, off, size int, v uint8) {
	for y := 0; y < size; y++ {
		row := buf[off+y*bps : off+y*bps+size]
		for i := range row {
			row[i] = v
		}
	}
}

func predLumaOrChroma(buf []byte, off, size, mode int) {
	shift := 4 // log2(size)+1 for full DC
	if size == 8 {
		shift = 3
	}
	switch mode {
	case bDC:
		dc := size
		for i := 0; i < size; i++ {
			dc += int(buf[off-bps+i]) + int(buf[off+i*bps-1])
		}
		fill(buf, off, size, uint8(dc>>uint(shift+1)))
	case dcNoTop:
		dc := size >> 1
		for i := 0; i < size; i++ {
			dc += int(buf[off+i*bps-1])
		}
		fill(buf, off, size, uint8(dc>>uint(shift)))
	case dcNoLeft:
		dc := size >> 1
		for i := 0; i < size; i++ {
			dc += int(buf[off-bps+i])
		}
		fill(buf, off, size, uint8(dc>>uint(shift)))
	case dcNoTopLeft:
		fill(buf, off, size, 0x80)
	case bTM:
		trueMotion(buf, off, size)
	case bVE:
		top := buf[off-bps : off-bps+size]
		for y := 0; y < size; y++ {
			copy(buf[off+y*bps:off+y*bps+size], top)
		}
	case bHE:
		for y := 0; y < size; y++ {
			v := buf[off+y*bps-1]
			row := buf[off+y*bps : off+y*bps+size]
			for i := range row {
				row[i] = v
			}
		}
	}
}

func checkMode(mbx, mby, mode int) int {
	if mode == bDC {
		if mbx == 0 {
			if mby == 0 {
				return dcNoTopLeft
			}
			return dcNoLeft
		}
		if mby == 0 {
			return dcNoTop
		}
	}
	return mode
}

// pred4 predicts a 4x4 luma sub-block at buf[off].
func pred4(buf []byte, off int, mode uint8) {
	_ = buf[off+3*bps+3]
	_ = buf[off-bps-1]
	_ = buf[off-bps+7]
	top := func(i int) uint8 { return buf[off-bps+i] }
	left := func(i int) uint8 { return buf[off+i*bps-1] }
	set := func(x, y int, v uint8) { buf[off+x+y*bps] = v }
	switch mode {
	case bDC:
		dc := 4
		for i := 0; i < 4; i++ {
			dc += int(top(i)) + int(left(i))
		}
		fill(buf, off, 4, uint8(dc>>3))
	case bTM:
		trueMotion(buf, off, 4)
	case bVE:
		var v [4]uint8
		for i := 0; i < 4; i++ {
			v[i] = avg3(top(i-1), top(i), top(i+1))
		}
		for y := 0; y < 4; y++ {
			copy(buf[off+y*bps:off+y*bps+4], v[:])
		}
	case bHE:
		A, B, C, D, E := top(-1), left(0), left(1), left(2), left(3)
		vals := [4]uint8{avg3(A, B, C), avg3(B, C, D), avg3(C, D, E), avg3(D, E, E)}
		for y := 0; y < 4; y++ {
			for x := 0; x < 4; x++ {
				set(x, y, vals[y])
			}
		}
	case bRD:
		I, J, K, L := left(0), left(1), left(2), left(3)
		X, A, B, C, D := top(-1), top(0), top(1), top(2), top(3)
		set(0, 3, avg3(J, K, L))
		v := avg3(I, J, K)
		set(1, 3, v)
		set(0, 2, v)
		v = avg3(X, I, J)
		set(2, 3, v)
		set(1, 2, v)
		set(0, 1, v)
		v = avg3(A, X, I)
		set(3, 3, v)
		set(2, 2, v)
		set(1, 1, v)
		set(0, 0, v)
		v = avg3(B, A, X)
		set(3, 2, v)
		set(2, 1, v)
		set(1, 0, v)
		v = avg3(C, B, A)
		set(3, 1, v)
		set(2, 0, v)
		set(3, 0, avg3(D, C, B))
	case bLD:
		A, B, C, D := top(0), top(1), top(2), top(3)
		E, F, G, H := top(4), top(5), top(6), top(7)
		set(0, 0, avg3(A, B, C))
		v := avg3(B, C, D)
		set(1, 0, v)
		set(0, 1, v)
		v = avg3(C, D, E)
		set(2, 0, v)
		set(1, 1, v)
		set(0, 2, v)
		v = avg3(D, E, F)
		set(3, 0, v)
		set(2, 1, v)
		set(1, 2, v)
		set(0, 3, v)
		v = avg3(E, F, G)
		set(3, 1, v)
		set(2, 2, v)
		set(1, 3, v)
		v = avg3(F, G, H)
		set(3, 2, v)
		set(2, 3, v)
		set(3, 3, avg3(G, H, H))
	case bVR:
		I, J, K := left(0), left(1), left(2)
		X, A, B, C, D := top(-1), top(0), top(1), top(2), top(3)
		v := avg2(X, A)
		set(0, 0, v)
		set(1, 2, v)
		v = avg2(A, B)
		set(1, 0, v)
		set(2, 2, v)
		v = avg2(B, C)
		set(2, 0, v)
		set(3, 2, v)
		set(3, 0, avg2(C, D))
		set(0, 3, avg3(K, J, I))
		set(0, 2, avg3(J, I, X))
		v = avg3(I, X, A)
		set(0, 1, v)
		set(1, 3, v)
		v = avg3(X, A, B)
		set(1, 1, v)
		set(2, 3, v)
		v = avg3(A, B, C)
		set(2, 1, v)
		set(3, 3, v)
		set(3, 1, avg3(B, C, D))
	case bVL:
		A, B, C, D := top(0), top(1), top(2), top(3)
		E, F, G, H := top(4), top(5), top(6), top(7)
		set(0, 0, avg2(A, B))
		v := avg2(B, C)
		set(1, 0, v)
		set(0, 2, v)
		v = avg2(C, D)
		set(2, 0, v)
		set(1, 2, v)
		v = avg2(D, E)
		set(3, 0, v)
		set(2, 2, v)
		set(0, 1, avg3(A, B, C))
		v = avg3(B, C, D)
		set(1, 1, v)
		set(0, 3, v)
		v = avg3(C, D, E)
		set(2, 1, v)
		set(1, 3, v)
		v = avg3(D, E, F)
		set(3, 1, v)
		set(2, 3, v)
		set(3, 2, avg3(E, F, G))
		set(3, 3, avg3(F, G, H))
	case bHU:
		I, J, K, L := left(0), left(1), left(2), left(3)
		set(0, 0, avg2(I, J))
		v := avg2(J, K)
		set(2, 0, v)
		set(0, 1, v)
		v = avg2(K, L)
		set(2, 1, v)
		set(0, 2, v)
		set(1, 0, avg3(I, J, K))
		v = avg3(J, K, L)
		set(3, 0, v)
		set(1, 1, v)
		v = avg3(K, L, L)
		set(3, 1, v)
		set(1, 2, v)
		set(3, 2, L)
		set(2, 2, L)
		set(0, 3, L)
		set(1, 3, L)
		set(2, 3, L)
		set(3, 3, L)
	case bHD:
		I, J, K, L := left(0), left(1), left(2), left(3)
		X, A, B, C := top(-1), top(0), top(1), top(2)
		v := avg2(I, X)
		set(0, 0, v)
		set(2, 1, v)
		v = avg2(J, I)
		set(0, 1, v)
		set(2, 2, v)
		v = avg2(K, J)
		set(0, 2, v)
		set(2, 3, v)
		set(0, 3, avg2(L, K))
		set(3, 0, avg3(A, B, C))
		set(2, 0, avg3(X, A, B))
		v = avg3(I, X, A)
		set(1, 0, v)
		set(3, 1, v)
		v = avg3(J, I, X)
		set(1, 1, v)
		set(3, 2, v)
		v = avg3(K, J, I)
		set(1, 2, v)
		set(3, 3, v)
		set(1, 3, avg3(L, K, J))
	}
}

// reconstruct predicts and reconstructs macroblock (mbx, mby) and writes it
// into the frame planes.
func (d *decoder) reconstruct(mbx, mby int) {
	f := d.f
	blk := &d.mbData[mbx]
	yw := d.ywork[:]
	uw := d.uwork[:]
	vw := d.vwork[:]
	x0, y0 := mbx*16, mby*16
	ys := f.YStride
	cx0, cy0 := mbx*8, mby*8
	cs := f.UVStride

	// Left column.
	if mbx > 0 {
		for j := 0; j < 16; j++ {
			yw[yOff+j*bps-1] = f.Y[(y0+j)*ys+x0-1]
		}
		for j := 0; j < 8; j++ {
			uw[uvOff+j*bps-1] = f.U[(cy0+j)*cs+cx0-1]
			vw[uvOff+j*bps-1] = f.V[(cy0+j)*cs+cx0-1]
		}
	} else {
		for j := 0; j < 16; j++ {
			yw[yOff+j*bps-1] = 129
		}
		for j := 0; j < 8; j++ {
			uw[uvOff+j*bps-1] = 129
			vw[uvOff+j*bps-1] = 129
		}
	}
	// Top row, top-left and top-right.
	if mby > 0 {
		copy(yw[yOff-bps:yOff-bps+16], f.Y[(y0-1)*ys+x0:(y0-1)*ys+x0+16])
		copy(uw[uvOff-bps:uvOff-bps+8], f.U[(cy0-1)*cs+cx0:(cy0-1)*cs+cx0+8])
		copy(vw[uvOff-bps:uvOff-bps+8], f.V[(cy0-1)*cs+cx0:(cy0-1)*cs+cx0+8])
		if mbx > 0 {
			yw[yOff-bps-1] = f.Y[(y0-1)*ys+x0-1]
			uw[uvOff-bps-1] = f.U[(cy0-1)*cs+cx0-1]
			vw[uvOff-bps-1] = f.V[(cy0-1)*cs+cx0-1]
		} else {
			yw[yOff-bps-1] = 129
			uw[uvOff-bps-1] = 129
			vw[uvOff-bps-1] = 129
		}
		if mbx < d.mbW-1 {
			copy(yw[yOff-bps+16:yOff-bps+20], f.Y[(y0-1)*ys+x0+16:(y0-1)*ys+x0+20])
		} else {
			v := f.Y[(y0-1)*ys+x0+15]
			for i := 16; i < 20; i++ {
				yw[yOff-bps+i] = v
			}
		}
	} else {
		for i := -1; i < 20; i++ {
			yw[yOff-bps+i] = 127
		}
		for i := -1; i < 8; i++ {
			uw[uvOff-bps+i] = 127
			vw[uvOff-bps+i] = 127
		}
	}

	coeffs := blk.coeffs[:]
	if blk.isI4x4 {
		// Replicate the top-right samples below for the right column.
		for r := 1; r <= 3; r++ {
			copy(yw[yOff+(4*r-1)*bps+16:yOff+(4*r-1)*bps+20], yw[yOff-bps+16:yOff-bps+20])
		}
		for n := 0; n < 16; n++ {
			off := yOff + kScan[n]
			pred4(yw, off, blk.imodes[n])
			if blk.nzBlocks&(1<<uint(n)) != 0 {
				transformOne(coeffs[n*16:n*16+16], yw[off:])
			}
		}
	} else {
		predLumaOrChroma(yw, yOff, 16, checkMode(mbx, mby, int(blk.imodes[0])))
		if blk.nonZero {
			for n := 0; n < 16; n++ {
				if blk.nzBlocks&(1<<uint(n)) != 0 {
					transformOne(coeffs[n*16:n*16+16], yw[yOff+kScan[n]:])
				}
			}
		}
	}
	uvMode := checkMode(mbx, mby, int(blk.uvmode))
	predLumaOrChroma(uw, uvOff, 8, uvMode)
	predLumaOrChroma(vw, uvOff, 8, uvMode)
	if blk.nonZero {
		for n := 0; n < 4; n++ {
			o := uvOff + (n&1)*4 + (n>>1)*4*bps
			if blk.nzBlocks&(1<<uint(16+n)) != 0 {
				transformOne(coeffs[(16+n)*16:(17+n)*16], uw[o:])
			}
			if blk.nzBlocks&(1<<uint(20+n)) != 0 {
				transformOne(coeffs[(20+n)*16:(21+n)*16], vw[o:])
			}
		}
	}

	// Copy out.
	for j := 0; j < 16; j++ {
		copy(f.Y[(y0+j)*ys+x0:(y0+j)*ys+x0+16], yw[yOff+j*bps:yOff+j*bps+16])
	}
	for j := 0; j < 8; j++ {
		copy(f.U[(cy0+j)*cs+cx0:(cy0+j)*cs+cx0+8], uw[uvOff+j*bps:uvOff+j*bps+8])
		copy(f.V[(cy0+j)*cs+cx0:(cy0+j)*cs+cx0+8], vw[uvOff+j*bps:uvOff+j*bps+8])
	}
}
