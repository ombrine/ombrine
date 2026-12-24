package wasm

// Generator for the superinstruction differential (fuse_fuzz_test.go).
//
// Modules are valid by construction and biased toward the code shapes the
// translator fuses or specialises: address arithmetic feeding loads and
// stores (base+index, base+imm, base+(idx<<k), base+idx*c, the AES/GHASH
// table-lookup shape), loads combined with xor/add/and, shift+mask and
// add-immediate chains, compares feeding br_if / if / select (loop
// back-edges included), local.get/set/tee chains, i8x16.shuffle patterns
// of every class (32/64/16-bit lanes, broadcasts, rotations, interleaves,
// byte reversals, random), i32x4.dot_i16x8_s with extreme values, and SIMD
// interleaved with scalar code. Addresses cluster near the memory end and
// memarg offsets make base+offset cross it; memory.grow runs between
// accesses. Loops are bounded by counter locals the body never writes.
//
// Every function is exported; its arguments come from per-module pools
// (fuGen.args). Decisions come from a genSrc (genPRNG for the deterministic
// test, genBytes for the fuzzer), so a fuzz input is a recipe.

import (
	"encoding/binary"
	"math"
)

const (
	fuMaxDepth = 5 // expression nesting
	fuMaxLoops = 2 // loop nesting per function
)

// fuGlobals are the module's globals (all mutable, exported as g0..).
var fuGlobals = []byte{genI32, genI32, genI64, genV128, genF32, genI64}

type fuFunc struct {
	params, results []byte
	locals          []byte // declared locals (after the params)
	body            []byte
}

type fuGen struct {
	r        genSrc
	pages    uint32 // initial memory pages
	maxPages uint32
	hasMax   bool
	funcs    []fuFunc
	argI32   []uint32
	argI64   []uint64
	argV     [][2]uint64
}

// fuGenerate returns a module binary and its generator state (for args).
func fuGenerate(r genSrc) ([]byte, *fuGen) {
	g := &fuGen{r: r}
	g.pages = 1 + uint32(r.intn(3))
	g.hasMax = r.intn(4) != 0
	g.maxPages = g.pages + uint32(r.intn(3))
	for i := 0; i < 8; i++ {
		var v uint32
		switch r.intn(4) {
		case 0:
			v = uint32(r.intn(41)) // shift amounts, small indices
		case 1:
			v = genConstI32(r)
		default:
			v = g.addrConst()
		}
		g.argI32 = append(g.argI32, v)
		g.argI64 = append(g.argI64, genConstI64(r))
		g.argV = append(g.argV, [2]uint64{r.u64(), genConstI64(r)})
	}
	nf := 1 + r.intn(4)
	for i := 0; i < nf; i++ {
		var fn fuFunc
		np := r.intn(4)
		for p := 0; p < np; p++ {
			fn.params = append(fn.params, []byte{genI32, genI32, genI32, genI64, genV128}[r.intn(5)])
		}
		nr := r.intn(3)
		if r.intn(3) == 0 {
			nr = 0
		}
		for k := 0; k < nr; k++ {
			fn.results = append(fn.results, []byte{genI32, genI32, genI64, genV128, genF32, genF64}[r.intn(6)])
		}
		g.funcs = append(g.funcs, fn)
	}
	for i := range g.funcs {
		g.genBody(i)
	}
	return g.encode(), g
}

// args returns the k-th argument vector of exported function fi.
func (g *fuGen) args(fi, k int, ft *FuncType) []Value {
	out := make([]Value, len(ft.Params))
	for p, t := range ft.Params {
		j := (fi*5 + k*3 + p*7) % len(g.argI32)
		switch t {
		case I32:
			out[p] = ValueI32(int32(g.argI32[j]))
		case I64:
			out[p] = ValueI64(int64(g.argI64[j]))
		case V128:
			out[p] = ValueV128(g.argV[j][0], g.argV[j][1])
		default:
			out[p] = Value{Type: t}
		}
	}
	return out
}

func (g *fuGen) memBytes() uint32 { return g.pages * PageSize }

// addrConst is an address-like value: table area, anywhere in the initial
// memory, near its end (or the end after one grow), near 2^32, multiples
// of 4.
func (g *fuGen) addrConst() uint32 {
	r := g.r
	mb := g.memBytes()
	switch r.intn(12) {
	case 0, 1:
		return uint32(r.intn(256))
	case 2, 3:
		return uint32(r.intn(int(mb)))
	case 4, 5, 6:
		return mb - uint32(r.intn(24))
	case 7:
		return mb + PageSize - uint32(r.intn(24))
	case 8:
		return 0xffffffff - uint32(r.intn(24))
	case 9:
		return uint32(r.intn(64)) * 4
	case 10:
		return mb - 16*uint32(1+r.intn(8))
	}
	return genConstI32(r)
}

// ---- function bodies ----

type fuFn struct {
	g       *fuGen
	r       genSrc
	fi      int
	code    []byte
	locals  []byte // every local's type (params first)
	ro      map[uint32]bool
	labels  []byte // 'b' (forward target) or 'l' (loop), innermost last
	budget  int
	loops   int
	results []byte
	risk    int      // percent of memory accesses with unconstrained addresses
	ptrs    []uint32 // pointer locals: written only with in-bounds values
}

func (g *fuGen) genBody(i int) {
	fn := &g.funcs[i]
	r := g.r
	f := &fuFn{g: g, r: r, fi: i, ro: map[uint32]bool{}, results: fn.results}
	f.locals = append(f.locals, fn.params...)
	nl := 2 + r.intn(6)
	for k := 0; k < nl; k++ {
		f.locals = append(f.locals, []byte{genI32, genI32, genI32, genI64, genI64, genV128, genF32, genF64}[r.intn(8)])
	}
	f.budget = 40 + r.intn(160)
	f.risk = []int{0, 0, 0, 1, 2, 4, 15}[r.intn(7)]
	// Prologue: address-like and random initial values.
	for l := len(fn.params); l < len(f.locals); l++ {
		if r.intn(5) == 0 {
			continue
		}
		f.konst(f.locals[l])
		f.lset(uint32(l))
	}
	for k, np := 0, 1+r.intn(3); k < np; k++ {
		p := f.newLocal(genI32)
		f.ro[p] = true
		f.ptrs = append(f.ptrs, p)
		if r.intn(100) < f.risk {
			f.i32c(f.g.addrConst())
		} else {
			f.i32c(f.safeConst())
		}
		f.lset(p)
	}
	n := 2 + r.intn(10)
	for k := 0; k < n && f.budget > 0; k++ {
		f.stmt(0)
	}
	for _, t := range fn.results {
		f.e(t, 1)
	}
	f.op(0x0b)
	fn.body = f.code
	fn.locals = f.locals[len(fn.params):]
}

func (f *fuFn) op(b ...byte)         { f.code = append(f.code, b...) }
func (f *fuFn) u32(v uint32)         { f.code = genU32(f.code, v) }
func (f *fuFn) chance(n, d int) bool { return f.r.intn(d) < n }
func (f *fuFn) i32c(v uint32) {
	f.op(0x41)
	f.code = genS32(f.code, int32(v))
}
func (f *fuFn) i64c(v uint64) {
	f.op(0x42)
	f.code = genS64(f.code, int64(v))
}
func (f *fuFn) simd(code uint32) {
	f.op(0xfd)
	f.u32(code)
}
func (f *fuFn) lget(l uint32) { f.op(0x20); f.u32(l) }
func (f *fuFn) lset(l uint32) { f.op(0x21); f.u32(l) }
func (f *fuFn) ltee(l uint32) { f.op(0x22); f.u32(l) }

