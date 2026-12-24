package netload

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseSTS(t *testing.T) {
	for _, tc := range []struct {
		in     string
		ok     bool
		age    time.Duration
		subdom bool
	}{
		{"max-age=31536000", true, 31536000 * time.Second, false},
		{"max-age=600; includeSubDomains", true, 600 * time.Second, true},
		{`MAX-AGE="600" ; INCLUDESUBDOMAINS ; preload`, true, 600 * time.Second, true},
		{"max-age=0", true, 0, false},
		{"max-age=99999999999999999999", true, MaxHSTSAge, false},
		{"max-age=10;;; unknown=\"a;b\"", true, 10 * time.Second, false},
		{"includeSubDomains", false, 0, false},
		{"max-age=1; max-age=2", false, 0, false},
		{"max-age=-1", false, 0, false},
		{"max-age=1.5", false, 0, false},
		{"max-age=", false, 0, false},
		{"max-age=10; includeSubDomains=yes", false, 0, false},
		{"max-age=10; includeSubDomains; includesubdomains", false, 0, false},
		{"", false, 0, false},
	} {
		age, sub, ok := parseSTS(tc.in)
		if ok != tc.ok || (ok && (age != tc.age || sub != tc.subdom)) {
			t.Errorf("parseSTS(%q) = %v %v %v", tc.in, age, sub, ok)
		}
	}
}

func TestHSTSStore(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := &HSTS{DisablePreload: true, now: func() time.Time { return now }}
	changes := 0
	h.OnChange = func() { changes++ }
	h.ProcessHeader(mustURL(t, "https://Example.ORG./"), []string{"max-age=3600"})
	h.ProcessHeader(mustURL(t, "https://sub.example.net/"), []string{"max-age=3600; includeSubDomains"})
	h.ProcessHeader(mustURL(t, "http://plain.example/"), []string{"max-age=3600"})           // http: ignored
	h.ProcessHeader(mustURL(t, "https://192.0.2.1/"), []string{"max-age=3600"})              // IP: ignored
	h.ProcessHeader(mustURL(t, "https://[2001:db8::1]/"), []string{"max-age=3600"})          // IP: ignored
	h.ProcessHeader(mustURL(t, "https://first.example/"), []string{"bogus", "max-age=3600"}) // only the first header counts
	h.ProcessHeader(mustURL(t, "https://dup.example/"), []string{"max-age=1; max-age=3600"}) // invalid
	if changes != 2 {
		t.Errorf("OnChange called %d times", changes)
	}
	for host, want := range map[string]bool{
		"example.org": true, "EXAMPLE.org.": true, "www.example.org": false,
		"sub.example.net": true, "a.b.sub.example.net": true, "example.net": false,
		"plain.example": false, "192.0.2.1": false, "first.example": false, "dup.example": false,
	} {
		if got := h.ShouldUpgrade(host); got != want {
			t.Errorf("ShouldUpgrade(%q) = %v", host, got)
		}
	}
	// A more specific entry without includeSubDomains does not hide a
	// superdomain's includeSubDomains.
	h.ProcessHeader(mustURL(t, "https://x.sub.example.net/"), []string{"max-age=60"})
	if !h.ShouldUpgrade("y.x.sub.example.net") {
		t.Error("superdomain includeSubDomains ignored below a more specific entry")
	}
	// URL rewriting: port 80 -> default, other ports kept, ws -> wss.
	for in, want := range map[string]string{
		"http://example.org/a?b#c": "https://example.org/a?b#c",
		"http://example.org:80/":   "https://example.org/",
		"http://example.org:8080/": "https://example.org:8080/",
		"ws://example.org/sock":    "wss://example.org/sock",
		"https://example.org/":     "",
		"http://www.example.org/":  "",
		"ftp://example.org/":       "",
	} {
		u, ok := h.Upgrade(mustURL(t, in))
		if (want == "") == ok || (ok && u.String() != want) {
			t.Errorf("Upgrade(%s) = %v %v", in, u, ok)
		}
	}
	// Expiry and max-age=0.
	now = now.Add(2 * time.Hour)
	if h.ShouldUpgrade("example.org") {
		t.Error("expired entry still applies")
	}
	h.ProcessHeader(mustURL(t, "https://example.org/"), []string{"max-age=3600"})
	h.ProcessHeader(mustURL(t, "https://example.org/"), []string{"max-age=0"})
	if h.ShouldUpgrade("example.org") {
		t.Error("max-age=0 did not delete the entry")
	}
	// Entries/Import round trip with caps.
	h.ProcessHeader(mustURL(t, "https://keep.example/"), []string{"max-age=3600; includeSubDomains"})
	es := h.Entries()
	h2 := &HSTS{DisablePreload: true, now: func() time.Time { return now }}
	h2.Import(append(es, HSTSEntry{Host: "10.0.0.1", Expires: now.Add(time.Hour)},
		HSTSEntry{Host: "old.example", Expires: now.Add(-time.Hour)},
		HSTSEntry{Host: "far.example", Expires: now.Add(100 * 365 * 24 * time.Hour)},
		HSTSEntry{Host: "bad host/", Expires: now.Add(time.Hour)}))
	if !h2.ShouldUpgrade("a.keep.example") || h2.ShouldUpgrade("10.0.0.1") || h2.ShouldUpgrade("old.example") || !h2.ShouldUpgrade("far.example") {
		t.Errorf("import: %+v", h2.Entries())
	}
	for _, e := range h2.Entries() {
		if e.Expires.After(now.Add(MaxHSTSAge)) || e.Host == "bad host/" {
			t.Errorf("import kept %+v", e)
		}
	}
	// Bounded store.
	h3 := &HSTS{DisablePreload: true, MaxEntries: 10}
	for i := 0; i < 50; i++ {
		h3.ProcessHeader(mustURL(t, "https://h"+string(rune('a'+i%26))+string(rune('a'+i/26))+".example/"), []string{"max-age=3600"})
	}
	if n := len(h3.Entries()); n != 10 {
		t.Errorf("store holds %d entries, cap 10", n)
	}
}

