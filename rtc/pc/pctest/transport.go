package pctest

import (
	"sync"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/pc"
)

// Packet kinds on a Transport pipe (one tag byte; there is no DTLS or SRTP
// to demultiplex by RFC 7983).
const (
	tagRTP  = 1
	tagRTCP = 2
	tagSCTP = 3
)

// Transport is a plaintext pc.Transport over one End of a Pipe. It is
// "connected" from creation until Close.
type Transport struct {
	end *End

	mu      sync.Mutex
	h       pc.TransportHandler
	state   pc.TransportState
	unknown uint64
}

var _ pc.Transport = (*Transport)(nil)

// NewTransportPair returns two connected transports over a new Pipe.
func NewTransportPair(clk *vnet.Clock, cfg vnet.LinkConfig, seed uint64) (a, b *Transport, p *Pipe) {
	p = NewPipe(clk, cfg, seed)
	return NewTransport(p.A), NewTransport(p.B), p
}

// NewTransport wraps an End; deliveries go to the handler.
func NewTransport(e *End) *Transport {
	t := &Transport{end: e, state: pc.TransportConnected}
	e.SetReceiver(t.receive)
	return t
}

func (t *Transport) write(tag byte, pkt []byte) error {
	t.mu.Lock()
	st := t.state
	t.mu.Unlock()
	if st == pc.TransportClosed {
		return rtc.ErrClosed
	}
	b := make([]byte, 1+len(pkt))
	b[0] = tag
	copy(b[1:], pkt)
	return t.end.Send(b)
}

// WriteRTP implements pc.Transport.
func (t *Transport) WriteRTP(pkt []byte) error { return t.write(tagRTP, pkt) }

// WriteRTCP implements pc.Transport.
func (t *Transport) WriteRTCP(pkt []byte) error { return t.write(tagRTCP, pkt) }

// WriteSCTP implements pc.Transport.
func (t *Transport) WriteSCTP(pkt []byte) error { return t.write(tagSCTP, pkt) }

// SetHandler implements pc.Transport.
func (t *Transport) SetHandler(h pc.TransportHandler) {
	t.mu.Lock()
	t.h = h
	t.mu.Unlock()
}

// State implements pc.Transport.
func (t *Transport) State() pc.TransportState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// SetState simulates a transport state change (disconnect, failure) and
// notifies the handler.
func (t *Transport) SetState(s pc.TransportState) {
	t.mu.Lock()
	t.state = s
	fn := t.h.StateChange
	t.mu.Unlock()
	if fn != nil {
		fn(s)
	}
}

// Close implements pc.Transport.
func (t *Transport) Close() error {
	t.SetState(pc.TransportClosed)
	t.end.Close()
	return nil
}

// Unknown counts received datagrams with an unknown tag.
func (t *Transport) Unknown() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unknown
}

func (t *Transport) receive(b []byte) {
	t.mu.Lock()
	h, st := t.h, t.state
	if st == pc.TransportClosed || st == pc.TransportDisconnected || st == pc.TransportFailed {
		t.mu.Unlock()
		return
	}
	var fn func([]byte)
	if len(b) > 0 {
		switch b[0] {
		case tagRTP:
			fn = h.RTP
		case tagRTCP:
			fn = h.RTCP
		case tagSCTP:
			fn = h.SCTP
		}
	}
	if fn == nil && (len(b) == 0 || b[0] < tagRTP || b[0] > tagSCTP) {
		t.unknown++
	}
	t.mu.Unlock()
	if fn != nil {
		fn(b[1:])
	}
}
