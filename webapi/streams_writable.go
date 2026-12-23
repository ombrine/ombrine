package webapi

// WritableStream, WritableStreamDefaultWriter,
// WritableStreamDefaultController (Streams Standard §5).

import (
	"browser/js"
)

const (
	wstWritable = iota
	wstClosed
	wstErroring
	wstErrored
)

type abortRequest struct {
	promise            *deferred
	reason             js.Value
	wasAlreadyErroring bool
}

type writableStream struct {
	st                   *streamsRT
	obj                  *js.Object
	state                int
	storedError          js.Value
	writer               *wsWriter
	controller           *wsController
	inFlightWriteRequest *deferred
	closeRequest         *deferred
	inFlightCloseRequest *deferred
	pendingAbortRequest  *abortRequest
	writeRequests        []*deferred
	backpressure         bool
}

type wsWriter struct {
	st     *streamsRT
	obj    *js.Object
	stream *writableStream
	ready  *deferred
	closed *deferred
}

type wsController struct {
	st      *streamsRT
	obj     *js.Object
	stream  *writableStream
	signal  *AbortSignal
	queue   sizedQueue
	started bool
	hwm     float64
	size    sizeAlgo
	write   func(chunk js.Value) *js.Object
	close   func() *js.Object
	abort   func(reason js.Value) *js.Object
}

func (s *writableStream) locked() bool { return s.writer != nil }

func (s *writableStream) closeQueuedOrInFlight() bool {
	return s.closeRequest != nil || s.inFlightCloseRequest != nil
}

func (s *writableStream) hasOperationMarkedInFlight() bool {
	return s.inFlightWriteRequest != nil || s.inFlightCloseRequest != nil
}

func initWritable(s *writableStream) {
	s.state = wstWritable
	s.storedError = js.Undefined
	s.writer = nil
	s.controller = nil
	s.inFlightWriteRequest = nil
	s.closeRequest = nil
	s.inFlightCloseRequest = nil
	s.pendingAbortRequest = nil
	s.writeRequests = nil
	s.backpressure = false
}

// acquireWriter implements AcquireWritableStreamDefaultWriter.
func (st *streamsRT) acquireWriter(s *writableStream) (*wsWriter, error) {
	wr := &wsWriter{st: st}
	if err := st.setUpWriter(wr, s); err != nil {
		return nil, err
	}
	wr.obj = st.rt.NewHostObject(st.writerCl.JS, wr)
	return wr, nil
}

// createWritableStream implements CreateWritableStream.
func (st *streamsRT) createWritableStream(start func() (js.Value, error), write func(js.Value) *js.Object,
	closeA func() *js.Object, abort func(js.Value) *js.Object, hwm float64, size sizeAlgo) *writableStream {
	s := &writableStream{st: st}
	s.obj = st.rt.NewHostObject(st.wsCl.JS, s)
	initWritable(s)
	if size == nil {
		size = func(js.Value) (float64, error) { return 1, nil }
	}
	c := &wsController{}
	st.must(st.setUpWSController(s, c, start, write, closeA, abort, hwm, size))
	return s
}

// wsAbort implements WritableStreamAbort.
func (st *streamsRT) wsAbort(s *writableStream, reason js.Value) *js.Object {
	if s.state == wstClosed || s.state == wstErrored {
		return st.resolved(js.Undefined)
	}
	s.controller.signal.Abort(reason)
	if s.state == wstClosed || s.state == wstErrored {
		return st.resolved(js.Undefined)
	}
	if s.pendingAbortRequest != nil {
		return s.pendingAbortRequest.promise.p
	}
	wasAlreadyErroring := false
	if s.state == wstErroring {
		wasAlreadyErroring = true
		reason = js.Undefined
	}
	d := st.newDeferred()
	s.pendingAbortRequest = &abortRequest{promise: d, reason: reason, wasAlreadyErroring: wasAlreadyErroring}
	if !wasAlreadyErroring {
		st.wsStartErroring(s, reason)
	}
	return d.p
}

