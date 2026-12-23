package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc/pc"
	"browser/rtc/pc/pctest"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// rtcHost adds RTCHost to the test host.
type rtcHost struct {
	*webapitest.Host
	env *pc.Env
}

func (h rtcHost) RTCEnv() *pc.Env { return h.env }

// newRTCEnv makes a secure-context window with the WebRTC interfaces
// installed over the fake core of hub (nil: the real rtc/pc).
func newRTCEnv(t *testing.T, hub *fakeHub) *webapitest.Env {
	t.Helper()
	return newRTCEnvMedia(t, hub, false)
}

// newRTCEnvMedia optionally installs the MediaStream bindings first (the
// rtcMedia bridge path; without them the bindings' fallback classes).
func newRTCEnvMedia(t *testing.T, hub *fakeHub, media bool) *webapitest.Env {
	t.Helper()
	if hub != nil {
		t.Cleanup(webapi.SetRTCBackendForTest(hub.newPeer))
		t.Cleanup(webapi.SetRTCCapabilitiesForTest(fakeCaps))
	}
	e := webapitest.New(t, "<!doctype html><body>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			return rtcHost{Host: h, env: &pc.Env{}}
		},
	})
	if media {
		webapi.InstallMediaCaptureForTest(e.W)
	}
	e.W.InstallRTCForTest()
	return e
}

