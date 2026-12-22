package css

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// oracleStyleSeeds returns the contents of the <style> elements of a
// deterministic sample of the layout oracle pages (at most 60 seeds of at
// most 32 KiB each).
func oracleStyleSeeds() []string {
	var files []string
	filepath.Walk("../testdata/oracle", func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".html") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	const want = 60
	step := 1
	if len(files) > want {
		step = len(files) / want
	}
	var out []string
	for i := 0; i < len(files) && len(out) < want; i += step {
		b, err := os.ReadFile(files[i])
		if err != nil {
			continue
		}
		var sb strings.Builder
		s := string(b)
		for {
			lo := strings.Index(strings.ToLower(s), "<style")
			if lo < 0 {
				break
			}
			s = s[lo:]
			gt := strings.IndexByte(s, '>')
			if gt < 0 {
				break
			}
			s = s[gt+1:]
			end := strings.Index(strings.ToLower(s), "</style")
			if end < 0 {
				end = len(s)
			}
			sb.WriteString(s[:end])
			sb.WriteByte('\n')
			s = s[end:]
		}
		if css := sb.String(); strings.TrimSpace(css) != "" {
			if len(css) > 32<<10 {
				css = css[:32<<10]
			}
			out = append(out, css)
		}
	}
	return out
}

var atRuleSeeds = []string{
	"@font-face{font-family:x;src:url(a.woff2) format('woff2') tech(variations),local('B C');unicode-range:U+0-7F,U+4??,u+1F600-1F64F;font-weight:100 900;font-stretch:50% 200%;font-style:oblique 10deg 20deg;font-display:swap}",
	"@media (min-width: 300px) and (max-resolution: 2dppx) { @font-face { font-family: y; src: url(b) } }",
	"@supports (display:grid) { @font-face { font-family: z; unicode-range: U+10FFFF } }",
	"@keyframes k{from{opacity:0;transform:translate(1px)}50%,75%{opacity:.5;width:calc(10px + 5%)}to{opacity:1;color:red}}",
	"@keyframes \"q\" { 0% { margin: 1px 2px } 100% { margin: 3em auto; background-color: rgb(1 2 3 / .5) } }",
	"@page :first { margin: 1in; size: A4 landscape } @page wide { size: 10in 5in }",
	"@layer base { @keyframes k { to { left: 10px } } } @media print { @keyframes k { to { left: 20px } } }",
	"@media (prefers-color-scheme: dark) and (hover: none), (orientation: portrait) and (aspect-ratio > 16/9) { a { color: red } }",
	"@media (400px <= width <= 800px) and (-webkit-min-device-pixel-ratio: 1.5), not all and (monochrome) {}",
	"@container (min-width: 1px) { @keyframes k { from { top: 0 } } }",
	"@property --x { syntax: '<length>'; inherits: false; initial-value: 1px } @keyframes k { to { --x: 10px } }",
	"@font-face { unicode-range: U+?????? , U+0-0 }",
}

// FuzzAtRules exercises at-rule evaluation that the cascade-level fuzzers do
// not reach: @font-face descriptors (src, unicode-range, weight/stretch
// ranges) under fuzzed media environments, @keyframes lookup, keyframe
// application and interpolation between keyframes, @page rules, and media
// query evaluation against a fuzzed environment.
func FuzzAtRules(f *testing.F) {
	for i, s := range atRuleSeeds {
		f.Add(s, float64(320+i*100), float64(240), byte(i))
	}
	f.Add("U+0-7F, U+100-1FF", 0.0, 0.0, byte(0))
	f.Add("(width > 0) and (resolution: 1x)", math.Inf(1), math.NaN(), byte(0xff))
	f.Fuzz(func(t *testing.T, src string, w, h float64, flags byte) {
		if len(src) > 1<<14 {
			return
		}
		fuzzcheck.Run(t, func() { fuzzAtRules(t, src, w, h, flags) }, src, w, h, flags)
	})
}

