package style

import (
	"strings"
	"testing"

	"browser/css"
	"browser/html"
)

// Document A serializes an inline style block (with its base URL) into its
// own memo; document B then parses a style attribute with the same text. B
// must resolve against its own base and must not see A's values.
func TestInlineMemoCrossDocument(t *testing.T) {
	const text = `background-image: url("x.png");`
	docA := html.ParseString(`<!doctype html><body><div id=a>x</div>`, html.ParseOptions{})
	rA := NewResolver(docA)
	docA.URL = "https://attacker.example/dir/page.html" // the resolver takes Engine.BaseURL from it
	a := css.ParseDeclarationBlock(`background-image: url("x.png")`)
	a.BaseURL = "https://attacker.example/dir/"
	a.Memo = rA.InlineMemo()
	if got := a.CssText(); got != text {
		t.Fatalf("serialization %q", got)
	}

	// a plain block without a memo must not feed any parse either
	b := css.ParseDeclarationBlock(`background-image: url("x.png")`)
	b.BaseURL = "https://other.example/"
	b.CssText()

	doc := html.ParseString(`<!doctype html><body><div id=v style='`+text+`'>x</div>`, html.ParseOptions{})
	r := NewResolver(doc)
	doc.URL = "https://victim.example/"
	cs := r.Style(doc.GetElementByID("v"))
	if len(cs.BackgroundImage) != 1 {
		t.Fatalf("BackgroundImage = %#v", cs.BackgroundImage)
	}
	u, ok := cs.BackgroundImage[0].(*css.URLImage)
	if !ok {
		t.Fatalf("BackgroundImage[0] = %#v", cs.BackgroundImage[0])
	}
	if u.URL != "https://victim.example/x.png" {
		t.Errorf("victim url = %q, want it resolved against its own base", u.URL)
	}

	// A's own element with that text still restyles from A's memo, against
	// A's base
	docA.GetElementByID("a").SetAttribute("style", text)
	csA := rA.Style(docA.GetElementByID("a"))
	if len(csA.BackgroundImage) != 1 {
		t.Fatalf("A BackgroundImage = %#v", csA.BackgroundImage)
	}
	if u, ok := csA.BackgroundImage[0].(*css.URLImage); !ok || !strings.HasPrefix(u.URL, "https://attacker.example/dir/") {
		t.Errorf("A url = %#v", csA.BackgroundImage[0])
	}
}
