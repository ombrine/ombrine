package vnet

import (
	"fmt"
	"net/netip"
	"testing"
	"time"
)

// natRig: client C behind a NAT, servers S1 (two ports) and S2 on the
// internet.
type natRig struct {
	w        *World
	nat      *Router
	c, d     *Host
	s1a, s1b *UDPConn // S1 ports 3478 and 3479
	s2       *UDPConn // S2 port 3478
}

func newNATRig(t *testing.T, typ NATType, hairpin bool) *natRig {
	w := New(1)
	nat := mustNAT(t, w.Internet(), NATConfig{Name: "nat", PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.0.0/24"), Type: typ, Hairpin: hairpin, Uplink: LinkConfig{Delay: 5 * time.Millisecond}})
	r := &natRig{w: w, nat: nat}
	r.c = mustHost(t, nat, "c", "10.0.0.2", time.Millisecond)
	r.d = mustHost(t, nat, "d", "10.0.0.3", time.Millisecond)
	s1 := mustHost(t, w.Internet(), "s1", "203.0.113.10", time.Millisecond)
	s2 := mustHost(t, w.Internet(), "s2", "203.0.113.20", time.Millisecond)
	r.s1a = mustUDP(t, s1, "203.0.113.10:3478")
	r.s1b = mustUDP(t, s1, "203.0.113.10:3479")
	r.s2 = mustUDP(t, s2, "203.0.113.20:3478")
	return r
}

// mapped sends from c to s's socket and returns the source s sees.
func (r *natRig) mapped(t *testing.T, c *UDPConn, s *UDPConn) netip.AddrPort {
	t.Helper()
	send(t, c, s.LocalAddr(), "probe")
	r.w.Clock.Advance(50 * time.Millisecond)
	got := drain(s)
	if len(got) != 1 {
		t.Fatalf("server got %v", got)
	}
	return got[0].from
}

func TestNATMatrix(t *testing.T) {
	type pass struct{ samePort, otherPort, otherIP bool }
	cases := []struct {
		typ  NATType
		eim  bool // same mapping toward different destinations
		want pass
	}{
		{FullCone, true, pass{true, true, true}},
		{AddressRestricted, true, pass{true, true, false}},
		{PortRestricted, true, pass{true, false, false}},
		{Symmetric, false, pass{true, false, false}},
	}
	for _, tc := range cases {
		t.Run(tc.typ.String(), func(t *testing.T) {
			r := newNATRig(t, tc.typ, false)
			c := mustUDP(t, r.c, "10.0.0.2:5000")
			m1 := r.mapped(t, c, r.s1a)
			m2 := r.mapped(t, c, r.s2)
			m3 := r.mapped(t, c, r.s1b)
			if m1.Addr() != addr("198.51.100.1") {
				t.Fatalf("mapped address %v", m1)
			}
			if (m1 == m2 && m1 == m3) != tc.eim {
				t.Fatalf("mappings %v %v %v, endpoint-independent want %v", m1, m2, m3, tc.eim)
			}
			// Inbound filtering on a fresh mapping that only talked to S1:3478.
			c2 := mustUDP(t, r.c, "10.0.0.2:5001")
			m := r.mapped(t, c2, r.s1a)
			try := func(s *UDPConn) bool {
				send(t, s, m, "in")
				r.w.Clock.Advance(50 * time.Millisecond)
				return len(drain(c2)) == 1
			}
			got := pass{try(r.s1a), try(r.s1b), try(r.s2)}
			if got != tc.want {
				t.Fatalf("inbound %+v, want %+v", got, tc.want)
			}
			st := r.nat.Stats()
			wantFiltered := 0
			for _, ok := range []bool{got.samePort, got.otherPort, got.otherIP} {
				if !ok {
					wantFiltered++
				}
			}
			if st.Filtered != uint64(wantFiltered) {
				t.Fatalf("filtered %d want %d (%+v)", st.Filtered, wantFiltered, st)
			}
			// Expiry after 30 s idle; outbound traffic refreshes.
			r.w.Clock.Advance(20 * time.Second)
			send(t, c2, r.s1a.LocalAddr(), "keepalive")
			r.w.Clock.Advance(20 * time.Second)
			drain(r.s1a)
			if !try(r.s1a) {
				t.Fatal("refreshed mapping expired")
			}
			r.w.Clock.Advance(31 * time.Second)
			if try(r.s1a) {
				t.Fatal("idle mapping still open after the timeout")
			}
			if r.nat.Stats().MappingsExpired == 0 {
				t.Fatal("no expiry counted")
			}
		})
	}
}

func TestNATHairpin(t *testing.T) {
	for _, hp := range []bool{true, false} {
		t.Run(fmt.Sprint("hairpin=", hp), func(t *testing.T) {
			r := newNATRig(t, FullCone, hp)
			c := mustUDP(t, r.c, "10.0.0.2:5000")
			d := mustUDP(t, r.d, "10.0.0.3:6000")
			mc := r.mapped(t, c, r.s1a)
			md := r.mapped(t, d, r.s1a)
			send(t, c, md, "hi")
			r.w.Clock.Advance(50 * time.Millisecond)
			got := drain(d)
			if hp {
				if len(got) != 1 || got[0].from != mc {
					t.Fatalf("hairpinned %v, want from %v", got, mc)
				}
				if r.nat.Stats().Hairpinned != 1 {
					t.Fatal("hairpin not counted")
				}
			} else if len(got) != 0 {
				t.Fatalf("delivered without hairpinning: %v", got)
			}
			// LAN-direct traffic works either way.
			send(t, c, d.LocalAddr(), "lan")
			r.w.Clock.Advance(50 * time.Millisecond)
			if got := drain(d); len(got) != 1 || got[0].from != c.LocalAddr() {
				t.Fatalf("LAN delivery %v", got)
			}
		})
	}
}

// TestNATTraversal: A and B behind NATs learn their mapped addresses from
// a STUN-like server, then send to each other simultaneously.
func TestNATTraversal(t *testing.T) {
	cases := []struct {
		a, b NATType
		ok   bool
	}{
		{FullCone, FullCone, true},
		{PortRestricted, PortRestricted, true},
		{AddressRestricted, PortRestricted, true},
		{Symmetric, Symmetric, false},
		{Symmetric, PortRestricted, false},
	}
	for _, tc := range cases {
		t.Run(tc.a.String()+"/"+tc.b.String(), func(t *testing.T) {
			w := New(3)
			n1 := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.1.0/24"), Type: tc.a, Uplink: LinkConfig{Delay: 10 * time.Millisecond}})
			n2 := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.2"), LAN: pfx("10.0.2.0/24"), Type: tc.b, Uplink: LinkConfig{Delay: 15 * time.Millisecond}})
			a := mustUDP(t, mustHost(t, n1, "a", "10.0.1.2", time.Millisecond), "10.0.1.2:4000")
			b := mustUDP(t, mustHost(t, n2, "b", "10.0.2.2", time.Millisecond), "10.0.2.2:4000")
			s := mustUDP(t, mustHost(t, w.Internet(), "stun", "203.0.113.10", time.Millisecond), "203.0.113.10:3478")
			// STUN server: reply with the observed source.
			s.SetNotify(func() {
				for _, m := range drain(s) {
					s.WriteTo([]byte(m.from.String()), m.from)
				}
			})
			send(t, a, s.LocalAddr(), "binding")
			send(t, b, s.LocalAddr(), "binding")
			w.Clock.Advance(200 * time.Millisecond)
			ra, rb := drain(a), drain(b)
			if len(ra) != 1 || len(rb) != 1 {
				t.Fatalf("stun replies %v %v", ra, rb)
			}
			ma, mb := ap(ra[0].data), ap(rb[0].data)
			for round := 0; round < 3; round++ {
				send(t, a, mb, "from-a")
				send(t, b, ma, "from-b")
				w.Clock.Advance(100 * time.Millisecond)
			}
			gotA, gotB := drain(a), drain(b)
			ok := len(gotA) > 0 && len(gotB) > 0
			if ok != tc.ok {
				t.Fatalf("connectivity %v, want %v (a got %v, b got %v)", ok, tc.ok, gotA, gotB)
			}
		})
	}
}

func TestFirewallBlocksUDPPassesTCP(t *testing.T) {
	w := New(5)
	fw := mustNAT(t, w.Internet(), NATConfig{Name: "fw", LAN: pfx("192.0.2.0/24"), Type: NoNAT, BlockUDP: true, Uplink: LinkConfig{Delay: 2 * time.Millisecond}})
	f := mustHost(t, fw, "f", "192.0.2.10", time.Millisecond)
	sh := mustHost(t, w.Internet(), "s", "203.0.113.10", time.Millisecond)
	fu := mustUDP(t, f, "")
	su := mustUDP(t, sh, "203.0.113.10:3478")
	send(t, fu, su.LocalAddr(), "x")
	send(t, su, fu.LocalAddr(), "y")
	w.Clock.Advance(100 * time.Millisecond)
	if len(drain(su)) != 0 || len(drain(fu)) != 0 {
		t.Fatal("UDP crossed the firewall")
	}
	if st := fw.Stats(); st.BlockedUDP != 2 {
		t.Fatalf("stats %+v", st)
	}
	l, err := sh.ListenTCP(ap("203.0.113.10:443"))
	if err != nil {
		t.Fatal(err)
	}
	echoServer(l)
	got := tcpRoundTrip(t, w, f, l.AddrPort(), "over tcp")
	if got != "over tcp" {
		t.Fatalf("echo %q", got)
	}
	// Switching the firewall off at run time lets UDP through.
	fw.SetBlockUDP(false)
	send(t, fu, su.LocalAddr(), "x")
	w.Clock.Advance(100 * time.Millisecond)
	if len(drain(su)) != 1 {
		t.Fatal("UDP blocked after SetBlockUDP(false)")
	}
}

func TestNATTopologyErrors(t *testing.T) {
	w := New(1)
	if _, err := w.NewNAT(NATConfig{Type: FullCone, LAN: pfx("10.0.0.0/24")}); err == nil {
		t.Fatal("NAT without public IP accepted")
	}
	n := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.0.0/24"), Type: FullCone})
	if _, err := w.NewNAT(NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.1.0.0/24"), Type: FullCone}); err == nil {
		t.Fatal("duplicate public IP accepted")
	}
	h := n.NewHost("h")
	if _, err := h.AddInterface("eth0", addr("10.9.0.1"), 0, LinkConfig{}); err == nil {
		t.Fatal("address outside the LAN accepted")
	}
	if _, err := h.AddInterface("eth0", addr("10.0.0.5"), 0, LinkConfig{}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.NewHost("h2").AddInterface("eth0", addr("10.0.0.5"), 0, LinkConfig{}); err == nil {
		t.Fatal("duplicate address accepted")
	}
	// Nested (carrier-grade) NAT works.
	cg := mustNAT(t, n, NATConfig{PublicIP: addr("10.0.0.100"), LAN: pfx("100.64.0.0/24"), Type: PortRestricted})
	inner := mustUDP(t, mustHost(t, cg, "in", "100.64.0.2", 0), "")
	s := mustUDP(t, mustHost(t, w.Internet(), "s", "203.0.113.1", 0), "203.0.113.1:9")
	send(t, inner, s.LocalAddr(), "deep")
	w.Clock.Advance(time.Millisecond)
	got := drain(s)
	if len(got) != 1 || got[0].from.Addr() != addr("198.51.100.1") {
		t.Fatalf("nested NAT delivery %v", got)
	}
	send(t, s, got[0].from, "back")
	w.Clock.Advance(time.Millisecond)
	if len(drain(inner)) != 1 {
		t.Fatal("reply did not cross both NATs")
	}
}
