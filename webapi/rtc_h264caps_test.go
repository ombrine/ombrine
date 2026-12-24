package webapi_test

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc/pc"
	"browser/rtc/pc/pctest"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// zoomWebRTCCheck is Zoom's web client test for its WebRTC mode (from its
// js_media bundle, de-minified): without it Zoom runs its own WebAssembly
// codecs, which are far too slow in our interpreter. wmsc's codec
// preferences keep H.264 packetization-mode=1 plus rtx/red/flexfec.
const zoomWebRTCCheck = `
const recv = (RTCRtpReceiver.getCapabilities("video") || {}).codecs || [];
const send = (RTCRtpSender.getCapabilities("video") || {}).codecs || [];
const ok = recv.some(e => e.mimeType === "video/H264" && (e.sdpFmtpLine || "").indexOf("packetization-mode=1") !== -1) &&
  send.some(e => e.mimeType === "video/H264");
const out = [ok ? "webrtc" : "wasm"];
if (ok) {
  const prefs = recv.filter(e => e.mimeType === "video/rtx" || e.mimeType === "video/red" || e.mimeType.startsWith("video/flexfec") ||
    (e.mimeType === "video/H264" && (e.sdpFmtpLine || "").toLowerCase().includes("packetization-mode=1")));
  const p = new RTCPeerConnection();
  const tr = p.addTransceiver("video", {direction: "sendrecv"});
  tr.setCodecPreferences(prefs);
  const offer = await p.createOffer();
  const m = offer.sdp.split("\r\n").find(l => l.startsWith("m=video"));
  out.push(m.split(" ").slice(3).length > 0 ? "m=video ok" : "no codecs",
    /a=rtpmap:\d+ H264\/90000/.test(offer.sdp) ? "H264" : "noH264",
    /a=fmtp:\d+ .*packetization-mode=1/.test(offer.sdp) ? "pm1" : "nopm1",
    /a=rtpmap:\d+ VP8\/90000/.test(offer.sdp) ? "VP8" : "noVP8");
  p.close();
}
return out.join(" ");`

// TestRTCZoomH264Capability: with a hardware H.264 codec (faked by the
// page's codec probe), getCapabilities and offers list H.264
// packetization-mode=1 and Zoom's check picks its WebRTC mode; without
// it Zoom would pick its Wasm mode. The probe is per page (pc.Env.Codecs),
// as a per-site hardware video policy sets it.
func TestRTCZoomH264Capability(t *testing.T) {
	for _, tc := range []struct {
		name  string
		video []string
		want  string
	}{
		{"hardware H.264", []string{"vp8", "h264"}, "webrtc m=video ok H264 pm1 noVP8"},
		{"no H.264", []string{"vp8", "vp9", "av1"}, "wasm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
			ta, _, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 5 * time.Millisecond}, 1)
			env := &pc.Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true,
				Codecs: func(k mstream.Kind, send bool) []string {
					if k == mstream.Audio {
						return []string{"opus"}
					}
					return tc.video
				}}
			env.NewTransport = func(bool) (pc.Transport, error) { return ta, nil }
			e := webapitest.New(t, "<!doctype html><body>", webapitest.Options{
				URL:      "https://app.zoom.example/wc/",
				WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h, env: env} },
			})
			e.W.InstallRTCForTest()
			got := runAsyncTick(t, e, zoomWebRTCCheck, func() { clk.Advance(10 * time.Millisecond) })
			if got != tc.want {
				t.Errorf("got %q, want %q\nconsole: %s", got, tc.want, e.ConsoleText())
			}
		})
	}
}
