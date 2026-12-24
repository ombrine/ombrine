package wasm

// Generator support for SIMD (and relaxed SIMD): v128 values, constants,
// lane-wise arithmetic, lane access, shuffles, loads and stores (lanes
// included). Self-contained like gen_test.go.
//
// NaNs: float lane operations that may produce a NaN are followed, with
// CanonNaN, by a lane-wise canonicalization (bitselect against a
// self-comparison), so results do not depend on the engine's NaN payloads.

import "encoding/binary"

// SIMD operator classes.
const (
	genVUn    = iota // v128 -> v128
	genVBin          // v128 v128 -> v128
	genVTer          // v128 v128 v128 -> v128
	genVTest         // v128 -> i32
	genVShift        // v128 i32 -> v128
)

type genSimdOp struct {
	code    uint32
	class   byte
	nan     byte // 0, or 4 / 2: may produce NaN in f32x4 / f64x2 lanes
	relaxed bool
}

var genSimdOps []genSimdOp
var genSimdByClass [5][]int

func init() {
	add := func(class byte, nan byte, relaxed bool, codes ...uint32) {
		for _, c := range codes {
			genSimdOps = append(genSimdOps, genSimdOp{c, class, nan, relaxed})
		}
	}
	rng := func(lo, hi uint32) []uint32 {
		var cs []uint32
		for c := lo; c <= hi; c++ {
			cs = append(cs, c)
		}
		return cs
	}
	add(genVBin, 0, false, 0x0e)                               // swizzle
	add(genVBin, 0, false, rng(0x23, 0x4c)...)                 // comparisons
	add(genVUn, 0, false, 0x4d)                                // not
	add(genVBin, 0, false, 0x4e, 0x4f, 0x50, 0x51)             // and andnot or xor
	add(genVTer, 0, false, 0x52)                               // bitselect
	add(genVTest, 0, false, 0x53)                              // any_true
	add(genVUn, 4, false, 0x5e)                                // f32x4.demote_f64x2_zero
	add(genVUn, 2, false, 0x5f)                                // f64x2.promote_low_f32x4
	add(genVUn, 0, false, 0x60, 0x61, 0x62)                    // i8x16 abs neg popcnt
	add(genVTest, 0, false, 0x63, 0x64)                        // all_true bitmask
	add(genVBin, 0, false, 0x65, 0x66)                         // narrow
	add(genVUn, 4, false, 0x67, 0x68, 0x69, 0x6a)              // f32x4 ceil floor trunc nearest
	add(genVShift, 0, false, 0x6b, 0x6c, 0x6d)                 // i8x16 shifts
	add(genVBin, 0, false, rng(0x6e, 0x73)...)                 // i8x16 add/sub (sat)
	add(genVUn, 2, false, 0x74, 0x75, 0x7a, 0x94)              // f64x2 ceil floor trunc nearest
	add(genVBin, 0, false, 0x76, 0x77, 0x78, 0x79, 0x7b)       // i8x16 min max avgr
	add(genVUn, 0, false, 0x7c, 0x7d, 0x7e, 0x7f, 0x80, 0x81)  // extadd_pairwise, i16x8 abs neg
	add(genVBin, 0, false, 0x82)                               // q15mulr_sat_s
	add(genVTest, 0, false, 0x83, 0x84)                        // i16x8 all_true bitmask
	add(genVBin, 0, false, 0x85, 0x86)                         // i16x8 narrow
	add(genVUn, 0, false, 0x87, 0x88, 0x89, 0x8a)              // i16x8 extend
	add(genVShift, 0, false, 0x8b, 0x8c, 0x8d)                 // i16x8 shifts
	add(genVBin, 0, false, rng(0x8e, 0x93)...)                 // i16x8 add/sub (sat)
	add(genVBin, 0, false, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9b) // i16x8 mul min max avgr
	add(genVBin, 0, false, 0x9c, 0x9d, 0x9e, 0x9f)             // i16x8 extmul
	add(genVUn, 0, false, 0xa0, 0xa1)                          // i32x4 abs neg
	add(genVTest, 0, false, 0xa3, 0xa4)                        // i32x4 all_true bitmask
	add(genVUn, 0, false, 0xa7, 0xa8, 0xa9, 0xaa)              // i32x4 extend
	add(genVShift, 0, false, 0xab, 0xac, 0xad)                 // i32x4 shifts
	add(genVBin, 0, false, 0xae, 0xb1, 0xb5)                   // i32x4 add sub mul
	add(genVBin, 0, false, 0xb6, 0xb7, 0xb8, 0xb9, 0xba)       // i32x4 min max dot
	add(genVBin, 0, false, 0xbc, 0xbd, 0xbe, 0xbf)             // i32x4 extmul
	add(genVUn, 0, false, 0xc0, 0xc1)                          // i64x2 abs neg
	add(genVTest, 0, false, 0xc3, 0xc4)                        // i64x2 all_true bitmask
	add(genVUn, 0, false, 0xc7, 0xc8, 0xc9, 0xca)              // i64x2 extend
	add(genVShift, 0, false, 0xcb, 0xcc, 0xcd)                 // i64x2 shifts
	add(genVBin, 0, false, 0xce, 0xd1, 0xd5)                   // i64x2 add sub mul
	add(genVBin, 0, false, rng(0xd6, 0xdf)...)                 // i64x2 comparisons, extmul
	add(genVUn, 0, false, 0xe0, 0xe1)                          // f32x4 abs neg
	add(genVUn, 4, false, 0xe3)                                // f32x4 sqrt
	add(genVBin, 4, false, rng(0xe4, 0xe9)...)                 // f32x4 add sub mul div min max
	add(genVBin, 0, false, 0xea, 0xeb)                         // f32x4 pmin pmax
	add(genVUn, 0, false, 0xec, 0xed)                          // f64x2 abs neg
	add(genVUn, 2, false, 0xef)                                // f64x2 sqrt
	add(genVBin, 2, false, rng(0xf0, 0xf5)...)                 // f64x2 add sub mul div min max
	add(genVBin, 0, false, 0xf6, 0xf7)                         // f64x2 pmin pmax
	add(genVUn, 0, false, rng(0xf8, 0xff)...)                  // conversions
	add(genVBin, 0, true, 0x100)                               // relaxed_swizzle
	add(genVUn, 0, true, 0x101, 0x102, 0x103, 0x104)           // relaxed_trunc
	add(genVTer, 4, true, 0x105, 0x106)                        // f32x4 relaxed_madd nmadd
	add(genVTer, 2, true, 0x107, 0x108)                        // f64x2 relaxed_madd nmadd
	add(genVTer, 0, true, 0x109, 0x10a, 0x10b, 0x10c)          // relaxed_laneselect
	add(genVBin, 4, true, 0x10d, 0x10e)                        // f32x4 relaxed_min max
	add(genVBin, 2, true, 0x10f, 0x110)                        // f64x2 relaxed_min max
	add(genVBin, 0, true, 0x111, 0x112)                        // relaxed q15mulr, dot
	add(genVTer, 0, true, 0x113)                               // relaxed dot add
	for i, op := range genSimdOps {
		genSimdByClass[op.class] = append(genSimdByClass[op.class], i)
	}
}

