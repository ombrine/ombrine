package webapi_test

// An in-process runner for WPT webrtc/ testharness tests against the
// bindings and the real rtc/pc core (ICE and DTLS over a vnet host on a
// virtual clock). cmd/wpt runs engine.Page, which does not expose WebRTC
// until the engine implements webapi.RTCHost (PERM-UI); this runner fills
// the gap for the API-INTEROP acceptance numbers.
//
//	BROWSER_WPT=~/.cache/wpt go test ./webapi -run TestRTCWPT -v
//	RTC_WPT=RTCIceCandidate-constructor.html,RTCPeerConnection-createOffer.html ...
//
// Skipped without a WPT checkout. Files in rtcWPTMustPass must pass every
// subtest; the others are run and reported (-v) without failing the test.

import (
	"encoding/json"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/pc"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// rtcWPTMustPass are files that pass every subtest (M1 acceptance
// subset: constructor, createOffer/Answer, the SLD/SRD state machine,
// addTransceiver, RTCDataChannel basics); a regression fails the test.
var rtcWPTMustPass = map[string]bool{
	"RTCIceCandidate-constructor.html":                        true,
	"RTCPeerConnection-constructor.html":                      true,
	"RTCPeerConnection-createAnswer.html":                     true,
	"RTCPeerConnection-createOffer.html":                      true,
	"RTCConfiguration-iceCandidatePoolSize.html":              true,
	"RTCConfiguration-validation.html":                        true,
	"RTCConfiguration-certificates.html":                      true,
	"RTCDataChannel-binaryType.window.js":                     true,
	"RTCDataChannelEvent-constructor.html":                    true,
	"RTCDataChannelInit-maxPacketLifeTime-enforce-range.html": true,
	"RTCDataChannelInit-maxRetransmits-enforce-range.html":    true,
	"RTCPeerConnection-addTransceiver.https.html":             true,
	"RTCPeerConnection-canTrickleIceCandidates.html":          true,
	"RTCPeerConnection-getTransceivers.html":                  true,
	"RTCPeerConnection-transceivers.https.html":               true,
	"RTCPeerConnection-removeTrack.https.html":                true,
	"RTCPeerConnection-ondatachannel.html":                    true,
	"RTCPeerConnection-setLocalDescription-offer.html":        true,
	"RTCPeerConnection-setRemoteDescription-answer.html":      true,
	"RTCPeerConnection-setLocalDescription-pranswer.html":     true,
	"RTCPeerConnection-setRemoteDescription-pranswer.html":    true,
	"RTCPeerConnection-pranswer-description-types.html":       true,
	"RTCDataChannel-send-close-string.window.js":              true,
	"RTCDataChannel-send-close-array-buffer.window.js":        true,
	"RTCDataChannel-send-close-blob.window.js":                true,
	"RTCDataChannel-send-blob-order.html":                     true,
	"RTCRtpReceiver-jitterBufferTarget.html":                  true,
	"RTCRtpReceiver-getCapabilities.html":                     true,
	"RTCRtpTransceiver-direction.html":                        true,
	"RTCSctpTransport-constructor.html":                       true,
	"RTCSctpTransport-maxMessageSize.html":                    true,
	"RTCTrackEvent-constructor.html":                          true,
	"RTCPeerConnectionIceErrorEvent.html":                     true,
	"toJSON.html":                                             true,
	"no-media-call.html":                                      true,
	"promises-call.html":                                      true,
	"getstats.html":                                           true,
}

var (
	rtcScriptRE = regexp.MustCompile(`(?is)<script([^>]*)>(.*?)</script>`)
	rtcSrcRE    = regexp.MustCompile(`(?i)\bsrc\s*=\s*["']?([^"' >]+)`)
	rtcMetaRE   = regexp.MustCompile(`(?m)^// META: script=(\S+)`)
)

type rtcWPTResult struct {
	Status   int    `json:"status"`
	Message  string `json:"message"`
	Subtests []struct {
		Name    string `json:"name"`
		Status  int    `json:"status"`
		Message string `json:"message"`
	} `json:"tests"`
}

func rtcWPTRoot() string {
	if r := os.Getenv("BROWSER_WPT"); r != "" {
		return r
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "wpt")
}

func TestRTCWPT(t *testing.T) {
	root := rtcWPTRoot()
	dir := filepath.Join(root, "webrtc")
	if _, err := os.Stat(filepath.Join(dir, "RTCPeerConnection-constructor.html")); err != nil {
		t.Skip("no WPT checkout (set BROWSER_WPT)")
	}
	var files []string
	if l := os.Getenv("RTC_WPT"); l != "" {
		files = strings.Split(l, ",")
	} else {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || strings.Contains(n, "-helper") || strings.HasSuffix(n, "-worker.js") || strings.Contains(n, "-shim") {
				continue
			}
			if strings.HasSuffix(n, ".html") || strings.HasSuffix(n, ".window.js") || strings.HasSuffix(n, ".any.js") {
				files = append(files, n)
			}
		}
	}
	sort.Strings(files)
	var pass, total, filesOK int
	var lines []string
	for _, f := range files {
		res, err := runRTCWPTFile(t, root, "webrtc/"+f)
		if err != "" {
			lines = append(lines, "ERROR   "+f+": "+err)
			if rtcWPTMustPass[f] {
				t.Errorf("%s: %s", f, err)
			}
			continue
		}
		p := 0
		for _, s := range res.Subtests {
			if s.Status == 0 {
				p++
			}
		}
		pass += p
		total += len(res.Subtests)
		st := "PARTIAL"
		if p == len(res.Subtests) && res.Status == 0 && p > 0 {
			st = "PASS"
			filesOK++
		}
		lines = append(lines, st+" "+f+" "+itoaRTC(p)+"/"+itoaRTC(len(res.Subtests)))
		if testing.Verbose() && os.Getenv("RTC_WPT_FAILS") != "" {
			for _, s := range res.Subtests {
				if s.Status != 0 {
					lines = append(lines, "    FAIL "+s.Name+": "+clipRTC(s.Message, 200))
				}
			}
		}
		if rtcWPTMustPass[f] && st != "PASS" {
			for _, s := range res.Subtests {
				if s.Status != 0 {
					t.Errorf("%s: %s: %s", f, s.Name, clipRTC(s.Message, 300))
				}
			}
		}
	}
	t.Logf("WPT webrtc: %d/%d subtests, %d/%d files fully passing\n%s", pass, total, filesOK, len(files), strings.Join(lines, "\n"))
	if out := os.Getenv("RTC_WPT_OUT"); out != "" {
		_ = os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
}

func itoaRTC(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func clipRTC(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// rtcWPTScripts lists the scripts of a test in order: (url path, source).
func rtcWPTScripts(root, id string) ([][2]string, string) {
	read := func(p string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(p, "/"))))
		return string(b), err == nil
	}
	resolve := func(src string) string {
		if strings.HasPrefix(src, "/") {
			return src
		}
		return path.Join("/"+path.Dir(id), src)
	}
	var out [][2]string
	add := func(p string) string {
		if strings.HasSuffix(p, "/resources/testharnessreport.js") {
			out = append(out, [2]string{p, rtcWPTReporter})
			return ""
		}
		s, ok := read(p)
		if !ok {
			return "missing script " + p
		}
		out = append(out, [2]string{p, s})
		return ""
	}
	src, ok := read("/" + id)
	if !ok {
		return nil, "cannot read test"
	}
	if strings.HasSuffix(id, ".js") {
		add("/resources/testharness.js")
		add("/resources/testharnessreport.js")
		for _, m := range rtcMetaRE.FindAllStringSubmatch(src, -1) {
			if e := add(resolve(m[1])); e != "" {
				return nil, e
			}
		}
		out = append(out, [2]string{"/" + id, src})
		return out, ""
	}
	for _, m := range rtcScriptRE.FindAllStringSubmatch(src, -1) {
		if s := rtcSrcRE.FindStringSubmatch(m[1]); s != nil {
			if e := add(resolve(s[1])); e != "" {
				return nil, e
			}
			continue
		}
		if strings.Contains(strings.ToLower(m[1]), "module") {
			return nil, "module scripts unsupported"
		}
		out = append(out, [2]string{"/" + id, m[2]})
	}
	return out, ""
}

