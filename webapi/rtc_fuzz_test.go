package webapi_test

// Fuzz targets of the WebRTC bindings (videoconferencing design, seat 13):
// arbitrary JS values go into the dictionary conversions and selectors;
// the bindings may throw any JS exception but must never hit a Go panic
// (reported as "internal error" by the binding layer), hang or blow up.

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/rtc/pc"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// rtcFuzzKeys are member names the generator picks from (dictionary
// members of RTCConfiguration, RTCIceServer, RTCIceCandidateInit,
// RTCDataChannelInit, RTCRtpTransceiverInit, encodings and friends).
var rtcFuzzKeys = []string{
	"iceServers", "urls", "username", "credential", "iceTransportPolicy", "bundlePolicy", "rtcpMuxPolicy",
	"certificates", "iceCandidatePoolSize", "sdpSemantics", "encodedInsertableStreams", "optional", "mandatory",
	"candidate", "sdpMid", "sdpMLineIndex", "usernameFragment", "relayProtocol", "url", "type", "sdp",
	"ordered", "maxPacketLifeTime", "maxRetransmits", "protocol", "negotiated", "id", "priority",
	"direction", "sendEncodings", "streams", "rid", "active", "maxBitrate", "maxFramerate",
	"scaleResolutionDownBy", "scalabilityMode", "codec", "mimeType", "clockRate", "channels", "sdpFmtpLine",
	"transactionId", "encodings", "codecs", "headerExtensions", "rtcp", "degradationPreference",
	"iceRestart", "offerToReceiveAudio", "offerToReceiveVideo", "name", "namedCurve", "expires", "hash",
	"modulusLength", "publicExponent", "length", "0", "1", "toString", "valueOf",
}

var rtcFuzzStrings = []string{
	"", "stun:stun.example.org", "turn:t.example:3478?transport=udp", "turns:[::1]:5349", "stun:[::1",
	"relay", "all", "max-bundle", "balanced", "require", "negotiate", "plan-b", "unified-plan",
	"candidate:1 1 udp 2122260223 192.0.2.1 5000 typ host", "candidate:a 2 tcp 1 ::1 9 typ srflx raddr 0.0.0.0 rport 0 tcptype active",
	"a=candidate:1", "offer", "answer", "pranswer", "rollback", "v=0\r\n", "sendrecv", "stopped", "audio", "video",
	"ECDSA", "P-256", "RSASSA-PKCS1-v1_5", "SHA-256", "very-low", "high", "\x00", "\uffff", "\xed\xa0\x80", "x-y_z",
}

// rtcFuzzValue turns fuzz bytes into a JS expression (bounded depth and
// size): primitives, strings from the table or the input, arrays,
// objects with table keys, throwing getters, Proxies and symbols.
type rtcFuzzGen struct {
	b    []byte
	n    int
	size int
}

func (g *rtcFuzzGen) next() byte {
	if len(g.b) == 0 {
		return 0
	}
	c := g.b[0]
	g.b = g.b[1:]
	return c
}

func (g *rtcFuzzGen) value(depth int) string {
	g.size++
	if g.size > 200 {
		return "0"
	}
	c := g.next()
	if depth > 4 {
		c %= 12
	}
	switch c % 20 {
	case 0:
		return "undefined"
	case 1:
		return "null"
	case 2:
		return "true"
	case 3:
		return "false"
	case 4:
		return strconv.Itoa(int(int8(g.next())))
	case 5:
		return []string{"NaN", "Infinity", "-Infinity", "-0", "65535", "65536", "4294967296", "1e308", "0.5", "2147483648", "-1", "256"}[g.next()%12]
	case 6, 7:
		return strconv.Quote(rtcFuzzStrings[int(g.next())%len(rtcFuzzStrings)])
	case 8:
		n := int(g.next() % 24)
		s := string(g.b[:min(n, len(g.b))])
		g.b = g.b[min(n, len(g.b)):]
		return strconv.QuoteToASCII(s)
	case 9:
		return "'x'.repeat(" + []string{"16", "17", "256", "509", "510", "65535", "65536", "300000"}[g.next()%8] + ")"
	case 10:
		return "Symbol('s')"
	case 11:
		return "10n"
	case 12, 13:
		n := int(g.next() % 5)
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			parts = append(parts, g.value(depth+1))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case 14, 15, 16:
		n := int(g.next() % 6)
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			k := rtcFuzzKeys[int(g.next())%len(rtcFuzzKeys)]
			parts = append(parts, strconv.Quote(k)+":"+g.value(depth+1))
		}
		return "({" + strings.Join(parts, ",") + "})"
	case 17:
		k := rtcFuzzKeys[int(g.next())%len(rtcFuzzKeys)]
		return "({get " + strconv.Quote(k) + "() { throw new Error('getter') }})"
	case 18:
		return "new Proxy(" + g.value(depth+1) + "||{}, {get(t, k) { if (k === 'then') return undefined; return " + g.value(depth+1) + " }})"
	default:
		return []string{"new Uint8Array(3)", "new ArrayBuffer(2)", "new Blob(['ab'])", "(() => 1)", "new Date(0)", "Object.create(null)", "new RTCPeerConnection()", "window"}[g.next()%8]
	}
}

