package wasm

import (
	"encoding/binary"
	"fmt"
)

// Translation of the 0xfd-prefixed (SIMD and relaxed SIMD) instructions.
//
// IR encoding (op = opSIMDBase + sub-opcode unless noted; a v128 slot i
// holds its low half in r[i] and its high half in h[i]):
//   - loads: a = dest, b = address slot, c = offset.
//   - v128.store: a = value, b = address slot, c = offset.
//   - load lane: preceded by opSIMDExt{a: offset}; a = dest,
//     b = address slot | lane<<24, c = vector slot.
//   - store lane: a = vector, b = address slot | lane<<24, c = offset.
//   - v128.const: a = dest, b = index of 4 words (low word first) in the
//     aux pool (fc.brTable). Splats of constants become v128.const.
//   - i8x16.shuffle: a = dest, b, c = sources, followed by an opSIMDExt
//     holding the 16 lane indices, 5 bits each (lanes 0-5 in a, 6-11 in
//     b, 12-15 in c), which the shuffle skips. Most shuffles are
//     classified into specialised forms instead (fuse.go).
//   - extract lane: a = dest, b = vector, c = lane.
//   - replace lane: a = dest, b = vector, c = scalar slot | lane<<24.
//   - unary / tests (v128 -> i32) / splat: a = dest, b = source.
//   - binary and shifts: a = dest, b, c = sources; a shift by a constant
//     amount is opSIMDShiftImm+simdShiftIndex(sub) with c = the amount.
//   - ternary (bitselect, relaxed madd/nmadd/laneselect/dot_add): a = dest,
//     the three source slots (s1, s2, s3; frame slots are < 1<<20) packed as
//     b = s1 | (s3&0xfff)<<20, c = s2 | (s3>>12)<<20.
// In every form a is a pure destination: the interpreter reads all sources
// before writing it, so a may alias any source.

const (
	shBinary = iota + 1
	shUnary
	shTest // v128 -> i32
	shShift
	shTernary
	shLoad
	shStore
	shLoadLane
	shStoreLane
	shConst
	shShuffle
	shSplat
	shExtract
	shReplace
)

// simdShiftIndex maps the shift sub-opcodes (0x6b-0x6d, 0x8b-0x8d,
// 0xab-0xad, 0xcb-0xcd) to 0..11.
func simdShiftIndex(sub uint32) uint16 {
	return uint16((sub>>5-3)*3 + sub&0x1f - 0x0b)
}

// simdSlotMax bounds the slots packed with other fields. A larger slot
// only occurs in functions whose frame is rejected as too large anyway.
const simdSlotMax = 1 << 20

func simdCheckSlot(s uint32) uint32 {
	if s >= simdSlotMax {
		panic(errTooComplex)
	}
	return s
}

// simdExtractType is the result type of an extract_lane sub-opcode.
func simdExtractType(sub uint32) ValType {
	switch sub {
	case 0x1d:
		return I64
	case 0x1f:
		return F32
	case 0x21:
		return F64
	}
	return I32
}

// simdLaneCount is the number of lanes addressed by a lane immediate.
func simdLaneCount(sub uint32) byte {
	switch sub {
	case 0x15, 0x16, 0x17, 0x54, 0x58:
		return 16
	case 0x18, 0x19, 0x1a, 0x55, 0x59:
		return 8
	case 0x1b, 0x1c, 0x1f, 0x20, 0x56, 0x5a:
		return 4
	}
	return 2
}

