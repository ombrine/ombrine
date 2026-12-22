package webapi

import (
	"bytes"
	"fmt"
	"strings"

	"browser/dom"
	"browser/js"
)

// sval is a runtime-independent serialized value (structured
// serialization). Objects referenced several times share one *sval, so
// cycles survive.
type sval struct {
	kind   byte // see svXxx
	b      bool
	f      float64
	s, s2  string
	s3     string
	bytes  []byte
	keys   []string
	vals   []*sval
	length int
	off    int
	buf    *sval
	host   any
}

const (
	svUndefined = iota
	svNull
	svBool
	svNumber
	svString
	svBigInt
	svObject
	svArray
	svDate
	svRegExp
	svMap
	svSet
	svError
	svBuffer
	svView
	svBoxed
	svHost
	svDOMException
)

const cloneHelperSrc = `(function(){
"use strict";
const OTS = Object.prototype.toString, AF = Array.from, keys = Object.keys, isArr = Array.isArray, isView = ArrayBuffer.isView;
const dateTime = Date.prototype.getTime;
const mapEntries = Map.prototype.entries, setValues = Set.prototype.values;
const reSrc = Object.getOwnPropertyDescriptor(RegExp.prototype, "source").get;
const reFlags = Object.getOwnPropertyDescriptor(RegExp.prototype, "flags").get;
const mapSet = Map.prototype.set, setAdd = Set.prototype.add;
const ctors = {Int8Array, Uint8Array, Uint8ClampedArray, Int16Array, Uint16Array, Int32Array, Uint32Array,
  Float32Array, Float64Array, BigInt64Array, BigUint64Array, DataView};
if (typeof Float16Array !== "undefined") ctors.Float16Array = Float16Array;
const errs = {Error, EvalError, RangeError, ReferenceError, SyntaxError, TypeError, URIError};
const hasOwn = Object.prototype.hasOwnProperty;
const abResizable = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, "resizable");
const abMax = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, "maxByteLength");
const brand = (f, v) => { try { f.call(v, {}); return true; } catch (e) { return false; } };
const weakChecks = [WeakMap.prototype.has, WeakSet.prototype.has];
if (typeof WeakRef !== "undefined") weakChecks.push(WeakRef.prototype.deref);
const valueOfs = {"[object Boolean]": Boolean.prototype.valueOf, "[object Number]": Number.prototype.valueOf,
  "[object String]": String.prototype.valueOf, "[object BigInt]": BigInt.prototype.valueOf};
return {
  info(v) {
    const t = OTS.call(v);
    if (typeof v === "function") return ["function"];
    switch (t) {
      case "[object Date]": return ["date", dateTime.call(v)];
      case "[object RegExp]": return ["regexp", reSrc.call(v), reFlags.call(v)];
      case "[object Map]": return ["map", AF(mapEntries.call(v))];
      case "[object Set]": return ["set", AF(setValues.call(v))];
      case "[object ArrayBuffer]": return ["buffer"];
      case "[object Promise]": if (v instanceof Promise) return ["function"]; break;
      case "[object SharedArrayBuffer]": return ["function"];
      case "[object Error]": {
        let name = v.name; if (!(name in errs)) name = "Error";
        const msg = Object.prototype.hasOwnProperty.call(v, "message") ? String(v.message) : "";
        const d = Object.getOwnPropertyDescriptor(v, "cause");
        const r = ["error", name, msg, typeof v.stack === "string" ? v.stack : ""];
        if (d && hasOwn.call(d, "value")) r.push(d.value);
        return r;
      }
    }
    for (const f of weakChecks) if (brand(f, v)) return ["function"];
    if (t in valueOfs) return ["boxed", valueOfs[t].call(v)];
    if (isView(v)) {
      const name = t.slice(8, -1);
      return ["view", name, v.buffer, v.byteOffset, name === "DataView" ? v.byteLength : v.length];
    }
    if (isArr(v)) return ["array", v.length, keys(v)];
    return ["object", keys(v)];
  },
  makeDate: (t) => new Date(t),
  makeRegExp: (s, f) => new RegExp(s, f),
  makeMap: () => new Map(), mapSet: (m, k, v) => { mapSet.call(m, k, v); },
  makeSet: () => new Set(), setAdd: (s, v) => { setAdd.call(s, v); },
  makeError: (n, m, st, hc, c) => { const e = new (errs[n] || Error)(m); if (st) Object.defineProperty(e, "stack", {value: st, writable: true, configurable: true}); if (hc) Object.defineProperty(e, "cause", {value: c, writable: true, configurable: true}); return e; },
  bufInfo: (b) => abResizable && abResizable.get.call(b) ? abMax.get.call(b) : -1,
  makeResizable: (src, max) => { const b = new ArrayBuffer(src.byteLength, {maxByteLength: max}); new Uint8Array(b).set(new Uint8Array(src)); return b; },
  makeView: (n, b, o, l) => new (ctors[n])(b, o, l),
  makeBoxed: (v) => Object(v),
  makeArray: (n) => new Array(n),
};
})()`