func rtcFuzzExpr(b []byte) string {
	g := &rtcFuzzGen{b: b}
	return g.value(0)
}

// rtcFuzzEnv is one window per fuzz worker (the fake core by default).
func rtcFuzzEnv(t testing.TB, hub *fakeHub) *webapitest.Env {
	restore := webapi.SetRTCBackendForTest(hub.newPeer)
	restoreCaps := webapi.SetRTCCapabilitiesForTest(fakeCaps)
	if c, ok := t.(interface{ Cleanup(func()) }); ok {
		c.Cleanup(restore)
		c.Cleanup(restoreCaps)
	}
	e := webapitest.New(t, "<!doctype html>", webapitest.Options{
		URL:      "https://example.test/",
		Window:   webapi.Options{TimeLimit: 2 * time.Second},
		WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h, env: &pc.Env{}} },
	})
	e.W.InstallRTCForTest()
	return e
}

// rtcFuzzRun evaluates script (wrapped in try/catch), drains tasks and
// fails on a Go panic in a binding.
func rtcFuzzRun(t *testing.T, e *webapitest.Env, script string) {
	before := len(e.ConsoleText())
	e.Run("try {" + script + "} catch (e) {}")
	e.Advance(10 * time.Millisecond)
	if out := e.ConsoleText()[before:]; strings.Contains(out, "internal error") {
		t.Fatalf("Go panic in binding:\n%s\nscript: %s", out, script)
	}
}

func FuzzRTCConfiguration(f *testing.F) {
	for _, s := range [][]byte{
		{}, {14, 1, 0, 12, 2, 14, 1, 1, 6, 1}, {14, 3, 6, 4, 6, 7, 8, 5, 3, 1}, {18, 14, 2, 1, 2, 5, 3},
		{12, 4, 14, 2, 1, 6, 2, 2, 6, 3}, {17, 5}, {19, 6},
	} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, cfg, cfg2 []byte) {
		if len(cfg) > 512 || len(cfg2) > 512 {
			return
		}
		hub := newFakeHub()
		e := rtcFuzzEnv(t, hub)
		a, b := rtcFuzzExpr(cfg), rtcFuzzExpr(cfg2)
		script := `const pc = new RTCPeerConnection(` + a + `, ` + b + `); pc.getConfiguration();
try { pc.setConfiguration(` + b + `) } catch (e) {}
try { pc.createOffer(` + a + `).catch(() => {}) } catch (e) {}
try { pc.createDataChannel('x', ` + b + `) } catch (e) {}
try { pc.addTransceiver('video', ` + a + `) } catch (e) {}
try { RTCPeerConnection.generateCertificate(` + b + `).catch(() => {}) } catch (e) {}
pc.close();`
		fuzzcheck.Run(t, func() { rtcFuzzRun(t, e, script) }, cfg, cfg2)
	})
}

