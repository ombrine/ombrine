package reader

import (
	"strings"
	"testing"

	"browser/dom"
	htmlp "browser/html"
)

func TestReaderSrOnlyRemovedFromHeadings(t *testing.T) {
	src := `<html><head><title>Heading test article title words</title></head><body><article>` +
		`<h2><span class="sr-only">comment</span> Reviews</h2>` +
		`<h3><span class="visually-hidden">link to section</span> Overview</h3>` +
		`<p>` + para + `</p><p>` + para + `</p></article></body></html>`
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	txt := a.Text(0)
	if strings.Contains(txt, "comment Reviews") {
		t.Errorf("sr-only label kept in heading:\n%s", txt)
	}
	if strings.Contains(txt, "link to section") {
		t.Errorf("visually-hidden label kept in heading:\n%s", txt)
	}
	if !strings.Contains(txt, "Reviews") || !strings.Contains(txt, "Overview") {
		t.Errorf("heading text lost:\n%s", txt)
	}
}

func TestReaderRecipeJSONLDIngredients(t *testing.T) {
	// Recipe whose ingredient list is missing from the visible DOM (built by
	// script or in a hidden tab) gets an Ingredients list from JSON-LD.
	src := `<html><head><title>Classic Chocolate Brownies</title>
<script type="application/ld+json">{
  "@context": "https://schema.org",
  "@type": "Recipe",
  "name": "Classic Chocolate Brownies",
  "recipeIngredient": [
    "200g dark chocolate, chopped",
    "150g unsalted butter",
    "3 large free-range eggs",
    "250g golden caster sugar"
  ]
}</script></head><body><article>
<h1>Classic Chocolate Brownies</h1>
<p>Heat the oven to 180C and line a 20cm square tin with baking parchment. Melt the chocolate and butter gently in a heatproof bowl set over a pan of barely simmering water, stirring occasionally until smooth and glossy.</p>
<p>Leave the melted chocolate mixture to cool to room temperature. Whisk the eggs and sugar together in a large bowl with an electric mixer until pale, thick and doubled in volume, then fold in the chocolate gently.</p>
</article></body></html>`
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	txt := a.Text(0)
	for _, want := range []string{"Ingredients", "200g dark chocolate, chopped", "150g unsalted butter", "3 large free-range eggs", "250g golden caster sugar"} {
		if !strings.Contains(txt, want) {
			t.Errorf("recipe missing %q:\n%s", want, txt)
		}
	}

	// When the article already lists the ingredients, do not duplicate them.
	srcWith := strings.Replace(src, "</article>", `<ul><li>200g dark chocolate, chopped</li><li>150g unsalted butter</li><li>3 large free-range eggs</li><li>250g golden caster sugar</li></ul></article>`, 1)
	a2, err := Extract(parse(t, srcWith), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(a2.Text(0), "150g unsalted butter"); n != 1 {
		t.Errorf("existing ingredients duplicated (%d times):\n%s", n, a2.Text(0))
	}
}

func TestReaderOptionsFixedAndBlockified(t *testing.T) {
	src := `<html><head><title>Computed style hooks test title</title></head><body>
<main><article>
<div class="stack"><span class="blk">alpha</span><span class="blk">beta</span></div>
<p>` + para + `</p><p>` + para + `</p>
<div class="u-ov"><p>Sign up for our daily newsletter overlay notice here right now.</p></div>
</article></main></body></html>`
	doc := htmlp.ParseString(src, htmlp.ParseOptions{URL: "https://site.example/post"})
	a, err := Extract(doc, Options{
		URL: mustURL("https://site.example/post"),
		Fixed: func(n *dom.Node) bool {
			return n.HasClass("u-ov")
		},
		Blockified: func(n *dom.Node) bool {
			return n.HasClass("blk")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	txt := a.Text(0)
	if strings.Contains(txt, "daily newsletter overlay") {
		t.Errorf("computed fixed overlay kept:\n%s", txt)
	}
	if !strings.Contains(txt, "alpha beta") || strings.Contains(txt, "alphabeta") {
		t.Errorf("blockified inline spans glued together:\n%s", txt)
	}
}
