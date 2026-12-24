package contentblock

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func buildWithList(t testing.TB, listID, rules string) *Engine {
	t.Helper()
	b := NewBuilder()
	b.AddList(listID, []byte(rules))
	return b.Build()
}

func TestScriptletParseEdgeCases(t *testing.T) {
	cases := []struct {
		name     string
		listID   string
		line     string
		host     string
		want     []Scriptlet
		wantSkip bool
	}{
		{
			name:   "basic_alias_set",
			listID: "easylist",
			line:   "example.com##+js(set, a.b, true)",
			host:   "www.example.com",
			want:   []Scriptlet{{Name: "set-constant", Args: []string{"a.b", "true"}, Trusted: false}},
		},
		{
			name:   "js_suffix_and_alias",
			listID: "easylist",
			line:   "example.com##+js(nostif.js, adBlock, 100)",
			host:   "example.com",
			want:   []Scriptlet{{Name: "prevent-setTimeout", Args: []string{"adBlock", "100"}, Trusted: false}},
		},
		{
			name:   "zero_args",
			listID: "easylist",
			line:   "example.com##+js(nowoif)",
			host:   "example.com",
			want:   []Scriptlet{{Name: "prevent-window-open", Args: nil, Trusted: false}},
		},
		{
			name:   "single_quotes_commas_and_double_quotes",
			listID: "ublock-filters",
			line:   `www.youtube.com##+js(trusted-rpfr, '"adPlacements"', '"no_ads"', player?)`,
			host:   "www.youtube.com",
			want:   []Scriptlet{{Name: "trusted-replace-fetch-response", Args: []string{`"adPlacements"`, `"no_ads"`, "player?"}, Trusted: true}},
		},
		{
			name:   "double_quotes_and_backticks",
			listID: "ublock-cookies",
			line:   "example.com##+js(trusted-set-cookie, cfg, \"a,b\", `c'd\"e,f`)",
			host:   "example.com",
			want:   []Scriptlet{{Name: "trusted-set-cookie", Args: []string{"cfg", "a,b", `c'd"e,f`}, Trusted: true}},
		},
		{
			name:   "escaped_quote_inside_quoted_arg",
			listID: "ublock-filters",
			line:   `example.com##+js(set, x, 'it\'s, ok')`,
			host:   "example.com",
			want:   []Scriptlet{{Name: "set-constant", Args: []string{"x", "it's, ok"}, Trusted: true}},
		},
		{
			name:   "escaped_commas_and_regex_backslashes",
			listID: "ublock-filters",
			line:   `www.youtube.com##+js(trusted-replace-xhr-response, /"adPlacements.*?([A-Z]"\}|"\}{2\,4})\}\]\,/, , /playlist\?list=|\/player(?:\?.+)?$|watch\?[tv]=/)`,
			host:   "www.youtube.com",
			want: []Scriptlet{{
				Name: "trusted-replace-xhr-response",
				Args: []string{
					`/"adPlacements.*?([A-Z]"\}|"\}{2,4})\}\],/`,
					"",
					`/playlist\?list=|\/player(?:\?.+)?$|watch\?[tv]=/`,
				},
				Trusted: true,
			}},
		},
		{
			name:   "even_vs_odd_backslashes_before_comma",
			listID: "easylist",
			line:   `example.com##+js(custom-fn, a\\, b\\\,c)`,
			host:   "example.com",
			want:   []Scriptlet{{Name: "custom-fn", Args: []string{`a\\`, `b\\,c`}, Trusted: false}},
		},
		{
			name:   "empty_quoted_and_unquoted_args",
			listID: "easylist",
			line:   `example.com##+js(set, gnt.x.adm, '')`,
			host:   "example.com",
			want:   []Scriptlet{{Name: "set-constant", Args: []string{"gnt.x.adm", ""}, Trusted: false}},
		},
		{
			name:   "middle_empty_args",
			listID: "ublock-cookies",
			line:   `m.youtube.com##+js(trusted-click-element, .btn,, 2000)`,
			host:   "m.youtube.com",
			want:   []Scriptlet{{Name: "trusted-click-element", Args: []string{".btn", "", "2000"}, Trusted: true}},
		},
		{
			name:   "unclosed_quote_falls_back_to_unquoted",
			listID: "easylist",
			line:   `example.com##+js(custom, "abc"def, g)`,
			host:   "example.com",
			want:   []Scriptlet{{Name: "custom", Args: []string{`"abc"def`, "g"}, Trusted: false}},
		},
		{
			name:   "unknown_scriptlet_name_kept",
			listID: "easylist",
			line:   `example.com##+js(future-scriptlet-v2, arg1, arg2)`,
			host:   "example.com",
			want:   []Scriptlet{{Name: "future-scriptlet-v2", Args: []string{"arg1", "arg2"}, Trusted: false}},
		},
		{
			name:     "generic_rule_ignored",
			listID:   "ublock-filters",
			line:     `##+js(set, a, 1)`,
			host:     "example.com",
			wantSkip: true,
		},
		{
			name:     "star_generic_rule_ignored",
			listID:   "ublock-filters",
			line:     `*##+js(set, a, 1)`,
			host:     "example.com",
			wantSkip: true,
		},
		{
			name:     "negated_only_rule_ignored",
			listID:   "ublock-filters",
			line:     `~example.com##+js(set, a, 1)`,
			host:     "other.com",
			wantSkip: true,
		},
		{
			name:     "empty_positive_ignored",
			listID:   "ublock-filters",
			line:     `example.com##+js()`,
			host:     "example.com",
			wantSkip: true,
		},
		{
			name:     "ancestor_domain_ignored_not_network",
			listID:   "ublock-cookies",
			line:     `pcgamer.com>>##+js(nowoif)`,
			host:     "pcgamer.com",
			wantSkip: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := buildWithList(t, tc.listID, tc.line)
			got := e.ScriptletsFor(tc.host)
			if tc.wantSkip {
				if got != nil {
					t.Fatalf("got %+v, want nil", got)
				}
				if e.Stats().Network != 0 {
					t.Fatalf("misclassified as network rule: %+v", e.Stats())
				}
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ScriptletsFor(%q) = %#v, want %#v", tc.host, got, tc.want)
			}
		})
	}
}

