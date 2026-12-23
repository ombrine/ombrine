package webapi

// ReadableByteStreamController, ReadableStreamBYOBRequest,
// ReadableStreamBYOBReader and the byte-stream tee (Streams Standard
// §4.7-4.10). Buffers move between the queue, pull-into descriptors and
// script by TransferArrayBuffer (js DetachArrayBuffer + NewArrayBuffer,
// no copies); bytes are copied only into the caller's BYOB buffer.

import (
	"browser/js"
)

const (
	readerNone = iota
	readerDefault
	readerBYOB
)

type pullIntoDescriptor struct {
	buffer        *js.Object
	bufferByteLen int
	byteOffset    int
	byteLength    int
	bytesFilled   int
	minimumFill   int
	elementSize   int
	viewKind      int // js.TypedArrayKind or kindDataView
	readerType    int
}

type rbController struct {
	st               *streamsRT
	obj              *js.Object
	stream           *readableStream
	queue            sizedQueue // entries use buf/byteOff/byteLen; total counts bytes
	started          bool
	closeRequested   bool
	pullAgain        bool
	pulling          bool
	hwm              float64
	autoAllocate     float64 // 0: undefined
	pendingPullIntos []*pullIntoDescriptor
	byobRequest      *byobRequest
	pull             func() *js.Object
	cancel           func(reason js.Value) *js.Object
}

type byobRequest struct {
	obj        *js.Object
	controller *rbController // nil once invalidated
	view       js.Value      // null once invalidated
}

func (c *rbController) callPullIfNeeded() {
	if !c.shouldCallPull() {
		return
	}
	if c.pulling {
		c.pullAgain = true
		return
	}
	c.pulling = true
	p := c.pull()
	c.st.upon(p, func(js.Value) {
		c.pulling = false
		if c.pullAgain {
			c.pullAgain = false
			c.callPullIfNeeded()
		}
	}, func(e js.Value) { c.error(e) })
}

func (c *rbController) shouldCallPull() bool {
	s := c.stream
	if s.state != rsReadable || c.closeRequested || !c.started {
		return false
	}
	if hasDefaultReader(s) && numReadRequests(s) > 0 {
		return true
	}
	if hasBYOBReader(s) && len(s.reader.readIntoRequests) > 0 {
		return true
	}
	d, ok := c.desiredSize()
	return ok && d > 0
}

func (c *rbController) clearAlgorithms() {
	c.pull = nil
	c.cancel = nil
}

func (c *rbController) clearPendingPullIntos() {
	c.invalidateBYOBRequest()
	c.pendingPullIntos = nil
}

func (c *rbController) close() error {
	st := c.st
	s := c.stream
	if c.closeRequested || s.state != rsReadable {
		return nil
	}
	if c.queue.total > 0 {
		c.closeRequested = true
		return nil
	}
	if len(c.pendingPullIntos) > 0 {
		first := c.pendingPullIntos[0]
		if first.bytesFilled%first.elementSize != 0 {
			e := st.typeError("Insufficient bytes to fill elements in the given buffer")
			c.error(e)
			return st.throwV(e)
		}
	}
	c.clearAlgorithms()
	st.rsClose(s)
	return nil
}

func (c *rbController) commitPullIntoDescriptor(pid *pullIntoDescriptor) {
	st := c.st
	s := c.stream
	done := false
	if s.state == rsClosed {
		done = true
	}
	filled := c.convertPullIntoDescriptor(pid)
	if pid.readerType == readerDefault {
		st.fulfillReadRequest(s, filled, done)
	} else {
		st.fulfillReadIntoRequest(s, filled, done)
	}
}

func (c *rbController) convertPullIntoDescriptor(pid *pullIntoDescriptor) js.Value {
	st := c.st
	buf, err := st.transferAB(pid.buffer)
	st.must(err)
	return st.makeView(pid.viewKind, buf, pid.byteOffset, pid.bytesFilled/pid.elementSize)
}

