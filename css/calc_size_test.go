package css

import (
	"math"
	"strings"
	"testing"
)

// calc-size() parsing, specified and computed serialization (WPT
// css/css-values/calc-size/calc-size-parsing.html, Chromium 156).
func TestCalcSizeSpecified(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"width", "calc-size(auto, size)", ""},
		{"min-width", "calc-size(auto, size)", ""},
		{"height", "calc-size(auto, size)", ""},
		{"min-height", "calc-size(auto, size)", ""},
		{"max-height", "calc-size(auto, size)", "-"},
		{"max-width", "calc-size(auto, size)", "-"},
		{"width", "calc-size(none, size)", "-"},
		{"max-width", "calc-size(none, size)", "-"},
		{"max-block-size", "calc-size(max-content, size)", ""},
		{"inline-size", "calc-size(max-content, size)", ""},
		{"height", "calc-size(min-content, size * 2)", "calc-size(min-content, 2 * size)"},
		{"max-width", "calc-size(max-content, size / 2)", "calc-size(max-content, 0.5 * size)"},
		{"max-height", "calc-size(fit-content, 30px + size / 2)", "calc-size(fit-content, 30px + (0.5 * size))"},
		{"width", "calc-size(fit-content, 50% + size / 2)", "calc-size(fit-content, 50% + (0.5 * size))"},
		{"width", "calc-size(any, 25em)", ""},
		{"width", "calc-size(any, 50px + 30%)", "calc-size(any, 30% + 50px)"},
		{"width", "calc-size(calc-size(any, 30px), size)", ""},
		{"width", "calc-size(any, size)", "-"},
		{"width", "calc-size(any, fit-content)", "-"},
		{"width", "calc-size(10px, sign(size) * size)", ""},
		{"width", "size", "-"},
		{"width", "sign(size)", "-"},
		{"width", "calc(50px * sign(size))", "-"},
		{"width", "calc-size(any, calc-size(10px, sign(size) * size))", "-"},
		{"width", "calc(calc-size(auto, size))", "-"},
		{"width", "min(calc-size(auto, 0px), calc-size(auto, size))", "-"},
		{"height", "calc(12% + calc-size(any, 31%))", "-"},
		{"width", "calc-size(calc-size(2in, 30px), 25em)", "calc-size(calc-size(192px, 30px), 25em)"},
		{"width", "calc-size(calc-size(min-content, size), size)", ""},
		{"width", "calc-size(30px)", "-"},
		{"width", "calc-size(calc-size(any, 30px))", "-"},
		{"width", "calc-size(calc-size(fit-content, size * 2))", "-"},
		{"flex-basis", "calc-size(content, size)", ""},
		{"flex-basis", "calc-size(any, 50px)", ""},
		{"width", "calc-size(content, size)", "-"},
		{"min-height", "calc-size(content, size)", "-"},
		{"width", "calc-size(0px, 0px)", ""},
		{"width", "calc-size(0, 0px)", "-"},
		{"width", "calc-size(0px, 0)", "-"},
		{"width", "calc-size(auto, 0)", "-"},
		{"width", "calc-size(fit-content(30px), size)", "-"},
		{"width", "calc-size(AUTO, SIZE)", "calc-size(auto, size)"},
		{"width", "calc-size(-webkit-fill-available, size)", ""},
		{"width", "calc-size(stretch, size)", ""},
		{"width", "calc-size(calc(10px + 1em), size - 2px)", "calc-size(1em + 10px, -2px + size)"},
		{"width", "calc-size(auto, size * 0.5 + size)", "calc-size(auto, (0.5 * size) + size)"},
		{"width", "calc-size(auto, (size + 1px) * 2)", "calc-size(auto, 2 * (1px + size))"},
		{"width", "calc-size(auto, size - size)", ""},
		{"width", "calc-size(auto, calc(size))", "calc-size(auto, size)"},
		{"width", "calc-size(auto, round(up, size, 20px))", ""},
		{"width", "calc-size(auto, min(size, 10px))", ""},
		{"width", "calc-size(-10px, size)", ""},
		{"width", "calc-size(auto, -10px)", ""},
		{"width", "calc-size(auto, size, size)", "-"},
		{"width", "calc-size(auto size)", "-"},
		{"margin-left", "calc-size(auto, size)", "-"},
		{"interpolate-size", "allow-keywords", ""},
		{"interpolate-size", "numeric-only", ""},
		{"interpolate-size", "auto", "-"},
		{"interpolate-size", "100%", "-"},
	}
	for _, c := range cases {
		want := c.want
		switch want {
		case "":
			want = c.in
		case "-":
			want = ""
		}
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		if got := b.GetPropertyValue(c.prop); got != want {
			t.Errorf("%s: %q = %q, want %q", c.prop, c.in, got, want)
		}
	}
}

