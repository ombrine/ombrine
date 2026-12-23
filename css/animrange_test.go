package css

import "testing"

func TestAnimationRangeParsing(t *testing.T) {
	for _, c := range []struct{ prop, in, want string }{
		{"animation-range", "1s", ""},
		{"animation-range", "thing", ""},
		{"animation-range", "entry 0%, exit", "entry, exit"},
		{"animation-range", "0% 100%", "0%"},
		{"animation-range", "entry 0% exit 0%", "entry exit 0%"},
		{"animation-range", "normal cover 100%", "normal cover"},
		{"animation-range-start", "cover 0%", "cover"},
		{"animation-range-start", "0", "0px"},
		{"animation-range-end", "entry 100%, 10px", "entry, 10px"},
		{"animation-range-start", "50% entry", ""},
		{"animation-range-start", "normal 10px", ""},
	} {
		if got := ParseDeclarationBlock(c.prop + ": " + c.in).GetPropertyValue(c.prop); got != c.want {
			t.Errorf("%s: %s = %q, want %q", c.prop, c.in, got, c.want)
		}
	}
}
