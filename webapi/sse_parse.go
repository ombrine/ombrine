package webapi

// Server-sent events stream parser (HTML "Parsing an event stream",
// with Chromium's EventSourceParser behaviour). Pure Go, no JS: the
// EventSource binding (eventsource.go) feeds it the body chunks as they
// arrive.
//
// The stream is UTF-8; a leading BOM is dropped once. Lines end with
// CRLF, LF or CR (a CR at the end of one chunk and an LF at the start of
// the next are one line end). Fields are compared as bytes and values
// decoded as UTF-8 with replacement (per line, which equals decoding the
// stream: line ends are ASCII). Hostile servers are bounded by
// sseMaxBuffer: a line, or the data of one event, longer than that fails
// the parser (Feed returns errSSETooLong; the binding fails the
// connection without reconnecting, so an endless line cannot keep a
// connection busy forever). Chromium sets no limit.

import (
	"errors"

	"browser/netload"
)

// sseMaxBuffer bounds the bytes of an unfinished line and the data
// buffer of an unfinished event.
const sseMaxBuffer = 4 << 20

// sseMaxRetry is the largest reconnection time accepted from a retry
// field (ms); larger values are clamped (the binding clamps further).
const sseMaxRetry = 1 << 40

var errSSETooLong = errors.New("event stream line or event exceeds the size limit")

// sseEvent is a dispatched event.
type sseEvent struct {
	Type        string // "message" when the stream gave none
	Data        string
	LastEventID string
}

// sseParser is the state of one connection's event stream. The zero
// value is ready; Reset prepares it for a new connection (the last event
// ID survives reconnections).
type sseParser struct {
	line    []byte // unfinished line
	afterCR bool   // the previous byte was a CR: skip one LF
	bomDone bool
	bom     int // BOM bytes matched so far

	data   []byte
	event  []byte
	idBuf  string // last event ID buffer
	LastID string // last event ID string (the Last-Event-ID header)

	// Retry is the reconnection time set by the last valid retry field
	// (ms), or -1.
	Retry int64

	limit int // sseMaxBuffer unless set (tests)
	err   error
}

func newSSEParser() *sseParser { return &sseParser{Retry: -1} }

// Reset starts a new connection: buffers are emptied, the last event ID
// is kept (it is sent as Last-Event-ID and remains the default for
// events of the new connection).
func (p *sseParser) Reset() {
	p.line = p.line[:0]
	p.afterCR, p.bomDone, p.bom = false, false, 0
	p.data, p.event = p.data[:0], p.event[:0]
	p.idBuf = p.LastID // as Chromium: a new connection's parser starts from it
	p.err = nil
}

func (p *sseParser) max() int {
	if p.limit > 0 {
		return p.limit
	}
	return sseMaxBuffer
}

// Feed parses the next chunk of the body and returns the events it
// completed, in order (Retry and LastID are updated as a side effect).
// After an error the parser accepts nothing until Reset.
func (p *sseParser) Feed(b []byte) ([]sseEvent, error) {
	if p.err != nil {
		return nil, p.err
	}
	if !p.bomDone {
		// drop a leading U+FEFF (EF BB BF), possibly split across chunks
		const bom = "\xef\xbb\xbf"
		for len(b) > 0 && p.bom < 3 && b[0] == bom[p.bom] {
			b = b[1:]
			p.bom++
		}
		switch {
		case p.bom == 3:
			p.bomDone = true
		case len(b) > 0:
			// not a BOM after all: the matched bytes are content
			p.bomDone = true
			pre := []byte(bom[:p.bom])
			p.bom = 0
			if len(pre) > 0 {
				b = append(pre, b...)
			}
		default:
			return nil, nil // all consumed by a BOM prefix: wait
		}
	}
	var out []sseEvent
	for len(b) > 0 {
		if p.afterCR {
			p.afterCR = false
			if b[0] == '\n' {
				b = b[1:]
				continue
			}
		}
		i := 0
		for i < len(b) && b[i] != '\n' && b[i] != '\r' {
			i++
		}
		if i == len(b) {
			if len(p.line)+i > p.max() {
				return out, p.fail()
			}
			p.line = append(p.line, b...)
			break
		}
		var line []byte
		if len(p.line) > 0 {
			if len(p.line)+i > p.max() {
				return out, p.fail()
			}
			p.line = append(p.line, b[:i]...)
			line = p.line
		} else {
			if i > p.max() {
				return out, p.fail()
			}
			line = b[:i]
		}
		p.afterCR = b[i] == '\r'
		b = b[i+1:]
		ev, ok, err := p.processLine(line)
		p.line = p.line[:0]
		if err != nil {
			return out, err
		}
		if ok {
			out = append(out, ev)
		}
	}
	if cap(p.line) > 64<<10 && len(p.line) == 0 {
		p.line = nil // do not keep a huge buffer after a long line
	}
	return out, nil
}

func (p *sseParser) fail() error {
	p.err = errSSETooLong
	p.line, p.data, p.event = nil, nil, nil
	return p.err
}

// processLine handles one complete line; ok reports a dispatched event.
func (p *sseParser) processLine(line []byte) (ev sseEvent, ok bool, err error) {
	if len(line) == 0 {
		return p.dispatch()
	}
	if line[0] == ':' {
		return ev, false, nil // comment
	}
	field, value := line, []byte(nil)
	for i, c := range line {
		if c == ':' {
			field, value = line[:i], line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
			break
		}
	}
	switch string(field) {
	case "event":
		p.event = append(p.event[:0], value...)
	case "data":
		if len(p.data)+len(value)+1 > p.max() {
			return ev, false, p.fail()
		}
		p.data = append(p.data, value...)
		p.data = append(p.data, '\n')
	case "id":
		for _, c := range value {
			if c == 0 {
				return ev, false, nil // an id with U+0000 is ignored
			}
		}
		p.idBuf = netload.DecodeUTF8(value)
	case "retry":
		if len(value) == 0 {
			return ev, false, nil
		}
		var n int64
		for _, c := range value {
			if c < '0' || c > '9' {
				return ev, false, nil
			}
			if n < sseMaxRetry {
				n = n*10 + int64(c-'0')
			}
		}
		p.Retry = min(n, sseMaxRetry)
	}
	return ev, false, nil
}

// dispatch implements "dispatch the event" at an empty line.
func (p *sseParser) dispatch() (ev sseEvent, ok bool, err error) {
	p.LastID = p.idBuf
	if len(p.data) == 0 {
		p.event = p.event[:0]
		return ev, false, nil
	}
	ev = sseEvent{Type: "message", Data: netload.DecodeUTF8(p.data[:len(p.data)-1]), LastEventID: p.LastID}
	if len(p.event) > 0 {
		ev.Type = netload.DecodeUTF8(p.event)
	}
	if cap(p.data) > 64<<10 {
		p.data = nil
	} else {
		p.data = p.data[:0]
	}
	p.event = p.event[:0]
	return ev, true, nil
}
