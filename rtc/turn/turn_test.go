package turn

import (
	"bytes"
	"errors"
	"net/netip"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/rtc/stun"
)

var (
	srvAddr  = netip.MustParseAddrPort("198.51.100.1:3478")
	relayAP  = netip.MustParseAddrPort("198.51.100.1:50000")
	mappedAP = netip.MustParseAddrPort("203.0.113.9:40000")
	peerAP   = netip.MustParseAddrPort("192.0.2.7:5000")
	t0       = time.Unix(1000, 0)
)

// fakeServer is a message-level TURN server for unit tests (the
// independent implementation is internal/rtctest/turnd).
type fakeServer struct {
	t         *testing.T
	user, pw  string
	realm     string
	nonce     string
	lifetime  uint32
	noMI      bool // omit MESSAGE-INTEGRITY on success responses
	staleNext int  // answer this many authenticated requests with 438
	reqs      []*stun.Message
	perms     map[netip.Addr]bool
	chans     map[uint16]netip.AddrPort
}

func newFake(t *testing.T) *fakeServer {
	return &fakeServer{t: t, user: "u", pw: "p", realm: "example.org", nonce: "n1", lifetime: 600,
		perms: map[netip.Addr]bool{}, chans: map[uint16]netip.AddrPort{}}
}

func (s *fakeServer) key() []byte { return stun.LongTermKey(s.user, s.realm, s.pw) }

// serve answers one request; nil for indications.
func (s *fakeServer) serve(raw []byte) []byte {
	m, err := stun.Parse(raw)
	if err != nil {
		s.t.Fatalf("server: client sent garbage: %v", err)
	}
	s.reqs = append(s.reqs, m)
	if m.Type.Class() != stun.ClassRequest {
		return nil
	}
	method := m.Type.Method()
	resp := &stun.Message{TransactionID: m.TransactionID}
	errResp := func(code int) []byte {
		resp.Type = stun.NewType(method, stun.ClassError)
		resp.AddErrorCode(code, "x")
		resp.AddString(stun.AttrRealm, s.realm)
		resp.AddString(stun.AttrNonce, s.nonce)
		return resp.Marshal(nil, nil, true)
	}
	if !m.HasIntegrity {
		return errResp(401)
	}
	if !m.CheckIntegrity(raw, s.key()) {
		return errResp(401)
	}
	if n, _ := m.String(stun.AttrNonce, 0); n != s.nonce {
		return errResp(438)
	}
	if s.staleNext > 0 {
		s.staleNext--
		s.nonce += "x"
		return errResp(438)
	}
	resp.Type = stun.NewType(method, stun.ClassSuccess)
	switch method {
	case stun.MethodAllocate:
		resp.AddXORAddr(stun.AttrXORRelayedAddress, relayAP)
		resp.AddXORAddr(stun.AttrXORMappedAddress, mappedAP)
		resp.AddUint32(stun.AttrLifetime, s.lifetime)
	case stun.MethodRefresh:
		lt, _ := m.Uint32(stun.AttrLifetime)
		resp.AddUint32(stun.AttrLifetime, lt)
	case stun.MethodCreatePermission:
		p, _ := m.XORAddr(stun.AttrXORPeerAddress)
		s.perms[p.Addr()] = true
	case stun.MethodChannelBind:
		p, _ := m.XORAddr(stun.AttrXORPeerAddress)
		ch, _ := m.ChannelNumber()
		s.chans[ch] = p
	}
	if s.noMI {
		return resp.Marshal(nil, nil, true)
	}
	return resp.Marshal(nil, s.key(), true)
}

// exchange delivers everything the client wants to send to the server and
// the answers back, until quiet.
func exchange(t *testing.T, c *Client, s *fakeServer, now time.Time) (next time.Time) {
	t.Helper()
	for i := 0; i < 20; i++ {
		out, n := c.Poll(now)
		next = n
		if len(out) == 0 {
			return next
		}
		for _, b := range out {
			if r := s.serve(b); r != nil {
				c.HandlePacket(now, r, srvAddr)
			}
		}
	}
	t.Fatal("exchange did not settle")
	return
}

