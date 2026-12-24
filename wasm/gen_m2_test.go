package wasm

// Generator support for the post-2.0 proposals (exception handling, legacy
// exception handling, tail calls, typed function references, extended
// constant expressions), and the wrapper exports of differential runs.
// SIMD is in gen_simd_test.go. Like gen_test.go this file uses none of
// package wasm's identifiers, so differential drivers can copy it.
//
// Extended value types: the generator keeps value types as bytes. Numeric
// types, v128 and the nullable abstract reference types use their binary
// shorthand byte (exnref 0x69...); every other reference type (non-null,
// or with a concrete heap type) gets a code in 0x00..0x3f, an index into
// genModule.refs. m.vt encodes a code as a value type.

import "strconv"

const (
	genV128   byte = 0x7b
	genExnRef byte = 0x69

	genCtxAny         = 0 // any value type
	genCtxDefaultable = 1 // locals, globals: no non-null references
	genCtxPlain       = 2 // imports: the six WebAssembly 2.0 types minus v128

	genMaxRefs = 0x40
)

// genRef is an extended reference type.
type genRef struct {
	null bool
	heap int32 // >= 0: type index; < 0: minus the abstract heap type byte
}

func (c genConfig) extTypes() bool { return c.SIMD || c.EH || c.TypedRefs || c.GC }
func (c genConfig) extOps() bool   { return c.extTypes() || c.LegacyEH || c.TailCall }

// normalize resolves feature dependencies.
func (c genConfig) normalize() genConfig {
	if c.LegacyEH {
		c.EH = false
	}
	if !c.SIMD {
		c.RelaxedSIMD = false
	}
	if c.GC {
		c.TypedRefs = true
	}
	return c
}

func genIsNum(t byte) bool { return t >= genF64 && t <= genI32 }

func genIsBase(t byte) bool { return genIsNum(t) || t == genFuncRef || t == genExternRef }

func (m *genModule) isRef(t byte) bool { return t < genMaxRefs || t >= genExnRef && t <= 0x74 }

func (m *genModule) nullable(t byte) bool {
	if t < genMaxRefs {
		return m.refs[t].null
	}
	return true
}

func (m *genModule) defaultable(t byte) bool { return !m.isRef(t) || m.nullable(t) }

// heapOf returns the heap type of reference type t.
func (m *genModule) heapOf(t byte) int32 {
	if t < genMaxRefs {
		return m.refs[t].heap
	}
	return -int32(t)
}

// refCode returns the code of (ref null? heap); ok=false if the code table
// is full.
func (m *genModule) refCode(null bool, heap int32) (byte, bool) {
	if null && heap < 0 {
		return byte(-heap), true
	}
	for i, r := range m.refs {
		if r.null == null && r.heap == heap {
			return byte(i), true
		}
	}
	if len(m.refs) >= genMaxRefs {
		return 0, false
	}
	m.refs = append(m.refs, genRef{null: null, heap: heap})
	return byte(len(m.refs) - 1), true
}

// nullableOf returns the nullable version of reference type t.
func (m *genModule) nullableOf(t byte) (byte, bool) {
	if m.nullable(t) {
		return t, true
	}
	return m.refCode(true, m.heapOf(t))
}

// topOf returns the nullable top type of t's hierarchy (a shorthand byte).
func (m *genModule) topOf(t byte) byte {
	h := m.heapOf(t)
	switch {
	case h >= 0 && m.types[h].gc == nil || h == -0x70 || h == -0x73:
		return genFuncRef
	case h == -0x6f || h == -0x72:
		return genExternRef
	case h == -0x69 || h == -0x74:
		return genExnRef
	}
	return 0x6e // anyref
}

func genHeap(b []byte, heap int32) []byte {
	if heap < 0 {
		return append(b, byte(-heap))
	}
	return genS64(b, int64(heap))
}

// vt appends the encoding of value type t.
func (m *genModule) vt(b []byte, t byte) []byte {
	if t >= genMaxRefs {
		return append(b, t)
	}
	r := m.refs[t]
	if r.null {
		b = append(b, 0x63)
	} else {
		b = append(b, 0x64)
	}
	return genHeap(b, r.heap)
}

