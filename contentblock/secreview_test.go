package contentblock

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

// Regression tests for the defensive security review of contentblock.

// SR-CB-01: huge repeat-expansion regexes must be rejected before Simplify or
// regexp.Compile expands them across network patterns, $removeparam,
// procedural rules and CheckRule.
func TestSecReviewRepeatExpansionRegexBounded(t *testing.T) {
	// 140 repeats of a{1000} (980 bytes < MaxPatternLen): before pre-Simplify
	// bounding, a single rejected line took ~89 ms and allocated ~60 MB, so
	// 100 rejected lines took ~9 seconds.
	bigNet := strings.Repeat("a{1000}", 140)
	bigParam := strings.Repeat("a{1000}", 35) // 245 bytes < 256
	cases := []struct {
		name string
		fn   func()
	}{
		{"network", func() {
			for i := 0; i < 100; i++ {
				if k, _, _ := parseLine("/" + bigNet + "/"); k != lineSkip {
					t.Fatalf("accepted oversized repeat network regex")
				}
			}
		}},
		{"removeparam", func() {
			for i := 0; i < 100; i++ {
				if k, _, _ := parseLine("||example.com^$removeparam=/" + bigParam + "/"); k != lineSkip {
					t.Fatalf("accepted oversized repeat removeparam regex")
				}
			}
		}},
		{"procedural", func() {
			for i := 0; i < 100; i++ {
				if _, ok := ParseProcedural("div:has-text(/" + bigNet + "/)"); ok {
					t.Fatalf("accepted oversized repeat procedural regex")
				}
			}
		}},
		{"checkrule", func() {
			for i := 0; i < 100; i++ {
				if st, _ := CheckRule("/" + bigNet + "/"); st == RuleOK {
					t.Fatalf("CheckRule accepted oversized repeat regex")
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			tc.fn()
			if d := time.Since(t0); d > 150*time.Millisecond {
				t.Errorf("%s: 100 oversized regexes took %v (want < 150ms)", tc.name, d)
			}
		})
	}
	// Legitimate bounded regexes still compile and match.
	e := build(t, "/ads\\d{1,3}\\.js/$script\n||example.com^$removeparam=/^utm_[a-z]+=/\n")
	if !e.Check(&Request{URL: "https://cdn.example/ads42.js", Type: TypeScript, SourceHost: "news.example", ThirdParty: true}).Blocked {
		t.Error("legitimate regex rule stopped matching")
	}
	if nu, _, ok := e.RemoveParams(&Request{URL: "https://example.com/?utm_source=x&ok=1", Type: TypeDocument, SourceHost: "example.com"}); !ok || nu != "https://example.com/?ok=1" {
		t.Errorf("legitimate removeparam regex: %q %v", nu, ok)
	}
}

// SR-CB-02: Engine.Check and RemoveParams must stay bounded on long URLs with
// worst-case regex rules and many distinct tokens.
func TestSecReviewCheckAndRemoveParamBudget(t *testing.T) {
	var sb strings.Builder
	// 150 noTok regex rules near maxRegexInsts (~1800 instructions each).
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&sb, "/(?:a|b){600}z%d/\n", i)
	}
	// Also keep a normal cheap blocking regex to verify it still works.
	sb.WriteString("/track_me_now/$script\n")
	b := NewBuilder()
	b.AddList("hostile", []byte(sb.String()))
	e := b.Build()

	longURL := "https://example.com/" + strings.Repeat("ab", 65536)
	t0 := time.Now()
	_ = e.Check(&Request{URL: longURL, Type: TypeScript, SourceHost: "example.com", ThirdParty: true})
	if d := time.Since(t0); d > 150*time.Millisecond {
		t.Fatalf("Engine.Check on 128 KiB URL with 150 regexes took %v", d)
	}

	// Many distinct tokens in a long URL must be bounded by maxAllTokens.
	var tokURL strings.Builder
	tokURL.WriteString("https://example.com/")
	for i := 0; i < maxAllTokens*3; i++ {
		fmt.Fprintf(&tokURL, "t%d/", i)
	}
	if toks := urlTokensAll(tokURL.String()); len(toks) > maxAllTokens {
		t.Fatalf("urlTokensAll returned %d tokens, want <= %d", len(toks), maxAllTokens)
	}

	// RemoveParams with many expensive regexes on a large query stays bounded.
	var rsb strings.Builder
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&rsb, "||example.com^$removeparam=/(?:a|b){600}z%d/\n", i)
	}
	eb := NewBuilder()
	eb.AddList("hostile", []byte(rsb.String()))
	er := eb.Build()
	qURL := "https://example.com/?" + strings.Repeat("k="+strings.Repeat("ab", 100)+"&", 200)
	t1 := time.Now()
	_, _, _ = er.RemoveParams(&Request{URL: qURL, Type: TypeDocument, SourceHost: "example.com"})
	if d := time.Since(t1); d > 150*time.Millisecond {
		t.Fatalf("RemoveParams with 150 heavy regexes took %v", d)
	}
}