func TestCalcSizeComputed(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"width", "calc-size(auto, size)", ""},
		{"width", "calc-size(min-content, size * 2)", "calc-size(min-content, 2 * size)"},
		{"width", "calc-size(any, 50px + 30%)", "calc-size(any, 30% + 50px)"},
		{"width", "calc-size(calc-size(2in, 30px), 25em)", "calc-size(calc-size(192px, 30px), 400px)"},
		{"width", "calc-size(1em, size)", "calc-size(16px, size)"},
		{"width", "calc-size(calc(10px + 1em), size - 2px)", "calc-size(26px, -2px + size)"},
		{"width", "calc-size(auto, 10px + 2em)", "calc-size(auto, 42px)"},
		{"width", "calc-size(auto, -10px)", ""},
		{"width", "calc-size(auto, 1em * sign(size))", "calc-size(auto, 16px * sign(size))"},
		{"width", "calc-size(auto, sign(1em - 10px) * size)", "calc-size(auto, 1 * size)"},
		{"width", "calc-size(-webkit-fill-available, size)", ""},
		{"max-height", "calc-size(fit-content, 30px + size / 2)", "calc-size(fit-content, 30px + (0.5 * size))"},
		{"flex-basis", "calc-size(content, size)", ""},
		{"interpolate-size", "allow-keywords", ""},
	}
	for _, c := range cases {
		want := c.want
		if want == "" {
			want = c.in
		}
		root := E("div", "id=t style=font-size:16px;"+strings.ReplaceAll(c.prop+":"+c.in, " ", "_"))
		cs := styleOf(t, "", root, "t")
		if got := cs.GetPropertyValue(c.prop); got != want {
			t.Errorf("%s: %q computes to %q, want %q", c.prop, c.in, got, want)
		}
	}
	// interpolate-size inherits; initial numeric-only
	root := E("div", "id=p style=interpolate-size:allow-keywords", E("span", "id=c"))
	if cs := styleOf(t, "", root, "c"); cs.InterpolateSize != InterpolateSizeAllowKeywords {
		t.Errorf("interpolate-size not inherited: %v", cs.InterpolateSize)
	}
	if cs := styleOf(t, "", E("div", "id=x"), "x"); cs.InterpolateSize != InterpolateSizeNumericOnly {
		t.Errorf("interpolate-size initial: %v", cs.InterpolateSize)
	}
}