// enqueue implements ReadableByteStreamControllerEnqueue.
func (c *rbController) enqueue(chunk viewInfo) error {
	st := c.st
	s := c.stream
	if c.closeRequested || s.state != rsReadable {
		return nil
	}
	if st.isDetached(chunk.buf) {
		return st.throwV(st.typeError("chunk's buffer is detached and so cannot be enqueued"))
	}
	transferred, err := st.transferAB(chunk.buf)
	if err != nil {
		return err
	}
	if len(c.pendingPullIntos) > 0 {
		first := c.pendingPullIntos[0]
		if st.isDetached(first.buffer) {
			return st.throwV(st.typeError("The BYOB request's buffer has been detached and so cannot be filled with an enqueued chunk"))
		}
		c.invalidateBYOBRequest()
		nb, err := st.transferAB(first.buffer)
		if err != nil {
			return err
		}
		first.buffer = nb
		if first.readerType == readerNone {
			if err := c.enqueueDetachedPullIntoToQueue(first); err != nil {
				return err
			}
		}
	}
	switch {
	case hasDefaultReader(s):
		c.processReadRequestsUsingQueue()
		if numReadRequests(s) == 0 {
			if err := c.enqueueChunkToQueue(transferred, chunk.byteOff, chunk.byteLen); err != nil {
				return err
			}
		} else {
			if len(c.pendingPullIntos) > 0 {
				c.shiftPendingPullInto()
			}
			view := st.newU8(transferred, chunk.byteOff, chunk.byteLen)
			st.fulfillReadRequest(s, view, false)
		}
	case hasBYOBReader(s):
		if err := c.enqueueChunkToQueue(transferred, chunk.byteOff, chunk.byteLen); err != nil {
			return err
		}
		for _, pid := range c.processPullIntoDescriptorsUsingQueue() {
			c.commitPullIntoDescriptor(pid)
		}
	default:
		if err := c.enqueueChunkToQueue(transferred, chunk.byteOff, chunk.byteLen); err != nil {
			return err
		}
	}
	c.callPullIfNeeded()
	return nil
}

func (c *rbController) enqueueChunkToQueue(buf *js.Object, off, n int) error {
	if len(c.queue.q) >= streamMaxQueue {
		e := c.st.rangeError("Stream queue limit exceeded.")
		c.error(e)
		return c.st.throwV(e)
	}
	c.queue.q = append(c.queue.q, queueEntry{buf: buf, byteOff: off, byteLen: n})
	c.queue.total += float64(n)
	return nil
}

func (c *rbController) enqueueClonedChunkToQueue(buf *js.Object, off, n int) error {
	cl, err := c.st.cloneAB(buf, off, n)
	if err != nil {
		v := c.st.thrown(err)
		c.error(v)
		return c.st.throwV(v)
	}
	return c.enqueueChunkToQueue(cl, 0, n)
}

func (c *rbController) enqueueDetachedPullIntoToQueue(pid *pullIntoDescriptor) error {
	if pid.bytesFilled > 0 {
		if err := c.enqueueClonedChunkToQueue(pid.buffer, pid.byteOffset, pid.bytesFilled); err != nil {
			return err
		}
	}
	c.shiftPendingPullInto()
	return nil
}

func (c *rbController) error(e js.Value) {
	s := c.stream
	if s.state != rsReadable {
		return
	}
	c.clearPendingPullIntos()
	c.queue.reset()
	c.clearAlgorithms()
	c.st.rsError(s, e)
}

func (c *rbController) fillHeadPullIntoDescriptor(size int, pid *pullIntoDescriptor) {
	pid.bytesFilled += size
}

func (c *rbController) fillPullIntoDescriptorFromQueue(pid *pullIntoDescriptor) bool {
	st := c.st
	maxBytesToCopy := int(c.queue.total)
	if r := pid.byteLength - pid.bytesFilled; r < maxBytesToCopy {
		maxBytesToCopy = r
	}
	maxBytesFilled := pid.bytesFilled + maxBytesToCopy
	totalBytesToCopyRemaining := maxBytesToCopy
	ready := false
	remainder := maxBytesFilled % pid.elementSize
	maxAligned := maxBytesFilled - remainder
	if maxAligned >= pid.minimumFill {
		totalBytesToCopyRemaining = maxAligned - pid.bytesFilled
		ready = true
	}
	for totalBytesToCopyRemaining > 0 && len(c.queue.q) > 0 {
		head := &c.queue.q[0]
		bytesToCopy := totalBytesToCopyRemaining
		if head.byteLen < bytesToCopy {
			bytesToCopy = head.byteLen
		}
		destStart := pid.byteOffset + pid.bytesFilled
		st.copyBytes(pid.buffer, destStart, head.buf, head.byteOff, bytesToCopy)
		if head.byteLen == bytesToCopy {
			c.queue.q[0] = queueEntry{}
			c.queue.q = c.queue.q[1:]
		} else {
			head.byteOff += bytesToCopy
			head.byteLen -= bytesToCopy
		}
		c.queue.total -= float64(bytesToCopy)
		c.fillHeadPullIntoDescriptor(bytesToCopy, pid)
		totalBytesToCopyRemaining -= bytesToCopy
	}
	return ready
}

func (c *rbController) fillReadRequestFromQueue(rr *readRequest) {
	e := c.queue.q[0]
	c.queue.q[0] = queueEntry{}
	c.queue.q = c.queue.q[1:]
	c.queue.total -= float64(e.byteLen)
	c.handleQueueDrain()
	rr.chunk(c.st.newU8(e.buf, e.byteOff, e.byteLen))
}

