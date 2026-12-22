package webapi

// WHATWG Streams: shared infrastructure (per-window state, promise
// helpers, queue-with-sizes, queuing strategies, binary helpers) and the
// installer. The stream classes live in streams_readable.go,
// streams_byte.go, streams_writable.go, streams_transform.go,
// streams_pipe.go; TextEncoderStream/TextDecoderStream in streams_text.go,
// CompressionStream/DecompressionStream in compression.go and the Fetch
// / Blob integration in streams_fetch.go.
//
// The algorithms follow the Streams Standard (and its reference
// implementation) step by step: promise reactions are attached with the
// %Promise.prototype.then% captured at install time, so a page patching
// Promise.prototype.then cannot observe or break them, and "a promise
// resolved with x" is new Promise(r => r(x)) as in the reference
// implementation (this matters for the microtask order WPT checks).
//
// Hardening: every internal list (chunk queues, pending read/read-into
// requests, write requests, pull-into descriptors) is capped at
// streamMaxQueue entries; past that the stream is errored (or the
// request rejected) with a RangeError. Bytes are charged to the JS heap
// through the binary API (js/binary.go).

import (
	"math"

	"browser/js"
)

// streamMaxQueue caps the number of entries of any per-stream queue.
const streamMaxQueue = 1 << 18

// streamsRT is the per-window Streams state.
type streamsRT struct {
	w  *Window
	rt *js.Runtime

	thenFn      js.Value // %Promise.prototype.then%
	promiseCtor js.Value // %Promise%
	noop        js.Value // () => undefined, for marking promises handled
	bin         *js.Object

	rsCl, defReaderCl, byobReaderCl, defCtrlCl, byteCtrlCl, byobReqCl *Class
	wsCl, writerCl, wsCtrlCl                                          *Class
	tsCl, tsCtrlCl                                                    *Class
	iterCl                                                            *Class
	byteLenStrategySize, countStrategySize                            js.Value
}

// streams returns the window's Streams state (nil before installStreams).
func (w *Window) streams() *streamsRT {
	cl := w.classes["%Streams%"]
	if cl == nil {
		return nil
	}
	st, _ := cl.Ctor().Host().(*streamsRT)
	return st
}

const streamsHelperSrc = `(function(){
"use strict";
const TA = Object.getPrototypeOf(Int8Array);
const g = (C, k) => Object.getOwnPropertyDescriptor(C.prototype, k).get;
const apply = Function.prototype.apply;
const call = (f, t) => apply.call(f, t, []);
const taTag = Object.getOwnPropertyDescriptor(TA.prototype, Symbol.toStringTag).get;
const taBuf = g(TA, "buffer"), taOff = g(TA, "byteOffset"), taLen = g(TA, "byteLength"), taLength = g(TA, "length");
const dvBuf = g(DataView, "buffer"), dvOff = g(DataView, "byteOffset"), dvLen = g(DataView, "byteLength");
const abLen = g(ArrayBuffer, "byteLength"), abDet = g(ArrayBuffer, "detached");
const isView = ArrayBuffer.isView, AB = ArrayBuffer;
const F16 = typeof Float16Array === "function" ? Float16Array : Uint16Array;
const ctors = [Int8Array, Uint8Array, Uint8ClampedArray, Int16Array, Uint16Array, Int32Array, Uint32Array, F16, Float32Array, Float64Array, BigInt64Array, BigUint64Array, DataView];
const names = {}; for (let i = 0; i < 12; i++) names[ctors[i].name] = i;
const AIP = Object.getPrototypeOf(Object.getPrototypeOf(async function*(){}.prototype));
const SI = Symbol.iterator, SAI = Symbol.asyncIterator;
return {
  // [kind, buffer, byteOffset, byteLength, length]; kind -1: not a view, 12: DataView
  viewInfo: (v) => {
    if (!isView(v)) return [-1];
    const tag = call(taTag, v);
    if (tag !== undefined) return [names[tag], call(taBuf, v), call(taOff, v), call(taLen, v), call(taLength, v)];
    const b = call(dvBuf, v);
    let o = 0, l = 0;
    try { o = call(dvOff, v); l = call(dvLen, v); } catch (_) {}
    return [12, b, o, l, l];
  },
  makeView: (k, b, o, l) => new ctors[k](b, o, l),
  newAB: (n) => new AB(n),
  abLen: (b) => call(abLen, b),
  isDetached: (b) => call(abDet, b),
  isAB: (b) => { try { call(abLen, b); return true; } catch (_) { return false; } },
  asyncIterProto: () => AIP,
  syms: () => [SI, SAI],
};
})()`

