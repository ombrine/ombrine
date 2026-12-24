package contentblock

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

// Regression tests for the verified review findings (A1-A9, C1-C4, D2).

func cosSelectors(c *Cosmetic, classes ...string) string {
	if c == nil {
		return ""
	}
	for _, cl := range classes {
		c.NoteElement(cl, "")
	}
	return "," + strings.Join(c.Selectors(), ",") + ","
}

// A1: a page-only exception never lets a $document-blocked page through.
func TestReviewElemHideDoesNotLiftDocumentBlock(t *testing.T) {
	for _, opt := range []string{"elemhide", "generichide", "specifichide"} {
		e := build(t, "||evil.example^$document\n@@||evil.example^$"+opt+"\n")
		d := e.Check(&Request{URL: "https://evil.example/landing", Type: TypeDocument, SourceHost: "evil.example"})
		if !d.Blocked {
			t.Errorf("$%s exception lifted a $document block: %+v", opt, d)
		}
		if pf := e.CheckPage("https://evil.example/landing", "", false); pf.Document {
			t.Errorf("$%s set the Document flag: %+v", opt, pf)
		}
		s := New(Options{Rules: "||evil.example^$document\n@@||evil.example^$" + opt + "\n"})
		u := mustURL("https://evil.example/landing")
		if !s.Block(context.Background(), &netload.Request{URL: u, Dest: netload.DestDocument}, u, netload.BlockFetch) {
			t.Errorf("Service: $%s exception lifted a $document block", opt)
		}
	}
	// a full $document exception still does
	e := build(t, "||ok.example^$document\n@@||ok.example^$document\n")
	if e.Check(&Request{URL: "https://ok.example/", Type: TypeDocument, SourceHost: "ok.example"}).Blocked {
		t.Error("@@$document did not lift the block")
	}
}

// A2: page flags combined with type options keep the page flag and the
// request exception.
func TestReviewPageFlagWithTypeOptions(t *testing.T) {
	cases := []struct {
		rule string
		want func(PageFlags) bool
		typ  ReqType
	}{
		{"@@||site.example^$elemhide,script", func(p PageFlags) bool { return p.ElemHide }, TypeScript},
		{"@@||site.example^$generichide,image", func(p PageFlags) bool { return p.GenericHide }, TypeImage},
		{"@@||site.example^$specifichide,xmlhttprequest", func(p PageFlags) bool { return p.SpecificHide }, TypeXHR},
		{"@@||site.example^$elemhide,~image", func(p PageFlags) bool { return p.ElemHide }, TypeScript},
	}
	for _, c := range cases {
		e := build(t, c.rule+"\n||site.example^\n")
		pf := e.CheckPage("https://site.example/page", "", false)
		if !c.want(pf) || pf.Document {
			t.Errorf("%s: page flags %+v", c.rule, pf)
		}
		if e.Check(&Request{URL: "https://site.example/x", Type: c.typ, SourceHost: "a.com", ThirdParty: true}).Blocked {
			t.Errorf("%s: the request exception for %v is gone", c.rule, c.typ)
		}
	}
}

// A3: @@$document does not override $document,important.
func TestReviewImportantDocumentBeatsDocumentException(t *testing.T) {
	s := New(Options{Rules: "||evil.example^$document,important\n@@||evil.example^$document\n"})
	u := mustURL("https://evil.example/page")
	if !s.Block(context.Background(), &netload.Request{URL: u, Dest: netload.DestDocument}, u, netload.BlockFetch) {
		t.Error("@@$document overrode $document,important")
	}
	s2 := New(Options{Rules: "||ok.example^$document\n@@||ok.example^$document\n"})
	u2 := mustURL("https://ok.example/page")
	if s2.Block(context.Background(), &netload.Request{URL: u2, Dest: netload.DestDocument}, u2, netload.BlockFetch) {
		t.Error("@@$document no longer lifts a plain $document block")
	}
}

