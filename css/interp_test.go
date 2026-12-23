package css

import (
	"math"
	"strings"
	"testing"
)

// interpStyles computes #a and #b from two declaration lists (on sibling
// divs) for interpolation tests.
func interpStyles(t *testing.T, a, b string) (*ComputedStyle, *ComputedStyle) {
	t.Helper()
	root := E("div", "id=root", E("div", "id=a"), E("div", "id=b"))
	sheet := "#a{" + a + "} #b{" + b + "}"
	return styleOf(t, sheet, root, "a"), styleOf(t, sheet, root, "b")
}

// interpAt returns the serialized computed value of prop interpolated
// between declarations a and b at progress p.
func interpAt(t *testing.T, prop, a, b string, p float64) string {
	t.Helper()
	sa, sb := interpStyles(t, prop+":"+a, prop+":"+b)
	out := sa.Clone()
	InterpolateProperty(prop, sa, sb, out, p)
	return out.GetPropertyValue(prop)
}

func TestInterpolationValues(t *testing.T) {
	for _, c := range []struct {
		prop, a, b string
		p          float64
		want       string
	}{
		// mixed units stay a calc() at the start; zero lengths vanish at the end
		{"left", "10px", "20%", 0, "calc(0% + 10px)"},
		{"left", "10px", "20%", 1, "20%"},
		{"left", "10px", "20%", 0.5, "calc(10% + 5px)"},
		// nested calc() terms distribute
		{"left", "0px", "calc(20% + 10px)", 0.5, "calc(10% + 5px)"},
		// integers round halves up, even with eased-progress noise
		{"orphans", "10", "1", -0.4999999, "15"},
		{"z-index", "1", "2", 0.5, "2"},
		// line widths snap (whole pixels at a device pixel ratio of 1)
		{"column-rule-width", "0px", "10px", 0.31, "3px"},
		{"column-rule-width", "0px", "10px", 1.4999999, "15px"},
		// gap decoration lists repeat to a common length
		{"row-rule-width", "10px", "20px, repeat(2, 30px, 30px), 30px", 0.5, "15px, 20px, 20px, 20px, 20px, 20px"},
		{"row-rule-width", "repeat(auto, 20px)", "repeat(auto, 30px, 30px)", 0.3, "repeat(auto, 23px, 23px)"},
		{"row-rule-inset-cap-start", "0px", "10px", 0.5, "5px"},
		// font-variation-settings match axes by tag
		{"font-variation-settings", `"wdth" 1, "wght" 1.1`, `"wght" 1.5, "wdth" 5`, 0.25, `"wdth" 2, "wght" 1.2`},
		// baseline is a zero shift
		{"vertical-align", "baseline", "100px", 0.5, "50px"},
		// grid tracks interpolate one by one; line names flip
		{"grid-template-columns", "1fr [a] 10px", "3fr [b] auto", 0.25, "1.5fr [a] 10px"},
	} {
		if got := interpAt(t, c.prop, c.a, c.b, c.p); got != c.want {
			t.Errorf("%s: %s -> %s at %v = %q, want %q", c.prop, c.a, c.b, c.p, got, c.want)
		}
	}
}

func TestInterpolableValues(t *testing.T) {
	for _, c := range []struct {
		prop, a, b string
		want       bool
	}{
		{"left", "10px", "auto", false},
		{"left", "10px", "20%", true},
		{"row-rule-width", "20px, repeat(auto, 20px)", "30px, 30px, repeat(auto, 30px)", false},
		{"row-rule-width", "repeat(2, 20px)", "30px", true},
		{"grid-template-rows", "10px repeat(auto-fill, minmax(25px, 1fr))", "20px repeat(auto-fill, minmax(35px, auto))", false},
		{"display", "block", "none", false},
	} {
		sa, sb := interpStyles(t, c.prop+":"+c.a, c.prop+":"+c.b)
		if got := Interpolable(c.prop, sa, sb); got != c.want {
			t.Errorf("Interpolable(%s, %s, %s) = %v", c.prop, c.a, c.b, got)
		}
	}
}

func TestDiscreteStoredProperty(t *testing.T) {
	sa, sb := interpStyles(t, "rule-overlap: row-over-column", "rule-overlap: column-over-row")
	out := sa.Clone()
	InterpolateProperty("rule-overlap", sa, sb, out, 0.6)
	if got := out.GetPropertyValue("rule-overlap"); got != "column-over-row" {
		t.Errorf("discrete stored property at 0.6 = %q", got)
	}
	if EqualComputedValue("rule-overlap", sa, sb) {
		t.Error("different stored values compare equal")
	}
}

func TestCompositeAndAccumulate(t *testing.T) {
	sa, sb := interpStyles(t, "left: 10px; opacity: 0.2; clip: rect(auto, 50px, 50px, 10px)",
		"left: 20%; opacity: 0.3; clip: rect(auto, 5px, 5px, 1px)")
	out := sa.Clone()
	CompositeProperty("left", sa, sb, out, CompositeAdd)
	if got := out.GetPropertyValue("left"); got != "calc(20% + 10px)" {
		t.Errorf("add left = %q", got)
	}
	// accumulation: value + 2 × last
	AccumulateIteration("clip", sb, sa, out, 2)
	if got := out.GetPropertyValue("clip"); got != "rect(auto, 105px, 105px, 21px)" {
		t.Errorf("accumulate clip = %q", got)
	}
	// stroke-dasharray is neither additive nor cumulative
	da, db := interpStyles(t, "stroke-dasharray: 1 2", "stroke-dasharray: 3 4")
	o2 := da.Clone()
	CompositeProperty("stroke-dasharray", da, db, o2, CompositeAdd)
	if got := o2.GetPropertyValue("stroke-dasharray"); !strings.Contains(got, "3") || strings.Contains(got, "1px") {
		t.Errorf("add stroke-dasharray = %q, want the value (replace)", got)
	}
}

