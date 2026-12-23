package spell

import "strings"

// CatalogFile is one downloadable file.
type CatalogFile struct {
	Path   string // relative to CatalogBaseURL
	Size   int64
	SHA256 string // hex
}

// CatalogEntry is one dictionary of the catalog.
type CatalogEntry struct {
	ID      string   // file stem ("en_US", "fr", "de_DE_frami")
	Name    string   // English name of the language
	Locales []string // BCP 47 tags served, primary first
	Aff     CatalogFile
	Dic     CatalogFile
	License string // SPDX expression
}

// Lang returns the entry's primary language tag.
func (e *CatalogEntry) Lang() string { return e.Locales[0] }

// URL returns the download URL of f.
func (f CatalogFile) URL() string { return CatalogBaseURL + f.Path }

// defaultForLanguage picks the dictionary for a bare language tag.
var defaultForLanguage = map[string]string{
	"en": "en_US", "es": "es_ES", "pt": "pt_BR", "de": "de_DE_frami", "sv": "sv_SE",
	"no": "nb_NO", "nb": "nb_NO", "nn": "nn_NO", "ca": "ca", "sr": "sr", "fr": "fr",
}

// CatalogByID returns the entry with the given ID.
func CatalogByID(id string) *CatalogEntry {
	for i := range Catalog {
		if Catalog[i].ID == id {
			return &Catalog[i]
		}
	}
	return nil
}

// CatalogFor returns the best dictionary for a language tag ("fr-CA",
// "pt", "en_GB"): an entry serving the exact tag, else the default
// dictionary of the language, else the first one of the language; nil if
// none.
func CatalogFor(tag string) *CatalogEntry {
	t := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tag), "_", "-"))
	if t == "" {
		return nil
	}
	for i := range Catalog {
		for _, l := range Catalog[i].Locales {
			if strings.ToLower(l) == t {
				return &Catalog[i]
			}
		}
	}
	p := primaryLang(t)
	if id, ok := defaultForLanguage[p]; ok {
		if e := CatalogByID(id); e != nil {
			return e
		}
	}
	for i := range Catalog {
		for _, l := range Catalog[i].Locales {
			if primaryLang(strings.ToLower(l)) == p {
				return &Catalog[i]
			}
		}
	}
	return nil
}

// DefaultLanguages returns the spell-check languages for the user's
// preferred languages (most preferred first): the dictionary of the first
// language the catalog has, as Chromium enables the UI language.
func DefaultLanguages(preferred []string) []string {
	for _, l := range preferred {
		if e := CatalogFor(l); e != nil {
			return []string{e.Lang()}
		}
	}
	return []string{"en-US"}
}