// wsClose implements WritableStreamClose.
func (st *streamsRT) wsClose(s *writableStream) *js.Object {
	if s.state == wstClosed || s.state == wstErrored {
		return st.rejected(st.typeError("The stream is not in the writable state and cannot be closed"))
	}
	d := st.newDeferred()
	s.closeRequest = d
	if wr := s.writer; wr != nil && s.backpressure && s.state == wstWritable {
		wr.ready.resolve(js.Undefined)
	}
	s.controller.closeC()
	return d.p
}

func (st *streamsRT) wsAddWriteRequest(s *writableStream) *deferred {
	d := st.newDeferred()
	s.writeRequests = append(s.writeRequests, d)
	return d
}

func (st *streamsRT) wsDealWithRejection(s *writableStream, e js.Value) {
	if s.state == wstWritable {
		st.wsStartErroring(s, e)
		return
	}
	st.wsFinishErroring(s)
}

func (st *streamsRT) wsFinishErroring(s *writableStream) {
	s.state = wstErrored
	s.controller.queue.reset() // [[ErrorSteps]]
	stored := s.storedError
	reqs := s.writeRequests
	s.writeRequests = nil
	for _, d := range reqs {
		d.reject(stored)
	}
	if s.pendingAbortRequest == nil {
		st.wsRejectCloseAndClosedPromiseIfNeeded(s)
		return
	}
	ar := s.pendingAbortRequest
	s.pendingAbortRequest = nil
	if ar.wasAlreadyErroring {
		ar.promise.reject(stored)
		st.wsRejectCloseAndClosedPromiseIfNeeded(s)
		return
	}
	p := s.controller.abortSteps(ar.reason)
	st.upon(p, func(js.Value) {
		ar.promise.resolve(js.Undefined)
		st.wsRejectCloseAndClosedPromiseIfNeeded(s)
	}, func(r js.Value) {
		ar.promise.reject(r)
		st.wsRejectCloseAndClosedPromiseIfNeeded(s)
	})
}

func (st *streamsRT) wsFinishInFlightClose(s *writableStream) {
	s.inFlightCloseRequest.resolve(js.Undefined)
	s.inFlightCloseRequest = nil
	if s.state == wstErroring {
		s.storedError = js.Undefined
		if s.pendingAbortRequest != nil {
			s.pendingAbortRequest.promise.resolve(js.Undefined)
			s.pendingAbortRequest = nil
		}
	}
	s.state = wstClosed
	if wr := s.writer; wr != nil {
		wr.closed.resolve(js.Undefined)
	}
}

func (st *streamsRT) wsFinishInFlightCloseWithError(s *writableStream, e js.Value) {
	s.inFlightCloseRequest.reject(e)
	s.inFlightCloseRequest = nil
	if s.pendingAbortRequest != nil {
		s.pendingAbortRequest.promise.reject(e)
		s.pendingAbortRequest = nil
	}
	st.wsDealWithRejection(s, e)
}

func (st *streamsRT) wsFinishInFlightWrite(s *writableStream) {
	s.inFlightWriteRequest.resolve(js.Undefined)
	s.inFlightWriteRequest = nil
}

func (st *streamsRT) wsFinishInFlightWriteWithError(s *writableStream, e js.Value) {
	s.inFlightWriteRequest.reject(e)
	s.inFlightWriteRequest = nil
	st.wsDealWithRejection(s, e)
}

func (st *streamsRT) wsRejectCloseAndClosedPromiseIfNeeded(s *writableStream) {
	if s.closeRequest != nil {
		s.closeRequest.reject(s.storedError)
		s.closeRequest = nil
	}
	if wr := s.writer; wr != nil {
		wr.closed.reject(s.storedError)
		st.markHandled(wr.closed.p)
	}
}

func (st *streamsRT) wsStartErroring(s *writableStream, reason js.Value) {
	c := s.controller
	s.storedError = reason
	s.state = wstErroring
	if wr := s.writer; wr != nil {
		st.writerEnsureReadyPromiseRejected(wr, reason)
	}
	if !s.hasOperationMarkedInFlight() && c.started {
		st.wsFinishErroring(s)
	}
}