// funcOfHeap picks a function whose reference has heap type heap.
func (m *genModule) funcOfHeap(heap int32) (int, bool) {
	if m.numFuncs() == 0 {
		return 0, false
	}
	if heap == -0x70 {
		return m.r.intn(m.numFuncs()), true
	}
	if heap < 0 {
		return 0, false
	}
	var cands []int
	for fi := 0; fi < m.numFuncs(); fi++ {
		ti := m.funcImports
		var t int
		if fi < len(ti) {
			t = ti[fi]
		} else {
			t = m.funcs[fi-len(ti)]
		}
		if t == int(heap) {
			cands = append(cands, fi)
		}
	}
	if len(cands) == 0 {
		return 0, false
	}
	return cands[m.r.intn(len(cands))], true
}

// extValType picks an extended value type allowed in the current context.
func (m *genModule) extValType() (byte, bool) {
	def := m.vctx == genCtxDefaultable
	var w [6]int
	if m.cfg.SIMD {
		w[0] = 4
	}
	if m.cfg.EH {
		w[1] = 1
	}
	if m.cfg.TypedRefs {
		if len(m.types) > 0 {
			w[2] = 4
		}
		if !def {
			w[3] = 1
		}
		if !m.cfg.WazeroCompat {
			w[4] = 1
		}
	}
	if m.cfg.GC && m.ngc > 0 {
		w[5] = 5
	}
	total := 0
	for _, x := range w {
		total += x
	}
	if total == 0 {
		return 0, false
	}
	k := m.r.intn(total)
	i := 0
	for ; k >= w[i]; i++ {
		k -= w[i]
	}
	switch i {
	case 0:
		return genV128, true
	case 1:
		return genExnRef, true
	case 2:
		null := def || m.chance(2, 3)
		return m.refCode(null, int32(m.funcTypeOrAny()))
	case 3:
		return m.refCode(false, -0x70) // (ref func)
	case 5:
		return m.gcValType(def), true
	}
	return 0x73, true // nullfuncref
}

// funcTypeOrAny picks the type of an existing function (so ref.func can
// make a non-null reference of it), or any type.
func (m *genModule) funcTypeOrAny() int {
	if fs := append(append([]int(nil), m.funcImports...), m.funcs...); len(fs) > 0 && m.chance(15, 16) {
		return fs[m.r.intn(len(fs))]
	}
	return m.anyFuncType()
}

// anyFuncType picks a function type (GC types come first in the type
// section; without GC this is one draw over all types).
func (m *genModule) anyFuncType() int {
	return m.ngc + m.r.intn(len(m.types)-m.ngc)
}

// extConstExpr is the constant initializer of a defaultable extended type.
func (m *genModule) extConstExpr(t byte) []byte {
	if t == genV128 {
		return append([]byte{0xfd, 0x0c}, genV128Const(m.r)...)
	}
	h := m.heapOf(t)
	if m.isGCHeap(t) {
		return m.gcConstExpr(t)
	}
	if fi, ok := m.funcOfHeap(h); ok && m.chance(1, 2) {
		return genU32([]byte{0xd2}, uint32(fi))
	}
	return genHeap([]byte{0xd0}, h)
}

// extConstArith is an extended-const i32/i64 initializer: (a op b) op' c.
func (m *genModule) extConstArith(t byte) []byte {
	var b []byte
	k := func() {
		if t == genI32 {
			b = genS32(append(b, 0x41), int32(genConstI32(m.r)))
		} else {
			b = genS64(append(b, 0x42), int64(genConstI64(m.r)))
		}
	}
	ops := []byte{0x6a, 0x6b, 0x6c} // i32 add sub mul
	if t == genI64 {
		ops = []byte{0x7c, 0x7d, 0x7e}
	}
	k()
	for i, n := 0, 1+m.r.intn(2); i < n; i++ {
		k()
		b = append(b, ops[m.r.intn(3)])
	}
	return b
}

func (m *genModule) buildTags() {
	for i, n := 0, 1+m.r.intn(4); i < n; i++ {
		ps := m.valTypes(3)
		if m.cfg.WazeroCompat {
			// wazero v1.12 panics catching an exception with a v128
			// payload.
			for j, p := range ps {
				if p == genV128 {
					ps[j] = genI64
				}
			}
		}
		m.tags = append(m.tags, m.typeIndex(ps, nil))
	}
}

// ---- function bodies ----

// open pushes a frame whose params are on top of the stack (the opcode and
// block type are already emitted).
func (f *genFn) open(kind byte, params, results []byte) {
	params = append([]byte(nil), params...)
	results = append([]byte(nil), results...)
	f.pop(len(params))
	f.frames = append(f.frames, genFrame{kind: kind, params: params, results: results, height: len(f.stack)})
	f.push(params...)
}

