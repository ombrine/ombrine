package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

// formToken returns the action token embedded in the current internal page.
func formToken(tp *testPage) string {
	var token string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("input") && n.GetAttr("name") == "token" {
				token = n.GetAttr("value")
			}
			return token == ""
		})
	})
	return token
}

// navFromPage navigates as if the current (internal) page followed a link.
func navFromPage(tp *testPage, u string) {
	tp.do(func(d *Doc) { d.ds.navigate(navRequest{url: u, initiator: d.ds.url, source: d.ds}) })
	tp.idle()
}

func TestSettingsPageSections(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"Appearance", "Smooth scrolling", "Privacy and security", "JavaScript", "Third-party cookies", "Global Privacy Control",
		"Content blocking", "Clear browsing data", "Search engine", "On startup", "Downloads", "Site settings", "DuckDuckGo"} {
		if !strings.Contains(txt, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("script") {
				t.Errorf("script element in about:settings")
			}
			return true
		})
	})
}

func TestSettingsSectionActions(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	if len(formToken(tp)) != 0 {
		t.Fatal("about:settings still embeds a token")
	}
	ipAct(tp, section("privacy"), map[string]string{"js": "block", "images": "allow", "cookies3p": "block", "gpc": "on"}, "")
	if p := ps.Get(); p.JavaScript || !p.GPC || p.ThirdPartyCookies != profile.CookiesBlock {
		t.Fatalf("settings not applied: %+v", p)
	}

	// search engine, custom template validation
	ipAct(tp, section("search"), map[string]string{"engine": "custom", "custom": "javascript:alert(%s)"}, "")
	if ps.Get().SearchEngine != "internal" {
		t.Fatal("invalid custom search URL accepted")
	}
	ipAct(tp, section("search"), map[string]string{"engine": "bing", "custom": ""}, "")
	if ps.Get().SearchEngine != "bing" {
		t.Fatalf("search engine = %q", ps.Get().SearchEngine)
	}
	// startup + appearance
	ipAct(tp, section("startup"), map[string]string{"startup": "restore", "home": "example.com"}, "")
	if p := ps.Get(); p.StartupMode != profile.StartupRestore || p.HomePage != "https://example.com" {
		t.Fatalf("startup = %+v", p)
	}
	ipAct(tp, section("appearance"), map[string]string{"theme": "dark", "zoom": "125", "forceddark": "on", "bookmarksbar": "", "smoothscroll": "on"}, "")
	if p := ps.Get(); p.Theme != "dark" || p.DefaultZoom != 1.25 || !p.ForcedDark || p.ShowBookmarksBar || !p.SmoothScroll {
		t.Fatalf("appearance = %+v", p)
	}
	ipAct(tp, section("appearance"), map[string]string{"theme": "dark", "zoom": "125", "forceddark": "on", "bookmarksbar": "", "smoothscroll": ""}, "")
	if ps.Get().SmoothScroll {
		t.Fatal("smoothscroll not cleared")
	}

	// site settings: add, edit (per control), remove
	ipAct(tp, allOf(section("sites"), formWith("op", "add")), map[string]string{"site": "www.example.org", "js": "allow"}, "")
	if ss, ok := ps.Site("https://example.org"); !ok || ss.JavaScript != profile.ToggleAllow {
		t.Fatalf("site add: %+v %v", ss, ok)
	}
	if !strings.Contains(docText(tp), "example.org") {
		t.Fatal("site not listed")
	}
	row := allOf(section("sites"), formWith("op", "remove"))
	ipChange(tp, row, "js", "block")
	ipChange(tp, row, "zoom", "150")
	if ss, _ := ps.Site("https://example.org"); ss.JavaScript != profile.ToggleBlock || ss.Zoom != 1.5 {
		t.Fatalf("site edit: %+v", ss)
	}
	ipAct(tp, row, nil, "op=remove")
	if _, ok := ps.Site("https://example.org"); ok {
		t.Fatal("site not removed")
	}
	if !strings.Contains(toastText(tp), "Removed the settings of") {
		t.Fatalf("toast %q", toastText(tp))
	}
	// an unknown section is refused
	tp.do(func(d *Doc) {
		d.ds.notifyActivation()
		d.ds.ipageRun(url.Values{"do": {"save"}, "section": {"nope"}}, false, nil)
	})
	if !strings.Contains(toastText(tp), "Unknown settings section") {
		t.Fatal("unknown section not reported")
	}
}

