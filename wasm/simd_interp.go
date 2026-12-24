package wasm

import (
	"encoding/binary"
	"math"
)

// Relaxed SIMD choices (deterministic; each is one of the results the
// relaxed SIMD spec allows, matching V8 on x86-64 where that is cheap):
//   - i8x16.relaxed_swizzle: as pshufb (V8 x64): an index byte with its top
//     bit set gives 0, otherwise the byte at index & 15.
//   - i32x4.relaxed_trunc_f32x4_s / _f64x2_s_zero: as cvttps2dq/cvttpd2dq
//     (V8 x64): NaN and out-of-range lanes give INT32_MIN.
//   - i32x4.relaxed_trunc_f32x4_u / _f64x2_u_zero: as the saturating
//     trunc_sat instructions.
//   - f32x4/f64x2.relaxed_madd and _nmadd: fused (a single rounding), as
//     V8 x64 with FMA3; nmadd(a, b, c) = fma(-a, b, c).
//   - relaxed_laneselect: as pblendvb/blendvps/blendvpd (V8 x64): each
//     result byte (i8x16, i16x8), 32-bit lane or 64-bit lane comes from the
//     first operand when the top bit of the mask's byte or lane is set.
//   - f32x4/f64x2.relaxed_min/max: as minps/maxps (V8 x64):
//     min(a, b) = a < b ? a : b, max(a, b) = a > b ? a : b (the second
//     operand when either is NaN or both are zeros).
//   - i16x8.relaxed_q15mulr_s: as pmulhrsw (V8 x64): -32768 * -32768 gives
//     -32768.
//   - i16x8.relaxed_dot_i8x16_i7x16_s: as pmaddubsw (V8 x64): the second
//     operand's bytes are unsigned, pair sums saturate to int16.
//   - i32x4.relaxed_dot_i8x16_i7x16_add_s: pmaddubsw, then pmaddwd with
//     ones and paddd (V8 x64 without AVX-VNNI).

