package engine

import (
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

func ntpElems(tp *testPage, sel string) []*dom.Node {
	var out []*dom.Node
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && n.LocalName == sel {
				out = append(out, n)
			}
			return true
		})
	})
	return out
}

func ntpAttr(n *dom.Node, name string) string { v, _ := n.GetAttribute(name); return v }

// about:newtab: shortcut tiles of the most visited sites with their
// favicons, a search form for the profile's engine, the theme's colours;
// a private profile gets the dark explainer and no history.
func TestNewTabPage(t *testing.T) {
	prof := profile.OpenInMemory()
	now := time.Now()
	for i := 0; i < 3; i++ {
		prof.History().Add("https://www.wikipedia.org/", "Wikipedia", now.Add(-time.Duration(i)*time.Hour))
	}
	prof.History().Add("https://news.example/a", `<b>News</b> & "quotes"`, now)
	prof.History().Add("javascript:alert(1)", "bad", now)
	pix := make([]byte, profile.FaviconSize*profile.FaviconSize*4)
	for i := range pix {
		pix[i] = 0xff
	}
	prof.Favicons().Put("https://www.wikipedia.org", pix)
	prof.Prefs().Update(func(p *profile.Prefs) { p.SearchEngine = "google" })

	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:newtab")
	var title, text string
	tp.do(func(d *Doc) { title, text = d.Document().Title(), d.Document().Body().TextContent() })
	if title != "New Tab" {
		t.Errorf("title %q", title)
	}
	var tiles []string
	for _, a := range ntpElems(tp, "a") {
		tiles = append(tiles, ntpAttr(a, "href"))
	}
	if len(tiles) != 2 || tiles[0] != "https://www.wikipedia.org/" || tiles[1] != "https://news.example/a" {
		t.Errorf("tiles: %v", tiles)
	}
	if !strings.Contains(text, `<b>News</b> & "quotes"`) {
		t.Errorf("tile title not shown as text: %q", text)
	}
	imgs := ntpElems(tp, "img")
	if len(imgs) != 1 || !strings.HasPrefix(ntpAttr(imgs[0], "src"), "data:image/png;base64,") {
		t.Errorf("favicon images: %d", len(imgs))
	}
	forms := ntpElems(tp, "form")
	if len(forms) != 1 || ntpAttr(forms[0], "action") != "https://www.google.com/search" {
		t.Fatalf("search form: %v", forms)
	}
	for _, in := range ntpElems(tp, "input") {
		if ntpAttr(in, "type") == "search" && (ntpAttr(in, "name") != "q" || ntpAttr(in, "autofocus") != "") {
			t.Errorf("search field: name %q autofocus %q", ntpAttr(in, "name"), ntpAttr(in, "autofocus"))
		}
	}
	if n := prof.History().Len(); n != 5 {
		t.Errorf("the new tab page was recorded in the history (%d visits)", n)
	}
	// light and dark
	if c := tp.pixel(5, 5); c != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("light background %v", c)
	}
	tp.SetPrefersDark(true)
	tp.idle()
	tp.waitPixel("dark background", 5, 5, color.RGBA{0x20, 0x21, 0x24, 255})

	// the built-in engine searches with about:search
	prof.Prefs().Update(func(p *profile.Prefs) { p.SearchEngine = "internal" })
	tp.load("about:newtab")
	if f := ntpElems(tp, "form"); len(f) != 1 || ntpAttr(f[0], "action") != "about:search" {
		t.Errorf("internal search form: %v", f)
	}

	// private: the explainer, always dark, no history
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	priv.History().Add("https://secret.example/", "Secret", now)
	pp := newTestPage(t, false, withProfile(priv))
	pp.load("about:newtab")
	pp.do(func(d *Doc) { text = d.Document().Body().TextContent() })
	if !strings.Contains(text, "You're in a private window") || strings.Contains(text, "Secret") || len(ntpElems(pp, "a")) != 0 {
		t.Errorf("private new tab page: %q", text)
	}
	pp.waitPixel("private background", 5, 5, color.RGBA{0x24, 0x1f, 0x2d, 255})
}

// Web content cannot open the new tab page.
func TestNewTabPageNotReachableFromWeb(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<title>web</title><body>web`})
	tp := newWebPage(t, withProfile(profile.OpenInMemory()))
	tp.load(s.URL + "/p")
	tp.Eval(`location.href = "about:newtab"`)
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	if u := tp.url(); u != s.URL+"/p" {
		t.Fatalf("web page navigated to %q", u)
	}
}
