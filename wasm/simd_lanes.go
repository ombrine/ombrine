package wasm

import (
	"encoding/binary"
	"math"
)

// Lane views of a v128 value given as its low and high 64-bit halves
// (lane 0 is the least significant lane of the low half).

type (
	lanes8  [16]uint8
	lanes16 [8]uint16
	lanes32 [4]uint32
)

func to8(lo, hi uint64) (v lanes8) {
	binary.LittleEndian.PutUint64(v[:8], lo)
	binary.LittleEndian.PutUint64(v[8:], hi)
	return
}

func (v *lanes8) pack() (uint64, uint64) {
	return binary.LittleEndian.Uint64(v[:8]), binary.LittleEndian.Uint64(v[8:])
}

func to16(lo, hi uint64) lanes16 {
	return lanes16{uint16(lo), uint16(lo >> 16), uint16(lo >> 32), uint16(lo >> 48),
		uint16(hi), uint16(hi >> 16), uint16(hi >> 32), uint16(hi >> 48)}
}

func (v *lanes16) pack() (uint64, uint64) {
	return uint64(v[0]) | uint64(v[1])<<16 | uint64(v[2])<<32 | uint64(v[3])<<48,
		uint64(v[4]) | uint64(v[5])<<16 | uint64(v[6])<<32 | uint64(v[7])<<48
}

func to32(lo, hi uint64) lanes32 {
	return lanes32{uint32(lo), uint32(lo >> 32), uint32(hi), uint32(hi >> 32)}
}

func (v *lanes32) pack() (uint64, uint64) {
	return uint64(v[0]) | uint64(v[1])<<32, uint64(v[2]) | uint64(v[3])<<32
}

// SWAR masks: the high bit of each lane.
const (
	hi8  = 0x8080808080808080
	hi16 = 0x8000800080008000
	hi32 = 0x8000000080000000
)

// laneAdd and laneSub add or subtract lane-wise (wrapping) within a 64-bit
// half; m is the lane high-bit mask.
func laneAdd(x, y, m uint64) uint64 { return ((x &^ m) + (y &^ m)) ^ ((x ^ y) & m) }
func laneSub(x, y, m uint64) uint64 { return ((x | m) - (y &^ m)) ^ ((x ^ ^y) & m) }

// laneEq returns all-ones in the lanes where x and y are equal; m is the
// lane high-bit mask and w the lane width in bits (8, 16 or 32).
func laneEq(x, y, m uint64, w uint) uint64 {
	d := x ^ y
	z := ^(((d &^ m) + ^m) | d) & m // high bit set in the zero lanes of d
	return (z >> (w - 1)) * (1<<w - 1)
}

// SWAR saturating add/sub and rounding average on 8- or 16-bit lanes of a
// 64-bit half; m is the lane high-bit mask and w the lane width.
func laneAddSatU(x, y, m uint64, w uint) uint64 {
	s := laneAdd(x, y, m)
	c := (x&y | (x|y)&^s) & m // carry out of each lane
	return s | (c>>(w-1))*(1<<w-1)
}

func laneSubSatU(x, y, m uint64, w uint) uint64 {
	s := laneSub(x, y, m)
	b := (^x&y | (^x|y)&s) & m // borrow out of each lane
	return s &^ ((b >> (w - 1)) * (1<<w - 1))
}

// laneSatS replaces the lanes of s flagged in ov (high bits) by the
// saturated value of x's sign (max for x >= 0, min for x < 0).
func laneSatS(x, s, ov, m uint64, w uint) uint64 {
	sat := ^m + (x&m)>>(w-1)
	mask := (ov >> (w - 1)) * (1<<w - 1)
	return s&^mask | sat&mask
}

func laneAddSatS(x, y, m uint64, w uint) uint64 {
	s := laneAdd(x, y, m)
	return laneSatS(x, s, ^(x^y)&(x^s)&m, m, w)
}

func laneSubSatS(x, y, m uint64, w uint) uint64 {
	s := laneSub(x, y, m)
	return laneSatS(x, s, (x^y)&(x^s)&m, m, w)
}

// laneAvgrU is (a + b + 1) >> 1 per lane: (a | b) - ((a ^ b) >> 1).
func laneAvgrU(x, y, m uint64) uint64 { return (x | y) - ((x^y)>>1)&^m }

// shuffle is i8x16.shuffle with the lane indices packed in ext (see
// simd_translate.go).
func shuffle(ext *instr, x0, x1, y0, y1 uint64) (uint64, uint64) {
	src := [4]uint64{x0, x1, y0, y1}
	var lo, hi uint64
	for k := uint32(0); k < 6; k++ {
		lo |= shuffleLane(&src, ext.a>>(5*k)) << (8 * k)
	}
	lo |= shuffleLane(&src, ext.b)<<48 | shuffleLane(&src, ext.b>>5)<<56
	for k := uint32(2); k < 6; k++ {
		hi |= shuffleLane(&src, ext.b>>(5*k)) << (8 * (k - 2))
	}
	for k := uint32(0); k < 4; k++ {
		hi |= shuffleLane(&src, ext.c>>(5*k)) << (8 * (k + 4))
	}
	return lo, hi
}

// shuffleLane returns byte j&31 of the 32 bytes in src.
func shuffleLane(src *[4]uint64, j uint32) uint64 {
	return src[(j>>3)&3] >> ((j & 7) * 8) & 0xff
}