// localsOf returns the locals of type t (writable: loop counters left out).
func (f *fuFn) localsOf(t byte, writable bool) []uint32 {
	var out []uint32
	for i, lt := range f.locals {
		if lt == t && !(writable && f.ro[uint32(i)]) {
			out = append(out, uint32(i))
		}
	}
	return out
}

func (f *fuFn) newLocal(t byte) uint32 {
	f.locals = append(f.locals, t)
	return uint32(len(f.locals) - 1)
}

// wlocal returns a writable local of type t (a new one if none).
func (f *fuFn) wlocal(t byte) uint32 {
	ls := f.localsOf(t, true)
	if len(ls) == 0 || f.chance(1, 16) {
		return f.newLocal(t)
	}
	return ls[f.r.intn(len(ls))]
}

func (f *fuFn) globalsOf(t byte) []uint32 {
	var out []uint32
	for i, gt := range fuGlobals {
		if gt == t {
			out = append(out, uint32(i))
		}
	}
	return out
}

// stop consumes budget and reports whether the expression must be a leaf.
func (f *fuFn) stop(d int) bool {
	f.budget--
	return d >= fuMaxDepth || f.budget <= 0
}

func (f *fuFn) konst(t byte) {
	r := f.r
	switch t {
	case genI32:
		switch r.intn(4) {
		case 0:
			f.i32c(genConstI32(r))
		case 1:
			f.i32c(uint32(r.intn(41)))
		default:
			f.i32c(f.g.addrConst())
		}
	case genI64:
		if r.intn(3) == 0 {
			f.i64c(uint64(f.g.addrConst()))
		} else {
			f.i64c(genConstI64(r))
		}
	case genF32:
		f.op(0x43)
		f.code = binary.LittleEndian.AppendUint32(f.code, genConstF32(r))
	case genF64:
		f.op(0x44)
		f.code = binary.LittleEndian.AppendUint64(f.code, genConstF64(r))
	case genV128:
		f.simd(0x0c)
		if r.intn(3) == 0 {
			f.code = append(f.code, fuExtremeV128(r)...)
		} else {
			f.code = append(f.code, genV128Const(r)...)
		}
	}
}

// fuExtremeV128 is a v128 of i16 lanes at the edges (dot product inputs).
func fuExtremeV128(r genSrc) []byte {
	b := make([]byte, 16)
	for i := 0; i < 8; i++ {
		v := []uint16{0x8000, 0x7fff, 0xffff, 0, 1, 0x8001, 0x7ffe, uint16(r.u64())}[r.intn(8)]
		binary.LittleEndian.PutUint16(b[2*i:], v)
	}
	return b
}

func (f *fuFn) leaf(t byte) {
	r := f.r
	ls := f.localsOf(t, false)
	gs := f.globalsOf(t)
	switch k := r.intn(10); {
	case k < 6 && len(ls) > 0:
		f.lget(ls[r.intn(len(ls))])
	case k < 7 && len(gs) > 0:
		f.op(0x23)
		f.u32(gs[r.intn(len(gs))])
	default:
		f.konst(t)
	}
}

func (f *fuFn) e(t byte, d int) {
	switch t {
	case genI32:
		f.eI32(d)
	case genI64:
		f.eI64(d)
	case genF32, genF64:
		f.eFloat(t, d)
	case genV128:
		f.eV128(d)
	}
}

// memory operators: opcode, access size (bytes), result type.
type fuMemOp struct {
	code byte
	size uint32
	t    byte
}

var (
	fuLoadsI32  = []fuMemOp{{0x28, 4, genI32}, {0x2c, 1, genI32}, {0x2d, 1, genI32}, {0x2e, 2, genI32}, {0x2f, 2, genI32}}
	fuLoadsI64  = []fuMemOp{{0x29, 8, genI64}, {0x30, 1, genI64}, {0x31, 1, genI64}, {0x32, 2, genI64}, {0x33, 2, genI64}, {0x34, 4, genI64}, {0x35, 4, genI64}}
	fuStores    = []fuMemOp{{0x36, 4, genI32}, {0x3a, 1, genI32}, {0x3b, 2, genI32}, {0x37, 8, genI64}, {0x3c, 1, genI64}, {0x3d, 2, genI64}, {0x3e, 4, genI64}, {0x38, 4, genF32}, {0x39, 8, genF64}}
	fuI32Bin    = []byte{0x6a, 0x6b, 0x6c, 0x71, 0x72, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78}
	fuI64Bin    = []byte{0x7c, 0x7d, 0x7e, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89, 0x8a}
	fuVLoads    = []fuMemOp{{1, 8, 0}, {2, 8, 0}, {3, 8, 0}, {4, 8, 0}, {5, 8, 0}, {6, 8, 0}, {7, 1, 0}, {8, 2, 0}, {9, 4, 0}, {10, 8, 0}, {92, 4, 0}, {93, 8, 0}}
	fuVBinFixed = []uint32{0xae, 0xb1, 0xb5, 0xe4, 0xe6, 0x51, 0x4e, 0x50, 0x6e, 0x8e, 0x95, 0xce, 0xf0, 0xba, 0xb6, 0xb9}
)

func fuLog2(n uint32) uint32 {
	k := uint32(0)
	for 1<<k < n {
		k++
	}
	return k
}

// offset is a memarg offset for an access of size bytes.
func (f *fuFn) offset(size uint32) uint32 {
	r := f.r
	mb := f.g.memBytes()
	switch r.intn(16) {
	case 0, 1, 2, 3, 4:
		return 0
	case 5, 6, 7:
		return uint32(r.intn(65))
	case 8:
		return uint32(r.intn(1024))
	case 9:
		return mb - size - uint32(r.intn(8)) + uint32(r.intn(4))
	case 10:
		return 0xffffffff - uint32(r.intn(16))
	case 11:
		return 0x80000000 + uint32(r.intn(8))
	case 12:
		return PageSize * uint32(1+r.intn(3))
	case 13:
		return uint32(r.intn(16)) * 4
	}
	return uint32(r.intn(8))
}

// memarg emits alignment and offset; safe accesses get small offsets.
func (f *fuFn) memarg(size uint32, safe bool) {
	f.u32(uint32(f.r.intn(int(fuLog2(size)) + 1)))
	if safe {
		f.u32([]uint32{0, 0, 0, 4, 8, 16, uint32(f.r.intn(65)), uint32(f.r.intn(256))}[f.r.intn(8)])
	} else {
		f.u32(f.offset(size))
	}
}

func (f *fuFn) load(op fuMemOp, d int) {
	safe := f.addr(d + 1)
	f.op(op.code)
	f.memarg(op.size, safe)
}

func (f *fuFn) risky() bool { return f.r.intn(100) < f.risk }

// safeConst is an address with room for the safe shapes' index, offset
// and access (at most 8 KiB) below the initial memory end.
func (f *fuFn) safeConst() uint32 {
	return uint32(f.r.intn(int(f.g.memBytes()) - 8192))
}

// ptr pushes an in-bounds base: a pointer local or a safe constant.
func (f *fuFn) ptr() {
	if len(f.ptrs) > 0 && f.chance(5, 6) {
		f.lget(f.ptrs[f.r.intn(len(f.ptrs))])
	} else {
		f.i32c(f.safeConst())
	}
}

