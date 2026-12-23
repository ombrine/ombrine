package webapi

// ReadableStream, ReadableStreamDefaultController,
// ReadableStreamDefaultReader, tee, ReadableStream.from and async
// iteration (Streams Standard §4).

import (
	"browser/js"
)

const (
	rsReadable = iota
	rsClosed
	rsErrored
)

type readableStream struct {
	st          *streamsRT
	obj         *js.Object
	state       int
	storedError js.Value
	disturbed   bool
	reader      *rsReader
	controller  rsController
}

// rsController is ReadableStreamDefaultController or
// ReadableByteStreamController.
type rsController interface {
	cancelSteps(reason js.Value) *js.Object
	pullSteps(rr *readRequest)
	releaseSteps()
}

type readRequest struct {
	chunk func(js.Value)
	close func()
	err   func(js.Value)
}

type readIntoRequest struct {
	chunk func(js.Value)
	close func(js.Value)
	err   func(js.Value)
}

// rsReader is a ReadableStreamDefaultReader (byob false) or a
// ReadableStreamBYOBReader.
type rsReader struct {
	st               *streamsRT
	obj              *js.Object
	byob             bool
	stream           *readableStream
	closed           *deferred
	readRequests     []*readRequest
	readIntoRequests []*readIntoRequest
}

func (st *streamsRT) newStreamObject(s *readableStream) {
	s.st = st
	s.obj = st.rt.NewHostObject(st.rsCl.JS, s)
}

// initReadable implements InitializeReadableStream.
func initReadable(s *readableStream) {
	s.state = rsReadable
	s.reader = nil
	s.storedError = js.Undefined
	s.disturbed = false
}

func (s *readableStream) locked() bool { return s.reader != nil }

// ---------------------------------------------------------------------------
// Stream-level abstract operations

// cancel implements ReadableStreamCancel.
func (st *streamsRT) rsCancel(s *readableStream, reason js.Value) *js.Object {
	s.disturbed = true
	switch s.state {
	case rsClosed:
		return st.resolved(js.Undefined)
	case rsErrored:
		return st.rejected(s.storedError)
	}
	st.rsClose(s)
	if r := s.reader; r != nil && r.byob {
		reqs := r.readIntoRequests
		r.readIntoRequests = nil
		for _, rr := range reqs {
			rr.close(js.Undefined)
		}
	}
	p := s.controller.cancelSteps(reason)
	return st.then(p, func(js.Value) (js.Value, error) { return js.Undefined, nil }, nil)
}

// rsClose implements ReadableStreamClose.
func (st *streamsRT) rsClose(s *readableStream) {
	s.state = rsClosed
	r := s.reader
	if r == nil {
		return
	}
	r.closed.resolve(js.Undefined)
	if !r.byob {
		reqs := r.readRequests
		r.readRequests = nil
		for _, rr := range reqs {
			rr.close()
		}
	}
}

// rsError implements ReadableStreamError.
func (st *streamsRT) rsError(s *readableStream, e js.Value) {
	s.state = rsErrored
	s.storedError = e
	r := s.reader
	if r == nil {
		return
	}
	r.closed.reject(e)
	st.markHandled(r.closed.p)
	if !r.byob {
		st.defaultReaderErrorReadRequests(r, e)
	} else {
		st.byobReaderErrorReadIntoRequests(r, e)
	}
}

func (st *streamsRT) addReadRequest(s *readableStream, rr *readRequest) {
	r := s.reader
	if len(r.readRequests) >= streamMaxQueue {
		rr.err(st.rangeError("Too many pending read requests."))
		return
	}
	r.readRequests = append(r.readRequests, rr)
}

func (st *streamsRT) fulfillReadRequest(s *readableStream, chunk js.Value, done bool) {
	r := s.reader
	rr := r.readRequests[0]
	r.readRequests[0] = nil
	r.readRequests = r.readRequests[1:]
	if done {
		rr.close()
	} else {
		rr.chunk(chunk)
	}
}

func numReadRequests(s *readableStream) int {
	if s.reader == nil || s.reader.byob {
		return 0
	}
	return len(s.reader.readRequests)
}

func hasDefaultReader(s *readableStream) bool { return s.reader != nil && !s.reader.byob }
func hasBYOBReader(s *readableStream) bool    { return s.reader != nil && s.reader.byob }

// ---------------------------------------------------------------------------
// Readers

func (st *streamsRT) readerGenericInitialize(r *rsReader, s *readableStream) {
	r.stream = s
	s.reader = r
	switch s.state {
	case rsReadable:
		r.closed = st.newDeferred()
	case rsClosed:
		r.closed = st.resolvedDeferred(js.Undefined)
	default:
		r.closed = st.rejectedDeferred(s.storedError)
		st.markHandled(r.closed.p)
	}
}

func (st *streamsRT) readerGenericRelease(r *rsReader) {
	s := r.stream
	e := st.typeError("Releasing reader: the reader's lock was released.")
	if s.state == rsReadable {
		r.closed.reject(e)
	} else {
		r.closed = st.rejectedDeferred(e)
	}
	st.markHandled(r.closed.p)
	s.controller.releaseSteps()
	s.reader = nil
	r.stream = nil
}

