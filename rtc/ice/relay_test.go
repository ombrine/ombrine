package ice

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/turnd"
	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

const turnIP = "203.0.113.7"

// turnServer starts turnd on a public host: UDP and TCP on 3478, TLS on
// 5349, name "turn.test" in the vnet DNS, certificate trusted by vnet's
// TLS client config.
func (e *env) turnServer(mod func(*turnd.Config)) *turnd.Server {
	e.t.Helper()
	h := e.host(nil, "turn", turnIP, 2*time.Millisecond)
	ca, err := turnd.NewTestCA("turn.test")
	if err != nil {
		e.t.Fatal(err)
	}
	e.w.SetTLSConfig(ca.ClientConfig())
	e.w.AddDNS("turn.test", addr(turnIP))
	cfg := turnd.Config{
		Users:     map[string]string{"user": "pass"},
		RelayNet:  h,
		RelayIP:   addr(turnIP),
		Clock:     e.clk,
		Scheduler: e.clk.Scheduler(),
		TLS:       ca.ServerConfig(),
	}
	if mod != nil {
		mod(&cfg)
	}
	srv, err := turnd.New(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	udp, err := h.ListenUDP(netip.AddrPortFrom(addr(turnIP), 3478))
	if err != nil {
		e.t.Fatal(err)
	}
	srv.ServeUDP(udp)
	tl, err := h.ListenTCP(netip.AddrPortFrom(addr(turnIP), 3478))
	if err != nil {
		e.t.Fatal(err)
	}
	srv.ServeTCP(tl)
	sl, err := h.ListenTCP(netip.AddrPortFrom(addr(turnIP), 5349))
	if err != nil {
		e.t.Fatal(err)
	}
	srv.ServeTLS(sl)
	e.streams = true // server goroutines
	e.t.Cleanup(func() { srv.Close() })
	return srv
}

func turnURL(url string) []Server {
	return []Server{{URLs: []string{url}, Username: "user", Credential: "pass"}}
}

// sendRecv sends n packets each way and waits for them.
func (e *env) sendRecv(a, b *peer, n int, within time.Duration) bool {
	e.t.Helper()
	a.recv, b.recv = nil, nil
	for i := 0; i < n; i++ {
		a.a.Send([]byte(fmt.Sprintf("a->b %d", i)))
		b.a.Send([]byte(fmt.Sprintf("b->a %d", i)))
	}
	return e.run([]*peer{a, b}, within, func() bool { return len(a.recv) >= n && len(b.recv) >= n })
}

// Symmetric NAT on both sides: only the relay connects them.
func TestRelaySymmetricBoth(t *testing.T) {
	for _, url := range []string{"turn:turn.test:3478", "turn:turn.test:3478?transport=tcp", "turns:turn.test:5349"} {
		t.Run(url, func(t *testing.T) {
			e := newEnv(t, 41)
			stunAddr := e.stunServer("203.0.113.1")
			srv := e.turnServer(nil)
			na := e.nat("nat-a", "198.51.100.10", "10.0.0.0/24", vnet.Symmetric)
			nb := e.nat("nat-b", "198.51.100.20", "10.1.0.0/24", vnet.Symmetric)
			ha := e.host(na, "a", "10.0.0.2", 2*time.Millisecond)
			hb := e.host(nb, "b", "10.1.0.2", 2*time.Millisecond)
			servers := append(turnURL(url), Server{URLs: []string{"stun:" + stunAddr.String()}})
			a := e.agent("a", ha, true, func(c *Config) { c.Servers = servers })
			b := e.agent("b", hb, false, func(c *Config) { c.Servers = servers })
			start := e.clk.Now()
			connect(a, b)
			if !e.run([]*peer{a, b}, 20*time.Second, func() bool { return nominatedSame(a, b) }) {
				t.Fatalf("not connected: a %v b %v; a cands %v b cands %v; warnings %v %v", a.state(), b.state(),
					candTypes(a.cands), candTypes(b.cands), a.warns, b.warns)
			}
			took := e.clk.Now().Sub(start)
			for _, p := range []*peer{a, b} {
				ct := candTypes(p.cands)
				if ct["udp/relay"] != 1 || ct["udp/srflx"] == 0 || ct["udp/host"] != 1 {
					t.Errorf("%s: candidate types %v", p.name, ct)
				}
			}
			// One relay is enough: the other side reaches it from its
			// NAT (peer-reflexive), as with libwebrtc.
			if !strings.Contains(selectedTypes(a), "relay") || !strings.Contains(selectedTypes(b), "relay") {
				t.Errorf("selected a %s b %s, want a relayed pair", selectedTypes(a), selectedTypes(b))
			}
			if !e.sendRecv(a, b, 5, 2*time.Second) {
				t.Fatalf("data: a got %d, b got %d", len(a.recv), len(b.recv))
			}
			// Relay candidates point at the server, raddr hides nothing
			// more than Chromium does (0.0.0.0 with the default policy).
			for _, c := range a.cands {
				if c.Type == Relay && c.Addr.Addr() != addr(turnIP) {
					t.Errorf("relay candidate address %v", c.Addr)
				}
			}
			st := srv.Stats()
			t.Logf("connected after %v; selected a %s, b %s; server %+v", took, selectedTypes(a), selectedTypes(b), st)
			a.a.Close()
			b.a.Close()
			e.run([]*peer{a, b}, time.Second, func() bool { return len(srv.Allocations()) == 0 })
			if n := len(srv.Allocations()); n != 0 {
				t.Errorf("%d allocations left after Close", n)
			}
		})
	}
}

// A firewall that blocks all UDP: TURN over TCP or TLS still connects (the
// remote side is a public host using UDP towards the relay).
func TestRelayUDPBlocked(t *testing.T) {
	for _, url := range []string{"turn:turn.test:3478?transport=tcp", "turns:turn.test:5349"} {
		t.Run(url, func(t *testing.T) {
			e := newEnv(t, 42)
			e.turnServer(nil)
			fw := e.nat("fw", "198.51.100.30", "10.3.0.0/24", vnet.PortRestricted)
			fw.SetBlockUDP(true)
			ha := e.host(fw, "a", "10.3.0.2", 2*time.Millisecond)
			hb := e.host(nil, "b", "198.51.100.40", 5*time.Millisecond)
			a := e.agent("a", ha, true, func(c *Config) { c.Servers = turnURL(url) })
			b := e.agent("b", hb, false, nil)
			connect(a, b)
			if !e.run([]*peer{a, b}, 30*time.Second, func() bool { return nominatedSame(a, b) }) {
				t.Fatalf("not connected: a %v b %v; a cands %v; warnings %v", a.state(), b.state(), candTypes(a.cands), a.warns)
			}
			if !strings.Contains(selectedTypes(a), "relay") {
				t.Errorf("selected %s", selectedTypes(a))
			}
			if !e.sendRecv(a, b, 5, 2*time.Second) {
				t.Fatalf("data: a got %d, b got %d", len(a.recv), len(b.recv))
			}
		})
	}
}

// ProxiedOnly (a proxy is configured, D4): no UDP socket at all; TURN over
// TCP is the only way out and it works.
func TestRelayProxiedOnly(t *testing.T) {
	e := newEnv(t, 43)
	e.turnServer(nil)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.40", 5*time.Millisecond)
	cn := &countingNet{Net: ha}
	a := e.agent("a", ha, true, func(c *Config) {
		c.Net = cn
		c.Policy = rtc.Policy{IPHandling: rtc.ProxiedOnly}
		c.Servers = append(turnURL("turn:turn.test:3478?transport=tcp"), turnURL("turn:turn.test:3478")...)
	})
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 30*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatalf("not connected: a %v b %v; a cands %v; warnings %v", a.state(), b.state(), candTypes(a.cands), a.warns)
	}
	cn.mu.Lock()
	udp := cn.udp
	cn.mu.Unlock()
	if len(udp) != 0 {
		t.Fatalf("UDP sockets opened in ProxiedOnly: %v", udp)
	}
	// MR-1: every TURN TCP/TLS dial asks the Net for the proxy or nothing.
	cn.mu.Lock()
	req := append([]bool(nil), cn.required...)
	cn.mu.Unlock()
	if len(req) == 0 {
		t.Fatal("no TCP/TLS dial in ProxiedOnly")
	}
	for i, r := range req {
		if !r {
			t.Fatalf("dial %d not marked rtc.WithProxyRequired", i)
		}
	}
	for _, c := range a.cands {
		if c.Type != Relay {
			t.Errorf("non-relay candidate %v", c)
		}
	}
	if !e.sendRecv(a, b, 3, 2*time.Second) {
		t.Fatalf("data: a got %d, b got %d", len(a.recv), len(b.recv))
	}
}

