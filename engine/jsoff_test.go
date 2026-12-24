package engine

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

// Script-free page fix-ups (jsoff.go): lazy-image promotion and the
// empty-shell verdict apply only while the user blocks the page's
// scripts.

func jsoffPNG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return "H: Content-Type: image/png\n" + b.String()
}

const jsoffLazyPage = `<!doctype html><title>lazy</title><body>
<p><img id=a class=lazyload data-src="/a.png" src="data:image/gif;base64,R0lGODlhAQABAAAAACw="></p>
<p><img id=b data-src="/b.png"><noscript><img id=bn src="/b.png"></noscript></p>
<picture id=pic><source data-srcset="/c.png 1x" type="image/png"><img id=c data-src="/c2.png"></picture>
<div id=bg data-bg="/d.png" style="width:10px;height:10px"></div>
<p><img id=bad data-src="javascript:alert(1)"></p>
<script src="/app.js"></script>
</body>`

func jsoffServer(t *testing.T, extra map[string]string) *bfServer {
	pages := map[string]string{"/lazy": jsoffLazyPage, "/app.js": `document.title = "RAN"`}
	for _, n := range []string{"/a.png", "/b.png", "/c.png", "/c2.png", "/d.png"} {
		pages[n] = jsoffPNG(t)
	}
	for k, v := range extra {
		pages[k] = v
	}
	return newBFServer(t, pages)
}

func jsoffAttrs(tp *testPage, id string, names ...string) map[string]string {
	m := map[string]string{}
	tp.do(func(d *Doc) {
		n := d.Document().GetElementByID(id)
		if n == nil {
			return
		}
		for _, a := range names {
			if v, ok := n.GetAttribute(a); ok {
				m[a] = v
			}
		}
	})
	return m
}

func TestJSOffLazyImages(t *testing.T) {
	s := jsoffServer(t, nil)
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load(s.URL + "/lazy")
	if got := jsoffAttrs(tp, "a", "src")["src"]; got != "/a.png" {
		t.Errorf("a: src=%q, want the data-src URL", got)
	}
	if got := jsoffAttrs(tp, "b", "src")["src"]; got != "" {
		t.Errorf("b has a <noscript> copy: src=%q, want none", got)
	}
	if got := jsoffAttrs(tp, "c", "src")["src"]; got != "/c2.png" {
		t.Errorf("c: src=%q", got)
	}
	tp.do(func(d *Doc) {
		src, _ := d.Document().GetElementByID("pic").FirstChild.GetAttribute("srcset")
		if src != "/c.png 1x" {
			t.Errorf("picture source: srcset=%q", src)
		}
	})
	if got := jsoffAttrs(tp, "bg", "style")["style"]; !strings.Contains(got, `background-image: url("/d.png")`) {
		t.Errorf("bg: style=%q", got)
	}
	if got := jsoffAttrs(tp, "bad", "src")["src"]; got != "" {
		t.Errorf("javascript: URL promoted: %q", got)
	}
	for _, p := range []string{"/a.png", "/c.png", "/d.png"} {
		if s.hit(p) == 0 {
			t.Errorf("%s not fetched", p)
		}
	}
	if s.hit("/app.js") != 0 {
		t.Error("blocked script fetched")
	}
	if tp.JavaScriptNeeded() {
		t.Error("a page with content reported as needing JavaScript")
	}
}

func TestJSOffNotWhenAllowed(t *testing.T) {
	s := jsoffServer(t, nil)
	ov := &jsOverride{}
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) { c.SiteJavaScript = ov.fn })
	u, _ := url.Parse(s.URL)
	ov.set(profile.SiteKey(u), true)
	tp.load(s.URL + "/lazy")
	if got := jsoffAttrs(tp, "a", "src")["src"]; strings.HasPrefix(got, "/") {
		t.Errorf("promoted with scripts allowed: %q", got)
	}
}

func TestJSOffPrefOff(t *testing.T) {
	s := jsoffServer(t, map[string]string{"/shell": jsoffShellPage})
	prof := guiProfile()
	if err := WriteJSOffPrefs(prof.Prefs(), JSOffPrefs{}); err != nil {
		t.Fatal(err)
	}
	tp := newWebPage(t, withProfile(prof))
	tp.load(s.URL + "/lazy")
	if got := jsoffAttrs(tp, "a", "src")["src"]; got == "/a.png" {
		t.Error("promoted with the setting off")
	}
	tp.load(s.URL + "/shell")
	if tp.JavaScriptNeeded() {
		t.Error("shell reported with the setting off")
	}
}

