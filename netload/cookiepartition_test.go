package netload

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCookiePartitionKey(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.news.example/a?b":    "https://news.example",
		"http://news.example:8080/":       "http://news.example",
		"wss://chat.news.example/":        "https://news.example",
		"ws://chat.news.example/":         "http://news.example",
		"https://NEWS.example./":          "https://news.example",
		"https://user.github.io/":         "https://user.github.io", // PSL private section
		"http://127.0.0.1:9/":             "http://127.0.0.1",
		"http://[::1]:9/":                 "http://[::1]",
		"blob:https://a.news.example/x-y": "https://news.example",
		"data:text/html,x":                "",
		"file:///etc/passwd":              "",
		"about:blank":                     "",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := CookiePartitionKey(u); got != want {
			t.Errorf("CookiePartitionKey(%s) = %q, want %q", in, got, want)
		}
	}
	if CookiePartitionKey(nil) != "" {
		t.Error("nil URL has a partition key")
	}
	if got := PartitionKeySite("https://news.example"); got != "news.example" {
		t.Errorf("PartitionKeySite = %q", got)
	}
	for k, ok := range map[string]bool{"https://news.example": true, "http://[::1]": true, "https://": false,
		"ftp://x.example": false, "https://a b": false, "https://a/b": false, "": false} {
		if validPartitionKey(k) != ok {
			t.Errorf("validPartitionKey(%q) = %v", k, !ok)
		}
	}
}

// partitionFixture is a tracker embedded in two sites.
type partitionFixture struct {
	j                  *CookieJar
	tracker            *url.URL
	news, shop         CookieContext // tracker requests embedded in news / shop
	first              CookieContext // tracker as the top-level site
	newsNested         CookieContext // news.example embedded in a tracker frame inside news.example
	mode               ThirdPartyCookieMode
	mu                 sync.Mutex
	calls              []string
	none, partitioned  *http.Cookie
	partitionedNoSecur *http.Cookie
}

func newPartitionFixture(t *testing.T, mode ThirdPartyCookieMode) *partitionFixture {
	f := &partitionFixture{j: NewCookieJar(), mode: mode, tracker: mustURL(t, "https://cdn.tracker.example/p")}
	newsTop, shopTop := mustURL(t, "https://www.news.example/"), mustURL(t, "https://shop.example/")
	f.news = CookieContext{SiteForCookies: newsTop, TopLevelSite: newsTop}
	f.shop = CookieContext{SiteForCookies: shopTop, TopLevelSite: shopTop}
	f.first = CookieContext{SiteForCookies: mustURL(t, "https://tracker.example/")}
	f.newsNested = CookieContext{SiteForCookies: nullSite, TopLevelSite: newsTop}
	f.none = &http.Cookie{Name: "id", Value: "1", SameSite: http.SameSiteNoneMode, Secure: true}
	f.partitioned = &http.Cookie{Name: "chips", Value: "2", SameSite: http.SameSiteNoneMode, Secure: true, Partitioned: true}
	f.partitionedNoSecur = &http.Cookie{Name: "bad", Value: "3", SameSite: http.SameSiteNoneMode, Partitioned: true}
	f.j.SetThirdPartyPolicy(func(top, site string) ThirdPartyCookieMode {
		f.mu.Lock()
		f.calls = append(f.calls, top+"|"+site)
		f.mu.Unlock()
		return f.mode
	})
	return f
}