func FuzzICECandidateInit(f *testing.F) {
	f.Add("candidate:1 1 udp 2122260223 192.0.2.1 5000 typ host", []byte{14, 1, 6, 6})
	f.Add("candidate:abc 2 TCP 1 ::1 9 typ srflx raddr 0.0.0.0 rport 0 tcptype passive generation 0", []byte{14, 2, 25, 6, 1, 26, 4, 3})
	f.Add("candidate:1 1 udp 1 [::1] 65536 typ relay raddr x rport", []byte{})
	f.Add("a=candidate:1 1 udp 1 1.2.3.4 1 typ host", []byte{18, 14, 1, 2})
	f.Fuzz(func(t *testing.T, cand string, init []byte) {
		if len(cand) > 8192 || len(init) > 512 {
			return
		}
		fuzzcheck.Run(t, func() {
			// the Go parser alone, any input
			webapi.ParseICECandidateForTest(cand)
			webapi.ParseICEURLForTest(cand)
			hub := newFakeHub()
			e := rtcFuzzEnv(t, hub)
			o := rtcFuzzExpr(init)
			q := strconv.QuoteToASCII(cand)
			rtcFuzzRun(t, e, `const o = `+o+`;
try { const c = new RTCIceCandidate(Object.assign({}, typeof o === 'object' && o ? o : {}, {candidate: `+q+`, sdpMid: '0'}));
  JSON.stringify(c.toJSON()); [c.foundation, c.component, c.priority, c.address, c.protocol, c.port, c.type, c.tcpType, c.relatedAddress, c.relatedPort, c.usernameFragment, c.url, c.relayProtocol].join() } catch (e) {}
try { new RTCIceCandidate(o) } catch (e) {}
const pc = new RTCPeerConnection();
try { pc.addIceCandidate(o).catch(() => {}) } catch (e) {}
try { pc.addIceCandidate({candidate: `+q+`, sdpMLineIndex: 0}).catch(() => {}) } catch (e) {}
try { pc.setRemoteDescription({type: 'offer', sdp: `+q+`}).catch(() => {}) } catch (e) {}
try { new RTCSessionDescription(o).toJSON() } catch (e) {}`)
		}, cand, init)
	})
}

func FuzzStatsSelector(f *testing.F) {
	f.Add([]byte{}, "outbound-rtp", "qualityLimitationDurations", []byte("x"))
	f.Add([]byte{19, 6}, "transport", "icePassword", []byte{1, 2})
	f.Add([]byte{18, 1}, "bogus", "", []byte{})
	f.Fuzz(func(t *testing.T, sel []byte, typ, member string, val []byte) {
		if len(sel) > 256 || len(typ) > 256 || len(member) > 256 || len(val) > 256 {
			return
		}
		fuzzcheck.Run(t, func() {
			hub := newFakeHub()
			var v any = string(val)
			if len(val) > 0 {
				switch val[0] % 6 {
				case 0:
					v = int64(len(val)) - 3
				case 1:
					v = float64(len(val)) / 0.0
				case 2:
					v = map[string]float64{string(val): 1}
				case 3:
					v = val[0] > 128
				case 4:
					v = []byte(val) // unsupported: dropped
				}
			}
			hub.statsExtra = []pc.Stats{
				{ID: typ + member, Type: typ, Fields: map[string]any{member: v}},
				{ID: typ + member, Type: "codec", Fields: map[string]any{"mimeType": v}},
			}
			e := rtcFuzzEnv(t, hub)
			s := rtcFuzzExpr(sel)
			rtcFuzzRun(t, e, `const pc = new RTCPeerConnection();
const t = pc.addTransceiver('audio');
const use = r => { if ([...r.values()].some(v => Object.prototype.hasOwnProperty.call(v, 'icePassword'))) console.error('STATS LEAK'); try { r.forEach((v, k) => JSON.stringify(v)); [...r.keys()]; [...r.entries()]; r.size; r.get(`+s+`); r.has(`+s+`); } catch (e) {} };
try { pc.getStats(`+s+`).then(use, () => {}) } catch (e) {}
try { pc.getStats(`+s+`, () => {}).then(() => {}, () => {}) } catch (e) {}
try { t.sender.getStats().then(use) } catch (e) {}
try { t.receiver.getStats().then(use) } catch (e) {}
try { pc.getStats(t.receiver.track).then(use, () => {}) } catch (e) {}
try { RTCStatsReport.prototype.get.call(`+s+`) } catch (e) {}`)
			if strings.Contains(e.ConsoleText(), "STATS LEAK") {
				t.Fatal("stats leaked a non-whitelisted member")
			}
		}, sel, typ, member, val)
	})
}