// sidx pushes a small index (at most 255).
func (f *fuFn) sidx(d int) {
	r := f.r
	switch r.intn(7) {
	case 0, 1:
		f.i32c(uint32(r.intn(256)))
	case 2, 3:
		f.e(genI32, d+1)
		f.i32c([]uint32{0xff, 0x3f, 0xf, 0x7}[r.intn(4)])
		f.op(0x71)
	case 4:
		f.e(genI32, d+1)
		f.i32c(uint32(r.intn(33)))
		f.op(0x76)
		f.i32c(0xff)
		f.op(0x71)
	case 5:
		safe := f.addr(d + 1)
		f.op(0x2d)
		f.memarg(1, safe)
	default:
		f.leaf(genI32)
		f.i32c(0xff)
		f.op(0x71)
	}
}

// addr pushes a memory address in one of the fused shapes and reports
// whether it is in bounds of the initial memory with room for a small
// offset (else anything goes).
func (f *fuFn) addr(d int) bool {
	if f.risky() {
		f.riskyAddr(d)
		return false
	}
	f.safeAddr(d)
	return true
}

func (f *fuFn) safeAddr(d int) {
	r := f.r
	if f.stop(d) {
		f.ptr()
		return
	}
	switch r.intn(15) {
	case 0, 1:
		f.ptr()
	case 13, 14: // table address: field + K
		f.tabAddr(d, true)
	case 2: // x + k
		f.ptr()
		f.i32c(uint32(r.intn(256)))
		f.op(0x6a)
	case 3: // x + y
		f.ptr()
		f.sidx(d)
		f.op(0x6a)
	case 4, 5: // x + (y << k)
		f.ptr()
		f.sidx(d)
		f.i32c(uint32(r.intn(5)))
		f.op(0x74, 0x6a)
	case 6: // (y << k) + x
		f.sidx(d)
		f.i32c(uint32(r.intn(5)))
		f.op(0x74)
		f.ptr()
		f.op(0x6a)
	case 7: // x + y*c
		f.ptr()
		f.sidx(d)
		f.i32c([]uint32{1, 2, 4, 8, 16}[r.intn(5)])
		f.op(0x6c, 0x6a)
	case 8, 9: // table lookup, either order
		first := f.chance(3, 4)
		if first {
			f.ptr()
		}
		f.e(genI32, d+1)
		f.i32c(uint32(r.intn(41)))
		f.op([]byte{0x76, 0x76, 0x75}[r.intn(3)])
		f.i32c([]uint32{0xff, 0xff, 0xf, 0x3f}[r.intn(4)])
		f.op(0x71)
		f.i32c([]uint32{2, 2, 3, 4, 0}[r.intn(5)])
		f.op(0x74)
		if !first {
			f.ptr()
		}
		f.op(0x6a)
	case 10: // nested adds
		f.ptr()
		f.sidx(d)
		f.i32c(uint32(r.intn(64)))
		f.op(0x6a, 0x6a)
	case 11: // tee of an address (reused later as a plain value)
		f.safeAddr(d + 1)
		f.ltee(f.wlocal(genI32))
	default: // masked into the first 32 KiB
		f.e(genI32, d+1)
		f.i32c([]uint32{0x7ffc, 0x3ff, 0x7ff8, 0x7ff0}[r.intn(4)])
		f.op(0x71)
	}
}

// base pushes an address base.
func (f *fuFn) base(d int) {
	r := f.r
	switch r.intn(8) {
	case 0, 1, 2, 3:
		f.leaf(genI32)
	case 4:
		f.i32c(f.g.addrConst())
	case 5:
		f.e(genI32, d+1)
		f.ltee(f.wlocal(genI32))
	case 6:
		f.addr(d + 1)
	default:
		f.op(0x23)
		f.u32(uint32(r.intn(2)))
	}
}

// index pushes an index operand (often small).
func (f *fuFn) index(d int) {
	r := f.r
	switch r.intn(8) {
	case 0, 1, 2:
		f.leaf(genI32)
	case 3:
		f.i32c(uint32(r.intn(300)))
	case 4:
		f.e(genI32, d+1)
		f.i32c([]uint32{0xff, 0xf, 0x3f, 0xfff}[r.intn(4)])
		f.op(0x71)
	case 5:
		f.load(fuLoadsI32[1+r.intn(4)], d)
	default:
		f.e(genI32, d+1)
	}
}

// shiftK is a shift amount: 0..40 (wasm masks it), usually small.
func (f *fuFn) shiftK(w uint32) uint32 {
	if f.chance(2, 3) {
		return uint32(f.r.intn(5))
	}
	return uint32(f.r.intn(int(w) + 9))
}

// riskyAddr pushes an unconstrained address in one of the fused shapes.
func (f *fuFn) riskyAddr(d int) {
	r := f.r
	if f.stop(d) {
		if f.chance(1, 4) {
			f.i32c(f.g.addrConst())
		} else {
			f.leaf(genI32)
		}
		return
	}
	switch r.intn(18) {
	case 0, 1:
		f.leaf(genI32)
	case 2, 3: // x + y
		f.base(d)
		f.index(d)
		f.op(0x6a)
	case 4, 5: // x + k
		f.base(d)
		f.i32c([]uint32{uint32(r.intn(64)), uint32(r.intn(4096)), uint32(-r.intn(64)), f.g.addrConst()}[r.intn(4)])
		f.op(0x6a)
	case 6, 7: // x + (y << k)
		f.base(d)
		f.index(d)
		f.i32c(f.shiftK(32))
		f.op(0x74, 0x6a)
	case 8: // (y << k) + x
		f.index(d)
		f.i32c(f.shiftK(32))
		f.op(0x74)
		f.base(d)
		f.op(0x6a)
	case 9: // x + y*c
		f.base(d)
		f.index(d)
		f.i32c([]uint32{4, 2, 8, 16, 1, 3, 0xfffffffc, 0x40000000}[r.intn(8)])
		f.op(0x6c, 0x6a)
	case 10, 11: // table lookup: base + ((x >> k) & m) << s, either order
		first := f.chance(3, 4)
		if first {
			f.base(d)
		}
		f.e(genI32, d+1)
		f.i32c([]uint32{0, 8, 16, 24, uint32(r.intn(40))}[r.intn(5)])
		f.op([]byte{0x76, 0x76, 0x75}[r.intn(3)])
		f.i32c([]uint32{0xff, 0xff, 0xf, 0x3f, 0xfff}[r.intn(5)])
		f.op(0x71)
		f.i32c([]uint32{2, 2, 3, 4, 0}[r.intn(5)])
		f.op(0x74)
		if !first {
			f.base(d)
		}
		f.op(0x6a)
	case 12: // nested adds
		f.base(d)
		f.index(d)
		f.i32c(uint32(r.intn(64)))
		f.op(0x6a, 0x6a)
	case 13: // tee of an address
		f.addr(d + 1)
		f.ltee(f.wlocal(genI32))
	case 14:
		f.i32c(f.g.addrConst())
	case 15: // masked into bounds
		f.addr(d + 1)
		f.i32c([]uint32{0xfffc, 0x3ff, 0xfff8, 0x1fff0}[r.intn(4)])
		f.op(0x71)
	case 16: // x - k
		f.base(d)
		f.i32c(uint32(r.intn(32)))
		f.op(0x6b)
	default:
		f.e(genI32, d+1)
	}
}

// cond pushes an i32 condition, usually a comparison.
func (f *fuFn) cond(d int) {
	r := f.r
	switch r.intn(9) {
	case 0, 1:
		f.e(genI32, d+1)
		f.konst(genI32)
		f.op(byte(0x46 + r.intn(10)))
	case 2, 3:
		f.e(genI32, d+1)
		f.e(genI32, d+1)
		f.op(byte(0x46 + r.intn(10)))
	case 4:
		f.e(genI32, d+1)
		f.op(0x45)
	case 5:
		f.e(genI64, d+1)
		if f.chance(1, 2) {
			f.konst(genI64)
		} else {
			f.e(genI64, d+1)
		}
		f.op(byte(0x51 + r.intn(10)))
	case 6:
		f.load(fuLoadsI32[1+r.intn(4)], d)
		f.i32c(1)
		f.op(0x71)
	case 7:
		f.leaf(genI32)
	default:
		f.e(genI32, d+1)
	}
}

