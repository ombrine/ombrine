package turn

import (
	"encoding/binary"
	"fmt"

	"browser/rtc"
	"browser/rtc/stun"
)

// MaxFrame bounds one framed message on a TURN TCP/TLS connection: the
// largest STUN message or a padded ChannelData message with a 16-bit
// length.
const MaxFrame = stun.MaxMessageSize

// Framer splits a TURN-over-TCP/TLS byte stream into STUN and ChannelData
// messages (RFC 8656 12.5: ChannelData is padded to a multiple of 4 bytes
// on streams). Its buffer is bounded by MaxFrame plus one read.
type Framer struct {
	buf []byte
	off int
}

// Push appends stream bytes. It fails (and the connection must be closed)
// when the buffered bytes would exceed the bound.
func (f *Framer) Push(b []byte) error {
	if f.off > 0 && f.off == len(f.buf) {
		f.buf, f.off = f.buf[:0], 0
	}
	if len(f.buf)-f.off+len(b) > 2*MaxFrame {
		return fmt.Errorf("turn: stream buffer over %d bytes: %w", 2*MaxFrame, rtc.ErrTooLarge)
	}
	if f.off > 0 && len(f.buf)+len(b) > cap(f.buf) {
		n := copy(f.buf, f.buf[f.off:])
		f.buf, f.off = f.buf[:n], 0
	}
	f.buf = append(f.buf, b...)
	return nil
}

// Next returns the next complete message (valid until the next Push), or
// ok=false when more bytes are needed. An error means the stream is not
// TURN framing; the connection must be closed.
func (f *Framer) Next() (msg []byte, ok bool, err error) {
	b := f.buf[f.off:]
	if len(b) < 4 {
		return nil, false, nil
	}
	var n int
	switch {
	case b[0]&0xc0 == 0:
		n = stun.Size(b)
		if n%4 != 0 {
			return nil, false, fmt.Errorf("turn: bad STUN length on stream: %w", rtc.ErrCorrupt)
		}
	case IsChannelData(b):
		n = 4 + (int(binary.BigEndian.Uint16(b[2:]))+3)&^3
	default:
		return nil, false, fmt.Errorf("turn: unexpected byte 0x%02x on stream: %w", b[0], rtc.ErrCorrupt)
	}
	if len(b) < n {
		return nil, false, nil
	}
	f.off += n
	return b[:n:n], true, nil
}

// Buffered returns the number of bytes waiting for a complete message.
func (f *Framer) Buffered() int { return len(f.buf) - f.off }