// a large page: lazy images and their <noscript> copies straddle the
// parser's chunk boundaries (64 KB), and the promotion waits for the
// parser to move past each image
func TestJSOffLazyChunked(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!doctype html><body>`)
	for i := 0; b.Len() < 300<<10; i++ {
		b.WriteString(`<div class=card><a href="#"><img class=lz data-src="/a.png"><noscript><img class=ns src="/a.png"></noscript></a>`)
		b.WriteString(strings.Repeat("x", i%97))
		b.WriteString(`</div>`)
		b.WriteString(`<div><img class=solo data-src="/b.png"></div>`)
	}
	s := jsoffServer(t, map[string]string{"/big": b.String()})
	tp := newWebPage(t, withProfile(guiProfile()))
	tp.load(s.URL + "/big")
	var dup, solo, soloOK int
	tp.do(func(d *Doc) {
		d.Document().Descendants(func(n *dom.Node) bool {
			if n.IsHTMLElement("img") {
				src, _ := n.GetAttribute("src")
				switch {
				case n.HasClass("lz") && src != "":
					dup++
				case n.HasClass("solo"):
					solo++
					if src == "/b.png" {
						soloOK++
					}
				}
			}
			return true
		})
	})
	if dup != 0 {
		t.Errorf("%d images promoted next to their <noscript> copy", dup)
	}
	if solo == 0 || soloOK != solo {
		t.Errorf("%d of %d lone lazy images promoted", soloOK, solo)
	}
}

const jsoffShellPage = `<!doctype html><html><head><title>App</title><script defer src="/app.js"></script></head>
<body><noscript>You need to enable JavaScript to run this app.</noscript><div id="root"></div></body></html>`

func TestJSOffEmptyShell(t *testing.T) {
	s := jsoffServer(t, map[string]string{
		"/shell": jsoffShellPage,
		"/doc":   `<!doctype html><body><h1>Hello</h1><p>` + strings.Repeat("Plenty of server-rendered text here. ", 30) + `</p><script src="/app.js"></script>`,
	})
	var notified atomic.Int32
	ov := &jsOverride{}
	tp := newWebPage(t, withProfile(guiProfile()), func(c *Config) {
		c.SiteJavaScript = ov.fn
		c.OnScriptsBlocked = func(int) { notified.Add(1) }
	})
	tp.load(s.URL + "/shell")
	if !tp.JavaScriptNeeded() {
		t.Fatal("empty shell not detected")
	}
	deadline := time.Now().Add(2 * time.Second)
	for notified.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if notified.Load() == 0 {
		t.Error("UI not notified")
	}
	tp.load(s.URL + "/doc")
	if tp.JavaScriptNeeded() {
		t.Error("a document with content reported as needing JavaScript")
	}
	u, _ := url.Parse(s.URL)
	ov.set(profile.SiteKey(u), true)
	tp.load(s.URL + "/shell")
	if tp.JavaScriptNeeded() {
		t.Error("reported with scripts allowed")
	}
}

func TestJSOffPrefsRoundTrip(t *testing.T) {
	ps := profile.OpenInMemory().Prefs()
	if p := ReadJSOffPrefs(ps); p != DefaultJSOffPrefs() {
		t.Fatalf("default %+v", p)
	}
	if err := WriteJSOffPrefs(ps, JSOffPrefs{LazyImages: false, EmptyShell: true}); err != nil {
		t.Fatal(err)
	}
	if p := ReadJSOffPrefs(ps); p.LazyImages || !p.EmptyShell {
		t.Fatalf("read back %+v", p)
	}
	if err := ps.SetExtra(jsoffPrefKey, []byte(`{"lazyImages":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if p := ReadJSOffPrefs(ps); p != DefaultJSOffPrefs() {
		t.Fatalf("bad section: %+v", p)
	}
	if ReadJSOffPrefs(nil) != DefaultJSOffPrefs() {
		t.Fatal("nil store")
	}
}

func TestJSOffSettingsSection(t *testing.T) {
	prof := profile.OpenInMemory()
	var sec SettingsSection
	for _, s := range settingsSections() {
		if s.ID == "jsoff" {
			sec = s
		}
	}
	if sec.Render == nil {
		t.Fatal("section not registered")
	}
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), section: "jsoff"}
	if h := string(sec.Render(c)); !strings.Contains(h, `name="lazy" checked`) || !strings.Contains(h, `name="shell" checked`) {
		t.Fatalf("render: %s", h)
	}
	sec.Action(c, url.Values{"shell": {"on"}})
	if p := ReadJSOffPrefs(prof.Prefs()); p.LazyImages || !p.EmptyShell {
		t.Fatalf("after action: %+v", p)
	}
}
