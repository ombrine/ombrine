package vnet

import (
	"context"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"
)

// TCP bounds.
const (
	maxListenBacklog = 128
	maxStreamBuffer  = 4 << 20 // bytes in flight plus unread, per direction
)

// tcpRoute is the result of routing a connection attempt.
type tcpRoute struct {
	fwd, rev time.Duration // one-way delays client->server, server->client
	seenSrc  netip.AddrPort
	host     *Host // destination host
	dst      netip.AddrPort
	leases   []lease
}

type lease struct {
	r *Router
	m *mapping
}

func (rt *tcpRoute) release() {
	for _, l := range rt.leases {
		if l.r.maps[l.m.key] == l.m {
			l.r.removeMapping(l.m)
		}
	}
	rt.leases = nil
}

// route walks the topology for a TCP connection from h (src) to dst,
// allocating NAT leases. Called with w.mu held.
func (h *Host) route(src, dst netip.AddrPort) (*tcpRoute, error) {
	rt := &tcpRoute{seenSrc: src, dst: dst}
	if h.ownsAddr(dst.Addr()) {
		rt.host = h
		return rt, nil
	}
	if src.Addr().IsLoopback() || dst.Addr().IsLoopback() {
		return nil, ErrNoRoute
	}
	if src.Addr().Is4() != dst.Addr().Is4() {
		return nil, ErrNoRoute
	}
	ifc := h.ifaceFor(src.Addr())
	if ifc == nil || !ifc.up {
		return nil, ErrNoRoute
	}
	rt.fwd += ifc.link.AB.Config().Delay
	rt.rev += ifc.link.BA.Config().Delay
	r := ifc.router
	cur := src
	for depth := 0; ; depth++ {
		if depth > maxRouteDepth {
			rt.release()
			return nil, ErrNoRoute
		}
		if ifc := r.ifaces[dst.Addr()]; ifc != nil || r.childFor(dst.Addr()) != nil {
			break
		}
		if r.isNAT() && dst.Addr() == r.cfg.PublicIP {
			rt.release()
			return nil, ErrConnRefused // no TCP hairpinning
		}
		if (r.cfg.LAN.IsValid() && r.cfg.LAN.Contains(dst.Addr())) || r.parent == nil {
			rt.release()
			return nil, ErrNoRoute
		}
		if r.isNAT() {
			if dst.Addr().Is4() != r.cfg.PublicIP.Is4() {
				rt.release()
				return nil, ErrNoRoute
			}
			m := r.outboundMapping(protoTCP, cur, dst)
			if m == nil {
				rt.release()
				return nil, ErrTooManyPorts
			}
			rt.leases = append(rt.leases, lease{r, m})
			cur = netip.AddrPortFrom(r.cfg.PublicIP, m.ext)
		}
		rt.fwd += r.up.AB.Config().Delay
		rt.rev += r.up.BA.Config().Delay
		r = r.parent
	}
	rt.seenSrc = cur
	// Descend to the destination.
	for depth := 0; ; depth++ {
		if depth > maxRouteDepth {
			rt.release()
			return nil, ErrNoRoute
		}
		if ifc := r.ifaces[dst.Addr()]; ifc != nil {
			if !ifc.up {
				rt.release()
				return nil, ErrNoRoute
			}
			rt.fwd += ifc.link.BA.Config().Delay
			rt.rev += ifc.link.AB.Config().Delay
			rt.host = ifc.host
			return rt, nil
		}
		c := r.childFor(dst.Addr())
		if c == nil {
			rt.release()
			return nil, ErrNoRoute
		}
		if c.isNAT() {
			rt.release()
			return nil, ErrConnRefused // inbound TCP to a NATed host
		}
		rt.fwd += c.up.BA.Config().Delay
		rt.rev += c.up.AB.Config().Delay
		r = c
	}
}

type dialState struct {
	mu        sync.Mutex
	done      chan dialResult
	abandoned bool
}

type dialResult struct {
	c   *Conn
	err error
}

