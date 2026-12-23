package css

import (
	"math"
	"strings"
	"testing"
)

func TestParseColorExact(t *testing.T) {
	tests := []struct {
		in         string
		r, g, b, a uint8
	}{
		{"red", 255, 0, 0, 255},
		{"RebeccaPurple", 102, 51, 153, 255},
		{"transparent", 0, 0, 0, 0},
		{"#abc", 0xaa, 0xbb, 0xcc, 255},
		{"#abcd", 0xaa, 0xbb, 0xcc, 0xdd},
		{"#a1b2c3", 0xa1, 0xb2, 0xc3, 255},
		{"#a1b2c380", 0xa1, 0xb2, 0xc3, 0x80},
		{"rgb(1, 2, 3)", 1, 2, 3, 255},
		{"rgba(1, 2, 3, 0.5)", 1, 2, 3, 128},
		{"rgb(1 2 3 / 50%)", 1, 2, 3, 128},
		{"rgb(100%, 0%, 50%)", 255, 0, 128, 255},
		{"rgb(300, -5, 1.4)", 255, 0, 1, 255},
		{"rgb(none 10 20)", 0, 10, 20, 255},
		{"rgba(0 0 0)", 0, 0, 0, 255},
		{"hsl(120, 100%, 50%)", 0, 255, 0, 255},
		{"hsl(240deg 100% 50%)", 0, 0, 255, 255},
		{"hsl(0.5turn 100% 25%)", 0, 128, 128, 255},
		{"hsla(0, 0%, 50%, .25)", 128, 128, 128, 64},
		{"hsl(30 100 50)", 255, 128, 0, 255},
		{"hwb(0 0% 0%)", 255, 0, 0, 255},
		{"hwb(120 20% 20%)", 51, 204, 51, 255},
		{"hwb(0 60% 60%)", 128, 128, 128, 255},
		{"lab(50% 0 0)", 119, 119, 119, 255},
		{"lab(100 0 0)", 255, 255, 255, 255},
		{"lch(50% 0 0)", 119, 119, 119, 255},
		{"oklab(1 0 0)", 255, 255, 255, 255},
		{"oklab(0 0 0)", 0, 0, 0, 255},
		{"oklch(0.5 0 0)", 99, 99, 99, 255},
		{"color(srgb 1 0.5 0)", 255, 128, 0, 255},
		{"color(srgb-linear 0.2140 0.2140 0.2140)", 127, 127, 127, 255},
		{"color(srgb-linear 0.2158 0.2158 0.2158)", 128, 128, 128, 255},
		{"color(xyz-d65 0.9505 1 1.089)", 255, 255, 255, 255},
		{"color-mix(in srgb, red 50%, blue)", 128, 0, 128, 255},
		{"color-mix(in srgb, red, blue 25%)", 191, 0, 64, 255},
		{"color-mix(in srgb, red 25%, transparent)", 255, 0, 0, 64},
		{"rgb(from red r g b / 50%)", 255, 0, 0, 128},
		{"rgb(from #102030 b g r)", 0x30, 0x20, 0x10, 255},
		{"hsl(from red calc(h + 120) s l)", 0, 255, 0, 255},
	}
	for _, tt := range tests {
		c, ok := ParseColor(tt.in)
		if !ok {
			t.Errorf("ParseColor(%q) failed", tt.in)
			continue
		}
		if c.R != tt.r || c.G != tt.g || c.B != tt.b || c.A != tt.a {
			t.Errorf("ParseColor(%q) = %d,%d,%d,%d want %d,%d,%d,%d", tt.in, c.R, c.G, c.B, c.A, tt.r, tt.g, tt.b, tt.a)
		}
	}
}