// SR-CB-03: $removeparam=/regex/ rules count against maxRegexRules/maxRegexCost,
// and procedural cosmetic rules and their regexes are bounded.
func TestSecReviewRemoveParamAndProceduralCaps(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < maxRegexRules+500; i++ {
		fmt.Fprintf(&sb, "||p%d.example^$removeparam=/^a{180}%d/\n", i, i)
	}
	b := NewBuilder()
	b.AddList("untrusted", []byte(sb.String()))
	e := b.Build()
	if e.Stats().RemoveParams > maxRegexRules {
		t.Fatalf("removeparam regexes bypassed maxRegexRules: got %d, want <= %d", e.Stats().RemoveParams, maxRegexRules)
	}

	var psb strings.Builder
	for i := 0; i < maxProcRulesPerList+500; i++ {
		fmt.Fprintf(&psb, "d%d.example##div:has-text(ad%d)\n", i, i)
	}
	pb := NewBuilder()
	ls := pb.AddList("untrusted", []byte(psb.String()))
	if ls.Cosmetic > maxProcRulesPerList {
		t.Fatalf("procedural rules per list = %d, want <= %d", ls.Cosmetic, maxProcRulesPerList)
	}

	var prsb strings.Builder
	for i := 0; i < maxProcRegexRules+500; i++ {
		fmt.Fprintf(&prsb, "d%d.example##div:has-text(/^a{180}%d/)\n", i, i)
	}
	prb := NewBuilder()
	prls := prb.AddList("untrusted", []byte(prsb.String()))
	if prls.Cosmetic > maxProcRegexRules {
		t.Fatalf("procedural regex rules = %d, want <= %d", prls.Cosmetic, maxProcRegexRules)
	}
}

// SR-CB-05: untrusted lists must not smuggle trusted-* or
// prevent-clipboard-write scriptlets past parse-time gating via double .js
// suffixes, case differences, or non-ASCII Unicode whitespace.
func TestSecReviewScriptletTrustGatingBypass(t *testing.T) {
	smuggled := []string{
		"example.com##+js(rpnt.js.js, script, a, b)",
		"example.com##+js(replace-node-text.js.js, script, a, b)",
		"example.com##+js(trusted-rpfr.js.js, a, b)",
		"example.com##+js(trusted-set-cookie.js.js, c, 1)",
		"example.com##+js(trusted-set-cookie-reload, c, 1)",
		"example.com##+js(prevent-clipboard-write.js.js)",
		"example.com##+js(\"\u00a0trusted-set-cookie\", c, 1)",
		"example.com##+js(\"\u00a0rpnt\", script, a, b)",
		"example.com##+js(\"\u3000prevent-clipboard-write\")",
		"example.com##+js(Trusted-Set-Cookie, c, 1)",
		"example.com##+js(RPNT, script, a, b)",
		"example.com##+js(rpnt.JS, script, a, b)",
	}
	for _, rule := range smuggled {
		e := buildWithList(t, "easylist", rule+"\n")
		if got := e.ScriptletsFor("example.com"); len(got) != 0 {
			t.Errorf("untrusted list smuggled scriptlet %q -> %+v", rule, got)
		}
	}
	// Trusted lists still accept legitimate trusted-* aliases (including .js).
	e := buildWithList(t, "ublock-filters", "example.com##+js(trusted-set-cookie-reload.js, c, 1)\nexample.com##+js(rpnt.js, script, a, b)\n")
	got := e.ScriptletsFor("example.com")
	if len(got) != 2 || got[0].Name != "trusted-set-cookie" || !got[0].Trusted || got[1].Name != "trusted-replace-node-text" || !got[1].Trusted {
		t.Errorf("trusted list aliases broken: %+v", got)
	}
}

