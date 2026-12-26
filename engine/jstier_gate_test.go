package engine

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/contentblock"
	"browser/netload"
	"browser/profile"
)

// Regression tests for a review of the script gates (JavaScript tiers,
// blocked scripts, lazy images without scripts): each test is one
// finding, named after what it guards.

// fpTab opens a first-party-only tab for 127.0.0.1, with the content
// blocker on its loader when l is not nil (the GUI) and without it (text
// mode, the agent) otherwise.
func fpTab(t *testing.T, l *netload.Loader, prof *profile.Profile, tier profile.JSTier) *testPage {
	ov := &jsTierOverride{}
	ov.set("127.0.0.1", tier)
	if prof == nil {
		prof = guiProfile()
	}
	return newWebPage(t, withProfile(prof), func(c *Config) {
		if l != nil {
			c.Loader = l
		}
		c.SiteJSTier = ov.fn
	})
}

// logPrefix reports whether a console line starts with prefix.
func logPrefix(tp *testPage, prefix string) bool { return len(tp.logs.get(prefix)) > 0 }

func blockerLoader() (*contentblock.Service, *netload.Loader) {
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	return svc, l
}

// The window's own script fetches (module imports, import(), import maps,
// importScripts in workers, audio worklet modules, document.write after
// document.open) obey first-party only whether or not the content blocker
// finds the page by its URL: after history.replaceState, with a URL too
// long for its page table, with or without the blocker.
func TestJSTierGateWindowFetches(t *testing.T) {
	page := `<!doctype html><title>gate</title>
<script type="importmap">{"imports":{"evil":"{3P}/mapped.js"}}</script>
<script>history.replaceState(null, "", "/changed")</script>
<script type="module">
import("{3P}/dyn.js").then(() => console.log("DYN_RAN"), () => console.log("DYN_BLOCKED"));
import("evil").then(() => console.log("IMAP_RAN"), () => console.log("IMAP_BLOCKED"));
</script>
<script>
var w = new Worker("/w.js");
w.onmessage = function(e) { console.log("WORKER_" + e.data) };
new OfflineAudioContext(1, 128, 44100).audioWorklet.addModule("{3P}/wk.js").then(
  () => console.log("AW_RAN"), () => console.log("AW_BLOCKED"));
</script>`
	pages := map[string]string{
		"/p":         page,
		"/w.js":      `try { importScripts("{3P}/wimp.js"); postMessage("RAN") } catch (e) { postMessage("BLOCKED") }`,
		"/dyn.js":    `console.log("3P")`,
		"/mapped.js": `console.log("3P")`,
		"/wimp.js":   `console.log("3P")`,
		"/wk.js":     `console.log("3P")`,
	}
	for _, c := range []struct {
		name    string
		blocker bool
		query   string
	}{
		{"blocker", true, ""},
		{"blocker-long-url", true, "?" + strings.Repeat("a", 600)},
		{"no-blocker", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newTierServer(t, pages)
			var l *netload.Loader
			if c.blocker {
				_, l = blockerLoader()
			}
			tp := fpTab(t, l, nil, profile.JSFirstParty)
			tp.load(s.URL + "/p" + c.query)
			tp.waitFor("results", func(*Doc) bool {
				return logPrefix(tp, "log DYN_") && logPrefix(tp, "log IMAP_") && logPrefix(tp, "log WORKER_") && logPrefix(tp, "log AW_")
			})
			tp.idle()
			for _, want := range []string{"log DYN_BLOCKED", "log IMAP_BLOCKED", "log WORKER_BLOCKED", "log AW_BLOCKED"} {
				if !tp.logs.has(want) {
					t.Errorf("missing %q: %v", want, tp.logs.get("log "))
				}
			}
			if tp.logs.has("log 3P") {
				t.Errorf("a third-party script ran: %v", tp.logs.get("log "))
			}
			for _, k := range []string{"3p:/dyn.js", "3p:/mapped.js", "3p:/wimp.js", "3p:/wk.js"} {
				if n := s.hit(k); n != 0 {
					t.Errorf("%s fetched %d times", k, n)
				}
			}
			if _, n, _ := tp.JavaScriptTier(); n < 4 {
				t.Errorf("blocked count %d, want at least 4", n)
			}
		})
	}
}

