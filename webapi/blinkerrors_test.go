package webapi_test

// Exception messages of the bindings against Chromium's.
//
// testdata/blinkerrors holds a probe of deliberately failing Web API calls
// and what Chromium 156 answered for each (cases.json: id, source, outcome,
// shape of e.stack), plus a sweep that calls every operation and accessor
// of every interface prototype with a plain object as receiver
// (sweep.json, sweep_worker.json: the outcomes that are not the usual
// synchronous TypeError "Illegal invocation"). The same probe runs here;
// an outcome must equal Chromium's unless the case is listed in gaps.txt
// (known differences: mostly APIs we lack, or validation we do not do).
//
// To refresh: run the probe page in Chromium (it posts the JSON), convert
// it to testdata, and run this test with -blinkerrors.gaps to print the
// new gap list.

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

var blinkGaps = flag.Bool("blinkerrors.gaps", false, "print the gap list of TestBlinkErrorMessages instead of failing")

type blinkCase struct{ id, src, want, stack string }

func loadBlinkCases(t *testing.T) []blinkCase {
	t.Helper()
	b, err := os.ReadFile("testdata/blinkerrors/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw [][]string
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	cs := make([]blinkCase, 0, len(raw))
	for _, r := range raw {
		if len(r) == 4 {
			cs = append(cs, blinkCase{r[0], r[1], r[2], r[3]})
		}
	}
	return cs
}

// loadBlinkGaps reads gaps.txt: one case id (or sweep key
// "sweep:Iface.m:name") per line, with an optional comment after a tab.
func loadBlinkGaps(t *testing.T) map[string]bool {
	t.Helper()
	gaps := map[string]bool{}
	b, err := os.ReadFile("testdata/blinkerrors/gaps.txt")
	if err != nil {
		return gaps
	}
	for _, ln := range strings.Split(string(b), "\n") {
		id, _, _ := strings.Cut(ln, "\t")
		if id = strings.TrimSpace(id); id != "" && !strings.HasPrefix(id, "#") {
			gaps[id] = true
		}
	}
	return gaps
}

var blinkPortRE = regexp.MustCompile(`127\.0\.0\.1:\d+`)

// blinkOutcome reduces an outcome to what the comparison is about: the
// exception. Calls that do not fail are all alike ("ok").
func blinkOutcome(s string) string {
	switch {
	case strings.HasPrefix(s, "throw "), strings.HasPrefix(s, "reject "), strings.HasPrefix(s, "compile "):
		return blinkPortRE.ReplaceAllString(s, "127.0.0.1:PORT")
	}
	return "ok"
}

func blinkEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	files := map[string]string{}
	for _, f := range []string{"prelude.js", "worker.js"} {
		b, err := os.ReadFile("testdata/blinkerrors/" + f)
		if err != nil {
			t.Fatal(err)
		}
		files["/"+f] = string(b)
	}
	body, err := os.ReadFile("testdata/blinkerrors/body.html")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, f)
	}))
	t.Cleanup(srv.Close)
	// The blinkerrors oracle was captured in Chromium 156 (including
	// NavigatorUAData), so run the comparison under a Chromium UA.
	e := webapitest.New(t, `<!doctype html><html><head><meta charset="utf-8"><title>probe</title><style id="st">p { color: red }</style></head><body>`+string(body)+`</body></html>`,
		webapitest.Options{URL: srv.URL + "/probe.html?name=test", Loader: netload.NewLoader(), Window: webapi.Options{UserAgent: netload.ChromeUA("linux")}})
	t.Cleanup(e.W.Close)
	e.Run(files["/prelude.js"])
	// the virtual clock is stepped by blinkWait: a shorter "still pending" delay
	e.Run(`var __delay = delay; delay = function(ms){ return __delay(ms > 500 ? 500 : ms); };`)
	return e
}

// blinkWait drives the event loop (real time for network and workers,
// virtual time for timers) until expr is truthy.
func blinkWait(e *webapitest.Env, timeout time.Duration, expr string) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if e.WaitJS(40*time.Millisecond, expr) {
			return true
		}
		e.Advance(100 * time.Millisecond)
	}
	return false
}

