package turnd

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"
)

var transports = []transport{tUDP, tTCP, tTLS}

func TestBinding(t *testing.T) {
	e := newEnv(t, nil)
	for _, p := range transports {
		c := e.client(p)
		m := c.roundTrip(c.build(methodBinding, classRequest, nil))
		if m.class != classSuccess || !m.checkFingerprint() {
			t.Fatalf("%v: class %d", p, m.class)
		}
		v, _ := m.get(attrXORMappedAddress)
		got, err := parseXORAddr(v, m.tid)
		if err != nil || got != c.local() {
			t.Fatalf("%v: XOR-MAPPED-ADDRESS %v %v want %v", p, got, err, c.local())
		}
		v, _ = m.get(attrMappedAddress)
		if got, err := parseAddr(v); err != nil || got != c.local() {
			t.Fatalf("%v: MAPPED-ADDRESS %v %v", p, got, err)
		}
		if sw, _ := m.get(attrSoftware); string(sw) != "turnd-test" {
			t.Fatalf("SOFTWARE %q", sw)
		}
	}
	if st := e.srv.Stats(); st.Bindings != 3 || st.Streams != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestAllocate(t *testing.T) {
	for _, p := range transports {
		t.Run(p.String(), func(t *testing.T) {
			e := newEnv(t, nil)
			c := e.client(p)
			// First attempt: 401 with REALM and NONCE, no integrity.
			m := c.roundTrip(c.build(methodAllocate, classRequest, transportAttr))
			if errCode(m) != 401 || m.mi >= 0 {
				t.Fatalf("first allocate: %d mi=%d", errCode(m), m.mi)
			}
			if r, _ := m.get(attrRealm); string(r) != "turnd.test" {
				t.Fatalf("realm %q", r)
			}
			c.realm, _ = m.get(attrRealm)
			c.nonce, _ = m.get(attrNonce)
			c.realm, c.nonce = bytes.Clone(c.realm), bytes.Clone(c.nonce)
			req := c.build(methodAllocate, classRequest, transportAttr)
			m = c.roundTrip(req)
			if m.class != classSuccess {
				t.Fatalf("allocate: %d", errCode(m))
			}
			c.checkMI(m)
			v, _ := m.get(attrXORRelayedAddress)
			relay, _ := parseXORAddr(v, m.tid)
			if relay.Addr() != mustIP(srvIP) || relay.Port() == 0 {
				t.Fatalf("relay %v", relay)
			}
			v, _ = m.get(attrXORMappedAddress)
			if mapped, _ := parseXORAddr(v, m.tid); mapped != c.local() {
				t.Fatalf("mapped %v", mapped)
			}
			if lt := lifetimeOf(t, m); lt != 600 {
				t.Fatalf("lifetime %d", lt)
			}
			// Retransmission: the same response; a new transaction: 437.
			first := m.raw
			if m2 := c.roundTrip(req); !bytes.Equal(m2.raw, first) {
				t.Fatal("retransmission answered differently")
			}
			if m3 := c.do(methodAllocate, transportAttr); errCode(m3) != 437 {
				t.Fatalf("second allocate: %d", errCode(m3))
			} else {
				c.checkMI(m3)
			}
			al := e.srv.Allocations()
			if len(al) != 1 || al[0].Relay != relay || al[0].User != "alice" || al[0].Transport != p.String() || al[0].Client != c.local() {
				t.Fatalf("allocations %+v", al)
			}
		})
	}
}

func TestAuthFailures(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client(tUDP)
	c.pass = "wrong"
	if m := c.do(methodAllocate, transportAttr); errCode(m) != 401 || m.mi >= 0 {
		t.Fatalf("wrong password: %d", errCode(m))
	}
	c.user, c.pass = "mallory", "x"
	if m := c.do(methodAllocate, transportAttr); errCode(m) != 401 {
		t.Fatalf("unknown user: %d", errCode(m))
	}
	// Integrity without USERNAME: 400.
	b := newBuilder(methodAllocate, classRequest, e.tid())
	transportAttr(b)
	b.addIntegrity([]byte("k"))
	if m := c.roundTrip(b.bytes()); errCode(m) != 400 {
		t.Fatalf("missing username: %d", errCode(m))
	}
	// A forged nonce is stale.
	c.user, c.pass = "alice", "secret"
	c.nonce = []byte("0000000000000000000000000000000000")
	c.realm = []byte("turnd.test")
	if m := c.roundTrip(c.build(methodAllocate, classRequest, transportAttr)); errCode(m) != 438 {
		t.Fatalf("forged nonce: %d", errCode(m))
	}
	// Bad fingerprint: silently dropped.
	req := c.build(methodBinding, classRequest, nil)
	req[len(req)-1] ^= 1
	c.send(req)
	e.settle()
	if got := c.pending(); len(got) != 0 {
		t.Fatalf("answered a bad fingerprint: %d frames", len(got))
	}
	st := e.srv.Stats()
	if st.BadFingerprint != 1 || st.AuthFailures < 3 || st.StaleNonces != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestRequestErrors(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client(tUDP)
	if m := c.do(methodAllocate, nil); errCode(m) != 400 {
		t.Fatalf("no REQUESTED-TRANSPORT: %d", errCode(m))
	}
	if m := c.do(methodAllocate, func(b *builder) { b.add(attrRequestedTransport, []byte{6, 0, 0, 0}) }); errCode(m) != 442 {
		t.Fatalf("TCP transport: %d", errCode(m))
	}
	if m := c.do(methodAllocate, func(b *builder) {
		transportAttr(b)
		b.add(attrRequestedFamily, []byte{2, 0, 0, 0})
	}); errCode(m) != 440 {
		t.Fatalf("IPv6 family: %d", errCode(m))
	}
	m := c.do(methodAllocate, func(b *builder) {
		transportAttr(b)
		b.add(0x7777, []byte{1})
	})
	if errCode(m) != 420 {
		t.Fatalf("unknown attribute: %d", errCode(m))
	}
	if v, _ := m.get(attrUnknownAttributes); !bytes.Equal(v, []byte{0x77, 0x77}) {
		t.Fatalf("UNKNOWN-ATTRIBUTES %x", v)
	}
	if m := c.do(0x00B, nil); errCode(m) != 400 {
		t.Fatalf("unknown method: %d", errCode(m))
	}
	// No allocation yet: 437 for the other requests.
	for _, meth := range []uint16{methodRefresh, methodCreatePermission} {
		if m := c.do(meth, peerAttr(e.peerAddr)); errCode(m) != 437 {
			t.Fatalf("method %d without allocation: %d", meth, errCode(m))
		}
	}
	c.allocate()
	if m := c.do(methodCreatePermission, nil); errCode(m) != 400 {
		t.Fatalf("CreatePermission without peer: %d", errCode(m))
	}
	if m := c.do(methodCreatePermission, peerAttr(mustAP("[2001:db8::1]:5"))); errCode(m) != 443 {
		t.Fatalf("IPv6 peer: %d", errCode(m))
	}
	// Another user on the same 5-tuple: 441.
	c.user, c.pass = "bob", "hunter2"
	if m := c.do(methodRefresh, nil); errCode(m) != 441 {
		t.Fatalf("other user: %d", errCode(m))
	}
	codes := e.srv.Stats().ErrorCodes
	for _, code := range []int{400, 401, 420, 437, 440, 441, 442, 443} {
		if codes[code] == 0 {
			t.Errorf("no %d counted: %v", code, codes)
		}
	}
}

func TestStaleNonce(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.NonceLifetime = time.Minute })
	c := e.client(tUDP)
	c.allocate()
	old := bytes.Clone(c.nonce)
	e.w.Clock.Advance(2 * time.Minute)
	m := c.roundTrip(c.build(methodRefresh, classRequest, nil))
	if errCode(m) != 438 {
		t.Fatalf("refresh with old nonce: %d", errCode(m))
	}
	n, _ := m.get(attrNonce)
	if bytes.Equal(n, old) {
		t.Fatal("438 repeated the stale nonce")
	}
	if m := c.do(methodRefresh, nil); m.class != classSuccess {
		t.Fatalf("refresh after new nonce: %d", errCode(m))
	}
}

