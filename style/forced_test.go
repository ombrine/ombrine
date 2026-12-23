package style

import (
	"testing"

	"browser/css"
	"browser/html"
)

func TestForcedColors(t *testing.T) {
	doc := html.ParseString(`<!doctype html><html><head><style>
#d{color:#123456;background:linear-gradient(red,blue), url(x.png) rgba(255,0,0,.5);border:1px solid lime;text-shadow:1px 1px red;outline:1px solid red;caret-color:red}
#keep{forced-color-adjust:none;color:#010203;background:#040506}
#pp{forced-color-adjust:preserve-parent-color;background:#070809}
input{background:white;color:black}
::selection{background:green}
</style></head><body><div id=d><span id=s>x</span><a id=a href=/>l</a><input id=i><input id=bt type=submit disabled>
<div id=keep><span id=ks>k</span></div><div id=pp>p</div><svg><rect id=r fill="#abcdef" stroke="none"/></svg></div></body></html>`, html.ParseOptions{})
	r := NewResolver(doc)
	pal := css.DefaultForcedPalette
	pal.Canvas = css.RGB(1, 1, 1)
	pal.CanvasText = css.RGB(250, 250, 250)
	r.ForcedColors = true
	r.ForcedPalette = &pal
	st := func(id string) *css.ComputedStyle { return r.Style(doc.GetElementByID(id)) }

	d := st("d")
	if d.Color != pal.CanvasText || d.BorderTopColor != pal.CanvasText || d.OutlineColor != pal.CanvasText {
		t.Errorf("div colors %v %v %v", d.Color, d.BorderTopColor, d.OutlineColor)
	}
	if want := (css.Color{R: 1, G: 1, B: 1, A: 128}); d.BackgroundColor != want {
		t.Errorf("div background %v (alpha must be kept)", d.BackgroundColor)
	}
	if len(d.BackgroundImage) != 2 || d.BackgroundImage[0] != nil || d.BackgroundImage[1] == nil {
		t.Errorf("background images %v: gradient dropped, url kept", d.BackgroundImage)
	}
	if len(d.TextShadow) != 0 || !d.CaretColor.Auto {
		t.Errorf("text-shadow %v caret %v", d.TextShadow, d.CaretColor)
	}
	if c := st("s").Color; c != pal.CanvasText {
		t.Errorf("span color %v", c)
	}
	if c := st("a").Color; c != pal.LinkText {
		t.Errorf("link color %v", c)
	}
	if i := st("i"); i.Color != pal.FieldText || i.BackgroundColor != pal.Field || i.BorderTopColor != pal.ButtonBorder {
		t.Errorf("field %v %v %v", i.Color, i.BackgroundColor, i.BorderTopColor)
	}
	if c := st("bt").Color; c != pal.GrayText {
		t.Errorf("disabled button color %v", c)
	}
	if k := st("keep"); k.Color != css.RGB(1, 2, 3) || k.BackgroundColor != css.RGB(4, 5, 6) {
		t.Errorf("forced-color-adjust:none %v %v", k.Color, k.BackgroundColor)
	}
	if c := st("ks").Color; c != css.RGB(1, 2, 3) {
		t.Errorf("inherits none: %v", c)
	}
	if p := st("pp"); p.Color != pal.CanvasText || p.BackgroundColor != css.RGB(7, 8, 9) {
		t.Errorf("preserve-parent-color %v %v", p.Color, p.BackgroundColor)
	}
	if f := st("r").Fill; f.Color != pal.CanvasText {
		t.Errorf("svg fill %v", f.Color)
	}
	if root := r.Style(doc.DocumentElement()); root.BackgroundColor != pal.Canvas {
		t.Errorf("canvas %v", root.BackgroundColor)
	}
	if sel := r.PseudoStyle(doc.GetElementByID("s"), css.PseudoSelection); sel == nil || sel.BackgroundColor != pal.Highlight || sel.Color != pal.HighlightText {
		t.Errorf("::selection %+v", sel)
	}

	// off again: author colors are back
	r.ForcedColors = false
	r.Invalidate()
	if c := st("d").Color; c != css.RGB(0x12, 0x34, 0x56) {
		t.Errorf("color after off %v", c)
	}
}

// Forced colors takes precedence over forced dark.
func TestForcedColorsOverDark(t *testing.T) {
	doc := html.ParseString(`<!doctype html><body><p id=p style="color:#333;background:#eee">x</p>`, html.ParseOptions{})
	r := NewResolver(doc)
	r.ForcedDark = true
	r.ForcedColors = true
	p := r.Style(doc.GetElementByID("p"))
	if p.Color != css.DefaultForcedPalette.CanvasText || p.BackgroundColor != css.DefaultForcedPalette.Canvas {
		t.Errorf("colors %v %v", p.Color, p.BackgroundColor)
	}
}