// A4: deep hosts (many labels) do not bypass host, domain= or cosmetic
// rules.
func TestReviewDeepHosts(t *testing.T) {
	s := New(Options{Rules: "||ads.example.com^\n||cdn.example/ad.js$domain=news.example\nnews.example##.ad-box\n"})
	top := mustURL("https://news.example/")
	for _, labels := range []int{17, 18, 20, 40, 100} {
		pre := strings.Repeat("a.", labels-3)
		u := mustURL("https://" + pre + "ads.example.com/x.js")
		if !s.Block(context.Background(), &netload.Request{URL: u, Dest: netload.DestScript, Initiator: top, TopLevel: top}, u, netload.BlockFetch) {
			t.Errorf("%d-label host bypassed ||ads.example.com^", labels)
		}
		src := pre + "news.example"
		if !s.Engine().Check(&Request{URL: "https://cdn.example/ad.js", Type: TypeScript, SourceHost: src, ThirdParty: true}).Blocked {
			t.Errorf("%d-label source host bypassed domain=news.example", labels)
		}
		if got := cosSelectors(s.Engine().Cosmetic(src, PageFlags{})); !strings.Contains(got, ",.ad-box,") {
			t.Errorf("%d-label host bypassed news.example##.ad-box: %s", labels, got)
		}
	}
	// a rule naming a deep host itself still matches it
	deep := strings.Repeat("b.", 20) + "deep.example"
	e := build(t, "||"+deep+"^\n")
	if !e.Check(&Request{URL: "https://" + deep + "/x", Type: TypeImage, SourceHost: "x.com", ThirdParty: true}).Blocked {
		t.Error("a rule naming a deep host does not match it")
	}
	// entity domains on deep hosts
	e2 := build(t, "google.*##.g-ad\n")
	if got := cosSelectors(e2.Cosmetic(strings.Repeat("c.", 12)+"google.co.uk", PageFlags{})); !strings.Contains(got, ",.g-ad,") {
		t.Errorf("deep host lost its entity rule: %s", got)
	}
}