func TestRefreshAndExpiry(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client(tUDP)
	c.allocate()
	m := c.do(methodRefresh, func(b *builder) { b.addUint32(attrLifetime, 1200) })
	if m.class != classSuccess || lifetimeOf(t, m) != 1200 {
		t.Fatalf("refresh: %d", errCode(m))
	}
	c.checkMI(m)
	// Below the default the default applies; above the maximum, the max.
	if m := c.do(methodRefresh, func(b *builder) { b.addUint32(attrLifetime, 10) }); lifetimeOf(t, m) != 600 {
		t.Fatalf("short request: %d", lifetimeOf(t, m))
	}
	if m := c.do(methodRefresh, func(b *builder) { b.addUint32(attrLifetime, 1e9) }); lifetimeOf(t, m) != 3600 {
		t.Fatalf("long request: %d", lifetimeOf(t, m))
	}
	e.w.Clock.Advance(3599 * time.Second)
	if n := e.srv.Stats().Allocations; n != 1 {
		t.Fatalf("expired early: %d", n)
	}
	e.w.Clock.Advance(2 * time.Second)
	st := e.srv.Stats()
	if st.Allocations != 0 || st.AllocsExpired != 1 {
		t.Fatalf("after expiry: %+v", st)
	}
	c.nonce = nil // the nonce expired too
	if m := c.do(methodRefresh, nil); errCode(m) != 437 {
		t.Fatalf("refresh after expiry: %d", errCode(m))
	}
	// Lifetime 0 deletes.
	c.allocate()
	m = c.do(methodRefresh, func(b *builder) { b.addUint32(attrLifetime, 0) })
	if m.class != classSuccess || lifetimeOf(t, m) != 0 {
		t.Fatalf("delete: %d", errCode(m))
	}
	if st := e.srv.Stats(); st.Allocations != 0 || st.AllocsDeleted != 1 {
		t.Fatalf("after delete: %+v", st)
	}
}