func TestHSTSPreload(t *testing.T) {
	if n := HSTSPreloadBuiltinLen(); n < 90000 {
		t.Fatalf("preload list has %d entries", n)
	}
	for host, want := range map[string]bool{
		"github.com": true, "api.github.com": true, "foo.github.com": true,
		"www.google.com": true, "google.com": true, "maps.google.com": false,
		"mail.google.com": true, "x.mail.google.com": true,
		"anything.dev": true, "a.b.app": true, "dev": true,
		"example.com": false, "localhost": false, "127.0.0.1": false,
		"en.wikipedia.org": true, "WWW.PAYPAL.COM.": true,
		// Chromium entries without include_subdomains
		"gmail.com": true, "x.gmail.com": false, "paypal.com": true, "x.paypal.com": false,
		"at.search.yahoo.com": true, "x.at.search.yahoo.com": false,
		// with include_subdomains
		"stripe.com": true, "dashboard.stripe.com": true, "accounts.google.com": true,
		"a.b.accounts.google.com": true,
		// Ombrine's own additions (hsts_preload.txt): google.com above
		"": false, ".": false, "com": false, "[::1]": false, "github.com..": false,
	} {
		if got := IsHSTSPreloaded(host); got != want {
			t.Errorf("IsHSTSPreloaded(%q) = %v", host, got)
		}
	}
	h := NewHSTS()
	if u, ok := h.Upgrade(mustURL(t, "http://github.com/x")); !ok || u.String() != "https://github.com/x" {
		t.Errorf("preloaded upgrade: %v %v", u, ok)
	}
	// A preloaded host can't be removed by max-age=0.
	h.ProcessHeader(mustURL(t, "https://github.com/"), []string{"max-age=0"})
	if !h.ShouldUpgrade("github.com") {
		t.Error("max-age=0 removed a preloaded host")
	}
	if (&HSTS{DisablePreload: true}).ShouldUpgrade("github.com") {
		t.Error("DisablePreload ignored")
	}
}