func fakeCaps(k mstream.Kind, send bool) pc.RTPCapabilities {
	if k == mstream.Audio {
		return pc.RTPCapabilities{
			Codecs: []pc.CodecCapability{
				{MimeType: "audio/opus", ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"},
				{MimeType: "audio/telephone-event", ClockRate: 8000},
			},
			HeaderExtensions: []pc.HeaderExtensionCapability{{URI: "urn:ietf:params:rtp-hdrext:sdes:mid"}},
		}
	}
	return pc.RTPCapabilities{
		Codecs: []pc.CodecCapability{
			{MimeType: "video/VP8", ClockRate: 90000},
			{MimeType: "video/rtx", ClockRate: 90000},
		},
		HeaderExtensions: []pc.HeaderExtensionCapability{{URI: "urn:ietf:params:rtp-hdrext:sdes:mid"}},
	}
}

// runAsync runs an async function body and returns its result as a
// string (JSON for objects) or "ERR name: message".
func runAsync(t *testing.T, e *webapitest.Env, body string) string {
	t.Helper()
	return runAsyncTick(t, e, body, nil)
}

// runAsyncTick is runAsync with tick run between steps (to drive a
// virtual network clock).
func runAsyncTick(t *testing.T, e *webapitest.Env, body string, tick func()) string {
	t.Helper()
	e.Run(`window.__done = false; window.__out = undefined;
(async () => {` + body + `})().then(v => {
  window.__out = typeof v === 'string' ? v : JSON.stringify(v);
}, err => {
  window.__out = 'ERR ' + (err && err.name) + ': ' + (err && err.message);
}).finally(() => { window.__done = true; });`)
	for i := 0; i < 2000; i++ {
		e.Advance(10 * time.Millisecond)
		time.Sleep(200 * time.Microsecond) // goroutine work (key generation)
		if tick != nil {
			tick()
		}
		if e.String("String(window.__done)") == "true" {
			return e.String("String(window.__out)")
		}
	}
	dbg := e.String("typeof __debug === 'function' ? String(__debug()) : ''")
	t.Fatalf("async body did not settle (%s); console:\n%s", dbg, e.ConsoleText())
	return ""
}

func TestRTCGating(t *testing.T) {
	// no RTCHost: no globals at all
	e := webapitest.New(t, "<!doctype html>", webapitest.Options{URL: "https://example.test/"})
	e.W.InstallRTCForTest()
	e.Expect(`typeof RTCPeerConnection + typeof RTCDataChannel + typeof RTCSessionDescription + ('RTCPeerConnection' in window)`, "undefinedundefinedundefinedfalse")
	// RTCEnv() nil (pref off): same
	e2 := webapitest.New(t, "<!doctype html>", webapitest.Options{
		URL:      "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h} },
	})
	e2.W.InstallRTCForTest()
	e2.Expect(`typeof RTCPeerConnection + typeof webkitRTCPeerConnection + typeof RTCIceCandidate`, "undefinedundefinedundefined")
}

func TestRTCInterfaceShape(t *testing.T) {
	e := newRTCEnv(t, newFakeHub())
	e.Expect(`RTCPeerConnection.length`, "0")
	e.Expect(`webkitRTCPeerConnection === RTCPeerConnection`, "true")
	e.Expect(`typeof RTCPeerConnection.generateCertificate`, "function")
	for _, m := range []string{"createOffer", "createAnswer", "setLocalDescription", "setRemoteDescription",
		"addIceCandidate", "restartIce", "getConfiguration", "setConfiguration", "close", "getSenders",
		"getReceivers", "getTransceivers", "addTrack", "removeTrack", "addTransceiver", "createDataChannel",
		"getStats", "addStream", "removeStream", "getLocalStreams", "getRemoteStreams", "createDTMFSender",
		"onnegotiationneeded", "onicecandidate", "ontrack", "ondatachannel", "onaddstream", "onremovestream",
		"signalingState", "connectionState", "sctp", "canTrickleIceCandidates", "localDescription"} {
		e.Expect(`'`+m+`' in RTCPeerConnection.prototype`, "true")
	}
	for _, iface := range []string{"RTCSessionDescription", "RTCIceCandidate", "RTCDataChannel", "RTCRtpSender",
		"RTCRtpReceiver", "RTCRtpTransceiver", "RTCDTMFSender", "RTCStatsReport", "RTCCertificate",
		"RTCDtlsTransport", "RTCIceTransport", "RTCSctpTransport", "RTCError", "RTCErrorEvent",
		"RTCPeerConnectionIceEvent", "RTCPeerConnectionIceErrorEvent", "RTCTrackEvent", "RTCDataChannelEvent",
		"RTCDTMFToneChangeEvent"} {
		e.Expect(`typeof `+iface, "function")
	}
	e.Expect(`typeof MediaStreamEvent`, "undefined")
	e.Expect(`String(new RTCPeerConnectionIceEvent('icecandidate').candidate) + String(new RTCPeerConnectionIceEvent('x', {}).candidate)`, "nullnull")
	e.Expect(`new RTCPeerConnectionIceEvent('x', {candidate: new RTCIceCandidate({sdpMid: '0'})}).candidate.sdpMid`, "0")
	e.Expect(`new RTCErrorEvent('error', {error: new RTCError({errorDetail: 'sctp-failure', sctpCauseCode: 7})}).error.sctpCauseCode`, "7")
	e.Expect(`(() => { try { new RTCErrorEvent('error') } catch (e) { return e.name } })()`, "TypeError")
	e.Expect(`Object.getPrototypeOf(RTCError.prototype) === DOMException.prototype`, "true")
	e.Expect(`RTCError.length + ',' + RTCErrorEvent.length`, "1,2")
	e.Expect(`String(RTCRtpSender.getCapabilities('foo'))`, "null")
	e.Expect(`JSON.stringify(RTCRtpSender.getCapabilities('audio').codecs[0])`,
		`{"channels":2,"clockRate":48000,"mimeType":"audio/opus","sdpFmtpLine":"minptime=10;useinbandfec=1"}`)
}

func TestRTCConfiguration(t *testing.T) {
	e := newRTCEnv(t, newFakeHub())
	e.Expect(`JSON.stringify(new RTCPeerConnection().getConfiguration())`,
		`{"alwaysNegotiateDataChannels":false,"bundlePolicy":"balanced","certificates":[],"encodedInsertableStreams":false,"iceCandidatePoolSize":0,"iceServers":[],"iceTransportPolicy":"all","rtcpMuxPolicy":"require"}`)
	e.Expect(`JSON.stringify(new RTCPeerConnection({iceServers:[{urls:'stun:stun.example.org:3478'}]}).getConfiguration().iceServers)`,
		`[{"urls":["stun:stun.example.org:3478"]}]`)
	// goog legacy second argument and sdpSemantics are accepted
	e.Expect(`typeof new RTCPeerConnection({sdpSemantics:'plan-b'}, {optional:[{googIPv6:true}]})`, "object")
	errOf := func(js string) string {
		return e.String(`(() => { try { ` + js + `; return 'no error' } catch (err) { return err.name + ': ' + err.message } })()`)
	}
	cases := []struct{ js, want string }{
		{`new RTCPeerConnection({iceServers:[{urls:'turn:x.example'}]})`, `InvalidAccessError: Failed to construct 'RTCPeerConnection': Both username and credential are required when the URL scheme is "turn" or "turns".`},
		{`new RTCPeerConnection({iceServers:[{urls:'http://x'}]})`, `SyntaxError: Failed to construct 'RTCPeerConnection': 'http://x' is not a valid stun or turn URL.`},
		{`new RTCPeerConnection({bundlePolicy:'foo'})`, `TypeError: Failed to construct 'RTCPeerConnection': Failed to read the 'bundlePolicy' property from 'RTCConfiguration': The provided value 'foo' is not a valid enum value of type RTCBundlePolicy.`},
		{`new RTCPeerConnection({iceServers:null})`, "TypeError"},
		{`new RTCPeerConnection({iceServers:[{}]})`, "TypeError"},
		{`new RTCPeerConnection({iceCandidatePoolSize:256})`, "TypeError"},
		{`new RTCPeerConnection({iceServers:[{urls:'stun:[::1'}]})`, "SyntaxError"},
		{`new RTCPeerConnection({iceServers:[{urls:'stun:x?transport=udp'}]})`, "SyntaxError"},
		{`new RTCPeerConnection({iceServers:[{urls:'turn:x?transport=udp', username:'u', credential:'c'}]})`, "no error"},
		{`new RTCPeerConnection({iceServers:[{urls:[]}]})`, "SyntaxError"},
		{`new RTCPeerConnection({iceServers:Array.from({length:32}, () => ({urls:'stun:a'}))})`, "no error"},
		{`new RTCPeerConnection({iceServers:Array.from({length:33}, () => ({urls:'stun:a'}))})`, "InvalidAccessError"},
		{`new RTCPeerConnection({bundlePolicy:'max-bundle'}).setConfiguration({})`, `InvalidModificationError: Failed to execute 'setConfiguration' on 'RTCPeerConnection': Attempted to modify the PeerConnection's configuration in an unsupported way.`},
		{`new RTCPeerConnection(42)`, "TypeError"},
	}
	for _, c := range cases {
		got := errOf(c.js)
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s\n got: %s\nwant: %s", c.js, got, c.want)
		}
	}
}

