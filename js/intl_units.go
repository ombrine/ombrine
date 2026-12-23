package js

// Localized unit and currency-name patterns for Intl.NumberFormat
// (style "unit", and currencyDisplay "name").
//
// intl_units.bin uses the container format of intl_displaynames.bin
// (magic "IUN1"). The code entry lists the simple units, the compound
// units with their own patterns and the currencies (records separated by
// \x1e). A locale blob holds: the plural categories, then the unit
// patterns for short/long/narrow (one field per unit and category, unit
// major), the "per" patterns for short/long/narrow (one per denominator
// unit: "{0}/h", "{0} per hour"), the compound patterns that differ from
// composing those two (unit major), and the currency-name patterns (one
// field per currency and category). Patterns contain {0} for the number.
// Diffs are against the parent locale for variants; for a base locale the
// narrow records are diffs against short. The data is what Chromium 156
// (CLDR via ICU) produces through Intl.NumberFormat.

import (
	_ "embed"
	"sort"
	"strings"
	"sync"
)

//go:embed intl_units.bin
var unitsBin string

type unitTable struct {
	cats []string
	unit [3][]string // by display: short, long, narrow
	per  [3][]string
	comp [3][]string
	cur  []string
}

var unitData struct {
	once    sync.Once
	entries map[string]dnEntry
	units   []string // sorted
	comps   []string
	curs    []string
	tables  sync.Map // key -> *unitTable
	mu      sync.Mutex
}

func unitDataInit() {
	codes, entries := parseIntlBin(unitsBin, "IUN1")
	unitData.entries = entries
	recs := strings.Split(codes, "\x1e")
	if len(recs) >= 3 {
		unitData.units = strings.Split(recs[0], "\x1f")
		unitData.comps = strings.Split(recs[1], "\x1f")
		unitData.curs = strings.Split(recs[2], "\x1f")
	}
}

// unitTableFor returns the unit data for a locale data key (see ldata),
// falling back to its language and then to en.
func unitTableFor(key string) *unitTable {
	unitData.once.Do(unitDataInit)
	lang, _, _ := strings.Cut(key, "-")
	for _, k := range []string{key, lang, "en"} {
		if v, ok := unitData.tables.Load(k); ok {
			return v.(*unitTable)
		}
		if _, ok := unitData.entries[k]; ok {
			unitData.mu.Lock()
			t := unitBuild(k, 0)
			unitData.mu.Unlock()
			if t != nil {
				return t
			}
		}
	}
	return nil
}

func unitBuild(key string, depth int) *unitTable {
	if v, ok := unitData.tables.Load(key); ok {
		return v.(*unitTable)
	}
	e, ok := unitData.entries[key]
	if !ok || depth > 4 {
		return nil
	}
	var parent *unitTable
	if e.parent != "" {
		if parent = unitBuild(e.parent, depth+1); parent == nil {
			return nil
		}
	}
	recs := strings.Split(inflateString(e.blob), "\x1e")
	if len(recs) < 11 {
		return nil
	}
	t := &unitTable{}
	if parent != nil {
		t.cats = parent.cats
	} else {
		t.cats = strings.Split(recs[0], "\x1f")
	}
	nc := len(t.cats)
	sizes := [3]int{len(unitData.units) * nc, len(unitData.units), len(unitData.comps) * nc}
	for g := 0; g < 3; g++ {
		for di := 0; di < 3; di++ {
			var ref []string
			switch {
			case parent != nil:
				ref = parent.group(g)[di]
			case di == 2:
				ref = t.group(g)[0]
			}
			t.group(g)[di] = applyDiff(recs[1+g*3+di], ref, sizes[g])
		}
	}
	var ref []string
	if parent != nil {
		ref = parent.cur
	}
	t.cur = applyDiff(recs[10], ref, len(unitData.curs)*nc)
	unitData.tables.Store(key, t)
	return t
}

func (t *unitTable) group(g int) *[3][]string {
	switch g {
	case 0:
		return &t.unit
	case 1:
		return &t.per
	}
	return &t.comp
}

func (t *unitTable) catIndex(cat string) int {
	other := 0
	for i, c := range t.cats {
		if c == cat {
			return i
		}
		if c == "other" {
			other = i
		}
	}
	return other
}

func unitDisplayIndex(display string) int {
	switch display {
	case "long":
		return 1
	case "narrow":
		return 2
	}
	return 0
}

func (t *unitTable) simple(unit string, di, ci int) string {
	units := unitData.units
	i := sort.SearchStrings(units, unit)
	if i < len(units) && units[i] == unit {
		return t.unit[di][i*len(t.cats)+ci]
	}
	return ""
}

// pattern returns the localized pattern ("{0} km") of a unit for a
// display and plural category, or "" if there is none.
func (t *unitTable) pattern(unit, display, cat string) string {
	di, ci := unitDisplayIndex(display), t.catIndex(cat)
	num, den, compound := strings.Cut(unit, "-per-")
	if !compound {
		return t.simple(unit, di, ci)
	}
	for i, c := range unitData.comps {
		if c == unit {
			if p := t.comp[di][i*len(t.cats)+ci]; p != "" {
				return p
			}
			break
		}
	}
	np := t.simple(num, di, ci)
	units := unitData.units
	j := sort.SearchStrings(units, den)
	if np == "" || j >= len(units) || units[j] != den {
		return ""
	}
	per := t.per[di][j]
	if per == "" {
		return ""
	}
	return strings.Replace(per, "{0}", np, 1)
}

// currencyName returns the localized currency-name pattern ("{0} euros")
// for a plural category, or "" if there is none.
func (t *unitTable) currencyName(code, cat string) string {
	for i, c := range unitData.curs {
		if c == code {
			return t.cur[i*len(t.cats)+t.catIndex(cat)]
		}
	}
	return ""
}

func isPatternSpace(r rune) bool { return r == ' ' || r == '\u00a0' || r == '\u202f' }

// affixParts splits a unit-pattern affix into the spacing next to the
// number (a literal) and the rest (typ).
func affixParts(s, typ string, prefix bool) []nfPart {
	if s == "" {
		return nil
	}
	if prefix {
		t := strings.TrimRightFunc(s, isPatternSpace)
		var out []nfPart
		if t != "" {
			out = append(out, nfPart{typ: typ, val: t})
		}
		if len(t) < len(s) {
			out = append(out, nfPart{typ: "literal", val: s[len(t):]})
		}
		return out
	}
	t := strings.TrimLeftFunc(s, isPatternSpace)
	var out []nfPart
	if len(t) < len(s) {
		out = append(out, nfPart{typ: "literal", val: s[:len(s)-len(t)]})
	}
	if t != "" {
		out = append(out, nfPart{typ: typ, val: t})
	}
	return out
}
