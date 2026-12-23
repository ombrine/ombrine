package mdns

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sort"
	"sync"
	"testing"
	"time"

	"browser/rtc"
)

// fakeClock is a manual clock and scheduler: timers fire only in Advance,
// on the calling goroutine.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at   time.Time
	fn   func()
	done bool
	seq  int
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, fn func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), fn: fn, seq: len(c.timers)}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.done
		t.done = true
		return was
	}
}

// pendingTimers counts armed timers.
func (c *fakeClock) pendingTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.done {
			n++
		}
	}
	return n
}

// Advance moves time forward by d, firing due timers in order.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	for {
		var live []*fakeTimer
		for _, t := range c.timers {
			if !t.done {
				live = append(live, t)
			}
		}
		c.timers = live
		sort.SliceStable(live, func(i, j int) bool { return live[i].at.Before(live[j].at) })
		if len(live) == 0 || live[0].at.After(target) {
			break
		}
		t := live[0]
		t.done = true
		if t.at.After(c.now) {
			c.now = t.at
		}
		c.mu.Unlock()
		t.fn()
		c.mu.Lock()
	}
	c.now = target
	c.mu.Unlock()
}

// fakeLink is one shared link between fake nets.
type fakeLink struct {
	mu    sync.Mutex
	conns []*fakeConn
	hop   int // hop limit reported to receivers (255 unless a test lowers it)
	sent  []sentPkt
}

type sentPkt struct {
	from netip.AddrPort
	to   netip.AddrPort
	b    []byte
}

type fakePkt struct {
	b    []byte
	info RecvInfo
}

func newFakeLink() *fakeLink { return &fakeLink{hop: 255} }

// fakeNet is an rtc.Net + MulticastNet with one interface on the link.
type fakeNet struct {
	link   *fakeLink
	a4, a6 netip.Addr
	ifaces []rtc.Interface

	mu       sync.Mutex
	listens  int
	open     int
	failNext bool
}

func newFakeNet(link *fakeLink, a4, a6 string) *fakeNet {
	n := &fakeNet{link: link, a4: netip.MustParseAddr(a4), a6: netip.MustParseAddr(a6)}
	n.ifaces = []rtc.Interface{{
		Name:    "eth0",
		Addrs:   []netip.Prefix{netip.PrefixFrom(n.a4, 24), netip.PrefixFrom(n.a6, 64)},
		Default: true,
		Kind:    rtc.NetEthernet,
	}}
	return n
}

func (n *fakeNet) Interfaces() ([]rtc.Interface, error) { return n.ifaces, nil }
func (n *fakeNet) ListenUDP(netip.AddrPort) (rtc.PacketConn, error) {
	return nil, errors.New("fake: no udp")
}
func (n *fakeNet) DialTCP(context.Context, netip.Addr, netip.AddrPort) (net.Conn, error) {
	return nil, errors.New("fake: no tcp")
}
func (n *fakeNet) DialTLS(context.Context, netip.AddrPort, string) (net.Conn, error) {
	return nil, errors.New("fake: no tls")
}
func (n *fakeNet) Resolve(context.Context, string) ([]netip.Addr, error) {
	return nil, errors.New("fake: no dns")
}

func (n *fakeNet) ListenMulticast(group netip.AddrPort, ifaces []string) (MulticastConn, error) {
	n.mu.Lock()
	if n.failNext {
		n.mu.Unlock()
		return nil, errors.New("fake: listen failed")
	}
	n.listens++
	n.open++
	n.mu.Unlock()
	src := n.a4
	if group.Addr().Is6() {
		src = n.a6
	}
	return n.link.join(n, group, src), nil
}

func (n *fakeNet) openSockets() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.open
}

// fakeConn is one joined socket.
type fakeConn struct {
	link  *fakeLink
	owner *fakeNet // nil for sniffers
	group netip.AddrPort
	src   netip.AddrPort
	ch    chan fakePkt
	done  chan struct{}
	once  sync.Once

	// Under link.mu: datagrams queued and ReadFrom calls. Datagram k has
	// been fully handled by the responder once reads > k.
	queued, reads int
}

func (l *fakeLink) join(owner *fakeNet, group netip.AddrPort, src netip.Addr) *fakeConn {
	c := &fakeConn{link: l, owner: owner, group: group, src: netip.AddrPortFrom(src, 5353),
		ch: make(chan fakePkt, 512), done: make(chan struct{})}
	l.mu.Lock()
	l.conns = append(l.conns, c)
	l.mu.Unlock()
	return c
}

