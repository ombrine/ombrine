package engine

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// countEls counts the elements of the page that match pick.
func countEls(tp *testPage, pick func(*dom.Node) bool) int {
	n := 0
	tp.do(func(d *Doc) {
		d.Document().Walk(func(x *dom.Node) bool {
			if x.Type == dom.ElementNode && pick(x) {
				n++
			}
			return true
		})
	})
	return n
}

func siteDataProfile(t *testing.T, sites ...string) *profile.Profile {
	t.Helper()
	prof := profile.OpenInMemory()
	prof.ConfigureLoader(&netload.Loader{})
	for i, s := range sites {
		u, _ := netload.ParseURL("https://" + s + "/")
		cs := []*http.Cookie{{Name: "a", Value: "1"}}
		if i == 1 {
			cs = append(cs, &http.Cookie{Name: "big", Value: strings.Repeat("x", 2000)})
		}
		prof.Cookies().SetCookiesFromResponse(u, cs, netload.CookieContext{})
	}
	return prof
}

// about:settings?page=sitedata: the list of the "Cookies and site data"
// section on a sub-page: table with headers, filter, sort by size,
// per-site delete and Delete all through the section's form protection.
func TestSiteDataSubPage(t *testing.T) {
	prof := siteDataProfile(t, "alpha.example", "bravo.example", "charlie.test")
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings?page=sitedata")
	txt := docText(tp)
	for _, want := range []string{"All site data", "Search sites", "3 sites, 4 cookies", "alpha.example", "bravo.example", "charlie.test", "Delete all"} {
		if !strings.Contains(txt, want) {
			t.Errorf("site data page lacks %q: %q", want, txt)
		}
	}
	if strings.Contains(txt, "HTTPS-Only mode") || strings.Contains(txt, "Third-party cookie exceptions") {
		t.Error("the sub-page renders the settings sections")
	}
	if n := countEls(tp, func(n *dom.Node) bool { return n.IsHTMLElement("h1") }); n != 1 {
		t.Errorf("%d h1 elements", n)
	}
	if n := countEls(tp, func(n *dom.Node) bool { return n.IsHTMLElement("th") && n.GetAttr("scope") == "col" }); n != 4 {
		t.Errorf("%d column headers", n)
	}
	if n := countEls(tp, func(n *dom.Node) bool { return n.IsHTMLElement("label") && n.GetAttr("for") == "sd-q" }); n != 1 {
		t.Error("the search field has no label")
	}
	if h := findHref(tp, "about:settings#site-data"); h == "" {
		t.Error("no link back to the section")
	}
	rows := func() int {
		return countEls(tp, func(n *dom.Node) bool { return n.IsHTMLElement("th") && n.GetAttr("scope") == "row" })
	}
	// filter, as the site information popup opens it, and with a URL
	tp.load("about:settings?page=sitedata&q=example")
	if rows() != 2 || !strings.Contains(docText(tp), "2 sites match “example”.") {
		t.Fatalf("filter: %d rows, %q", rows(), docText(tp))
	}
	tp.load("about:settings?page=sitedata&q=" + "https%3A%2F%2Fwww.charlie.test%2Fx")
	if rows() != 1 || !strings.Contains(docText(tp), "charlie.test") {
		t.Fatalf("URL filter: %d rows", rows())
	}
	tp.load("about:settings?page=sitedata&q=nothing")
	if rows() != 0 || !strings.Contains(docText(tp), "No site matches “nothing”.") {
		t.Fatalf("no match: %q", docText(tp))
	}
	// sorting by size: bravo has the big cookie
	tp.load("about:settings?page=sitedata&sort=size")
	var first string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if first == "" && n.IsHTMLElement("th") && n.GetAttr("scope") == "row" {
				first = n.TextContent()
			}
			return first == ""
		})
	})
	if first != "bravo.example" {
		t.Fatalf("sorted by size: first row %q", first)
	}
	// a URL never acts, even with the section's action values
	tp.load("about:settings?page=sitedata&do=save&section=site-data&op=dataclear&site=alpha.example")
	if prof.Cookies().Len() != 4 {
		t.Fatal("a URL deleted site data")
	}
	// per-site delete: the channel with the section's hidden inputs
	byID := func(id string) func(*dom.Node) bool {
		return func(n *dom.Node) bool { return n.GetAttr("id") == id }
	}
	tp.load("about:settings?page=sitedata&q=example")
	if !findFormIn(tp, byID("data-alpha.example"), "section", "site-data") {
		t.Fatal("delete form lacks the section's hidden inputs")
	}
	ipAct(tp, byID("data-alpha.example"), nil, "op=dataclear")
	for _, c := range prof.Cookies().All() {
		if strings.Contains(c.Domain, "alpha") {
			t.Fatal("alpha cookies not deleted")
		}
	}
	if prof.Cookies().Len() != 3 {
		t.Fatalf("other sites' cookies deleted: %d left", prof.Cookies().Len())
	}
	// the view (filter) survives the action
	if txt := docText(tp); !strings.Contains(txt, "Deleted the cookies and data of alpha.example.") || !strings.Contains(txt, "1 site matches “example”.") {
		t.Fatalf("after delete: %q", txt)
	}
	ipAct(tp, byID("sd-clearall"), nil, "op=dataclearall")
	if prof.Cookies().Len() != 0 {
		t.Fatalf("Delete all left %d cookies", prof.Cookies().Len())
	}
	if !strings.Contains(docText(tp), "No site keeps cookies or data.") {
		t.Fatalf("after Delete all: %q", docText(tp))
	}
	// the settings search shows the main page's results
	tp.load("about:settings?page=sitedata&search=https")
	if !strings.Contains(docText(tp), "HTTPS-Only mode") {
		t.Error("search on a sub-page does not show the settings results")
	}
	// an unknown page shows the settings
	tp.load("about:settings?page=nope")
	if !strings.Contains(docText(tp), "Cookies and site data") {
		t.Error("unknown sub-page")
	}
}

