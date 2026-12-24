package webapi

// Streams integration for Fetch and Blob: Response/Request .body,
// bodyUsed ("disturbed"), consuming a stream body, ReadableStream
// bodies for new Response()/new Request(), clone() by tee, and
// Blob.stream().
//
// netload delivers buffered bodies (body.data). Such a body gets a byte
// ReadableStream only when script asks for it (res.body, clone); the
// stream enqueues the bytes in pieces of at most bodyChunk bytes, one
// piece per pull. A body built from a script ReadableStream has no bytes
// (streamOnly) until it is read.

import (
	"runtime"
	"sync/atomic"

	"browser/js"
)

// bodyChunk is the size of the pieces a buffered body stream enqueues.
const bodyChunk = 64 << 10

// bytesStream creates a byte ReadableStream over data (not copied as a
// whole; each enqueued piece is a fresh ArrayBuffer).
func (st *streamsRT) bytesStream(data []byte) *readableStream {
	var s *readableStream
	pos := 0
	pull := func() *js.Object {
		c := s.controller.(*rbController)
		if pos < len(data) {
			n := len(data) - pos
			if n > bodyChunk {
				n = bodyChunk
			}
			piece := make([]byte, n)
			copy(piece, data[pos:pos+n])
			pos += n
			buf := st.rt.NewArrayBuffer(piece)
			if err := c.enqueue(viewInfo{kind: int(js.TypedUint8), buf: buf, byteLen: n, length: n}); err != nil {
				return st.rejected(st.thrown(err))
			}
		}
		if pos >= len(data) {
			data, pos = nil, 0 // all enqueued: drop the reference
		}
		if pos >= len(data) && !c.closeRequested && s.state == rsReadable {
			if err := c.close(); err != nil {
				return st.rejected(st.thrown(err))
			}
			// a pending BYOB read of a closed stream completes with 0 bytes
			if len(c.pendingPullIntos) > 0 && s.state == rsClosed {
				c.respond(0)
			}
		}
		return st.resolved(js.Undefined)
	}
	cancel := func(js.Value) *js.Object {
		data = nil
		return st.resolved(js.Undefined)
	}
	s = st.createByteStream(nil, pull, cancel)
	return s
}

// lockConsumed makes s look like a stream that was read to the end by
// the Body mixin: locked, disturbed and closed.
func (st *streamsRT) lockConsumed(s *readableStream) {
	if !s.locked() {
		st.acquireDefaultReader(s)
	}
	s.disturbed = true
	if s.state == rsReadable {
		switch c := s.controller.(type) {
		case *rbController:
			c.clearPendingPullIntos()
			c.queue.reset()
			c.clearAlgorithms()
		case *rsDefaultController:
			c.queue.reset()
			c.clearAlgorithms()
		}
		st.rsClose(s)
	}
}

// bodyUnusable reports whether a body is disturbed or locked.
func (w *Window) bodyUnusable(b *body) bool {
	if b.used {
		return true
	}
	if s := b.stream; s != nil {
		return s.disturbed || s.locked()
	}
	return false
}

// bodyUsedFlag is Body.bodyUsed.
func (w *Window) bodyUsedFlag(b *body) bool {
	return b.used || (b.stream != nil && b.stream.disturbed)
}

// bodyStreamValue is Body.body: null for a null body, else the same
// ReadableStream on every get.
func (w *Window) bodyStreamValue(b *body) js.Value {
	if b.null {
		return js.Null
	}
	st := w.streams()
	if st == nil {
		return js.Null
	}
	if b.stream == nil && b.live != nil && !b.used {
		// a streaming fetch() body (fetch_live.go)
		b.stream, b.streamOnly = b.live.jsStream(st), true
	}
	if b.stream == nil {
		b.stream = st.bytesStream(b.data)
		if b.used {
			st.lockConsumed(b.stream)
		}
	}
	return b.stream.obj.Value()
}

// streamBodyArg returns the ReadableStream passed as a BodyInit (nil if
// v is not one); a locked or disturbed stream is a TypeError.
func (c *Call) streamBodyArg(v js.Value) *readableStream {
	st := c.W.streams()
	if st == nil {
		return nil
	}
	o := v.Object()
	if o == nil || !st.rsCl.Is(o) {
		return nil
	}
	s, ok := o.Host().(*readableStream)
	if !ok {
		return nil
	}
	if s.disturbed || s.locked() {
		c.TypeError("Response body object should not be disturbed or locked")
	}
	return s
}