func allocated(t *testing.T, s *fakeServer) *Client {
	t.Helper()
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	exchange(t, c, s, t0)
	if c.State() != StateAllocated {
		t.Fatalf("state %v err %v", c.State(), c.Err())
	}
	return c
}

func TestAllocate(t *testing.T) {
	s := newFake(t)
	c := allocated(t, s)
	if r, ok := c.Relayed(); !ok || r != relayAP {
		t.Fatalf("relayed %v", r)
	}
	if m, ok := c.Mapped(); !ok || m != mappedAP {
		t.Fatalf("mapped %v", m)
	}
	// First Allocate unauthenticated, second with credentials.
	if len(s.reqs) != 2 || s.reqs[0].HasIntegrity || !s.reqs[1].HasIntegrity {
		t.Fatalf("requests: %d", len(s.reqs))
	}
	if !s.reqs[1].HasFingerprint {
		t.Fatal("no fingerprint")
	}
}

func TestWrongCredentials(t *testing.T) {
	s := newFake(t)
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "bad"})
	c.Allocate(t0)
	exchange(t, c, s, t0)
	if c.State() != StateFailed || !errors.Is(c.Err(), ErrAuth) {
		t.Fatalf("state %v err %v", c.State(), c.Err())
	}
}

func TestUnauthenticatedSuccessIgnored(t *testing.T) {
	s := newFake(t)
	s.noMI = true
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	exchange(t, c, s, t0)
	if c.State() != StateAllocating {
		t.Fatalf("state %v: success without integrity accepted", c.State())
	}
}

func TestStaleNonceRefresh(t *testing.T) {
	s := newFake(t)
	c := allocated(t, s)
	s.staleNext = 1
	now := t0.Add(541 * time.Second) // refresh at lifetime - 60 s
	exchange(t, c, s, now)
	last := s.reqs[len(s.reqs)-1]
	if last.Type.Method() != stun.MethodRefresh {
		t.Fatalf("last request %v", last.Type)
	}
	if n, _ := last.String(stun.AttrNonce, 0); n != s.nonce {
		t.Fatalf("retried with nonce %q want %q", n, s.nonce)
	}
	if c.State() != StateAllocated || !c.expires.After(now.Add(500*time.Second)) {
		t.Fatalf("not refreshed: %v %v", c.State(), c.expires)
	}
}

func TestRetransmitAndTimeout(t *testing.T) {
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	out, next := c.Poll(t0)
	if len(out) != 1 {
		t.Fatalf("first poll: %d", len(out))
	}
	var times []time.Duration
	now := t0
	for i := 0; i < 20 && c.State() == StateAllocating; i++ {
		now = next
		out, next = c.Poll(now)
		if len(out) > 0 {
			times = append(times, now.Sub(t0))
		}
	}
	want := []time.Duration{500, 1500, 3500, 7500, 15500, 31500}
	if len(times) != len(want) {
		t.Fatalf("retransmissions at %v", times)
	}
	for i := range want {
		if times[i] != want[i]*time.Millisecond {
			t.Fatalf("retransmissions at %v", times)
		}
	}
	if c.State() != StateFailed || !errors.Is(c.Err(), ErrTimeout) || now.Sub(t0) != 39500*time.Millisecond {
		t.Fatalf("state %v err %v at %v", c.State(), c.Err(), now.Sub(t0))
	}
}

func TestTCPNoRetransmit(t *testing.T) {
	c := NewClient(Config{Server: srvAddr, Transport: TCP, Username: "u", Credential: "p"})
	c.Allocate(t0)
	out, next := c.Poll(t0)
	if len(out) != 1 || next.Sub(t0) != 39500*time.Millisecond {
		t.Fatalf("out %d next %v", len(out), next.Sub(t0))
	}
}