// A5: a cosmetic rule's ~domain applies to that rule only.
func TestReviewCosmeticNegationPerRule(t *testing.T) {
	if got := cosSelectors(build(t, "~example.com,sub.example.com##.ad\n").Cosmetic("sub.example.com", PageFlags{})); !strings.Contains(got, ",.ad,") {
		t.Errorf("~example.com,sub.example.com##.ad did not apply on sub.example.com: %s", got)
	}
	if got := cosSelectors(build(t, "~example.com,sub.example.com##.ad\n").Cosmetic("example.com", PageFlags{})); strings.Contains(got, ",.ad,") {
		t.Errorf("~example.com,sub.example.com##.ad applied on example.com: %s", got)
	}
	if got := cosSelectors(build(t, "##.ad\nexample.com,~sub.example.com##.ad\n").Cosmetic("sub.example.com", PageFlags{}), "ad"); !strings.Contains(got, ",.ad,") {
		t.Errorf("a specific rule's ~domain suppressed the generic ##.ad: %s", got)
	}
	if got := cosSelectors(build(t, "example.com,~sub.example.com##.ad\nsub.example.com##.ad\n").Cosmetic("sub.example.com", PageFlags{})); !strings.Contains(got, ",.ad,") {
		t.Errorf("a rule's ~domain suppressed another rule: %s", got)
	}
	if got := cosSelectors(build(t, "example.com,~sub.example.com##.ad\n").Cosmetic("deeper.sub.example.com", PageFlags{})); strings.Contains(got, ",.ad,") {
		t.Errorf("~sub.example.com did not exclude its subdomain: %s", got)
	}
	if got := cosSelectors(build(t, "##.ad\nexample.com,~sub.example.com#@#.ad\n").Cosmetic("sub.example.com", PageFlags{}), "ad"); !strings.Contains(got, ",.ad,") {
		t.Errorf("an exception's ~domain was ignored: %s", got)
	}
	if got := cosSelectors(build(t, "##.ad\nexample.com,~sub.example.com#@#.ad\n").Cosmetic("example.com", PageFlags{}), "ad"); strings.Contains(got, ",.ad,") {
		t.Errorf("the exception no longer applies on example.com: %s", got)
	}
	e := build(t, "*,~example.com##.ad\n")
	if got := cosSelectors(e.Cosmetic("other.org", PageFlags{}), "ad"); !strings.Contains(got, ",.ad,") {
		t.Errorf("*,~example.com##.ad was dropped: %s (%+v)", got, e.Stats())
	}
	if got := cosSelectors(e.Cosmetic("www.example.com", PageFlags{}), "ad"); strings.Contains(got, ",.ad,") {
		t.Errorf("*,~example.com##.ad applied on www.example.com: %s", got)
	}
	// generic rules: excluded only where every generic rule excludes
	e2 := build(t, "~a.com##.x\n~a.com,~b.com##.x\n")
	if got := cosSelectors(e2.Cosmetic("b.com", PageFlags{}), "x"); !strings.Contains(got, ",.x,") {
		t.Errorf("~a.com##.x should still apply on b.com: %s", got)
	}
	if got := cosSelectors(e2.Cosmetic("a.com", PageFlags{}), "x"); strings.Contains(got, ",.x,") {
		t.Errorf(".x applied on a.com: %s", got)
	}
	// and a specific rule still applies where a generic one is excluded
	e3 := build(t, "~a.com##.y\na.com##.y\n")
	if got := cosSelectors(e3.Cosmetic("a.com", PageFlags{})); !strings.Contains(got, ",.y,") {
		t.Errorf("a.com##.y lost to ~a.com##.y: %s", got)
	}
	// survives the cache
	d, _, err := Decode(e.Encode("m"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cosSelectors(d.Cosmetic("www.example.com", PageFlags{}), "ad"); strings.Contains(got, ",.ad,") {
		t.Errorf("decoded: *,~example.com##.ad applied on www.example.com: %s", got)
	}
}

// A6: $ping / $beacon rules are kept and match ping requests.
func TestReviewPingRules(t *testing.T) {
	e := build(t, "*$ping\n||t.example/b$beacon\n")
	if e.Stats().Network != 2 {
		t.Fatalf("ping rules dropped: %+v", e.Stats())
	}
	if !e.Check(&Request{URL: "https://any.example/collect", Type: TypePing, SourceHost: "x.com", ThirdParty: true}).Blocked {
		t.Error("*$ping did not block a ping")
	}
	if e.Check(&Request{URL: "https://any.example/collect", Type: TypeXHR, SourceHost: "x.com", ThirdParty: true}).Blocked {
		t.Error("*$ping blocked an XHR")
	}
	// "*" alone for other types is still refused
	if build(t, "*$script\n").Stats().Network != 0 {
		t.Error("*$script accepted")
	}
}

// A7: negated non-negatable options are rejected.
func TestReviewNegatedOptions(t *testing.T) {
	e := build(t, "||ads.example^\n||ads.example^$~badfilter\n")
	if !e.Check(&Request{URL: "https://ads.example/a.js", Type: TypeScript, SourceHost: "x.com", ThirdParty: true}).Blocked {
		t.Error("$~badfilter cancelled the rule")
	}
	e2 := build(t, "@@||site.example^$~elemhide\n@@||site2.example^$~generichide\n@@||site3.example^$~specifichide\n")
	if e2.Stats().Network != 0 {
		t.Errorf("negated page options accepted: %+v", e2.Stats())
	}
}

// A8: hosts-file lines that block nothing add no rule; /ads/ is a regex.
func TestReviewHostsAndSlashRegex(t *testing.T) {
	b := NewBuilder()
	b.AddList("hosts", []byte("127.0.0.1 localhost\n0.0.0.0 localhost.localdomain\n0.0.0.0 0.0.0.0\n0.0.0.0 real.test\n"))
	e := b.Build()
	if e.Stats().Network != 1 || e.Stats().NoToken != 0 {
		t.Errorf("hosts lines: %+v", e.Stats())
	}
	e2 := build(t, "/ads/\n")
	if !e2.Check(&Request{URL: "https://x.com/myads.js", Type: TypeScript, SourceHost: "x.com"}).Blocked {
		t.Error("/ads/ is not the regex ads")
	}
	if e2.Check(&Request{URL: "https://x.com/other.js", Type: TypeScript, SourceHost: "x.com"}).Blocked {
		t.Error("/ads/ blocks everything")
	}
}

// A9: frames inherit their page's page flags.
func TestReviewFramesInheritPageFlags(t *testing.T) {
	s := New(Options{Rules: "@@||parent.example^$elemhide\n@@||parent2.example^$generichide\n##.ad-banner\nframe.example##.frame-ad\n"})
	frame := mustURL("https://frame.example/embed")
	p1 := mustURL("https://parent.example/")
	if c := s.NewPage(p1, nil).Cosmetic(frame, p1); c != nil {
		t.Errorf("frame of an $elemhide page is filtered: %s", cosSelectors(c, "ad-banner"))
	}
	p2 := mustURL("https://parent2.example/")
	if got := cosSelectors(s.NewPage(p2, nil).Cosmetic(frame, p2), "ad-banner"); strings.Contains(got, ".ad-banner") || !strings.Contains(got, ".frame-ad") {
		t.Errorf("frame of a $generichide page: %s", got)
	}
	// nested: the flags of an intermediate frame carry down
	pg := s.NewPage(mustURL("https://top.example/"), nil)
	mid := mustURL("https://parent.example/mid")
	_, mf := pg.CosmeticFor(mid, mustURL("https://top.example/"), PageFlags{})
	if !mf.ElemHide {
		t.Fatalf("the $elemhide frame's flags: %+v", mf)
	}
	c, fl := pg.CosmeticFor(frame, mid, mf)
	if c != nil || !fl.ElemHide {
		t.Errorf("nested frame under an $elemhide frame: %v %+v", c != nil, fl)
	}
}

// C1: no list downloads while blocking is off (unless a site turns it on).
func TestReviewNoDownloadsWhileOff(t *testing.T) {
	prof := profile.OpenInMemory()
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.ContentBlocking = false }); err != nil {
		t.Fatal(err)
	}
	ff := newFake()
	pol := PolicyFromPrefs(prof.Prefs())
	s := New(Options{Fetch: ff.fetch, Policy: &pol})
	s.updateDue(context.Background())
	if n := ff.count(listURL("easylist")) + ff.count(listURL("easyprivacy")); n > 0 {
		t.Errorf("lists downloaded with blocking off: %v", ff.calls)
	}
	if err := prof.Prefs().SetSite("news.example", profile.SiteSettings{ContentBlocking: profile.ToggleAllow}); err != nil {
		t.Fatal(err)
	}
	s.SetPolicy(PolicyFromPrefs(prof.Prefs()))
	s.updateDue(context.Background())
	if ff.count(listURL("easylist")) == 0 {
		t.Error("a site with blocking on gets no lists")
	}
}