// close ends the current frame (after a fixup unless the frame is
// unreachable here) and pushes its results.
func (f *genFn) close(fix bool) {
	if fix {
		f.fixup()
	}
	f.op(0x0b)
	c := f.cur()
	h, res := c.height, c.results
	f.frames = f.frames[:len(f.frames)-1]
	f.stack = f.stack[:h]
	f.push(res...)
}

func (f *genFn) extLeaf(t byte) {
	m := f.m
	if t == genV128 {
		f.simdLeaf()
		return
	}
	if m.isGCHeap(t) {
		f.gcLeaf(t)
		return
	}
	ls := f.localsOf(t)
	gs := f.globalsOf(t, false)
	k := f.r.intn(10)
	h := m.heapOf(t)
	if k < 5 {
		if fi, ok := m.funcOfHeap(h); ok {
			f.op(0xd2)
			f.u32(uint32(fi))
			f.push(t)
			return
		}
	}
	switch {
	case k < 3 && len(ls) > 0:
		f.op(0x20)
		f.u32(ls[f.r.intn(len(ls))])
		f.push(t)
		return
	case k < 4 && len(gs) > 0:
		f.op(0x23)
		f.u32(gs[f.r.intn(len(gs))])
		f.push(t)
		return
	}
	if k < 9 || !m.nullable(t) {
		if fi, ok := m.funcOfHeap(h); ok {
			f.op(0xd2)
			f.u32(uint32(fi))
			f.push(t)
			return
		}
	}
	f.code = genHeap(append(f.code, 0xd0), h)
	if !m.nullable(t) {
		f.op(0xd4) // ref.as_non_null: traps
	}
	f.push(t)
}

// extValue pushes a value of extended type t.
func (f *genFn) extValue(t byte, depth int) bool {
	m := f.m
	switch {
	case t == genV128:
		return f.simdValue(depth)
	case t == genExnRef && f.r.intn(2) == 0:
		return f.exnValue(depth)
	case m.isGCHeap(t) && f.r.intn(3) != 0:
		if f.gcValue(t, depth) {
			return true
		}
	}
	switch f.r.intn(4) {
	case 0: // ref.as_non_null
		if m.nullable(t) {
			return false
		}
		nt, ok := m.nullableOf(t)
		if !ok {
			return false
		}
		f.value(nt, depth+1)
		f.op(0xd4)
		f.pop(1)
		f.push(t)
		return true
	case 1: // block (result t) (br_on_non_null 0 (value nullable)) (value t) end
		if len(f.frames) >= 8 || !m.cfg.TypedRefs {
			return false
		}
		nt, ok := m.nullableOf(t)
		if !ok {
			return false
		}
		f.op(0x02)
		f.blockType(nil, []byte{t})
		f.open(2, nil, []byte{t})
		f.value(nt, depth+1)
		f.op(0xd6, 0x00)
		f.pop(1)
		f.value(t, depth+1)
		f.close(false)
		return true
	}
	return f.extProduce(t, depth)
}

// extProduce pushes a value of type t (any type) with an M2 instruction.
func (f *genFn) extProduce(t byte, depth int) bool {
	m := f.m
	cfg := m.cfg
	var w [7]int
	if cfg.TypedRefs {
		w[0] = 3
	}
	if cfg.GC && m.ngc > 0 && genIsBase(t) {
		w[6] = 3
	}
	if cfg.SIMD && genIsNum(t) {
		w[1] = 3
	}
	if cfg.EH && len(f.frames) < 8 {
		w[2] = 2
	}
	if cfg.LegacyEH && len(f.frames) < 8 {
		w[3] = 2
	}
	if t == genI32 && (cfg.TypedRefs || cfg.EH) {
		w[4] = 1
	}
	total := 0
	for _, x := range w {
		total += x
	}
	if total == 0 {
		return false
	}
	k := f.r.intn(total)
	i := 0
	for ; k >= w[i]; i++ {
		k -= w[i]
	}
	switch i {
	case 0: // call_ref returning [t]
		var cands, withFunc []int
		for ti, ft := range m.types {
			if ft.gc == nil && len(ft.results) == 1 && ft.results[0] == t {
				cands = append(cands, ti)
				if _, ok := m.funcOfHeap(int32(ti)); ok {
					withFunc = append(withFunc, ti)
				}
			}
		}
		if len(withFunc) > 0 || f.chance(1, 8) {
			cands = withFunc
		}
		if len(cands) == 0 {
			return false
		}
		ti := cands[f.r.intn(len(cands))]
		rt, ok := m.refCode(f.chance(2, 3), int32(ti))
		if !ok {
			return false
		}
		for _, p := range m.types[ti].params {
			f.value(p, depth+1)
		}
		f.calleeRef(rt, depth)
		f.op(0x14)
		f.u32(uint32(ti))
		f.pop(len(m.types[ti].params) + 1)
		f.push(t)
		return true
	case 1:
		return f.simdExtract(t, depth)
	case 2:
		f.tryTable(nil, []byte{t}, nil)
		return true
	case 3:
		f.legacyTry(nil, []byte{t})
		return true
	case 6:
		return f.gcProduce(t, depth)
	case 4: // ref.is_null of an M2 reference
		rt, ok := m.extValType()
		if !ok || !m.isRef(rt) {
			return false
		}
		f.value(rt, depth+1)
		f.op(0xd1)
		f.pop(1)
		f.push(genI32)
		return true
	}
	return false
}

