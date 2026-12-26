package pc_test

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc/dtls"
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

// TestNegotiationNeededRestartIceAndSetStreams verifies WPT negotiationneeded rules:
//   - restartIce() before initial negotiation does not fire negotiationneeded
//   - restartIce() in initial have-remote-offer does not fire negotiationneeded
//   - setStreams with same stream set (reordered/duplicates) does not fire negotiationneeded
func TestNegotiationNeededRestartIceAndSetStreams(t *testing.T) {
	t.Run("restartIce-before-initial", func(t *testing.T) {
		a, _, _ := newPeers(t, probeAll)
		a.RestartICE()
		if a.o.nn != 0 {
			t.Fatalf("RestartICE before initial negotiation fired negotiationneeded (%d times)", a.o.nn)
		}
	})

	t.Run("restartIce-initial-have-remote-offer", func(t *testing.T) {
		a, b, _ := newPeers(t, probeAll)
		_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv"})
		must(t, err)
		o := offer(t, a)
		must(t, setLocal(a, "offer", o))
		must(t, setRemote(b, "offer", o))
		b.RestartICE()
		ans := answer(t, b)
		must(t, setLocal(b, "answer", ans))
		if b.o.nn != 0 {
			t.Fatalf("RestartICE in initial have-remote-offer fired negotiationneeded (%d times)", b.o.nn)
		}
	})

	t.Run("setStreams-same-set", func(t *testing.T) {
		a, b, _ := newPeers(t, probeAll)
		tr, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv", Streams: []string{"s1", "s2"}})
		must(t, err)
		negotiate(t, a, b)
		before := a.o.nn
		must(t, tr.Sender().SetStreams("s2", "s1", "s2"))
		if a.o.nn != before {
			t.Fatalf("SetStreams with equivalent stream set fired negotiationneeded (%d -> %d)", before, a.o.nn)
		}
	})
}

// TestRTCPMuxPolicyRequireAndMultipleCertificates verifies that:
//   - remote descriptions without a=rtcp-mux are rejected with InvalidAccessError
//   - multiple configured certificates emit one a=fingerprint per certificate
func TestRTCPMuxPolicyRequireAndMultipleCertificates(t *testing.T) {
	t.Run("rtcp-mux-required", func(t *testing.T) {
		a, b, _ := newPeers(t, probeAll)
		_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv"})
		must(t, err)
		o := offer(t, a)
		noMux := strings.ReplaceAll(o, "a=rtcp-mux\r\n", "")
		err = setRemote(b, "offer", noMux)
		var pe *pc.Error
		if !errors.As(err, &pe) || pe.Name != "InvalidAccessError" {
			t.Fatalf("SRD without rtcp-mux got err=%v, want InvalidAccessError", err)
		}
	})

	t.Run("multiple-certificates", func(t *testing.T) {
		w := newWorld()
		c1, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
		must(t, err)
		c2, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
		must(t, err)
		fp1, err := dtls.Fingerprint(c1.DER, "sha-256")
		must(t, err)
		fp2, err := dtls.Fingerprint(c2.DER, "sha-256")
		must(t, err)
		env := &pc.Env{Clock: w.clk, Scheduler: w.clk.Scheduler(), Inline: true, Codecs: probeAll}
		p, err := pc.New(env, pc.Configuration{Certificates: []*dtls.Certificate{c1, c2}})
		must(t, err)
		defer p.Close()
		_, err = p.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv"})
		must(t, err)
		var sdpText string
		p.CreateOffer(pc.OfferOptions{}, func(s string, e error) { sdpText, err = s, e })
		must(t, err)
		if !strings.Contains(sdpText, "a=fingerprint:sha-256 "+fp1) || !strings.Contains(sdpText, "a=fingerprint:sha-256 "+fp2) {
			t.Fatalf("offer missing one of the configured fingerprints:\n%s", sdpText)
		}
	})
}

// TestStatsCertificatesAndEncodeDecodeTime verifies that getStats exposes
// certificate stats, transport certificate/packet counters, and encode/decode time.
func TestStatsCertificatesAndEncodeDecodeTime(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	m.run(1500 * time.Millisecond)

	getReport := func(p *peer) pc.Report {
		var r pc.Report
		p.GetStats(nil, func(rep pc.Report) { r = rep })
		return r
	}
	repA := getReport(m.a)
	repB := getReport(m.b)

	hasCert := false
	hasEncodeTime := false
	hasQualityReason := false
	for _, s := range repA.Stats {
		if s.Type == "certificate" {
			hasCert = true
		}
		if s.Type == "outbound-rtp" && s.Fields["kind"] == "video" {
			if _, ok := s.Fields["totalEncodeTime"]; ok {
				hasEncodeTime = true
			}
			if _, ok := s.Fields["qualityLimitationReason"]; ok {
				hasQualityReason = true
			}
		}
	}
	if !hasCert {
		t.Errorf("sender stats missing certificate object")
	}
	if !hasEncodeTime {
		t.Errorf("sender video outbound-rtp missing totalEncodeTime")
	}
	if !hasQualityReason {
		t.Errorf("sender video outbound-rtp missing qualityLimitationReason")
	}

	hasDecodeTime := false
	for _, s := range repB.Stats {
		if s.Type == "inbound-rtp" && s.Fields["kind"] == "video" {
			if _, ok := s.Fields["totalDecodeTime"]; ok {
				hasDecodeTime = true
			}
		}
	}
	if !hasDecodeTime {
		t.Errorf("receiver video inbound-rtp missing totalDecodeTime")
	}
}
