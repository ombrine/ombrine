package svg

import (
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/resource"
	"browser/xml"
)

// extProvider serves external SVG resource documents by URL and records
// the requests.
type extProvider struct {
	resource.Null
	docs map[string]*dom.Document
	reqs []string
}

func (p *extProvider) SVGResource(u string) (*dom.Document, bool) {
	p.reqs = append(p.reqs, u)
	d, ok := p.docs[u]
	return d, ok
}

func parseAt(t testing.TB, src, u string) *dom.Document {
	t.Helper()
	doc, err := xml.ParseString(src, xml.Options{URL: u, ContentType: "image/svg+xml"})
	if err != nil {
		t.Fatalf("parse %s: %v", u, err)
	}
	return doc
}

const extSprite = `<svg xmlns="http://www.w3.org/2000/svg">
<defs><linearGradient id="g"><stop offset="0" stop-color="#0000ff"/><stop offset="1" stop-color="#0000ff"/></linearGradient></defs>
<symbol id="sq" viewBox="0 0 10 10"><rect width="10" height="10" fill="#008000"/></symbol>
<symbol id="grad" viewBox="0 0 10 10"><rect width="10" height="10" fill="url(#g)"/></symbol>
<symbol id="cur" viewBox="0 0 10 10"><rect width="10" height="10" fill="currentColor"/></symbol>
<symbol id="loop" viewBox="0 0 10 10"><use href="#loop"/><use href="#loop2"/><rect width="10" height="10" fill="#008000"/></symbol>
<g id="loop2"><use href="#loop"/></g>
<symbol id="chain" viewBox="0 0 10 10"><use href="other.svg#sq"/><use href="http://a.test/page.svg#host"/></symbol>
</svg>`

func TestUseExternalSprite(t *testing.T) {
	host := parseAt(t, `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="100" height="20" color="#ff0000">
<rect id="host" width="10" height="10" fill="#ff00ff"/>
<use href="icons/sprite.svg#sq" x="0" width="20" height="20"/>
<use xlink:href="/icons/sprite.svg#grad" x="20" width="20" height="20"/>
<use href="icons/sprite.svg#cur" x="40" width="20" height="20"/>
<use href="icons/sprite.svg#loop" x="60" width="20" height="20"/>
<use href="icons/sprite.svg#chain" x="80" width="20" height="20"/>
</svg>`, "http://a.test/page.svg")
	p := &extProvider{docs: map[string]*dom.Document{"http://a.test/icons/sprite.svg": parseAt(t, extSprite, "http://a.test/icons/sprite.svg")}}
	start := time.Now()
	img := RenderDocument(host, 100, 20, p)
	if d := time.Since(start); d > raceSlowdown*5*time.Second {
		t.Fatalf("render took %v", d)
	}
	wantPx(t, img, 10, 15, green, 0)                       // symbol from the sprite
	wantPx(t, img, 30, 15, color.NRGBA{0, 0, 255, 255}, 0) // url(#g) resolves in the sprite
	wantPx(t, img, 50, 15, red, 0)                         // currentColor inherits from the <use>
	wantPx(t, img, 70, 15, green, 0)                       // self references inside the sprite stop
	wantPx(t, img, 90, 15, none, 0)                        // no further external or host references
	for _, u := range p.reqs {
		if u != "http://a.test/icons/sprite.svg" {
			t.Errorf("unexpected external request %q", u)
		}
	}
	// getBBox of an external <use> sees the instance
	var use *dom.Node
	host.Root().Walk(func(n *dom.Node) bool {
		if use == nil && n.LocalName == "use" {
			use = n
		}
		return true
	})
	if b := BBoxWith(use, nil, p, geom.RectXYWH(0, 0, 100, 20)); b.W() != 20 || b.H() != 20 {
		t.Errorf("bbox of external use = %v, want 20x20", b)
	}
	// without the provider interface (SVG as image, tests): nothing
	img = RenderDocument(host, 100, 20, nil)
	wantPx(t, img, 10, 15, none, 0)
	// still loading
	p2 := &extProvider{}
	img = RenderDocument(host, 100, 20, p2)
	wantPx(t, img, 10, 15, none, 0)
	if len(p2.reqs) == 0 {
		t.Error("no request for the external document")
	}
}

// Mutual references between external content and many instances stay
// within the use budgets.
func TestUseExternalBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg"><rect id="l0" width="1" height="1"/>`)
	for i := 1; i <= 30; i++ {
		b.WriteString(`<g id="l` + itoa(i) + `"><use href="#l` + itoa(i-1) + `"/><use href="#l` + itoa(i-1) + `" x="1"/></g>`)
	}
	b.WriteString(`</svg>`)
	p := &extProvider{docs: map[string]*dom.Document{"http://a.test/s.svg": parseAt(t, b.String(), "http://a.test/s.svg")}}
	host := parseAt(t, `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><use href="s.svg#l30"/><use href="s.svg#l30"/></svg>`, "http://a.test/p.svg")
	start := time.Now()
	RenderDocument(host, 100, 100, p)
	if d := time.Since(start); d > raceSlowdown*5*time.Second {
		t.Fatalf("external use bomb took %v", d)
	}
}
