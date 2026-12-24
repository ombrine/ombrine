package wasm

// Superinstructions and specialised forms. The translator fuses short,
// common instruction sequences into one IR instruction when the value
// passed between them is a temporary consumed only by the second
// instruction (the same condition as the local.set forwarding in
// translate.go): the first instruction is the last one emitted (t.fwd),
// so no branch target lies between them and nothing else reads its
// result. Module.plainIR turns all of this off (the reference path of the
// differential tests).
//
// Scalar superinstructions (frame slots are < 1<<20, so a slot operand
// has room for a shift amount in its top byte):
//   - opLoad*Idx / opStore*Idx: the address is r[b&0xffffff] +
//     r[d]<<(b>>24) (i32 arithmetic, wrapping), plus the offset c: an
//     i32.add, or i32.add of an i32.shl by a constant, feeding the access.
//     Loads: a = dest. Stores: a = value. d is a slot < 1<<16.
//   - opLoad*AI / opStore*AI: the address is r[b] + c (i32, wrapping)
//     plus the offset d (< 1<<16): an i32.add of a constant feeding the
//     access.
//   - opI32AddShl: r[a] = r[b] + r[c&0xffffff]<<(c>>24) (i32).
//   - opI32Field: r[a] = (r[b&0xffffff]>>(b>>24) & c) << d (i32): a
//     shift right by a constant, an and with a constant and a shift left
//     by a constant (any of the shifts may be 0); an i32.wrap_i64 feeding
//     it is absorbed too (i32 operations read the low 32 bits only).
//   - opI64ShrUAnd: r[a] = r[b&0xffffff]>>(b>>24) & c (c sign-extended).
//   - opLoad32Xor, opLoad64Xor, opLoad32Add: r[a] = load(r[b] + c) op r[d].
//   - opI32Add3, opI32Xor3: r[a] = r[b] op r[c] op r[d].
//   - opI32MulImmAdd: r[a] = r[b]*c + r[d].
//   - opI32TabAddr: r[a] = (r[b&0xffffff]>>(b>>24&31) & d) << (b>>29) + c
//     (an opI32Field with a small mask and left shift, plus a constant:
//     the address of a table entry); opLoad32Tab and opLoad8UTab load
//     from that address (memarg offset 0). AES T-tables, S-boxes, CRC and
//     Huffman tables compile to this.
//   - opSelectTo: r[a] = r[c] != 0 ? r[d] : r[b] (i32 condition): select
//     with a destination of its own (opSelect overwrites its first
//     operand's slot), so the result can go straight to a local.
//   - opMov2: r[a] = r[b]; r[d] = r[c]: two consecutive moves with no
//     label between (the rotation of locals in hash rounds).
//   - opI32IncBrNe, opI32IncBrNeImm, opI32IncBrLtS: r[a] += int16(d),
//     then the branch opBrI32Ne / opBrI32NeImm / opBrI32LtS on r[a] and
//     b (target c): the step and test of a counted loop.
//   - opI32XorRotl, opI32XorShrU: r[a] = r[d] ^ (r[b] rotl/shr_u c)
//     (the sigma functions of hashes: SHA-2, BLAKE, ChaCha).
//   - opI32AddImmShrU, opI32AddImmShrS: r[a] = (r[b] + c) >> d, and
//     opI32AddShrS: r[a] = (r[b] + r[c]) >> d (signed): the rounding
//     descale of codecs (IDCT, filters).
//   - opI32Add2Imm: r[a] = r[b] + r[d] + c.
//
// SIMD specialised forms (classified i8x16.shuffle; a = dest, b and c the
// two sources):
//   - opShuf32: every result 32-bit lane i comes from lane d>>(3i)&7 of
//     the 8 lanes of b:c.
//   - opShuf64: result 64-bit lane i from lane d>>(2i)&3 of b:c.
//   - opShufAlign: bytes d..d+15 of b:c (d = 1..15).
//   - opShufSplat8: every byte is byte d (0..31) of b:c.
// The generic i8x16.shuffle is followed by an opSIMDExt holding its lane
// indices, which the shuffle consumes (it is never dispatched).

