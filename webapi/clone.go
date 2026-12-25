package webapi

import (
	"bytes"
	"fmt"
	"image"
	"strings"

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
	maxCloneBytes = 512 << 20
)

var maxCloneNodes = 1 << 22 // a variable for tests

// cloneHelperSrc is evaluated in every realm before page script runs
// (newWindowCore), so it captures pristine intrinsics. The Go side picks
// the helper from the object's brand (js.Object.Brand: its internal
// slots), so nothing here probes types by throwing, and nothing trusts
// properties page script can redefine (Symbol.toStringTag, own
// "length"/"buffer" properties of views); lookup tables have no
// prototype.
const cloneHelperSrc = `(function(){
"use strict";
const O = Object, fcall = Function.prototype.call;
const uc = (f) => fcall.bind(f); // uncurryThis: uc(f)(thisArg, ...args)
const gopd = O.getOwnPropertyDescriptor, defProp = O.defineProperty, create = O.create;
const hasOwn = uc(O.prototype.hasOwnProperty);
const StringC = String, TypeErrorC = TypeError;
const DateC = Date, RegExpC = RegExp, MapC = Map, SetC = Set, ArrayC = Array, ArrayBufferC = ArrayBuffer, U8 = Uint8Array, ErrorC = Error;
const dateTime = uc(Date.prototype.getTime);
const mapForEach = uc(Map.prototype.forEach), setForEach = uc(Set.prototype.forEach);
const mapSet = uc(Map.prototype.set), setAdd = uc(Set.prototype.add);
const getter = (proto, name) => { const d = gopd(proto, name); return d && d.get ? uc(d.get) : null; };
const dataDesc = (v) => { const d = create(null); d.value = v; d.writable = true; d.configurable = true; return d; };
const reSrc = getter(RegExp.prototype, "source");
const reFlagGetters = [["hasIndices", "d"], ["global", "g"], ["ignoreCase", "i"], ["multiline", "m"], ["dotAll", "s"],
  ["unicode", "u"], ["unicodeSets", "v"], ["sticky", "y"]].map(([n, c]) => [getter(RegExp.prototype, n), c]).filter((x) => x[0]);
const TA = O.getPrototypeOf(Uint8Array).prototype;
const taName = getter(TA, Symbol.toStringTag), taBuf = getter(TA, "buffer"), taOff = getter(TA, "byteOffset"), taLen = getter(TA, "length");
const taSet = uc(TA.set);
const dvBuf = getter(DataView.prototype, "buffer"), dvOff = getter(DataView.prototype, "byteOffset"), dvLen = getter(DataView.prototype, "byteLength");
const abLen = getter(ArrayBuffer.prototype, "byteLength");
const abResizable = getter(ArrayBuffer.prototype, "resizable"), abMax = getter(ArrayBuffer.prototype, "maxByteLength");
const ctors = create(null);
for (const [n, c] of O.entries({Int8Array, Uint8Array, Uint8ClampedArray, Int16Array, Uint16Array, Int32Array, Uint32Array,
  Float32Array, Float64Array, BigInt64Array, BigUint64Array, DataView})) ctors[n] = c;
if (typeof Float16Array !== "undefined") ctors.Float16Array = Float16Array;
const errs = create(null);
for (const [n, c] of O.entries({Error, EvalError, RangeError, ReferenceError, SyntaxError, TypeError, URIError})) errs[n] = c;
const valueOfs = create(null);
valueOfs.Boolean = uc(Boolean.prototype.valueOf); valueOfs.Number = uc(Number.prototype.valueOf);
valueOfs.String = uc(String.prototype.valueOf); valueOfs.BigInt = uc(BigInt.prototype.valueOf);
return {
  date: (v) => dateTime(v),
  regexp: (v) => { let f = ""; for (const [g, c] of reFlagGetters) if (g(v)) f += c; return [reSrc(v), f]; },
  map: (v) => { const r = new ArrayC(); let i = 0; mapForEach(v, (val, k) => { defProp(r, i++, dataDesc([k, val])); }); return r; },
  set: (v) => { const r = new ArrayC(); let i = 0; setForEach(v, (val) => { defProp(r, i++, dataDesc(val)); }); return r; },
  boxed: (v, kind) => valueOfs[kind](v),
  view: (v) => {
    const name = taName ? taName(v) : undefined;
    if (name !== undefined) return [name, taBuf(v), taOff(v), taLen(v)];
    return ["DataView", dvBuf(v), dvOff(v), dvLen(v)];
  },
  error: (v) => {
    let name = v.name;
    if (typeof name !== "string" || !hasOwn(errs, name)) name = "Error";
    const md = gopd(v, "message");
    const msg = md && hasOwn(md, "value") ? StringC(md.value) : "";
    const d = gopd(v, "cause");
    const st = v.stack;
    const r = [name, msg, typeof st === "string" ? st : ""];
    if (d && hasOwn(d, "value")) defProp(r, 3, dataDesc(d.value));
    return r;
  },
  makeDate: (t) => new DateC(t),
  makeRegExp: (s, f) => new RegExpC(s, f),
  makeMap: () => new MapC(), mapSet: (m, k, v) => { mapSet(m, k, v); },
  makeSet: () => new SetC(), setAdd: (s, v) => { setAdd(s, v); },
  makeError: (n, m, st, hc, c) => { const e = new (hasOwn(errs, n) ? errs[n] : ErrorC)(m); if (st) defProp(e, "stack", dataDesc(st)); if (hc) defProp(e, "cause", dataDesc(c)); return e; },
  setCause: (e, c) => { defProp(e, "cause", dataDesc(c)); },
  bufInfo: (b) => abResizable && abResizable(b) ? abMax(b) : -1,
  makeResizable: (src, max) => { const b = new ArrayBufferC(abLen(src), {maxByteLength: max}); taSet(new U8(b), new U8(src)); return b; },
  makeView: (n, b, o, l) => { if (!hasOwn(ctors, n)) throw new TypeErrorC("bad view"); return new ctors[n](b, o, l); },
  makeBoxed: (v) => O(v),
  makeArray: (n) => new ArrayC(n),
};
})()`