// exnValue pushes an exnref made by catching a thrown exception:
// block (result exnref) try_table (catch_all_ref 0) ... end ref.null exn end.
func (f *genFn) exnValue(depth int) bool {
	m := f.m
	if !m.cfg.EH || len(m.tags) == 0 || len(f.frames) >= 7 {
		return false
	}
	f.op(0x02, genExnRef)
	f.open(2, nil, []byte{genExnRef})
	f.op(0x1f, 0x40)
	// catch_ref of a tag without params, or catch_all_ref, to label 0.
	var cl []byte
	tag := f.r.intn(len(m.tags))
	if len(m.types[m.tags[tag]].params) == 0 && f.chance(1, 2) {
		cl = genU32(append(cl, 0x01), uint32(tag))
		cl = append(cl, 0x00)
	} else {
		cl = append(cl, 0x03, 0x00)
	}
	f.code = genU32(f.code, 1)
	f.code = append(f.code, cl...)
	f.open(0x1f, nil, nil)
	if f.chance(3, 4) {
		f.throwTag(f.r.intn(len(m.tags)), depth)
	} else {
		f.body()
	}
	f.close(true)
	f.code = genHeap(append(f.code, 0xd0), -0x69)
	f.push(genExnRef)
	f.close(false)
	return true
}

// calleeRef pushes the function reference operand of call_ref (type rt):
// mostly a ref.func of a function of that type, so that few calls trap.
func (f *genFn) calleeRef(rt byte, depth int) {
	if fi, ok := f.m.funcOfHeap(f.m.heapOf(rt)); ok && f.chance(3, 4) {
		f.op(0xd2)
		f.u32(uint32(fi))
		f.push(rt)
		return
	}
	f.value(rt, depth+1)
}

// throwTag throws tag with fresh operands.
func (f *genFn) throwTag(tag int, depth int) {
	ps := f.m.types[f.m.tags[tag]].params
	for _, p := range ps {
		f.value(p, depth+1)
	}
	f.op(0x08)
	f.u32(uint32(tag))
	f.pop(len(ps))
	f.unreachable()
}

// catchClauses returns up to max encoded try_table catch clauses whose
// labels (relative to the try_table's enclosing frames) accept the caught
// values; n is their count.
func (f *genFn) catchClauses(max int) (cl []byte, n int) {
	m := f.m
	for i, k := 0, f.r.intn(max+1); i < k; i++ {
		kind := byte(f.r.intn(4))
		l := f.r.intn(len(f.frames))
		lt := f.labelTypes(l)
		switch kind {
		case 0, 1:
			want := lt
			if kind == 1 {
				if len(lt) == 0 || lt[len(lt)-1] != genExnRef {
					continue
				}
				want = lt[:len(lt)-1]
			}
			var tags []int
			for ti, tt := range m.tags {
				if genEqual(m.types[tt].params, want) {
					tags = append(tags, ti)
				}
			}
			if len(tags) == 0 {
				continue
			}
			cl = genU32(append(cl, kind), uint32(tags[f.r.intn(len(tags))]))
		case 2:
			if len(lt) != 0 {
				continue
			}
			cl = append(cl, kind)
		default:
			if len(lt) != 1 || lt[0] != genExnRef {
				continue
			}
			cl = append(cl, kind)
		}
		cl = genU32(cl, uint32(l))
		n++
	}
	return cl, n
}