func TestCookiesPartitionMode(t *testing.T) {
	f := newPartitionFixture(t, ThirdPartyCookiesPartition)
	j, tr := f.j, f.tracker
	// a first-party cookie of the tracker
	j.SetCookiesFromResponse(tr, []*http.Cookie{{Name: "fp", Value: "0", SameSite: http.SameSiteNoneMode, Secure: true}}, f.first)
	// set while embedded in news.example: goes to news.example's partition
	j.SetCookiesFromResponse(tr, []*http.Cookie{f.none}, f.news)
	if got := j.CookieHeader(tr, f.news); got != "id=1" {
		t.Fatalf("embedded in news: %q, want only the partitioned id=1", got)
	}
	if got := j.CookieHeader(tr, f.shop); got != "" {
		t.Fatalf("embedded in shop sees %q: the partition leaked", got)
	}
	if got := j.CookieHeader(tr, f.first); got != "fp=0" {
		t.Fatalf("first-party tracker sees %q", got)
	}
	// the policy is asked with schemeful registrable domains
	f.mu.Lock()
	sawCall := false
	for _, c := range f.calls {
		if c == "https://news.example|https://tracker.example" {
			sawCall = true
		}
	}
	f.mu.Unlock()
	if !sawCall {
		t.Fatalf("policy calls %v", f.calls)
	}
	// document.cookie of the embedded frame
	if !j.SetDocumentCookieIn(tr, nullSite, mustURL(t, "https://news.example/"), "js=4; SameSite=None; Secure") {
		t.Fatal("document.cookie in a third-party frame refused in partition mode")
	}
	if got := j.DocumentCookieIn(tr, nullSite, mustURL(t, "https://news.example/x")); got != "id=1; js=4" {
		t.Fatalf("third-party document.cookie %q", got)
	}
	if got := j.DocumentCookieIn(tr, nullSite, mustURL(t, "https://shop.example/")); got != "" {
		t.Fatalf("shop partition sees %q", got)
	}
	// a partitioned cookie is stored with its key
	var keys []string
	for _, c := range j.All() {
		keys = append(keys, c.Name+"@"+c.Partition)
	}
	if strings.Join(keys, ",") != "fp@,id@https://news.example,js@https://news.example" {
		t.Fatalf("stored %v", keys)
	}
	// news.example's own cookies inside a cross-site frame (A embeds B
	// embeds A) come from its unpartitioned jar; SameSite still applies
	newsURL := mustURL(t, "https://news.example/api")
	j.SetCookiesFromResponse(newsURL, []*http.Cookie{{Name: "lax", Value: "5"}, {Name: "nn", Value: "6", SameSite: http.SameSiteNoneMode, Secure: true}},
		CookieContext{SiteForCookies: newsURL})
	if got := j.CookieHeader(newsURL, f.newsNested); got != "nn=6" {
		t.Fatalf("top-level site in a nested cross-site frame: %q", got)
	}
	// opaque top-level site: no partition, nothing
	opaque := CookieContext{SiteForCookies: nullSite, TopLevelSite: mustURL(t, "data:text/html,x")}
	if got := j.CookieHeader(tr, opaque); got != "" {
		t.Fatalf("opaque top-level site: %q", got)
	}
	j.SetCookiesFromResponse(tr, []*http.Cookie{{Name: "op", Value: "7", SameSite: http.SameSiteNoneMode, Secure: true}}, opaque)
	if j.Len() != 5 {
		t.Fatalf("cookie stored under an opaque top-level site: %d cookies", j.Len())
	}
	// a cross-site top-level navigation to the tracker is first-party
	nav := CookieContext{SiteForCookies: mustURL(t, "https://news.example/"), TopLevelNav: true}
	if got := j.CookieHeader(tr, nav); got != "fp=0" {
		t.Fatalf("top-level navigation: %q", got)
	}
}

