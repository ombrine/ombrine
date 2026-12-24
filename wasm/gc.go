package wasm

import (
	"errors"
	"runtime"
)

// GC objects (structs, arrays, i31) and reference conversions at the host
// boundary.
//
// Objects are ordinary Go heap objects; Go's collector frees them. Their
// bytes are charged to the Store's memory budget (the same budget as
// memories and tables) when they are allocated and returned when they are
// collected: large objects (arrays of 1 KiB and more) carry their own GC
// cleanup, small ones share a cohort (up to cohortObjects objects or
// cohortBytes bytes allocated one after the other) whose cleanup returns
// the cohort's bytes once all its objects are gone. A long-lived object
// can keep its cohort's bytes charged: the accounting errs towards
// charging too much, never too little.

// Struct is a WebAssembly GC struct.
type Struct struct {
	store *Store
	def   *typeDef
	num   []uint64 // numeric fields (packed fields stored widened, v128 in two slots)
	refs  []any    // reference fields
	c     *gcCohort

	// HostData is free for the embedder (the JS bindings keep the
	// object's JS wrapper here).
	HostData any
}

// Array is a WebAssembly GC array. Exactly one backing slice is used,
// chosen by the element type.
type Array struct {
	store *Store
	def   *typeDef
	b     []byte   // i8
	h     []uint16 // i16
	w     []uint32 // i32, f32
	d     []uint64 // i64, f64; v128 (two per element)
	r     []any    // references
	c     *gcCohort

	// HostData is free for the embedder (see Struct.HostData).
	HostData any
}

// I31 is an i31ref value: the low 31 bits hold the value.
type I31 uint32

// hostAny is a host value seen as an anyref (any.convert_extern of a host
// externref): opaque to WebAssembly, converted back by extern.convert_any
// and when passed out to the host.
type hostAny struct{ v any }

// Len returns the number of elements.
func (a *Array) Len() int {
	switch {
	case a.b != nil:
		return len(a.b)
	case a.h != nil:
		return len(a.h)
	case a.w != nil:
		return len(a.w)
	case a.d != nil:
		if a.def.elem.t == V128 {
			return len(a.d) / 2
		}
		return len(a.d)
	}
	return len(a.r)
}

// ---- accounting ----

const (
	cohortObjects   = 32
	cohortBytes     = 4096
	bigObjectBytes  = 1024
	gcObjectHeader  = 48 // struct header, slice headers, cohort pointer
	gcRefFieldBytes = 16
)

// gcCohort is the charge of a run of small objects allocated one after the
// other; a GC cleanup returns its bytes when no object refers to it.
type gcCohort struct {
	cnt *gcCount // separate object: a cleanup argument must not point into the cohort
}

type gcCount struct{ n int64 }

// gcHeap is a Store's allocation state for GC objects.
type gcHeap struct {
	cur     *gcCohort
	curObjs int
}

// gcCharge charges n bytes for a new object and returns the cohort the
// object must point to (nil when the object carries its own charge,
// which the caller then attaches with gcOwnCharge).
func (s *Store) gcCharge(n int64) (*gcCohort, error) {
	if err := s.charge(n); err != nil {
		return nil, err
	}
	if n >= bigObjectBytes {
		return nil, nil
	}
	h := &s.gc
	if h.cur == nil || h.curObjs >= cohortObjects || h.cur.cnt.n+n > cohortBytes {
		c := &gcCohort{cnt: &gcCount{}}
		acct := s.acct
		runtime.AddCleanup(c, func(cnt *gcCount) {
			acct.charge(-cnt.n)
		}, c.cnt)
		h.cur, h.curObjs = c, 0
	}
	h.cur.cnt.n += n
	h.curObjs++
	return h.cur, nil
}

// gcOwnCharge makes obj return n charged bytes when it is collected.
func gcOwnCharge[T any](s *Store, obj *T, n int64) {
	acct := s.acct
	runtime.AddCleanup(obj, func(n int64) { acct.charge(-n) }, n)
}

var errNotRef = errors.New("TypeError: type incompatibility when transforming from/to JS")

// ---- runtime type tests ----

// refMatches reports whether reference r (as stored in a slot) is a value
// of reference type t (def: the canonical heap type of a concrete t).
func refMatches(r any, t ValType, def *typeDef) bool {
	if r == nil {
		return t.Nullable()
	}
	if def != nil {
		switch v := r.(type) {
		case *Func:
			return v != nil && v.def.subOf(def)
		case *Struct:
			return v != nil && v.def.subOf(def)
		case *Array:
			return v != nil && v.def.subOf(def)
		}
		return false
	}
	switch t.Heap() {
	case ExternRef:
		return true
	case FuncRef:
		v, ok := r.(*Func)
		return ok && v != nil
	case ExnRef:
		v, ok := r.(*Exception)
		return ok && v != nil
	case AnyRef:
		switch v := r.(type) {
		case *Func, *Exception:
			return false
		case *Struct:
			return v != nil
		case *Array:
			return v != nil
		}
		return true
	case EqRef:
		switch v := r.(type) {
		case *Struct:
			return v != nil
		case *Array:
			return v != nil
		case I31:
			return true
		}
	case I31Ref:
		_, ok := r.(I31)
		return ok
	case StructRef:
		v, ok := r.(*Struct)
		return ok && v != nil
	case ArrayRef:
		v, ok := r.(*Array)
		return ok && v != nil
	}
	return false // none, nofunc, noextern, noexn hold only null
}