// TestHSTSPreloadTable checks the embedded list: every curated entry is
// in it, its first and last lines are found, lookups allocate nothing,
// and corrupt or unsorted data yields an empty table, never a panic.
func TestHSTSPreloadTable(t *testing.T) {
	tab := hstsPreload()
	sc := bufio.NewScanner(strings.NewReader(hstsCuratedForTest(t)))
	curated := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		if ok, _ := tab.lookup(f[0]); !ok {
			t.Errorf("curated entry %q missing", f[0])
		}
		curated++
	}
	if curated < 200 {
		t.Fatalf("%d curated entries", curated)
	}
	first := tab.data[:strings.IndexByte(tab.data, '\n')]
	last := tab.data[strings.LastIndexByte(tab.data[:len(tab.data)-1], '\n')+1 : len(tab.data)-1]
	for _, l := range []string{first, last} {
		name, sub := splitHSTSLine(l)
		if ok, s := tab.lookup(name); !ok || s != sub {
			t.Errorf("lookup(%q) = %v %v", name, ok, s)
		}
	}
	for _, h := range []string{"", "0", "zzzzzzzz", "\xff", "-"} {
		if ok, _ := tab.lookup(h); ok {
			t.Errorf("lookup(%q) found", h)
		}
	}
	if n := testing.AllocsPerRun(100, func() {
		IsHSTSPreloaded("a.b.c.github.com")
		IsHSTSPreloaded("www.example.org")
	}); n != 0 {
		t.Errorf("IsHSTSPreloaded allocates %v times", n)
	}
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write([]byte(s))
		w.Close()
		return b.Bytes()
	}
	for _, bad := range [][]byte{nil, []byte("not gzip"), gz("b\na\n"), gz("a\na\n"), gz("a\nb"), gz("\n"), gz("a exact\n\n")} {
		if tb := inflateHSTSPreload(bad); tb.n != 0 || tb.data != "" {
			t.Errorf("inflate(%q) = %d entries", bad, tb.n)
		}
	}
	tb := inflateHSTSPreload(gz("a exact\nb\nc.d exact\n"))
	for h, want := range map[string][2]bool{"a": {true, false}, "b": {true, true}, "c.d": {true, false}, "c": {}, "d": {}, "a exact": {}} {
		if ok, sub := tb.lookup(h); ok != want[0] || sub != want[1] {
			t.Errorf("small table lookup(%q) = %v %v", h, ok, sub)
		}
	}
}

func hstsCuratedForTest(t *testing.T) string {
	b, err := os.ReadFile("hsts_preload.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestHSTSPreloadDynamic: header-learned entries add to the preload list
// and never weaken it.
func TestHSTSPreloadDynamic(t *testing.T) {
	h := NewHSTS()
	// gmail.com is preloaded without include_subdomains: a dynamic
	// includeSubDomains entry extends it to subdomains.
	if h.ShouldUpgrade("x.gmail.com") {
		t.Fatal("x.gmail.com preloaded")
	}
	h.ProcessHeader(mustURL(t, "https://gmail.com/"), []string{"max-age=3600; includeSubDomains"})
	if !h.ShouldUpgrade("x.gmail.com") || !h.ShouldUpgrade("gmail.com") {
		t.Error("dynamic includeSubDomains on a preloaded exact host ignored")
	}
	// max-age=0 removes the dynamic entry only.
	h.ProcessHeader(mustURL(t, "https://gmail.com/"), []string{"max-age=0"})
	if h.ShouldUpgrade("x.gmail.com") || !h.ShouldUpgrade("gmail.com") {
		t.Error("max-age=0 on a preloaded host: wrong state")
	}
	// A subdomain of an include_subdomains entry stays upgraded whatever
	// it sends.
	h.ProcessHeader(mustURL(t, "https://api.github.com/"), []string{"max-age=0"})
	if !h.ShouldUpgrade("api.github.com") || !h.ShouldUpgrade("x.api.github.com") {
		t.Error("max-age=0 weakened include_subdomains preload")
	}
	// With the preload list disabled only dynamic entries count.
	d := &HSTS{DisablePreload: true}
	d.ProcessHeader(mustURL(t, "https://paypal.com/"), []string{"max-age=3600"})
	if !d.ShouldUpgrade("paypal.com") || d.ShouldUpgrade("github.com") || d.ShouldUpgrade("x.paypal.com") {
		t.Error("DisablePreload with dynamic entries")
	}
}

// End to end: STS learned over verified https upgrades later http
// requests (and redirects) before connecting; STS over http is ignored.
func TestHSTSLoader(t *testing.T) {
	var plainHits atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			plainHits.Add(1)
			w.Header().Set("Strict-Transport-Security", "max-age=3600; includeSubDomains")
			w.Write([]byte("plain"))
			return
		}
		switch r.URL.Path {
		case "/set":
			w.Header().Set("Strict-Transport-Security", "max-age=3600; includeSubDomains")
		case "/clear":
			w.Header().Set("Strict-Transport-Security", "max-age=0")
		case "/redir":
			http.Redirect(w, r, "http://hsts.test/final", http.StatusFound)
			return
		}
		w.Write([]byte("secure"))
	})
	l, _, _ := dualLoader(t, h, true, "hsts.test", "*.hsts.test")
	var changes atomic.Int32
	l.HSTS.OnChange = func() { changes.Add(1) }
	fetch := func(u string) (*Response, error) {
		return l.Fetch(context.Background(), Request{URL: mustURL(t, u), Dest: DestDocument})
	}
	body := func(u string) string {
		t.Helper()
		resp, err := fetch(u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		return string(resp.Body)
	}
	if b := body("http://hsts.test/x"); b != "plain" || l.HSTS.ShouldUpgrade("hsts.test") {
		t.Fatalf("STS over http honored (%q)", b)
	}
	if b := body("https://hsts.test/set"); b != "secure" || !l.HSTS.ShouldUpgrade("hsts.test") || changes.Load() != 1 {
		t.Fatalf("STS over https not learned (%q, %d changes)", b, changes.Load())
	}
	plainHits.Store(0)
	resp, err := fetch("http://sub.hsts.test/x")
	if err != nil || string(resp.Body) != "secure" || resp.URL.String() != "https://sub.hsts.test/x" || len(resp.URLList) != 1 || resp.Redirected {
		t.Fatalf("subdomain upgrade: %v %+v", err, resp)
	}
	if b := body("http://hsts.test:80/x"); b != "secure" {
		t.Errorf("port 80 upgrade: %q", b)
	}
	resp, err = fetch("http://hsts.test:8443/x")
	if err != nil || resp.URL.String() != "https://hsts.test:8443/x" {
		t.Errorf("custom port upgrade: %v %v", err, resp)
	}
	resp, err = fetch("https://hsts.test/redir")
	if err != nil || string(resp.Body) != "secure" || resp.URL.String() != "https://hsts.test/final" {
		t.Errorf("redirect to http not upgraded: %v %+v", err, resp)
	}
	if n := plainHits.Load(); n != 0 {
		t.Errorf("%d plain-http requests reached the server for an HSTS host", n)
	}
	body("https://hsts.test/clear")
	if b := body("http://hsts.test/x"); b != "plain" {
		t.Errorf("max-age=0 not honored: %q", b)
	}
}