func (st *streamsRT) wsUpdateBackpressure(s *writableStream, bp bool) {
	if wr := s.writer; wr != nil && bp != s.backpressure {
		if bp {
			wr.ready = st.newDeferred()
		} else {
			wr.ready.resolve(js.Undefined)
		}
	}
	s.backpressure = bp
}

// ---------------------------------------------------------------------------
// Writer

func (st *streamsRT) setUpWriter(wr *wsWriter, s *writableStream) error {
	if s.locked() {
		return st.throwV(st.typeError("Cannot create writer when WritableStream is locked"))
	}
	wr.stream = s
	s.writer = wr
	switch s.state {
	case wstWritable:
		if !s.closeQueuedOrInFlight() && s.backpressure {
			wr.ready = st.newDeferred()
		} else {
			wr.ready = st.resolvedDeferred(js.Undefined)
		}
		wr.closed = st.newDeferred()
	case wstErroring:
		wr.ready = st.rejectedDeferred(s.storedError)
		st.markHandled(wr.ready.p)
		wr.closed = st.newDeferred()
	case wstClosed:
		wr.ready = st.resolvedDeferred(js.Undefined)
		wr.closed = st.resolvedDeferred(js.Undefined)
	default:
		wr.ready = st.rejectedDeferred(s.storedError)
		st.markHandled(wr.ready.p)
		wr.closed = st.rejectedDeferred(s.storedError)
		st.markHandled(wr.closed.p)
	}
	return nil
}

func (st *streamsRT) writerCloseWithErrorPropagation(wr *wsWriter) *js.Object {
	s := wr.stream
	if s.closeQueuedOrInFlight() || s.state == wstClosed {
		return st.resolved(js.Undefined)
	}
	if s.state == wstErrored {
		return st.rejected(s.storedError)
	}
	return st.wsClose(s)
}

func (st *streamsRT) writerEnsureClosedPromiseRejected(wr *wsWriter, e js.Value) {
	if st.pending(wr.closed) {
		wr.closed.reject(e)
	} else {
		wr.closed = st.rejectedDeferred(e)
	}
	st.markHandled(wr.closed.p)
}

func (st *streamsRT) writerEnsureReadyPromiseRejected(wr *wsWriter, e js.Value) {
	if st.pending(wr.ready) {
		wr.ready.reject(e)
	} else {
		wr.ready = st.rejectedDeferred(e)
	}
	st.markHandled(wr.ready.p)
}

func (st *streamsRT) writerDesiredSize(wr *wsWriter) (float64, bool) {
	s := wr.stream
	switch s.state {
	case wstErrored, wstErroring:
		return 0, false
	case wstClosed:
		return 0, true
	}
	return s.controller.desiredSize(), true
}

func (st *streamsRT) writerRelease(wr *wsWriter) {
	s := wr.stream
	e := st.typeError("Writer was released and can no longer be used to monitor the stream's closedness")
	st.writerEnsureReadyPromiseRejected(wr, e)
	st.writerEnsureClosedPromiseRejected(wr, e)
	s.writer = nil
	wr.stream = nil
}

// writerWrite implements WritableStreamDefaultWriterWrite.
func (st *streamsRT) writerWrite(wr *wsWriter, chunk js.Value) *js.Object {
	s := wr.stream
	c := s.controller
	chunkSize := c.chunkSize(chunk)
	if s != wr.stream {
		return st.rejected(st.typeError("Cannot write to a released writer"))
	}
	s = wr.stream
	switch {
	case s.state == wstErrored:
		return st.rejected(s.storedError)
	case s.closeQueuedOrInFlight() || s.state == wstClosed:
		return st.rejected(st.typeError("The stream is closing or closed and cannot be written to"))
	case s.state == wstErroring:
		return st.rejected(s.storedError)
	}
	if len(s.writeRequests) >= streamMaxQueue {
		return st.rejected(st.rangeError("Too many pending writes."))
	}
	d := st.wsAddWriteRequest(s)
	c.writeC(chunk, chunkSize)
	return d.p
}

// ---------------------------------------------------------------------------
// Controller

