// Test-only; derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package ipred

// A literal transcription of libvpx's decoder-side intra prediction used as
// the oracle for the fast code: build_intra_predictors(_high) from
// vp9/common/vp9_reconintra.c (always taking the "slow path" with the
// frame-edge checks, which equals the fast path whenever the decoder's
// invariants hold: the fast path is only taken when the whole prediction
// block lies inside the frame) and the predictors of vpx_dsp/intrapred.c
// (generic NxN functions plus the hand-written 4x4 ones). frame_width /
// frame_height are MaxX+1 / MaxY+1 (the decoder's aligned plane size).
// Pointers become (slice, offset) pairs; above_row = above_data + 16.

func rAVG3(a, b, c int) int { return (a + 2*b + c + 2) >> 2 }
func rAVG2(a, b int) int    { return (a + b + 1) >> 1 }

type refPred func(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int)

func refBuild(buf []int, stride int, b *Block) {
	const (
		needLeft       = 1 << 1
		needAbove      = 1 << 2
		needAboveRight = 1 << 3
	)
	extendModes := [10]int{
		needAbove | needLeft, needAbove, needLeft, needAboveRight, needLeft | needAbove,
		needLeft | needAbove, needLeft | needAbove, needLeft, needAboveRight, needLeft | needAbove,
	}
	bd := b.BitDepth
	base := 128 << (bd - 8)
	bs := 4 << b.TxSize
	fw, fh := b.MaxX+1, b.MaxY+1
	x0, y0 := b.X, b.Y
	ref := y0*stride + x0 // ref == dst
	mode := b.Mode
	leftAvail, upAvail, rightAvail := b.HaveLeft, b.HaveAbove, b.HaveAboveRight
	leftCol := make([]int, 32)
	aboveData := make([]int, 64+16)
	ao := 16
	memset := func(o, v, n int) {
		for i := 0; i < n; i++ {
			aboveData[o+i] = v
		}
	}
	memcpy := func(o, src, n int) {
		for i := 0; i < n; i++ {
			aboveData[o+i] = buf[src+i]
		}
	}
	if extendModes[mode]&needLeft != 0 {
		if leftAvail {
			if y0+bs <= fh {
				for i := 0; i < bs; i++ {
					leftCol[i] = buf[ref+i*stride-1]
				}
			} else {
				extendBottom := fh - y0
				i := 0
				for ; i < extendBottom; i++ {
					leftCol[i] = buf[ref+i*stride-1]
				}
				for ; i < bs; i++ {
					leftCol[i] = buf[ref+(extendBottom-1)*stride-1]
				}
			}
		} else {
			for i := 0; i < bs; i++ {
				leftCol[i] = base + 1
			}
		}
	}
	if extendModes[mode]&needAbove != 0 {
		if upAvail {
			aboveRef := ref - stride
			if x0+bs <= fw {
				memcpy(ao, aboveRef, bs)
			} else if x0 <= fw {
				r := fw - x0
				memcpy(ao, aboveRef, r)
				memset(ao+r, aboveData[ao+r-1], x0+bs-fw)
			}
			if leftAvail {
				aboveData[ao-1] = buf[aboveRef-1]
			} else {
				aboveData[ao-1] = base + 1
			}
		} else {
			memset(ao, base-1, bs)
			aboveData[ao-1] = base - 1
		}
	}
	if extendModes[mode]&needAboveRight != 0 {
		if upAvail {
			aboveRef := ref - stride
			if x0+2*bs <= fw {
				if rightAvail && bs == 4 {
					memcpy(ao, aboveRef, 2*bs)
				} else {
					memcpy(ao, aboveRef, bs)
					memset(ao+bs, aboveData[ao+bs-1], bs)
				}
			} else if x0+bs <= fw {
				r := fw - x0
				if rightAvail && bs == 4 {
					memcpy(ao, aboveRef, r)
					memset(ao+r, aboveData[ao+r-1], x0+2*bs-fw)
				} else {
					memcpy(ao, aboveRef, bs)
					memset(ao+bs, aboveData[ao+bs-1], bs)
				}
			} else if x0 <= fw {
				r := fw - x0
				memcpy(ao, aboveRef, r)
				memset(ao+r, aboveData[ao+r-1], x0+2*bs-fw)
			}
			if leftAvail {
				aboveData[ao-1] = buf[aboveRef-1]
			} else {
				aboveData[ao-1] = base + 1
			}
		} else {
			memset(ao, base-1, bs*2)
			aboveData[ao-1] = base - 1
		}
	}
	var fn refPred
	if mode == DC_PRED {
		switch {
		case leftAvail && upAvail:
			fn = refDC
		case leftAvail:
			fn = refDCLeft
		case upAvail:
			fn = refDCTop
		default:
			fn = refDC128
		}
	} else if bs == 4 {
		fn = [10]refPred{nil, refV, refH, refD45x4, refD135x4, refD117x4, refD153x4, refD207x4, refD63x4, refTM}[mode]
	} else {
		fn = [10]refPred{nil, refV, refH, refD45, refD135, refD117, refD153, refD207, refD63, refTM}[mode]
	}
	fn(buf, ref, stride, bs, aboveData, ao, leftCol, bd)
}

