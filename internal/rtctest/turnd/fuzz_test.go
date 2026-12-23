package turnd

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/rtc"
)

// FuzzTURNDMessage checks the codec: parse, verify, re-encode, frame.
func FuzzTURNDMessage(f *testing.F) {
	for _, v := range []string{rfc5769Request, rfc5769Resp4, rfc5769Resp6, rfc5769LongTerm} {
		f.Add(unhex(f, v), uint8(3))
	}
	f.Add(appendChannelData(nil, 0x4000, []byte("abcde"), true), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, chunk uint8) {
		fuzzcheck.Run(t, func() {
			if m, err := parseMessage(data); err == nil {
				m.checkFingerprint()
				m.checkIntegrity([]byte("key"))
				m.checkIntegrity256([]byte("key"))
				m.unknownRequired()
				b := newBuilder(m.method, m.class, m.tid)
				var kept []attr
				for _, a := range m.attrs {
					parseAddr(a.val)
					parseXORAddr(a.val, m.tid)
					parseErrorCode(a.val)
					switch a.typ {
					case attrMessageIntegrity, attrMessageIntegrity256, attrFingerprint:
						continue
					}
					if len(a.val) > 0xFFFF {
						t.Fatal("attribute longer than its length field")
					}
					b.add(a.typ, a.val)
					kept = append(kept, a)
				}
				b.addFingerprint()
				m2, err := parseMessage(b.bytes())
				if err != nil {
					if len(kept) < maxAttrs {
						t.Fatalf("re-encoded message does not parse: %v", err)
					}
				} else {
					if !m2.checkFingerprint() || m2.method != m.method || m2.class != m.class || m2.tid != m.tid {
						t.Fatal("re-encoded header or fingerprint differs")
					}
					for i, a := range kept {
						if m2.attrs[i].typ != a.typ || !bytes.Equal(m2.attrs[i].val, a.val) {
							t.Fatalf("attribute %d differs", i)
						}
					}
				}
			}
			parseChannelData(data)
			fr := newFramer(1024)
			step := int(chunk%64) + 1
			for i := 0; i < len(data); i += step {
				if fr.push(data[i:min(i+step, len(data))], func(f []byte) {
					if n, err := frameLen(f); err != nil || n != len(f) {
						t.Fatalf("frame %d bytes, frameLen %d %v", len(f), n, err)
					}
				}) != nil {
					break
				}
				if fr.n > len(fr.buf) {
					t.Fatal("framer overflow")
				}
			}
		}, data, chunk)
	})
}

// Fakes for driving the server synchronously.

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeTimer struct {
	due     time.Time
	fn      func()
	stopped bool
}

type fakeScheduler struct {
	clk    *fakeClock
	mu     sync.Mutex
	timers []*fakeTimer
}

func (s *fakeScheduler) AfterFunc(d time.Duration, fn func()) func() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &fakeTimer{due: s.clk.Now().Add(d), fn: fn}
	s.timers = append(s.timers, t)
	return func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		was := !t.stopped
		t.stopped = true
		return was
	}
}

// run fires every due timer (outside the scheduler lock).
func (s *fakeScheduler) run() {
	now := s.clk.Now()
	s.mu.Lock()
	var due []*fakeTimer
	keep := s.timers[:0]
	for _, t := range s.timers {
		switch {
		case t.stopped:
		case !t.due.After(now):
			due = append(due, t)
		default:
			keep = append(keep, t)
		}
	}
	s.timers = keep
	s.mu.Unlock()
	for _, t := range due {
		t.fn()
	}
}

// fakePC is a PacketConn whose reads block until Close; writes are counted.
type fakePC struct {
	addr   netip.AddrPort
	mu     sync.Mutex
	writes int
	bytes  int
	closed chan struct{}
	once   sync.Once
}

func newFakePC(a netip.AddrPort) *fakePC { return &fakePC{addr: a, closed: make(chan struct{})} }

func (p *fakePC) ReadFrom([]byte) (int, netip.AddrPort, error) {
	<-p.closed
	return 0, netip.AddrPort{}, rtc.ErrClosed
}

func (p *fakePC) WriteTo(b []byte, _ netip.AddrPort) (int, error) {
	p.mu.Lock()
	p.writes++
	p.bytes += len(b)
	p.mu.Unlock()
	return len(b), nil
}

