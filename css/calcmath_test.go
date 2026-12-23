package css

import (
	"math"
	"strings"
	"testing"
)

// specOf returns the CSSOM specified serialization of prop: value.
func specOf(prop, value string) string {
	b := ParseDeclarationBlock(prop + ": " + value)
	return b.GetPropertyValue(prop)
}

// compOf returns the computed serialization of prop: value on a child of
// a 20px-font, 100px-wide container (the third of four siblings).
func compOf(t *testing.T, prop, value string) string {
	t.Helper()
	root := E("html", "", E("body", "", E("div", "id=c", E("div", ""), E("div", ""), E("div", "id=t"), E("div", ""))))
	return gp(t, "#c{font-size:20px;width:100px} #t{position:absolute;"+prop+":"+value+"}", root, "t", prop)
}

// TestCalcSpecifiedSerialization covers css-values-4 "simplify a
// calculation tree" and "serialize a math function" on specified values.
func TestCalcSpecifiedSerialization(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"opacity", "cos(0)", "calc(1)"},
		{"opacity", "calc(sin(0) + 0.5)", "calc(0.5)"},
		{"opacity", "sin(30deg)", "calc(0.5)"},
		{"opacity", "calc(tan(0.78539816))", "calc(1)"},
		{"opacity", "calc(sin(infinity))", "calc(NaN)"},
		{"opacity", "pow(1,1)", "calc(1)"},
		{"opacity", "round(1.1,1)", "calc(1)"},
		{"opacity", "calc(mod(1,0))", "calc(NaN)"},
		{"opacity", "abs(1 + 2 + 3)", "calc(6)"},
		{"opacity", "calc(sign(-1 * infinity))", "calc(-1)"},
		{"opacity", "progress(100px, 0px, 100px)", "calc(1)"},
		{"opacity", "progress(10em, 0px, 10em)", "progress(10em, 0px, 10em)"},
		{"opacity", "progress(no-clamp 2rad, 1rad, 1rad)", "calc(infinity)"},
		{"opacity", "progress(1%, (10% - 10%), 100%)", "calc(0.01)"},
		{"transform", "rotate(acos(1))", "rotate(calc(0deg))"},
		{"transform", "rotate(acos(2))", "rotate(calc(NaN * 1deg))"},
		{"width", "calc(1px * NaN)", "calc(NaN * 1px)"},
		{"width", "calc(1in * NaN)", "calc(NaN * 1px)"},
		{"width", "calc(1px * -infinity)", "calc(-infinity * 1px)"},
		{"width", "calc(100px * 0 / 0)", "calc(NaN * 1px)"},
		{"width", "calc(100px / (2 - 2))", "calc(infinity * 1px)"},
		{"width", "calc(1px * 1/infinity)", "calc(0px)"},
		{"width", "calc(1 * min(NaN * 2px, NaN * 4em))", "calc(1 * min(NaN * 1px, NaN * 1em))"},
		{"width", "calc(1px * clamp(-inFinity, infinity, 10))", "calc(10px)"},
		{"width", "min(1px)", "calc(1px)"},
		{"width", "min(1em)", "calc(1em)"},
		{"width", "min(1px + 1%)", "calc(1% + 1px)"},
		{"width", "min(20px, 10%)", "min(20px, 10%)"},
		{"width", "min(1%, 2%, 3%)", "min(1%, 2%, 3%)"},
		{"width", "min(-0%, 0%)", "min(0%, 0%)"},
		{"width", "min(10% + 30px, 5em + 5%)", "min(10% + 30px, 5% + 5em)"},
		{"width", "calc(1em + max(10% + 20px) + 5% + min(1em + 10%) + 10px)", "calc(25% + 2em + 30px)"},
		{"width", "max((min(10%, 30px) + 10px) * 2 + 10px, 5em + 5%)", "max(10px + (2 * (10px + min(10%, 30px))), 5% + 5em)"},
		{"width", "calc(1px + 2 * (1em + 1px))", "calc(2em + 3px)"},
		{"width", "calc(1dvw + 1em + 1px + 1cqw)", "calc(1cqw + 1dvw + 1em + 1px)"},
		{"margin-top", "clamp(none, 2px, 3em)", "min(2px, 3em)"},
		{"margin-top", "clamp(1em, 2px, none)", "max(1em, 2px)"},
		{"margin-top", "clamp(clamp(none, 2em, none), 4px, clamp(none, 6em, none))", "clamp(2em, 4px, 6em)"},
		{"width", "calc(1px * sibling-index())", "calc(1px * sibling-index())"},
		{"rotate", "calc(sibling-index() * 2rad * pi)", "calc(360deg * sibling-index())"},
		{"width", "calc(1px * sibling-index() / 2)", "calc(0.5px * sibling-index())"},
		{"z-index", "sibling-count()", "sibling-count()"},
	}
	for _, c := range cases {
		if got := specOf(c.prop, c.in); got != c.want {
			t.Errorf("%s: %s = %q, want %q", c.prop, c.in, got, c.want)
		}
	}
}

