package itx

// A literal transcription of the VP9 specification's inverse transform
// process (sections 8.7.1 and 8.7.2, 2016-03-31 draft), executed on int64
// values with loops exactly as the specification lists the steps, plus the
// libvpx (high-bitdepth build) behaviour the specification leaves open for
// invalid streams:
//   - a 1-D transform whose input holds a magnitude >= 2^25 outputs zeros
//     (detect_invalid_highbd_input);
//   - a DCT_DCT block with eob == 1 uses vpx_highbd_idctNxN_1_add, which has
//     no such check and wraps its intermediate values to int32;
//   - the lossless WHT wraps intermediate values to int32 (HIGHBD_WRAPLOW)
//     and adds with C int arithmetic.
// The fast implementation is compared with this on random input.

type refState struct {
	T [32]int64
	S [32]int64
}

var refCos64Lookup = [33]int64{
	16384, 16364, 16305, 16207, 16069, 15893, 15679, 15426,
	15137, 14811, 14449, 14053, 13623, 13160, 12665, 12140,
	11585, 11003, 10394, 9760, 9102, 8423, 7723, 7005,
	6270, 5520, 4756, 3981, 3196, 2404, 1606, 804,
	0,
}

func refCos64(angle int) int64 {
	angle2 := angle & 127
	switch {
	case angle2 >= 0 && angle2 <= 32:
		return refCos64Lookup[angle2]
	case angle2 > 32 && angle2 <= 64:
		return refCos64Lookup[64-angle2] * -1
	case angle2 > 64 && angle2 <= 96:
		return refCos64Lookup[angle2-64] * -1
	default:
		return refCos64Lookup[128-angle2]
	}
}

func refSin64(angle int) int64 { return refCos64(angle - 32) }

func refBrev(numBits, x int) int {
	t := 0
	for i := 0; i < numBits; i++ {
		bit := (x >> i) & 1
		t += bit << (numBits - 1 - i)
	}
	return t
}

func round2(x int64, n uint) int64 {
	if n == 0 {
		return x
	}
	return (x + 1<<(n-1)) >> n
}

func (s *refState) B(a, b, angle, flip int) {
	x := s.T[a]*refCos64(angle) - s.T[b]*refSin64(angle)
	y := s.T[a]*refSin64(angle) + s.T[b]*refCos64(angle)
	s.T[a] = round2(x, 14)
	s.T[b] = round2(y, 14)
	if flip == 1 {
		s.T[a], s.T[b] = s.T[b], s.T[a]
	}
}

func (s *refState) H(a, b, flip int) {
	if flip == 1 {
		a, b = b, a
	}
	x := s.T[a]
	y := s.T[b]
	s.T[a] = x + y
	s.T[b] = x - y
}

func (s *refState) SB(a, b, angle, flip int) {
	s.S[a] = s.T[a]*refCos64(angle) - s.T[b]*refSin64(angle)
	s.S[b] = s.T[a]*refSin64(angle) + s.T[b]*refCos64(angle)
	if flip == 1 {
		s.S[a], s.S[b] = s.S[b], s.S[a]
	}
}

func (s *refState) SH(a, b int) {
	sa, sb := s.S[a], s.S[b]
	s.T[a] = round2(sa+sb, 14)
	s.T[b] = round2(sa-sb, 14)
}

// 8.7.1.2
func (s *refState) idctPerm(n int) {
	copyT := s.T
	for i := 0; i < 1<<n; i++ {
		s.T[i] = copyT[refBrev(n, i)]
	}
}

// 8.7.1.3
func (s *refState) idct(n int) {
	n0 := 1 << n
	n1 := 1 << (n - 1)
	n2 := 1 << (n - 2)
	n3 := 0
	if n >= 3 {
		n3 = 1 << (n - 3)
	}
	if n == 2 {
		s.B(0, 1, 16, 1)
	} else {
		s.idct(n - 1)
	}
	for i := 0; i <= n2-1; i++ {
		s.B(n1+i, n0-1-i, 32-refBrev(5, n1+i), 0)
	}
	if n >= 3 {
		for i := 0; i <= n3-1; i++ {
			for j := 0; j <= 1; j++ {
				s.H(n1+4*i+2*j, n1+1+4*i+2*j, j)
			}
		}
	}
	if n == 5 {
		for i := 0; i <= 1; i++ {
			for j := 0; j <= 1; j++ {
				s.B(n0-n+3-n2*j-4*i, n1+n-4+n2*j+4*i, 28-16*i+56*j, 1)
			}
		}
		for i := 0; i <= 1; i++ {
			for j := 0; j <= 3; j++ {
				s.H(n1+n3*j+i, n1+n2-5+n3*j-i, j&1)
			}
		}
	}
	if n >= 4 {
		iMax := 0
		if n == 5 {
			iMax = 1
		}
		for i := 0; i <= iMax; i++ {
			for j := 0; j <= 1; j++ {
				s.B(n0-n+2-i-n2*j, n1+n-3+i+n2*j, 24+48*j, 1)
			}
		}
		for i := 0; i <= 2*n-7; i++ {
			for j := 0; j <= 1; j++ {
				s.H(n1+n2*j+i, n1+n2-1+n2*j-i, j&1)
			}
		}
	}
	if n >= 3 {
		for i := 0; i <= n3-1; i++ {
			s.B(n0-n3-1-i, n1+n3+i, 16, 1)
		}
	}
	for i := 0; i <= n1-1; i++ {
		s.H(i, n0-1-i, 0)
	}
}

