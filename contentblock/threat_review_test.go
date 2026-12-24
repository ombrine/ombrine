package contentblock

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/netload"
)

// Regression tests for the review of the phishing and malware
// protection.

// parsedMatches matches a URL parsed like the browser does (WHATWG:
// IPv4-mapped IPv6 hosts serialized as ::ffff:7f00:1, default ports
// dropped, an empty path made "/").
func parsedMatches(t *testing.T, ix *ThreatIndex, raw string, doc bool) bool {
	t.Helper()
	u, err := netload.ParseURL(raw)
	if err != nil {
		t.Fatalf("ParseURL(%q): %v", raw, err)
	}
	_, ok := ix.matchURLValue(u, doc, nil)
	return ok
}

// $doc entries cover frames as well as top-level navigations.
func TestThreatDocEntryFrames(t *testing.T) {
	s, _ := newThreatService(t, true)
	top := "https://attacker.example/"
	if !blocks(s, "https://doc.test/phish", netload.DestIframe, top) {
		t.Error("$doc entry: frame not blocked")
	}
	if !blocks(s, "https://doc.test/phish", netload.DestDocument, top) || blocks(s, "https://doc.test/a.png", netload.DestImage, top) {
		t.Error("$doc entry scope")
	}
}

// IPv4-mapped IPv6 addresses are the IPv4 address, both ways.
func TestThreatIPv4Mapped(t *testing.T) {
	ix, _ := threatIndexOf(t, ThreatMalware, "1.2.3.4\n127.0.0.1\n||[::ffff:5.6.7.8]^\n||[::ffff:9.9.9.9]/p^\n")
	for _, raw := range []string{"http://[::ffff:1.2.3.4]/evil", "http://[::ffff:102:304]/evil",
		"http://[::ffff:127.0.0.1]:8080/", "http://[::ffff:7f00:1]/", "http://5.6.7.8/", "http://[::ffff:5.6.7.8]/",
		"http://9.9.9.9/p/x"} {
		if !parsedMatches(t, ix, raw, false) {
			t.Errorf("%s not matched", raw)
		}
	}
	for _, raw := range []string{"http://[::ffff:1.2.3.5]/", "http://[64:ff9b::102:304]/", "http://9.9.9.9/q"} {
		if parsedMatches(t, ix, raw, true) {
			t.Errorf("%s matched", raw)
		}
	}
}

// Host+path entries without a port match any port; entries with a port
// only that port.
func TestThreatPathEntriesAnyPort(t *testing.T) {
	list := "||evil.example/phish^\nhttps://evil.example/login.php\n||1.2.3.4/payload.exe^\n" +
		"||docs.google.com/forms/d/e/phish123^\n||5.6.7.8:8080/p^\n||port.example:8443^\n"
	ix, _ := threatIndexOf(t, ThreatDeceptive, list)
	for _, raw := range []string{
		"https://evil.example/phish", "https://evil.example:8443/phish", "https://evil.example:2053/login.php",
		"http://1.2.3.4:8080/payload.exe", "https://docs.google.com:8443/forms/d/e/phish123/viewform",
		"http://5.6.7.8:8080/p", "https://port.example:8443/any", "https://www.evil.example:9/phish?x",
	} {
		if !parsedMatches(t, ix, raw, true) {
			t.Errorf("%s not matched", raw)
		}
	}
	for _, raw := range []string{"http://5.6.7.8/p", "http://5.6.7.8:9090/p", "https://port.example/any",
		"https://port.example:8444/", "https://evil.example:8443/other", "https://docs.google.com:8443/forms/d/e/other"} {
		if parsedMatches(t, ix, raw, true) {
			t.Errorf("%s matched", raw)
		}
	}
}

// Entries are canonicalized like URLs (fragment, default port, empty
// path before a query, IPv4 forms, repeated slashes), and "//" in a
// request path does not get past a path entry.
func TestThreatCanonicalEntries(t *testing.T) {
	list := strings.Join([]string{
		"https://frag.example/phish#login",
		"https://fragroot.example/#login",
		"https://hashhost.example#x",
		"http://defport80.example:80/phish",
		"https://defport443.example:443/phish",
		"||queryonly.example?id=1^",
		"0177.0.0.1",
		"0x0a.1",
		"||slash.example/phish^",
		"||dslash.example//a//b^",
		"1.2.3.4.5",
	}, "\n")
	ix, st := threatIndexOf(t, ThreatDeceptive, list)
	if st.Ignored != 1 {
		t.Errorf("stats %+v: want only 1.2.3.4.5 ignored", st)
	}
	for _, raw := range []string{
		"https://frag.example/phish", "https://frag.example/phish#login", "https://fragroot.example/anything", "https://hashhost.example/",
		"http://defport80.example/phish", "https://defport443.example/phish", "https://queryonly.example?id=1",
		"https://queryonly.example/?id=1", "http://127.0.0.1/", "http://10.0.0.1/", "https://slash.example//phish",
		"https://slash.example///phish/x", "https://dslash.example/a/b", "https://dslash.example//a///b?q",
	} {
		if !parsedMatches(t, ix, raw, true) {
			t.Errorf("%s not matched", raw)
		}
	}
	for _, raw := range []string{"https://slash.example/phishing", "https://queryonly.example/?id=2", "https://dslash.example/a"} {
		if parsedMatches(t, ix, raw, true) {
			t.Errorf("%s matched", raw)
		}
	}
	if threatMatches(ix, "http://1.2.3.4/", true) {
		t.Error("1.2.3.4.5 indexed")
	}
}

