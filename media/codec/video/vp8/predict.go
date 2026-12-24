// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Intra prediction (RFC 6386 section 12, libvpx reconintra*.c and the
// vpx_dsp 4x4 predictors). Prediction reads the current frame before the
// loop filter; outside the frame the row above is 127 and the column to
// the left is 129 (the above-left pixel is 127 on the top row, else 129
// in the left column).

func avg2(a, b uint8) uint8    { return uint8((uint32(a) + uint32(b) + 1) >> 1) }
func avg3(a, b, c uint8) uint8 { return uint8((uint32(a) + 2*uint32(b) + uint32(c) + 2) >> 2) }

// edgePixels gathers the above row (with above-left at index 0 and, for
// luma, 4 above-right pixels) and the left column of a block of size n
// at (x, y) in plane p.
func edgePixels(p []byte, stride, x, y, n int, r, c, mbCols int, above []byte, left []byte, wantAboveRight bool) {
	if r == 0 {
		for i := range above {
			above[i] = 127
		}
	} else {
		row := p[(y-1)*stride:]
		if c == 0 {
			above[0] = 129
		} else {
			above[0] = row[x-1]
		}
		copy(above[1:1+n], row[x:x+n])
		if wantAboveRight {
			if c < mbCols-1 {
				copy(above[1+n:1+n+4], row[x+n:x+n+4])
			} else {
				v := row[x+n-1]
				for i := 1 + n; i < 1+n+4; i++ {
					above[i] = v
				}
			}
		}
	}
	if c == 0 {
		for i := 0; i < n; i++ {
			left[i] = 129
		}
	} else {
		o := y*stride + x - 1
		for i := 0; i < n; i++ {
			left[i] = p[o]
			o += stride
		}
	}
}

// predictMB fills an n x n block (16 luma, 8 chroma) with one of the
// whole-block modes.
func predictMB(dst []byte, off, stride, n int, mode uint8, above, left []byte, haveUp, haveLeft bool) {
	switch mode {
	case modeDC:
		shift := 3
		if n == 16 {
			shift = 4
		}
		sum := 0
		v := 128
		switch {
		case haveUp && haveLeft:
			for i := 0; i < n; i++ {
				sum += int(above[1+i]) + int(left[i])
			}
			v = (sum + n) >> uint(shift+1)
		case haveUp:
			for i := 0; i < n; i++ {
				sum += int(above[1+i])
			}
			v = (sum + n/2) >> uint(shift)
		case haveLeft:
			for i := 0; i < n; i++ {
				sum += int(left[i])
			}
			v = (sum + n/2) >> uint(shift)
		}
		b := uint8(v)
		for y := 0; y < n; y++ {
			row := dst[off+y*stride : off+y*stride+n]
			for i := range row {
				row[i] = b
			}
		}
	case modeV:
		for y := 0; y < n; y++ {
			copy(dst[off+y*stride:off+y*stride+n], above[1:1+n])
		}
	case modeH:
		for y := 0; y < n; y++ {
			row := dst[off+y*stride : off+y*stride+n]
			b := left[y]
			for i := range row {
				row[i] = b
			}
		}
	default: // TM
		tl := int32(above[0])
		for y := 0; y < n; y++ {
			row := dst[off+y*stride : off+y*stride+n]
			l := int32(left[y]) - tl
			for i := range row {
				row[i] = clamp255(l + int32(above[1+i]))
			}
		}
	}
}

// predict4x4 is vp8_intra4x4_predict: a holds above-left at a[0], the 4
// above pixels at a[1:5] and 4 above-right pixels at a[5:9]; l the left
// column.
func predict4x4(dst []byte, off, stride int, mode uint8, a *[9]byte, l *[4]byte) {
	var b [16]uint8
	X := a[0]
	A, B, C, D, E, F, G, H := a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8]
	I, J, K, L := l[0], l[1], l[2], l[3]
	set := func(x, y int, v uint8) { b[y*4+x] = v }
	switch mode {
	case bDC:
		s := uint32(A) + uint32(B) + uint32(C) + uint32(D) + uint32(I) + uint32(J) + uint32(K) + uint32(L)
		v := uint8((s + 4) >> 3)
		for i := range b {
			b[i] = v
		}
	case bTM:
		for y := 0; y < 4; y++ {
			for x := 0; x < 4; x++ {
				b[y*4+x] = clamp255(int32(l[y]) + int32(a[1+x]) - int32(X))
			}
		}
	case bVE:
		r0 := [4]uint8{avg3(X, A, B), avg3(A, B, C), avg3(B, C, D), avg3(C, D, E)}
		for y := 0; y < 4; y++ {
			copy(b[y*4:y*4+4], r0[:])
		}
	case bHE:
		v := [4]uint8{avg3(X, I, J), avg3(I, J, K), avg3(J, K, L), avg3(K, L, L)}
		for y := 0; y < 4; y++ {
			for x := 0; x < 4; x++ {
				b[y*4+x] = v[y]
			}
		}
	case bLD:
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
	case bRD:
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
	case bVR:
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
		set(3, 2, avg3(E, F, G))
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
		set(3, 3, avg3(F, G, H))
	case bHD:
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
	default: // bHU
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
	}
	for y := 0; y < 4; y++ {
		copy(dst[off+y*stride:off+y*stride+4], b[y*4:y*4+4])
	}
}
