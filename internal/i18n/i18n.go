// Package i18n translates the browser's own user interface: the chrome,
// the internal about: pages, error pages, menus and the text mode. Page
// content, Accept-Language and navigator.languages are not its business
// (netload follows the OS locale or -lang for those).
//
// Every user-facing string has a message ID and an English source string,
// both string literals at the call site:
//
//	label := i18n.T("menu.new_tab", "New tab")
//	msg := i18n.T("dl.done", "{name} finished downloading", "name", file)
//	n := i18n.T("tabs.count", "{n, plural, one {# tab} other {# tabs}}", "n", len(tabs))
//
// Arguments are name/value pairs. Placeholders have names, so a
// translation may reorder them. Plurals and selects follow a small subset
// of ICU MessageFormat (format.go): {n, plural, =0 {...} one {...} other
// {...}} with # for the formatted number, and {k, select, a {...} other
// {...}}. Numbers, Bytes, Percent and time.Time arguments are formatted
// for the language (number.go).
//
// The translations live in locales/<lang>/*.json (embedded): one object
// per file mapping each ID to its English source and translation, e.g.
// {"menu.new_tab": {"en": "New tab", "fr": "Nouvel onglet"}}. A missing or
// stale entry (its "en" differs from the source) falls back to English.
// The tests scan the repository for T/M calls and {{T "id" "src"}} in
// templates and check that every catalog is complete and its placeholders
// match.
//
// T evaluates in the current language, so call it when the string is
// shown (paint, page build, menu open), never in package-level variables
// or init: those would stay in the language of process start (English).
// Use M for a message that has to be stored ahead of time.
//
// The current language is process-wide (SetLanguage). The pseudo-locale
// "qps" shows English accented and about 40% longer, to find untranslated
// strings and clipping.
package i18n

import (
	"embed"
	"encoding/json"
	"io/fs"
	"path"
	"strings"
	"sync"
	"sync/atomic"
)

// Lang is a supported UI language. Its value is the catalog directory
// name and the BCP 47 tag ("pt-BR", "zh-CN").
type Lang string

const (
	English Lang = "en"
	French  Lang = "fr"
	Spanish Lang = "es"
	// The machine-translated languages (owner decision 2026-12-24;
	// MachineTranslated reports them).
	German       Lang = "de"
	Italian      Lang = "it"
	PortugueseBR Lang = "pt-BR"
	Russian      Lang = "ru"
	Japanese     Lang = "ja"
	Korean       Lang = "ko"
	ChineseCN    Lang = "zh-CN"
	// Pseudo is the pseudo-locale (qps-ploc): English with accented
	// letters, padded to about 140% and bracketed. Only chosen explicitly.
	Pseudo Lang = "qps"
)

// Languages lists the real languages in the order the settings show them.
var Languages = []Lang{English, French, Spanish, German, Italian, PortugueseBR, Russian, Japanese, Korean, ChineseCN}

var nativeNames = map[Lang]string{
	English: "English", French: "Français", Spanish: "Español", German: "Deutsch", Italian: "Italiano",
	PortugueseBR: "Português do Brasil", Russian: "Русский", Japanese: "日本語", Korean: "한국어",
	ChineseCN: "简体中文", Pseudo: "[Ƥšéûðöļöçåļé]",
}

var englishNames = map[Lang]string{
	English: "English", French: "French", Spanish: "Spanish", German: "German", Italian: "Italian",
	PortugueseBR: "Brazilian Portuguese", Russian: "Russian", Japanese: "Japanese", Korean: "Korean",
	ChineseCN: "Simplified Chinese",
}

// EnglishName is the language's name in English ("French"), or "" for the
// pseudo-locale and unknown languages.
func (l Lang) EnglishName() string { return englishNames[l] }

// Known reports whether l is a supported language (the pseudo-locale
// included).
func (l Lang) Known() bool { _, ok := nativeNames[l]; return ok }

// NativeName is the language's name in itself ("Français").
func (l Lang) NativeName() string {
	if n, ok := nativeNames[l]; ok {
		return n
	}
	return string(l)
}

// MachineTranslated reports whether l's catalog was machine translated
// and not reviewed by a native speaker. English is
// the source; French and Spanish are reviewed.
func (l Lang) MachineTranslated() bool {
	switch l {
	case English, French, Spanish, Pseudo:
		return false
	}
	return l.Known()
}

// Tag is the language's BCP 47 tag for the lang attribute of internal
// pages ("qps-ploc" for the pseudo-locale).
func (l Lang) Tag() string {
	if l == Pseudo {
		return "qps-ploc"
	}
	if l == "" {
		return "en"
	}
	return string(l)
}

var cur atomic.Value // Lang

// Current returns the UI language (English until SetLanguage).
func Current() Lang {
	if l, ok := cur.Load().(Lang); ok {
		return l
	}
	return English
}

// SetLanguage switches the UI language for the whole process. Unknown
// values select English. Strings already built stay as they are; the
// chrome repaints and internal pages rebuild in the new language.
func SetLanguage(l Lang) {
	if !l.Known() {
		l = English
	}
	cur.Store(l)
	gen.Add(1)
}

var gen atomic.Uint64

// Generation changes whenever SetLanguage is called: callers that cache
// translated strings compare it to know when to rebuild.
func Generation() uint64 { return gen.Load() }

