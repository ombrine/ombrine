package wasm

// Generator support for GC: struct and array types (subtypes, rec groups,
// packed fields), their instructions, i31, the any/eq hierarchy, casts
// (ref.test, ref.cast, br_on_cast, br_on_cast_fail), ref.eq and the
// extern/any conversions. Self-contained like gen_test.go.
//
// Termination of constant construction: a non-null reference field or
// array element only names an earlier type, so building a value of a
// concrete type by leaves (struct.new with leaf fields) recurses at most
// once per type; nullable fields may name any type of the group (null
// leaves past a small depth).

// genField is a struct field or an array element.
type genField struct {
	t      byte // value type (i32 for packed fields)
	packed byte // 0, 0x78 (i8) or 0x77 (i16)
	mut    bool
}

// genGC describes a struct or array type.
type genGC struct {
	array    bool
	fields   []genField // array: one element field
	nonFinal bool
	super    int // -1: none
	recSize  int // >1 on the first type of an explicit rec group
}

const (
	genAnyH    = -0x6e
	genEqH     = -0x6d
	genI31H    = -0x6c
	genStructH = -0x6b
	genArrayH  = -0x6a
	genNoneH   = -0x71
)

func (m *genModule) typeEntries() int {
	n := len(m.types)
	for _, t := range m.types {
		if t.gc != nil && t.gc.recSize > 1 {
			n -= t.gc.recSize - 1
		}
	}
	return n
}

func (m *genModule) gcTypeEnc(b []byte, i int) []byte {
	g := m.types[i].gc
	if g.recSize > 1 {
		b = genU32(append(b, 0x4e), uint32(g.recSize))
	}
	if g.nonFinal || g.super >= 0 {
		if g.nonFinal {
			b = append(b, 0x50)
		} else {
			b = append(b, 0x4f)
		}
		if g.super >= 0 {
			b = genU32(append(b, 1), uint32(g.super))
		} else {
			b = append(b, 0)
		}
	}
	field := func(b []byte, f genField) []byte {
		if f.packed != 0 {
			b = append(b, f.packed)
		} else {
			b = m.vt(b, f.t)
		}
		if f.mut {
			return append(b, 1)
		}
		return append(b, 0)
	}
	if g.array {
		return field(append(b, 0x5e), g.fields[0])
	}
	b = genU32(append(b, 0x5f), uint32(len(g.fields)))
	for _, f := range g.fields {
		b = field(b, f)
	}
	return b
}

// isGCHeap reports whether reference type t is in the any hierarchy.
func (m *genModule) isGCHeap(t byte) bool {
	if !m.isRef(t) {
		return false
	}
	h := m.heapOf(t)
	if h >= 0 {
		return m.types[h].gc != nil
	}
	switch h {
	case genAnyH, genEqH, genI31H, genStructH, genArrayH, genNoneH:
		return true
	}
	return false
}

// gcRef returns the code of (ref null? heap), falling back to the nullable
// abstract top when the code table is full.
func (m *genModule) gcRef(null bool, heap int32) byte {
	if c, ok := m.refCode(null, heap); ok {
		return c
	}
	return 0x6e
}

// gcField draws a field type for type number self of the group starting
// at group.
func (m *genModule) gcField(self int) genField {
	r := m.r
	f := genField{mut: m.chance(1, 2)}
	switch k := r.intn(20); {
	case k < 3:
		f.t = genI32
		f.packed = []byte{0x78, 0x77}[r.intn(2)]
	case k < 9:
		f.t = []byte{genI32, genI64, genF32, genF64}[r.intn(4)]
	case k < 10 && m.cfg.SIMD:
		f.t = genV128
	case k < 13 && self > 0: // earlier type, non-null or nullable
		f.t = m.gcRef(m.chance(1, 2), int32(r.intn(self)))
	case k < 14: // self or earlier, nullable
		f.t = m.gcRef(true, int32(r.intn(self+1)))
	case k < 16:
		f.t = []byte{0x6e, 0x6d, 0x6c, 0x6b, 0x6a}[r.intn(5)]
	case k < 17:
		f.t = m.gcRef(false, genI31H)
	case k < 18:
		f.t = genFuncRef
	default:
		f.t = genExternRef
	}
	return f
}