// AllowThreat lets the matched entry through, not the whole host: other
// listed pages of a shared host still warn; a host entry covers the
// host's pages and subdomains; downloads stay blocked.
func TestThreatAllowEntryOnly(t *testing.T) {
	ff := newFake()
	ff.body[listURL("phishing-filter")] = "||docs.google.com/forms/d/e/phish1^\n||docs.google.com/forms/d/e/phish2^\n||phish.test^\n||phish.test/kit/^\n"
	pol := Policy{Enabled: true, Lists: []string{"easylist", "phishing-filter"}}
	s := New(Options{Fetch: ff.fetch, Policy: &pol})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "threat list built", func() bool { return !s.ThreatIndex().Empty() })
	u1 := "https://docs.google.com/forms/d/e/phish1/viewform"
	u2 := "https://docs.google.com/forms/d/e/phish2/viewform"
	s.AllowThreat(mustURL(u1))
	if blocks(s, u1, netload.DestDocument, "") || blocks(s, u1+"?usp=x", netload.DestDocument, "") {
		t.Error("allowed page still blocked")
	}
	if !blocks(s, u2, netload.DestDocument, "") {
		t.Error("another listed page of the shared host let through")
	}
	if _, ok := s.ThreatWarning(mustURL(u1)); ok {
		t.Error("ThreatWarning after AllowThreat")
	}
	if _, ok := s.ThreatFor(mustURL(u1)); !ok {
		t.Error("ThreatFor must ignore AllowThreat")
	}
	s.AllowThreat(mustURL("https://www.phish.test/x"))
	for _, raw := range []string{"https://phish.test/", "https://a.phish.test/y", "https://phish.test/kit/a"} {
		if blocks(s, raw, netload.DestDocument, "") {
			t.Errorf("%s blocked after the host was allowed", raw)
		}
	}
	dl := mustURL("https://phish.test/setup.exe")
	if !s.Block(context.Background(), &netload.Request{URL: dl, Dest: netload.DestDocument, Download: true}, dl, netload.BlockFetch) {
		t.Error("download from an allowed host not blocked")
	}
	s.AllowThreat(nil)                                  // no-op
	s.AllowThreat(mustURL("https://unlisted.example/")) // no-op
}

// A private window shares the regular profile's threat index and does
// not compile its own.
func TestThreatPrivateSharesIndex(t *testing.T) {
	dir := t.TempDir()
	ff := newFake()
	ff.body[listURL("urlhaus")] = "# Title: hosts\n0.0.0.0 malware.test\n"
	pol := Policy{Enabled: true, Lists: []string{"urlhaus"}}
	s := New(Options{Dir: dir, Fetch: ff.fetch, Policy: &pol})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "built", func() bool { return !s.ThreatIndex().Empty() })
	p := New(Options{ReadOnlyDir: dir, Policy: &pol, threatsFrom: s})
	p.threat.mu.Lock()
	building := p.threat.building
	p.threat.mu.Unlock()
	if p.ThreatIndex() != s.ThreatIndex() || building {
		t.Errorf("private index shared=%v building=%v", p.ThreatIndex() == s.ThreatIndex(), building)
	}
	time.Sleep(50 * time.Millisecond)
	if p.ThreatIndex() != s.ThreatIndex() {
		t.Error("private window rebuilt the shared index")
	}
}

// Threat feeds may shrink a lot between updates (sites go offline); only
// a collapse keeps the stored copy.
func TestThreatUpdateShrinks(t *testing.T) {
	hosts := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "0.0.0.0 m%d.malware.test\n", i)
		}
		return b.String()
	}
	ff := newFake()
	ff.body[listURL("urlhaus")] = hosts(1000)
	pol := Policy{Enabled: true, Lists: []string{"urlhaus"}}
	s := New(Options{Fetch: ff.fetch, Policy: &pol})
	info, _ := LookupList("urlhaus")
	if !s.download(context.Background(), info) {
		t.Fatal("first download")
	}
	s.rebuildThreats() // records the entry count
	ff.body[listURL("urlhaus")] = hosts(300)
	if !s.download(context.Background(), info) {
		t.Error("an update to 30% refused")
	}
	s.rebuildThreats()
	ff.body[listURL("urlhaus")] = hosts(20)
	if s.download(context.Background(), info) {
		t.Error("an update to 7% accepted")
	}
}