// C2: requests without a Page are not judged by a page made under an
// older policy, and a closed page is forgotten.
func TestReviewStaleLivePage(t *testing.T) {
	s := New(Options{Rules: "||ads.test^\n"})
	top := mustURL("https://news.example/article")
	pg := s.NewPage(top, nil)
	s.SetPolicy(Policy{Enabled: false})
	u := mustURL("https://ads.test/x.js")
	req := &netload.Request{URL: u, Dest: netload.DestEmpty, Initiator: top, TopLevel: top}
	if s.Block(context.Background(), req, u, netload.BlockFetch) {
		t.Error("blocked through a live page of the old policy")
	}
	s.SetPolicy(Policy{Enabled: true})
	pg2 := s.NewPage(top, nil)
	if s.livePage(top) != pg2 {
		t.Fatal("live page not found")
	}
	pg2.Close()
	if s.livePage(top) != nil {
		t.Error("a closed page is still live")
	}
	pg.Close() // older page: no effect, no panic
}

// C3: a redirect to cleartext is refused before anything is sent to it.
func TestReviewListRedirectNoCleartextHop(t *testing.T) {
	var plainHits atomic.Int64
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		w.Write([]byte("! Title: Plain\n||plain.test^\n"))
	}))
	defer plain.Close()
	final := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("! Title: OK\n||ok.test^\n"))
	}))
	defer final.Close()
	var start *httptest.Server
	start = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/direct":
			http.Redirect(w, r, plain.URL+"/x", http.StatusFound)
		case "/good":
			http.Redirect(w, r, final.URL+"/list.txt", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, start.URL+"/loop", http.StatusFound)
		}
	}))
	defer start.Close()
	l := &netload.Loader{Client: start.Client(), AllowPrivateNetwork: true, MaxBodySize: MaxListBytes}
	l.Client.Transport = start.Client().Transport
	fetch := HTTPFetcher(l)
	if _, err := fetch(context.Background(), start.URL+"/direct"); err == nil {
		t.Error("https->http redirect accepted")
	}
	if plainHits.Load() != 0 {
		t.Errorf("the cleartext server was contacted %d times", plainHits.Load())
	}
	if _, err := fetch(context.Background(), start.URL+"/loop"); err == nil {
		t.Error("a redirect loop was followed")
	}
}