func TestParseColorApprox(t *testing.T) {
	tests := []struct {
		in      string
		r, g, b uint8
	}{
		{"oklch(62.8% 0.2577 29.23)", 255, 0, 0},
		{"oklab(0.628 0.2249 0.1258)", 255, 0, 0},
		{"lab(54.29 80.81 69.89)", 255, 0, 0},
		{"lch(87.73 119.78 136.02)", 0, 255, 0},
		{"color(rec2020 0.8235 0.3285 0.1810)", 255, 0, 0}, // BT.1886 gamma 2.4
		{"color(display-p3 0.9175 0.2003 0.1386)", 255, 0, 0},
		{"color(a98-rgb 0.8584 0 0)", 255, 0, 0},
		{"color(prophoto-rgb 0.7023 0.2757 0.1036)", 255, 0, 0},
		{"color-mix(in oklab, white, black)", 99, 99, 99},
		{"color-mix(in hsl, red, blue)", 255, 0, 255},
		{"color-mix(in hsl longer hue, red, blue)", 0, 255, 0},
	}
	near := func(a, b uint8) bool { return math.Abs(float64(a)-float64(b)) <= 2 }
	for _, tt := range tests {
		c, ok := ParseColor(tt.in)
		if !ok {
			t.Errorf("ParseColor(%q) failed", tt.in)
			continue
		}
		if !near(c.R, tt.r) || !near(c.G, tt.g) || !near(c.B, tt.b) {
			t.Errorf("ParseColor(%q) = %d,%d,%d want ~%d,%d,%d", tt.in, c.R, c.G, c.B, tt.r, tt.g, tt.b)
		}
	}
}

func TestParseColorInvalid(t *testing.T) {
	for _, s := range []string{
		"", "redd", "#12", "#12345", "#ggg", "rgb(1, 2)", "rgb(1 2 3 4)", "rgb(1, 2 3)",
		"rgb(10%, 20, 30)", "rgba(1,2,3,)", "hsl(1, 2, 3)x", "rgb(1 2 3 / )", "rgb(1, 2, 3, 4, 5)",
		"color(foo 1 2 3)", "color-mix(in srgb)", "color-mix(in srgb, red 101%)",
		"color-mix(in srgb red, blue)", "color-mix(in foo, red, blue)", "color-mix(in srgb longer hue, red, blue)",
		"rgb(from red r g b alpha)", "color(from red foo r g b)", "lab(from red l a)", "color-mix()",
		"hwb(0, 0%, 0%)", "lab(1, 2, 3)",
	} {
		if c, ok := ParseColor(s); ok {
			t.Errorf("ParseColor(%q) should fail, got %v", s, c)
		}
	}
}

func TestColorSerialization(t *testing.T) {
	c, _ := ParseColor("rgba(255, 0, 0, 0.5)")
	if c.String() != "rgba(255, 0, 0, 0.5)" {
		t.Errorf("String = %s", c.String())
	}
	c, _ = ParseColor("#00ff00")
	if c.String() != "rgb(0, 255, 0)" {
		t.Errorf("String = %s", c.String())
	}
	c, _ = ParseColor("rgba(0,0,0,0.2)")
	if c.String() != "rgba(0, 0, 0, 0.2)" {
		t.Errorf("alpha 0.2 serialization: %s", c.String())
	}
}