const (
	opLoad32Idx = opCount + iota
	opLoad64Idx
	opLoad8S32Idx
	opLoad8S64Idx
	opLoad8UIdx
	opLoad16S32Idx
	opLoad16S64Idx
	opLoad16UIdx
	opLoad32S64Idx
	opStore8Idx
	opStore16Idx
	opStore32Idx
	opStore64Idx
	opLoad32AI
	opLoad64AI
	opLoad8S32AI
	opLoad8S64AI
	opLoad8UAI
	opLoad16S32AI
	opLoad16S64AI
	opLoad16UAI
	opLoad32S64AI
	opStore8AI
	opStore16AI
	opStore32AI
	opStore64AI
	opI32AddShl
	opI32Field
	opI64ShrUAnd
	opLoad32Xor
	opLoad64Xor
	opLoad32Add
	opI32Add3
	opI32Xor3
	opI32MulImmAdd
	opI32TabAddr
	opLoad32Tab
	opLoad8UTab
	opSelectTo
	opMov2
	opI32IncBrNe
	opI32IncBrNeImm
	opI32IncBrLtS
	opI32XorRotl
	opI32XorShrU
	opI32AddImmShrU
	opI32AddImmShrS
	opI32AddShrS
	opI32Add2Imm
	opFuseEnd
)

const (
	opShuf32 = opSIMDEnd + iota
	opShuf64
	opShufAlign
	opShufSplat8
	opSIMDFuseEnd
)

// slotLow masks the slot of an operand that carries a shift amount in its
// top byte.
const slotLow = 1<<24 - 1

var fuseOpNames = [...]string{
	"Load32Idx", "Load64Idx", "Load8S32Idx", "Load8S64Idx", "Load8UIdx", "Load16S32Idx", "Load16S64Idx", "Load16UIdx", "Load32S64Idx",
	"Store8Idx", "Store16Idx", "Store32Idx", "Store64Idx",
	"Load32AI", "Load64AI", "Load8S32AI", "Load8S64AI", "Load8UAI", "Load16S32AI", "Load16S64AI", "Load16UAI", "Load32S64AI",
	"Store8AI", "Store16AI", "Store32AI", "Store64AI",
	"I32AddShl", "I32Field", "I64ShrUAnd", "Load32Xor", "Load64Xor", "Load32Add",
	"I32Add3", "I32Xor3", "I32MulImmAdd", "I32TabAddr", "Load32Tab", "Load8UTab",
	"SelectTo",
	"Mov2",
	"I32IncBrNe",
	"I32IncBrNeImm",
	"I32IncBrLtS",
	"I32XorRotl",
	"I32XorShrU",
	"I32AddImmShrU",
	"I32AddImmShrS",
	"I32AddShrS",
	"I32Add2Imm",
}

var simdFuseOpNames = [...]string{"shuf32", "shuf64", "shuf_align", "shuf_splat8"}

// opName returns the name of IR opcode op (for disassembly and tests).
func opName(op uint16) string {
	switch {
	case int(op) < len(opNames) && opNames[op] != "":
		return opNames[op]
	case op >= opCount && op < opFuseEnd:
		return fuseOpNames[op-opCount]
	case op >= opSIMDEnd && op < opSIMDFuseEnd:
		return simdFuseOpNames[op-opSIMDEnd]
	case op >= opSIMDBase && int(op-opSIMDBase) < len(simdOpNames) && simdOpNames[op-opSIMDBase] != "":
		return simdOpNames[op-opSIMDBase]
	case op == opSIMDExt:
		return "simd.ext"
	case op >= opSIMDShiftImm && op < opSIMDEnd:
		return "simd.shift_imm"
	}
	return "?"
}

// ---- translation ----

// lastProducer returns the last emitted instruction if it is a pure-
// destination instruction that wrote temporary operand o (so a consumer of
// o may absorb it), or nil.
func (t *translator) lastProducer(o opnd) *instr {
	if t.m.plainIR || o.kind != kTemp || t.fwd < 0 || t.fwd != len(t.code)-1 {
		return nil
	}
	p := &t.code[t.fwd]
	if p.a != o.slot {
		return nil
	}
	return p
}

// afterMemSel reports whether the last instruction is an access that
// opMemSel executes (it must stay a plain access).
func (t *translator) afterMemSel() bool {
	n := len(t.code)
	return n >= 2 && t.code[n-2].op == opMemSel
}

