package webapi_test

import (
	"testing"
	"time"

	"browser/media/mstream"
	"browser/platform"
	"browser/platform/headless"
	"browser/rtc/pc"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// rtcCapHost is a capture host (every request granted) with WebRTC.
type rtcCapHost struct {
	*capHost
	env *pc.Env
}

func (h rtcCapHost) RTCEnv() *pc.Env { return h.env }

func newRTCCaptureEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	set, err := headless.NewCaptureSet(headless.CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(platform.SetCaptureBackend(set))
	e := webapitest.New(t, "<!doctype html><body>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			return rtcCapHost{capHost: &capHost{Host: h, set: set}, env: &pc.Env{}}
		},
	})
	e.W.InstallRTCForTest()
	return e
}

// h264Caps lists VP8 and H.264 (Constrained Baseline, packetization
// mode 1) like the Windows build with Media Foundation.
func h264Caps(k mstream.Kind, send bool) pc.RTPCapabilities {
	if k == mstream.Audio {
		return fakeCaps(k, send)
	}
	return pc.RTPCapabilities{Codecs: []pc.CodecCapability{
		{MimeType: "video/VP8", ClockRate: 90000},
		{MimeType: "video/H264", ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		{MimeType: "video/rtx", ClockRate: 90000},
	}}
}

// TestMediaCapabilitiesWebRTC: encodingInfo/decodingInfo for type
// "webrtc" agree with RTCRtpSender/RTCRtpReceiver.getCapabilities.
func TestMediaCapabilitiesWebRTC(t *testing.T) {
	e := newRTCEnv(t, newFakeHub())
	t.Cleanup(webapi.SetRTCCapabilitiesForTest(h264Caps))
	info := func(method, typ, ct string) string {
		kind := "video"
		if ct[:5] == "audio" {
			kind = "audio"
		}
		return runAsync(t, e, `const r = await navigator.mediaCapabilities.`+method+`({type: '`+typ+`', `+kind+
			`: {contentType: '`+ct+`', width: 1280, height: 720, bitrate: 1e6, framerate: 30, channels: 2, samplerate: 48000}});
return String(r.supported) + ' ' + String(r.smooth);`)
	}
	for _, c := range []struct{ method, typ, ct, want string }{
		{"encodingInfo", "webrtc", "video/VP8", "true true"},
		{"encodingInfo", "webrtc", "video/H264", "true true"},
		{"encodingInfo", "webrtc", "video/h264;profile-level-id=42e01f;packetization-mode=1", "true true"},
		{"encodingInfo", "webrtc", "video/H264;profile-level-id=42c01f;packetization-mode=1", "true true"}, // also Constrained Baseline
		{"encodingInfo", "webrtc", "video/H264;profile-level-id=640c1f;packetization-mode=1", "false false"},
		{"encodingInfo", "webrtc", "video/H264;packetization-mode=0;profile-level-id=42e01f", "false false"},
		{"encodingInfo", "webrtc", "video/AV1", "false false"},
		{"encodingInfo", "webrtc", "video/rtx", "false false"},
		{"encodingInfo", "webrtc", "audio/opus", "true true"},
		{"decodingInfo", "webrtc", "video/H264", "true true"},
	} {
		if got := info(c.method, c.typ, c.ct); got != c.want {
			t.Errorf("%s(%s, %s) = %q, want %q", c.method, c.typ, c.ct, got, c.want)
		}
	}
	if got := runAsync(t, e, `await navigator.mediaCapabilities.encodingInfo({type: 'file', video: {contentType: 'video/VP8'}}); return 'resolved';`); got != "ERR TypeError: Failed to execute 'encodingInfo' on 'MediaCapabilities': Failed to read the 'type' property from 'MediaEncodingConfiguration': The provided value 'file' is not a valid enum value of type MediaEncodingType." {
		t.Errorf("encodingInfo type file: %s", got)
	}
	// Chromium 156 rejects "record" too (MediaRecorder.isTypeSupported answers)
	if got := runAsync(t, e, `await navigator.mediaCapabilities.encodingInfo({type: 'record', video: {contentType: 'video/webm;codecs=vp8'}}); return 'resolved';`); got != "ERR TypeError: Failed to execute 'encodingInfo' on 'MediaCapabilities': Failed to read the 'type' property from 'MediaEncodingConfiguration': The provided value 'record' is not a valid enum value of type MediaEncodingType." {
		t.Errorf("encodingInfo type record: %s", got)
	}
	if got := runAsync(t, e, `await navigator.mediaCapabilities.decodingInfo({video: {contentType: 'video/VP8'}}); return 'resolved';`); got != "ERR TypeError: Failed to execute 'decodingInfo' on 'MediaCapabilities': Failed to read the 'type' property from 'MediaDecodingConfiguration': Required member is undefined." {
		t.Errorf("decodingInfo without type: %s", got)
	}
}

// TestMediaCapabilitiesWebRTCOff: without WebRTC nothing is supported for
// type "webrtc".
func TestMediaCapabilitiesWebRTCOff(t *testing.T) {
	e, _ := newCaptureEnv(t, "")
	if got := runAsync(t, e, `const r = await navigator.mediaCapabilities.encodingInfo({type: 'webrtc', video: {contentType: 'video/VP8', width: 640, height: 480, bitrate: 1e6, framerate: 30}}); return String(r.supported);`); got != "false" {
		t.Errorf("encodingInfo without WebRTC: %s", got)
	}
}

// statsReportJS exposes a core report to script as window.__rep.
func statsReportJS(t *testing.T, w *webapi.Window, r pc.Report) {
	t.Helper()
	rt := w.Runtime()
	if err := rt.Global().Set(rt, "__rep", w.NewStatsReportForTest(r)); err != nil {
		t.Fatal(err)
	}
}

// TestStatsHardwareMembers: encoder/decoderImplementation and
// powerEfficient* reach script only when capture was granted
// ("exposing hardware is allowed"); currentRoundTripTime 0 is kept.
func TestStatsHardwareMembers(t *testing.T) {
	now := time.Now()
	rep := pc.Report{Stats: []pc.Stats{
		{ID: "OT1", Type: "outbound-rtp", Timestamp: now, Fields: map[string]any{"ssrc": uint32(1), "kind": "video",
			"frameWidth": 1280, "frameHeight": 720, "encoderImplementation": "mediafoundation", "powerEfficientEncoder": true}},
		{ID: "IT2", Type: "inbound-rtp", Timestamp: now, Fields: map[string]any{"ssrc": uint32(2), "kind": "video",
			"decoderImplementation": "mediafoundation", "powerEfficientDecoder": false}},
		{ID: "CP", Type: "candidate-pair", Timestamp: now, Fields: map[string]any{"state": "succeeded",
			"currentRoundTripTime": 0.0, "totalRoundTripTime": 0.0}},
	}}
	q := `[__rep.get('OT1').frameWidth, __rep.get('OT1').encoderImplementation, __rep.get('OT1').powerEfficientEncoder,
 __rep.get('IT2').decoderImplementation, __rep.get('IT2').powerEfficientDecoder, __rep.get('CP').currentRoundTripTime].join()`

	e := newRTCEnv(t, newFakeHub()) // no capture host: camera/microphone not granted
	statsReportJS(t, e.W, rep)
	e.Expect(q, "1280,,,,,0")

	g := newRTCCaptureEnv(t) // capture granted
	statsReportJS(t, g.W, rep)
	g.Expect(q, "1280,mediafoundation,true,mediafoundation,false,0")
}