// acquireDefaultReader implements AcquireReadableStreamDefaultReader.
func (st *streamsRT) acquireDefaultReader(s *readableStream) (*rsReader, error) {
	r := &rsReader{st: st}
	if err := st.setUpDefaultReader(r, s); err != nil {
		return nil, err
	}
	r.obj = st.rt.NewHostObject(st.defReaderCl.JS, r)
	return r, nil
}

func (st *streamsRT) setUpDefaultReader(r *rsReader, s *readableStream) error {
	if s.locked() {
		return st.throwV(st.typeError("ReadableStreamDefaultReader constructor can only accept readable streams that are not yet locked to a reader"))
	}
	st.readerGenericInitialize(r, s)
	r.readRequests = nil
	return nil
}

// defaultReaderRead implements ReadableStreamDefaultReaderRead.
func (st *streamsRT) defaultReaderRead(r *rsReader, rr *readRequest) {
	s := r.stream
	s.disturbed = true
	switch s.state {
	case rsClosed:
		rr.close()
	case rsErrored:
		rr.err(s.storedError)
	default:
		s.controller.pullSteps(rr)
	}
}

func (st *streamsRT) defaultReaderRelease(r *rsReader) {
	st.readerGenericRelease(r)
	st.defaultReaderErrorReadRequests(r, st.typeError("Releasing reader: the reader's lock was released."))
}

func (st *streamsRT) defaultReaderErrorReadRequests(r *rsReader, e js.Value) {
	reqs := r.readRequests
	r.readRequests = nil
	for _, rr := range reqs {
		rr.err(e)
	}
}

// promiseReadRequest is the read request of reader.read().
func (st *streamsRT) promiseReadRequest() (*deferred, *readRequest) {
	d := st.newDeferred()
	return d, &readRequest{
		chunk: func(v js.Value) { d.resolve(st.iterResult(v, false)) },
		close: func() { d.resolve(st.iterResult(js.Undefined, true)) },
		err:   func(e js.Value) { d.reject(e) },
	}
}

// ---------------------------------------------------------------------------
// ReadableStreamDefaultController

type rsDefaultController struct {
	st             *streamsRT
	obj            *js.Object
	stream         *readableStream
	queue          sizedQueue
	started        bool
	closeRequested bool
	pullAgain      bool
	pulling        bool
	hwm            float64
	size           sizeAlgo
	pull           func() *js.Object
	cancel         func(reason js.Value) *js.Object
}

func (c *rsDefaultController) callPullIfNeeded() {
	st := c.st
	if !c.shouldCallPull() {
		return
	}
	if c.pulling {
		c.pullAgain = true
		return
	}
	c.pulling = true
	p := c.pull()
	st.upon(p, func(js.Value) {
		c.pulling = false
		if c.pullAgain {
			c.pullAgain = false
			c.callPullIfNeeded()
		}
	}, func(e js.Value) {
		c.error(e)
	})
}

func (c *rsDefaultController) shouldCallPull() bool {
	s := c.stream
	if !c.canCloseOrEnqueue() || !c.started {
		return false
	}
	if s.locked() && numReadRequests(s) > 0 {
		return true
	}
	d, ok := c.desiredSize()
	return ok && d > 0
}

func (c *rsDefaultController) clearAlgorithms() {
	c.pull = nil
	c.cancel = nil
	c.size = nil
}

func (c *rsDefaultController) close() {
	if !c.canCloseOrEnqueue() {
		return
	}
	c.closeRequested = true
	if c.queue.empty() {
		c.clearAlgorithms()
		c.st.rsClose(c.stream)
	}
}

// enqueue implements ReadableStreamDefaultControllerEnqueue.
func (c *rsDefaultController) enqueue(chunk js.Value) error {
	st := c.st
	if !c.canCloseOrEnqueue() {
		return nil
	}
	s := c.stream
	if s.locked() && numReadRequests(s) > 0 {
		st.fulfillReadRequest(s, chunk, false)
	} else {
		size, err := c.size(chunk)
		if err != nil {
			v := st.thrown(err)
			c.error(v)
			return st.throwV(v)
		}
		if err := st.enqueueValue(&c.queue, chunk, size); err != nil {
			v := st.thrown(err)
			c.error(v)
			return st.throwV(v)
		}
	}
	c.callPullIfNeeded()
	return nil
}

func (c *rsDefaultController) error(e js.Value) {
	s := c.stream
	if s.state != rsReadable {
		return
	}
	c.queue.reset()
	c.clearAlgorithms()
	c.st.rsError(s, e)
}

func (c *rsDefaultController) desiredSize() (float64, bool) {
	switch c.stream.state {
	case rsErrored:
		return 0, false
	case rsClosed:
		return 0, true
	}
	return c.hwm - c.queue.total, true
}

func (c *rsDefaultController) hasBackpressure() bool { return !c.shouldCallPull() }

