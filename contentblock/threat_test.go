package contentblock

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"browser/netload"
)

func threatIndexOf(t testing.TB, cat ThreatCategory, list string) (*ThreatIndex, ThreatListStats) {
	t.Helper()
	b := NewThreatBuilder()
	st := b.AddList("t", cat, []byte(list))
	return b.Build(), st
}

func threatMatches(ix *ThreatIndex, raw string, doc bool) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	_, ok := ix.matchURLValue(u, doc, nil)
	return ok
}

func TestThreatParseForms(t *testing.T) {
	list := `! Title: Test threats
! Expires: 12 hours (update frequency)
# a hosts-file comment
[Adblock Plus 2.0]
plain.example
0.0.0.0 hosts1.example hosts2.example # comment
127.0.0.1 localhost
||abp.example^
||doconly.example^$doc
||allopt.example^$all,important
||path.example/evil/^
||path2.example/a/b.exe
|https://anchored.example/login.php|
http://scheme.example/x
host-with-comment.example # why
1.2.3.4
||5.6.7.8:8080/payload^
[2001:db8::1]
UPPER.Example
evil.example.
||script.example^$script
||3p.example^$3p
||dom.example^$domain=a.com
||wild*.example^
/regex\d+/
example.com##.ad
@@||allowed.example^
||*
not a host line
xn--80ak6aa92e.example
münchen.example
`
	ix, st := threatIndexOf(t, ThreatDeceptive, list)
	if st.Title != "Test threats" || st.ExpiresHours != 12 {
		t.Errorf("headers: %+v", st)
	}
	yes := []string{
		"https://plain.example/", "https://sub.plain.example/x", "http://hosts1.example/", "https://hosts2.example/",
		"https://abp.example/a?b", "https://allopt.example/", "https://path.example/evil/", "https://path.example/evil/?q=1",
		"https://path2.example/a/b.exe", "https://cdn.path2.example/a/b.exe?x", "https://anchored.example/login.php",
		"https://scheme.example/x", "https://host-with-comment.example/", "http://1.2.3.4/x", "http://5.6.7.8:8080/payload",
		"http://[2001:db8:0::1]/", "https://upper.example/", "https://evil.example/", "https://EVIL.EXAMPLE./",
		"https://xn--80ak6aa92e.example/", "https://PATH.EXAMPLE/EVIL/",
	}
	for _, u := range yes {
		if !threatMatches(ix, u, false) && !threatMatches(ix, u, true) {
			t.Errorf("%s not matched", u)
		}
	}
	no := []string{
		"https://example.com/", "https://localhost/", "https://notplain.example/", "https://path.example/",
		"https://path.example/evil", "https://path.example/evilx/", "https://path2.example/a/b.exe2",
		"https://anchored.example/", "http://5.6.7.8/payload", "http://5.6.7.8:8081/payload", "http://1.2.3.5/",
		"https://script.example/", "https://3p.example/", "https://dom.example/", "https://wildx.example/",
		"https://allowed.example/", "https://a.example/regex12",
	}
	for _, u := range no {
		if threatMatches(ix, u, true) {
			t.Errorf("%s matched", u)
		}
	}
	// $doc entries: navigations only
	if !threatMatches(ix, "https://doconly.example/", true) || threatMatches(ix, "https://doconly.example/", false) {
		t.Error("$doc entry scope")
	}
	if st.Ignored < 8 {
		t.Errorf("ignored %d, want the unsupported lines counted", st.Ignored)
	}
}

func TestThreatPercentEncoding(t *testing.T) {
	list := "||shared.example/phish/login^\n||shared.example/%73cam/form^\n||shared.example/a/b^\n"
	ix, _ := threatIndexOf(t, ThreatDeceptive, list)
	// Percent-encoded unreserved characters in requests cannot bypass a literal list entry.
	for _, u := range []string{
		"https://shared.example/%70hish/login",
		"https://shared.example/%50hish/%6cogin?x=1",
		"https://shared.example/scam/form",
		"https://shared.example/%73cam/%66orm",
	} {
		if !threatMatches(ix, u, true) {
			t.Errorf("%s not matched", u)
		}
	}
	// Reserved delimiters (%2F) stay distinct from '/' and double-encoding (%2570) is not double-decoded.
	for _, u := range []string{
		"https://shared.example/a%2Fb",
		"https://shared.example/%2570hish/login",
	} {
		if threatMatches(ix, u, true) {
			t.Errorf("%s should not match", u)
		}
	}
}