// DialTCP opens a TCP connection (rtc.Net). Setup takes one round trip of
// virtual time; it fails with ErrConnRefused when nothing listens and
// ErrNoRoute when the destination is unreachable (inbound to a NATed host
// included). ctx cancellation abandons the attempt.
func (h *Host) DialTCP(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	c, err := h.DialTCPConn(ctx, local, remote)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// DialTCPConn is DialTCP returning the concrete type.
func (h *Host) DialTCPConn(ctx context.Context, local netip.Addr, remote netip.AddrPort) (*Conn, error) {
	remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
	if !remote.IsValid() || remote.Port() == 0 || remote.Addr().IsUnspecified() {
		return nil, errInvalidTarget
	}
	w := h.w
	w.lock()
	la, err := h.pickLocal(local, remote.Addr().Is4(), true)
	if err != nil {
		w.unlock()
		return nil, err
	}
	port, err := h.ephemeral(la, true)
	if err != nil {
		w.unlock()
		return nil, err
	}
	src := netip.AddrPortFrom(la, port)
	rt, err := h.route(src, remote)
	if err != nil {
		w.unlock()
		return nil, err
	}
	h.tcpUsed[src] = true
	ds := &dialState{done: make(chan dialResult, 1)}
	finish := func(res dialResult) {
		ds.mu.Lock()
		ab := ds.abandoned
		ds.mu.Unlock()
		if ab {
			if res.c != nil {
				res.c.Close()
			}
			return
		}
		ds.done <- res
	}
	releaseSrc := func() {
		w.lock()
		delete(h.tcpUsed, src)
		rt.release()
		w.unlock()
	}
	w.Clock.AfterFunc(rt.fwd, func() {
		w.lock()
		l := rt.host.lis[rt.dst]
		if l == nil {
			any := netip.IPv4Unspecified()
			if !rt.dst.Addr().Is4() {
				any = netip.IPv6Unspecified()
			}
			l = rt.host.lis[netip.AddrPortFrom(any, rt.dst.Port())]
		}
		w.unlock()
		var client *Conn
		if l != nil {
			cc, sc := newConnPair(w, src, rt.dst, rt.seenSrc, rt.fwd, rt.rev)
			cc.onClose = releaseSrc
			if l.enqueue(sc) {
				client = cc
			}
		}
		w.Clock.AfterFunc(rt.rev, func() {
			if client == nil {
				releaseSrc()
				finish(dialResult{err: ErrConnRefused})
				return
			}
			finish(dialResult{c: client})
		})
	})
	w.unlock()
	select {
	case res := <-ds.done:
		return res.c, res.err
	case <-ctx.Done():
		ds.mu.Lock()
		ds.abandoned = true
		ds.mu.Unlock()
		select { // raced with completion
		case res := <-ds.done:
			if res.c != nil {
				res.c.Close()
			}
		default:
		}
		return nil, ctx.Err()
	}
}

// Listener is a virtual TCP listener.
type Listener struct {
	h    *Host
	addr netip.AddrPort

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []*Conn
	closed bool
}

// ListenTCP listens on local (unspecified address: every address of the
// host; port 0: ephemeral).
func (h *Host) ListenTCP(local netip.AddrPort) (*Listener, error) {
	w := h.w
	w.lock()
	defer w.unlock()
	a := local.Addr().Unmap()
	if !a.IsValid() {
		a = netip.IPv4Unspecified()
	}
	if !a.IsUnspecified() && !h.ownsAddr(a) {
		return nil, ErrAddrNotAvail
	}
	port := local.Port()
	if port == 0 {
		var err error
		if port, err = h.ephemeral(a, true); err != nil {
			return nil, err
		}
	}
	ap := netip.AddrPortFrom(a, port)
	if h.tcpUsed[ap] {
		return nil, ErrAddrInUse
	}
	l := &Listener{h: h, addr: ap}
	l.cond = sync.NewCond(&l.mu)
	h.tcpUsed[ap] = true
	h.lis[ap] = l
	return l, nil
}

func (l *Listener) enqueue(c *Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || len(l.queue) >= maxListenBacklog {
		return false
	}
	l.queue = append(l.queue, c)
	l.cond.Broadcast()
	return true
}

// Accept waits for a connection.
func (l *Listener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.queue) == 0 && !l.closed {
		l.cond.Wait()
	}
	if l.closed {
		return nil, errClosed
	}
	c := l.queue[0]
	l.queue[0] = nil
	l.queue = l.queue[1:]
	return c, nil
}

// TryAccept returns a queued connection without blocking.
func (l *Listener) TryAccept() (*Conn, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || len(l.queue) == 0 {
		return nil, false
	}
	c := l.queue[0]
	l.queue[0] = nil
	l.queue = l.queue[1:]
	return c, true
}

// Close stops listening; queued connections are reset.
func (l *Listener) Close() error {
	w := l.h.w
	w.lock()
	if l.h.lis[l.addr] == l {
		delete(l.h.lis, l.addr)
		delete(l.h.tcpUsed, l.addr)
	}
	w.unlock()
	l.mu.Lock()
	q := l.queue
	l.queue = nil
	already := l.closed
	l.closed = true
	l.cond.Broadcast()
	l.mu.Unlock()
	if !already {
		for _, c := range q {
			c.Close()
		}
	}
	return nil
}

// Addr returns the listening address.
func (l *Listener) Addr() net.Addr { return net.TCPAddrFromAddrPort(l.addr) }

// AddrPort returns the listening address.
func (l *Listener) AddrPort() netip.AddrPort { return l.addr }

// stream is one direction of a connection.
type stream struct {
	buf          []byte
	inflight     int
	eof          bool // the writer's FIN arrived
	readerClosed bool
	writerClosed bool
}

type connPair struct {
	mu   sync.Mutex
	cond *sync.Cond
	dirs [2]stream // dirs[i]: data flowing toward side i
}