func TestScriptletAliasesComplete(t *testing.T) {
	for alias, want := range scriptletAliases {
		got := canonicalScriptletName(alias)
		if got != want {
			t.Errorf("alias %q -> %q, want %q", alias, got, want)
		}
		if gotJS := canonicalScriptletName(alias + ".js"); gotJS != want {
			t.Errorf("alias %q.js -> %q, want %q", alias, gotJS, want)
		}
		if !validScriptletName(want) {
			t.Errorf("canonical name %q invalid", want)
		}
	}
}

func TestScriptletTrustedGating(t *testing.T) {
	rules := strings.Join([]string{
		"example.com##+js(trusted-set-cookie, c, 1)",
		"example.com##+js(trusted-rpfr, a, b)",
		"example.com##+js(rpnt, script, foo, bar)",
		"example.com##+js(replace-node-text, script, foo, bar)",
		"example.com##+js(trusted-set, x, 1)",
		"example.com##+js(prevent-clipboard-write)",
		"example.com##+js(set, ok, true)",
	}, "\n")

	// Untrusted lists drop every trusted-* scriptlet (including aliases)
	// and keep non-trusted ones with Trusted: false.
	for _, listID := range []string{"easylist", "easyprivacy", "peterlowe", "easylist-cookie", "third-party-custom"} {
		e := buildWithList(t, listID, rules)
		got := e.ScriptletsFor("example.com")
		want := []Scriptlet{{Name: "set-constant", Args: []string{"ok", "true"}, Trusted: false}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("list %q: got %+v, want %+v", listID, got, want)
		}
	}

	// Trusted lists keep all of them with Trusted: true.
	for _, listID := range []string{"ublock-filters", "ublock-privacy", "ublock-cookies", UserListID, BuiltinID, ownListID} {
		e := buildWithList(t, listID, rules)
		got := e.ScriptletsFor("example.com")
		// Note: rpnt and replace-node-text deduplicate to the same call.
		if len(got) != 6 {
			t.Errorf("trusted list %q: got %d scriptlets (%+v), want 6", listID, len(got), got)
		}
		for _, s := range got {
			if !s.Trusted {
				t.Errorf("trusted list %q: scriptlet %+v has Trusted=false", listID, s)
			}
		}
	}

	// Same non-trusted rule in untrusted + trusted list upgrades Trusted to true.
	b := NewBuilder()
	b.AddList("easyprivacy", []byte("example.com##+js(set, shared, 1)\n"))
	b.AddList("ublock-filters", []byte("example.com##+js(set-constant, shared, 1)\n"))
	e := b.Build()
	got := e.ScriptletsFor("example.com")
	want := []Scriptlet{{Name: "set-constant", Args: []string{"shared", "1"}, Trusted: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dedup upgrade: got %+v, want %+v", got, want)
	}

	// Untrusted list CAN write an exception cancelling a trusted scriptlet.
	b = NewBuilder()
	b.AddList("ublock-filters", []byte("example.com##+js(trusted-set-cookie, c, 1)\n"))
	b.AddList("easyprivacy", []byte("example.com#@#+js(trusted-set-cookie, c, 1)\n"))
	e = b.Build()
	if got := e.ScriptletsFor("example.com"); got != nil {
		t.Errorf("untrusted exception did not cancel trusted scriptlet: %+v", got)
	}
}

func TestScriptletExceptionsAndEntities(t *testing.T) {
	e := buildWithList(t, "ublock-filters", `
example.com,~shop.example.com,vip.shop.example.com##+js(set, a, 1)
example.com##+js(set, b, 2)
example.com##+js(aopr, c)
example.com#@#+js(set-constant, b, 2)
disabled.example##+js(set, a, 1)
disabled.example##+js(aopr, b)
disabled.example#@#+js()
google.*,~google.co.uk##+js(set, g, 1)
entityexc.*##+js(aopr, z)
entityexc.*#@#+js(abort-on-property-read, z)
globalexc.example##+js(set, killme, 1)
#@#+js(set-constant, killme, 1)
docallow.example##+js(set, a, 1)
@@||docallow.example^$document
ehide.example##+js(set, a, 1)
@@||ehide.example^$elemhide
ghide.example##+js(set, a, 1)
@@||ghide.example^$generichide
shide.example##+js(set, a, 1)
@@||shide.example^$specifichide
`)

	// Basic + specific exception via canonical name matching alias
	got := e.ScriptletsFor("www.example.com")
	want := []Scriptlet{
		{Name: "set-constant", Args: []string{"a", "1"}, Trusted: true},
		{Name: "abort-on-property-read", Args: []string{"c"}, Trusted: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("www.example.com: got %+v, want %+v", got, want)
	}

	// Negation (~shop.example.com) and re-inclusion (vip.shop.example.com)
	got = e.ScriptletsFor("shop.example.com")
	if len(got) != 1 || got[0].Name != "abort-on-property-read" {
		t.Errorf("shop.example.com: got %+v", got)
	}
	got = e.ScriptletsFor("sub.shop.example.com")
	if len(got) != 1 || got[0].Name != "abort-on-property-read" {
		t.Errorf("sub.shop.example.com: got %+v", got)
	}
	got = e.ScriptletsFor("vip.shop.example.com")
	if len(got) != 2 || got[0].Name != "set-constant" {
		t.Errorf("vip.shop.example.com: got %+v", got)
	}

	// Trailing dot and uppercase host normalization
	if got := e.ScriptletsFor("WWW.EXAMPLE.COM."); len(got) != 2 {
		t.Errorf("uppercase/trailing-dot host: got %+v", got)
	}

	// Per-host #@#+js() disables all scriptlets on host and subdomains
	if got := e.ScriptletsFor("disabled.example"); got != nil {
		t.Errorf("disabled.example: got %+v, want nil", got)
	}
	if got := e.ScriptletsFor("sub.disabled.example"); got != nil {
		t.Errorf("sub.disabled.example: got %+v, want nil", got)
	}

	// Entities with negation
	if got := e.ScriptletsFor("www.google.fr"); len(got) != 1 || got[0].Args[0] != "g" {
		t.Errorf("www.google.fr: got %+v", got)
	}
	if got := e.ScriptletsFor("www.google.co.uk"); got != nil {
		t.Errorf("www.google.co.uk: got %+v, want nil", got)
	}
	if got := e.ScriptletsFor("entityexc.org"); got != nil {
		t.Errorf("entityexc.org: got %+v, want nil", got)
	}

	// Global specific exception #@#+js(set-constant, killme, 1)
	if got := e.ScriptletsFor("globalexc.example"); got != nil {
		t.Errorf("globalexc.example: got %+v, want nil", got)
	}

	// @@...$document disables scriptlets; $elemhide/$generichide/$specifichide do NOT (uBO)
	if got := e.ScriptletsFor("docallow.example"); got != nil {
		t.Errorf("docallow.example ($document): got %+v, want nil", got)
	}
	for _, h := range []string{"ehide.example", "ghide.example", "shide.example"} {
		if got := e.ScriptletsFor(h); len(got) != 1 || got[0].Name != "set-constant" {
			t.Errorf("%s: got %+v, want 1 scriptlet", h, got)
		}
	}

	// Global #@#+js() disables everything everywhere
	eAllOff := buildWithList(t, "ublock-filters", "example.com##+js(set, a, 1)\n#@#+js()\n")
	if got := eAllOff.ScriptletsFor("example.com"); got != nil {
		t.Errorf("global #@#+js(): got %+v, want nil", got)
	}
}

func TestScriptletBoundsOrderingDedupAndConcurrency(t *testing.T) {
	// Bounds: name > 64, args > 16, arg > 4096, rule > 8192
	longName := strings.Repeat("a", maxScriptletNameLen+1)
	okName := strings.Repeat("b", maxScriptletNameLen)
	manyArgs := strings.Repeat(", x", maxScriptletArgs+1)
	okArgs := strings.Repeat(", x", maxScriptletArgs)
	longArg := strings.Repeat("z", maxScriptletArgLen+1)
	okArg := strings.Repeat("y", maxScriptletArgLen)
	longRule := "example.com##+js(set, a, " + strings.Repeat("k", MaxScriptletRuleLen) + ")"
	// 5 KiB rule (> MaxLineLen 4096, <= MaxScriptletRuleLen 8192) with two 2.5 KiB args
	medRule := "med.example##+js(set, " + strings.Repeat("m", 2500) + ", " + strings.Repeat("n", 2500) + ")"

	e := buildWithList(t, "ublock-filters", strings.Join([]string{
		"bad.example##+js(" + longName + ", 1)",
		"bad.example##+js(set" + manyArgs + ")",
		"bad.example##+js(set, " + longArg + ")",
		longRule,
		"ok.example##+js(" + okName + okArgs + ")",
		"ok.example##+js(set, " + okArg + ")",
		medRule,
	}, "\n"))

	if got := e.ScriptletsFor("bad.example"); got != nil {
		t.Errorf("over-bound rules accepted: %+v", got)
	}
	if got := e.ScriptletsFor("ok.example"); len(got) != 2 || len(got[0].Args) != maxScriptletArgs || len(got[1].Args[0]) != maxScriptletArgLen {
		t.Errorf("boundary-exact rules: %+v", got)
	}
	if got := e.ScriptletsFor("med.example"); len(got) != 1 || len(got[0].Args[0]) != 2500 {
		t.Errorf("5 KiB scriptlet rule: %+v", got)
	}

	// Dedup and deterministic ordering across suffixes + 256 per-doc cap
	var sb strings.Builder
	sb.WriteString("example.com##+js(set, dup, 1)\n")
	sb.WriteString("sub.example.com##+js(set-constant, dup, 1)\n")
	for i := 0; i < 300; i++ {
		sb.WriteString("cap.example##+js(set, k" + strconv.Itoa(i) + ", " + strconv.Itoa(i) + ")\n")
	}
	e2 := buildWithList(t, "ublock-filters", sb.String())
	if got := e2.ScriptletsFor("sub.example.com"); len(got) != 1 || got[0].Args[0] != "dup" {
		t.Errorf("dedup across suffixes: %+v", got)
	}
	capped := e2.ScriptletsFor("cap.example")
	if len(capped) != maxDocScriptlets {
		t.Fatalf("per-doc cap: got %d, want %d", len(capped), maxDocScriptlets)
	}
	for i := 0; i < maxDocScriptlets; i++ {
		if capped[i].Args[0] != "k"+strconv.Itoa(i) {
			t.Fatalf("order at %d: got %q, want k%d", i, capped[i].Args[0], i)
		}
	}

	// Immutability: mutating returned Args must not affect subsequent calls
	capped[0].Args[0] = "MUTATED"
	again := e2.ScriptletsFor("cap.example")
	if again[0].Args[0] != "k0" {
		t.Errorf("engine mutated via returned Args: %q", again[0].Args[0])
	}

	// Concurrent reads
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if s := e2.ScriptletsFor("cap.example"); len(s) != maxDocScriptlets {
					t.Errorf("concurrent len %d", len(s))
				}
				if s := e2.ScriptletsFor("none.example"); s != nil {
					t.Errorf("concurrent non-nil")
				}
			}
		}()
	}
	wg.Wait()

	// Per-list cap (maxScriptletsPerList)
	sb.Reset()
	for i := 0; i < maxScriptletsPerList+100; i++ {
		sb.WriteString("d" + strconv.Itoa(i) + ".example##+js(set, x, 1)\n")
	}
	b := NewBuilder()
	ls := b.AddList("ublock-filters", []byte(sb.String()))
	if ls.Scriptlets != maxScriptletsPerList {
		t.Errorf("per-list cap: got %d, want %d", ls.Scriptlets, maxScriptletsPerList)
	}
}

