package ui

import (
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"browser/assistant"
	"browser/internal/i18n"
)

// Language names in the UI language, for the translate bar and popup
// (assistant.Languages) and the spelling dictionaries (spell.Catalog).
// The English names stay what the assistant puts in its prompts
// (assistant.LanguageName) and what comparisons with a run's target use;
// these are only for showing. The names come from CLDR through a table
// generated per UI language (langnames_table.go, langnames_gen.go).

var langNames struct {
	sync.Mutex
	m map[i18n.Lang]map[string]string
}

// langNameIn looks key up in l's table ("" if absent).
func langNameIn(l i18n.Lang, key string) string {
	if l == i18n.English || l == "" {
		return ""
	}
	langNames.Lock()
	defer langNames.Unlock()
	t, ok := langNames.m[l]
	if !ok {
		t = map[string]string{}
		for _, line := range strings.Split(langNameData[l], "\n") {
			if k, v, ok := strings.Cut(line, "\t"); ok {
				t[k] = v
			}
		}
		if langNames.m == nil {
			langNames.m = map[i18n.Lang]map[string]string{}
		}
		langNames.m[l] = t
	}
	return t[key]
}

// langName names a translate language tag in the UI language as used
// inside a sentence (French and Spanish write it in lower case:
// "Traduire cette page en anglais"); "" when assistant.LanguageName has
// no name for it.
func langName(tag string) string {
	en := assistant.LanguageName(tag)
	if en == "" {
		return ""
	}
	if n := langNameIn(i18n.Current(), assistant.LanguageTag(tag)); n != "" {
		return n
	}
	return en
}

// langLabel is langName as a label on its own (a menu row, a list
// option): with a capital letter.
func langLabel(tag string) string { return capitalFirst(langName(tag)) }

// spellLangLabel names a spelling dictionary (spell.CatalogEntry ID) in
// the UI language as a label on its own; english is its catalog name,
// shown when the table has none.
func spellLangLabel(id, english string) string {
	if n := langNameIn(i18n.Current(), "spell:"+id); n != "" {
		return capitalFirst(n)
	}
	return english
}

// capitalFirst upper-cases the first letter of s.
func capitalFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 || !unicode.IsLower(r) {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// langNameOfEnglish is langName for a language given by its English name
// (an assistant.Languages Name, as runs keep it for the prompt); other
// text is returned as it is.
func langNameOfEnglish(en string) string {
	for _, l := range assistant.Languages {
		if l.Name == en {
			return langName(l.Tag)
		}
	}
	return en
}
