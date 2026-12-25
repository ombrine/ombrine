package webapi

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	"browser/dom"
)

func TestReplaceBounded(t *testing.T) {
	cases := []struct {
		re, text, repl string
		all            bool
	}{
		{`a(b)`, "xabyabz", "[$1]", true},
		{`a(b)`, "xabyabz", "[$1]", false},
		{`(?:)`, "abc", "-", true},
		{`"adPlacements.*?"\}`, `{"adPlacements":[1,2]"},"x":1}`, "", true},
		{`(?P<k>\w+)=`, "a=1&bb=2", "${k}:", true},
	}
	for _, c := range cases {
		re := regexp.MustCompile(c.re)
		want := re.ReplaceAllString(c.text, c.repl)
		if !c.all {
			loc := re.FindStringSubmatchIndex(c.text)
			want = c.text[:loc[0]] + string(re.ExpandString(nil, c.repl, c.text, loc)) + c.text[loc[1]:]
		}
		got, ok := replaceBounded(re, c.text, c.repl, c.all)
		if !ok || got != want {
			t.Errorf("replaceBounded(%q, %q, %q, %v) = %q, %v; want %q", c.re, c.text, c.repl, c.all, got, ok, want)
		}
	}

	// an empty-matching pattern over a large body: refused before the
	// gigabytes ReplaceAllString would allocate
	big := strings.Repeat("a", 1<<20)
	if _, ok := replaceBounded(regexp.MustCompile(`(?:)`), big, strings.Repeat("x", 4096), true); ok {
		t.Error("empty-match blowup accepted")
	}
	// one match whose template names a long group many times
	if _, ok := replaceBounded(regexp.MustCompile(`(a+)`), big, strings.Repeat("$1", 2000), false); ok {
		t.Error("group-reference blowup accepted")
	}
}

func TestScriptletDecodeDataURLText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"data:text/javascript;base64,YWJj", "abc"},
		{" data:;BASE64,YW Jj\nZA== ", "abcd"},        // whitespace, padding
		{"data:text/javascript;base64,YWJj!!", "abc"}, // garbage after valid input
		{"data:text/javascript;base64,Y", ""},
		{"data:text/javascript,a%20b%3Bc", "a b;c"},
		{"data:,100%25%zz%", "100%%zz%"}, // malformed escapes kept
		{"data:text/javascript", ""},     // no comma
		{"data:,a,b", "a,b"},
	}
	for _, c := range cases {
		if got := decodeDataURLText(c.in); got != c.want {
			t.Errorf("decodeDataURLText(%q) = %q; want %q", c.in, got, c.want)
		}
	}
	// the body read is capped
	big := "data:," + strings.Repeat("a", maxDataURLTextInput+100)
	if got := decodeDataURLText(big); len(got) != maxDataURLTextInput {
		t.Errorf("decoded %d bytes; want %d", len(got), maxDataURLTextInput)
	}
}

func TestScriptletSelectorAttrs(t *testing.T) {
	cases := []struct {
		sel  string
		want string
	}{
		{"div > button", ""},
		{"#box.ad", "class,id"},
		{`a[HREF^="https://x.test/#a.b"]`, "href"},
		{`[data-x='a]b'] , [ svg|title ], [*|lang|=en]`, "data-x,lang,title"},
		{`input:checked:not(.on)`, "checked,class,selected"},
		{`p::before, a:hover`, ""},
		{`a\.b\#c`, ""},
		{`[unterminated`, "unterminated"},
		{`[`, ""},
	}
	for _, c := range cases {
		set := map[string]bool{}
		selectorAttrs(c.sel, func(name string) { set[name] = true })
		var got []string
		for k := range set {
			got = append(got, k)
		}
		sort.Strings(got)
		if g := strings.Join(got, ","); g != c.want {
			t.Errorf("selectorAttrs(%q) = %q; want %q", c.sel, g, c.want)
		}
	}
}

