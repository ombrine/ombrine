package canvas

import (
	"testing"

	"browser/internal/fuzzcheck"
	"browser/internal/geom"
)

// FuzzStringParsers feeds the string-valued attributes that untrusted script
// sets (font shorthand, colors, filter, Path2D path data, spacing and the
// enumerated text/compositing attributes) and then draws a little on a small
// canvas so the parsed values are exercised by the renderer.
func FuzzStringParsers(f *testing.F) {
	type seed struct{ font, color, filter, path, spacing, txt string }
	seeds := []seed{
		{"10px sans-serif", "red", "none", "M0 0 L10 10 Z", "1px", "Hi"},
		{"italic small-caps bold condensed 16px/2 cursive", "rgba(0,0,255,.5)", "blur(2px)", "M10,10 h20 v20 h-20 z", "0.5em", "abc"},
		{"bold 40px serif", "#0f08", "drop-shadow(1px 2px 3px red) grayscale(50%)", "M5 5 A 10 20 30 1 0 40 40", "-2px", "שלום abc"},
		{"1e9px monospace", "hsl(120deg 50% 50% / 0.3)", "invert(1) sepia(1) saturate(2) hue-rotate(90deg)", "M0 0 C 10 20 30 40 50 60 S 1 2 3 4 Q 5 6 7 8 T 9 9", "calc(1em + 2px)", "x"},
		{"calc(10px + 1em) \"Times New Roman\", serif", "color(srgb 1 0 0)", "contrast(200%) brightness(0.5) opacity(25%)", "m1e308 1e308 l-1e308 -1e308", "10vw", "\t\n\u200b"},
		{"caption", "lab(50% 40 59.5)", "url(#f) blur(10px)", "M0 0 a25 25 -30 0 1 50 -25 l 50 -25 a25 50 -30 0 1 50 -25z", "1e9px", "Hello, world"},
		{"x-large/normal 'a b', fantasy", "currentcolor", "drop-shadow(red 0 0)", "M 0,0 L 1-2.3.4.5e1 Z m 3 3", "normal", "fi fl"},
		{"50% serif", "oklch(70% 0.1 200)", "blur(calc(1px + 1em))", "M0 0 h64 v64 h-64z M8 8 v48 h48 v-48z", "1ch", "ئ"},
	}
	for _, s := range seeds {
		f.Add(s.font, s.color, s.filter, s.path, s.spacing, s.txt)
	}
	f.Fuzz(func(t *testing.T, font, color, filter, path, spacing, txt string) {
		const max = 4096
		if len(font) > max || len(color) > max || len(filter) > max || len(path) > max || len(spacing) > max || len(txt) > 512 {
			return
		}
		fuzzcheck.Run(t, func() { fuzzStringParsers(t, font, color, filter, path, spacing, txt) },
			font, color, filter, path, spacing, txt)
	})
}

func fuzzStringParsers(t *testing.T, font, color, filter, path, spacing, txt string) {
	c := NewContext2D(64, 64, fonts(), DefaultOptions())

	c.SetFont(font)
	_ = c.Font()
	c.SetFontStretch(font)
	c.SetFontVariantCaps(font)
	c.SetFontKerning(spacing)
	c.SetTextRendering(spacing)
	c.SetLang(spacing)
	c.SetTextAlign(spacing)
	c.SetTextBaseline(spacing)
	c.SetDirection(spacing)
	c.SetLetterSpacing(spacing)
	c.SetWordSpacing(spacing)
	_, _ = c.LetterSpacing(), c.WordSpacing()

	c.SetFillStyleString(color)
	c.SetStrokeStyleString(color)
	c.SetShadowColor(color)
	_ = c.ShadowColor()
	_, _ = c.FillStyle(), c.StrokeStyle()
	_, _ = ParseColor(color)
	c.SetGlobalCompositeOperation(color)
	_, _ = ParseFillRule(color)
	_, _ = ParseRepetition(color)
	c.SetImageSmoothingQuality(color)

	c.SetFilter(filter)
	_ = c.Filter()

	c.SetShadowOffsetX(2)
	c.SetShadowBlur(3)
	c.SetLineWidth(3)
	c.FillRect(4, 4, 20, 20)
	c.FillText(txt, 5, 40)
	c.StrokeText(txt, 5, 60, 50)
	c.MeasureText(txt)

	p := ParsePath2D(path)
	c.FillPath(p, NonZero)
	c.StrokePath(p)
	c.IsPointInPath2D(p, 10, 10, EvenOdd)
	c.IsPointInStroke2D(p, 10, 10)
	q := NewPath2D()
	q.AddPath(p, geom.Matrix{A: 0.5, D: 2, E: 3, F: -3})
	c.ClipPath(q, EvenOdd)

	if g, err := c.CreateLinearGradient(0, 0, 64, 64); err == nil {
		g.AddColorStop(0, color)
		g.AddColorStop(1, "blue")
		c.SetFillStyleGradient(g)
		c.FillRect(0, 0, 64, 64)
	}
	if pat, err := c.CreatePattern(c.Bitmap(), spacing); err == nil {
		c.SetStrokeStylePattern(pat)
		c.StrokeRect(1, 1, 30, 30)
	}

	// The serialized font must round-trip: setting it again yields the
	// same serialization.
	f1 := c.Font()
	c.SetFont(f1)
	if f2 := c.Font(); f2 != f1 {
		t.Fatalf("font serialization does not round-trip: %q -> %q", f1, f2)
	}
}
