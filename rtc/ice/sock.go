package ice

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"time"

	"browser/rtc"
	"browser/rtc/turn"
)

// I/O plumbing: the only goroutines of the agent are socket readers, TCP
// writers, dialers and resolvers. They hand results to the transport loop
// through the inbox and call Config.Wake; all protocol state is touched by
// the loop only.

type itemKind int

const (
	itemDatagram itemKind = iota // UDP datagram on sock
	itemStream                   // framed message on stream
	itemStreamClosed
	itemSockClosed
	itemDialed   // dial finished (conn or err)
	itemResolved // server name resolved
	itemMDNS     // remote mDNS name resolved
)

type inItem struct {
	kind   itemKind
	id     int // socket / stream / dial id
	buf    *rtc.Buffer
	data   []byte
	from   netip.AddrPort
	conn   net.Conn
	err    error
	name   string
	addrs  []netip.Addr
	expire time.Time
}

const (
	maxInbox       = 2048
	maxInboxBytes  = 4 << 20 // 4 MiB byte cap on queued stream/datagram payloads
	maxRecvQueue   = 1024
	streamQueueLen = 256
	maxStreamMsg   = 0xffff
	dialTimeout    = 10 * time.Second
	resolveTimeout = 5 * time.Second
)

type inbox struct {
	mu      sync.Mutex
	items   []inItem
	bytes   int
	wake    func()
	dropped uint64
}

func itemBytes(it *inItem) int {
	n := len(it.data)
	if it.buf != nil {
		n += len(it.buf.Bytes())
	}
	return n
}

func (q *inbox) push(it inItem) {
	n := itemBytes(&it)
	q.mu.Lock()
	if (it.kind == itemDatagram || it.kind == itemStream) &&
		(len(q.items) >= maxInbox || q.bytes+n > maxInboxBytes) {
		q.dropped++
		q.mu.Unlock()
		it.buf.Release()
		return
	}
	q.items = append(q.items, it)
	q.bytes += n
	q.mu.Unlock()
	if q.wake != nil {
		q.wake()
	}
}

// pushStream copies msg only if the inbox has room (avoids allocating
// 64 KiB slices at wire speed when the inbox is full).
func (q *inbox) pushStream(id int, msg []byte) {
	q.mu.Lock()
	if len(q.items) >= maxInbox || q.bytes+len(msg) > maxInboxBytes {
		q.dropped++
		q.mu.Unlock()
		return
	}
	cp := append([]byte(nil), msg...)
	q.items = append(q.items, inItem{kind: itemStream, id: id, data: cp})
	q.bytes += len(cp)
	q.mu.Unlock()
	if q.wake != nil {
		q.wake()
	}
}

func (q *inbox) take(dst []inItem) []inItem {
	q.mu.Lock()
	dst = append(dst, q.items...)
	clear(q.items)
	q.items = q.items[:0]
	q.bytes = 0
	q.mu.Unlock()
	return dst
}

func (q *inbox) pending() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) > 0
}

// pollConn is implemented by sockets that can be drained without a reader
// goroutine (vnet's UDPConn): deterministic single-goroutine tests.
type pollConn interface {
	TryReadFrom(p []byte) (n int, from netip.AddrPort, ok bool)
	SetNotify(fn func())
}

// udpSock is one local UDP socket: the base of a host candidate, of its
// server-reflexive candidates and of TURN/UDP allocations.
type udpSock struct {
	id     int
	conn   rtc.PacketConn
	poll   pollConn
	base   netip.AddrPort
	kind   rtc.NetKind
	idx    int // address index (local preference)
	host   *localCand
	closed bool
}

func (a *Agent) startUDPReader(s *udpSock) {
	if pc, ok := s.conn.(pollConn); ok {
		s.poll = pc
		pc.SetNotify(a.wake)
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		for {
			b := rtc.GetBuffer()
			n, from, err := s.conn.ReadFrom(b.Space())
			if err != nil {
				b.Release()
				a.in.push(inItem{kind: itemSockClosed, id: s.id, err: err})
				return
			}
			if n >= rtc.BufferSize || n <= 0 {
				b.Release() // truncated or empty
				continue
			}
			b.SetLen(n)
			a.in.push(inItem{kind: itemDatagram, id: s.id, buf: b, from: from})
		}
	}()
}

type streamKind int

const (
	streamTURN   streamKind = iota // TURN over TCP/TLS (RFC 8656 framing)
	streamICETCP                   // ICE-TCP (RFC 4571 framing)
)

// streamConn is a TCP or TLS connection with a reader and a writer
// goroutine; writes never block the loop (bounded queue, drop when full).
type streamConn struct {
	id     int
	kind   streamKind
	conn   net.Conn
	remote netip.AddrPort
	wq     chan []byte
	done   chan struct{}
	once   sync.Once
	closed bool // loop-side
}