// importRef converts a host-supplied reference for a slot of type t (def:
// canonical heap type of a concrete t) and checks it: funcrefs must be
// functions of s; host values stand for themselves in the extern
// hierarchy and become opaque internalized references as anyref.
func (s *Store) importRef(t ValType, r any, def ...*typeDef) (any, error) {
	var d *typeDef
	if len(def) > 0 {
		d = def[0]
	}
	if r == nil {
		if !t.Nullable() {
			return nil, errors.New("TypeError: null for a non-nullable reference")
		}
		return nil, nil
	}
	switch v := r.(type) {
	case *Func:
		if v == nil { // a typed nil *Func is not null: reject it
			return nil, errors.New("TypeError: funcref value is not a function")
		}
		if (d != nil && d.kind == compFunc) || t.Heap() == FuncRef {
			if v.store != s {
				return nil, errors.New("TypeError: function belongs to another agent")
			}
		}
	case *Struct:
		if v == nil {
			return nil, errNotRef
		}
		if v.store != s {
			if t.Heap() == AnyRef {
				return hostAny{r}, nil
			}
			if t.Heap() != ExternRef {
				return nil, errors.New("TypeError: struct belongs to another agent")
			}
		}
	case *Array:
		if v == nil {
			return nil, errNotRef
		}
		if v.store != s {
			if t.Heap() == AnyRef {
				return hostAny{r}, nil
			}
			if t.Heap() != ExternRef {
				return nil, errors.New("TypeError: array belongs to another agent")
			}
		}
	case *Exception:
		if v == nil {
			return nil, errNotRef
		}
		if v.store != nil && v.store != s {
			if t.Heap() == AnyRef {
				return hostAny{r}, nil
			}
			if t.Heap() != ExternRef {
				return nil, errors.New("TypeError: exception belongs to another agent")
			}
		}
	}
	if t.Heap() == AnyRef {
		switch r.(type) {
		case *Struct, *Array, I31:
		default:
			return hostAny{r}, nil
		}
	}
	if !refMatches(r, t, d) {
		switch {
		case t.Heap() == FuncRef || (d != nil && d.kind == compFunc):
			return nil, errors.New("TypeError: funcref value is not a function")
		}
		return nil, errNotRef
	}
	return r, nil
}

// exportRef converts a slot reference for the host.
func exportRef(r any) any {
	if h, ok := r.(hostAny); ok {
		return h.v
	}
	return r
}

// valSub reports whether value type a (heap def ad if concrete) is a
// subtype of b (bd): numbers must be equal; references follow the GC
// proposal's subtyping (nullability, abstract hierarchy, declared
// supertypes of canonical concrete types).
func valSub(a ValType, ad *typeDef, b ValType, bd *typeDef) bool {
	if !a.IsRef() || !b.IsRef() {
		return a == b
	}
	if a.Nullable() && !b.Nullable() {
		return false
	}
	return heapSub(a, ad, b, bd)
}

// valEq reports whether two value types are the same type.
func valEq(a ValType, ad *typeDef, b ValType, bd *typeDef) bool {
	return valSub(a, ad, b, bd) && valSub(b, bd, a, ad)
}

// heapTop returns the top of the hierarchy of a heap type.
func heapTop(t ValType, d *typeDef) ValType {
	if t.IsConcrete() {
		if d != nil && d.kind == compFunc {
			return FuncRef
		}
		return AnyRef
	}
	switch t.Heap() {
	case FuncRef, NullFuncRef:
		return FuncRef
	case ExternRef, NullExternRef:
		return ExternRef
	case ExnRef, NullExnRef:
		return ExnRef
	}
	return AnyRef
}

func heapSub(a ValType, ad *typeDef, b ValType, bd *typeDef) bool {
	if heapTop(a, ad) != heapTop(b, bd) {
		return false
	}
	ah, bh := a.Heap(), b.Heap()
	switch {
	case a.IsConcrete() && b.IsConcrete():
		return ad.subOf(bd)
	case a.IsConcrete():
		switch bh {
		case FuncRef, AnyRef:
			return true
		case EqRef:
			return ad != nil && ad.kind != compFunc
		case StructRef:
			return ad != nil && ad.kind == compStruct
		case ArrayRef:
			return ad != nil && ad.kind == compArray
		}
		return false
	case b.IsConcrete():
		return ah == NullRef || ah == NullFuncRef
	}
	if ah == bh {
		return true
	}
	switch ah {
	case NullRef, NullFuncRef, NullExternRef, NullExnRef:
		return true // bottoms (same hierarchy checked above)
	case I31Ref, StructRef, ArrayRef:
		return bh == EqRef || bh == AnyRef
	case EqRef:
		return bh == AnyRef
	}
	return false
}
