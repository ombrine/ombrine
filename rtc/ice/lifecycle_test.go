package ice

import (
	"encoding/binary"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/stun"
)

func (e *env) hostIf(r *vnet.Router, name, a string, delay time.Duration) (*vnet.Host, *vnet.Iface) {
	e.t.Helper()
	if r == nil {
		r = e.w.Internet()
	}
	h := r.NewHost(name)
	ifc, err := h.AddInterface("eth0", addr(a), rtc.NetEthernet, vnet.LinkConfig{Delay: delay})
	if err != nil {
		e.t.Fatal(err)
	}
	return h, ifc
}

func TestConsentFreshness(t *testing.T) {
	e := newEnv(t, 11)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb, ifb := e.hostIf(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, bothConnected(a, b)) {
		t.Fatal("not connected")
	}
	// Five minutes of a healthy idle connection (no media): consent
	// checks keep it up, without flapping to disconnected.
	e.run([]*peer{a, b}, 300*time.Second, nil)
	if !a.connected() || !b.connected() {
		t.Fatalf("idle connection dropped: a %v b %v", a.state(), b.state())
	}
	for _, p := range []*peer{a, b} {
		for _, s := range p.states {
			if s == StateDisconnected || s == StateFailed {
				t.Fatalf("%s flapped: %v", p.name, p.states)
			}
		}
	}
	st := a.a.Stats()
	if ps := st.Pairs[st.Selected]; ps.ConsentRequestsSent < 45 || ps.ConsentRequestsSent > 200 {
		t.Fatalf("%d consent requests in 300 s", ps.ConsentRequestsSent)
	}
	// Cut B off.
	ifb.SetUp(false)
	cut := e.clk.Now()
	e.run([]*peer{a}, 10*time.Second, func() bool { return a.state() == StateDisconnected })
	if a.state() != StateDisconnected {
		t.Fatalf("state %v after cut", a.state())
	}
	disc := e.clk.Now().Sub(cut)
	e.run([]*peer{a}, 40*time.Second, func() bool { return a.state() == StateFailed })
	failed := e.clk.Now().Sub(cut)
	if a.state() != StateFailed || failed > 31*time.Second || failed < 24*time.Second {
		t.Fatalf("state %v %v after cut", a.state(), failed)
	}
	if err := a.a.Send([]byte("x")); err == nil {
		t.Fatal("send after consent expiry")
	}
	t.Logf("disconnected after %v, failed after %v", disc, failed)
}