// Another tab on the same URL with scripts allowed, a content-blocking
// policy change, or document.open + document.write do not lift a tab's
// first-party rule.
func TestJSTierGateSharedBlocker(t *testing.T) {
	pages := map[string]string{
		"/p": `<!doctype html><title>shared</title><script>
window.go = function() { import("{3P}/dyn.js").then(() => console.log("DYN_RAN"), () => console.log("DYN_BLOCKED")) };
window.rewrite = function() { document.open(); document.write('<script src="{3P}/third.js"><\/script><script>console.log("WRITTEN")<\/script>'); document.close() };
</script>`,
		"/dyn.js":   `console.log("3P")`,
		"/third.js": `console.log("3P")`,
	}
	s := newTierServer(t, pages)
	svc, l := blockerLoader()
	prof := guiProfile()
	tab1 := fpTab(t, l, prof, profile.JSFirstParty)
	tab1.load(s.URL + "/p")
	tab2 := fpTab(t, l, prof, profile.JSAllowed)
	tab2.load(s.URL + "/p")
	svc.SetPolicy(svc.Policy())

	tab1.Eval("window.go()")
	tab1.waitFor("import", func(*Doc) bool { return logPrefix(tab1, "log DYN_") })
	tab1.Eval("window.rewrite()")
	tab1.waitFor("rewritten", func(*Doc) bool { return tab1.logs.has("log WRITTEN") })
	time.Sleep(100 * time.Millisecond)
	tab1.idle()
	if !tab1.logs.has("log DYN_BLOCKED") || tab1.logs.has("log 3P") {
		t.Errorf("first-party rule lifted: %v", tab1.logs.get("log "))
	}
	if n := s.hit("3p:/dyn.js") + s.hit("3p:/third.js"); n != 0 {
		t.Errorf("third-party scripts fetched %d times", n)
	}
}

// document.open() keeps the document's scripting flag: a frame sandboxed
// without allow-scripts gains neither scripts nor eval from it.
func TestDocumentOpenKeepsSandbox(t *testing.T) {
	pages := map[string]string{
		"/p": `<!doctype html><title>sb</title>
<iframe id="f" sandbox="allow-same-origin" src="/child"></iframe>
<script>
window.onload = function() {
  var f = document.getElementById("f"), d = f.contentDocument;
  d.open();
  d.write('<script>console.log("SANDBOX_SCRIPT")<\/script><img src=x onerror="console.log(\'SANDBOX_HANDLER\')">');
  d.close();
  console.log("AFTER:" + (function() { try { f.contentWindow.eval("1"); return "eval" } catch (e) { return e.name } })());
};
</script>`,
		"/child": `<!doctype html><p>child</p>`,
	}
	s := newTierServer(t, pages)
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("after", func(*Doc) bool { return logPrefix(tp, "log AFTER:") })
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	if logPrefix(tp, "log SANDBOX_") || tp.logs.has("log AFTER:eval") {
		t.Errorf("document.open() enabled scripting in a sandboxed frame: %v", tp.logs.get("log "))
	}
}

// With scripts blocked, <link rel=preload as=script> fetches nothing
// (the preload scanner and the link element).
func TestJSBlockedNoScriptPreload(t *testing.T) {
	pages := map[string]string{
		"/p": `<!doctype html><head><title>blk</title>
<link rel="preload" as="script" href="/first.js">
<link rel="preload" as="script" href="{3P}/third.js">
</head><body><p>blocked</p>
<link rel="preload" as="script" href="/late.js"></body>`,
		"/first.js": `1`, "/third.js": `1`, "/late.js": `1`,
	}
	s := newTierServer(t, pages)
	tp := newWebPage(t, withProfile(guiProfile())) // blocked by default
	tp.load(s.URL + "/p")
	time.Sleep(150 * time.Millisecond)
	tp.idle()
	if n := s.hit("/first.js") + s.hit("3p:/third.js") + s.hit("/late.js"); n != 0 {
		t.Errorf("script preloads fetched %d times with scripts blocked", n)
	}
}

