package i18n

import (
	"encoding/json"
	"strings"
	"sync/atomic"
)

// Choosing the UI language: the user's setting (about:settings →
// Appearance → "Language of Ombrine": Automatic or one of Languages), else the OS's UI languages in order of preference, else
// English. The OS lists come from the platform: the preferred languages
// on macOS (platform.PreferredLanguages), the Android LocaleList, the
// user's default UI language on Windows and LANGUAGE / LC_ALL /
// LC_MESSAGES / LANG on Linux and the BSDs (netload.OSLanguages, which
// adds "en-US", "en" at the end; both read the system, so cmd/browser
// passes their result in).

// PrefKey is the profile's extra prefs section that holds the setting
// (profile.PrefStore.Extra: a JSON string, "" or absent for Automatic).
const PrefKey = "uiLanguage"

// Auto is the setting's value for "follow the OS".
const Auto = "auto"

// ParseLang maps a language tag or locale name ("fr", "fr-CA",
// "fr_FR.UTF-8", "es-419", "pt-PT", "zh-Hans-CN", "qps-ploc") to a
// supported language. Portuguese of any region maps to pt-BR; Chinese
// maps to zh-CN only when written in simplified characters (zh, zh-CN,
// zh-SG, zh-Hans): Traditional Chinese (zh-TW, zh-HK, zh-MO, zh-Hant) is
// not supported, so the next preferred language applies.
func ParseLang(tag string) (Lang, bool) {
	tag = strings.TrimSpace(strings.ToLower(tag))
	if i := strings.IndexAny(tag, ".@"); i >= 0 {
		tag = tag[:i]
	}
	parts := strings.Split(strings.ReplaceAll(tag, "_", "-"), "-")
	if len(parts) > 8 {
		return "", false
	}
	switch parts[0] {
	case "en":
		return English, true
	case "fr":
		return French, true
	case "es":
		return Spanish, true
	case "de":
		return German, true
	case "it":
		return Italian, true
	case "pt":
		return PortugueseBR, true
	case "ru":
		return Russian, true
	case "ja":
		return Japanese, true
	case "ko":
		return Korean, true
	case "zh":
		for _, p := range parts[1:] {
			switch p {
			case "hant", "tw", "hk", "mo":
				return "", false
			case "hans":
				return ChineseCN, true
			}
		}
		return ChineseCN, true
	case "qps":
		return Pseudo, true
	}
	return "", false
}

// Resolve picks the UI language: setting if it names a language (not ""
// or Auto), else the first supported language of osLangs (the pseudo-
// locale is never picked from the OS), else English.
func Resolve(setting string, osLangs []string) Lang {
	if s := strings.TrimSpace(setting); s != "" && s != Auto {
		if l, ok := ParseLang(s); ok {
			return l
		}
	}
	for i, t := range osLangs {
		if i >= 64 {
			break
		}
		if l, ok := ParseLang(t); ok && l != Pseudo {
			return l
		}
	}
	return English
}

// POSIXLanguages reads the locale environment as gettext does for
// messages: LANGUAGE (a colon-separated list) unless the locale is C or
// POSIX, otherwise the first of LC_ALL, LC_MESSAGES, LANG. getenv is
// os.Getenv in the browser and a fake in tests.
func POSIXLanguages(getenv func(string) string) []string {
	loc := ""
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := getenv(k); v != "" {
			loc = v
			break
		}
	}
	if loc == "" || loc == "C" || loc == "POSIX" || strings.HasPrefix(loc, "C.") {
		return nil
	}
	if l := getenv("LANGUAGE"); l != "" {
		return strings.Split(l, ":")
	}
	return []string{loc}
}

var osLangs atomic.Value // []string

// SetOSLanguages records the OS's UI languages (cmd/browser, at start) so
// that choosing Automatic in the settings can resolve them later.
func SetOSLanguages(langs []string) {
	osLangs.Store(append([]string(nil), langs...))
}

// OSLanguages returns what SetOSLanguages recorded.
func OSLanguages() []string {
	l, _ := osLangs.Load().([]string)
	return l
}

// Apply resolves setting against the recorded OS languages and makes the
// result the UI language; it returns it.
func Apply(setting string) Lang {
	l := Resolve(setting, OSLanguages())
	SetLanguage(l)
	return l
}

// SettingOf decodes the profile's PrefKey section (a JSON string; raw may
// be nil): Auto when unset or invalid.
func SettingOf(raw []byte) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return Auto
	}
	if Lang(s).Known() {
		return s
	}
	return Auto
}