func (c *rsDefaultController) canCloseOrEnqueue() bool {
	return !c.closeRequested && c.stream.state == rsReadable
}

func (c *rsDefaultController) cancelSteps(reason js.Value) *js.Object {
	c.queue.reset()
	var p *js.Object
	if c.cancel != nil {
		p = c.cancel(reason)
	} else {
		p = c.st.resolved(js.Undefined)
	}
	c.clearAlgorithms()
	return p
}

func (c *rsDefaultController) pullSteps(rr *readRequest) {
	s := c.stream
	if !c.queue.empty() {
		chunk := c.queue.dequeueValue()
		if c.closeRequested && c.queue.empty() {
			c.clearAlgorithms()
			c.st.rsClose(s)
		} else {
			c.callPullIfNeeded()
		}
		rr.chunk(chunk)
		return
	}
	c.st.addReadRequest(s, rr)
	c.callPullIfNeeded()
}

func (c *rsDefaultController) releaseSteps() {}

// setUpDefaultController implements SetUpReadableStreamDefaultController.
func (st *streamsRT) setUpDefaultController(s *readableStream, c *rsDefaultController,
	start func() (js.Value, error), pull func() *js.Object, cancel func(js.Value) *js.Object,
	hwm float64, size sizeAlgo) error {
	c.st = st
	c.stream = s
	c.queue.reset()
	c.started, c.closeRequested, c.pullAgain, c.pulling = false, false, false, false
	c.size = size
	c.hwm = hwm
	c.pull = pull
	c.cancel = cancel
	if c.obj == nil {
		c.obj = st.rt.NewHostObject(st.defCtrlCl.JS, c)
	}
	s.controller = c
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
		c.callPullIfNeeded()
	}, func(r js.Value) {
		c.error(r)
	})
	return nil
}

// createReadableStream implements CreateReadableStream.
func (st *streamsRT) createReadableStream(start func() (js.Value, error), pull func() *js.Object,
	cancel func(js.Value) *js.Object, hwm float64, size sizeAlgo) *readableStream {
	s := &readableStream{}
	st.newStreamObject(s)
	initReadable(s)
	if size == nil {
		size = func(js.Value) (float64, error) { return 1, nil }
	}
	if pull == nil {
		pull = func() *js.Object { return st.resolved(js.Undefined) }
	}
	if cancel == nil {
		cancel = func(js.Value) *js.Object { return st.resolved(js.Undefined) }
	}
	c := &rsDefaultController{}
	st.must(st.setUpDefaultController(s, c, start, pull, cancel, hwm, size))
	return s
}

// setUpDefaultControllerFromSource implements
// SetUpReadableStreamDefaultControllerFromUnderlyingSource.
func (st *streamsRT) setUpDefaultControllerFromSource(s *readableStream, src js.Value, d *sourceDict, hwm float64, size sizeAlgo) error {
	c := &rsDefaultController{st: st}
	c.obj = st.rt.NewHostObject(st.defCtrlCl.JS, c)
	var start func() (js.Value, error)
	pull := func() *js.Object { return st.resolved(js.Undefined) }
	cancel := func(js.Value) *js.Object { return st.resolved(js.Undefined) }
	if !d.start.IsUndefined() {
		fn := d.start
		start = func() (js.Value, error) { return st.rt.Call(fn, src, c.obj.Value()) }
	}
	if !d.pull.IsUndefined() {
		fn := d.pull
		pull = func() *js.Object { return st.promiseCall(fn, src, c.obj.Value()) }
	}
	if !d.cancel.IsUndefined() {
		fn := d.cancel
		cancel = func(r js.Value) *js.Object { return st.promiseCall(fn, src, r) }
	}
	return st.setUpDefaultController(s, c, start, pull, cancel, hwm, size)
}

// sourceDict is a converted UnderlyingSource dictionary.
type sourceDict struct {
	autoAllocate    float64
	hasAutoAllocate bool
	cancel          js.Value
	pull            js.Value
	start           js.Value
	bytes           bool
	hasType         bool
}

func (st *streamsRT) readSourceDict(v js.Value) (*sourceDict, error) {
	d := &sourceDict{cancel: js.Undefined, pull: js.Undefined, start: js.Undefined}
	o, err := st.dictObject(v, "UnderlyingSource")
	if err != nil || o == nil {
		return d, err
	}
	a, err := st.get(o, "autoAllocateChunkSize")
	if err != nil {
		return d, err
	}
	if !a.IsUndefined() {
		f, err := st.enforceRangeULL(a)
		if err != nil {
			return d, err
		}
		d.autoAllocate, d.hasAutoAllocate = f, true
	}
	if d.cancel, err = st.callbackMember(o, "cancel", "UnderlyingSource"); err != nil {
		return d, err
	}
	if d.pull, err = st.callbackMember(o, "pull", "UnderlyingSource"); err != nil {
		return d, err
	}
	if d.start, err = st.callbackMember(o, "start", "UnderlyingSource"); err != nil {
		return d, err
	}
	t, err := st.get(o, "type")
	if err != nil {
		return d, err
	}
	if !t.IsUndefined() {
		ts, err := st.rt.ToString(t)
		if err != nil {
			return d, err
		}
		if ts != "bytes" {
			return d, TypeErr("Failed to read the 'type' property from 'UnderlyingSource': The provided value '%s' is not a valid enum value of type ReadableStreamType.", ts)
		}
		d.bytes, d.hasType = true, true
	}
	return d, nil
}