func refD207(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	for r := 0; r < bs-1; r++ {
		dst[do+r*stride] = rAVG2(left[r], left[r+1])
	}
	dst[do+(bs-1)*stride] = left[bs-1]
	do++
	for r := 0; r < bs-2; r++ {
		dst[do+r*stride] = rAVG3(left[r], left[r+1], left[r+2])
	}
	dst[do+(bs-2)*stride] = rAVG3(left[bs-2], left[bs-1], left[bs-1])
	dst[do+(bs-1)*stride] = left[bs-1]
	do++
	for c := 0; c < bs-2; c++ {
		dst[do+(bs-1)*stride+c] = left[bs-1]
	}
	for r := bs - 2; r >= 0; r-- {
		for c := 0; c < bs-2; c++ {
			dst[do+r*stride+c] = dst[do+(r+1)*stride+c-2]
		}
	}
}

func refD63(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	A := func(i int) int { return ab[ao+i] }
	for c := 0; c < bs; c++ {
		dst[do+c] = rAVG2(A(c), A(c+1))
		dst[do+stride+c] = rAVG3(A(c), A(c+1), A(c+2))
	}
	size := bs - 2
	for r := 2; r < bs; r += 2 {
		copy(dst[do+r*stride:do+r*stride+size], dst[do+(r>>1):do+(r>>1)+size])
		for i := size; i < bs; i++ {
			dst[do+r*stride+i] = A(bs - 1)
		}
		copy(dst[do+(r+1)*stride:do+(r+1)*stride+size], dst[do+stride+(r>>1):do+stride+(r>>1)+size])
		for i := size; i < bs; i++ {
			dst[do+(r+1)*stride+i] = A(bs - 1)
		}
		size--
	}
}

func refD45(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	A := func(i int) int { return ab[ao+i] }
	aboveRight := A(bs - 1)
	row0 := do
	for x := 0; x < bs-1; x++ {
		dst[do+x] = rAVG3(A(x), A(x+1), A(x+2))
	}
	dst[do+bs-1] = aboveRight
	do += stride
	size := bs - 2
	for x := 1; x < bs; x++ {
		copy(dst[do:do+size], dst[row0+x:row0+x+size])
		for i := 0; i < x+1; i++ {
			dst[do+size+i] = aboveRight
		}
		do += stride
		size--
	}
}

func refD117(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	A := func(i int) int { return ab[ao+i] }
	for c := 0; c < bs; c++ {
		dst[do+c] = rAVG2(A(c-1), A(c))
	}
	do += stride
	dst[do] = rAVG3(left[0], A(-1), A(0))
	for c := 1; c < bs; c++ {
		dst[do+c] = rAVG3(A(c-2), A(c-1), A(c))
	}
	do += stride
	dst[do] = rAVG3(A(-1), left[0], left[1])
	for r := 3; r < bs; r++ {
		dst[do+(r-2)*stride] = rAVG3(left[r-3], left[r-2], left[r-1])
	}
	for r := 2; r < bs; r++ {
		for c := 1; c < bs; c++ {
			dst[do+c] = dst[do-2*stride+c-1]
		}
		do += stride
	}
}

func refD135(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	A := func(i int) int { return ab[ao+i] }
	var border [32 + 32 - 1]int
	for i := 0; i < bs-2; i++ {
		border[i] = rAVG3(left[bs-3-i], left[bs-2-i], left[bs-1-i])
	}
	border[bs-2] = rAVG3(A(-1), left[0], left[1])
	border[bs-1] = rAVG3(left[0], A(-1), A(0))
	border[bs-0] = rAVG3(A(-1), A(0), A(1))
	for i := 0; i < bs-2; i++ {
		border[bs+1+i] = rAVG3(A(i), A(i+1), A(i+2))
	}
	for i := 0; i < bs; i++ {
		copy(dst[do+i*stride:do+i*stride+bs], border[bs-1-i:])
	}
}