// C4: an error body served with 200 never replaces a list; a list whose
// file is gone is downloaded again.
func TestReviewListErrorBodiesAndMissingFile(t *testing.T) {
	for _, body := range []string{
		`<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code></Error>`,
		`{"error":"rate limited"}`,
		"\ufeff<!DOCTYPE html><title>503</title>",
	} {
		if looksLikeFilterList([]byte(body)) {
			t.Errorf("accepted as a list: %q", body)
		}
	}
	if !looksLikeFilterList([]byte("[Adblock Plus 2.0]\n||a^\n")) {
		t.Error("a real list header refused")
	}
	dir := t.TempDir()
	ff := newFake()
	s := New(Options{Dir: dir, Fetch: ff.fetch})
	s.updateDue(context.Background())
	if !blocks(s, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Fatal("initial list does not block")
	}
	ff.mu.Lock()
	ff.body[listURL("easylist")] = `<?xml version="1.0"?><Error><Code>AccessDenied</Code></Error>`
	ff.mu.Unlock()
	s.UpdateNow()
	s.updateDue(context.Background())
	if !blocks(s, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Error("an XML error body replaced the list")
	}
	// only lists.json survives: the lists are downloaded again
	meta, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		t.Fatal(err)
	}
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, metaFile), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	ff2 := newFake()
	s2 := New(Options{Dir: dir2, Fetch: ff2.fetch})
	waitFor(t, "rebuild", func() bool { return !s2.Status().Building })
	s2.updateDue(context.Background())
	if !blocks(s2, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Error("a list whose file is gone was not downloaded again")
	}
}

// D2: hostile patterns and class lists stay cheap.
func TestReviewQuadraticMatching(t *testing.T) {
	var list strings.Builder
	for i := 0; i < 200; i++ {
		list.WriteString(strings.Repeat("^", 300+i))
		list.WriteString("!\n")
		list.WriteString("a" + strings.Repeat("^a", 100+i) + "|\n")
	}
	e := build(t, list.String())
	for _, u := range []string{
		"https://x.com/" + strings.Repeat("/", 20000),
		"https://x.com/" + strings.Repeat("a/", 10000),
		"https://x.com/" + strings.Repeat("aa/", 7000) + "?" + strings.Repeat("a&", 2000),
	} {
		start := time.Now()
		e.Check(&Request{URL: u, Type: TypeScript, SourceHost: "x.com"})
		if d := time.Since(start); d > 150*time.Millisecond {
			t.Errorf("one Check took %v", d)
		}
	}
	var cls strings.Builder
	var rules strings.Builder
	for i := 0; i < 4000; i++ {
		cls.WriteString("c" + itoa(i) + " ")
		rules.WriteString("x.com##.c" + itoa(i) + "\n")
	}
	c := build(t, rules.String()).Cosmetic("x.com", PageFlags{})
	c.Sheets()
	start := time.Now()
	c.AttrMatters("class", cls.String(), cls.String()+"other", true, true)
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("AttrMatters took %v", d)
	}
}