// tryTable emits a try_table whose params are on the stack; pre is an
// encoded clause to put first (counted in the clause vector).
func (f *genFn) tryTable(params, results []byte, pre []byte) {
	cl, n := f.catchClauses(3)
	if pre != nil {
		cl = append(append([]byte(nil), pre...), cl...)
		n++
	}
	f.op(0x1f)
	f.blockType(params, results)
	f.u32(uint32(n))
	f.code = append(f.code, cl...)
	f.open(0x1f, params, results)
	f.body()
	f.close(true)
}

// handlerStmt emits a try_table with a catch clause to a handler block:
// block $out (result R) block $h (result H) try_table (result R)
// (catch.. $h) ... end br $out end ...handler code... end.
func (f *genFn) handlerStmt() {
	m := f.m
	if len(f.frames) > 5 || len(m.tags) == 0 {
		f.value(m.valType(), 0)
		return
	}
	R := m.valTypes(2)
	tag := f.r.intn(len(m.tags))
	kind := byte(f.r.intn(4))
	var H []byte
	switch kind {
	case 0:
		H = m.types[m.tags[tag]].params
	case 1:
		H = append(append([]byte(nil), m.types[m.tags[tag]].params...), genExnRef)
	case 3:
		H = []byte{genExnRef}
	}
	f.op(0x02)
	f.blockType(nil, R)
	f.open(2, nil, R)
	f.op(0x02)
	f.blockType(nil, H)
	f.open(2, nil, H)
	pre := []byte{kind}
	if kind < 2 {
		pre = genU32(pre, uint32(tag))
	}
	pre = append(pre, 0x00)
	f.tryTable(nil, R, pre)
	f.op(0x0c, 0x01)
	f.unreachable()
	f.close(false)
	f.body()
	f.close(true)
}

// legacyTry emits try ... (catch $t ...)* (catch_all ...)? end, or
// try ... delegate l; params are on the stack.
func (f *genFn) legacyTry(params, results []byte) {
	m := f.m
	f.op(0x06)
	f.blockType(params, results)
	f.open(6, params, results)
	f.body()
	f.fixup()
	if f.chance(1, 4) {
		// delegate l: l counts the frames enclosing the try (the
		// function's own frame included).
		f.op(0x18)
		f.u32(uint32(f.r.intn(len(f.frames) - 1)))
		c := f.cur()
		h, res := c.height, c.results
		f.frames = f.frames[:len(f.frames)-1]
		f.stack = f.stack[:h]
		f.push(res...)
		return
	}
	for i, n := 0, f.r.intn(3); i < n && len(m.tags) > 0; i++ {
		tag := f.r.intn(len(m.tags))
		f.op(0x07)
		f.u32(uint32(tag))
		c := f.cur()
		f.stack = f.stack[:c.height]
		c.unreach = false
		c.kind = 7
		f.push(m.types[m.tags[tag]].params...)
		f.body()
		f.fixup()
	}
	if f.chance(1, 2) {
		f.op(0x19)
		c := f.cur()
		f.stack = f.stack[:c.height]
		c.unreach = false
		c.kind = 7
		f.body()
		f.fixup()
	}
	f.close(false)
}