const rtcWPTReporter = `add_completion_callback(function (tests, status) {
  window.__wptResult = JSON.stringify({status: status.status, message: status.message || '',
    tests: tests.map(function (t) { return {name: t.name, status: t.status, message: t.message || ''}; })});
});`

func runRTCWPTFile(t *testing.T, root, id string) (res rtcWPTResult, errMsg string) {
	scripts, e := rtcWPTScripts(root, id)
	if e != "" {
		return res, e
	}
	env, clk, e := rtcVnetEnv()
	if e != "" {
		return res, e
	}
	u := "https://web-platform.test:8443/" + id
	markup := "<!doctype html><meta charset=utf-8>"
	if strings.HasSuffix(id, ".html") {
		raw, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(id)))
		markup = rtcScriptRE.ReplaceAllString(string(raw), "") // elements some tests use
	}
	env2 := webapitest.New(t, markup, webapitest.Options{
		URL:      u,
		Window:   webapi.Options{TimeLimit: 20 * time.Second},
		WrapHost: func(hh *webapitest.Host) webapi.Host { return rtcHost{Host: hh, env: env} },
	})
	defer env2.W.Close()
	webapi.InstallMediaCaptureForTest(env2.W)
	env2.W.InstallRTCForTest()
	// the scripts run after the document loaded; the harness then gets
	// its load event again (it only listens for it)
	for _, sc := range scripts {
		env2.W.ExecuteScript(nil, sc[1], "https://web-platform.test:8443"+sc[0])
		env2.RunTasks()
	}
	env2.Run("window.dispatchEvent(new Event('load'))")
	deadline := time.Now().Add(30 * time.Second)
	for i := 0; i < 6000 && time.Now().Before(deadline); i++ {
		env2.Advance(10 * time.Millisecond)
		clk.Advance(10 * time.Millisecond)
		// real time for goroutine work (certificate key generation): the
		// harness timeout runs on the virtual page clock
		time.Sleep(3 * time.Millisecond)
		v, err := env2.W.Eval("window.__wptResult || ''")
		if err == nil && v.IsString() && v.StringValue() != "" {
			if err := json.Unmarshal([]byte(v.StringValue()), &res); err != nil {
				return res, err.Error()
			}
			return res, ""
		}
	}
	return res, "TIMEOUT"
}

// rtcVnetEnv is a page environment on one vnet host (real ICE, DTLS and
// SCTP between the page's peer connections) on a virtual clock.
func rtcVnetEnv() (*pc.Env, *vnet.Clock, string) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	world := vnet.NewWorld(clk, 1)
	h := world.Internet().NewHost("page")
	if _, err := h.AddInterface("eth0", netip.MustParseAddr("198.51.100.1"), rtc.NetEthernet, vnet.LinkConfig{Delay: time.Millisecond}); err != nil {
		return nil, nil, err.Error()
	}
	env := &pc.Env{Net: h, Clock: clk, Scheduler: clk.Scheduler(), Inline: true,
		Policy: func() rtc.Policy { return rtc.Policy{IPHandling: rtc.AllInterfaces} }}
	return env, clk, ""
}
