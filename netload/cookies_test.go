package netload

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func jarSet(t *testing.T, j *CookieJar, rawurl, line string, ctx CookieContext) bool {
	t.Helper()
	c := parseSetCookie(line)
	if c == nil {
		t.Fatalf("unparsable %q", line)
	}
	return j.setOne(mustURL(t, rawurl), c, ctx)
}

func jarHdr(t *testing.T, j *CookieJar, rawurl string) string {
	t.Helper()
	return j.CookieHeader(mustURL(t, rawurl), CookieContext{})
}

// A Domain attribute must name the request host's registrable domain (the
// PSL private section included) or a subdomain of it, as in Chromium:
// tenants of a shared-hosting suffix cannot toss cookies to the parent.
func TestCookieDomainAbovePrivateSuffix(t *testing.T) {
	cases := []struct {
		host, domain string
		ok           bool
	}{
		{"evil.s3.amazonaws.com", "amazonaws.com", false},
		{"evil.us-east-1.elb.amazonaws.com", "amazonaws.com", false},
		{"evil.blob.core.windows.net", "windows.net", false},
		{"evil.blob.core.windows.net", "core.windows.net", false},
		{"evil.global.ssl.fastly.net", "fastly.net", false},
		{"evil.app.os.fedoraproject.org", "fedoraproject.org", false},
		{"evil.user.srcf.net", "srcf.net", false},
		{"evil.github.io", "github.io", false}, // the suffix itself
		{"evil.co.uk", "co.uk", false},
		// the host's own registrable domain and subdomains of it
		{"a.evil.s3.amazonaws.com", "evil.s3.amazonaws.com", true},
		{"evil.github.io", "evil.github.io", true},
		{"a.b.example.com", "example.com", true},
		{"a.b.example.com", "b.example.com", true},
		{"a.b.example.com.", "example.com.", true},
		{"www.example.co.uk", "example.co.uk", true},
	}
	for _, tc := range cases {
		j := NewCookieJar()
		u := "https://" + tc.host + "/"
		if got := jarSet(t, j, u, "sid=x; Secure; Path=/; Domain="+tc.domain, CookieContext{}); got != tc.ok {
			t.Errorf("%s: Domain=%s accepted=%v, want %v", tc.host, tc.domain, got, tc.ok)
		}
	}
	// the victim's own cookie cannot be overwritten or deleted either
	j := NewCookieJar()
	jarSet(t, j, "https://signin.amazonaws.com/", "sid=good; Secure; Domain=amazonaws.com", CookieContext{})
	jarSet(t, j, "https://evil.s3.amazonaws.com/", "sid=evil; Secure; Domain=amazonaws.com", CookieContext{})
	jarSet(t, j, "https://evil.s3.amazonaws.com/", "sid=; Secure; Domain=amazonaws.com; Max-Age=0", CookieContext{})
	if h := jarHdr(t, j, "https://console.amazonaws.com/"); h != "sid=good" {
		t.Errorf("victim cookie: %q", h)
	}
}

// __Http- and __Host-Http- cookies: Set-Cookie only, HttpOnly and Secure.
func TestCookieHttpPrefixes(t *testing.T) {
	cases := []struct {
		line   string
		script bool
		ok     bool
	}{
		{"__Http-a=1; Secure; Path=/", true, false},
		{"__Http-a=1; Secure; HttpOnly", false, true},
		{"__Http-a=1; Secure", false, false},
		{"__Http-a=1; HttpOnly", false, false},
		{"__HTTP-a=1; Secure; HttpOnly", false, true},
		{"__Host-Http-c=1; Secure; Path=/", true, false},
		{"__Host-Http-c=1; Secure; HttpOnly; Path=/", false, true},
		{"__Host-Http-c=1; Secure; HttpOnly; Path=/; Domain=example.com", false, false},
		{"__Host-Http-c=1; Secure; Path=/", false, false},
		{"=__Http-x=1", false, false}, // nameless disguise
		{"=__Host-Http-x=1", false, false},
	}
	for _, tc := range cases {
		j := NewCookieJar()
		var got bool
		if tc.script {
			got = j.SetDocumentCookie(mustURL(t, "https://www.example.com/"), nil, tc.line)
		} else {
			got = jarSet(t, j, "https://www.example.com/", tc.line, CookieContext{})
		}
		if got != tc.ok {
			t.Errorf("%q (script %v): accepted=%v, want %v", tc.line, tc.script, got, tc.ok)
		}
	}
	// a plain http URL cannot set them
	if jarSet(t, NewCookieJar(), "http://www.example.com/", "__Http-a=1; HttpOnly", CookieContext{}) {
		t.Error("__Http- cookie from http accepted")
	}
}

