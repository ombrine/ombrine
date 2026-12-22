package webapi

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"strings"

	"browser/dom"
	"browser/js"
)

// sval is a runtime-independent serialized value (structured
// serialization). Objects referenced several times share one *sval, so
// cycles survive. An sval holds only Go data, so it can be serialized on
// one agent's goroutine and deserialized on another's (postMessage to
// workers, BroadcastChannel). Deserialization never mutates it, except
// for transferred ArrayBuffers, whose bytes move to the receiver.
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
	svPort // a transferred MessagePort: length indexes message.ports
)

// Bounds of one structured serialization: the object graph depth (Go
// recursion), the number of serialized values and the bytes copied
// (strings, buffers). Deeper graphs throw a RangeError (as V8's stack
// check does); bigger ones a DataCloneError.
const (
	maxCloneDepth = 2000
	maxCloneNodes = 1 << 22
	maxCloneBytes = 512 << 20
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
// (ok=false for others); deserialize recreates an object in this window
// and returns undefined or null for values it does not know (the value
// may come from another realm, a worker for example, whose registrations
// differ). Serialized values must not reference JS values of any runtime
// and must be safe to read from another goroutine.
func (w *Window) RegisterCloneable(serialize func(o *js.Object) (any, bool), deserialize func(v any) js.Value) {
	w.cloneables = append(w.cloneables, cloneable{serialize, deserialize})
}

// serState is the state of one serialization.
type serState struct {
	memo  map[*js.Object]*sval
	nodes int
	bytes int64
	ports []*portCore // transferred MessagePorts (messaging.go)
}

func (st *serState) charge(n int) error {
	st.nodes++
	st.bytes += int64(n) + 32
	if st.nodes > maxCloneNodes || st.bytes > maxCloneBytes {
		return DOMErr("DataCloneError", "Data cannot be cloned, out of memory.")
	}
	return nil
}

// serialize implements StructuredSerialize.
func (w *Window) serialize(v js.Value) (*sval, error) {
	return w.ser(v, &serState{memo: map[*js.Object]*sval{}}, 0)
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

// message is a serialized message with its transferred MessagePorts
// (StructuredSerializeWithTransfer). It is runtime independent.
type message struct {
	data  *sval
	ports []*portCore // in transfer-list order: MessageEvent.ports
}

// serializeTransfer implements StructuredSerializeWithTransfer for
// callers that do not deliver ports (history state, structuredClone of
// values without ports).
func (w *Window) serializeTransfer(v js.Value, transfer []*js.Object) (*sval, error) {
	m, err := w.serializeMessage(v, transfer)
	if err != nil {
		return nil, err
	}
	return m.data, nil
}

// serializeMessage implements StructuredSerializeWithTransfer.
// Transferable objects are ArrayBuffers (detached once serialization
// succeeds; their bytes move into the message without a copy) and
// MessagePorts (detached from this realm; messages queued for them wait
// until the message is deserialized) and ImageBitmaps (cloned, then
// closed). On error nothing is transferred.
func (w *Window) serializeMessage(v js.Value, transfer []*js.Object) (*message, error) {
	st := &serState{memo: map[*js.Object]*sval{}}
	var portObjs []*messagePort
	var bitmaps []*imageBitmapHost
	for i, t := range transfer {
		if _, ok := st.memo[t]; ok {
			if _, isPort := t.Host().(*messagePort); isPort {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("Message port at index %d is a duplicate of an earlier port.", i))
			}
			return nil, DOMErr("DataCloneError", fmt.Sprintf("ArrayBuffer at index %d is a duplicate of an earlier ArrayBuffer.", i))
		}
		if mp, ok := t.Host().(*messagePort); ok && w.isClass(t, "MessagePort") {
			if mp.core == nil {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("Port at index %d is already neutered.", i))
			}
			st.memo[t] = &sval{kind: svPort, length: len(portObjs)}
			portObjs = append(portObjs, mp)
			continue
		}
		if bh, ok := t.Host().(*imageBitmapHost); ok && w.isClass(t, "ImageBitmap") {
			if bh.closed {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("ImageBitmap at index %d is detached.", i))
			}
			bitmaps = append(bitmaps, bh) // cloned, then closed (transfer)
			continue
		}
		if _, ok := t.ArrayBufferBytes(); ok {
			if _, ok := w.bufferSource(t.Value()); ok { // not shared
				st.memo[t] = &sval{kind: svBuffer, b: true}
				continue
			}
		} else if w.IsBufferSource(t.Value()) && !w.isView(t.Value()) {
			return nil, DOMErr("DataCloneError", fmt.Sprintf("ArrayBuffer at index %d is already detached.", i))
		}
		return nil, DOMErr("DataCloneError", fmt.Sprintf("Value at index %d does not have a transferable type.", i))
	}
	s, err := w.ser(v, st, 0)
	if err != nil {
		return nil, err
	}
	m := &message{data: s}
	for _, bh := range bitmaps {
		bh.closed = true
		bh.img = image.NewRGBA(image.Rectangle{})
	}
	for _, t := range transfer {
		sv := st.memo[t]
		if sv == nil || sv.kind != svBuffer {
			continue
		}
		data, _ := t.DetachArrayBuffer()
		if data == nil {
			data = []byte{}
		}
		sv.bytes = data
	}
	for _, mp := range portObjs {
		m.ports = append(m.ports, mp.detach())
	}
	return m, nil
}

