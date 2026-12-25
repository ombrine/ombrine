package webapi

// Streaming fetch() response bodies.
//
// fetch() resolves when the response headers arrive (netload Live
// streams: no sniffing prefix, the fetch timeout covers only the wait
// for headers). The body continues on the request's goroutine, which
// reads the network ahead of the consumer by at most liveAhead bytes
// (the queued chunks are charged to the page's network budget) and then
// waits: a body nobody reads holds its connection, as in browsers, until
// the Response is garbage (a cleanup closes it) or the page goes away.
//
// Consumers:
//   - text()/json()/arrayBuffer()/blob()/bytes()/formData() on a body
//     whose stream script never touched read the rest on the goroutine
//     (no read-ahead cap; the buffer is charged as it grows, MaxBlobSize
//     at most) and resolve once it is complete;
//   - Response.body (and clone(), which tees it) is a byte ReadableStream
//     whose pull takes the next queued chunk, or waits for one: chunks
//     reach script as they arrive, and the network is read only as far
//     as script reads plus liveAhead.
//
// Errors: a body the network cut short (or a failed decode) errors the
// stream / rejects the consumer with TypeError "network error"; an abort
// of the request's signal after the response arrived errors it with the
// signal's reason. The request's scheduler slot (netbudget.go) is held
// until the body ends; its byte reservation is returned at the headers.
// The fetch counts as outstanding for the back/forward cache until then
// (as in Chromium), and its resource timing entry is added at the end of
// the body.

import (
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"browser/js"
	"browser/netload"
)

const (
	// liveAhead bounds the bytes read from the network ahead of the
	// consumer (plus one netload chunk).
	liveAhead = 512 << 10 // about Chromium's network data pipe
	// liveBudgetWait bounds the wait for room in the page's budget for a
	// chunk read ahead; the body fails after it.
	liveBudgetWait = 30 * time.Second
)

// liveSrc is the goroutine side of a streaming body. Its methods are
// goroutine-safe.
type liveSrc struct {
	nb     *netBudget
	cancel context.CancelFunc // aborts the network read

	mu     sync.Mutex
	cond   *sync.Cond
	queue  [][]byte // read ahead, each charged to nb
	queued int64
	err    error // io.EOF at the end, else the failure; set once
	closed bool  // the consumer is gone or cancelled
	all    bool  // readAll: no read-ahead cap
	// notify is called (once, outside the lock, on the reader goroutine)
	// when data or the end arrives while a consumer waits
	notify func()
	// allDone receives the whole body (readAll)
	allDone func(data []byte, err error)
	allCap  int64 // body size cap of readAll
	total   int64 // decoded bytes read
	// onEOF runs on the reader goroutine at the end of a complete body,
	// before the consumer hears of it (resource timing). It references
	// the window, so it is dropped when the body ends, whatever the end:
	// the source is the argument of its liveBody's cleanup, and a
	// reference from it to a window that still holds the Response would
	// keep the body, the window and its whole page alive for ever.
	onEOF func(total int64)
}