func refD153(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	A := func(i int) int { return ab[ao+i] }
	dst[do] = rAVG2(A(-1), left[0])
	for r := 1; r < bs; r++ {
		dst[do+r*stride] = rAVG2(left[r-1], left[r])
	}
	do++
	dst[do] = rAVG3(left[0], A(-1), A(0))
	dst[do+stride] = rAVG3(A(-1), left[0], left[1])
	for r := 2; r < bs; r++ {
		dst[do+r*stride] = rAVG3(left[r-2], left[r-1], left[r])
	}
	do++
	for c := 0; c < bs-2; c++ {
		dst[do+c] = rAVG3(A(c-1), A(c), A(c+1))
	}
	do += stride
	for r := 1; r < bs; r++ {
		for c := 0; c < bs-2; c++ {
			dst[do+c] = dst[do-stride+c-2]
		}
		do += stride
	}
}

func refV(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	for r := 0; r < bs; r++ {
		copy(dst[do:do+bs], ab[ao:ao+bs])
		do += stride
	}
}

func refH(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	for r := 0; r < bs; r++ {
		for i := 0; i < bs; i++ {
			dst[do+i] = left[r]
		}
		do += stride
	}
}

func refTM(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	ytl := ab[ao-1]
	m := 1<<bd - 1
	for r := 0; r < bs; r++ {
		for c := 0; c < bs; c++ {
			v := left[r] + ab[ao+c] - ytl
			if v < 0 {
				v = 0
			} else if v > m {
				v = m
			}
			dst[do+c] = v
		}
		do += stride
	}
}

func refFill(dst []int, do, stride, bs, v int) {
	for r := 0; r < bs; r++ {
		for i := 0; i < bs; i++ {
			dst[do+i] = v
		}
		do += stride
	}
}

func refDC128(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	refFill(dst, do, stride, bs, 128<<(bd-8))
}

func refDCLeft(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	sum := 0
	for i := 0; i < bs; i++ {
		sum += left[i]
	}
	refFill(dst, do, stride, bs, (sum+(bs>>1))/bs)
}

func refDCTop(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	sum := 0
	for i := 0; i < bs; i++ {
		sum += ab[ao+i]
	}
	refFill(dst, do, stride, bs, (sum+(bs>>1))/bs)
}

func refDC(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	sum := 0
	for i := 0; i < bs; i++ {
		sum += ab[ao+i] + left[i]
	}
	refFill(dst, do, stride, bs, (sum+bs)/(2*bs))
}

// The 4x4 functions of vpx_dsp/intrapred.c. DST(x, y) = dst[x + y*stride].

func refD207x4(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	DST := func(x, y, v int) { dst[do+x+y*stride] = v }
	I, J, K, L := left[0], left[1], left[2], left[3]
	DST(0, 0, rAVG2(I, J))
	v := rAVG2(J, K)
	DST(2, 0, v)
	DST(0, 1, v)
	v = rAVG2(K, L)
	DST(2, 1, v)
	DST(0, 2, v)
	DST(1, 0, rAVG3(I, J, K))
	v = rAVG3(J, K, L)
	DST(3, 0, v)
	DST(1, 1, v)
	v = rAVG3(K, L, L)
	DST(3, 1, v)
	DST(1, 2, v)
	for _, p := range [][2]int{{3, 2}, {2, 2}, {0, 3}, {1, 3}, {2, 3}, {3, 3}} {
		DST(p[0], p[1], L)
	}
}

func refD63x4(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	DST := func(x, y, v int) { dst[do+x+y*stride] = v }
	A, B, C, D, E, F, G := ab[ao], ab[ao+1], ab[ao+2], ab[ao+3], ab[ao+4], ab[ao+5], ab[ao+6]
	DST(0, 0, rAVG2(A, B))
	v := rAVG2(B, C)
	DST(1, 0, v)
	DST(0, 2, v)
	v = rAVG2(C, D)
	DST(2, 0, v)
	DST(1, 2, v)
	v = rAVG2(D, E)
	DST(3, 0, v)
	DST(2, 2, v)
	DST(3, 2, rAVG2(E, F))
	DST(0, 1, rAVG3(A, B, C))
	v = rAVG3(B, C, D)
	DST(1, 1, v)
	DST(0, 3, v)
	v = rAVG3(C, D, E)
	DST(2, 1, v)
	DST(1, 3, v)
	v = rAVG3(D, E, F)
	DST(3, 1, v)
	DST(2, 3, v)
	DST(3, 3, rAVG3(E, F, G))
}