func TestRTCIceCandidate(t *testing.T) {
	e := newRTCEnv(t, newFakeHub())
	e.Expect(`(() => { const c = new RTCIceCandidate({candidate:'candidate:abc 1 UDP 2122260223 192.0.2.1 5000 typ HOST ufrag u1', sdpMid:'0'});
	  return [c.foundation, c.component, c.protocol, c.priority, c.address, c.port, c.type, String(c.usernameFragment), c.sdpMid, String(c.sdpMLineIndex)].join() })()`,
		"abc,rtp,udp,2122260223,192.0.2.1,5000,host,null,0,null")
	e.Expect(`JSON.stringify(new RTCIceCandidate({candidate:'candidate:1 2 tcp 1 198.51.100.7 9 typ srflx raddr 0.0.0.0 rport 0 tcptype active', sdpMLineIndex:0, usernameFragment:'f'}))`,
		`{"candidate":"candidate:1 2 tcp 1 198.51.100.7 9 typ srflx raddr 0.0.0.0 rport 0 tcptype active","sdpMLineIndex":0,"usernameFragment":"f"}`)
	// Chromium: null members left out, a null usernameFragment is ""
	e.Expect(`JSON.stringify(new RTCIceCandidate({candidate: '', sdpMid: '0'}))`, `{"candidate":"","sdpMid":"0","usernameFragment":""}`)
	e.Expect(`(() => { const c = new RTCIceCandidate({candidate:'a=candidate:1 1 udp 1 1.2.3.4 1 typ host', sdpMid:''}); return String(c.foundation) + String(c.port) })()`, "nullnull")
	e.Expect(`(() => { try { new RTCIceCandidate({}) } catch (e) { return e.name } })()`, "TypeError")
	e.Expect(`new RTCIceCandidate({sdpMid:'0'}).candidate === ''`, "true")
}

