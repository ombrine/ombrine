package i18n

// Funcs returns the template functions of internal pages (pass it to
// html/template's Funcs before Parse; clones inherit it):
//
//	{{T "settings.theme" "Theme"}}
//	{{T "settings.sites_n" "{n, plural, one {# site} other {# sites}}" "n" .Count}}
//	{{Lang}} (the lang attribute: "fr")
//
// html/template escapes the result for its context (text, attribute,
// JavaScript string), so messages hold plain text, never markup.
func Funcs() map[string]any {
	return map[string]any{
		"T":    T,
		"Lang": func() string { return Current().Tag() },
	}
}
