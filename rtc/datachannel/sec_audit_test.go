package datachannel

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc/sctp"
)

// TestSecRefusedLocalParityNotReallocated verifies that when a remote peer
// sends DCEP OPEN on an unused local-parity stream ID (triggering refuse /
// ResetStreams), Manager.allocate skips the resetting stream ID instead of
// handing it to a new local Open() call and immediately failing it.
func TestSecRefusedLocalParityNotReallocated(t *testing.T) {
	w := newWorld(t, vnet.LinkConfig{Delay: 2 * time.Millisecond}, 901, nil)
	w.connect(t)

	// Side 0 is DTLS client (even local parity: 0, 2, 4, ...).
	// Side 1 (malicious peer) sends a DCEP OPEN on even stream ID 0.
	openMsg := (&Channel{init: Init{Label: "spoof", Ordered: true}}).openMessage()
	if err := w.S[1].a.Send(0, PPIDDCEP, openMsg, sctp.SendOptions{}); err != nil {
		t.Fatalf("peer Send DCEP OPEN on stream 0: %v", err)
	}
	// Deliver just the DCEP OPEN to side 0 (without completing the RE-CONFIG
	// round-trip from side 1 yet) so stream 0 is in resetPending on side 0.
	now := w.clk.Now()
	out, _ := w.S[1].a.Poll(now)
	for _, pkt := range out {
		w.S[0].a.HandlePacket(now, pkt)
	}
	w.S[0].handle(w.S[0].a.Events())

	// Now side 0 locally opens a new DataChannel: it must NOT pick stream 0
	// (which is resetPending) and immediately fail/close.
	ch, err := w.S[0].m.Open(Init{Label: "legit", Ordered: true})
	if err != nil {
		t.Fatalf("local Open failed: %v", err)
	}
	w.S[0].take()
	if ch.State() == Closed {
		t.Fatalf("local Open picked resetting stream %d and immediately closed", ch.ID())
	}
	if ch.ID() == 0 {
		t.Fatalf("local Open reallocated stream 0 while ResetStreams was pending")
	}
}