// 8.7.1.4
func (s *refState) adstInPerm(n int) {
	n0 := 1 << n
	n1 := 1 << (n - 1)
	copyT := s.T
	for i := 0; i <= n1-1; i++ {
		s.T[2*i] = copyT[n0-1-2*i]
		s.T[2*i+1] = copyT[2*i]
	}
}

// 8.7.1.5
func (s *refState) adstOutPerm(n int) {
	copyT := s.T
	if n == 4 {
		for a := 0; a <= 1; a++ {
			for b := 0; b <= 1; b++ {
				for c := 0; c <= 1; c++ {
					for d := 0; d <= 1; d++ {
						s.T[8*a+4*b+2*c+d] = copyT[8*(d^c)+4*(c^b)+2*(b^a)+a]
					}
				}
			}
		}
	} else {
		for a := 0; a <= 1; a++ {
			for b := 0; b <= 1; b++ {
				for c := 0; c <= 1; c++ {
					s.T[4*a+2*b+c] = copyT[4*(c^b)+2*(b^a)+a]
				}
			}
		}
	}
}

// 8.7.1.6
func (s *refState) adst4() {
	const (
		SINPI_1_9 = 5283
		SINPI_2_9 = 9929
		SINPI_3_9 = 13377
		SINPI_4_9 = 15212
	)
	T := &s.T
	s0 := SINPI_1_9 * T[0]
	s1 := SINPI_2_9 * T[0]
	s2 := SINPI_3_9 * T[1]
	s3 := SINPI_4_9 * T[2]
	s4 := SINPI_1_9 * T[2]
	s5 := SINPI_2_9 * T[3]
	s6 := SINPI_4_9 * T[3]
	v := T[0] - T[2] + T[3]
	s7 := SINPI_3_9 * v
	x0 := s0 + s3 + s5
	x1 := s1 - s4 - s6
	x2 := s7
	x3 := s2
	s0 = x0 + x3
	s1 = x1 + x3
	s2 = x2
	s3 = x0 + x1 - x3
	T[0] = round2(s0, 14)
	T[1] = round2(s1, 14)
	T[2] = round2(s2, 14)
	T[3] = round2(s3, 14)
}

// 8.7.1.7
func (s *refState) adst8() {
	s.adstInPerm(3)
	for i := 0; i <= 3; i++ {
		s.SB(2*i, 1+2*i, 30-8*i, 1)
	}
	for i := 0; i <= 3; i++ {
		s.SH(i, 4+i)
	}
	for i := 0; i <= 1; i++ {
		s.SB(4+3*i, 5+i, 24-16*i, 1)
	}
	for i := 0; i <= 1; i++ {
		s.SH(4+i, 6+i)
	}
	for i := 0; i <= 1; i++ {
		s.H(i, 2+i, 0)
	}
	for i := 0; i <= 1; i++ {
		s.B(2+4*i, 3+4*i, 16, 1)
	}
	s.adstOutPerm(3)
	for i := 0; i <= 3; i++ {
		s.T[1+2*i] = -s.T[1+2*i]
	}
}