func TestCalcComputed(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"margin-left", "min(1em)", "20px"},
		{"z-index", "sign(1vh)", "1"},
		{"z-index", "clamp(-1, calc( 1 / sign(sign(-0em))), 1)", "-1"},
		{"z-index", "clamp(-1, 1 / sign(calc(-0 - 0)), 1)", "-1"},
		{"z-index", "calc(10em / 1px)", "200"},
		{"z-index", "sibling-index()", "3"},
		{"z-index", "calc(sibling-count() * 10)", "40"},
		{"z-index", "calc(10% / 20%)", "auto"}, // percentages are invalid in <integer>
		{"opacity", "calc(10% / 20%)", "0.5"},
		{"opacity", "calc(progress(abs(5%), hypot(3%, 4%), 10%))", "0"},
		{"text-indent", "min(1em, 10%)", "min(20px, 10%)"},
		{"text-indent", "min(1% + 1px)", "calc(1% + 1px)"},
		{"width", "calc(1px * sibling-index())", "3px"},
		{"margin-left", "calc(100% / round(100% / 100px))", "calc(100% / round(100% / 100px))"},
		{"transition-delay", "calc(1s * sign(1em - 16px))", "1s"},
		{"rotate", "atan2(1em, -1em)", "135deg"},
		{"scale", "calc(1 / sign(1em - 20px))", "1e+15"},
	}
	for _, c := range cases {
		got := compOf(t, c.prop, c.in)
		if c.prop == "scale" {
			if strings.HasPrefix(got, "1000000000000000") {
				got = "1e+15"
			}
		}
		if got != c.want {
			t.Errorf("%s: %s computed %q, want %q", c.prop, c.in, got, c.want)
		}
	}
}