// sniff joins group as a passive observer and injector.
func (l *fakeLink) sniff(group netip.AddrPort, src string) *fakeConn {
	return l.join(nil, group, netip.MustParseAddr(src))
}

func (c *fakeConn) ReadFrom(p []byte) (int, RecvInfo, error) {
	c.link.mu.Lock()
	c.reads++
	c.link.mu.Unlock()
	select {
	case pk := <-c.ch:
		return copy(p, pk.b), pk.info, nil
	case <-c.done:
		return 0, RecvInfo{}, rtc.ErrClosed
	}
}

func (c *fakeConn) WriteTo(p []byte, to netip.AddrPort, ifIndex int) error {
	c.link.deliver(append([]byte(nil), p...), c.src, to, c.link.hopLimit(), nil)
	return nil
}

func (c *fakeConn) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.link.mu.Lock()
		for i, x := range c.link.conns {
			if x == c {
				c.link.conns = append(c.link.conns[:i], c.link.conns[i+1:]...)
				break
			}
		}
		c.link.mu.Unlock()
		if c.owner != nil {
			c.owner.mu.Lock()
			c.owner.open--
			c.owner.mu.Unlock()
		}
	})
	return nil
}

func (l *fakeLink) hopLimit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hop
}

// deliver hands b to every member of the group (multicast loopback
// included) or to the unicast owner of to; skip excludes an injecting
// sniffer.
func (l *fakeLink) deliver(b []byte, from, to netip.AddrPort, hop int, skip *fakeConn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, sentPkt{from: from, to: to, b: b})
	for _, c := range l.conns {
		match := false
		if to.Addr().IsMulticast() {
			match = c.group == to
		} else {
			match = c.src.Addr() == to.Addr() && c.group.Addr().Is4() == to.Addr().Is4()
		}
		if !match || c == skip {
			continue
		}
		select {
		case c.ch <- fakePkt{b: b, info: RecvInfo{From: from, HopLimit: hop, Dst: to.Addr(), IfIndex: 1}}:
			c.queued++
		default:
		}
	}
}

// inject sends b as if from src with the given hop limit.
func (c *fakeConn) inject(b []byte, from netip.AddrPort, hop int) {
	c.link.deliver(append([]byte(nil), b...), from, c.group, hop, c)
}

// injectTo sends b by unicast to `to` as if from src.
func (c *fakeConn) injectTo(b []byte, from, to netip.AddrPort, hop int) {
	c.link.deliver(append([]byte(nil), b...), from, to, hop, c)
}

// recv waits (bounded) for the next datagram.
func (c *fakeConn) recv(t *testing.T) fakePkt {
	t.Helper()
	select {
	case pk := <-c.ch:
		return pk
	case <-time.After(5 * time.Second):
		t.Fatal("no datagram received")
		return fakePkt{}
	}
}

// drain discards datagrams already queued.
func (c *fakeConn) drain() int {
	n := 0
	for {
		select {
		case <-c.ch:
			n++
		default:
			return n
		}
	}
}

// countQueries counts sent queries (QR clear) for name on the link.
func (l *fakeLink) countQueries(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.sent {
		if len(s.b) > 12 && s.b[2]&0x80 == 0 && containsName(s.b, name) {
			n++
		}
	}
	return n
}

func containsName(b []byte, name string) bool {
	enc := appendName(nil, name)
	for i := 0; i+len(enc) <= len(b); i++ {
		if string(b[i:i+len(enc)]) == string(enc) {
			return true
		}
	}
	return false
}

// seqReader yields a deterministic byte stream for name generation.
type seqReader struct{ n byte }

func (r *seqReader) Read(p []byte) (int, error) {
	for i := range p {
		r.n++
		p[i] = r.n
	}
	return len(p), nil
}

// waitFor polls cond with tiny sleeps (bounded) for a reader goroutine.
func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// quiesce waits until every responder socket has handled all datagrams
// delivered so far.
func (l *fakeLink) quiesce(t testing.TB) {
	t.Helper()
	waitFor(t, "link quiescent", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, c := range l.conns {
			if c.owner != nil && c.reads <= c.queued {
				return false
			}
		}
		return true
	})
}
