package css

import "testing"

func TestColorComputedSerialization(t *testing.T) {
	cases := []struct{ in, want string }{
		{"hsl(from hsl(180 0 50%) h s l)", "color(srgb 0.5 0.5 0.5)"},
		{"color-mix(in hsl, hsl(0 100% 100%), blue)", "color(srgb 1 0.5 1)"},
		{"color-mix(in hsl, hsl(0 0 50%), hsl(11 33 44))", "color(srgb 0.54755 0.406668 0.39245)"},
		{"hwb(from hwb(180 100% 100%) h w b)", "color(srgb 0.5 0.5 0.5)"},
	}
	for _, c := range cases {
		got, ok := ParseColor(c.in)
		if !ok || got.String() != c.want {
			t.Errorf("ParseColor(%q) = %q, %v; want %q", c.in, got.String(), ok, c.want)
		}
	}
}

// A currentcolor-dependent color keeps that form in its computed value:
// inherited, it re-resolves against the inheriting element's color.
func TestColorCurrentDependentInherits(t *testing.T) {
	root := E("html", "", E("body", "", E("div", "id=p", E("div", "id=c"))))
	sheet := "#p { color: red; background-color: color-mix(in srgb, color-mix(in srgb, black, currentcolor), black) }" +
		"#c { color: white; background-color: inherit; border-top-color: contrast-color(currentcolor) }"
	cs := cqStyle(t, sheet, root, "c", nil)
	if got := cs.BackgroundColor.String(); got != "color(srgb 0.25 0.25 0.25)" {
		t.Errorf("inherited mix = %q", got)
	}
	if got := cs.BorderTopColor.String(); got != "rgb(0, 0, 0)" {
		t.Errorf("contrast-color(currentcolor) = %q", got)
	}
}

// light-dark() with <image> arguments (CSS Color 5 §8) and the used color
// scheme of color-scheme: dark (without a user preference).
func TestLightDarkImage(t *testing.T) {
	root := E("html", "", E("body", "", E("div", "id=l"), E("div", "id=d")))
	sheet := "div { background-image: light-dark(none, linear-gradient(red, blue)) } #d { color-scheme: dark; color: CanvasText }"
	if got := cqStyle(t, sheet, root, "l", nil).GetPropertyValue("background-image"); got != "image(rgba(0, 0, 0, 0))" {
		t.Errorf("light = %q", got)
	}
	d := cqStyle(t, sheet, root, "d", nil)
	if got := d.GetPropertyValue("background-image"); got != "linear-gradient(rgb(255, 0, 0), rgb(0, 0, 255))" {
		t.Errorf("dark = %q", got)
	}
	if got := d.Color.String(); got == "rgb(0, 0, 0)" {
		t.Errorf("CanvasText in a dark-only scheme = %q", got)
	}
}
