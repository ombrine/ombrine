package assistant

import "strings"

// Languages offered by "Translate page" (Settings, AI assistant): BCP 47
// tags and English names (the model is asked in English).
var Languages = []struct{ Tag, Name string }{
	{"ar", "Arabic"}, {"bg", "Bulgarian"}, {"ca", "Catalan"}, {"cs", "Czech"}, {"da", "Danish"},
	{"de", "German"}, {"el", "Greek"}, {"en", "English"}, {"es", "Spanish"}, {"et", "Estonian"},
	{"fa", "Persian"}, {"fi", "Finnish"}, {"fr", "French"}, {"he", "Hebrew"}, {"hi", "Hindi"},
	{"hr", "Croatian"}, {"hu", "Hungarian"}, {"id", "Indonesian"}, {"it", "Italian"}, {"ja", "Japanese"},
	{"ko", "Korean"}, {"lt", "Lithuanian"}, {"lv", "Latvian"}, {"ms", "Malay"}, {"nb", "Norwegian"},
	{"nl", "Dutch"}, {"pl", "Polish"}, {"pt", "Portuguese"}, {"pt-BR", "Brazilian Portuguese"},
	{"ro", "Romanian"}, {"ru", "Russian"}, {"sk", "Slovak"}, {"sl", "Slovenian"}, {"sr", "Serbian"},
	{"sv", "Swedish"}, {"th", "Thai"}, {"tr", "Turkish"}, {"uk", "Ukrainian"}, {"vi", "Vietnamese"},
	{"zh-CN", "Simplified Chinese"}, {"zh-TW", "Traditional Chinese"},
}

// LanguageName returns the English name of a language tag ("fr",
// "fr-FR", "zh-Hant-TW"), "" if it is not in Languages.
func LanguageName(tag string) string {
	t := strings.ReplaceAll(strings.TrimSpace(tag), "_", "-")
	if t == "" || len(t) > 35 {
		return ""
	}
	low := strings.ToLower(t)
	for _, l := range Languages {
		if strings.ToLower(l.Tag) == low {
			return l.Name
		}
	}
	base, rest, _ := strings.Cut(low, "-")
	switch base {
	case "zh":
		if strings.Contains(rest, "hant") || strings.Contains(rest, "tw") || strings.Contains(rest, "hk") || strings.Contains(rest, "mo") {
			return "Traditional Chinese"
		}
		return "Simplified Chinese"
	case "pt":
		if strings.Contains(rest, "br") {
			return "Brazilian Portuguese"
		}
	case "no", "nn":
		base = "nb"
	}
	for _, l := range Languages {
		if l.Tag == base {
			return l.Name
		}
	}
	return ""
}