// numOp emits a random numeric operator from gen_test.go's table with
// result type t.
func (f *fuFn) numOp(t byte, d int) {
	cands := genNumByResult[t]
	op := genNumOps[cands[f.r.intn(len(cands))]]
	for tries := 0; op.flags&genOpTraps != 0 && tries < 4 && !f.risky(); tries++ {
		op = genNumOps[cands[f.r.intn(len(cands))]]
	}
	for _, p := range op.params {
		f.e(p, d+1)
	}
	if op.code >= 0xfc00 {
		f.op(0xfc)
		f.u32(uint32(op.code & 0xff))
	} else {
		f.op(byte(op.code))
	}
}

// callExpr calls a lower-numbered function whose only result has type t.
func (f *fuFn) callExpr(t byte, d int) bool {
	var cands []int
	for j := 0; j < f.fi; j++ {
		if rs := f.g.funcs[j].results; len(rs) == 1 && rs[0] == t {
			cands = append(cands, j)
		}
	}
	if len(cands) == 0 {
		return false
	}
	j := cands[f.r.intn(len(cands))]
	for _, p := range f.g.funcs[j].params {
		f.e(p, d+1)
	}
	f.op(0x10)
	f.u32(uint32(j))
	return true
}

func (f *fuFn) ifExpr(t byte, d int) {
	f.cond(d)
	f.op(0x04, t)
	f.labels = append(f.labels, 'b')
	f.e(t, d+1)
	f.op(0x05)
	f.e(t, d+1)
	f.op(0x0b)
	f.labels = f.labels[:len(f.labels)-1]
}

func (f *fuFn) eI32(d int) {
	r := f.r
	if f.stop(d) {
		f.leaf(genI32)
		return
	}
	switch r.intn(44) {
	case 0, 1, 2:
		f.leaf(genI32)
	case 3, 4, 5:
		f.load(fuLoadsI32[r.intn(len(fuLoadsI32))], d)
	case 6, 7: // load combined with another value
		op := []byte{0x73, 0x73, 0x6a, 0x71, 0x72}[r.intn(5)]
		if f.chance(1, 2) {
			f.load(fuLoadsI32[r.intn(len(fuLoadsI32))], d)
			f.e(genI32, d+1)
		} else {
			f.e(genI32, d+1)
			f.load(fuLoadsI32[r.intn(len(fuLoadsI32))], d)
		}
		f.op(op)
	case 8, 9, 10:
		f.e(genI32, d+1)
		f.e(genI32, d+1)
		f.op(fuI32Bin[r.intn(len(fuI32Bin))])
	case 11, 12: // operator with an immediate
		op := fuI32Bin[r.intn(len(fuI32Bin))]
		f.e(genI32, d+1)
		if op >= 0x74 {
			f.i32c(f.shiftK(32))
		} else {
			f.konst(genI32)
		}
		f.op(op)
	case 13: // (x >> k) & m
		f.e(genI32, d+1)
		f.i32c(f.shiftK(32))
		f.op([]byte{0x76, 0x75}[r.intn(2)])
		f.i32c([]uint32{0xff, 0xffff, 0x3fc, 1, 0xf, 0x80000000}[r.intn(6)])
		f.op(0x71)
	case 14: // x + (y << k)
		f.e(genI32, d+1)
		f.e(genI32, d+1)
		f.i32c(f.shiftK(32))
		f.op(0x74, 0x6a)
	case 15: // add-immediate chain
		f.e(genI32, d+1)
		f.i32c(uint32(r.intn(64) - 16))
		f.op(0x6a)
		f.i32c(uint32(r.intn(64)))
		f.op([]byte{0x6a, 0x6b}[r.intn(2)])
	case 16, 17:
		f.cond(d)
	case 18: // select on a comparison
		f.e(genI32, d+1)
		f.e(genI32, d+1)
		f.cond(d)
		f.op(0x1b)
	case 19:
		f.ifExpr(genI32, d)
	case 20, 21: // tee, often of a local read in the same expression
		ls := f.localsOf(genI32, true)
		if len(ls) > 0 && f.chance(1, 2) {
			l := ls[r.intn(len(ls))]
			f.lget(l)
			f.e(genI32, d+1)
			f.ltee(l)
			f.op(fuI32Bin[r.intn(len(fuI32Bin))])
		} else {
			f.e(genI32, d+1)
			f.ltee(f.wlocal(genI32))
		}
	case 22:
		f.e(genI64, d+1)
		f.op(0xa7)
	case 23: // lane extract
		f.eV128(d + 1)
		switch r.intn(5) {
		case 0, 1:
			f.simd(0x1b)
			f.op(byte(r.intn(4)))
		case 2:
			f.simd(uint32(0x15 + r.intn(2)))
			f.op(byte(r.intn(16)))
		case 3:
			f.simd(uint32(0x18 + r.intn(2)))
			f.op(byte(r.intn(8)))
		default:
			f.simd([]uint32{0x53, 0x63, 0x64, 0x83, 0x84, 0xa3, 0xa4}[r.intn(7)]) // any/all_true, bitmask
		}
	case 24:
		if f.chance(1, 2) {
			f.op(0x3f, 0)
		} else {
			f.i32c([]uint32{0, 1, 1, 2, 0xffffffff}[r.intn(5)])
			f.op(0x40, 0)
		}
	case 25:
		f.e(genI32, d+1)
		f.e(genI32, d+1)
		if !f.risky() {
			f.i32c(1)
			f.op(0x72) // nonzero divisor
		}
		f.op(byte(0x6d + r.intn(4))) // div/rem (may trap)
	case 26:
		if !f.callExpr(genI32, d) {
			f.leaf(genI32)
		}
	case 27, 28:
		f.numOp(genI32, d)
	case 29: // table-lookup load
		safe := !f.risky()
		if safe {
			f.ptr()
		} else {
			f.base(d)
		}
		f.e(genI32, d+1)
		f.i32c([]uint32{0, 8, 16, 24}[r.intn(4)])
		f.op(0x76)
		f.i32c(0xff)
		f.op(0x71)
		f.i32c(2)
		f.op(0x74, 0x6a, 0x28)
		f.memarg(4, safe)
	case 30: // load result xor-ed with a second load
		f.load(fuLoadsI32[0], d)
		f.load(fuLoadsI32[0], d)
		f.op(0x73)
	case 31, 32, 33: // bit field ((x >> k) & m) << j
		f.field(d, false)
	case 34, 35: // table address: field + K, loaded at offset 0 or not
		safe := !f.risky()
		f.tabAddr(d, safe)
		op := fuLoadsI32[[]int{0, 0, 2, 1, 3, 4}[r.intn(6)]]
		f.op(op.code)
		if f.chance(2, 3) {
			f.u32(uint32(r.intn(int(fuLog2(op.size)) + 1)))
			f.u32(0)
		} else {
			f.memarg(op.size, safe)
		}
	case 36: // three-operand add / xor, either association
		op := []byte{0x6a, 0x73}[r.intn(2)]
		if f.chance(1, 2) {
			f.e(genI32, d+1)
			f.e(genI32, d+1)
			f.op(op)
			f.e(genI32, d+1)
		} else {
			f.e(genI32, d+1)
			f.e(genI32, d+1)
			f.e(genI32, d+1)
			f.op(op)
		}
		f.op(op)
	case 37: // x*c + y, either order
		c := []uint32{4, 3, 5, 0x01000193, 0xffffffff, 0, 1, 0x9e3779b9}[r.intn(8)]
		if f.chance(1, 2) {
			f.e(genI32, d+1)
			f.i32c(c)
			f.op(0x6c)
			f.e(genI32, d+1)
		} else {
			f.e(genI32, d+1)
			f.e(genI32, d+1)
			f.i32c(c)
			f.op(0x6c)
		}
		f.op(0x6a)
	case 38: // load + x, either order
		if f.chance(1, 2) {
			f.e(genI32, d+1)
			f.load(fuLoadsI32[0], d)
		} else {
			f.load(fuLoadsI32[0], d)
			f.e(genI32, d+1)
		}
		f.op(0x6a)
	case 39, 40: // select teed into a local, maybe one of its operands
		f.selectInto(genI32, d, true)
	case 41, 42: // hash sigma: x ^ (y rot/shr k), either order, chained
		sig := func() {
			f.e(genI32, d+1)
			f.i32c(f.shiftK(32) + uint32(r.intn(3))*7)
			f.op([]byte{0x77, 0x78, 0x76}[r.intn(3)]) // rotl rotr shr_u
		}
		if f.chance(1, 2) {
			f.e(genI32, d+1)
			sig()
		} else {
			sig()
			f.e(genI32, d+1)
		}
		f.op(0x73)
		if f.chance(1, 3) {
			sig()
			f.op(0x73)
		}
	default:
		f.leaf(genI32)
	}
}