func TestScriptletsZeroAlloc(t *testing.T) {
	// Engine WITH entity scriptlets and normal scriptlets
	e := buildWithList(t, "ublock-filters", `
www.youtube.com##+js(set, ytInitialPlayerResponse.adPlacements, undefined)
google.*##+js(set, x, 1)
example.com,~sub.example.com##+js(aopr, y)
@@||other.example^$document
`)
	// Warm up (none needed, but confirms steady state)
	if got := e.ScriptletsFor("nomatch.example.org"); got != nil {
		t.Fatalf("unexpected match: %+v", got)
	}
	allocs := testing.AllocsPerRun(200, func() {
		if s := e.ScriptletsFor("nomatch.example.org"); s != nil {
			t.Fatal("unexpected non-nil")
		}
	})
	if allocs != 0 {
		t.Errorf("ScriptletsFor on host without scriptlets allocated %.1f times/run, want 0", allocs)
	}
	// Also test engine with NO scriptlets at all
	empty := buildWithList(t, "easylist", "||ads.example^\n##.ad\n")
	allocs = testing.AllocsPerRun(200, func() {
		if s := empty.ScriptletsFor("www.youtube.com"); s != nil {
			t.Fatal("unexpected non-nil")
		}
	})
	if allocs != 0 {
		t.Errorf("ScriptletsFor on engine without scriptlets allocated %.1f times/run, want 0", allocs)
	}
}