func (w *Window) installStreams() {
	st := &streamsRT{w: w, rt: w.rt}
	holder := w.HiddenClass("%Streams%", "")
	holder.Ctor().SetHost(st)

	v, err := w.rt.RunScript("webapi:streams", streamsHelperSrc)
	if err != nil {
		panic("webapi: streams helper script failed: " + err.Error())
	}
	st.bin = v.Object()
	pv, _ := w.global.Get(w.rt, "Promise")
	st.promiseCtor = pv
	if po := pv.Object(); po != nil {
		if proto, _ := po.Get(w.rt, "prototype"); proto.IsObject() {
			st.thenFn, _ = proto.Object().Get(w.rt, "then")
		}
	}
	st.noop = w.Func("", 1, func(c *Call) js.Value { return js.Undefined }).Value()

	st.installStrategies()
	st.installReadable()
	st.installByte()
	st.installWritable()
	st.installTransform()
	st.installTextStreams()
	st.installCompression()
	st.installFetchStreams()
}

// ---------------------------------------------------------------------------
// Errors and calls

// thrown converts an error returned by a JS call or a Go binding helper
// into the JS value it throws. Uncatchable errors (interrupts) unwind
// with a panic to the nearest binding boundary.
func (st *streamsRT) thrown(err error) js.Value {
	switch e := err.(type) {
	case *js.Exception:
		return e.Value
	case *js.InterruptedError:
		panic(throwSignal{err})
	}
	if js.IsInterrupted(err) {
		panic(throwSignal{err})
	}
	return st.w.ErrorValue(err)
}

// must panics (unwinding to the binding boundary) on a non-nil error.
func (st *streamsRT) must(err error) {
	if err != nil {
		panic(throwSignal{err})
	}
}

func (st *streamsRT) typeError(format string, args ...any) js.Value {
	return st.w.ErrorValue(TypeErr(format, args...))
}

func (st *streamsRT) rangeError(format string, args ...any) js.Value {
	return st.w.ErrorValue(RangeErr(format, args...))
}

// throwV returns an error that throws v.
func (st *streamsRT) throwV(v js.Value) error { return st.rt.Throw(v) }

// get reads o[key] (a dictionary member).
func (st *streamsRT) get(o *js.Object, key string) (js.Value, error) {
	if o == nil {
		return js.Undefined, nil
	}
	return o.Get(st.rt, key)
}

// callbackMember reads a callback-typed dictionary member: undefined if
// absent, a TypeError if present but not callable.
func (st *streamsRT) callbackMember(o *js.Object, key, dict string) (js.Value, error) {
	v, err := st.get(o, key)
	if err != nil || v.IsUndefined() {
		return js.Undefined, err
	}
	if !v.IsCallable() {
		return js.Undefined, TypeErr("Failed to read the '%s' property from '%s': The provided value is not a function.", key, dict)
	}
	return v, nil
}

// dictObject checks a dictionary argument: nil for undefined/null, a
// TypeError for other non-objects.
func (st *streamsRT) dictObject(v js.Value, dict string) (*js.Object, error) {
	if v.IsNullish() {
		return nil, nil
	}
	o := v.Object()
	if o == nil {
		return nil, TypeErr("The provided value is not of type '%s'.", dict)
	}
	return o, nil
}

