package chromium

import (
	"context"
	"math"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"browser/internal/rtctest/signal"
)

// TestChromiumCall runs a two-peer call.html call between two Chromium
// instances over the in-process signal server, with the pages' canvas and
// oscillator sources (fake=1), and checks the reports. Lab hosts only:
// skipped unless Chromium is found and BROWSER_RTC_CHROMIUM=1.
func TestChromiumCall(t *testing.T) {
	if os.Getenv("BROWSER_RTC_CHROMIUM") != "1" {
		t.Skip("set BROWSER_RTC_CHROMIUM=1 to run against Chromium")
	}
	if FindChromium() == "" {
		t.Skip("chromium not found")
	}
	srv := httptest.NewServer(signal.New(signal.Config{}).Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	opts := Options{DisableMDNS: true, TmpRoot: t.TempDir()}
	var peers []*Peer
	for _, id := range []string{"a", "b"} {
		b, err := Launch(opts)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		t.Logf("peer %s: %s", id, b.Version())
		p, err := b.OpenPeer(ctx, srv.URL+"/call.html?room=it&fake=1&codec=VP8&peer="+id)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		peers = append(peers, p)
	}
	start := time.Now()
	for i, p := range peers {
		remote := []string{"b", "a"}[i]
		if err := p.WaitFor(ctx, ReadyCondition(remote, true, 60, 20), 60*time.Second); err != nil {
			rep, _ := p.Report(ctx)
			t.Fatalf("peer %d: %v\nreport: %s", i, err, rep.Raw)
		}
	}
	t.Logf("both ready after %v", time.Since(start).Round(time.Millisecond))
	for i, p := range peers {
		self, remote := []string{"a", "b"}[i], []string{"b", "a"}[i]
		rep, err := p.Report(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c := rep.Conns[remote]
		ct, _ := rep.ConnectTime(remote)
		t.Logf("%s<-%s: connect %v, pair %s/%s %s, video %s %d frames (markers %d valid, %d missing, loss %.3f), audio %s %v Hz, dc rtt %.2f ms",
			self, remote, ct, c.SelectedPair.Local, c.SelectedPair.Remote, c.SelectedPair.Protocol,
			c.InboundCodec("video"), c.Video.Frames, c.Video.Marker.Valid, c.Video.Marker.Missing, c.Video.Marker.Loss(),
			c.InboundCodec("audio"), c.Audio.DominantHz, *c.DC.RTTAvgMs)
		if got := c.InboundCodec("video"); got != "video/VP8" {
			t.Errorf("%s: video codec %q", self, got)
		}
		if l := c.Video.Marker.Loss(); l > 0.2 {
			t.Errorf("%s: marker loss %.3f", self, l)
		}
		if math.Abs(c.Audio.DominantHz-440) > 20 {
			t.Errorf("%s: dominant audio frequency %v, want 440", self, c.Audio.DominantHz)
		}
		if c.SelectedPair == nil || c.SelectedPair.State != "succeeded" {
			t.Errorf("%s: selected pair %+v", self, c.SelectedPair)
		}
	}
}