func TestScriptletSerializeRoundTrip(t *testing.T) {
	b := NewBuilder()
	b.AddList("easyprivacy", []byte("ep.example##+js(set, ep, 1)\n"))
	b.AddList("ublock-filters", []byte(`
www.youtube.com##+js(set, ytInitialPlayerResponse.adPlacements, undefined)
www.youtube.com##+js(trusted-rpfr, '"adPlacements"', '"no_ads"', player?)
google.*,~google.co.uk##+js(aopr, g)
off.example##+js(set, x, 1)
off.example#@#+js()
`))
	e := b.Build()
	raw := e.Encode("meta-v9")
	e2, meta, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if meta != "meta-v9" {
		t.Fatalf("meta %q", meta)
	}
	if e.Stats().Scriptlets != e2.Stats().Scriptlets || e2.Stats().Scriptlets != 6 {
		t.Errorf("stats Scriptlets: %d vs %d", e.Stats().Scriptlets, e2.Stats().Scriptlets)
	}
	for _, h := range []string{"ep.example", "www.youtube.com", "www.google.de", "www.google.co.uk", "off.example", "other.example"} {
		s1, s2 := e.ScriptletsFor(h), e2.ScriptletsFor(h)
		if !reflect.DeepEqual(s1, s2) {
			t.Errorf("round-trip %q:\n  before=%#v\n  after =%#v", h, s1, s2)
		}
	}
	// Old format version is rejected
	old := append([]byte(nil), raw...)
	old[len(engineMagic)] = formatVersion - 1
	old = withCRC(old)
	if _, _, err := Decode(old); err == nil {
		t.Error("old formatVersion accepted")
	}
	// Global #@#+js() round-trips cleanly
	eOff := buildWithList(t, "ublock-filters", "a.example##+js(set, x, 1)\n#@#+js()\n")
	eOff2, _, err := Decode(eOff.Encode("off"))
	if err != nil {
		t.Fatalf("Decode global off: %v", err)
	}
	if got := eOff2.ScriptletsFor("a.example"); got != nil {
		t.Errorf("decoded global #@#+js(): got %+v, want nil", got)
	}
}