// enforceRangeULL converts v to a WebIDL [EnforceRange] unsigned long long.
func (st *streamsRT) enforceRangeULL(v js.Value) (float64, error) {
	f, err := st.rt.ToNumber(v)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, TypeErr("Value is not of type 'unsigned long long'.")
	}
	f = math.Trunc(f)
	if f < 0 || f > 9007199254740991 {
		return 0, TypeErr("Value is outside the 'unsigned long long' value range.")
	}
	return f, nil
}

// ---------------------------------------------------------------------------
// Promises

// deferred is a promise with its resolving functions.
type deferred struct {
	p        *js.Object
	res, rej func(js.Value)
}

func (d *deferred) resolve(v js.Value) { d.res(v) }
func (d *deferred) reject(v js.Value)  { d.rej(v) }

func (st *streamsRT) newDeferred() *deferred {
	p, res, rej := st.rt.NewPromise()
	return &deferred{p: p, res: res, rej: rej}
}

func (st *streamsRT) pending(d *deferred) bool {
	s, _ := st.rt.PromiseState(d.p)
	return s == "pending"
}

// resolved returns "a promise resolved with v" (new Promise(r => r(v))).
func (st *streamsRT) resolved(v js.Value) *js.Object {
	p, res, _ := st.rt.NewPromise()
	res(v)
	return p
}

// rejected returns a promise rejected with v.
func (st *streamsRT) rejected(v js.Value) *js.Object {
	p, _, rej := st.rt.NewPromise()
	rej(v)
	return p
}

func (st *streamsRT) resolvedDeferred(v js.Value) *deferred {
	d := st.newDeferred()
	d.resolve(v)
	return d
}

func (st *streamsRT) rejectedDeferred(v js.Value) *deferred {
	d := st.newDeferred()
	d.reject(v)
	return d
}

// reaction is a promise reaction body: it returns the derived promise's
// value, or an error that rejects it.
type reaction func(v js.Value) (js.Value, error)

func (st *streamsRT) reactionFn(f reaction) js.Value {
	if f == nil {
		return js.Undefined
	}
	return st.w.Func("", 1, func(c *Call) js.Value {
		v, err := f(c.Arg(0))
		c.Check(err)
		return v
	}).Value()
}

// then is PerformPromiseThen(p, onF, onR) with the original
// Promise.prototype.then; it returns the derived promise.
func (st *streamsRT) then(p *js.Object, onF, onR reaction) *js.Object {
	v, err := st.rt.Call(st.thenFn, p.Value(), st.reactionFn(onF), st.reactionFn(onR))
	st.must(err)
	if o := v.Object(); o != nil {
		return o
	}
	return st.resolved(js.Undefined)
}

// upon attaches fulfillment/rejection steps that return nothing.
func (st *streamsRT) upon(p *js.Object, onF func(v js.Value), onR func(r js.Value)) {
	var f, r reaction
	if onF != nil {
		f = func(v js.Value) (js.Value, error) { onF(v); return js.Undefined, nil }
	}
	if onR != nil {
		r = func(v js.Value) (js.Value, error) { onR(v); return js.Undefined, nil }
	} else {
		// uponFulfillment: the derived promise must not report the
		// rejection as unhandled
		r = func(js.Value) (js.Value, error) { return js.Undefined, nil }
	}
	st.then(p, f, r)
}

// markHandled sets [[PromiseIsHandled]] (via a no-op rejection handler).
func (st *streamsRT) markHandled(p *js.Object) {
	if p == nil {
		return
	}
	_, err := st.rt.Call(st.thenFn, p.Value(), js.Undefined, st.noop)
	st.must(err)
}

// promiseCall invokes fn with this and args; a throw becomes a rejected
// promise and the return value is converted to a Promise (WebIDL
// promise-returning callback: PromiseResolve(%Promise%, v), so a native
// promise is used as is, as Chromium does).
func (st *streamsRT) promiseCall(fn, this js.Value, args ...js.Value) *js.Object {
	v, err := st.rt.Call(fn, this, args...)
	if err != nil {
		return st.rejected(st.thrown(err))
	}
	return st.promiseResolve(v)
}