func (m *genModule) buildGCTypes() {
	r := m.r
	n := 2 + r.intn(5)
	for i := 0; i < n; i++ {
		self := len(m.types)
		g := &genGC{array: i == 1 || i > 1 && m.chance(1, 3), super: -1, nonFinal: m.chance(1, 2)}
		// Exact duplicate of an earlier type (equivalent under
		// canonicalization when both are alone in their groups).
		if self > 0 && m.chance(1, 8) {
			si := r.intn(self)
			src := m.types[si].gc
			if src.recSize <= 1 && !m.inGroup(si) && !m.inGroup(self) {
				d := *src
				d.fields = append([]genField(nil), src.fields...)
				m.types = append(m.types, genType{gc: &d})
				continue
			}
		}
		// Supertype: an earlier non-final type of the same kind.
		var supers []int
		for j := 0; j < self; j++ {
			if t := m.types[j].gc; t.nonFinal && t.array == g.array {
				supers = append(supers, j)
			}
		}
		if len(supers) > 0 && m.chance(1, 2) {
			g.super = supers[r.intn(len(supers))]
			g.fields = append(g.fields, m.types[g.super].gc.fields...)
		}
		if g.array {
			if len(g.fields) == 0 {
				g.fields = []genField{m.gcField(self)}
			}
		} else {
			for j, k := 0, r.intn(4); j < k; j++ {
				g.fields = append(g.fields, m.gcField(self))
			}
		}
		// Occasionally open a rec group of two with the next type.
		if i+1 < n && !m.inGroup(self) && m.chance(1, 5) {
			g.recSize = 2
		}
		m.types = append(m.types, genType{gc: g})
	}
	m.ngc = len(m.types)
}

// inGroup reports whether type i is the second type of a rec group.
func (m *genModule) inGroup(i int) bool {
	return i > 0 && m.types[i-1].gc != nil && m.types[i-1].gc.recSize > 1
}

// gcTypesOf lists the struct (array=false) or array types.
func (m *genModule) gcTypesOf(array bool) []int {
	var ts []int
	for i := 0; i < m.ngc; i++ {
		if m.types[i].gc.array == array {
			ts = append(ts, i)
		}
	}
	return ts
}

// gcSubOf reports whether heap a is a subtype of heap b (any hierarchy).
func (m *genModule) gcSubOf(a, b int32) bool {
	if a == b || a == genNoneH {
		return true
	}
	switch b {
	case genAnyH:
		return true
	case genEqH:
		return a != genAnyH
	case genStructH:
		return a >= 0 && !m.types[a].gc.array
	case genArrayH:
		return a >= 0 && m.types[a].gc.array
	}
	if a < 0 || b < 0 {
		return false
	}
	for x := a; x >= 0; x = int32(m.types[x].gc.super) {
		if x == b {
			return true
		}
	}
	return false
}

// gcValType picks a value type of the any hierarchy.
func (m *genModule) gcValType(def bool) byte {
	r := m.r
	null := def || m.chance(1, 2)
	switch k := r.intn(10); {
	case k < 6:
		return m.gcRef(null, int32(r.intn(m.ngc)))
	case k < 9:
		return m.gcRef(null, []int32{genAnyH, genEqH, genI31H, genStructH, genArrayH}[r.intn(5)])
	}
	if m.cfg.WazeroCompat {
		return 0x6e
	}
	return 0x71 // nullref
}

// unpacked is the value type of a field on the stack.
func (g genField) unpacked() byte {
	if g.packed != 0 {
		return genI32
	}
	return g.t
}

func (g *genGC) defaultable(m *genModule) bool {
	for _, f := range g.fields {
		if !m.defaultable(f.t) {
			return false
		}
	}
	return true
}

