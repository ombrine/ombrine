package wasm

// A structure-aware generator of valid WebAssembly 2.0 modules, in the
// style of wasm-smith: it tracks the operand stack types and the control
// frames while emitting code, so every module it produces validates.
// genConfig switches add threads (atomics) and the post-2.0 proposals:
// exception handling (exnref and legacy), tail calls, typed function
// references, extended-const (gen_m2_test.go), SIMD and relaxed SIMD
// (gen_simd_test.go) and GC (gen_gc_test.go).
//
// It is self-contained (it uses none of package wasm's identifiers) so the
// out-of-tree differential drivers can copy these files verbatim.
//
// Termination: every loop has a hidden counter local (initialized before the
// loop, checked and decremented at the loop head, trapping if a branch tries
// to re-enter an exhausted loop), and every defined function starts by
// decrementing a "fuel" global and trapping when it reaches zero, which
// bounds calls and recursion (the driver resets "fuel" before each export
// call). Execution is therefore bounded without relying on Poll.

import (
	"encoding/binary"
	"math"
	"strconv"
)

// Value type encodings.
const (
	genI32       byte = 0x7f
	genI64       byte = 0x7e
	genF32       byte = 0x7d
	genF64       byte = 0x7c
	genFuncRef   byte = 0x70
	genExternRef byte = 0x6f
)

// genSrc supplies the generator's decisions.
type genSrc interface {
	intn(n int) int // in [0, n); 0 when n <= 1
	u64() uint64
}

// genPRNG is a splitmix64 generator.
type genPRNG struct{ s uint64 }