func (c *rbController) getBYOBRequest() *byobRequest {
	st := c.st
	if c.byobRequest == nil && len(c.pendingPullIntos) > 0 {
		first := c.pendingPullIntos[0]
		view := st.newU8(first.buffer, first.byteOffset+first.bytesFilled, first.byteLength-first.bytesFilled)
		br := &byobRequest{controller: c, view: view}
		br.obj = st.rt.NewHostObject(st.byobReqCl.JS, br)
		c.byobRequest = br
	}
	return c.byobRequest
}

func (c *rbController) desiredSize() (float64, bool) {
	switch c.stream.state {
	case rsErrored:
		return 0, false
	case rsClosed:
		return 0, true
	}
	return c.hwm - c.queue.total, true
}

func (c *rbController) handleQueueDrain() {
	if c.queue.total == 0 && c.closeRequested {
		c.clearAlgorithms()
		c.st.rsClose(c.stream)
	} else {
		c.callPullIfNeeded()
	}
}

func (c *rbController) invalidateBYOBRequest() {
	if c.byobRequest == nil {
		return
	}
	c.byobRequest.controller = nil
	c.byobRequest.view = js.Null
	c.byobRequest = nil
}

func (c *rbController) processPullIntoDescriptorsUsingQueue() []*pullIntoDescriptor {
	var filled []*pullIntoDescriptor
	for len(c.pendingPullIntos) > 0 {
		if c.queue.total == 0 {
			break
		}
		pid := c.pendingPullIntos[0]
		if c.fillPullIntoDescriptorFromQueue(pid) {
			c.shiftPendingPullInto()
			filled = append(filled, pid)
		} else {
			break // the queue is drained
		}
	}
	return filled
}

func (c *rbController) processReadRequestsUsingQueue() {
	r := c.stream.reader
	for len(r.readRequests) > 0 {
		if c.queue.total == 0 {
			return
		}
		rr := r.readRequests[0]
		r.readRequests[0] = nil
		r.readRequests = r.readRequests[1:]
		c.fillReadRequestFromQueue(rr)
	}
}

// pullInto implements ReadableByteStreamControllerPullInto.
func (c *rbController) pullInto(view viewInfo, min int, rir *readIntoRequest) {
	st := c.st
	s := c.stream
	elementSize := view.elementSize()
	minimumFill := min * elementSize
	buf, err := st.transferAB(view.buf)
	if err != nil {
		rir.err(st.thrown(err))
		return
	}
	pid := &pullIntoDescriptor{
		buffer: buf, bufferByteLen: st.abLen(buf), byteOffset: view.byteOff, byteLength: view.byteLen,
		minimumFill: minimumFill, elementSize: elementSize, viewKind: view.kind, readerType: readerBYOB,
	}
	if len(c.pendingPullIntos) > 0 {
		if !c.addPullInto(pid, rir) {
			return
		}
		st.addReadIntoRequest(s, rir)
		return
	}
	if s.state == rsClosed {
		rir.close(st.makeView(pid.viewKind, pid.buffer, pid.byteOffset, 0))
		return
	}
	if c.queue.total > 0 {
		if c.fillPullIntoDescriptorFromQueue(pid) {
			filled := c.convertPullIntoDescriptor(pid)
			c.handleQueueDrain()
			rir.chunk(filled)
			return
		}
		if c.closeRequested {
			e := st.typeError("Insufficient bytes to fill elements in the given buffer")
			c.error(e)
			rir.err(e)
			return
		}
	}
	if !c.addPullInto(pid, rir) {
		return
	}
	st.addReadIntoRequest(s, rir)
	c.callPullIfNeeded()
}

func (c *rbController) addPullInto(pid *pullIntoDescriptor, rir *readIntoRequest) bool {
	if len(c.pendingPullIntos) >= streamMaxQueue {
		rir.err(c.st.rangeError("Too many pending read requests."))
		return false
	}
	c.pendingPullIntos = append(c.pendingPullIntos, pid)
	return true
}

func (c *rbController) respond(bytesWritten float64) error {
	st := c.st
	first := c.pendingPullIntos[0]
	if c.stream.state == rsClosed {
		if bytesWritten != 0 {
			return st.throwV(st.typeError("bytesWritten must be 0 when calling respond() on a closed stream"))
		}
	} else {
		if bytesWritten == 0 {
			return st.throwV(st.typeError("bytesWritten must be greater than 0 when calling respond() on a readable stream"))
		}
		if float64(first.bytesFilled)+bytesWritten > float64(first.byteLength) {
			return st.throwV(st.rangeError("bytesWritten out of range"))
		}
	}
	nb, err := st.transferAB(first.buffer)
	if err != nil {
		return err
	}
	first.buffer = nb
	return c.respondInternal(int(bytesWritten))
}

