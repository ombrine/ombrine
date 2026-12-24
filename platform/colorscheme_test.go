package platform

import "testing"

func TestEnvColorScheme(t *testing.T) {
	cases := []struct {
		val  string
		want ColorScheme
		ok   bool
	}{
		{"dark", ColorSchemeDark, true},
		{"DARK", ColorSchemeDark, true},
		{"  dark  ", ColorSchemeDark, true},
		{"light", ColorSchemeLight, true},
		{"Light", ColorSchemeLight, true},
		{"", ColorSchemeNoPreference, false},
		{"bogus", ColorSchemeNoPreference, false},
	}
	for _, tc := range cases {
		t.Setenv("BROWSER_COLOR_SCHEME", tc.val)
		got, ok := EnvColorScheme()
		if got != tc.want || ok != tc.ok {
			t.Errorf("EnvColorScheme(%q) = (%v, %v), want (%v, %v)", tc.val, got, ok, tc.want, tc.ok)
		}
		if tc.ok {
			if sc := SystemColorScheme(nil).ColorScheme(); sc != tc.want {
				t.Errorf("SystemColorScheme(nil) with %q = %v, want %v", tc.val, sc, tc.want)
			}
		}
	}
}