func TestSendPermissionChannel(t *testing.T) {
	s := newFake(t)
	c := allocated(t, s)
	w, err := c.SendTo(t0, []byte("hello"), peerAP)
	if err != nil || w != nil {
		t.Fatalf("first send: %x %v", w, err)
	}
	// Queued behind CreatePermission and ChannelBind.
	out, _ := c.Poll(t0)
	if len(out) != 3 {
		t.Fatalf("%d packets queued", len(out))
	}
	m, err := stun.Parse(out[2])
	if err != nil || m.Type != stun.NewType(stun.MethodSend, stun.ClassIndication) {
		t.Fatalf("first send is not a Send indication: %v", err)
	}
	if m0, _ := stun.Parse(out[0]); m0 == nil || m0.Type.Method() != stun.MethodCreatePermission {
		t.Fatal("CreatePermission is not first")
	}
	c.out = out[:2] // let exchange answer the requests
	if d, _ := m.Get(stun.AttrData); string(d) != "hello" {
		t.Fatal("data")
	}
	exchange(t, c, s, t0)
	if !s.perms[peerAP.Addr()] || s.chans[firstChannel] != peerAP {
		t.Fatalf("server state perms %v chans %v", s.perms, s.chans)
	}
	w, _ = c.SendTo(t0, []byte("hello"), peerAP)
	if !IsChannelData(w) || len(w) != 9 || w[0] != 0x40 || w[1] != 0 {
		t.Fatalf("second send %x", w)
	}
	// Inbound ChannelData and Data indications.
	d, p, ok := c.HandlePacket(t0, AppendChannelData(nil, firstChannel, []byte("back"), false), srvAddr)
	if !ok || string(d) != "back" || p != peerAP {
		t.Fatalf("channel data in: %q %v %v", d, p, ok)
	}
	ind := &stun.Message{Type: stun.NewType(stun.MethodData, stun.ClassIndication), TransactionID: stun.NewTransactionID()}
	ind.AddXORAddr(stun.AttrXORPeerAddress, peerAP)
	ind.Add(stun.AttrData, []byte("ind"))
	d, p, ok = c.HandlePacket(t0, ind.Marshal(nil, nil, false), srvAddr)
	if !ok || string(d) != "ind" || p != peerAP {
		t.Fatalf("data indication: %q %v %v", d, p, ok)
	}
	// From an address without a permission: dropped.
	ind2 := &stun.Message{Type: ind.Type, TransactionID: stun.NewTransactionID()}
	ind2.AddXORAddr(stun.AttrXORPeerAddress, netip.MustParseAddrPort("192.0.2.99:1"))
	ind2.Add(stun.AttrData, []byte("x"))
	if _, _, ok := c.HandlePacket(t0, ind2.Marshal(nil, nil, false), srvAddr); ok {
		t.Fatal("data from unpermitted peer accepted")
	}
	// Not from the server: dropped.
	if _, _, ok := c.HandlePacket(t0, ind.Marshal(nil, nil, false), peerAP); ok {
		t.Fatal("packet from a non-server address accepted")
	}
	// TCP pads ChannelData.
	if w := AppendChannelData(nil, 0x4001, []byte("12345"), true); len(w) != 12 {
		t.Fatalf("padded length %d", len(w))
	}
	// Family mismatch.
	if _, err := c.SendTo(t0, []byte("x"), netip.MustParseAddrPort("[2001:db8::1]:5")); !errors.Is(err, ErrFamily) {
		t.Fatalf("v6 peer on v4 relay: %v", err)
	}
}

func TestPermissionLifecycle(t *testing.T) {
	s := newFake(t)
	c := allocated(t, s)
	if err := c.Permit(t0, peerAP.Addr()); err != nil {
		t.Fatal(err)
	}
	exchange(t, c, s, t0)
	n := len(s.reqs)
	// Used since creation: refreshed at 240 s.
	now := t0.Add(240 * time.Second)
	exchange(t, c, s, now)
	if len(s.reqs) != n+1 || s.reqs[n].Type.Method() != stun.MethodCreatePermission {
		t.Fatalf("no permission refresh")
	}
	// Unused afterwards: lapses at expiry (240 + 300 s).
	now = t0.Add(480 * time.Second)
	exchange(t, c, s, now)
	now = t0.Add(541 * time.Second)
	exchange(t, c, s, now)
	if _, ok := c.perms[peerAP.Addr()]; ok {
		t.Fatal("unused permission not dropped")
	}
	if c.State() != StateAllocated {
		t.Fatal(c.Err())
	}
}