func TestRestartAfterAddressChange(t *testing.T) {
	e := newEnv(t, 12)
	ha, ifa := e.hostIf(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatal("not connected")
	}
	// A moves to another network: new interface, old one gone.
	ifw, err := ha.AddInterface("wlan0", addr("198.51.100.11"), rtc.NetWiFi, vnet.LinkConfig{Delay: 8 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ha.SetDefault(ifw)
	ifa.SetUp(false)
	e.run([]*peer{a, b}, 7*time.Second, func() bool { return a.state() == StateDisconnected })
	if a.state() != StateDisconnected {
		t.Fatalf("a %v after the move", a.state())
	}
	// The application restarts ICE (new credentials both ways).
	a.ufrag, a.pwd = "rst1", "restartpasswordnumberone1"
	b.ufrag, b.pwd = "rst2", "restartpasswordnumbertwo2"
	a.a.Restart(a.ufrag, a.pwd)
	b.a.SetRemote(a.ufrag, a.pwd, false)
	b.a.Restart(b.ufrag, b.pwd)
	a.a.SetRemote(b.ufrag, b.pwd, false)
	start := e.clk.Now()
	if !e.run([]*peer{a, b}, 10*time.Second, func() bool {
		return nominatedSame(a, b) && a.a.selected.gen == a.a.cur && b.a.selected.gen == b.a.cur && a.connected()
	}) {
		t.Fatalf("not reconnected: a %v b %v", a.state(), b.state())
	}
	if got := a.a.selected.local.base.Addr(); got != addr("198.51.100.11") {
		t.Fatalf("a uses %v", got)
	}
	a.recv, b.recv = nil, nil
	e.exchangeData(a, b)
	t.Logf("reconnected %v after restart", e.clk.Now().Sub(start))
}

func TestRestartKeepsMediaFlowing(t *testing.T) {
	e := newEnv(t, 13)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, func() bool { return nominatedSame(a, b) }) {
		t.Fatal("not connected")
	}
	old := a.a.selected
	// Restart without network change: data keeps flowing on the old pair
	// until the new generation selects.
	a.a.Restart("rst3", "restartpasswordnumberthree")
	if err := a.a.Send([]byte("during restart")); err != nil {
		t.Fatalf("send during restart: %v", err)
	}
	e.run([]*peer{a, b}, 100*time.Millisecond, func() bool { return len(b.recv) > 0 })
	if len(b.recv) == 0 {
		t.Fatal("data during restart lost")
	}
	b.a.SetRemote("rst3", "restartpasswordnumberthree", false)
	b.a.Restart("rst4", "restartpasswordnumberfour")
	a.a.SetRemote("rst4", "restartpasswordnumberfour", false)
	b.ufrag = "rst4"
	if !e.run([]*peer{a, b}, 5*time.Second, func() bool {
		return a.a.selected != nil && a.a.selected != old && a.a.selected.gen == a.a.cur && b.a.selected != nil && b.a.selected.gen == b.a.cur
	}) {
		t.Fatal("restart did not converge")
	}
	if a.a.old != nil {
		t.Fatal("old generation kept after the new one selected")
	}
	a.recv, b.recv = nil, nil
	e.exchangeData(a, b)
}

func TestRoleConflict(t *testing.T) {
	for _, both := range []bool{true, false} {
		e := newEnv(t, 14)
		ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
		hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
		a := e.agent("a", ha, both, nil)
		b := e.agent("b", hb, both, nil)
		connect(a, b)
		if !e.run([]*peer{a, b}, 10*time.Second, func() bool { return nominatedSame(a, b) }) {
			t.Fatalf("controlling=%v: not connected (a %v b %v)", both, a.state(), b.state())
		}
		if a.a.Controlling() == b.a.Controlling() {
			t.Fatalf("controlling=%v: roles not resolved", both)
		}
		e.exchangeData(a, b)
	}
}

// litePeer is an ICE-lite peer on a public host (like an SFU): it answers
// checks over UDP and over passive ICE-TCP and echoes data.
type litePeer struct {
	ufrag, pwd string
	udp        *vnet.UDPConn
	lis        *vnet.Listener
	mu         sync.Mutex
	nominated  int
	echoed     int
	conns      []net.Conn
}

func (e *env) litePeer(h *vnet.Host, a string, udp, tcp bool) *litePeer {
	e.t.Helper()
	lp := &litePeer{ufrag: "lite", pwd: "litepasswordlitepassword"}
	if tcp {
		e.streams = true
	}
	if udp {
		c, err := h.ListenUDPConn(netip.AddrPortFrom(addr(a), 10000))
		if err != nil {
			e.t.Fatal(err)
		}
		lp.udp = c
		buf := make([]byte, 1500)
		c.SetNotify(func() {
			for {
				n, from, ok := c.TryReadFrom(buf)
				if !ok {
					return
				}
				if out := lp.handle(buf[:n], from); out != nil {
					c.WriteTo(out, from)
				}
			}
		})
	}
	if tcp {
		l, err := h.ListenTCP(netip.AddrPortFrom(addr(a), 4443))
		if err != nil {
			e.t.Fatal(err)
		}
		lp.lis = l
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				lp.mu.Lock()
				lp.conns = append(lp.conns, conn)
				lp.mu.Unlock()
				go lp.serveTCP(conn)
			}
		}()
	}
	return lp
}

func (lp *litePeer) close() {
	if lp.lis != nil {
		lp.lis.Close()
	}
	lp.mu.Lock()
	for _, c := range lp.conns {
		c.Close()
	}
	lp.mu.Unlock()
	if lp.udp != nil {
		lp.udp.Close()
	}
}

func (lp *litePeer) serveTCP(c net.Conn) {
	var f rfc4571Framer
	buf := make([]byte, 4096)
	from := netip.MustParseAddrPort(c.RemoteAddr().String())
	for {
		n, err := c.Read(buf)
		if n > 0 {
			f.push(buf[:n], func(msg []byte) {
				if out := lp.handle(msg, from); out != nil {
					if framed, ok := frame4571(out); ok {
						c.Write(framed)
					}
				}
			})
		}
		if err != nil {
			return
		}
	}
}

func (lp *litePeer) handle(b []byte, from netip.AddrPort) []byte {
	if !stun.Is(b) {
		lp.mu.Lock()
		lp.echoed++
		lp.mu.Unlock()
		return append([]byte("echo:"), b...)
	}
	m, err := stun.Parse(b)
	if err != nil || m.Type != stun.BindingRequest || !m.CheckIntegrity(b, []byte(lp.pwd)) {
		return nil
	}
	if m.Has(stun.AttrUseCandidate) {
		lp.mu.Lock()
		lp.nominated++
		lp.mu.Unlock()
	}
	r := &stun.Message{Type: stun.BindingSuccess, TransactionID: m.TransactionID}
	r.AddXORAddr(stun.AttrXORMappedAddress, from)
	return r.Marshal(nil, []byte(lp.pwd), true)
}