func newLiveSrc(nb *netBudget, cancel context.CancelFunc) *liveSrc {
	s := &liveSrc{nb: nb, cancel: cancel, allCap: MaxBlobSize}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// errLiveBudget fails a body whose read-ahead found no room in the
// page's network budget.
var errLiveBudget = &netError{msg: "network buffer budget of the page exhausted (net::ERR_INSUFFICIENT_RESOURCES)"}

// errLiveTooLarge fails a body consumer beyond MaxBlobSize.
var errLiveTooLarge = &netError{msg: "response body exceeds the size limit", tooLarge: true}

// run reads the body: first the bytes that came with the response, then
// the stream until it ends, fails or the consumer goes away. It owns
// stream and closes it. ctxDone is the request context's Done channel.
func (s *liveSrc) run(first []byte, stream *netload.Stream, ctxDone <-chan struct{}) {
	defer func() {
		if r := recover(); r != nil {
			s.finish(&netError{msg: "internal error"})
		}
		if stream != nil {
			stream.Close()
		}
	}()
	if len(first) > 0 {
		if !s.push(append([]byte(nil), first...), ctxDone) {
			return
		}
	}
	if stream == nil {
		s.eof()
		return
	}
	for {
		s.mu.Lock()
		for !s.closed && !s.all && s.queued >= liveAhead {
			s.cond.Wait()
		}
		closed := s.closed
		s.mu.Unlock()
		if closed {
			s.finish(context.Canceled)
			return
		}
		b, err := stream.Next()
		if len(b) > 0 && !s.push(append([]byte(nil), b...), ctxDone) {
			return
		}
		if err == io.EOF {
			s.eof()
			return
		}
		if err != nil {
			s.finish(&netError{msg: "network error: " + err.Error()})
			return
		}
	}
}

// eof ends a complete body.
func (s *liveSrc) eof() {
	s.mu.Lock()
	fn, total := s.onEOF, s.total
	s.onEOF = nil
	s.mu.Unlock()
	if fn != nil {
		fn(total)
	}
	s.finish(io.EOF)
}

// push queues a chunk (charged to the budget, waiting for room). It
// reports false when the body ended instead.
func (s *liveSrc) push(b []byte, ctxDone <-chan struct{}) bool {
	n := int64(len(b))
	if !s.nb.waitCharge(n, liveBudgetWait, ctxDone) {
		s.finish(errLiveBudget)
		return false
	}
	s.mu.Lock()
	if s.closed || s.err != nil {
		s.mu.Unlock()
		s.nb.uncharge(n)
		s.finish(context.Canceled)
		return false
	}
	if s.all && s.total+n > s.allCap {
		s.mu.Unlock()
		s.nb.uncharge(n)
		s.finish(errLiveTooLarge)
		return false
	}
	s.queue = append(s.queue, b)
	s.queued += n
	s.total += n
	fn := s.notify
	s.notify = nil
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return true
}

// finish records the end of the body (once) and wakes the consumer.
func (s *liveSrc) finish(err error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return
	}
	s.err = err
	fn, all := s.notify, s.allDone
	s.notify, s.allDone, s.onEOF = nil, nil, nil
	var data []byte
	var held int64
	if all != nil {
		data, held = s.drainLocked()
	}
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	if all != nil {
		s.deliverAll(all, data, held, err)
	}
}

// drainLocked concatenates and empties the queue; held is the charge of
// the drained chunks.
func (s *liveSrc) drainLocked() (data []byte, held int64) {
	if len(s.queue) == 1 {
		data = s.queue[0]
	} else if s.queued > 0 {
		data = make([]byte, 0, s.queued)
		for _, b := range s.queue {
			data = append(data, b...)
		}
	}
	held = s.queued
	clear(s.queue)
	s.queue, s.queued = nil, 0
	return data, held
}

// deliverAll hands the whole body to a readAll consumer: the chunk
// charges become one charge tied to the result's lifetime.
func (s *liveSrc) deliverAll(fn func([]byte, error), data []byte, held int64, err error) {
	if err != io.EOF {
		s.nb.uncharge(held)
		fn(nil, err)
		return
	}
	if cap(data) > 0 {
		s.nb.chargeBuf(data, true)
	}
	s.nb.uncharge(held)
	fn(data, nil)
}

// take pops the next chunk (its charge is returned: the bytes move into
// the JS heap). With nothing queued it returns the end of the body
// (err) or, if the body continues, registers notify and reports wait.
func (s *liveSrc) take(notify func()) (chunk []byte, err error, wait bool) {
	s.mu.Lock()
	if len(s.queue) > 0 {
		chunk = s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		s.queued -= int64(len(chunk))
		s.cond.Broadcast()
		s.mu.Unlock()
		s.nb.uncharge(int64(len(chunk)))
		return chunk, nil, false
	}
	if s.err != nil {
		err = s.err
		s.mu.Unlock()
		return nil, err, false
	}
	s.notify = notify
	s.mu.Unlock()
	return nil, nil, true
}

