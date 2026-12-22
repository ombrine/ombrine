package engine

import (
	"strings"
	"testing"
	"time"
)

// Rendering during parsing: a large document is parsed with few full
// rendering steps (first paint not before parsing ends or
// firstPaintDelay; then adaptive back-off).
func TestParseRenderBackoff(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><title>big</title><body>`)
	for i := 0; b.Len() < 600<<10; i++ {
		b.WriteString(`<p>Lorem ipsum dolor sit amet, <b>consectetur</b> adipiscing elit, sed do eiusmod tempor incididunt ut labore.</p>`)
	}
	s := newServer(t, map[string]string{"/big": b.String()})
	tp := newTestPage(t, false)
	tp.idle()
	var before, after uint64
	tp.do(func(d *Doc) { before = d.ds.p.frames })
	start := time.Now()
	tp.Navigate(s.URL + "/big")
	tp.waitFor("parsed", func(d *Doc) bool {
		return d.ds != nil && d.ds.parseDone && d.ds.url.Path == "/big"
	})
	elapsed := time.Since(start)
	tp.do(func(d *Doc) { after = d.ds.p.frames })
	// a rendering step every 16 ms would be elapsed/16ms; while parsing
	// they are at least parseRenderGap apart
	steps := int(after - before)
	limit := 2
	if elapsed > firstPaintDelay {
		limit += int((elapsed - firstPaintDelay) / parseRenderGap)
	}
	t.Logf("%d rendering steps in %v of parsing (limit %d)", steps, elapsed, limit)
	if steps > limit {
		t.Errorf("%d rendering steps in %v of parsing, want at most %d", steps, elapsed, limit)
	}
}

// requestIdleCallback runs in idle periods with time remaining, and with
// didTimeout when the page stays busy.
func TestIdleCallbacksRun(t *testing.T) {
	s := newServer(t, map[string]string{
		"/i": `<script>
requestIdleCallback(function(d){ console.log('idle:' + d.didTimeout + ':' + (d.timeRemaining() > 0)) });
requestIdleCallback(function(d){ console.log('busy:' + d.didTimeout + ':' + d.timeRemaining()) }, {timeout: 50});
var end = Date.now() + 150; while (Date.now() < end) {}
</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/i")
	tp.waitFor("idle callbacks", func(d *Doc) bool { return tp.logs.has("log idle:false:true") && tp.logs.has("log busy:true:0") })
}

func TestAutofocus(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a":    `<input id=x><input id=y autofocus><input id=z autofocus>`,
		"/none": `<input id=x autofocus style="display:none"><textarea id=t autofocus></textarea>`,
		"/user": `<input id=x><script>document.getElementById('x').focus()</script><input id=y autofocus>`,
	})
	tp := newTestPage(t, false)
	check := func(path, want string) {
		t.Helper()
		tp.load(s.URL + path)
		tp.waitFor("focus on "+path, func(d *Doc) bool {
			f := d.Document().Focused()
			return want == "" || f != nil && f.ID() == want
		})
		tp.do(func(d *Doc) {
			f := d.Document().Focused()
			if want == "" && f != nil && f.ID() != "x" {
				t.Errorf("%s: autofocus stole focus: %v", path, f.ID())
			}
		})
	}
	check("/a", "y")
	check("/none", "t") // the first candidate is not rendered
	web := newWebPage(t)
	web.load(s.URL + "/user")
	web.waitFor("script focus kept", func(d *Doc) bool {
		f := d.Document().Focused()
		return f != nil && f.ID() == "x" && d.ds.autofocusDone
	})
}

// A script that never ends: the UI sees the page busy and can stop it;
// the page stays usable afterwards.
func TestStopHungScript(t *testing.T) {
	s := newServer(t, map[string]string{
		"/h": `<script>window.before = 1; for (;;) {}</script><p id=p>after</p>`,
	})
	tp := newWebPage(t, func(c *Config) { c.ScriptTimeLimit = time.Minute })
	tp.Navigate(s.URL + "/h")
	deadline := time.Now().Add(testTimeout)
	for tp.Busy() < 300*time.Millisecond {
		if time.Now().After(deadline) {
			t.Fatal("page never became busy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	tp.StopScript()
	tp.idle()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("stopping took %v", d)
	}
	if tp.Busy() > time.Second {
		t.Errorf("still busy after StopScript")
	}
	tp.do(func(d *Doc) {
		if p := d.Document().GetElementByID("p"); p == nil {
			t.Errorf("parsing did not continue after the stopped script")
		}
	})
	tp.Eval(`console.log('alive:' + window.before)`)
	tp.waitFor("script runs again", func(d *Doc) bool { return tp.logs.has("log alive:1") })
}
