package webapi

// WebAssembly reference values at the JS boundary (JS API ToWebAssemblyValue
// / ToJSValue for the GC, typed function references and exception handling
// proposals) and the exception interop between JS and Wasm, following V8
// (Chromium 156): JSToWasmObject / WasmToJSObject, IsJSCompatibleSignature
// and the "uncatchable by Wasm" marker of trap errors.
//
//   - i31ref: a JS Number that is an integer in [-2^30, 2^30-1] (not -0).
//     As anyref (and externref) such a number becomes an i31ref, any other
//     JS value a host reference; eqref/i31ref reject other numbers.
//   - GC structs and arrays reach JS as opaque objects: null prototype, no
//     properties, not extensible; the same object for the same Go object
//     (kept in its HostData).
//   - v128 and exnref values cannot cross: a call through a signature using
//     them throws TypeError, as do Global/Table/Exception accesses.
//   - A Wasm exception escaping to JS is thrown as its WebAssembly.Exception
//     object (one per exception, kept in Exception.HostData), or as the
//     thrown JS value itself for WebAssembly.JSTag exceptions. A JS
//     exception entering Wasm through an import becomes the exception of a
//     WebAssembly.Exception object, or a JSTag exception carrying the value.
//     Trap and stack overflow errors stay uncatchable by Wasm even after
//     crossing JS (V8 marks those error objects), and interrupts are never
//     converted.

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"weak"

	"browser/js"
	"browser/wasm"
)

// wasmRefCaches is the realm's weak bookkeeping for reference values.
type wasmRefCaches struct {
	// uncatchable holds the RuntimeError / RangeError objects made for
	// traps and stack overflows: Wasm catch clauses never see them.
	uncatchable  map[weak.Pointer[js.Object]]struct{}
	uncatchSweep int
}

// ---- signatures ----

// jsIncompatible reports whether values of type t cannot cross the JS
// boundary (v128, exnref, nullexnref).
func jsIncompatible(t wasm.ValType) bool {
	if t == wasm.V128 {
		return true
	}
	switch t.Heap() {
	case wasm.ExnRef, wasm.NullExnRef:
		return true
	}
	return false
}

// jsCompatibleSig implements V8's IsJSCompatibleSignature.
func jsCompatibleSig(ft *wasm.FuncType) bool {
	for _, t := range ft.Params {
		if jsIncompatible(t) {
			return false
		}
	}
	for _, t := range ft.Results {
		if jsIncompatible(t) {
			return false
		}
	}
	return true
}

const wasmTypeIncompat = "type incompatibility when transforming from/to JS"

// incompatErr is the TypeError for a value of type t at the boundary.
func incompatErr(t wasm.ValType) error {
	if t == wasm.V128 {
		return TypeErr("Invalid type v128")
	}
	return TypeErr("invalid type %s", t)
}

// ---- type strings ----

// wasmValueType parses a value type string as V8's GetValueType does
// (Global value, Tag parameters).
func wasmValueType(s string) (wasm.ValType, bool) {
	switch s {
	case "i32":
		return wasm.I32, true
	case "i64":
		return wasm.I64, true
	case "f32":
		return wasm.F32, true
	case "f64":
		return wasm.F64, true
	case "v128":
		return wasm.V128, true
	case "exnref":
		return wasm.ExnRef, true
	}
	return wasmTableType(s)
}

// wasmTableType parses a table element type string (V8's Table
// constructor: the reference types that have a JS representation).
func wasmTableType(s string) (wasm.ValType, bool) {
	switch s {
	case "anyfunc": // V8 does not accept "funcref"
		return wasm.FuncRef, true
	case "externref":
		return wasm.ExternRef, true
	case "anyref":
		return wasm.AnyRef, true
	case "eqref":
		return wasm.EqRef, true
	case "structref":
		return wasm.StructRef, true
	case "arrayref":
		return wasm.ArrayRef, true
	case "i31ref":
		return wasm.I31Ref, true
	}
	return 0, false
}

// ---- array-likes (V8 reads Tag parameters and Exception values by length) ----