func (c *rbController) respondInClosedState(first *pullIntoDescriptor) {
	if first.readerType == readerNone {
		c.shiftPendingPullInto()
	}
	s := c.stream
	if hasBYOBReader(s) {
		var filled []*pullIntoDescriptor
		for len(filled) < len(s.reader.readIntoRequests) && len(c.pendingPullIntos) > 0 {
			filled = append(filled, c.shiftPendingPullInto())
		}
		for _, pid := range filled {
			c.commitPullIntoDescriptor(pid)
		}
	}
}

func (c *rbController) respondInReadableState(bytesWritten int, pid *pullIntoDescriptor) error {
	c.fillHeadPullIntoDescriptor(bytesWritten, pid)
	if pid.readerType == readerNone {
		if err := c.enqueueDetachedPullIntoToQueue(pid); err != nil {
			return err
		}
		for _, f := range c.processPullIntoDescriptorsUsingQueue() {
			c.commitPullIntoDescriptor(f)
		}
		return nil
	}
	if pid.bytesFilled < pid.minimumFill {
		return nil
	}
	c.shiftPendingPullInto()
	remainder := pid.bytesFilled % pid.elementSize
	if remainder > 0 {
		end := pid.byteOffset + pid.bytesFilled
		if err := c.enqueueClonedChunkToQueue(pid.buffer, end-remainder, remainder); err != nil {
			return err
		}
	}
	pid.bytesFilled -= remainder
	filled := c.processPullIntoDescriptorsUsingQueue()
	c.commitPullIntoDescriptor(pid)
	for _, f := range filled {
		c.commitPullIntoDescriptor(f)
	}
	return nil
}

func (c *rbController) respondInternal(bytesWritten int) error {
	first := c.pendingPullIntos[0]
	c.invalidateBYOBRequest()
	if c.stream.state == rsClosed {
		c.respondInClosedState(first)
	} else if err := c.respondInReadableState(bytesWritten, first); err != nil {
		return err
	}
	c.callPullIfNeeded()
	return nil
}

func (c *rbController) respondWithNewView(view viewInfo) error {
	st := c.st
	first := c.pendingPullIntos[0]
	if c.stream.state == rsClosed {
		if view.byteLen != 0 {
			return st.throwV(st.typeError("The view's length must be 0 when calling respondWithNewView() on a closed stream"))
		}
	} else if view.byteLen == 0 {
		return st.throwV(st.typeError("The view's length must be greater than 0 when calling respondWithNewView() on a readable stream"))
	}
	if first.byteOffset+first.bytesFilled != view.byteOff {
		return st.throwV(st.rangeError("The region specified by view does not match byobRequest"))
	}
	if first.bufferByteLen != st.abLen(view.buf) {
		return st.throwV(st.rangeError("The buffer of view has different capacity than byobRequest"))
	}
	if first.bytesFilled+view.byteLen > first.byteLength {
		return st.throwV(st.rangeError("The region specified by view is larger than byobRequest"))
	}
	n := view.byteLen
	nb, err := st.transferAB(view.buf)
	if err != nil {
		return err
	}
	first.buffer = nb
	return c.respondInternal(n)
}

func (c *rbController) shiftPendingPullInto() *pullIntoDescriptor {
	d := c.pendingPullIntos[0]
	c.pendingPullIntos[0] = nil
	c.pendingPullIntos = c.pendingPullIntos[1:]
	return d
}

func (c *rbController) cancelSteps(reason js.Value) *js.Object {
	c.clearPendingPullIntos()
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

func (c *rbController) pullSteps(rr *readRequest) {
	st := c.st
	s := c.stream
	if c.queue.total > 0 {
		c.fillReadRequestFromQueue(rr)
		return
	}
	if c.autoAllocate > 0 {
		buf, err := st.newAB(c.autoAllocate)
		if err != nil {
			rr.err(st.thrown(err))
			return
		}
		n := int(c.autoAllocate)
		pid := &pullIntoDescriptor{buffer: buf, bufferByteLen: n, byteLength: n, minimumFill: 1,
			elementSize: 1, viewKind: int(js.TypedUint8), readerType: readerDefault}
		if len(c.pendingPullIntos) >= streamMaxQueue {
			rr.err(st.rangeError("Too many pending read requests."))
			return
		}
		c.pendingPullIntos = append(c.pendingPullIntos, pid)
	}
	st.addReadRequest(s, rr)
	c.callPullIfNeeded()
}

func (c *rbController) releaseSteps() {
	if len(c.pendingPullIntos) > 0 {
		first := c.pendingPullIntos[0]
		first.readerType = readerNone
		c.pendingPullIntos = []*pullIntoDescriptor{first}
	}
}

// setUpByteController implements SetUpReadableByteStreamController.
func (st *streamsRT) setUpByteController(s *readableStream, c *rbController, start func() (js.Value, error),
	pull func() *js.Object, cancel func(js.Value) *js.Object, hwm float64, autoAllocate float64) error {
	c.st = st
	c.stream = s
	c.pullAgain, c.pulling = false, false
	c.byobRequest = nil
	c.queue.reset()
	c.closeRequested, c.started = false, false
	c.hwm = hwm
	c.pull = pull
	c.cancel = cancel
	c.autoAllocate = autoAllocate
	c.pendingPullIntos = nil
	if c.obj == nil {
		c.obj = st.rt.NewHostObject(st.byteCtrlCl.JS, c)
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
	}, func(r js.Value) { c.error(r) })
	return nil
}

