package webapi_test

import (
	"testing"
	"time"

	"browser/netload"
	"browser/rtc/pc"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// TestRTCScriptTransformWorker: RTCRtpScriptTransform reaches its worker
// as an rtctransform event (Discord's DAVE and Jitsi's E2EE set it up
// this way), the transformer carries the options (ports transfer), and
// the transform attribute of senders and receivers follows the spec's
// one-owner rule. The media path itself is tested in rtc/pc
// (TestEncodedTransform*).
func TestRTCScriptTransformWorker(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/xw.js": js + "\n" + `
onrtctransform = e => {
  const t = e.transformer;
  postMessage(["event", e.constructor.name, t.constructor.name, t.options.operation,
    t.readable instanceof ReadableStream, t.writable instanceof WritableStream,
    typeof RTCEncodedAudioFrame, typeof RTCEncodedVideoFrame, self.RTCTransformEvent === e.constructor,
    typeof t.generateKeyFrame, typeof t.sendKeyFrameRequest].join(" "));
  t.options.port.postMessage("via port");
};
postMessage("ready " + ("onrtctransform" in self) + " " + typeof RTCRtpScriptTransform);
`,
	})
	hub := newFakeHub()
	t.Cleanup(webapi.SetRTCBackendForTest(hub.newPeer))
	t.Cleanup(webapi.SetRTCCapabilitiesForTest(fakeCaps))
	e := webapitest.New(t, "<!doctype html><body>", webapitest.Options{
		URL: s.URL + "/page", Loader: netload.NewLoader(),
		WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h, env: &pc.Env{}} },
	})
	t.Cleanup(e.W.Close)
	e.W.InstallRTCForTest()
	e.Expect(`["transform" in RTCRtpSender.prototype, "transform" in RTCRtpReceiver.prototype,
  "createEncodedStreams" in RTCRtpSender.prototype, typeof RTCRtpScriptTransform,
  "setMetadata" in RTCEncodedVideoFrame.prototype,
  typeof RTCEncodedVideoFrame, typeof RTCEncodedAudioFrame, typeof RTCRtpScriptTransformer].join(" ")`,
		"true true false function false function function undefined")
	e.Run(`var log = []; var w = new Worker("/xw.js");
w.onmessage = ev => log.push(ev.data);
var mc = new MessageChannel(); mc.port1.onmessage = ev => log.push(ev.data);
var xf = new RTCRtpScriptTransform(w, {operation: 1, port: mc.port2}, [mc.port2]);`)
	got := waitLog(t, e, 3)
	want := "ready true undefined,event RTCTransformEvent RTCRtpScriptTransformer 1 true true function function true function function,via port"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	e.Expect(`(() => {
  const p = new RTCPeerConnection({encodedInsertableStreams: true});
  const tr = p.addTransceiver("audio", {direction: "recvonly"});
  const out = [tr.sender.transform === null];
  tr.sender.transform = xf;
  out.push(tr.sender.transform === xf);
  try { tr.receiver.transform = xf; out.push("no error"); } catch (err) { out.push(err.name); }
  try { tr.sender.transform = {}; out.push("no error"); } catch (err) { out.push(err.name); }
  tr.sender.transform = null;
  out.push(tr.sender.transform === null);
  tr.receiver.transform = xf;
  out.push(tr.receiver.transform === xf);
  try { new RTCRtpScriptTransform({}); out.push("no error"); } catch (err) { out.push(err.name); }
  p.close();
  return out.join(" ");
})()`, "true true InvalidStateError TypeError true true TypeError")
	_ = time.Second
}