// iceTransportPolicy "relay": only relay candidates, raddr hidden.
func TestRelayOnly(t *testing.T) {
	e := newEnv(t, 44)
	e.turnServer(nil)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.40", 5*time.Millisecond)
	a := e.agent("a", ha, true, func(c *Config) {
		c.Policy = rtc.Policy{RelayOnly: true}
		c.Servers = turnURL("turn:turn.test:3478")
	})
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 20*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatalf("not connected: a %v b %v; a cands %v", a.state(), b.state(), candTypes(a.cands))
	}
	for _, c := range a.cands {
		if c.Type != Relay || strings.Contains(c.String(), "198.51.100.10") {
			t.Errorf("candidate %s", c.String())
		}
	}
	for _, ps := range a.a.Stats().Pairs {
		if ps.Local.Type != Relay {
			t.Errorf("pair with local %s", ps.Local.String())
		}
	}
}

// A long relayed call: stale nonces (1 min), allocation refreshes (short
// lifetime), permission and channel refreshes over 12 minutes; the
// connection and the data keep flowing and the server never sees an
// expired permission.
func TestRelayLongCall(t *testing.T) {
	e := newEnv(t, 45)
	srv := e.turnServer(func(c *turnd.Config) {
		c.NonceLifetime = time.Minute
		c.DefaultLifetime = 3 * time.Minute
		c.PasswordAlgorithms = true
	})
	na := e.nat("nat-a", "198.51.100.10", "10.0.0.0/24", vnet.Symmetric)
	nb := e.nat("nat-b", "198.51.100.20", "10.1.0.0/24", vnet.Symmetric)
	ha := e.host(na, "a", "10.0.0.2", 2*time.Millisecond)
	hb := e.host(nb, "b", "10.1.0.2", 2*time.Millisecond)
	a := e.agent("a", ha, true, func(c *Config) { c.Servers = turnURL("turn:turn.test:3478") })
	b := e.agent("b", hb, false, func(c *Config) { c.Servers = turnURL("turn:turn.test:3478?transport=tcp") })
	connect(a, b)
	if !e.run([]*peer{a, b}, 20*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatalf("not connected: a %v b %v", a.state(), b.state())
	}
	var drops uint64
	for m := 0; m < 12; m++ {
		e.run([]*peer{a, b}, time.Minute, nil)
		if !a.connected() || !b.connected() {
			t.Fatalf("minute %d: a %v b %v; warnings %v %v", m, a.state(), b.state(), a.warns, b.warns)
		}
		if !e.sendRecv(a, b, 3, 2*time.Second) {
			t.Fatalf("minute %d: data a %d b %d", m, len(a.recv), len(b.recv))
		}
		// Drops before the permissions were installed are normal; none
		// later (permissions never lapse while in use).
		if d := srv.Stats().DropNoPermission; m == 0 {
			drops = d
		} else if d != drops {
			t.Fatalf("minute %d: %d packets dropped for lack of permission (was %d)", m, d, drops)
		}
	}
	st := srv.Stats()
	t.Logf("server after 12 min: %+v", st)
	for _, al := range srv.Allocations() {
		if len(al.Channels) == 0 {
			t.Errorf("allocation %v has no channel (data went by Send indication)", al.Relay)
		}
	}
}