// Expected values are headless Chromium's getComputedStyle results.
func TestColorSpaceSerialization(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"color-mix(in srgb, red, blue)", "color(srgb 0.5 0 0.5)"},
		{"color-mix(in srgb, red 33.3%, blue)", "color(srgb 0.333 0 0.667)"},
		{"color-mix(in srgb, rgb(230,230,230) 50%, transparent)", "color(srgb 0.901961 0.901961 0.901961 / 0.5)"},
		{"color-mix(in srgb, red 20%, blue 20%)", "color(srgb 0.5 0 0.5 / 0.4)"},
		{"color-mix(in srgb, red calc(25% + 5%), blue)", "color(srgb 0.3 0 0.7)"},
		{"color-mix(in hsl, red, blue)", "color(srgb 1 0 1)"},
		{"color-mix(in hsl, red, transparent)", "color(srgb 1 0 0 / 0.5)"},
		{"color-mix(in lab, lab(none 20 30), lab(50 none 10))", "lab(50 20 20)"},
		{"color-mix(in oklch, oklch(0.5 0.1 none), oklch(0.7 0.2 100))", "oklch(0.6 0.15 100)"},
		{"color-mix(in srgb, color(srgb none 0.5 0), blue)", "color(srgb 0 0.25 0.5)"},
		{"color-mix(in xyz, color(xyz 0.2 0.4 0.6), color(xyz 0.4 0.2 0))", "color(xyz-d65 0.3 0.3 0.3)"},
		{"color-mix(in srgb, transparent, transparent)", "color(srgb 0 0 0 / 0)"},
		{"rgb(from red calc(r * 2) g b)", "color(srgb 2 0 0)"},
		{"rgb(from red none g b)", "color(srgb none 0 0)"},
		{"hsl(from red h calc(s * 2) l)", "color(srgb 1.5 -0.5 -0.5)"},
		{"lab(from lab(50 none 30) l a b)", "lab(50 none 30)"},
		{"lch(from lch(50 30 none) l c h)", "lch(50 30 none)"},
		{"lab(from red l a b)", "lab(54.2905 80.8049 69.891)"},
		{"lab(50% 40% -30%)", "lab(50 50 -37.5)"},
		{"lab(150 0 0)", "lab(100 0 0)"},
		{"lch(50 -10 30)", "lch(50 0 30)"},
		{"oklch(1.5 0.5 30)", "oklch(1 0.5 30)"},
		{"oklch(0.7 0.15 -30)", "oklch(0.7 0.15 330)"},
		{"oklch(0.7 0.15 360)", "oklch(0.7 0.15 0)"},
		{"oklch(0.7 0.15 0.5turn)", "oklch(0.7 0.15 180)"},
		{"oklch(none none none)", "oklch(none none none)"},
		{"oklab(50% 25% -25%)", "oklab(0.5 0.1 -0.1)"},
		{"oklab(0.5 0.1234567 -0.0000123)", "oklab(0.5 0.123457 -0.0000123)"},
		{"lab(50 1234567 0)", "lab(50 1.23457e+6 0)"},
		{"lab(0.0000001 0 0)", "lab(1.00000e-7 0 0)"},
		{"lab(50 40 30 / none)", "lab(50 40 30 / none)"},
		{"lab(50 40 30 / 0.123)", "lab(50 40 30 / 0.123)"},
		{"color(srgb 1.5 -0.5 0)", "color(srgb 1.5 -0.5 0)"},
		{"color(srgb 1 0 0 / 0.12345678)", "color(srgb 1 0 0 / 0.123457)"},
		{"color(display-p3 50% 25% 0%)", "color(display-p3 0.5 0.25 0)"},
		{"color(display-p3 none 0.5 0)", "color(display-p3 none 0.5 0)"},
		{"color(xyz 0.2 0.4 0.6)", "color(xyz-d65 0.2 0.4 0.6)"},
		{"color(srgb calc(1/3) 0 0)", "color(srgb 0.333333 0 0)"},
		{"light-dark(lab(50 40 30), red)", "lab(50 40 30)"},
		{"hsl(120 100% 25%)", "rgb(0, 128, 0)"},
		{"hwb(120 20% 30% / 0.4)", "rgba(51, 179, 51, 0.4)"},
		{"rgb(none 128 255)", "color(srgb none 0.501961 1)"},
		{"rgb(255 0 0 / none)", "color(srgb 1 0 0 / none)"},
	} {
		c, ok := ParseColor(tt.in)
		if !ok {
			t.Errorf("ParseColor(%q) failed", tt.in)
			continue
		}
		if got := c.String(); got != tt.want {
			t.Errorf("ParseColor(%q).String() = %q, want %q", tt.in, got, tt.want)
		}
	}
	// the sRGB channels stay usable for painting
	c, _ := ParseColor("color(display-p3 1 0.5 0 / 0.5)")
	if c.R != 255 || c.A != 128 || c.IsLegacy() || !c.Legacy().IsLegacy() {
		t.Errorf("display-p3 channels: %+v", c)
	}
}

func TestColorNoPanic(t *testing.T) {
	for _, s := range []string{
		"color(srgb calc(infinity) calc(-infinity) calc(NaN))", "lab(calc(infinity) calc(infinity) 0)",
		"oklch(0.5 calc(infinity) calc(infinity * 1deg))", "color-mix(in lch, lab(calc(infinity) 0 0), red)",
		"rgb(from rgb(from rgb(from red r g b) r g b) calc(r * 1e300) g b)", "hsl(from color(xyz 1e300 0 0) h s l)",
		"color-mix(in oklch longer hue, oklch(0.5 0.1 calc(infinity * 1deg)), oklch(none none none / none))",
	} {
		c, _ := ParseColor(s)
		_ = c.String()
	}
	deep := strings.Repeat("rgb(from ", 40) + "red" + strings.Repeat(" r g b)", 40)
	ParseColor(deep)
	deep = strings.Repeat("color-mix(in srgb, red, ", 40) + "blue" + strings.Repeat(")", 40)
	ParseColor(deep)
}