func TestSendDataIndications(t *testing.T) {
	for _, p := range transports {
		t.Run(p.String(), func(t *testing.T) {
			e := newEnv(t, nil)
			c := e.client(p)
			relay := c.allocate()
			// No permission: both directions dropped.
			c.sendIndication(e.peerAddr, []byte("early"))
			e.peerSend([]byte("unsolicited"), relay)
			e.settle()
			if st := e.srv.Stats(); st.DropNoPermission != 2 {
				t.Fatalf("drops %d", st.DropNoPermission)
			}
			if got := c.pending(); len(got) != 0 {
				t.Fatalf("client got %d frames", len(got))
			}
			c.permit(e.peerAddr)
			c.sendIndication(e.peerAddr, []byte("hello peer"))
			data, from := e.peerRecv()
			if string(data) != "hello peer" || from != relay {
				t.Fatalf("peer got %q from %v", data, from)
			}
			e.peerSend([]byte("hello client"), relay)
			f := c.wait(func(f []byte) bool { return isSTUN(f) })
			m, err := parseMessage(f)
			if err != nil || m.method != methodData || m.class != classIndication {
				t.Fatalf("data indication: %v %x/%d", err, m.method, m.class)
			}
			pv, _ := m.get(attrXORPeerAddress)
			if pa, _ := parseXORAddr(pv, m.tid); pa != e.peerAddr {
				t.Fatalf("peer address %v", pa)
			}
			if d, _ := m.get(attrData); string(d) != "hello client" {
				t.Fatalf("data %q", d)
			}
			// The permission covers the IP, any port.
			other := mustAP(peerIP + ":4001")
			peer2, _ := e.ph.ListenUDPConn(other)
			defer peer2.Close()
			c.sendIndication(other, []byte("port2"))
			e.settle()
			buf := make([]byte, 100)
			if n, _, ok := peer2.TryReadFrom(buf); !ok || string(buf[:n]) != "port2" {
				t.Fatal("permission did not cover another port")
			}
			// Permission expiry after 5 minutes without refresh.
			e.w.Clock.Advance(5*time.Minute + time.Second)
			before := e.srv.Stats().DropNoPermission
			e.peerSend([]byte("late"), relay)
			c.sendIndication(e.peerAddr, []byte("late"))
			e.settle()
			if st := e.srv.Stats(); st.DropNoPermission != before+2 || st.PermsActive != 0 {
				t.Fatalf("after permission expiry: drops %d->%d active %d", before, st.DropNoPermission, st.PermsActive)
			}
			if got := c.pending(); len(got) != 0 {
				t.Fatalf("client got %d frames after expiry", len(got))
			}
		})
	}
}

