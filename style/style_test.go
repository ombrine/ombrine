package style

import (
	"testing"

	"browser/css"
	"browser/html"
)

func TestPipeline(t *testing.T) {
	doc := html.ParseString(`<!doctype html><html><head><style>
		:root { --accent: rgb(10, 20, 30) }
		p { color: var(--accent); margin: 1em 2px }
		.big { font-size: 32px }
		div > p:first-child::before { content: "x" }
	</style></head><body><div><p class=big id=a>Hi</p><p style="color: red">b</p></div></body></html>`, html.ParseOptions{})
	r := NewResolver(doc)
	a := doc.GetElementByID("a")
	cs := r.Style(a)
	if cs.FontSize != 32 {
		t.Fatalf("font-size = %v", cs.FontSize)
	}
	if got := cs.GetPropertyValue("color"); got != "rgb(10, 20, 30)" {
		t.Fatalf("color = %q", got)
	}
	if got := cs.GetPropertyValue("margin-top"); got != "32px" {
		t.Fatalf("margin-top = %q", got)
	}
	if cs := r.Style(a.FirstChild); cs.FontSize != 32 {
		t.Fatalf("text node style")
	}
	if got := r.Style(a.NextSibling).GetPropertyValue("color"); got != "rgb(255, 0, 0)" {
		t.Fatalf("inline color = %q", got)
	}
	if r.PseudoStyle(a, css.PseudoBefore) == nil {
		t.Fatal("expected ::before style")
	}
	n, err := doc.QuerySelector("div > p.big")
	if err != nil || n != a {
		t.Fatalf("querySelector: %v %v", n, err)
	}
	if _, err := doc.QuerySelector("p[["); err == nil {
		t.Fatal("expected syntax error")
	}
	// mutation invalidates
	a.SetAttribute("class", "")
	if cs := r.Style(a); cs.FontSize == 32 {
		t.Fatal("style not invalidated after class change")
	}
	body := r.Style(doc.Body())
	if body.GetPropertyValue("margin-top") != "8px" {
		t.Fatalf("UA body margin = %q", body.GetPropertyValue("margin-top"))
	}
}

func TestDeepInheritance(t *testing.T) {
	doc := html.ParseString(`<!doctype html><body style="color: rgb(1, 2, 3)"></body>`, html.ParseOptions{})
	r := NewResolver(doc)
	n := doc.Body()
	for i := 0; i < 5000; i++ { // (css descendant matching is O(depth) per element)
		c := doc.CreateElement("div")
		n.AppendChild(c)
		n = c
	}
	if got := r.Style(n).GetPropertyValue("color"); got != "rgb(1, 2, 3)" {
		t.Fatalf("deep inherited color = %q", got)
	}
}

func TestPseudoBoxAndCache(t *testing.T) {
	doc := html.ParseString(`<!doctype html><style>
		.x::before { content: "b" } .x::after { color: red }
		p::first-line { color: blue }
	</style><p class=x id=a>a</p><p id=b>b</p>`, html.ParseOptions{})
	r := NewResolver(doc)
	a, b := doc.GetElementByID("a"), doc.GetElementByID("b")
	before := r.PseudoBox(a, css.PseudoBefore)
	if before == nil || before.Content.Kind != css.ContentList {
		t.Fatalf("::before of .x = %+v", before)
	}
	if r.PseudoStyle(a, css.PseudoBefore) != before || r.PseudoBox(a, css.PseudoBefore) != before {
		t.Fatal("pseudo style not cached")
	}
	// matched rule without content: content computes to none, no box;
	// PseudoStyle still computes the style
	if after := r.PseudoBox(a, css.PseudoAfter); after != nil {
		t.Fatalf("::after of .x = %+v", after)
	}
	if after := r.PseudoStyle(a, css.PseudoAfter); after == nil || after.Content.Kind != css.ContentNone || after.Color.String() != "rgb(255, 0, 0)" {
		t.Fatalf("PseudoStyle(::after of .x) = %+v", after)
	}
	if r.PseudoBox(a, css.PseudoAfter) != nil {
		t.Fatal("PseudoBox after PseudoStyle: content none, still no box")
	}
	// no rule targets b::before: no box, but PseudoStyle still computes
	// one (getComputedStyle(b, "::before").content == "none")
	if r.PseudoBox(b, css.PseudoBefore) != nil {
		t.Fatal("PseudoBox without matching rules should be nil")
	}
	if ps := r.PseudoStyle(b, css.PseudoBefore); ps == nil || ps.Content.Kind != css.ContentNone {
		t.Fatalf("PseudoStyle(b::before) = %+v", ps)
	}
	// other pseudo-elements are unaffected; distinct kinds are distinct
	fl := r.PseudoBox(b, css.PseudoFirstLine)
	if fl == nil || fl == r.PseudoStyle(b, css.PseudoBefore) {
		t.Fatal("::first-line style")
	}
	if r.PseudoStyle(a, css.PseudoUnsupported+1) != nil {
		t.Fatal("out-of-range pseudo-element")
	}
	// mutations invalidate the cache
	a.SetAttribute("class", "")
	if r.PseudoBox(a, css.PseudoBefore) != nil {
		t.Fatal("pseudo cache not invalidated")
	}
}
