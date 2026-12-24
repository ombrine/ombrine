package wasm

import (
	"encoding/binary"
	"runtime"
	"sync"
	"weak"

	rawwasm "browser/wasm/internal/wazero/wasm"
)

// Canonical types. Every type of a module (function, struct or array) maps
// to a *typeDef shared by all modules of the process that define an
// equivalent type: rec groups are canonicalized iso-recursively (two groups
// are equal if they have the same structure, with references inside the
// group by position and references to earlier groups by canonical
// identity). Type equality is then pointer equality and subtyping is one
// lookup in the supertype chain, so call_indirect, ref.cast, import
// matching and the JS API compare types across modules the way the GC
// proposal requires.
//
// The registry holds groups weakly: a group lives as long as a module,
// function, tag or object refers to its types, and its entry is dropped
// when it is collected, so the registry never retains more than what is
// alive (and the modules that use the types are charged for them).

type compKind uint8

const (
	compFunc compKind = iota
	compStruct
	compArray
)

// cvt is a canonical value type: a ValType (kind and nullability; for a
// concrete reference the module-relative index is meaningless) plus the
// canonical definition of a concrete reference's heap type.
type cvt struct {
	t   ValType
	def *typeDef
}

// fieldType is a struct field or array element type.
type fieldType struct {
	cvt
	packed byte // 0, packedI8 or packedI16
	mut    bool
}

const (
	packedI8  = 0x78
	packedI16 = 0x77
)

// maxSubtypeDepth is the GC proposal's limit on supertype chains.
const maxSubtypeDepth = 63

type typeDef struct {
	kind  compKind
	final bool
	// supers[i] is the ancestor at depth i (supers[len-1] is the type
	// itself): a is a subtype of b iff len(a.supers) >= len(b.supers) and
	// a.supers[len(b.supers)-1] == b.
	supers []*typeDef

	// func types
	params, results []cvt

	// struct and array types
	fields []fieldType
	elem   fieldType
	// struct layout: numeric fields (v128 take two) in Struct.num, reference
	// fields in Struct.refs; pos[i] is field i's index in its slice.
	pos            []uint32
	numLen, refLen int

	group  *recGroup
	recPos uint32 // position in group.defs, for O(1) keyBuf.ref
}

// recGroup is a canonical rec group.
type recGroup struct {
	id   uint64
	defs []*typeDef
	key  string
	refs []*recGroup // groups this one refers to (kept alive)
}

func (d *typeDef) super() *typeDef {
	if len(d.supers) < 2 {
		return nil
	}
	return d.supers[len(d.supers)-2]
}

// subOf reports whether d is a subtype of (or equal to) e.
func (d *typeDef) subOf(e *typeDef) bool {
	if d == e {
		return true
	}
	if d == nil || e == nil {
		return false
	}
	n := len(e.supers)
	return len(d.supers) >= n && d.supers[n-1] == e
}

var typeRegistry struct {
	sync.Mutex
	groups map[string]weak.Pointer[recGroup]
	nextID uint64
}

// keyBuf builds rec group keys.
type keyBuf struct {
	b     []byte
	start int // first module type index of the group being keyed
	size  int
	defs  []*typeDef // canonical defs of earlier module types
}

func (k *keyBuf) u(v uint64) { k.b = binary.AppendUvarint(k.b, v) }

// ref encodes a module-relative type reference.
func (k *keyBuf) ref(idx uint32) {
	i := int(idx)
	if i >= k.start && i < k.start+k.size {
		k.b = append(k.b, 'r')
		k.u(uint64(i - k.start))
		return
	}
	k.b = append(k.b, 'g')
	if i < len(k.defs) && k.defs[i] != nil {
		d := k.defs[i]
		k.u(d.group.id)
		k.u(uint64(d.recPos))
		return
	}
	k.u(1 << 62) // invalid (validated modules never get here)
}

func (k *keyBuf) vt(t ValType) {
	k.u(uint64(t & 0xffff))
	if t.IsConcrete() {
		k.ref(t.TypeIndex())
	}
}