func (p *fakePC) LocalAddr() netip.AddrPort { return p.addr }
func (p *fakePC) Close() error              { p.once.Do(func() { close(p.closed) }); return nil }

type fakeRelayNet struct {
	mu   sync.Mutex
	next uint16
}

func (n *fakeRelayNet) ListenUDP(local netip.AddrPort) (rtc.PacketConn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.next++
	return newFakePC(netip.AddrPortFrom(local.Addr(), 40000+n.next)), nil
}

type nopConn struct{ net.Conn }

func (nopConn) Close() error { return nil }

// fuzzHarness drives a Server without goroutines on the client side.
type fuzzHarness struct {
	t       testing.TB
	s       *Server
	clk     *fakeClock
	sch     *fakeScheduler
	lis     *fakePC
	sc      *streamConn
	fr      *framer
	streamN uint64
	tidSeq  uint32
}

func newFuzzHarness(t testing.TB, mode uint16) *fuzzHarness {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	h := &fuzzHarness{t: t, clk: clk, sch: &fakeScheduler{clk: clk}}
	cfg := Config{
		Users:              map[string]string{"alice": "secret"},
		RelayNet:           &fakeRelayNet{},
		RelayIP:            netip.MustParseAddr(srvIP),
		Clock:              clk,
		Scheduler:          h.sch,
		Misbehave:          Misbehaviour(mode & 0x0FFF),
		PasswordAlgorithms: mode&0x1000 != 0,
		OversizeBytes:      2000,
	}
	if mode&0x2000 != 0 {
		cfg.Impair = RandomImpairment(uint64(mode), 0.3, 10*time.Millisecond, 50*time.Millisecond)
	}
	if mode&0x4000 != 0 {
		cfg.MaxAllocations, cfg.UserQuota, cfg.MaxPermissions, cfg.MaxChannels = 2, 2, 2, 2
		cfg.MaxMessageSize, cfg.StreamQueue, cfg.MaxDelayed = 256, 4, 4
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.s = s
	h.lis = newFakePC(netip.MustParseAddrPort(srvIP + ":3478"))
	h.newStream()
	return h
}

func (h *fuzzHarness) newStream() {
	h.streamN++
	sc := &streamConn{s: h.s, id: 1 << 40 * h.streamN, raw: nopConn{}, out: make(chan []byte, h.s.cfg.StreamQueue), done: make(chan struct{})}
	sc.src = source{proto: tTCP, client: netip.MustParseAddrPort(cliIP + ":50000"), server: netip.MustParseAddrPort(srvIP + ":3478"), sc: sc}
	h.s.mu.Lock()
	h.s.streams[sc.id] = sc
	h.s.mu.Unlock()
	h.sc, h.fr = sc, newFramer(h.s.cfg.MaxMessageSize)
}

func (h *fuzzHarness) udpSource(i byte) *source {
	return &source{proto: tUDP, client: netip.AddrPortFrom(netip.MustParseAddr(cliIP), 50000+uint16(i%4)),
		server: h.lis.addr, pc: h.lis}
}

func (h *fuzzHarness) drain() {
	for {
		select {
		case <-h.sc.out:
			h.sc.pending.Add(-1)
		default:
			return
		}
	}
}

// sign rebuilds a request with valid credentials and a current nonce.
func (h *fuzzHarness) sign(m *message) []byte {
	b := newBuilder(m.method, m.class, m.tid)
	for _, a := range m.attrs {
		switch a.typ {
		case attrUsername, attrRealm, attrNonce, attrMessageIntegrity, attrMessageIntegrity256,
			attrFingerprint, attrPasswordAlgorithm, attrPasswordAlgorithms:
			continue
		}
		b.add(a.typ, a.val)
	}
	return h.signBuilder(b)
}

func (h *fuzzHarness) signBuilder(b *builder) []byte {
	b.add(attrUsername, []byte("alice"))
	b.add(attrRealm, []byte(h.s.cfg.Realm))
	b.add(attrNonce, h.s.makeNonce())
	k := md5.Sum([]byte("alice:" + h.s.cfg.Realm + ":secret"))
	b.addIntegrity(k[:])
	b.addFingerprint()
	return b.bytes()
}

func (h *fuzzHarness) tid() [12]byte {
	h.tidSeq++
	var t [12]byte
	binary.BigEndian.PutUint32(t[8:], h.tidSeq)
	return t
}

func fuzzPeer(p []byte) netip.AddrPort {
	var b [6]byte
	copy(b[:], p)
	ip := netip.AddrFrom4([4]byte{192, 0, 2, b[0] % 4})
	return netip.AddrPortFrom(ip, 4000+uint16(b[1]%4))
}

// template builds a well-formed message so the fuzzer reaches deep state.
func (h *fuzzHarness) template(p []byte) []byte {
	if len(p) == 0 {
		p = []byte{0}
	}
	sel, rest := p[0], p[1:]
	switch sel % 7 {
	case 0:
		b := newBuilder(methodAllocate, classRequest, h.tid())
		transportAttr(b)
		return h.signBuilder(b)
	case 1:
		b := newBuilder(methodRefresh, classRequest, h.tid())
		var lt byte
		if len(rest) > 0 {
			lt = rest[0]
		}
		b.addUint32(attrLifetime, uint32(lt)*30)
		return h.signBuilder(b)
	case 2:
		b := newBuilder(methodCreatePermission, classRequest, h.tid())
		b.addXORAddr(attrXORPeerAddress, fuzzPeer(rest))
		return h.signBuilder(b)
	case 3:
		b := newBuilder(methodChannelBind, classRequest, h.tid())
		var n byte
		if len(rest) > 2 {
			n = rest[2]
		}
		b.add(attrChannelNumber, []byte{0x40, n % 4, 0, 0})
		b.addXORAddr(attrXORPeerAddress, fuzzPeer(rest))
		return h.signBuilder(b)
	case 4:
		b := newBuilder(methodSend, classIndication, h.tid())
		b.addXORAddr(attrXORPeerAddress, fuzzPeer(rest))
		b.add(attrData, rest)
		return b.bytes()
	case 5:
		var n byte
		if len(rest) > 0 {
			n = rest[0]
		}
		return appendChannelData(nil, 0x4000+uint16(n%4), rest, true)
	default:
		b := newBuilder(methodBinding, classRequest, h.tid())
		return b.bytes()
	}
}

func (h *fuzzHarness) allocsSorted() []*allocation {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	var out []*allocation
	for _, a := range h.s.allocs {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].relayAddr.Compare(out[j].relayAddr) < 0 })
	return out
}