// Broken servers: the relay fails with a warning, gathering still
// completes, and the host/srflx path still connects.
func TestRelayServerFailures(t *testing.T) {
	for _, mode := range []turnd.Misbehaviour{turnd.Always401, turnd.AlwaysStaleNonce, turnd.NeverRespond, turnd.BadIntegrity, turnd.WrongTransactionID} {
		t.Run(mode.String(), func(t *testing.T) {
			e := newEnv(t, 46)
			e.turnServer(func(c *turnd.Config) { c.Misbehave = mode })
			ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
			hb := e.host(nil, "b", "198.51.100.40", 5*time.Millisecond)
			a := e.agent("a", ha, true, func(c *Config) { c.Servers = turnURL("turn:turn.test:3478") })
			b := e.agent("b", hb, false, nil)
			connect(a, b)
			if !e.run([]*peer{a, b}, 60*time.Second, func() bool { return a.gdone && nominatedSame(a, b) }) {
				t.Fatalf("a %v gathered %v b %v; warnings %v", a.state(), a.gdone, b.state(), a.warns)
			}
			// The TURN transaction gives up after 39.5 s at most.
			e.run([]*peer{a, b}, 45*time.Second, func() bool { return len(a.warns) > 0 })
			if candTypes(a.cands)["udp/relay"] != 0 {
				t.Fatalf("relay candidate from a broken server")
			}
			if len(a.warns) == 0 {
				t.Errorf("no warning")
			}
			t.Logf("warnings: %v", a.warns)
		})
	}
}

// Wrong credentials: one warning, no relay, no retry storm.
func TestRelayWrongCredentials(t *testing.T) {
	e := newEnv(t, 47)
	srv := e.turnServer(nil)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	a := e.agent("a", ha, true, func(c *Config) {
		c.Servers = []Server{{URLs: []string{"turn:turn.test:3478"}, Username: "user", Credential: "wrong"}}
	})
	gatherOnly(e, a)
	if candTypes(a.cands)["udp/relay"] != 0 || len(a.warns) == 0 {
		t.Fatalf("cands %v warnings %v", candTypes(a.cands), a.warns)
	}
	e.run([]*peer{a}, time.Minute, nil)
	if st := srv.Stats(); st.Requests > 4 {
		t.Fatalf("%d requests to the server", st.Requests)
	}
}