// plainMem0 reports whether an access to memory mi takes the plain path
// (memory 0, 32-bit addresses: no opMemSel), which superinstructions need.
func (t *translator) plainMem0(mi uint32) bool {
	return mi == 0 && !t.memType(0).Is64
}

// fuseLoad emits a load of kind lop (opLoad32..opLoad32S64) from address
// operand a (already popped) with offset off, absorbing an address
// computation emitted just before. It reports false (emitting nothing)
// when no fusion applies.
func (t *translator) fuseLoad(lop uint16, vt ValType, a opnd, mi uint32, off uint64) bool {
	if !t.plainMem0(mi) {
		return false
	}
	p := t.lastProducer(a)
	if p == nil {
		return false
	}
	k := lop - opLoad32
	var in instr
	switch p.op {
	case opI32Add:
		x, y := p.b, p.c
		if y >= 1<<16 {
			x, y = y, x
		}
		if y >= 1<<16 {
			return false
		}
		in = instr{op: opLoad32Idx + k, b: x, c: uint32(off), d: uint16(y)}
	case opI32AddShl:
		y := p.c & slotLow
		if y >= 1<<16 {
			return false
		}
		in = instr{op: opLoad32Idx + k, b: p.b | (p.c>>24)<<24, c: uint32(off), d: uint16(y)}
	case opI32AddImm:
		if off >= 1<<16 {
			return false
		}
		in = instr{op: opLoad32AI + k, b: p.b, c: p.c, d: uint16(off)}
	case opI32TabAddr:
		if off != 0 || lop != opLoad32 && lop != opLoad8U {
			return false
		}
		op := uint16(opLoad32Tab)
		if lop == opLoad8U {
			op = opLoad8UTab
		}
		in = instr{op: op, b: p.b, c: p.c, d: p.d}
	default:
		return false
	}
	t.code = t.code[:len(t.code)-1]
	d := t.pushTemp(vt)
	in.a = d
	t.emitDest(in.op, in.a, in.b, in.c)
	t.code[len(t.code)-1].d = in.d
	return true
}

// fuseStore is fuseLoad for stores: v is the value operand, a the address
// (both popped; v was pushed after a). Only an address computed by the
// last instruction fuses, so v must not have needed code (a local, or a
// constant materialized here).
func (t *translator) fuseStore(sop uint16, v opnd, vi int, a opnd, mi uint32, off uint64) bool {
	if !t.plainMem0(mi) || v.kind == kTemp {
		return false
	}
	p := t.lastProducer(a)
	if p == nil {
		return false
	}
	k := sop - opStore8
	var in instr
	var srcs [2]uint32
	switch p.op {
	case opI32Add:
		x, y := p.b, p.c
		if y >= 1<<16 {
			x, y = y, x
		}
		if y >= 1<<16 {
			return false
		}
		in = instr{op: opStore8Idx + k, b: x, c: uint32(off), d: uint16(y)}
		srcs = [2]uint32{x, y}
	case opI32AddShl:
		y := p.c & slotLow
		if y >= 1<<16 {
			return false
		}
		in = instr{op: opStore8Idx + k, b: p.b | (p.c>>24)<<24, c: uint32(off), d: uint16(y)}
		srcs = [2]uint32{p.b, y}
	case opI32AddImm:
		if off >= 1<<16 {
			return false
		}
		in = instr{op: opStore8AI + k, b: p.b, c: p.c, d: uint16(off)}
		srcs = [2]uint32{p.b, p.b}
	default:
		return false
	}
	if v.kind == kConst {
		// The constant goes to v's home slot, which must not be a source
		// of the absorbed address computation (it runs before the store
		// now reads them).
		h := t.home(vi)
		if srcs[0] == h || srcs[1] == h {
			return false
		}
		t.code = t.code[:len(t.code)-1]
		t.emitMove(h, v)
		in.a = h
	} else {
		t.code = t.code[:len(t.code)-1]
		in.a = v.slot
	}
	t.emit(in.op, in.a, in.b, in.c)
	t.code[len(t.code)-1].d = in.d
	return true
}

