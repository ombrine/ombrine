package chromium

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestArgs(t *testing.T) {
	base := Options{}.Args()
	want := []string{
		"--use-fake-device-for-media-stream",
		"--use-fake-ui-for-media-stream",
		"--autoplay-policy=no-user-gesture-required",
		"--allow-loopback-in-peer-connection",
	}
	if !slices.Equal(base, want) {
		t.Fatalf("default args %q", base)
	}
	all := Options{
		FakeVideo: "/x/clip.y4m", FakeAudio: "/x/tone.wav", DisableMDNS: true,
		IPHandlingPolicy: "default_public_interface_only", RTPDump: true, NoLoopback: true,
		ExtraArgs: []string{"--foo"},
	}.Args()
	want = []string{
		"--use-fake-device-for-media-stream",
		"--use-fake-ui-for-media-stream",
		"--autoplay-policy=no-user-gesture-required",
		"--use-file-for-fake-video-capture=/x/clip.y4m",
		"--use-file-for-fake-audio-capture=/x/tone.wav",
		"--disable-features=" + oracleDisabledFeatures + ",WebRtcHideLocalIpsWithMdns",
		"--force-webrtc-ip-handling-policy=default_public_interface_only",
		"--force-fieldtrials=WebRTC-Debugging-RtpDump/Enabled/",
		"--foo",
	}
	if !slices.Equal(all, want) {
		t.Fatalf("args\n got %q\nwant %q", all, want)
	}
	full := argv("/tmp/p", all)
	if full[0] != "--headless=new" || full[len(full)-1] != "about:blank" || full[len(full)-2] != "--foo" ||
		!slices.Contains(full, "--user-data-dir=/tmp/p") || !slices.Contains(full, "--remote-debugging-port=0") {
		t.Fatalf("argv %q", full)
	}
	// The last --disable-features wins in Chromium: ours must come after
	// the default one and repeat its features.
	last := ""
	for _, a := range full {
		if strings.HasPrefix(a, "--disable-features=") {
			last = a
		}
	}
	if !strings.Contains(last, "WebRtcHideLocalIpsWithMdns") || !strings.Contains(last, oracleDisabledFeatures) {
		t.Fatalf("last --disable-features %q", last)
	}
	if _, err := Launch(Options{Exe: "/nonexistent/chromium", FakeVideo: "/nonexistent/clip.y4m"}); err == nil {
		t.Fatal("Launch with a missing fake capture file succeeded")
	}
}

func TestParseRoomReports(t *testing.T) {
	raw, err := os.ReadFile("testdata/room-report-chromium156.json")
	if err != nil {
		t.Fatal(err)
	}
	reps, err := ParseRoomReports(raw)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := reps["alice"]
	if !ok || !a.Ready || a.Page != "call" || !strings.Contains(a.UA, "HeadlessChrome/156") || len(a.Raw) == 0 {
		t.Fatalf("alice report %+v", a)
	}
	c, ok := a.Conns["bob"]
	if !ok {
		t.Fatal("alice has no conn to bob")
	}
	if c.ConnectionState != "connected" || c.ICEConnectionState != "connected" || c.SignalingState != "stable" {
		t.Fatalf("states %+v", c)
	}
	if c.SelectedPair == nil || c.SelectedPair.Local != "host" || c.SelectedPair.Protocol != "udp" || c.SelectedPair.RTTMs == nil {
		t.Fatalf("pair %+v", c.SelectedPair)
	}
	if got := c.InboundCodec("video"); got != "video/VP8" {
		t.Fatalf("video codec %q", got)
	}
	if got := c.InboundCodec("audio"); got != "audio/opus" {
		t.Fatalf("audio codec %q", got)
	}
	v := c.Inbound("video")
	if v.FramesDecoded != 514 || v.FramesReceived != 515 || v.Width != 640 || v.PacketsLost != 0 {
		t.Fatalf("inbound video %+v", v)
	}
	if c.DC == nil || c.DC.State != "open" || c.DC.RTTAvgMs == nil || *c.DC.RTTAvgMs != 1 || c.DC.Received != 51 {
		t.Fatalf("dc %+v", c.DC)
	}
	if c.Video == nil || c.Video.Frames != 330 || c.Video.Marker.Valid != 0 || c.Video.Marker.Invalid != 330 || c.Video.Marker.Last != -1 {
		t.Fatalf("video %+v", c.Video)
	}
	if c.Video.Marker.Loss() != 0 {
		t.Fatal("loss without markers")
	}
	if c.Audio == nil || c.Audio.DominantHz != 2000 || len(c.Audio.Top) != 4 || c.Audio.ContextState != "running" {
		t.Fatalf("audio %+v", c.Audio)
	}
	if c.Delta == nil || c.Delta.Seconds != 1 || len(c.Delta.Inbound) != 2 {
		t.Fatalf("delta %+v", c.Delta)
	}
	if d, ok := a.ConnectTime("bob"); !ok || d != 119*time.Millisecond {
		t.Fatalf("connect time %v %v", d, ok)
	}
	if _, ok := a.ConnectTime("carol"); ok {
		t.Fatal("connect time for an unknown peer")
	}
	// loopback.html: conns pc1 (sender) and pc2 (receiver).
	var loop Report
	for _, r := range reps {
		if r.Page == "loopback" {
			loop = r
		}
	}
	if loop.Conns["pc2"].Video == nil || loop.Conns["pc1"].Video != nil {
		t.Fatalf("loopback conns %+v", loop.Conns)
	}
}

func TestParseReportErrors(t *testing.T) {
	if _, err := ParseReport([]byte("{")); err == nil {
		t.Fatal("bad JSON accepted")
	}
	if _, err := ParseReport(make([]byte, MaxReportBytes+1)); err == nil {
		t.Fatal("oversized report accepted")
	}
	r, err := ParseReport([]byte(`{"ready":false}`))
	if err != nil || r.Ready {
		t.Fatalf("not-ready report %+v %v", r, err)
	}
	m := Marker{Valid: 98, Missing: 2}
	if m.Loss() != 0.02 {
		t.Fatalf("loss %v", m.Loss())
	}
}