// fuFieldMasks are i32.and masks below and above 0xffff.
var fuFieldMasks = []uint32{0xff, 0xff, 0xf, 0x3f, 0x7, 0x1ff, 0xfff, 0xfffe, 0xffff, 0x8000, 0x10000, 0x1ffff,
	0xfffff, 0xffffff, 0x7fffffff, 0xffffffff, 0x8000ffff, 0xff00ff00, 0x80000000, 0}

// field pushes ((x >> k) & m) << j with any part optional; x may be an
// i32.wrap_i64. small keeps the result below 4 KiB.
func (f *fuFn) field(d int, small bool) {
	r := f.r
	if f.chance(1, 4) {
		f.e(genI64, d+1)
		f.op(0xa7)
	} else {
		f.e(genI32, d+1)
	}
	if f.chance(3, 4) {
		f.i32c([]uint32{0, 8, 16, 24, uint32(r.intn(41))}[r.intn(5)])
		f.op([]byte{0x76, 0x76, 0x76, 0x75}[r.intn(4)])
	}
	m := fuFieldMasks[r.intn(len(fuFieldMasks))]
	if small {
		m = []uint32{0xff, 0x3f, 0xf, 0x7, 0xfe}[r.intn(5)]
	}
	f.i32c(m)
	f.op(0x71)
	if f.chance(3, 4) {
		k := uint32(r.intn(10))
		if small {
			k = uint32(r.intn(5))
		} else if f.chance(1, 8) {
			k = uint32(r.intn(41))
		}
		f.i32c(k)
		f.op(0x74)
	}
}

// tabAddr pushes field + K (either order), the table-entry address shape.
func (f *fuFn) tabAddr(d int, safe bool) {
	r := f.r
	var k uint32
	if safe {
		k = f.safeConst()
	} else {
		k = []uint32{uint32(r.intn(1024)), f.g.addrConst(), genConstI32(r)}[r.intn(3)]
	}
	first := f.chance(1, 3)
	if first {
		f.i32c(k)
	}
	f.field(d, safe)
	if !first {
		f.i32c(k)
	}
	f.op(0x6a)
}

// selectInto pushes (local.tee L (select a b cond)) of type t (or sets L
// when tee is false), where a or b may be local.get L.
func (f *fuFn) selectInto(t byte, d int, tee bool) {
	r := f.r
	l := f.wlocal(t)
	switch r.intn(3) {
	case 0:
		f.lget(l)
		f.e(t, d+1)
	case 1:
		f.e(t, d+1)
		f.lget(l)
	default:
		f.e(t, d+1)
		f.e(t, d+1)
	}
	f.cond(d)
	if f.chance(1, 4) {
		f.op(0x1c, 1, t)
	} else {
		f.op(0x1b)
	}
	if tee {
		f.ltee(l)
	} else {
		f.lset(l)
	}
}

func (f *fuFn) eI64(d int) {
	r := f.r
	if f.stop(d) {
		f.leaf(genI64)
		return
	}
	switch r.intn(25) {
	case 0, 1:
		f.leaf(genI64)
	case 2, 3, 4:
		f.load(fuLoadsI64[r.intn(len(fuLoadsI64))], d)
	case 5, 6: // GHASH style: load ^ (x shifted)
		f.load(fuLoadsI64[0], d)
		f.e(genI64, d+1)
		f.i64c(uint64(f.shiftK(64)))
		f.op([]byte{0x88, 0x86, 0x87}[r.intn(3)])
		f.op([]byte{0x85, 0x85, 0x7c, 0x83}[r.intn(4)])
	case 7, 8, 9:
		f.e(genI64, d+1)
		f.e(genI64, d+1)
		f.op(fuI64Bin[r.intn(len(fuI64Bin))])
	case 10, 11:
		op := fuI64Bin[r.intn(len(fuI64Bin))]
		f.e(genI64, d+1)
		if op >= 0x86 {
			f.i64c(uint64(f.shiftK(64)))
		} else {
			f.konst(genI64)
		}
		f.op(op)
	case 12:
		f.e(genI32, d+1)
		f.op([]byte{0xac, 0xad}[r.intn(2)])
	case 13:
		f.e(genI64, d+1)
		f.e(genI64, d+1)
		f.cond(d)
		f.op(0x1b)
	case 14:
		f.e(genI64, d+1)
		f.ltee(f.wlocal(genI64))
	case 15: // GHASH table: base + ((wrap(x >> k)) & 0xf) << 4
		safe := !f.risky()
		if safe {
			f.ptr()
		} else {
			f.base(d)
		}
		f.e(genI64, d+1)
		f.i64c(uint64(r.intn(64)))
		f.op(0x88, 0xa7)
		f.i32c([]uint32{0xf, 0xff}[r.intn(2)])
		f.op(0x71)
		f.i32c([]uint32{4, 3}[r.intn(2)])
		f.op(0x74, 0x6a, 0x29)
		f.memarg(8, safe)
	case 16:
		f.eV128(d + 1)
		f.simd(0x1d)
		f.op(byte(r.intn(2)))
	case 17, 18:
		f.numOp(genI64, d)
	case 19:
		f.ifExpr(genI64, d)
	case 20:
		if !f.callExpr(genI64, d) {
			f.leaf(genI64)
		}
	case 21, 22: // (x >> k) & m, masks sign-extended from 32 bits or not
		f.e(genI64, d+1)
		f.i64c(uint64(f.shiftK(64)))
		f.op([]byte{0x88, 0x88, 0x87}[r.intn(3)])
		f.i64c([]uint64{0xff, 0xf, 0x7fffffff, 0xffffffff, 0xffffffff80000000, math.MaxUint64, 0xffffffffffffff00, 0x100000000}[r.intn(8)])
		f.op(0x83)
	case 23: // w ^ load (load last)
		f.e(genI64, d+1)
		f.load(fuLoadsI64[0], d)
		f.op(0x85)
	default:
		f.leaf(genI64)
	}
}

