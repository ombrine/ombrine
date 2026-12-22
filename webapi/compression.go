package webapi

// CompressionStream and DecompressionStream (Compression Standard) for
// "gzip", "deflate" (zlib) and "deflate-raw", using compress/gzip,
// compress/zlib and compress/flate.
//
// The Go decompressors are pull-based (io.Reader); a DecompressionStream
// is push-based. Each DecompressionStream runs its decompressor on a
// coroutine (iter.Pull): the transform hands it the chunk's bytes and
// resumes it until it asks for more input, and it yields output in
// pieces of at most decompressChunk bytes. The readers implement
// io.ByteReader so the decompressor never reads past the end of the
// compressed data (trailing data is detected exactly). Output goes
// through pump (streams_transform.go), which stops producing when the
// reader falls behind, so a small input can never inflate into one
// unbounded buffer.

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"iter"
	"runtime"

	"browser/js"
)

// decompressChunk is the largest output piece a decompressor yields.
const decompressChunk = 64 << 10

type compressionStream struct{ ts *transformStream }

func compressionFormat(c *Call, ctor string) string {
	c.Need(1)
	f := c.Str(0)
	switch f {
	case "gzip", "deflate", "deflate-raw":
		return f
	}
	c.TypeError("Failed to construct '%s': The provided value '%s' is not a valid enum value of type CompressionFormat.", ctor, f)
	return ""
}

// ---------------------------------------------------------------------------
// Compression

type compressor struct {
	buf bytes.Buffer
	w   io.WriteCloser
}

func newCompressor(format string) *compressor {
	c := &compressor{}
	switch format {
	case "gzip":
		c.w = gzip.NewWriter(&c.buf)
	case "deflate":
		c.w = zlib.NewWriter(&c.buf)
	default:
		c.w, _ = flate.NewWriter(&c.buf, flate.DefaultCompression)
	}
	return c
}

// pieces returns a pump source over the compressor's pending output.
func (c *compressor) pieces() func() ([]byte, bool, error) {
	return func() ([]byte, bool, error) {
		n := c.buf.Len()
		if n > decompressChunk {
			n = decompressChunk
		}
		b := bytes.Clone(c.buf.Next(n))
		return b, c.buf.Len() > 0, nil
	}
}

// ---------------------------------------------------------------------------
// Decompression

type inflateStep struct {
	data      []byte
	needInput bool
	done      bool
	err       error
}

// inflateCoro is the state shared by the transformer and the
// decompressor coroutine.
type inflateCoro struct {
	input []byte // unread compressed input
	eof   bool   // flush: no more input will come
	yield func(inflateStep) bool
	dead  bool // yield returned false (stopped)
}

var errInflateStopped = errors.New("decompression stopped")

func (ic *inflateCoro) fill() error {
	for len(ic.input) == 0 {
		if ic.eof {
			return io.EOF
		}
		if ic.dead || !ic.yield(inflateStep{needInput: true}) {
			ic.dead = true
			return errInflateStopped
		}
	}
	return nil
}

func (ic *inflateCoro) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := ic.fill(); err != nil {
		return 0, err
	}
	n := copy(p, ic.input)
	ic.input = ic.input[n:]
	return n, nil
}

func (ic *inflateCoro) ReadByte() (byte, error) {
	if err := ic.fill(); err != nil {
		return 0, err
	}
	b := ic.input[0]
	ic.input = ic.input[1:]
	return b, nil
}

func (ic *inflateCoro) send(s inflateStep) bool {
	if ic.dead {
		return false
	}
	if !ic.yield(s) {
		ic.dead = true
		return false
	}
	return true
}

// decompressor drives one inflateCoro. It is the object the cleanup is
// attached to: the coroutine does not reference it, so an abandoned
// stream stops its coroutine when collected.
type decompressor struct {
	ic       *inflateCoro
	next     func() (inflateStep, bool)
	stop     func()
	finished bool // end of the compressed data reached
	failed   bool
}

func newDecompressor(format string) *decompressor {
	ic := &inflateCoro{}
	seq := func(yield func(inflateStep) bool) {
		ic.yield = yield
		var r io.Reader
		var err error
		switch format {
		case "gzip":
			var z *gzip.Reader
			z, err = gzip.NewReader(ic)
			if err == nil {
				z.Multistream(false)
				r = z
			}
		case "deflate":
			r, err = zlib.NewReader(ic)
		default:
			r = flate.NewReader(ic)
		}
		if err != nil {
			ic.send(inflateStep{err: err})
			return
		}
		buf := make([]byte, decompressChunk)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if !ic.send(inflateStep{data: bytes.Clone(buf[:n])}) {
					return
				}
			}
			if err == io.EOF {
				ic.send(inflateStep{done: true})
				return
			}
			if err != nil {
				ic.send(inflateStep{err: err})
				return
			}
		}
	}
	next, stop := iter.Pull(seq)
	d := &decompressor{ic: ic, next: next, stop: stop}
	runtime.AddCleanup(d, func(stop func()) { stop() }, stop)
	return d
}

