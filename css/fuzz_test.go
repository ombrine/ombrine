package css

import (
	"testing"

	"browser/internal/fuzzcheck"
)

var fuzzSeeds = []string{
	"a{color:red}",
	"@media (min-width: 10px) { a { b: c } }",
	".a { .b { color: red } &:hover { x: y } @media print { width: 1px } }",
	"@import url(x.css) layer(a) supports(display:grid) screen;",
	"@font-face{font-family:x;src:url(a) format('woff'),local(b);unicode-range:U+0-7F}",
	"@keyframes k{from{opacity:0}50%{opacity:.5}to{opacity:1}}",
	"@layer a,b;@layer a{p{color:red}}",
	"@supports selector(:has(a)) and (display:grid){a{b:c}}",
	"a:is(b,c):has(> d ~ e):nth-child(2n+1 of .x)::before{content:'x' counter(a) attr(b)}",
	"a{width:calc(1px + 2% * (3 - min(4px, 5em)) / clamp(1, 2, 3))}",
	"a{color:color-mix(in oklch longer hue, rgb(from red r g b / .5), lab(50 20 30))}",
	"a{background:linear-gradient(to right, red 10%, blue 20% 30%, 40%, green), url(a) center/cover}",
	"a{--x: var(--y, var(--z)); width: var(--x)}",
	"a{grid-template: 'a b' 10px [x] 'c d' / repeat(auto-fill, minmax(10px, 1fr))}",
	"a{font: italic small-caps bold condensed 12px/1.5 'A', serif}",
	"@scope (.a) to (.b) { img { x: y } }",
	"@container card (width > 10px) and style(--x: 1) { a { b: c } }",
	"a{transform:matrix3d(1,0,0,0,0,1,0,0,0,0,1,0,0,0,0,1) rotate3d(1,1,1,45deg)}",
	"\\",
	"url(",
	"/*",
	"a{b:\"",
	"@media screen and (400px <= width < 800px), not print {}",
}

func FuzzParseStylesheet(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	for _, s := range oracleStyleSeeds() {
		f.Add(s)
	}
	root := E("html", "", E("body", "class=x", E("div", "id=a class=b", E("p", "class=c"))))
	el := root.find("a")
	f.Fuzz(func(t *testing.T, src string) {
		fuzzcheck.Run(t, func() {
			if len(src) > 1<<15 {
				return
			}
			s := ParseStylesheet(src, "http://example.com/", OriginAuthor)
			_ = s.CSSText()
			eng := NewEngine(nil)
			eng.SetSheets([]*Stylesheet{s})
			p := eng.Compute(root, ParseDeclarations(src), nil, PseudoNone)
			cs := eng.Compute(el, ParseDeclarations(src), p, PseudoNone)
			eng.Compute(el, nil, cs, PseudoBefore)
			for _, n := range []string{"color", "width", "background", "font", "transform", "grid-template", "margin"} {
				cs.GetPropertyValue(n)
			}
		}, src)
	})
}

func FuzzParseSelector(f *testing.F) {
	for _, s := range []string{"a", "a > b ~ c + d", ":is(a, :not(b)):has(> c)", ":nth-child(2n+1 of a, b)", "[a|=b i]", "::before", ":lang(en, \"*-x\")", "*|*", "&"} {
		f.Add(s)
	}
	root := testTree()
	els := []*tElem{root, root.find("p1"), root.find("li3"), root.find("em1")}
	f.Fuzz(func(t *testing.T, src string) {
		fuzzcheck.Run(t, func() {
			if len(src) > 4096 {
				return
			}
			l, err := ParseSelector(src)
			if err != nil {
				return
			}
			_ = l.String()
			for _, e := range els {
				l.Matches(e)
			}
		}, src)
	})
}

func FuzzDeclarationBlock(f *testing.F) {
	for _, s := range []string{"margin: 1px 2px", "font: 12px serif", "background: red url(x) no-repeat", "--a: {;}", "border: 1px solid; border-left: none", "grid: auto-flow / 1fr", "flex: 1"} {
		f.Add(s, "transition", "opacity 1s")
	}
	f.Fuzz(func(t *testing.T, src, name, value string) {
		fuzzcheck.Run(t, func() {
			if len(src)+len(value) > 1<<13 {
				return
			}
			b := ParseDeclarationBlock(src)
			_ = b.CssText()
			b.SetProperty(name, value, "")
			_ = b.GetPropertyValue(name)
			again := ParseDeclarationBlock(b.CssText())
			_ = again.CssText()
			for i := 0; i < b.Length(); i++ {
				b.GetPropertyValue(b.Item(i))
			}
		}, src, name, value)
	})
}

func FuzzParseColorAndLength(f *testing.F) {
	for _, s := range []string{"red", "#abc", "rgb(1 2 3 / 50%)", "calc(1px + 2%)", "color-mix(in lab, red, blue)", "clamp(1px, 2vw, 3em)", "lch(from red l c calc(h + 10))"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			if len(s) > 4096 {
				return
			}
			if c, ok := ParseColor(s); ok {
				_ = c.String()
			}
			if l, ok := ParseLength(s); ok {
				_ = l.String()
				_ = l.Resolve(100, 16, 16, Viewport{Width: 100, Height: 100})
			}
			ParseMediaQueryList(s).Matches(&MediaEnv{Width: 100, Height: 100})
			if c, ok := ParseSupportsCondition(s); ok {
				c.Eval()
			}
		}, s)
	})
}
