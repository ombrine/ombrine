package js

// Localized data for Intl.DisplayNames.
//
// intl_displaynames.bin holds the language, dialect, region, script,
// currency, calendar and date-field names (long/short/narrow) and the
// locale display pattern of the locales in dnLocales. The names are CLDR
// data as Chromium 156 (ICU 7x) reports them through Intl.DisplayNames, so
// results match that engine, including its trimmed language list. The
// generator is a page that dumps those names from Chromium plus a script
// that packs them (see the Intl section of TODO.md).
//
// Format: "IDN1", then entries of uvarint-length-prefixed (name, parent,
// raw-DEFLATE blob). The first entry (name "") lists the codes: records
// separated by \x1e (one per dnType), codes sorted and separated by \x1f.
// A locale blob holds 7 types x 3 styles records (one field per code, in
// code order) plus the pattern record ("{0} ({1})" \x1f separator). Each
// record is a diff against a reference: "" means the reference value,
// \x18 means no name; missing trailing fields are "". The reference is
// the parent locale's record for variants; for a base locale it is "no
// name" for long, long for short and short for narrow. Blobs are inflated
// on first use and cached for the life of the process (shared, read-only).

import (
	"bytes"
	"compress/flate"
	_ "embed"
	"encoding/binary"
	"io"
	"sort"
	"strings"
	"sync"
)

//go:embed intl_displaynames.bin
var dnBin string

const (
	dnLanguage = iota
	dnDialect
	dnRegion
	dnScript
	dnCurrency
	dnCalendar
	dnField
	dnTypes
)

const dnAbsent = "\x18"

type dnEntry struct {
	parent string
	blob   string // raw DEFLATE
}

// dnTable is the resolved data of one locale: names[type*3+style][code
// index] ("" = no name).
type dnTable struct {
	names   [dnTypes * 3][]string
	pattern string // "{0} ({1})"
	sep     string // between subtag names
}

var dn struct {
	once    sync.Once
	entries map[string]dnEntry
	codes   [dnTypes][]string
	tables  sync.Map // locale key -> *dnTable
	mu      sync.Mutex
}

func inflateString(s string) string {
	b, err := io.ReadAll(io.LimitReader(flate.NewReader(strings.NewReader(s)), 1<<22))
	if err != nil {
		return ""
	}
	return string(b)
}

// parseIntlBin splits a generated container (see the file comment) into
// its inflated code list and its locale entries.
func parseIntlBin(s, magic string) (string, map[string]dnEntry) {
	entries := map[string]dnEntry{}
	if !strings.HasPrefix(s, magic) {
		return "", entries
	}
	r := bytes.NewReader([]byte(s[len(magic):]))
	str := func() (string, bool) {
		n, err := binary.ReadUvarint(r)
		if err != nil || n > uint64(r.Len()) {
			return "", false
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", false
		}
		return string(b), true
	}
	codes := ""
	first := true
	for r.Len() > 0 {
		name, ok1 := str()
		parent, ok2 := str()
		blob, ok3 := str()
		if !ok1 || !ok2 || !ok3 {
			break
		}
		if first {
			first = false
			codes = inflateString(blob)
			continue
		}
		entries[name] = dnEntry{parent: parent, blob: blob}
	}
	return codes, entries
}

func dnInit() {
	codes, entries := parseIntlBin(dnBin, "IDN1")
	dn.entries = entries
	for i, rec := range strings.Split(codes, "\x1e") {
		if i < dnTypes {
			dn.codes[i] = strings.Split(rec, "\x1f")
		}
	}
}

// applyDiff decodes one diff-encoded record (see the file comment)
// against ref into n values.
func applyDiff(rec string, ref []string, n int) []string {
	var diff []string
	if rec != "" {
		diff = strings.Split(rec, "\x1f")
	}
	vals := make([]string, n)
	for j := 0; j < n; j++ {
		if j < len(ref) {
			vals[j] = ref[j]
		}
		if j < len(diff) {
			switch diff[j] {
			case "":
			case dnAbsent:
				vals[j] = ""
			default:
				vals[j] = diff[j]
			}
		}
	}
	return vals
}

// dnTableFor returns the resolved table of a dnLocaleKey result.
func dnTableFor(key string) *dnTable {
	dn.once.Do(dnInit)
	if v, ok := dn.tables.Load(key); ok {
		return v.(*dnTable)
	}
	dn.mu.Lock()
	defer dn.mu.Unlock()
	return dnBuild(key, 0)
}

func dnBuild(key string, depth int) *dnTable {
	if v, ok := dn.tables.Load(key); ok {
		return v.(*dnTable)
	}
	e, ok := dn.entries[key]
	if !ok || depth > 4 {
		return nil
	}
	var parent *dnTable
	if e.parent != "" {
		parent = dnBuild(e.parent, depth+1)
	}
	recs := strings.Split(inflateString(e.blob), "\x1e")
	t := &dnTable{}
	for ty := 0; ty < dnTypes; ty++ {
		n := len(dn.codes[ty])
		for st := 0; st < 3; st++ {
			i := ty*3 + st
			var ref []string
			switch {
			case parent != nil:
				ref = parent.names[i]
			case st > 0:
				ref = t.names[i-1]
			}
			rec := ""
			if i < len(recs) {
				rec = recs[i]
			}
			vals := applyDiff(rec, ref, n)
			t.names[i] = vals
		}
	}
	t.pattern, t.sep = "{0} ({1})", ", "
	if parent != nil {
		t.pattern, t.sep = parent.pattern, parent.sep
	}
	if len(recs) > dnTypes*3 {
		if p, s, ok := strings.Cut(recs[dnTypes*3], "\x1f"); ok {
			t.pattern, t.sep = p, s
		}
	}
	dn.tables.Store(key, t)
	return t
}