func TestThreatBroadEntries(t *testing.T) {
	list := "docs.google.com\nsites.google.com\n||google.com^\nwww.paypal.com\ncom\nco.uk\n||github.io^\n" +
		"evil.blogspot.com\nphish.github.io\n||docs.google.com/forms/d/e/phish123^\nnot-google.com\n"
	ix, st := threatIndexOf(t, ThreatDeceptive, list)
	if st.Broad != 6 { // "com" is no host name at all (ignored)
		t.Errorf("broad %d, want 6 (%+v)", st.Broad, st)
	}
	for _, u := range []string{"https://docs.google.com/document/d/x", "https://sites.google.com/view/a", "https://www.paypal.com/",
		"https://google.com/", "https://docs.google.com/forms/d/e/other/viewform"} {
		if threatMatches(ix, u, true) {
			t.Errorf("%s blocked by a too broad entry", u)
		}
	}
	for _, u := range []string{"https://evil.blogspot.com/", "https://phish.github.io/x", "https://not-google.com/",
		"https://docs.google.com/forms/d/e/phish123/viewform"} {
		if !threatMatches(ix, u, true) {
			t.Errorf("%s not blocked", u)
		}
	}
}

func TestThreatDuplicateEntries(t *testing.T) {
	b := NewThreatBuilder()
	b.AddList("a", ThreatDeceptive, []byte("||dup.example^$doc\n"))
	b.AddList("b", ThreatMalware, []byte("dup.example\n"))
	ix := b.Build()
	u, _ := url.Parse("https://dup.example/x.js")
	m, ok := ix.matchURLValue(u, false, nil)
	if !ok || m.List != "b" || m.Category != ThreatMalware {
		t.Errorf("match %+v %v: the entry blocking every request wins", m, ok)
	}
	if s := ix.Stats(); s.Hosts != 1 {
		t.Errorf("stats %+v", s)
	}
}

func TestThreatLimits(t *testing.T) {
	long := strings.Repeat("a", maxThreatLine+1) + ".example\n"
	ix, st := threatIndexOf(t, ThreatMalware, long+"ok.example\n")
	if st.Ignored != 1 || st.Hosts != 1 || !threatMatches(ix, "https://ok.example/", true) {
		t.Errorf("long line: %+v", st)
	}
	// a host with very many labels: only the rightmost suffixes are tried
	ix, _ = threatIndexOf(t, ThreatMalware, "deep.example\n")
	h := strings.Repeat("a.", 120) + "deep.example"
	if !threatMatches(ix, "https://"+h+"/", true) {
		t.Error("deep subdomain not matched")
	}
	// an empty index and junk input
	var nilIx *ThreatIndex
	if _, ok := nilIx.Match("x.example", "", "/", true); ok {
		t.Error("nil index matched")
	}
	if _, ok := ix.Match("", "", "", true); ok {
		t.Error("empty host matched")
	}
}

func TestThreatLineNormalization(t *testing.T) {
	atLimit := strings.Repeat(" ", maxThreatLine-len("atlimit.example")) + "atlimit.example"
	overSpace := strings.Repeat(" ", maxThreatLine-len("overspace.example")+1) + "overspace.example"
	overVTab := strings.Repeat("\v", 4000) + "0.X"

	list := strings.Join([]string{
		atLimit,
		overSpace,
		overVTab,
		" \t crlf.example \t\r",
		"\vvt.example",
		"ff.example\f",
		"\u00a0nbsp.example",
		"0.0.0.0 a.example\vb.example",
		"c.example \v# comment",
		"ok.example",
	}, "\n") + "\n"

	ix, st := threatIndexOf(t, ThreatDeceptive, list)
	if st.Hosts != 3 || st.Ignored != 7 {
		t.Fatalf("stats = %+v, want Hosts=3 Ignored=7", st)
	}
	for _, u := range []string{"https://atlimit.example/", "https://crlf.example/", "https://ok.example/"} {
		if !threatMatches(ix, u, true) {
			t.Errorf("%s not matched", u)
		}
	}
	for _, u := range []string{
		"https://overspace.example/",
		"https://0.x/",
		"https://vt.example/",
		"https://ff.example/",
		"https://nbsp.example/",
		"https://a.example/",
		"https://b.example/",
		"https://c.example/",
	} {
		if threatMatches(ix, u, true) {
			t.Errorf("%s matched, want skipped", u)
		}
	}
}

