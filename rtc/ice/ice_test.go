package ice

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

func TestHostToHost(t *testing.T) {
	e := newEnv(t, 1)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, bothConnected(a, b)) {
		t.Fatalf("not connected: a %v b %v", a.state(), b.state())
	}
	if got := selectedTypes(a); got != "host/host" {
		t.Fatalf("a selected %s", got)
	}
	e.exchangeData(a, b)
	// Completed on the controlling side once checks and gathering end.
	e.run([]*peer{a, b}, 3*time.Second, func() bool { return a.state() == StateCompleted })
	if a.state() != StateCompleted {
		t.Errorf("controlling state %v", a.state())
	}
	t.Logf("a states %v, b states %v", a.states, b.states)
}

func TestNATMatrix(t *testing.T) {
	types := []vnet.NATType{vnet.NoNAT, vnet.FullCone, vnet.AddressRestricted, vnet.PortRestricted, vnet.Symmetric}
	for _, ta := range types {
		for _, tb := range types {
			ta, tb := ta, tb
			t.Run(ta.String()+"_"+tb.String(), func(t *testing.T) {
				e := newEnv(t, 7)
				stunAddr := e.stunServer("203.0.113.1")
				mk := func(name string, typ vnet.NATType, pub, lan, hostAddr string) *vnet.Host {
					if typ == vnet.NoNAT {
						return e.host(nil, name, pub, 5*time.Millisecond)
					}
					n := e.nat("nat-"+name, pub, lan, typ)
					return e.host(n, name, hostAddr, 2*time.Millisecond)
				}
				ha := mk("a", ta, "198.51.100.10", "10.0.0.0/24", "10.0.0.2")
				hb := mk("b", tb, "198.51.100.20", "10.1.0.0/24", "10.1.0.2")
				srv := []Server{{URLs: []string{"stun:" + stunAddr.String()}}}
				a := e.agent("a", ha, true, func(c *Config) { c.Servers = srv })
				b := e.agent("b", hb, false, func(c *Config) { c.Servers = srv })
				start := e.clk.Now()
				connect(a, b)
				ok := e.run([]*peer{a, b}, 20*time.Second, bothConnected(a, b))
				// Without TURN, symmetric NAT against port-restricted or
				// symmetric cannot connect.
				expectFail := (ta == vnet.Symmetric && (tb == vnet.Symmetric || tb == vnet.PortRestricted)) ||
					(tb == vnet.Symmetric && ta == vnet.PortRestricted)
				if expectFail {
					if ok {
						t.Fatalf("connected through %v/%v without a relay", ta, tb)
					}
					e.run([]*peer{a, b}, 30*time.Second, func() bool { return a.state() == StateFailed && b.state() == StateFailed })
					if a.state() != StateFailed || b.state() != StateFailed {
						t.Fatalf("expected failure, got a %v b %v", a.state(), b.state())
					}
					return
				}
				if !ok {
					t.Fatalf("not connected: a %v b %v; a cands %v b cands %v", a.state(), b.state(), candTypes(a.cands), candTypes(b.cands))
				}
				connectedAt := e.clk.Now()
				e.exchangeData(a, b)
				// Nomination converges on one pair on both sides.
				if !e.run([]*peer{a, b}, 5*time.Second, func() bool { return nominatedSame(a, b) }) {
					t.Fatalf("no common nominated pair: a %s b %s", selectedTypes(a), selectedTypes(b))
				}
				for _, p := range []*peer{a, b} {
					for _, s := range p.states {
						if s == StateDisconnected || s == StateFailed {
							t.Errorf("%s: states %v", p.name, p.states)
						}
					}
				}
				t.Logf("connected after %v; selected a %s, b %s", connectedAt.Sub(start), selectedTypes(a), selectedTypes(b))
			})
		}
	}
}

func TestIPv6AndDualStack(t *testing.T) {
	e := newEnv(t, 2)
	ha := e.host(nil, "a", "2001:db8::10", 5*time.Millisecond)
	hb := e.host(nil, "b", "2001:db8::20", 5*time.Millisecond)
	// b is dual-stack: also an IPv4 address on a second interface.
	if _, err := hb.AddInterface("eth1", addr("198.51.100.20"), 0, vnet.LinkConfig{Delay: 5 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatalf("not connected: a %v b %v", a.state(), b.state())
	}
	if !a.a.selected.remote.addr.Addr().Is6() {
		t.Fatalf("selected %v", a.a.selected.remote.addr)
	}
	// No IPv4/IPv6 cross pairs.
	for _, p := range b.a.cur.pairs {
		if p.local.base.Addr().Is4() != p.remote.addr.Addr().Is4() {
			t.Fatalf("cross-family pair %v -> %v", p.local.base, p.remote.addr)
		}
	}
	e.exchangeData(a, b)
}

// TestRemoteCandidatesBeforeGather: an answerer whose offer carried the
// candidates (Jitsi's JVB, mediasoup) adds them before it gathers; its
// host bases must still pair with them. The offerer never learns the
// answerer's candidates here, so only the answerer's checks can connect.
func TestRemoteCandidatesBeforeGather(t *testing.T) {
	e := newEnv(t, 1)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	a.noTrick, b.noTrick = true, true
	a.other, b.other = b, a
	a.a.SetRemote(b.ufrag, b.pwd, false)
	a.a.Gather()
	if !e.run([]*peer{a}, 2*time.Second, func() bool { return a.gdone }) {
		t.Fatal("offerer gathering did not complete")
	}
	b.a.SetRemote(a.ufrag, a.pwd, false)
	for _, c := range a.cands {
		c2, err := ParseCandidate(c.String())
		if err != nil {
			t.Fatal(err)
		}
		if err := b.a.AddRemoteCandidate(c2); err != nil {
			t.Fatal(err)
		}
	}
	if b.state() != StateNew {
		t.Fatalf("state %v before gathering", b.state())
	}
	b.a.Gather()
	if !e.run([]*peer{a, b}, 5*time.Second, bothConnected(a, b)) {
		t.Fatalf("not connected: a %v b %v", a.state(), b.state())
	}
}