func dnStyleIndex(style string) int {
	switch style {
	case "short":
		return 1
	case "narrow":
		return 2
	}
	return 0
}

// name returns the name of a code ("" if none).
func (t *dnTable) name(ty int, style string, code string) string {
	codes := dn.codes[ty]
	i := sort.SearchStrings(codes, code)
	if i < len(codes) && codes[i] == code {
		return t.names[ty*3+dnStyleIndex(style)][i]
	}
	return ""
}

// dnLocaleKey maps a requested base tag (no extensions) to the key of the
// DisplayNames data to use, or "" if there is none.
func dnLocaleKey(base string) string {
	dn.once.Do(dnInit)
	parts := strings.Split(base, "-")
	lang := strings.ToLower(parts[0])
	script, region := "", ""
	for _, p := range parts[1:] {
		if len(p) == 4 && isAlpha(p) && script == "" && region == "" {
			script = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
		} else if (len(p) == 2 && isAlpha(p) || len(p) == 3 && isDigits(p)) && region == "" {
			region = strings.ToUpper(p)
		} else {
			break
		}
	}
	key := lang
	switch lang {
	case "zh":
		switch {
		case region == "HK" || region == "MO":
			key = "zh-HK"
		case script == "Hant" || region == "TW" && script != "Hans":
			key = "zh-Hant"
		}
	case "pt":
		if region != "" && region != "BR" {
			key = "pt-PT"
		}
	case "en":
		switch region {
		case "", "US", "AS", "GU", "MP", "PR", "UM", "VI":
		case "AU", "CA", "IN":
			key = "en-" + region
		default:
			key = "en-GB"
		}
	case "es":
		switch region {
		case "", "ES", "EA", "IC", "GQ":
		case "MX":
			key = "es-MX"
		default:
			key = "es-419"
		}
	case "fr":
		if region == "CA" {
			key = "fr-CA"
		}
	case "de":
		if region == "CH" || region == "LI" {
			key = "de-CH"
		}
	case "no":
		key = "nb"
	}
	if _, ok := dn.entries[key]; ok {
		return key
	}
	if _, ok := dn.entries[lang]; ok {
		return lang
	}
	return ""
}

// dnBracket replaces the pattern's parentheses inside a component name,
// like ICU does ("Congo (DRC)" -> "Congo [DRC]").
func dnBracket(s string) string {
	if !strings.ContainsAny(s, "()（）") {
		return s
	}
	return strings.NewReplacer("(", "[", ")", "]", "（", "［", "）", "］").Replace(s)
}

// languageName implements the language type of DisplayNames.prototype.of
// for a canonical tag (no extensions). ok is false when fallback is
// "none" and some part has no name.
func (t *dnTable) languageName(tag, style string, dialect, codeFallback bool) (string, bool) {
	parts := strings.Split(tag, "-")
	lang := parts[0]
	script, region := "", ""
	var variants []string
	for _, p := range parts[1:] {
		switch {
		case len(p) == 4 && isAlpha(p) && script == "" && region == "" && variants == nil:
			script = p
		case (len(p) == 2 && isAlpha(p) || len(p) == 3 && isDigits(p)) && region == "" && variants == nil:
			region = p
		default:
			variants = append(variants, strings.ToUpper(p))
		}
	}
	name := ""
	usedScript, usedRegion := false, false
	if dialect {
		try := func(key string) bool {
			if n := t.name(dnDialect, style, key); n != "" {
				name = n
				return true
			}
			return false
		}
		switch {
		case script != "" && region != "":
			if try(lang + "-" + script + "-" + region) {
				usedScript, usedRegion = true, true
			}
		case script != "":
			usedScript = try(lang + "-" + script)
		case region != "":
			usedRegion = try(lang + "-" + region)
		}
	}
	if name == "" {
		name = t.name(dnLanguage, style, lang)
		if name == "" {
			if !codeFallback {
				return "", false
			}
			name = lang
		}
	}
	var extra []string
	if script != "" && !usedScript {
		n := t.name(dnScript, style, script)
		if n == "" {
			if !codeFallback {
				return "", false
			}
			n = script
		}
		extra = append(extra, n)
	}
	if region != "" && !usedRegion {
		n := t.name(dnRegion, style, region)
		if n == "" {
			if !codeFallback {
				return "", false
			}
			n = region
		}
		extra = append(extra, n)
	}
	if len(variants) > 0 {
		if !codeFallback {
			return "", false
		}
		extra = append(extra, strings.Join(variants, "_")) // like ICU
	}
	if len(extra) == 0 {
		return name, true
	}
	for i := range extra {
		extra[i] = dnBracket(extra[i])
	}
	return strings.Replace(strings.Replace(t.pattern, "{0}", name, 1), "{1}", strings.Join(extra, t.sep), 1), true
}

// isUnicodeLanguageID reports whether a canonical tag is a
// unicode_language_id (no extlang or extensions), as DisplayNames requires.
func isUnicodeLanguageID(tag string) bool {
	parts := strings.Split(tag, "-")
	if len(parts[0]) < 2 || len(parts[0]) > 8 || len(parts[0]) == 4 {
		return false
	}
	state := 0 // 0: after language, 1: after script, 2: after region, 3: variants
	for _, p := range parts[1:] {
		switch {
		case state < 1 && len(p) == 4 && isAlpha(p):
			state = 1
		case state < 2 && (len(p) == 2 && isAlpha(p) || len(p) == 3 && isDigits(p)):
			state = 2
		case len(p) >= 5 && len(p) <= 8 || len(p) == 4 && p[0] >= '0' && p[0] <= '9':
			state = 3
		default:
			return false
		}
	}
	return true
}
