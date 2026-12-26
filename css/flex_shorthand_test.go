package css

import "testing"

func TestFlexShorthandBasisFirst(t *testing.T) {
	root := E("div", "id=d")
	cases := []struct {
		css  string
		want string
	}{
		{"#d { flex: auto 5.25 }", "5.25 1 auto"},
		{"#d { flex: auto 0 }", "0 1 auto"},
		{"#d { flex: auto 3 }", "3 1 auto"},
		{"#d { flex: auto 0 0 }", "0 0 auto"},
		{"#d { flex: auto }", "1 1 auto"},
		{"#d { flex: none }", "0 0 auto"},
		// Invalid "flex: none 1" must be ignored, keeping initial "0 1 auto".
		{"#d { flex: none 1 }", "0 1 auto"},
	}
	for _, tc := range cases {
		if got := gp(t, tc.css, root, "d", "flex"); got != tc.want {
			t.Errorf("%s: flex = %q, want %q", tc.css, got, tc.want)
		}
	}
	if SupportsDeclarationText("flex", "none 1") {
		t.Errorf("flex: none 1 should not be supported")
	}
	if !SupportsDeclarationText("flex", "auto 5.25") {
		t.Errorf("flex: auto 5.25 should be supported")
	}
	for _, bad := range []string{"auto auto", "auto 1 2 3", "auto -1", "none auto", "auto none"} {
		if SupportsDeclarationText("flex", bad) {
			t.Errorf("flex: %s should not be supported", bad)
		}
	}
}
