package engine

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// Blocked images and frames are collapsed (no box); a broken image that
// was not blocked keeps its box.
func TestContentBlockCollapse(t *testing.T) {
	tp, _ := cbTestPage(t, "||ads.test^\n", nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><body>
<img id=ad src="http://ads.test/a.png" width=30 height=30><img id=ad2 src="http://ads.test/a.png" width=30 height=30>
<img id=broken src="/missing.png" width=30 height=30><iframe id=fr src="http://ads.test/f.html"></iframe>
<img id=ok src="/img.png"><div id=d>x</div></body>`})
	tp.load(s.URL + "/p")
	tp.waitFor("collapsed", func(d *Doc) bool { return !hasBox(d, "ad") && !hasBox(d, "ad2") && !hasBox(d, "fr") })
	tp.do(func(d *Doc) {
		for _, id := range []string{"broken", "ok", "d"} {
			if !hasBox(d, id) {
				t.Errorf("#%s collapsed", id)
			}
		}
	})
	// a later element reusing the blocked image collapses too
	tp.Eval(`var i = document.createElement("img"); i.id = "ad3"; i.src = "http://ads.test/a.png"; document.body.appendChild(i)`)
	tp.idle()
	tp.waitFor("late image collapsed", func(d *Doc) bool { return d.Document().GetElementByID("ad3") != nil && !hasBox(d, "ad3") })
}

// The user's filters apply live: open documents rebuild their cosmetic
// filtering when the blocker's engine changes.
func TestContentBlockLiveUserRules(t *testing.T) {
	tp, svc := cbTestPage(t, "##.listed\n", nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><body><div id=a class=mine>a</div><div id=b class=listed>b</div><div id=c>c</div></body>`})
	tp.load(s.URL + "/p")
	tp.waitFor("listed hidden", func(d *Doc) bool { return !hasBox(d, "b") && hasBox(d, "a") })
	if err := svc.SetUserRules("##.mine\n127.0.0.1###c\n"); err != nil {
		t.Fatal(err)
	}
	tp.waitFor("user filters applied", func(d *Doc) bool { return !hasBox(d, "a") && !hasBox(d, "b") && !hasBox(d, "c") })
	if err := svc.SetUserRules(""); err != nil {
		t.Fatal(err)
	}
	tp.waitFor("user filters removed", func(d *Doc) bool { return hasBox(d, "a") && hasBox(d, "c") && !hasBox(d, "b") })
}