func TestAccumulateMismatchedTransforms(t *testing.T) {
	// translateX(0) scale(2) + 2 × (scale(3) translateX(10px)): mismatched
	// lists accumulate on decomposed matrices (Web Animations
	// effect-value-iteration-composite-operation)
	sa, sb := interpStyles(t, "transform: translateX(0px) scale(2)", "transform: scale(3) translateX(10px)")
	out := sa.Clone()
	AccumulateIteration("transform", sa, sb, out, 2)
	m := out.Transform.Matrix4(0, 0)
	if math.Abs(m[0]-6) > 1e-6 || math.Abs(m[12]-60) > 1e-6 {
		t.Errorf("accumulated matrix = %v, want scale 6, translate 60", m)
	}
}

func TestAnimationCompositionProperty(t *testing.T) {
	s, _ := interpStyles(t, "animation-composition: add, accumulate", "")
	if got := s.GetPropertyValue("animation-composition"); got != "add, accumulate" {
		t.Errorf("animation-composition = %q", got)
	}
	if len(s.AnimationComposition) != 2 || s.AnimationComposition[1] != CompositeAccumulate {
		t.Errorf("AnimationComposition = %v", s.AnimationComposition)
	}
}

func TestCubicBezierPrecision(t *testing.T) {
	// the easing interpolation tests use: y(0.5) = (8y-1)/6·0.75 + 0.125
	for _, y := range []float64{-0.5, 0.3, 0.6, 1.5} {
		b := (8*y - 1) / 6
		if got := cubicBezier(0, b, 1, b, 0.5); math.Abs(got-y) > 1e-12 {
			t.Errorf("cubic-bezier(0, %v, 1, %v)(0.5) = %v, want %v", b, b, got, y)
		}
	}
	// against a fine bisection
	for _, c := range [][4]float64{{0.25, 0.1, 0.25, 1}, {0.42, 0, 0.58, 1}, {0.1, 2, 0.9, -1}} {
		for x := 0.01; x < 1; x += 0.07 {
			lo, hi := 0.0, 1.0
			for i := 0; i < 200; i++ {
				m := (lo + hi) / 2
				if 3*c[0]*m*(1-m)*(1-m)+3*c[2]*m*m*(1-m)+m*m*m < x {
					lo = m
				} else {
					hi = m
				}
			}
			want := 3*c[1]*lo*(1-lo)*(1-lo) + 3*c[3]*lo*lo*(1-lo) + lo*lo*lo
			if got := cubicBezier(c[0], c[1], c[2], c[3], x); math.Abs(got-want) > 1e-9 {
				t.Errorf("cubic-bezier%v(%v) = %v, want %v", c, x, got, want)
			}
		}
	}
}

func TestInterpolationHostileBounded(t *testing.T) {
	// huge repeat counts and lists stay bounded (no panic, no blow-up)
	big := "repeat(100000, 1px, 2px)"
	_ = interpAt(t, "row-rule-width", big, "3px", 0.5)
	long := strings.Repeat("1px, ", 999) + "2px"
	_ = interpAt(t, "row-rule-width", long, strings.Repeat("3px, ", 996)+"4px", 0.5)
	_ = interpAt(t, "font-variation-settings", strings.Repeat(`"wght" 1, `, 500)+`"wdth" 2`, `"wdth" 3, "wght" 4`, 0.5)
	_ = interpAt(t, "transform", strings.Repeat("rotate(1deg) ", 300), "scale(2)", 0.5)
}

// Writing a rare property through the interpolation API into a style the
// cascade returned unshared must not change the initial style's rare group,
// which every style without rare properties shares: run twice so a leaked
// write would show in the second computation.
func TestInterpolateIntoCascadeResultKeepsInitialRare(t *testing.T) {
	init := InitialStyle()
	sa, sb := interpStyles(t, "grid-row-start: 3; transform: translateX(10px)", "grid-row-start: 7; transform: translateX(30px)")
	write := []func(out *ComputedStyle){
		func(out *ComputedStyle) { InterpolateProperty("transform", sa, sb, out, 0.5) },
		func(out *ComputedStyle) { CompositeProperty("transform", sa, sb, out, CompositeAdd) },
		func(out *ComputedStyle) { AccumulateIteration("transform", sa, sb, out, 2) },
		func(out *ComputedStyle) { InterpolateProperty("grid-row-start", sa, sb, out, 1) },
	}
	for i := 0; i < 2; i++ {
		for j, w := range write {
			plain, _ := interpStyles(t, "color: red", "color: blue")
			if plain.GridRowStart != init.GridRowStart || len(plain.Transform) != 0 {
				t.Fatalf("run %d.%d: initial rare group was modified: grid-row-start %+v, transform %v", i, j, plain.GridRowStart, plain.Transform)
			}
			w(plain)
			if plain.GridRowStart == init.GridRowStart && len(plain.Transform) == 0 {
				t.Fatalf("run %d.%d: value not written", i, j)
			}
			if g := InitialStyle(); g.GridRowStart != init.GridRowStart || len(g.Transform) != 0 {
				t.Fatalf("run %d.%d: InitialStyle changed: %+v %v", i, j, g.GridRowStart, g.Transform)
			}
		}
	}
}