func (st *streamsRT) setUpWSController(s *writableStream, c *wsController, start func() (js.Value, error),
	write func(js.Value) *js.Object, closeA func() *js.Object, abort func(js.Value) *js.Object, hwm float64, size sizeAlgo) error {
	c.st = st
	c.stream = s
	s.controller = c
	if c.obj == nil {
		c.obj = st.rt.NewHostObject(st.wsCtrlCl.JS, c)
	}
	c.queue.reset()
	c.signal = st.w.NewAbortSignal()
	c.started = false
	c.size = size
	c.hwm = hwm
	if write == nil {
		write = func(js.Value) *js.Object { return st.resolved(js.Undefined) }
	}
	if closeA == nil {
		closeA = func() *js.Object { return st.resolved(js.Undefined) }
	}
	if abort == nil {
		abort = func(js.Value) *js.Object { return st.resolved(js.Undefined) }
	}
	c.write, c.close, c.abort = write, closeA, abort
	st.wsUpdateBackpressure(s, c.backpressure())
	startResult := js.Undefined
	if start != nil {
		v, err := start()
		if err != nil {
			return err
		}
		startResult = v
	}
	st.upon(st.resolved(startResult), func(js.Value) {
		c.started = true
		c.advanceQueueIfNeeded()
	}, func(r js.Value) {
		c.started = true
		st.wsDealWithRejection(s, r)
	})
	return nil
}

type sinkDict struct {
	abort, close, start, write js.Value
}

func (st *streamsRT) readSinkDict(v js.Value) (*sinkDict, error) {
	d := &sinkDict{js.Undefined, js.Undefined, js.Undefined, js.Undefined}
	o, err := st.dictObject(v, "UnderlyingSink")
	if err != nil || o == nil {
		return d, err
	}
	if d.abort, err = st.callbackMember(o, "abort", "UnderlyingSink"); err != nil {
		return d, err
	}
	if d.close, err = st.callbackMember(o, "close", "UnderlyingSink"); err != nil {
		return d, err
	}
	if d.start, err = st.callbackMember(o, "start", "UnderlyingSink"); err != nil {
		return d, err
	}
	t, err := st.get(o, "type")
	if err != nil {
		return d, err
	}
	if !t.IsUndefined() {
		return d, RangeErr("Invalid type is specified")
	}
	if d.write, err = st.callbackMember(o, "write", "UnderlyingSink"); err != nil {
		return d, err
	}
	return d, nil
}

func (st *streamsRT) setUpWSControllerFromSink(s *writableStream, sink js.Value, d *sinkDict, hwm float64, size sizeAlgo) error {
	c := &wsController{st: st}
	c.obj = st.rt.NewHostObject(st.wsCtrlCl.JS, c)
	var start func() (js.Value, error)
	var write func(js.Value) *js.Object
	var closeA func() *js.Object
	var abort func(js.Value) *js.Object
	if fn := d.start; !fn.IsUndefined() {
		start = func() (js.Value, error) { return st.rt.Call(fn, sink, c.obj.Value()) }
	}
	if fn := d.write; !fn.IsUndefined() {
		write = func(chunk js.Value) *js.Object { return st.promiseCall(fn, sink, chunk, c.obj.Value()) }
	}
	if fn := d.close; !fn.IsUndefined() {
		closeA = func() *js.Object { return st.promiseCall(fn, sink) }
	}
	if fn := d.abort; !fn.IsUndefined() {
		abort = func(r js.Value) *js.Object { return st.promiseCall(fn, sink, r) }
	}
	return st.setUpWSController(s, c, start, write, closeA, abort, hwm, size)
}

func (c *wsController) advanceQueueIfNeeded() {
	s := c.stream
	if !c.started || s.inFlightWriteRequest != nil {
		return
	}
	if s.state == wstClosed || s.state == wstErrored {
		return
	}
	if s.state == wstErroring {
		c.st.wsFinishErroring(s)
		return
	}
	if c.queue.empty() {
		return
	}
	e := c.queue.q[0]
	if e.closeMark {
		c.processClose()
	} else {
		c.processWrite(e.value)
	}
}

func (c *wsController) clearAlgorithms() {
	c.write = nil
	c.close = nil
	c.abort = nil
	c.size = nil
}