// prefixFD translates the 0xfd-prefixed (SIMD) instructions.
func (t *translator) prefixFD() {
	sub := t.u32()
	if sub >= uint32(len(simdShape)) || simdShape[sub] == 0 {
		panic(fmt.Errorf("wasm: unsupported opcode 0xfd %d", sub))
	}
	op := opSIMDBase + uint16(sub)
	switch simdShape[sub] {
	case shLoad:
		mi, off64 := t.memarg()
		if t.dead() {
			return
		}
		a, ai := t.pop()
		s := t.slotOf(a, ai)
		off := t.memSel(mi, off64)
		d := t.pushTemp(V128)
		t.emitDest(op, d, s, off)
	case shStore:
		mi, off64 := t.memarg()
		if t.dead() {
			return
		}
		v, vi := t.pop()
		a, ai := t.pop()
		vs := t.slotOf(v, vi)
		as := t.slotOf(a, ai)
		t.usesV128 = true
		off := t.memSel(mi, off64)
		t.emit(op, vs, as, off)
	case shLoadLane, shStoreLane:
		mi, off64 := t.memarg()
		lane := t.byte1()
		if lane >= simdLaneCount(sub) {
			panic(errBadBody)
		}
		if t.dead() {
			return
		}
		v, vi := t.pop()
		a, ai := t.pop()
		vs := t.slotOf(v, vi)
		as := simdCheckSlot(t.slotOf(a, ai)) | uint32(lane)<<24
		t.usesV128 = true
		off := t.memSel(mi, off64)
		if simdShape[sub] == shStoreLane {
			t.emit(op, vs, as, off)
			return
		}
		d := t.pushTemp(V128)
		t.emit(opSIMDExt, off, 0, 0)
		t.emitDest(op, d, as, vs)
	case shConst:
		if t.pc+16 > len(t.body) {
			panic(errBadBody)
		}
		b := t.body[t.pc : t.pc+16]
		t.pc += 16
		if t.dead() {
			return
		}
		t.v128Const(binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:]))
	case shShuffle:
		if t.pc+16 > len(t.body) {
			panic(errBadBody)
		}
		lanes := t.body[t.pc : t.pc+16]
		t.pc += 16
		var w [3]uint32
		for i, l := range lanes {
			if l >= 32 {
				panic(errBadBody)
			}
			w[i/6] |= uint32(l) << (5 * (i % 6))
		}
		if t.dead() {
			return
		}
		y, yi := t.pop()
		x, xi := t.pop()
		sx := t.slotOf(x, xi)
		sy := t.slotOf(y, yi)
		d := t.pushTemp(V128)
		var cop, cd uint16
		if !t.m.plainIR {
			cop, cd = classifyShuffle(lanes)
		}
		switch cop {
		case 0:
			t.emit(op, d, sx, sy)
			t.emit(opSIMDExt, w[0], w[1], w[2])
		case opMovV128:
			src := sx
			if cd == 1 {
				src = sy
			}
			t.emitMove(d, opnd{kind: kTemp, t: V128, slot: src})
		default:
			t.emitDest(cop, d, sx, sy)
			t.code[len(t.code)-1].d = cd
		}
	case shSplat:
		if t.dead() {
			return
		}
		x, xi := t.pop()
		if x.kind == kConst {
			v := x.k
			switch sub {
			case 0x0f: // i8x16
				v = uint64(uint8(v)) * 0x0101010101010101
			case 0x10: // i16x8
				v = uint64(uint16(v)) * 0x0001000100010001
			case 0x11, 0x13: // i32x4, f32x4
				v = uint64(uint32(v)) * 0x0000000100000001
			}
			t.v128Const(v, v)
			return
		}
		s := t.slotOf(x, xi)
		d := t.pushTemp(V128)
		t.emitDest(op, d, s, 0)
	case shExtract:
		lane := t.byte1()
		if lane >= simdLaneCount(sub) {
			panic(errBadBody)
		}
		if t.dead() {
			return
		}
		v, vi := t.pop()
		s := t.slotOf(v, vi)
		d := t.pushTemp(simdExtractType(sub))
		t.emitDest(op, d, s, uint32(lane))
	case shReplace:
		lane := t.byte1()
		if lane >= simdLaneCount(sub) {
			panic(errBadBody)
		}
		if t.dead() {
			return
		}
		x, xi := t.pop()
		v, vi := t.pop()
		xs := simdCheckSlot(t.slotOf(x, xi)) | uint32(lane)<<24
		vs := t.slotOf(v, vi)
		d := t.pushTemp(V128)
		t.emitDest(op, d, vs, xs)
	case shUnary, shTest:
		if t.dead() {
			return
		}
		x, xi := t.pop()
		s := t.slotOf(x, xi)
		vt := V128
		if simdShape[sub] == shTest {
			vt = I32
		}
		d := t.pushTemp(vt)
		t.emitDest(op, d, s, 0)
	case shShift:
		if t.dead() {
			return
		}
		y, yi := t.pop()
		x, xi := t.pop()
		if y.kind == kConst {
			sx := t.slotOf(x, xi)
			d := t.pushTemp(V128)
			t.emitDest(opSIMDShiftImm+simdShiftIndex(sub), d, sx, uint32(y.k))
			return
		}
		sx := t.slotOf(x, xi)
		sy := t.slotOf(y, yi)
		d := t.pushTemp(V128)
		t.emitDest(op, d, sx, sy)
	case shBinary:
		if t.dead() {
			return
		}
		y, yi := t.pop()
		x, xi := t.pop()
		sx := t.slotOf(x, xi)
		sy := t.slotOf(y, yi)
		d := t.pushTemp(V128)
		t.emitDest(op, d, sx, sy)
	case shTernary:
		if t.dead() {
			return
		}
		z, zi := t.pop()
		y, yi := t.pop()
		x, xi := t.pop()
		s1 := simdCheckSlot(t.slotOf(x, xi))
		s2 := simdCheckSlot(t.slotOf(y, yi))
		s3 := simdCheckSlot(t.slotOf(z, zi))
		d := t.pushTemp(V128)
		t.emitDest(op, d, s1|(s3&0xfff)<<20, s2|(s3>>12)<<20)
	default:
		panic(errBadBody)
	}
}

// v128Const pushes a v128 constant (materialized into a temp).
func (t *translator) v128Const(lo, hi uint64) {
	idx := len(t.brTable)
	if uint64(idx) > 1<<31 {
		panic(errTooComplex)
	}
	t.brTable = append(t.brTable, uint32(lo), uint32(lo>>32), uint32(hi), uint32(hi>>32))
	d := t.pushTemp(V128)
	t.emitDest(opV128Const, d, uint32(idx), 0)
}

// simdTernarySlots unpacks the source slots of a ternary instruction.
func simdTernarySlots(in *instr) (s1, s2, s3 uint32) {
	return in.b & (simdSlotMax - 1), in.c & (simdSlotMax - 1), in.b>>20 | (in.c>>20)<<12
}