func (w *Window) cloneHelpers() *js.Object {
	if w.cloneH == nil {
		v, err := w.rt.RunScript("webapi:clone", cloneHelperSrc)
		if err != nil {
			panic("webapi: clone helper: " + err.Error())
		}
		w.cloneH = v.Object()
	}
	return w.cloneH
}

func (w *Window) cloneCall(name string, args ...js.Value) (js.Value, error) {
	h := w.cloneHelpers()
	f, err := h.Get(w.rt, name)
	if err != nil {
		return js.Undefined, err
	}
	return w.rt.Call(f, js.Undefined, args...)
}

func dataCloneErr(what string) error {
	return DOMErr("DataCloneError", what+" could not be cloned.")
}

type cloneable struct {
	serialize   func(o *js.Object) (any, bool)
	deserialize func(v any) js.Value
}

// RegisterCloneable makes platform objects structured-cloneable:
// serialize returns a runtime-independent Go value for objects it handles
// (ok=false for others); deserialize recreates an object in this window.
// Serialized values must not reference JS values of this runtime.
func (w *Window) RegisterCloneable(serialize func(o *js.Object) (any, bool), deserialize func(v any) js.Value) {
	w.cloneables = append(w.cloneables, cloneable{serialize, deserialize})
}

// serialize implements StructuredSerialize.
func (w *Window) serialize(v js.Value) (*sval, error) {
	memo := map[*js.Object]*sval{}
	return w.ser(v, memo, 0)
}

// transferList converts a sequence<object> transfer list (undefined:
// empty).
func (c *Call) transferList(v js.Value) []*js.Object {
	if v.IsUndefined() {
		return nil
	}
	var list []*js.Object
	c.iterate(v, 1<<16, func(x js.Value) {
		o := x.Object()
		if o == nil {
			c.TypeError("Failed to convert value to 'object'.")
		}
		list = append(list, o)
	})
	return list
}

// serializeTransfer implements StructuredSerializeWithTransfer. Only
// ArrayBuffers are transferable: they are detached after serialization
// succeeds and their bytes move into the serialized value (no copy).
func (w *Window) serializeTransfer(v js.Value, transfer []*js.Object) (*sval, error) {
	if len(transfer) == 0 {
		return w.serialize(v)
	}
	memo := map[*js.Object]*sval{}
	for i, t := range transfer {
		if _, ok := memo[t]; ok {
			return nil, DOMErr("DataCloneError", fmt.Sprintf("ArrayBuffer at index %d is a duplicate of an earlier ArrayBuffer.", i))
		}
		if _, ok := t.ArrayBufferBytes(); ok {
			if _, ok := w.bufferSource(t.Value()); ok { // not shared
				memo[t] = &sval{kind: svBuffer, b: true}
				continue
			}
		} else if w.IsBufferSource(t.Value()) && !w.isView(t.Value()) {
			return nil, DOMErr("DataCloneError", fmt.Sprintf("ArrayBuffer at index %d is already detached.", i))
		}
		return nil, DOMErr("DataCloneError", fmt.Sprintf("Value at index %d does not have a transferable type.", i))
	}
	s, err := w.ser(v, memo, 0)
	if err != nil {
		return nil, err
	}
	for _, t := range transfer {
		data, _ := t.DetachArrayBuffer()
		if data == nil {
			data = []byte{}
		}
		memo[t].bytes = data
	}
	return s, nil
}

// isView reports whether v is an ArrayBufferView (ArrayBuffer.isView).
func (w *Window) isView(v js.Value) bool {
	r, err := w.callHelper("isView", v)
	return err == nil && r.BoolValue()
}