// arrayLikeLen implements V8's GetIterableLength: ToArrayIndex(o.length);
// ok is false when length is not an array index.
func (ws *wasmState) arrayLikeLen(o *js.Object) (n uint32, ok bool, err error) {
	rt := ws.w.rt
	lv, err := o.Get(rt, "length")
	if err != nil {
		return 0, false, err
	}
	if lv.IsNumber() {
		f := lv.Float()
		if f >= 0 && f < math.MaxUint32 && f == math.Trunc(f) {
			return uint32(f), true, nil
		}
		return 0, false, nil
	}
	if lv.IsSymbol() {
		return 0, false, nil
	}
	s, err := rt.ToString(lv)
	if err != nil {
		return 0, false, err
	}
	u, perr := strconv.ParseUint(s, 10, 32)
	if perr != nil || u >= math.MaxUint32 || strconv.FormatUint(u, 10) != s {
		return 0, false, nil
	}
	return uint32(u), true, nil
}

// ---- GC objects ----

// gcObj returns the opaque JS object of a WebAssembly GC struct or array
// (cached in its HostData; an object of another realm is not reused).
func (ws *wasmState) gcObj(r any) *js.Object {
	var hd *any
	switch x := r.(type) {
	case *wasm.Struct:
		hd = &x.HostData
	case *wasm.Array:
		hd = &x.HostData
	default:
		return nil
	}
	if o, ok := (*hd).(*js.Object); ok {
		if h, ok := o.Host().(*wasmGCHost); ok && h.ws == ws {
			return o
		}
	}
	rt := ws.w.rt
	o := rt.NewObject()
	o.SetPrototype(nil)
	o.SetHost(&wasmGCHost{ws: ws, ref: r})
	o.PreventExtensions(rt)
	if *hd == nil {
		*hd = o
	}
	return o
}

// wasmGCHost is the host value of a GC object wrapper.
type wasmGCHost struct {
	ws  *wasmState
	ref any // *wasm.Struct or *wasm.Array
}

// gcRef returns the GC object behind a wrapper (nil otherwise).
func gcRef(v js.Value) any {
	if o := v.Object(); o != nil {
		if h, ok := o.Host().(*wasmGCHost); ok {
			return h.ref
		}
	}
	return nil
}

// ---- uncatchable errors ----

// markUncatchable records that the JS error thrown by err (a trap or a
// stack overflow) must not be caught by Wasm, and returns err.
func (ws *wasmState) markUncatchable(err error) error {
	ex, ok := err.(*js.Exception)
	if !ok {
		return err
	}
	o := ex.Value.Object()
	if o == nil {
		return err
	}
	c := &ws.refs
	if c.uncatchable == nil {
		c.uncatchable = make(map[weak.Pointer[js.Object]]struct{})
	}
	c.uncatchable[weak.Make(o)] = struct{}{}
	if len(c.uncatchable) > c.uncatchSweep {
		for k := range c.uncatchable {
			if k.Value() == nil {
				delete(c.uncatchable, k)
			}
		}
		c.uncatchSweep = 2*len(c.uncatchable) + 64
	}
	return err
}

func (ws *wasmState) isUncatchable(o *js.Object) bool {
	if ws.refs.uncatchable == nil {
		return false
	}
	_, ok := ws.refs.uncatchable[weak.Make(o)]
	return ok
}

// ---- value conversions ----

// i31Of converts a JS Number in i31 range (integral, not -0).
func i31Of(v js.Value) (wasm.I31, bool) {
	if !v.IsNumber() {
		return 0, false
	}
	f := v.Float()
	if f < -(1<<30) || f > 1<<30-1 || f != math.Trunc(f) || (f == 0 && math.Signbit(f)) {
		return 0, false
	}
	return wasm.I31(uint32(int32(f)) & 0x7fffffff), true
}

