package sdp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/rtc"
)

func corpus(t testing.TB) map[string]string {
	files, err := filepath.Glob("../../testdata/rtc/sdp/*.sdp")
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus: %v", err)
	}
	out := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = string(b)
	}
	return out
}

func TestCorpusRoundTripExact(t *testing.T) {
	for name, text := range corpus(t) {
		s, err := Parse(text, rtc.Limits{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := s.Marshal(); got != text {
			t.Errorf("%s: round trip differs\n--- got\n%s\n--- want\n%s", name, got, text)
		}
	}
}

func TestCorpusTyped(t *testing.T) {
	c := corpus(t)
	s, err := Parse(c["chromium-156-audio-answer.sdp"], rtc.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if g := s.Groups("BUNDLE"); len(g) != 1 || len(g[0]) != 1 || g[0][0] != "0" {
		t.Fatalf("bundle %v", g)
	}
	m := s.Media[0]
	codecs := m.Codecs()
	if len(codecs) != 8 || codecs[0].Name != "opus" || codecs[0].ClockRate != 48000 || codecs[0].Channels != 2 ||
		codecs[0].Fmtp != "minptime=10;useinbandfec=1" || len(codecs[0].FB) != 1 || codecs[0].FB[0] != "transport-cc" {
		t.Fatalf("codecs %+v", codecs)
	}
	if codecs[3].Name != "PCMU" || codecs[3].PT != 0 {
		t.Fatalf("PCMU %+v", codecs[3])
	}
	if p := FmtpParams(codecs[0].Fmtp); p["useinbandfec"] != "1" {
		t.Fatalf("fmtp %v", p)
	}
	tr := s.TransportOf(m)
	if tr.Ufrag == "" || tr.Pwd == "" || tr.Setup != "active" || tr.FingerprintHash != "sha-256" || len(tr.Fingerprint) != 95 {
		t.Fatalf("transport %+v", tr)
	}
	if m.Direction() != "sendrecv" || m.Mid() != "0" || len(m.Extmaps()) != 4 || len(m.SSRCs()) == 0 {
		t.Fatal("misc attrs")
	}

	s, _ = Parse(c["chromium-156-simulcast-offer.sdp"], rtc.Limits{})
	v := s.Media[1]
	rids := v.RIDs()
	sc, ok := v.Simulcast()
	if len(rids) != 3 || rids[0].ID != "q" || !ok || len(sc.Send) != 3 || sc.Send[2][0] != "f" || v.Direction() != "sendonly" {
		t.Fatalf("simulcast: rids %+v sc %+v", rids, sc)
	}

	s, _ = Parse(c["chromium-156-datachannel-offer.sdp"], rtc.Limits{})
	d := s.Media[0]
	if !d.IsSCTP() || d.IsRTP() || d.SCTPPort() != 5000 || d.MaxMessageSize() != 262144 {
		t.Fatal("datachannel")
	}

	s, _ = Parse(c["chromium-156-candidates-offer.sdp"], rtc.Limits{})
	if len(s.Media[0].Candidates()) == 0 {
		t.Fatal("no candidates")
	}
}

func TestParseErrors(t *testing.T) {
	base := "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	bad := []string{
		"",
		"o=- 1 2 IN IP4 1.2.3.4\r\n",
		"v=1\r\n",
		base + "x=1\r\n",
		base + "a\r\n" + "garbage",
		base + "m=audio\r\n",
		base + "m=audio 99999 RTP/AVP 0\r\n",
		base + "\r\nm=audio 9 RTP/AVP 0\r\n",
		"v=0\r\ns=-\r\nt=0 0\r\n",
		"v=0\r\no=- abc 2 IN IP4 1.1.1.1\r\ns=-\r\nt=0 0\r\n",
		base + "a=:x\r\n",
	}
	for i, b := range bad {
		if _, err := Parse(b, rtc.Limits{}); err == nil {
			t.Errorf("case %d accepted", i)
		} else if !errors.Is(err, rtc.ErrCorrupt) && !errors.Is(err, rtc.ErrTooLarge) {
			t.Errorf("case %d: error %v not ErrCorrupt", i, err)
		}
	}
	if _, err := Parse(base, rtc.Limits{}); err != nil {
		t.Fatal(err)
	}
	// LF-only and missing final newline are accepted.
	if _, err := Parse(strings.ReplaceAll(base, "\r\n", "\n")+"a=x", rtc.Limits{}); err != nil {
		t.Fatal(err)
	}
}

func TestParseLimits(t *testing.T) {
	base := "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	var b strings.Builder
	b.WriteString(base)
	for i := 0; i < 5; i++ {
		b.WriteString("m=audio 9 RTP/AVP 0\r\n")
	}
	if _, err := Parse(b.String(), rtc.Limits{MaxMediaSections: 4}); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("m-section cap: %v", err)
	}
	if _, err := Parse(base+"a=x:"+strings.Repeat("y", 100)+"\r\n", rtc.Limits{MaxSDPLineBytes: 50}); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("line cap: %v", err)
	}
	if _, err := Parse(base+strings.Repeat("a=x\r\n", 100), rtc.Limits{MaxSDPBytes: 200}); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("size cap: %v", err)
	}
	if _, err := Parse(base+strings.Repeat("a=x\r\n", maxAttrsPerSection+1), rtc.Limits{}); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("attr cap: %v", err)
	}
}

func FuzzSDPParse(f *testing.F) {
	for _, text := range corpus(f) {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		s, err := Parse(text, rtc.Limits{MaxSDPBytes: 64 << 10})
		if err != nil {
			return
		}
		for _, m := range s.Media {
			m.Codecs()
			m.Extmaps()
			m.SSRCs()
			m.SSRCGroups()
			m.RIDs()
			m.Simulcast()
			m.Msids()
			s.TransportOf(m)
		}
	})
}

func FuzzSDPRoundTrip(f *testing.F) {
	for _, text := range corpus(f) {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		s, err := Parse(text, rtc.Limits{MaxSDPBytes: 64 << 10})
		if err != nil {
			return
		}
		out := s.Marshal()
		s2, err := Parse(out, rtc.Limits{MaxSDPBytes: 1 << 20})
		if err != nil {
			t.Fatalf("re-parse failed: %v\n%q", err, out)
		}
		if out2 := s2.Marshal(); out2 != out {
			t.Fatalf("not stable:\n%q\n%q", out, out2)
		}
	})
}