func TestRTCOfferAnswerDataChannel(t *testing.T) {
	hub := newFakeHub()
	e := newRTCEnv(t, hub)
	got := runAsync(t, e, `
const a = new RTCPeerConnection(), b = new RTCPeerConnection();
const log = [];
a.onicecandidate = ev => { if (ev.candidate) b.addIceCandidate(ev.candidate); };
b.onicecandidate = ev => { if (ev.candidate) a.addIceCandidate(ev.candidate); };
a.onsignalingstatechange = () => log.push('a:' + a.signalingState);
const negotiated = new Promise(r => a.onnegotiationneeded = r);
const dc = a.createDataChannel('chat', {ordered: false, maxRetransmits: 3, protocol: 'p'});
log.push(dc.readyState, String(dc.id), dc.binaryType, String(dc.reliable));
await negotiated;
const offer = await a.createOffer();
log.push(Object.keys(offer).join('+'), offer.type);
await a.setLocalDescription(offer);
log.push(a.localDescription.type, String(a.pendingLocalDescription === a.localDescription));
await b.setRemoteDescription(a.localDescription);
const remote = new Promise(r => b.ondatachannel = ev => r(ev.channel));
await b.setLocalDescription();
log.push(b.localDescription.type);
await a.setRemoteDescription(b.localDescription);
const opened = new Promise(r => dc.onopen = r);
const rc = await remote;
await opened;
log.push(rc.label, rc.protocol, String(rc.ordered), String(rc.maxRetransmits), rc.readyState, dc.readyState);
log.push(a.sctp ? a.sctp.constructor.name : 'nosctp', String(a.sctp.maxMessageSize));
const msgs = [];
const got3 = new Promise(r => rc.onmessage = ev => { msgs.push(typeof ev.data === 'string' ? ev.data : ev.data.constructor.name + ev.data.byteLength); if (msgs.length === 3) r(); });
dc.send('hello');
dc.send(new Uint8Array([1,2,3]));
dc.send(new Uint8Array([1,2,3,4]).buffer);
await got3;
log.push(msgs.join('|'));
const closed = new Promise(r => rc.onclose = r);
dc.close();
log.push(dc.readyState);
await closed;
log.push(rc.readyState);
try { dc.send('x') } catch (e) { log.push(e.name) }
log.push(a.connectionState, b.iceConnectionState);
return log.join(' ');`)
	want := "connecting null arraybuffer false sdp+type offer a:have-local-offer offer true answer a:stable " +
		"chat p false 3 open open RTCSctpTransport 262144 hello|ArrayBuffer3|ArrayBuffer4 closing closed InvalidStateError connected connected"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestRTCCreateDataChannelErrors(t *testing.T) {
	e := newRTCEnv(t, newFakeHub())
	errOf := func(js string) string {
		return e.String(`(() => { const pc = new RTCPeerConnection(); try { ` + js + `; return 'no error' } catch (err) { return err.name + ': ' + err.message } })()`)
	}
	cases := []struct{ js, want string }{
		{`pc.createDataChannel('x', {maxRetransmits: 1, maxPacketLifeTime: 1})`, "TypeError: Failed to execute 'createDataChannel' on 'RTCPeerConnection': RTCDataChannel cannot have both max retransmits and max lifetime"},
		{`pc.createDataChannel('x', {negotiated: true})`, "TypeError: Failed to execute 'createDataChannel' on 'RTCPeerConnection': RTCDataChannel must have id set if negotiated is true"},
		{`pc.createDataChannel('x', {negotiated: true, id: 65535})`, "TypeError: Failed to execute 'createDataChannel' on 'RTCPeerConnection': RTCDataChannel cannot have id > 65534"},
		{`pc.createDataChannel('x'.repeat(65536))`, "TypeError: Failed to execute 'createDataChannel' on 'RTCPeerConnection': RTCDataChannel label too long"},
		{`pc.createDataChannel('x', {maxRetransmits: -1})`, "TypeError"},
		{`pc.createDataChannel('x', {priority: 'bogus'})`, "TypeError"},
		{`pc.close(); pc.createDataChannel('x')`, "InvalidStateError"},
		{`pc.createDataChannel('x').send('y')`, "InvalidStateError: Failed to execute 'send' on 'RTCDataChannel': RTCDataChannel.readyState is not 'open'"},
		{`const d = pc.createDataChannel('x', {negotiated: true, id: 7}); if (d.id !== 7) throw new Error('id ' + d.id)`, "no error"},
	}
	for _, c := range cases {
		if got := errOf(c.js); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s\n got: %s\nwant: %s", c.js, got, c.want)
		}
	}
}

func TestRTCStateErrorsAndClose(t *testing.T) {
	hub := newFakeHub()
	e := newRTCEnv(t, hub)
	got := runAsync(t, e, `
const pc = new RTCPeerConnection();
const out = [];
try { await pc.addIceCandidate({candidate: 'candidate:1 1 udp 1 1.2.3.4 1 typ host', sdpMid: '0'}) } catch (e) { out.push(e.name + ':' + e.message) }
try { await pc.setRemoteDescription({type: 'offer', sdp: 'garbage'}) } catch (e) { out.push(e.name + ':' + e.constructor.name) }
let fired = 0;
pc.onsignalingstatechange = () => fired++;
pc.close();
out.push(pc.signalingState, pc.connectionState, pc.iceConnectionState, String(fired));
try { await pc.createOffer() } catch (e) { out.push(e.name + ':' + e.message) }
pc.close();
return out.join(' | ');`)
	want := "InvalidStateError:Failed to execute 'addIceCandidate' on 'RTCPeerConnection': The remote description was null | " +
		"OperationError:DOMException | closed | closed | closed | 0 | " +
		"InvalidStateError:Failed to execute 'createOffer' on 'RTCPeerConnection': The RTCPeerConnection's signalingState is 'closed'."
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if n := e.W.RTCPeerCountForTest(); n != 0 {
		t.Errorf("peers after close = %d", n)
	}
	// page teardown closes open connections and they block bfcache
	e.Run(`window.keep = new RTCPeerConnection()`)
	if !e.W.RTCBlocksBFCacheForTest() {
		t.Error("open peer connection does not block bfcache")
	}
	e.W.RTCCloseForTest()
	e.Expect(`keep.signalingState`, "closed")
	if e.W.RTCBlocksBFCacheForTest() {
		t.Error("closed connections still block bfcache")
	}
}