// The representation layout relies on: a keyword basis keeps the keyword
// unit, a <length-percentage>/any basis is UnitCalc and resolves through
// Resolve; ResolveCalcSize binds size.
func TestCalcSizeRepresentation(t *testing.T) {
	compute := func(prop, v string) Length {
		t.Helper()
		root := E("div", "id=t style="+strings.ReplaceAll(prop+":"+v, " ", "_"))
		cs := styleOf(t, "", root, "t")
		switch prop {
		case "width":
			return cs.Width
		case "max-width":
			return cs.MaxWidth
		case "flex-basis":
			return cs.FlexBasis
		}
		t.Fatalf("prop %s", prop)
		return Length{}
	}
	type rc struct {
		prop, v     string
		unit        Unit
		basis       Length
		size, base  float64
		want        float64
		resolvePlan float64 // Resolve(base) for UnitCalc values
	}
	cases := []rc{
		{"width", "calc-size(auto, size)", UnitAuto, Length{Unit: UnitAuto}, 120, 500, 120, 0},
		{"width", "calc-size(auto, size / 2 + 10%)", UnitAuto, Length{Unit: UnitAuto}, 120, 500, 110, 0},
		{"width", "calc-size(auto, size - 500px)", UnitAuto, Length{Unit: UnitAuto}, 120, 500, 0, 0},
		{"width", "calc-size(fit-content, size)", UnitFitContent, Length{Unit: UnitFitContent}, 70, 0, 70, 0},
		{"max-width", "calc-size(min-content, size * 2)", UnitMinContent, Length{Unit: UnitMinContent}, 30, 0, 60, 0},
		{"flex-basis", "calc-size(content, size + 1px)", UnitContent, Length{Unit: UnitContent}, 30, 0, 31, 0},
		{"width", "calc-size(calc-size(min-content, size / 2), size + 10%)", UnitMinContent, Length{Unit: UnitMinContent}, 100, 200, 70, 0},
		{"width", "calc-size(50%, size * 2)", UnitCalc, Pct(50), 999, 300, 300, 300},
		{"width", "calc-size(any, 30px)", UnitCalc, Length{Unit: UnitNone}, 999, 0, 30, 30},
		{"width", "calc-size(calc-size(any, 30px), size + 5px)", UnitCalc, Length{Unit: UnitNone}, 999, 0, 35, 35},
		{"width", "calc-size(10px, sign(size) * size)", UnitCalc, Px(10), 999, 0, 10, 10},
	}
	for _, c := range cases {
		l := compute(c.prop, c.v)
		if !l.IsCalcSize() || l.Unit != c.unit {
			t.Errorf("%s: IsCalcSize=%v unit=%v, want %v", c.v, l.IsCalcSize(), l.Unit, c.unit)
			continue
		}
		if b, ok := l.CalcSizeBasis(); !ok || b.Unit != c.basis.Unit || b.Value != c.basis.Value {
			t.Errorf("%s: basis %v %v, want %v", c.v, b, ok, c.basis)
		}
		if got := l.ResolveCalcSize(c.size, c.base); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: ResolveCalcSize(%v, %v) = %v, want %v", c.v, c.size, c.base, got, c.want)
		}
		if l.Unit == UnitCalc {
			if got := l.ResolvePx(c.base); math.Abs(got-c.resolvePlan) > 1e-9 {
				t.Errorf("%s: ResolvePx(%v) = %v, want %v", c.v, c.base, got, c.resolvePlan)
			}
		} else if got := l.ResolvePx(100); got != 0 {
			t.Errorf("%s: keyword-basis ResolvePx = %v, want 0", c.v, got)
		}
	}
}

func TestCalcSizePrepareForInterpolation(t *testing.T) {
	prep := func(v string) string {
		t.Helper()
		b := ParseDeclarationBlock("width: " + v)
		ds := b.Declarations()
		if len(ds) != 1 {
			t.Fatalf("%s: no declaration", v)
		}
		pd := compileOne("width", ds[0].Value, false, "")
		if len(pd) != 1 {
			t.Fatalf("%s: does not compile", v)
		}
		l := pd[0].value.(Length)
		n, ok := prepareCalcSize(l.Calc)
		if !ok {
			return "fail"
		}
		return n.String()
	}
	cases := map[string]string{
		"calc-size(auto, size)":                                   "calc-size(auto, size)",
		"calc-size(calc-size(min-content, size / 2), size + 10%)": "calc-size(min-content, 10% + (0.5 * size))",
		"calc-size(30px, size * 2)":                               "calc-size(any, 60px)",
		"calc-size(calc-size(any, 30px), size)":                   "calc-size(any, 30px)",
		"calc-size(50% + 20px, size - 2px)":                       "calc-size(100%, 18px + (0.5 * size))",
		"calc-size(any, 40%)":                                     "calc-size(any, 40%)",
	}
	for in, want := range cases {
		if got := prep(in); got != want {
			t.Errorf("prepare %s = %s, want %s", in, got, want)
		}
	}
	// exponential substitution is bounded
	v := "calc-size(auto, size)"
	for i := 0; i < 20; i++ {
		v = "calc-size(" + v + ", size + size + size)"
	}
	if got := prep(v); got != "fail" {
		t.Errorf("deeply nested substitution should fail, got %d bytes", len(got))
	}
}

// Untrusted input: deep nesting must not panic or hang.
func TestCalcSizeHostile(t *testing.T) {
	v := strings.Repeat("calc-size(", 2000) + "auto" + strings.Repeat(", size)", 2000)
	ParseDeclarationBlock("width: " + v).GetPropertyValue("width")
	v = "calc-size(auto, " + strings.Repeat("(", 5000) + "size" + strings.Repeat(")", 5000) + ")"
	ParseDeclarationBlock("width: " + v).GetPropertyValue("width")
	root := E("div", "id=t style=width:"+strings.Repeat("calc-size(", 50)+"auto"+strings.Repeat(",_size_*_2)", 50))
	cs := styleOf(t, "", root, "t")
	_ = cs.GetPropertyValue("width")
	_ = cs.Width.ResolveCalcSize(math.Inf(1), math.NaN())
}