// T returns the message id in the current language, with args (name,
// value pairs) substituted. src is the English source; it is used when
// the language has no (current) translation. id and src must be string
// literals (the catalog tests find them in the source).
func T(id, src string, args ...any) string {
	return TL(Current(), id, src, args...)
}

// TL is T in language l.
func TL(l Lang, id, src string, args ...any) string {
	text := src
	switch l {
	case English, "":
	case Pseudo:
		return pseudoMessage(src).render(l, args)
	default:
		if tr, ok := lookup(l, id, src); ok {
			text = tr
		}
	}
	if len(args) == 0 && strings.IndexByte(text, '{') < 0 {
		return text
	}
	return parsed(l, text).render(l, args)
}

// Msg is a message stored ahead of time and translated when shown.
type Msg struct{ ID, Src string }

// M returns a lazily translated message: call its String or T method
// when the text is shown. id and src must be string literals.
func M(id, src string) Msg { return Msg{id, src} }

// String returns the message in the current language.
func (m Msg) String() string { return T(m.ID, m.Src) }

// T returns the message in the current language with args.
func (m Msg) T(args ...any) string { return T(m.ID, m.Src, args...) }

// IsZero reports whether m is the zero Msg.
func (m Msg) IsZero() bool { return m.ID == "" && m.Src == "" }

// Has reports whether l has a current translation of id (English always
// has its source).
func Has(l Lang, id, src string) bool {
	if l == English || l == Pseudo {
		return true
	}
	_, ok := lookup(l, id, src)
	return ok
}

// Source looks up a translation by its English source text, for strings
// that reach the UI from code that cannot carry an ID (registered
// settings section titles, group names). The first catalog entry with
// that source wins; src itself if there is none.
func Source(src string) string {
	l := Current()
	switch l {
	case English, "":
		return src
	case Pseudo:
		return pseudoMessage(src).render(l, nil)
	}
	c := catalogFor(l)
	if tr, ok := c.bySrc[src]; ok {
		return tr
	}
	return src
}

//go:embed locales
var localeFS embed.FS

// Entry is one catalog entry: the English source it translates and the
// translation.
type Entry struct {
	Src, Text string
	File      string // the file it came from (locales/fr/ui.json)
}

type catalog struct {
	entries map[string]Entry
	bySrc   map[string]string
	errs    []string // load problems (the tests report them)
}

var catalogs sync.Map // Lang → *catalog

func catalogFor(l Lang) *catalog {
	if c, ok := catalogs.Load(l); ok {
		return c.(*catalog)
	}
	c, _ := catalogs.LoadOrStore(l, loadCatalog(localeFS, l))
	return c.(*catalog)
}

const maxCatalogFile = 4 << 20

func loadCatalog(fsys fs.FS, l Lang) *catalog {
	c := &catalog{entries: map[string]Entry{}, bySrc: map[string]string{}}
	dir := path.Join("locales", string(l))
	files, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return c
	}
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		name := path.Join(dir, f.Name())
		data, err := fs.ReadFile(fsys, name)
		if err != nil || len(data) > maxCatalogFile {
			c.errs = append(c.errs, name+": unreadable or too large")
			continue
		}
		var raw map[string]map[string]string
		if err := json.Unmarshal(data, &raw); err != nil {
			c.errs = append(c.errs, name+": "+err.Error())
			continue
		}
		for id, e := range raw {
			src, tr := e["en"], e[string(l)]
			if tr == "" {
				continue // not translated yet
			}
			if old, dup := c.entries[id]; dup {
				c.errs = append(c.errs, name+": "+id+" already in "+old.File)
				continue
			}
			tr = typography(l, tr)
			c.entries[id] = Entry{Src: src, Text: tr, File: name}
			if _, ok := c.bySrc[src]; !ok {
				c.bySrc[src] = tr
			}
		}
	}
	return c
}

// lookup returns l's translation of id if its recorded English source is
// src (a changed source makes the translation stale: English is shown
// until the catalog is updated).
func lookup(l Lang, id, src string) (string, bool) {
	e, ok := catalogFor(l).entries[id]
	if !ok || e.Src != src {
		return "", false
	}
	return e.Text, true
}

// Catalog returns l's loaded entries and load errors (for tests and
// tools).
func Catalog(l Lang) (map[string]Entry, []string) {
	c := catalogFor(l)
	return c.entries, c.errs
}

// typography applies the language's spacing rules to a translation, so
// translators can type plain spaces: in French a no-break space before :
// and inside « », a narrow no-break space before ; ! ? (as Firefox and
// the Imprimerie nationale rules).
func typography(l Lang, s string) string {
	if l != French {
		return s
	}
	if !strings.ContainsAny(s, ":;!?«»") {
		return s
	}
	var b strings.Builder
	r := []rune(s)
	for i, c := range r {
		if c == ' ' {
			next, prev := rune(0), rune(0)
			if i+1 < len(r) {
				next = r[i+1]
			}
			if i > 0 {
				prev = r[i-1]
			}
			switch {
			case next == ':' || next == '»' || prev == '«':
				c = '\u00a0'
			case next == ';' || next == '!' || next == '?':
				c = '\u202f'
			}
		}
		b.WriteRune(c)
	}
	return b.String()
}