func (d *decompressor) fail() error {
	d.failed = true
	d.ic.input = nil
	d.stop()
	return TypeErr("The compressed data was not valid.")
}

// pieces returns the pump source for the current input (set in ic.input
// / ic.eof by the caller).
func (d *decompressor) pieces() func() ([]byte, bool, error) {
	return func() ([]byte, bool, error) {
		if d.failed {
			return nil, false, TypeErr("The compressed data was not valid.")
		}
		if d.finished {
			if len(d.ic.input) > 0 {
				return nil, false, d.trailing()
			}
			return nil, false, nil
		}
		s, ok := d.next()
		switch {
		case !ok:
			return nil, false, d.fail()
		case s.err != nil:
			if errors.Is(s.err, io.EOF) || errors.Is(s.err, io.ErrUnexpectedEOF) {
				d.failed = true
				d.stop()
				return nil, false, TypeErr("The compressed data was truncated.")
			}
			return nil, false, d.fail()
		case s.done:
			d.finished = true
			d.stop()
			if len(d.ic.input) > 0 {
				return nil, false, d.trailing()
			}
			return nil, false, nil
		case s.needInput:
			return nil, false, nil
		}
		return s.data, true, nil
	}
}

func (d *decompressor) trailing() error {
	d.failed = true
	d.ic.input = nil
	return TypeErr("Junk found after end of compressed data.")
}

// ---------------------------------------------------------------------------
// Bindings

func (st *streamsRT) installCompression() {
	w := st.w
	chunkBytes := func(chunk js.Value, ctor string) ([]byte, error) {
		b, ok := w.bufferSource(chunk)
		if !ok {
			return nil, TypeErr("Failed to execute 'transform' on '%s': chunk is not of type '(ArrayBuffer or ArrayBufferView)'.", ctor)
		}
		return b, nil
	}
	cs := w.DefineClass("CompressionStream", "", func(c *Call) js.Value {
		format := compressionFormat(c, "CompressionStream")
		comp := newCompressor(format)
		h := &compressionStream{}
		h.ts = st.newGoTransform(goTransformer{
			transform: func(ct *tsController, chunk js.Value) (*js.Object, error) {
				b, err := chunkBytes(chunk, "CompressionStream")
				if err != nil {
					return nil, err
				}
				if _, err := comp.w.Write(b); err != nil {
					return nil, TypeErr("Compression failed: %v", err)
				}
				return st.pump(ct, comp.pieces())
			},
			flush: func(ct *tsController) (*js.Object, error) {
				if err := comp.w.Close(); err != nil {
					return nil, TypeErr("Compression failed: %v", err)
				}
				return st.pump(ct, comp.pieces())
			},
		})
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 1)
	csh := func(c *Call) *compressionStream { return HostAs[*compressionStream](c) }
	cs.Getter("readable", func(c *Call) js.Value { return csh(c).ts.readable.obj.Value() })
	cs.Getter("writable", func(c *Call) js.Value { return csh(c).ts.writable.obj.Value() })

	ds := w.DefineClass("DecompressionStream", "", func(c *Call) js.Value {
		format := compressionFormat(c, "DecompressionStream")
		dec := newDecompressor(format)
		h := &compressionStream{}
		h.ts = st.newGoTransform(goTransformer{
			transform: func(ct *tsController, chunk js.Value) (*js.Object, error) {
				b, err := chunkBytes(chunk, "DecompressionStream")
				if err != nil {
					return nil, err
				}
				// the coroutine may keep the bytes across script runs
				dec.ic.input = append(dec.ic.input, b...)
				return st.pump(ct, dec.pieces())
			},
			flush: func(ct *tsController) (*js.Object, error) {
				dec.ic.eof = true
				p, err := st.pump(ct, dec.pieces())
				if err != nil {
					return nil, err
				}
				check := func() error {
					if !dec.finished {
						dec.stop()
						return TypeErr("The compressed data was truncated.")
					}
					return nil
				}
				if p == nil {
					return nil, check()
				}
				return st.then(p, func(js.Value) (js.Value, error) { return js.Undefined, check() }, nil), nil
			},
			cancel: func(js.Value) { dec.stop() },
		})
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 1)
	dsh := func(c *Call) *compressionStream { return HostAs[*compressionStream](c) }
	ds.Getter("readable", func(c *Call) js.Value { return dsh(c).ts.readable.obj.Value() })
	ds.Getter("writable", func(c *Call) js.Value { return dsh(c).ts.writable.obj.Value() })
}