func TestPermissionRefresh(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client(tUDP)
	relay := c.allocate()
	c.permit(e.peerAddr)
	e.w.Clock.Advance(4 * time.Minute)
	c.permit(e.peerAddr) // refreshed: 5 more minutes
	e.w.Clock.Advance(4 * time.Minute)
	e.peerSend([]byte("still"), relay)
	c.wait(isSTUN)
	if st := e.srv.Stats(); st.RelayedToClient != 1 || st.PermsActive != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestChannels(t *testing.T) {
	for _, p := range transports {
		t.Run(p.String(), func(t *testing.T) {
			e := newEnv(t, nil)
			c := e.client(p)
			relay := c.allocate()
			m := c.bind(0x4000, e.peerAddr)
			if m.class != classSuccess {
				t.Fatalf("bind: %d", errCode(m))
			}
			c.checkMI(m)
			payload := []byte("hello") // 5 bytes: padding visible over streams
			c.send(appendChannelData(nil, 0x4000, payload, p != tUDP))
			data, from := e.peerRecv()
			if !bytes.Equal(data, payload) || from != relay {
				t.Fatalf("peer got %q from %v", data, from)
			}
			e.peerSend([]byte("world"), relay)
			f := c.wait(func(f []byte) bool { return f[0]>>6 == 1 })
			wantLen := 9
			if p != tUDP {
				wantLen = 12
			}
			if len(f) != wantLen {
				t.Fatalf("ChannelData frame %d bytes, want %d", len(f), wantLen)
			}
			num, d, err := parseChannelData(f)
			if err != nil || num != 0x4000 || string(d) != "world" {
				t.Fatalf("channel data %x %q %v", num, d, err)
			}
			if p != tUDP && !bytes.Equal(f[9:], []byte{0, 0, 0}) {
				t.Fatalf("padding %x", f[9:])
			}
			// The bind installed a permission: Send indications work too.
			c.sendIndication(e.peerAddr, []byte("ind"))
			if data, _ := e.peerRecv(); string(data) != "ind" {
				t.Fatalf("indication after bind: %q", data)
			}
			// Unbound channel: dropped.
			c.send(appendChannelData(nil, 0x4001, payload, p != tUDP))
			e.settle()
			st := e.srv.Stats()
			if st.DropNoChannel != 1 || st.ChansActive != 1 {
				t.Fatalf("stats %+v", st)
			}
			al := e.srv.Allocations()
			if al[0].Channels[0x4000] != e.peerAddr {
				t.Fatalf("channels %v", al[0].Channels)
			}
			// Channel expiry after 10 minutes; the allocation and the
			// permission are refreshed so only the channel expires.
			c.do(methodRefresh, func(b *builder) { b.addUint32(attrLifetime, 3600) })
			e.w.Clock.Advance(4 * time.Minute)
			c.permit(e.peerAddr)
			e.w.Clock.Advance(4 * time.Minute)
			c.permit(e.peerAddr)
			e.w.Clock.Advance(2*time.Minute + time.Second)
			e.peerSend([]byte("after"), relay)
			f = c.wait(func([]byte) bool { return true })
			if !isSTUN(f) {
				t.Fatal("expired channel still used toward the client")
			}
		})
	}
}

func TestChannelBindErrors(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client(tUDP)
	c.allocate()
	other := mustAP(peerIP + ":4001")
	for _, tc := range []struct {
		num  uint16
		peer netip.AddrPort
		code int
	}{
		{0x3FFF, e.peerAddr, 400},
		{0x5000, e.peerAddr, 400},
		{0x4000, mustAP(peerIP + ":0"), 400},
		{0x4000, e.peerAddr, 0},
		{0x4000, e.peerAddr, 0}, // refresh
		{0x4000, other, 400},    // channel bound to another peer
		{0x4001, e.peerAddr, 400},
		{0x4001, other, 0},
	} {
		m := c.bind(tc.num, tc.peer)
		if errCode(m) != tc.code {
			t.Fatalf("bind %x %v: %d want %d", tc.num, tc.peer, errCode(m), tc.code)
		}
	}
	// After expiry the number stays reserved for its peer for 5 minutes.
	c.do(methodRefresh, func(b *builder) { b.addUint32(attrLifetime, 3600) })
	e.w.Clock.Advance(11 * time.Minute)
	if m := c.bind(0x4000, mustAP(peerIP+":4002")); errCode(m) != 400 {
		t.Fatalf("reserved channel rebound: %d", errCode(m))
	}
	e.w.Clock.Advance(5 * time.Minute)
	if m := c.bind(0x4000, mustAP(peerIP+":4002")); m.class != classSuccess {
		t.Fatalf("channel after reserve: %d", errCode(m))
	}
}

func TestPasswordAlgorithms(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.PasswordAlgorithms = true })
	c := e.client(tUDP)
	m := c.roundTrip(c.build(methodAllocate, classRequest, transportAttr))
	if errCode(m) != 401 {
		t.Fatalf("%d", errCode(m))
	}
	n, _ := m.get(attrNonce)
	if !strings.HasPrefix(string(n), "obMatJos2gAAA") {
		t.Fatalf("nonce %q lacks the cookie", n)
	}
	pa, ok := m.get(attrPasswordAlgorithms)
	if !ok || !bytes.Equal(pa, []byte{0, 1, 0, 0, 0, 2, 0, 0}) {
		t.Fatalf("PASSWORD-ALGORITHMS %x", pa)
	}
	c.sha = true
	c.nonce = nil
	relay := c.allocate()
	if !relay.IsValid() {
		t.Fatal("no relay")
	}
	// Legacy client (no algorithm attributes): MD5 still works.
	c2 := e.client(tUDP)
	c2.allocate()
	// Mismatched PASSWORD-ALGORITHMS: 400.
	c3 := e.client(tUDP)
	c3.realm, c3.nonce = c.realm, c.nonce
	c3.sha = true
	c3.pwa = []byte{0, 2, 0, 0}
	if m := c3.roundTrip(c3.build(methodAllocate, classRequest, transportAttr)); errCode(m) != 400 {
		t.Fatalf("mismatched algorithms: %d", errCode(m))
	}
}