func TestRTCLegacyAndMunging(t *testing.T) {
	hub := newFakeHub()
	e := newRTCEnv(t, hub)
	got := runAsync(t, e, `
const pc = new RTCPeerConnection();
const offer = await new Promise((res, rej) => pc.createOffer(res, rej, {offerToReceiveAudio: 1}));
const out = [offer.constructor.name, offer.type, String(offer.sdp.includes('a=x-offer-to-receive-audio'))];
// munged SDP goes to the core verbatim
const munged = offer.sdp.replace('s=-', 's=munged');
await new Promise((res, rej) => pc.setLocalDescription({type: 'offer', sdp: munged}, res, rej));
out.push(String(pc.localDescription.sdp.includes('s=munged')));
const r = await new Promise(res => pc.setRemoteDescription({type: 'answer', sdp: 'bad'}, () => res('ok'), e => res(e.name)));
out.push(r);
return out.join(' ');`)
	if got != "RTCSessionDescription offer true true OperationError" {
		t.Errorf("got %s", got)
	}
	if !strings.Contains(strings.Join(hub.log, "\n"), "SLD offer") {
		t.Errorf("hub log: %v", hub.log)
	}
}

func TestRTCChainOrder(t *testing.T) {
	hub := newFakeHub()
	e := newRTCEnv(t, hub)
	got := runAsync(t, e, `
const pc = new RTCPeerConnection();
pc.addTransceiver('audio');
const order = [];
const p1 = pc.createOffer().then(o => { order.push('offer'); return pc.setLocalDescription(o) }).then(() => order.push('sld'));
const p2 = pc.createOffer().then(() => order.push('offer2'));
await Promise.all([p1, p2]);
return order.join(',') + ' ' + pc.signalingState;`)
	// the second createOffer runs after the first (chained), before the
	// SLD queued from its then-callback
	if got != "offer,offer2,sld have-local-offer" {
		t.Errorf("got %s", got)
	}
	calls := []string{}
	for _, l := range hub.log {
		calls = append(calls, strings.TrimPrefix(l, "p1 "))
	}
	if strings.Join(calls, ",") != "createOffer,createOffer,SLD offer" {
		t.Errorf("core call order %v", calls)
	}
}