// ---------------------------------------------------------------------------
// Tee

// rsTee implements ReadableStreamTee.
func (st *streamsRT) rsTee(s *readableStream, cloneForBranch2 bool) (*readableStream, *readableStream, error) {
	if _, ok := s.controller.(*rbController); ok {
		return st.byteTee(s)
	}
	return st.defaultTee(s, cloneForBranch2)
}

func (st *streamsRT) defaultTee(s *readableStream, cloneForBranch2 bool) (*readableStream, *readableStream, error) {
	reader, err := st.acquireDefaultReader(s)
	if err != nil {
		return nil, nil, err
	}
	reading, readAgain := false, false
	canceled1, canceled2 := false, false
	reason1, reason2 := js.Undefined, js.Undefined
	var branch1, branch2 *readableStream
	cancelPromise := st.newDeferred()
	ctrl := func(b *readableStream) *rsDefaultController { return b.controller.(*rsDefaultController) }
	var pull func() *js.Object
	pull = func() *js.Object {
		if reading {
			readAgain = true
			return st.resolved(js.Undefined)
		}
		reading = true
		rr := &readRequest{
			chunk: func(chunk js.Value) {
				st.microtask(func() {
					readAgain = false
					chunk1, chunk2 := chunk, chunk
					if !canceled2 && cloneForBranch2 {
						cl, err := st.structuredClone(chunk2)
						if err != nil {
							e := st.thrown(err)
							ctrl(branch1).error(e)
							ctrl(branch2).error(e)
							cancelPromise.resolve(st.rsCancel(s, e).Value())
							return
						}
						chunk2 = cl
					}
					if !canceled1 {
						ctrl(branch1).enqueue(chunk1)
					}
					if !canceled2 {
						ctrl(branch2).enqueue(chunk2)
					}
					reading = false
					if readAgain {
						pull()
					}
				})
			},
			close: func() {
				reading = false
				if !canceled1 {
					ctrl(branch1).close()
				}
				if !canceled2 {
					ctrl(branch2).close()
				}
				if !canceled1 || !canceled2 {
					cancelPromise.resolve(js.Undefined)
				}
			},
			err: func(js.Value) { reading = false },
		}
		st.defaultReaderRead(reader, rr)
		return st.resolved(js.Undefined)
	}
	cancel1 := func(reason js.Value) *js.Object {
		canceled1 = true
		reason1 = reason
		if canceled2 {
			composite := st.rt.NewArray(reason1, reason2).Value()
			cancelPromise.resolve(st.rsCancel(s, composite).Value())
		}
		return cancelPromise.p
	}
	cancel2 := func(reason js.Value) *js.Object {
		canceled2 = true
		reason2 = reason
		if canceled1 {
			composite := st.rt.NewArray(reason1, reason2).Value()
			cancelPromise.resolve(st.rsCancel(s, composite).Value())
		}
		return cancelPromise.p
	}
	branch1 = st.createReadableStream(nil, pull, cancel1, 1, nil)
	branch2 = st.createReadableStream(nil, pull, cancel2, 1, nil)
	st.upon(reader.closed.p, nil, func(r js.Value) {
		ctrl(branch1).error(r)
		ctrl(branch2).error(r)
		if !canceled1 || !canceled2 {
			cancelPromise.resolve(js.Undefined)
		}
	})
	return branch1, branch2, nil
}

// structuredClone clones a chunk (tee with cloneForBranch2).
func (st *streamsRT) structuredClone(v js.Value) (js.Value, error) {
	s, err := st.w.serialize(v)
	if err != nil {
		return js.Undefined, err
	}
	return st.w.deserialize(s), nil
}

// ---------------------------------------------------------------------------
// ReadableStream.from

// asyncIterRecord is an iterator record for GetIterator(obj, async); a
// sync iterator is wrapped as by CreateAsyncFromSyncIterator.
type asyncIterRecord struct {
	iter js.Value
	next js.Value
	sync bool
}

func (st *streamsRT) getMethod(v js.Value, key js.PropertyKey) (js.Value, error) {
	o, err := st.rt.ToObject(v)
	if err != nil {
		return js.Undefined, err
	}
	m, err := o.GetKey(st.rt, key)
	if err != nil || m.IsNullish() {
		return js.Undefined, err
	}
	if !m.IsCallable() {
		return js.Undefined, TypeErr("%s is not a function", st.rt.ToGoString(m))
	}
	return m, nil
}