// Saved cookies of "example.com." stay cookies of "example.com." (and
// saved cookies that break the prefix rules are dropped).
func TestCookieImportKeepsTrailingDot(t *testing.T) {
	j := NewCookieJar()
	jarSet(t, j, "https://example.com./", "__Host-sid=fromdot; Secure; Path=/; Max-Age=3600", CookieContext{})
	jarSet(t, j, "https://example.com./", "d=fromdot; Domain=example.com.; Max-Age=3600", CookieContext{})
	j2 := NewCookieJar()
	all := j.All()
	all = append(all,
		Cookie{Name: "__Host-x", Value: "1", Domain: "example.com", Path: "/", HostOnly: false, Secure: true},
		Cookie{Name: "__Http-y", Value: "1", Domain: "example.com", Path: "/", HostOnly: true, Secure: true},
		Cookie{Name: "z", Value: "1", Domain: "com.", Path: "/"})
	j2.Import(all)
	if h := jarHdr(t, j2, "https://example.com./"); h != "__Host-sid=fromdot; d=fromdot" {
		t.Errorf("dot host after import: %q", h)
	}
	if h := jarHdr(t, j2, "https://example.com/"); h != "" {
		t.Errorf("no-dot host after import: %q", h)
	}
	if h := jarHdr(t, j2, "https://www.example.com/"); h != "" {
		t.Errorf("subdomain of the no-dot host after import: %q", h)
	}
	if n := j2.Len(); n != 2 {
		t.Errorf("import kept %d cookies, want 2: %+v", n, j2.All())
	}
}

// One navigation through 17 attacker registrable domains setting 180
// cookies each must not flush other sites' cookies: the jar-wide purge
// takes from the domains holding the most cookies.
func TestCookieGlobalPurgeSparesOtherSites(t *testing.T) {
	j := NewCookieJar()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j.now = func() time.Time { return now }
	jarSet(t, j, "https://bank.test/", "sid=SECRET; Secure; HttpOnly", CookieContext{})
	jarSet(t, j, "http://news.test/", "pref=1", CookieContext{})
	jarSet(t, j, "http://old.test/", "o=1", CookieContext{}) // never used again
	for d := 0; d < 17; d++ {
		for i := 0; i < 180; i++ {
			now = now.Add(time.Millisecond)
			jarSet(t, j, fmt.Sprintf("http://evil%d.test/", d), fmt.Sprintf("c%d=x", i), CookieContext{})
		}
	}
	if n := j.Len(); n > DefaultMaxCookiesTotal {
		t.Errorf("jar holds %d cookies, cap %d", n, DefaultMaxCookiesTotal)
	}
	if h := jarHdr(t, j, "https://bank.test/"); h != "sid=SECRET" {
		t.Errorf("bank cookie evicted: %q", h)
	}
	if h := jarHdr(t, j, "http://news.test/"); h != "pref=1" {
		t.Errorf("news cookie evicted: %q", h)
	}
	// cookies unused for over 30 days go first, whatever their site
	now = now.Add(31 * 24 * time.Hour)
	jarHdr(t, j, "https://bank.test/") // used: safe
	for i := 0; i < 400; i++ {
		jarSet(t, j, fmt.Sprintf("http://fresh%d.test/", i), "f=1", CookieContext{})
	}
	if h := jarHdr(t, j, "https://bank.test/"); h != "sid=SECRET" {
		t.Errorf("recently used bank cookie evicted: %q", h)
	}
	if h := jarHdr(t, j, "http://old.test/"); h != "" {
		t.Errorf("the least recently used stale cookie survived the purge: %q", h)
	}
	if h := jarHdr(t, j, "http://fresh399.test/"); h != "f=1" {
		t.Errorf("new cookie: %q", h)
	}
}

// The per-domain purge follows Chromium: 180 -> 150, low priority first,
// non-Secure before Secure, quotas of the most recently used cookies of
// each priority kept.
func TestCookieDomainPurgeOrder(t *testing.T) {
	j := NewCookieJar()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j.now = func() time.Time { return now }
	set := func(line string) {
		now = now.Add(time.Second)
		if !jarSet(t, j, "https://site.test/", line, CookieContext{}) {
			t.Fatalf("rejected %q", line)
		}
	}
	for i := 0; i < 20; i++ {
		set(fmt.Sprintf("sec%d=1; Secure", i))
	}
	for i := 0; i < 10; i++ {
		set(fmt.Sprintf("hi%d=1; Priority=High", i))
	}
	for i := 0; i < 40; i++ {
		set(fmt.Sprintf("lo%d=1; Priority=Low", i))
	}
	for i := 0; i < 111; i++ { // 181 in all
		set(fmt.Sprintf("med%d=1", i))
	}
	h := jarHdr(t, j, "https://site.test/")
	count := func(prefix string) int {
		n := 0
		for _, kv := range strings.Split(h, "; ") {
			if strings.HasPrefix(kv, prefix) {
				n++
			}
		}
		return n
	}
	// 31 to go: 10 low ones over the low quota of 30, then 21 medium
	// non-Secure ones, least recently used first
	if got := [4]int{count("sec"), count("hi"), count("lo"), count("med")}; got != [4]int{20, 10, 30, 90} {
		t.Errorf("secure, high, low, medium kept = %v, want [20 10 30 90]", got)
	}
	if strings.Contains(h, "lo0=") || !strings.Contains(h, "lo39=") || strings.Contains(h, "med20=") || !strings.Contains(h, "med21=") {
		t.Errorf("not least recently used first: %s", h)
	}
}