func (w *Window) ser(v js.Value, memo map[*js.Object]*sval, depth int) (*sval, error) {
	if depth > 2000 {
		return nil, RangeErr("Maximum structured clone depth exceeded")
	}
	switch {
	case v.IsUndefined():
		return &sval{kind: svUndefined}, nil
	case v.IsNull():
		return &sval{kind: svNull}, nil
	case v.IsBool():
		return &sval{kind: svBool, b: v.BoolValue()}, nil
	case v.IsNumber():
		return &sval{kind: svNumber, f: v.Float()}, nil
	case v.IsString():
		return &sval{kind: svString, s: v.StringValue()}, nil
	case v.IsBigInt():
		s, _ := w.rt.ToString(v)
		return &sval{kind: svBigInt, s: s}, nil
	case v.IsSymbol():
		return nil, dataCloneErr("Symbol()")
	}
	o := v.Object()
	if s, ok := memo[o]; ok {
		return s, nil
	}
	if _, ok := o.ArrayBufferBytes(); ok {
		b, ok := w.bufferSource(v)
		if !ok {
			return nil, dataCloneErr("SharedArrayBuffer")
		}
		s := &sval{kind: svBuffer, bytes: bytes.Clone(b), length: -1}
		if mx, err := w.cloneCall("bufInfo", v); err == nil && mx.IsNumber() {
			s.length = int(mx.Float()) // maxByteLength of a resizable buffer
		}
		memo[o] = s
		return s, nil
	}
	if h := o.Host(); h != nil {
		if de, ok := h.(*dom.DOMException); ok { // serializable platform object
			s := &sval{kind: svDOMException, s: de.Name, s2: de.Message}
			memo[o] = s
			return s, nil
		}
		for i, c := range w.cloneables {
			if hv, ok := c.serialize(o); ok {
				s := &sval{kind: svHost, host: hv, length: i}
				memo[o] = s
				return s, nil
			}
		}
		if _, isWin := h.(*Window); !isWin {
			name := "#<Object>"
			if cn, err := w.rt.Call(w.helper("tag"), js.Undefined, v); err == nil {
				name = strings.TrimSuffix(strings.TrimPrefix(cn.StringValue(), "[object "), "]")
			}
			return nil, dataCloneErr(name + " object")
		}
		return nil, dataCloneErr("Window object")
	}
	info, err := w.cloneCall("info", v)
	if err != nil {
		return nil, err
	}
	io := info.Object()
	at := func(i int) js.Value { x, _ := io.Index(w.rt, i); return x }
	kind := at(0).StringValue()
	s := &sval{}
	memo[o] = s
	switch kind {
	case "function":
		return nil, dataCloneErr("function")
	case "date":
		s.kind, s.f = svDate, at(1).Float()
	case "regexp":
		s.kind, s.s, s.s2 = svRegExp, at(1).StringValue(), at(2).StringValue()
	case "boxed":
		s.kind = svBoxed
		inner, err := w.ser(at(1), memo, depth+1)
		if err != nil {
			return nil, err
		}
		s.vals = []*sval{inner}
	case "error":
		s.kind, s.s, s.s2, s.s3 = svError, at(1).StringValue(), at(2).StringValue(), at(3).StringValue()
		if io.Len() > 4 { // own data property "cause"
			c, err := w.ser(at(4), memo, depth+1)
			if err != nil {
				return nil, err
			}
			s.vals = []*sval{c}
		}
	case "buffer":
		// not readable above: detached
		return nil, dataCloneErr("An ArrayBuffer is detached and")
	case "view":
		s.kind, s.s = svView, at(1).StringValue()
		buf, err := w.ser(at(2), memo, depth+1)
		if err != nil {
			return nil, err
		}
		s.buf = buf
		s.off = int(at(3).Float())
		s.length = int(at(4).Float())
	case "map", "set":
		if kind == "map" {
			s.kind = svMap
		} else {
			s.kind = svSet
		}
		arr := at(1).Object()
		n := arr.Len()
		for i := 0; i < n; i++ {
			e, _ := arr.Index(w.rt, i)
			if kind == "map" {
				eo := e.Object()
				k, _ := eo.Index(w.rt, 0)
				val, _ := eo.Index(w.rt, 1)
				ks, err := w.ser(k, memo, depth+1)
				if err != nil {
					return nil, err
				}
				vs, err := w.ser(val, memo, depth+1)
				if err != nil {
					return nil, err
				}
				s.vals = append(s.vals, ks, vs)
			} else {
				es, err := w.ser(e, memo, depth+1)
				if err != nil {
					return nil, err
				}
				s.vals = append(s.vals, es)
			}
		}
	case "array", "object":
		var keysV js.Value
		if kind == "array" {
			s.kind = svArray
			s.length = int(at(1).Float())
			keysV = at(2)
		} else {
			s.kind = svObject
			keysV = at(1)
		}
		ko := keysV.Object()
		n := ko.Len()
		for i := 0; i < n; i++ {
			k, _ := ko.Index(w.rt, i)
			ks := k.StringValue()
			pv, err := o.Get(w.rt, ks)
			if err != nil {
				return nil, err
			}
			ps, err := w.ser(pv, memo, depth+1)
			if err != nil {
				return nil, err
			}
			s.keys = append(s.keys, ks)
			s.vals = append(s.vals, ps)
		}
	}
	return s, nil
}

