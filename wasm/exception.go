package wasm

import (
	"errors"
	"fmt"
)

// Exception is a WebAssembly exception: a tag and its payload. It is the
// value of an exnref. Code that throws (throw, throw_ref, rethrow) and is
// not caught inside WebAssembly returns the *Exception from Func.Call as
// its error; a host function returning an *Exception error throws it into
// the calling WebAssembly code, where try_table / try can catch it. Any
// other host error (a trap, an interrupt) is not catchable.
type Exception struct {
	store   *Store
	tag     *Tag
	payload []Value
	c       *gcCohort

	// HostData is free for the embedder (the JS bindings keep the
	// WebAssembly.Exception object, or the thrown JS value for JSTag
	// exceptions, so identity is preserved across WebAssembly frames).
	HostData any
}

const excValueBytes = 40 // approximate sizeof(Value)

// JSTag is the tag of JavaScript exceptions seen from WebAssembly
// (WebAssembly.JSTag): its payload is the thrown value as an externref.
// The JS bindings wrap a thrown JS value that is not a
// WebAssembly.Exception into an Exception with this tag.
var JSTag = NewTag(&FuncType{Params: []ValType{ExternRef}})

// NewException creates an exception with the given tag and payload, which
// must match the tag's parameter types (references must be valid in s).
func (s *Store) NewException(tag *Tag, payload []Value) (*Exception, error) {
	if tag == nil || tag.typ == nil {
		return nil, errors.New("TypeError: invalid tag")
	}
	ps := tag.typ.Params
	if len(payload) != len(ps) {
		return nil, fmt.Errorf("TypeError: exception payload has %d values, the tag expects %d", len(payload), len(ps))
	}
	bytes := gcObjectHeader + int64(len(ps))*excValueBytes
	c, err := s.gcCharge(bytes)
	if err != nil {
		return nil, err
	}
	e := &Exception{store: s, tag: tag, c: c}
	if c == nil {
		gcOwnCharge(s, e, bytes)
	}
	vals := make([]Value, len(ps))
	for i, p := range ps {
		v := payload[i]
		if !sameValType(v.Type, p) {
			return nil, errArgType
		}
		v.Type = p
		if p.IsRef() {
			var def *typeDef
			if tag.def != nil && i < len(tag.def.params) {
				def = tag.def.params[i].def
			}
			ref, err := s.importRef(p, v.Ref, def)
			if err != nil {
				return nil, err
			}
			v.Ref = ref
		} else {
			v.Bits = normBits(p, v.Bits)
			if p != V128 {
				v.Hi = 0
			}
		}
		vals[i] = v
	}
	e.payload = vals
	return e, nil
}

// Tag returns the exception's tag.
func (e *Exception) Tag() *Tag { return e.tag }

// Payload returns the exception's values in tag parameter order. The
// slice must not be modified. References of the any hierarchy holding host
// values are returned as those host values.
func (e *Exception) Payload() []Value {
	out := make([]Value, len(e.payload))
	for i, v := range e.payload {
		if v.Type.IsRef() {
			v.Ref = exportRef(v.Ref)
		}
		out[i] = v
	}
	return out
}

// HasTag reports whether the exception has tag t (WebAssembly.Exception.is).
func (e *Exception) HasTag(t *Tag) bool { return e.tag == t }

func (e *Exception) Error() string { return "wasm: uncaught exception" }

// sameValType reports whether a host-supplied Value type matches the
// declared type t. Reference values are checked by importRef, so any
// reference type of the same hierarchy is accepted here.
func sameValType(have, want ValType) bool {
	if have == want {
		return true
	}
	return have.IsRef() && want.IsRef()
}