// readAll switches to whole-body consumption: fn receives the body once
// complete (on the reader goroutine, or at once if it already ended).
func (s *liveSrc) readAll(fn func([]byte, error)) {
	s.mu.Lock()
	s.all = true
	s.cond.Broadcast()
	if s.err == nil {
		s.allDone = fn
		s.mu.Unlock()
		return
	}
	err := s.err
	data, held := s.drainLocked()
	s.mu.Unlock()
	s.deliverAll(fn, data, held, err)
}

// close abandons the body (cancel, abort, garbage): the network read is
// cancelled and the queued chunks' charges returned. Idempotent.
func (s *liveSrc) close() {
	s.mu.Lock()
	s.closed = true
	s.notify, s.allDone, s.onEOF = nil, nil, nil
	_, held := s.drainLocked()
	s.cond.Broadcast()
	s.mu.Unlock()
	s.nb.uncharge(held)
	s.cancel()
}

// ---------------------------------------------------------------------------
// Event-loop side

// liveBody is the event-loop handle of a streaming body (body.live). The
// goroutine side never references it, so an unreachable Response lets a
// cleanup close the connection.
type liveBody struct {
	w      *Window
	src    *liveSrc
	stream *readableStream // the source stream, once created
	// aborted: the request's signal aborted after the response arrived
	aborted bool
	reason  js.Value
	// allReject rejects a pending readAll consumer (abort)
	allReject func(js.Value)
}

func newLiveBody(w *Window, src *liveSrc) *liveBody {
	lb := &liveBody{w: w, src: src}
	runtime.AddCleanup(lb, (*liveSrc).close, src)
	return lb
}

// errValue is the JS error of a failed body.
func (lb *liveBody) errValue(err error) js.Value {
	if lb.aborted {
		return lb.reason
	}
	if ne, ok := err.(*netError); ok && ne == errLiveTooLarge {
		return lb.w.ErrorValue(TypeErr("Failed to fetch: the response body exceeds the size limit"))
	}
	return lb.w.ErrorValue(TypeErr("network error"))
}

// abort errors the body with reason (fetch's abort steps after the
// response arrived).
func (lb *liveBody) abort(reason js.Value) {
	if lb.aborted {
		return
	}
	lb.aborted, lb.reason = true, reason
	lb.src.close()
	if s := lb.stream; s != nil && s.state == rsReadable {
		if c, ok := s.controller.(*rbController); ok {
			c.error(reason)
		}
	}
	if rej := lb.allReject; rej != nil {
		lb.allReject = nil
		rej(reason)
	}
}

// consumeLiveBody consumes an untouched streaming body (consume body):
// the rest is read on the goroutine.
func (w *Window) consumeLiveBody(b *body, h *headers, kind string) js.Value {
	lb := b.live
	b.used = true
	p, resolve, reject := w.NewPromise()
	if lb.aborted {
		reject(lb.reason)
		return p.Value()
	}
	settled := false
	lb.allReject = func(v js.Value) {
		if !settled {
			settled = true
			reject(v)
		}
	}
	lb.src.readAll(func(data []byte, err error) {
		w.Post("networking", func() {
			if settled {
				return
			}
			settled = true
			lb.allReject = nil
			if err != nil {
				reject(lb.errValue(err))
				return
			}
			v, verr := w.bodyValue(data, h, kind)
			if verr != nil {
				reject(w.ErrorValue(verr))
				return
			}
			resolve(v)
		})
	})
	return p.Value()
}