func (st *streamsRT) getAsyncIterator(v js.Value) (*asyncIterRecord, error) {
	m, err := st.getMethod(v, js.SymKey(js.SymAsyncIterator))
	if err != nil {
		return nil, err
	}
	sync := false
	if m.IsUndefined() {
		m, err = st.getMethod(v, js.SymKey(js.SymIterator))
		if err != nil {
			return nil, err
		}
		if m.IsUndefined() {
			return nil, TypeErr("Failed to execute 'from' on 'ReadableStream': The provided value is not iterable.")
		}
		sync = true
	}
	it, err := st.rt.Call(m, v)
	if err != nil {
		return nil, err
	}
	if !it.IsObject() {
		return nil, TypeErr("The iterator method returned a non-object.")
	}
	next, err := it.Object().Get(st.rt, "next")
	if err != nil {
		return nil, err
	}
	return &asyncIterRecord{iter: it, next: next, sync: sync}, nil
}

// syncContinuation implements AsyncFromSyncIteratorContinuation.
func (st *streamsRT) syncContinuation(rec *asyncIterRecord, result js.Value, closeOnRejection bool) *js.Object {
	ro := result.Object()
	if ro == nil {
		return st.rejected(st.typeError("Iterator result %s is not an object", st.rt.ToGoString(result)))
	}
	dv, err := ro.Get(st.rt, "done")
	if err != nil {
		return st.rejected(st.thrown(err))
	}
	done := st.rt.ToBoolean(dv)
	value, err := ro.Get(st.rt, "value")
	if err != nil {
		return st.rejected(st.thrown(err))
	}
	// PromiseResolve(%Promise%, value)
	var wrapper *js.Object
	if vo := value.Object(); vo != nil {
		if s, _ := st.rt.PromiseState(vo); s != "" {
			ctor, err := vo.Get(st.rt, "constructor")
			if err != nil {
				if !done && closeOnRejection {
					st.iteratorClose(rec)
				}
				return st.rejected(st.thrown(err))
			}
			if o := ctor.Object(); o != nil && o == st.promiseCtor.Object() {
				wrapper = vo
			}
		}
	}
	if wrapper == nil {
		wrapper = st.resolved(value)
	}
	unwrap := func(v js.Value) (js.Value, error) { return st.iterResult(v, done), nil }
	var onR reaction
	if !done && closeOnRejection {
		onR = func(e js.Value) (js.Value, error) {
			st.iteratorClose(rec)
			return js.Undefined, st.throwV(e)
		}
	}
	return st.then(wrapper, unwrap, onR)
}

// iteratorClose calls iterator.return() ignoring its result (used for
// a throw completion, whose error wins).
func (st *streamsRT) iteratorClose(rec *asyncIterRecord) {
	m, err := st.getMethod(rec.iter, js.StrKey("return"))
	if err != nil || m.IsUndefined() {
		st.dropCatchable(err)
		return
	}
	_, err = st.rt.Call(m, rec.iter)
	st.dropCatchable(err)
}

// dropCatchable ignores a catchable error and re-raises an interrupt.
func (st *streamsRT) dropCatchable(err error) {
	if err != nil {
		st.thrown(err)
	}
}

// iterNext calls next() on the (async or wrapped sync) iterator and
// returns a promise for the iterator result.
func (st *streamsRT) iterNext(rec *asyncIterRecord) *js.Object {
	r, err := st.rt.Call(rec.next, rec.iter)
	if err != nil {
		return st.rejected(st.thrown(err))
	}
	if rec.sync {
		return st.syncContinuation(rec, r, true)
	}
	return st.resolved(r)
}

// iterReturn implements the cancel steps of ReadableStream.from.
func (st *streamsRT) iterReturn(rec *asyncIterRecord, reason js.Value) *js.Object {
	if rec.sync {
		// %AsyncFromSyncIteratorPrototype%.return
		m, err := st.getMethod(rec.iter, js.StrKey("return"))
		if err != nil {
			return st.rejected(st.thrown(err))
		}
		var p *js.Object
		if m.IsUndefined() {
			p = st.resolved(st.iterResult(reason, true))
		} else {
			r, err := st.rt.Call(m, rec.iter, reason)
			if err != nil {
				return st.rejected(st.thrown(err))
			}
			if !r.IsObject() {
				return st.rejected(st.typeError("The iterator's return() result is not an object."))
			}
			p = st.syncContinuation(rec, r, false)
		}
		return st.then(p, func(v js.Value) (js.Value, error) {
			if !v.IsObject() {
				return js.Undefined, st.throwV(st.typeError("The iterator's return() result is not an object."))
			}
			return js.Undefined, nil
		}, nil)
	}
	m, err := st.getMethod(rec.iter, js.StrKey("return"))
	if err != nil {
		return st.rejected(st.thrown(err))
	}
	if m.IsUndefined() {
		return st.resolved(js.Undefined)
	}
	r, err := st.rt.Call(m, rec.iter, reason)
	if err != nil {
		return st.rejected(st.thrown(err))
	}
	return st.then(st.resolved(r), func(v js.Value) (js.Value, error) {
		if !v.IsObject() {
			return js.Undefined, st.throwV(st.typeError("The iterator's return() result is not an object."))
		}
		return js.Undefined, nil
	}, nil)
}