func TestCookiesAllowModeCHIPS(t *testing.T) {
	f := newPartitionFixture(t, ThirdPartyCookiesAllow)
	j, tr := f.j, f.tracker
	j.SetCookiesFromResponse(tr, []*http.Cookie{f.none, f.partitioned, f.partitionedNoSecur}, f.news)
	if got := j.CookieHeader(tr, f.news); got != "id=1; chips=2" {
		t.Fatalf("news: %q", got)
	}
	if got := j.CookieHeader(tr, f.shop); got != "id=1" {
		t.Fatalf("shop: %q (the CHIPS cookie must stay in news.example's partition)", got)
	}
	if got := j.CookieHeader(tr, f.first); got != "id=1" {
		t.Fatalf("first party: %q", got)
	}
	// a site's own Partitioned cookie: first-party under its own site
	shopURL := mustURL(t, "https://shop.example/cart")
	shopFP := CookieContext{SiteForCookies: shopURL}
	j.SetCookiesFromResponse(shopURL, []*http.Cookie{{Name: "own", Value: "8", Secure: true, Partitioned: true, Path: "/"}}, shopFP)
	if got := j.CookieHeader(shopURL, shopFP); got != "own=8" {
		t.Fatalf("own partitioned cookie: %q", got)
	}
	if got := j.CookieHeader(shopURL, CookieContext{}); got != "own=8" {
		t.Fatalf("http.CookieJar context: %q", got)
	}
	inNews := CookieContext{SiteForCookies: f.news.SiteForCookies, TopLevelSite: f.news.TopLevelSite}
	if got := j.CookieHeader(shopURL, inNews); got != "" {
		t.Fatalf("shop embedded in news sees its own partitioned cookie: %q", got)
	}
}

func TestCookiesBlockMode(t *testing.T) {
	f := newPartitionFixture(t, ThirdPartyCookiesBlock)
	j, tr := f.j, f.tracker
	j.SetCookiesFromResponse(tr, []*http.Cookie{f.none, f.partitioned}, f.news)
	if j.Len() != 0 {
		t.Fatalf("block mode stored %d cookies", j.Len())
	}
	j.SetCookiesFromResponse(tr, []*http.Cookie{f.none}, f.first)
	if got := j.CookieHeader(tr, f.news); got != "" {
		t.Fatalf("block mode sent %q", got)
	}
	if got := j.CookieHeader(tr, f.first); got != "id=1" {
		t.Fatalf("first party %q", got)
	}
	if m := j.ThirdPartyMode(tr, f.news.TopLevelSite); m != ThirdPartyCookiesBlock {
		t.Fatalf("ThirdPartyMode = %d", m)
	}
	if m := j.ThirdPartyMode(mustURL(t, "https://img.news.example/"), f.news.TopLevelSite); m != ThirdPartyCookiesAllow {
		t.Fatalf("same-site ThirdPartyMode = %d", m)
	}
}

func TestPartitionedCookieLimits(t *testing.T) {
	f := newPartitionFixture(t, ThirdPartyCookiesPartition)
	big := strings.Repeat("v", 1000)
	for i := 0; i < 30; i++ {
		f.j.SetCookiesFromResponse(f.tracker, []*http.Cookie{{Name: fmt.Sprint("c", i), Value: big, SameSite: http.SameSiteNoneMode, Secure: true}}, f.news)
	}
	total := 0
	for _, c := range f.j.All() {
		total += len(c.Name) + len(c.Value)
	}
	if total > maxPartitionedBucketBytes || total == 0 {
		t.Fatalf("partition holds %d bytes", total)
	}
	// the newest cookie survived
	if !strings.Contains(f.j.CookieHeader(f.tracker, f.news), "c29=") {
		t.Fatal("newest partitioned cookie purged")
	}
	// many partitions stay under the jar-wide cap
	j := NewCookieJar()
	j.MaxTotal = 100
	j.SetThirdPartyPolicy(func(string, string) ThirdPartyCookieMode { return ThirdPartyCookiesPartition })
	for i := 0; i < 300; i++ {
		top := mustURL(t, fmt.Sprintf("https://site%d.example/", i))
		j.SetCookiesFromResponse(f.tracker, []*http.Cookie{{Name: "id", Value: "x", SameSite: http.SameSiteNoneMode, Secure: true}},
			CookieContext{SiteForCookies: top, TopLevelSite: top})
	}
	if n := j.Len(); n > 100 {
		t.Fatalf("jar holds %d cookies over its cap", n)
	}
}

