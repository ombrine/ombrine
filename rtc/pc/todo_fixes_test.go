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

// TestTransceiverStoppedReceiverParamsAndReducedSize verifies:
//   - Transceiver.Stopped() reports [[Stopped]] (false while only stopping, true after negotiation)
//   - Receiver.Parameters() populates negotiated codecs, header extensions and rtcp.reducedSize
//   - Sender.Parameters().RTCPReducedSize is false before negotiation, true only when negotiated
//   - PeerConnection.NegotiationNeeded() reflects whether negotiation is needed
func TestTransceiverStoppedReceiverParamsAndReducedSize(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	tr, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv"})
	must(t, err)

	// Optional interface checks used by webapi/rtc_backend.go.
	type stoppedIface interface{ Stopped() bool }
	type recvParamsIface interface{ Parameters() pc.SendParameters }
	type nnIface interface{ NegotiationNeeded() bool }

	nn, ok := any(a.PeerConnection).(nnIface)
	if !ok {
		t.Fatalf("PeerConnection does not implement NegotiationNeeded() bool")
	}
	if !nn.NegotiationNeeded() {
		t.Fatalf("NegotiationNeeded() = false after AddTransceiver, want true")
	}

	// Before negotiation, rtcp.reducedSize must be false (matches Chromium).
	if sp := tr.Sender().Parameters(); sp.RTCPReducedSize {
		t.Fatalf("Sender.Parameters().RTCPReducedSize = true before negotiation, want false")
	}

	negotiate(t, a, b)

	if nn.NegotiationNeeded() {
		t.Fatalf("NegotiationNeeded() = true right after negotiation, want false")
	}
	if sp := tr.Sender().Parameters(); !sp.RTCPReducedSize {
		t.Fatalf("Sender.Parameters().RTCPReducedSize = false after negotiating rtcp-rsize, want true")
	}

	rp, ok := any(tr.Receiver()).(recvParamsIface)
	if !ok {
		t.Fatalf("Receiver does not implement Parameters() pc.SendParameters")
	}
	rparams := rp.Parameters()
	if len(rparams.Codecs) == 0 || len(rparams.HeaderExtensions) == 0 || !rparams.RTCPReducedSize {
		t.Fatalf("Receiver.Parameters() after negotiation incomplete: %+v", rparams)
	}

	st, ok := any(tr).(stoppedIface)
	if !ok {
		t.Fatalf("Transceiver does not implement Stopped() bool")
	}
	if st.Stopped() {
		t.Fatalf("Stopped() = true before Stop()")
	}
	wantDir := tr.CurrentDirection()
	if wantDir == "" || wantDir == "stopped" {
		t.Fatalf("CurrentDirection() before Stop() = %q, want negotiated direction", wantDir)
	}
	must(t, tr.Stop())
	if st.Stopped() {
		t.Fatalf("Stopped() = true while only stopping (before renegotiation)")
	}
	if tr.CurrentDirection() != wantDir {
		t.Fatalf("CurrentDirection() while stopping = %q, want %q", tr.CurrentDirection(), wantDir)
	}
	negotiate(t, a, b)
	if !st.Stopped() {
		t.Fatalf("Stopped() = false after stopping was negotiated")
	}
	if tr.CurrentDirection() != "stopped" {
		t.Fatalf("CurrentDirection() after negotiation = %q, want stopped", tr.CurrentDirection())
	}
}