func TestMisbehaviour(t *testing.T) {
	// Each case sets the mode after a clean allocation (where relevant).
	t.Run("never-respond", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = NeverRespond })
		c := e.client(tUDP)
		c.send(c.build(methodBinding, classRequest, nil))
		e.settle()
		if got := c.pending(); len(got) != 0 || e.srv.Stats().Unanswered != 1 {
			t.Fatalf("answered: %d", len(got))
		}
	})
	t.Run("always-401", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = Always401 })
		c := e.client(tUDP)
		if m := c.do(methodAllocate, transportAttr); errCode(m) != 401 {
			t.Fatalf("%d", errCode(m))
		}
	})
	t.Run("always-stale-nonce", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = AlwaysStaleNonce })
		c := e.client(tUDP)
		if m := c.do(methodAllocate, transportAttr); errCode(m) != 438 {
			t.Fatalf("%d", errCode(m))
		}
	})
	t.Run("bad-integrity", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = BadIntegrity })
		c := e.client(tUDP)
		m := c.do(methodAllocate, transportAttr)
		if m.class != classSuccess || m.checkIntegrity(c.key()) || !m.checkFingerprint() {
			t.Fatalf("class %d integrity %v", m.class, m.checkIntegrity(c.key()))
		}
	})
	t.Run("wrong-tid", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = WrongTransactionID })
		c := e.client(tUDP)
		req := c.build(methodBinding, classRequest, nil)
		c.send(req)
		e.settle()
		got := c.pending()
		if len(got) != 1 || tidOf(got[0]) == tidOf(req) {
			t.Fatalf("got %d frames", len(got))
		}
	})
	t.Run("short-lifetimes", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = ShortLifetimes; c.ShortLifetime = 20 * time.Second })
		c := e.client(tUDP)
		m := c.do(methodAllocate, transportAttr)
		if lifetimeOf(t, m) != 20 {
			t.Fatalf("lifetime %d", lifetimeOf(t, m))
		}
		e.w.Clock.Advance(21 * time.Second)
		if e.srv.Stats().Allocations != 0 {
			t.Fatal("short allocation survived")
		}
	})
	t.Run("refuse-permissions", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = RefusePermissions })
		c := e.client(tUDP)
		c.allocate()
		if m := c.do(methodCreatePermission, peerAttr(e.peerAddr)); errCode(m) != 403 {
			t.Fatalf("%d", errCode(m))
		}
	})
	t.Run("refuse-channel-bind", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = RefuseChannelBind })
		c := e.client(tUDP)
		c.allocate()
		if m := c.bind(0x4000, e.peerAddr); errCode(m) != 403 {
			t.Fatalf("%d", errCode(m))
		}
		c.permit(e.peerAddr) // permissions still work
	})
	t.Run("try-alternate", func(t *testing.T) {
		alt := mustAP("203.0.113.9:3478")
		e := newEnv(t, func(c *Config) {
			c.Misbehave, c.AlternateServer, c.AlternateDomain = TryAlternate, alt, "alt.test"
		})
		for _, p := range []transport{tUDP, tTLS} {
			c := e.client(p)
			m := c.do(methodAllocate, transportAttr)
			if errCode(m) != 300 {
				t.Fatalf("%d", errCode(m))
			}
			c.checkMI(m)
			v, _ := m.get(attrAlternateServer)
			if got, _ := parseAddr(v); got != alt {
				t.Fatalf("ALTERNATE-SERVER %v", got)
			}
			d, ok := m.get(attrAlternateDomain)
			if ok != (p == tTLS) || (ok && string(d) != "alt.test") {
				t.Fatalf("%v: ALTERNATE-DOMAIN %q %v", p, d, ok)
			}
		}
	})
	t.Run("drop-channel-data", func(t *testing.T) {
		e := newEnv(t, nil)
		c := e.client(tUDP)
		relay := c.allocate()
		c.bind(0x4000, e.peerAddr)
		e.srv.SetMisbehaviour(DropChannelData)
		c.send(appendChannelData(nil, 0x4000, []byte("x"), false))
		e.peerSend([]byte("y"), relay)
		e.settle()
		if got := c.pending(); len(got) != 0 || e.srv.Stats().DropChannelData != 2 || e.srv.Stats().RelayedToPeer != 0 {
			t.Fatalf("got %d frames, stats %+v", len(got), e.srv.Stats())
		}
		// Indications still pass.
		c.sendIndication(e.peerAddr, []byte("z"))
		if d, _ := e.peerRecv(); string(d) != "z" {
			t.Fatalf("%q", d)
		}
	})
	t.Run("truncate-responses", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = TruncateResponses })
		c := e.client(tUDP)
		c.send(c.build(methodBinding, classRequest, nil))
		e.settle()
		got := c.pending()
		if len(got) != 1 {
			t.Fatalf("%d frames", len(got))
		}
		if _, err := parseMessage(got[0]); err == nil {
			t.Fatal("truncated response parsed")
		}
	})
	t.Run("oversize-responses", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.Misbehave = OversizeResponses })
		for _, p := range []transport{tUDP, tTCP} {
			c := e.client(p)
			m := c.roundTrip(c.build(methodBinding, classRequest, nil))
			if len(m.raw) < 65000 || m.class != classSuccess {
				t.Fatalf("%v: %d bytes", p, len(m.raw))
			}
		}
	})
	t.Run("parse-names", func(t *testing.T) {
		all := Misbehaviour(0)
		for _, n := range misbehaviourNames {
			all |= n.m
		}
		got, err := ParseMisbehaviour(all.String())
		if err != nil || got != all {
			t.Fatalf("%v %v", got, err)
		}
		if _, err := ParseMisbehaviour("bogus"); err == nil {
			t.Fatal("bogus accepted")
		}
	})
}