// Matching is still exact after the D2 changes.
func TestReviewGlobSemantics(t *testing.T) {
	cases := []struct {
		p      string
		flags  uint16
		u      string
		expect bool
	}{
		{"ab^", fRightAnchor, "https://x/ab", true},
		{"ab^", fRightAnchor, "https://x/ab/", true},
		{"ab^", fRightAnchor, "https://x/ab/c", false},
		{"a^^^", 0, "https://x/a//", true},
		{"a^^^", 0, "https://x/a/b/c", false},
		{"a^^", 0, "https://x/b/a/", true},
		{"a^^", 0, "https://x/b/a", false},
		{"a^^", 0, "https://x/a/", true},
		{"x*y^", fRightAnchor, "https://h/x1y", true},
		{"x*y^", fRightAnchor, "https://h/x1y2", false},
		{"/b^c", 0, "https://h/a/b/c", true},
		{"z^", 0, "https://h/z", true},
		{"", fRightAnchor, "https://h/z", true},
	}
	for _, c := range cases {
		hs, he, _ := hostSpan(c.u)
		if got := matchPattern(c.p, c.flags, c.u, hs, he); got != c.expect {
			t.Errorf("%q flags %b on %q: %v, want %v", c.p, c.flags, c.u, got, c.expect)
		}
	}
	toks := []uint32{1, 2, 1, 3, 2, 4}
	if n := dedupTokens(toks); n != 4 || toks[0] != 1 || toks[1] != 2 || toks[2] != 3 || toks[3] != 4 {
		t.Errorf("dedupTokens: %v", toks[:n])
	}
}

// Pause blocking everywhere.
func TestPauseEverywhere(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	s := New(Options{Rules: "||ads.test^\n", Now: clock})
	top := "https://news.example/"
	if !blocks(s, "https://ads.test/x.js", netload.DestScript, top) {
		t.Fatal("not blocking")
	}
	s.Pause(5 * time.Minute)
	if p, until := s.Paused(); !p || !until.Equal(now.Add(5*time.Minute)) {
		t.Errorf("Paused: %v %v", p, until)
	}
	if blocks(s, "https://ads.test/x.js", netload.DestScript, top) {
		t.Error("blocking while paused")
	}
	pg := s.NewPage(mustURL(top), nil)
	if pg.Enabled() || pg.Cosmetic(mustURL(top), nil) != nil {
		t.Error("a page opened while paused is filtered")
	}
	now = now.Add(6 * time.Minute)
	if p, _ := s.Paused(); p {
		t.Error("still paused after the deadline")
	}
	if !blocks(s, "https://ads.test/x.js", netload.DestScript, top) {
		t.Error("not blocking after the pause")
	}
	s.Pause(0)
	if p, until := s.Paused(); !p || !until.IsZero() {
		t.Errorf("pause until resume: %v %v", p, until)
	}
	s.Resume()
	if p, _ := s.Paused(); p || !blocks(s, "https://ads.test/x.js", netload.DestScript, top) {
		t.Error("Resume did not resume")
	}
	s.Pause(1000 * time.Hour)
	if _, until := s.Paused(); until.After(now.Add(MaxPause)) {
		t.Error("pause longer than MaxPause")
	}
}

var _ = url.Parse