// simdRun executes SIMD instructions (op >= opSIMDBase) starting at pc and
// returns the pc of the first other instruction (or of the trapping one,
// with fc.err set). r holds the low and h the high 64 bits of v128 slots.
// Every instruction reads all its sources before writing its destination
// (a may alias a source).
func simdRun(fc *fastCtx, code []instr, pc int, r, h []uint64, mem []byte) int {
	for pc < len(code) {
		in := &code[pc]
		if in.op < opSIMDBase {
			return pc
		}
		pc++
		switch in.op {
		case opSIMDExt:

		// ---- memory ----
		case opV128Load:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+16 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+16 : ea+16]
			r[in.a], h[in.a] = binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:])
		case opV128Store:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+16 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+16 : ea+16]
			binary.LittleEndian.PutUint64(b, r[in.a])
			binary.LittleEndian.PutUint64(b[8:], h[in.a])
		case opV128Load8x8S, opV128Load8x8U, opV128Load16x4S, opV128Load16x4U, opV128Load32x2S, opV128Load32x2U:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			v := binary.LittleEndian.Uint64(mem[ea : ea+8 : ea+8])
			var lo, hi uint64
			switch in.op {
			case opV128Load8x8S:
				var x lanes16
				for i := range x {
					x[i] = uint16(int8(v >> (8 * i)))
				}
				lo, hi = x.pack()
			case opV128Load8x8U:
				var x lanes16
				for i := range x {
					x[i] = uint16(uint8(v >> (8 * i)))
				}
				lo, hi = x.pack()
			case opV128Load16x4S:
				x := lanes32{uint32(int16(v)), uint32(int16(v >> 16)), uint32(int16(v >> 32)), uint32(int16(v >> 48))}
				lo, hi = x.pack()
			case opV128Load16x4U:
				x := lanes32{uint32(uint16(v)), uint32(uint16(v >> 16)), uint32(uint16(v >> 32)), uint32(uint16(v >> 48))}
				lo, hi = x.pack()
			case opV128Load32x2S:
				lo, hi = uint64(int32(v)), uint64(int32(v>>32))
			default:
				lo, hi = uint64(uint32(v)), v>>32
			}
			r[in.a], h[in.a] = lo, hi
		case opV128Load8Splat:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			v := uint64(mem[ea]) * 0x0101010101010101
			r[in.a], h[in.a] = v, v
		case opV128Load16Splat:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			v := uint64(binary.LittleEndian.Uint16(mem[ea:ea+2:ea+2])) * 0x0001000100010001
			r[in.a], h[in.a] = v, v
		case opV128Load32Splat:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			v := uint64(binary.LittleEndian.Uint32(mem[ea:ea+4:ea+4])) * 0x0000000100000001
			r[in.a], h[in.a] = v, v
		case opV128Load64Splat:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			v := binary.LittleEndian.Uint64(mem[ea : ea+8 : ea+8])
			r[in.a], h[in.a] = v, v
		case opV128Load32Zero:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			r[in.a], h[in.a] = uint64(binary.LittleEndian.Uint32(mem[ea:ea+4:ea+4])), 0
		case opV128Load64Zero:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc-1, TrapMemoryOutOfBounds)
			}
			r[in.a], h[in.a] = binary.LittleEndian.Uint64(mem[ea:ea+8:ea+8]), 0
		case opV128Load8Lane, opV128Load16Lane, opV128Load32Lane, opV128Load64Lane:
			if pc < 2 {
				return simdBad(fc, pc-1)
			}
			ea := uint64(uint32(r[in.b&0xffffff])) + uint64(code[pc-2].a)
			lane := in.b >> 24
			lo, hi := r[in.c], h[in.c]
			switch in.op {
			case opV128Load8Lane:
				if ea >= uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				x := to8(lo, hi)
				x[lane&15] = mem[ea]
				lo, hi = x.pack()
			case opV128Load16Lane:
				if ea+2 > uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				x := to16(lo, hi)
				x[lane&7] = binary.LittleEndian.Uint16(mem[ea : ea+2 : ea+2])
				lo, hi = x.pack()
			case opV128Load32Lane:
				if ea+4 > uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				x := to32(lo, hi)
				x[lane&3] = binary.LittleEndian.Uint32(mem[ea : ea+4 : ea+4])
				lo, hi = x.pack()
			default:
				if ea+8 > uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				v := binary.LittleEndian.Uint64(mem[ea : ea+8 : ea+8])
				if lane&1 == 0 {
					lo = v
				} else {
					hi = v
				}
			}
			r[in.a], h[in.a] = lo, hi
		case opV128Store8Lane, opV128Store16Lane, opV128Store32Lane, opV128Store64Lane:
			ea := uint64(uint32(r[in.b&0xffffff])) + uint64(in.c)
			lane := in.b >> 24
			lo, hi := r[in.a], h[in.a]
			switch in.op {
			case opV128Store8Lane:
				if ea >= uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				x := to8(lo, hi)
				mem[ea] = x[lane&15]
			case opV128Store16Lane:
				if ea+2 > uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				x := to16(lo, hi)
				binary.LittleEndian.PutUint16(mem[ea:ea+2:ea+2], x[lane&7])
			case opV128Store32Lane:
				if ea+4 > uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				x := to32(lo, hi)
				binary.LittleEndian.PutUint32(mem[ea:ea+4:ea+4], x[lane&3])
			default:
				if ea+8 > uint64(len(mem)) {
					return fc.trap(pc-1, TrapMemoryOutOfBounds)
				}
				v := lo
				if lane&1 != 0 {
					v = hi
				}
				binary.LittleEndian.PutUint64(mem[ea:ea+8:ea+8], v)
			}

		// ---- constants, shuffles, lanes ----
		case opV128Const:
			p := fc.brTable[in.b : in.b+4 : in.b+4]
			r[in.a], h[in.a] = uint64(p[0])|uint64(p[1])<<32, uint64(p[2])|uint64(p[3])<<32
		case opI8x16Shuffle:
			if pc >= len(code) {
				return simdBad(fc, pc-1)
			}
			r[in.a], h[in.a] = shuffle(&code[pc], r[in.b], h[in.b], r[in.c], h[in.c])
			pc++ // the lane indices
		case opShuf32:
			r[in.a], h[in.a] = shuf32(r[in.b], h[in.b], r[in.c], h[in.c], in.d)
		case opShuf64:
			r[in.a], h[in.a] = shuf64(r[in.b], h[in.b], r[in.c], h[in.c], in.d)
		case opShufAlign:
			r[in.a], h[in.a] = shufAlign(r[in.b], h[in.b], r[in.c], h[in.c], in.d)
		case opShufSplat8:
			r[in.a], h[in.a] = shufSplat8(r[in.b], h[in.b], r[in.c], h[in.c], in.d)
		case opI8x16Swizzle:
			src := [2]uint64{r[in.b], h[in.b]}
			r[in.a], h[in.a] = swizzleHalf(&src, r[in.c]), swizzleHalf(&src, h[in.c])
		case opI8x16RelaxedSwizzle:
			src := [2]uint64{r[in.b], h[in.b]}
			r[in.a], h[in.a] = pshufbHalf(&src, r[in.c]), pshufbHalf(&src, h[in.c])
		case opI8x16Splat:
			v := uint64(uint8(r[in.b])) * 0x0101010101010101
			r[in.a], h[in.a] = v, v
		case opI16x8Splat:
			v := uint64(uint16(r[in.b])) * 0x0001000100010001
			r[in.a], h[in.a] = v, v
		case opI32x4Splat, opF32x4Splat:
			v := uint64(uint32(r[in.b])) * 0x0000000100000001
			r[in.a], h[in.a] = v, v
		case opI64x2Splat, opF64x2Splat:
			v := r[in.b]
			r[in.a], h[in.a] = v, v
		case opI8x16ExtractLaneS:
			r[in.a] = uint64(uint32(int32(int8(laneBits(r[in.b], h[in.b], in.c&15, 8)))))
		case opI8x16ExtractLaneU:
			r[in.a] = uint64(uint8(laneBits(r[in.b], h[in.b], in.c&15, 8)))
		case opI16x8ExtractLaneS:
			r[in.a] = uint64(uint32(int32(int16(laneBits(r[in.b], h[in.b], in.c&7, 16)))))
		case opI16x8ExtractLaneU:
			r[in.a] = uint64(uint16(laneBits(r[in.b], h[in.b], in.c&7, 16)))
		case opI32x4ExtractLane, opF32x4ExtractLane:
			r[in.a] = uint64(uint32(laneBits(r[in.b], h[in.b], in.c&3, 32)))
		case opI64x2ExtractLane, opF64x2ExtractLane:
			v := r[in.b]
			if in.c&1 != 0 {
				v = h[in.b]
			}
			r[in.a] = v
		case opI8x16ReplaceLane:
			r[in.a], h[in.a] = replaceLane(r[in.b], h[in.b], (in.c>>24)&15, 8, r[in.c&0xffffff])
		case opI16x8ReplaceLane:
			r[in.a], h[in.a] = replaceLane(r[in.b], h[in.b], (in.c>>24)&7, 16, r[in.c&0xffffff])
		case opI32x4ReplaceLane, opF32x4ReplaceLane:
			r[in.a], h[in.a] = replaceLane(r[in.b], h[in.b], (in.c>>24)&3, 32, r[in.c&0xffffff])
		case opI64x2ReplaceLane, opF64x2ReplaceLane:
			lo, hi := r[in.b], h[in.b]
			v := r[in.c&0xffffff]
			if (in.c>>24)&1 == 0 {
				lo = v
			} else {
				hi = v
			}
			r[in.a], h[in.a] = lo, hi

		// ---- bitwise ----
		case opV128Not:
			r[in.a], h[in.a] = ^r[in.b], ^h[in.b]
		case opV128And:
			r[in.a], h[in.a] = r[in.b]&r[in.c], h[in.b]&h[in.c]
		case opV128Andnot:
			r[in.a], h[in.a] = r[in.b]&^r[in.c], h[in.b]&^h[in.c]
		case opV128Or:
			r[in.a], h[in.a] = r[in.b]|r[in.c], h[in.b]|h[in.c]
		case opV128Xor:
			r[in.a], h[in.a] = r[in.b]^r[in.c], h[in.b]^h[in.c]
		case opV128Bitselect, opI8x16RelaxedLaneselect, opI16x8RelaxedLaneselect, opI32x4RelaxedLaneselect, opI64x2RelaxedLaneselect:
			s1, s2, s3 := simdTernarySlots(in)
			m0, m1 := r[s3], h[s3]
			if in.op != opV128Bitselect {
				m0, m1 = blendMask(in.op, m0), blendMask(in.op, m1)
			}
			r[in.a], h[in.a] = r[s1]&m0|r[s2]&^m0, h[s1]&m1|h[s2]&^m1
		case opV128AnyTrue:
			r[in.a] = b2u(r[in.b]|h[in.b] != 0)

		// ---- tests ----
		case opI8x16AllTrue:
			lo, hi := r[in.b], h[in.b]
			const ones = 0x0101010101010101
			r[in.a] = b2u((lo-ones)&^lo&hi8 == 0 && (hi-ones)&^hi&hi8 == 0)
		case opI16x8AllTrue:
			lo, hi := r[in.b], h[in.b]
			const ones = 0x0001000100010001
			r[in.a] = b2u((lo-ones)&^lo&hi16 == 0 && (hi-ones)&^hi&hi16 == 0)
		case opI32x4AllTrue:
			lo, hi := r[in.b], h[in.b]
			r[in.a] = b2u(uint32(lo) != 0 && lo>>32 != 0 && uint32(hi) != 0 && hi>>32 != 0)
		case opI64x2AllTrue:
			r[in.a] = b2u(r[in.b] != 0 && h[in.b] != 0)
		case opI8x16Bitmask:
			const magic = 0x0002040810204081
			lo, hi := r[in.b]&hi8, h[in.b]&hi8
			r[in.a] = (lo*magic)>>56 | ((hi*magic)>>56)<<8
		case opI16x8Bitmask:
			x := to16(r[in.b], h[in.b])
			var m uint64
			for i, v := range x {
				m |= uint64(v>>15) << i
			}
			r[in.a] = m
		case opI32x4Bitmask:
			lo, hi := r[in.b], h[in.b]
			r[in.a] = lo>>31&1 | lo>>63<<1 | hi>>31&1<<2 | hi>>63<<3
		case opI64x2Bitmask:
			r[in.a] = r[in.b]>>63 | h[in.b]>>63<<1

		// ---- integer compares ----
		case opI8x16Eq:
			r[in.a], h[in.a] = laneEq(r[in.b], r[in.c], hi8, 8), laneEq(h[in.b], h[in.c], hi8, 8)
		case opI8x16Ne:
			r[in.a], h[in.a] = ^laneEq(r[in.b], r[in.c], hi8, 8), ^laneEq(h[in.b], h[in.c], hi8, 8)
		case opI16x8Eq:
			r[in.a], h[in.a] = laneEq(r[in.b], r[in.c], hi16, 16), laneEq(h[in.b], h[in.c], hi16, 16)
		case opI16x8Ne:
			r[in.a], h[in.a] = ^laneEq(r[in.b], r[in.c], hi16, 16), ^laneEq(h[in.b], h[in.c], hi16, 16)
		case opI32x4Eq:
			r[in.a], h[in.a] = laneEq(r[in.b], r[in.c], hi32, 32), laneEq(h[in.b], h[in.c], hi32, 32)
		case opI32x4Ne:
			r[in.a], h[in.a] = ^laneEq(r[in.b], r[in.c], hi32, 32), ^laneEq(h[in.b], h[in.c], hi32, 32)
		case opI64x2Eq:
			r[in.a], h[in.a] = mask64(r[in.b] == r[in.c]), mask64(h[in.b] == h[in.c])
		case opI64x2Ne:
			r[in.a], h[in.a] = mask64(r[in.b] != r[in.c]), mask64(h[in.b] != h[in.c])
		case opI64x2LtS:
			r[in.a], h[in.a] = mask64(int64(r[in.b]) < int64(r[in.c])), mask64(int64(h[in.b]) < int64(h[in.c]))
		case opI64x2GtS:
			r[in.a], h[in.a] = mask64(int64(r[in.b]) > int64(r[in.c])), mask64(int64(h[in.b]) > int64(h[in.c]))
		case opI64x2LeS:
			r[in.a], h[in.a] = mask64(int64(r[in.b]) <= int64(r[in.c])), mask64(int64(h[in.b]) <= int64(h[in.c]))
		case opI64x2GeS:
			r[in.a], h[in.a] = mask64(int64(r[in.b]) >= int64(r[in.c])), mask64(int64(h[in.b]) >= int64(h[in.c]))

		// ---- float compares ----
		case opF64x2Eq:
			r[in.a], h[in.a] = mask64(f64(r[in.b]) == f64(r[in.c])), mask64(f64(h[in.b]) == f64(h[in.c]))
		case opF64x2Ne:
			r[in.a], h[in.a] = mask64(f64(r[in.b]) != f64(r[in.c])), mask64(f64(h[in.b]) != f64(h[in.c]))
		case opF64x2Lt:
			r[in.a], h[in.a] = mask64(f64(r[in.b]) < f64(r[in.c])), mask64(f64(h[in.b]) < f64(h[in.c]))
		case opF64x2Gt:
			r[in.a], h[in.a] = mask64(f64(r[in.b]) > f64(r[in.c])), mask64(f64(h[in.b]) > f64(h[in.c]))
		case opF64x2Le:
			r[in.a], h[in.a] = mask64(f64(r[in.b]) <= f64(r[in.c])), mask64(f64(h[in.b]) <= f64(h[in.c]))
		case opF64x2Ge:
			r[in.a], h[in.a] = mask64(f64(r[in.b]) >= f64(r[in.c])), mask64(f64(h[in.b]) >= f64(h[in.c]))

		// ---- i8x16 arithmetic ----
		case opI8x16Neg:
			r[in.a], h[in.a] = laneSub(0, r[in.b], hi8), laneSub(0, h[in.b], hi8)
		case opI8x16Popcnt:
			r[in.a], h[in.a] = popcnt8(r[in.b]), popcnt8(h[in.b])
		case opI8x16NarrowI16x8S, opI8x16NarrowI16x8U:
			x, y := to16(r[in.b], h[in.b]), to16(r[in.c], h[in.c])
			var z lanes8
			if in.op == opI8x16NarrowI16x8S {
				for i := 0; i < 8; i++ {
					z[i], z[i+8] = sat8s(int32(int16(x[i]))), sat8s(int32(int16(y[i])))
				}
			} else {
				for i := 0; i < 8; i++ {
					z[i], z[i+8] = sat8u(int32(int16(x[i]))), sat8u(int32(int16(y[i])))
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI8x16Shl, opI8x16ShrS, opI8x16ShrU:
			lo, hi := simdShift(in.op-opI8x16Shl, r[in.b], h[in.b], uint32(r[in.c]))
			r[in.a], h[in.a] = lo, hi
		case opI8x16Add:
			r[in.a], h[in.a] = laneAdd(r[in.b], r[in.c], hi8), laneAdd(h[in.b], h[in.c], hi8)
		case opI8x16Sub:
			r[in.a], h[in.a] = laneSub(r[in.b], r[in.c], hi8), laneSub(h[in.b], h[in.c], hi8)
		// ---- i16x8 arithmetic ----
		case opI16x8ExtaddPairwiseI8x16S, opI16x8ExtaddPairwiseI8x16U:
			x := to8(r[in.b], h[in.b])
			var z lanes16
			if in.op == opI16x8ExtaddPairwiseI8x16S {
				for i := range z {
					z[i] = uint16(int16(int8(x[2*i])) + int16(int8(x[2*i+1])))
				}
			} else {
				for i := range z {
					z[i] = uint16(x[2*i]) + uint16(x[2*i+1])
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI16x8Neg:
			r[in.a], h[in.a] = laneSub(0, r[in.b], hi16), laneSub(0, h[in.b], hi16)
		case opI16x8Q15mulrSatS, opI16x8RelaxedQ15mulrS:
			x, y := to16(r[in.b], h[in.b]), to16(r[in.c], h[in.c])
			sat := in.op == opI16x8Q15mulrSatS
			for i := range x {
				p := (int32(int16(x[i]))*int32(int16(y[i])) + 0x4000) >> 15
				if sat {
					x[i] = sat16s(p)
				} else {
					x[i] = uint16(p) // pmulhrsw: 0x8000 for -32768 * -32768
				}
			}
			r[in.a], h[in.a] = x.pack()
		case opI16x8NarrowI32x4S, opI16x8NarrowI32x4U:
			x, y := to32(r[in.b], h[in.b]), to32(r[in.c], h[in.c])
			var z lanes16
			if in.op == opI16x8NarrowI32x4S {
				for i := 0; i < 4; i++ {
					z[i], z[i+4] = sat16s(int32(x[i])), sat16s(int32(y[i]))
				}
			} else {
				for i := 0; i < 4; i++ {
					z[i], z[i+4] = sat16u(int32(x[i])), sat16u(int32(y[i]))
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI16x8ExtendLowI8x16S, opI16x8ExtendHighI8x16S, opI16x8ExtendLowI8x16U, opI16x8ExtendHighI8x16U:
			v := r[in.b]
			if in.op == opI16x8ExtendHighI8x16S || in.op == opI16x8ExtendHighI8x16U {
				v = h[in.b]
			}
			var z lanes16
			if in.op <= opI16x8ExtendHighI8x16S {
				for i := range z {
					z[i] = uint16(int8(v >> (8 * i)))
				}
			} else {
				for i := range z {
					z[i] = uint16(uint8(v >> (8 * i)))
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI16x8Shl, opI16x8ShrS, opI16x8ShrU:
			lo, hi := simdShift(3+in.op-opI16x8Shl, r[in.b], h[in.b], uint32(r[in.c]))
			r[in.a], h[in.a] = lo, hi
		case opI16x8Add:
			r[in.a], h[in.a] = laneAdd(r[in.b], r[in.c], hi16), laneAdd(h[in.b], h[in.c], hi16)
		case opI16x8Sub:
			r[in.a], h[in.a] = laneSub(r[in.b], r[in.c], hi16), laneSub(h[in.b], h[in.c], hi16)
		case opI16x8ExtmulLowI8x16S, opI16x8ExtmulHighI8x16S, opI16x8ExtmulLowI8x16U, opI16x8ExtmulHighI8x16U:
			x, y := r[in.b], r[in.c]
			if in.op == opI16x8ExtmulHighI8x16S || in.op == opI16x8ExtmulHighI8x16U {
				x, y = h[in.b], h[in.c]
			}
			var z lanes16
			if in.op <= opI16x8ExtmulHighI8x16S {
				for i := range z {
					z[i] = uint16(int16(int8(x>>(8*i))) * int16(int8(y>>(8*i))))
				}
			} else {
				for i := range z {
					z[i] = uint16(uint8(x>>(8*i))) * uint16(uint8(y>>(8*i)))
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI16x8RelaxedDotI8x16I7x16S:
			x, y := to8(r[in.b], h[in.b]), to8(r[in.c], h[in.c])
			var z lanes16
			for i := range z {
				z[i] = sat16s(int32(int8(x[2*i]))*int32(y[2*i]) + int32(int8(x[2*i+1]))*int32(y[2*i+1]))
			}
			r[in.a], h[in.a] = z.pack()

		// ---- i32x4 arithmetic ----
		case opI32x4ExtaddPairwiseI16x8S, opI32x4ExtaddPairwiseI16x8U:
			x := to16(r[in.b], h[in.b])
			var z lanes32
			if in.op == opI32x4ExtaddPairwiseI16x8S {
				for i := range z {
					z[i] = uint32(int32(int16(x[2*i])) + int32(int16(x[2*i+1])))
				}
			} else {
				for i := range z {
					z[i] = uint32(x[2*i]) + uint32(x[2*i+1])
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI32x4Neg:
			r[in.a], h[in.a] = laneSub(0, r[in.b], hi32), laneSub(0, h[in.b], hi32)
		case opI32x4ExtendLowI16x8S, opI32x4ExtendHighI16x8S, opI32x4ExtendLowI16x8U, opI32x4ExtendHighI16x8U:
			v := r[in.b]
			if in.op == opI32x4ExtendHighI16x8S || in.op == opI32x4ExtendHighI16x8U {
				v = h[in.b]
			}
			var z lanes32
			if in.op <= opI32x4ExtendHighI16x8S {
				for i := range z {
					z[i] = uint32(int16(v >> (16 * i)))
				}
			} else {
				for i := range z {
					z[i] = uint32(uint16(v >> (16 * i)))
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI32x4Shl, opI32x4ShrS, opI32x4ShrU:
			lo, hi := simdShift(6+in.op-opI32x4Shl, r[in.b], h[in.b], uint32(r[in.c]))
			r[in.a], h[in.a] = lo, hi
		case opI32x4Add:
			r[in.a], h[in.a] = laneAdd(r[in.b], r[in.c], hi32), laneAdd(h[in.b], h[in.c], hi32)
		case opI32x4Sub:
			r[in.a], h[in.a] = laneSub(r[in.b], r[in.c], hi32), laneSub(h[in.b], h[in.c], hi32)
		case opI32x4DotI16x8S:
			r[in.a], h[in.a] = dotI16H(r[in.b], r[in.c]), dotI16H(h[in.b], h[in.c])
		case opI32x4ExtmulLowI16x8S, opI32x4ExtmulHighI16x8S, opI32x4ExtmulLowI16x8U, opI32x4ExtmulHighI16x8U:
			x, y := r[in.b], r[in.c]
			if in.op == opI32x4ExtmulHighI16x8S || in.op == opI32x4ExtmulHighI16x8U {
				x, y = h[in.b], h[in.c]
			}
			var z lanes32
			if in.op <= opI32x4ExtmulHighI16x8S {
				for i := range z {
					z[i] = uint32(int32(int16(x>>(16*i))) * int32(int16(y>>(16*i))))
				}
			} else {
				for i := range z {
					z[i] = uint32(uint16(x>>(16*i))) * uint32(uint16(y>>(16*i)))
				}
			}
			r[in.a], h[in.a] = z.pack()
		case opI32x4RelaxedDotI8x16I7x16AddS:
			s1, s2, s3 := simdTernarySlots(in)
			x, y, c := to8(r[s1], h[s1]), to8(r[s2], h[s2]), to32(r[s3], h[s3])
			for i := range c {
				var sum int32
				for j := 0; j < 2; j++ {
					k := 4*i + 2*j
					sum += int32(int16(sat16s(int32(int8(x[k]))*int32(y[k]) + int32(int8(x[k+1]))*int32(y[k+1]))))
				}
				c[i] += uint32(sum)
			}
			r[in.a], h[in.a] = c.pack()

		// ---- i64x2 arithmetic ----
		case opI64x2Abs:
			lo, hi := r[in.b], h[in.b]
			if int64(lo) < 0 {
				lo = -lo
			}
			if int64(hi) < 0 {
				hi = -hi
			}
			r[in.a], h[in.a] = lo, hi
		case opI64x2Neg:
			r[in.a], h[in.a] = -r[in.b], -h[in.b]
		case opI64x2ExtendLowI32x4S:
			v := r[in.b]
			r[in.a], h[in.a] = uint64(int32(v)), uint64(int32(v>>32))
		case opI64x2ExtendHighI32x4S:
			v := h[in.b]
			r[in.a], h[in.a] = uint64(int32(v)), uint64(int32(v>>32))
		case opI64x2ExtendLowI32x4U:
			v := r[in.b]
			r[in.a], h[in.a] = uint64(uint32(v)), v>>32
		case opI64x2ExtendHighI32x4U:
			v := h[in.b]
			r[in.a], h[in.a] = uint64(uint32(v)), v>>32
		case opI64x2Shl, opI64x2ShrS, opI64x2ShrU:
			lo, hi := simdShift(9+in.op-opI64x2Shl, r[in.b], h[in.b], uint32(r[in.c]))
			r[in.a], h[in.a] = lo, hi
		case opI64x2Add:
			r[in.a], h[in.a] = r[in.b]+r[in.c], h[in.b]+h[in.c]
		case opI64x2Sub:
			r[in.a], h[in.a] = r[in.b]-r[in.c], h[in.b]-h[in.c]
		case opI64x2Mul:
			r[in.a], h[in.a] = r[in.b]*r[in.c], h[in.b]*h[in.c]
		case opI64x2ExtmulLowI32x4S:
			x, y := r[in.b], r[in.c]
			r[in.a], h[in.a] = uint64(int64(int32(x))*int64(int32(y))), uint64(int64(int32(x>>32))*int64(int32(y>>32)))
		case opI64x2ExtmulHighI32x4S:
			x, y := h[in.b], h[in.c]
			r[in.a], h[in.a] = uint64(int64(int32(x))*int64(int32(y))), uint64(int64(int32(x>>32))*int64(int32(y>>32)))
		case opI64x2ExtmulLowI32x4U:
			x, y := r[in.b], r[in.c]
			r[in.a], h[in.a] = uint64(uint32(x))*uint64(uint32(y)), (x>>32)*(y>>32)
		case opI64x2ExtmulHighI32x4U:
			x, y := h[in.b], h[in.c]
			r[in.a], h[in.a] = uint64(uint32(x))*uint64(uint32(y)), (x>>32)*(y>>32)

		case opSIMDShiftImm, opSIMDShiftImm + 1, opSIMDShiftImm + 2, opSIMDShiftImm + 3,
			opSIMDShiftImm + 4, opSIMDShiftImm + 5, opSIMDShiftImm + 6, opSIMDShiftImm + 7,
			opSIMDShiftImm + 8, opSIMDShiftImm + 9, opSIMDShiftImm + 10, opSIMDShiftImm + 11:
			lo, hi := simdShift(in.op-opSIMDShiftImm, r[in.b], h[in.b], in.c)
			r[in.a], h[in.a] = lo, hi

		// ---- f32x4 ----
		case opF32x4Abs:
			const m = 0x7fffffff7fffffff
			r[in.a], h[in.a] = r[in.b]&m, h[in.b]&m
		case opF32x4Neg:
			const m = 0x8000000080000000
			r[in.a], h[in.a] = r[in.b]^m, h[in.b]^m
		case opF32x4RelaxedMadd, opF32x4RelaxedNmadd:
			s1, s2, s3 := simdTernarySlots(in)
			x, y, c := to32(r[s1], h[s1]), to32(r[s2], h[s2]), to32(r[s3], h[s3])
			neg := in.op == opF32x4RelaxedNmadd
			for i := range x {
				a := f32(x[i])
				if neg {
					a = -a
				}
				x[i] = f32b(fma32(a, f32(y[i]), f32(c[i])))
			}
			r[in.a], h[in.a] = x.pack()

		// ---- f64x2 ----
		case opF64x2Abs:
			const m = 0x7fffffffffffffff
			r[in.a], h[in.a] = r[in.b]&m, h[in.b]&m
		case opF64x2Neg:
			const m = 0x8000000000000000
			r[in.a], h[in.a] = r[in.b]^m, h[in.b]^m
		case opF64x2Sqrt:
			r[in.a], h[in.a] = f64b(math.Sqrt(f64(r[in.b]))), f64b(math.Sqrt(f64(h[in.b])))
		case opF64x2Ceil:
			r[in.a], h[in.a] = f64b(quiet64(math.Ceil(f64(r[in.b])))), f64b(quiet64(math.Ceil(f64(h[in.b]))))
		case opF64x2Floor:
			r[in.a], h[in.a] = f64b(quiet64(math.Floor(f64(r[in.b])))), f64b(quiet64(math.Floor(f64(h[in.b]))))
		case opF64x2Trunc:
			r[in.a], h[in.a] = f64b(quiet64(math.Trunc(f64(r[in.b])))), f64b(quiet64(math.Trunc(f64(h[in.b]))))
		case opF64x2Nearest:
			r[in.a], h[in.a] = f64b(quiet64(math.RoundToEven(f64(r[in.b])))), f64b(quiet64(math.RoundToEven(f64(h[in.b]))))
		case opF64x2Add:
			r[in.a], h[in.a] = fixF64(f64b(f64(r[in.b])+f64(r[in.c])), r[in.b], r[in.c]), fixF64(f64b(f64(h[in.b])+f64(h[in.c])), h[in.b], h[in.c])
		case opF64x2Sub:
			r[in.a], h[in.a] = fixF64(f64b(f64(r[in.b])-f64(r[in.c])), r[in.b], r[in.c]), fixF64(f64b(f64(h[in.b])-f64(h[in.c])), h[in.b], h[in.c])
		case opF64x2Mul:
			r[in.a], h[in.a] = fixF64(f64b(f64(r[in.b])*f64(r[in.c])), r[in.b], r[in.c]), fixF64(f64b(f64(h[in.b])*f64(h[in.c])), h[in.b], h[in.c])
		case opF64x2Div:
			r[in.a], h[in.a] = fixF64(f64b(f64(r[in.b])/f64(r[in.c])), r[in.b], r[in.c]), fixF64(f64b(f64(h[in.b])/f64(h[in.c])), h[in.b], h[in.c])
		case opF64x2Min:
			r[in.a], h[in.a] = f64b(fmin64(f64(r[in.b]), f64(r[in.c]))), f64b(fmin64(f64(h[in.b]), f64(h[in.c])))
		case opF64x2Max:
			r[in.a], h[in.a] = f64b(fmax64(f64(r[in.b]), f64(r[in.c]))), f64b(fmax64(f64(h[in.b]), f64(h[in.c])))
		case opF64x2Pmin:
			r[in.a], h[in.a] = pmin64(r[in.b], r[in.c]), pmin64(h[in.b], h[in.c])
		case opF64x2Pmax:
			r[in.a], h[in.a] = pmax64(r[in.b], r[in.c]), pmax64(h[in.b], h[in.c])
		case opF64x2RelaxedMin:
			r[in.a], h[in.a] = relaxedMin64(r[in.b], r[in.c]), relaxedMin64(h[in.b], h[in.c])
		case opF64x2RelaxedMax:
			r[in.a], h[in.a] = relaxedMax64(r[in.b], r[in.c]), relaxedMax64(h[in.b], h[in.c])
		case opF64x2RelaxedMadd, opF64x2RelaxedNmadd:
			s1, s2, s3 := simdTernarySlots(in)
			a0, a1 := f64(r[s1]), f64(h[s1])
			if in.op == opF64x2RelaxedNmadd {
				a0, a1 = -a0, -a1
			}
			r[in.a], h[in.a] = f64b(math.FMA(a0, f64(r[s2]), f64(r[s3]))), f64b(math.FMA(a1, f64(h[s2]), f64(h[s3])))

		// ---- conversions ----
		case opI32x4TruncSatF64x2SZero:
			r[in.a], h[in.a] = uint64(uint32(satI32(f64(r[in.b]))))|uint64(uint32(satI32(f64(h[in.b]))))<<32, 0
		case opI32x4TruncSatF64x2UZero, opI32x4RelaxedTruncF64x2UZero:
			r[in.a], h[in.a] = uint64(satU32(f64(r[in.b])))|uint64(satU32(f64(h[in.b])))<<32, 0
		case opI32x4RelaxedTruncF64x2SZero:
			r[in.a], h[in.a] = uint64(cvtt32(f64(r[in.b])))|uint64(cvtt32(f64(h[in.b])))<<32, 0
		case opF64x2ConvertLowI32x4S:
			v := r[in.b]
			r[in.a], h[in.a] = f64b(float64(int32(v))), f64b(float64(int32(v>>32)))
		case opF64x2ConvertLowI32x4U:
			v := r[in.b]
			r[in.a], h[in.a] = f64b(float64(uint32(v))), f64b(float64(uint32(v>>32)))
		case opF32x4DemoteF64x2Zero:
			lo := uint64(f32b(float32(f64(r[in.b])))) | uint64(f32b(float32(f64(h[in.b]))))<<32
			r[in.a], h[in.a] = lo, 0
		case opF64x2PromoteLowF32x4:
			v := r[in.b]
			r[in.a], h[in.a] = f64b(float64(f32(uint32(v)))), f64b(float64(f32(uint32(v>>32))))

		case opI8x16AddSatS:
			r[in.a], h[in.a] = laneAddSatS(r[in.b], r[in.c], hi8, 8), laneAddSatS(h[in.b], h[in.c], hi8, 8)
		case opI8x16AddSatU:
			r[in.a], h[in.a] = laneAddSatU(r[in.b], r[in.c], hi8, 8), laneAddSatU(h[in.b], h[in.c], hi8, 8)
		case opI8x16SubSatS:
			r[in.a], h[in.a] = laneSubSatS(r[in.b], r[in.c], hi8, 8), laneSubSatS(h[in.b], h[in.c], hi8, 8)
		case opI8x16SubSatU:
			r[in.a], h[in.a] = laneSubSatU(r[in.b], r[in.c], hi8, 8), laneSubSatU(h[in.b], h[in.c], hi8, 8)
		case opI8x16AvgrU:
			r[in.a], h[in.a] = laneAvgrU(r[in.b], r[in.c], hi8), laneAvgrU(h[in.b], h[in.c], hi8)
		case opI16x8AddSatS:
			r[in.a], h[in.a] = laneAddSatS(r[in.b], r[in.c], hi16, 16), laneAddSatS(h[in.b], h[in.c], hi16, 16)
		case opI16x8AddSatU:
			r[in.a], h[in.a] = laneAddSatU(r[in.b], r[in.c], hi16, 16), laneAddSatU(h[in.b], h[in.c], hi16, 16)
		case opI16x8SubSatS:
			r[in.a], h[in.a] = laneSubSatS(r[in.b], r[in.c], hi16, 16), laneSubSatS(h[in.b], h[in.c], hi16, 16)
		case opI16x8SubSatU:
			r[in.a], h[in.a] = laneSubSatU(r[in.b], r[in.c], hi16, 16), laneSubSatU(h[in.b], h[in.c], hi16, 16)
		case opI16x8AvgrU:
			r[in.a], h[in.a] = laneAvgrU(r[in.b], r[in.c], hi16), laneAvgrU(h[in.b], h[in.c], hi16)
		// ---- lane-wise operations (simd_lanewise.go) ----
		case opI8x16LtS:
			r[in.a], h[in.a] = i8x16LtS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16LtU:
			r[in.a], h[in.a] = i8x16LtU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16GtS:
			r[in.a], h[in.a] = i8x16GtS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16GtU:
			r[in.a], h[in.a] = i8x16GtU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16LeS:
			r[in.a], h[in.a] = i8x16LeS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16LeU:
			r[in.a], h[in.a] = i8x16LeU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16GeS:
			r[in.a], h[in.a] = i8x16GeS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16GeU:
			r[in.a], h[in.a] = i8x16GeU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16MinS:
			r[in.a], h[in.a] = i8x16MinS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16MinU:
			r[in.a], h[in.a] = i8x16MinU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16MaxS:
			r[in.a], h[in.a] = i8x16MaxS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI8x16MaxU:
			r[in.a], h[in.a] = i8x16MaxU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8LtS:
			r[in.a], h[in.a] = i16x8LtS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8LtU:
			r[in.a], h[in.a] = i16x8LtU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8GtS:
			r[in.a], h[in.a] = i16x8GtS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8GtU:
			r[in.a], h[in.a] = i16x8GtU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8LeS:
			r[in.a], h[in.a] = i16x8LeS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8LeU:
			r[in.a], h[in.a] = i16x8LeU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8GeS:
			r[in.a], h[in.a] = i16x8GeS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8GeU:
			r[in.a], h[in.a] = i16x8GeU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8MinS:
			r[in.a], h[in.a] = i16x8MinS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8MinU:
			r[in.a], h[in.a] = i16x8MinU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8MaxS:
			r[in.a], h[in.a] = i16x8MaxS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8MaxU:
			r[in.a], h[in.a] = i16x8MaxU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI16x8Mul:
			r[in.a], h[in.a] = i16x8Mul(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4LtS:
			r[in.a], h[in.a] = i32x4LtS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4LtU:
			r[in.a], h[in.a] = i32x4LtU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4GtS:
			r[in.a], h[in.a] = i32x4GtS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4GtU:
			r[in.a], h[in.a] = i32x4GtU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4LeS:
			r[in.a], h[in.a] = i32x4LeS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4LeU:
			r[in.a], h[in.a] = i32x4LeU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4GeS:
			r[in.a], h[in.a] = i32x4GeS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4GeU:
			r[in.a], h[in.a] = i32x4GeU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4Mul:
			r[in.a], h[in.a] = i32x4Mul(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4MinS:
			r[in.a], h[in.a] = i32x4MinS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4MinU:
			r[in.a], h[in.a] = i32x4MinU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4MaxS:
			r[in.a], h[in.a] = i32x4MaxS(r[in.b], h[in.b], r[in.c], h[in.c])
		case opI32x4MaxU:
			r[in.a], h[in.a] = i32x4MaxU(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Eq:
			r[in.a], h[in.a] = f32x4Eq(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Ne:
			r[in.a], h[in.a] = f32x4Ne(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Lt:
			r[in.a], h[in.a] = f32x4Lt(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Gt:
			r[in.a], h[in.a] = f32x4Gt(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Le:
			r[in.a], h[in.a] = f32x4Le(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Ge:
			r[in.a], h[in.a] = f32x4Ge(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Add:
			r[in.a], h[in.a] = f32x4Add(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Sub:
			r[in.a], h[in.a] = f32x4Sub(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Mul:
			r[in.a], h[in.a] = f32x4Mul(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Div:
			r[in.a], h[in.a] = f32x4Div(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Min:
			r[in.a], h[in.a] = f32x4Min(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Max:
			r[in.a], h[in.a] = f32x4Max(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Pmin:
			r[in.a], h[in.a] = f32x4Pmin(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Pmax:
			r[in.a], h[in.a] = f32x4Pmax(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4RelaxedMin:
			r[in.a], h[in.a] = f32x4RelaxedMin(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4RelaxedMax:
			r[in.a], h[in.a] = f32x4RelaxedMax(r[in.b], h[in.b], r[in.c], h[in.c])
		case opF32x4Sqrt:
			r[in.a], h[in.a] = f32x4Sqrt(r[in.b], h[in.b])
		case opF32x4Ceil:
			r[in.a], h[in.a] = f32x4Ceil(r[in.b], h[in.b])
		case opF32x4Floor:
			r[in.a], h[in.a] = f32x4Floor(r[in.b], h[in.b])
		case opF32x4Trunc:
			r[in.a], h[in.a] = f32x4Trunc(r[in.b], h[in.b])
		case opF32x4Nearest:
			r[in.a], h[in.a] = f32x4Nearest(r[in.b], h[in.b])
		case opI32x4TruncSatF32x4S:
			r[in.a], h[in.a] = i32x4TruncSatF32x4S(r[in.b], h[in.b])
		case opI32x4TruncSatF32x4U:
			r[in.a], h[in.a] = i32x4TruncSatF32x4U(r[in.b], h[in.b])
		case opI32x4RelaxedTruncF32x4S:
			r[in.a], h[in.a] = i32x4RelaxedTruncF32x4S(r[in.b], h[in.b])
		case opI32x4RelaxedTruncF32x4U:
			r[in.a], h[in.a] = i32x4RelaxedTruncF32x4U(r[in.b], h[in.b])
		case opF32x4ConvertI32x4S:
			r[in.a], h[in.a] = f32x4ConvertI32x4S(r[in.b], h[in.b])
		case opF32x4ConvertI32x4U:
			r[in.a], h[in.a] = f32x4ConvertI32x4U(r[in.b], h[in.b])
		case opI8x16Abs:
			r[in.a], h[in.a] = i8x16Abs(r[in.b], h[in.b])
		case opI16x8Abs:
			r[in.a], h[in.a] = i16x8Abs(r[in.b], h[in.b])
		case opI32x4Abs:
			r[in.a], h[in.a] = i32x4Abs(r[in.b], h[in.b])
		default:
			return simdBad(fc, pc-1)
		}
	}
	return pc
}

func simdBad(fc *fastCtx, pc int) int {
	fc.err = &ErrInternal{Panic: "wasm: bad SIMD opcode"}
	return pc
}

// simdShift shifts the lanes of a v128 by n (taken modulo the lane width);
// k is simdShiftIndex of the instruction: shape (i8, i16, i32, i64) * 3 +
// kind (shl, shr_s, shr_u).
func simdShift(k uint16, lo, hi uint64, n uint32) (uint64, uint64) {
	switch k {
	case 0: // i8x16.shl
		s := n & 7
		m := uint64(0xff<<s&0xff) * 0x0101010101010101
		return lo << s & m, hi << s & m
	case 1: // i8x16.shr_s
		s := n & 7
		x := to8(lo, hi)
		for i, v := range x {
			x[i] = uint8(int8(v) >> s)
		}
		return x.pack()
	case 2: // i8x16.shr_u
		s := n & 7
		m := uint64(0xff>>s) * 0x0101010101010101
		return lo >> s & m, hi >> s & m
	case 3: // i16x8.shl
		s := n & 15
		m := uint64(0xffff<<s&0xffff) * 0x0001000100010001
		return lo << s & m, hi << s & m
	case 4: // i16x8.shr_s
		s := n & 15
		x := to16(lo, hi)
		for i, v := range x {
			x[i] = uint16(int16(v) >> s)
		}
		return x.pack()
	case 5: // i16x8.shr_u
		s := n & 15
		m := uint64(0xffff>>s) * 0x0001000100010001
		return lo >> s & m, hi >> s & m
	case 6: // i32x4.shl
		s := n & 31
		m := uint64(0xffffffff<<s&0xffffffff) * 0x0000000100000001
		return lo << s & m, hi << s & m
	case 7: // i32x4.shr_s
		s := n & 31
		return uint64(uint32(int32(lo)>>s)) | uint64(uint32(int32(lo>>32)>>s))<<32,
			uint64(uint32(int32(hi)>>s)) | uint64(uint32(int32(hi>>32)>>s))<<32
	case 8: // i32x4.shr_u
		s := n & 31
		m := uint64(0xffffffff>>s) * 0x0000000100000001
		return lo >> s & m, hi >> s & m
	case 9: // i64x2.shl
		s := n & 63
		return lo << s, hi << s
	case 10: // i64x2.shr_s
		s := n & 63
		return uint64(int64(lo) >> s), uint64(int64(hi) >> s)
	default: // i64x2.shr_u
		s := n & 63
		return lo >> s, hi >> s
	}
}

// popcnt8 counts the set bits of each byte.
func popcnt8(x uint64) uint64 {
	x -= (x >> 1) & 0x5555555555555555
	x = x&0x3333333333333333 + (x>>2)&0x3333333333333333
	return (x + x>>4) & 0x0f0f0f0f0f0f0f0f
}

// cvtt32 is cvttps2dq/cvttpd2dq: truncation, INT32_MIN for NaN and
// out-of-range values.
func cvtt32(d float64) uint32 {
	if d > -2147483649.0 && d < 2147483648.0 {
		return uint32(int32(d))
	}
	return 0x80000000
}

// relaxedMin64 and relaxedMax64 are minpd/maxpd on one lane (bits).
func relaxedMin64(x, y uint64) uint64 {
	if f64(x) < f64(y) {
		return x
	}
	return y
}

func relaxedMax64(x, y uint64) uint64 {
	if f64(x) > f64(y) {
		return x
	}
	return y
}