// rawType is the composite type of one module type (GC fields are read
// from the vendored module once the validator provides them).
type rawType struct {
	kind            compKind
	final           bool
	supers          []uint32
	params, results []ValType
	fields          []rawField
	elem            rawField
}

type rawField struct {
	t      ValType
	packed byte
	mut    bool
}

// canonicalize returns the canonical defs of all types of m (raw type
// section order). It is called once per module.
func canonicalize(types []rawType, groupOf func(i int) (start, size int)) []*typeDef {
	defs := make([]*typeDef, len(types))
	for i := 0; i < len(types); {
		start, size := groupOf(i)
		if start != i || size < 1 || start+size > len(types) {
			start, size = i, 1
		}
		g := internGroup(types, defs, start, size)
		copy(defs[start:start+size], g.defs)
		i = start + size
	}
	return defs
}

func internGroup(types []rawType, defs []*typeDef, start, size int) *recGroup {
	k := &keyBuf{start: start, size: size, defs: defs}
	var refs []*recGroup
	var seenRefs map[*recGroup]struct{}
	noteRef := func(t ValType) {
		if t.IsConcrete() {
			if i := int(t.TypeIndex()); (i < start || i >= start+size) && i < len(defs) && defs[i] != nil {
				rg := defs[i].group
				if seenRefs != nil {
					if _, ok := seenRefs[rg]; ok {
						return
					}
					seenRefs[rg] = struct{}{}
				} else {
					for _, prev := range refs {
						if prev == rg {
							return
						}
					}
					if len(refs) >= 8 {
						seenRefs = make(map[*recGroup]struct{}, len(refs)+4)
						for _, prev := range refs {
							seenRefs[prev] = struct{}{}
						}
						seenRefs[rg] = struct{}{}
					}
				}
				refs = append(refs, rg)
			}
		}
	}
	for j := 0; j < size; j++ {
		rt := &types[start+j]
		k.u(uint64(rt.kind))
		if rt.final {
			k.u(1)
		} else {
			k.u(0)
		}
		k.u(uint64(len(rt.supers)))
		for _, s := range rt.supers {
			k.ref(s)
			noteRef(ConcreteRef(s, true))
		}
		switch rt.kind {
		case compFunc:
			k.u(uint64(len(rt.params)))
			for _, p := range rt.params {
				k.vt(p)
				noteRef(p)
			}
			k.u(uint64(len(rt.results)))
			for _, r := range rt.results {
				k.vt(r)
				noteRef(r)
			}
		case compStruct:
			k.u(uint64(len(rt.fields)))
			for _, f := range rt.fields {
				k.vt(f.t)
				k.u(uint64(f.packed))
				if f.mut {
					k.u(1)
				} else {
					k.u(0)
				}
				noteRef(f.t)
			}
		case compArray:
			k.vt(rt.elem.t)
			k.u(uint64(rt.elem.packed))
			if rt.elem.mut {
				k.u(1)
			} else {
				k.u(0)
			}
			noteRef(rt.elem.t)
		}
	}
	key := string(k.b)

	reg := &typeRegistry
	reg.Lock()
	defer reg.Unlock()
	if reg.groups == nil {
		reg.groups = map[string]weak.Pointer[recGroup]{}
	}
	if wp, ok := reg.groups[key]; ok {
		if g := wp.Value(); g != nil {
			return g
		}
	}
	reg.nextID++
	g := &recGroup{id: reg.nextID, key: key, refs: refs}
	g.defs = make([]*typeDef, size)
	for j := range g.defs {
		g.defs[j] = &typeDef{group: g, recPos: uint32(j)}
	}
	resolve := func(t ValType) cvt {
		c := cvt{t: t}
		if t.IsConcrete() {
			i := int(t.TypeIndex())
			if i >= start && i < start+size {
				c.def = g.defs[i-start]
			} else if i < len(defs) {
				c.def = defs[i]
			}
		}
		return c
	}
	for j := 0; j < size; j++ {
		rt := &types[start+j]
		d := g.defs[j]
		d.kind, d.final = rt.kind, rt.final
		switch rt.kind {
		case compFunc:
			d.params = make([]cvt, len(rt.params))
			for i, p := range rt.params {
				d.params[i] = resolve(p)
			}
			d.results = make([]cvt, len(rt.results))
			for i, r := range rt.results {
				d.results[i] = resolve(r)
			}
		case compStruct:
			d.fields = make([]fieldType, len(rt.fields))
			d.pos = make([]uint32, len(rt.fields))
			for i, f := range rt.fields {
				d.fields[i] = fieldType{cvt: resolve(f.t), packed: f.packed, mut: f.mut}
				switch {
				case f.t.IsRef():
					d.pos[i] = uint32(d.refLen)
					d.refLen++
				case f.t == V128:
					d.pos[i] = uint32(d.numLen)
					d.numLen += 2
				default:
					d.pos[i] = uint32(d.numLen)
					d.numLen++
				}
			}
		case compArray:
			d.elem = fieldType{cvt: resolve(rt.elem.t), packed: rt.elem.packed, mut: rt.elem.mut}
		}
	}
	// Supertype chains (supertypes precede their subtypes or are in an
	// earlier group, so a forward pass within the group suffices; the
	// validator checked the order and the depth).
	for j := 0; j < size; j++ {
		rt := &types[start+j]
		d := g.defs[j]
		var sup *typeDef
		if len(rt.supers) > 0 {
			sup = resolve(ConcreteRef(rt.supers[0], true)).def
		}
		if sup != nil && len(sup.supers) > 0 && len(sup.supers) <= maxSubtypeDepth {
			d.supers = make([]*typeDef, len(sup.supers)+1)
			copy(d.supers, sup.supers)
			d.supers[len(sup.supers)] = d
		} else {
			d.supers = []*typeDef{d}
		}
	}
	reg.groups[key] = weak.Make(g)
	runtime.AddCleanup(g, func(key string) {
		r := &typeRegistry
		r.Lock()
		if wp, ok := r.groups[key]; ok && wp.Value() == nil {
			delete(r.groups, key)
		}
		r.Unlock()
	}, key)
	return g
}