func (f *fuFn) eFloat(t byte, d int) {
	r := f.r
	if f.stop(d) {
		f.leaf(t)
		return
	}
	switch r.intn(10) {
	case 0, 1:
		f.leaf(t)
	case 2, 3:
		if t == genF32 {
			f.load(fuMemOp{0x2a, 4, t}, d)
		} else {
			f.load(fuMemOp{0x2b, 8, t}, d)
		}
	case 4, 5:
		f.numOp(t, d)
	case 6:
		f.eV128(d + 1)
		if t == genF32 {
			f.simd(0x1f)
			f.op(byte(r.intn(4)))
		} else {
			f.simd(0x21)
			f.op(byte(r.intn(2)))
		}
	case 7:
		f.e(t, d+1)
		f.e(t, d+1)
		f.cond(d)
		f.op(0x1b)
	case 8:
		f.e(t, d+1)
		f.ltee(f.wlocal(t))
	default:
		if !f.callExpr(t, d) {
			f.leaf(t)
		}
	}
}

// ---- SIMD ----

// fuShuffle returns i8x16.shuffle lane indices of a random pattern class.
func fuShuffle(r genSrc) [16]byte {
	var s [16]byte
	lanes := func(w int, idx []int) {
		for i, l := range idx {
			for k := 0; k < w; k++ {
				s[i*w+k] = byte(l*w + k)
			}
		}
	}
	switch r.intn(14) {
	case 0, 1: // random 32-bit lanes from both inputs
		lanes(4, []int{r.intn(8), r.intn(8), r.intn(8), r.intn(8)})
	case 2: // broadcast of one 32-bit lane
		k := r.intn(8)
		lanes(4, []int{k, k, k, k})
	case 3: // classic 32-bit patterns
		pats := [][]int{{0, 2, 0, 2}, {1, 3, 1, 3}, {1, 2, 3, 4}, {2, 3, 4, 5}, {3, 4, 5, 6}, {0, 5, 2, 7},
			{4, 1, 6, 3}, {0, 1, 2, 3}, {4, 5, 6, 7}, {0, 4, 1, 5}, {2, 6, 3, 7}, {3, 2, 1, 0}, {0, 0, 1, 1},
			{2, 2, 3, 3}, {0, 2, 4, 6}, {1, 3, 5, 7}, {5, 6, 7, 0}, {0, 1, 4, 5}, {2, 3, 6, 7}, {1, 0, 3, 2}}
		lanes(4, pats[r.intn(len(pats))])
	case 4: // 64-bit lanes
		lanes(8, []int{r.intn(4), r.intn(4)})
	case 5: // byte rotation / concatenation shift
		st := r.intn(17)
		for i := range s {
			s[i] = byte(st + i)
		}
	case 6: // 16-bit lanes
		var idx [8]int
		for i := range idx {
			idx[i] = r.intn(16)
		}
		lanes(2, idx[:])
	case 7: // interleave low or high halves of 8/16/32/64-bit lanes
		w := []int{1, 2, 4, 8}[r.intn(4)]
		n := 16 / w
		hi := r.intn(2) * n / 2
		a, b := 0, n
		switch r.intn(4) {
		case 1:
			a, b = n, 0
		case 2:
			b = 0
		}
		var idx []int
		for j := 0; j < n/2; j++ {
			idx = append(idx, a+hi+j, b+hi+j)
		}
		lanes(w, idx)
	case 8: // byte reversal within 2/4/8/16-byte groups
		g := []int{2, 4, 8, 16}[r.intn(4)]
		off := r.intn(2) * 16
		for i := range s {
			s[i] = byte(off + i/g*g + g - 1 - i%g)
		}
	case 9: // byte broadcast
		k := byte(r.intn(32))
		for i := range s {
			s[i] = k
		}
	case 10: // one input only
		off := r.intn(2) * 16
		for i := range s {
			s[i] = byte(off + r.intn(16))
		}
	case 11: // identity (either input) with one change
		off := r.intn(2) * 16
		for i := range s {
			s[i] = byte(off + i)
		}
		if r.intn(2) == 0 {
			s[r.intn(16)] = byte(r.intn(32))
		}
	default: // fully random
		for i := range s {
			s[i] = byte(r.intn(32))
		}
	}
	return s
}

func (f *fuFn) shuffle(d int) {
	r := f.r
	switch r.intn(4) {
	case 0: // same operand twice
		ls := f.localsOf(genV128, false)
		if len(ls) > 0 && f.chance(1, 2) {
			l := ls[r.intn(len(ls))]
			f.lget(l)
			f.lget(l)
		} else {
			t := f.wlocal(genV128)
			f.eV128(d + 1)
			f.ltee(t)
			f.lget(t)
		}
	default:
		f.eV128(d + 1)
		f.eV128(d + 1)
	}
	s := fuShuffle(r)
	f.simd(0x0d)
	f.code = append(f.code, s[:]...)
}

// vop emits a random non-relaxed SIMD operator of class c with operands.
func (f *fuFn) vop(c byte, d int) {
	cands := genSimdByClass[c]
	var op genSimdOp
	for {
		op = genSimdOps[cands[f.r.intn(len(cands))]]
		if !op.relaxed {
			break
		}
	}
	switch c {
	case genVUn:
		f.eV128(d + 1)
	case genVBin:
		f.eV128(d + 1)
		f.eV128(d + 1)
	case genVTer:
		f.eV128(d + 1)
		f.eV128(d + 1)
		f.eV128(d + 1)
	case genVShift:
		f.eV128(d + 1)
		f.e(genI32, d+1)
	}
	f.simd(op.code)
}

func (f *fuFn) eV128(d int) {
	r := f.r
	if f.stop(d) {
		f.leaf(genV128)
		return
	}
	switch r.intn(26) {
	case 0, 1:
		f.leaf(genV128)
	case 2, 3:
		safe := f.addr(d + 1)
		f.simd(0) // v128.load
		f.memarg(16, safe)
	case 4:
		op := fuVLoads[r.intn(len(fuVLoads))]
		safe := f.addr(d + 1)
		f.simd(uint32(op.code))
		f.memarg(op.size, safe)
	case 5, 6, 7, 8, 9:
		f.shuffle(d)
	case 10: // splat of a scalar
		k := r.intn(len(genSimdSplat))
		f.e(genSimdLanes[k].t, d+1)
		f.simd(genSimdSplat[k])
	case 11, 12, 13: // common lane-wise operators
		f.eV128(d + 1)
		f.eV128(d + 1)
		f.simd(fuVBinFixed[r.intn(len(fuVBinFixed))])
	case 14: // dot product with extreme operands
		for k := 0; k < 2; k++ {
			if f.chance(1, 2) {
				f.simd(0x0c)
				f.code = append(f.code, fuExtremeV128(r)...)
			} else {
				f.eV128(d + 1)
			}
		}
		f.simd(0xba)
	case 15:
		f.vop(genVBin, d)
	case 16:
		f.vop(genVUn, d)
	case 17:
		f.vop(genVShift, d)
	case 18: // replace lane
		ln := genSimdLanes[r.intn(len(genSimdLanes))]
		f.eV128(d + 1)
		f.e(ln.t, d+1)
		f.simd(ln.replace)
		f.op(byte(r.intn(ln.lanes)))
	case 19:
		f.eV128(d + 1)
		f.ltee(f.wlocal(genV128))
	case 20:
		f.vop(genVTer, d)
	case 21: // typed select
		f.eV128(d + 1)
		f.eV128(d + 1)
		f.cond(d)
		f.op(0x1c, 1, genV128)
	case 22: // swizzle
		f.eV128(d + 1)
		f.eV128(d + 1)
		f.simd(0x0e)
	case 23:
		f.ifExpr(genV128, d)
	case 24:
		if !f.callExpr(genV128, d) {
			f.leaf(genV128)
		}
	default:
		f.leaf(genV128)
	}
}