// promiseResolve implements PromiseResolve(%Promise%, v).
func (st *streamsRT) promiseResolve(v js.Value) *js.Object {
	if o := v.Object(); o != nil {
		if s, _ := st.rt.PromiseState(o); s != "" {
			c, err := o.Get(st.rt, "constructor")
			if err != nil {
				return st.rejected(st.thrown(err))
			}
			if co := c.Object(); co != nil && co == st.promiseCtor.Object() {
				return o
			}
		}
	}
	return st.resolved(v)
}

// iterResult creates {value, done}.
func (st *streamsRT) iterResult(v js.Value, done bool) js.Value {
	o := st.rt.NewObject()
	o.DefineDataProperty("value", v, true, true, true)
	o.DefineDataProperty("done", js.Bool(done), true, true, true)
	return o.Value()
}

// microtask queues f as a microtask.
func (st *streamsRT) microtask(f func()) {
	st.rt.EnqueueJob(func() {
		defer func() {
			if r := recover(); r != nil {
				if ts, ok := r.(throwSignal); ok && js.IsInterrupted(ts.err) {
					panic(ts.err)
				}
				if ie, ok := r.(*js.InterruptedError); ok {
					panic(ie)
				}
			}
		}()
		f()
	})
}

// ---------------------------------------------------------------------------
// Queue with sizes

type queueEntry struct {
	value js.Value
	size  float64
	// byte-stream entries
	buf              *js.Object
	byteOff, byteLen int
	closeMark        bool // the close sentinel of a WritableStream queue
}

type sizedQueue struct {
	q     []queueEntry
	total float64
}

func (q *sizedQueue) reset() { q.q, q.total = nil, 0 }

func (q *sizedQueue) empty() bool { return len(q.q) == 0 }

// enqueueValue implements EnqueueValueWithSize.
func (st *streamsRT) enqueueValue(q *sizedQueue, v js.Value, size float64) error {
	if math.IsNaN(size) || size < 0 || math.IsInf(size, 1) {
		return st.throwV(st.rangeError("The return value of a queuing strategy's size function must be a finite, non-NaN, non-negative number."))
	}
	if len(q.q) >= streamMaxQueue {
		return st.throwV(st.rangeError("Stream queue limit exceeded."))
	}
	q.q = append(q.q, queueEntry{value: v, size: size})
	q.total += size
	return nil
}

// dequeueValue implements DequeueValue.
func (q *sizedQueue) dequeueValue() js.Value {
	e := q.q[0]
	q.q[0] = queueEntry{}
	q.q = q.q[1:]
	q.total -= e.size
	if q.total < 0 {
		q.total = 0
	}
	return e.value
}

// ---------------------------------------------------------------------------
// Queuing strategies

type strategyInit struct {
	hasHWM bool
	hwm    float64
	size   js.Value
}

// readStrategy converts a QueuingStrategy dictionary (highWaterMark, size).
func (st *streamsRT) readStrategy(v js.Value) (strategyInit, error) {
	s := strategyInit{size: js.Undefined}
	o, err := st.dictObject(v, "QueuingStrategy")
	if err != nil || o == nil {
		return s, err
	}
	h, err := st.get(o, "highWaterMark")
	if err != nil {
		return s, err
	}
	if !h.IsUndefined() {
		f, err := st.rt.ToNumber(h)
		if err != nil {
			return s, err
		}
		s.hasHWM, s.hwm = true, f
	}
	s.size, err = st.callbackMember(o, "size", "QueuingStrategy")
	return s, err
}

// extractHWM implements ExtractHighWaterMark.
func (st *streamsRT) extractHWM(s strategyInit, def float64) (float64, error) {
	if !s.hasHWM {
		return def, nil
	}
	if math.IsNaN(s.hwm) || s.hwm < 0 {
		return 0, RangeErr("Cannot construct a stream with a negative or NaN high water mark.")
	}
	return s.hwm, nil
}

type sizeAlgo func(chunk js.Value) (float64, error)