// deserialize implements StructuredDeserialize into this window's realm.
func (w *Window) deserialize(s *sval) js.Value {
	if s == nil {
		return js.Undefined
	}
	v, _ := w.deser(s, map[*sval]js.Value{}, 0)
	return v
}

func (w *Window) deser(s *sval, memo map[*sval]js.Value, depth int) (js.Value, error) {
	switch s.kind {
	case svUndefined:
		return js.Undefined, nil
	case svNull:
		return js.Null, nil
	case svBool:
		return js.Bool(s.b), nil
	case svNumber:
		return js.Number(s.f), nil
	case svString:
		return js.String(s.s), nil
	case svBigInt:
		return w.rt.RunScript("bigint", s.s+"n")
	}
	if v, ok := memo[s]; ok {
		return v, nil
	}
	if depth > 2000 {
		return js.Undefined, nil
	}
	var v js.Value
	var err error
	switch s.kind {
	case svDate:
		v, err = w.cloneCall("makeDate", js.Number(s.f))
	case svRegExp:
		v, err = w.cloneCall("makeRegExp", js.String(s.s), js.String(s.s2))
	case svError:
		hasCause, cause := js.Bool(false), js.Undefined
		if len(s.vals) == 1 {
			hasCause = js.Bool(true)
			cause, _ = w.deser(s.vals[0], memo, depth+1)
		}
		v, err = w.cloneCall("makeError", js.String(s.s), js.String(s.s2), js.String(s.s3), hasCause, cause)
	case svBoxed:
		inner, _ := w.deser(s.vals[0], memo, depth+1)
		v, err = w.cloneCall("makeBoxed", inner)
	case svBuffer:
		if s.b {
			// transferred: the bytes move into the new buffer (a value is
			// deserialized once when it carries a transfer)
			v = w.rt.NewArrayBuffer(s.bytes).Value()
			s.b, s.bytes = false, nil
		} else {
			v, err = w.NewArrayBuffer(s.bytes) // copies
			if err == nil && s.length >= len(s.bytes) {
				v, err = w.cloneCall("makeResizable", v, js.Number(float64(s.length)))
			}
		}
	case svView:
		var buf js.Value
		buf, err = w.deser(s.buf, memo, depth+1)
		if err == nil {
			v, err = w.cloneCall("makeView", js.String(s.s), buf, js.Number(float64(s.off)), js.Number(float64(s.length)))
		}
	case svDOMException:
		v = w.newDOMException(s.s, s.s2)
	case svHost:
		v = js.Null
		if s.length >= 0 && s.length < len(w.cloneables) {
			v = w.cloneables[s.length].deserialize(s.host)
		}
	case svMap:
		v, err = w.cloneCall("makeMap")
		if err != nil {
			break
		}
		memo[s] = v
		for i := 0; i+1 < len(s.vals); i += 2 {
			k, _ := w.deser(s.vals[i], memo, depth+1)
			val, _ := w.deser(s.vals[i+1], memo, depth+1)
			w.cloneCall("mapSet", v, k, val)
		}
		return v, nil
	case svSet:
		v, err = w.cloneCall("makeSet")
		if err != nil {
			break
		}
		memo[s] = v
		for _, e := range s.vals {
			x, _ := w.deser(e, memo, depth+1)
			w.cloneCall("setAdd", v, x)
		}
		return v, nil
	case svArray, svObject:
		var o *js.Object
		if s.kind == svArray {
			av, e := w.cloneCall("makeArray", js.Number(float64(s.length)))
			if e != nil {
				return js.Undefined, e
			}
			o = av.Object()
		} else {
			o = w.rt.NewObject()
		}
		v = o.Value()
		memo[s] = v
		for i, k := range s.keys {
			x, _ := w.deser(s.vals[i], memo, depth+1)
			o.DefineDataProperty(k, x, true, true, true)
		}
		return v, nil
	}
	if err != nil {
		return js.Undefined, err
	}
	memo[s] = v
	return v, nil
}