// funcDef returns the canonical def of a host-supplied signature (a final
// function type in its own rec group). Signatures that come from a module
// carry their def.
func funcDef(ft *FuncType) *typeDef {
	if ft.def != nil {
		return ft.def
	}
	rt := []rawType{{kind: compFunc, final: true, params: ft.Params, results: ft.Results}}
	for _, t := range ft.Params {
		if t.IsConcrete() {
			rt[0].params = abstractTypes(ft.Params)
			break
		}
	}
	for _, t := range ft.Results {
		if t.IsConcrete() {
			rt[0].results = abstractTypes(ft.Results)
			break
		}
	}
	defs := canonicalize(rt, func(i int) (int, int) { return i, 1 })
	return defs[0]
}

// abstractTypes replaces concrete references (meaningless without their
// module) by their nullable abstract top, func.
func abstractTypes(ts []ValType) []ValType {
	out := make([]ValType, len(ts))
	for i, t := range ts {
		if t.IsConcrete() {
			t = RefType(FuncRef, t.Nullable())
		}
		out[i] = t
	}
	return out
}

// rawTypes converts the module's type section.
func rawTypes(raw *rawwasm.Module) []rawType {
	out := make([]rawType, len(raw.TypeSection))
	for i := range raw.TypeSection {
		t := &raw.TypeSection[i]
		out[i] = rawType{kind: compFunc, final: true, params: convTypes(t.Params), results: convTypes(t.Results)}
		rawGC(&out[i], t)
	}
	return out
}

func rawGroupOf(raw *rawwasm.Module) func(i int) (int, int) {
	return func(i int) (int, int) {
		t := &raw.TypeSection[i]
		size := t.RecGroupSize
		if size < 1 {
			size = 1
		}
		return i - t.RecGroupPosition, size
	}
}