// ---- function bodies ----

// gcLeaf pushes a value of any-hierarchy type t without recursing through
// value().
func (f *genFn) gcLeaf(t byte) {
	m := f.m
	h := m.heapOf(t)
	ls := f.localsOf(t)
	gs := f.globalsOf(t, false)
	switch k := f.r.intn(10); {
	case k < 2 && len(ls) > 0:
		f.op(0x20)
		f.u32(ls[f.r.intn(len(ls))])
		f.push(t)
		return
	case k < 3 && len(gs) > 0:
		f.op(0x23)
		f.u32(gs[f.r.intn(len(gs))])
		f.push(t)
		return
	case k < 4 && m.nullable(t), f.leafDepth > 3 && m.nullable(t), h == genNoneH:
		f.code = genHeap(append(f.code, 0xd0), h)
		if !m.nullable(t) {
			f.op(0xd4)
		}
		f.push(t)
		return
	}
	f.leafDepth++
	f.gcConstruct(h)
	f.leafDepth--
	f.pop(1)
	f.push(t)
}

// gcConstruct pushes a new non-null value whose heap type is a subtype of
// h, made of leaves.
func (f *genFn) gcConstruct(h int32) {
	m := f.m
	r := f.r
	if h < 0 {
		var cands []int32
		if h == genAnyH || h == genEqH || h == genI31H {
			cands = append(cands, genI31H)
		}
		for i := 0; i < m.ngc; i++ {
			if m.gcSubOf(int32(i), h) {
				cands = append(cands, int32(i))
			}
		}
		if len(cands) == 0 {
			f.code = genHeap(append(f.code, 0xd0), h)
			f.op(0xd4)
			f.push(m.gcRef(false, h))
			return
		}
		h = cands[r.intn(len(cands))]
	}
	if h == genI31H {
		f.i32const(int32(genConstI32(r)))
		f.op(0xfb, 28)
		f.pop(1)
		f.push(m.gcRef(false, genI31H))
		return
	}
	// A subtype of h, sometimes.
	if f.chance(1, 4) {
		var subs []int
		for i := 0; i < m.ngc; i++ {
			if m.gcSubOf(int32(i), h) {
				subs = append(subs, i)
			}
		}
		h = int32(subs[r.intn(len(subs))])
	}
	g := m.types[h].gc
	if g.array {
		el := g.fields[0]
		switch k := r.intn(3); {
		case k == 0 && m.defaultable(el.t):
			f.i32const(int32(r.intn(5)))
			f.op(0xfb, 7)
			f.u32(uint32(h))
			f.pop(1)
		case k == 1:
			f.leaf(el.unpacked())
			f.i32const(int32(r.intn(5)))
			f.op(0xfb, 6)
			f.u32(uint32(h))
			f.pop(2)
		default:
			n := r.intn(4)
			for i := 0; i < n; i++ {
				f.leaf(el.unpacked())
			}
			f.op(0xfb, 8)
			f.u32(uint32(h))
			f.u32(uint32(n))
			f.pop(n)
		}
	} else if g.defaultable(m) && f.chance(1, 2) {
		f.op(0xfb, 1)
		f.u32(uint32(h))
	} else {
		for _, fl := range g.fields {
			f.leaf(fl.unpacked())
		}
		f.op(0xfb, 0)
		f.u32(uint32(h))
		f.pop(len(g.fields))
	}
	f.push(m.gcRef(false, h))
}