// toWasmRef implements ToWebAssemblyValue for reference types. Concrete
// types are only pre-checked here (a function, struct or array): package
// wasm checks the subtyping when the value is stored or passed.
func (ws *wasmState) toWasmRef(v js.Value, t wasm.ValType) (wasm.Value, error) {
	ref := func(r any) (wasm.Value, error) { return wasm.Value{Type: t, Ref: r}, nil }
	heap := t.Heap()
	if heap == wasm.ExnRef || heap == wasm.NullExnRef {
		return wasm.Value{}, incompatErr(t)
	}
	if v.IsNull() {
		if t.Nullable() {
			return ref(nil)
		}
		return wasm.Value{}, TypeErr("%s: null is not allowed for %s", wasmTypeIncompat, t)
	}
	exportedFunc := func() *wasm.Func {
		if o := v.Object(); o != nil && o.IsFunction() {
			if fh, ok := o.Host().(*wasmFuncHost); ok && fh.f.Store() == ws.st() {
				return fh.f
			}
		}
		return nil
	}
	if t.IsConcrete() {
		if f := exportedFunc(); f != nil {
			return ref(f)
		}
		if g := gcRef(v); g != nil {
			return ref(g)
		}
		return wasm.Value{}, TypeErr("%s: JS object does not match expected wasm type", wasmTypeIncompat)
	}
	switch heap {
	case wasm.FuncRef:
		if f := exportedFunc(); f != nil {
			return ref(f)
		}
		return wasm.Value{}, TypeErr("%s: value is not an exported WebAssembly function or null", wasmTypeIncompat)
	case wasm.ExternRef, wasm.AnyRef:
		// Numbers in i31 range are internalized as i31ref (V8), GC object
		// wrappers stand for their object; anything else is a host value.
		if i, ok := i31Of(v); ok {
			return ref(i)
		}
		if g := gcRef(v); g != nil {
			return ref(g)
		}
		return ref(v)
	case wasm.EqRef:
		if i, ok := i31Of(v); ok {
			return ref(i)
		}
		if g := gcRef(v); g != nil {
			return ref(g)
		}
		return wasm.Value{}, TypeErr("%s: eqref object must be null (if nullable), or a wasm struct/array, or a Number that fits in i31ref range", wasmTypeIncompat)
	case wasm.I31Ref:
		if i, ok := i31Of(v); ok {
			return ref(i)
		}
		return wasm.Value{}, TypeErr("%s: i31ref object must be null (if nullable) or a Number that fits in i31ref range", wasmTypeIncompat)
	case wasm.StructRef:
		if s, ok := gcRef(v).(*wasm.Struct); ok {
			return ref(s)
		}
		return wasm.Value{}, TypeErr("%s: structref object must be null (if nullable) or a wasm struct", wasmTypeIncompat)
	case wasm.ArrayRef:
		if a, ok := gcRef(v).(*wasm.Array); ok {
			return ref(a)
		}
		return wasm.Value{}, TypeErr("%s: arrayref object must be null (if nullable) or a wasm array", wasmTypeIncompat)
	case wasm.NullRef, wasm.NullFuncRef, wasm.NullExternRef:
		return wasm.Value{}, TypeErr("%s: only null allowed for null types", wasmTypeIncompat)
	}
	return wasm.Value{}, TypeErr("%s: unsupported value type %s", wasmTypeIncompat, t)
}

// refToJS implements ToJSValue for a reference (as stored in Value.Ref).
func (ws *wasmState) refToJS(r any) js.Value {
	switch x := r.(type) {
	case nil:
		return js.Null
	case js.Value:
		return x
	case *wasm.Func:
		if x == nil {
			return js.Null
		}
		return ws.funcObj(x, "").Value()
	case wasm.I31:
		return js.Number(float64(int32(uint32(x)<<1) >> 1))
	case *wasm.Struct, *wasm.Array:
		return ws.gcObj(x).Value()
	}
	return js.Undefined
}

// toJSChecked is ToJSValue for a value of declared type t, with the
// TypeError for types that have no JS representation.
func (ws *wasmState) toJSChecked(v wasm.Value, t wasm.ValType) (js.Value, error) {
	if jsIncompatible(t) {
		return js.Undefined, incompatErr(t)
	}
	return ws.toJS(v), nil
}

// ---- exceptions ----

