package assistant

import "strings"

// In-page translation choices stored in Settings: "Always translate
// <language>" (opt-in; page text of such pages is then sent without a
// click, never in private windows) and "Never translate this site".

const maxTranslateChoices = 100

// LanguageBase is the lowercase primary subtag of a language tag ("fr"
// for "fr-CA"; Norwegian variants read as "nb").
func LanguageBase(tag string) string {
	b, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(tag), "_", "-"), "-")
	b = strings.ToLower(b)
	switch b {
	case "no", "nn":
		return "nb"
	}
	if len(b) < 2 || len(b) > 3 {
		return ""
	}
	for i := 0; i < len(b); i++ {
		if b[i] < 'a' || b[i] > 'z' {
			return ""
		}
	}
	return b
}

// AlwaysTranslates reports whether pages in language tag are translated
// without asking.
func (s *Settings) AlwaysTranslates(tag string) bool {
	b := LanguageBase(tag)
	for _, l := range s.TranslateAlways {
		if b != "" && l == b {
			return true
		}
	}
	return false
}

// SetAlwaysTranslate adds or removes language tag from the languages
// translated without asking.
func (s *Settings) SetAlwaysTranslate(tag string, on bool) {
	b := LanguageBase(tag)
	if b == "" {
		return
	}
	var out []string
	for _, l := range s.TranslateAlways {
		if l != b {
			out = append(out, l)
		}
	}
	if on {
		out = append(out, b)
	}
	s.TranslateAlways = out
	s.normalizeTranslate()
}

// TranslateSite is the key a site is remembered by for "Never translate
// this site": its lowercase host without a leading "www." ("" if none).
func TranslateSite(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "www."), ".")
	if h == "" || len(h) > 253 {
		return ""
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '[' || c == ']' || c == ':') {
			return ""
		}
	}
	return h
}

// NeverTranslates reports whether the user chose never to translate site
// (a TranslateSite key) or a site it is a subdomain of.
func (s *Settings) NeverTranslates(site string) bool {
	site = TranslateSite(site)
	if site == "" {
		return false
	}
	for _, n := range s.TranslateNever {
		if site == n || strings.HasSuffix(site, "."+n) {
			return true
		}
	}
	return false
}

// SetNeverTranslate adds or removes site from the sites never translated.
func (s *Settings) SetNeverTranslate(site string, on bool) {
	site = TranslateSite(site)
	if site == "" {
		return
	}
	var out []string
	for _, n := range s.TranslateNever {
		if n != site {
			out = append(out, n)
		}
	}
	if on {
		out = append(out, site)
	}
	s.TranslateNever = out
	s.normalizeTranslate()
}

// normalizeTranslate drops invalid and duplicate choices, keeping at most
// maxTranslateChoices of each (the newest).
func (s *Settings) normalizeTranslate() {
	clean := func(in []string, f func(string) string) []string {
		var out []string
		seen := map[string]bool{}
		for i := len(in) - 1; i >= 0 && len(out) < maxTranslateChoices; i-- {
			if v := f(in[i]); v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out
	}
	s.TranslateAlways = clean(s.TranslateAlways, LanguageBase)
	s.TranslateNever = clean(s.TranslateNever, TranslateSite)
	s.TranslateRecent = clean(s.TranslateRecent, LanguageTag)
	if len(s.TranslateRecent) > maxTranslateRecent {
		s.TranslateRecent = s.TranslateRecent[len(s.TranslateRecent)-maxTranslateRecent:]
	}
}

// maxTranslateRecent bounds TranslateRecent.
const maxTranslateRecent = 8

// LanguageTag returns the Languages tag for tag ("fr-FR" -> "fr",
// "zh-Hant" -> "zh-TW"), "" if the language is not offered.
func LanguageTag(tag string) string {
	n := LanguageName(tag)
	if n == "" {
		return ""
	}
	for _, l := range Languages {
		if l.Name == n {
			return l.Tag
		}
	}
	return ""
}

// SetTranslateTarget makes tag the translation language (TranslateTo)
// and remembers it in TranslateRecent.
func (s *Settings) SetTranslateTarget(tag string) {
	t := LanguageTag(tag)
	if t == "" {
		return
	}
	s.TranslateTo = t
	s.TranslateRecent = append(s.TranslateRecent, t)
	s.normalizeTranslate()
}