// STS from a connection whose certificate was not verified is ignored.
func TestHSTSIgnoredWithoutVerifiedChain(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=3600")
	})
	l, _, _ := dualLoader(t, h, false, "insecure.test")
	tr := l.Client.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, "https://insecure.test/")}); err != nil {
		t.Fatal(err)
	}
	if l.HSTS.ShouldUpgrade("insecure.test") {
		t.Error("STS learned over an unverified connection")
	}
}

// One registrable domain with many long-lived entries cannot flush other
// sites' HSTS policies.
func TestHSTSEvictionIsPerSite(t *testing.T) {
	h := &HSTS{DisablePreload: true}
	h.ProcessHeader(mustURL(t, "https://bank.example/"), []string{"max-age=15768000"})
	for i := 0; i < 3*DefaultMaxHSTSEntries; i++ {
		h.ProcessHeader(mustURL(t, fmt.Sprintf("https://h%d.attacker.example/", i)), []string{"max-age=31536000"})
	}
	if !h.ShouldUpgrade("bank.example") {
		t.Error("bank.example's policy was evicted")
	}
	if n := len(h.Entries()); n > maxHSTSPerSite+1 {
		t.Errorf("%d entries kept, want at most %d", n, maxHSTSPerSite+1)
	}
	// the store cap: many sites, the biggest loses first
	h2 := &HSTS{DisablePreload: true, MaxEntries: 100}
	h2.ProcessHeader(mustURL(t, "https://bank.example/"), []string{"max-age=60"})
	for s := 0; s < 50; s++ {
		for i := 0; i < 3; i++ {
			h2.ProcessHeader(mustURL(t, fmt.Sprintf("https://h%d.site%d.example/", i, s)), []string{"max-age=31536000"})
		}
	}
	if n := len(h2.Entries()); n != 100 {
		t.Errorf("store holds %d entries, cap 100", n)
	}
	if !h2.ShouldUpgrade("bank.example") {
		t.Error("the soonest expiring entry of a small site went before those of big sites")
	}
}

func BenchmarkIsHSTSPreloaded(b *testing.B) {
	hstsPreload()
	b.ReportAllocs()
	for b.Loop() {
		IsHSTSPreloaded("static.cdn.example.com")
		IsHSTSPreloaded("www.github.com")
	}
}
