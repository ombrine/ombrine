package css

import "testing"

// TestSupportsValueProbe pins @supports answers for values whose support
// depends on parsing rather than on the property table (anchor functions,
// calc-size()) next to implemented features.
func TestSupportsValueProbe(t *testing.T) {
	for _, tt := range []struct {
		cond string
		want bool
	}{
		{"(top: anchor(--a bottom))", false},
		{"(width: anchor-size(width))", false},
		{"(height: calc-size(auto, size))", false},
		{"(display: contents)", true},
		{"(width: 10cqw)", true},
		{"(container-type: size)", true},
		{"(container: card / inline-size)", true},
		{"selector(:has(a))", true},
	} {
		sc, ok := ParseSupportsCondition(tt.cond)
		if got := ok && sc.Eval(); got != tt.want {
			t.Errorf("@supports %s = %v, want %v", tt.cond, got, tt.want)
		}
	}
}
