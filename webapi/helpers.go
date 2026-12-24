package webapi

import (
	"bytes"

	"browser/js"
)

// helperSrc defines small JS functions used by the Go bindings. They
// capture the intrinsics at window creation so later page modifications of
// builtins don't affect the bindings.
const helperSrc = `(function(){
"use strict";
const AF = Array.from, OTS = Object.prototype.toString, isView = ArrayBuffer.isView;
const AB = ArrayBuffer, FBind = Function.prototype.bind;
const Err = Error, ESt = Error.prototype.toString, Str = String;
const FTS = Function.prototype.toString;
const abLen = Object.getOwnPropertyDescriptor(AB.prototype, "byteLength").get;
const RDP = Reflect.defineProperty, RSet = Reflect.set, SymIt = Symbol.iterator, SymTag = Symbol.toStringTag, TE = TypeError;
const call = Function.prototype.call.bind(Function.prototype.call);
const ROK = Reflect.ownKeys, RGOPD = Reflect.getOwnPropertyDescriptor, RA = Reflect.apply;
const P = Promise, PRes = Promise.resolve, PRej = Promise.reject;
const ODP = Object.defineProperty, OFrz = Object.freeze, OGPO = Object.getPrototypeOf, OCr = Object.create;
const WM = WeakMap, WMGet = WeakMap.prototype.get, WMSet = WeakMap.prototype.set;
const arrIterProto = OGPO(OGPO([][SymIt]()));
return {
  // the own string-keyed accessor properties of o, flattened as
  // [key, get, set, enumerable, configurable, ...] (cross-window membrane)
  ownAccessors: (o) => {
    const r = [];
    let n = 0;
    for (const k of ROK(o)) {
      if (typeof k !== "string") continue;
      const d = RGOPD(o, k);
      if (d && (d.get || d.set)) {
        r[n++] = k; r[n++] = d.get; r[n++] = d.set; r[n++] = !!d.enumerable; r[n++] = !!d.configurable;
      }
    }
    return r;
  },
  // Set(o, k, v, false): a refused assignment is not an error
  setNoThrow: (o, k, v) => RSet(o, k, v),
  // CreateDataProperty: false when o refuses the definition
  createDataProp: (o, k, v) => RDP(o, k, {value: v, writable: true, enumerable: true, configurable: true}),
  // WebIDL sequence<T> conversion (3.2.27): GetMethod(V, @@iterator) once,
  // then iterate; at most max values.
  sequence: (v, max) => {
    const m = v[SymIt];
    if (typeof m !== "function") throw new TE("The object must have a callable @@iterator property.");
    const it = call(m, v);
    if (it === null || (typeof it !== "object" && typeof it !== "function")) throw new TE("Result of the Symbol.iterator method is not an object");
    const next = it.next, out = [];
    for (;;) {
      const r = call(next, it);
      if (r === null || (typeof r !== "object" && typeof r !== "function")) throw new TE("Iterator result is not an object");
      if (r.done) return out;
      if (out.length >= max) return out; // our resource cap: the rest is ignored
      out[out.length] = r.value;
    }
  },
  arrayFrom: (x) => AF(x),
  tag: (v) => call(OTS, v),
  fnSource: (v) => call(FTS, v),
  symbolString: (v) => Str(v),
  isView: (v) => isView(v),
  isArrayBuffer: (v) => v instanceof AB,
  errToString: (e) => {
    if (e instanceof Err) return RA(ESt, e, []);
    try { return Str(e); } catch (_) { return call(OTS, e); }
  },
  // a detached ArrayBuffer (byteLength brand check) or any view
  isBufferSource: (v) => { if (isView(v)) return true; try { RA(abLen, v, []); return true; } catch (_) { return false; } },
  makePromiseResolved: (v) => RA(PRes, P, [v]),
  makePromiseRejected: (v) => RA(PRej, P, [v]),
  isPromise: (v) => v instanceof P,
  bind: (f, t) => RA(FBind, f, [t]),
  defineGetterValue: (o, k, v) => ODP(o, k, {value: v, writable: true, configurable: true, enumerable: true}),
  freeze: (o) => OFrz(o),
  setTag: (o, t) => ODP(o, SymTag, {value: t, configurable: true}),
  ownKeys: (o) => ROK(o),
  compileHandler: (src) => (0, eval)(src),
  makeIterator: (arr, kind) => {
    // kind: 0 keys, 1 values, 2 entries over a snapshot array of [k, v]
    let i = 0;
    const it = { next() { if (i >= arr.length) return {value: undefined, done: true};
      const e = arr[i++]; return {value: kind === 0 ? e[0] : kind === 1 ? e[1] : [e[0], e[1]], done: false}; },
      [SymIt]() { return this; } };
    return it;
  },
  // WebIDL pair iterator prototype for interface tag ("<tag> Iterator"):
  // iterators are live, calling at(i) for the i-th [k, v] (undefined at
  // the end) on each next().
  pairIteratorProto: (tag) => {
    const states = new WM();
    const proto = OCr(arrIterProto);
    ODP(proto, "next", {value: function next() {
      const st = call(WMGet, states, this);
      if (!st) throw new TE("Illegal invocation");
      const e = st.done ? undefined : st.at(st.i);
      if (e === undefined) { st.done = true; return {value: undefined, done: true}; }
      st.i++;
      return {value: st.kind === 0 ? e[0] : st.kind === 1 ? e[1] : [e[0], e[1]], done: false};
    }, writable: true, enumerable: true, configurable: true});
    ODP(proto, SymTag, {value: tag + " Iterator", configurable: true});
    return (at, kind) => { const it = OCr(proto); call(WMSet, states, it, {at, kind, i: 0, done: false}); return it; };
  },
};
})()`