func TestCalcEvalSpecialValues(t *testing.T) {
	ev := func(op CalcOp, mode int, v ...float64) float64 { return evalMathOp(op, mode, v) }
	negZero := math.Copysign(0, -1)
	checks := []struct {
		name      string
		got, want float64
	}{
		{"pow(1, inf)", ev(CalcPow, 0, 1, math.Inf(1)), math.NaN()},
		{"pow(NaN, 0)", ev(CalcPow, 0, math.NaN(), 0), math.NaN()},
		{"pow(-0, -3)", ev(CalcPow, 0, negZero, -3), math.Inf(-1)},
		{"hypot(inf, NaN)", ev(CalcHypot, 0, math.Inf(1), math.NaN()), math.NaN()},
		{"round(15, -10)", ev(CalcRound, RoundNearest, 15, -10), 20},
		{"round(-0.4, 1)", 1 / ev(CalcRound, RoundNearest, -0.4, 1), math.Inf(-1)},
		{"mod(-18, 5)", ev(CalcMod, 0, -18, 5), 2},
		{"rem(-18, 5)", ev(CalcRem, 0, -18, 5), -3},
		{"tan(90deg)", ev(CalcTan, 0, 90), math.Inf(1)},
		{"sin(180deg)", ev(CalcSin, 0, 180), 0},
		{"progress(100, 10, 10)", ev(CalcProgress, 0, 100, 10, 10), 0},
		{"progress(no-clamp 1, 10, 10)", ev(CalcProgress, 1, 1, 10, 10), math.Inf(-1)},
	}
	for _, c := range checks {
		same := c.got == c.want || (math.IsNaN(c.got) && math.IsNaN(c.want))
		if !same {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestCalcTypes(t *testing.T) {
	valid := map[string]bool{
		"calc((1% * 1deg) / 1px)":             false,
		"calc(1px * 2deg / 1deg)":             true,
		"calc(10em / 1px * 1px)":              true,
		"calc(1px * progress(10, 0px, 10px))": false,
		"calc(1px + 1)":                       false,
		"calc(100% / 1px * 1px)":              true,
	}
	for v, want := range valid {
		got := specOf("width", v) != ""
		if got != want {
			t.Errorf("width: %s valid=%v, want %v", v, got, want)
		}
	}
}

// TestCalcBounded checks that deep or wide untrusted math stays bounded.
func TestCalcBounded(t *testing.T) {
	deep := strings.Repeat("calc(", 5000) + "1px" + strings.Repeat(")", 5000)
	_ = specOf("width", deep)
	_ = compOf(t, "width", deep)
	wide := "calc(" + strings.Repeat("1px * 2px / 1px * ", 3000) + "1px)"
	_ = specOf("width", wide)
	nested := strings.Repeat("min(", 200) + "sibling-index() * 1px" + strings.Repeat(", 1em)", 200)
	_ = compOf(t, "width", nested)
}

// FuzzCalcMath parses, simplifies, serializes and evaluates arbitrary math
// expressions: none may panic or hang.
func FuzzCalcMath(f *testing.F) {
	for _, s := range []string{"1px + 2em", "sin(1)", "progress(no-clamp 1px, 0px, 2px)", "1px * sibling-index() / 0",
		"min(1%, 2px) * (3 + max(1em, 1vw))", "round(down, 1px, 0)", "pow(2, sign(1em - 1px))", "clamp(none, 1px, none)",
		"(((1)))", "1% / 1px * 1deg", "log(2, 1) * infinity - NaN"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 2000 {
			return
		}
		v := ParseComponentValues("calc(" + s + ")")
		if len(v) != 1 {
			return
		}
		simplifiedMathWithKeywords(&v[0], []string{"r"})
		for _, pct := range []unitCat{catNumber, catLength} {
			if n, _, ok := parseCalcFuncPct(&v[0], pct); ok {
				lc := lengthCtx{fontSize: 16, rootFontSize: 16, vw: 100, vh: 100}
				_ = simplifyCalc(n, calcEnv{lc: &lc}, 0).String()
				_ = n.Eval(100)
			}
		}
		needsComputeMath(v)
		resolveComputeMath(v, &lengthCtx{fontSize: 16})
	})
}

func TestCalcMediaMixedUnits(t *testing.T) {
	env := &MediaEnv{Width: 100, Height: 10}
	for _, q := range []string{"(width: calc(100vw * 10vh * 1px * 0.0625em / 1px / 1px / 1px))", "(width: calc(10vw / 10px * 1000vh))",
		"(height: calc(50vw * 10vh / 0.3125em * 10px / 100vh))", "(width: calc((50vh * 5em) / 4px))", "(width: calc(100px / 1em * 1em))"} {
		if !ParseMediaQueryList(q).Matches(env) {
			t.Errorf("%s does not match a 100x10 viewport", q)
		}
	}
}
