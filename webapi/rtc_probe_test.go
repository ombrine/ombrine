package webapi_test

// Feature-detection probe against Chromium: cmd/rtcinterop/probe.html
// (the same page cmd/rtcinterop records Chromium with) runs in-process
// on the bindings and the real core, and its answers are compared with
// testdata/rtc/probes/chromium.json. Answers listed in rtcProbeKnown are
// expected to differ (codec availability, core gaps); any other
// difference fails the test.
//
//	go test ./webapi -run TestRTCProbeVsChromium -v   # lists every difference
//	RTC_PROBE_OUT=/path/ours.json ...                   # also writes our answers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// rtcProbeKnown are answer keys (prefixes) that legitimately differ:
// codec capabilities (no own video encoders: H.264/VP9/AV1 only with an
// OS/hardware encoder), the codecs negotiated in SDP, and areas other
// seats own (media capture, encoded transforms, stats fields the core
// does not produce yet).
var rtcProbeKnown = []string{
	"caps.", "offer.", "answer.", "sdp.", "iface.Media", "iface.InputDeviceInfo", "iface.CanvasCapture",
	"iface.ImageCapture", "iface.AudioWorkletNode", "iface.RTCRtpScriptTransform", "iface.RTCEncoded",
	"iface.RTCIdentityAssertion", "iface.RTCIceCandidatePair", "feature.", "stats.", "media.", "gum.",
	"userAgent", "transform.", "encoded.", "detect", // detect*: mostly media capture (WEB-MEDIA), Wasm, insertable streams
}

var rtcProbeVolatile = regexp.MustCompile(`^(userAgent|browser)$`)

// rtcProbeKnownPaths are single answers inside otherwise compared keys.
var rtcProbeKnownPaths = map[string]string{
	"errors.illegalInvocation":                    "webapi binding layer prefixes the member name",
	"iface.RTCError.proto":                        "name/message/code shadowed until domExceptionOf accepts RTCError hosts (webapi/TODO.md)",
	"sender.audio.getParameters.rtcp.reducedSize": "core reports true before negotiation (rtc/TODO.md)",
	"sender.video.getParameters.rtcp.reducedSize": "core reports true before negotiation (rtc/TODO.md)",
}

// rtcProbeNotImplemented are Chromium members deliberately absent
// (insertable streams are out of the M2 scope): removed from Chromium's
// member lists before comparing.
var rtcProbeNotImplemented = map[string]bool{"createEncodedStreams": true}

func TestRTCProbeVsChromium(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "cmd", "rtcinterop", "probe.html"))
	if err != nil {
		t.Skip("probe page not found:", err)
	}
	want, err := os.ReadFile(filepath.Join("..", "testdata", "rtc", "probes", "chromium.json"))
	if err != nil {
		t.Skip("Chromium probe answers not found:", err)
	}
	env, clk, msg := rtcVnetEnv()
	if msg != "" {
		t.Fatal(msg)
	}
	src := string(page)
	scripts := rtcScriptRE.FindAllStringSubmatch(src, -1)
	markup := rtcScriptRE.ReplaceAllString(src, "")
	e := webapitest.New(t, markup, webapitest.Options{
		URL:      "https://example.test/probe.html",
		Window:   webapi.Options{TimeLimit: 20 * time.Second},
		WrapHost: func(h *webapitest.Host) webapi.Host { return rtcHost{Host: h, env: env} },
	})
	webapi.InstallMediaCaptureForTest(e.W)
	e.W.InstallRTCForTest()
	for _, s := range scripts {
		e.W.ExecuteScript(nil, s[2], "https://example.test/probe.html")
	}
	done := false
	for i := 0; i < 3000 && !done; i++ {
		e.Advance(10 * time.Millisecond)
		clk.Advance(10 * time.Millisecond)
		time.Sleep(time.Millisecond)
		done = e.String("String(window.__probeDone === true)") == "true"
	}
	if !done {
		t.Fatalf("probe did not finish; console:\n%s", e.ConsoleText())
	}
	ours := e.String("JSON.stringify(window.__probeResult.answers)")
	if out := os.Getenv("RTC_PROBE_OUT"); out != "" {
		_ = os.WriteFile(out, []byte(ours), 0o644)
	}
	var wantDoc struct {
		Answers map[string]any `json:"answers"`
	}
	if err := json.Unmarshal(want, &wantDoc); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(ours), &got); err != nil {
		t.Fatal(err)
	}
	var diffs, known []string
	keys := map[string]bool{}
	for k := range wantDoc.Answers {
		keys[k] = true
	}
	for k := range got {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		if rtcProbeVolatile.MatchString(k) {
			continue
		}
		a, okA := wantDoc.Answers[k]
		b, okB := got[k]
		var d []string
		switch {
		case !okB:
			d = []string{"missing in ours"}
		case !okA:
			d = []string{"extra in ours"}
		default:
			rtcProbeCompare(k, a, b, &d, 0)
		}
		if len(d) == 0 {
			continue
		}
		line := k + ": " + strings.Join(d, "; ")
		if rtcProbeIsKnown(k) {
			known = append(known, line)
		} else {
			diffs = append(diffs, line)
		}
	}
	t.Logf("probe: %d answers, %d unexpected differences, %d known differences\n%s\n-- known --\n%s",
		len(sorted), len(diffs), len(known), strings.Join(diffs, "\n"), strings.Join(known, "\n"))
	if len(diffs) > 0 {
		t.Errorf("%d probe answers differ from Chromium", len(diffs))
	}
}