// 8.7.1.8
func (s *refState) adst16() {
	s.adstInPerm(4)
	for i := 0; i <= 7; i++ {
		s.SB(2*i, 1+2*i, 31-4*i, 1)
	}
	for i := 0; i <= 7; i++ {
		s.SH(i, 8+i)
	}
	for i := 0; i <= 3; i++ {
		s.SB(8+2*i, 9+2*i, 28-16*i, 1)
	}
	for i := 0; i <= 3; i++ {
		s.SH(8+i, 12+i)
	}
	for i := 0; i <= 3; i++ {
		s.H(i, 4+i, 0)
	}
	for i := 0; i <= 1; i++ {
		for j := 0; j <= 1; j++ {
			s.SB(4+8*i+3*j, 5+8*i+j, 24-16*j, 1)
		}
	}
	for i := 0; i <= 1; i++ {
		for j := 0; j <= 1; j++ {
			s.SH(4+8*j+i, 6+8*j+i)
		}
	}
	for i := 0; i <= 1; i++ {
		for j := 0; j <= 1; j++ {
			s.H(8*j+i, 2+8*j+i, 0)
		}
	}
	for i := 0; i <= 1; i++ {
		for j := 0; j <= 1; j++ {
			s.B(2+4*j+8*i, 3+4*j+8*i, 48+64*(i^j), 0)
		}
	}
	s.adstOutPerm(4)
	for i := 0; i <= 1; i++ {
		for j := 0; j <= 1; j++ {
			s.T[1+12*j+2*i] = -s.T[1+12*j+2*i]
		}
	}
}

// 8.7.1.9
func (s *refState) adst(n int) {
	switch n {
	case 2:
		s.adst4()
	case 3:
		s.adst8()
	default:
		s.adst16()
	}
}

// 8.7.1.10
func (s *refState) wht(shift uint) {
	T := &s.T
	a := T[0] >> shift
	c := T[1] >> shift
	d := T[2] >> shift
	b := T[3] >> shift
	a += c
	d -= b
	e := (a - d) >> 1
	b = e - b
	c = e - c
	a -= b
	d += c
	// libvpx stores these with HIGHBD_WRAPLOW (int32).
	T[0] = int64(int32(a))
	T[1] = int64(int32(b))
	T[2] = int64(int32(c))
	T[3] = int64(int32(d))
}

// refValid is libvpx's !detect_invalid_highbd_input.
func refValid(t []int64) bool {
	for _, v := range t {
		if v >= 1<<25 || v <= -(1<<25) {
			return false
		}
	}
	return true
}

// refAdd is the reconstruction of spec 8.6.2 step 4 with the 2-D inverse
// transform of 8.7.2. dst holds n*n samples with stride n.
func refAdd(dst []int, coef []int32, txSz, txType, eob, bd int, lossless bool) {
	n := 2 + txSz
	n0 := 1 << n
	if txSz == 3 {
		txType = DCT_DCT
	}
	clip1 := func(v int64) int {
		return int(min(max(v, 0), int64(1)<<bd-1))
	}
	if !lossless && txType == DCT_DCT && eob == 1 {
		// libvpx vpx_highbd_idctNxN_1_add.
		o := int64(int32(round2(int64(coef[0])*11585, 14)))
		o = int64(int32(round2(o*11585, 14)))
		sh := uint(min(6, n+2))
		a1 := int64(int32(o+1<<(sh-1)) >> sh)
		for i := range dst[:n0*n0] {
			dst[i] = clip1(int64(dst[i]) + a1)
		}
		return
	}
	var Dequant [32][32]int64
	for i := 0; i < n0; i++ {
		for j := 0; j < n0; j++ {
			Dequant[i][j] = int64(coef[i*n0+j])
		}
	}
	var s refState
	// Row transforms.
	for i := 0; i <= n0-1; i++ {
		for j := 0; j <= n0-1; j++ {
			s.T[j] = Dequant[i][j]
		}
		switch {
		case lossless:
			s.wht(2)
		case !refValid(s.T[:n0]):
			clear(s.T[:n0])
		case txType == DCT_DCT || txType == ADST_DCT:
			s.idctPerm(n)
			s.idct(n)
		default:
			s.adst(n)
		}
		for j := 0; j <= n0-1; j++ {
			Dequant[i][j] = s.T[j]
		}
	}
	// Column transforms.
	for j := 0; j <= n0-1; j++ {
		for i := 0; i <= n0-1; i++ {
			s.T[i] = Dequant[i][j]
		}
		switch {
		case lossless:
			s.wht(0)
		case !refValid(s.T[:n0]):
			clear(s.T[:n0])
		case txType == DCT_DCT || txType == DCT_ADST:
			s.idctPerm(n)
			s.idct(n)
		default:
			s.adst(n)
		}
		for i := 0; i <= n0-1; i++ {
			if lossless {
				Dequant[i][j] = s.T[i]
			} else {
				Dequant[i][j] = round2(s.T[i], uint(min(6, n+2)))
			}
		}
	}
	for i := 0; i < n0; i++ {
		for j := 0; j < n0; j++ {
			v := Dequant[i][j]
			if lossless {
				// libvpx: dest + (int)trans in C int arithmetic.
				v = int64(int32(int32(dst[i*n0+j]) + int32(v)))
			} else {
				v += int64(dst[i*n0+j])
			}
			dst[i*n0+j] = clip1(v)
		}
	}
}