func fuzzAtRules(t *testing.T, src string, w, h float64, flags byte) {
	env := &MediaEnv{
		Width: w, Height: h, DPR: float64(flags&7) / 2,
		PrefersDark: flags&8 != 0, Print: flags&16 != 0, NoHover: flags&32 != 0,
		CoarsePointer: flags&64 != 0, Monochrome: flags&128 != 0,
		ScreenWidth: h, ScreenHeight: w,
	}
	for _, r := range parseUnicodeRanges(src) {
		if r.Lo > r.Hi || r.Hi > 0x10FFFF || r.Lo < 0 {
			t.Fatalf("parseUnicodeRanges(%q): bad range %+v", src, r)
		}
	}
	ParseMediaQueryList(src).Matches(env)

	sheet := ParseStylesheet(src, "http://example.com/a/b.css", OriginAuthor)
	check := func(ff *FontFaceRule) {
		for _, r := range ff.UnicodeRange {
			if r.Lo > r.Hi || r.Hi > 0x10FFFF || r.Lo < 0 {
				t.Fatalf("@font-face unicode-range %+v", r)
			}
		}
		for _, c := range []rune{0, 'a', 0x4e00, 0x1F600, 0x10FFFF} {
			ff.Covers(c)
		}
		_ = ff.CSSText()
	}
	for _, ff := range sheet.FontFaces(env) {
		check(ff)
	}
	for _, ff := range sheet.FontFaces(nil) {
		check(ff)
	}

	eng := NewEngine(nil)
	eng.SetMedia(*env)
	eng.SetSheets([]*Stylesheet{sheet})
	for _, ff := range eng.FontFaces() {
		check(ff)
	}
	for _, p := range eng.PageRules() {
		_ = p.CSSText()
	}
	root := E("html", "", E("body", "class=x", E("div", "id=a class=b", E("p", "class=c"))))
	el := root.find("a")
	pcs := eng.Compute(root, nil, nil, PseudoNone)
	base := eng.Compute(el, nil, pcs, PseudoNone)
	for p := PseudoNone; p <= PseudoBackdrop; p++ {
		eng.HasPseudoRules(p)
	}
	eng.MatchedSelectors(el, PseudoNone)

	// Every @keyframes name in the sheet (top level and nested in
	// conditional/layer rules).
	names := map[string]bool{"k": true}
	var walk func(rs []Rule, depth int)
	walk = func(rs []Rule, depth int) {
		if depth > 8 {
			return
		}
		for _, r := range rs {
			switch r := r.(type) {
			case *KeyframesRule:
				names[r.Name] = true
			case *MediaRule:
				walk(r.Rules, depth+1)
			case *SupportsRule:
				walk(r.Rules, depth+1)
			case *LayerBlockRule:
				walk(r.Rules, depth+1)
			case *ContainerRule:
				walk(r.Rules, depth+1)
			}
		}
	}
	walk(sheet.Rules, 0)
	n := 0
	for name := range names {
		if n++; n > 8 {
			break
		}
		kr := eng.Keyframes(name)
		if kr == nil {
			continue
		}
		_ = kr.CSSText()
		var frames []*ComputedStyle
		for i, k := range kr.Keyframes {
			for _, o := range k.Offsets {
				if !(o >= 0 && o <= 1) {
					t.Fatalf("keyframe offset %v outside [0,1] (%q)", o, k.KeyText)
				}
			}
			if i < 4 {
				frames = append(frames, eng.ApplyKeyframe(base, pcs, k))
			}
		}
		if len(frames) >= 2 {
			out := base.Clone()
			p := float64(flags) / 200
			for _, prop := range AnimatableProperties() {
				InterpolateProperty(prop, frames[0], frames[1], out, p)
			}
			for _, prop := range []string{"opacity", "transform", "width", "color", "margin", "background-color", "left", "filter"} {
				out.GetPropertyValue(prop)
			}
		}
	}
}