func findFormIn(tp *testPage, pred func(*dom.Node) bool, name, value string) bool {
	ok := false
	tp.do(func(d *Doc) {
		if f := findForm(d, pred); f != nil {
			ok = formWith(name, value)(f) && formWith("do", "save")(f)
		}
	})
	return ok
}

// Thousands of sites: the page renders siteDataPageStep rows, "Show
// more" adds as many, never more than maxSiteDataPageRows.
func TestSiteDataSubPageCapped(t *testing.T) {
	sites := make([]string, 2500)
	for i := range sites {
		sites[i] = fmt.Sprintf("s%04d.example", i)
	}
	prof := siteDataProfile(t, sites...)
	tp := newTestPage(t, false, withProfile(prof))
	rows := func() int {
		return countEls(tp, func(n *dom.Node) bool { return n.IsHTMLElement("th") && n.GetAttr("scope") == "row" })
	}
	start := time.Now()
	tp.load("about:settings?page=sitedata")
	t.Logf("first page of 2500 sites: %v", time.Since(start))
	if rows() != siteDataPageStep {
		t.Fatalf("%d rows, want %d", rows(), siteDataPageStep)
	}
	if !strings.Contains(docText(tp), "2,400 more sites not shown.") {
		t.Errorf("no count of the sites not shown: %q", docText(tp))
	}
	more := findHref(tp, "about:settings?n=")
	if more != "about:settings?n=200&page=sitedata#r100" {
		t.Fatalf("show more link %q", more)
	}
	tp.load(more)
	if rows() != 200 {
		t.Fatalf("after show more: %d rows", rows())
	}
	start = time.Now()
	tp.load("about:settings?page=sitedata&n=999999")
	t.Logf("capped page: %v", time.Since(start))
	if rows() != maxSiteDataPageRows {
		t.Fatalf("n=999999: %d rows", rows())
	}
	if txt := docText(tp); !strings.Contains(txt, "1,500 more sites not shown. Search to find a site.") || findHref(tp, "about:settings?n=") != "" {
		t.Errorf("at the cap: %q", txt)
	}
	tp.load("about:settings?page=sitedata&n=-5")
	if rows() != siteDataPageStep {
		t.Fatalf("n=-5: %d rows", rows())
	}
	// the settings section only summarizes
	tp.load("about:settings")
	if txt := docText(tp); !strings.Contains(txt, "2,500 sites store data") || strings.Contains(txt, "s0001.example") {
		t.Errorf("settings summary: %q", txt[:min(len(txt), 400)])
	}
}

// about:settings?page=hwvideo: the hardware video site lists on a
// sub-page; the section keeps the modes and a summary.
func TestHWVideoSubPage(t *testing.T) {
	noHWVEnv(t)
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	if !strings.Contains(txt, "19 built-in sites, 0 you allowed, 0 you blocked.") || !strings.Contains(txt, "Manage sites") || strings.Contains(txt, "whereby.com") {
		t.Fatalf("settings section: %q", txt)
	}
	if findHref(tp, "about:settings?page=hwvideo") == "" {
		t.Fatal("no Manage sites link")
	}
	tp.load("about:settings?page=hwvideo")
	txt = docText(tp)
	for _, want := range []string{"Hardware video sites", "Built-in list", "whereby.com", "Allow a site"} {
		if !strings.Contains(txt, want) {
			t.Errorf("hardware video page lacks %q", want)
		}
	}
	byID := func(id string) func(*dom.Node) bool {
		return func(n *dom.Node) bool { return n.GetAttr("id") == id }
	}
	ipAct(tp, byID("hwv-add"), map[string]string{"site": "www.video.example"}, "")
	if HWVideoPermission(prof.Prefs(), "video.example") != profile.ToggleAllow {
		t.Fatal("site not allowed from the sub-page")
	}
	if !strings.Contains(docText(tp), "Built-in list") {
		t.Fatal("the action left the sub-page")
	}
	tp.load("about:settings")
	if !strings.Contains(docText(tp), "19 built-in sites, 1 you allowed, 0 you blocked.") {
		t.Fatalf("summary after allowing: %q", docText(tp))
	}
}