// cloneHelpers returns the clone helpers of this realm. They are created
// by newWindowCore; the lazy path is a fallback that reports a failure
// as an error rather than panicking.
func (w *Window) cloneHelpers() (*js.Object, error) {
	if w.cloneH == nil {
		v, err := w.rt.RunScript("webapi:clone", cloneHelperSrc)
		if err != nil || v.Object() == nil {
			return nil, fmt.Errorf("webapi: clone helper: %v", err)
		}
		w.cloneH = v.Object()
	}
	return w.cloneH, nil
}

func (w *Window) cloneCall(name string, args ...js.Value) (js.Value, error) {
	h, err := w.cloneHelpers()
	if err != nil {
		return js.Undefined, err
	}
	f, err := h.Get(w.rt, name)
	if err != nil {
		return js.Undefined, err
	}
	return w.rt.Call(f, js.Undefined, args...)
}

func dataCloneErr(what string) error {
	return DOMErr("DataCloneError", what+" could not be cloned.")
}

// uncloneable is the DataCloneError for a value no clone exists of, named
// as V8 names it: a function by its source text, a symbol as
// "Symbol(description)", a platform object as "Interface object", any
// other object as "#<Class>".
func (w *Window) uncloneable(v js.Value) error {
	o := v.Object()
	switch {
	case v.IsSymbol():
		if s, err := w.callHelper("symbolString", v); err == nil && s.IsString() {
			return dataCloneErr(s.StringValue())
		}
		return dataCloneErr("Symbol()")
	case o == nil:
		return dataCloneErr("Value")
	case o.IsFunction():
		if s, err := w.callHelper("fnSource", v); err == nil && s.IsString() {
			return dataCloneErr(s.StringValue())
		}
		return dataCloneErr("function")
	case o.Brand() == js.BrandProxy:
		return dataCloneErr("#<Object>")
	}
	name := "Object"
	if cn, err := w.callHelper("tag", v); err == nil && cn.IsString() {
		name = strings.TrimSuffix(strings.TrimPrefix(cn.StringValue(), "[object "), "]")
	}
	if h := o.Host(); h != nil {
		if _, isWin := h.(*Window); !isWin {
			return dataCloneErr(name + " object")
		}
		name = "Window"
	}
	return dataCloneErr("#<" + name + ">")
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
	slab  []sval      // svals are allocated in blocks (cloning many small objects)
	slabN int         // size of the last block
	// forStorage: StructuredSerializeForStorage (history state): values
	// that cannot be stored (cloneNotForStorage) throw a DataCloneError
	forStorage bool
}

