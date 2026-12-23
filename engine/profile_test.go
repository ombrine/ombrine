package engine

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

func withProfile(prof *profile.Profile) func(*Config) {
	return func(c *Config) { c.Profile = prof }
}

func TestProfileHistoryAndTitles(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<title>Page A</title><body>a <a id=l href="/b">b</a></body>`,
		"/b": `<title>Page A</title><body>b</body>`,
	})
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	tp.waitFor("titles recorded", func(d *Doc) bool {
		v := prof.History().Recent(0)
		return len(v) == 2 && v[0].Title == "Page A" && v[1].Title == "Page A"
	})
	// back/forward and reload are not new visits
	tp.Back()
	tp.idle()
	tp.Reload()
	tp.idle()
	if n := prof.History().Len(); n != 2 {
		t.Fatalf("history has %d visits after back+reload, want 2: %+v", n, prof.History().Visits())
	}
	// internal pages are not recorded
	tp.load("about:history")
	if n := prof.History().Len(); n != 2 {
		t.Fatalf("about:history recorded: %d", n)
	}
}

func TestProfileLocalStorageShared(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<body>p</body>`})
	prof := profile.OpenInMemory()
	a := newWebPage(t, withProfile(prof))
	a.load(s.URL + "/p")
	a.Eval(`localStorage.setItem("k", "v1"); sessionStorage.setItem("s", "x")`)
	a.idle()
	b := newWebPage(t, withProfile(prof))
	b.load(s.URL + "/p")
	b.Eval(`console.log("ls=" + localStorage.getItem("k") + " ss=" + sessionStorage.getItem("s"))`)
	b.waitFor("storage log", func(d *Doc) bool { return len(b.logs.get("log ls=")) > 0 })
	if got := b.logs.get("log ls=")[0]; got != "v1 ss=null" {
		t.Fatalf("second page sees %q, want localStorage shared, sessionStorage not", got)
	}
	if st := prof.LocalStorage(strings.TrimSuffix(s.URL, "/")); st == nil || st.Len() != 1 {
		t.Fatalf("profile storage not used")
	}
	// opaque origins (data:) have no storage
	b.load("data:text/html,<body>x</body>")
	b.Eval(`try { localStorage.length; console.log("opaque-ok") } catch (e) { console.log("opaque-err " + e.name) }`)
	b.waitFor("opaque log", func(d *Doc) bool { return len(b.logs.get("log opaque")) > 0 })
	if got := b.logs.get("log opaque")[0]; got != "-err SecurityError" {
		t.Fatalf("data: document storage: %q", got)
	}
}

func docText(tp *testPage) string {
	var s string
	tp.do(func(d *Doc) {
		if b := d.Document().Body(); b != nil {
			s = b.TextContent()
		}
	})
	return s
}

func findHref(tp *testPage, prefix string) string {
	var href string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if href == "" && n.IsHTMLElement("a") && strings.HasPrefix(n.GetAttr("href"), prefix) {
				href = n.GetAttr("href")
			}
			return href == ""
		})
	})
	return href
}

func TestInternalProfilePages(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<title>&lt;script&gt;alert(1)&lt;/script&gt;</title><body>a</body>`,
	})
	prof := profile.OpenInMemory()
	if _, err := prof.Bookmarks().Add(s.URL+"/a", "Bookmarked <b>"); err != nil {
		t.Fatal(err)
	}
	prof.Bookmarks().Add("javascript:alert(1)", "evil")
	tp := newTestPage(t, false, withProfile(prof))
	tp.load(s.URL + "/a")
	tp.waitFor("title", func(d *Doc) bool { v := prof.History().Recent(1); return len(v) == 1 && v[0].Title != "" })

	tp.load("about:history")
	txt := docText(tp)
	if !strings.Contains(txt, "<script>alert(1)</script>") || !strings.Contains(txt, s.URL+"/a") {
		t.Fatalf("history page text: %q", txt)
	}
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("script") {
				t.Errorf("script element in about:history")
			}
			return true
		})
	})
	// a typed action URL does nothing; the page's own Remove button works
	day := time.Now().Format("2006-01-02")
	tp.load("about:history?rm=" + url.QueryEscape(rowKey(day, s.URL+"/a")))
	if prof.History().Len() == 0 {
		t.Fatal("typed action URL removed a history entry")
	}
	tp.load("about:history")
	ipAct(tp, formWith("op", "delsel"), nil, "rm="+rowKey(day, s.URL+"/a"))
	if prof.History().Len() != 0 {
		t.Fatalf("Remove on about:history did not remove: %+v", prof.History().Visits())
	}

	// bookmarks: escaped title, javascript: URL not linked
	tp.load("about:bookmarks")
	if txt := docText(tp); !strings.Contains(txt, "Bookmarked <b>") {
		t.Fatalf("bookmarks page: %q", txt)
	}
	if h := findHref(tp, "javascript:"); h != "" {
		t.Fatalf("javascript: link on about:bookmarks")
	}

	// settings: open the dialog → clear
	prof.History().Add(s.URL+"/a", "again", time.Time{})
	tp.load("about:settings")
	ipAct(tp, section("clear-data"), nil, "step=dialog")
	if !strings.Contains(docText(tp), "Time range") {
		t.Fatalf("no dialog: %q", docText(tp))
	}
	if prof.History().Len() != 1 {
		t.Fatal("history cleared before confirmation")
	}
	ipAct(tp, formWith("dlg", "1"), map[string]string{"range": "all", "history": "on"}, "step=clear")
	if prof.History().Len() != 0 {
		t.Fatalf("history not cleared: %q", docText(tp))
	}
}

func TestInternalPagesPolicy(t *testing.T) {
	web, _ := url.Parse("https://example.com/")
	internal, _ := url.Parse("about:history")
	for _, name := range []string{"about:history", "about:bookmarks", "about:settings?do=clear"} {
		u, _ := url.Parse(name)
		if navigationAllowed(web, u, true) == nil {
			t.Errorf("web page may navigate to %s", name)
		}
		if navigationAllowed(internal, u, false) == nil {
			t.Errorf("frame may navigate to %s", name)
		}
		if navigationAllowed(internal, u, true) != nil {
			t.Errorf("internal page cannot link to %s", name)
		}
		if subresourceAllowed(web, u) == nil {
			t.Errorf("subresource %s allowed", name)
		}
	}
	f, _ := url.Parse("file:///tmp/x.html")
	if navigationAllowed(internal, f, true) != nil {
		t.Errorf("about:history cannot open file: entries")
	}
	if navigationAllowed(web, f, true) == nil {
		t.Errorf("web page may open file:")
	}
}