// op applies one fuzz record.
func (h *fuzzHarness) op(code byte, p []byte) {
	switch code % 8 {
	case 0: // raw datagram
		h.s.handlePacket(h.udpSource(code>>3), p)
	case 1: // raw stream bytes
		if err := h.fr.push(p, func(f []byte) { h.s.handlePacket(&h.sc.src, f) }); err != nil {
			h.s.closeStream(h.sc)
			h.newStream()
		}
	case 2: // peer datagram into a relay
		as := h.allocsSorted()
		if len(as) == 0 {
			return
		}
		a := as[int(code>>3)%len(as)]
		h.s.mu.Lock()
		if !a.closed && len(p) <= h.s.cfg.MaxMessageSize-48 {
			h.s.fromPeerLocked(a, fuzzPeer(p), p)
		}
		h.s.mu.Unlock()
	case 3: // advance time
		var d byte
		if len(p) > 0 {
			d = p[0]
		}
		h.clk.advance(time.Duration(d) * 7 * time.Second)
		h.sch.run()
	case 4: // signed datagram
		if m, err := parseMessage(p); err == nil && m.class == classRequest {
			p = h.sign(m)
		}
		h.s.handlePacket(h.udpSource(code>>3), p)
	case 5: // template over UDP
		h.s.handlePacket(h.udpSource(code>>3), h.template(p))
	case 6: // template over the stream
		f := h.template(p)
		if fl, err := frameLen(f); err == nil && fl <= h.s.cfg.MaxMessageSize {
			h.s.handlePacket(&h.sc.src, f)
		}
	case 7: // timers
		h.sch.run()
	}
	h.drain()
}