// jsStream creates the body's byte ReadableStream over the live source.
func (lb *liveBody) jsStream(st *streamsRT) *readableStream {
	w := lb.w
	var s *readableStream
	// deliver moves the next chunk (or the end) into the controller; it
	// reports false when nothing is there yet
	deliver := func(c *rbController, chunk []byte, err error) {
		if s.state != rsReadable || c.closeRequested {
			return
		}
		switch {
		case chunk != nil:
			buf := st.rt.NewArrayBuffer(chunk)
			if e := c.enqueue(viewInfo{kind: int(js.TypedUint8), buf: buf, byteLen: len(chunk), length: len(chunk)}); e != nil {
				c.error(st.thrown(e))
			}
		case err == io.EOF:
			if e := c.close(); e == nil && len(c.pendingPullIntos) > 0 && s.state == rsClosed {
				c.respond(0)
			}
		case err != nil:
			c.error(lb.errValue(err))
		}
	}
	pull := func() *js.Object {
		c := s.controller.(*rbController)
		if lb.aborted {
			c.error(lb.reason)
			return st.resolved(js.Undefined)
		}
		d := st.newDeferred()
		var arrived func()
		arrived = func() {
			w.Post("networking", func() {
				if lb.aborted || s.state != rsReadable {
					d.resolve(js.Undefined)
					return
				}
				chunk, err, wait := lb.src.take(arrived)
				if wait {
					return // raced with take: wait for the next notify
				}
				deliver(c, chunk, err)
				d.resolve(js.Undefined)
			})
		}
		chunk, err, wait := lb.src.take(arrived)
		if wait {
			return d.p
		}
		deliver(c, chunk, err)
		return st.resolved(js.Undefined)
	}
	cancel := func(js.Value) *js.Object {
		lb.src.close()
		return st.resolved(js.Undefined)
	}
	s = st.createByteStream(nil, pull, cancel)
	lb.stream = s
	return s
}

// ---------------------------------------------------------------------------
// Scheduling

// releaseReservation returns a running ticket's byte reservation and
// request body charge (a streaming response's headers arrived: its body
// is charged chunk by chunk instead) and keeps its slot until finish.
func (t *netTicket) releaseReservation() {
	b := t.b
	b.mu.Lock()
	if t.state != ticketRunning {
		b.mu.Unlock()
		return
	}
	b.addReserved(-t.reserve)
	t.reserve = 0
	b.addHeld(-t.reqBytes)
	t.reqBytes = 0
	start, fail, gc := b.pumpLocked(false)
	b.notifyLocked()
	b.mu.Unlock()
	b.launch(start, fail, gc)
}

// fetchLive runs a fetch() request through the page's scheduler and
// resolves at the headers: done receives the response and, for a body
// that continues, its live source (nil: the whole body is in
// resp.body). cancel aborts the request and its body. deliver queues
// done on the event loop.
func (w *Window) fetchLive(ctx context.Context, cancel context.CancelFunc, nr *netRequest, deliver func(func()),
	done func(*netResponse, *liveSrc, error)) *netTicket {
	netDone := w.trackNet("fetch") // outstanding until the body ends (bfcache)
	nb := w.netBudget()
	fail := func(err error) {
		netDone()
		deliver(func() { done(nil, nil, err) })
	}
	return w.schedule(netHostKey(nr.url), len(nr.body), func(t *netTicket) {
		if ctx.Err() != nil {
			t.finish(nil)
			fail(wrapNetErr(ctx, ctx.Err()))
			return
		}
		req := *nr
		req.live = nr.integrity == "" && !nr.bufferBody // SRI / response scriptlets buffer the body first
		if !req.live || strings.EqualFold(nr.url.Scheme, "blob") || strings.EqualFold(nr.url.Scheme, "data") {
			req.maxBody = t.reserve
		}
		tm := NewNetTimer()
		resp, err := doFetch(tm.Context(ctx), &req)
		if err != nil {
			var ne *netError
			if errors.As(err, &ne) && ne.tooLarge && (req.method == "GET" || req.method == "HEAD") && t.retry() {
				return
			}
			t.finish(nil)
			fail(err)
			return
		}
		stream := resp.stream
		resp.stream = nil
		if stream == nil {
			// complete at the headers (cache hit, data:, blob:, null body)
			tm.Finish(nil)
			if ferr := t.finish(resp.body); ferr != nil {
				fail(ferr)
				return
			}
			w.addFetchTiming(tm, nr, resp, -1)
			netDone()
			deliver(func() { w.noteNoStore(resp); done(resp, nil, nil) })
			return
		}
		t.releaseReservation()
		src := newLiveSrc(nb, cancel)
		src.onEOF = func(total int64) {
			tm.Finish(nil)
			w.addFetchTiming(tm, nr, resp, total)
		}
		first := resp.body
		resp.body = nil
		// the goroutine outlives the delivery: it must not keep done
		// (whose promise holds the Response, which would then never be
		// garbage and never close its body)
		d := done
		done = nil
		deliver(func() { w.noteNoStore(resp); d(resp, src, nil) })
		// a closed window (or an abort) also wakes a reader waiting for
		// the consumer
		stop := context.AfterFunc(ctx, src.close)
		src.run(first, stream, ctx.Done())
		stop()
		t.finish(nil)
		netDone()
	}, fail)
}