// fuseNumeric handles a binary numeric instruction ni whose operands x
// (stack index xi) and y (yi) are popped, absorbing the instruction that
// computed one of them. It reports false (emitting nothing) when no fusion
// applies.
func (t *translator) fuseNumeric(ni *numInfo, x opnd, xi int, y opnd, yi int) bool {
	if t.m.plainIR {
		return false
	}
	// The operand computed by the last instruction (p), and the other one.
	p, other := t.lastProducer(y), x
	if p == nil {
		p, other = t.lastProducer(x), y
	}
	if p == nil || other.kind == kTemp && other.slot == p.a {
		return false
	}
	switch ni.op {
	case opI32Add:
		if other.kind == kConst {
			if p.op == opI32Add && p.c < 1<<16 {
				// (x + y) + constant
				t.replaceLast(opI32Add2Imm, ni.out, p.b, uint32(other.k), uint16(p.c))
				return true
			}
			// (field) + constant: a table address.
			if p.op != opI32Field || p.c >= 1<<16 || p.d > 7 {
				return false
			}
			src, k1 := p.b&slotLow, p.b>>24&31
			if src >= 1<<20 {
				return false
			}
			mask, k2 := p.c, uint32(p.d)
			t.replaceLast(opI32TabAddr, ni.out, src|k1<<24|k2<<29, uint32(other.k), uint16(mask))
			return true
		}
		switch p.op {
		case opI32ShlImm: // x + (y << k)
			t.replaceLast(opI32AddShl, ni.out, other.slot, p.b|(p.c&31)<<24, 0)
			return true
		case opI32Add, opI32MulImm, opLoad32:
			if other.slot >= 1<<16 {
				return false
			}
			switch p.op {
			case opI32Add:
				t.replaceLast(opI32Add3, ni.out, p.b, p.c, uint16(other.slot))
			case opI32MulImm:
				t.replaceLast(opI32MulImmAdd, ni.out, p.b, p.c, uint16(other.slot))
			default:
				if t.afterMemSel() {
					return false
				}
				t.replaceLast(opLoad32Add, ni.out, p.b, p.c, uint16(other.slot))
			}
			return true
		}
	case opI32Xor, opI64Xor:
		if other.kind == kConst || other.slot >= 1<<16 {
			return false
		}
		switch {
		case p.op == opLoad32 && ni.op == opI32Xor && !t.afterMemSel():
			t.replaceLast(opLoad32Xor, ni.out, p.b, p.c, uint16(other.slot))
		case p.op == opLoad64 && ni.op == opI64Xor && !t.afterMemSel():
			t.replaceLast(opLoad64Xor, ni.out, p.b, p.c, uint16(other.slot))
		case p.op == opI32Xor && ni.op == opI32Xor:
			t.replaceLast(opI32Xor3, ni.out, p.b, p.c, uint16(other.slot))
		case p.op == opI32RotlImm && ni.op == opI32Xor:
			t.replaceLast(opI32XorRotl, ni.out, p.b, p.c&31, uint16(other.slot))
		case p.op == opI32ShrUImm && ni.op == opI32Xor:
			t.replaceLast(opI32XorShrU, ni.out, p.b, p.c&31, uint16(other.slot))
		default:
			return false
		}
		return true
	case opI32And:
		// (x >> k) & m, or wrap(x) & m.
		if y.kind != kConst || p != t.lastProducer(x) {
			return false
		}
		switch p.op {
		case opI32ShrUImm:
			t.replaceLast(opI32Field, ni.out, p.b|(p.c&31)<<24, uint32(y.k), 0)
		case opI32WrapI64:
			t.replaceLast(opI32Field, ni.out, p.b, uint32(y.k), 0)
		default:
			return false
		}
		return true
	case opI32Shl:
		// field << k, or (x & m) << k.
		if y.kind != kConst || p != t.lastProducer(x) {
			return false
		}
		switch {
		case p.op == opI32Field && p.d == 0:
			t.replaceLast(opI32Field, ni.out, p.b, p.c, uint16(y.k&31))
		case p.op == opI32AndImm:
			t.replaceLast(opI32Field, ni.out, p.b, p.c, uint16(y.k&31))
		default:
			return false
		}
		return true
	case opI32ShrU, opI32ShrS:
		// (x + k) >> s, (x + y) >> s
		if y.kind != kConst || p != t.lastProducer(x) {
			return false
		}
		k := uint16(y.k & 31)
		switch {
		case p.op == opI32AddImm && ni.op == opI32ShrU:
			t.replaceLast(opI32AddImmShrU, ni.out, p.b, p.c, k)
		case p.op == opI32AddImm:
			t.replaceLast(opI32AddImmShrS, ni.out, p.b, p.c, k)
		case p.op == opI32Add && ni.op == opI32ShrS:
			t.replaceLast(opI32AddShrS, ni.out, p.b, p.c, k)
		default:
			return false
		}
		return true
	case opI64And:
		if y.kind != kConst || !fitsImm(I64, y.k) || p != t.lastProducer(x) || p.op != opI64ShrUImm {
			return false
		}
		t.replaceLast(opI64ShrUAnd, ni.out, p.b|(p.c&63)<<24, uint32(y.k), 0)
		return true
	}
	return false
}

