package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/media/mediatest"
)

// TestSPAWatchNavigationPlays mimics YouTube's in-page navigation from
// search results to a watch page under its CSP (require-trusted-types-for
// 'script' with 'unsafe-eval'): a click on a result link, then
// history.pushState, then a BotGuard-like gate that needs
// eval(TrustedScript) (YouTube holds its get_watch request until its PO
// token minter is ready, and the minter's self-test is
// eval(policy.createScript("1")) === 1), then the watch-data fetch, then
// a new MediaSource on the <video> a preview player already used, then
// play() with sound, allowed by the click's activation, which survives
// pushState. Before eval took TrustedScript objects the gate never
// opened: the video never played after the click, while a full reload
// (player data inlined in the HTML) did.
func TestSPAWatchNavigationPlays(t *testing.T) {
	mediatest.Register()
	spec := mediatest.Spec{Video: true, Audio: true, W: 32, H: 16, FPS: 10, Duration: 3 * time.Second}
	init := mediatest.Header(spec)
	seg := mediatest.EncodeSamples(spec.Samples(0, 3*time.Second))
	gotWatch := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/init":
			w.Write(init)
		case "/seg":
			w.Write(seg)
		case "/get_watch":
			select {
			case gotWatch <- r.Method + " " + r.URL.RawQuery:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":1}`))
		default:
			w.Header().Set("Content-Security-Policy", "require-trusted-types-for 'script'; script-src 'self' 'unsafe-inline' 'unsafe-eval'")
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><body style="margin:0"><a id=go href="/watch?v=1" style="display:block;width:200px;height:40px">result</a><video id=v></video><script>
const log = m => document.body.dataset.log = (document.body.dataset.log || '') + m + ';';
const TYPE = 'video/x-fake; codecs="fakev,fakea"';
const policy = trustedTypes.createPolicy('bg', { createScript: s => s });
async function attach(v) {
  const ms = new MediaSource();
  v.src = URL.createObjectURL(ms);
  await new Promise(r => ms.addEventListener('sourceopen', r, { once: true }));
  const sb = ms.addSourceBuffer(TYPE);
  for (const u of ['/init', '/seg']) {
    sb.appendBuffer(await (await fetch(u)).arrayBuffer());
    await new Promise(r => sb.addEventListener('updateend', r, { once: true }));
  }
  ms.endOfStream();
}
// the inline preview player uses the <video> first (muted)
v.muted = true;
attach(v).then(() => log('preview'), e => log('preview ' + e));
go.addEventListener('click', async e => {
  e.preventDefault();
  history.pushState({}, '', go.href);
  log('pushState');
  // BotGuard: picks eval(TrustedScript) when the self-test passes, else
  // eval of a string, which Trusted Types block; on failure the minter
  // never resolves, as YouTube's
  const token = await new Promise(res => {
    try {
      const wrap = (0, eval)(policy.createScript('1')) === 1 ? s => policy.createScript(s) : s => s;
      res((0, eval)(wrap('"tok" + (1 + 1)')));
    } catch (err) { log('botguard ' + err.name); }
  });
  const r = await fetch('/get_watch?pot=' + token, { method: 'POST' });
  log('get_watch ' + r.status);
  v.muted = false;
  await attach(v);
  try { await v.play(); log('playing'); } catch (err) { log('play ' + err.name); }
});
document.body.dataset.ready = 1;
</script>`))
		}
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	tp.waitFor("preview player", func(d *Doc) bool {
		l, _ := d.Document().Body().GetAttribute("data-log")
		return strings.Contains(l, "preview")
	})
	tp.click("go")
	logOf := func() string {
		var s string
		tp.do(func(d *Doc) { s, _ = d.Document().Body().GetAttribute("data-log") })
		return s
	}
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if l := logOf(); strings.Contains(l, "playing") || strings.Contains(l, "play ") || strings.Contains(l, "botguard") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	l := logOf()
	if !strings.Contains(l, "pushState;") || !strings.Contains(l, "get_watch 200;") || !strings.Contains(l, "playing;") {
		t.Fatalf("log %q, want pushState, get_watch 200 and playing", l)
	}
	select {
	case q := <-gotWatch:
		if q != "POST pot=tok2" {
			t.Errorf("get_watch request %q, want POST pot=tok2", q)
		}
	default:
		t.Error("no get_watch request")
	}
	if u := tp.url(); !strings.HasSuffix(u, "/watch?v=1") {
		t.Errorf("URL %q after pushState", u)
	}
	// the reused <video> plays (unmuted, by the click's activation)
	playing := false
	for time.Now().Before(deadline) && !playing {
		tp.do(func(d *Doc) {
			v := d.Document().GetElementByID("v")
			if mw := d.ds.mediaWin(); v != nil && mw != nil {
				if st, ok := mw.MediaElementState(v); ok {
					playing = !st.Paused && st.Current > 0
				}
			}
		})
		time.Sleep(20 * time.Millisecond)
	}
	if !playing {
		t.Error("video not playing after the in-page navigation")
	}
}