// gcValue pushes a value of any-hierarchy type t with a GC instruction.
func (f *genFn) gcValue(t byte, depth int) bool {
	m := f.m
	r := f.r
	h := m.heapOf(t)
	switch r.intn(8) {
	case 0, 1: // struct.new / array.new with computed operands
		if h == genNoneH {
			return false
		}
		cands := []int{}
		for i := 0; i < m.ngc; i++ {
			if m.gcSubOf(int32(i), h) {
				cands = append(cands, i)
			}
		}
		if len(cands) == 0 {
			return false
		}
		ti := cands[r.intn(len(cands))]
		g := m.types[ti].gc
		if g.array {
			if f.chance(1, 2) {
				f.value(g.fields[0].unpacked(), depth+1)
				f.arrayLen(depth)
				f.op(0xfb, 6)
				f.u32(uint32(ti))
				f.pop(2)
			} else {
				n := r.intn(5)
				for i := 0; i < n; i++ {
					f.value(g.fields[0].unpacked(), depth+1)
				}
				f.op(0xfb, 8)
				f.u32(uint32(ti))
				f.u32(uint32(n))
				f.pop(n)
			}
		} else {
			for _, fl := range g.fields {
				f.value(fl.unpacked(), depth+1)
			}
			f.op(0xfb, 0)
			f.u32(uint32(ti))
			f.pop(len(g.fields))
		}
		f.push(t)
		return true
	case 2: // ref.cast from a supertype
		src := f.gcSuperOf(h)
		null := m.nullable(t)
		if !m.nullable(src) {
			null = false
		}
		f.value(src, depth+1)
		f.op(0xfb, 22)
		if null {
			f.code[len(f.code)-1] = 23
		}
		f.code = genHeap(f.code, h)
		f.pop(1)
		f.push(t)
		return true
	case 3: // block (result t) (br_on_cast 0 src t) drop (value t) end
		if len(f.frames) >= 8 {
			return false
		}
		src := f.gcSuperOf(h)
		if m.nullable(t) {
			src = m.gcRef(true, m.heapOf(src))
		}
		f.op(0x02)
		f.blockType(nil, []byte{t})
		f.open(2, nil, []byte{t})
		f.value(src, depth+1)
		f.brOnCast(24, 0, src, t)
		f.op(0x1a)
		f.pop(1)
		f.value(t, depth+1)
		f.close(false)
		return true
	case 4: // block (result t) (br_on_cast_fail 0 t sub) end: t is the source
		if len(f.frames) >= 8 {
			return false
		}
		sub := f.gcSubOfType(t)
		f.op(0x02)
		f.blockType(nil, []byte{t})
		f.open(2, nil, []byte{t})
		f.value(t, depth+1)
		f.brOnCast(25, 0, t, sub)
		f.pop(1)
		f.push(t)
		f.close(false)
		return true
	case 5: // struct.get / array.get of a field of type t
		return f.gcGet(t, depth)
	case 6: // any.convert_extern
		if h != genAnyH {
			return false
		}
		et := genExternRef
		if !m.nullable(t) {
			et = m.gcRef(false, -0x6f)
			if et == 0x6e {
				return false
			}
		}
		f.value(et, depth+1)
		f.op(0xfb, 26)
		f.pop(1)
		f.push(t)
		return true
	}
	return false
}

// gcSuperOf returns a (nullable, mostly) reference type whose heap is a
// supertype of h.
func (f *genFn) gcSuperOf(h int32) byte {
	m := f.m
	var cands []int32
	for _, s := range []int32{genAnyH, genEqH, genStructH, genArrayH, genI31H} {
		if m.gcSubOf(h, s) {
			cands = append(cands, s)
		}
	}
	for i := 0; i < m.ngc; i++ {
		if m.gcSubOf(h, int32(i)) {
			cands = append(cands, int32(i))
		}
	}
	if len(cands) == 0 {
		return 0x6e
	}
	return m.gcRef(f.chance(3, 4), cands[f.r.intn(len(cands))])
}

// gcSubOfType returns a reference type below t (its heap a subtype of
// t's, nullable only if t is).
func (f *genFn) gcSubOfType(t byte) byte {
	m := f.m
	h := m.heapOf(t)
	var cands []int32
	for _, s := range []int32{genEqH, genStructH, genArrayH, genI31H, genNoneH} {
		if m.gcSubOf(s, h) {
			cands = append(cands, s)
		}
	}
	for i := 0; i < m.ngc; i++ {
		if m.gcSubOf(int32(i), h) {
			cands = append(cands, int32(i))
		}
	}
	if len(cands) == 0 {
		return t
	}
	return m.gcRef(m.nullable(t) && f.chance(1, 2), cands[f.r.intn(len(cands))])
}