// isClass reports whether o is an instance of the named class of this
// realm.
func (w *Window) isClass(o *js.Object, name string) bool {
	cl := w.classes[name]
	return cl != nil && cl.Is(o)
}

// isView reports whether v is an ArrayBufferView (ArrayBuffer.isView).
func (w *Window) isView(v js.Value) bool {
	r, err := w.callHelper("isView", v)
	return err == nil && r.BoolValue()
}

func (w *Window) ser(v js.Value, st *serState, depth int) (*sval, error) {
	if depth > maxCloneDepth {
		return nil, RangeErr("Maximum call stack size exceeded")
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
		s := v.StringValue()
		if err := st.charge(len(s)); err != nil {
			return nil, err
		}
		return &sval{kind: svString, s: s}, nil
	case v.IsBigInt():
		s, _ := w.rt.ToString(v)
		if err := st.charge(len(s)); err != nil {
			return nil, err
		}
		return &sval{kind: svBigInt, s: s}, nil
	case v.IsSymbol():
		return nil, dataCloneErr("Symbol()")
	}
	o := v.Object()
	if o == nil {
		return &sval{kind: svUndefined}, nil
	}
	if s, ok := st.memo[o]; ok {
		return s, nil
	}
	if err := st.charge(0); err != nil {
		return nil, err
	}
	if _, ok := o.ArrayBufferBytes(); ok {
		b, ok := w.bufferSource(v)
		if !ok {
			return nil, dataCloneErr("SharedArrayBuffer")
		}
		if err := st.charge(len(b)); err != nil {
			return nil, err
		}
		s := &sval{kind: svBuffer, bytes: bytes.Clone(b), length: -1}
		if mx, err := w.cloneCall("bufInfo", v); err == nil && mx.IsNumber() {
			s.length = int(mx.Float()) // maxByteLength of a resizable buffer
		}
		st.memo[o] = s
		return s, nil
	}
	if h := o.Host(); h != nil {
		if de, ok := h.(*dom.DOMException); ok { // serializable platform object
			s := &sval{kind: svDOMException, s: de.Name, s2: de.Message}
			st.memo[o] = s
			return s, nil
		}
		if _, ok := h.(*messagePort); ok && w.isClass(o, "MessagePort") {
			// a port not in the transfer list
			return nil, DOMErr("DataCloneError", "A MessagePort could not be cloned because it was not transferred.")
		}
		for _, c := range w.cloneables {
			if hv, ok := c.serialize(o); ok {
				s := &sval{kind: svHost, host: hv}
				st.memo[o] = s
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
	if io == nil {
		return nil, dataCloneErr("#<Object>")
	}
	at := func(i int) js.Value { x, _ := io.Index(w.rt, i); return x }
	kind := at(0).StringValue()
	s := &sval{}
	st.memo[o] = s
	switch kind {
	case "function":
		return nil, dataCloneErr("function")
	case "date":
		s.kind, s.f = svDate, at(1).Float()
	case "regexp":
		s.kind, s.s, s.s2 = svRegExp, at(1).StringValue(), at(2).StringValue()
		if err := st.charge(len(s.s)); err != nil {
			return nil, err
		}
	case "boxed":
		s.kind = svBoxed
		inner, err := w.ser(at(1), st, depth+1)
		if err != nil {
			return nil, err
		}
		s.vals = []*sval{inner}
	case "error":
		s.kind, s.s, s.s2, s.s3 = svError, at(1).StringValue(), at(2).StringValue(), at(3).StringValue()
		if err := st.charge(len(s.s2) + len(s.s3)); err != nil {
			return nil, err
		}
		if io.Len() > 4 { // own data property "cause"
			c, err := w.ser(at(4), st, depth+1)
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
		buf, err := w.ser(at(2), st, depth+1)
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
		if arr == nil {
			break
		}
		n := arr.Len()
		for i := 0; i < n; i++ {
			e, _ := arr.Index(w.rt, i)
			if kind == "map" {
				eo := e.Object()
				if eo == nil {
					continue
				}
				k, _ := eo.Index(w.rt, 0)
				val, _ := eo.Index(w.rt, 1)
				ks, err := w.ser(k, st, depth+1)
				if err != nil {
					return nil, err
				}
				vs, err := w.ser(val, st, depth+1)
				if err != nil {
					return nil, err
				}
				s.vals = append(s.vals, ks, vs)
			} else {
				es, err := w.ser(e, st, depth+1)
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
		if ko == nil {
			break
		}
		n := ko.Len()
		for i := 0; i < n; i++ {
			k, _ := ko.Index(w.rt, i)
			ks := k.StringValue()
			if err := st.charge(len(ks)); err != nil {
				return nil, err
			}
			pv, err := o.Get(w.rt, ks)
			if err != nil {
				return nil, err
			}
			ps, err := w.ser(pv, st, depth+1)
			if err != nil {
				return nil, err
			}
			s.keys = append(s.keys, ks)
			s.vals = append(s.vals, ps)
		}
	}
	return s, nil
}

// errDeserialize is a deserialization failure (a platform object this
// realm cannot recreate): postMessage fires messageerror for it.
var errDeserialize = errors.New("DataCloneError: the value cannot be deserialized in this realm")

// deserialize implements StructuredDeserialize into this window's realm.
func (w *Window) deserialize(s *sval) js.Value {
	if s == nil {
		return js.Undefined
	}
	v, _ := w.deser(s, &deserState{memo: map[*sval]js.Value{}}, 0)
	return v
}

// deserializeMessage implements StructuredDeserializeWithTransfer: the
// transferred ports become MessagePorts of this realm (in transfer
// order, the MessageEvent's ports). A failure (err != nil) closes the
// ports: the receiver fires messageerror.
func (w *Window) deserializeMessage(m *message) (js.Value, []js.Value, error) {
	ds := &deserState{memo: map[*sval]js.Value{}}
	for _, pc := range m.ports {
		ds.ports = append(ds.ports, w.adoptPort(pc))
	}
	m.ports = nil
	v, err := w.deser(m.data, ds, 0)
	if err == nil && ds.err != nil {
		err = ds.err
	}
	if err != nil {
		for _, p := range ds.ports {
			if mp, ok := p.Object().Host().(*messagePort); ok && mp.core != nil {
				mp.core.close()
			}
		}
		return js.Undefined, nil, err
	}
	return v, ds.ports, nil
}

type deserState struct {
	memo  map[*sval]js.Value
	ports []js.Value
	err   error // first failure of a nested value
}

func (w *Window) deser(s *sval, ds *deserState, depth int) (js.Value, error) {
	if s == nil {
		return js.Undefined, nil
	}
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
	if v, ok := ds.memo[s]; ok {
		return v, nil
	}
	if depth > maxCloneDepth {
		return js.Undefined, nil
	}
	sub := func(x *sval) js.Value {
		v, err := w.deser(x, ds, depth+1)
		if err != nil && ds.err == nil {
			ds.err = err
		}
		return v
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
			cause = sub(s.vals[0])
		}
		v, err = w.cloneCall("makeError", js.String(s.s), js.String(s.s2), js.String(s.s3), hasCause, cause)
	case svBoxed:
		if len(s.vals) == 1 {
			v, err = w.cloneCall("makeBoxed", sub(s.vals[0]))
		}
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
		buf, err = w.deser(s.buf, ds, depth+1)
		if err == nil {
			v, err = w.cloneCall("makeView", js.String(s.s), buf, js.Number(float64(s.off)), js.Number(float64(s.length)))
		}
	case svDOMException:
		v = w.newDOMException(s.s, s.s2)
	case svPort:
		if s.length < 0 || s.length >= len(ds.ports) {
			return js.Null, errDeserialize
		}
		v = ds.ports[s.length]
	case svHost:
		v = js.Null
		ok := false
		for _, c := range w.cloneables {
			if x := c.deserialize(s.host); !x.IsNullish() {
				v, ok = x, true
				break
			}
		}
		if !ok {
			err = errDeserialize
		}
	case svMap:
		v, err = w.cloneCall("makeMap")
		if err != nil {
			break
		}
		ds.memo[s] = v
		for i := 0; i+1 < len(s.vals); i += 2 {
			k := sub(s.vals[i])
			val := sub(s.vals[i+1])
			w.cloneCall("mapSet", v, k, val)
		}
		return v, nil
	case svSet:
		v, err = w.cloneCall("makeSet")
		if err != nil {
			break
		}
		ds.memo[s] = v
		for _, e := range s.vals {
			w.cloneCall("setAdd", v, sub(e))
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
		ds.memo[s] = v
		for i, k := range s.keys {
			if i < len(s.vals) {
				o.DefineDataProperty(k, sub(s.vals[i]), true, true, true)
			}
		}
		return v, nil
	}
	if err != nil {
		return js.Undefined, err
	}
	ds.memo[s] = v
	return v, nil
}

// installStructuredClone defines structuredClone(value, {transfer}) on a
// global scope class (Window, WorkerGlobalScope).
func (w *Window) installStructuredClone(cl *Class, iface string) {
	cl.Method("structuredClone", 1, func(c *Call) js.Value {
		c.Need(1)
		var transfer []*js.Object
		if opt := c.Arg(1); !opt.IsNullish() {
			o := opt.Object()
			if o == nil {
				c.TypeError("Failed to execute 'structuredClone' on '%s': The provided value is not of type 'StructuredSerializeOptions'.", iface)
			}
			transfer = c.transferList(c.Get(o, "transfer"))
		}
		m, err := w.serializeMessage(c.Arg(0), transfer)
		c.Check(err)
		v, _, err := w.deserializeMessage(m)
		c.Check(err)
		return v
	})
}