// newSval returns a zero sval of the serialization.
func (st *serState) newSval(kind byte) *sval {
	if len(st.slab) == 0 {
		// blocks grow from 2 to 128 svals: most messages are a single
		// primitive (schedulers post one per task), and a whole message's
		// block stays alive while it is queued
		st.slabN = min(max(2*st.slabN, 2), 128)
		st.slab = make([]sval, st.slabN)
	}
	s := &st.slab[0]
	st.slab = st.slab[1:]
	s.kind = kind
	return s
}

// Shared leaf values: deserialization never mutates primitives.
var (
	svalUndefined = &sval{kind: svUndefined}
	svalNull      = &sval{kind: svNull}
	svalTrue      = &sval{kind: svBool, b: true}
	svalFalse     = &sval{kind: svBool}
)

// charge counts one serialized value of n payload bytes.
func (st *serState) charge(n int) error {
	st.nodes++
	return st.addBytes(n + 32)
}

// addBytes counts n more bytes copied for the current value.
func (st *serState) addBytes(n int) error {
	st.bytes += int64(n)
	if st.nodes > maxCloneNodes || st.bytes > maxCloneBytes {
		return DOMErr("DataCloneError", "Data cannot be cloned, out of memory.")
	}
	return nil
}

// cloneSized is implemented by serialized platform object values
// (RegisterCloneable) that hold big buffers: their size counts towards
// the serialization bounds and the budget of a queued message.
type cloneSized interface{ cloneBytes() int }

// serialize implements StructuredSerialize.
func (w *Window) serialize(v js.Value) (*sval, error) {
	return w.ser(v, &serState{memo: map[*js.Object]*sval{}}, 0)
}

// serializeForStorage implements StructuredSerializeForStorage.
func (w *Window) serializeForStorage(v js.Value) (*sval, error) {
	return w.ser(v, &serState{memo: map[*js.Object]*sval{}, forStorage: true}, 0)
}

// cloneNotForStorage is implemented by serialized platform object values
// (RegisterCloneable) that only serialize for messages, not for storage
// (WebAssembly.Module).
type cloneNotForStorage interface{ notForStorage() }