func (p *genPRNG) u64() uint64 {
	p.s += 0x9e3779b97f4a7c15
	z := p.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (p *genPRNG) intn(n int) int {
	if n <= 1 {
		return 0
	}
	return int(p.u64() % uint64(n))
}

// genBytes draws decisions from fuzzer-provided bytes (zeros when they run
// out, which steers the generator to the smallest module).
type genBytes struct {
	b []byte
	i int
}

func (g *genBytes) take(n int) uint64 {
	var v uint64
	for k := 0; k < n; k++ {
		v <<= 8
		if g.i < len(g.b) {
			v |= uint64(g.b[g.i])
			g.i++
		}
	}
	return v
}

func (g *genBytes) intn(n int) int {
	switch {
	case n <= 1:
		return 0
	case n <= 256:
		return int(g.take(1) % uint64(n))
	case n <= 65536:
		return int(g.take(2) % uint64(n))
	}
	return int(g.take(4) % uint64(n))
}

func (g *genBytes) u64() uint64 { return g.take(8) }

// genConfig controls the shape of generated modules.
type genConfig struct {
	MaxFuncs    int  // defined functions (at least 1)
	MaxImports  int  // imported functions
	MaxOps      int  // instruction budget per function body
	ImportOther bool // also import a memory, a table and globals
	CanonNaN    bool // canonicalize NaNs after every float op that may produce one
	Bounded     bool // memories and tables always declare small maxima
	Start       bool // may have a start function
	SafeInit    bool // active segments always fit (no instantiation traps), and
	// memory.init/table.init use passive segments only (wazero does not drop
	// active segments after instantiation, and keeps passive externref
	// segments empty)
	Fuel int32
	// Threads: the memory is shared (always with a maximum) and memory
	// statements include atomic instructions (loads, stores, RMW, cmpxchg,
	// notify, waits with timeouts of at most 1 µs, fence).
	Threads bool
	// M2 proposals (gen_m2_test.go, gen_simd_test.go). Each is off by
	// default and draws nothing when off, so seeds without them generate
	// the same modules as before.
	EH          bool // tags, throw, throw_ref, try_table, exnref
	LegacyEH    bool // tags, throw, try/catch/catch_all/rethrow/delegate (a module never mixes both: LegacyEH wins)
	TailCall    bool // return_call, return_call_indirect (return_call_ref with TypedRefs)
	TypedRefs   bool // (ref null? $t), call_ref, ref.as_non_null, br_on_null, br_on_non_null
	ExtConst    bool // i32/i64 add, sub, mul in constant expressions
	SIMD        bool // v128 values and instructions
	RelaxedSIMD bool // relaxed SIMD instructions (with SIMD)
	GC          bool // structs, arrays, i31, casts (with TypedRefs)
	// Wrap: export, instead of the functions, one wrapper per function
	// that takes no parameters (it passes constants), catches every tag
	// (exception tag and payload land in exported globals) and returns
	// its results with references reduced to ref.is_null (differential
	// drivers: no argument or reference marshalling, no uncaught
	// exceptions to compare).
	Wrap bool
	// WazeroCompat avoids what wazero v1.12 rejects although it is valid:
	// bottom reference types (nullfuncref), typed select of exnref.
	WazeroCompat bool
	// WrapJS (with Wrap): wrappers callable from JavaScript: v128 results
	// and payloads become an i64 hash, v128 and exnref globals are not
	// exported.
	WrapJS bool
	// RelaxedV8 (with RelaxedSIMD): only relaxed instructions whose
	// results this engine computes as V8 on x86-64 (no relaxed_swizzle,
	// no relaxed_laneselect).
	RelaxedV8 bool
}

func genDefaultConfig() genConfig {
	return genConfig{MaxFuncs: 6, MaxImports: 3, MaxOps: 120, CanonNaN: true, Bounded: true, Fuel: 100}
}

type genType struct {
	params, results []byte
	gc              *genGC // struct or array type (gen_gc_test.go); nil for function types
}

type genTable struct {
	elem     byte
	min, max uint32
	hasMax   bool
	imported bool
}

type genGlobal struct {
	t        byte
	mut      bool
	imported bool
	init     []byte // constant expression without the end opcode
}

type genElem struct {
	mode   int // 0 active, 1 passive, 2 declarative
	table  int
	offset uint32
	t      byte
	funcs  []int // -1: ref.null
	exprs  bool
	flags  byte
}

type genData struct {
	active bool
	offset uint32
	data   []byte
	flag   byte
}

type genModule struct {
	r   genSrc
	cfg genConfig

	types []genType

	funcImports []int // type index of each imported function
	funcs       []int // type index of each defined function

	hasMem, memImported, memHasMax bool
	memShared                      bool
	memMin, memMax                 uint32

	tables  []genTable
	globals []genGlobal
	fuel    int // index of the fuel global

	elems []genElem
	datas []genData
	slots [][]int // per table: function index in each slot after instantiation (-1 null)

	bodies [][]byte
	start  int

	// M2 (gen_m2_test.go).
	refs  []genRef // extended reference type codes 0x00..0x3f
	ngc   int      // GC: types 0..ngc-1 are struct and array types
	tags  []int    // type index of each tag
	vctx  int      // genCtx*: which value types valType may return
	excG  []int    // Wrap: exception globals (tag number, then payload slots)
	wraps [][]byte // Wrap: wrapper bodies
}

// genGenerate returns the binary of a valid module.
func genGenerate(r genSrc, cfg genConfig) []byte {
	if cfg.MaxFuncs < 1 {
		cfg.MaxFuncs = 1
	}
	if cfg.MaxOps < 1 {
		cfg.MaxOps = 1
	}
	if cfg.Fuel <= 0 {
		cfg.Fuel = 100
	}
	cfg = cfg.normalize()
	m := &genModule{r: r, cfg: cfg, start: -1}
	m.build()
	return m.encode()
}

func (m *genModule) chance(num, den int) bool { return m.r.intn(den) < num }

func (m *genModule) valType() byte {
	if m.cfg.extTypes() && m.vctx != genCtxPlain && m.chance(1, 6) {
		if t, ok := m.extValType(); ok {
			return t
		}
	}
	switch k := m.r.intn(100); {
	case k < 30:
		return genI32
	case k < 50:
		return genI64
	case k < 65:
		return genF32
	case k < 80:
		return genF64
	case k < 90:
		return genFuncRef
	}
	return genExternRef
}

func (m *genModule) valTypes(max int) []byte {
	if m.chance(1, 24) {
		max *= 4 // occasionally long signatures
	}
	n := m.r.intn(max + 1)
	ts := make([]byte, n)
	for i := range ts {
		ts[i] = m.valType()
	}
	return ts
}

func genEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (m *genModule) typeIndex(params, results []byte) int {
	for i, t := range m.types {
		if t.gc == nil && genEqual(t.params, params) && genEqual(t.results, results) {
			return i
		}
	}
	m.types = append(m.types, genType{params: append([]byte(nil), params...), results: append([]byte(nil), results...)})
	return len(m.types) - 1
}

func (m *genModule) numFuncs() int { return len(m.funcImports) + len(m.funcs) }

func (m *genModule) funcType(f int) genType {
	if f < len(m.funcImports) {
		return m.types[m.funcImports[f]]
	}
	return m.types[m.funcs[f-len(m.funcImports)]]
}

func (m *genModule) constExpr(t byte) []byte {
	if !genIsBase(t) {
		return m.extConstExpr(t)
	}
	if m.cfg.ExtConst && (t == genI32 || t == genI64) && m.chance(1, 3) {
		return m.extConstArith(t)
	}
	var b []byte
	switch t {
	case genI32:
		b = append(b, 0x41)
		b = genS32(b, int32(genConstI32(m.r)))
	case genI64:
		b = append(b, 0x42)
		b = genS64(b, int64(genConstI64(m.r)))
	case genF32:
		b = append(b, 0x43)
		b = binary.LittleEndian.AppendUint32(b, genConstF32(m.r))
	case genF64:
		b = append(b, 0x44)
		b = binary.LittleEndian.AppendUint64(b, genConstF64(m.r))
	case genFuncRef:
		if m.numFuncs() > 0 && m.chance(1, 2) {
			b = append(b, 0xd2)
			b = genU32(b, uint32(m.r.intn(m.numFuncs())))
		} else {
			b = append(b, 0xd0, genFuncRef)
		}
	default:
		b = append(b, 0xd0, t)
	}
	return b
}

func (m *genModule) build() {
	r := m.r
	cfg := m.cfg
	// Imported functions.
	if cfg.GC {
		m.buildGCTypes()
	}
	m.vctx = genCtxPlain
	for i, n := 0, r.intn(cfg.MaxImports+1); i < n; i++ {
		m.funcImports = append(m.funcImports, m.typeIndex(m.valTypes(3), m.valTypes(2)))
	}
	m.vctx = genCtxAny
	// Memory.
	if m.chance(85, 100) {
		m.hasMem = true
		m.memImported = cfg.ImportOther && m.chance(1, 3)
		m.memMin = uint32([]int{1, 1, 1, 0, 2, 1}[r.intn(6)])
		if cfg.Bounded || m.chance(1, 2) {
			m.memHasMax = true
			m.memMax = m.memMin + uint32(r.intn(4))
		}
		if cfg.Threads {
			m.memShared = true
			if !m.memHasMax {
				m.memHasMax = true
				m.memMax = m.memMin + uint32(r.intn(4))
			}
		}
	}
	// Tables: table 0 is a funcref table when present.
	for i, n := 0, r.intn(4); i < n; i++ {
		t := genTable{elem: genFuncRef, min: uint32(r.intn(12))}
		if i == 0 {
			t.min = uint32(2 + r.intn(10))
		}
		if i > 0 && m.chance(1, 2) {
			t.elem = genExternRef
		}
		if cfg.Bounded || m.chance(1, 2) {
			t.hasMax = true
			t.max = t.min + uint32(r.intn(8))
		}
		t.imported = i == 0 && cfg.ImportOther && m.chance(1, 3)
		m.tables = append(m.tables, t)
	}
	// Defined function types (some reused so call_indirect finds matches).
	nf := 1 + r.intn(cfg.MaxFuncs)
	for i := 0; i < nf; i++ {
		if len(m.types) > m.ngc && m.chance(1, 3) {
			m.funcs = append(m.funcs, m.anyFuncType())
		} else {
			m.funcs = append(m.funcs, m.typeIndex(m.valTypes(4), m.valTypes(3)))
		}
	}
	// Extra types for blocks and call_indirect.
	for i, n := 0, r.intn(3); i < n; i++ {
		m.typeIndex(m.valTypes(3), m.valTypes(3))
	}
	if cfg.EH || cfg.LegacyEH {
		m.buildTags()
	}
	// Globals: imported (immutable or not), then defined, then fuel.
	if cfg.ImportOther {
		m.vctx = genCtxPlain
		for i, n := 0, r.intn(3); i < n; i++ {
			m.globals = append(m.globals, genGlobal{t: m.valType(), mut: m.chance(1, 2), imported: true})
		}
	}
	m.vctx = genCtxDefaultable
	for i, n := 0, r.intn(6); i < n; i++ {
		g := genGlobal{t: m.valType(), mut: m.chance(2, 3)}
		g.init = m.constExpr(g.t)
		// global.get of an imported immutable global of the same type.
		for j, ig := range m.globals {
			if ig.imported && !ig.mut && ig.t == g.t && m.chance(1, 3) {
				g.init = genU32([]byte{0x23}, uint32(j))
				break
			}
		}
		m.globals = append(m.globals, g)
	}
	m.vctx = genCtxAny
	m.fuel = len(m.globals)
	m.globals = append(m.globals, genGlobal{t: genI32, mut: true, init: genS32([]byte{0x41}, cfg.Fuel)})

	// Element segments.
	nfn := m.numFuncs()
	for ti, t := range m.tables {
		if !m.chance(2, 3) {
			continue
		}
		n := 0
		if t.min > 0 {
			n = r.intn(int(t.min) + 1)
		}
		e := genElem{mode: 0, table: ti, t: t.elem}
		e.offset = uint32(r.intn(int(t.min) - n + 1))
		if !cfg.SafeInit && m.chance(1, 20) {
			e.offset = t.min + uint32(r.intn(3)) // trap at instantiation
		}
		for j := 0; j < n; j++ {
			if t.elem == genFuncRef && !m.chance(1, 8) {
				e.funcs = append(e.funcs, r.intn(nfn))
			} else {
				e.funcs = append(e.funcs, -1)
			}
		}
		m.addElem(e)
	}
	m.slots = make([][]int, len(m.tables))
	for ti, t := range m.tables {
		m.slots[ti] = make([]int, t.min)
		for j := range m.slots[ti] {
			m.slots[ti][j] = -1
		}
	}
	for _, e := range m.elems {
		if e.mode == 0 && int(e.offset)+len(e.funcs) <= len(m.slots[e.table]) {
			copy(m.slots[e.table][e.offset:], e.funcs)
		}
	}
	for i, n := 0, r.intn(3); i < n; i++ {
		e := genElem{mode: 1, t: genFuncRef}
		if m.chance(1, 3) {
			e.t = genExternRef
		}
		for j, k := 0, r.intn(6); j < k; j++ {
			if e.t == genFuncRef && !m.chance(1, 6) {
				e.funcs = append(e.funcs, r.intn(nfn))
			} else {
				e.funcs = append(e.funcs, -1)
			}
		}
		m.addElem(e)
	}
	// Declare every function so ref.func is valid anywhere.
	all := genElem{mode: 2, t: genFuncRef}
	for f := 0; f < nfn; f++ {
		all.funcs = append(all.funcs, f)
	}
	m.addElem(all)

	// Data segments.
	if m.hasMem {
		for i, n := 0, r.intn(4); i < n; i++ {
			d := genData{active: m.chance(1, 2)}
			d.data = make([]byte, r.intn(24))
			for j := range d.data {
				d.data[j] = byte(r.u64())
			}
			size := int(m.memMin) * 65536
			if d.active {
				if len(d.data) > size {
					d.data = d.data[:size]
				}
				d.offset = uint32(r.intn(size - len(d.data) + 1))
				if m.chance(1, 4) && len(d.data)+256 <= size {
					d.offset = uint32(r.intn(256))
				}
				if !cfg.SafeInit && m.chance(1, 30) {
					d.offset = uint32(size) // trap at instantiation unless empty
				}
				d.flag = byte(2 * r.intn(2))
			} else {
				d.flag = 1
			}
			m.datas = append(m.datas, d)
		}
	}

	// Function bodies.
	for i := range m.funcs {
		m.bodies = append(m.bodies, m.genBody(i))
	}
	if cfg.Wrap {
		m.buildWraps()
	}
	if cfg.Start && m.chance(1, 4) {
		for i, ti := range m.funcs {
			if len(m.types[ti].params) == 0 && len(m.types[ti].results) == 0 {
				m.start = len(m.funcImports) + i
				break
			}
		}
	}
}

func (m *genModule) addElem(e genElem) {
	exprs := e.t != genFuncRef || m.chance(1, 2)
	for _, f := range e.funcs {
		if f < 0 {
			exprs = true
		}
	}
	e.exprs = exprs
	switch e.mode {
	case 0:
		if e.table == 0 && e.t == genFuncRef && m.chance(1, 2) {
			e.flags = 0
		} else {
			e.flags = 2
		}
	case 1:
		e.flags = 1
	case 2:
		e.flags = 3
	}
	if exprs {
		e.flags |= 4
	}
	m.elems = append(m.elems, e)
}

// ---- constants ----

func genConstI32(r genSrc) uint32 {
	switch r.intn(16) {
	case 0:
		return 0
	case 1:
		return 1
	case 2:
		return 0xffffffff
	case 3:
		return 0x7fffffff
	case 4:
		return 0x80000000
	case 5, 6, 7:
		return uint32(r.intn(64))
	case 8:
		return uint32([]uint32{0xff, 0xffff, 0x8000, 0x80, 31, 32, 0xfffffffe, 0x10000}[r.intn(8)])
	case 9:
		return uint32(-r.intn(64))
	}
	return uint32(r.u64())
}

func genConstI64(r genSrc) uint64 {
	switch r.intn(16) {
	case 0:
		return 0
	case 1:
		return 1
	case 2:
		return math.MaxUint64
	case 3:
		return math.MaxInt64
	case 4:
		return 1 << 63
	case 5, 6, 7:
		return uint64(r.intn(64))
	case 8:
		return []uint64{0xffffffff, 1 << 32, 0x80000000, 63, 64, 0xff, 0x7fffffff, 0xffffffff80000000}[r.intn(8)]
	case 9:
		return uint64(-int64(r.intn(64)))
	}
	return r.u64()
}

func genConstF32(r genSrc) uint32 {
	special := []float32{0, 1, -1, 0.5, -0.5, 2, 1e10, -1e10, 2147483648, -2147483648, 2147483520, -2147483904,
		4294967296, 4294967040, 9.223372e18, -9.223372e18, 1.8446743e19, 1.5, 2.5, -1.5, 0.49999997, 123456.79}
	switch r.intn(16) {
	case 0:
		return 0x80000000 // -0
	case 1:
		return 0x7f800000 // +inf
	case 2:
		return 0xff800000
	case 3:
		return 0x7fc00000 // canonical NaN
	case 4:
		return []uint32{0xffc00000, 0x7fa00000, 0x7f800001, 0x00000001, 0x80000001, 0x7f7fffff, 0x00800000}[r.intn(7)]
	case 5, 6, 7, 8, 9:
		return math.Float32bits(special[r.intn(len(special))])
	case 10, 11:
		return math.Float32bits(float32(int32(r.intn(2001) - 1000)))
	}
	return uint32(r.u64())
}

func genConstF64(r genSrc) uint64 {
	special := []float64{0, 1, -1, 0.5, -0.5, 2, 1e10, -1e300, 2147483648, -2147483648, 2147483647.9, -2147483648.9,
		4294967295.9, 4294967296, 9.223372036854775e18, -9.223372036854776e18, 1.8446744073709552e19, 1.5, 2.5, -2.5,
		0.49999999999999994, 4503599627370497}
	switch r.intn(16) {
	case 0:
		return 1 << 63
	case 1:
		return 0x7ff0000000000000
	case 2:
		return 0xfff0000000000000
	case 3:
		return 0x7ff8000000000000
	case 4:
		return []uint64{0xfff8000000000000, 0x7ff4000000000000, 0x7ff0000000000001, 1, 0x8000000000000001, 0x7fefffffffffffff, 0x0010000000000000}[r.intn(7)]
	case 5, 6, 7, 8, 9:
		return math.Float64bits(special[r.intn(len(special))])
	case 10, 11:
		return math.Float64bits(float64(int32(r.intn(2001) - 1000)))
	}
	return r.u64()
}

// ---- numeric operator table ----

const (
	genOpTraps = 1 << iota // may trap (division, trapping truncation)
	genOpNaN               // may produce a nondeterministic NaN
)

type genNumOp struct {
	code   uint16 // 0xfcNN for 0xFC-prefixed ops
	params []byte
	result byte
	flags  uint8
}

var genNumOps []genNumOp
var genNumByResult = map[byte][]int{}

func init() {
	add := func(code uint16, result byte, flags uint8, params ...byte) {
		genNumOps = append(genNumOps, genNumOp{code, params, result, flags})
	}
	rng := func(lo, hi uint16, result byte, flags uint8, params ...byte) {
		for c := lo; c <= hi; c++ {
			add(c, result, flags, params...)
		}
	}
	I, L, F, D := genI32, genI64, genF32, genF64
	add(0x45, I, 0, I)
	rng(0x46, 0x4f, I, 0, I, I)
	add(0x50, I, 0, L)
	rng(0x51, 0x5a, I, 0, L, L)
	rng(0x5b, 0x60, I, 0, F, F)
	rng(0x61, 0x66, I, 0, D, D)
	rng(0x67, 0x69, I, 0, I)
	rng(0x6a, 0x6c, I, 0, I, I)
	rng(0x6d, 0x70, I, genOpTraps, I, I)
	rng(0x71, 0x78, I, 0, I, I)
	rng(0x79, 0x7b, L, 0, L)
	rng(0x7c, 0x7e, L, 0, L, L)
	rng(0x7f, 0x82, L, genOpTraps, L, L)
	rng(0x83, 0x8a, L, 0, L, L)
	rng(0x8b, 0x8c, F, 0, F)
	rng(0x8d, 0x91, F, genOpNaN, F)
	rng(0x92, 0x97, F, genOpNaN, F, F)
	add(0x98, F, 0, F, F)
	rng(0x99, 0x9a, D, 0, D)
	rng(0x9b, 0x9f, D, genOpNaN, D)
	rng(0xa0, 0xa5, D, genOpNaN, D, D)
	add(0xa6, D, 0, D, D)
	add(0xa7, I, 0, L)
	rng(0xa8, 0xa9, I, genOpTraps, F)
	rng(0xaa, 0xab, I, genOpTraps, D)
	rng(0xac, 0xad, L, 0, I)
	rng(0xae, 0xaf, L, genOpTraps, F)
	rng(0xb0, 0xb1, L, genOpTraps, D)
	rng(0xb2, 0xb3, F, 0, I)
	rng(0xb4, 0xb5, F, 0, L)
	add(0xb6, F, genOpNaN, D)
	rng(0xb7, 0xb8, D, 0, I)
	rng(0xb9, 0xba, D, 0, L)
	add(0xbb, D, genOpNaN, F)
	add(0xbc, I, 0, F)
	add(0xbd, L, 0, D)
	add(0xbe, F, 0, I)
	add(0xbf, D, 0, L)
	rng(0xc0, 0xc1, I, 0, I)
	rng(0xc2, 0xc4, L, 0, L)
	rng(0xfc00, 0xfc01, I, 0, F)
	rng(0xfc02, 0xfc03, I, 0, D)
	rng(0xfc04, 0xfc05, L, 0, F)
	rng(0xfc06, 0xfc07, L, 0, D)
	for i, op := range genNumOps {
		genNumByResult[op.result] = append(genNumByResult[op.result], i)
	}
}

type genMemOp struct {
	code     byte
	t        byte
	maxAlign int
}

var genLoads = []genMemOp{
	{0x28, genI32, 2}, {0x29, genI64, 3}, {0x2a, genF32, 2}, {0x2b, genF64, 3},
	{0x2c, genI32, 0}, {0x2d, genI32, 0}, {0x2e, genI32, 1}, {0x2f, genI32, 1},
	{0x30, genI64, 0}, {0x31, genI64, 0}, {0x32, genI64, 1}, {0x33, genI64, 1}, {0x34, genI64, 2}, {0x35, genI64, 2},
}

var genStores = []genMemOp{
	{0x36, genI32, 2}, {0x37, genI64, 3}, {0x38, genF32, 2}, {0x39, genF64, 3},
	{0x3a, genI32, 0}, {0x3b, genI32, 1}, {0x3c, genI64, 0}, {0x3d, genI64, 1}, {0x3e, genI64, 2},
}

// ---- function bodies ----

type genFrame struct {
	kind            byte // 0 function, 2 block, 3 loop, 4 if
	params, results []byte
	height          int
	unreach         bool
}

type genFn struct {
	m      *genModule
	r      genSrc
	ty     genType
	locals []byte // params, then declared user locals
	hidden []byte // loop counters and NaN temporaries
	code   []byte
	stack  []byte
	frames []genFrame
	fuel   int
	tmp    map[byte]uint32
	self   int // function index

	leafDepth int // GC: nesting of constructed leaves
}

func (m *genModule) genBody(i int) []byte {
	ty := m.types[m.funcs[i]]
	f := &genFn{m: m, r: m.r, ty: ty, tmp: map[byte]uint32{}, self: len(m.funcImports) + i}
	f.locals = append(f.locals, ty.params...)
	m.vctx = genCtxDefaultable
	f.locals = append(f.locals, m.valTypes(5)...)
	m.vctx = genCtxAny
	f.fuel = 1 + m.r.intn(m.cfg.MaxOps)
	// Fuel guard: trap when the call budget is exhausted.
	fg := uint32(m.fuel)
	f.op(0x23)
	f.u32(fg)
	f.op(0x45, 0x04, 0x40, 0x00, 0x0b, 0x23)
	f.u32(fg)
	f.op(0x41, 0x01, 0x6b, 0x24)
	f.u32(fg)

	f.frames = append(f.frames, genFrame{kind: 0, results: ty.results})
	f.body()
	f.fixup()
	f.op(0x0b)

	var b []byte
	decl := append(append([]byte(nil), f.locals[len(ty.params):]...), f.hidden...)
	var groups [][2]uint32
	for _, t := range decl {
		if n := len(groups); n > 0 && byte(groups[n-1][1]) == t {
			groups[n-1][0]++
		} else {
			groups = append(groups, [2]uint32{1, uint32(t)})
		}
	}
	b = genU32(b, uint32(len(groups)))
	for _, g := range groups {
		b = genU32(b, g[0])
		b = m.vt(b, byte(g[1]))
	}
	return append(b, f.code...)
}

func (f *genFn) op(b ...byte)   { f.code = append(f.code, b...) }
func (f *genFn) u32(v uint32)   { f.code = genU32(f.code, v) }
func (f *genFn) cur() *genFrame { return &f.frames[len(f.frames)-1] }
func (f *genFn) avail() int     { return len(f.stack) - f.cur().height }
func (f *genFn) push(ts ...byte) {
	f.stack = append(f.stack, ts...)
}
func (f *genFn) pop(n int) { f.stack = f.stack[:len(f.stack)-n] }
func (f *genFn) chance(num, den int) bool {
	return f.r.intn(den) < num
}

func (f *genFn) labelTypes(l int) []byte {
	fr := &f.frames[len(f.frames)-1-l]
	if fr.kind == 3 {
		return fr.params
	}
	return fr.results
}

func (f *genFn) unreachable() {
	c := f.cur()
	f.stack = f.stack[:c.height]
	c.unreach = true
}

func (f *genFn) hiddenLocal(t byte) uint32 {
	f.hidden = append(f.hidden, t)
	return uint32(len(f.locals) + len(f.hidden) - 1)
}

// operands leaves values of types ts on top of the stack, reusing matching
// values already there when reuse is set.
func (f *genFn) operands(ts []byte, reuse bool) {
	j := 0
	if reuse {
		for j = min(len(ts), f.avail()); j > 0; j-- {
			if genEqual(f.stack[len(f.stack)-j:], ts[:j]) {
				break
			}
		}
		if j > 0 && f.chance(1, 8) {
			j = 0
		}
	}
	for _, t := range ts[j:] {
		f.value(t, 1)
	}
}

func (f *genFn) localsOf(t byte) []uint32 {
	var ls []uint32
	for i, lt := range f.locals {
		if lt == t {
			ls = append(ls, uint32(i))
		}
	}
	return ls
}

func (f *genFn) globalsOf(t byte, mut bool) []uint32 {
	var gs []uint32
	for i, g := range f.m.globals {
		if g.t == t && (!mut || g.mut && i != f.m.fuel) {
			gs = append(gs, uint32(i))
		}
	}
	return gs
}

func (f *genFn) tablesOf(t byte) []int {
	var ts []int
	for i, tb := range f.m.tables {
		if tb.elem == t {
			ts = append(ts, i)
		}
	}
	return ts
}

func (f *genFn) emitConst(t byte) {
	r := f.r
	switch t {
	case genI32:
		f.op(0x41)
		f.code = genS32(f.code, int32(genConstI32(r)))
	case genI64:
		f.op(0x42)
		f.code = genS64(f.code, int64(genConstI64(r)))
	case genF32:
		f.op(0x43)
		f.code = binary.LittleEndian.AppendUint32(f.code, genConstF32(r))
	case genF64:
		f.op(0x44)
		f.code = binary.LittleEndian.AppendUint64(f.code, genConstF64(r))
	default:
		f.op(0xd0, t)
	}
	f.push(t)
}

func (f *genFn) i32const(v int32) {
	f.op(0x41)
	f.code = genS32(f.code, v)
	f.push(genI32)
}

func (f *genFn) leaf(t byte) {
	if !genIsBase(t) {
		f.extLeaf(t)
		return
	}
	ls := f.localsOf(t)
	gs := f.globalsOf(t, false)
	if t == genFuncRef && f.chance(1, 2) {
		f.op(0xd2)
		f.u32(uint32(f.r.intn(f.m.numFuncs())))
		f.push(t)
		return
	}
	switch k := f.r.intn(10); {
	case k < 3 && len(ls) > 0:
		f.op(0x20)
		f.u32(ls[f.r.intn(len(ls))])
		f.push(t)
	case k < 4 && len(gs) > 0:
		f.op(0x23)
		f.u32(gs[f.r.intn(len(gs))])
		f.push(t)
	case k < 7 && t == genFuncRef && f.m.numFuncs() > 0:
		f.op(0xd2)
		f.u32(uint32(f.r.intn(f.m.numFuncs())))
		f.push(t)
	default:
		f.emitConst(t)
	}
}

// canon replaces a NaN on top of the stack by the canonical NaN.
func (f *genFn) canon(t byte) {
	if !f.m.cfg.CanonNaN {
		return
	}
	tmp, ok := f.tmp[t]
	if !ok {
		tmp = f.hiddenLocal(t)
		f.tmp[t] = tmp
	}
	f.op(0x22)
	f.u32(tmp)
	if t == genF32 {
		f.op(0x43)
		f.code = binary.LittleEndian.AppendUint32(f.code, 0x7fc00000)
	} else {
		f.op(0x44)
		f.code = binary.LittleEndian.AppendUint64(f.code, 0x7ff8000000000000)
	}
	f.op(0x20)
	f.u32(tmp)
	f.op(0x20)
	f.u32(tmp)
	if t == genF32 {
		f.op(0x5b)
	} else {
		f.op(0x61)
	}
	f.op(0x1b)
}

// value emits code that pushes exactly one value of type t (operands are
// generated fresh, never taken from the stack below).
func (f *genFn) value(t byte, depth int) {
	if depth >= 5 || f.fuel <= 0 || f.chance(1, 3) {
		f.leaf(t)
		return
	}
	f.fuel--
	for tries := 0; tries < 6; tries++ {
		if f.valueKind(t, depth, f.r.intn(20)) {
			return
		}
	}
	f.leaf(t)
}

func (f *genFn) valueKind(t byte, depth int, k int) bool {
	m := f.m
	r := f.r
	if !genIsBase(t) && k >= 15 {
		return f.extValue(t, depth)
	}
	if k >= 18 && m.cfg.extOps() {
		return f.extProduce(t, depth)
	}
	num := genIsNum(t)
	switch {
	case k < 7: // numeric operator
		if !num {
			return false
		}
		f.numOp(genNumByResult[t], false, depth)
		return true
	case k < 9: // load
		if !num || !m.hasMem {
			return false
		}
		var cands []genMemOp
		for _, l := range genLoads {
			if l.t == t {
				cands = append(cands, l)
			}
		}
		f.load(cands[r.intn(len(cands))], depth)
		return true
	case k == 9: // local.tee
		ls := f.localsOf(t)
		if len(ls) == 0 {
			return false
		}
		f.value(t, depth+1)
		f.op(0x22)
		f.u32(ls[r.intn(len(ls))])
		return true
	case k == 10: // select
		f.value(t, depth+1)
		f.value(t, depth+1)
		f.value(genI32, depth+1)
		f.selectOp(t)
		return true
	case k == 11 || k == 12: // block / loop / if with one result
		if len(f.frames) >= 8 {
			return false
		}
		var params []byte
		if f.chance(1, 3) {
			params = f.m.valTypes(2)
			for _, p := range params {
				f.value(p, depth+1)
			}
		}
		kind := byte(2 + r.intn(3))
		if kind == 4 {
			f.value(genI32, depth+1)
		}
		f.block(kind, params, []byte{t})
		return true
	case k == 13: // call returning [t]
		var cands []int
		for fi := 0; fi < m.numFuncs(); fi++ {
			ft := m.funcType(fi)
			if len(ft.results) == 1 && ft.results[0] == t {
				cands = append(cands, fi)
			}
		}
		if len(cands) == 0 {
			return false
		}
		fi := f.callee(cands)
		ft := m.funcType(fi)
		for _, p := range ft.params {
			f.value(p, depth+1)
		}
		f.op(0x10)
		f.u32(uint32(fi))
		f.pop(len(ft.params))
		f.push(t)
		return true
	case k == 14: // call_indirect returning [t]
		tabs := f.tablesOf(genFuncRef)
		if len(tabs) == 0 {
			return false
		}
		var cands []int
		for ti, ft := range m.types {
			if len(ft.results) == 1 && ft.results[0] == t {
				cands = append(cands, ti)
			}
		}
		if len(cands) == 0 {
			return false
		}
		ti := cands[r.intn(len(cands))]
		tab := tabs[r.intn(len(tabs))]
		slot := -1
		for j, x := range m.slots[tab] {
			if x >= 0 && (x < len(m.funcImports) || x > f.self) && f.funcTypeIdx(x) == ti && f.chance(3, 4) {
				slot = j
			}
		}
		for _, p := range m.types[ti].params {
			f.value(p, depth+1)
		}
		if slot >= 0 {
			f.i32const(int32(slot))
		} else {
			f.tableIndex(tab, depth)
		}
		f.op(0x11)
		f.u32(uint32(ti))
		f.u32(uint32(tab))
		f.pop(len(m.types[ti].params) + 1)
		f.push(t)
		return true
	case k < 18: // type-specific
		switch t {
		case genI32:
			return f.i32Special(depth)
		case genFuncRef, genExternRef:
			tabs := f.tablesOf(t)
			if len(tabs) == 0 {
				return false
			}
			tab := tabs[r.intn(len(tabs))]
			f.tableIndex(tab, depth)
			f.op(0x25)
			f.u32(uint32(tab))
			f.pop(1)
			f.push(t)
			return true
		}
		return false
	}
	return false
}

func (f *genFn) i32Special(depth int) bool {
	m := f.m
	r := f.r
	switch r.intn(5) {
	case 0:
		if !m.hasMem {
			return false
		}
		f.op(0x3f, 0x00)
		f.push(genI32)
	case 1:
		if !m.hasMem {
			return false
		}
		f.growDelta(depth)
		f.op(0x40, 0x00)
	case 2:
		if len(m.tables) == 0 {
			return false
		}
		f.op(0xfc, 0x10)
		f.u32(uint32(r.intn(len(m.tables))))
		f.push(genI32)
	case 3:
		if len(m.tables) == 0 {
			return false
		}
		tab := r.intn(len(m.tables))
		f.value(m.tables[tab].elem, depth+1)
		f.growDelta(depth)
		f.op(0xfc, 0x0f)
		f.u32(uint32(tab))
		f.pop(2)
		f.push(genI32)
	case 4:
		rt := genFuncRef
		if f.chance(1, 2) {
			rt = genExternRef
		}
		f.value(rt, depth+1)
		f.op(0xd1)
		f.pop(1)
		f.push(genI32)
	}
	return true
}

func (f *genFn) growDelta(depth int) {
	if f.m.cfg.Bounded || f.chance(3, 4) {
		if f.chance(1, 2) {
			f.i32const(int32(f.r.intn(3)))
		} else {
			f.value(genI32, depth+1)
			f.i32const(3)
			f.op(0x71)
			f.pop(1)
		}
		return
	}
	f.value(genI32, depth+1)
}

func (f *genFn) selectOp(t byte) {
	if t == genExnRef && f.m.cfg.WazeroCompat {
		f.selectExn()
		return
	}
	if t == genFuncRef || t == genExternRef || f.m.isRef(t) || f.chance(1, 4) {
		f.op(0x1c, 0x01)
		f.code = f.m.vt(f.code, t)
	} else {
		f.op(0x1b)
	}
	f.pop(3)
	f.push(t)
}

func (f *genFn) numOp(cands []int, reuse bool, depth int) {
	var op genNumOp
	for tries := 0; ; tries++ {
		op = genNumOps[cands[f.r.intn(len(cands))]]
		if op.flags&genOpTraps == 0 || tries > 3 || f.chance(1, 4) {
			break
		}
	}
	if reuse {
		f.operands(op.params, true)
	} else {
		for _, p := range op.params {
			f.value(p, depth+1)
		}
	}
	if op.code >= 0xfc00 {
		f.op(0xfc)
		f.u32(uint32(op.code & 0xff))
	} else {
		f.op(byte(op.code))
	}
	f.pop(len(op.params))
	f.push(op.result)
	if op.flags&genOpNaN != 0 {
		f.canon(op.result)
	}
}

// addr pushes a memory address, usually in bounds of the initial memory.
func (f *genFn) addr(depth int) {
	r := f.r
	switch k := r.intn(10); {
	case k < 6:
		f.value(genI32, depth+1)
		mask := []int32{0xff, 0x7fff, 0x7fff, 0xfff, 0x7ff0}[r.intn(5)]
		if f.m.memMin == 0 {
			mask = 0xff
		}
		f.i32const(mask)
		f.op(0x71)
		f.pop(1)
	case k < 8:
		f.i32const(int32(r.intn(int(f.m.memMin)*65536 + 1)))
	case k < 9: // right at the end of the initial memory
		f.i32const(int32(int(f.m.memMin)*65536 - r.intn(17)))
	default:
		f.value(genI32, depth+1)
	}
}

// length pushes a small length for bulk operations.
func (f *genFn) length(depth int) {
	if f.chance(2, 3) {
		f.i32const(int32(f.r.intn(40)))
		return
	}
	f.value(genI32, depth+1)
	f.i32const(0x3ff)
	f.op(0x71)
	f.pop(1)
}

func (f *genFn) tableIndex(tab int, depth int) {
	t := f.m.tables[tab]
	if t.min > 0 && f.chance(3, 4) {
		f.i32const(int32(f.r.intn(int(t.min))))
		return
	}
	if f.chance(2, 3) {
		f.i32const(int32(f.r.intn(int(t.min) + 2)))
		return
	}
	f.value(genI32, depth+1)
	f.i32const(15)
	f.op(0x71)
	f.pop(1)
}

func (f *genFn) memarg(maxAlign int) {
	f.u32(uint32(f.r.intn(maxAlign + 1)))
	var off uint32
	switch k := f.r.intn(30); {
	case k < 15:
		off = 0
	case k < 29:
		off = uint32(f.r.intn(64))
	default:
		off = uint32(f.r.intn(70000))
	}
	f.u32(off)
}

func (f *genFn) load(l genMemOp, depth int) {
	f.addr(depth)
	f.op(l.code)
	f.memarg(l.maxAlign)
	f.pop(1)
	f.push(l.t)
}

// ---- statements ----

func (f *genFn) body() {
	for n := 0; f.fuel > 0 && n < 64 && f.r.intn(12) != 0; n++ {
		f.stmt()
	}
}

// fixup makes the stack above the current frame's height equal its
// results.
func (f *genFn) fixup() {
	c := f.cur()
	for f.avail() > 0 {
		have := f.stack[c.height:]
		if len(have) <= len(c.results) && genEqual(have, c.results[:len(have)]) {
			break
		}
		f.op(0x1a)
		f.pop(1)
	}
	for _, t := range c.results[f.avail():] {
		f.value(t, 2)
	}
}

func (f *genFn) blockType(params, results []byte) {
	if len(params) == 0 && len(results) == 0 && f.chance(3, 4) {
		f.op(0x40)
		return
	}
	if len(params) == 0 && len(results) == 1 && f.chance(3, 4) {
		f.code = f.m.vt(f.code, results[0])
		return
	}
	f.code = genS64(f.code, int64(f.m.typeIndex(params, results)))
}

// block emits a block, loop or if whose params (and, for if, condition)
// are on top of the stack.
func (f *genFn) block(kind byte, params, results []byte) {
	params = append([]byte(nil), params...)
	results = append([]byte(nil), results...)
	var cnt uint32
	if kind == 3 {
		cnt = f.hiddenLocal(genI32)
		f.op(0x41)
		f.code = genS32(f.code, int32(1+f.r.intn(4)))
		f.op(0x21)
		f.u32(cnt)
	}
	f.op(kind)
	f.blockType(params, results)
	if kind == 4 {
		f.pop(1)
	}
	f.pop(len(params))
	f.frames = append(f.frames, genFrame{kind: kind, params: params, results: results, height: len(f.stack)})
	f.push(params...)
	if kind == 3 {
		// Guard: trap if re-entered when exhausted, then decrement.
		f.op(0x20)
		f.u32(cnt)
		f.op(0x45, 0x04, 0x40, 0x00, 0x0b, 0x20)
		f.u32(cnt)
		f.op(0x41, 0x01, 0x6b, 0x21)
		f.u32(cnt)
	}
	f.body()
	if kind == 3 {
		f.operands(params, true)
		f.op(0x20)
		f.u32(cnt)
		f.op(0x0d, 0x00)
	}
	f.fixup()
	if kind == 4 && (!genEqual(params, results) || f.chance(1, 2)) {
		f.op(0x05)
		c := f.cur()
		f.stack = f.stack[:c.height]
		c.unreach = false
		f.push(params...)
		f.body()
		f.fixup()
	}
	f.op(0x0b)
	h := f.cur().height
	f.frames = f.frames[:len(f.frames)-1]
	f.stack = f.stack[:h]
	f.push(results...)
}

func (f *genFn) stmt() {
	m := f.m
	r := f.r
	f.fuel--
	if f.avail() > 6 {
		// Consume values.
		switch r.intn(3) {
		case 0:
			f.op(0x1a)
			f.pop(1)
		case 1:
			t := f.stack[len(f.stack)-1]
			if ls := f.localsOf(t); len(ls) > 0 {
				f.op(0x21)
				f.u32(ls[r.intn(len(ls))])
				f.pop(1)
			} else {
				f.op(0x1a)
				f.pop(1)
			}
		default:
			t := f.stack[len(f.stack)-1]
			if cands := f.numConsumers(t); len(cands) > 0 {
				f.numOp(cands, true, 1)
			} else {
				f.op(0x1a)
				f.pop(1)
			}
		}
		return
	}
	if m.cfg.extOps() && f.chance(1, 4) {
		f.extStmt()
		return
	}
	switch k := r.intn(100); {
	case k < 20: // numeric operator, reusing stack values
		var cands []int
		if f.avail() > 0 && f.chance(2, 3) {
			cands = f.numConsumers(f.stack[len(f.stack)-1])
		}
		if len(cands) == 0 {
			cands = genNumByResult[[]byte{genI32, genI64, genF32, genF64}[r.intn(4)]]
		}
		f.numOp(cands, true, 1)
	case k < 30:
		f.memStmt()
	case k < 38:
		f.varStmt()
	case k < 45:
		f.tableStmt()
	case k < 48: // select
		t := m.valType()
		if f.avail() >= 2 && f.stack[len(f.stack)-1] == f.stack[len(f.stack)-2] {
			t = f.stack[len(f.stack)-1]
		}
		f.operands([]byte{t, t}, true)
		f.value(genI32, 1)
		f.selectOp(t)
	case k < 60: // block / loop / if
		if len(f.frames) >= 7 {
			f.value(m.valType(), 1)
			return
		}
		np := 0
		if f.chance(1, 2) {
			np = min(f.avail(), r.intn(3))
		}
		params := append([]byte(nil), f.stack[len(f.stack)-np:]...)
		var results []byte
		if f.chance(1, 4) {
			results = append([]byte(nil), params...)
		} else {
			results = m.valTypes(2)
		}
		kind := byte(2 + r.intn(3))
		if kind == 4 {
			f.value(genI32, 1)
		}
		f.block(kind, params, results)
	case k < 68:
		f.branchStmt()
	case k < 77:
		f.callStmt()
	case k < 82:
		if f.avail() > 0 {
			f.op(0x1a)
			f.pop(1)
		} else {
			f.op(0x01)
		}
	case k < 97:
		f.value(m.valType(), 0)
	case k < 98:
		if f.chance(1, 2) {
			f.op(0x00)
			f.unreachable()
		}
	default:
		f.op(0x01)
	}
}

func (f *genFn) numConsumers(t byte) []int {
	var cands []int
	for i, op := range genNumOps {
		if len(op.params) > 0 && op.params[len(op.params)-1] == t || len(op.params) == 2 && op.params[0] == t {
			cands = append(cands, i)
		}
	}
	return cands
}

func (f *genFn) memStmt() {
	m := f.m
	r := f.r
	if !m.hasMem {
		f.value(genI32, 0)
		return
	}
	n := 20
	if m.memShared {
		n = 34
	}
	switch k := r.intn(n); {
	case k >= 20:
		f.atomicStmt()
	case k < 5:
		f.load(genLoads[r.intn(len(genLoads))], 0)
	case k < 12:
		s := genStores[r.intn(len(genStores))]
		f.addr(0)
		f.value(s.t, 1)
		f.op(s.code)
		f.memarg(s.maxAlign)
		f.pop(2)
	case k < 14:
		f.i32Special(0)
	case k < 16: // memory.fill
		f.addr(0)
		f.value(genI32, 1)
		f.length(0)
		f.op(0xfc, 0x0b, 0x00)
		f.pop(3)
	case k < 18: // memory.copy
		f.addr(0)
		f.addr(0)
		f.length(0)
		f.op(0xfc, 0x0a, 0x00, 0x00)
		f.pop(3)
	case k < 19: // memory.init
		var segs []int
		for i, d := range m.datas {
			if !d.active || !m.cfg.SafeInit {
				segs = append(segs, i)
			}
		}
		if len(segs) == 0 {
			return
		}
		seg := segs[r.intn(len(segs))]
		f.addr(0)
		n := len(m.datas[seg].data)
		src := r.intn(n + 2)
		f.i32const(int32(src))
		f.i32const(int32(r.intn(max(n-src, 0) + 2)))
		f.op(0xfc, 0x08)
		f.u32(uint32(seg))
		f.op(0x00)
		f.pop(3)
	default: // data.drop
		if len(m.datas) == 0 {
			return
		}
		f.op(0xfc, 0x09)
		f.u32(uint32(r.intn(len(m.datas))))
	}
}

func (f *genFn) varStmt() {
	m := f.m
	r := f.r
	switch r.intn(4) {
	case 0, 1: // local.set / local.tee
		var t byte
		if f.avail() > 0 && f.chance(2, 3) {
			t = f.stack[len(f.stack)-1]
		} else {
			t = m.valType()
		}
		ls := f.localsOf(t)
		if len(ls) == 0 {
			if len(f.locals) == 0 {
				f.value(m.valType(), 0)
				return
			}
			t = f.locals[r.intn(len(f.locals))]
			ls = f.localsOf(t)
		}
		f.operands([]byte{t}, true)
		if f.chance(1, 3) {
			f.op(0x22)
			f.u32(ls[r.intn(len(ls))])
		} else {
			f.op(0x21)
			f.u32(ls[r.intn(len(ls))])
			f.pop(1)
		}
	case 2: // global.set
		var t byte
		if f.avail() > 0 && f.chance(2, 3) {
			t = f.stack[len(f.stack)-1]
		} else {
			t = m.valType()
		}
		gs := f.globalsOf(t, true)
		if len(gs) == 0 {
			f.value(t, 0)
			return
		}
		f.operands([]byte{t}, true)
		f.op(0x24)
		f.u32(gs[r.intn(len(gs))])
		f.pop(1)
	default:
		f.leaf(m.valType())
	}
}

func (f *genFn) tableStmt() {
	m := f.m
	r := f.r
	if len(m.tables) == 0 {
		f.value([]byte{genFuncRef, genExternRef}[r.intn(2)], 0)
		return
	}
	tab := r.intn(len(m.tables))
	et := m.tables[tab].elem
	switch r.intn(8) {
	case 0: // table.get
		f.tableIndex(tab, 0)
		f.op(0x25)
		f.u32(uint32(tab))
		f.pop(1)
		f.push(et)
	case 1, 2: // table.set
		f.tableIndex(tab, 0)
		f.value(et, 1)
		f.op(0x26)
		f.u32(uint32(tab))
		f.pop(2)
	case 3: // table.grow / size
		f.i32Special(0)
	case 4: // table.fill
		f.tableIndex(tab, 0)
		f.value(et, 1)
		f.i32const(int32(r.intn(3)))
		f.op(0xfc, 0x11)
		f.u32(uint32(tab))
		f.pop(3)
	case 5: // table.copy
		srcs := f.tablesOf(et)
		src := srcs[r.intn(len(srcs))]
		f.tableIndex(tab, 0)
		f.tableIndex(src, 0)
		f.i32const(int32(r.intn(3)))
		f.op(0xfc, 0x0e)
		f.u32(uint32(tab))
		f.u32(uint32(src))
		f.pop(3)
	case 6: // table.init
		var segs []int
		for i, e := range m.elems {
			if e.t == et && (!m.cfg.SafeInit || e.mode == 1 && e.t == genFuncRef) {
				segs = append(segs, i)
			}
		}
		if len(segs) == 0 {
			return
		}
		seg := segs[r.intn(len(segs))]
		f.tableIndex(tab, 0)
		n := len(m.elems[seg].funcs)
		src := r.intn(n + 2)
		f.i32const(int32(src))
		f.i32const(int32(r.intn(max(n-src, 0) + 2)))
		f.op(0xfc, 0x0c)
		f.u32(uint32(seg))
		f.u32(uint32(tab))
		f.pop(3)
	default: // elem.drop
		if len(m.elems) == 0 {
			return
		}
		f.op(0xfc, 0x0d)
		f.u32(uint32(r.intn(len(m.elems))))
	}
}

func (f *genFn) branchStmt() {
	r := f.r
	l := r.intn(len(f.frames))
	if f.frames[len(f.frames)-1-l].kind == 3 && f.chance(3, 4) {
		l = r.intn(len(f.frames))
	}
	lt := f.labelTypes(l)
	switch r.intn(5) {
	case 0: // br
		f.operands(lt, true)
		f.op(0x0c)
		f.u32(uint32(l))
		f.unreachable()
	case 1, 2: // br_if
		f.operands(lt, true)
		f.value(genI32, 1)
		f.op(0x0d)
		f.u32(uint32(l))
		f.pop(1)
	case 3: // br_table
		var same []int
		for d := range f.frames {
			if genEqual(f.labelTypes(d), lt) {
				same = append(same, d)
			}
		}
		n := r.intn(5)
		f.operands(lt, true)
		if f.chance(1, 2) {
			f.i32const(int32(r.intn(n + 2)))
		} else {
			f.value(genI32, 1)
		}
		f.op(0x0e)
		f.u32(uint32(n))
		for i := 0; i < n; i++ {
			f.u32(uint32(same[r.intn(len(same))]))
		}
		f.u32(uint32(l))
		f.unreachable()
	default: // return
		f.operands(f.ty.results, true)
		f.op(0x0f)
		f.unreachable()
	}
}

func (f *genFn) callStmt() {
	m := f.m
	r := f.r
	tabs := f.tablesOf(genFuncRef)
	if len(tabs) > 0 && f.chance(1, 3) {
		tab := tabs[r.intn(len(tabs))]
		var ti int
		slot, sf, ok := f.slot(tab, nil)
		ok = ok && f.chance(4, 5)
		switch {
		case ok:
			ti = f.funcTypeIdx(sf)
		case f.chance(2, 3):
			ti = f.funcTypeIdx(r.intn(m.numFuncs()))
		default:
			ti = m.anyFuncType()
		}
		ft := m.types[ti]
		f.operands(ft.params, true)
		if ok {
			f.i32const(int32(slot))
		} else {
			f.tableIndex(tab, 0)
		}
		f.op(0x11)
		f.u32(uint32(ti))
		f.u32(uint32(tab))
		f.pop(len(ft.params) + 1)
		f.push(ft.results...)
		return
	}
	fi := f.callee(nil)
	ft := m.funcType(fi)
	f.operands(ft.params, true)
	f.op(0x10)
	f.u32(uint32(fi))
	f.pop(len(ft.params))
	f.push(ft.results...)
}

// callee picks a function from cands (all functions if nil), mostly one
// that cannot recurse back (an import or a later function).
func (f *genFn) callee(cands []int) int {
	if cands == nil {
		for fi := 0; fi < f.m.numFuncs(); fi++ {
			cands = append(cands, fi)
		}
	}
	if f.chance(7, 8) {
		var safe []int
		for _, fi := range cands {
			if fi < len(f.m.funcImports) || fi > f.self {
				safe = append(safe, fi)
			}
		}
		if len(safe) > 0 {
			return safe[f.r.intn(len(safe))]
		}
	}
	return cands[f.r.intn(len(cands))]
}

// slot picks an initialized slot of a funcref table holding a function
// that cannot recurse back; ok=false if there is none.
func (f *genFn) slot(tab int, cands []int) (idx, fi int, ok bool) {
	var good []int
	for j, x := range f.m.slots[tab] {
		if x >= 0 && (x < len(f.m.funcImports) || x > f.self) {
			good = append(good, j)
		}
	}
	if len(good) == 0 {
		return 0, 0, false
	}
	j := good[f.r.intn(len(good))]
	return j, f.m.slots[tab][j], true
}

func (f *genFn) funcTypeIdx(fi int) int {
	if fi < len(f.m.funcImports) {
		return f.m.funcImports[fi]
	}
	return f.m.funcs[fi-len(f.m.funcImports)]
}

// ---- encoding ----

func genU32(b []byte, v uint32) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, c|0x80)
		} else {
			return append(b, c)
		}
	}
}