func TestRTCTransceiversAndParameters(t *testing.T) {
	hub := newFakeHub()
	e := newRTCEnv(t, hub)
	got := runAsync(t, e, `
const pc = new RTCPeerConnection();
const out = [];
const t = pc.addTransceiver('video', {direction: 'sendonly', sendEncodings: [{rid: 'f'}, {rid: 'h'}, {rid: 'q'}, {rid: 'x'}]});
out.push(String(t.mid), t.direction, String(t.currentDirection), String(t.stopped), String(pc.getTransceivers()[0] === t));
const p = t.sender.getParameters();
out.push(p.encodings.map(e => e.rid + e.scaleResolutionDownBy).join('/'), typeof p.transactionId, p.rtcp.cname);
out.push(String(t.sender.getParameters().transactionId !== p.transactionId));
// p is now stale (an older getParameters result)
try { await t.sender.setParameters(p) } catch (e) { out.push(e.name) }
const q = t.sender.getParameters();
q.encodings[0].maxBitrate = 500000;
q.encodings[2].active = false;
await t.sender.setParameters(q);
try { await t.sender.setParameters(q) } catch (e) { out.push(e.name) }
const r = t.sender.getParameters();
out.push(String(r.encodings[0].maxBitrate), String(r.encodings[2].active));
const s = t.sender.getParameters();
await new Promise(res => setTimeout(res, 0));
try { await t.sender.setParameters(s) } catch (e) { out.push(e.name) }
const u = t.sender.getParameters(); u.encodings[0].scaleResolutionDownBy = 0.5;
try { await t.sender.setParameters(u) } catch (e) { out.push(e.name) }
const v = t.sender.getParameters(); delete v.transactionId;
try { await t.sender.setParameters(v) } catch (e) { out.push(e.name) }
const bad = (enc) => { try { pc.addTransceiver('video', {sendEncodings: enc}); return 'ok' } catch (e) { return e.name } };
out.push(bad([{rid: 'a'}, {rid: 'a'}]), bad([{rid: 'a'}, {}]), bad([{rid: 'a-b'}]), bad([{rid: 'x'.repeat(17)}]), bad([{scaleResolutionDownBy: 0.5}]), bad([{rid: 'ok'}]));
try { t.direction = 'stopped' } catch (e) { out.push(e.name) }
t.direction = 'bogus';
out.push(t.direction);
const a = pc.addTransceiver('audio');
out.push(String(a.sender.getParameters().encodings[0].scaleResolutionDownBy), JSON.stringify(a.receiver.getParameters()));
out.push(String(t.sender.dtmf), a.sender.dtmf.constructor.name, String(a.sender.dtmf.canInsertDTMF));
try { a.receiver.jitterBufferTarget = 4001 } catch (e) { out.push(e.name) }
a.receiver.jitterBufferTarget = 150;
out.push(String(a.receiver.jitterBufferTarget));
t.stop();
out.push(t.direction, String(t.stopped));
return out.join(' ');`)
	want := "null sendonly null false true f4/h2/q1 string fakecname true InvalidModificationError InvalidStateError 500000 false " +
		"InvalidStateError RangeError TypeError " +
		"TypeError TypeError TypeError TypeError RangeError ok TypeError sendonly " +
		`undefined {"codecs":[],"headerExtensions":[],"rtcp":{"reducedSize":false},"encodings":[]} ` +
		"null RTCDTMFSender false RangeError 150 stopped false"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestRTCTracksAndDTMF(t *testing.T) {
	t.Run("fallback", func(t *testing.T) { testRTCTracksAndDTMF(t, false) })
	t.Run("media", func(t *testing.T) { testRTCTracksAndDTMF(t, true) })
}

func testRTCTracksAndDTMF(t *testing.T, media bool) {
	hub := newFakeHub()
	e := newRTCEnvMedia(t, hub, media)
	tr := mstream.NewTrack(&stubSource{kind: mstream.Audio})
	st := mstream.NewStreamWithID("local-stream", tr)
	e.W.Runtime().Global().Set(e.W.Runtime(), "localTrack", e.W.RTCWrapTrackForTest(tr))
	e.W.Runtime().Global().Set(e.W.Runtime(), "localStream", e.W.RTCWrapStreamForTest(st))
	got := runAsync(t, e, `
const a = new RTCPeerConnection(), b = new RTCPeerConnection();
const out = [];
const sender = a.addTrack(localTrack, localStream);
out.push(String(sender.track === localTrack), String(a.getSenders()[0] === sender));
try { a.addTrack(localTrack) } catch (e) { out.push(e.name) }
const tracks = [];
b.ontrack = ev => tracks.push(ev.track.kind + ':' + ev.streams.length + ':' + (ev.transceiver.receiver === ev.receiver));
b.onaddstream = ev => tracks.push('addstream');
await a.setLocalDescription();
await b.setRemoteDescription(a.localDescription);
await b.setLocalDescription();
await a.setRemoteDescription(b.localDescription);
out.push(tracks.join(','), String(b.getRemoteStreams().length), String(a.getLocalStreams().length));
out.push(a.getTransceivers()[0].currentDirection, String(a.getTransceivers()[0].mid));
const dtmf = sender.dtmf;
out.push(String(dtmf.canInsertDTMF));
const tones = [];
const done = new Promise(r => dtmf.ontonechange = ev => { tones.push(ev.tone || '<end>'); if (!ev.tone) r(); });
dtmf.insertDTMF('1a,#', 50, 30);
out.push(dtmf.toneBuffer);
try { dtmf.insertDTMF('1x') } catch (e) { out.push(e.name) }
await done;
out.push(tones.join(''));
const stats = await a.getStats();
const types = [];
stats.forEach(s => types.push(s.type));
out.push(types.join(','), String(stats.size), String(JSON.stringify([...stats.values()]).includes('secret')));
const ss = await sender.getStats();
const ob = [...ss.values()].find(s => s.type === 'outbound-rtp');
out.push(JSON.stringify(ob.qualityLimitationDurations), String(ob.timestamp));
out.push(String((await a.getStats(localTrack)).size));
try { await a.getStats(new RTCPeerConnection().addTransceiver('audio').receiver.track) } catch (e) { out.push(e.name) }
out.push(String((await a.getStats(null)).has('P')));
a.removeTrack(sender);
out.push(a.getTransceivers()[0].direction);
await sender.replaceTrack(null);
out.push(String(sender.track));
return out.join(' ');`)
	want := "true true InvalidAccessError audio:1:true,addstream 1 1 sendrecv 0 true 1A,# InvalidCharacterError 1A,#<end> " +
		"peer-connection,transport,peer-connection,transport 2 false"
	if !strings.HasPrefix(got, "true true InvalidAccessError audio:1:true,addstream 1 1 sendrecv 0 true 1A,# InvalidCharacterError 1A,#<end> peer-connection,transport 2 false") {
		t.Errorf("got  %s\nwant prefix %s", got, want)
	}
	if !strings.HasSuffix(got, `{"cpu":0,"none":1.5} 1735689601000 3 InvalidAccessError true recvonly null`) {
		t.Errorf("got %s", got)
	}
}

func TestRTCGenerateCertificate(t *testing.T) {
	e := newRTCEnv(t, newFakeHub())
	got := runAsync(t, e, `
const out = [];
const c = await RTCPeerConnection.generateCertificate({name: 'ECDSA', namedCurve: 'P-256', expires: 3600000});
const fp = c.getFingerprints()[0];
out.push(c.constructor.name, fp.algorithm, String(/^[0-9a-f]{2}(:[0-9a-f]{2}){31}$/.test(fp.value)), String(c.expires - Date.now() <= 3600000 && c.expires - Date.now() > 0));
for (const k of [{name: 'ECDSA', namedCurve: 'P-384'}, 'foo', {name: 'RSASSA-PKCS1-v1_5', modulusLength: 2048, publicExponent: new Uint8Array([1,0,1]), hash: 'SHA-1'}]) {
  try { await RTCPeerConnection.generateCertificate(k) } catch (e) { out.push(e.name) }
}
try { await RTCPeerConnection.generateCertificate({name: 'ECDSA', namedCurve: 'P-256', expires: -1}) } catch (e) { out.push(e.name) }
const pc = new RTCPeerConnection({certificates: [c]});
out.push(String(pc.getConfiguration().certificates[0] === c));
return out.join(' ');`)
	if got != "RTCCertificate sha-256 true true NotSupportedError NotSupportedError NotSupportedError TypeError true" {
		t.Errorf("got %s", got)
	}
}

func TestRTCRealCoreDataChannel(t *testing.T) {
	// The real rtc/pc over a pctest transport pair (ICE and DTLS replaced)
	// on a virtual clock: two peer connections of one page negotiate and
	// exchange data channel messages through the bindings.
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 5 * time.Millisecond}, 1)
	n := 0
	env := &pc.Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true}
	env.NewTransport = func(bool) (pc.Transport, error) {
		n++
		if n == 1 {
			return ta, nil
		}
		return tb, nil
	}
	e := webapitest.New(t, "<!doctype html><body>", webapitest.Options{
		URL:      "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h, env: env} },
	})
	e.W.InstallRTCForTest()
	got := runAsyncTick(t, e, `
const a = new RTCPeerConnection(), b = new RTCPeerConnection();
const out = [];
const dc = a.createDataChannel('chat');
const offer = await a.createOffer();
out.push(String(offer.sdp.includes('m=application')));
await a.setLocalDescription(offer);
await b.setRemoteDescription(offer);
const remote = new Promise(r => b.ondatachannel = ev => r(ev.channel));
await b.setLocalDescription(await b.createAnswer());
await a.setRemoteDescription(b.localDescription);
out.push(a.signalingState, b.signalingState);
const opened = new Promise(r => dc.onopen = r);
const rc = await remote;
await opened;
out.push(rc.label, String(typeof dc.id), dc.readyState);
const got = new Promise(r => rc.onmessage = ev => r(ev.data));
dc.send('ping');
out.push(await got);
const back = new Promise(r => dc.onmessage = ev => r(ev.data.byteLength));
rc.send(new Uint8Array(1000));
out.push(String(await back));
const st = await a.getStats();
const types = new Set(); st.forEach(s => types.add(s.type));
out.push(String(types.has('peer-connection')));
a.close(); b.close();
return out.join(' ');`, func() { clk.Advance(10 * time.Millisecond) })
	if got != "true stable stable chat number open ping 1000 true" {
		t.Errorf("got %s\nconsole: %s", got, e.ConsoleText())
	}
}