func TestCookieSiteUsageAndRemoveSite(t *testing.T) {
	f := newPartitionFixture(t, ThirdPartyCookiesPartition)
	j, tr := f.j, f.tracker
	changes := 0
	j.OnChange = func() { changes++ }
	j.SetCookiesFromResponse(tr, []*http.Cookie{f.none}, f.news)
	j.SetCookiesFromResponse(tr, []*http.Cookie{f.none}, f.shop)
	newsURL := mustURL(t, "https://news.example/")
	j.SetCookiesFromResponse(newsURL, []*http.Cookie{{Name: "s", Value: "1", MaxAge: 3600}}, CookieContext{})
	us := j.SiteUsage()
	if len(us) != 2 || us[0].Site != "news.example" || us[0].Count != 1 || us[1].Site != "tracker.example" || us[1].Count != 2 || us[1].Partitioned != 2 {
		t.Fatalf("usage %+v", us)
	}
	if us[1].Bytes <= 0 {
		t.Fatal("no bytes counted")
	}
	// clearing news.example removes its cookies and the cookies kept in
	// its partition, not the tracker's other partitions
	changes = 0
	if n := j.RemoveSite("www.news.example"); n != 2 {
		t.Fatalf("RemoveSite removed %d", n)
	}
	if changes == 0 {
		t.Fatal("RemoveSite of persistent cookies did not call OnChange")
	}
	if got := j.CookieHeader(tr, f.shop); got != "id=1" {
		t.Fatalf("shop partition lost: %q", got)
	}
	if j.RemoveSite("tracker.example") != 1 || j.Len() != 0 {
		t.Fatalf("left %d", j.Len())
	}
	if j.RemoveSite("") != 0 {
		t.Fatal("empty site removed something")
	}
}

func TestCookiePartitionImport(t *testing.T) {
	now := time.Now()
	j := NewCookieJar()
	exp := now.Add(time.Hour)
	j.Import([]Cookie{
		{Name: "a", Value: "1", Domain: "tracker.example", Path: "/", Secure: true, SameSite: http.SameSiteNoneMode, Persistent: true, Expires: exp, Partition: "https://news.example"},
		{Name: "b", Value: "2", Domain: "tracker.example", Path: "/", Secure: true, Persistent: true, Expires: exp, Partition: "javascript:alert(1)"},
		{Name: "c", Value: "3", Domain: "tracker.example", Path: "/", Persistent: true, Expires: exp, Partition: "https://news.example"}, // not Secure
		{Name: "d", Value: "4", Domain: "tracker.example", Path: "/", Secure: true, SameSite: http.SameSiteNoneMode, Persistent: true, Expires: exp},
	})
	if j.Len() != 2 {
		t.Fatalf("imported %d cookies, want 2", j.Len())
	}
	j.SetThirdPartyPolicy(func(string, string) ThirdPartyCookieMode { return ThirdPartyCookiesPartition })
	top := mustURL(t, "https://news.example/")
	tr := mustURL(t, "https://tracker.example/")
	if got := j.CookieHeader(tr, CookieContext{SiteForCookies: top, TopLevelSite: top}); got != "a=1" {
		t.Fatalf("imported partition: %q", got)
	}
	if got := j.CookieHeader(tr, CookieContext{}); got != "d=4" {
		t.Fatalf("first party after import: %q", got)
	}
}

// The loader passes the top-level site of a nested cross-site frame's
// requests as the partition key, although their site for cookies is null.
func TestLoaderCookieContextTopLevelSite(t *testing.T) {
	l := &Loader{}
	top := mustURL(t, "https://news.example/")
	req := &Request{URL: mustURL(t, "https://tracker.example/x"), Dest: DestImage, Initiator: mustURL(t, "https://widget.example/"), TopLevel: top}
	ctx := l.cookieContext(req, req.URL, "GET")
	if ctx.SiteForCookies != nullSite || CookiePartitionKey(ctx.TopLevelSite) != "https://news.example" {
		t.Fatalf("context %+v", ctx)
	}
	nav := &Request{URL: mustURL(t, "https://tracker.example/"), Dest: DestDocument, Initiator: top}
	if ctx := l.cookieContext(nav, nav.URL, "GET"); ctx.TopLevelSite != nil || !ctx.TopLevelNav {
		t.Fatalf("navigation context %+v", ctx)
	}
}