// The element picker: candidate filters from specific to generic for
// the element at a point, the preview, the zapper; it never runs on
// internal pages.
func TestContentBlockPicker(t *testing.T) {
	tp, _ := cbTestPage(t, "", nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><body style="margin:0">
<div id=wrap class="col main"><div class="ad-box sponsored" style="width:200px;height:50px">ad<img id=im src="/img.png"></div>
<div class="ad-box sponsored" style="height:20px">ad 2</div><p id=para style="height:30px">text</p></div></body>`})
	tp.load(s.URL + "/p")
	tp.idle()
	var cx, cy int
	tp.do(func(d *Doc) {
		var target *dom.Node
		d.Document().Walk(func(n *dom.Node) bool {
			if target == nil && n.Type == dom.ElementNode && n.GetAttr("class") == "ad-box sponsored" {
				target = n
			}
			return true
		})
		bb, ok := d.Layout().BorderBox(target)
		if !ok {
			t.Fatal("no box")
		}
		dpr := d.ds.p.dpr
		cx, cy = int((bb.Min.X+5)*dpr), int((bb.Min.Y+5)*dpr)
	})
	got := make(chan PickInfo, 1)
	tp.PickerHover(cx, cy, func(i PickInfo) { got <- i })
	h := <-got
	if !h.OK || h.Label != "div.ad-box.sponsored" || len(h.Filters) != 0 || h.Rect.Empty() {
		t.Fatalf("hover: %+v", h)
	}
	tp.PickerSelect(cx, cy, func(i PickInfo) { got <- i })
	sel := <-got
	want := []string{"127.0.0.1##div#wrap > div.ad-box.sponsored:nth-of-type(1)", "127.0.0.1##div#wrap > div.ad-box.sponsored", "127.0.0.1##div.ad-box.sponsored",
		"127.0.0.1##.ad-box.sponsored", "127.0.0.1##.ad-box"}
	if strings.Join(sel.Filters, "\n") != strings.Join(want, "\n") || !sel.Up || sel.Down {
		t.Fatalf("filters:\n%s\nwant\n%s (%+v)", strings.Join(sel.Filters, "\n"), strings.Join(want, "\n"), sel)
	}
	for _, f := range sel.Filters {
		if st, msg := contentblock.CheckRule(f); st != contentblock.RuleOK {
			t.Errorf("proposed filter %q: %v %s", f, st, msg)
		}
	}
	tp.PickerParent(1, func(i PickInfo) { got <- i })
	if up := <-got; up.Label != "div#wrap.col.main" || !up.Down || up.Up {
		t.Errorf("parent: %+v", up)
	}
	tp.PickerParent(-1, func(i PickInfo) { got <- i })
	if dn := <-got; dn.Label != "div.ad-box.sponsored" {
		t.Errorf("child: %+v", dn)
	}
	// preview of the generic filter: both ad boxes, hidden
	tp.PickerPreview(want[4], true, func(i PickInfo) { got <- i })
	if pv := <-got; pv.Count != 2 || len(pv.Matches) != 2 {
		t.Errorf("preview: %+v", pv)
	}
	tp.waitFor("preview hides", func(d *Doc) bool { return !hasBox(d, "im") })
	tp.PickerEnd()
	tp.waitFor("preview ends", func(d *Doc) bool { return hasBox(d, "im") })
	// a filter with CSS beyond a selector is refused
	tp.PickerPreview("127.0.0.1##p{color:red}", true, func(i PickInfo) { got <- i })
	if pv := <-got; pv.OK {
		t.Errorf("preview of an invalid filter: %+v", pv)
	}
	// zap: hidden for this page only, no DOM change
	var px, py int
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("para"))
		px, py = int((bb.Min.X+2)*d.ds.p.dpr), int((bb.Min.Y+2)*d.ds.p.dpr)
	})
	zapped := make(chan bool, 1)
	tp.PickerZap(px, py, func(ok bool) { zapped <- ok })
	if !<-zapped {
		t.Fatal("zap failed")
	}
	tp.waitFor("zapped", func(d *Doc) bool { return !hasBox(d, "para") })
	wantJS(t, tp, `document.getElementById("para").getAttribute("style")`, `"height:30px"`)
	tp.load(s.URL + "/p")
	tp.waitFor("zap is per page", func(d *Doc) bool { return hasBox(d, "para") })

	tp.load("about:settings")
	tp.PickerSelect(10, 10, func(i PickInfo) { got <- i })
	if i := <-got; i.OK {
		t.Errorf("picker on an internal page: %+v", i)
	}
}

// about:blocked lists a page's requests with the deciding rule and list
// (control and bidi characters removed); My filters saves through the
// channel only, and lists the problems of each line.
func TestContentBlockLogAndMyFilters(t *testing.T) {
	dir := t.TempDir()
	prof := profile.OpenInMemory()
	svc := contentblock.New(contentblock.Options{Dir: dir, Rules: "||ads.test^\n@@||ads.test/ok.png\n/track\u202e/x\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Loader = l })
	s := newServer(t, map[string]string{"/p": `<!doctype html><body><img src="http://ads.test/a.png"><img src="http://ads.test/ok.png"><img src="/img.png"></body>`})
	tp.load(s.URL + "/p")
	tp.waitFor("blocked", func(*Doc) bool { n, _, _ := tp.ContentBlocking(); return n == 1 })
	id := tp.ContentBlockLogID()
	if id == 0 {
		t.Fatal("no log id")
	}
	tp.load("about:blocked?page=" + url.QueryEscape(strings.TrimSpace(itoa64(id))))
	txt := docText(tp)
	for _, w := range []string{"Request log", "http://ads.test/a.png", "blocked", "||ads.test^", "Browser configuration",
		"allowed by exception", "@@||ads.test/ok.png", "/img.png"} {
		if !strings.Contains(txt, w) {
			t.Errorf("about:blocked lacks %q: %s", w, txt)
		}
	}
	tp.load("about:blocked?page=99999")
	if !strings.Contains(docText(tp), "no longer logged") {
		t.Errorf("unknown page: %s", docText(tp))
	}

	tp.load("about:settings")
	if !strings.Contains(docText(tp), "My filters") {
		t.Fatal("no My filters section")
	}
	tp.load("about:settings?do=save&section=my-filters&op=save&rules=%23%23.typed") // typed: nothing
	if svc.UserRules() != "" {
		t.Fatal("a typed URL saved filters")
	}
	ipAct(tp, section("my-filters"), map[string]string{"rules": "##.mine\n||bad.test^$frobnicate\nexample.com##p{color:red}\n! note"}, "")
	if got := svc.UserRules(); !strings.HasPrefix(got, "##.mine\n") {
		t.Fatalf("saved rules %q", got)
	}
	txt = docText(tp)
	for _, w := range []string{"1 rules in use", "Error", "Not supported", "||bad.test^$frobnicate", "lines have errors"} {
		if !strings.Contains(txt, w) {
			t.Errorf("My filters lacks %q: %s", w, txt)
		}
	}
}

func itoa64(v uint64) string {
	b := make([]byte, 0, 20)
	for v >= 10 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(append([]byte{byte('0' + v)}, b...))
}

// CB-6: only a typed block error shows the block page; CB-7: a redirect
// to a blocked site names the blocked URL and "Proceed" allows its host.
func TestContentBlockRedirectHop(t *testing.T) {
	if isBlockedByClient(errors.New("bad Location: net::ERR_BLOCKED_BY_CLIENT")) {
		t.Error("error text recognised as a block")
	}
	if !isBlockedByClient(&netload.BlockedError{}) || !isBlockedByClient(netload.ErrBlockedByClient) {
		t.Error("typed block not recognised")
	}
	target := newServer(t, map[string]string{"/p": `<!doctype html><title>t</title><p id=real>real</p>`})
	blockedURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/p"
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, blockedURL, http.StatusFound)
	}))
	t.Cleanup(hop.Close)
	tp, svc := cbTestPage(t, "||localhost^$document\n", nil)
	tp.load(hop.URL + "/r")
	txt := ""
	tp.waitFor("block page", func(d *Doc) bool { txt = cbDocText(d.Document()); return strings.Contains(txt, "Page blocked") })
	if !strings.Contains(txt, "redirected to") || !strings.Contains(txt, "localhost") || !strings.Contains(txt, "Blocked by: Browser configuration") {
		t.Errorf("block page: %s", txt)
	}
	if strings.Contains(txt, "||localhost^") {
		t.Error("block page shows the rule's text")
	}
	var proceed *dom.Node
	tp.do(func(d *Doc) {
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if cl, _ := e.GetAttribute("class"); e.Type == dom.ElementNode && cl == "btn" {
				proceed = e
				e.SetAttribute("id", "proceed")
			}
			return true
		})
	})
	if proceed == nil {
		t.Fatal("no proceed link")
	}
	waitInputDelay(t, tp)
	tp.click("proceed")
	tp.waitFor("real page", func(d *Doc) bool { return hasBox(d, "real") })
	if svc.DocumentList(cbURL(blockedURL)) != "Browser configuration" {
		t.Error("DocumentList")
	}
	_ = time.Second
}

// CB-4: text chosen by a list or a page loses control and bidi
// characters before it is shown.
func TestCBSafeText(t *testing.T) {
	for in, want := range map[string]string{
		"abc":                    "abc",
		"a\u202eb\u2066c\u200fd": "abcd",
		"x\ny\x00z\x1b":          "xyz",
		"\xff\xfe":               "\uFFFD\uFFFD",
		"zero\u200bwidth":        "zerowidth",
	} {
		if got := cbSafeText(in, 100); got != want {
			t.Errorf("cbSafeText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cbSafeText(strings.Repeat("é", 100), 11); len(got) > 11+len("…") {
		t.Errorf("not bounded: %q", got)
	}
}

// CB-10: list rules do not reach the PDF viewer (its controls are
// elements of a document at the PDF's URL).
func TestContentBlockPDFViewerUnfiltered(t *testing.T) {
	tp, _ := cbTestPage(t, "##div\n##.page\n###pages\n", nil)
	s := pdfServer(t, testPDF(2))
	tp.load(s.URL + "/doc.pdf")
	tp.do(func(d *Doc) {
		if d.ds.pdf == nil {
			t.Fatal("no PDF viewer")
		}
		if d.ds.cb.cosm != nil {
			t.Error("cosmetic filtering in the PDF viewer")
		}
		if !hasBox(d, "pages") {
			t.Error("list rule hid the viewer")
		}
	})
}

func cbURL(s string) *url.URL { u, _ := url.Parse(s); return u }