func (st *streamsRT) setUpByteControllerFromSource(s *readableStream, src js.Value, d *sourceDict, hwm float64) error {
	c := &rbController{st: st}
	c.obj = st.rt.NewHostObject(st.byteCtrlCl.JS, c)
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
	if d.hasAutoAllocate && d.autoAllocate == 0 {
		return TypeErr("Failed to construct 'ReadableStream': autoAllocateChunkSize must be greater than 0")
	}
	return st.setUpByteController(s, c, start, pull, cancel, hwm, d.autoAllocate)
}

// createByteStream implements CreateReadableByteStream.
func (st *streamsRT) createByteStream(start func() (js.Value, error), pull func() *js.Object, cancel func(js.Value) *js.Object) *readableStream {
	s := &readableStream{}
	st.newStreamObject(s)
	initReadable(s)
	if pull == nil {
		pull = func() *js.Object { return st.resolved(js.Undefined) }
	}
	if cancel == nil {
		cancel = func(js.Value) *js.Object { return st.resolved(js.Undefined) }
	}
	c := &rbController{}
	st.must(st.setUpByteController(s, c, start, pull, cancel, 0, 0))
	return s
}

// ---------------------------------------------------------------------------
// BYOB reader

func (st *streamsRT) addReadIntoRequest(s *readableStream, rir *readIntoRequest) {
	s.reader.readIntoRequests = append(s.reader.readIntoRequests, rir)
}

func (st *streamsRT) fulfillReadIntoRequest(s *readableStream, chunk js.Value, done bool) {
	r := s.reader
	rir := r.readIntoRequests[0]
	r.readIntoRequests[0] = nil
	r.readIntoRequests = r.readIntoRequests[1:]
	if done {
		rir.close(chunk)
	} else {
		rir.chunk(chunk)
	}
}

func (st *streamsRT) acquireBYOBReader(s *readableStream) (*rsReader, error) {
	r := &rsReader{st: st, byob: true}
	if err := st.setUpBYOBReader(r, s); err != nil {
		return nil, err
	}
	r.obj = st.rt.NewHostObject(st.byobReaderCl.JS, r)
	return r, nil
}

func (st *streamsRT) setUpBYOBReader(r *rsReader, s *readableStream) error {
	if s.locked() {
		return st.throwV(st.typeError("ReadableStreamBYOBReader constructor can only accept readable streams that are not yet locked to a reader"))
	}
	if _, ok := s.controller.(*rbController); !ok {
		return st.throwV(st.typeError("Cannot construct a ReadableStreamBYOBReader for a stream not constructed with a byte source"))
	}
	st.readerGenericInitialize(r, s)
	r.readIntoRequests = nil
	return nil
}

func (st *streamsRT) byobReaderRead(r *rsReader, view viewInfo, min int, rir *readIntoRequest) {
	s := r.stream
	s.disturbed = true
	if s.state == rsErrored {
		rir.err(s.storedError)
		return
	}
	s.controller.(*rbController).pullInto(view, min, rir)
}

func (st *streamsRT) byobReaderRelease(r *rsReader) {
	st.readerGenericRelease(r)
	st.byobReaderErrorReadIntoRequests(r, st.typeError("Releasing reader: the reader's lock was released."))
}

func (st *streamsRT) byobReaderErrorReadIntoRequests(r *rsReader, e js.Value) {
	reqs := r.readIntoRequests
	r.readIntoRequests = nil
	for _, rir := range reqs {
		rir.err(e)
	}
}

// ---------------------------------------------------------------------------
// Byte stream tee

func (st *streamsRT) cloneAsUint8Array(chunk js.Value) (js.Value, error) {
	vi := st.view(chunk)
	buf, err := st.cloneAB(vi.buf, vi.byteOff, vi.byteLen)
	if err != nil {
		return js.Undefined, err
	}
	return st.newU8(buf, 0, vi.byteLen), nil
}