// Conn is one end of a virtual TCP connection (net.Conn).
type Conn struct {
	w             *World
	p             *connPair
	side          int
	local, remote netip.AddrPort
	delay         time.Duration // toward the peer
	onClose       func()

	// guarded by p.mu
	closed     bool
	rdl, wdl   time.Time
	rdTm, wdTm *Timer
}

func newConnPair(w *World, clientSrc, serverAddr, seenSrc netip.AddrPort, fwd, rev time.Duration) (client, server *Conn) {
	p := &connPair{}
	p.cond = sync.NewCond(&p.mu)
	client = &Conn{w: w, p: p, side: 0, local: clientSrc, remote: serverAddr, delay: fwd}
	server = &Conn{w: w, p: p, side: 1, local: serverAddr, remote: seenSrc, delay: rev}
	return
}

func (c *Conn) in() *stream  { return &c.p.dirs[c.side] }
func (c *Conn) out() *stream { return &c.p.dirs[1-c.side] }

func (c *Conn) deadlinePassed(t time.Time) bool {
	return !t.IsZero() && !c.w.Clock.Now().Before(t)
}

// Read reads delivered bytes; io.EOF after the peer's FIN.
func (c *Conn) Read(b []byte) (int, error) {
	p := c.p
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		in := c.in()
		if c.closed {
			return 0, errClosed
		}
		if len(in.buf) > 0 {
			if len(b) == 0 {
				return 0, nil
			}
			n := copy(b, in.buf)
			in.buf = in.buf[n:]
			if len(in.buf) == 0 {
				in.buf = nil
			}
			p.cond.Broadcast()
			return n, nil
		}
		if in.eof {
			return 0, io.EOF
		}
		if c.deadlinePassed(c.rdl) {
			return 0, errTimeout
		}
		p.cond.Wait()
	}
}

// Write queues b for delivery after the one-way delay. It blocks while
// the peer's buffer is full (flow control), until the write deadline.
func (c *Conn) Write(b []byte) (int, error) {
	p := c.p
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for len(b) > 0 {
		out := c.out()
		if c.closed || out.writerClosed {
			return total, errClosed
		}
		if out.readerClosed {
			return total, ErrConnReset
		}
		if c.deadlinePassed(c.wdl) {
			return total, errTimeout
		}
		room := maxStreamBuffer - out.inflight - len(out.buf)
		if room <= 0 {
			p.cond.Wait()
			continue
		}
		n := min(room, len(b))
		chunk := append([]byte(nil), b[:n]...)
		out.inflight += n
		c.w.Clock.AfterFunc(c.delay, func() {
			p.mu.Lock()
			out.inflight -= len(chunk)
			if !out.readerClosed {
				out.buf = append(out.buf, chunk...)
			}
			p.cond.Broadcast()
			p.mu.Unlock()
		})
		b = b[n:]
		total += n
	}
	return total, nil
}

// CloseWrite sends a FIN: the peer reads io.EOF after the data in flight.
func (c *Conn) CloseWrite() error {
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	if c.closed {
		return errClosed
	}
	c.finLocked()
	return nil
}

func (c *Conn) finLocked() {
	out := c.out()
	if out.writerClosed {
		return
	}
	out.writerClosed = true
	p := c.p
	c.w.Clock.AfterFunc(c.delay, func() {
		p.mu.Lock()
		out.eof = true
		p.cond.Broadcast()
		p.mu.Unlock()
	})
}

// Close closes both directions; unread data is discarded and later
// arrivals are dropped.
func (c *Conn) Close() error {
	p := c.p
	p.mu.Lock()
	if c.closed {
		p.mu.Unlock()
		return nil
	}
	c.finLocked()
	c.closed = true
	in := c.in()
	in.readerClosed = true
	in.buf = nil
	c.rdTm.Stop()
	c.wdTm.Stop()
	p.cond.Broadcast()
	onClose := c.onClose
	c.onClose = nil
	p.mu.Unlock()
	if onClose != nil {
		onClose()
	}
	return nil
}

// LocalAddr returns the local address.
func (c *Conn) LocalAddr() net.Addr { return net.TCPAddrFromAddrPort(c.local) }

// RemoteAddr returns the peer address as this side sees it (after NAT).
func (c *Conn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(c.remote) }

// SetDeadline sets both deadlines (virtual time).
func (c *Conn) SetDeadline(t time.Time) error {
	c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

// SetReadDeadline sets the read deadline in virtual time.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	c.rdl = t
	c.rdTm.Stop()
	c.rdTm = c.wakeAt(t)
	return nil
}

// SetWriteDeadline sets the write deadline in virtual time.
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	c.wdl = t
	c.wdTm.Stop()
	c.wdTm = c.wakeAt(t)
	return nil
}

func (c *Conn) wakeAt(t time.Time) *Timer {
	if t.IsZero() {
		return nil
	}
	p := c.p
	return c.w.Clock.At(t, func() {
		p.mu.Lock()
		p.cond.Broadcast()
		p.mu.Unlock()
	})
}
