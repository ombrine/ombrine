package ice

import (
	"fmt"
	"net/netip"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/stun"
)

var (
	ap   = netip.MustParseAddrPort
	addr = netip.MustParseAddr
	pfx  = netip.MustParsePrefix
)

// env is a virtual network with a clock and helpers.
type env struct {
	t       *testing.T
	clk     *vnet.Clock
	w       *vnet.World
	streams bool // goroutine-driven servers (TCP/TLS) are part of the test
}

func newEnv(t *testing.T, seed uint64) *env {
	clk := vnet.NewClock(time.Unix(1_700_000_000, 0))
	return &env{t: t, clk: clk, w: vnet.NewWorld(clk, seed)}
}

func (e *env) host(r *vnet.Router, name, a string, delay time.Duration) *vnet.Host {
	e.t.Helper()
	if r == nil {
		r = e.w.Internet()
	}
	h := r.NewHost(name)
	if _, err := h.AddInterface("eth0", addr(a), rtc.NetEthernet, vnet.LinkConfig{Delay: delay}); err != nil {
		e.t.Fatal(err)
	}
	return h
}

func (e *env) nat(name, public, lan string, typ vnet.NATType) *vnet.Router {
	e.t.Helper()
	n, err := e.w.NewNAT(vnet.NATConfig{Name: name, PublicIP: addr(public), LAN: pfx(lan), Type: typ, Uplink: vnet.LinkConfig{Delay: 5 * time.Millisecond}})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// stunServer answers Binding requests on a public host (deterministic: it
// runs on the clock goroutine through SetNotify).
func (e *env) stunServer(a string) netip.AddrPort {
	e.t.Helper()
	h := e.host(nil, "stun-"+a, a, 2*time.Millisecond)
	c, err := h.ListenUDPConn(netip.AddrPortFrom(addr(a), 3478))
	if err != nil {
		e.t.Fatal(err)
	}
	buf := make([]byte, 1500)
	c.SetNotify(func() {
		for {
			n, from, ok := c.TryReadFrom(buf)
			if !ok {
				return
			}
			m, err := stun.Parse(buf[:n])
			if err != nil || m.Type != stun.BindingRequest {
				continue
			}
			r := &stun.Message{Type: stun.BindingSuccess, TransactionID: m.TransactionID}
			r.AddXORAddr(stun.AttrXORMappedAddress, from)
			c.WriteTo(r.Marshal(nil, nil, true), from)
		}
	})
	return c.LocalAddr()
}

// peer is one agent under test plus what it emitted.
type peer struct {
	name    string
	a       *Agent
	ufrag   string
	pwd     string
	cands   []Candidate
	states  []ConnectionState
	sel     []Event
	warns   []string
	gdone   bool
	woken   atomic.Int32
	other   *peer
	noTrick bool // do not forward candidates
	recv    [][]byte
	// signalling delay for candidates (0: immediate)
}

var credN atomic.Int32

func (e *env) agent(name string, h *vnet.Host, controlling bool, mod func(*Config)) *peer {
	e.t.Helper()
	n := credN.Add(1)
	p := &peer{name: name, ufrag: fmt.Sprintf("uf%02d", n), pwd: fmt.Sprintf("passwordforagent%04dabcdef", n)}
	cfg := Config{
		Controlling: controlling, Ufrag: p.ufrag, Pwd: p.pwd, Net: h, Clock: e.clk,
		Policy: rtc.Policy{IPHandling: rtc.AllInterfaces},
		Wake:   func() { p.woken.Add(1) },
	}
	if mod != nil {
		mod(&cfg)
	}
	a, err := NewAgent(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	p.a = a
	return p
}

// connect wires two peers: credentials both ways, trickled candidates
// (serialised and re-parsed, as through SDP).
func connect(a, b *peer) {
	a.other, b.other = b, a
	a.a.SetRemote(b.ufrag, b.pwd, false)
	b.a.SetRemote(a.ufrag, a.pwd, false)
	a.a.Gather()
	b.a.Gather()
}

func (p *peer) handleEvents(t *testing.T) {
	for _, ev := range p.a.Events() {
		switch ev.Kind {
		case EventLocalCandidate:
			if ev.Candidate == nil {
				continue
			}
			p.cands = append(p.cands, *ev.Candidate)
			if p.other != nil && !p.noTrick {
				s := ev.Candidate.String()
				c, err := ParseCandidate(s)
				if err != nil {
					t.Fatalf("%s: own candidate %q does not parse: %v", p.name, s, err)
				}
				if err := p.other.a.AddRemoteCandidate(c); err != nil {
					t.Logf("%s: AddRemoteCandidate(%s): %v", p.other.name, s, err)
				}
			}
		case EventGatheringState:
			if ev.Gathering == GatheringComplete {
				p.gdone = true
			}
		case EventConnectionState:
			p.states = append(p.states, ev.Connection)
		case EventSelectedPair:
			p.sel = append(p.sel, ev)
		case EventWarning:
			p.warns = append(p.warns, ev.Message)
		}
	}
	for {
		b, ok := p.a.Receive()
		if !ok {
			break
		}
		p.recv = append(p.recv, append([]byte(nil), b.Bytes()...))
		b.Release()
	}
}

func (p *peer) state() ConnectionState { return p.a.State() }

func (p *peer) connected() bool {
	s := p.a.State()
	return s == StateConnected || s == StateCompleted
}

// run drives agents and the clock until done or max virtual time. It
// steps clock events one at a time and yields between steps so goroutines
// blocked on vnet I/O (TCP, TLS) can react.
func (e *env) run(peers []*peer, max time.Duration, done func() bool) bool {
	e.t.Helper()
	end := e.clk.Now().Add(max)
	spins := 0
	for {
		now := e.clk.Now()
		var next time.Time
		for _, p := range peers {
			n := p.a.Poll(now)
			p.handleEvents(e.t)
			if !n.IsZero() && (next.IsZero() || n.Before(next)) {
				next = n
			}
		}
		if done != nil && done() {
			return true
		}
		if !now.Before(end) {
			return false
		}
		if !next.IsZero() && !next.After(now) {
			spins++
			if spins > 10000 {
				e.t.Fatalf("livelock at %v", now)
			}
			continue
		}
		spins = 0
		for i := 0; i < 3; i++ {
			runtime.Gosched()
		}
		if woke(peers) {
			continue
		}
		// Goroutines (resolvers, dialers, TCP/TLS readers, test servers)
		// react to the previous step asynchronously: wait for them before
		// moving virtual time on.
		if e.settle(peers) {
			continue
		}
		ev, ok := e.clk.Next()
		switch {
		case ok && (next.IsZero() || !ev.After(next)) && ev.Before(end):
			e.clk.Step()
		case !next.IsZero() && next.Before(end):
			e.clk.AdvanceTo(next)
		default:
			// Nothing scheduled before the end: give goroutines a
			// moment, then jump to the end.
			if !e.settleFor(peers, 10) {
				if ev2, ok := e.clk.Next(); !ok || !ev2.Before(end) {
					e.clk.AdvanceTo(end)
				}
			}
		}
	}
}

// settle yields until an agent is woken or the goroutines had a fair
// chance to run. It reports whether an agent was woken. With resolutions or
// dials outstanding it waits (bounded by wall time) for their results.
func (e *env) settle(peers []*peer) bool { return e.settleFor(peers, 1) }

func (e *env) settleFor(peers []*peer, factor time.Duration) bool {
	busy, streams := false, e.streams
	for _, p := range peers {
		// vnet name resolution completes without virtual time; dials and
		// mDNS lookups need the clock to move.
		busy = busy || len(p.a.resolving) > 0
		streams = streams || len(p.a.streams) > 0 || len(p.a.dials) > 0
	}
	limit := 20 * time.Microsecond * factor
	if streams {
		limit = 2 * time.Millisecond * factor
	}
	if busy {
		limit = 2 * time.Second
	}
	start := time.Now()
	for i := 0; ; i++ {
		runtime.Gosched()
		if woke(peers) {
			return true
		}
		if i > 64 && time.Since(start) > limit {
			return false
		}
	}
}

func woke(peers []*peer) bool {
	w := false
	for _, p := range peers {
		if p.woken.Swap(0) != 0 {
			w = true
		}
	}
	return w
}

func bothConnected(a, b *peer) func() bool {
	return func() bool { return a.connected() && b.connected() }
}

func candTypes(cs []Candidate) map[string]int {
	m := map[string]int{}
	for _, c := range cs {
		m[c.Protocol+"/"+c.Type.String()]++
	}
	return m
}

// selectedTypes returns the local and remote candidate types of the
// selected pair as "local/remote".
func selectedTypes(p *peer) string {
	st := p.a.Stats()
	if st.Selected < 0 {
		return "none"
	}
	ps := st.Pairs[st.Selected]
	return ps.Local.Type.String() + "/" + ps.Remote.Type.String()
}

// exchangeData sends a few datagrams both ways and checks they arrive.
func (e *env) exchangeData(a, b *peer) {
	e.t.Helper()
	for i := 0; i < 5; i++ {
		if err := a.a.Send([]byte(fmt.Sprintf("a->b %d", i))); err != nil {
			e.t.Fatalf("send a: %v", err)
		}
		if err := b.a.Send([]byte(fmt.Sprintf("b->a %d", i))); err != nil {
			e.t.Fatalf("send b: %v", err)
		}
	}
	ok := e.run([]*peer{a, b}, 2*time.Second, func() bool { return len(a.recv) >= 5 && len(b.recv) >= 5 })
	if !ok {
		e.t.Fatalf("data: a got %d, b got %d", len(a.recv), len(b.recv))
	}
}

// nominatedSame reports whether both agents selected (nominated) a pair
// and that pair is the one carrying data.
func nominatedSame(a, b *peer) bool {
	sa, sb := a.a.selected, b.a.selected
	return sa != nil && sb != nil && sa.nominated && sb.nominated && a.a.sendPair() == sa && b.a.sendPair() == sb
}
