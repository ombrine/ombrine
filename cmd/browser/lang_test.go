package main

import (
	"reflect"
	"testing"
)

func TestPreferredLanguages(t *testing.T) {
	none := func() []string { return nil }
	mac := func() []string { return []string{"fr-FR", "en-US"} }
	env := func() []string { return []string{"de-DE", "de", "en-US", "en"} }
	for _, c := range []struct {
		flag          string
		gui           bool
		platform, env func() []string
		want          []string
	}{
		{"", false, mac, env, []string{"en-US", "en"}},                // headless: reproducible en-US
		{"", true, none, env, []string{"de-DE", "de", "en-US", "en"}}, // GUI: locale environment
		{"", true, mac, env, []string{"fr-FR", "fr", "en-US", "en"}},  // GUI on macOS: NSLocale wins
		{"os", false, none, env, []string{"de-DE", "de", "en-US", "en"}},
		{"it-IT,it", true, mac, env, []string{"it-IT", "it"}}, // explicit list as given
		{" ja ", false, none, env, []string{"ja"}},
	} {
		if got := preferredLanguages(c.flag, c.gui, c.platform, c.env); !reflect.DeepEqual(got, c.want) {
			t.Errorf("preferredLanguages(%q, gui=%v) = %v, want %v", c.flag, c.gui, got, c.want)
		}
	}
}

// The UI language follows the platform's list when it has one (macOS,
// Android), else the locale environment / Windows UI language.
func TestOSUILanguages(t *testing.T) {
	env := func() []string { return []string{"es-ES", "es", "en-US", "en"} }
	if got := osUILanguages(func() []string { return []string{"fr-CA"} }, env); !reflect.DeepEqual(got, []string{"fr-CA"}) {
		t.Errorf("platform list: %v", got)
	}
	if got := osUILanguages(func() []string { return nil }, env); got[0] != "es-ES" {
		t.Errorf("env fallback: %v", got)
	}
}
