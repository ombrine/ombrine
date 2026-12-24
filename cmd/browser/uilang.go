package main

import (
	"browser/internal/i18n"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// uiLangFlag is -ui-lang: the language of Ombrine's own interface for this
// run (one of i18n.Languages, qps for the pseudo-locale, or auto),
// overriding the about:settings choice. Pages, Accept-Language and
// navigator.languages follow -lang instead.
var uiLangFlag *string

// osUILanguages returns the OS's UI languages in order of preference: the
// platform's list (macOS preferred languages, the Android LocaleList),
// else the locale environment / the Windows UI language.
func osUILanguages(platformLangs, envLangs func() []string) []string {
	if l := platformLangs(); len(l) > 0 {
		return l
	}
	return envLangs()
}

// initUILanguage sets the UI language (internal/i18n) for the GUI and the
// text mode: -ui-lang, else the profile's setting, else the OS. Headless
// runs, -dump and the MCP server keep English (reproducible output)
// unless -ui-lang is given.
func initUILanguage(prof *profile.Profile, interactive bool) {
	i18n.SetOSLanguages(osUILanguages(platform.PreferredLanguages, netload.OSLanguages))
	flagVal := ""
	if uiLangFlag != nil {
		flagVal = *uiLangFlag
	}
	switch {
	case flagVal != "":
		i18n.Apply(flagVal)
	case !interactive:
		i18n.SetLanguage(i18n.English)
	case prof != nil && prof.Prefs() != nil:
		i18n.Apply(i18n.SettingOf(prof.Prefs().Extra(i18n.PrefKey)))
	default:
		i18n.Apply(i18n.Auto)
	}
}
