package pc_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/turnd"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/pc"
)

// candCounter counts the candidates a peer trickles.
type candCounter struct {
	*rtPeer
	n int
}

func (c *candCounter) OnICECandidate(x *pc.ICECandidateInit, url string) {
	if x != nil {
		c.n++
	}
	c.rtPeer.OnICECandidate(x, url)
}

// TestRelayAnswerAfterRollback is the perfect-negotiation glare of the
// call page, over a TURN relay on both sides: b's own offer is ignored by
// a (its trickled candidates dropped) and rolled back, then b answers a's
// offer. Over a relay a cannot learn b's address from checks (its TURN
// server needs a permission first), so b's candidates must reach a again:
// in the answer, and trickled again once setLocalDescription resolves.
// Before, b's answer carried none and nothing was re-trickled, so ICE
// failed against Chromium whenever Chromium offered.
func TestRelayAnswerAfterRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("real sockets")
	}
	lo := netip.MustParseAddr("127.0.0.1")
	srv, err := turnd.New(turnd.Config{Users: map[string]string{"u": "pw"}, RelayNet: turnd.SystemRelayNet{}, RelayIP: lo})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	uc, err := turnd.ListenUDP(netip.AddrPortFrom(lo, 0))
	if err != nil {
		t.Skipf("no loopback UDP: %v", err)
	}
	srv.ServeUDP(uc)
	servers := []ice.Server{{URLs: []string{"turn:" + uc.LocalAddr().String() + "?transport=udp"}, Username: "u", Credential: "pw"}}
	pol := rtc.Policy{IPHandling: rtc.AllInterfaces, AllowLoopback: true, RelayOnly: true}

	loop := make(pageLoop, 1024)
	mk := func() *candCounter {
		env := &pc.Env{Net: pc.SystemNet(), Clock: rtc.SystemClock, Post: loop.post, Policy: func() rtc.Policy { return pol }}
		p, err := pc.New(env, pc.Configuration{ICEServers: servers, Certificates: []*dtls.Certificate{testCert()}})
		if err != nil {
			t.Fatal(err)
		}
		c := &candCounter{rtPeer: &rtPeer{PeerConnection: p}}
		p.SetObserver(c)
		return c
	}
	a, b := mk(), mk()
	defer a.Close()
	defer b.Close()
	a.other, b.other = b.rtPeer, a.rtPeer
	step := func(what string, start func(done func(error))) {
		t.Helper()
		var opErr error
		finished := false
		start(func(e error) { opErr, finished = e, true })
		loop.until(t, 5*time.Second, what, func() bool { return finished })
		if opErr != nil {
			t.Fatalf("%s: %v", what, opErr)
		}
	}

	// b offers and gathers; a ignores the colliding offer and b's
	// candidates (they stay pending until a has a remote description:
	// drop them).
	if _, err := b.CreateDataChannel(datachannel.Init{Label: "glare"}); err != nil {
		t.Fatal(err)
	}
	step("b.SLD(offer)", func(done func(error)) { b.SetLocalDescription("", "", done) })
	loop.until(t, 10*time.Second, "b gathering", func() bool { return b.Snapshot().ICEGathering == "complete" })
	if b.n == 0 {
		t.Fatal("b gathered no relay candidate")
	}
	b.pending = nil
	step("b rollback", func(done func(error)) { b.SetLocalDescription("rollback", "", done) })

	// a offers; b answers.
	dc, err := a.CreateDataChannel(datachannel.Init{Label: "relay", Ordered: true})
	if err != nil {
		t.Fatal(err)
	}
	ao := &dcObs{}
	dc.SetObserver(ao)
	step("a.SLD(offer)", func(done func(error)) { a.SetLocalDescription("", "", done) })
	offer := a.Snapshot().LocalDescription().SDP
	step("b.SRD(offer)", func(done func(error)) { b.SetRemoteDescription("offer", offer, done) })
	before := b.n
	step("b.SLD(answer)", func(done func(error)) { b.SetLocalDescription("", "", done) })
	if b.n != before {
		t.Errorf("b re-trickled %d candidates before setLocalDescription resolved", b.n-before)
	}
	answer := b.Snapshot().LocalDescription().SDP
	if !strings.Contains(answer, "a=candidate:") || !strings.Contains(answer, " typ relay") {
		t.Errorf("b's answer carries no gathered candidate:\n%s", answer)
	}
	step("a.SRD(answer)", func(done func(error)) { a.SetRemoteDescription("answer", answer, done) })
	a.flush()
	loop.until(t, 2*time.Second, "b re-trickles its candidates", func() bool { return b.n > before })

	loop.until(t, 15*time.Second, "connected over the relay", func() bool {
		return ao.open && a.Snapshot().Connection == "connected" && b.Snapshot().Connection == "connected"
	})
}