func (a *Agent) startStream(st *streamConn) {
	st.wq = make(chan []byte, streamQueueLen)
	st.done = make(chan struct{})
	a.wg.Add(2)
	go func() { // reader
		defer a.wg.Done()
		buf := make([]byte, 4096)
		var tf turn.Framer
		var rf rfc4571Framer
		for {
			n, err := st.conn.Read(buf)
			if n > 0 {
				var ferr error
				if st.kind == streamTURN {
					if ferr = tf.Push(buf[:n]); ferr == nil {
						for {
							msg, ok, err := tf.Next()
							if err != nil {
								ferr = err
								break
							}
							if !ok {
								break
							}
							a.in.pushStream(st.id, msg)
						}
					}
				} else {
					ferr = rf.push(buf[:n], func(msg []byte) {
						a.in.pushStream(st.id, msg)
					})
				}
				if ferr != nil {
					err = ferr
				}
			}
			if err != nil {
				st.close()
				a.in.push(inItem{kind: itemStreamClosed, id: st.id, err: err})
				return
			}
		}
	}()
	go func() { // writer
		defer a.wg.Done()
		for {
			select {
			case <-st.done:
				return
			case b := <-st.wq:
				if _, err := st.conn.Write(b); err != nil {
					st.close()
					return
				}
			}
		}
	}()
}

// write queues b (already framed); false when the queue is full or closed.
func (st *streamConn) write(b []byte) bool {
	if st.closed {
		return false
	}
	select {
	case st.wq <- b:
		return true
	default:
		return false
	}
}

func (st *streamConn) close() {
	st.once.Do(func() {
		close(st.done)
		st.conn.Close()
	})
}

// rfc4571Framer splits an ICE-TCP stream: 16-bit length + packet.
type rfc4571Framer struct {
	buf []byte
}

func (f *rfc4571Framer) push(b []byte, emit func([]byte)) error {
	f.buf = append(f.buf, b...)
	off := 0
	for len(f.buf)-off >= 2 {
		n := int(binary.BigEndian.Uint16(f.buf[off:]))
		if len(f.buf)-off-2 < n {
			break
		}
		if n > 0 {
			emit(f.buf[off+2 : off+2+n])
		}
		off += 2 + n
	}
	if off > 0 {
		k := copy(f.buf, f.buf[off:])
		f.buf = f.buf[:k]
	}
	if len(f.buf) > 2+maxStreamMsg {
		return rtc.ErrTooLarge // unreachable: a frame is at most 2+65535
	}
	return nil
}

func frame4571(b []byte) ([]byte, bool) {
	if len(b) > maxStreamMsg {
		return nil, false
	}
	out := make([]byte, 2+len(b))
	binary.BigEndian.PutUint16(out, uint16(len(b)))
	copy(out[2:], b)
	return out, true
}

// dialProxiedHost opens a proxied TCP/TLS tunnel to host:port via
// rtc.ProxyHostDialer without performing a local DNS lookup.
func (a *Agent) dialProxiedHost(id int, d rtc.ProxyHostDialer, useTLS bool, host string, port uint16) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(a.ctx, dialTimeout)
		defer cancel()
		ctx = rtc.WithProxyRequired(ctx)
		c, err := d.DialProxiedHost(ctx, host, port, useTLS)
		if err == nil && a.ctx.Err() != nil {
			c.Close()
			c, err = nil, rtc.ErrClosed
		}
		a.in.push(inItem{kind: itemDialed, id: id, conn: c, err: err})
	}()
}

// dial starts a TCP or TLS dial on a goroutine; the result arrives as
// itemDialed with id.
func (a *Agent) dial(id int, tls bool, remote netip.AddrPort, serverName string) {
	proxied := a.cfg.Policy.IPHandling == rtc.ProxiedOnly
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(a.ctx, dialTimeout)
		defer cancel()
		if proxied {
			ctx = rtc.WithProxyRequired(ctx) // through the user's proxy or not at all (BG-02)
		}
		var c net.Conn
		var err error
		if tls {
			c, err = a.cfg.Net.DialTLS(ctx, remote, serverName)
		} else {
			c, err = a.cfg.Net.DialTCP(ctx, netip.Addr{}, remote)
		}
		if err == nil && a.ctx.Err() != nil {
			c.Close()
			c, err = nil, rtc.ErrClosed
		}
		a.in.push(inItem{kind: itemDialed, id: id, conn: c, err: err})
	}()
}

// resolve looks up a server name on a goroutine (itemResolved).
func (a *Agent) resolve(host string) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(a.ctx, resolveTimeout)
		defer cancel()
		addrs, err := a.cfg.Net.Resolve(ctx, host)
		if len(addrs) > 16 {
			addrs = addrs[:16]
		}
		a.in.push(inItem{kind: itemResolved, name: host, addrs: addrs, err: err})
	}()
}

// resolveMDNS looks up a remote ".local" name (itemMDNS).
func (a *Agent) resolveMDNS(name string) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(a.ctx, a.lim.MDNSResolveTimeout)
		defer cancel()
		addr, err := a.cfg.MDNS.Resolve(ctx, name)
		var addrs []netip.Addr
		if err == nil {
			addrs = []netip.Addr{addr}
		}
		a.in.push(inItem{kind: itemMDNS, name: name, addrs: addrs, err: err})
	}()
}