// rsFromIterable implements ReadableStreamFromIterable.
func (st *streamsRT) rsFromIterable(v js.Value) (*readableStream, error) {
	rec, err := st.getAsyncIterator(v)
	if err != nil {
		return nil, err
	}
	var s *readableStream
	pull := func() *js.Object {
		next := st.iterNext(rec)
		return st.then(next, func(r js.Value) (js.Value, error) {
			ro := r.Object()
			if ro == nil {
				return js.Undefined, st.throwV(st.typeError("The promise returned by the iterator.next() method must fulfill with an object"))
			}
			dv, err := ro.Get(st.rt, "done")
			if err != nil {
				return js.Undefined, err
			}
			c := s.controller.(*rsDefaultController)
			if st.rt.ToBoolean(dv) {
				c.close()
				return js.Undefined, nil
			}
			value, err := ro.Get(st.rt, "value")
			if err != nil {
				return js.Undefined, err
			}
			c.enqueue(value)
			return js.Undefined, nil
		}, nil)
	}
	cancel := func(reason js.Value) *js.Object { return st.iterReturn(rec, reason) }
	s = st.createReadableStream(nil, pull, cancel, 0, nil)
	return s, nil
}

// ---------------------------------------------------------------------------
// Async iteration

type rsAsyncIter struct {
	reader        *rsReader
	preventCancel bool
	ongoing       *js.Object
	finished      bool
}

func (st *streamsRT) iterNextSteps(it *rsAsyncIter) *js.Object {
	if it.finished {
		return st.resolved(st.iterResult(js.Undefined, true))
	}
	// get the next iteration result
	d := st.newDeferred()
	ended := false
	r := it.reader
	rr := &readRequest{
		chunk: func(v js.Value) { d.resolve(v) },
		close: func() {
			st.defaultReaderRelease(r)
			ended = true
			d.resolve(js.Undefined)
		},
		err: func(e js.Value) {
			st.defaultReaderRelease(r)
			d.reject(e)
		},
	}
	if r.stream == nil {
		d.reject(st.typeError("The reader is released."))
	} else {
		st.defaultReaderRead(r, rr)
	}
	return st.then(d.p, func(v js.Value) (js.Value, error) {
		it.ongoing = nil
		if ended {
			it.finished = true
			return st.iterResult(js.Undefined, true), nil
		}
		return st.iterResult(v, false), nil
	}, func(e js.Value) (js.Value, error) {
		it.ongoing = nil
		it.finished = true
		return js.Undefined, st.throwV(e)
	})
}

func (st *streamsRT) iterReturnSteps(it *rsAsyncIter, value js.Value) *js.Object {
	if it.finished {
		return st.resolved(st.iterResult(value, true))
	}
	it.finished = true
	r := it.reader
	if r.stream == nil {
		return st.resolved(js.Undefined)
	}
	if !it.preventCancel {
		res := st.rsCancel(r.stream, value)
		st.defaultReaderRelease(r)
		return res
	}
	st.defaultReaderRelease(r)
	return st.resolved(js.Undefined)
}

func (st *streamsRT) newAsyncIterator(c *Call, s *readableStream, opts js.Value) js.Value {
	o, err := st.dictObject(opts, "ReadableStreamIteratorOptions")
	c.Check(err)
	preventCancel := false
	if o != nil {
		preventCancel = st.rt.ToBoolean(c.Get(o, "preventCancel"))
	}
	r, err := st.acquireDefaultReader(s)
	c.Check(err)
	it := &rsAsyncIter{reader: r, preventCancel: preventCancel}
	return st.rt.NewHostObject(st.iterCl.JS, it).Value()
}

// ---------------------------------------------------------------------------
// Bindings