func TestPeerFilter(t *testing.T) {
	e := newEnv(t, func(c *Config) {
		c.PeerFilter = func(p netip.AddrPort) bool { return !p.Addr().IsPrivate() }
	})
	c := e.client(tUDP)
	c.allocate()
	if m := c.do(methodCreatePermission, peerAttr(mustAP("10.0.0.1:9"))); errCode(m) != 403 {
		t.Fatalf("private peer: %d", errCode(m))
	}
	c.permit(e.peerAddr)
}

func TestCaps(t *testing.T) {
	t.Run("user-quota", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.UserQuota = 2 })
		e.client(tUDP).allocate()
		e.client(tUDP).allocate()
		if m := e.client(tUDP).do(methodAllocate, transportAttr); errCode(m) != 486 {
			t.Fatalf("%d", errCode(m))
		}
		c := e.client(tUDP)
		c.user, c.pass = "bob", "hunter2"
		c.allocate()
	})
	t.Run("max-allocations", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.MaxAllocations = 1 })
		e.client(tUDP).allocate()
		if m := e.client(tUDP).do(methodAllocate, transportAttr); errCode(m) != 508 {
			t.Fatalf("%d", errCode(m))
		}
	})
	t.Run("permissions", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.MaxPermissions = 2 })
		c := e.client(tUDP)
		c.allocate()
		m := c.do(methodCreatePermission, func(b *builder) {
			for i := 1; i <= 3; i++ {
				b.addXORAddr(attrXORPeerAddress, netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}), 1))
			}
		})
		if errCode(m) != 508 {
			t.Fatalf("%d", errCode(m))
		}
		if e.srv.Stats().PermsActive != 0 {
			t.Fatal("partial install")
		}
		c.permit(mustAP("192.0.2.1:1"))
		c.permit(mustAP("192.0.2.2:1"))
		c.permit(mustAP("192.0.2.2:7")) // refresh, not new
		if m := c.do(methodCreatePermission, peerAttr(mustAP("192.0.2.3:1"))); errCode(m) != 508 {
			t.Fatalf("third: %d", errCode(m))
		}
	})
	t.Run("channels", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.MaxChannels = 1 })
		c := e.client(tUDP)
		c.allocate()
		c.bind(0x4000, e.peerAddr)
		if m := c.bind(0x4001, mustAP(peerIP+":1")); errCode(m) != 508 {
			t.Fatalf("%d", errCode(m))
		}
	})
	t.Run("udp-size", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.MaxMessageSize = 512 })
		c := e.client(tUDP)
		c.send(make([]byte, 600))
		e.settle()
		if e.srv.Stats().TooLarge != 1 {
			t.Fatal("oversized datagram not counted")
		}
	})
	t.Run("stream-frame-size", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.MaxMessageSize = 512 })
		c := e.client(tTCP)
		b := newBuilder(methodBinding, classRequest, e.tid())
		b.add(attrSoftware, make([]byte, 1000))
		c.sendFrames(b.bytes()[:600], 0)
		ok := e.w.Clock.StepUntil(func() bool { st := e.srv.Stats(); return st.Streams == 0 && st.TooLarge == 1 }, wallTimeout)
		if !ok {
			t.Fatalf("oversized frame: streams %d", e.srv.Stats().Streams)
		}
	})
	t.Run("stream-framing", func(t *testing.T) {
		e := newEnv(t, nil)
		c := e.client(tTCP)
		c.sendFrames([]byte{0xC0, 0, 0, 0}, 0)
		ok := e.w.Clock.StepUntil(func() bool { st := e.srv.Stats(); return st.Streams == 0 && st.FramingErrors == 1 }, wallTimeout)
		if !ok {
			t.Fatal("bad framing did not close the connection")
		}
	})
	t.Run("stream-conns", func(t *testing.T) {
		e := newEnv(t, func(c *Config) { c.MaxStreamConns = 1 })
		e.client(tTCP)
		ok := e.w.Clock.StepUntil(func() bool { return e.srv.Stats().Streams == 1 }, wallTimeout)
		if !ok {
			t.Fatal("first connection not accepted")
		}
		e.client(tTCP)
		ok = e.w.Clock.StepUntil(func() bool { return e.srv.Stats().StreamsRefused == 1 }, wallTimeout)
		if !ok {
			t.Fatal("second connection not refused")
		}
	})
}

