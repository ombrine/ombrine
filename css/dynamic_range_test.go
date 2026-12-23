package css

import (
	"math"
	"testing"
)

func TestDynamicRangeLimit(t *testing.T) {
	cases := []struct{ in, want string }{
		{"no-limit", "no-limit"},
		{"standard", "standard"},
		{"dynamic-range-limit-mix(no-limit 100%, standard 0%)", "no-limit"},
		{"dynamic-range-limit-mix(no-limit 80%, standard 60%, constrained 60%)", "dynamic-range-limit-mix(standard 30%, constrained 30%, no-limit 40%)"},
		{"dynamic-range-limit-mix(dynamic-range-limit-mix(standard 10%, no-limit 30%) 20%, standard 80%)", "dynamic-range-limit-mix(standard 85%, no-limit 15%)"},
	}
	for _, c := range cases {
		v, ok := dynamicRangeLimitP(newCur(ParseComponentValues(c.in)))
		if !ok {
			t.Errorf("%q: not parsed", c.in)
			continue
		}
		cx := &computeCtx{lc: defaultLengthCtx}
		if got := computeDynamicRangeLimit(cx, v).(DynamicRangeLimit).String(); got != c.want {
			t.Errorf("%q = %q, want %q", c.in, got, c.want)
		}
	}
	for _, in := range []string{"none", "dynamic-range-limit-mix(no-limit 1%)", "dynamic-range-limit-mix(no-limit, standard 20%)",
		"dynamic-range-limit-mix(no-limit 0%, standard 0%)", "dynamic-range-limit-mix(no-limit 101%, standard 1%)"} {
		if _, ok := dynamicRangeLimitP(newCur(ParseComponentValues(in))); ok {
			t.Errorf("%q parsed, want invalid", in)
		}
	}
}

func TestRec2100TransferRoundTrip(t *testing.T) {
	for _, x := range []float64{0, 0.1, 0.5, 0.58, 0.75, 1} {
		if y := pqEncode(pqDecode(x)); math.Abs(y-x) > 1e-6 { // PQ(0) is 7.3e-7
			t.Errorf("pq round trip %v -> %v", x, y)
		}
		if y := hlgEncode(hlgDecode(x)); math.Abs(y-x) > 1e-9 {
			t.Errorf("hlg round trip %v -> %v", x, y)
		}
	}
	// media white: PQ 0.5807 and HLG 0.75 decode to linear 1
	if v := pqDecode(0.58069); math.Abs(v-1) > 1e-3 {
		t.Errorf("pq white = %v", v)
	}
	if v := hlgDecode(0.75); math.Abs(v-1) > 1e-3 {
		t.Errorf("hlg white = %v", v)
	}
	c, ok := ParseColor("color(rec2100-linear 1 1 1)")
	if !ok || c.R != 255 || c.G != 255 || c.B != 255 {
		t.Errorf("rec2100-linear white = %+v %v", c, ok)
	}
}