func (st *streamsRT) installReadable() {
	w := st.w
	rs := w.DefineClass("ReadableStream", "", func(c *Call) js.Value {
		// IDL: strategy (a dictionary) converts before underlyingSource
		srcV := c.Arg(0)
		if srcV.IsUndefined() {
			srcV = js.Null
		} else if !srcV.IsObject() && !srcV.IsNull() {
			c.TypeError("Failed to construct 'ReadableStream': The provided value is not of type 'object'.")
		}
		strat, err := st.readStrategy(c.Arg(1))
		c.Check(err)
		d, err := st.readSourceDict(srcV)
		c.Check(err)
		s := &readableStream{st: st, obj: c.This.Object()}
		initReadable(s)
		c.This.Object().SetHost(s)
		if d.bytes {
			if !strat.size.IsUndefined() {
				c.RangeError("Failed to construct 'ReadableStream': The strategy for a byte stream cannot have a size function")
			}
			hwm, err := st.extractHWM(strat, 0)
			c.Check(err)
			c.Check(st.setUpByteControllerFromSource(s, srcV, d, hwm))
		} else {
			hwm, err := st.extractHWM(strat, 1)
			c.Check(err)
			c.Check(st.setUpDefaultControllerFromSource(s, srcV, d, hwm, st.extractSize(strat)))
		}
		return js.Undefined
	}, 0)
	st.rsCl = rs
	sh := func(c *Call) *readableStream { return HostAs[*readableStream](c) }
	rs.Getter("locked", func(c *Call) js.Value { return Bool(sh(c).locked()) })
	rs.PromiseMethod("cancel", 0, func(c *Call) js.Value {
		s := sh(c)
		if s.locked() {
			return st.rejected(st.typeError("Failed to execute 'cancel' on 'ReadableStream': Cannot cancel a locked stream")).Value()
		}
		return st.rsCancel(s, c.Arg(0)).Value()
	})
	rs.Method("getReader", 0, func(c *Call) js.Value {
		s := sh(c)
		o, err := st.dictObject(c.Arg(0), "ReadableStreamGetReaderOptions")
		c.Check(err)
		byob := false
		if o != nil {
			m := c.Get(o, "mode")
			if !m.IsUndefined() {
				if ms := c.W.toStr(m); ms != "byob" {
					c.TypeError("Failed to read the 'mode' property from 'ReadableStreamGetReaderOptions': The provided value '%s' is not a valid enum value of type ReadableStreamReaderMode.", ms)
				}
				byob = true
			}
		}
		if byob {
			r, err := st.acquireBYOBReader(s)
			c.Check(err)
			return r.obj.Value()
		}
		r, err := st.acquireDefaultReader(s)
		c.Check(err)
		return r.obj.Value()
	})
	rs.Method("pipeThrough", 1, func(c *Call) js.Value {
		s := sh(c)
		c.Need(1)
		to, err := st.dictObject(c.Arg(0), "ReadableWritablePair")
		c.Check(err)
		if to == nil {
			c.TypeError("Failed to execute 'pipeThrough' on 'ReadableStream': parameter 1 is not of type 'ReadableWritablePair'.")
		}
		rv := c.Get(to, "readable")
		rd, ok := hostOf[*readableStream](rv)
		if !ok || !st.rsCl.Is(rv.Object()) {
			c.TypeError("Failed to execute 'pipeThrough' on 'ReadableStream': Failed to read the 'readable' property from 'ReadableWritablePair': The provided value is not of type 'ReadableStream'.")
		}
		wv := c.Get(to, "writable")
		ws, ok := hostOf[*writableStream](wv)
		if !ok || !st.wsCl.Is(wv.Object()) {
			c.TypeError("Failed to execute 'pipeThrough' on 'ReadableStream': Failed to read the 'writable' property from 'ReadableWritablePair': The provided value is not of type 'WritableStream'.")
		}
		opts, err := st.readPipeOptions(c.Arg(1))
		c.Check(err)
		if s.locked() {
			c.TypeError("Failed to execute 'pipeThrough' on 'ReadableStream': Cannot pipe a locked stream")
		}
		if ws.locked() {
			c.TypeError("Failed to execute 'pipeThrough' on 'ReadableStream': Cannot pipe to a locked stream")
		}
		p := st.pipeTo(s, ws, opts)
		st.markHandled(p)
		return rd.obj.Value()
	})
	rs.PromiseMethod("pipeTo", 1, func(c *Call) js.Value {
		s := sh(c)
		ws, ok := hostOf[*writableStream](c.Arg(0))
		if !ok || !st.wsCl.Is(c.Arg(0).Object()) {
			return st.rejected(st.typeError("Failed to execute 'pipeTo' on 'ReadableStream': parameter 1 is not of type 'WritableStream'.")).Value()
		}
		opts, err := st.readPipeOptions(c.Arg(1))
		if err != nil {
			return st.rejected(st.thrown(err)).Value()
		}
		if s.locked() {
			return st.rejected(st.typeError("Failed to execute 'pipeTo' on 'ReadableStream': Cannot pipe a locked stream")).Value()
		}
		if ws.locked() {
			return st.rejected(st.typeError("Failed to execute 'pipeTo' on 'ReadableStream': Cannot pipe to a locked stream")).Value()
		}
		return st.pipeTo(s, ws, opts).Value()
	})
	rs.Method("tee", 0, func(c *Call) js.Value {
		b1, b2, err := st.rsTee(sh(c), false)
		c.Check(err)
		return st.rt.NewArray(b1.obj.Value(), b2.obj.Value()).Value()
	})
	rs.Method("values", 0, func(c *Call) js.Value {
		return st.newAsyncIterator(c, sh(c), c.Arg(0))
	})
	if vv, err := rs.Proto().Get(st.rt, "values"); err == nil {
		rs.Proto().SetKey(st.rt, js.SymKey(js.SymAsyncIterator), vv)
	}
	rs.Static("from", 1, func(c *Call) js.Value {
		s, err := st.rsFromIterable(c.Arg(0))
		c.Check(err)
		return s.obj.Value()
	})

	// async iterator prototype
	it := w.HiddenClass("ReadableStream AsyncIterator", "")
	it.NoBrand = true
	st.iterCl = it
	proto := it.Proto()
	proto.Delete(st.rt, "constructor")
	if aip, err := st.binCall("asyncIterProto"); err == nil && aip.IsObject() {
		proto.SetPrototype(aip.Object())
	}
	iterOf := func(c *Call) *rsAsyncIter {
		o := c.This.Object()
		if o == nil || !it.JS.InstanceOf(o) {
			return nil
		}
		x, _ := o.Host().(*rsAsyncIter)
		return x
	}
	it.Method("next", 0, func(c *Call) js.Value {
		x := iterOf(c)
		if x == nil {
			return st.rejected(st.typeError("Illegal invocation")).Value()
		}
		if x.ongoing != nil {
			step := func(js.Value) (js.Value, error) { return st.iterNextSteps(x).Value(), nil }
			x.ongoing = st.then(x.ongoing, step, step)
		} else {
			x.ongoing = st.iterNextSteps(x)
		}
		return x.ongoing.Value()
	})
	it.MethodOptArgs("return", 1, func(c *Call) js.Value {
		x := iterOf(c)
		if x == nil {
			return st.rejected(st.typeError("Illegal invocation")).Value()
		}
		value := c.Arg(0)
		var rp *js.Object
		if x.ongoing != nil {
			step := func(js.Value) (js.Value, error) { return st.iterReturnSteps(x, value).Value(), nil }
			rp = st.then(x.ongoing, step, step)
		} else {
			rp = st.iterReturnSteps(x, value)
		}
		x.ongoing = rp
		return st.then(rp, func(js.Value) (js.Value, error) { return st.iterResult(value, true), nil }, nil).Value()
	})

	// ReadableStreamDefaultReader
	dr := w.DefineClass("ReadableStreamDefaultReader", "", func(c *Call) js.Value {
		c.Need(1)
		s, ok := hostOf[*readableStream](c.Arg(0))
		if !ok {
			c.TypeError("Failed to construct 'ReadableStreamDefaultReader': parameter 1 is not of type 'ReadableStream'.")
		}
		r := &rsReader{st: st, obj: c.This.Object()}
		c.Check(st.setUpDefaultReader(r, s))
		c.This.Object().SetHost(r)
		return js.Undefined
	}, 1)
	st.defReaderCl = dr
	drh := func(c *Call) *rsReader {
		r := HostAs[*rsReader](c)
		if r.byob {
			c.TypeError("Illegal invocation")
		}
		return r
	}
	dr.PromiseGetter("closed", func(c *Call) js.Value { return drh(c).closed.p.Value() })
	dr.PromiseMethod("read", 0, func(c *Call) js.Value {
		r := drh(c)
		if r.stream == nil {
			return st.rejected(st.typeError("Failed to execute 'read' on 'ReadableStreamDefaultReader': This readable stream reader has been released and cannot be used to read from its previous owner stream")).Value()
		}
		d, rr := st.promiseReadRequest()
		st.defaultReaderRead(r, rr)
		return d.p.Value()
	})
	dr.Method("releaseLock", 0, func(c *Call) js.Value {
		r := drh(c)
		if r.stream != nil {
			st.defaultReaderRelease(r)
		}
		return js.Undefined
	})
	dr.PromiseMethod("cancel", 0, func(c *Call) js.Value {
		r := drh(c)
		if r.stream == nil {
			return st.rejected(st.typeError("Failed to execute 'cancel' on 'ReadableStreamDefaultReader': This readable stream reader has been released and cannot be used to cancel its previous owner stream")).Value()
		}
		return st.rsCancel(r.stream, c.Arg(0)).Value()
	})

	// ReadableStreamDefaultController
	dc := w.DefineClass("ReadableStreamDefaultController", "", nil, 0)
	st.defCtrlCl = dc
	dch := func(c *Call) *rsDefaultController { return HostAs[*rsDefaultController](c) }
	dc.Getter("desiredSize", func(c *Call) js.Value {
		d, ok := dch(c).desiredSize()
		if !ok {
			return js.Null
		}
		return Num(d)
	})
	dc.Method("close", 0, func(c *Call) js.Value {
		ct := dch(c)
		if !ct.canCloseOrEnqueue() {
			c.TypeError("Failed to execute 'close' on 'ReadableStreamDefaultController': The stream is not in a state that permits close")
		}
		ct.close()
		return js.Undefined
	})
	dc.Method("enqueue", 0, func(c *Call) js.Value {
		ct := dch(c)
		if !ct.canCloseOrEnqueue() {
			c.TypeError("Failed to execute 'enqueue' on 'ReadableStreamDefaultController': Cannot enqueue a chunk into a readable stream that is closed or has been requested to be closed")
		}
		c.Check(ct.enqueue(c.Arg(0)))
		return js.Undefined
	})
	dc.Method("error", 0, func(c *Call) js.Value {
		dch(c).error(c.Arg(0))
		return js.Undefined
	})
}

// hostOf returns v's host value as T.
func hostOf[T any](v js.Value) (T, bool) {
	var zero T
	o := v.Object()
	if o == nil {
		return zero, false
	}
	h, ok := o.Host().(T)
	return h, ok
}
