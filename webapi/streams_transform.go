package webapi

// TransformStream and TransformStreamDefaultController (Streams Standard
// §6). Go transformers (TextEncoderStream, CompressionStream, ...) use
// newGoTransform.

import (
	"browser/js"
)

type transformStream struct {
	st                 *streamsRT
	obj                *js.Object
	readable           *readableStream
	writable           *writableStream
	backpressure       bool
	backpressureSet    bool
	backpressureChange *deferred
	controller         *tsController
}

type tsController struct {
	st            *streamsRT
	obj           *js.Object
	stream        *transformStream
	transform     func(chunk js.Value) *js.Object
	flush         func() *js.Object
	cancel        func(reason js.Value) *js.Object
	finishPromise *deferred
}

// initTransform implements InitializeTransformStream.
func (st *streamsRT) initTransform(ts *transformStream, startPromise *js.Object, wHWM float64, wSize sizeAlgo, rHWM float64, rSize sizeAlgo) {
	start := func() (js.Value, error) { return startPromise.Value(), nil }
	write := func(chunk js.Value) *js.Object { return st.tsSinkWrite(ts, chunk) }
	abort := func(reason js.Value) *js.Object { return st.tsSinkAbort(ts, reason) }
	closeA := func() *js.Object { return st.tsSinkClose(ts) }
	ts.writable = st.createWritableStream(start, write, closeA, abort, wHWM, wSize)
	pull := func() *js.Object { return st.tsSourcePull(ts) }
	cancel := func(reason js.Value) *js.Object { return st.tsSourceCancel(ts, reason) }
	ts.readable = st.createReadableStream(start, pull, cancel, rHWM, rSize)
	ts.backpressureSet = false
	ts.backpressureChange = nil
	st.tsSetBackpressure(ts, true)
	ts.controller = nil
}

func (st *streamsRT) tsError(ts *transformStream, e js.Value) {
	ts.readable.controller.(*rsDefaultController).error(e)
	st.tsErrorWritableAndUnblockWrite(ts, e)
}

func (st *streamsRT) tsErrorWritableAndUnblockWrite(ts *transformStream, e js.Value) {
	ts.controller.clearAlgorithms()
	ts.writable.controller.errorIfNeeded(e)
	st.tsUnblockWrite(ts)
}

func (st *streamsRT) tsUnblockWrite(ts *transformStream) {
	if ts.backpressure {
		st.tsSetBackpressure(ts, false)
	}
}

func (st *streamsRT) tsSetBackpressure(ts *transformStream, bp bool) {
	if ts.backpressureChange != nil {
		ts.backpressureChange.resolve(js.Undefined)
	}
	ts.backpressureChange = st.newDeferred()
	ts.backpressure = bp
	ts.backpressureSet = true
}

func (c *tsController) clearAlgorithms() {
	c.transform = nil
	c.flush = nil
	c.cancel = nil
}

// enqueue implements TransformStreamDefaultControllerEnqueue.
func (c *tsController) enqueue(chunk js.Value) error {
	st := c.st
	ts := c.stream
	rc := ts.readable.controller.(*rsDefaultController)
	if !rc.canCloseOrEnqueue() {
		return st.throwV(st.typeError("Readable side is not in a state that permits enqueue"))
	}
	if err := rc.enqueue(chunk); err != nil {
		st.tsErrorWritableAndUnblockWrite(ts, st.thrown(err))
		return st.throwV(ts.readable.storedError)
	}
	bp := rc.hasBackpressure()
	if bp != ts.backpressure {
		st.tsSetBackpressure(ts, true)
	}
	return nil
}

func (c *tsController) performTransform(chunk js.Value) *js.Object {
	st := c.st
	var p *js.Object
	if c.transform != nil {
		p = c.transform(chunk)
	} else {
		p = st.resolved(js.Undefined)
	}
	return st.then(p, nil, func(r js.Value) (js.Value, error) {
		st.tsError(c.stream, r)
		return js.Undefined, st.throwV(r)
	})
}

