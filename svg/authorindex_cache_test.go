package svg

import (
	"image"
	"image/color"
	"strings"
	"testing"

	"browser/css"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/style"
)

// TestAuthorIndexCached checks that the author-rule index used for
// presentation attributes is built once per style-engine generation (not
// once per inline <svg> render) and is rebuilt after sheet text, CSSOM and
// media changes.
func TestAuthorIndexCached(t *testing.T) {
	filler := strings.Repeat(".z{stroke:red}", 80) // enough rules to be cached
	doc, err := html.Parse(strings.NewReader(`<!DOCTYPE html><style id=st>.a{fill:rgb(0,0,255)}</style>
		<style>@media (max-width: 500px) { .m { fill: rgb(0,255,0) } }</style><style>`+filler+`</style><body>
		<svg id=s width=20 height=10><rect class=a width=10 height=10 fill=red /><rect class=m x=10 width=10 height=10 fill=red /></svg>`), html.ParseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rs := style.NewResolver(doc)
	rs.SetMedia(css.MediaEnv{Width: 1024, Height: 768, DPR: 1})
	draw := func() *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 20, 10))
		Render(gfx.NewCanvas(img), doc.GetElementByID("s"), rs, nil, geom.RectXYWH(0, 0, 20, 10))
		return img
	}
	blue, red, lime := color.NRGBA{0, 0, 255, 255}, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 255, 0, 255}
	img := draw()
	wantPx(t, img, 5, 5, blue, 2)
	wantPx(t, img, 15, 5, red, 2)
	ix, _ := cachedAuthorIndex(rs)
	draw()
	if ix2, _ := cachedAuthorIndex(rs); ix2 != ix {
		t.Fatal("author index rebuilt without any change")
	}

	// media change
	rs.SetMedia(css.MediaEnv{Width: 400, Height: 768, DPR: 1})
	wantPx(t, draw(), 15, 5, lime, 2)

	// CSSOM-style in-place edit of a rule, then Engine.Invalidate
	sheets, _ := rs.AuthorSheetsGen()
	rule := sheets[0].Rules[0].(*css.StyleRule)
	rule.Decls = css.ParseDeclarations("stroke: black")
	rs.Engine.Invalidate()
	rs.Invalidate()
	wantPx(t, draw(), 5, 5, red, 2)

	// sheet text replaced through the DOM
	doc.GetElementByID("st").SetTextContent(".a { fill: blue }")
	wantPx(t, draw(), 5, 5, blue, 2)
	if ix2, _ := cachedAuthorIndex(rs); ix2 == ix {
		t.Fatal("author index not rebuilt after changes")
	}
}

// BenchmarkInlineSVGRenderBigSheet renders a 16px icon on a page with
// 20000 author rules (the github / dogfood case).
func BenchmarkInlineSVGRenderBigSheet(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>`)
	for i := range 20000 {
		sb.WriteString(".c")
		sb.WriteString(strings.Repeat("x", i%7))
		sb.WriteString(" > span:not(.y){color:red; fill: blue}\n")
	}
	sb.WriteString(`</style><body><svg id=s width=16 height=16 viewBox="0 0 16 16"><path d="M1 1h14v14H1z"/></svg>`)
	doc, err := html.Parse(strings.NewReader(sb.String()), html.ParseOptions{})
	if err != nil {
		b.Fatal(err)
	}
	rs := style.NewResolver(doc)
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	s := doc.GetElementByID("s")
	Render(gfx.NewCanvas(img), s, rs, nil, geom.RectXYWH(0, 0, 16, 16)) // parses the sheet
	b.ResetTimer()
	for range b.N {
		Render(gfx.NewCanvas(img), s, rs, nil, geom.RectXYWH(0, 0, 16, 16))
	}
}
