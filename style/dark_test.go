package style

import (
	"math"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
)

func darkResolver(src string) (*dom.Document, *Resolver) {
	doc := html.ParseString(src, html.ParseOptions{})
	r := NewResolver(doc)
	r.ForcedDark = true
	return doc, r
}

// hue returns the HSL hue in degrees (-1 for greys).
func hue(c css.Color) float64 {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	d := mx - mn
	if d < 1e-9 {
		return -1
	}
	var h float64
	switch mx {
	case r:
		h = math.Mod((g-b)/d, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	return h
}

func hueClose(t *testing.T, what string, a, b css.Color) {
	t.Helper()
	ha, hb := hue(a), hue(b)
	if ha < 0 || hb < 0 {
		if ha != hb {
			t.Errorf("%s: grey-ness changed: %v -> %v", what, a, b)
		}
		return
	}
	d := math.Abs(ha - hb)
	if d > 180 {
		d = 360 - d
	}
	if d > 4 { // 8-bit rounding of strongly scaled colours
		t.Errorf("%s: hue %v (%v) -> %v (%v)", what, ha, a, hb, b)
	}
}

func TestForcedDarkLightPage(t *testing.T) {
	doc, r := darkResolver(`<!doctype html><html><head><style>
		body { background: #fff; color: #222 }
		p { color: rgb(20, 60, 160); background-color: rgba(255, 240, 200, 0.5); border: 2px solid rgb(200, 210, 250);
		    box-shadow: 0 0 4px rgb(240, 240, 240); outline: 1px solid #ccc }
		.g { background-image: linear-gradient(white, rgb(255, 200, 200)), url(x.png) }
		svg rect { fill: rgb(10, 100, 10); stroke: black }
	</style></head><body><p id=p>x</p><div class=g id=g></div><svg><rect id=rc /></svg><img id=i src=x.png></body></html>`)
	body := r.Style(doc.Body())
	if y := brightness(body.BackgroundColor); y > 60 {
		t.Errorf("body background not dark: %v", body.BackgroundColor)
	}
	if y := brightness(body.Color); y < 180 {
		t.Errorf("body text not light: %v", body.Color)
	}
	p := r.Style(doc.GetElementByID("p"))
	hueClose(t, "text", css.Color{R: 20, G: 60, B: 160, A: 255}, p.Color)
	if brightness(p.Color) < 190 {
		t.Errorf("p text too dark: %v", p.Color)
	}
	if p.BackgroundColor.A != 128 && p.BackgroundColor.A != 127 {
		t.Errorf("alpha not preserved: %v", p.BackgroundColor)
	}
	hueClose(t, "background", css.Color{R: 255, G: 240, B: 200, A: 255}, p.BackgroundColor)
	if brightness(p.BackgroundColor) > 80 {
		t.Errorf("p background not dark: %v", p.BackgroundColor)
	}
	hueClose(t, "border", css.Color{R: 200, G: 210, B: 250, A: 255}, p.BorderTopColor)
	if y := brightness(p.BorderTopColor); y > 100 {
		t.Errorf("border not darkened: %v", p.BorderTopColor)
	}
	if brightness(p.OutlineColor) > 100 || brightness(p.BoxShadow[0].Color) > 100 {
		t.Errorf("outline/shadow not darkened: %v %v", p.OutlineColor, p.BoxShadow)
	}
	g := r.Style(doc.GetElementByID("g"))
	lg, ok := g.BackgroundImage[0].(*css.LinearGradient)
	if !ok || brightness(lg.Stops[0].Color) > 80 || brightness(lg.Stops[1].Color) > 80 {
		t.Errorf("gradient stops not darkened: %v", g.BackgroundImage[0])
	}
	if u, ok := g.BackgroundImage[1].(*css.URLImage); !ok || u.URL == "" {
		t.Errorf("url image changed: %v", g.BackgroundImage[1])
	}
	rc := r.Style(doc.GetElementByID("rc"))
	if brightness(rc.Fill.Color) < 180 || brightness(rc.Stroke.Color) < 180 {
		t.Errorf("svg paint not lightened: %v %v", rc.Fill, rc.Stroke)
	}
	hueClose(t, "fill", css.Color{R: 10, G: 100, B: 10, A: 255}, rc.Fill.Color)

	// the cached styles of the light page are not shared with the dark ones
	r2 := NewResolver(doc)
	if got := r2.Style(doc.Body()).BackgroundColor; got != (css.Color{R: 255, G: 255, B: 255, A: 255}) {
		t.Errorf("plain resolver affected: %v", got)
	}
	// idempotent: remapping an already remapped colour does nothing
	for _, role := range []int{0, 1, 2} {
		c := DarkColor(css.Color{R: 240, G: 230, B: 90, A: 255}, role)
		if DarkColor(c, role) != c {
			t.Errorf("role %d not idempotent: %v -> %v", role, c, DarkColor(c, role))
		}
	}
}

func TestForcedDarkCanvas(t *testing.T) {
	doc, r := darkResolver(`<!doctype html><p>plain`)
	root := r.Style(doc.DocumentElement())
	if root.BackgroundColor.A != 255 || brightness(root.BackgroundColor) > 40 {
		t.Errorf("unstyled page should get a dark canvas: %v", root.BackgroundColor)
	}
	_ = r.Style(doc.Body())
	if r.Style(doc.DocumentElement()).BackgroundColor.A != 255 {
		t.Errorf("canvas background dropped without a body background")
	}
	doc, r = darkResolver(`<!doctype html><body style="background: #eee">x`)
	_ = r.Style(doc.Body())
	if r.Style(doc.DocumentElement()).BackgroundColor.A != 0 {
		t.Errorf("body background should propagate to the canvas")
	}
}

func TestForcedDarkSkipsDarkPages(t *testing.T) {
	for name, src := range map[string]string{
		"color-scheme": `<!doctype html><style>:root{color-scheme: light dark} body{background:#fff;color:#000}</style><body>x`,
		"meta":         `<!doctype html><meta name=color-scheme content="dark light"><style>body{background:#fff;color:#000}</style><body>x`,
	} {
		doc, r := darkResolver(src)
		body := r.Style(doc.Body())
		if body.BackgroundColor != (css.Color{R: 255, G: 255, B: 255, A: 255}) || body.Color != (css.Color{A: 255}) {
			t.Errorf("%s: dark-aware page was remapped: bg %v color %v", name, body.BackgroundColor, body.Color)
		}
	}
}

// A (prefers-color-scheme: dark) rule for one widget does not exempt a
// light page (dogfood: forced dark did nothing on big shopping sites).
func TestForcedDarkNotSkippedByDarkMediaRule(t *testing.T) {
	doc, r := darkResolver(`<!doctype html><style>body{background:#fff;color:#111} @media (prefers-color-scheme: dark){.icon{fill:#eee}}</style><body>x<svg class=icon></svg>`)
	body := r.Style(doc.Body())
	if brightness(body.BackgroundColor) > 60 || brightness(body.Color) < 180 {
		t.Errorf("light page with a dark media rule not darkened: bg %v color %v", body.BackgroundColor, body.Color)
	}
}

func TestForcedDarkAfterOverride(t *testing.T) {
	doc, r := darkResolver(`<!doctype html><body><p id=p style="color:#fff">x`)
	p := doc.GetElementByID("p")
	r.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
		if n == p {
			c := cs.Clone()
			c.Color = css.Color{R: 0, G: 0, B: 80, A: 255} // animated value
			return c
		}
		return cs
	}
	r.InvalidateStyles()
	cs := r.Style(p)
	if brightness(cs.Color) < 190 {
		t.Errorf("override value not remapped (dark must run after Override): %v", cs.Color)
	}
	hueClose(t, "animated", css.Color{R: 0, G: 0, B: 80, A: 255}, cs.Color)
}

func TestPostCompute(t *testing.T) {
	doc, r := darkResolver(`<!doctype html><body><svg><rect id=rc fill="rgb(0,0,60)"/></svg>`)
	_ = r.Style(doc.Body())
	rc := doc.GetElementByID("rc")
	cs := css.InitialStyle()
	cs.Fill = css.Paint{Kind: css.PaintColor, Color: css.Color{B: 60, A: 255}}
	got := r.PostCompute(rc, cs)
	if brightness(got.Fill.Color) < 190 || cs.Fill.Color.B != 60 || cs.Fill.Color.R != 0 {
		t.Errorf("PostCompute: %v (input %v)", got.Fill, cs.Fill)
	}
}