// threat lists are opt-in and do not displace the default ad lists
func TestThreatPolicyLists(t *testing.T) {
	def := DefaultLists()
	cases := []struct{ in, want []string }{
		{nil, def},
		{[]string{"urlhaus"}, append(slices.Clone(def), "urlhaus")},
		{[]string{BuiltinID, "urlhaus"}, []string{"urlhaus"}},
		{[]string{"peterlowe", "phishing-filter", "urlhaus"}, []string{"peterlowe", "phishing-filter", "urlhaus"}},
	}
	for _, c := range cases {
		got := effectiveLists(c.in) // ad lists first, then the threat lists in their order
		if !slices.Equal(got, c.want) {
			t.Errorf("effectiveLists(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	for _, id := range DefaultLists() {
		if IsThreatList(id) {
			t.Errorf("threat list %s is on by default", id)
		}
	}
	got := WithThreatLists(nil, RecommendedThreatLists())
	if !slices.Equal(got[:len(def)], def) || len(got) != len(def)+len(RecommendedThreatLists()) {
		t.Errorf("WithThreatLists(nil, recommended) = %v", got)
	}
	if got := WithThreatLists([]string{"easylist", "urlhaus"}, nil); !slices.Equal(got, []string{"easylist"}) {
		t.Errorf("turning threats off: %v", got)
	}
	if got := WithThreatLists([]string{BuiltinID}, []string{"urlhaus", "bogus", "easylist"}); !slices.Equal(got, []string{BuiltinID, "urlhaus"}) {
		t.Errorf("no ad lists: %v", got)
	}
	for _, l := range threatCatalog {
		if !strings.HasPrefix(l.URL, "https://") || l.License == "" || l.Default {
			t.Errorf("catalog entry %+v", l)
		}
	}
}

const testThreatList = `! Title: Test phishing
||phish.test^
||doc.test^$doc
||files.test/payload.exe^
`

func newThreatService(t *testing.T, enabled bool) (*Service, *fakeFetch) {
	t.Helper()
	ff := newFake()
	ff.body[listURL("phishing-filter")] = testThreatList
	pol := Policy{Enabled: enabled, Lists: []string{"easylist", "phishing-filter"}}
	s := New(Options{Fetch: ff.fetch, Policy: &pol})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Start(ctx)
	waitFor(t, "threat list built", func() bool { return !s.ThreatIndex().Empty() })
	return s, ff
}

// TestThreatNetAPIList follows the NetAPI list from its catalog entry to
// a blocked page: opt-in, plain text with one host per line.
func TestThreatNetAPIList(t *testing.T) {
	const id = "netapi-compromised"
	if !IsThreatList(id) || slices.Contains(RecommendedThreatLists(), id) {
		t.Fatalf("%s must be a threat list that is not recommended", id)
	}
	ff := newFake()
	ff.body[listURL(id)] = "phish.test\nlogin.shop.test\n"
	s := New(Options{Fetch: ff.fetch, Policy: &Policy{Lists: []string{id}}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Start(ctx)
	waitFor(t, "threat list built", func() bool { return !s.ThreatIndex().Empty() })
	for u, want := range map[string]bool{
		"https://phish.test/":          true,
		"https://www.phish.test/a?b=c": true,
		"https://login.shop.test/":     true,
		"https://shop.test/":           false,
		"https://notphish.test/":       false,
	} {
		m, ok := s.ThreatFor(mustURL(u))
		if ok != want || ok && (m.List != id || m.Category != ThreatDeceptive) {
			t.Errorf("ThreatFor(%s) = %+v, %v; want %v", u, m, ok, want)
		}
	}
}

func TestThreatServiceBlocks(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		s, _ := newThreatService(t, enabled)
		top := "https://news.example/"
		if !blocks(s, "https://phish.test/login", netload.DestDocument, top) {
			t.Errorf("enabled=%v: navigation to a listed site not blocked", enabled)
		}
		if !blocks(s, "https://cdn.phish.test/x.js", netload.DestScript, top) {
			t.Errorf("enabled=%v: subresource from a listed site not blocked", enabled)
		}
		if !blocks(s, "https://doc.test/", netload.DestDocument, top) || blocks(s, "https://doc.test/a.png", netload.DestImage, top) {
			t.Errorf("enabled=%v: $doc entry scope", enabled)
		}
		if blocks(s, "https://files.test/other.exe", netload.DestDocument, top) || !blocks(s, "https://files.test/payload.exe", netload.DestDocument, top) {
			t.Errorf("enabled=%v: URL entry", enabled)
		}
		u, _ := url.Parse("https://www.phish.test/x")
		m, ok := s.ThreatFor(u)
		if !ok || m.Category != ThreatDeceptive || m.List != "phishing-filter" {
			t.Errorf("ThreatFor = %+v %v", m, ok)
		}
		if ListName(m.List) == m.List {
			t.Errorf("no display name for %s", m.List)
		}
		// a download is blocked, also after "continue anyway"
		s.AllowThreat(mustURL("https://phish.test/login"))
		if blocks(s, "https://phish.test/login", netload.DestDocument, top) {
			t.Error("AllowThreat: navigation still blocked")
		}
		dl, _ := url.Parse("https://phish.test/setup.exe")
		if !s.Block(context.Background(), &netload.Request{URL: dl, Dest: netload.DestDocument, Download: true}, dl, netload.BlockFetch) {
			t.Error("download from an allowed threat host not blocked")
		}
		if _, ok := s.ThreatFor(u); !ok {
			t.Error("ThreatFor must ignore AllowThreat")
		}
	}
}

func TestThreatServiceCounts(t *testing.T) {
	s, _ := newThreatService(t, true)
	top, _ := url.Parse("https://news.example/")
	pg := s.NewPage(top, nil)
	u, _ := url.Parse("https://phish.test/x.js")
	ctx := WithPage(context.Background(), pg)
	if !s.Block(ctx, &netload.Request{URL: u, Dest: netload.DestScript, TopLevel: top}, u, netload.BlockFetch) {
		t.Fatal("not blocked")
	}
	entries, _ := pg.Log()
	if pg.Blocked() != 1 || len(entries) != 1 || entries[0].List != "phishing-filter" || entries[0].Action != ActionBlocked {
		t.Errorf("blocked %d, log %+v", pg.Blocked(), entries)
	}
	st := s.ThreatStatus()
	if st.Index.Hosts != 2 || st.Index.URLs != 1 || st.Lists["phishing-filter"].Hosts != 2 {
		t.Errorf("status %+v", st)
	}
	for _, l := range s.Status().Lists {
		if l.ID == "phishing-filter" && (!l.Enabled || l.Network != 3) {
			t.Errorf("list status %+v", l)
		}
	}
	// turning the list off drops the index
	s.SetPolicy(Policy{Enabled: true, Lists: []string{"easylist"}})
	waitFor(t, "threat index dropped", func() bool { return s.ThreatIndex().Empty() })
	if blocks(s, "https://phish.test/", netload.DestDocument, "https://news.example/") {
		t.Error("still blocked after turning the list off")
	}
}

func TestThreatServicePersistAndPrivate(t *testing.T) {
	dir := t.TempDir()
	ff := newFake()
	ff.body[listURL("urlhaus")] = "# Title: hosts\n0.0.0.0 malware.test\n"
	pol := Policy{Enabled: true, Lists: []string{"urlhaus"}}
	s := New(Options{Dir: dir, Fetch: ff.fetch, Policy: &pol})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "built", func() bool { return !s.ThreatIndex().Empty() })
	// stopped, and nothing writes to dir any more: the pass that built
	// the index may still be storing the compiled engine
	cancel()
	s.Close()
	// a new Service reads the stored list (no download)
	s2 := New(Options{Dir: dir, Policy: &pol})
	t.Cleanup(func() { s.Close(); s2.Close() }) // (before dir is removed)
	waitFor(t, "rebuilt from disk", func() bool { return !s2.ThreatIndex().Empty() })
	if m, ok := s2.ThreatFor(mustURL("http://malware.test/")); !ok || m.Category != ThreatMalware {
		t.Errorf("stored list: %+v %v", m, ok)
	}
	// a private window shares the compiled index
	p := New(Options{ReadOnlyDir: dir, Policy: &pol})
	p.shareThreats(s2)
	if p.ThreatIndex() == nil {
		t.Error("private window has no threat index")
	}
	// an update with no entries is refused, the stored list kept
	ff.body[listURL("urlhaus")] = "# nothing\n"
	s.UpdateNow()
	if s.download(context.Background(), threatCatalog[1]) {
		t.Error("empty update accepted")
	}
}

// synthThreatList returns n distinct host names and n/4 URL entries.
func synthThreatList(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "h%d-%x.example%d.com\n", i, i*2654435761, i%97)
	}
	for i := 0; i < n/4; i++ {
		fmt.Fprintf(&b, "||files%d.example/dl/%d/payload.exe^\n", i%1000, i)
	}
	return b.String()
}