func TestCurrentColorAndSystem(t *testing.T) {
	c, ok := ParseColor("currentColor")
	if !ok || !c.Current {
		t.Errorf("currentcolor: %v %v", c, ok)
	}
	if _, ok := ParseColor("Canvas"); !ok {
		t.Errorf("system color Canvas")
	}
}

func lenOf(t *testing.T, s string) Length {
	t.Helper()
	l, ok := ParseLength(s)
	if !ok {
		t.Fatalf("ParseLength(%q) failed", s)
	}
	return l
}

func TestLengthsAndUnits(t *testing.T) {
	vp := Viewport{Width: 1000, Height: 500}
	tests := []struct {
		in   string
		want float64
	}{
		{"10px", 10},
		{"0", 0},
		{"50%", 100},
		{"2em", 32},
		{"1rem", 20},
		{"1in", 96},
		{"2.54cm", 96},
		{"25.4mm", 96},
		{"4q", 3.7795275590551185},
		{"72pt", 96},
		{"6pc", 96},
		{"10vw", 100},
		{"10vh", 50},
		{"10svh", 50},
		{"10lvh", 50},
		{"10dvh", 50},
		{"10vmin", 50},
		{"10vmax", 100},
		{"1ex", 8},
		{"1ch", 8},
		{"1lh", 19.2},
		{"calc(10px + 50%)", 110},
		{"calc(100% - 2em)", 168},
		{"calc(2 * (10px + 5px))", 30},
		{"calc(100px / 4)", 25},
		{"calc(1in - 6px)", 90},
		{"min(10px, 5%)", 10},
		{"max(10px, 50%)", 100},
		{"clamp(20px, 50%, 80px)", 80},
		{"clamp(20px, 1%, 80px)", 20},
		{"calc(min(10px, 20px) * 2)", 20},
		{"round(17px, 5px)", 15},
		{"round(up, 17px, 5px)", 20},
		{"round(down, -17px, 5px)", -20},
		{"round(to-zero, -17px, 5px)", -15},
		{"mod(18px, 5px)", 3},
		{"rem(-18px, 5px)", -3},
		{"mod(-18px, 5px)", 2},
		{"abs(-10px)", 10},
		{"calc(10px * sign(-3))", -10},
		{"calc(sin(90deg) * 10px)", 10},
		{"calc(cos(0) * 10px)", 10},
		{"calc(tan(45deg) * 10px)", 10},
		{"calc(pow(2, 3) * 1px)", 8},
		{"calc(sqrt(16) * 1px)", 4},
		{"hypot(3px, 4px)", 5},
		{"calc(log(e) * 1px)", 1},
		{"calc(exp(0) * 1px)", 1},
		{"calc(pi * 1px)", math.Pi},
		{"calc(1px * infinity)", 1e15},
		{"calc(10px / 0)", 1e15},
		{"calc((1px + 1px) * 3 / 2)", 3},
		{"calc(1em + 1rem + 1vw)", 16 + 20 + 10},
		{"-webkit-calc(1px + 1px)", 2},
	}
	for _, tt := range tests {
		l, ok := ParseLength(tt.in)
		if !ok {
			t.Errorf("ParseLength(%q) failed", tt.in)
			continue
		}
		got := l.Resolve(200, 16, 20, vp)
		if math.Abs(got-tt.want) > 1e-6 {
			t.Errorf("%q resolve = %v want %v (%s)", tt.in, got, tt.want, l)
		}
	}
}

func TestLengthInvalid(t *testing.T) {
	for _, s := range []string{
		"10", "px", "calc(10px + 5)", "calc(10px+5px)", "calc(10px * 2px)", "calc(10px / 2px)",
		"calc()", "calc(1px +)", "min()", "clamp(1px, 2px)", "10deg", "calc(1px + 1deg)",
		"round(1px)x", "calc(10px", "mod(1px, 1)",
	} {
		if l, ok := ParseLength(s); ok && !(s == "calc(10px" && l.IsZero()) {
			if s == "calc(10px" {
				continue // unclosed functions are auto-closed per CSS Syntax
			}
			t.Errorf("ParseLength(%q) should fail, got %s", s, l)
		}
	}
}