func TestClose(t *testing.T) {
	s := newFake(t)
	c := allocated(t, s)
	c.Close()
	out, _ := c.Poll(t0)
	if len(out) != 1 {
		t.Fatalf("close sent %d", len(out))
	}
	m, _ := stun.Parse(out[0])
	if lt, ok := m.Uint32(stun.AttrLifetime); !ok || lt != 0 || m.Type.Method() != stun.MethodRefresh {
		t.Fatal("close is not Refresh(0)")
	}
	if _, err := c.SendTo(t0, nil, peerAP); !errors.Is(err, ErrNotAllocated) {
		t.Fatal("send after close")
	}
}

func TestFramer(t *testing.T) {
	m := stun.New(stun.BindingRequest)
	st := m.Marshal(nil, nil, true)
	cd := AppendChannelData(nil, 0x4000, []byte("abcde"), true)
	stream := append(append(append([]byte(nil), st...), cd...), st...)
	var f Framer
	var got [][]byte
	for i := 0; i < len(stream); i += 3 {
		end := min(i+3, len(stream))
		if err := f.Push(stream[i:end]); err != nil {
			t.Fatal(err)
		}
		for {
			msg, ok, err := f.Next()
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				break
			}
			got = append(got, append([]byte(nil), msg...))
		}
	}
	if len(got) != 3 || !bytes.Equal(got[0], st) || !bytes.Equal(got[1], cd) || !bytes.Equal(got[2], st) || f.Buffered() != 0 {
		t.Fatalf("framed %d messages", len(got))
	}
	var g Framer
	g.Push([]byte{0x80, 0, 0, 4})
	if _, _, err := g.Next(); err == nil {
		t.Fatal("garbage accepted")
	}
	var h Framer
	big := make([]byte, 2*MaxFrame+1)
	if err := h.Push(big); err == nil {
		t.Fatal("unbounded buffer")
	}
}

func FuzzTURNClient(f *testing.F) {
	s := newFake(&testing.T{})
	f.Add(s.serve(func() []byte {
		m := stun.New(stun.NewType(stun.MethodAllocate, stun.ClassRequest))
		return m.Marshal(nil, nil, false)
	}()))
	f.Add(AppendChannelData(nil, 0x4000, []byte("x"), false))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			srv := newFake(t)
			c := allocated(t, srv)
			c.SendTo(t0, []byte("x"), peerAP)
			exchange(t, c, srv, t0)
			// Arbitrary packets, also spliced with a live transaction id.
			c.HandlePacket(t0, b, srvAddr)
			for id := range c.txs {
				if len(b) >= 20 {
					bb := append([]byte(nil), b...)
					copy(bb[8:20], id[:])
					c.HandlePacket(t0, bb, srvAddr)
				}
				break
			}
			c.Poll(t0.Add(time.Hour))
			c.SendTo(t0, b, peerAP)
		}, b)
	})
}

func FuzzTURNFramingTCP(f *testing.F) {
	m := stun.New(stun.BindingRequest)
	f.Add(append(m.Marshal(nil, nil, true), AppendChannelData(nil, 0x4000, []byte("abc"), true)...), uint8(7))
	f.Fuzz(func(t *testing.T, b []byte, chunk uint8) {
		fuzzcheck.Run(t, func() {
			var fr Framer
			step := int(chunk%64) + 1
			total := 0
			for i := 0; i < len(b); i += step {
				if fr.Push(b[i:min(i+step, len(b))]) != nil {
					return
				}
				for {
					msg, ok, err := fr.Next()
					if err != nil || !ok {
						if err != nil {
							return
						}
						break
					}
					total += len(msg)
					if len(msg) < 4 || len(msg) > MaxFrame {
						t.Fatalf("frame of %d bytes", len(msg))
					}
				}
			}
			if total+fr.Buffered() != len(b) {
				t.Fatalf("lost bytes: %d + %d != %d", total, fr.Buffered(), len(b))
			}
		}, b, chunk)
	})
}