func TestPageScriptletsPauseAndAllowList(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	allowSite := false
	s := New(Options{
		Now: func() time.Time { return now },
		Policy: &Policy{
			Enabled: true,
			EnabledFor: func(top *url.URL) bool {
				return !allowSite
			},
		},
		Rules: strings.Join([]string{
			"www.youtube.com##+js(set, ytAds, undefined)",
			"frame.example##+js(aopr, frameAd)",
			"@@||ehide.example^$elemhide",
			"ehide.example##+js(set, keep, true)",
			"@@||doc.example/special$document",
			"doc.example##+js(set, x, 1)",
		}, "\n"),
	})
	defer s.Close()

	ytURL := mustURL("https://www.youtube.com/watch?v=1")
	frameURL := mustURL("https://frame.example/embed")

	// Normal page & frame (frame uses its own host)
	pg := s.NewPage(ytURL, nil)
	if got := pg.Scriptlets(ytURL, nil); len(got) != 1 || got[0].Name != "set-constant" || !got[0].Trusted {
		t.Errorf("top page scriptlets: %+v", got)
	}
	if got := pg.Scriptlets(frameURL, ytURL); len(got) != 1 || got[0].Name != "abort-on-property-read" {
		t.Errorf("frame scriptlets: %+v", got)
	}
	// Non-http(s) document gets nil
	if got := pg.Scriptlets(mustURL("about:blank"), ytURL); got != nil {
		t.Errorf("about:blank got %+v", got)
	}

	// $elemhide on top page does NOT suppress scriptlets
	ehURL := mustURL("https://ehide.example/")
	pgEH := s.NewPage(ehURL, nil)
	if !pgEH.Flags().ElemHide {
		t.Fatal("expected ElemHide flag")
	}
	if got := pgEH.Scriptlets(ehURL, nil); len(got) != 1 {
		t.Errorf("elemhide suppressed scriptlets: %+v", got)
	}

	// Path-specific @@...$document suppresses on /special, not /other
	docSpecial := mustURL("https://doc.example/special")
	docOther := mustURL("https://doc.example/other")
	if got := s.NewPage(docSpecial, nil).Scriptlets(docSpecial, nil); got != nil {
		t.Errorf("path $document did not suppress scriptlets: %+v", got)
	}
	if got := s.NewPage(docOther, nil).Scriptlets(docOther, nil); len(got) != 1 {
		t.Errorf("non-matching path suppressed scriptlets: %+v", got)
	}
	// Frame inheriting $document gets nil
	if got := pg.ScriptletsFor(frameURL, ytURL, PageFlags{Document: true}); got != nil {
		t.Errorf("inherited $document did not suppress frame scriptlets: %+v", got)
	}
	// Frame inheriting $elemhide/$specifichide/$generichide still gets scriptlets
	if got := pg.ScriptletsFor(frameURL, ytURL, PageFlags{ElemHide: true, GenericHide: true, SpecificHide: true}); len(got) != 1 {
		t.Errorf("inherited elemhide suppressed frame scriptlets: %+v", got)
	}

	// Pause suppresses scriptlets immediately; Resume restores them
	s.Pause(time.Hour)
	if got := pg.Scriptlets(ytURL, nil); got != nil {
		t.Errorf("paused page still returned scriptlets: %+v", got)
	}
	s.Resume()
	if got := pg.Scriptlets(ytURL, nil); len(got) != 1 {
		t.Errorf("resumed page missing scriptlets: %+v", got)
	}

	// Per-site allow-list (EnabledFor == false) suppresses scriptlets
	allowSite = true
	pgOff := s.NewPage(ytURL, nil)
	if got := pgOff.Scriptlets(ytURL, nil); got != nil {
		t.Errorf("allow-listed site returned scriptlets: %+v", got)
	}
}

