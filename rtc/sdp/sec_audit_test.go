package sdp

import (
	"fmt"
	"strings"
	"testing"

	"browser/rtc"
)

// TestSecWildFBNoAmplification verifies that a=rtcp-fb:* lines are
// deduplicated and bounded so a crafted SDP cannot cause 100x+ memory
// amplification across many payload types.
func TestSecWildFBNoAmplification(t *testing.T) {
	var b strings.Builder
	b.WriteString("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF")
	for pt := 1; pt <= 100; pt++ {
		fmt.Fprintf(&b, " %d", pt)
	}
	b.WriteString("\r\nc=IN IP4 0.0.0.0\r\n")
	for pt := 1; pt <= 100; pt++ {
		fmt.Fprintf(&b, "a=rtpmap:%d VP8/90000\r\n", pt)
	}
	for i := 0; i < 2000; i++ {
		b.WriteString("a=rtcp-fb:* nack\r\n")
	}
	s, err := Parse(b.String(), rtc.Limits{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	codecs := s.Media[0].Codecs()
	totalFB := 0
	for _, c := range codecs {
		totalFB += len(c.FB)
	}
	if totalFB > 3200 {
		t.Fatalf("wildcard rtcp-fb amplification: %d total FB entries across %d codecs", totalFB, len(codecs))
	}
}

// TestSecNoBareCRorCRLFInjection verifies that Parse rejects embedded bare CR
// inside attribute lines and Marshal never emits injected CRLF lines from
// attribute values.
func TestSecNoBareCRorCRLFInjection(t *testing.T) {
	raw := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\nc=IN IP4 0.0.0.0\r\na=fmtp:111 foo=1\ra=fingerprint:sha-256 AA\r\n"
	if _, err := Parse(raw, rtc.Limits{}); err == nil {
		t.Fatalf("Parse accepted embedded bare CR inside SDP attribute line")
	}

	s, err := Parse("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\nc=IN IP4 0.0.0.0\r\n", rtc.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	s.Media[0].Attributes = append(s.Media[0].Attributes, NewAttr("candidate", "1 1 udp 1 1.2.3.4 9 typ host\r\na=fingerprint:sha-256 BB"))
	out := s.Marshal()
	if strings.Contains(out, "\r\na=fingerprint:sha-256 BB") {
		t.Fatalf("Marshal emitted injected SDP line:\n%s", out)
	}
}