func TestSettingsSectionRegistration(t *testing.T) {
	called := 0
	RegisterSettingsSection(SettingsSection{ID: "zz-test", Title: "Test section", Order: 1000,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return htmltemplate.HTML(`<form action="about:settings">` + string(c.Hidden()) + `<p>hello <b>x</b></p></form>`)
		},
		Action: func(c *SettingsContext, f url.Values) string { called++; return "test done " + f.Get("v") },
	})
	defer func() {
		settingsReg.mu.Lock()
		delete(settingsReg.sections, "zz-test")
		settingsReg.mu.Unlock()
	}()
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	if !strings.Contains(docText(tp), "Test section") || !strings.Contains(docText(tp), "hello x") {
		t.Fatalf("section missing: %q", docText(tp))
	}
	ipAct(tp, section("zz-test"), nil, "")
	tp.do(func(d *Doc) { // values beyond the form's controls
		d.ds.notifyActivation()
		d.ds.ipageRun(url.Values{"do": {"save"}, "section": {"zz-test"}, "v": {"1"}}, false, nil)
	})
	if called != 2 || !strings.Contains(docText(tp), "test done 1") {
		t.Fatalf("action called %d times; %q", called, docText(tp))
	}
	// panicking sections do not break the page
	RegisterSettingsSection(SettingsSection{ID: "zz-test", Title: "Broken", Order: 1000,
		Render: func(c *SettingsContext) htmltemplate.HTML { panic("boom") }})
	tp.load("about:settings")
	if !strings.Contains(docText(tp), "could not be shown") || !strings.Contains(docText(tp), "Appearance") {
		t.Fatalf("panicking section: %q", docText(tp))
	}
}

const jsOffPage = `<!DOCTYPE html><html><head><title>orig</title>
<style>#m{color:blue} @media (scripting: none){#m{display:none}}</style>
<script>document.title = "script ran"</script></head>
<body onload="document.title='onload ran'">
<noscript><p id=ns>NOSCRIPT CONTENT</p></noscript>
<p id=m>shown only with scripting</p>
<a id=j href="javascript:document.title='js url ran'">js</a>
<img id=i src="/img.png" alt="ALT">
</body></html>`

func TestJavaScriptOffPerSite(t *testing.T) {
	s := newServer(t, map[string]string{"/p": jsOffPage})
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	ps.Update(func(p *profile.Prefs) { p.JavaScript = false })
	tp := newWebPage(t, withProfile(prof))
	tp.load(s.URL + "/p")
	check := func(wantJS bool) {
		t.Helper()
		var title string
		var noscript, mShown, scripting bool
		tp.do(func(d *Doc) {
			title = d.Document().Title()
			doc := d.Document()
			noscript = doc.GetElementByID("ns") != nil
			_, mShown = d.Layout().BorderBox(doc.GetElementByID("m"))
			scripting = doc.ScriptingEnabled
		})
		if wantJS {
			if title != "onload ran" || noscript || !mShown || !scripting {
				t.Fatalf("JS on: title %q noscript %v m %v scripting %v", title, noscript, mShown, scripting)
			}
			return
		}
		if title != "orig" || !noscript || mShown || scripting {
			t.Fatalf("JS off: title %q noscript %v m %v scripting %v", title, noscript, mShown, scripting)
		}
	}
	check(false)
	// javascript: URLs do nothing
	tp.click("j")
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	check(false)

	// a site exception turns it back on for that site only
	ps.SetSite(s.URL, profile.SiteSettings{JavaScript: profile.ToggleAllow})
	tp.load(s.URL + "/p")
	tp.waitFor("onload", func(d *Doc) bool { return d.Document().Title() == "onload ran" })
	check(true)

	// global on, site blocked
	ps.Update(func(p *profile.Prefs) { p.JavaScript = true })
	ps.SetSite(s.URL, profile.SiteSettings{JavaScript: profile.ToggleBlock})
	tp.load(s.URL + "/p")
	check(false)
}

func TestImagesOffNoFetch(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<link rel=preload as=image href="/img.png?pre"><img id=i src="/img.png" alt="ALT TEXT"><div style="background:url(/img.png?bg);width:20px;height:20px"></div>`,
	})
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.Images = false })
	tp := newTestPage(t, false, withProfile(prof))
	tp.load(s.URL + "/p")
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	for _, r := range s.requests() {
		if strings.Contains(r, "/img.png") {
			t.Fatalf("image fetched with images off: %v", s.requests())
		}
	}
	// per-site allow
	prof.Prefs().SetSite(s.URL, profile.SiteSettings{Images: profile.ToggleAllow})
	tp.load(s.URL + "/p")
	tp.waitFor("image fetched", func(d *Doc) bool {
		for _, r := range s.requests() {
			if strings.HasSuffix(r, "/img.png") {
				return true
			}
		}
		return false
	})
}