func (f *genFn) extStmt() {
	m := f.m
	cfg := m.cfg
	var w [13]int
	if cfg.EH && len(m.tags) > 0 {
		w[0], w[1], w[2], w[3] = 1, 3, 3, 1
	}
	if cfg.LegacyEH && len(m.tags) > 0 {
		w[4], w[5] = 4, 1
		for _, fr := range f.frames {
			if fr.kind == 7 {
				w[6] = 2
			}
		}
	}
	if cfg.TailCall {
		w[7] = 2
	}
	if cfg.TypedRefs {
		w[8], w[9], w[10] = 2, 2, 1
	}
	if cfg.SIMD {
		w[11] = 5
	}
	if cfg.GC && m.ngc > 0 {
		w[12] = 5
	}
	total := 0
	for _, x := range w {
		total += x
	}
	if total == 0 {
		f.value(m.valType(), 0)
		return
	}
	k := f.r.intn(total)
	i := 0
	for ; k >= w[i]; i++ {
		k -= w[i]
	}
	r := f.r
	switch i {
	case 0, 5: // throw
		tag := r.intn(len(m.tags))
		ps := m.types[m.tags[tag]].params
		f.operands(ps, true)
		f.op(0x08)
		f.u32(uint32(tag))
		f.pop(len(ps))
		f.unreachable()
	case 1, 4: // try_table / legacy try, as a block statement
		if len(f.frames) >= 7 {
			f.value(m.valType(), 0)
			return
		}
		np := 0
		if f.chance(1, 3) {
			np = min(f.avail(), r.intn(3))
		}
		params := append([]byte(nil), f.stack[len(f.stack)-np:]...)
		results := m.valTypes(2)
		if i == 1 {
			f.tryTable(params, results, nil)
		} else {
			f.legacyTry(params, results)
		}
	case 2:
		f.handlerStmt()
	case 3: // throw_ref
		if !(f.chance(2, 3) && f.exnValue(1)) {
			f.operands([]byte{genExnRef}, true)
		}
		f.op(0x0a)
		f.pop(1)
		f.unreachable()
	case 6: // rethrow
		var ls []int
		for l := range f.frames {
			if f.frames[len(f.frames)-1-l].kind == 7 {
				ls = append(ls, l)
			}
		}
		f.op(0x09)
		f.u32(uint32(ls[r.intn(len(ls))]))
		f.unreachable()
	case 7:
		f.tailCall()
	case 8: // call_ref
		ti := m.funcTypeOrAny()
		rt, ok := m.refCode(f.chance(2, 3), int32(ti))
		if !ok {
			return
		}
		ft := m.types[ti]
		f.operands(ft.params, true)
		f.calleeRef(rt, 0)
		f.op(0x14)
		f.u32(uint32(ti))
		f.pop(len(ft.params) + 1)
		f.push(ft.results...)
	case 9: // br_on_null
		l := r.intn(len(f.frames))
		lt := f.labelTypes(l)
		rt := []byte{genFuncRef, genExternRef}[r.intn(2)]
		if t, ok := m.extValType(); ok && m.isRef(t) {
			rt, _ = m.nullableOf(t)
			if !m.isRef(rt) {
				rt = genFuncRef
			}
		}
		f.operands(lt, true)
		f.value(rt, 1)
		f.op(0xd5)
		f.u32(uint32(l))
		f.pop(1)
		if nn, ok := m.refCode(false, m.heapOf(rt)); ok {
			rt = nn
		}
		f.push(rt)
	case 10: // br_on_non_null to a label whose last type is a reference
		var ls []int
		for l := range f.frames {
			lt := f.labelTypes(l)
			if len(lt) > 0 && m.isRef(lt[len(lt)-1]) {
				ls = append(ls, l)
			}
		}
		if len(ls) == 0 {
			f.value(m.valType(), 0)
			return
		}
		l := ls[r.intn(len(ls))]
		lt := f.labelTypes(l)
		nt, ok := m.nullableOf(lt[len(lt)-1])
		if !ok {
			return
		}
		f.operands(lt[:len(lt)-1], true)
		f.value(nt, 1)
		f.op(0xd6)
		f.u32(uint32(l))
		f.pop(1)
	case 11:
		f.simdStmt()
	default:
		f.gcStmt()
	}
}

// tailCall emits return_call, return_call_indirect or return_call_ref to a
// function whose results equal the current function's.
func (f *genFn) tailCall() {
	m := f.m
	r := f.r
	res := f.ty.results
	switch r.intn(3) {
	case 0:
		var cands []int
		for fi := 0; fi < m.numFuncs(); fi++ {
			if genEqual(m.funcType(fi).results, res) {
				cands = append(cands, fi)
			}
		}
		if len(cands) == 0 {
			return
		}
		fi := f.callee(cands)
		f.operands(m.funcType(fi).params, true)
		f.op(0x12)
		f.u32(uint32(fi))
		f.unreachable()
		return
	case 1:
		tabs := f.tablesOf(genFuncRef)
		if len(tabs) == 0 {
			return
		}
		tab := tabs[r.intn(len(tabs))]
		var tis []int
		for ti, ft := range m.types {
			if ft.gc == nil && genEqual(ft.results, res) {
				tis = append(tis, ti)
			}
		}
		if len(tis) == 0 {
			return
		}
		ti := tis[r.intn(len(tis))]
		slot := -1
		for j, x := range m.slots[tab] {
			if x >= 0 && f.funcTypeIdx(x) == ti && f.chance(3, 4) {
				slot = j
			}
		}
		f.operands(m.types[ti].params, true)
		if slot >= 0 {
			f.i32const(int32(slot))
		} else {
			f.tableIndex(tab, 1)
		}
		f.op(0x13)
		f.u32(uint32(ti))
		f.u32(uint32(tab))
		f.unreachable()
		return
	}
	if !m.cfg.TypedRefs {
		return
	}
	var tis []int
	for ti, ft := range m.types {
		if ft.gc == nil && genEqual(ft.results, res) {
			tis = append(tis, ti)
		}
	}
	if len(tis) == 0 {
		return
	}
	ti := tis[r.intn(len(tis))]
	rt, ok := m.refCode(f.chance(1, 2), int32(ti))
	if !ok {
		return
	}
	f.operands(m.types[ti].params, true)
	f.calleeRef(rt, 0)
	f.op(0x15)
	f.u32(uint32(ti))
	f.unreachable()
}