func (c *tsController) terminate() {
	st := c.st
	ts := c.stream
	ts.readable.controller.(*rsDefaultController).close()
	st.tsErrorWritableAndUnblockWrite(ts, st.typeError("TransformStream terminated"))
}

func (st *streamsRT) tsSinkWrite(ts *transformStream, chunk js.Value) *js.Object {
	c := ts.controller
	if ts.backpressure {
		return st.then(ts.backpressureChange.p, func(js.Value) (js.Value, error) {
			w := ts.writable
			if w.state == wstErroring {
				return js.Undefined, st.throwV(w.storedError)
			}
			return c.performTransform(chunk).Value(), nil
		}, nil)
	}
	return c.performTransform(chunk)
}

func (st *streamsRT) tsSinkAbort(ts *transformStream, reason js.Value) *js.Object {
	c := ts.controller
	if c.finishPromise != nil {
		return c.finishPromise.p
	}
	readable := ts.readable
	c.finishPromise = st.newDeferred()
	var cp *js.Object
	if c.cancel != nil {
		cp = c.cancel(reason)
	} else {
		cp = st.resolved(js.Undefined)
	}
	c.clearAlgorithms()
	fp := c.finishPromise
	st.upon(cp, func(js.Value) {
		if readable.state == rsErrored {
			fp.reject(readable.storedError)
		} else {
			readable.controller.(*rsDefaultController).error(reason)
			fp.resolve(js.Undefined)
		}
	}, func(r js.Value) {
		readable.controller.(*rsDefaultController).error(r)
		fp.reject(r)
	})
	return fp.p
}

func (st *streamsRT) tsSinkClose(ts *transformStream) *js.Object {
	c := ts.controller
	if c.finishPromise != nil {
		return c.finishPromise.p
	}
	readable := ts.readable
	c.finishPromise = st.newDeferred()
	var fl *js.Object
	if c.flush != nil {
		fl = c.flush()
	} else {
		fl = st.resolved(js.Undefined)
	}
	c.clearAlgorithms()
	fp := c.finishPromise
	st.upon(fl, func(js.Value) {
		if readable.state == rsErrored {
			fp.reject(readable.storedError)
		} else {
			readable.controller.(*rsDefaultController).close()
			fp.resolve(js.Undefined)
		}
	}, func(r js.Value) {
		readable.controller.(*rsDefaultController).error(r)
		fp.reject(r)
	})
	return fp.p
}

func (st *streamsRT) tsSourcePull(ts *transformStream) *js.Object {
	st.tsSetBackpressure(ts, false)
	return ts.backpressureChange.p
}

func (st *streamsRT) tsSourceCancel(ts *transformStream, reason js.Value) *js.Object {
	c := ts.controller
	if c.finishPromise != nil {
		return c.finishPromise.p
	}
	writable := ts.writable
	c.finishPromise = st.newDeferred()
	var cp *js.Object
	if c.cancel != nil {
		cp = c.cancel(reason)
	} else {
		cp = st.resolved(js.Undefined)
	}
	c.clearAlgorithms()
	fp := c.finishPromise
	st.upon(cp, func(js.Value) {
		if writable.state == wstErrored {
			fp.reject(writable.storedError)
		} else {
			writable.controller.errorIfNeeded(reason)
			st.tsUnblockWrite(ts)
			fp.resolve(js.Undefined)
		}
	}, func(r js.Value) {
		writable.controller.errorIfNeeded(r)
		st.tsUnblockWrite(ts)
		fp.reject(r)
	})
	return fp.p
}

func (st *streamsRT) setUpTSController(ts *transformStream, c *tsController, transform func(js.Value) *js.Object,
	flush func() *js.Object, cancel func(js.Value) *js.Object) {
	c.st = st
	c.stream = ts
	ts.controller = c
	if c.obj == nil {
		c.obj = st.rt.NewHostObject(st.tsCtrlCl.JS, c)
	}
	c.transform, c.flush, c.cancel = transform, flush, cancel
}