func TestBlinkErrorMessages(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	cases := loadBlinkCases(t)
	gaps := loadBlinkGaps(t)
	e := blinkEnv(t)
	var page, worker [][2]string
	want := map[string]blinkCase{}
	for _, c := range cases {
		want[c.id] = c
		if strings.HasPrefix(c.id, "w.") {
			worker = append(worker, [2]string{strings.TrimPrefix(c.id, "w."), c.src})
		} else {
			page = append(page, [2]string{c.id, c.src})
		}
	}
	got := map[string]string{}
	// page cases, in chunks (one script entry each, under the time limit)
	const chunk = 40
	for i := 0; i < len(page); i += chunk {
		part := page[i:min(i+chunk, len(page))]
		b, _ := json.Marshal(part)
		e.Run(`var __out = null; (async function(cs){ var o = {}; for (var i = 0; i < cs.length; i++) { var r; try { r = await runCase(cs[i][1]); } catch (e) { r = ['runner-error ' + e, '']; } o[cs[i][0]] = r[0]; } __out = JSON.stringify(o); })(` + string(b) + `);`)
		if !blinkWait(e, 60*time.Second, "__out !== null") {
			t.Errorf("timeout in cases %s .. %s\nconsole: %s", part[0][0], part[len(part)-1][0], e.ConsoleText())
			continue
		}
		var o map[string]string
		if err := json.Unmarshal([]byte(e.String("__out")), &o); err != nil {
			t.Fatal(err)
		}
		for k, v := range o {
			got[k] = v
		}
	}
	// worker cases
	wb, _ := json.Marshal(worker)
	e.Run(`var __wout = null; var __wk = new Worker('worker.js'); __wk.onmessage = function(ev){ delete ev.data.sweep; var o = {}; for (var k in ev.data) o[k] = ev.data[k].r; __wout = JSON.stringify(o); }; __wk.onerror = function(ev){ __wout = JSON.stringify({'w.ERROR': String(ev.message)}); }; __wk.postMessage(` + string(wb) + `);`)
	if !blinkWait(e, 120*time.Second, "__wout !== null") {
		t.Errorf("worker cases: timeout\nconsole: %s", e.ConsoleText())
	} else {
		var o map[string]string
		if err := json.Unmarshal([]byte(e.String("__wout")), &o); err != nil {
			t.Fatal(err)
		}
		for k, v := range o {
			got[k] = v
		}
	}
	var diffs []string
	fixed := 0
	for _, c := range cases {
		g, ok := got[c.id]
		if !ok {
			g = "not run"
		}
		same := blinkOutcome(g) == blinkOutcome(c.want)
		switch {
		case same && gaps[c.id]:
			fixed++
			if !*blinkGaps {
				t.Logf("%s is listed in gaps.txt but matches Chromium now", c.id)
			}
		case !same && (!gaps[c.id] || *blinkGaps):
			diffs = append(diffs, fmt.Sprintf("%s\t%s\n\t    ours: %s\n\tchromium: %s", c.id, c.src, g, c.want))
		}
	}
	if *blinkGaps {
		fmt.Printf("BLINKERRORS-GAPS-BEGIN\n%s\nBLINKERRORS-GAPS-END %d of %d differ\n", strings.Join(diffs, "\n"), len(diffs), len(cases))
		return
	}
	if len(diffs) > 0 {
		t.Errorf("%d of %d outcomes differ from Chromium's:\n%s", len(diffs), len(cases), strings.Join(diffs, "\n"))
	}
}

// TestBlinkReceiverSweep calls every operation and accessor of every
// interface prototype with a plain object as receiver: a synchronous
// TypeError "Illegal invocation", or what Chromium does instead
// (sweep.json: promise-returning members reject, a few do not check).
func TestBlinkReceiverSweep(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	b, err := os.ReadFile("testdata/blinkerrors/sweep.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]map[string]any
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	gaps := loadBlinkGaps(t)
	e := blinkEnv(t)
	e.Run(`var __sw = null; receiverSweep().then(function(o){ __sw = JSON.stringify(o); }, function(e){ __sw = JSON.stringify({ERROR: {e: String(e)}}); });`)
	if !blinkWait(e, 120*time.Second, "__sw !== null") {
		t.Fatalf("timeout\nconsole: %s", e.ConsoleText())
	}
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(e.String("__sw")), &got); err != nil {
		t.Fatal(err)
	}
	const usual = "throw TypeError: Illegal invocation"
	str := func(m map[string]any, k string) string {
		if s, ok := m[k].(string); ok {
			return s
		}
		return usual
	}
	var diffs []string
	n := 0
	ifaces := make([]string, 0, len(got))
	for k := range got {
		ifaces = append(ifaces, k)
	}
	sort.Strings(ifaces)
	for _, iface := range ifaces {
		wm, ok := want[iface]
		if !ok {
			continue // not an interface of Chromium's (or not exposed there)
		}
		keys := make([]string, 0, len(got[iface]))
		for k := range got[iface] {
			keys = append(keys, k)
		}
		for k := range wm {
			if _, ok := got[iface][k]; !ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if k == "#n" {
				continue
			}
			n++
			g, w := str(got[iface], k), str(wm, k)
			id := "sweep:" + iface + "." + k
			if (blinkOutcome(g) != blinkOutcome(w)) && (!gaps[id] || *blinkGaps) {
				diffs = append(diffs, fmt.Sprintf("%s\n\t    ours: %s\n\tchromium: %s", id, g, w))
			}
		}
	}
	if *blinkGaps {
		fmt.Printf("BLINKSWEEP-GAPS-BEGIN\n%s\nBLINKSWEEP-GAPS-END %d differ (%d interfaces of ours)\n", strings.Join(diffs, "\n"), len(diffs), len(ifaces))
		return
	}
	if len(diffs) > 0 {
		t.Errorf("%d outcomes differ from Chromium's:\n%s", len(diffs), strings.Join(diffs, "\n"))
	}
	_ = n
}