// swizzleHalf selects 8 bytes of the 16 in src by the byte indices in idx
// (0 for indices >= 16).
func swizzleHalf(src *[2]uint64, idx uint64) uint64 {
	var z uint64
	for k := uint(0); k < 64; k += 8 {
		j := idx >> k & 0xff
		keep := uint64(int64(j-16) >> 63) // all ones if j < 16
		z |= (src[(j>>3)&1] >> ((j & 7) * 8) & keep & 0xff) << k
	}
	return z
}

// pshufbHalf is swizzleHalf with pshufb's rule (relaxed_swizzle): an index
// byte with its top bit set gives 0, otherwise the byte at index & 15.
func pshufbHalf(src *[2]uint64, idx uint64) uint64 {
	var z uint64
	for k := uint(0); k < 64; k += 8 {
		j := idx >> k & 0xff
		keep := uint64(int64(j-0x80) >> 63) // all ones if j < 0x80
		z |= (src[(j>>3)&1] >> ((j & 7) * 8) & keep & 0xff) << k
	}
	return z
}

// blendMask expands a relaxed_laneselect mask half as x86 blendv does:
// the top bit of each byte (i8x16, i16x8), 32-bit lane or 64-bit lane.
func blendMask(op uint16, m uint64) uint64 {
	switch op {
	case opI32x4RelaxedLaneselect:
		return (m & 0x8000000080000000 >> 31) * 0xffffffff
	case opI64x2RelaxedLaneselect:
		return uint64(int64(m) >> 63)
	}
	return (m & 0x8080808080808080 >> 7) * 0xff
}

// laneBits returns lane i (of width w bits) of a v128, in the low bits.
func laneBits(lo, hi uint64, i, w uint32) uint64 {
	per := 64 / w
	v := lo
	if i >= per {
		v, i = hi, i-per
	}
	return v >> (i * w & 63)
}

// replaceLane sets lane i (of width w bits, w < 64) of a v128 to the low
// bits of x.
func replaceLane(lo, hi uint64, i, w uint32, x uint64) (uint64, uint64) {
	per := 64 / w
	m := uint64(1)<<w - 1
	if i >= per {
		s := (i - per) * w & 63
		return lo, hi&^(m<<s) | (x&m)<<s
	}
	s := i * w & 63
	return lo&^(m<<s) | (x&m)<<s, hi
}

func sat8s(x int32) uint8   { return uint8(min(max(x, -128), 127)) }
func sat8u(x int32) uint8   { return uint8(min(max(x, 0), 255)) }
func sat16s(x int32) uint16 { return uint16(min(max(x, -32768), 32767)) }
func sat16u(x int32) uint16 { return uint16(min(max(x, 0), 65535)) }

func f32(b uint32) float32  { return math.Float32frombits(b) }
func f32b(f float32) uint32 { return math.Float32bits(f) }
func f64(b uint64) float64  { return math.Float64frombits(b) }
func f64b(f float64) uint64 { return math.Float64bits(f) }

func mask32(b bool) uint32 {
	if b {
		return 0xffffffff
	}
	return 0
}

func mask64(b bool) uint64 {
	if b {
		return ^uint64(0)
	}
	return 0
}

// fma32 is the fused multiply-add of float32 values with a single
// rounding: the product is exact in float64, the sum is rounded to odd in
// float64 (53 bits), and rounding that to float32 is then correct.
func fma32(a, b, c float32) float32 {
	p := float64(a) * float64(b)
	s := p + float64(c)
	if s-s != 0 { // inf or NaN
		return float32(s)
	}
	// TwoSum: p + c == s + e exactly.
	bb := s - p
	e := (p - (s - bb)) + (float64(c) - bb)
	if e != 0 {
		bits := math.Float64bits(s)
		if bits&1 == 0 {
			if (e > 0) == (s > 0) {
				bits++
			} else {
				bits--
			}
			s = math.Float64frombits(bits)
		}
	}
	return float32(s)
}

// pmin64 and pmax64 are f64x2.pmin/pmax on one lane (bits): y < x ? y : x
// and x < y ? y : x.
func pmin64(x, y uint64) uint64 {
	if f64(y) < f64(x) {
		return y
	}
	return x
}

func pmax64(x, y uint64) uint64 {
	if f64(x) < f64(y) {
		return y
	}
	return x
}

func m8(b bool) uint8 {
	if b {
		return 0xff
	}
	return 0
}

func m16(b bool) uint16 {
	if b {
		return 0xffff
	}
	return 0
}

// pmin32b, pmax32b, relaxedMin32b and relaxedMax32b work on f32 lane bits
// and return one of the operands unchanged.
func pmin32b(x, y uint32) uint32 {
	if f32(y) < f32(x) {
		return y
	}
	return x
}

func pmax32b(x, y uint32) uint32 {
	if f32(x) < f32(y) {
		return y
	}
	return x
}

// relaxedMin32b is minps: x < y ? x : y.
func relaxedMin32b(x, y uint32) uint32 {
	if f32(x) < f32(y) {
		return x
	}
	return y
}

// relaxedMax32b is maxps: x > y ? x : y.
func relaxedMax32b(x, y uint32) uint32 {
	if f32(x) > f32(y) {
		return x
	}
	return y
}