func (w *Window) initHelpers() {
	v, err := w.rt.RunScript("webapi:helpers", helperSrc)
	if err != nil {
		panic("webapi: helper script failed: " + err.Error())
	}
	w.helpers = v.Object()
	w.captureIterIntrinsics()
}

// helper returns a helper function by name.
func (w *Window) helper(name string) js.Value {
	v, err := w.helpers.Get(w.rt, name)
	if err != nil || !v.IsCallable() {
		panic("webapi: unknown helper " + name)
	}
	return v
}

// callHelper calls a helper and returns its result (errors returned).
func (w *Window) callHelper(name string, args ...js.Value) (js.Value, error) {
	return w.rt.Call(w.helper(name), js.Undefined, args...)
}

// ---------------------------------------------------------------------------
// Byte transfer between Go and JS typed arrays (js/binary.go: no
// per-element copies). The js accessors return live slices aliasing the
// buffer: use them before script runs again, and copy what must outlive
// that.

// NewUint8Array creates a JS Uint8Array holding a copy of b.
func (w *Window) NewUint8Array(b []byte) (js.Value, error) {
	return w.rt.NewUint8Array(bytes.Clone(b)).Value(), nil
}

// NewUint8ClampedArray creates a JS Uint8ClampedArray holding a copy of b.
func (w *Window) NewUint8ClampedArray(b []byte) (js.Value, error) {
	return w.rt.NewUint8ClampedArray(bytes.Clone(b)).Value(), nil
}

// NewArrayBuffer creates a JS ArrayBuffer holding a copy of b.
func (w *Window) NewArrayBuffer(b []byte) (js.Value, error) {
	return w.rt.NewArrayBuffer(bytes.Clone(b)).Value(), nil
}

// bufferSource returns the live bytes of an ArrayBuffer or ArrayBufferView
// (WebIDL BufferSource); a detached or out-of-bounds one has no bytes. ok
// is false if v is neither. The slice aliases the buffer: use it before
// script runs again.
func (w *Window) bufferSource(v js.Value) ([]byte, bool) {
	o := v.Object()
	if o == nil {
		return nil, false
	}
	if b, ok := o.ArrayBufferBytes(); ok {
		// a SharedArrayBuffer is not a BufferSource (views on one are
		// accepted, as before)
		if r, err := w.callHelper("isBufferSource", v); err != nil || !r.BoolValue() {
			return nil, false
		}
		return b, true
	}
	if b, ok := o.BufferSourceBytes(); ok {
		return b, true
	}
	// a detached buffer or a view on one is still a BufferSource
	r, err := w.callHelper("isBufferSource", v)
	if err != nil || !r.BoolValue() {
		return nil, false
	}
	return []byte{}, true
}

// BytesOf copies the bytes of an ArrayBuffer or ArrayBufferView (none for
// a detached one). ok is false if v is neither.
func (w *Window) BytesOf(v js.Value) ([]byte, bool, error) {
	b, ok := w.bufferSource(v)
	if !ok {
		return nil, false, nil
	}
	return bytes.Clone(b), true, nil
}

// IsBufferSource reports whether v is an ArrayBuffer or ArrayBufferView.
func (w *Window) IsBufferSource(v js.Value) bool {
	_, ok := w.bufferSource(v)
	return ok
}

// ---------------------------------------------------------------------------
// Promises

// NewPromise returns a promise with Go resolve/reject functions.
func (w *Window) NewPromise() (*js.Object, func(js.Value), func(js.Value)) {
	return w.rt.NewPromise()
}

// ResolvedPromise returns Promise.resolve(v).
func (w *Window) ResolvedPromise(v js.Value) js.Value {
	p, resolve, _ := w.rt.NewPromise()
	resolve(v)
	return p.Value()
}

// RejectedPromise returns a promise rejected with the JS form of err.
func (w *Window) RejectedPromise(err error) js.Value {
	p, _, reject := w.rt.NewPromise()
	reject(w.ErrorValue(err))
	return p.Value()
}

// ErrorValue converts a Go error to the JS value it would throw.
func (w *Window) ErrorValue(err error) js.Value {
	e := w.toJSError(err)
	if ex, ok := e.(*js.Exception); ok {
		return ex.Value
	}
	return js.String(e.Error())
}

// PlainObject creates an ordinary object with the given properties.
func (w *Window) PlainObject(kv ...any) *js.Object {
	o := w.rt.NewObject()
	for i := 0; i+1 < len(kv); i += 2 {
		k, _ := kv[i].(string)
		o.DefineDataProperty(k, w.ToJS(kv[i+1]), true, true, true)
	}
	return o
}

// ToJS converts simple Go values to JS.
func (w *Window) ToJS(v any) js.Value {
	switch x := v.(type) {
	case nil:
		return js.Null
	case js.Value:
		return x
	case *js.Object:
		return x.Value()
	case string:
		return js.String(x)
	case bool:
		return js.Bool(x)
	case int:
		return js.Number(float64(x))
	case int64:
		return js.Number(float64(x))
	case float64:
		return js.Number(x)
	case float32:
		return js.Number(float64(x))
	case []string:
		return w.StrArray(x)
	}
	return js.Undefined
}

// Get reads o[key] ignoring errors (undefined on error).
func (w *Window) get(o *js.Object, key string) js.Value {
	if o == nil {
		return js.Undefined
	}
	v, err := o.Get(w.rt, key)
	if err != nil {
		panic(throwSignal{err})
	}
	return v
}

// setToStringTag defines o[Symbol.toStringTag] = tag (non-writable,
// non-enumerable).
func (w *Window) setToStringTag(o *js.Object, tag string) {
	w.callHelper("setTag", o.Value(), js.String(tag))
}
