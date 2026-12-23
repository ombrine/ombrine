package css

import "testing"

// gradient serialization: color interpolation method, canonical prelude order
// and omitted defaults, for specified (CSSOM) and computed values.
func TestGradientSerialization(t *testing.T) {
	cases := []struct{ in, spec, comp string }{
		{"linear-gradient(in lab 30deg, red, blue)", "linear-gradient(30deg in lab, red, blue)", "linear-gradient(30deg in lab, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"linear-gradient(in srgb, red, 50%, blue)", "linear-gradient(red, 50%, blue)", "linear-gradient(rgb(255, 0, 0), 50%, rgb(0, 0, 255))"},
		{"linear-gradient(in xyz to right bottom, red, blue)", "linear-gradient(to right bottom in xyz-d65, red, blue)", "linear-gradient(to right bottom in xyz-d65, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"linear-gradient(in HSL Shorter Hue, red, blue)", "linear-gradient(in hsl, red, blue)", "linear-gradient(in hsl, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"linear-gradient(in oklch longer hue to top, red, blue)", "linear-gradient(to top in oklch longer hue, red, blue)", "linear-gradient(to top in oklch longer hue, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"linear-gradient(in oklab, color(srgb 1 0 0), blue)", "linear-gradient(color(srgb 1 0 0), blue)", "linear-gradient(color(srgb 1 0 0), rgb(0, 0, 255))"},
		{"linear-gradient(in srgb, color(srgb 1 0 0), blue)", "linear-gradient(in srgb, color(srgb 1 0 0), blue)", "linear-gradient(in srgb, color(srgb 1 0 0), rgb(0, 0, 255))"},
		{"linear-gradient(to top left, red 0, blue)", "linear-gradient(to left top, red 0px, blue)", "linear-gradient(to left top, rgb(255, 0, 0) 0px, rgb(0, 0, 255))"},
		{"linear-gradient(180deg, red, blue)", "linear-gradient(red, blue)", "linear-gradient(rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"radial-gradient(in srgb 50px, color(srgb 1 0 0), blue)", "radial-gradient(50px in srgb, color(srgb 1 0 0), blue)", "radial-gradient(50px in srgb, color(srgb 1 0 0), rgb(0, 0, 255))"},
		{"radial-gradient(in hsl longer hue ellipse 50% 40px, red, blue)", "radial-gradient(50% 40px in hsl longer hue, red, blue)", "radial-gradient(50% 40px in hsl longer hue, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"radial-gradient(circle farthest-corner at 50% 50%, red, blue)", "radial-gradient(circle, red, blue)", "radial-gradient(circle, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"radial-gradient(in lab circle at top left, red, blue)", "radial-gradient(circle at left top in lab, red, blue)", "radial-gradient(circle at 0% 0% in lab, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"radial-gradient(at bottom 10% right 20%, red, blue)", "radial-gradient(at right 20% bottom 10%, red, blue)", "radial-gradient(at 80% 90%, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"radial-gradient(farthest-side ellipse at 10px, red, blue)", "radial-gradient(farthest-side at 10px center, red, blue)", "radial-gradient(farthest-side at 10px 50%, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"conic-gradient(in hwb decreasing hue from 0deg at left 10px top 20px, red 0 50%, blue)", "conic-gradient(at left 10px top 20px in hwb decreasing hue, red 0deg, red 50%, blue)", "conic-gradient(at 10px 20px in hwb decreasing hue, rgb(255, 0, 0) 0deg, rgb(255, 0, 0) 50%, rgb(0, 0, 255))"},
		{"conic-gradient(from 0.5turn, red 10%, blue 1turn)", "conic-gradient(from 0.5turn, red 10%, blue 1turn)", "conic-gradient(from 180deg, rgb(255, 0, 0) 10%, rgb(0, 0, 255) 360deg)"},
		{"image-set(linear-gradient(in srgb, red, blue) 1x)", "image-set(linear-gradient(red, blue) 1x)", ""},
		// css-images-4: the interpolation method may also follow the direction.
		{"linear-gradient(to top in oklab, red, blue)", "linear-gradient(to top in oklab, red, blue)", "linear-gradient(to top in oklab, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"repeating-linear-gradient(to left in oklch, red 0 10px, blue 20px)", "repeating-linear-gradient(to left in oklch, red 0px, red 10px, blue 20px)", ""},
		{"linear-gradient(to top right in hsl longer hue, red, blue)", "linear-gradient(to right top in hsl longer hue, red, blue)", ""},
		{"repeating-radial-gradient(circle in lab, red, blue 10px)", "repeating-radial-gradient(circle in lab, red, blue 10px)", ""},
		{"repeating-conic-gradient(from 10deg in lab, red, blue 10%)", "repeating-conic-gradient(from 10deg in lab, red, blue 10%)", ""},
	}
	for _, c := range cases {
		b := ParseDeclarationBlock("background-image: " + c.in)
		if got := b.GetPropertyValue("background-image"); got != c.spec {
			t.Errorf("%s: specified %q, want %q", c.in, got, c.spec)
		}
		if c.comp == "" {
			continue
		}
		root := E("div", "id=d")
		cs := styleOf(t, "#d { background-image: "+c.in+" }", root, "d")
		if got := cs.GetPropertyValue("background-image"); got != c.comp {
			t.Errorf("%s: computed %q, want %q", c.in, got, c.comp)
		}
	}
	for _, in := range []string{
		"radial-gradient(circle in lab at center, red, blue)", "radial-gradient(at left circle, red, blue)",
		"conic-gradient(at left from 10deg, red, blue)", "conic-gradient(from 10deg in lab at left, red, blue)",
		"linear-gradient(in lab 30deg in lab, red, blue)", "linear-gradient(in xyz shorter hue, red, blue)",
		"linear-gradient(in hsl hue, red, blue)", "radial-gradient(cover, red, blue)", "linear-gradient(in --foo, red, blue)",
		"radial-gradient(at center left 1px, red, blue)", "radial-gradient(at 10px 20% circle closest-side, red, blue)",
		"radial-gradient(10px circle 20px, red, blue)", "linear-gradient(to in lab, red, blue)",
		"linear-gradient(to top in lab left, red, blue)", "linear-gradient(to top in lab in lab, red, blue)",
	} {
		if got := ParseDeclarationBlock("background-image: " + in).GetPropertyValue("background-image"); got != "" {
			t.Errorf("%s: accepted as %q", in, got)
		}
	}
}

// Computed linear gradients keep a "to <side>" direction (as in Blink);
// "to bottom" is the default and is omitted.
func TestLinearGradientSideSerialization(t *testing.T) {
	for _, c := range [][2]string{
		{"linear-gradient(to right in oklab, red, blue)", "linear-gradient(to right in oklab, rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"repeating-linear-gradient(to left, red, blue 10px)", "repeating-linear-gradient(to left, rgb(255, 0, 0), rgb(0, 0, 255) 10px)"},
		{"linear-gradient(to bottom, red, blue)", "linear-gradient(rgb(255, 0, 0), rgb(0, 0, 255))"},
		{"linear-gradient(90deg, red, blue)", "linear-gradient(90deg, rgb(255, 0, 0), rgb(0, 0, 255))"},
	} {
		root := E("div", "id=d")
		cs := styleOf(t, "#d { background-image: "+c[0]+" }", root, "d")
		if got := cs.GetPropertyValue("background-image"); got != c[1] {
			t.Errorf("%s: computed %q, want %q", c[0], got, c[1])
		}
	}
}