func (st *streamsRT) byteTee(s *readableStream) (*readableStream, *readableStream, error) {
	reader, err := st.acquireDefaultReader(s)
	if err != nil {
		return nil, nil, err
	}
	reading, readAgain1, readAgain2 := false, false, false
	canceled1, canceled2 := false, false
	reason1, reason2 := js.Undefined, js.Undefined
	var branch1, branch2 *readableStream
	cancelPromise := st.newDeferred()
	ctrl := func(b *readableStream) *rbController { return b.controller.(*rbController) }

	var forwardReaderError func(r *rsReader)
	forwardReaderError = func(this *rsReader) {
		st.upon(this.closed.p, nil, func(r js.Value) {
			if this != reader {
				return
			}
			ctrl(branch1).error(r)
			ctrl(branch2).error(r)
			if !canceled1 || !canceled2 {
				cancelPromise.resolve(js.Undefined)
			}
		})
	}
	var pull1, pull2 func() *js.Object
	pullWithDefaultReader := func() {
		if reader.byob {
			st.byobReaderRelease(reader)
			reader, _ = st.acquireDefaultReader(s)
			forwardReaderError(reader)
		}
		rr := &readRequest{
			chunk: func(chunk js.Value) {
				st.microtask(func() {
					readAgain1, readAgain2 = false, false
					chunk1, chunk2 := chunk, chunk
					if !canceled1 && !canceled2 {
						cl, err := st.cloneAsUint8Array(chunk)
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
						ctrl(branch1).enqueue(st.view(chunk1))
					}
					if !canceled2 {
						ctrl(branch2).enqueue(st.view(chunk2))
					}
					reading = false
					if readAgain1 {
						pull1()
					} else if readAgain2 {
						pull2()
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
				if len(ctrl(branch1).pendingPullIntos) > 0 {
					ctrl(branch1).respond(0)
				}
				if len(ctrl(branch2).pendingPullIntos) > 0 {
					ctrl(branch2).respond(0)
				}
				if !canceled1 || !canceled2 {
					cancelPromise.resolve(js.Undefined)
				}
			},
			err: func(js.Value) { reading = false },
		}
		st.defaultReaderRead(reader, rr)
	}
	pullWithBYOBReader := func(view js.Value, forBranch2 bool) {
		if !reader.byob {
			st.defaultReaderRelease(reader)
			reader, _ = st.acquireBYOBReader(s)
			forwardReaderError(reader)
		}
		byobBranch, otherBranch := branch1, branch2
		if forBranch2 {
			byobBranch, otherBranch = branch2, branch1
		}
		rir := &readIntoRequest{
			chunk: func(chunk js.Value) {
				st.microtask(func() {
					readAgain1, readAgain2 = false, false
					byobCanceled, otherCanceled := canceled1, canceled2
					if forBranch2 {
						byobCanceled, otherCanceled = canceled2, canceled1
					}
					if !otherCanceled {
						cl, err := st.cloneAsUint8Array(chunk)
						if err != nil {
							e := st.thrown(err)
							ctrl(byobBranch).error(e)
							ctrl(otherBranch).error(e)
							cancelPromise.resolve(st.rsCancel(s, e).Value())
							return
						}
						if !byobCanceled {
							ctrl(byobBranch).respondWithNewView(st.view(chunk))
						}
						ctrl(otherBranch).enqueue(st.view(cl))
					} else if !byobCanceled {
						ctrl(byobBranch).respondWithNewView(st.view(chunk))
					}
					reading = false
					if readAgain1 {
						pull1()
					} else if readAgain2 {
						pull2()
					}
				})
			},
			close: func(chunk js.Value) {
				reading = false
				byobCanceled, otherCanceled := canceled1, canceled2
				if forBranch2 {
					byobCanceled, otherCanceled = canceled2, canceled1
				}
				if !byobCanceled {
					ctrl(byobBranch).close()
				}
				if !otherCanceled {
					ctrl(otherBranch).close()
				}
				if !chunk.IsUndefined() {
					if !byobCanceled {
						ctrl(byobBranch).respondWithNewView(st.view(chunk))
					}
					if !otherCanceled && len(ctrl(otherBranch).pendingPullIntos) > 0 {
						ctrl(otherBranch).respond(0)
					}
				}
				if !byobCanceled || !otherCanceled {
					cancelPromise.resolve(js.Undefined)
				}
			},
			err: func(js.Value) { reading = false },
		}
		vi := st.view(view)
		st.byobReaderRead(reader, vi, 1, rir)
	}
	pull1 = func() *js.Object {
		if reading {
			readAgain1 = true
			return st.resolved(js.Undefined)
		}
		reading = true
		br := ctrl(branch1).getBYOBRequest()
		if br == nil {
			pullWithDefaultReader()
		} else {
			pullWithBYOBReader(br.view, false)
		}
		return st.resolved(js.Undefined)
	}
	pull2 = func() *js.Object {
		if reading {
			readAgain2 = true
			return st.resolved(js.Undefined)
		}
		reading = true
		br := ctrl(branch2).getBYOBRequest()
		if br == nil {
			pullWithDefaultReader()
		} else {
			pullWithBYOBReader(br.view, true)
		}
		return st.resolved(js.Undefined)
	}
	cancel1 := func(reason js.Value) *js.Object {
		canceled1 = true
		reason1 = reason
		if canceled2 {
			cancelPromise.resolve(st.rsCancel(s, st.rt.NewArray(reason1, reason2).Value()).Value())
		}
		return cancelPromise.p
	}
	cancel2 := func(reason js.Value) *js.Object {
		canceled2 = true
		reason2 = reason
		if canceled1 {
			cancelPromise.resolve(st.rsCancel(s, st.rt.NewArray(reason1, reason2).Value()).Value())
		}
		return cancelPromise.p
	}
	branch1 = st.createByteStream(nil, pull1, cancel1)
	branch2 = st.createByteStream(nil, pull2, cancel2)
	forwardReaderError(reader)
	return branch1, branch2, nil
}

// ---------------------------------------------------------------------------
// Bindings

// readView converts an ArrayBufferView argument.
func (st *streamsRT) readView(v js.Value) (viewInfo, bool) {
	vi := st.view(v)
	return vi, vi.kind >= 0
}

func (st *streamsRT) installByte() {
	w := st.w
	bc := w.DefineClass("ReadableByteStreamController", "", nil, 0)
	st.byteCtrlCl = bc
	bch := func(c *Call) *rbController { return HostAs[*rbController](c) }
	bc.Getter("byobRequest", func(c *Call) js.Value {
		br := bch(c).getBYOBRequest()
		if br == nil {
			return js.Null
		}
		return br.obj.Value()
	})
	bc.Getter("desiredSize", func(c *Call) js.Value {
		d, ok := bch(c).desiredSize()
		if !ok {
			return js.Null
		}
		return Num(d)
	})
	bc.Method("close", 0, func(c *Call) js.Value {
		ct := bch(c)
		if ct.closeRequested {
			c.TypeError("Failed to execute 'close' on 'ReadableByteStreamController': The stream has already been closed; do not close it again!")
		}
		if ct.stream.state != rsReadable {
			c.TypeError("Failed to execute 'close' on 'ReadableByteStreamController': The stream (in %s state) is not in the readable state and cannot be closed", rsStateName(ct.stream.state))
		}
		c.Check(ct.close())
		return js.Undefined
	})
	bc.Method("enqueue", 1, func(c *Call) js.Value {
		ct := bch(c)
		c.Need(1)
		vi, ok := st.readView(c.Arg(0))
		if !ok {
			c.TypeError("Failed to execute 'enqueue' on 'ReadableByteStreamController': parameter 1 is not of type 'ArrayBufferView'.")
		}
		if vi.byteLen == 0 {
			c.TypeError("Failed to execute 'enqueue' on 'ReadableByteStreamController': chunk must have non-zero byteLength")
		}
		if st.abLen(vi.buf) == 0 {
			c.TypeError("Failed to execute 'enqueue' on 'ReadableByteStreamController': chunk's buffer must have non-zero byteLength")
		}
		if ct.closeRequested {
			c.TypeError("Failed to execute 'enqueue' on 'ReadableByteStreamController': stream is closed or draining")
		}
		if ct.stream.state != rsReadable {
			c.TypeError("Failed to execute 'enqueue' on 'ReadableByteStreamController': The stream (in %s state) is not in the readable state and cannot be enqueued to", rsStateName(ct.stream.state))
		}
		c.Check(ct.enqueue(vi))
		return js.Undefined
	})
	bc.Method("error", 0, func(c *Call) js.Value {
		bch(c).error(c.Arg(0))
		return js.Undefined
	})

	// ReadableStreamBYOBRequest
	br := w.DefineClass("ReadableStreamBYOBRequest", "", nil, 0)
	st.byobReqCl = br
	brh := func(c *Call) *byobRequest { return HostAs[*byobRequest](c) }
	br.Getter("view", func(c *Call) js.Value { return brh(c).view })
	br.Method("respond", 1, func(c *Call) js.Value {
		r := brh(c)
		c.Need(1)
		n, err := st.enforceRangeULL(c.Arg(0))
		c.Check(err)
		if r.controller == nil {
			c.TypeError("Failed to execute 'respond' on 'ReadableStreamBYOBRequest': This BYOB request has been invalidated")
		}
		vi := st.view(r.view)
		if st.isDetached(vi.buf) {
			c.TypeError("Failed to execute 'respond' on 'ReadableStreamBYOBRequest': The BYOB request's buffer has been detached and so cannot be used as a response")
		}
		c.Check(r.controller.respond(n))
		return js.Undefined
	})
	br.Method("respondWithNewView", 1, func(c *Call) js.Value {
		r := brh(c)
		c.Need(1)
		vi, ok := st.readView(c.Arg(0))
		if !ok {
			c.TypeError("Failed to execute 'respondWithNewView' on 'ReadableStreamBYOBRequest': parameter 1 is not of type 'ArrayBufferView'.")
		}
		if r.controller == nil {
			c.TypeError("Failed to execute 'respondWithNewView' on 'ReadableStreamBYOBRequest': This BYOB request has been invalidated")
		}
		if st.isDetached(vi.buf) {
			c.TypeError("Failed to execute 'respondWithNewView' on 'ReadableStreamBYOBRequest': The given view's buffer has been detached and so cannot be used as a response")
		}
		c.Check(r.controller.respondWithNewView(vi))
		return js.Undefined
	})

	// ReadableStreamBYOBReader
	rd := w.DefineClass("ReadableStreamBYOBReader", "", func(c *Call) js.Value {
		c.Need(1)
		s, ok := hostOf[*readableStream](c.Arg(0))
		if !ok {
			c.TypeError("Failed to construct 'ReadableStreamBYOBReader': parameter 1 is not of type 'ReadableStream'.")
		}
		r := &rsReader{st: st, obj: c.This.Object(), byob: true}
		c.Check(st.setUpBYOBReader(r, s))
		c.This.Object().SetHost(r)
		return js.Undefined
	}, 1)
	st.byobReaderCl = rd
	rdh := func(c *Call) *rsReader {
		r := HostAs[*rsReader](c)
		if !r.byob {
			c.TypeError("Illegal invocation")
		}
		return r
	}
	rd.PromiseGetter("closed", func(c *Call) js.Value { return rdh(c).closed.p.Value() })
	rd.PromiseMethod("read", 1, func(c *Call) js.Value {
		r := rdh(c)
		rej := func(e js.Value) js.Value { return st.rejected(e).Value() }
		if len(c.Args) < 1 {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': 1 argument required, but only 0 present."))
		}
		vi, ok := st.readView(c.Arg(0))
		if !ok {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': parameter 1 is not of type 'ArrayBufferView'."))
		}
		min := float64(1)
		o, err := st.dictObject(c.Arg(1), "ReadableStreamBYOBReaderReadOptions")
		if err != nil {
			return rej(st.thrown(err))
		}
		if o != nil {
			mv, err := st.get(o, "min")
			if err != nil {
				return rej(st.thrown(err))
			}
			if !mv.IsUndefined() {
				if min, err = st.enforceRangeULL(mv); err != nil {
					return rej(st.thrown(err))
				}
			}
		}
		if vi.byteLen == 0 {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': This readable stream reader cannot be used to read as the view has byte length equal to 0"))
		}
		if st.abLen(vi.buf) == 0 {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': This readable stream reader cannot be used to read as the viewed array buffer has 0 byte length"))
		}
		if st.isDetached(vi.buf) {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': This readable stream reader cannot be used to read as the viewed array buffer is detached"))
		}
		if min == 0 {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': options.min must be greater than 0"))
		}
		if vi.kind != kindDataView {
			if min > float64(vi.length) {
				return rej(st.rangeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': options.min must be less than or equal to view's length"))
			}
		} else if min > float64(vi.byteLen) {
			return rej(st.rangeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': options.min must be less than or equal to view's byteLength"))
		}
		if r.stream == nil {
			return rej(st.typeError("Failed to execute 'read' on 'ReadableStreamBYOBReader': This readable stream reader has been released and cannot be used to read from its previous owner stream"))
		}
		if len(r.readIntoRequests) >= streamMaxQueue {
			return rej(st.rangeError("Too many pending read requests."))
		}
		d := st.newDeferred()
		rir := &readIntoRequest{
			chunk: func(v js.Value) { d.resolve(st.iterResult(v, false)) },
			close: func(v js.Value) { d.resolve(st.iterResult(v, true)) },
			err:   func(e js.Value) { d.reject(e) },
		}
		st.byobReaderRead(r, vi, int(min), rir)
		return d.p.Value()
	})
	rd.Method("releaseLock", 0, func(c *Call) js.Value {
		r := rdh(c)
		if r.stream != nil {
			st.byobReaderRelease(r)
		}
		return js.Undefined
	})
	rd.PromiseMethod("cancel", 0, func(c *Call) js.Value {
		r := rdh(c)
		if r.stream == nil {
			return st.rejected(st.typeError("Failed to execute 'cancel' on 'ReadableStreamBYOBReader': This readable stream reader has been released and cannot be used to cancel its previous owner stream")).Value()
		}
		return st.rsCancel(r.stream, c.Arg(0)).Value()
	})
}

func rsStateName(s int) string {
	switch s {
	case rsClosed:
		return "closed"
	case rsErrored:
		return "errored"
	}
	return "readable"
}