func TestTCPCloseDeletesAllocation(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client(tTCP)
	c.allocate()
	c.conn.Close()
	ok := e.w.Clock.StepUntil(func() bool { st := e.srv.Stats(); return st.Allocations == 0 && st.Streams == 0 }, wallTimeout)
	if !ok {
		t.Fatal("allocation survived its connection")
	}
}

func TestImpairment(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.Impair = RandomImpairment(1, 0, 50*time.Millisecond, 0) })
	c := e.client(tUDP)
	relay := c.allocate()
	c.permit(e.peerAddr)
	start := e.w.Clock.Now()
	c.sendIndication(e.peerAddr, []byte("slow"))
	e.peerRecv()
	// 5 ms client link + 5 ms server link, 50 ms relay delay, 5+5 to the peer.
	if el := e.w.Clock.Now().Sub(start); el < 70*time.Millisecond || el > 71*time.Millisecond {
		t.Fatalf("delivery took %v", el)
	}
	e.srv.SetImpair(RandomImpairment(2, 1, 0, 0))
	c.sendIndication(e.peerAddr, []byte("lost"))
	e.peerSend([]byte("lost"), relay)
	e.settle()
	if st := e.srv.Stats(); st.ImpairDropped != 2 || st.ImpairDelayed != 1 {
		t.Fatalf("stats %+v", st)
	}
	// Custom hook: drop only toward the client.
	var seen []Direction
	e.srv.SetImpair(func(d Direction, p netip.AddrPort, n int) (bool, time.Duration) {
		seen = append(seen, d)
		return d == ToClient, 0
	})
	c.sendIndication(e.peerAddr, []byte("ok"))
	e.peerRecv()
	e.peerSend([]byte("dropped"), relay)
	e.settle()
	if len(seen) != 2 || seen[0] != ToPeer || seen[1] != ToClient || len(c.pending()) != 0 {
		t.Fatalf("hook saw %v", seen)
	}
}

