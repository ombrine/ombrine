package main

import (
	"testing"

	"browser/profile"
)

func TestTempProfileStorage(t *testing.T) {
	for list, want := range map[string]bool{
		"default":            true,
		"default,eval":       true,
		"default,-storage":   false,
		"inspect":            false,
		"inspect,interact":   false,
		" default , upload ": true,
	} {
		if got := tempProfileStorage(list); got != want {
			t.Errorf("tempProfileStorage(%q) = %v, want %v", list, got, want)
		}
	}
}

func TestHeadlessPrefersDarkPrecedence(t *testing.T) {
	cases := []struct {
		name  string
		theme string
		env   string
		want  bool
	}{
		{"nil profile, unset env", "", "", false},
		{"nil profile, dark env", "", "dark", true},
		{"nil profile, light env", "", "light", false},
		{"system theme, dark env", profile.ThemeSystem, "dark", true},
		{"system theme, light env", profile.ThemeSystem, "light", false},
		{"system theme, unset env", profile.ThemeSystem, "", false},
		{"dark theme overrides light env", profile.ThemeDark, "light", true},
		{"light theme overrides dark env", profile.ThemeLight, "dark", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BROWSER_COLOR_SCHEME", tc.env)
			var prof *profile.Profile
			if tc.theme != "" {
				prof = profile.OpenInMemory()
				defer prof.Close()
				if err := prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = tc.theme }); err != nil {
					t.Fatal(err)
				}
			}
			if got := headlessPrefersDark(prof); got != tc.want {
				t.Errorf("headlessPrefersDark(theme=%q, env=%q) = %v, want %v", tc.theme, tc.env, got, tc.want)
			}
		})
	}
}