// addFetchTiming adds the resource timing entry of a fetch (timedFetch's
// for a live body; decoded < 0: the size recorded with the response).
func (w *Window) addFetchTiming(tm *NetTimer, nr *netRequest, resp *netResponse, decoded int64) {
	if nr == nil || nr.url == nil || resp == nil || !tm.HasResponse() {
		return
	}
	if decoded >= 0 {
		tm.mu.Lock()
		tm.decoded = decoded
		if tm.encoding == "" {
			tm.encoded = decoded
		}
		tm.mu.Unlock()
	}
	rt := tm.Timing()
	rt.Name = nr.url.String()
	rt.InitiatorType = "fetch"
	rt.CORSSameOrigin = resp.typ == "basic" || resp.typ == "cors"
	w.Post("networking", func() {
		rt.shift(w.host.Now().Sub(time.Now()))
		w.AddResourceTiming(rt)
	})
}

// startFetchLive runs a fetch() whose request is ready (startFetch) and
// settles its promise at the headers. An abort before then rejects the
// promise; after it, it errors the body with the signal's reason.
func (w *Window) startFetchLive(r *request, nr *netRequest, plan *fetchResponsePlan, resolve, reject func(js.Value)) {
	ctx, cancel := context.WithCancel(w.ctx)
	done := false
	var ticket *netTicket
	var body weak.Pointer[liveBody] // weak: a held AbortController must not pin an unread body
	sig := r.signal
	sig.AddAlgorithm(func() {
		if done {
			if lb := body.Value(); lb != nil {
				lb.abort(sig.Reason)
			}
			return
		}
		done = true
		cancel()
		if ticket != nil {
			ticket.cancel() // still waiting for a slot
		}
		reject(sig.Reason)
	})
	// the page's request scheduler bounds concurrency and buffered
	// bytes (netbudget.go)
	ticket = w.fetchLive(ctx, cancel, nr, func(fn func()) { w.Post("networking", fn) }, func(resp *netResponse, src *liveSrc, err error) {
		if done {
			if src != nil {
				src.close()
			}
			return
		}
		done = true
		if err != nil {
			cancel()
			if ne, ok := err.(*netError); ok && ne.sri {
				w.consoleOut("error", ne.msg) // Chromium's SRI message (sri.go)
			} else {
				w.consoleOut("error", "fetch "+nr.url.String()+": "+err.Error())
			}
			reject(w.ErrorValue(TypeErr("Failed to fetch")))
			return
		}
		if plan != nil && resp != nil {
			resp.body = w.transformResponseBody(resp, plan)
		}
		v := w.newResponseObject(resp, guardImmutable)
		res := resolve
		// the abort algorithm (kept by the signal) and the request's
		// goroutine must not reach the promise, which holds the Response
		resolve, reject = nil, nil
		if src == nil {
			cancel()
		} else if rs, ok := v.Object().Host().(*response); ok {
			lb := newLiveBody(w, src)
			rs.body.live = lb
			body = weak.Make(lb)
		} else {
			src.close()
		}
		res(v)
	})
}