// consumeStreamBody consumes a body that has a stream: an untouched
// stream over buffered bytes is consumed at once; a script stream is
// read to the end (chunks must be Uint8Arrays). The caller checked that
// the body is usable.
func (w *Window) consumeStreamBody(b *body, h *headers, kind string) js.Value {
	st := w.streams()
	s := b.stream
	if !b.streamOnly {
		st.lockConsumed(s)
		b.used = true
		data := b.data
		b.data = nil
		v, err := w.bodyValue(data, h, kind)
		if err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(v)
	}
	d := st.newDeferred()
	st.readAllBytes(s, func(data []byte) {
		if kind == "blob" {
			// the Blob keeps the bytes outside the JS heap
			w.netBudget().chargeBuf(data, true)
		}
		v, err := w.bodyValue(data, h, kind)
		if err != nil {
			d.reject(st.thrown(err))
			return
		}
		d.resolve(v)
	}, func(e js.Value) { d.reject(e) })
	return d.p.Value()
}

// growCharge charges a growing Go buffer to a page's network budget.
type growCharge struct {
	b *netBudget
	n atomic.Int64
}

func (g *growCharge) grow(k int64) bool {
	if !g.b.tryCharge(k) {
		return false
	}
	g.n.Add(k)
	return true
}

func (g *growCharge) release() { g.b.uncharge(g.n.Swap(0)) }

// streamBuf holds the bytes collected by readAllBytes.
type streamBuf struct{ out []byte }

// readAllBytes reads s to the end with a default reader, collecting the
// bytes of its Uint8Array chunks (at most MaxBlobSize). The buffer is Go
// memory outside the JS heap: it is charged to the page's network budget
// while it grows (a body that does not fit fails), until done receives it
// or the read fails (or the read is abandoned and the buffer is garbage).
func (st *streamsRT) readAllBytes(s *readableStream, done func([]byte), fail func(js.Value)) {
	reader, err := st.acquireDefaultReader(s)
	if err != nil {
		fail(st.thrown(err))
		return
	}
	buf := &streamBuf{}
	g := &growCharge{b: st.w.netBudget()}
	runtime.AddCleanup(buf, (*growCharge).release, g)
	var step func()
	failed := func(e js.Value) {
		buf.out = nil
		g.release()
		fail(e)
	}
	stop := func(e js.Value) {
		st.rsCancel(s, e)
		st.defaultReaderRelease(reader)
		failed(e)
	}
	step = func() {
		st.defaultReaderRead(reader, &readRequest{
			chunk: func(chunk js.Value) {
				o := chunk.Object()
				var b []byte
				ok := false
				if o != nil {
					var kind js.TypedArrayKind
					b, kind, ok = o.TypedArrayBytes()
					ok = ok && kind == js.TypedUint8
					if !ok && st.view(chunk).kind == int(js.TypedUint8) {
						ok = true // a Uint8Array on a detached buffer
					}
				}
				if !ok {
					stop(st.typeError("Body stream chunks must be Uint8Arrays"))
					return
				}
				out := buf.out
				need := len(out) + len(b)
				if need > MaxBlobSize {
					stop(st.rangeError("Body exceeds the size limit"))
					return
				}
				if need > cap(out) {
					nc := min(max(need, 2*cap(out), 4096), MaxBlobSize)
					if !g.grow(int64(nc - cap(out))) {
						stop(st.rangeError("Body exceeds the network buffer budget of the page"))
						return
					}
					grown := make([]byte, len(out), nc)
					copy(grown, out)
					out = grown
				}
				buf.out = append(out, b...)
				// continue in a microtask, as the spec's read loop does
				st.microtask(step)
			},
			close: func() {
				out := buf.out
				buf.out = nil
				g.release()
				done(out)
			},
			err: failed,
		})
	}
	step()
}

// cloneBody implements "clone a body": a body with a stream is teed.
func (w *Window) cloneBody(b *body) body {
	if b.live != nil && b.stream == nil && !b.null {
		w.bodyStreamValue(b) // a streaming body is teed through its stream
	}
	cp := *b
	if b.stream == nil || b.null {
		return cp
	}
	st := w.streams()
	b1, b2, err := st.rsTee(b.stream, true)
	if err != nil {
		panic(throwSignal{err})
	}
	b.stream = b1
	cp.stream = b2
	return cp
}

// fetchStreamBody reads a request's stream body, then starts the fetch
// with the bytes (netload sends buffered bodies).
func (w *Window) fetchStreamBody(r *request) js.Value {
	st := w.streams()
	d := st.newDeferred()
	if w.bodyUnusable(&r.body) {
		d.reject(st.typeError("Failed to execute 'fetch' on 'Window': Cannot construct a Request with a Request object that has already been used."))
		return d.p.Value()
	}
	st.readAllBytes(r.body.stream, func(data []byte) {
		r.body.data = data
		r.body.streamOnly = false
		r.body.stream = nil
		d.resolve(w.startFetch(r))
	}, func(e js.Value) {
		d.reject(st.typeError("Failed to fetch"))
	})
	return d.p.Value()
}

func (st *streamsRT) installFetchStreams() {
	if bl := st.w.classes["Blob"]; bl != nil {
		bl.Method("stream", 0, func(c *Call) js.Value {
			return st.bytesStream(HostAs[*blobData](c).data).obj.Value()
		})
	}
}