// cloneRefused is returned by a RegisterCloneable serializer for an object
// of its type that may not be serialized here: the serialization throws
// cloneErr() (a shared WebAssembly.Memory outside cross-origin isolation).
type cloneRefused interface{ cloneErr() error }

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
	data   *sval
	ports  []*portCore // in transfer-list order: MessageEvent.ports
	bytes  int64       // approximate Go memory held by data
	charge *netCharge  // network budget charge while queued on a port (messaging.go)
	// deliver, when set, replaces the message event: it runs in the
	// receiving realm with the deserialized data (RTCRtpScriptTransform's
	// rtctransform, rtc_transform.go).
	deliver func(w *Window, data js.Value)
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
// succeeds; their bytes move into the message without a copy),
// MessagePorts (detached from this realm; messages queued for them wait
// until the message is deserialized), ImageBitmaps (cloned, then
// closed) and OffscreenCanvases (detached; offscreen_xfer.go). On error
// nothing is transferred.
func (w *Window) serializeMessage(v js.Value, transfer []*js.Object) (*message, error) {
	st := &serState{memo: map[*js.Object]*sval{}}
	var portObjs []*messagePort
	var portIdx []int
	var bitmaps []*imageBitmapHost
	var bitmapIdx []int
	bmSeen := map[*imageBitmapHost]bool{}
	var wcTransfers []wcTransfer
	wcSeen := map[*js.Object]bool{}
	var offs []offTransfer // OffscreenCanvases (offscreen_xfer.go)
	for i, t := range transfer {
		var isOff bool
		var err error
		if offs, isOff, err = w.offscreenTransfer(t, i, st, offs); isOff {
			if err != nil {
				return nil, err
			}
			continue
		}
		if bh, ok := t.Host().(*imageBitmapHost); ok && w.isClass(t, "ImageBitmap") {
			if bmSeen[bh] {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("ImageBitmap at index %d is a duplicate of an earlier ImageBitmap.", i))
			}
			if bh.closed {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("ImageBitmap at index %d is detached.", i))
			}
			bmSeen[bh] = true
			bitmaps = append(bitmaps, bh) // cloned, then closed (transfer)
			bitmapIdx = append(bitmapIdx, i)
			continue
		}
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
			portIdx = append(portIdx, i)
			continue
		}
		if closeFn, ok, err := w.wcTransferable(t); ok { // VideoFrame, AudioData (webcodecs_frame.go)
			if err != nil {
				return nil, err
			}
			if wcSeen[t] {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("Value at index %d is a duplicate of an earlier transferable.", i))
			}
			wcSeen[t] = true
			wcTransfers = append(wcTransfers, wcTransfer{t, closeFn, i})
			continue
		}
		if _, ok := t.ArrayBufferBytes(); ok {
			if t.IsHostArrayBuffer() { // a WebAssembly.Memory buffer: DetachArrayBuffer throws
				return nil, TypeErr("ArrayBuffer at index %d is not detachable and could not be transferred.", i)
			}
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
	// Serialization ran page script (getters, proxies), which may have
	// transferred, detached or closed a transferable meanwhile: such a
	// transfer fails as a whole, before anything is detached.
	for k, mp := range portObjs {
		if mp.core == nil {
			return nil, DOMErr("DataCloneError", fmt.Sprintf("Port at index %d is already neutered.", portIdx[k]))
		}
	}
	for k, bh := range bitmaps {
		if bh.closed {
			return nil, DOMErr("DataCloneError", fmt.Sprintf("ImageBitmap at index %d is detached.", bitmapIdx[k]))
		}
	}
	for i, t := range transfer {
		if sv := st.memo[t]; sv != nil && sv.kind == svBuffer && sv.b {
			b, ok := t.ArrayBufferBytes()
			if !ok {
				return nil, DOMErr("DataCloneError", fmt.Sprintf("ArrayBuffer at index %d is already detached.", i))
			}
			// Account for transferred buffer bytes in the message budget so
			// queued messages cannot bypass netBudget via transfer lists.
			if err := st.addBytes(len(b)); err != nil {
				return nil, err
			}
		}
	}
	for _, x := range wcTransfers {
		if _, _, err := w.wcTransferable(x.o); err != nil {
			return nil, DOMErr("DataCloneError", fmt.Sprintf("Value at index %d was closed during serialization.", x.idx))
		}
	}
	for _, x := range offs {
		if err := offscreenTransferable(x.s, x.idx); err != nil {
			return nil, err
		}
	}
	m := &message{data: s, bytes: st.bytes}
	for _, x := range offs {
		w.detachOffscreen(x)
	}
	for _, x := range wcTransfers {
		x.close()
	}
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
		if pc := mp.detach(); pc != nil {
			m.ports = append(m.ports, pc)
		}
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
	// every value counts towards the bounds, primitives and repeated
	// references included (Map/Set entries, array elements)
	if err := st.charge(0); err != nil {
		return nil, err
	}
	switch {
	case v.IsUndefined():
		return svalUndefined, nil
	case v.IsNull():
		return svalNull, nil
	case v.IsBool():
		if v.BoolValue() {
			return svalTrue, nil
		}
		return svalFalse, nil
	case v.IsNumber():
		s := st.newSval(svNumber)
		s.f = v.Float()
		return s, nil
	case v.IsString():
		s := v.StringValue()
		if err := st.addBytes(len(s)); err != nil {
			return nil, err
		}
		sv := st.newSval(svString)
		sv.s = s
		return sv, nil
	case v.IsBigInt():
		s, _ := w.rt.ToString(v)
		if err := st.addBytes(len(s)); err != nil {
			return nil, err
		}
		return &sval{kind: svBigInt, s: s}, nil
	case v.IsSymbol():
		return nil, w.uncloneable(v)
	}
	o := v.Object()
	if o == nil {
		return &sval{kind: svUndefined}, nil
	}
	if s, ok := st.memo[o]; ok {
		return s, nil
	}
	if sb := o.SharedBuffer(); sb != nil { // isolation.go
		sc, err := w.serializeSAB(o, sb, st.forStorage)
		if err != nil {
			return nil, err
		}
		if err := st.charge(0); err != nil {
			return nil, err
		}
		s := &sval{kind: svHost, host: sc}
		st.memo[o] = s
		return s, nil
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
		if de, ok := domExceptionOf(h); ok { // serializable platform object
			s := &sval{kind: svDOMException, s: de.Name, s2: de.Message}
			if q, ok := h.(*quotaExceededError); ok {
				cp := *q
				s.host = &cp
			}
			st.memo[o] = s
			return s, nil
		}
		if _, ok := h.(*messagePort); ok && w.isClass(o, "MessagePort") {
			// a port not in the transfer list
			return nil, DOMErr("DataCloneError", "A MessagePort could not be cloned because it was not transferred.")
		}
		for _, c := range w.cloneables {
			if hv, ok := c.serialize(o); ok {
				if _, ok := hv.(cloneNotForStorage); ok && st.forStorage {
					return nil, dataCloneErr("Value")
				}
				if ce, ok := hv.(cloneRefused); ok {
					return nil, ce.cloneErr()
				}
				if sz, ok := hv.(cloneSized); ok {
					if err := st.addBytes(sz.cloneBytes()); err != nil {
						return nil, err
					}
				}
				s := &sval{kind: svHost, host: hv}
				st.memo[o] = s
				return s, nil
			}
		}
		if _, isWin := h.(*Window); !isWin {
			return nil, w.uncloneable(v)
		}
		return nil, w.uncloneable(v)
	}
	// the kind of object comes from its internal slots (no script runs,
	// nothing thrown: this is the hot path of every clone)
	var kind string
	switch b := o.Brand(); {
	case o.IsFunction():
		return nil, w.uncloneable(v)
	case b == js.BrandOrdinary:
		kind = "object"
	case b == js.BrandArray:
		kind = "array"
	case b == js.BrandDate:
		kind = "date"
	case b == js.BrandRegExp:
		kind = "regexp"
	case b == js.BrandMap:
		kind = "map"
	case b == js.BrandSet:
		kind = "set"
	case b == js.BrandError:
		kind = "error"
	case b == js.BrandTypedArray, b == js.BrandDataView:
		kind = "view"
	case b == js.BrandBoolean, b == js.BrandNumber, b == js.BrandString, b == js.BrandBigInt:
		kind = "boxed"
	case b == js.BrandArrayBuffer:
		// not readable above: detached
		return nil, dataCloneErr("An ArrayBuffer is detached and")
	case b == js.BrandProxy:
		// a Proxy has no serializable internal slots; its traps never run
		return nil, dataCloneErr("#<Object>")
	default: // Symbol wrappers, WeakMap/WeakSet/WeakRef, Promise, generators...
		return nil, w.uncloneable(v)
	}
	s := st.newSval(0)
	st.memo[o] = s
	call := func(name string, args ...js.Value) (*js.Object, error) {
		r, err := w.cloneCall(name, args...)
		if err != nil {
			return nil, err
		}
		ro := r.Object()
		if ro == nil {
			return nil, dataCloneErr("#<Object>")
		}
		return ro, nil
	}
	at := func(a *js.Object, i int) js.Value { x, _ := a.Index(w.rt, i); return x }
	switch kind {
	case "date":
		t, err := w.cloneCall("date", v)
		if err != nil {
			return nil, err
		}
		s.kind, s.f = svDate, t.Float()
	case "regexp":
		io, err := call("regexp", v)
		if err != nil {
			return nil, err
		}
		s.kind, s.s, s.s2 = svRegExp, at(io, 0).StringValue(), at(io, 1).StringValue()
		if err := st.charge(len(s.s)); err != nil {
			return nil, err
		}
	case "boxed":
		bk := map[js.Brand]string{js.BrandBoolean: "Boolean", js.BrandNumber: "Number", js.BrandString: "String", js.BrandBigInt: "BigInt"}[o.Brand()]
		pv, err := w.cloneCall("boxed", v, js.String(bk))
		if err != nil {
			return nil, err
		}
		s.kind = svBoxed
		inner, err := w.ser(pv, st, depth+1)
		if err != nil {
			return nil, err
		}
		s.vals = []*sval{inner}
	case "error":
		io, err := call("error", v)
		if err != nil {
			return nil, err
		}
		s.kind, s.s, s.s2, s.s3 = svError, at(io, 0).StringValue(), at(io, 1).StringValue(), at(io, 2).StringValue()
		if err := st.charge(len(s.s2) + len(s.s3)); err != nil {
			return nil, err
		}
		if io.Len() > 3 { // own data property "cause"
			c, err := w.ser(at(io, 3), st, depth+1)
			if err != nil {
				return nil, err
			}
			s.vals = []*sval{c}
		}
	case "view":
		io, err := call("view", v)
		if err != nil {
			return nil, err
		}
		s.kind, s.s = svView, at(io, 0).StringValue()
		buf, err := w.ser(at(io, 1), st, depth+1)
		if err != nil {
			return nil, err
		}
		s.buf = buf
		s.off = int(at(io, 2).Float())
		s.length = int(at(io, 3).Float())
	case "map", "set":
		arr, err := call(kind, v)
		if err != nil {
			return nil, err
		}
		if kind == "map" {
			s.kind = svMap
		} else {
			s.kind = svSet
		}
		n := arr.Len()
		for i := 0; i < n; i++ {
			e := at(arr, i)
			if kind == "map" {
				eo := e.Object()
				if eo == nil {
					continue
				}
				ks, err := w.ser(at(eo, 0), st, depth+1)
				if err != nil {
					return nil, err
				}
				vs, err := w.ser(at(eo, 1), st, depth+1)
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
		if kind == "array" {
			s.kind = svArray
			s.length = o.Len()
		} else {
			s.kind = svObject
		}
		keys, err := o.EnumerableOwnKeys(w.rt) // own enumerable string keys (Object.keys)
		if err != nil {
			return nil, err
		}
		s.keys = make([]string, 0, len(keys))
		s.vals = make([]*sval, 0, len(keys))
		for _, k := range keys {
			ks := k.String()
			if err := st.charge(len(ks)); err != nil {
				return nil, err
			}
			pv, ok := o.OwnDataValue(k)
			if !ok { // a getter: [[Get]]
				if pv, err = o.GetKey(w.rt, k); err != nil {
					return nil, err
				}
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
var errDeserialize = DOMErr("DataCloneError", "The value cannot be deserialized in this realm.")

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
		v, err = w.cloneCall("makeError", js.String(s.s), js.String(s.s2), js.String(s.s3), js.Bool(false), js.Undefined)
		if err != nil {
			break
		}
		ds.memo[s] = v
		if len(s.vals) == 1 {
			if _, cerr := w.cloneCall("setCause", v, sub(s.vals[0])); cerr != nil {
				return js.Undefined, cerr
			}
		}
		return v, nil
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
		if q, ok := s.host.(*quotaExceededError); ok {
			w.setQuota(v, q)
		}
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
			old := c.enterMember("StructuredSerializeOptions", "transfer")
			transfer = c.transferList(c.Get(o, "transfer"))
			c.member = old
		}
		if len(transfer) == 0 {
			v, err := w.cloneDirect(c.Arg(0)) // clone_direct.go
			c.Check(err)
			return v
		}
		m, err := w.serializeMessage(c.Arg(0), transfer)
		c.Check(err)
		v, _, err := w.deserializeMessage(m)
		c.Check(err)
		return v
	})
}