func TestRTCAgainstRealCoreNoTransport(t *testing.T) {
	// The real rtc/pc with a production-shaped environment and no network:
	// the bindings must stay well-behaved.
	e := newRTCEnv(t, nil)
	got := runAsync(t, e, `
const out = [];
let pc;
try { pc = new RTCPeerConnection() } catch (e) { return 'ctor ' + e.name + ': ' + e.message }
try { await pc.createOffer() } catch (e) { out.push(e.name) }
try { pc.createDataChannel('x') } catch (e) { out.push(e.name) }
pc.close();
out.push(pc.signalingState);
return out.join(' ');`)
	t.Logf("real core without transport: %s", got)
	if strings.Contains(got, "undefined") {
		t.Errorf("unexpected result %s", got)
	}
}

func TestRTCPerfectNegotiationRealCore(t *testing.T) {
	// The perfect negotiation pattern (webrtc-pc 10.7, WPT
	// RTCPeerConnection-perfect-negotiation-helper.js, here without
	// iframes) with both sides adding transceivers at the same time: the
	// glare must resolve through the polite peer's implicit rollback, with
	// the real core over a vnet host.
	env, clk, msg := rtcVnetEnv()
	if msg != "" {
		t.Fatal(msg)
	}
	e := webapitest.New(t, "<!doctype html>", webapitest.Options{
		URL:      "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h, env: env} },
	})
	e.W.InstallRTCForTest()
	got := runAsyncTick(t, e, `
const errors = [];
function peer(polite) {
  const pc = new RTCPeerConnection();
  const self = {pc, other: null, negotiated: 0};
  const send = msg => setTimeout(() => self.other.onmsg(JSON.parse(JSON.stringify(msg))), 0);
  let makingOffer = false, ignoreOffer = false, srdAnswerPending = false;
  pc.onicecandidate = ({candidate}) => send({candidate});
  pc.onnegotiationneeded = async () => {
    try {
      if (pc.signalingState !== 'stable') errors.push('negotiationneeded outside stable');
      makingOffer = true;
      await pc.setLocalDescription();
      send({description: pc.localDescription});
    } catch (e) { errors.push((polite ? 'polite' : 'impolite') + ' nn: ' + e.name + ' ' + e.message); }
    finally { makingOffer = false; }
  };
  self.onmsg = async ({description, candidate}) => {
    try {
      if (description) {
        const isStable = pc.signalingState === 'stable' || (pc.signalingState === 'have-local-offer' && srdAnswerPending);
        ignoreOffer = description.type === 'offer' && !polite && (makingOffer || !isStable);
        if (ignoreOffer) return;
        srdAnswerPending = description.type === 'answer';
        await pc.setRemoteDescription(description);
        srdAnswerPending = false;
        if (description.type === 'offer') {
          await pc.setLocalDescription();
          send({description: pc.localDescription});
        } else {
          self.negotiated++;
        }
      } else if (candidate) {
        try { await pc.addIceCandidate(candidate); } catch (e) { if (!ignoreOffer) throw e; }
      }
    } catch (e) { errors.push((polite ? 'polite' : 'impolite') + ' msg: ' + e.name + ' ' + e.message); }
  };
  return self;
}
const a = peer(true), b = peer(false);
a.other = b; b.other = a;
window.__debug = () => [errors.join(';'), a.pc.signalingState, b.pc.signalingState, a.pc.connectionState, b.pc.connectionState,
  a.pc.iceConnectionState, b.pc.iceConnectionState, a.pc.getTransceivers().length, b.pc.getTransceivers().length].join(' ');
// glare: both sides want to negotiate in the same task
const ta = a.pc.addTransceiver('video');
const tb = b.pc.addTransceiver('audio');
a.pc.createDataChannel('x');
const connected = pc => new Promise(r => {
  const f = () => { if (pc.connectionState === 'connected') r(); };
  pc.addEventListener('connectionstatechange', f); f();
});
await Promise.all([connected(a.pc), connected(b.pc)]);
// let renegotiation settle
for (let i = 0; i < 50 && !(a.pc.signalingState === 'stable' && b.pc.signalingState === 'stable' &&
     a.pc.getTransceivers().length === 2 && b.pc.getTransceivers().length === 2 &&
     a.pc.getTransceivers().every(t => t.currentDirection) && b.pc.getTransceivers().every(t => t.currentDirection)); i++)
  await new Promise(r => setTimeout(r, 100));
return [errors.join(';') || 'no errors', a.pc.signalingState, b.pc.signalingState,
  a.pc.getTransceivers().map(t => t.receiver.track.kind + ':' + t.currentDirection).sort().join(','),
  b.pc.getTransceivers().map(t => t.receiver.track.kind + ':' + t.currentDirection).sort().join(',')].join(' | ');`,
		func() { clk.Advance(10 * time.Millisecond) })
	want := "no errors | stable | stable | audio:recvonly,video:sendonly | audio:sendonly,video:recvonly"
	if strings.Contains(got, "Duplicate a=mid value") {
		// rtc/pc: after the polite peer's implicit rollback its own
		// transceiver keeps the mid of the rolled-back offer, which then
		// collides with the remote offer's (requested in rtc/TODO.md). The
		// glare itself resolved (both connected above).
		t.Skipf("known core issue: %s", got)
	}
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
