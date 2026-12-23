// Fixed-point helpers: ports of the libopus silk/SigProc_FIX.h, macros.h
// and Inlines.h macros with the exact C integer semantics (32-bit
// wraparound where libopus relies on it, OPUS_FAST_INT64 forms).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "math/bits"

const (
	int16Max = 32767
	int16Min = -32768
	int32Max = 2147483647
	int32Min = -2147483648
)

func smulwb(a, b int32) int32 { return int32((int64(a) * int64(int16(b))) >> 16) }

func smlawb(a, b, c int32) int32 { return a + int32((int64(b)*int64(int16(c)))>>16) }

func smulwt(a, b int32) int32 { return int32((int64(a) * int64(b>>16)) >> 16) }

func smulbb(a, b int32) int32 { return int32(int16(a)) * int32(int16(b)) }

func smlabb(a, b, c int32) int32 { return a + int32(int16(b))*int32(int16(c)) }

func smultt(a, b int32) int32 { return (a >> 16) * (b >> 16) }

func smulww(a, b int32) int32 { return int32((int64(a) * int64(b)) >> 16) }

func smlaww(a, b, c int32) int32 { return a + int32((int64(b)*int64(c))>>16) }

func smmul(a, b int32) int32 { return int32((int64(a) * int64(b)) >> 32) }

func addSat32(a, b int32) int32 {
	s := a + b
	if uint32(s)&0x80000000 == 0 {
		if a&b&-0x80000000 != 0 {
			return int32Min
		}
		return s
	}
	if (a|b)&-0x80000000 == 0 {
		return int32Max
	}
	return s
}

func subSat32(a, b int32) int32 {
	s := a - b
	if uint32(s)&0x80000000 == 0 {
		if a&(b^-0x80000000)&-0x80000000 != 0 {
			return int32Min
		}
		return s
	}
	if (a^-0x80000000)&b&-0x80000000 != 0 {
		return int32Max
	}
	return s
}

func sat16(a int32) int32 {
	if a > int16Max {
		return int16Max
	}
	if a < int16Min {
		return int16Min
	}
	return a
}

func limit32(a, l1, l2 int32) int32 {
	if l1 > l2 {
		if a > l1 {
			return l1
		}
		if a < l2 {
			return l2
		}
		return a
	}
	if a > l2 {
		return l2
	}
	if a < l1 {
		return l1
	}
	return a
}

func limitInt(a, l1, l2 int) int {
	if l1 > l2 {
		if a > l1 {
			return l1
		}
		if a < l2 {
			return l2
		}
		return a
	}
	if a > l2 {
		return l2
	}
	if a < l1 {
		return l1
	}
	return a
}

// lshiftSat32 is silk_LSHIFT_SAT32.
func lshiftSat32(a int32, shift uint) int32 {
	return limit32(a, int32Min>>shift, int32Max>>shift) << shift
}

// rshiftRound is silk_RSHIFT_ROUND.
func rshiftRound(a int32, shift uint) int32 {
	if shift == 1 {
		return (a >> 1) + (a & 1)
	}
	return ((a >> (shift - 1)) + 1) >> 1
}

// rshiftRound64 is silk_RSHIFT_ROUND64.
func rshiftRound64(a int64, shift uint) int64 {
	if shift == 1 {
		return (a >> 1) + (a & 1)
	}
	return ((a >> (shift - 1)) + 1) >> 1
}

func abs32(a int32) int32 {
	if a > 0 {
		return a
	}
	return -a
}

// clz32 is silk_CLZ32.
func clz32(a int32) int32 { return int32(bits.LeadingZeros32(uint32(a))) }

func ror32(a int32, rot int32) int32 {
	x := uint32(a)
	if rot == 0 {
		return a
	} else if rot < 0 {
		m := uint32(-rot)
		return int32(x<<m | x>>(32-m))
	}
	r := uint32(rot)
	return int32(x<<(32-r) | x>>r)
}

// clzFrac is silk_CLZ_FRAC.
func clzFrac(in int32) (lz, fracQ7 int32) {
	lz = clz32(in)
	fracQ7 = ror32(in, 24-lz) & 0x7f
	return
}

// sqrtApprox is silk_SQRT_APPROX.
func sqrtApprox(x int32) int32 {
	if x <= 0 {
		return 0
	}
	lz, fracQ7 := clzFrac(x)
	var y int32
	if lz&1 != 0 {
		y = 32768
	} else {
		y = 46214
	}
	y >>= uint(lz >> 1)
	return smlawb(y, y, smulbb(213, fracQ7))
}