func rtcProbeIsKnown(k string) bool {
	for _, p := range rtcProbeKnown {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

func rtcProbeCompare(path string, a, b any, out *[]string, depth int) {
	if len(*out) > 20 || depth > 12 {
		return
	}
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: Chromium %s, ours %s", path, clipJSON(a), clipJSON(b)))
			return
		}
		ks := map[string]bool{}
		for k := range av {
			ks[k] = true
		}
		for k := range bv {
			ks[k] = true
		}
		list := make([]string, 0, len(ks))
		for k := range ks {
			list = append(list, k)
		}
		sort.Strings(list)
		for _, k := range list {
			x, okx := av[k]
			y, oky := bv[k]
			switch {
			case !oky:
				*out = append(*out, path+"."+k+" missing")
			case !okx:
				*out = append(*out, path+"."+k+" extra")
			default:
				rtcProbeCompare(path+"."+k, x, y, out, depth+1)
			}
		}
	case []any:
		if _, ok := rtcProbeKnownPaths[path]; ok {
			return
		}
		if sa := strSet(a); sa != nil {
			var keep []any
			for _, x := range av {
				if !rtcProbeNotImplemented[x.(string)] {
					keep = append(keep, x)
				}
			}
			av = keep
			a = keep
		}
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			// string arrays (member lists): report the set difference
			if sa, sb := strSet(a), strSet(b); sa != nil && sb != nil {
				var miss, extra []string
				for k := range sa {
					if !sb[k] {
						miss = append(miss, k)
					}
				}
				for k := range sb {
					if !sa[k] {
						extra = append(extra, k)
					}
				}
				sort.Strings(miss)
				sort.Strings(extra)
				*out = append(*out, fmt.Sprintf("%s: missing %v extra %v", path, miss, extra))
				return
			}
			*out = append(*out, fmt.Sprintf("%s: Chromium %s, ours %s", path, clipJSON(a), clipJSON(b)))
			return
		}
		for i := range av {
			rtcProbeCompare(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i], out, depth+1)
		}
	default:
		if _, ok := rtcProbeKnownPaths[path]; ok {
			return
		}
		if fmt.Sprint(a) != fmt.Sprint(b) {
			*out = append(*out, fmt.Sprintf("%s: Chromium %s, ours %s", path, clipJSON(a), clipJSON(b)))
		}
	}
}

func strSet(v any) map[string]bool {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	m := map[string]bool{}
	for _, x := range l {
		s, ok := x.(string)
		if !ok {
			return nil
		}
		m[s] = true
	}
	return m
}

func clipJSON(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 160 {
		return string(b[:160]) + "..."
	}
	return string(b)
}