// fuseSelect emits a numeric select whose first operand is on top of the
// stack (the second and the condition, in slots s2 and cs, are popped).
func (t *translator) fuseSelect(cs, s2 uint32) bool {
	if t.m.plainIR {
		return false
	}
	i1 := len(t.stack) - 1
	v1 := t.stack[i1]
	if v1.t.IsRef() || v1.t == V128 || v1.kind == kConst {
		return false
	}
	if v1.slot >= 1<<16 {
		return false
	}
	t.stack = t.stack[:i1]
	d := t.pushTemp(v1.t)
	t.emitDest(opSelectTo, d, s2, cs)
	t.code[len(t.code)-1].d = uint16(v1.slot)
	return true
}

// replaceLast replaces the last instruction (the producer absorbed by a
// fusion, whose operands the caller has read) by op writing a new temp of
// type vt.
func (t *translator) replaceLast(op uint16, vt ValType, b, c uint32, d uint16) {
	t.code = t.code[:len(t.code)-1]
	a := t.pushTemp(vt)
	t.emitDest(op, a, b, c)
	t.code[len(t.code)-1].d = d
}

// classifyShuffle maps the 16 lane indices of an i8x16.shuffle to a
// specialised op and its d operand. op == 0 means the generic shuffle;
// op == opMovV128 means a copy of operand d (0: first, 1: second).
func classifyShuffle(l []byte) (op uint16, d uint16) {
	ident0, ident1, splat, align := true, true, true, true
	for i, v := range l {
		ident0 = ident0 && int(v) == i
		ident1 = ident1 && int(v) == 16+i
		splat = splat && v == l[0]
		align = align && int(v) == int(l[0])+i
	}
	switch {
	case ident0:
		return opMovV128, 0
	case ident1:
		return opMovV128, 1
	case splat:
		return opShufSplat8, uint16(l[0])
	case align && l[0] > 0 && l[0] < 16:
		return opShufAlign, uint16(l[0])
	}
	var sel uint16
	for i := 0; i < 4; i++ {
		k := l[4*i]
		if k&3 != 0 || l[4*i+1] != k+1 || l[4*i+2] != k+2 || l[4*i+3] != k+3 {
			return 0, 0
		}
		sel |= uint16(k>>2) << (3 * i)
	}
	l0, l1, l2, l3 := sel&7, sel>>3&7, sel>>6&7, sel>>9&7
	if l0&1 == 0 && l1 == l0+1 && l2&1 == 0 && l3 == l2+1 {
		return opShuf64, l0>>1 | (l2>>1)<<2
	}
	return opShuf32, sel
}

// ---- execution helpers ----

// shuf32 picks the 32-bit lanes selected by d (3 bits per result lane)
// from the 8 lanes of x:y.
func shuf32(x0, x1, y0, y1 uint64, d uint16) (uint64, uint64) {
	w := [4]uint64{x0, x1, y0, y1}
	l0 := w[d>>1&3] >> (d & 1 * 32)
	l1 := w[d>>4&3] >> (d >> 3 & 1 * 32)
	l2 := w[d>>7&3] >> (d >> 6 & 1 * 32)
	l3 := w[d>>10&3] >> (d >> 9 & 1 * 32)
	return uint64(uint32(l0)) | l1<<32, uint64(uint32(l2)) | l3<<32
}