// Chromium's 2-minute Lax+POST exception: cookies without an explicit
// SameSite attribute are sent on cross-site top-level unsafe navigations
// (e.g. SAML/OAuth/3DS POST callbacks) for 2 minutes after creation.
func TestCookieLaxPostException(t *testing.T) {
	j := NewCookieJar()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	j.now = func() time.Time { return now }
	target := mustURL(t, "https://shop.test/callback")
	other := mustURL(t, "https://idp.test/login")
	first := CookieContext{SiteForCookies: target, TopLevelNav: true, TopLevelSite: target}

	jarSet(t, j, target.String(), "def=1; Path=/", first)
	jarSet(t, j, target.String(), "lax=2; Path=/; SameSite=Lax", first)
	jarSet(t, j, target.String(), "strict=3; Path=/; SameSite=Strict", first)
	jarSet(t, j, target.String(), "none=4; Path=/; SameSite=None; Secure", first)
	jarSet(t, j, target.String(), "badss=5; Path=/; SameSite=Bogus", first)

	postNav := CookieContext{SiteForCookies: other, TopLevelNav: true, Method: "POST", TopLevelSite: target}
	// Within 2 minutes: unspecified/invalid SameSite + SameSite=None are sent;
	// explicit SameSite=Lax and SameSite=Strict are withheld.
	if got := j.CookieHeader(target, postNav); got != "def=1; none=4; badss=5" {
		t.Fatalf("at 0s cross-site top-level POST: got %q, want %q", got, "def=1; none=4; badss=5")
	}
	now = now.Add(2 * time.Minute)
	if got := j.CookieHeader(target, postNav); got != "def=1; none=4; badss=5" {
		t.Fatalf("at 2m cross-site top-level POST: got %q, want %q", got, "def=1; none=4; badss=5")
	}
	// Subresource / iframe POST and script access never get Lax+POST.
	subPost := CookieContext{SiteForCookies: other, TopLevelNav: false, Method: "POST", TopLevelSite: other}
	if got := j.CookieHeader(target, subPost); got != "none=4" {
		t.Fatalf("cross-site subresource POST: got %q, want %q", got, "none=4")
	}
	scriptPost := CookieContext{SiteForCookies: other, TopLevelNav: true, Method: "POST", FromScript: true, TopLevelSite: other}
	if got := j.CookieHeader(target, scriptPost); got != "none=4" {
		t.Fatalf("cross-site script access: got %q, want %q", got, "none=4")
	}
	// After 2 minutes, default-Lax cookies are no longer sent on unsafe POST.
	now = now.Add(time.Second)
	if got := j.CookieHeader(target, postNav); got != "none=4" {
		t.Fatalf("at 2m1s cross-site top-level POST: got %q, want %q", got, "none=4")
	}
	// Top-level GET still sends both default-Lax and explicit SameSite=Lax.
	getNav := CookieContext{SiteForCookies: other, TopLevelNav: true, Method: "GET", TopLevelSite: target}
	if got := j.CookieHeader(target, getNav); got != "def=1; lax=2; none=4; badss=5" {
		t.Fatalf("at 2m1s cross-site top-level GET: got %q, want %q", got, "def=1; lax=2; none=4; badss=5")
	}
	// Re-setting an existing default-Lax cookie refreshes its 2-minute window
	// while keeping its original sort order (def before none).
	jarSet(t, j, target.String(), "def=refreshed; Path=/", first)
	if got := j.CookieHeader(target, postNav); got != "def=refreshed; none=4" {
		t.Fatalf("after overwrite cross-site top-level POST: got %q, want %q", got, "def=refreshed; none=4")
	}
	// Imported old cookies keep their old Created timestamp and do not get a fresh window.
	j2 := NewCookieJar()
	j2.now = func() time.Time { return now }
	j2.Import([]Cookie{{
		Name: "old", Value: "1", Domain: "shop.test", Path: "/", HostOnly: true,
		Created: now.Add(-5 * time.Minute), LastAccess: now.Add(-5 * time.Minute),
	}})
	if got := j2.CookieHeader(target, postNav); got != "" {
		t.Fatalf("imported old cookie sent on cross-site POST: %q", got)
	}
}