// genSimdLane is a lane access shape: extract_lane opcode (signed variant
// first for i8/i16), replace_lane opcode, scalar type, lane count.
type genSimdLane struct {
	extract []uint32
	replace uint32
	t       byte
	lanes   int
}

var genSimdLanes = []genSimdLane{
	{[]uint32{0x15, 0x16}, 0x17, genI32, 16},
	{[]uint32{0x18, 0x19}, 0x1a, genI32, 8},
	{[]uint32{0x1b}, 0x1c, genI32, 4},
	{[]uint32{0x1d}, 0x1e, genI64, 2},
	{[]uint32{0x1f}, 0x20, genF32, 4},
	{[]uint32{0x21}, 0x22, genF64, 2},
}

// genSimdSplat is the splat opcode of each lane shape (same order).
var genSimdSplat = []uint32{0x0f, 0x10, 0x11, 0x12, 0x13, 0x14}

// genV128Const returns 16 bytes of an interesting v128 constant.
func genV128Const(r genSrc) []byte {
	b := make([]byte, 16)
	switch r.intn(8) {
	case 0: // zero
	case 1: // all ones
		for i := range b {
			b[i] = 0xff
		}
	case 2: // i32 lanes
		for i := 0; i < 4; i++ {
			binary.LittleEndian.PutUint32(b[4*i:], genConstI32(r))
		}
	case 3:
		for i := 0; i < 2; i++ {
			binary.LittleEndian.PutUint64(b[8*i:], genConstI64(r))
		}
	case 4:
		for i := 0; i < 4; i++ {
			binary.LittleEndian.PutUint32(b[4*i:], genConstF32(r))
		}
	case 5:
		for i := 0; i < 2; i++ {
			binary.LittleEndian.PutUint64(b[8*i:], genConstF64(r))
		}
	case 6: // i8 / i16 edge values
		for i := range b {
			b[i] = []byte{0, 1, 0x7f, 0x80, 0xff, 0xfe, 0x81, 0x40}[r.intn(8)]
		}
	default:
		binary.LittleEndian.PutUint64(b, r.u64())
		binary.LittleEndian.PutUint64(b[8:], r.u64())
	}
	return b
}