// shuf64 picks the 64-bit lanes selected by d (2 bits per result lane).
func shuf64(x0, x1, y0, y1 uint64, d uint16) (uint64, uint64) {
	w := [4]uint64{x0, x1, y0, y1}
	return w[d&3], w[d>>2&3]
}

// shufAlign returns bytes s..s+15 of x:y (s < 16).
func shufAlign(x0, x1, y0, y1 uint64, s uint16) (uint64, uint64) {
	if s >= 8 {
		x0, x1, y0 = x1, y0, y1
		s -= 8
	}
	sh := uint(s) * 8
	return x0>>sh | x1<<(64-sh), x1>>sh | y0<<(64-sh)
}

// shufSplat8 broadcasts byte j (0..31) of x:y.
func shufSplat8(x0, x1, y0, y1 uint64, j uint16) (uint64, uint64) {
	w := [4]uint64{x0, x1, y0, y1}
	v := (w[j>>3&3] >> (j & 7 * 8) & 0xff) * 0x0101010101010101
	return v, v
}

// dotI16H is i32x4.dot_i16x8_s on one 64-bit half.
func dotI16H(x, y uint64) uint64 {
	p0 := int32(int16(x))*int32(int16(y)) + int32(int16(x>>16))*int32(int16(y>>16))
	p1 := int32(int16(x>>32))*int32(int16(y>>32)) + int32(int16(x>>48))*int32(int16(y>>48))
	return uint64(uint32(p0)) | uint64(uint32(p1))<<32
}

// Float arithmetic NaN results. The spec lets a NaN result carry any
// arithmetic NaN payload; we pick it deterministically, as x86 SSE does
// for "a op b": the first NaN operand, quieted, else the default NaN
// (sign set). Go may commute the operands of + and *, so without this the
// payload could differ between the code sites that run the same
// operation (fast's inline SIMD cases and simdRun) or between Go
// versions and architectures.

func fixF32(z, a, b uint32) uint32 {
	if z&0x7fffffff > 0x7f800000 {
		return nanF32(a, b)
	}
	return z
}

func nanF32(a, b uint32) uint32 {
	switch {
	case a&0x7fffffff > 0x7f800000:
		return a | 0x400000
	case b&0x7fffffff > 0x7f800000:
		return b | 0x400000
	}
	return 0xffc00000
}

func fixF64(z, a, b uint64) uint64 {
	if z&0x7fffffffffffffff > 0x7ff0000000000000 {
		return nanF64(a, b)
	}
	return z
}

func nanF64(a, b uint64) uint64 {
	switch {
	case a&0x7fffffffffffffff > 0x7ff0000000000000:
		return a | 0x8000000000000
	case b&0x7fffffffffffffff > 0x7ff0000000000000:
		return b | 0x8000000000000
	}
	return 0xfff8000000000000
}

// fuseIncBranch is called with a conditional branch just emitted last:
// a branch on a local that the instruction before it increments by a
// small constant becomes one increment-and-branch (counted loops). It
// returns the branch's index.
func (t *translator) fuseIncBranch() int {
	n := len(t.code) - 1
	if t.m.plainIR || n-1 < t.lastBind || n < 1 {
		return n
	}
	br, inc := t.code[n], &t.code[n-1]
	var op uint16
	switch br.op {
	case opBrI32Ne:
		op = opI32IncBrNe
	case opBrI32NeImm:
		op = opI32IncBrNeImm
	case opBrI32LtS:
		op = opI32IncBrLtS
	default:
		return n
	}
	k := int32(inc.c)
	if inc.op != opI32AddImm || inc.a != inc.b || inc.a != br.a || k != int32(int16(k)) || t.afterMemSelAt(n-1) {
		return n
	}
	if op != opI32IncBrNeImm && br.b == br.a {
		return n
	}
	*inc = instr{op: op, a: br.a, b: br.b, c: br.c, d: uint16(int16(k))}
	t.code = t.code[:n]
	return n - 1
}

// afterMemSelAt reports whether instruction i follows an opMemSel.
func (t *translator) afterMemSelAt(i int) bool {
	return i >= 1 && t.code[i-1].op == opMemSel
}