// excObj returns the WebAssembly.Exception object of e (one per exception
// and realm, cached in e.HostData).
func (ws *wasmState) excObj(e *wasm.Exception) *js.Object {
	if o, ok := e.HostData.(*js.Object); ok {
		if h, ok := o.Host().(*wasmExceptionHost); ok && h.ws == ws {
			return o
		}
	}
	o := ws.w.rt.NewHostObject(ws.exception.JS, &wasmExceptionHost{ws: ws, exc: e, stack: js.Undefined})
	if e.HostData == nil {
		e.HostData = o
	}
	return o
}

// throwExc throws a Wasm exception escaping to JS: the payload of a
// JSTag exception (the original JS value), else its Exception object.
func (ws *wasmState) throwExc(e *wasm.Exception) error {
	rt := ws.w.rt
	if e.Tag() == wasm.JSTag {
		if v, ok := e.HostData.(js.Value); ok {
			return rt.Throw(v)
		}
		v := js.Null
		if p := e.Payload(); len(p) == 1 {
			v = ws.refToJS(p[0].Ref)
		}
		return rt.Throw(v)
	}
	return rt.Throw(ws.excObj(e).Value())
}

// toWasmThrow converts the error of a JS import (script exception or
// binding error) into what the import throws into Wasm: a catchable
// *wasm.Exception for JS exceptions, unchanged for interrupts, traps and
// stack overflows (and other engine errors).
func (ws *wasmState) toWasmThrow(err error) error {
	if err == nil {
		return nil
	}
	if js.IsInterrupted(err) {
		// The Wasm callers are stopped mid-work: leave their instances
		// trapped rather than re-enterable.
		ws.st().MarkInterrupted()
		return err
	}
	var e *wasm.Exception
	if errors.As(err, &e) {
		return e
	}
	switch err.(type) {
	case *jsErr:
		err = ws.jsErr(err)
	}
	ex, ok := err.(*js.Exception)
	if !ok {
		return err
	}
	v := ex.Value
	if o := v.Object(); o != nil {
		if h, ok := o.Host().(*wasmExceptionHost); ok {
			return h.exc
		}
		if ws.isUncatchable(o) {
			return err
		}
	}
	payload, perr := ws.toWasmRef(v, wasm.ExternRef)
	if perr != nil {
		return err
	}
	if v.IsNull() {
		payload = wasm.ValueExternRef(nil)
	}
	je, nerr := ws.st().NewException(wasm.JSTag, []wasm.Value{payload})
	if nerr != nil {
		return err
	}
	je.HostData = v
	return je
}

// jsErrMsg returns the message of a binding or engine error without its
// "TypeError: " prefix.
func jsErrMsg(err error) string {
	if e, ok := err.(*jsErr); ok {
		return e.msg
	}
	_, msg := splitErrName(err.Error())
	return msg
}

// ---- address types (memory64 / table64 JS API) ----

// addressType reads a descriptor's "address" member ("i32", the default,
// or "i64"), as V8's GetAddressType.
func (ws *wasmState) addressType(c *Call, d *js.Object) bool {
	v := ws.member(c, d, "address")
	if v.IsUndefined() {
		return false
	}
	switch s := c.W.toStr(v); s {
	case "i64":
		return true
	case "i32":
		return false
	default:
		c.TypeError("Unknown address type '%s'; pass 'i32' or 'i64'", s)
	}
	return false
}

// addrArg implements AddressValueToU64: [EnforceRange] unsigned long for
// i32 addresses, a BigInt in u64 range for i64 ones.
func (ws *wasmState) addrArg(c *Call, v js.Value, is64 bool, what string) uint64 {
	if !is64 {
		return uint64(ws.enforceULong(c, v, what))
	}
	b, err := c.RT.ToBigInt(v)
	c.Check(err)
	if b.Sign() < 0 || !b.IsUint64() {
		c.TypeError("%s must be in u64 range", what)
	}
	return b.Uint64()
}

// addrVal converts an address value for JS: a BigInt for i64 addresses.
func addrVal(n uint64, is64 bool) js.Value {
	if is64 {
		return js.BigInt(new(big.Int).SetUint64(n))
	}
	return js.Number(float64(n))
}

// maxMemory64Pages is V8's kSpecMaxMemory64Pages (16 GiB): the upper bound
// of a memory64 descriptor's initial and maximum.
const maxMemory64Pages = 262144