// selectExn emits select for exnref without the typed select (wazero
// compatibility): if (param exnref exnref) (result exnref) drop else
// local.set tmp drop local.get tmp end.
func (f *genFn) selectExn() {
	tmp, ok := f.tmp[genExnRef]
	if !ok {
		tmp = f.hiddenLocal(genExnRef)
		f.tmp[genExnRef] = tmp
	}
	f.op(0x04)
	f.code = genS64(f.code, int64(f.m.typeIndex([]byte{genExnRef, genExnRef}, []byte{genExnRef})))
	f.op(0x1a, 0x05, 0x21)
	f.u32(tmp)
	f.op(0x1a, 0x20)
	f.u32(tmp)
	f.op(0x0b)
	f.pop(3)
	f.push(genExnRef)
}

// ---- wrappers (Wrap) ----

// wrapType maps a value type to what a wrapper returns or records for it:
// references become i32 (ref.is_null).
func (m *genModule) wrapType(t byte) byte {
	if m.isRef(t) {
		return genI32
	}
	if t == genV128 && m.cfg.WrapJS {
		return genI64 // a hash of the two halves
	}
	return t
}

// jsGlobal reports whether a global of type t is exported (WrapJS: JS
// cannot read v128 or exnref globals).
func (m *genModule) jsGlobal(t byte) bool {
	if !m.cfg.WrapJS {
		return true
	}
	return t != genV128 && !(m.isRef(t) && m.topOf(t) == genExnRef)
}

func genZeroConst(b []byte, t byte) []byte {
	switch t {
	case genI32:
		return append(b, 0x41, 0)
	case genI64:
		return append(b, 0x42, 0)
	case genF32:
		return append(b, 0x43, 0, 0, 0, 0)
	case genF64:
		return append(b, 0x44, 0, 0, 0, 0, 0, 0, 0, 0)
	}
	return append(append(b, 0xfd, 0x0c), make([]byte, 16)...)
}

// buildWraps adds the exception globals (exc: 1 + tag number of the last
// caught exception, 0xffff for catch_all; then one global per tag
// parameter) and a wrapper per defined function.
func (m *genModule) buildWraps() {
	m.excG = append(m.excG, len(m.globals))
	m.globals = append(m.globals, genGlobal{t: genI32, mut: true, init: genZeroConst(nil, genI32)})
	slots := make([][]int, len(m.tags))
	for k, ti := range m.tags {
		for _, p := range m.types[ti].params {
			wt := m.wrapType(p)
			slots[k] = append(slots[k], len(m.globals))
			m.globals = append(m.globals, genGlobal{t: wt, mut: true, init: genZeroConst(nil, wt)})
		}
	}
	for i := range m.funcs {
		m.wraps = append(m.wraps, m.wrapBody(i, slots))
	}
}

func (m *genModule) wrapFuncs(b []byte) []byte {
	for i := range m.wraps {
		ft := m.types[m.funcs[i]]
		var res []byte
		for _, t := range ft.results {
			res = append(res, m.wrapType(t))
		}
		b = genU32(b, uint32(m.typeIndex(nil, res)))
	}
	return b
}

func (m *genModule) extExports(exps [][]byte) [][]byte {
	for i := range m.wraps {
		e := append(genName(nil, "x"+strconv.Itoa(i)), 0)
		exps = append(exps, genU32(e, uint32(m.numFuncs()+i)))
	}
	for i := range m.tags {
		e := append(genName(nil, "t"+strconv.Itoa(i)), 4)
		exps = append(exps, genU32(e, uint32(i)))
	}
	return exps
}