// extractSize implements ExtractSizeAlgorithm.
func (st *streamsRT) extractSize(s strategyInit) sizeAlgo {
	if s.size.IsUndefined() {
		return func(js.Value) (float64, error) { return 1, nil }
	}
	fn := s.size
	return func(chunk js.Value) (float64, error) {
		v, err := st.rt.Call(fn, js.Undefined, chunk)
		if err != nil {
			return 0, err
		}
		return st.rt.ToNumber(v)
	}
}

type queuingStrategy struct{ hwm float64 }

func (st *streamsRT) installStrategies() {
	w := st.w
	ctor := func(name string) Fn {
		return func(c *Call) js.Value {
			c.Need(1)
			o, err := st.dictObject(c.Arg(0), "QueuingStrategyInit")
			c.Check(err)
			if o == nil {
				c.TypeError("Failed to construct '%s': Failed to read the 'highWaterMark' property from 'QueuingStrategyInit': Required member is undefined.", name)
			}
			h := c.Get(o, "highWaterMark")
			if h.IsUndefined() {
				c.TypeError("Failed to construct '%s': Failed to read the 'highWaterMark' property from 'QueuingStrategyInit': Required member is undefined.", name)
			}
			c.This.Object().SetHost(&queuingStrategy{hwm: c.W.toNum(h)})
			return js.Undefined
		}
	}
	bl := w.DefineClass("ByteLengthQueuingStrategy", "", ctor("ByteLengthQueuingStrategy"), 1)
	bl.Getter("highWaterMark", func(c *Call) js.Value { return Num(HostAs[*queuingStrategy](c).hwm) })
	// size is the same function object for every instance of the window
	st.byteLenStrategySize = w.Func("size", 1, func(c *Call) js.Value {
		o := c.Obj(0)
		if o == nil {
			c.TypeError("Cannot read properties of %s (reading 'byteLength')", c.W.toStr(c.Arg(0)))
		}
		return c.Get(o, "byteLength")
	}).Value()
	bl.JS.Accessor("size", func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if o := this.Object(); o == nil || !bl.Is(o) {
			return js.Undefined, rt.NewError(js.TypeError, "Illegal invocation")
		}
		return st.byteLenStrategySize, nil
	}, nil)
	cs := w.DefineClass("CountQueuingStrategy", "", ctor("CountQueuingStrategy"), 1)
	cs.Getter("highWaterMark", func(c *Call) js.Value { return Num(HostAs[*queuingStrategy](c).hwm) })
	st.countStrategySize = w.Func("size", 0, func(c *Call) js.Value { return Int(1) }).Value()
	cs.JS.Accessor("size", func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if o := this.Object(); o == nil || !cs.Is(o) {
			return js.Undefined, rt.NewError(js.TypeError, "Illegal invocation")
		}
		return st.countStrategySize, nil
	}, nil)
}

// ---------------------------------------------------------------------------
// Binary helpers (ArrayBuffer / views; no per-element copies)

type viewInfo struct {
	kind    int // js.TypedArrayKind, or 12 for DataView; -1 not a view
	buf     *js.Object
	byteOff int
	byteLen int
	length  int
}

const kindDataView = 12

func (st *streamsRT) binCall(name string, args ...js.Value) (js.Value, error) {
	f, err := st.bin.Get(st.rt, name)
	if err != nil {
		return js.Undefined, err
	}
	return st.rt.Call(f, js.Undefined, args...)
}

// view returns the internal slots of an ArrayBufferView (kind -1 if v is
// not one).
func (st *streamsRT) view(v js.Value) viewInfo {
	r, err := st.binCall("viewInfo", v)
	st.must(err)
	a := r.Object()
	k, _ := a.Index(st.rt, 0)
	vi := viewInfo{kind: int(k.Float())}
	if vi.kind < 0 {
		return vi
	}
	b, _ := a.Index(st.rt, 1)
	o, _ := a.Index(st.rt, 2)
	l, _ := a.Index(st.rt, 3)
	n, _ := a.Index(st.rt, 4)
	vi.buf, vi.byteOff, vi.byteLen, vi.length = b.Object(), int(o.Float()), int(l.Float()), int(n.Float())
	return vi
}

