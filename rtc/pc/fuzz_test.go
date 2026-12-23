package pc_test

import (
	"os"
	"path/filepath"
	"testing"

	"browser/media/mstream"
	"browser/rtc/pc"
)

func corpusSeeds(f *testing.F) {
	files, _ := filepath.Glob("../../testdata/rtc/sdp/*.sdp")
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(string(b))
		}
	}
	f.Add("v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=mid:0\r\n")
}

// FuzzSetRemoteDescription applies arbitrary remote offers and answers:
// no panic, and a successful offer always yields an answer that applies.
func FuzzSetRemoteDescription(f *testing.F) {
	corpusSeeds(f)
	f.Fuzz(func(t *testing.T, s string) {
		w := newWorld()
		b := w.peer(t, w.tb, probeAll)
		if setRemote(b, "offer", s) == nil {
			var ans string
			var err error
			b.CreateAnswer(func(x string, e error) { ans, err = x, e })
			if err != nil {
				t.Fatalf("createAnswer after an accepted offer: %v", err)
			}
			if err := setLocal(b, "answer", ans); err != nil {
				t.Fatalf("our own answer was refused: %v\n%s", err, ans)
			}
			for i := range 3 {
				mid := string(rune('0' + i))
				b.AddICECandidate(pc.ICECandidateInit{Candidate: "candidate:1 1 udp 1 192.0.2.1 9 typ host", SDPMid: &mid}, nil)
			}
		}
		// As an answer to our own offer.
		a := w.peer(t, w.ta, probeAll)
		_, _ = a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{})
		_, _ = a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{})
		var o string
		a.CreateOffer(pc.OfferOptions{}, func(x string, _ error) { o = x })
		if setLocal(a, "offer", o) != nil {
			t.Fatal("own offer refused")
		}
		_ = setRemote(a, "answer", s)
		_ = a.Snapshot()
	})
}

// FuzzAddICECandidate feeds arbitrary candidate lines.
func FuzzAddICECandidate(f *testing.F) {
	f.Add("candidate:842163049 1 udp 1677729535 192.0.2.1 50000 typ srflx raddr 0.0.0.0 rport 0 generation 0 ufrag abcd network-cost 999")
	f.Add("candidate:1 1 tcp 1 192.0.2.1 9 typ host tcptype active")
	f.Add("candidate:1 1 udp 1 0123abcd-0000-4000-8000-000000000000.local 9 typ host")
	f.Add("")
	raw, _ := os.ReadFile("../../testdata/rtc/sdp/chromium-156-audio-offer.sdp")
	f.Fuzz(func(t *testing.T, c string) {
		w := newWorld()
		b := w.peer(t, w.tb, probeAll)
		if setRemote(b, "offer", string(raw)) != nil {
			t.Skip()
		}
		mid := "0"
		b.AddICECandidate(pc.ICECandidateInit{Candidate: c, SDPMid: &mid}, nil)
		_ = b.Snapshot()
	})
}