// SR-CB-06: HTTPFetcher must refuse fetches and redirects to loopback/private
// addresses unless the loader allows private networks, and must reject URLs
// with embedded userinfo.
func TestSecReviewHTTPFetcherBlocksPrivateNetwork(t *testing.T) {
	// Production ListLoader (Client == nil, AllowPrivateNetwork == false):
	// must reject loopback and cloud metadata at dial time before any TCP
	// connection reaches the peer.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var tcpHits atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			tcpHits.Add(1)
			c.Close()
		}
	}()

	l := ListLoader(profile.OpenInMemory())
	defer l.CloseIdleConnections()
	_, err = HTTPFetcher(l)(context.Background(), "https://"+ln.Addr().String()+"/list.txt")
	if !errors.Is(err, netload.ErrLocalNetworkAccess) {
		t.Errorf("HTTPFetcher loopback error = %v, want ErrLocalNetworkAccess", err)
	}
	if tcpHits.Load() != 0 {
		t.Errorf("HTTPFetcher dialed loopback server %d times", tcpHits.Load())
	}
	_, err = HTTPFetcher(l)(context.Background(), "https://169.254.169.254/latest/meta-data/")
	if !errors.Is(err, netload.ErrCloudMetadata) {
		t.Errorf("HTTPFetcher cloud metadata error = %v, want ErrCloudMetadata", err)
	}

	// Embedded userinfo must be refused even when AllowPrivateNetwork is true.
	local := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("! Title: OK\n||ok.test^\n"))
	}))
	defer local.Close()
	u, _ := url.Parse(local.URL)
	credURL := "https://user:pass@" + u.Host + "/list.txt"
	l2 := &netload.Loader{Client: local.Client(), AllowPrivateNetwork: true, MaxBodySize: MaxListBytes}
	l2.Client.Transport = local.Client().Transport
	if _, err := HTTPFetcher(l2)(context.Background(), credURL); err == nil {
		t.Errorf("HTTPFetcher accepted URL with userinfo %s", credURL)
	}

	// Redirect to URL with userinfo must also be refused.
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, credURL, http.StatusFound)
	}))
	defer redir.Close()
	l3 := &netload.Loader{Client: redir.Client(), AllowPrivateNetwork: true, MaxBodySize: MaxListBytes}
	l3.Client.Transport = redir.Client().Transport
	if _, err := HTTPFetcher(l3)(context.Background(), redir.URL+"/list.txt"); err == nil {
		t.Errorf("HTTPFetcher followed redirect with userinfo %s", credURL)
	}
}

// SR-CB-07: domain-specific cosmetic selectors per document are bounded by
// maxDocSelectors.
func TestSecReviewSpecificCosmeticCap(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < maxDocSelectors+500; i++ {
		fmt.Fprintf(&sb, "example.com##.s%d\n", i)
	}
	e := build(t, sb.String())
	c := e.Cosmetic("example.com", PageFlags{})
	if len(c.specific) > maxDocSelectors {
		t.Fatalf("c.specific = %d, want <= %d", len(c.specific), maxDocSelectors)
	}
}