func TestCheckRulesScriptletsAndUserRules(t *testing.T) {
	for _, okRule := range []string{
		"example.com##+js(set, a, 1)",
		"example.com##+js(trusted-set-cookie, k, v)",
		"example.com#@#+js(set, a, 1)",
		"example.com#@#+js()",
		"#@#+js()",
		"google.*##+js(aopr, x)",
	} {
		if st, msg := CheckRule(okRule); st != RuleOK {
			t.Errorf("CheckRule(%q) = %v %q, want RuleOK", okRule, st, msg)
		}
	}
	for rule, wantSt := range map[string]RuleStatus{
		"##+js(set, a, 1)":                                            RuleUnsupported,
		"*##+js(set, a, 1)":                                           RuleUnsupported,
		"pcgamer.com>>##+js(nowoif)":                                  RuleUnsupported,
		"example.com#?#+js(set, a, 1)":                                RuleUnsupported,
		"example.com##+js()":                                          RuleError,
		"example.com##+js(set, a":                                     RuleError,
		"~example.com#@#+js()":                                        RuleError,
		"example.com##+js(" + strings.Repeat("a", 65) + ")":           RuleError,
		"example.com##+js(set" + strings.Repeat(", a", 17) + ")":      RuleError,
		"example.com##+js(set, " + strings.Repeat("a", 4097) + ")":    RuleError,
		"example.com##+js(set, a, " + strings.Repeat("a", 8200) + ")": RuleError,
	} {
		st, msg := CheckRule(rule)
		if st != wantSt || msg == "" {
			t.Errorf("CheckRule(%q) = %v %q, want %v with message", rule, st, msg, wantSt)
		}
	}

	// My filters accepts trusted scriptlets and applies them live.
	s := New(Options{})
	defer s.Close()
	ch := s.WaitRebuilt()
	if err := s.AddUserRule("example.com##+js(trusted-set-cookie, consent, yes)"); err != nil {
		t.Fatal(err)
	}
	<-ch
	got := s.Engine().ScriptletsFor("example.com")
	want := []Scriptlet{{Name: "trusted-set-cookie", Args: []string{"consent", "yes"}, Trusted: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("My filters trusted scriptlet: got %+v, want %+v", got, want)
	}

	// List download counts scriptlets in ListStatus and non-empty check.
	ff := newFake()
	ff.body[listURL("ublock-filters")] = "example.com##+js(set, a, 1)\n"
	s2 := New(Options{Fetch: ff.fetch, Policy: &Policy{Enabled: true, Lists: []string{"ublock-filters"}}})
	defer s2.Close()
	s2.updateDue(context.Background())
	var found ListStatus
	for _, l := range s2.Status().Lists {
		if l.ID == "ublock-filters" {
			found = l
		}
	}
	if found.Scriptlets != 1 || found.Error != "" {
		t.Errorf("ListStatus after scriptlet-only list: %+v", found)
	}
}

func TestScriptletsRealDataExcerpt(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "scriptlets_realdata.txt"))
	if err != nil {
		t.Fatal(err)
	}
	b := NewBuilder()
	ls := b.AddList("ublock-filters", data)
	e := b.Build()
	if ls.Scriptlets < 30 {
		t.Fatalf("expected >= 30 scriptlet rules from excerpt, got %+v", ls)
	}
	if e.Stats().Network != 0 {
		t.Errorf("excerpt had unexpected network rules: %+v", e.Stats())
	}

	// YouTube desktop
	yt := e.ScriptletsFor("www.youtube.com")
	if len(yt) != 12 {
		t.Fatalf("www.youtube.com: got %d scriptlets (%+v), want 12", len(yt), yt)
	}
	wantNames := map[string]int{}
	for _, s := range yt {
		wantNames[s.Name]++
		if !s.Trusted {
			t.Errorf("expected Trusted=true from ublock-filters: %+v", s)
		}
	}
	for name, cnt := range map[string]int{
		"set-constant":                   4,
		"json-prune":                     1,
		"json-prune-fetch-response":      1,
		"trusted-replace-xhr-response":   2,
		"trusted-replace-fetch-response": 2,
		"prevent-xhr":                    1,
		"trusted-click-element":          1,
	} {
		if wantNames[name] != cnt {
			t.Errorf("www.youtube.com %q count = %d, want %d", name, wantNames[name], cnt)
		}
	}

	// YouTube mobile & nocookie
	if m := e.ScriptletsFor("m.youtube.com"); len(m) != 9 {
		t.Errorf("m.youtube.com: got %d scriptlets (%+v), want 9", len(m), m)
	}
	if nc := e.ScriptletsFor("youtube-nocookie.com"); len(nc) != 7 {
		t.Errorf("youtube-nocookie.com: got %d scriptlets (%+v), want 7", len(nc), nc)
	}

	// Escaped commas in foxnews nostif rule
	fox := e.ScriptletsFor("www.foxnews.com")
	foundNostif := false
	for _, s := range fox {
		if s.Name == "prevent-setTimeout" && len(s.Args) == 1 && s.Args[0] == `,G=null),clearTimeout(K),!` {
			foundNostif = true
		}
	}
	if !foundNostif {
		t.Errorf("foxnews nostif escaped commas not parsed: %+v", fox)
	}

	// Quoted JSON with commas in haut-koenigsbourg.fr
	hk := e.ScriptletsFor("haut-koenigsbourg.fr")
	if len(hk) != 1 || hk[0].Name != "trusted-set-cookie" || hk[0].Args[1] != `{"matomo":false,"youtube":true}` {
		t.Errorf("haut-koenigsbourg.fr: %+v", hk)
	}

	// Exceptions cancel rules (including alias & entity exceptions)
	for _, h := range []string{"vr.pornhat.com", "pcgames.de", "mywot.com", "uii.io"} {
		if got := e.ScriptletsFor(h); got != nil {
			t.Errorf("%s should be excepted, got %+v", h, got)
		}
	}

	// Entity rule ebay.* matches ebay.co.uk
	if eb := e.ScriptletsFor("www.ebay.co.uk"); len(eb) != 1 || eb[0].Name != "abort-on-property-write" {
		t.Errorf("www.ebay.co.uk: %+v", eb)
	}

	// Round trip preserves everything
	e2, _, err := Decode(e.Encode("excerpt"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(yt, e2.ScriptletsFor("www.youtube.com")) {
		t.Errorf("excerpt round-trip mismatch")
	}
}

func FuzzParseScriptlet(f *testing.F) {
	seeds := []string{
		"example.com##+js(set, a, 1)",
		"www.youtube.com##+js(trusted-rpfr, '\"adPlacements\"', '\"no_ads\"', player?)",
		"www.youtube.com##+js(trusted-replace-xhr-response, /\"adPlacements.*?([A-Z]\"\\}|\"\\}{2\\,4})\\}\\]\\,/, , /playlist\\?list=/)",
		"google.*,~google.co.uk##+js(nostif, \\,G=null\\), 100)",
		"example.com#@#+js()",
		"#@#+js()",
		"example.com#@#+js(set-constant, a, 1)",
		"##+js(set, a, 1)",
		"example.com##+js('a\\'b', \"c\\\"d\", `e\\`f`, , '')",
		"pcgamer.com>>##+js(nowoif)",
		"example.com##+js(",
		"example.com##+js()",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 16384 {
			return
		}
		CheckRules(input)
		b := NewBuilder()
		b.AddList("ublock-filters", []byte(input))
		e := b.Build()
		for _, h := range []string{"example.com", "www.youtube.com", "www.google.fr", "google.co.uk"} {
			s := e.ScriptletsFor(h)
			if len(s) > maxDocScriptlets {
				t.Fatalf("exceeded maxDocScriptlets: %d", len(s))
			}
			for _, sc := range s {
				if len(sc.Name) == 0 || len(sc.Name) > maxScriptletNameLen {
					t.Fatalf("invalid name %q", sc.Name)
				}
				if len(sc.Args) > maxScriptletArgs {
					t.Fatalf("too many args: %d", len(sc.Args))
				}
				for _, a := range sc.Args {
					if len(a) > maxScriptletArgLen {
						t.Fatalf("arg too long: %d", len(a))
					}
				}
			}
		}
		data := e.Encode("fz")
		e2, _, err := Decode(data)
		if err != nil {
			t.Fatalf("round trip: %v", err)
		}
		for _, h := range []string{"example.com", "www.youtube.com", "www.google.fr"} {
			if !reflect.DeepEqual(e.ScriptletsFor(h), e2.ScriptletsFor(h)) {
				t.Fatalf("round trip mismatch on %q", h)
			}
		}
	})
}