func (c *wsController) closeC() {
	// EnqueueValueWithSize(controller, close sentinel, 0)
	c.queue.q = append(c.queue.q, queueEntry{value: js.Undefined, closeMark: true})
	c.advanceQueueIfNeeded()
}

func (c *wsController) errorC(e js.Value) {
	c.clearAlgorithms()
	c.st.wsStartErroring(c.stream, e)
}

func (c *wsController) errorIfNeeded(e js.Value) {
	if c.stream.state == wstWritable {
		c.errorC(e)
	}
}

func (c *wsController) backpressure() bool { return c.desiredSize() <= 0 }

func (c *wsController) chunkSize(chunk js.Value) float64 {
	if c.size == nil {
		return 1
	}
	v, err := c.size(chunk)
	if err != nil {
		c.errorIfNeeded(c.st.thrown(err))
		return 1
	}
	return v
}

func (c *wsController) desiredSize() float64 { return c.hwm - c.queue.total }

func (c *wsController) processClose() {
	st := c.st
	s := c.stream
	s.inFlightCloseRequest = s.closeRequest
	s.closeRequest = nil
	c.queue.dequeueValue()
	p := c.close()
	c.clearAlgorithms()
	st.upon(p, func(js.Value) { st.wsFinishInFlightClose(s) },
		func(r js.Value) { st.wsFinishInFlightCloseWithError(s, r) })
}

func (c *wsController) processWrite(chunk js.Value) {
	st := c.st
	s := c.stream
	s.inFlightWriteRequest = s.writeRequests[0]
	s.writeRequests[0] = nil
	s.writeRequests = s.writeRequests[1:]
	p := c.write(chunk)
	st.upon(p, func(js.Value) {
		st.wsFinishInFlightWrite(s)
		c.queue.dequeueValue()
		if !s.closeQueuedOrInFlight() && s.state == wstWritable {
			st.wsUpdateBackpressure(s, c.backpressure())
		}
		c.advanceQueueIfNeeded()
	}, func(r js.Value) {
		if s.state == wstWritable {
			c.clearAlgorithms()
		}
		st.wsFinishInFlightWriteWithError(s, r)
	})
}

func (c *wsController) writeC(chunk js.Value, size float64) {
	st := c.st
	if err := st.enqueueValue(&c.queue, chunk, size); err != nil {
		c.errorIfNeeded(st.thrown(err))
		return
	}
	s := c.stream
	if !s.closeQueuedOrInFlight() && s.state == wstWritable {
		st.wsUpdateBackpressure(s, c.backpressure())
	}
	c.advanceQueueIfNeeded()
}

func (c *wsController) abortSteps(reason js.Value) *js.Object {
	var p *js.Object
	if c.abort != nil {
		p = c.abort(reason)
	} else {
		p = c.st.resolved(js.Undefined)
	}
	c.clearAlgorithms()
	return p
}

// ---------------------------------------------------------------------------
// Bindings