func TestScriptletWatchesAttr(t *testing.T) {
	w := &Window{}
	st := &scriptletState{}
	w.addRemoveClass(st, []string{"blur", "#box", "stay"})
	w.addSetAttr(st, []string{"div[data-Lock]", "aria-hidden", "false", "stay"}, false)
	w.addRemoveAttr(st, []string{"onclick", "body"}) // not stay: never watches
	w.addHrefSanitizer(st, []string{"a.out", "[data-url]"})
	for _, name := range []string{"class", "id", "data-lock", "aria-hidden", "href", "data-url", "CLASS"} {
		if !st.watchesAttr(name) {
			t.Errorf("watchesAttr(%q) = false", name)
		}
	}
	for _, name := range []string{"style", "onclick", "title", "hidden"} {
		if st.watchesAttr(name) {
			t.Errorf("watchesAttr(%q) = true", name)
		}
	}
	// a click rule watches its selectors' attributes and visibility
	// changes while it is unfinished
	w.addTrustedClickElement(st, []string{"button[data-consent]"}, true)
	for _, name := range []string{"style", "hidden", "data-consent"} {
		if !st.watchesAttr(name) {
			t.Errorf("click rule: watchesAttr(%q) = false", name)
		}
	}
	st.clickRules[0].done = true
	if st.watchesAttr("style") || st.watchesAttr("data-consent") {
		t.Error("finished click rule still watches")
	}
}

