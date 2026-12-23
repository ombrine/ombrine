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
const apply = Function.prototype.apply, AB = ArrayBuffer;
const ESt = Error.prototype.toString;
const abLen = Object.getOwnPropertyDescriptor(AB.prototype, "byteLength").get;
const RDP = Reflect.defineProperty, RSet = Reflect.set, SymIt = Symbol.iterator, TE = TypeError;
const call = Function.prototype.call.bind(Function.prototype.call);
const ROK = Reflect.ownKeys, RGOPD = Reflect.getOwnPropertyDescriptor, RA = Reflect.apply;
return {
  // runs member k of interface prototype (or [Global]) p on self, an
  // object of this realm, for a call from another realm (binding.go
  // forwardForeign); [LegacyUnforgeable] members are own properties of self
  forward: (p, k, setter, self, args) => {
    const d = RGOPD(p, k) || RGOPD(self, k);
    if (!d) throw new TE("Illegal invocation");
    if ("value" in d) return RA(d.value, self, args);
    if (setter) { if (d.set) RA(d.set, self, [args[0]]); return undefined; }
    return d.get ? RA(d.get, self, []) : undefined;
  },
  // the own string-keyed accessor properties of o, flattened as
  // [key, get, set, enumerable, configurable, ...] (cross-window membrane)
  ownAccessors: (o) => {
    const r = [];
    for (const k of ROK(o)) {
      if (typeof k !== "string") continue;
      const d = RGOPD(o, k);
      if (d && (d.get || d.set)) r.push(k, d.get, d.set, !!d.enumerable, !!d.configurable);
    }
    return r;
  },
  // the ECMAScript built-in functions reachable from the global
  // constructors and namespaces, flattened as [path, fn, ...] (membrane
  // forwarding of built-ins called on another realm's objects, frames.go)
  builtins: (g) => {
    const r = [], seen = new Set();
    const add = (path, f) => { if (typeof f === "function" && !seen.has(f)) { seen.add(f); r.push(path, f); } };
    const walk = (path, o) => {
      if (o === null || (typeof o !== "object" && typeof o !== "function")) return;
      for (const k of ROK(o)) {
        const d = RGOPD(o, k);
        if (!d) continue;
        const kn = typeof k === "string" ? k : "@" + String(k);
        if ("value" in d) add(path + "." + kn, d.value);
        else { add("get " + path + "." + kn, d.get); add("set " + path + "." + kn, d.set); }
      }
    };
    const names = ["Object", "Function", "Array", "String", "Number", "Boolean", "Symbol", "BigInt", "Date", "RegExp",
      "Error", "Map", "Set", "WeakMap", "WeakSet", "WeakRef", "FinalizationRegistry", "Promise", "ArrayBuffer",
      "SharedArrayBuffer", "DataView", "Int8Array", "Uint8Array", "Uint8ClampedArray", "Int16Array", "Uint16Array",
      "Int32Array", "Uint32Array", "Float16Array", "Float32Array", "Float64Array", "BigInt64Array", "BigUint64Array",
      "Reflect", "JSON", "Math", "Atomics", "Iterator"];
    for (const n of names) {
      const d = RGOPD(g, n);
      const c = d && d.value;
      if (!c) continue;
      add(n, c);
      walk(n, c);
      if (typeof c === "function" && c.prototype) walk(n + ".prototype", c.prototype);
    }
    const TA = Object.getPrototypeOf(Int8Array);
    walk("%TypedArray%", TA);
    walk("%TypedArray%.prototype", TA.prototype);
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
  tag: (v) => OTS.call(v),
  isView: (v) => isView(v),
  isArrayBuffer: (v) => v instanceof AB,
  errToString: (e) => {
    if (e instanceof Error) return apply.call(ESt, e, []);
    try { return String(e); } catch (_) { return OTS.call(e); }
  },
  // a detached ArrayBuffer (byteLength brand check) or any view
  isBufferSource: (v) => { if (isView(v)) return true; try { apply.call(abLen, v, []); return true; } catch (_) { return false; } },
  makePromiseResolved: (v) => Promise.resolve(v),
  makePromiseRejected: (v) => Promise.reject(v),
  isPromise: (v) => v instanceof Promise,
  bind: (f, t) => f.bind(t),
  defineGetterValue: (o, k, v) => Object.defineProperty(o, k, {value: v, writable: true, configurable: true, enumerable: true}),
  freeze: (o) => Object.freeze(o),
  setTag: (o, t) => Object.defineProperty(o, Symbol.toStringTag, {value: t, configurable: true}),
  ownKeys: (o) => Reflect.ownKeys(o),
  compileHandler: (src) => (0, eval)(src),
  makeIterator: (arr, kind) => {
    // kind: 0 keys, 1 values, 2 entries over a snapshot array of [k, v]
    let i = 0;
    const it = { next() { if (i >= arr.length) return {value: undefined, done: true};
      const e = arr[i++]; return {value: kind === 0 ? e[0] : kind === 1 ? e[1] : [e[0], e[1]], done: false}; },
      [Symbol.iterator]() { return this; } };
    return it;
  },
  // WebIDL pair iterator prototype for interface tag ("<tag> Iterator"):
  // iterators are live, calling at(i) for the i-th [k, v] (undefined at
  // the end) on each next().
  pairIteratorProto: (tag) => {
    const IP = Object.getPrototypeOf(Object.getPrototypeOf([][Symbol.iterator]()));
    const states = new WeakMap();
    const proto = Object.create(IP);
    Object.defineProperty(proto, "next", {value: function next() {
      const st = states.get(this);
      if (!st) throw new TypeError("Illegal invocation");
      const e = st.done ? undefined : st.at(st.i);
      if (e === undefined) { st.done = true; return {value: undefined, done: true}; }
      st.i++;
      return {value: st.kind === 0 ? e[0] : st.kind === 1 ? e[1] : [e[0], e[1]], done: false};
    }, writable: true, enumerable: true, configurable: true});
    Object.defineProperty(proto, Symbol.toStringTag, {value: tag + " Iterator", configurable: true});
    return (at, kind) => { const it = Object.create(proto); states.set(it, {at, kind, i: 0, done: false}); return it; };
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