// TestThreatIndexSize checks the index memory at 400k entries (about 10
// bytes per entry plus the directory) and reports it with -v.
func TestThreatIndexSize(t *testing.T) {
	if testing.Short() {
		t.Skip("large")
	}
	text := []byte(synthThreatList(400_000))
	t0 := time.Now()
	b := NewThreatBuilder()
	st := b.AddList("synth", ThreatDeceptive, text)
	ix := b.Build()
	el := time.Since(t0)
	b, text = nil, nil
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	s := ix.Stats()
	if !threatMatches(ix, "https://h12345-"+fmt.Sprintf("%x", 12345*2654435761)+".example26.com/", true) {
		t.Error("synthetic entry not found")
	}
	ix = nil
	runtime.GC()
	runtime.ReadMemStats(&m2)
	t.Logf("400k hosts + 100k URLs: parse+build %v, index %d KB (Stats), %d KB of heap", el, s.ApproxMemBytes>>10,
		(int64(m1.HeapAlloc)-int64(m2.HeapAlloc))>>10)
	if st.Hosts != 400_000 || st.URLs != 100_000 {
		t.Fatalf("stats %+v", st)
	}
	if s.ApproxMemBytes > 16<<20 {
		t.Errorf("index %d bytes for 500k entries", s.ApproxMemBytes)
	}
}