func genS64(b []byte, v int64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && c&0x40 == 0) || (v == -1 && c&0x40 != 0) {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

func genS32(b []byte, v int32) []byte { return genS64(b, int64(v)) }

func genName(b []byte, s string) []byte {
	b = genU32(b, uint32(len(s)))
	return append(b, s...)
}

func genLimits(b []byte, min, max uint32, hasMax bool) []byte {
	if hasMax {
		b = append(b, 1)
		b = genU32(b, min)
		return genU32(b, max)
	}
	b = append(b, 0)
	return genU32(b, min)
}

// memLimits appends the memory's limits (flag 3 for a shared memory).
func (m *genModule) memLimits(b []byte) []byte {
	n := len(b)
	b = genLimits(b, m.memMin, m.memMax, m.memHasMax)
	if m.memShared {
		b[n] |= 2
	}
	return b
}

// genAtomicShapes is the (log2 size, value type) of the 7 members of each
// group of atomic opcodes: i32, i64, i32 8u, i32 16u, i64 8u, i64 16u,
// i64 32u.
var genAtomicShapes = [7]struct {
	log2 uint32
	t    byte
}{{2, genI32}, {3, genI64}, {0, genI32}, {1, genI32}, {0, genI64}, {1, genI64}, {2, genI64}}

// atomicAddr pushes an address for an access of 1<<log2 bytes, usually
// aligned.
func (f *genFn) atomicAddr(log2 uint32) {
	f.addr(0)
	if log2 > 0 && f.chance(7, 8) {
		f.i32const(^int32(1<<log2 - 1))
		f.op(0x71)
		f.pop(1)
	}
}

// atomicOp emits the 0xfe-prefixed opcode sub with its memarg (natural
// alignment, usually an aligned offset).
func (f *genFn) atomicOp(sub, log2 uint32) {
	f.op(0xfe)
	f.u32(sub)
	f.u32(log2)
	var off uint32
	switch k := f.r.intn(10); {
	case k < 6:
	case k < 9:
		off = uint32(f.r.intn(16)) << log2
	default:
		off = uint32(f.r.intn(70000))
	}
	f.u32(off)
}

// atomicStmt emits one atomic instruction (shared memories only).
func (f *genFn) atomicStmt() {
	r := f.r
	i := r.intn(7)
	sh := genAtomicShapes[i]
	switch k := r.intn(14); {
	case k < 3: // load
		f.atomicAddr(sh.log2)
		f.atomicOp(0x10+uint32(i), sh.log2)
		f.pop(1)
		f.push(sh.t)
	case k < 5: // store
		f.atomicAddr(sh.log2)
		f.value(sh.t, 1)
		f.atomicOp(0x17+uint32(i), sh.log2)
		f.pop(2)
	case k < 9: // rmw add/sub/and/or/xor/xchg
		f.atomicAddr(sh.log2)
		f.value(sh.t, 1)
		f.atomicOp(0x1e+uint32(7*r.intn(6)+i), sh.log2)
		f.pop(2)
		f.push(sh.t)
	case k < 11: // cmpxchg
		f.atomicAddr(sh.log2)
		f.value(sh.t, 1)
		f.value(sh.t, 1)
		f.atomicOp(0x48+uint32(i), sh.log2)
		f.pop(3)
		f.push(sh.t)
	case k < 12: // memory.atomic.notify
		f.atomicAddr(2)
		f.value(genI32, 1)
		f.atomicOp(0, 2)
		f.pop(2)
		f.push(genI32)
	case k < 13: // memory.atomic.wait32/64 with a short timeout
		w := uint32(r.intn(2))
		t := []byte{genI32, genI64}[w]
		f.atomicAddr(2 + w)
		f.value(t, 1)
		f.op(0x42)
		f.code = genS64(f.code, int64([]int{0, 0, 1, 1000}[r.intn(4)]))
		f.push(genI64)
		f.atomicOp(1+w, 2+w)
		f.pop(3)
		f.push(genI32)
	default: // atomic.fence
		f.op(0xfe, 0x03, 0x00)
	}
}

func genSection(out []byte, id byte, body []byte) []byte {
	out = append(out, id)
	out = genU32(out, uint32(len(body)))
	return append(out, body...)
}

func (m *genModule) encode() []byte {
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	var b []byte
	// Types.
	b = genU32(nil, uint32(m.typeEntries()))
	for i, t := range m.types {
		if t.gc != nil {
			b = m.gcTypeEnc(b, i)
			continue
		}
		b = append(b, 0x60)
		b = genU32(b, uint32(len(t.params)))
		for _, vt := range t.params {
			b = m.vt(b, vt)
		}
		b = genU32(b, uint32(len(t.results)))
		for _, vt := range t.results {
			b = m.vt(b, vt)
		}
	}
	out = genSection(out, 1, b)
	// Imports.
	var imps [][]byte
	for i, ti := range m.funcImports {
		e := genName(genName(nil, "env"), "h"+strconv.Itoa(i))
		e = append(e, 0)
		imps = append(imps, genU32(e, uint32(ti)))
	}
	if len(m.tables) > 0 && m.tables[0].imported {
		t := m.tables[0]
		e := genName(genName(nil, "env"), "table")
		e = append(e, 1, t.elem)
		imps = append(imps, genLimits(e, t.min, t.max, t.hasMax))
	}
	if m.hasMem && m.memImported {
		e := genName(genName(nil, "env"), "memory")
		e = append(e, 2)
		imps = append(imps, m.memLimits(e))
	}
	for i, g := range m.globals {
		if g.imported {
			e := genName(genName(nil, "env"), "g"+strconv.Itoa(i))
			mut := byte(0)
			if g.mut {
				mut = 1
			}
			imps = append(imps, append(e, 3, g.t, mut))
		}
	}
	if len(imps) > 0 {
		b = genU32(nil, uint32(len(imps)))
		for _, e := range imps {
			b = append(b, e...)
		}
		out = genSection(out, 2, b)
	}
	// Functions.
	b = genU32(nil, uint32(len(m.funcs)+len(m.wraps)))
	for _, ti := range m.funcs {
		b = genU32(b, uint32(ti))
	}
	b = m.wrapFuncs(b)
	out = genSection(out, 3, b)
	// Tables.
	var tabs [][]byte
	for _, t := range m.tables {
		if !t.imported {
			tabs = append(tabs, genLimits([]byte{t.elem}, t.min, t.max, t.hasMax))
		}
	}
	if len(tabs) > 0 {
		b = genU32(nil, uint32(len(tabs)))
		for _, e := range tabs {
			b = append(b, e...)
		}
		out = genSection(out, 4, b)
	}
	// Memory.
	if m.hasMem && !m.memImported {
		out = genSection(out, 5, m.memLimits([]byte{1}))
	}
	// Tags.
	if len(m.tags) > 0 {
		b = genU32(nil, uint32(len(m.tags)))
		for _, ti := range m.tags {
			b = genU32(append(b, 0), uint32(ti))
		}
		out = genSection(out, 13, b)
	}
	// Globals.
	var gls [][]byte
	for _, g := range m.globals {
		if g.imported {
			continue
		}
		mut := byte(0)
		if g.mut {
			mut = 1
		}
		e := append(m.vt(nil, g.t), mut)
		e = append(e, g.init...)
		gls = append(gls, append(e, 0x0b))
	}
	if len(gls) > 0 {
		b = genU32(nil, uint32(len(gls)))
		for _, e := range gls {
			b = append(b, e...)
		}
		out = genSection(out, 6, b)
	}
	// Exports.
	var exps [][]byte
	for i := range m.funcs {
		if m.cfg.Wrap {
			break
		}
		e := append(genName(nil, "f"+strconv.Itoa(i)), 0)
		exps = append(exps, genU32(e, uint32(len(m.funcImports)+i)))
	}
	exps = m.extExports(exps)
	if m.hasMem {
		exps = append(exps, append(genName(nil, "mem"), 2, 0))
	}
	for i, g := range m.globals {
		name := "g" + strconv.Itoa(i)
		if i == m.fuel {
			name = "fuel"
		} else if g.imported || !m.jsGlobal(g.t) {
			continue
		}
		exps = append(exps, genU32(append(genName(nil, name), 3), uint32(i)))
	}
	b = genU32(nil, uint32(len(exps)))
	for _, e := range exps {
		b = append(b, e...)
	}
	out = genSection(out, 7, b)
	// Start.
	if m.start >= 0 {
		out = genSection(out, 8, genU32(nil, uint32(m.start)))
	}
	// Elements.
	if len(m.elems) > 0 {
		b = genU32(nil, uint32(len(m.elems)))
		for _, e := range m.elems {
			b = append(b, e.flags)
			if e.mode == 0 {
				if e.flags&2 != 0 {
					b = genU32(b, uint32(e.table))
				}
				b = append(b, 0x41)
				b = genS32(b, int32(e.offset))
				b = append(b, 0x0b)
			}
			if e.flags&3 != 0 {
				if e.exprs {
					b = append(b, e.t)
				} else {
					b = append(b, 0x00)
				}
			}
			b = genU32(b, uint32(len(e.funcs)))
			for _, fi := range e.funcs {
				switch {
				case !e.exprs:
					b = genU32(b, uint32(fi))
				case fi < 0:
					b = append(b, 0xd0, e.t, 0x0b)
				default:
					b = append(b, 0xd2)
					b = genU32(b, uint32(fi))
					b = append(b, 0x0b)
				}
			}
		}
		out = genSection(out, 9, b)
	}
	// Data count.
	if len(m.datas) > 0 {
		out = genSection(out, 12, genU32(nil, uint32(len(m.datas))))
	}
	// Code.
	b = genU32(nil, uint32(len(m.bodies)+len(m.wraps)))
	for _, body := range append(m.bodies[:len(m.bodies):len(m.bodies)], m.wraps...) {
		b = genU32(b, uint32(len(body)))
		b = append(b, body...)
	}
	out = genSection(out, 10, b)
	// Data.
	if len(m.datas) > 0 {
		b = genU32(nil, uint32(len(m.datas)))
		for _, d := range m.datas {
			b = append(b, d.flag)
			if d.flag == 2 {
				b = append(b, 0)
			}
			if d.active {
				b = append(b, 0x41)
				b = genS32(b, int32(d.offset))
				b = append(b, 0x0b)
			}
			b = genU32(b, uint32(len(d.data)))
			b = append(b, d.data...)
		}
		out = genSection(out, 11, b)
	}
	return out
}