func (f *genFn) simdOp(code uint32) {
	f.op(0xfd)
	f.u32(code)
}

func (f *genFn) simdLeaf() {
	ls := f.localsOf(genV128)
	gs := f.globalsOf(genV128, false)
	switch k := f.r.intn(10); {
	case k < 3 && len(ls) > 0:
		f.op(0x20)
		f.u32(ls[f.r.intn(len(ls))])
	case k < 4 && len(gs) > 0:
		f.op(0x23)
		f.u32(gs[f.r.intn(len(gs))])
	default:
		f.simdOp(0x0c)
		f.code = append(f.code, genV128Const(f.r)...)
	}
	f.push(genV128)
}

// canonV replaces NaN lanes (f32x4 when lanes == 4, f64x2 when 2) of the
// v128 on top of the stack by the canonical NaN.
func (f *genFn) canonV(lanes byte) {
	if !f.m.cfg.CanonNaN || lanes == 0 {
		return
	}
	tmp, ok := f.tmp[genV128]
	if !ok {
		tmp = f.hiddenLocal(genV128)
		f.tmp[genV128] = tmp
	}
	f.op(0x21)
	f.u32(tmp)
	f.op(0x20)
	f.u32(tmp)
	f.simdOp(0x0c)
	for i := 0; i < 16; i += 16 / int(lanes) {
		if lanes == 4 {
			f.code = binary.LittleEndian.AppendUint32(f.code, 0x7fc00000)
		} else {
			f.code = binary.LittleEndian.AppendUint64(f.code, 0x7ff8000000000000)
		}
	}
	f.op(0x20)
	f.u32(tmp)
	f.op(0x20)
	f.u32(tmp)
	if lanes == 4 {
		f.simdOp(0x41) // f32x4.eq
	} else {
		f.simdOp(0x47) // f64x2.eq
	}
	f.simdOp(0x52) // bitselect: lanes equal to themselves keep their value
}

// simdOpOf picks an operator of class c (relaxed ones only if enabled).
func (f *genFn) simdOpOf(c byte) genSimdOp {
	cands := genSimdByClass[c]
	for {
		op := genSimdOps[cands[f.r.intn(len(cands))]]
		if f.m.cfg.RelaxedV8 && (op.code == 0x100 || op.code >= 0x109 && op.code <= 0x10c) {
			continue
		}
		if !op.relaxed || f.m.cfg.RelaxedSIMD {
			return op
		}
	}
}

