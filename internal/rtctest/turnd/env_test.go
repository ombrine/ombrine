package turnd

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

var (
	mustAP = netip.MustParseAddrPort
	mustIP = netip.MustParseAddr
)

const (
	srvIP  = "203.0.113.1"
	cliIP  = "198.51.100.2"
	peerIP = "192.0.2.50"
)

const wallTimeout = 5 * time.Second

// env is a vnet world with a turnd server, a client host and a peer host.
type env struct {
	t                         *testing.T
	w                         *vnet.World
	sh, ch, ph                *vnet.Host
	srv                       *Server
	ca                        *TestCA
	udpAddr, tcpAddr, tlsAddr netip.AddrPort
	peer                      *vnet.UDPConn
	peerAddr                  netip.AddrPort

	sent    atomic.Uint64 // frames written to the server
	toRelay uint64        // datagrams the peer wrote to relays
	tidSeq  atomic.Uint32
}

func newEnv(t *testing.T, mod func(*Config)) *env {
	t.Helper()
	w := vnet.New(1)
	e := &env{t: t, w: w}
	mk := func(name, a string) *vnet.Host {
		h := w.NewHost(name)
		if _, err := h.AddInterface("eth0", mustIP(a), rtc.NetEthernet, vnet.LinkConfig{Delay: 5 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		return h
	}
	e.sh, e.ch, e.ph = mk("turn", srvIP), mk("client", cliIP), mk("peer", peerIP)
	ca, err := NewTestCA("turn.test")
	if err != nil {
		t.Fatal(err)
	}
	e.ca = ca
	w.SetTLSConfig(ca.ClientConfig())
	cfg := Config{
		Users:     map[string]string{"alice": "secret", "bob": "hunter2"},
		RelayNet:  e.sh,
		RelayIP:   mustIP(srvIP),
		Clock:     w.Clock,
		Scheduler: w.Clock.Scheduler(),
		TLS:       ca.ServerConfig(),
		Software:  "turnd-test",
	}
	if mod != nil {
		mod(&cfg)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.srv = srv
	e.udpAddr, e.tcpAddr, e.tlsAddr = mustAP(srvIP+":3478"), mustAP(srvIP+":3478"), mustAP(srvIP+":5349")
	udp, err := e.sh.ListenUDP(e.udpAddr)
	if err != nil {
		t.Fatal(err)
	}
	srv.ServeUDP(udp)
	tl, err := e.sh.ListenTCP(e.tcpAddr)
	if err != nil {
		t.Fatal(err)
	}
	srv.ServeTCP(tl)
	sl, err := e.sh.ListenTCP(e.tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	srv.ServeTLS(sl)
	e.peerAddr = mustAP(peerIP + ":4000")
	if e.peer, err = e.ph.ListenUDPConn(e.peerAddr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return e
}

// settle runs the world until the server has handled everything sent to
// it, written every queued frame, and nothing is scheduled.
func (e *env) settle() {
	e.t.Helper()
	ok := e.w.Clock.StepUntil(func() bool {
		st := e.srv.Stats()
		return st.Handled >= e.sent.Load() && st.FromPeer >= e.toRelay && e.srv.quiet() && e.w.Clock.Pending() == 0
	}, wallTimeout)
	if !ok {
		st := e.srv.Stats()
		e.t.Fatalf("settle: handled %d/%d fromPeer %d/%d pending %d", st.Handled, e.sent.Load(), st.FromPeer, e.toRelay, e.w.Clock.Pending())
	}
}

func (e *env) peerSend(data []byte, to netip.AddrPort) {
	e.t.Helper()
	if _, err := e.peer.WriteTo(data, to); err != nil {
		e.t.Fatal(err)
	}
	e.toRelay++
}

// peerRecv waits for a datagram at the peer.
func (e *env) peerRecv() ([]byte, netip.AddrPort) {
	e.t.Helper()
	buf := make([]byte, 70000)
	var n int
	var from netip.AddrPort
	ok := e.w.Clock.StepUntil(func() bool {
		var got bool
		n, from, got = e.peer.TryReadFrom(buf)
		return got
	}, wallTimeout)
	if !ok {
		e.t.Fatal("peer received nothing")
	}
	return buf[:n], from
}

func (e *env) tid() [12]byte {
	var t [12]byte
	binary.BigEndian.PutUint32(t[0:4], 0xC0FFEE)
	binary.BigEndian.PutUint32(t[8:12], e.tidSeq.Add(1))
	return t
}

// client is a minimal STUN/TURN client over UDP, TCP or TLS.
type client struct {
	e      *env
	t      *testing.T
	proto  transport
	udp    *vnet.UDPConn
	conn   net.Conn
	server netip.AddrPort

	mu    sync.Mutex
	inbox [][]byte

	user, pass string
	realm      []byte
	nonce      []byte
	pwa        []byte // PASSWORD-ALGORITHMS offered by the server
	sha        bool   // use SHA-256 and MESSAGE-INTEGRITY-SHA256
	noFP       bool
}

func (e *env) client(proto transport) *client {
	e.t.Helper()
	c := &client{e: e, t: e.t, proto: proto, user: "alice", pass: "secret"}
	switch proto {
	case tUDP:
		u, err := e.ch.ListenUDPConn(netip.AddrPort{})
		if err != nil {
			e.t.Fatal(err)
		}
		c.udp, c.server = u, e.udpAddr
		e.t.Cleanup(func() { u.Close() })
	default:
		conn, err := e.dial(proto)
		if err != nil {
			e.t.Fatal(err)
		}
		c.conn = conn
		if proto == tTCP {
			c.server = e.tcpAddr
		} else {
			c.server = e.tlsAddr
		}
		e.t.Cleanup(func() { conn.Close() })
		go c.readStream()
	}
	return c
}

func (e *env) dial(proto transport) (net.Conn, error) {
	var done atomic.Bool
	var conn net.Conn
	var err error
	go func() {
		defer done.Store(true)
		if proto == tTCP {
			conn, err = e.ch.DialTCP(context.Background(), netip.Addr{}, e.tcpAddr)
		} else {
			conn, err = e.ch.DialTLS(context.Background(), e.tlsAddr, "turn.test")
		}
	}()
	if !e.w.Clock.StepUntil(done.Load, wallTimeout) {
		e.t.Fatal("dial timed out")
	}
	return conn, err
}

func (e *env) dialRaw(to netip.AddrPort) (net.Conn, error) {
	var done atomic.Bool
	var conn net.Conn
	var err error
	go func() {
		defer done.Store(true)
		conn, err = e.ch.DialTCP(context.Background(), netip.Addr{}, to)
	}()
	if !e.w.Clock.StepUntil(done.Load, wallTimeout) {
		e.t.Fatal("dial timed out")
	}
	if err == nil {
		e.t.Cleanup(func() { conn.Close() })
	}
	return conn, err
}

func (c *client) readStream() {
	fr := newFramer(maxFrame)
	buf := make([]byte, 8192)
	for {
		n, err := c.conn.Read(buf)
		if n > 0 {
			if fr.push(buf[:n], func(f []byte) {
				c.mu.Lock()
				c.inbox = append(c.inbox, append([]byte(nil), f...))
				c.mu.Unlock()
			}) != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (c *client) local() netip.AddrPort {
	if c.udp != nil {
		return c.udp.LocalAddr()
	}
	return addrPortOf(c.conn.LocalAddr())
}

func (c *client) send(b []byte) {
	c.t.Helper()
	c.sendFrames(b, 1)
}

func (c *client) sendFrames(b []byte, frames int) {
	c.t.Helper()
	var err error
	if c.udp != nil {
		_, err = c.udp.WriteTo(b, c.server)
	} else {
		_, err = c.conn.Write(b)
	}
	if err != nil {
		c.t.Fatal(err)
	}
	c.e.sent.Add(uint64(frames))
}

func (c *client) poll() {
	if c.udp == nil {
		return
	}
	buf := make([]byte, 70000)
	for {
		n, _, ok := c.udp.TryReadFrom(buf)
		if !ok {
			return
		}
		c.mu.Lock()
		c.inbox = append(c.inbox, append([]byte(nil), buf[:n]...))
		c.mu.Unlock()
	}
}

func (c *client) take(pred func([]byte) bool) ([]byte, bool) {
	c.poll()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, f := range c.inbox {
		if pred(f) {
			c.inbox = append(c.inbox[:i], c.inbox[i+1:]...)
			return f, true
		}
	}
	return nil, false
}

func (c *client) wait(pred func([]byte) bool) []byte {
	c.t.Helper()
	var f []byte
	ok := c.e.w.Clock.StepUntil(func() bool {
		var got bool
		f, got = c.take(pred)
		return got
	}, wallTimeout)
	if !ok {
		c.t.Fatal("client: expected frame did not arrive")
	}
	return f
}

// pending returns the frames received so far (after settle).
func (c *client) pending() [][]byte {
	c.poll()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.inbox
	c.inbox = nil
	return out
}

func isSTUN(f []byte) bool { return len(f) >= headerLen && f[0]>>6 == 0 }

func tidOf(b []byte) (t [12]byte) { copy(t[:], b[8:20]); return }

func (c *client) waitResp(tid [12]byte) *message {
	c.t.Helper()
	f := c.wait(func(f []byte) bool { return isSTUN(f) && tidOf(f) == tid })
	m, err := parseMessage(f)
	if err != nil {
		c.t.Fatalf("response: %v", err)
	}
	return m
}

func (c *client) roundTrip(b []byte) *message {
	c.t.Helper()
	c.send(b)
	return c.waitResp(tidOf(b))
}

func (c *client) key() []byte {
	s := c.user + ":" + string(c.realm) + ":" + c.pass
	if c.sha {
		h := sha256.Sum256([]byte(s))
		return h[:]
	}
	h := md5.Sum([]byte(s))
	return h[:]
}

// build makes a request; with a nonce it carries the credentials.
func (c *client) build(method uint16, class uint8, fill func(*builder)) []byte {
	b := newBuilder(method, class, c.e.tid())
	if fill != nil {
		fill(b)
	}
	if c.nonce != nil && class == classRequest {
		b.add(attrUsername, []byte(c.user))
		b.add(attrRealm, c.realm)
		b.add(attrNonce, c.nonce)
		if c.sha && c.pwa != nil {
			b.add(attrPasswordAlgorithms, c.pwa)
			b.add(attrPasswordAlgorithm, []byte{0, algSHA256, 0, 0})
		}
		if c.sha {
			b.addIntegrity256(c.key())
		} else {
			b.addIntegrity(c.key())
		}
	}
	if !c.noFP {
		b.addFingerprint()
	}
	return b.bytes()
}

func errCode(m *message) int {
	if m.class != classError {
		return 0
	}
	v, ok := m.get(attrErrorCode)
	if !ok {
		return -1
	}
	code, _, err := parseErrorCode(v)
	if err != nil {
		return -1
	}
	return code
}

// do sends an authenticated request, answering 401/438 challenges once.
func (c *client) do(method uint16, fill func(*builder)) *message {
	c.t.Helper()
	var m *message
	for try := 0; try < 3; try++ {
		m = c.roundTrip(c.build(method, classRequest, fill))
		code := errCode(m)
		if code != 401 && code != 438 {
			return m
		}
		r, ok1 := m.get(attrRealm)
		n, ok2 := m.get(attrNonce)
		if !ok1 || !ok2 {
			c.t.Fatalf("%d without REALM/NONCE", code)
		}
		if try > 0 && code == 401 {
			return m
		}
		c.realm, c.nonce = append([]byte(nil), r...), append([]byte(nil), n...)
		if pa, ok := m.get(attrPasswordAlgorithms); ok {
			c.pwa = append([]byte(nil), pa...)
		}
	}
	return m
}

// checkMI verifies the integrity of an authenticated response.
func (c *client) checkMI(m *message) {
	c.t.Helper()
	ok := false
	if c.sha {
		ok = m.checkIntegrity256(c.key())
	} else {
		ok = m.checkIntegrity(c.key())
	}
	if !ok || !m.checkFingerprint() {
		c.t.Fatalf("response integrity %v fingerprint %v", ok, m.checkFingerprint())
	}
}

func transportAttr(b *builder) { b.add(attrRequestedTransport, []byte{17, 0, 0, 0}) }

func (c *client) allocate() netip.AddrPort {
	c.t.Helper()
	m := c.do(methodAllocate, transportAttr)
	if m.class != classSuccess {
		c.t.Fatalf("allocate: error %d", errCode(m))
	}
	c.checkMI(m)
	v, ok := m.get(attrXORRelayedAddress)
	if !ok {
		c.t.Fatal("no XOR-RELAYED-ADDRESS")
	}
	relay, err := parseXORAddr(v, m.tid)
	if err != nil {
		c.t.Fatal(err)
	}
	return relay
}

func peerAttr(p netip.AddrPort) func(*builder) {
	return func(b *builder) { b.addXORAddr(attrXORPeerAddress, p) }
}

func (c *client) permit(p netip.AddrPort) {
	c.t.Helper()
	m := c.do(methodCreatePermission, peerAttr(p))
	if m.class != classSuccess {
		c.t.Fatalf("CreatePermission: error %d", errCode(m))
	}
	c.checkMI(m)
}

func (c *client) bind(num uint16, p netip.AddrPort) *message {
	c.t.Helper()
	return c.do(methodChannelBind, func(b *builder) {
		b.add(attrChannelNumber, []byte{byte(num >> 8), byte(num), 0, 0})
		b.addXORAddr(attrXORPeerAddress, p)
	})
}

func (c *client) sendIndication(p netip.AddrPort, data []byte) {
	c.t.Helper()
	c.send(c.build(methodSend, classIndication, func(b *builder) {
		b.addXORAddr(attrXORPeerAddress, p)
		b.add(attrData, data)
	}))
}

func lifetimeOf(t *testing.T, m *message) uint32 {
	t.Helper()
	v, ok := m.get(attrLifetime)
	if !ok || len(v) != 4 {
		t.Fatal("no LIFETIME")
	}
	return binary.BigEndian.Uint32(v)
}