// div32varQ is silk_DIV32_varQ; b32 must be non-zero.
func div32varQ(a32, b32 int32, qres int) int32 {
	if b32 == 0 {
		return 0
	}
	aHeadrm := clz32(abs32(a32)) - 1
	a32nrm := a32 << uint(aHeadrm&31)
	bHeadrm := clz32(abs32(b32)) - 1
	b32nrm := b32 << uint(bHeadrm&31)
	d := b32nrm >> 16
	if d == 0 {
		return 0
	}
	b32inv := (int32Max >> 2) / d
	result := smulwb(a32nrm, b32inv)
	a32nrm = a32nrm - smmul(b32nrm, result)<<3
	result = smlawb(result, a32nrm, b32inv)
	lshift := int(29+aHeadrm-bHeadrm) - qres
	if lshift < 0 {
		return lshiftSat32(result, uint(-lshift))
	}
	if lshift < 32 {
		return result >> uint(lshift)
	}
	return 0
}

// inverse32varQ is silk_INVERSE32_varQ; b32 must be non-zero.
func inverse32varQ(b32 int32, qres int) int32 {
	if b32 == 0 {
		return int32Max
	}
	bHeadrm := clz32(abs32(b32)) - 1
	b32nrm := b32 << uint(bHeadrm&31)
	d := b32nrm >> 16
	if d == 0 {
		return int32Max
	}
	b32inv := (int32Max >> 2) / d
	result := b32inv << 16
	errQ32 := ((int32(1) << 29) - smulwb(b32nrm, b32inv)) << 3
	result = smlaww(result, errQ32, b32inv)
	lshift := 61 - int(bHeadrm) - qres
	if lshift <= 0 {
		return lshiftSat32(result, uint(-lshift))
	}
	if lshift < 32 {
		return result >> uint(lshift)
	}
	return 0
}

const (
	randMultiplier = 196314165
	randIncrement  = 907633515
)

// silkRand is silk_RAND.
func silkRand(seed int32) int32 {
	return int32(uint32(randIncrement) + uint32(seed)*uint32(randMultiplier))
}

// lin2log is silk_lin2log.
func lin2log(inLin int32) int32 {
	lz, fracQ7 := clzFrac(inLin)
	return smlawb(fracQ7, fracQ7*(128-fracQ7), 179) + (31-lz)<<7
}

// log2lin is silk_log2lin.
func log2lin(inLogQ7 int32) int32 {
	if inLogQ7 < 0 {
		return 0
	} else if inLogQ7 >= 3967 {
		return int32Max
	}
	out := int32(1) << uint(inLogQ7>>7)
	fracQ7 := inLogQ7 & 0x7F
	if inLogQ7 < 2048 {
		out = out + (out*smlawb(fracQ7, smulbb(fracQ7, 128-fracQ7), -174))>>7
	} else {
		out = out + (out>>7)*smlawb(fracQ7, smulbb(fracQ7, 128-fracQ7), -174)
	}
	return out
}

// sumSqrShift is silk_sum_sqr_shift.
func sumSqrShift(x []int16) (energy int32, shift int) {
	n := len(x)
	shft := 31 - int(clz32(int32(n)))
	nrg := int32(n)
	i := 0
	for ; i < n-1; i += 2 {
		t := uint32(smulbb(int32(x[i]), int32(x[i])))
		t = uint32(int32(t) + int32(x[i+1])*int32(x[i+1]))
		nrg = int32(uint32(nrg) + t>>uint(shft))
	}
	if i < n {
		t := uint32(smulbb(int32(x[i]), int32(x[i])))
		nrg = int32(uint32(nrg) + t>>uint(shft))
	}
	shft = max(0, shft+3-int(clz32(nrg)))
	nrg = 0
	i = 0
	for ; i < n-1; i += 2 {
		t := uint32(smulbb(int32(x[i]), int32(x[i])))
		t = uint32(int32(t) + int32(x[i+1])*int32(x[i+1]))
		nrg = int32(uint32(nrg) + t>>uint(shft))
	}
	if i < n {
		t := uint32(smulbb(int32(x[i]), int32(x[i])))
		nrg = int32(uint32(nrg) + t>>uint(shft))
	}
	return nrg, shft
}