func (lp *litePeer) candidates(a string, udp, tcp bool) []Candidate {
	var out []Candidate
	if udp {
		c, _ := ParseCandidate("candidate:1 1 udp 2130706431 " + a + " 10000 typ host")
		out = append(out, c)
	}
	if tcp {
		c, _ := ParseCandidate("candidate:2 1 tcp 1694498815 " + a + " 4443 typ host tcptype passive")
		out = append(out, c)
	}
	return out
}

func TestLitePeerUDP(t *testing.T) {
	e := newEnv(t, 15)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hs := e.host(nil, "sfu", "198.51.100.200", 5*time.Millisecond)
	lp := e.litePeer(hs, "198.51.100.200", true, false)
	defer lp.close()
	// We are the answerer (controlled) but the peer is lite: we must
	// take the controlling role.
	a := e.agent("a", ha, false, nil)
	a.a.SetRemote(lp.ufrag, lp.pwd, true)
	a.a.Gather()
	for _, c := range lp.candidates("198.51.100.200", true, false) {
		if err := a.a.AddRemoteCandidate(c); err != nil {
			t.Fatal(err)
		}
	}
	if !e.run([]*peer{a}, 5*time.Second, func() bool { return a.a.selected != nil && a.a.selected.nominated }) {
		t.Fatalf("not connected to the lite peer: %v", a.state())
	}
	if !a.a.Controlling() || lp.nominated == 0 {
		t.Fatalf("controlling %v, nominations %d", a.a.Controlling(), lp.nominated)
	}
	a.a.Send([]byte("hi"))
	e.run([]*peer{a}, time.Second, func() bool { return len(a.recv) > 0 })
	if len(a.recv) == 0 || string(a.recv[0]) != "echo:hi" {
		t.Fatalf("echo %q", a.recv)
	}
}

// UDP is blocked by a firewall: ICE-TCP toward a passive peer still
// connects.
func TestICETCPThroughUDPFirewall(t *testing.T) {
	e := newEnv(t, 16)
	fw := e.nat("fw", "198.51.100.30", "10.3.0.0/24", vnet.PortRestricted)
	fw.SetBlockUDP(true)
	ha := e.host(fw, "a", "10.3.0.2", 2*time.Millisecond)
	hs := e.host(nil, "sfu", "198.51.100.200", 5*time.Millisecond)
	lp := e.litePeer(hs, "198.51.100.200", true, true)
	defer lp.close()
	a := e.agent("a", ha, true, nil)
	a.a.SetRemote(lp.ufrag, lp.pwd, true)
	a.a.Gather()
	for _, c := range lp.candidates("198.51.100.200", true, true) {
		a.a.AddRemoteCandidate(c)
	}
	ok := e.run([]*peer{a}, 20*time.Second, func() bool { return a.a.selected != nil && a.a.selected.nominated })
	if !ok {
		t.Fatalf("no ICE-TCP connection: %v", a.state())
	}
	if !a.a.selected.local.tcpActive {
		t.Fatalf("selected a non-TCP pair")
	}
	a.a.Send([]byte("over tcp"))
	e.run([]*peer{a}, 2*time.Second, func() bool { return len(a.recv) > 0 })
	if len(a.recv) == 0 || string(a.recv[0]) != "echo:over tcp" {
		t.Fatalf("echo %q", a.recv)
	}
	a.a.Close()
}

func TestCloseJoinsGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		e := newEnv(t, uint64(100+i))
		ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
		hs := e.host(nil, "sfu", "198.51.100.200", 5*time.Millisecond)
		lp := e.litePeer(hs, "198.51.100.200", true, true)
		a := e.agent("a", ha, true, nil)
		a.a.SetRemote(lp.ufrag, lp.pwd, true)
		a.a.Gather()
		for _, c := range lp.candidates("198.51.100.200", true, true) {
			a.a.AddRemoteCandidate(c)
		}
		e.run([]*peer{a}, 2*time.Second, nil)
		a.a.Close()
		lp.close()
		if a.a.sockets != 0 {
			t.Fatalf("socket accounting %d after close", a.a.sockets)
		}
	}
	for i := 0; i < 100 && runtime.NumGoroutine() > before+2; i++ {
		runtime.Gosched()
		time.Sleep(time.Millisecond) // real goroutines winding down (bounded)
	}
	if n := runtime.NumGoroutine(); n > before+2 {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines: %d before, %d after\n%s", before, n, buf[:runtime.Stack(buf, true)])
	}
}

var _ = binary.BigEndian
