package style

import (
	"fmt"
	"strings"
	"testing"

	"browser/dom"
	"browser/html"
)

// customPropsDoc builds a page like a large news homepage: a :root token
// set plus `:root,:where(:root *){...}` re-declaring 180 custom
// properties (60 with var() references) on every element, and ~n elements.
func customPropsDoc(n int) *dom.Document {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><style>:root{")
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, "--tok-size-%d:%dpx;", i, 10+i)
	}
	b.WriteString("--tok-weight-medium:500;--tok-family:Georgia,serif;--tok-lh:1.3}\n:root,:where(:root *){")
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, "--type-text-%d:var(--tok-weight-medium) var(--tok-size-%d)/var(--tok-lh) var(--tok-family);--type-text-%d-ls:initial;--type-text-%d-tt:none;", i, i, i, i)
	}
	b.WriteString("}\n.t{font:var(--type-text-12)}.s{font:var(--type-text-4);letter-spacing:var(--type-text-4-ls)}.on .t{color:red}</style><body>")
	for i := 0; b.Len() < 0 || i < n/10; i++ {
		b.WriteString(`<section class="card"><div class="m"><h3 class="t">Headline</h3><p class="s">Summary.</p><ul><li>one</li><li>two</li><li>three</li></ul><span class="b">by</span></div></section>`)
	}
	return html.ParseString(b.String(), html.ParseOptions{})
}

func BenchmarkCustomProps180x5k(b *testing.B) {
	doc := customPropsDoc(5000)
	r := NewResolver(doc)
	var els []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			els = append(els, n)
		}
		return true
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.InvalidateStyles()
		for _, n := range els {
			r.Style(n)
		}
	}
}

// BenchmarkCustomPropReinherit: a script sets a custom property on the
// root of customPropsDoc on every frame (--scroll-y). Every element
// re-declares 180 custom properties with the values it inherits (sharing
// its parent's set), none of them the changed one: the elements that do
// not read it take the new set in place (reinherit.go) instead of being
// recomputed. (--vw shares its bloom bit with declared names: the
// declared-name check must be exact.)
func BenchmarkCustomPropReinherit(b *testing.B) {
	for _, name := range []string{"--scroll-y", "--vh", "--vw"} {
		b.Run(name, func(b *testing.B) {
			doc := customPropsDoc(5000)
			r := newFullyTracked(doc)
			styleAll(doc, r)
			root := doc.DocumentElement()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				root.SetAttribute("style", fmt.Sprintf("%s: %dpx", name, i))
				styleAll(doc, r)
			}
		})
	}
}
