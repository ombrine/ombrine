package ice

import (
	"net/netip"
	"testing"
	"time"

	"browser/rtc"
	"browser/rtc/stun"
)

// writeLog records what a socket sends.
type writeLog struct {
	rtc.PacketConn
	to []netip.AddrPort
}

func (w *writeLog) WriteTo(p []byte, to netip.AddrPort) (int, error) {
	w.to = append(w.to, to)
	return w.PacketConn.WriteTo(p, to)
}

// TestNoAnswerOutOfScope: an authenticated check from a loopback address
// reaching a LAN host base gets no answer, since the pair it would form is
// refused. Answering it let the peer (a turnd relay on 127.0.0.1 in
// tests) nominate a pair the agent never accepts, and DTLS stalled after
// ICE because each side selected a different pair.
func TestNoAnswerOutOfScope(t *testing.T) {
	e := newEnv(t, 21)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	// Loopback peers allowed, so only the scope rule can refuse.
	loopOK := func(c *Config) { c.Policy.AllowLoopback = true }
	a := e.agent("a", ha, true, loopOK)
	b := e.agent("b", hb, false, loopOK)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, bothConnected(a, b)) {
		t.Fatal("not connected")
	}
	now := e.clk.Now()
	sel := a.a.sendPair()
	if sel == nil || sel.local.sock == nil || sel.local.base.Addr().IsLoopback() {
		t.Fatal("no LAN host pair")
	}
	s := sel.local.sock
	log := &writeLog{PacketConn: s.conn}
	s.conn = log
	defer func() { s.conn = log.PacketConn }()
	inject := func(from netip.AddrPort) {
		m := stun.New(stun.BindingRequest)
		m.AddString(stun.AttrUsername, a.ufrag+":"+b.ufrag)
		m.AddUint32(stun.AttrPriority, priority(prefPrflx, 0))
		m.AddUint64(stun.AttrICEControlled, 1)
		m.AddFlag(stun.AttrUseCandidate)
		pkt := m.Marshal(nil, []byte(a.pwd), true)
		buf := rtc.GetBuffer()
		copy(buf.Space(), pkt)
		buf.SetLen(len(pkt))
		a.a.handleDatagram(now, s, buf, from)
	}
	lo := netip.MustParseAddrPort("127.0.0.1:5000")
	dropped := a.a.dropped
	inject(lo)
	for _, to := range log.to {
		if to == lo {
			t.Fatal("answered a check from loopback on a LAN host base")
		}
	}
	if a.a.dropped != dropped+1 {
		t.Errorf("dropped %d, want %d", a.a.dropped, dropped+1)
	}
	// An in-scope prflx address still gets its answer.
	other := netip.MustParseAddrPort("198.51.100.30:6000")
	inject(other)
	answered := false
	for _, to := range log.to {
		answered = answered || to == other
	}
	if !answered {
		t.Error("in-scope check not answered")
	}
}