func (h *fuzzHarness) check() {
	s := h.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.allocs) > s.cfg.MaxAllocations {
		h.t.Fatalf("%d allocations", len(s.allocs))
	}
	for _, a := range s.allocs {
		if len(a.perms) > s.cfg.MaxPermissions || len(a.chans) > s.cfg.MaxChannels || len(a.byPeer) != len(a.chans) {
			h.t.Fatalf("allocation state: perms %d chans %d byPeer %d", len(a.perms), len(a.chans), len(a.byPeer))
		}
		if s.perUser[a.user] > s.cfg.UserQuota {
			h.t.Fatalf("user quota %d", s.perUser[a.user])
		}
	}
	if len(s.timers) > s.cfg.MaxDelayed || len(s.errCodes) > 64 {
		h.t.Fatalf("timers %d codes %d", len(s.timers), len(s.errCodes))
	}
	if h.fr.n > len(h.fr.buf) {
		h.t.Fatal("framer overflow")
	}
}

// runRecords splits data into records: op byte, length byte, payload.
func runRecords(t testing.TB, data []byte, mode uint16) {
	h := newFuzzHarness(t, mode)
	defer h.s.Close()
	for n := 0; len(data) >= 2 && n < 512; n++ {
		code, l := data[0], int(data[1])
		data = data[2:]
		if code%8 == 0 || code%8 == 1 || code%8 == 4 {
			l *= 4 // raw records can be long enough for real messages
		}
		l = min(l, len(data))
		h.op(code, data[:l])
		data = data[l:]
		h.check()
	}
}

func rec(code byte, p []byte) []byte {
	l := len(p)
	if code%8 == 0 || code%8 == 1 || code%8 == 4 {
		for len(p)%4 != 0 {
			p = append(p, 0)
		}
		l = len(p) / 4
	}
	return append([]byte{code, byte(l)}, p...)
}

func fuzzSeeds() [][]byte {
	var flow []byte
	flow = append(flow, rec(5, []byte{0})...)            // allocate
	flow = append(flow, rec(5, []byte{2, 1, 0})...)      // permission
	flow = append(flow, rec(5, []byte{4, 1, 0, 'x'})...) // send
	flow = append(flow, rec(2, []byte{1, 0, 'y'})...)    // peer data
	flow = append(flow, rec(5, []byte{3, 1, 0, 0})...)   // channel bind
	flow = append(flow, rec(5, []byte{5, 0, 'z'})...)    // channel data
	flow = append(flow, rec(2, []byte{1, 0, 'w'})...)
	flow = append(flow, rec(6, []byte{0})...) // stream allocate
	flow = append(flow, rec(6, []byte{2, 2, 1})...)
	flow = append(flow, rec(3, []byte{50})...) // 350 s: permission expiry
	flow = append(flow, rec(5, []byte{1, 0})...)
	req, _ := hex.DecodeString(strings.Join(strings.Fields(rfc5769Request), ""))
	return [][]byte{
		flow,
		rec(0, req),
		rec(1, append(append([]byte{}, req...), appendChannelData(nil, 0x4000, []byte("abc"), true)...)),
		rec(4, req),
	}
}

// FuzzTURNDServer feeds datagrams, stream bytes, peer traffic and clock
// steps into a server; it must not crash, hang or exceed its caps.
func FuzzTURNDServer(f *testing.F) {
	for i, s := range fuzzSeeds() {
		f.Add(s, uint16(0))
		f.Add(s, uint16(0x4000|0x2000|i))
		f.Add(s, uint16(0x1000))
	}
	f.Add(fuzzSeeds()[0], uint16(ShortLifetimes|DropChannelData))
	f.Add(fuzzSeeds()[0], uint16(OversizeResponses|BadIntegrity|WrongTransactionID|TruncateResponses))
	f.Fuzz(func(t *testing.T, data []byte, mode uint16) {
		fuzzcheck.Run(t, func() { runRecords(t, data, mode) }, data, mode)
	})
}

// TestFuzzSeedFlow makes sure the seed flow actually reaches the relay.
func TestFuzzSeedFlow(t *testing.T) {
	h := newFuzzHarness(t, 0)
	defer h.s.Close()
	data := fuzzSeeds()[0]
	for len(data) >= 2 {
		code, l := data[0], int(data[1])
		data = data[2:]
		if code%8 == 0 || code%8 == 1 || code%8 == 4 {
			l *= 4
		}
		h.op(code, data[:l])
		data = data[l:]
		h.check()
	}
	st := h.s.Stats()
	if st.AllocsCreated != 2 || st.RelayedToPeer != 2 || st.RelayedToClient != 2 || st.ChannelBinds != 1 || st.DropNoPermission != 0 {
		t.Fatalf("seed flow stats %+v", st)
	}
}