// brOnCast emits br_on_cast (op 24) or br_on_cast_fail (25) to label l
// from type src to type dst (dst below src).
func (f *genFn) brOnCast(op byte, l int, src, dst byte) {
	m := f.m
	var flags byte
	if m.nullable(src) {
		flags |= 1
	}
	if m.nullable(dst) {
		flags |= 2
	}
	f.op(0xfb, op, flags)
	f.u32(uint32(l))
	f.code = genHeap(f.code, m.heapOf(src))
	f.code = genHeap(f.code, m.heapOf(dst))
}

// arrayLen pushes a small array length (rarely a huge one).
func (f *genFn) arrayLen(depth int) {
	switch k := f.r.intn(40); {
	case k < 30:
		f.i32const(int32(f.r.intn(6)))
	case k < 39:
		f.value(genI32, depth+1)
		f.i32const(15)
		f.op(0x71)
		f.pop(1)
	default:
		f.i32const([]int32{1 << 20, 1 << 24, 0x7fffffff, -1}[f.r.intn(4)])
	}
}

// arrayIndex pushes an array index, usually small.
func (f *genFn) arrayIndex(depth int) {
	if f.chance(3, 4) {
		f.i32const(int32(f.r.intn(5)))
		return
	}
	f.value(genI32, depth+1)
}

// gcRefOf pushes a reference to concrete GC type ti (non-null mostly, so
// that few accesses trap).
func (f *genFn) gcRefOf(ti int, depth int) {
	f.value(f.m.gcRef(f.chance(1, 4), int32(ti)), depth+1)
}

// gcGet pushes a value of type t read from a struct field or an array.
func (f *genFn) gcGet(t byte, depth int) bool {
	m := f.m
	type cand struct{ ti, fi int }
	var cs []cand
	for ti := 0; ti < m.ngc; ti++ {
		for fi, fl := range m.types[ti].gc.fields {
			if fl.unpacked() == t {
				cs = append(cs, cand{ti, fi})
			}
		}
	}
	if len(cs) == 0 {
		return false
	}
	c := cs[f.r.intn(len(cs))]
	g := m.types[c.ti].gc
	fl := g.fields[c.fi]
	f.gcRefOf(c.ti, depth)
	sub := byte(0)
	if fl.packed != 0 {
		sub = byte(1 + f.r.intn(2)) // _s / _u
	}
	if g.array {
		f.arrayIndex(depth)
		f.op(0xfb, 11+sub)
		f.u32(uint32(c.ti))
		f.pop(2)
	} else {
		f.op(0xfb, 2+sub)
		f.u32(uint32(c.ti))
		f.u32(uint32(c.fi))
		f.pop(1)
	}
	f.push(t)
	return true
}

// gcProduce pushes a WebAssembly 2.0 type value computed by GC
// instructions.
func (f *genFn) gcProduce(t byte, depth int) bool {
	m := f.m
	r := f.r
	if t == genExternRef && f.chance(1, 3) {
		f.value(0x6e, depth+1)
		f.op(0xfb, 27)
		f.pop(1)
		f.push(t)
		return true
	}
	if t != genI32 || f.chance(1, 3) {
		return f.gcGet(t, depth)
	}
	switch r.intn(5) {
	case 0: // ref.test
		src := m.gcValType(false)
		dst := f.gcSubOfType(m.gcRef(true, genAnyH))
		if f.chance(1, 2) {
			src = 0x6e
		}
		f.value(src, depth+1)
		if m.nullable(dst) {
			f.op(0xfb, 21)
		} else {
			f.op(0xfb, 20)
		}
		f.code = genHeap(f.code, m.heapOf(dst))
		f.pop(1)
		f.push(genI32)
	case 1: // ref.eq
		f.value(m.gcRef(true, genEqH), depth+1)
		f.value(m.gcRef(true, genEqH), depth+1)
		f.op(0xd3)
		f.pop(2)
		f.push(genI32)
	case 2: // i31.get_s / _u
		f.value(m.gcRef(f.chance(3, 4), genI31H), depth+1)
		f.op(0xfb, byte(29+r.intn(2)))
		f.pop(1)
		f.push(genI32)
	case 3: // array.len
		f.value(m.gcRef(f.chance(1, 2), genArrayH), depth+1)
		f.op(0xfb, 15)
		f.pop(1)
		f.push(genI32)
	default:
		return f.gcGet(t, depth)
	}
	return true
}

