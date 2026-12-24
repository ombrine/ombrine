package assistant

import (
	"bufio"
	"bytes"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Server-sent events (the streaming format of every supported API),
// parsed with bounds: a hostile endpoint can send a line, an event or a
// stream of any length, or stall, and we only ever buffer
// Limits.MaxEvent bytes and wait Limits.Idle between bytes.

// Limits bounds what one model call may receive.
type Limits struct {
	MaxLine   int           // longest SSE line (bytes)
	MaxEvent  int           // largest event data (bytes)
	MaxStream int64         // total bytes of one response stream
	MaxEvents int           // events per response stream
	Idle      time.Duration // longest silence between bytes once the response started
	MaxText   int           // assembled answer text (bytes)
	MaxArgs   int           // one tool call's argument JSON (bytes)
	MaxCalls  int           // tool calls in one response
	MaxError  int           // error response body read (bytes)
	MaxBody   int64         // non-streaming JSON bodies (model lists)
}

// DefaultLimits are the limits used when a provider does not set its own.
var DefaultLimits = Limits{
	MaxLine:   4 << 20,
	MaxEvent:  8 << 20,
	MaxStream: 64 << 20,
	MaxEvents: 500000,
	Idle:      90 * time.Second,
	MaxText:   2 << 20,
	MaxArgs:   1 << 20,
	MaxCalls:  64,
	MaxError:  64 << 10,
	MaxBody:   8 << 20,
}

// sseEvent is one dispatched event.
type sseEvent struct {
	Name string // "event:" field ("" = message)
	Data []byte // joined "data:" lines; valid until the next call
}

// sseReader reads events from a stream.
type sseReader struct {
	br      *bufio.Reader
	lim     Limits
	total   int64
	events  int
	data    bytes.Buffer
	name    string
	line    []byte
	pending [][]byte
	idle    *idleReader
	started bool // the first line was read (a leading BOM is dropped)
}

// newSSEReader wraps body (closed by the caller). If lim.Idle > 0 the
// body is closed when no byte arrives for that long, and the read fails
// with ErrStalled.
func newSSEReader(body io.ReadCloser, lim Limits) *sseReader {
	r := &sseReader{lim: lim}
	var src io.Reader = body
	if lim.Idle > 0 {
		r.idle = newIdleReader(body, lim.Idle)
		src = r.idle
	}
	r.br = bufio.NewReaderSize(src, 64<<10)
	return r
}

// close stops the idle timer.
func (r *sseReader) close() {
	if r.idle != nil {
		r.idle.stop()
	}
}

// readLine returns the next line without its terminator (CR, LF or CRLF).
func (r *sseReader) readLine() ([]byte, error) {
	r.line = r.line[:0]
	for {
		chunk, err := r.br.ReadSlice('\n')
		r.total += int64(len(chunk))
		if r.lim.MaxStream > 0 && r.total > r.lim.MaxStream {
			return nil, ErrTooLarge
		}
		if len(r.line)+len(chunk) > r.lim.MaxLine {
			return nil, ErrTooLarge
		}
		r.line = append(r.line, chunk...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if r.idle != nil && r.idle.stalled() {
				return nil, ErrStalled
			}
			if err == io.EOF && len(r.line) > 0 {
				return r.line, nil // last line without terminator
			}
			return nil, err
		}
		l := r.line[:len(r.line)-1]
		if n := len(l); n > 0 && l[n-1] == '\r' {
			l = l[:n-1]
		}
		return l, nil
	}
}

// nextLine returns the next logical line: physical lines are split at
// bare CRs too (the spec allows CR, LF and CRLF terminators).
func (r *sseReader) nextLine() ([]byte, error) {
	if len(r.pending) > 0 {
		l := r.pending[0]
		r.pending = r.pending[1:]
		return l, nil
	}
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(line, '\r') < 0 {
		return line, nil
	}
	parts := bytes.Split(line, []byte{'\r'})
	if len(parts) > 4096 {
		return nil, ErrTooLarge
	}
	r.pending = parts[1:]
	return parts[0], nil
}

// next returns the next event, io.EOF at the end of the stream.
func (r *sseReader) next() (sseEvent, error) {
	r.data.Reset()
	r.name = ""
	have := false
	for {
		l, err := r.nextLine()
		if err != nil {
			if err == io.EOF && have {
				return r.dispatch()
			}
			return sseEvent{}, err
		}
		if !r.started {
			r.started = true
			l = bytes.TrimPrefix(l, []byte("\xef\xbb\xbf")) // one leading BOM (WHATWG)
		}
		if len(l) == 0 {
			if have {
				return r.dispatch()
			}
			// a block without data lines (event: ping) is not an event
			if r.name != "" {
				r.name = ""
				r.events++
				if r.lim.MaxEvents > 0 && r.events > r.lim.MaxEvents {
					return sseEvent{}, ErrTooLarge
				}
			}
			continue
		}
		if l[0] == ':' {
			continue // comment (keep-alive, ": OPENROUTER PROCESSING")
		}
		field, value := l, []byte(nil)
		if i := bytes.IndexByte(l, ':'); i >= 0 {
			field, value = l[:i], l[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		switch string(field) {
		case "data":
			if r.data.Len()+len(value)+1 > r.lim.MaxEvent {
				return sseEvent{}, ErrTooLarge
			}
			r.data.Write(value)
			r.data.WriteByte('\n')
			have = true
		case "event":
			if len(value) > 128 {
				value = value[:128]
			}
			r.name = string(value)
		default:
			// id, retry and unknown fields are ignored
		}
	}
}

func (r *sseReader) dispatch() (sseEvent, error) {
	r.events++
	if r.lim.MaxEvents > 0 && r.events > r.lim.MaxEvents {
		return sseEvent{}, ErrTooLarge
	}
	d := r.data.Bytes()
	if n := len(d); n > 0 && d[n-1] == '\n' {
		d = d[:n-1]
	}
	return sseEvent{Name: r.name, Data: d}, nil
}

// idleReader closes its source when Read sees no data for d.
type idleReader struct {
	src   io.ReadCloser
	d     time.Duration
	t     *time.Timer
	fired atomic.Bool
	once  sync.Once
}

func newIdleReader(src io.ReadCloser, d time.Duration) *idleReader {
	ir := &idleReader{src: src, d: d}
	ir.t = time.AfterFunc(d, func() {
		ir.fired.Store(true)
		_ = src.Close()
	})
	return ir
}

func (ir *idleReader) Read(p []byte) (int, error) {
	n, err := ir.src.Read(p)
	if n > 0 && !ir.fired.Load() {
		ir.t.Reset(ir.d)
	}
	return n, err
}

func (ir *idleReader) stalled() bool { return ir.fired.Load() }
func (ir *idleReader) stop()         { ir.once.Do(func() { ir.t.Stop() }) }
