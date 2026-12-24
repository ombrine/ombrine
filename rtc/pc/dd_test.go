package pc_test

import (
	"strings"
	"testing"

	"browser/media/mstream"
	"browser/rtc/pc"
)

const ddURI = "https://aomediacodec.github.io/av1-rtp-spec/#dependency-descriptor-rtp-header-extension"

// TestDependencyDescriptorAnswerOnly: as Chromium, we do not offer the
// dependency descriptor nor list it in getCapabilities, but accept it
// when offered (Jitsi's JVB) and keep it, with the offered id, in later
// offers.
func TestDependencyDescriptorAnswerOnly(t *testing.T) {
	for _, h := range pc.Capabilities(mstream.Video, true).HeaderExtensions {
		if h.URI == ddURI {
			t.Error("getCapabilities lists the dependency descriptor")
		}
	}
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendrecv"})
	must(t, err)
	o := offer(t, a)
	if strings.Contains(o, ddURI) {
		t.Fatal("our offer has the dependency descriptor")
	}
	// The remote offers it (as the JVB does, with its id 11 taken by
	// repaired-rtp-stream-id in ours: use 9).
	must(t, setLocal(a, "offer", o))
	o = strings.Replace(o, "a=mid:0\r\n", "a=mid:0\r\na=extmap:9 "+ddURI+"\r\n", 1)
	must(t, setRemote(b, "offer", o))
	ans := answer(t, b)
	if !strings.Contains(ans, "a=extmap:9 "+ddURI+"\r\n") {
		t.Fatalf("answer lacks the offered dependency descriptor:\n%s", ans)
	}
	must(t, setLocal(b, "answer", ans))
	if o2 := offer(t, b); !strings.Contains(o2, "a=extmap:9 "+ddURI+"\r\n") {
		t.Fatalf("re-offer drops the negotiated dependency descriptor:\n%s", o2)
	}
}