// ---- statements ----

var fuValTypes = []byte{genI32, genI32, genI32, genI64, genI64, genV128, genF32, genF64}

func (f *fuFn) stmts(d, n int) {
	for k := 0; k < n && f.budget > 0; k++ {
		f.stmt(d)
	}
}

func (f *fuFn) stmt(d int) {
	r := f.r
	f.budget--
	if d > 6 {
		d = 6
	}
	switch r.intn(32) {
	case 0, 1, 2:
		t := fuValTypes[r.intn(len(fuValTypes))]
		f.e(t, 1)
		f.lset(f.wlocal(t))
	case 3: // copies between locals, tee chains
		t := fuValTypes[r.intn(len(fuValTypes))]
		ls := f.localsOf(t, false)
		if len(ls) == 0 {
			return
		}
		f.lget(ls[r.intn(len(ls))])
		if f.chance(1, 2) {
			f.ltee(f.wlocal(t))
		}
		f.lset(f.wlocal(t))
	case 4, 5, 6: // store of every width
		op := fuStores[r.intn(len(fuStores))]
		safe := f.addr(1)
		f.e(op.t, 1)
		f.op(op.code)
		f.memarg(op.size, safe)
	case 7: // v128.store / store lane
		safe := f.addr(1)
		f.eV128(1)
		if f.chance(2, 3) {
			f.simd(0x0b)
			f.memarg(16, safe)
		} else {
			k := r.intn(4) // store8/16/32/64_lane
			f.simd(uint32(0x58 + k))
			f.memarg(1<<k, safe)
			f.op(byte(r.intn(16 >> k)))
		}
	case 8:
		gi := r.intn(len(fuGlobals))
		f.e(fuGlobals[gi], 1)
		f.op(0x24)
		f.u32(uint32(gi))
	case 9, 10: // if / else
		f.cond(1)
		f.op(0x04, 0x40)
		f.labels = append(f.labels, 'b')
		f.stmts(d+1, 1+r.intn(3))
		if f.chance(1, 2) {
			f.op(0x05)
			f.stmts(d+1, 1+r.intn(3))
		}
		f.op(0x0b)
		f.labels = f.labels[:len(f.labels)-1]
	case 11, 12: // block with conditional exits
		f.op(0x02, 0x40)
		f.labels = append(f.labels, 'b')
		f.stmts(d+1, 1+r.intn(2))
		f.cond(1)
		f.op(0x0d, 0)
		f.stmts(d+1, 1+r.intn(3))
		f.op(0x0b)
		f.labels = f.labels[:len(f.labels)-1]
	case 13, 14, 15:
		if f.loops < fuMaxLoops {
			f.loop(d)
		}
	case 16: // memory.grow between accesses
		f.i32c([]uint32{0, 1, 1, 2}[r.intn(4)])
		f.op(0x40, 0, 0x1a)
	case 17:
		t := fuValTypes[r.intn(len(fuValTypes))]
		f.e(t, 1)
		f.op(0x1a)
	case 18: // call, results dropped
		if f.fi > 0 {
			j := r.intn(f.fi)
			for _, p := range f.g.funcs[j].params {
				f.e(p, 1)
			}
			f.op(0x10)
			f.u32(uint32(j))
			for range f.g.funcs[j].results {
				f.op(0x1a)
			}
		}
	case 19: // br_if to an enclosing block
		var cands []int
		for i := len(f.labels) - 1; i >= 0; i-- {
			if f.labels[i] == 'b' {
				cands = append(cands, len(f.labels)-1-i)
			}
		}
		if len(cands) > 0 {
			f.cond(1)
			f.op(0x0d)
			f.u32(uint32(cands[r.intn(len(cands))]))
		}
	case 20: // early return
		if f.chance(1, 3) {
			f.cond(1)
			f.op(0x04, 0x40)
			f.labels = append(f.labels, 'b')
			for _, t := range f.results {
				f.e(t, 1)
			}
			f.op(0x0f, 0x0b)
			f.labels = f.labels[:len(f.labels)-1]
		}
	case 21: // read-modify-write of memory
		t := r.intn(2)
		safe := f.addr(1)
		if t == 0 {
			f.load(fuLoadsI32[0], 1)
			f.e(genI32, 2)
			f.op([]byte{0x73, 0x6a, 0x71}[r.intn(3)], 0x36)
			f.memarg(4, safe)
		} else {
			f.load(fuLoadsI64[0], 1)
			f.e(genI64, 2)
			f.op([]byte{0x85, 0x7c, 0x83}[r.intn(3)], 0x37)
			f.memarg(8, safe)
		}
	case 22: // memory.copy / memory.fill with small lengths
		f.addr(1)
		if f.chance(1, 2) {
			f.addr(1)
			f.i32c(uint32(r.intn(40)))
			f.op(0xfc, 10, 0, 0)
		} else {
			f.e(genI32, 2)
			f.i32c(uint32(r.intn(40)))
			f.op(0xfc, 11, 0)
		}
	case 23: // x = x op e
		t := []byte{genI32, genI32, genI64}[r.intn(3)]
		l := f.wlocal(t)
		f.lget(l)
		f.e(t, 1)
		if t == genI32 {
			f.op(fuI32Bin[r.intn(len(fuI32Bin))])
		} else {
			f.op(fuI64Bin[r.intn(len(fuI64Bin))])
		}
		f.lset(l)
	case 24: // pointer bump: p = p + k (masked to stay in bounds)
		l := f.ptrs[r.intn(len(f.ptrs))]
		f.lget(l)
		f.i32c([]uint32{1, 4, 8, 16, 0xfffffffc}[r.intn(5)])
		f.op(0x6a)
		if f.chance(1, 2) {
			f.i32c(0x7fff)
			f.op(0x71)
		}
		f.lset(l)
	case 26: // select into a local (maybe one of its operands)
		f.selectInto([]byte{genI32, genI32, genI64, genF32, genF64}[r.intn(5)], 1, false)
	case 27: // table lookup into a local
		f.tabAddr(1, !f.risky())
		f.op(0x28)
		f.u32(2)
		f.u32(0)
		f.lset(f.wlocal(genI32))
	case 25: // pointer reload
		l := f.ptrs[r.intn(len(f.ptrs))]
		if f.chance(1, 2) {
			f.i32c(f.safeConst())
		} else {
			f.e(genI32, 1)
			f.i32c(0x7ff0)
			f.op(0x71)
		}
		f.lset(l)
	default:
		t := fuValTypes[r.intn(len(fuValTypes))]
		f.e(t, 1)
		f.lset(f.wlocal(t))
	}
}

