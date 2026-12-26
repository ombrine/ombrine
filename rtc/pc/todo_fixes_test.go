package pc_test

import (
	"testing"

	"browser/media/mstream"
	"browser/rtc/pc"
)

// TestRollbackClearsPendingMid verifies that rolling back a local offer clears
// pendingMid on transceivers not in the current description so a subsequent
// glare/renegotiation offer does not collide on mid "0".
func TestRollbackClearsPendingMid(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	trA, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendrecv"})
	must(t, err)
	_, err = b.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv"})
	must(t, err)

	// Both create and apply local offers (glare: both pick mid "0").
	oA := offer(t, a)
	must(t, setLocal(a, "offer", oA))
	oB := offer(t, b)
	must(t, setLocal(b, "offer", oB))

	// Polite peer a rolls back its local offer and applies b's offer (mid "0").
	must(t, setLocal(a, "rollback", ""))
	if trA.Mid() != "" {
		t.Fatalf("transceiver mid after rollback = %q, want empty", trA.Mid())
	}
	must(t, setRemote(a, "offer", oB))
	ansA := answer(t, a)
	must(t, setLocal(a, "answer", ansA))
	must(t, setRemote(b, "answer", ansA))

	// Now a creates a renegotiation offer for its own video transceiver trA.
	// Before the fix, trA still carried pendingMid="0", producing duplicate mid "0".
	oA2 := offer(t, a)
	must(t, setLocal(a, "offer", oA2))
	must(t, setRemote(b, "offer", oA2))
	ansB := answer(t, b)
	must(t, setLocal(b, "answer", ansB))
	must(t, setRemote(a, "answer", ansB))

	if trA.Mid() == "" || trA.Mid() == "0" {
		t.Fatalf("trA got mid %q after glare renegotiation, want non-empty distinct from \"0\"", trA.Mid())
	}
}