// A same-site module script that redirects to another site is refused
// before its imports are fetched.
func TestJSTierModuleRedirectNoGraph(t *testing.T) {
	var srv *httptest.Server
	var mu sync.Mutex
	hits := map[string]int{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if strings.HasPrefix(r.Host, "localhost") {
			key = "3p:" + key
		}
		mu.Lock()
		hits[key]++
		mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		tpURL := "http://localhost:" + srv.URL[strings.LastIndex(srv.URL, ":")+1:]
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<!doctype html><script type="module" src="/redir-mod.js"></script>`)
		case "/redir-mod.js":
			http.Redirect(w, r, tpURL+"/tp-mod.js", http.StatusFound)
		case "/tp-mod.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, `import "./tp-dep.js"; console.log("MOD_RAN")`)
		case "/tp-dep.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, `console.log("DEP_RAN")`)
		}
	}))
	defer srv.Close()
	tp := fpTab(t, nil, nil, profile.JSFirstParty)
	tp.load(srv.URL + "/p")
	time.Sleep(200 * time.Millisecond)
	tp.idle()
	mu.Lock()
	defer mu.Unlock()
	if hits["3p:/tp-dep.js"] != 0 || tp.logs.has("log MOD_RAN") {
		t.Errorf("redirected third-party module's graph fetched: %v %v", hits, tp.logs.get("log "))
	}
}

// Lazy images without scripts: a data-srcset whose candidates past the
// 64th include a non-http(s) URL is not promoted.
func TestJSOffLazySrcsetPast64(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 64; i++ {
		fmt.Fprintf(&sb, "http://127.0.0.1/p%d.png bad, ", i)
	}
	dataImg := "data:image/svg+xml,%3Csvg%20xmlns=%27http://www.w3.org/2000/svg%27%20width=%2710%27%20height=%2710%27%3E%3C/svg%3E"
	sb.WriteString(dataImg + " 1x")
	s := jsoffServer(t, map[string]string{"/p": `<!doctype html><title>lazy</title><body><img id="x" data-srcset="` + sb.String() + `"></body>`})
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load(s.URL + "/p")
	time.Sleep(150 * time.Millisecond)
	tp.idle()
	tp.do(func(d *Doc) {
		el := d.Document().GetElementByID("x")
		if v, ok := el.GetAttribute("srcset"); ok {
			t.Errorf("promoted a srcset with a data: candidate (%d bytes)", len(v))
		}
		if cur, _ := d.ds.imgCurrentURL(el); strings.HasPrefix(cur, "data:") {
			t.Errorf("loaded %q", cur)
		}
	})
}

// Lazy backgrounds without scripts: data-bg cannot add declarations when
// the element's style ends inside a string.
func TestJSOffLazyBgNoCSSInjection(t *testing.T) {
	dataURL := "data:image/svg+xml,%3Csvg%20xmlns=%27http://www.w3.org/2000/svg%27%20width=%2710%27%20height=%2710%27%3E%3C/svg%3E"
	bg := `http://127.0.0.1/x);background-image:url(` + dataURL + `);color:rgb(1,2,3);--y:(`
	s := jsoffServer(t, map[string]string{"/p": `<!doctype html><title>bg</title><body>` +
		`<div id="d" style='--x: "' data-bg='` + bg + `'>hi</div>` +
		`<div id="ok" style="width:10px;height:10px" data-bg="/ok.png">ok</div></body>`})
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load(s.URL + "/p")
	tp.idle()
	tp.do(func(d *Doc) {
		el := d.Document().GetElementByID("d")
		if st, _ := el.GetAttribute("style"); st != `--x: "` {
			t.Errorf("style of an unbalanced element changed to %q", st)
		}
		if cs := d.ds.res.Style(el); cs != nil && cs.Color.R == 1 && cs.Color.G == 2 && cs.Color.B == 3 {
			t.Error("injected declaration applied")
		}
		if st, _ := d.Document().GetElementByID("ok").GetAttribute("style"); !strings.Contains(st, "background-image") {
			t.Errorf("balanced style not promoted: %q", st)
		}
	})
}

// With scripts blocked, <noscript> content is shown, so it can be
// selected and copied.
func TestJSBlockedNoscriptSelectable(t *testing.T) {
	s := jsoffServer(t, map[string]string{
		"/p": `<!doctype html><title>ns</title><body><p>Before</p><noscript><p>Visible noscript text</p></noscript></body>`,
	})
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load(s.URL + "/p")
	tp.idle()
	tp.do(func(d *Doc) {
		if n := len(textNodesUnder(d.Document().Body(), 100)); n != 2 {
			t.Errorf("selectable text nodes %d, want 2", n)
		}
		d.ds.selectAll()
		if got := d.ds.selectedText(); !strings.Contains(got, "Visible noscript text") {
			t.Errorf("copied text %q", got)
		}
	})
	// with scripts on, the raw <noscript> text stays out
	s2 := jsoffServer(t, map[string]string{
		"/p": `<!doctype html><title>ns</title><body><p>Before</p><noscript><p>Hidden noscript text</p></noscript></body>`,
	})
	tp2 := newWebPage(t)
	tp2.load(s2.URL + "/p")
	tp2.idle()
	tp2.do(func(d *Doc) {
		d.ds.selectAll()
		if got := d.ds.selectedText(); strings.Contains(got, "noscript") {
			t.Errorf("copied hidden noscript text %q", got)
		}
	})
}

// SVG scripts count as blocked scripts.
func TestJSBlockedCountsSVGScripts(t *testing.T) {
	s := jsoffServer(t, map[string]string{
		"/p": `<!doctype html><title>svg</title><body><svg><script>console.log("SVG")</script></svg><script>console.log("HTML")</script></body>`,
	})
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load(s.URL + "/p")
	tp.idle()
	if _, n, _ := tp.JavaScriptTier(); n != 2 {
		t.Errorf("blocked scripts %d, want 2 (HTML and SVG)", n)
	}
	if len(tp.logs.get("log ")) != 0 {
		t.Errorf("a script ran: %v", tp.logs.get("log "))
	}
}

// Under first-party only, a same-site classic or module script that redirects
// to another site is refused before contacting the third-party host, whether
// or not a content blocker is installed (and counted once per blocked script).
func TestJSTierClassicAndModuleRedirectNotFetched(t *testing.T) {
	for _, withBlocker := range []bool{false, true} {
		name := "no-blocker"
		if withBlocker {
			name = "blocker"
		}
		t.Run(name, func(t *testing.T) {
			var srv *httptest.Server
			var mu sync.Mutex
			hits := map[string]int{}
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.URL.Path
				if strings.HasPrefix(r.Host, "localhost") {
					key = "3p:" + key
				}
				mu.Lock()
				hits[key]++
				mu.Unlock()
				w.Header().Set("Access-Control-Allow-Origin", "*")
				tpURL := "http://localhost:" + srv.URL[strings.LastIndex(srv.URL, ":")+1:]
				switch r.URL.Path {
				case "/p":
					w.Header().Set("Content-Type", "text/html")
					io.WriteString(w, `<!doctype html>
<script src="/redir-classic.js" onerror="console.log('CLASSIC_ERR')" onload="console.log('CLASSIC_OK')"></script>
<script type="module" src="/redir-mod.js" onerror="console.log('MOD_ERR')" onload="console.log('MOD_OK')"></script>`)
				case "/redir-classic.js":
					http.Redirect(w, r, tpURL+"/tp-classic.js", http.StatusFound)
				case "/redir-mod.js":
					http.Redirect(w, r, tpURL+"/tp-mod.js", http.StatusFound)
				case "/tp-classic.js":
					w.Header().Set("Content-Type", "text/javascript")
					io.WriteString(w, `console.log("TP_CLASSIC_RAN")`)
				case "/tp-mod.js":
					w.Header().Set("Content-Type", "text/javascript")
					io.WriteString(w, `console.log("TP_MOD_RAN")`)
				}
			}))
			defer srv.Close()
			var l *netload.Loader
			if withBlocker {
				_, l = blockerLoader()
			}
			tp := fpTab(t, l, nil, profile.JSFirstParty)
			tp.load(srv.URL + "/p")
			tp.waitFor("script errors", func(*Doc) bool {
				return tp.logs.has("log CLASSIC_ERR") && tp.logs.has("log MOD_ERR")
			})
			tp.idle()
			mu.Lock()
			cHits, mHits := hits["3p:/tp-classic.js"], hits["3p:/tp-mod.js"]
			mu.Unlock()
			if cHits != 0 || mHits != 0 {
				t.Errorf("third-party redirect target fetched: classic=%d module=%d", cHits, mHits)
			}
			if tp.logs.has("log TP_CLASSIC_RAN") || tp.logs.has("log TP_MOD_RAN") {
				t.Errorf("third-party script ran: %v", tp.logs.get("log "))
			}
			if _, n, _ := tp.JavaScriptTier(); n != 2 {
				t.Errorf("blocked script count = %d, want 2", n)
			}
		})
	}
}