func BenchmarkThreatMatch(b *testing.B) {
	ix, _ := threatIndexOf(b, ThreatDeceptive, synthThreatList(400_000))
	urls := []string{
		"https://www.example.org/some/path/page.html?query=1&b=2",
		"https://cdn.files5.example/dl/5/payload.exe",
		"https://a.b.c.d.e.example.co.uk/x",
		"https://h77-" + fmt.Sprintf("%x", 77*2654435761) + ".example77.com/",
	}
	var us []*url.URL
	for _, s := range urls {
		us = append(us, mustURL(s))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix.matchURLValue(us[i%len(us)], i&1 == 0, nil)
	}
}

func BenchmarkThreatParse(b *testing.B) {
	text := []byte(synthThreatList(100_000))
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		tb := NewThreatBuilder()
		tb.AddList("x", ThreatMalware, text)
		tb.Build()
	}
}

// TestThreatRealLists parses downloaded copies of the catalog's lists
// when THREAT_LISTS_DIR names a directory with <id>.txt files (not in
// the repository: licences and size), and reports sizes and timings.
func TestThreatRealLists(t *testing.T) {
	dir := os.Getenv("THREAT_LISTS_DIR")
	if dir == "" {
		t.Skip("THREAT_LISTS_DIR not set")
	}
	b := NewThreatBuilder()
	var total time.Duration
	for _, l := range threatCatalog {
		text, err := os.ReadFile(dir + "/" + l.ID + ".txt")
		if err != nil {
			t.Logf("%s: %v", l.ID, err)
			continue
		}
		t0 := time.Now()
		st := b.AddList(l.ID, l.Threat, text)
		d := time.Since(t0)
		total += d
		t.Logf("%-18s %6d KB: %6d hosts %6d URLs, %5d broad, %5d ignored, %v", l.ID, len(text)>>10, st.Hosts, st.URLs, st.Broad, st.Ignored, d)
	}
	t0 := time.Now()
	ix := b.Build()
	t.Logf("build %v (parse %v); index %+v", time.Since(t0), total, ix.Stats())
	probe := []string{"https://www.google.com/", "https://docs.google.com/document/d/1/edit", "https://github.com/x/y",
		"https://raw.githubusercontent.com/a/b/main/c", "https://en.wikipedia.org/wiki/Main_Page", "https://www.amazon.fr/s?k=x"}
	for _, p := range probe {
		if m, ok := ix.matchURLValue(mustURL(p), true, nil); ok {
			t.Errorf("%s blocked by %+v", p, m)
		}
	}
	n := 200_000
	t1 := time.Now()
	for i := 0; i < n; i++ {
		ix.matchURLValue(mustURL(probe[i%len(probe)]), true, nil)
	}
	t.Logf("lookup (incl. url.Parse): %v per URL", time.Since(t1)/time.Duration(n))
}
