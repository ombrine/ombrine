package vnet

import (
	"fmt"
	"net/netip"
	"sync"

	"browser/rtc"
)

// Socket receive queue bounds.
const (
	maxQueuedDatagrams = 512
	maxQueuedBytes     = 4 << 20
)

// SocketStats counts what a UDP socket did.
type SocketStats struct {
	Sent, Received uint64 // datagrams
	QueueDropped   uint64 // arrived while the receive queue was full
}

type dgram struct {
	from netip.AddrPort
	data []byte
}

// UDPConn is a virtual UDP socket (rtc.PacketConn).
type UDPConn struct {
	host  *Host
	local netip.AddrPort

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []dgram
	qbytes int
	closed bool
	notify func()
	stats  SocketStats
}

var _ rtc.PacketConn = (*UDPConn)(nil)

// LocalAddr returns the bound address.
func (c *UDPConn) LocalAddr() netip.AddrPort { return c.local }

// enqueue queues p; returns the notify hook to run after unlocking.
func (c *UDPConn) enqueue(p *packet) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if len(c.queue) >= maxQueuedDatagrams || c.qbytes+len(p.data) > maxQueuedBytes {
		c.stats.QueueDropped++
		return nil
	}
	c.queue = append(c.queue, dgram{from: p.src, data: p.data})
	c.qbytes += len(p.data)
	c.stats.Received++
	c.cond.Broadcast()
	return c.notify
}

// ReadFrom blocks until a datagram is delivered (at virtual time) or the
// socket is closed (rtc.ErrClosed).
func (c *UDPConn) ReadFrom(p []byte) (int, netip.AddrPort, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.queue) == 0 && !c.closed {
		c.cond.Wait()
	}
	if c.closed {
		return 0, netip.AddrPort{}, errClosed
	}
	return c.popLocked(p)
}

// TryReadFrom returns the next queued datagram without blocking.
func (c *UDPConn) TryReadFrom(p []byte) (n int, from netip.AddrPort, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.queue) == 0 {
		return 0, netip.AddrPort{}, false
	}
	n, from, _ = c.popLocked(p)
	return n, from, true
}

func (c *UDPConn) popLocked(p []byte) (int, netip.AddrPort, error) {
	d := c.queue[0]
	c.queue[0] = dgram{}
	c.queue = c.queue[1:]
	if len(c.queue) == 0 {
		c.queue = nil
	}
	c.qbytes -= len(d.data)
	return copy(p, d.data), d.from, nil
}

// Pending returns the number of queued datagrams.
func (c *UDPConn) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue)
}

// SetNotify installs fn, called on the clock goroutine (outside vnet
// locks) after each datagram is queued. fn may call TryReadFrom and
// WriteTo.
func (c *UDPConn) SetNotify(fn func()) {
	c.mu.Lock()
	c.notify = fn
	c.mu.Unlock()
}

// Stats returns the socket counters.
func (c *UDPConn) Stats() SocketStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// WriteTo sends a datagram; it never blocks. Unroutable destinations and
// full queues drop silently.
func (c *UDPConn) WriteTo(p []byte, to netip.AddrPort) (int, error) {
	to = netip.AddrPortFrom(to.Addr().Unmap(), to.Port())
	if !to.IsValid() || to.Port() == 0 || to.Addr().IsUnspecified() {
		return 0, errInvalidTarget
	}
	if len(p) > maxUDPPayload {
		return 0, fmt.Errorf("vnet: datagram of %d bytes: %w", len(p), rtc.ErrTooLarge)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, errClosed
	}
	c.stats.Sent++
	c.mu.Unlock()
	data := append([]byte(nil), p...)
	w := c.host.w
	w.lock()
	c.host.sendUDP(c, data, to)
	w.unlock()
	return len(p), nil
}

// Close closes the socket; blocked ReadFrom calls return rtc.ErrClosed.
func (c *UDPConn) Close() error {
	w := c.host.w
	w.lock()
	if c.host.udp[c.local] == c {
		delete(c.host.udp, c.local)
	}
	w.unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.queue = nil
	c.qbytes = 0
	c.cond.Broadcast()
	return nil
}