type transformerDict struct {
	cancel, flush, start, transform js.Value
}

func (st *streamsRT) readTransformerDict(v js.Value) (*transformerDict, error) {
	d := &transformerDict{js.Undefined, js.Undefined, js.Undefined, js.Undefined}
	o, err := st.dictObject(v, "Transformer")
	if err != nil || o == nil {
		return d, err
	}
	if d.cancel, err = st.callbackMember(o, "cancel", "Transformer"); err != nil {
		return d, err
	}
	if d.flush, err = st.callbackMember(o, "flush", "Transformer"); err != nil {
		return d, err
	}
	rt, err := st.get(o, "readableType")
	if err != nil {
		return d, err
	}
	if d.start, err = st.callbackMember(o, "start", "Transformer"); err != nil {
		return d, err
	}
	if d.transform, err = st.callbackMember(o, "transform", "Transformer"); err != nil {
		return d, err
	}
	wt, err := st.get(o, "writableType")
	if err != nil {
		return d, err
	}
	if !rt.IsUndefined() {
		return d, RangeErr("Invalid readableType specified")
	}
	if !wt.IsUndefined() {
		return d, RangeErr("Invalid writableType specified")
	}
	return d, nil
}

// goTransformer is a transformer implemented in Go. transform and flush
// enqueue output with c.enqueue; they return an error to error the
// stream, or a promise when they wait (backpressure) before finishing.
type goTransformer struct {
	transform func(c *tsController, chunk js.Value) (*js.Object, error)
	flush     func(c *tsController) (*js.Object, error)
	cancel    func(reason js.Value)
}

// newGoTransform creates a TransformStream (default strategies) run by a
// Go transformer.
func (st *streamsRT) newGoTransform(t goTransformer) *transformStream {
	ts := &transformStream{st: st}
	ts.obj = st.rt.NewHostObject(st.tsCl.JS, ts)
	startPromise := st.newDeferred()
	one := func(js.Value) (float64, error) { return 1, nil }
	st.initTransform(ts, startPromise.p, 1, one, 0, one)
	c := &tsController{}
	run := func(wait *js.Object, err error) *js.Object {
		if err != nil {
			return st.rejected(st.thrown(err))
		}
		if wait != nil {
			return wait
		}
		return st.resolved(js.Undefined)
	}
	transform := func(chunk js.Value) *js.Object {
		if t.transform == nil {
			return run(nil, c.enqueue(chunk))
		}
		return run(t.transform(c, chunk))
	}
	flush := func() *js.Object {
		if t.flush == nil {
			return st.resolved(js.Undefined)
		}
		return run(t.flush(c))
	}
	cancel := func(reason js.Value) *js.Object {
		if t.cancel != nil {
			t.cancel(reason)
		}
		return st.resolved(js.Undefined)
	}
	st.setUpTSController(ts, c, transform, flush, cancel)
	startPromise.resolve(js.Undefined)
	return ts
}

// pumpMaxQueued is how many output chunks a Go transformer enqueues
// beyond what the reader has asked for before waiting for it to pull.
const pumpMaxQueued = 16

// pump enqueues the pieces returned by next as Uint8Arrays until it
// reports no more (more false). When the readable side has
// pumpMaxQueued unread chunks it waits for the reader to pull and
// returns a promise for the rest.
func (st *streamsRT) pump(c *tsController, next func() ([]byte, bool, error)) (*js.Object, error) {
	for {
		b, more, err := next()
		if err != nil {
			return nil, err
		}
		if len(b) > 0 {
			if err := c.enqueue(st.rt.NewUint8Array(b).Value()); err != nil {
				return nil, err
			}
		}
		if !more {
			return nil, nil
		}
		ts := c.stream
		rc, _ := ts.readable.controller.(*rsDefaultController)
		if rc != nil && ts.backpressure && rc.queue.total >= pumpMaxQueued {
			return st.then(ts.backpressureChange.p, func(js.Value) (js.Value, error) {
				p, err := st.pump(c, next)
				if err != nil {
					return js.Undefined, err
				}
				if p != nil {
					return p.Value(), nil
				}
				return js.Undefined, nil
			}, nil), nil
		}
	}
}