// incLoop emits a loop whose counter c steps by k (|k| < 32768, either
// sign) until it reaches a bound held in a local nl, n iterations: c != nl
// or c < nl at the back-edge, the inverted eqz forms as forward exits,
// tee or set+get of the counter; starts near 0x7fffffff and 0 wrap.
func (f *fuFn) incLoop(c uint32, n uint32, form int) {
	r := f.r
	nl := f.newLocal(genI32)
	f.ro[nl] = true
	k := int32([]int32{1, 1, 4, 16, -1, -4, 3, 32767, -32767, int32(r.intn(65535)) - 32767}[r.intn(10)])
	if k == 0 {
		k = 1
	}
	start := []uint32{0, 0x7fffffff - uint32(n)*uint32(k), 0x80000000, uint32(r.u64()), 0xfffffff0, 5}[r.intn(6)]
	bound := start + uint32(n)*uint32(k) // wraps: != stays exact
	lts := form == 7 || form == 9
	if lts {
		// No signed overflow over the n (+1 for k < 0, which passes the
		// bound instead of hitting it) steps.
		if end := int64(int32(start)) + int64(n+1)*int64(k); end > 0x7fffffff || end < -0x80000000 {
			start = 0
			if k < 0 {
				start = 0x7fffffff
			}
			bound = start + uint32(n)*uint32(k)
		}
	}
	f.i32c(start)
	f.lset(c)
	f.i32c(bound)
	f.lset(nl)
	step := func() { // c = c + k, leaving c on the stack
		f.lget(c)
		f.i32c(uint32(k))
		f.op(0x6a)
		if f.chance(1, 3) {
			f.lset(c)
			f.lget(c)
		} else {
			f.ltee(c)
		}
	}
	// test pushes "continue" (1) or "done" (0) for the stepped counter.
	test := func() {
		if !lts {
			f.lget(nl)
			f.op(0x47) // ne
			return
		}
		if k > 0 {
			f.lget(nl)
			f.op(0x48) // lt_s: continue while c < bound
			return
		}
		f.lget(nl)
		f.op(0x48, 0x45) // eqz(lt_s): continue while c >= bound
	}
	body := func() { f.stmts(2, 1+r.intn(4)) }
	if form <= 7 || form == 10 { // back-edge br_if
		f.op(0x03, 0x40)
		f.labels = append(f.labels, 'l')
		body()
		step()
		if form == 10 {
			f.lget(nl)
			f.op(0x46, 0x45) // eqz(eq) = ne
		} else {
			test()
		}
		f.op(0x0d, 0, 0x0b)
		f.labels = f.labels[:len(f.labels)-1]
		return
	}
	// Forward exit: block loop body step; br_if 1 (done); br 0
	f.op(0x02, 0x40, 0x03, 0x40)
	f.labels = append(f.labels, 'b', 'l')
	body()
	step()
	test()
	f.op(0x45)       // done = !continue
	f.op(0x0d, 1)    // exit
	f.op(0x0c, 0)    // back
	f.op(0x0b, 0x0b) // end loop, end block
	f.labels = f.labels[:len(f.labels)-2]
}

// loop emits a loop bounded by a counter local the body never writes.
func (f *fuFn) loop(d int) {
	r := f.r
	c := f.newLocal(genI32)
	f.ro[c] = true
	n := uint32(1 + r.intn(12))
	if f.chance(1, 8) {
		n = uint32(1 + r.intn(200))
	}
	f.loops++
	body := func() { f.stmts(d+1, 1+r.intn(4)) }
	switch form := r.intn(11); form {
	case 6, 7, 8, 9, 10:
		f.incLoop(c, n, form)
	case 0, 1, 2: // count down, test at the bottom
		f.i32c(n)
		f.lset(c)
		f.op(0x03, 0x40)
		f.labels = append(f.labels, 'l')
		body()
		f.lget(c)
		f.i32c(1)
		f.op(0x6b)
		f.ltee(c)
		switch form {
		case 1:
			f.i32c(0)
			f.op(0x4a) // gt_s
		case 2:
			f.i32c(0)
			f.op(0x47) // ne
		}
		f.op(0x0d, 0)
		f.op(0x0b)
		f.labels = f.labels[:len(f.labels)-1]
	case 3, 4: // count up, test at the bottom
		f.i32c(0)
		f.lset(c)
		f.op(0x03, 0x40)
		f.labels = append(f.labels, 'l')
		body()
		f.lget(c)
		f.i32c(1)
		f.op(0x6a)
		f.ltee(c)
		f.i32c(n)
		f.op([]byte{0x49, 0x48, 0x47}[r.intn(3)]) // lt_u lt_s ne
		f.op(0x0d, 0)
		f.op(0x0b)
		f.labels = f.labels[:len(f.labels)-1]
	default: // test at the top: block loop (br_if 1 (c >= n)) ... c++ br 0
		f.i32c(0)
		f.lset(c)
		f.op(0x02, 0x40, 0x03, 0x40)
		f.labels = append(f.labels, 'b', 'l')
		f.lget(c)
		f.i32c(n)
		f.op([]byte{0x4f, 0x4e, 0x46}[r.intn(3)]) // ge_u ge_s eq
		f.op(0x0d, 1)
		body()
		f.lget(c)
		f.i32c(1)
		f.op(0x6a)
		f.lset(c)
		f.op(0x0c, 0, 0x0b, 0x0b)
		f.labels = f.labels[:len(f.labels)-2]
	}
	f.loops--
}

// ---- encoding ----

func (g *fuGen) encode() []byte {
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	var b []byte
	b = genU32(b, uint32(len(g.funcs)))
	for _, fn := range g.funcs {
		b = append(b, 0x60)
		b = genU32(b, uint32(len(fn.params)))
		b = append(b, fn.params...)
		b = genU32(b, uint32(len(fn.results)))
		b = append(b, fn.results...)
	}
	out = genSection(out, 1, b)
	b = genU32(nil, uint32(len(g.funcs)))
	for i := range g.funcs {
		b = genU32(b, uint32(i))
	}
	out = genSection(out, 3, b)
	out = genSection(out, 5, genLimits([]byte{1}, g.pages, g.maxPages, g.hasMax))
	b = genU32(nil, uint32(len(fuGlobals)))
	for _, t := range fuGlobals {
		b = append(b, t, 1)
		switch t {
		case genI32:
			b = append(b, 0x41)
			b = genS32(b, int32(g.addrConst()))
		case genI64:
			b = append(b, 0x42)
			b = genS64(b, int64(genConstI64(g.r)))
		case genF32:
			b = append(b, 0x43)
			b = binary.LittleEndian.AppendUint32(b, genConstF32(g.r))
		case genV128:
			b = append(b, 0xfd, 0x0c)
			b = append(b, genV128Const(g.r)...)
		}
		b = append(b, 0x0b)
	}
	out = genSection(out, 6, b)
	nexp := len(g.funcs) + 1 + len(fuGlobals)
	b = genU32(nil, uint32(nexp))
	for i := range g.funcs {
		b = genName(b, "f"+string(rune('0'+i)))
		b = append(b, 0)
		b = genU32(b, uint32(i))
	}
	b = genName(b, "mem")
	b = append(b, 2, 0)
	for i := range fuGlobals {
		b = genName(b, "g"+string(rune('0'+i)))
		b = append(b, 3)
		b = genU32(b, uint32(i))
	}
	out = genSection(out, 7, b)
	b = genU32(nil, uint32(len(g.funcs)))
	for _, fn := range g.funcs {
		var body []byte
		body = genU32(body, uint32(len(fn.locals)))
		for _, t := range fn.locals {
			body = append(body, 1, t)
		}
		body = append(body, fn.body...)
		b = genU32(b, uint32(len(body)))
		b = append(b, body...)
	}
	out = genSection(out, 10, b)
	// Data: a table at 0 and bytes at the end of the initial memory.
	b = genU32(nil, 2)
	n0 := 256 + g.r.intn(1024)
	b = append(b, 0, 0x41, 0, 0x0b)
	b = genU32(b, uint32(n0))
	for i := 0; i < n0; i++ {
		b = append(b, byte(g.r.u64()))
	}
	n1 := 16 + g.r.intn(240)
	b = append(b, 0, 0x41)
	b = genS32(b, int32(g.memBytes()-uint32(n1)))
	b = append(b, 0x0b)
	b = genU32(b, uint32(n1))
	for i := 0; i < n1; i++ {
		b = append(b, byte(g.r.u64()))
	}
	out = genSection(out, 11, b)
	return out
}
