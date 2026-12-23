package pctest

import (
	"sync"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

// MaxQueue bounds the datagrams an End holds for Recv; later deliveries
// are dropped and counted.
const MaxQueue = 4096

// Pipe is a pair of connected datagram endpoints.
type Pipe struct {
	A, B *End
	Link *vnet.Link // Link.AB carries A->B, Link.BA carries B->A
}

// NewPipe connects two Ends with cfg in both directions; seed makes the
// impairments reproducible.
func NewPipe(clk *vnet.Clock, cfg vnet.LinkConfig, seed uint64) *Pipe {
	l := vnet.NewLink(clk, cfg, seed)
	a := &End{clk: clk, out: l.AB}
	b := &End{clk: clk, out: l.BA}
	a.peer, b.peer = b, a
	return &Pipe{A: a, B: b, Link: l}
}

// End is one side of a Pipe. Goroutine-safe.
type End struct {
	clk  *vnet.Clock
	out  *vnet.Hop
	peer *End

	mu      sync.Mutex
	queue   [][]byte
	recv    func(p []byte)
	closed  bool
	dropped uint64
}

// Send copies p and offers it to the link toward the peer. It returns
// rtc.ErrClosed after Close; drops by the link are silent (see Stats).
func (e *End) Send(p []byte) error {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return rtc.ErrClosed
	}
	c := append([]byte(nil), p...)
	peer := e.peer
	e.out.Send(len(c), func() { peer.deliver(c) })
	return nil
}

func (e *End) deliver(p []byte) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if fn := e.recv; fn != nil {
		e.mu.Unlock()
		fn(p)
		return
	}
	if len(e.queue) >= MaxQueue {
		e.dropped++
		e.mu.Unlock()
		return
	}
	e.queue = append(e.queue, p)
	e.mu.Unlock()
}

// SetReceiver makes deliveries call fn (on the goroutine advancing the
// clock) instead of queueing them for Recv. Nil restores queueing.
func (e *End) SetReceiver(fn func(p []byte)) {
	e.mu.Lock()
	e.recv = fn
	e.mu.Unlock()
}

// Recv pops the oldest delivered datagram.
func (e *End) Recv() ([]byte, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.queue) == 0 {
		return nil, false
	}
	p := e.queue[0]
	e.queue[0] = nil
	e.queue = e.queue[1:]
	return p, true
}

// Pending returns the number of queued datagrams.
func (e *End) Pending() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queue)
}

// Dropped returns deliveries dropped because the queue was full.
func (e *End) Dropped() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dropped
}

// Stats returns the counters of the link direction leaving this End.
func (e *End) Stats() vnet.LinkStats { return e.out.Stats() }

// Close stops sending and receiving; in-flight datagrams are discarded on
// arrival.
func (e *End) Close() {
	e.mu.Lock()
	e.closed = true
	e.queue = nil
	e.mu.Unlock()
}
