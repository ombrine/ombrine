package netload

import (
	"os"
	"strconv"
	"strings"
	"sync"
)

// Preferred languages (navigator.language(s), Accept-Language).
//
// Chromium derives both from the user's UI locale: a French Linux session
// (LANG=fr_FR.UTF-8) gets navigator.languages ["fr-FR", "fr", "en-US",
// "en"] and "Accept-Language: fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7". Sites
// pick the page language and currency from these, so a hard-coded en-US
// serves English/USD to everyone. The OS locale is read once: LANGUAGE,
// LC_ALL, LC_MESSAGES and LANG on Unix (glib's order, which Chromium uses);
// the user default locale name on Windows (locale_windows.go). A platform
// backend that knows better (macOS GUI apps get no LANG) can install its
// own list with SetSystemLanguages before the first page loads.

// maxLanguages caps the preferred-language list (LANGUAGE is a free-form
// colon list).
const maxLanguages = 8

var (
	sysLangMu   sync.Mutex
	sysLangs    []string
	sysLangInit bool
)

// SystemLanguages returns the user's preferred languages as BCP 47 tags,
// most preferred first, always at least one ("en-US" when the OS locale is
// unset, C or POSIX). The slice is shared: don't modify it.
func SystemLanguages() []string {
	sysLangMu.Lock()
	defer sysLangMu.Unlock()
	if !sysLangInit {
		sysLangInit = true
		sysLangs = ExpandLanguages(osLanguages())
	}
	return sysLangs
}

// SetSystemLanguages replaces the OS-derived language list (BCP 47 tags or
// POSIX locale names, most preferred first). Invalid entries are dropped;
// an empty result means en-US.
func SetSystemLanguages(tags []string) {
	l := ExpandLanguages(tags)
	sysLangMu.Lock()
	sysLangs, sysLangInit = l, true
	sysLangMu.Unlock()
}

// unixLanguages reads the POSIX locale environment the way glib's
// g_get_language_names does: LANGUAGE (a colon-separated priority list)
// wins unless the locale itself is C/POSIX; otherwise the first of LC_ALL,
// LC_MESSAGES, LANG.
func unixLanguages(getenv func(string) string) []string {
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

func envLanguages() []string { return unixLanguages(os.Getenv) }

// LanguageTag converts a POSIX locale name ("fr_FR.UTF-8@euro") or a BCP 47
// tag to a canonically cased BCP 47 tag ("fr-FR"); "" if it is not one.
func LanguageTag(s string) string {
	if i := strings.IndexAny(s, ".@"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(strings.TrimSpace(s), "_", "-")
	if s == "" || len(s) > 35 {
		return ""
	}
	parts := strings.Split(s, "-")
	for i, p := range parts {
		if len(p) == 0 || len(p) > 8 {
			return ""
		}
		for j := 0; j < len(p); j++ {
			c := p[j]
			alpha := c|0x20 >= 'a' && c|0x20 <= 'z'
			if !alpha && (i == 0 || c < '0' || c > '9') {
				return ""
			}
		}
		switch {
		case i == 0:
			if len(p) < 2 || len(p) > 3 {
				return "" // C, POSIX, private-use: not a language
			}
			parts[i] = strings.ToLower(p)
		case len(p) == 2:
			parts[i] = strings.ToUpper(p) // region
		case len(p) == 4 && i == 1:
			parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:]) // script
		default:
			parts[i] = strings.ToLower(p)
		}
	}
	return strings.Join(parts, "-")
}

// ExpandLanguages turns locale names into Chromium's preferred-language
// list: each tag followed by its base language, then "en-US", "en" as the
// final fallback unless English is already listed. Empty input gives
// ["en-US", "en"].
func ExpandLanguages(in []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(t string) {
		if t != "" && !seen[t] && len(out) < maxLanguages {
			seen[t] = true
			out = append(out, t)
		}
	}
	for i, s := range in {
		if i >= 4*maxLanguages {
			break
		}
		t := LanguageTag(s)
		if t == "" {
			continue
		}
		add(t)
		if base, _, ok := strings.Cut(t, "-"); ok {
			add(base)
		}
	}
	if !seen["en"] {
		add("en-US")
		add("en")
	}
	return out
}

// AcceptLanguageOf formats a preferred-language list as Chromium's
// Accept-Language header: q decreasing by 0.1 per entry, at least 0.1.
func AcceptLanguageOf(langs []string) string {
	var b strings.Builder
	for i, l := range langs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l)
		if i > 0 {
			q := 10 - i
			if q < 1 {
				q = 1
			}
			b.WriteString(";q=0." + strconv.Itoa(q))
		}
	}
	return b.String()
}

// LanguagesOf parses an Accept-Language value back into a language list
// (q-values dropped, order kept).
func LanguagesOf(acceptLanguage string) []string {
	var out []string
	for _, part := range strings.Split(acceptLanguage, ",") {
		tag, _, _ := strings.Cut(part, ";")
		if t := LanguageTag(tag); t != "" && len(out) < maxLanguages {
			out = append(out, t)
		}
	}
	return out
}

// Languages returns this loader's preferred languages: parsed from
// AcceptLanguage when set, else SystemLanguages().
func (l *Loader) Languages() []string {
	if l.AcceptLanguage != "" {
		if out := LanguagesOf(l.AcceptLanguage); len(out) > 0 {
			return out
		}
	}
	return SystemLanguages()
}

func (l *Loader) acceptLanguage() string {
	if l.AcceptLanguage != "" {
		return l.AcceptLanguage
	}
	return AcceptLanguageOf(SystemLanguages())
}