func (m *genModule) wrapBody(i int, slots [][]int) []byte {
	ft := m.types[m.funcs[i]]
	var res []byte
	for _, t := range ft.results {
		res = append(res, m.wrapType(t))
	}
	// Register the wrapper type now: wrapFuncs runs during encoding,
	// after the type section is written.
	m.typeIndex(nil, res)
	f := &genFn{m: m, r: m.r, tmp: map[byte]uint32{}, self: m.numFuncs() + i}
	// Locals: one per result, nullable top type for references.
	var locals []byte
	for _, t := range ft.results {
		if m.isRef(t) {
			locals = append(locals, m.topOf(t))
		} else {
			locals = append(locals, t)
		}
	}
	tmpV := uint32(len(locals))
	if m.cfg.WrapJS {
		locals = append(locals, genV128)
	}
	// hash replaces the v128 on top of the stack by lo ^ hi*K (WrapJS).
	hash := func() {
		f.op(0x22)
		f.u32(tmpV)
		f.op(0xfd, 0x1d, 0, 0x20)
		f.u32(tmpV)
		f.op(0xfd, 0x1d, 1, 0x42)
		f.code = genS64(f.code, -7046029254386353131)
		f.op(0x7e, 0x85)
	}
	T := len(m.tags)
	call := func() {
		// Call with constant arguments, then map the results.
		for _, p := range ft.params {
			f.leaf(p)
		}
		f.op(0x10)
		f.u32(uint32(len(m.funcImports) + i))
		for j := len(ft.results) - 1; j >= 0; j-- {
			f.op(0x21)
			f.u32(uint32(j))
		}
		for j, t := range ft.results {
			f.op(0x20)
			f.u32(uint32(j))
			if m.isRef(t) {
				f.op(0xd1)
			}
			if t == genV128 && m.cfg.WrapJS {
				hash()
			}
		}
	}
	record := func(k int) {
		if k >= 0 {
			ps := m.types[m.tags[k]].params
			for j := len(ps) - 1; j >= 0; j-- {
				if m.isRef(ps[j]) {
					f.op(0xd1)
				}
				if ps[j] == genV128 && m.cfg.WrapJS {
					hash()
				}
				f.op(0x24)
				f.u32(uint32(slots[k][j]))
			}
		}
		f.op(0x41)
		if k >= 0 {
			f.code = genS32(f.code, int32(k+1))
		} else {
			f.code = genS32(f.code, 0xffff)
		}
		f.op(0x24)
		f.u32(uint32(m.excG[0]))
		for _, t := range res {
			f.code = genZeroConst(f.code, t)
		}
	}
	if m.cfg.LegacyEH {
		// try (result R') call catch $t0 record ... catch_all record end
		f.op(0x06)
		if len(res) == 1 {
			f.code = m.vt(f.code, res[0])
		} else {
			f.code = genS64(f.code, int64(m.typeIndex(nil, res)))
		}
		call()
		for k := 0; k < T; k++ {
			f.op(0x07)
			f.u32(uint32(k))
			record(k)
		}
		f.op(0x19)
		record(-1)
		f.op(0x0b, 0x0b)
		return m.wrapLocals(locals, f.code)
	}
	bt := func(params, results []byte) {
		if len(params) == 0 && len(results) == 0 {
			f.op(0x40)
		} else if len(params) == 0 && len(results) == 1 {
			f.code = m.vt(f.code, results[0])
		} else {
			f.code = genS64(f.code, int64(m.typeIndex(params, results)))
		}
	}
	f.op(0x02) // $done
	bt(nil, res)
	f.op(0x02) // $all
	bt(nil, nil)
	for k := T - 1; k >= 0; k-- {
		f.op(0x02)
		bt(nil, m.types[m.tags[k]].params)
	}
	f.op(0x1f)
	bt(nil, res)
	f.u32(uint32(T + 1))
	for k := 0; k < T; k++ {
		f.op(0x00)
		f.u32(uint32(k))
		f.u32(uint32(k))
	}
	f.op(0x02)
	f.u32(uint32(T))
	call()
	f.op(0x0b) // end try_table
	f.op(0x0c)
	f.u32(uint32(T + 1)) // br $done
	for k := 0; k < T; k++ {
		f.op(0x0b) // end $c_k: payload on the stack
		record(k)
		f.op(0x0c)
		f.u32(uint32(T - k)) // br $done
	}
	f.op(0x0b) // end $all
	record(-1)
	f.op(0x0b, 0x0b) // end $done, end function
	return m.wrapLocals(locals, f.code)
}

func (m *genModule) wrapLocals(locals, code []byte) []byte {
	var b []byte
	b = genU32(b, uint32(len(locals)))
	for _, t := range locals {
		b = genU32(b, 1)
		b = m.vt(b, t)
	}
	return append(b, code...)
}