func (st *streamsRT) installWritable() {
	w := st.w
	ws := w.DefineClass("WritableStream", "", func(c *Call) js.Value {
		sinkV := c.Arg(0)
		if sinkV.IsUndefined() {
			sinkV = js.Null
		} else if !sinkV.IsObject() && !sinkV.IsNull() {
			c.TypeError("Failed to construct 'WritableStream': The provided value is not of type 'object'.")
		}
		strat, err := st.readStrategy(c.Arg(1))
		c.Check(err)
		d, err := st.readSinkDict(sinkV)
		c.Check(err)
		s := &writableStream{st: st, obj: c.This.Object()}
		initWritable(s)
		c.This.Object().SetHost(s)
		hwm, err := st.extractHWM(strat, 1)
		c.Check(err)
		c.Check(st.setUpWSControllerFromSink(s, sinkV, d, hwm, st.extractSize(strat)))
		return js.Undefined
	}, 0)
	st.wsCl = ws
	sh := func(c *Call) *writableStream { return HostAs[*writableStream](c) }
	ws.Getter("locked", func(c *Call) js.Value { return Bool(sh(c).locked()) })
	ws.PromiseMethod("abort", 0, func(c *Call) js.Value {
		s := sh(c)
		if s.locked() {
			return st.rejected(st.typeError("Failed to execute 'abort' on 'WritableStream': Cannot abort a locked stream")).Value()
		}
		return st.wsAbort(s, c.Arg(0)).Value()
	})
	ws.PromiseMethod("close", 0, func(c *Call) js.Value {
		s := sh(c)
		if s.locked() {
			return st.rejected(st.typeError("Failed to execute 'close' on 'WritableStream': Cannot close a locked stream")).Value()
		}
		if s.closeQueuedOrInFlight() {
			return st.rejected(st.typeError("Failed to execute 'close' on 'WritableStream': Cannot close an already-closing stream")).Value()
		}
		return st.wsClose(s).Value()
	})
	ws.Method("getWriter", 0, func(c *Call) js.Value {
		wr, err := st.acquireWriter(sh(c))
		c.Check(err)
		return wr.obj.Value()
	})

	wd := w.DefineClass("WritableStreamDefaultWriter", "", func(c *Call) js.Value {
		c.Need(1)
		s, ok := hostOf[*writableStream](c.Arg(0))
		if !ok {
			c.TypeError("Failed to construct 'WritableStreamDefaultWriter': parameter 1 is not of type 'WritableStream'.")
		}
		wr := &wsWriter{st: st, obj: c.This.Object()}
		c.Check(st.setUpWriter(wr, s))
		c.This.Object().SetHost(wr)
		return js.Undefined
	}, 1)
	st.writerCl = wd
	wh := func(c *Call) *wsWriter { return HostAs[*wsWriter](c) }
	wd.PromiseGetter("closed", func(c *Call) js.Value { return wh(c).closed.p.Value() })
	wd.PromiseGetter("ready", func(c *Call) js.Value { return wh(c).ready.p.Value() })
	wd.Getter("desiredSize", func(c *Call) js.Value {
		wr := wh(c)
		if wr.stream == nil {
			c.TypeError("Failed to read the 'desiredSize' property from 'WritableStreamDefaultWriter': This writable stream writer has been released and cannot be used to monitor the stream's state")
		}
		d, ok := st.writerDesiredSize(wr)
		if !ok {
			return js.Null
		}
		return Num(d)
	})
	released := func(op string) js.Value {
		return st.rejected(st.typeError("Failed to execute '%s' on 'WritableStreamDefaultWriter': This writable stream writer has been released and cannot be used to %s its previous owner stream", op, op)).Value()
	}
	wd.PromiseMethod("abort", 0, func(c *Call) js.Value {
		wr := wh(c)
		if wr.stream == nil {
			return released("abort")
		}
		return st.wsAbort(wr.stream, c.Arg(0)).Value()
	})
	wd.PromiseMethod("close", 0, func(c *Call) js.Value {
		wr := wh(c)
		if wr.stream == nil {
			return released("close")
		}
		if wr.stream.closeQueuedOrInFlight() {
			return st.rejected(st.typeError("Failed to execute 'close' on 'WritableStreamDefaultWriter': Cannot close an already-closing stream")).Value()
		}
		return st.wsClose(wr.stream).Value()
	})
	wd.Method("releaseLock", 0, func(c *Call) js.Value {
		wr := wh(c)
		if wr.stream != nil {
			st.writerRelease(wr)
		}
		return js.Undefined
	})
	wd.PromiseMethod("write", 0, func(c *Call) js.Value {
		wr := wh(c)
		if wr.stream == nil {
			return released("write to")
		}
		return st.writerWrite(wr, c.Arg(0)).Value()
	})

	wc := w.DefineClass("WritableStreamDefaultController", "", nil, 0)
	st.wsCtrlCl = wc
	wch := func(c *Call) *wsController { return HostAs[*wsController](c) }
	wc.Getter("signal", func(c *Call) js.Value { return wch(c).signal.obj.Value() })
	wc.Method("error", 0, func(c *Call) js.Value {
		ct := wch(c)
		if ct.stream.state != wstWritable {
			return js.Undefined
		}
		ct.errorC(c.Arg(0))
		return js.Undefined
	})
}