// simdValue pushes a v128 computed by a SIMD instruction.
func (f *genFn) simdValue(depth int) bool {
	r := f.r
	m := f.m
	switch k := r.intn(20); {
	case k < 3: // unary
		op := f.simdOpOf(genVUn)
		f.value(genV128, depth+1)
		f.simdOp(op.code)
		f.canonV(op.nan)
	case k < 8: // binary
		op := f.simdOpOf(genVBin)
		f.value(genV128, depth+1)
		f.value(genV128, depth+1)
		f.simdOp(op.code)
		f.pop(1)
		f.canonV(op.nan)
	case k < 9: // ternary
		op := f.simdOpOf(genVTer)
		f.value(genV128, depth+1)
		f.value(genV128, depth+1)
		f.value(genV128, depth+1)
		f.simdOp(op.code)
		f.pop(2)
		f.canonV(op.nan)
	case k < 10: // shift
		op := f.simdOpOf(genVShift)
		f.value(genV128, depth+1)
		if f.chance(1, 2) {
			f.i32const(int32(r.intn(70) - 3))
		} else {
			f.value(genI32, depth+1)
		}
		f.simdOp(op.code)
		f.pop(1)
	case k < 12: // splat
		i := r.intn(len(genSimdLanes))
		f.value(genSimdLanes[i].t, depth+1)
		f.simdOp(genSimdSplat[i])
		f.pop(1)
		f.push(genV128)
	case k < 13: // replace_lane
		ln := genSimdLanes[r.intn(len(genSimdLanes))]
		f.value(genV128, depth+1)
		f.value(ln.t, depth+1)
		f.simdOp(ln.replace)
		f.op(byte(r.intn(ln.lanes)))
		f.pop(1)
	case k < 14: // shuffle
		f.value(genV128, depth+1)
		f.value(genV128, depth+1)
		f.simdOp(0x0d)
		for i := 0; i < 16; i++ {
			f.op(byte(r.intn(32)))
		}
		f.pop(1)
	case k < 17: // loads
		if !m.hasMem {
			return false
		}
		switch j := r.intn(4); j {
		case 0, 1: // v128.load, extending loads, splats, zero loads
			code := []uint32{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x5c, 0x5d}[r.intn(13)]
			align := map[uint32]int{0x00: 4, 0x07: 0, 0x08: 1, 0x09: 2, 0x0a: 3, 0x5c: 2, 0x5d: 3}
			a, ok := align[code]
			if !ok {
				a = 3
			}
			f.addr(depth)
			f.simdOp(code)
			f.memarg(a)
			f.pop(1)
			f.push(genV128)
		default: // load lane
			l := r.intn(4)
			f.addr(depth)
			f.value(genV128, depth+1)
			f.simdOp(0x54 + uint32(l))
			f.memarg(l)
			f.op(byte(r.intn(16 >> l)))
			f.pop(2)
			f.push(genV128)
		}
	default:
		return false
	}
	return true
}

// simdExtract pushes a scalar of type t taken from a v128.
func (f *genFn) simdExtract(t byte, depth int) bool {
	r := f.r
	if t == genI32 && f.chance(1, 3) {
		op := f.simdOpOf(genVTest)
		f.value(genV128, depth+1)
		f.simdOp(op.code)
		f.pop(1)
		f.push(genI32)
		return true
	}
	var cands []int
	for i, ln := range genSimdLanes {
		if ln.t == t {
			cands = append(cands, i)
		}
	}
	if len(cands) == 0 {
		return false
	}
	ln := genSimdLanes[cands[r.intn(len(cands))]]
	f.value(genV128, depth+1)
	f.simdOp(ln.extract[r.intn(len(ln.extract))])
	f.op(byte(r.intn(ln.lanes)))
	f.pop(1)
	f.push(t)
	return true
}

func (f *genFn) simdStmt() {
	r := f.r
	m := f.m
	if !m.hasMem || f.chance(1, 3) {
		f.value(genV128, 0)
		return
	}
	if f.chance(1, 2) {
		f.addr(0)
		f.operands([]byte{genV128}, true)
		f.simdOp(0x0b)
		f.memarg(4)
		f.pop(2)
		return
	}
	l := r.intn(4)
	f.addr(0)
	f.operands([]byte{genV128}, true)
	f.simdOp(0x58 + uint32(l))
	f.memarg(l)
	f.op(byte(r.intn(16 >> l)))
	f.pop(2)
}