func TestCalcSerialization(t *testing.T) {
	tests := []struct{ in, want string }{
		{"calc(10px + 50%)", "calc(50% + 10px)"},
		{"calc(1in + 4px)", "100px"},
		{"calc(50% - 10px)", "calc(50% - 10px)"},
		{"calc(2 * 50%)", "100%"},
	}
	for _, tt := range tests {
		l := lenOf(t, tt.in)
		lc := lengthCtx{fontSize: 16, rootFontSize: 16}
		if l.Unit == UnitCalc {
			l = absolutizeForTest(l, &lc)
		}
		if got := l.String(); got != tt.want {
			t.Errorf("%q serializes %q want %q", tt.in, got, tt.want)
		}
	}
}

func absolutizeForTest(l Length, lc *lengthCtx) Length {
	s := l.Calc.simplify(lc)
	if s.Op == CalcValue {
		return Length{Value: s.Value, Unit: s.Unit}
	}
	return Length{Unit: UnitCalc, Calc: s}
}

func TestInterpolation(t *testing.T) {
	if got := InterpolateLength(Px(10), Px(20), 0.5); got != Px(15) {
		t.Errorf("px lerp = %v", got)
	}
	mixed := InterpolateLength(Px(10), Pct(50), 0.5)
	if got := mixed.ResolvePx(100); math.Abs(got-30) > 1e-9 {
		t.Errorf("mixed lerp = %v (%s)", got, mixed)
	}
	if got := InterpolateLength(LengthAuto, Px(10), 0.4); !got.IsAuto() {
		t.Errorf("auto discrete")
	}
	c := InterpolateColor(Color{R: 255, A: 255}, Color{B: 255, A: 255}, 0.5)
	if c.R != 128 || c.B != 128 || c.A != 255 {
		t.Errorf("color lerp = %v", c)
	}
	c = InterpolateColor(Color{R: 255, A: 255}, Transparent, 0.5)
	if c.R != 255 || c.A != 128 {
		t.Errorf("premultiplied lerp = %v", c)
	}
	from := InitialStyle()
	to := InitialStyle()
	from.Opacity, to.Opacity = 0, 1
	to.Width = Px(100)
	from.Width = Px(0)
	out := from.Clone()
	InterpolateProperty("opacity", from, to, out, 0.25)
	InterpolateProperty("width", from, to, out, 0.25)
	if out.Opacity != 0.25 || out.Width != Px(25) {
		t.Errorf("InterpolateProperty: %v %v", out.Opacity, out.Width)
	}
	from.Display, to.Display = DisplayBlock, DisplayNone
	InterpolateProperty("display", from, to, out, 0.75)
	if !out.Display.IsNone() {
		t.Errorf("discrete display")
	}
	a, _ := parseTransformForTest("translateX(0px) rotate(0deg)")
	b, _ := parseTransformForTest("translateX(100px) rotate(90deg)")
	m := InterpolateTransform(a, b, 0.5, 0, 0)
	if m[0].L[0] != Px(50) || m[1].N[0] != 45 {
		t.Errorf("transform lerp = %v", m)
	}
}

func parseTransformForTest(s string) (TransformList, bool) {
	b := ParseDeclarationBlock("transform: " + s)
	d := b.Declarations()
	if len(d) != 1 || len(d[0].compiled) != 1 {
		return nil, false
	}
	cx := &computeCtx{cs: InitialStyle(), parent: InitialStyle(), env: &MediaEnv{}}
	cx.lc = lengthCtx{fontSize: 16, rootFontSize: 16}
	v := computeTransform(cx, d[0].compiled[0].value)
	return v.(TransformList), true
}

func TestTimingFunctions(t *testing.T) {
	if v := EaseLinear.Eval(0.3); math.Abs(v-0.3) > 1e-9 {
		t.Errorf("linear = %v", v)
	}
	if v := Ease.Eval(0.5); math.Abs(v-0.8024) > 1e-3 {
		t.Errorf("ease(0.5) = %v", v)
	}
	st := TimingFunction{Kind: TimingSteps, Steps: 4}
	if v := st.Eval(0.3); v != 0.25 {
		t.Errorf("steps(4)(0.3) = %v", v)
	}
	if Ease.String() != "ease" {
		t.Errorf("ease string = %s", Ease.String())
	}
}