func TestCloseJoins(t *testing.T) {
	base := runtime.NumGoroutine()
	e := newEnv(t, nil)
	c := e.client(tUDP)
	c.allocate()
	ct := e.client(tTCP)
	ct.allocate()
	ct.conn.Close()
	c.udp.Close()
	e.srv.Close()
	e.srv.Close() // idempotent
	if err := e.srv.ServeUDP(e.peer); err == nil {
		t.Fatal("ServeUDP after Close")
	}
	var n int
	for i := 0; i < 10000; i++ {
		if n = runtime.NumGoroutine(); n <= base {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("goroutines %d -> %d", base, n)
}

func TestDataIndicationIPv6(t *testing.T) {
	// The codec's XOR for IPv6 uses the transaction ID.
	tid := [12]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	p := mustAP("[2001:db8::7]:4242")
	v := appendXORAddr(nil, p, tid)
	if got, err := parseXORAddr(v, tid); err != nil || got != p {
		t.Fatalf("%v %v", got, err)
	}
	if binary.BigEndian.Uint16(v[2:4]) == 4242 {
		t.Fatal("port not XORed")
	}
}

// TestGarbageOverVnet sends random datagrams and byte streams through the
// real reader goroutines; the server must survive and keep answering.
func TestGarbageOverVnet(t *testing.T) {
	e := newEnv(t, nil)
	r := rand.New(rand.NewPCG(7, 8))
	c := e.client(tUDP)
	for i := 0; i < 300; i++ {
		b := make([]byte, r.IntN(200))
		for j := range b {
			b[j] = byte(r.Uint32())
		}
		if len(b) > 0 && i%3 == 0 {
			b[0] &= 0x3F // looks like STUN
		}
		c.send(b)
	}
	tc := e.client(tTCP)
	g := make([]byte, 5000)
	for j := range g {
		g[j] = byte(r.Uint32())
	}
	g[0] = 0x40 // a ChannelData header, then garbage
	tc.sendFrames(g, 0)
	// Raw TCP garbage into the TLS port: the handshake fails.
	raw, err := e.dialRaw(e.tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	raw.Write(g)
	ok := e.w.Clock.StepUntil(func() bool {
		st := e.srv.Stats()
		return st.TLSHandshakeFailures == 1 && st.Handled >= e.sent.Load()
	}, wallTimeout)
	if !ok {
		t.Fatalf("stats %+v", e.srv.Stats())
	}
	if m := c.roundTrip(c.build(methodBinding, classRequest, nil)); m.class != classSuccess {
		t.Fatal("server stopped answering")
	}
	c.allocate()
}