func (vi viewInfo) elementSize() int {
	if vi.kind == kindDataView || vi.kind < 0 {
		return 1
	}
	return js.TypedArrayKind(vi.kind).ElementSize()
}

func elementSizeOf(kind int) int {
	if kind == kindDataView || kind < 0 {
		return 1
	}
	return js.TypedArrayKind(kind).ElementSize()
}

// makeView constructs a view of kind over buf.
func (st *streamsRT) makeView(kind int, buf *js.Object, off, length int) js.Value {
	v, err := st.binCall("makeView", js.Int(kind), buf.Value(), js.Int(off), js.Int(length))
	st.must(err)
	return v
}

func (st *streamsRT) isDetached(buf *js.Object) bool {
	if buf == nil {
		return true
	}
	v, err := st.binCall("isDetached", buf.Value())
	if err != nil {
		return false // a SharedArrayBuffer
	}
	return v.BoolValue()
}

func (st *streamsRT) abLen(buf *js.Object) int {
	if buf == nil {
		return 0
	}
	v, err := st.binCall("abLen", buf.Value())
	if err != nil {
		return 0
	}
	return int(v.Float())
}

// transferAB implements TransferArrayBuffer: the bytes move to a new
// ArrayBuffer (no copy) and buf is detached.
func (st *streamsRT) transferAB(buf *js.Object) (*js.Object, error) {
	if buf == nil {
		return nil, st.throwV(st.typeError("Cannot transfer a detached ArrayBuffer."))
	}
	if v, err := st.binCall("isAB", buf.Value()); err != nil || !v.BoolValue() {
		return nil, st.throwV(st.typeError("Cannot transfer a SharedArrayBuffer."))
	}
	data, ok := buf.DetachArrayBuffer()
	if !ok {
		return nil, st.throwV(st.typeError("Cannot transfer a detached ArrayBuffer."))
	}
	return st.rt.NewArrayBuffer(data), nil
}

// canTransfer implements CanTransferArrayBuffer.
func (st *streamsRT) canTransfer(buf *js.Object) bool {
	if buf == nil || st.isDetached(buf) {
		return false
	}
	v, err := st.binCall("isAB", buf.Value())
	return err == nil && v.BoolValue()
}

// cloneAB implements CloneArrayBuffer(buf, off, n).
func (st *streamsRT) cloneAB(buf *js.Object, off, n int) (*js.Object, error) {
	b, ok := buf.ArrayBufferBytes()
	if !ok || off < 0 || n < 0 || off+n > len(b) {
		return nil, st.throwV(st.typeError("Cannot clone a detached ArrayBuffer."))
	}
	out := make([]byte, n)
	copy(out, b[off:off+n])
	return st.rt.NewArrayBuffer(out), nil
}

// newAB constructs an ArrayBuffer of n bytes (%ArrayBuffer%(n)).
func (st *streamsRT) newAB(n float64) (*js.Object, error) {
	v, err := st.binCall("newAB", js.Number(n))
	if err != nil {
		return nil, err
	}
	return v.Object(), nil
}

// copyBytes implements CopyDataBlockBytes between two ArrayBuffers.
func (st *streamsRT) copyBytes(dst *js.Object, dstOff int, src *js.Object, srcOff, n int) {
	d, ok1 := dst.ArrayBufferBytes()
	s, ok2 := src.ArrayBufferBytes()
	if !ok1 || !ok2 || dstOff < 0 || srcOff < 0 || dstOff+n > len(d) || srcOff+n > len(s) {
		return
	}
	copy(d[dstOff:dstOff+n], s[srcOff:srcOff+n])
}

// newU8 creates a Uint8Array over buf.
func (st *streamsRT) newU8(buf *js.Object, off, n int) js.Value {
	return st.makeView(int(js.TypedUint8), buf, off, n)
}
