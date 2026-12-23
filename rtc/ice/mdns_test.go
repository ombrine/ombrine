package ice

import (
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/mdns"
)

// mbus is a fake multicast link shared by the mDNS responders of the hosts
// on one LAN (vnet has no multicast).
type mbus struct {
	mu    sync.Mutex
	conns []*mconn
}

type mnet struct {
	*vnet.Host
	bus  *mbus
	self netip.Addr
}

type mpkt struct {
	b    []byte
	from netip.AddrPort
	dst  netip.Addr
}

type mconn struct {
	bus    *mbus
	self   netip.AddrPort
	group  netip.AddrPort
	ch     chan mpkt
	done   chan struct{}
	closed sync.Once
}

func (n *mnet) ListenMulticast(group netip.AddrPort, ifaces []string) (mdns.MulticastConn, error) {
	if !group.Addr().Is4() {
		return nil, errors.New("fake bus: IPv4 only")
	}
	c := &mconn{bus: n.bus, self: netip.AddrPortFrom(n.self, 5353), group: group, ch: make(chan mpkt, 64), done: make(chan struct{})}
	n.bus.mu.Lock()
	n.bus.conns = append(n.bus.conns, c)
	n.bus.mu.Unlock()
	return c, nil
}

func (c *mconn) ReadFrom(p []byte) (int, mdns.RecvInfo, error) {
	select {
	case m := <-c.ch:
		return copy(p, m.b), mdns.RecvInfo{From: m.from, HopLimit: 255, Dst: m.dst, IfIndex: 1}, nil
	case <-c.done:
		return 0, mdns.RecvInfo{}, rtc.ErrClosed
	}
}

func (c *mconn) WriteTo(p []byte, to netip.AddrPort, ifIndex int) error {
	c.bus.mu.Lock()
	defer c.bus.mu.Unlock()
	for _, o := range c.bus.conns {
		if o == c || (to != c.group && to.Addr() != o.self.Addr()) {
			continue
		}
		select {
		case <-o.done:
		case o.ch <- mpkt{b: append([]byte(nil), p...), from: c.self, dst: to.Addr()}:
		default:
		}
	}
	return nil
}

func (c *mconn) Close() error {
	c.closed.Do(func() {
		close(c.done)
		c.bus.mu.Lock()
		for i, o := range c.bus.conns {
			if o == c {
				c.bus.conns = append(c.bus.conns[:i], c.bus.conns[i+1:]...)
				break
			}
		}
		c.bus.mu.Unlock()
	})
	return nil
}

func (e *env) mdnsConn(h *vnet.Host, bus *mbus, self string) *mdns.Conn {
	e.t.Helper()
	c, err := mdns.OpenConfig(mdns.Config{Net: &mnet{Host: h, bus: bus, self: addr(self)}, Clock: e.clk, Scheduler: e.clk.Scheduler()})
	if err != nil {
		e.t.Fatal(err)
	}
	e.streams = true // responder goroutines: settle longer between steps
	return c
}

func TestMDNSHostCandidates(t *testing.T) {
	e := newEnv(t, 31)
	lan := e.nat("nat", "198.51.100.40", "10.0.0.0/24", vnet.PortRestricted)
	ha := e.host(lan, "a", "10.0.0.2", time.Millisecond)
	hb := e.host(lan, "b", "10.0.0.3", time.Millisecond)
	bus := &mbus{}
	ma, mb := e.mdnsConn(ha, bus, "10.0.0.2"), e.mdnsConn(hb, bus, "10.0.0.3")
	defer ma.Close()
	defer mb.Close()
	pol := rtc.Policy{IPHandling: rtc.DefaultRouteAndPrivate, MDNSHost: true}
	budget := rtc.NewBudget(nil, rtc.PeerConnectionCaps(rtc.Limits{}))
	a := e.agent("a", ha, true, func(c *Config) { c.Policy = pol; c.MDNS = ma; c.Budget = budget })
	b := e.agent("b", hb, false, func(c *Config) { c.Policy = pol; c.MDNS = mb })
	connect(a, b)
	if !e.run([]*peer{a, b}, 10*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatalf("not connected: a %v b %v (a cands %v)", a.state(), b.state(), a.cands)
	}
	for _, p := range []*peer{a, b} {
		if len(p.cands) == 0 {
			t.Fatalf("%s: no candidates", p.name)
		}
		for _, c := range p.cands {
			s := c.String()
			if strings.Contains(s, "10.0.0.") || c.Type == Host && !IsMDNSName(c.Host) {
				t.Errorf("%s: candidate leaks the address: %s", p.name, s)
			}
		}
		// Stats show the name, never the address, for our side.
		for _, ps := range p.a.Stats().Pairs {
			if ps.Local.Type == Host && strings.Contains(ps.Local.String(), "10.0.0.") {
				t.Errorf("%s: stats leak %s", p.name, ps.Local.String())
			}
		}
	}
	if got := budget.Used(rtc.ResMDNSNames); got != 2 { // udp and tcp host candidates
		t.Fatalf("mDNS names charged: %d", got)
	}
	e.exchangeData(a, b)
	a.a.Close()
	if got := budget.Used(rtc.ResMDNSNames); got != 0 {
		t.Fatalf("mDNS names after close: %d", got)
	}
}

func TestMDNSRemoteRefusals(t *testing.T) {
	e := newEnv(t, 32)
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	p := e.agent("p", h, true, nil)
	p.a.SetRemote("rmte", "remotepasswordremotepassword", false)
	c, err := ParseCandidate("candidate:1 1 udp 1 2f2d4a3e-7e33-4b0c-8d4f-3c0a8b3a1f42.local 5000 typ host")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.a.AddRemoteCandidate(c); !errors.Is(err, rtc.ErrUnsupported) {
		t.Fatalf("mDNS candidate without a resolver: %v", err)
	}
	c.Host = "printer.local"
	if err := p.a.AddRemoteCandidate(c); !errors.Is(err, rtc.ErrPolicy) {
		t.Fatalf("non-UUID name: %v", err)
	}
}

// A per-PC name cap of 1: only the first host candidate is published.
func TestMDNSNameBudget(t *testing.T) {
	e := newEnv(t, 33)
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	bus := &mbus{}
	m := e.mdnsConn(h, bus, "198.51.100.10")
	defer m.Close()
	budget := rtc.NewBudget(nil, rtc.PeerConnectionCaps(rtc.Limits{MaxMDNSNamesPerPC: 1}))
	p := e.agent("p", h, true, func(c *Config) {
		c.Policy = rtc.Policy{IPHandling: rtc.AllInterfaces, MDNSHost: true}
		c.MDNS = m
		c.Budget = budget
	})
	gatherOnly(e, p)
	if len(p.cands) != 1 || !IsMDNSName(p.cands[0].Host) {
		t.Fatalf("candidates %v", p.cands)
	}
}