func refD45x4(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	DST := func(x, y, v int) { dst[do+x+y*stride] = v }
	A, B, C, D, E, F, G, H := ab[ao], ab[ao+1], ab[ao+2], ab[ao+3], ab[ao+4], ab[ao+5], ab[ao+6], ab[ao+7]
	DST(0, 0, rAVG3(A, B, C))
	v := rAVG3(B, C, D)
	DST(1, 0, v)
	DST(0, 1, v)
	v = rAVG3(C, D, E)
	DST(2, 0, v)
	DST(1, 1, v)
	DST(0, 2, v)
	v = rAVG3(D, E, F)
	DST(3, 0, v)
	DST(2, 1, v)
	DST(1, 2, v)
	DST(0, 3, v)
	v = rAVG3(E, F, G)
	DST(3, 1, v)
	DST(2, 2, v)
	DST(1, 3, v)
	v = rAVG3(F, G, H)
	DST(3, 2, v)
	DST(2, 3, v)
	DST(3, 3, H)
}

func refD117x4(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	DST := func(x, y, v int) { dst[do+x+y*stride] = v }
	I, J, K := left[0], left[1], left[2]
	X, A, B, C, D := ab[ao-1], ab[ao], ab[ao+1], ab[ao+2], ab[ao+3]
	v := rAVG2(X, A)
	DST(0, 0, v)
	DST(1, 2, v)
	v = rAVG2(A, B)
	DST(1, 0, v)
	DST(2, 2, v)
	v = rAVG2(B, C)
	DST(2, 0, v)
	DST(3, 2, v)
	DST(3, 0, rAVG2(C, D))
	DST(0, 3, rAVG3(K, J, I))
	DST(0, 2, rAVG3(J, I, X))
	v = rAVG3(I, X, A)
	DST(0, 1, v)
	DST(1, 3, v)
	v = rAVG3(X, A, B)
	DST(1, 1, v)
	DST(2, 3, v)
	v = rAVG3(A, B, C)
	DST(2, 1, v)
	DST(3, 3, v)
	DST(3, 1, rAVG3(B, C, D))
}

func refD135x4(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	DST := func(x, y, v int) { dst[do+x+y*stride] = v }
	I, J, K, L := left[0], left[1], left[2], left[3]
	X, A, B, C, D := ab[ao-1], ab[ao], ab[ao+1], ab[ao+2], ab[ao+3]
	DST(0, 3, rAVG3(J, K, L))
	v := rAVG3(I, J, K)
	DST(1, 3, v)
	DST(0, 2, v)
	v = rAVG3(X, I, J)
	DST(2, 3, v)
	DST(1, 2, v)
	DST(0, 1, v)
	v = rAVG3(A, X, I)
	DST(3, 3, v)
	DST(2, 2, v)
	DST(1, 1, v)
	DST(0, 0, v)
	v = rAVG3(B, A, X)
	DST(3, 2, v)
	DST(2, 1, v)
	DST(1, 0, v)
	v = rAVG3(C, B, A)
	DST(3, 1, v)
	DST(2, 0, v)
	DST(3, 0, rAVG3(D, C, B))
}

func refD153x4(dst []int, do, stride, bs int, ab []int, ao int, left []int, bd int) {
	DST := func(x, y, v int) { dst[do+x+y*stride] = v }
	I, J, K, L := left[0], left[1], left[2], left[3]
	X, A, B, C := ab[ao-1], ab[ao], ab[ao+1], ab[ao+2]
	v := rAVG2(I, X)
	DST(0, 0, v)
	DST(2, 1, v)
	v = rAVG2(J, I)
	DST(0, 1, v)
	DST(2, 2, v)
	v = rAVG2(K, J)
	DST(0, 2, v)
	DST(2, 3, v)
	DST(0, 3, rAVG2(L, K))
	DST(3, 0, rAVG3(A, B, C))
	DST(2, 0, rAVG3(X, A, B))
	v = rAVG3(I, X, A)
	DST(1, 0, v)
	DST(3, 1, v)
	v = rAVG3(J, I, X)
	DST(1, 1, v)
	DST(3, 2, v)
	v = rAVG3(K, J, I)
	DST(1, 2, v)
	DST(3, 3, v)
	DST(1, 3, rAVG3(L, K, J))
}