// ---------------------------------------------------------------------------
// Bindings

func (st *streamsRT) installTransform() {
	w := st.w
	tc := w.DefineClass("TransformStream", "", func(c *Call) js.Value {
		trV := c.Arg(0)
		if trV.IsUndefined() {
			trV = js.Null
		} else if !trV.IsObject() && !trV.IsNull() {
			c.TypeError("Failed to construct 'TransformStream': The provided value is not of type 'object'.")
		}
		wStrat, err := st.readStrategy(c.Arg(1))
		c.Check(err)
		rStrat, err := st.readStrategy(c.Arg(2))
		c.Check(err)
		d, err := st.readTransformerDict(trV)
		c.Check(err)
		rHWM, err := st.extractHWM(rStrat, 0)
		c.Check(err)
		rSize := st.extractSize(rStrat)
		wHWM, err := st.extractHWM(wStrat, 1)
		c.Check(err)
		wSize := st.extractSize(wStrat)
		ts := &transformStream{st: st, obj: c.This.Object()}
		c.This.Object().SetHost(ts)
		startPromise := st.newDeferred()
		st.initTransform(ts, startPromise.p, wHWM, wSize, rHWM, rSize)
		// SetUpTransformStreamDefaultControllerFromTransformer
		ctl := &tsController{st: st}
		ctl.obj = st.rt.NewHostObject(st.tsCtrlCl.JS, ctl)
		transform := func(chunk js.Value) *js.Object {
			if err := ctl.enqueue(chunk); err != nil {
				return st.rejected(st.thrown(err))
			}
			return st.resolved(js.Undefined)
		}
		flush := func() *js.Object { return st.resolved(js.Undefined) }
		cancel := func(js.Value) *js.Object { return st.resolved(js.Undefined) }
		if fn := d.transform; !fn.IsUndefined() {
			transform = func(chunk js.Value) *js.Object { return st.promiseCall(fn, trV, chunk, ctl.obj.Value()) }
		}
		if fn := d.flush; !fn.IsUndefined() {
			flush = func() *js.Object { return st.promiseCall(fn, trV, ctl.obj.Value()) }
		}
		if fn := d.cancel; !fn.IsUndefined() {
			cancel = func(r js.Value) *js.Object { return st.promiseCall(fn, trV, r) }
		}
		st.setUpTSController(ts, ctl, transform, flush, cancel)
		if fn := d.start; !fn.IsUndefined() {
			v, err := st.rt.Call(fn, trV, ctl.obj.Value())
			c.Check(err)
			startPromise.resolve(v)
		} else {
			startPromise.resolve(js.Undefined)
		}
		return js.Undefined
	}, 0)
	st.tsCl = tc
	th := func(c *Call) *transformStream { return HostAs[*transformStream](c) }
	tc.Getter("readable", func(c *Call) js.Value { return th(c).readable.obj.Value() })
	tc.Getter("writable", func(c *Call) js.Value { return th(c).writable.obj.Value() })

	cc := w.DefineClass("TransformStreamDefaultController", "", nil, 0)
	st.tsCtrlCl = cc
	ch := func(c *Call) *tsController { return HostAs[*tsController](c) }
	cc.Getter("desiredSize", func(c *Call) js.Value {
		d, ok := ch(c).stream.readable.controller.(*rsDefaultController).desiredSize()
		if !ok {
			return js.Null
		}
		return Num(d)
	})
	cc.Method("enqueue", 0, func(c *Call) js.Value {
		c.Check(ch(c).enqueue(c.Arg(0)))
		return js.Undefined
	})
	cc.Method("error", 0, func(c *Call) js.Value {
		ct := ch(c)
		st.tsError(ct.stream, c.Arg(0))
		return js.Undefined
	})
	cc.Method("terminate", 0, func(c *Call) js.Value {
		ch(c).terminate()
		return js.Undefined
	})
}