// gcStmt emits a GC statement.
func (f *genFn) gcStmt() {
	m := f.m
	r := f.r
	arrays := m.gcTypesOf(true)
	var mutArrays []int
	for _, ti := range arrays {
		if m.types[ti].gc.fields[0].mut {
			mutArrays = append(mutArrays, ti)
		}
	}
	switch r.intn(9) {
	case 0, 1: // struct.set
		type cand struct{ ti, fi int }
		var cs []cand
		for ti := 0; ti < m.ngc; ti++ {
			g := m.types[ti].gc
			for fi, fl := range g.fields {
				if fl.mut && !g.array {
					cs = append(cs, cand{ti, fi})
				}
			}
		}
		if len(cs) == 0 {
			break
		}
		c := cs[r.intn(len(cs))]
		f.gcRefOf(c.ti, 0)
		f.value(m.types[c.ti].gc.fields[c.fi].unpacked(), 1)
		f.op(0xfb, 5)
		f.u32(uint32(c.ti))
		f.u32(uint32(c.fi))
		f.pop(2)
		return
	case 2: // array.set
		if len(mutArrays) == 0 {
			break
		}
		ti := mutArrays[r.intn(len(mutArrays))]
		f.gcRefOf(ti, 0)
		f.arrayIndex(0)
		f.value(m.types[ti].gc.fields[0].unpacked(), 1)
		f.op(0xfb, 14)
		f.u32(uint32(ti))
		f.pop(3)
		return
	case 3: // array.fill
		if len(mutArrays) == 0 {
			break
		}
		ti := mutArrays[r.intn(len(mutArrays))]
		f.gcRefOf(ti, 0)
		f.arrayIndex(0)
		f.value(m.types[ti].gc.fields[0].unpacked(), 1)
		f.i32const(int32(r.intn(5)))
		f.op(0xfb, 16)
		f.u32(uint32(ti))
		f.pop(4)
		return
	case 4: // array.copy between arrays with the same element storage
		if len(mutArrays) == 0 {
			break
		}
		dst := mutArrays[r.intn(len(mutArrays))]
		var srcs []int
		for _, ti := range arrays {
			a, b := m.types[ti].gc.fields[0], m.types[dst].gc.fields[0]
			if a.t == b.t && a.packed == b.packed {
				srcs = append(srcs, ti)
			}
		}
		src := srcs[r.intn(len(srcs))]
		f.gcRefOf(dst, 0)
		f.arrayIndex(0)
		f.gcRefOf(src, 0)
		f.arrayIndex(0)
		f.i32const(int32(r.intn(5)))
		f.op(0xfb, 17)
		f.u32(uint32(dst))
		f.u32(uint32(src))
		f.pop(5)
		return
	case 5: // array.init_data / array.new_data (numeric elements)
		if len(m.datas) == 0 {
			break
		}
		var nums []int
		for _, ti := range arrays {
			el := m.types[ti].gc.fields[0]
			if genIsNum(el.t) || el.t == genV128 {
				nums = append(nums, ti)
			}
		}
		if len(nums) == 0 {
			break
		}
		ti := nums[r.intn(len(nums))]
		seg := r.intn(len(m.datas))
		if m.types[ti].gc.fields[0].mut && f.chance(1, 2) {
			f.gcRefOf(ti, 0)
			f.arrayIndex(0)
			f.i32const(int32(r.intn(8)))
			f.i32const(int32(r.intn(4)))
			f.op(0xfb, 18)
			f.u32(uint32(ti))
			f.u32(uint32(seg))
			f.pop(4)
			return
		}
		f.i32const(int32(r.intn(8)))
		f.i32const(int32(r.intn(4)))
		f.op(0xfb, 9)
		f.u32(uint32(ti))
		f.u32(uint32(seg))
		f.pop(2)
		f.push(m.gcRef(false, int32(ti)))
		return
	case 6: // array.init_elem / array.new_elem (funcref or externref elements)
		var cs [][2]int
		for _, ti := range arrays {
			el := m.types[ti].gc.fields[0]
			for ei, e := range m.elems {
				if el.t == e.t {
					cs = append(cs, [2]int{ti, ei})
				}
			}
		}
		if len(cs) == 0 {
			break
		}
		c := cs[r.intn(len(cs))]
		if m.types[c[0]].gc.fields[0].mut && f.chance(1, 2) {
			f.gcRefOf(c[0], 0)
			f.arrayIndex(0)
			f.i32const(int32(r.intn(4)))
			f.i32const(int32(r.intn(4)))
			f.op(0xfb, 19)
			f.u32(uint32(c[0]))
			f.u32(uint32(c[1]))
			f.pop(4)
			return
		}
		f.i32const(int32(r.intn(4)))
		f.i32const(int32(r.intn(4)))
		f.op(0xfb, 10)
		f.u32(uint32(c[0]))
		f.u32(uint32(c[1]))
		f.pop(2)
		f.push(m.gcRef(false, int32(c[0])))
		return
	case 7: // br_on_cast / br_on_cast_fail to an enclosing label
		var ls []int
		for l := range f.frames {
			lt := f.labelTypes(l)
			if len(lt) > 0 && m.isGCHeap(lt[len(lt)-1]) {
				ls = append(ls, l)
			}
		}
		if len(ls) == 0 {
			break
		}
		l := ls[r.intn(len(ls))]
		lt := f.labelTypes(l)
		last := lt[len(lt)-1]
		f.operands(lt[:len(lt)-1], true)
		if f.chance(1, 2) {
			// br_on_cast: branch with dst (below last), fall through with src.
			dst := f.gcSubOfType(last)
			src := m.gcRef(m.nullable(dst) || f.chance(1, 2), genAnyH)
			f.value(src, 1)
			f.brOnCast(24, l, src, dst)
			f.pop(1)
			f.push(src)
		} else {
			// br_on_cast_fail: branch with src (= last), fall through with dst.
			src := last
			dst := f.gcSubOfType(src)
			f.value(src, 1)
			f.brOnCast(25, l, src, dst)
			f.pop(1)
			f.push(dst)
		}
		return
	}
	// Allocate and drop, or keep in a local.
	f.value(m.gcValType(false), 0)
}

// gcConstExpr is a constant initializer for a nullable any-hierarchy type
// (ref.i31, struct.new_default, array.new_default), or ref.null.
func (m *genModule) gcConstExpr(t byte) []byte {
	h := m.heapOf(t)
	switch {
	case m.chance(1, 3):
	case h == genI31H || h == genEqH || h == genAnyH:
		return append(genS32([]byte{0x41}, int32(genConstI32(m.r))), 0xfb, 28)
	case h >= 0 && !m.types[h].gc.array && m.types[h].gc.defaultable(m):
		return genU32([]byte{0xfb, 1}, uint32(h))
	case h >= 0 && m.types[h].gc.array && m.defaultable(m.types[h].gc.fields[0].t):
		return genU32(append(genS32([]byte{0x41}, int32(m.r.intn(4))), 0xfb, 7), uint32(h))
	}
	return genHeap([]byte{0xd0}, h)
}