// FuzzComputeValue computes one property (chosen by sel from every known
// property) from a fuzzed value, against a parent whose value for the same
// property is also fuzzed, then serializes the computed value and
// interpolates between parent and child. This reaches calc()/min()/max()/
// clamp() evaluation, var() substitution and the per-property value parsers
// and computed-value code.
func FuzzComputeValue(f *testing.F) {
	props := AllProperties()
	vals := []string{"calc(1px + 2em * 3 - 10%)", "min(10px, 5vw, max(1em, 2rem))", "clamp(1px, 50%, 10em)",
		"var(--a, 3px)", "inherit", "initial", "unset", "revert", "1px solid red", "auto", "none", "12px/1.5 serif",
		"rotate(45deg) translate(1px, 2%)", "linear-gradient(red, blue)", "repeat(3, 1fr)", "rgb(from red r g b)",
		"calc(1px / 0)", "calc(infinity * 1px)", "calc(-infinity * 1px)", "calc(NaN * 1px)", "1e308px", "attr(x px)"}
	for i := range props {
		f.Add(uint16(i), vals[i%len(vals)], vals[(i*7+3)%len(vals)])
	}
	f.Fuzz(func(t *testing.T, sel uint16, value, parentValue string) {
		if len(value)+len(parentValue) > 1<<13 {
			return
		}
		fuzzcheck.Run(t, func() {
			name := props[int(sel)%len(props)]
			eng := NewEngine(nil)
			eng.SetMedia(MediaEnv{Width: 800, Height: 600})
			root := E("html", "", E("body", "x=7", E("div", "id=a")))
			el := root.find("a")
			pdecls := ParseDeclarations("--a: 4px; font-size: 20px; " + name + ": " + parentValue)
			pcs := eng.Compute(root, pdecls, nil, PseudoNone)
			cs := eng.Compute(el, ParseDeclarations(name+": "+value), pcs, PseudoNone)
			_ = cs.GetPropertyValue(name)
			for _, lh := range Longhands(name) {
				_ = cs.GetPropertyValue(lh)
			}
			out := cs.Clone()
			InterpolateProperty(name, pcs, cs, out, 0.5)
			_ = out.GetPropertyValue(name)
			SupportsDeclarationText(name, value)
		}, sel, value, parentValue)
	})
}

// FuzzSerializeRoundTrip checks serialization invariants: escaped
// identifiers and strings tokenize back to the original text, and
// serializing a parsed declaration block is stable
// (serialize(parse(serialize(parse(s)))) == serialize(parse(s))).
func FuzzSerializeRoundTrip(f *testing.F) {
	for _, s := range []string{"a", "-", "--", "-1x", "1a", "a b", "\\", "\"", "a\x01b", "é", "\U0001F600",
		"a > b:not(.c, #d) ~ e[f=\"g\" i]::before", ":nth-child(-2n + 3 of .x)", "*|a, svg|rect",
		"margin: 1px 2px; color: RED !important", "font: 12px/1.5 'a b', serif", "--x: { a }; background: url(\"a b\") red",
		"border: 1px solid; border-left: none", "grid-area: a / b / c / d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		fuzzcheck.Run(t, func() { fuzzSerializeRoundTrip(t, s) }, s)
	})
}

func fuzzSerializeRoundTrip(t *testing.T, s string) {
	if s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0) {
		id := SerializeIdent(s)
		toks := Tokenize(id)
		if len(toks) == 0 || toks[0].Type != IdentToken || toks[0].Value != s || (len(toks) > 1 && toks[1].Type != EOFToken) {
			t.Fatalf("SerializeIdent(%q) = %q tokenizes to %+v", s, id, toks)
		}
		str := SerializeString(s)
		toks = Tokenize(str)
		if len(toks) == 0 || toks[0].Type != StringToken || toks[0].Value != s || (len(toks) > 1 && toks[1].Type != EOFToken) {
			t.Fatalf("SerializeString(%q) = %q tokenizes to %+v", s, str, toks)
		}
	}
	// SelectorList.String is a debug serialization (CSSOM uses the source
	// text), so only check that it does not fail.
	if l, err := ParseSelector(s); err == nil {
		_ = l.String()
	}
	b := ParseDeclarationBlock(s)
	c1 := b.CssText()
	c2 := ParseDeclarationBlock(c1).CssText()
	if c2 != c1 {
		t.Fatalf("declaration block serialization not stable: %q -> %q -> %q", s, c1, c2)
	}
}