func TestScriptletSafetyHelpers(t *testing.T) {
	dangerousURLs := []string{
		"javascript:alert(1)",
		"  \t\n JaVa\tScRiPt:alert(1)",
		"\x01javascript:alert(1)",
		"&#106;avascript:alert(1)",
		"&#x6A;avascript:alert(1)",
		"&#106avascript:alert(1)",
		"java&Tab;script&colon;alert(1)",
		"&amp;#106;avascript:alert(1)",
		"vbscript:msgbox(1)",
		"data:text/html,<script>alert(1)</script>",
		"DATA: text/html ; base64,PHNjcmlwdD4=",
		"data:text/\nhtml,<script>1</script>",
		"data:image/svg+xml,<svg onload=alert(1)>",
		"data:application/xhtml+xml,<html/>",
		"data:text/javascript,alert(1)",
	}
	for _, u := range dangerousURLs {
		if !isDangerousScriptletURL(u) {
			t.Errorf("isDangerousScriptletURL(%q) = false, want true", u)
		}
	}
	safeURLs := []string{
		"",
		"https://example.test/page?q=javascript:1",
		"http://example.test/",
		"/relative/path",
		"#anchor",
		"mailto:user@example.test",
		"data:image/png;base64,iVBORw0KGgo=",
		"data:text/plain,hello",
	}
	for _, u := range safeURLs {
		if isDangerousScriptletURL(u) {
			t.Errorf("isDangerousScriptletURL(%q) = true, want false", u)
		}
	}

	dangerousStyles := []string{
		"width: expression(alert(1))",
		"width: ex/**/pression(alert(1))",
		`width: \65 xpression(alert(1))`,
		"background: url(javascript:alert(1))",
		"background: url(\"JaVa\tScRiPt:alert(1)\")",
		`background: url(\6a avascript:alert(1))`,
		`background: url("java\09 script:alert(1)")`,
		"background: url(data:text/html,<script>1</script>)",
		"behavior: url(x.htc)",
		"-moz-binding: url(x.xml)",
		"@import 'javascript:alert(1)';",
	}
	for _, s := range dangerousStyles {
		if !isDangerousStyleValue(s) {
			t.Errorf("isDangerousStyleValue(%q) = false, want true", s)
		}
	}
	safeStyles := []string{
		"",
		"display: none; color: red",
		"--my-expression: 1",
		"background: url(https://example.test/a.png)",
		"background: url(data:image/png;base64,iVBORw0KGgo=)",
	}
	for _, s := range safeStyles {
		if isDangerousStyleValue(s) {
			t.Errorf("isDangerousStyleValue(%q) = true, want false", s)
		}
	}

	// Executable script classification.
	doc := dom.NewDocument()
	mkScript := func(ns, typ, lang string) *dom.Node {
		n, _ := doc.CreateElementNS(ns, "script")
		if typ != "" {
			n.SetAttribute("type", typ)
		}
		if lang != "" {
			n.SetAttribute("language", lang)
		}
		return n
	}
	for _, tc := range []struct {
		el   *dom.Node
		want bool
	}{
		{mkScript(dom.NamespaceHTML, "", ""), true},
		{mkScript(dom.NamespaceHTML, "text/javascript", ""), true},
		{mkScript(dom.NamespaceHTML, "application/javascript; charset=utf-8", ""), true},
		{mkScript(dom.NamespaceHTML, "module", ""), true},
		{mkScript(dom.NamespaceHTML, "importmap", ""), true},
		{mkScript(dom.NamespaceHTML, "speculationrules", ""), true},
		{mkScript(dom.NamespaceHTML, "", "javascript"), true},
		{mkScript(dom.NamespaceSVG, "application/json", ""), true},
		{mkScript(dom.NamespaceHTML, "application/json", ""), false},
		{mkScript(dom.NamespaceHTML, "application/ld+json", ""), false},
		{mkScript(dom.NamespaceHTML, "text/plain", ""), false},
	} {
		if got := isExecutableScriptElement(tc.el); got != tc.want {
			t.Errorf("isExecutableScriptElement(ns=%q type=%q lang=%q) = %v, want %v",
				tc.el.Namespace, tc.el.GetAttr("type"), tc.el.GetAttr("language"), got, tc.want)
		}
	}

	// Fixed vocabulary, JSON bounds, and backreference rejection.
	for _, okWord := range []string{"", "true", "false", "yes", "no", "accepted", "nonessential", "hidden", "-1", "0", "32767"} {
		if !isScriptletVocabWord(okWord) {
			t.Errorf("isScriptletVocabWord(%q) = false, want true", okWord)
		}
		if !isAllowedTextReplacement(okWord) {
			t.Errorf("isAllowedTextReplacement(%q) = false, want true", okWord)
		}
	}
	for _, badWord := range []string{"YWxlcnQoMSk", "window.fromFilter=42;", "$1", "$&", "007", "-0", "-2", "32768", "hello-world", `"no_ads"`} {
		if isScriptletVocabWord(badWord) {
			t.Errorf("isScriptletVocabWord(%q) = true, want false", badWord)
		}
		if isAllowedTextReplacement(badWord) {
			t.Errorf("isAllowedTextReplacement(%q) = true, want false", badWord)
		}
	}
	// Identifier-like names (^[A-Za-z_$][A-Za-z0-9_$.-]{0,63}$) and allowed names.
	max64 := "a" + strings.Repeat("b", 63)
	tooLong65 := "a" + strings.Repeat("b", 64)
	for _, okName := range []string{"a", "_", "$", "cfg", "account-storage", "yt.player.v1", "$foo_1.bar-2", max64} {
		if !isScriptletIdentifierName(okName) {
			t.Errorf("isScriptletIdentifierName(%q) = false, want true", okName)
		}
		if !isScriptletAllowedName(okName) {
			t.Errorf("isScriptletAllowedName(%q) = false, want true", okName)
		}
	}
	for _, badIdent := range []string{
		"", "0", "-1", "1abc", "-abc", ".abc", tooLong65,
		"window.fromFilter=42", "a(b)", "a)b", "a'b", `a"b`, "a`b",
		"a b", "a;b", "a[0]", "a]b", "a{b}", "a+b", "a/b", "a:b", "xlink:href",
		"a\\b", "café",
	} {
		if isScriptletIdentifierName(badIdent) {
			t.Errorf("isScriptletIdentifierName(%q) = true, want false", badIdent)
		}
	}
	for _, okNumName := range []string{"-1", "0", "1", "42", "32767"} {
		if !isScriptletAllowedName(okNumName) {
			t.Errorf("isScriptletAllowedName(%q) = false, want true", okNumName)
		}
	}
	for _, badName := range []string{
		"", "-2", "32768", "007", "-0", "1abc", tooLong65,
		"window.fromFilter=42", "a(b)", "a;b", "a b", "a:b", "a[0]", "a/b", "a+b",
	} {
		if isScriptletAllowedName(badName) {
			t.Errorf("isScriptletAllowedName(%q) = true, want false", badName)
		}
	}
	if !validScriptletPropChain([]string{"yt", "config_", "0", "adSlots"}) {
		t.Error("valid property chain rejected")
	}
	if validScriptletPropChain(nil) || validScriptletPropChain([]string{"fromFilter=42"}) || validScriptletPropChain([]string{"a", "b(1)"}) {
		t.Error("invalid property chain accepted")
	}
}
