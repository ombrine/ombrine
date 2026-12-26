package text

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomedium"
	"golang.org/x/image/font/gofont/gomediumitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/gomonobolditalic"
	"golang.org/x/image/font/gofont/gomonoitalic"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/gofont/gosmallcaps"
	"golang.org/x/image/font/gofont/gosmallcapsitalic"

	"browser/gfx"
	"browser/gfx/text/sfnt"
	"browser/gfx/text/woff"
)

// faceEntry is one indexed face (embedded, system or web).
type faceEntry struct {
	family     string // display family name
	key        string // normalized family key
	weight     int
	wmax       int // weight range max (web fonts may declare ranges)
	style      Style
	stretch    int
	smax       int
	path       string
	index      int
	data       []byte     // in-memory font (embedded/web)
	size       int64      // file size, or the sfnt length at off
	off        int64      // start of the sfnt within the file (.dfont resources)
	extract    bool       // collection member: loaded as a standalone sfnt
	cover      runeRanges // nil = not loaded yet
	coverOK    bool
	unicode    runeRanges // CSS unicode-range restriction (web fonts)
	origin     int        // 0 embedded, 1 system, 2 web
	seq        int
	face       *sfntFace
	loadErr    error
	metaInfo   fontMeta
	localNames []string   // normalized localized Full/PostScript names (local())
	vax        *entryAxes // variable-font axes (variable.go); nil if static
	web        *webState  // lazily loaded web face (webfont.go); nil otherwise
}

// FontDB indexes font faces and implements CSS font matching. It is safe
// for concurrent use.
type FontDB struct {
	mu       sync.Mutex
	entries  []*faceEntry
	byKey    map[string][]*faceEntry
	scanned  bool
	dirs     []string
	system   bool
	coverIdx bool // coverage of all system fonts loaded
	fallback map[fallbackKey]*faceEntry
	plat     *platformFonts        // generic/alias/fallback family tables of the OS
	byFile   map[string]*faceEntry // "base name#index" -> first face (plat.fileRefs only)
	seq      int
	gen      uint64 // bumped whenever faces are added (see Generation)
	// parent is set for document databases (NewDocumentDB): system and
	// embedded faces come from it, entries holds only web fonts
	parent *FontDB
	// DefaultFamily is used when no family in a list matches (CSS UA default).
	DefaultFamily string

	attach sync.Map // per-database values of other packages (Attached)

	cell [4]*CellFace // text mode (cellface.go): Match returns these
}

// Attached returns the value stored in db under key, storing mk() first
// if there is none. Other packages keep their per-database caches here
// (layout's matched-font cache): a global cache keyed by a document
// database would keep that document's web fonts, and through their load
// callbacks the whole page, alive after the page closed.
func (db *FontDB) Attached(key any, mk func() any) any {
	if v, ok := db.attach.Load(key); ok {
		return v
	}
	v, _ := db.attach.LoadOrStore(key, mk())
	return v
}

type fallbackKey struct {
	r      rune
	weight int
	style  Style
	lang   byte // CJK language preference ('j', 'k', 't', 's', or 0)
}

// Generic family preferences (first available wins). These are the Linux
// tables and follow Chromium on Linux: its default fonts are "Times New
// Roman" (serif), "Arial" (sans-serif) and "Monospace", resolved through
// fontconfig, which accepts only metric-compatible replacements (Liberation,
// Tinos/Arimo/Cousine) for the first two; monospace and system-ui take
// fontconfig's default preference order (DejaVu first). A generic family
// with no available font is skipped like any other unavailable family
// (cursive → "Comic Sans MS", fantasy → "Impact": when absent, the next
// family in the list or the UA default is used). platformFontsFor
// (fontdisco.go) puts the native fonts of Windows and macOS in front.
var genericFamilies = map[string][]string{
	"serif":      {"Liberation Serif", "Tinos", "Times New Roman", "DejaVu Serif", "Noto Serif", "FreeSerif", "Nimbus Roman", "Go"},
	"sans-serif": {"Liberation Sans", "Arimo", "Arial", "DejaVu Sans", "Noto Sans", "FreeSans", "Nimbus Sans", "Go"},
	"monospace":  {"DejaVu Sans Mono", "Liberation Mono", "Noto Sans Mono", "FreeMono", "Cousine", "Courier New", "Nimbus Mono PS", "Go Mono"},
	"cursive":    {"Comic Sans MS"},
	"fantasy":    {"Impact"},
	"system-ui":  {"DejaVu Sans", "Noto Sans", "Liberation Sans", "Go"},
	"math":       {"Latin Modern Math", "STIX Two Math", "DejaVu Math TeX Gyre", "Noto Sans Math"},
	"emoji":      {"Noto Color Emoji", "Noto Emoji", "Symbola"},
	"fangsong":   {"Noto Serif CJK SC", "AR PL UMing CN"},
}

// Metric-compatible replacements, applied (in both directions) when the
// named family is not installed, as fontconfig's strong "same" bindings
// and Skia's font equivalence classes do for Chromium. Other missing
// families are NOT aliased: they are skipped so that the next family of
// the list is tried.
var familyAliases = map[string][]string{
	"arial":            {"Liberation Sans", "Arimo"},
	"helvetica":        {"Liberation Sans", "Arimo"},
	"arimo":            {"Liberation Sans", "Arial"},
	"liberation sans":  {"Arimo", "Arial"},
	"times new roman":  {"Liberation Serif", "Tinos"},
	"times":            {"Liberation Serif", "Tinos"},
	"tinos":            {"Liberation Serif", "Times New Roman"},
	"liberation serif": {"Tinos", "Times New Roman"},
	"courier new":      {"Liberation Mono", "Cousine"},
	"courier":          {"Liberation Mono", "Cousine"},
	"cousine":          {"Liberation Mono", "Courier New"},
	"liberation mono":  {"Cousine", "Courier New"},
	"cambria":          {"Caladea"},
	"caladea":          {"Cambria"},
	"calibri":          {"Carlito"},
	"carlito":          {"Calibri"},
}

// Fonts tried (in order) for characters no listed family supports.
var fallbackFamilies = []string{
	"DejaVu Sans", "Noto Sans", "Noto Sans CJK SC", "Noto Sans CJK JP", "Noto Sans CJK KR", "Noto Sans CJK TC",
	"Noto Serif CJK SC", "WenQuanYi Zen Hei", "Droid Sans Fallback", "AR PL UMing CN",
	"Noto Sans Symbols", "Noto Sans Symbols2", "Noto Sans Math", "Noto Emoji", "Symbola",
	"FreeSerif", "FreeSans", "DejaVu Serif", "Liberation Sans",
	// last resort for pictographs no outline font covers; clusters with
	// emoji presentation pick the color font first (shaping.go itemize)
	"Noto Color Emoji",
}

// DefaultFontDirs are scanned for system fonts: /usr/share/fonts and
// friends on Linux/BSD; %WINDIR%\Fonts and the per-user
// %LOCALAPPDATA%\Microsoft\Windows\Fonts on Windows; /System/Library/Fonts
// (+Supplemental), /Library/Fonts, ~/Library/Fonts and the OS font assets
// on macOS. A '*' in the last element is a glob expanded at scan time.
func DefaultFontDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return fontDirsFor(hostFontOS(), os.Getenv, home)
}

// NewFontDB returns a database containing the embedded Go fonts. System
// fonts from DefaultFontDirs are indexed lazily on the first lookup that
// needs them.
func NewFontDB() *FontDB {
	return newFontDB(hostFontOS(), DefaultFontDirs())
}

// newFontDB builds a database that uses the family tables of goos and
// scans dirs for system fonts.
func newFontDB(goos string, dirs []string) *FontDB {
	db := &FontDB{byKey: map[string][]*faceEntry{}, dirs: dirs, system: len(dirs) > 0,
		fallback: map[fallbackKey]*faceEntry{}, plat: platformFontsFor(goos), DefaultFamily: "serif"}
	for _, ef := range []struct {
		data   []byte
		family string
		weight int
		style  Style
	}{
		{goregular.TTF, "Go", 400, StyleNormal},
		{goitalic.TTF, "Go", 400, StyleItalic},
		{gomedium.TTF, "Go", 500, StyleNormal},
		{gomediumitalic.TTF, "Go", 500, StyleItalic},
		{gobold.TTF, "Go", 700, StyleNormal},
		{gobolditalic.TTF, "Go", 700, StyleItalic},
		{gomono.TTF, "Go Mono", 400, StyleNormal},
		{gomonoitalic.TTF, "Go Mono", 400, StyleItalic},
		{gomonobold.TTF, "Go Mono", 700, StyleNormal},
		{gomonobolditalic.TTF, "Go Mono", 700, StyleItalic},
		{gosmallcaps.TTF, "Go Smallcaps", 400, StyleNormal},
		{gosmallcapsitalic.TTF, "Go Smallcaps", 400, StyleItalic},
	} {
		db.addEntry(&faceEntry{family: ef.family, weight: ef.weight, style: ef.style, stretch: 100, data: ef.data, origin: 0})
	}
	return db
}

// SetSystemFontDirs replaces the directories scanned for system fonts
// (nil disables system fonts). Must be called before the first lookup.
func (db *FontDB) SetSystemFontDirs(dirs []string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.dirs = dirs
	db.system = len(dirs) > 0
	db.scanned = false
}

func normKey(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.Trim(s, `"'`)
	return strings.Join(strings.Fields(s), " ")
}

func (db *FontDB) addEntry(e *faceEntry) {
	if e.wmax == 0 {
		e.wmax = e.weight
	}
	if e.stretch == 0 {
		e.stretch = 100
	}
	if e.smax == 0 {
		e.smax = e.stretch
	}
	e.key = normKey(e.family)
	db.seq++
	e.seq = db.seq
	db.entries = append(db.entries, e)
	db.byKey[e.key] = append(db.byKey[e.key], e)
}

// ensureScanned indexes system fonts once. Caller holds db.mu.
func (db *FontDB) ensureScanned() {
	if db.scanned {
		return
	}
	db.scanned = true
	if !db.system {
		return
	}
	scanFontDirs(db.dirs, db.indexFile)
}

func (db *FontDB) indexFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() > maxContainerBytes || st.Size() < 12 || !st.Mode().IsRegular() {
		return
	}
	defer func() { recover() }()
	locs, err := fontLocations(f, st.Size())
	if err != nil {
		return
	}
	for _, loc := range locs {
		var r io.ReaderAt = f
		if loc.off > 0 {
			r = io.NewSectionReader(f, loc.off, loc.size)
		}
		d, err := openDir(r, loc.size, loc.index)
		if err != nil {
			continue
		}
		if loc.extract && extractedSize(d) > maxFontBytes && residentSize(d) > maxFontBytes {
			continue // too large even without its sbix/CBDT bitmaps (read lazily, lazyfont.go)
		}
		// only outline fonts sfnt can render, or color fonts (bitmap-only
		// emoji fonts such as Noto Color Emoji have CBDT but no outlines)
		if !hasRenderableGlyphs(d) {
			continue
		}
		m, err := readMeta(d)
		if err != nil || m.Family == "" {
			continue
		}
		e := &faceEntry{family: m.Family, weight: m.Weight, stretch: widthClassToPercent(m.Width), path: path,
			index: loc.index, size: loc.size, off: loc.off, extract: loc.extract, origin: 1, metaInfo: m}
		if m.Italic {
			e.style = StyleItalic
		} else if m.Oblique {
			e.style = StyleOblique
		}
		if fv, err := d.table("fvar", 1<<16); err == nil {
			e.applyVarAxes(fv) // variable font: weight/stretch ranges from axes
		}
		db.addEntry(e)
		// Index localized family names (CSS font-family) and localized
		// full/PostScript names (CSS @font-face local()).
		if nameRaw, err := d.table("name", maxNameTable); err == nil && len(nameRaw) > 0 {
			db.indexLocalizedNames(e, nameRaw)
		}
		if db.plat.fileRefs {
			if db.byFile == nil {
				db.byFile = map[string]*faceEntry{}
			}
			k := strings.ToLower(filepath.Base(path)) + "#" + strconv.Itoa(loc.index)
			if _, ok := db.byFile[k]; !ok {
				db.byFile[k] = e
			}
		}
	}
}

// maxLocalizedNamesPerFace caps distinct localized family or local() keys
// indexed from one face's name table.
const maxLocalizedNamesPerFace = 32

// indexLocalizedNames indexes additional name-table family names under
// db.byKey (without duplicating e in db.entries) and records localized
// full/PostScript names on e for CSS local(). Caller holds db.mu.
func (db *FontDB) indexLocalizedNames(e *faceEntry, nameRaw []byte) {
	seenFam := map[string]bool{e.key: true}
	addedFam := 0
	for _, id := range [2]uint16{sfnt.NameTypoFamily, sfnt.NameFamily} {
		for _, rec := range sfnt.ParseNameRecords(nameRaw, id) {
			if addedFam >= maxLocalizedNamesPerFace {
				break
			}
			k := normKey(rec.Value)
			if k == "" || seenFam[k] {
				continue
			}
			seenFam[k] = true
			db.byKey[k] = append(db.byKey[k], e)
			addedFam++
		}
	}
	seenLoc := map[string]bool{}
	if k := normKey(e.metaInfo.FullName); k != "" {
		seenLoc[k] = true
	}
	if k := normKey(e.metaInfo.PostScript); k != "" {
		seenLoc[k] = true
	}
	for _, id := range [2]uint16{sfnt.NameFull, sfnt.NamePostScript} {
		for _, rec := range sfnt.ParseNameRecords(nameRaw, id) {
			if len(e.localNames) >= maxLocalizedNamesPerFace {
				return
			}
			k := normKey(rec.Value)
			if k == "" || seenLoc[k] {
				continue
			}
			seenLoc[k] = true
			e.localNames = append(e.localNames, k)
		}
	}
}

// famKey returns the byKey key of a family table entry: normKey of a
// family name, or for a font file reference (fileRefPrefix, Android's
// fonts.xml) the family of the face indexed from that file ("" when
// there is none). Caller holds db.mu.
func (db *FontDB) famKey(name string) string {
	k := normKey(name)
	if !strings.HasPrefix(k, fileRefPrefix) {
		return k
	}
	db.ensureScanned()
	if e := db.byFile[k[len(fileRefPrefix):]]; e != nil {
		return e.key
	}
	return ""
}

// load returns the parsed face of e. Caller holds db.mu.
func (db *FontDB) load(e *faceEntry) *sfntFace {
	if e.face != nil || e.loadErr != nil {
		return e.face
	}
	data, idx := e.data, e.index
	var lazy *lazyTables
	if data == nil {
		b, i, lt, err := readFaceData(e)
		if err != nil {
			e.loadErr = err
			return nil
		}
		data, idx, lazy = b, i, lt
	}
	var meta *fontMeta
	if e.origin == 1 {
		meta = &e.metaInfo
	}
	f, err := newSFNTFace(data, idx, meta)
	if err != nil {
		e.loadErr = err
		return nil
	}
	f.lazy = lazy
	// The DB's view of the face wins (web font descriptors, embedded names).
	f.family = e.family
	f.weight = e.weight
	f.style = e.style
	f.stretch = e.stretch
	if e.unicode != nil {
		f.cover = e.unicode
	}
	e.face = f
	return f
}

// coverage returns the cmap coverage of e (loading it lazily).
func (db *FontDB) coverage(e *faceEntry) runeRanges {
	if e.coverOK {
		return e.cover
	}
	e.coverOK = true
	func() {
		defer func() { recover() }()
		var d *sfntDir
		var err error
		if e.data != nil {
			d, err = openDir(bytes.NewReader(e.data), int64(len(e.data)), e.index)
		} else {
			r, size, c, ferr := entryReader(e)
			if ferr != nil {
				return
			}
			defer c.Close()
			d, err = openDir(r, size, e.index)
			if err == nil {
				e.cover, _ = readCoverage(d)
			}
			return
		}
		if err == nil {
			e.cover, _ = readCoverage(d)
		}
	}()
	return e.cover
}

func (db *FontDB) hasRune(e *faceEntry, r rune) bool {
	if e.unicode != nil && !e.unicode.contains(r) {
		return false
	}
	return db.coverage(e).contains(r)
}

// ---- CSS font matching ----

// matchInFamily applies the CSS Fonts 4 §5.2 narrowing (stretch, style,
// weight) to the faces of one family.
func matchInFamily(faces []*faceEntry, weight int, style Style, stretch int) *faceEntry {
	if c := narrowFamily(faces, weight, style, stretch); len(c) > 0 {
		return c[0]
	}
	return nil
}

// narrowFamily returns the faces that tie after the narrowing, preferred
// first.
func narrowFamily(faces []*faceEntry, weight int, style Style, stretch int) []*faceEntry {
	if len(faces) == 0 {
		return nil
	}
	cands := faces
	// 1. font-stretch
	cands = narrow(cands, func(e *faceEntry) float64 {
		s := clampRange(stretch, e.stretch, e.smax)
		d := float64(s - stretch)
		if stretch <= 100 {
			if s <= stretch {
				return -d // narrower first, closest first
			}
			return 1000 + d
		}
		if s >= stretch {
			return d
		}
		return 1000 - d
	})
	// 2. font-style
	order := map[Style][3]Style{
		StyleNormal:  {StyleNormal, StyleOblique, StyleItalic},
		StyleItalic:  {StyleItalic, StyleOblique, StyleNormal},
		StyleOblique: {StyleOblique, StyleItalic, StyleNormal},
	}[style]
	cands = narrow(cands, func(e *faceEntry) float64 {
		for i, s := range order {
			if entryHasStyle(e, s) {
				return float64(i)
			}
		}
		return 9
	})
	// 3. font-weight
	cands = narrow(cands, func(e *faceEntry) float64 {
		w := clampRange(weight, e.weight, e.wmax)
		d := float64(w - weight)
		switch {
		case weight >= 400 && weight <= 500:
			if w >= weight && w <= 500 {
				return d // up to 500 ascending
			}
			if w < weight {
				return 1000 - d // lighter, descending
			}
			return 3000 + d // heavier than 500, ascending
		case weight < 400:
			if w <= weight {
				return -d
			}
			return 1000 + d
		default:
			if w >= weight {
				return d
			}
			return 1000 - d
		}
	})
	// prefer most recently added web fonts, then lowest sequence
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].origin != cands[j].origin {
			return cands[i].origin > cands[j].origin
		}
		return cands[i].seq < cands[j].seq
	})
	return cands
}

func clampRange(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func narrow(c []*faceEntry, score func(*faceEntry) float64) []*faceEntry {
	best := 0.0
	var out []*faceEntry
	for _, e := range c {
		s := score(e)
		if len(out) == 0 || s < best {
			best = s
			out = out[:0]
			out = append(out, e)
		} else if s == best {
			out = append(out, e)
		}
	}
	return out
}

// lookupFamily resolves one family name (generic or specific) to faces
// that exist. Caller holds db.mu.
func (db *FontDB) lookupFamily(name string) []*faceEntry {
	key := normKey(name)
	if g, ok := db.plat.genericAliases[key]; ok {
		key = g
	}
	if prefs, ok := db.plat.generic[key]; ok {
		for _, p := range prefs {
			if fs := db.familyFaces(db.famKey(p)); len(fs) > 0 {
				return fs
			}
		}
		return nil
	}
	if fs := db.familyFaces(key); len(fs) > 0 {
		return fs
	}
	for _, a := range db.plat.aliases[key] {
		if fs := db.familyFaces(db.famKey(a)); len(fs) > 0 {
			return fs
		}
	}
	return nil
}

func (db *FontDB) familyFaces(key string) []*faceEntry {
	if fs := db.byKey[key]; len(fs) > 0 {
		// web fonts shadow other faces of the same family
		var web []*faceEntry
		for _, e := range fs {
			if e.origin == 2 {
				web = append(web, e)
			}
		}
		if len(web) > 0 {
			return web
		}
		return fs
	}
	if !db.scanned && db.system {
		db.ensureScanned()
		return db.byKey[key]
	}
	return nil
}

// faceFor returns a usable Face for an entry with synthesis applied.
func (db *FontDB) faceFor(e *faceEntry, weight int, style Style, stretch int) Face {
	f := db.load(e)
	if f == nil {
		return nil
	}
	bold := weight >= 600 && e.wmax < 600 && e.weight <= 500
	obl := style != StyleNormal && e.style == StyleNormal
	var vf Face = f
	if e.vax != nil { // variable font: instance at the requested weight/width/style
		vf, bold, obl = varFaceFor(e, f, weight, style, stretch, bold, obl)
	}
	if f.adj != nil && len(f.adj.vars) > 0 {
		// @font-face font-variation-settings, after the instance
		// font matching selected
		vf = Instance(vf, f.adj.vars)
	}
	if bold || obl {
		return &synthFace{Face: vf, bold: bold, oblique: obl}
	}
	return vf
}

// Match performs CSS font matching for a family list (names and generic
// families). The result supports per-glyph fallback through the rest of
// the list and system fonts when used with Shape. It never returns nil.
func (db *FontDB) Match(families []string, weight int, style Style, stretch int) Face {
	if weight <= 0 {
		weight = 400
	}
	if stretch <= 0 {
		stretch = 100
	}
	if f := db.cellFace(weight, style); f != nil {
		return f // text mode (cellface.go)
	}
	if db.parent != nil {
		return db.matchDocument(families, weight, style, stretch, false)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	mf := &MatchedFace{db: db, weight: weight, style: style, stretch: stretch}
	for _, fam := range families {
		faces := db.lookupFamily(fam)
		if len(faces) == 0 {
			continue
		}
		e := matchInFamily(faces, weight, style, stretch)
		if f := db.faceFor(e, weight, style, stretch); f != nil {
			mf.list = append(mf.list, f)
		}
	}
	// After the listed families: the UA standard font, as in Blink
	// (FontFallbackList falls through to -webkit-standard, which joins
	// the per-character chain before system fallback), then the
	// guaranteed Go fallback.
	for _, fam := range []string{db.DefaultFamily, "Go"} {
		if faces := db.lookupFamily(fam); len(faces) > 0 {
			if f := db.faceFor(matchInFamily(faces, weight, style, stretch), weight, style, stretch); f != nil {
				mf.list = append(mf.list, f)
			}
		}
	}
	if len(mf.list) == 0 {
		// Cannot happen with embedded fonts, but stay safe.
		f, _ := newSFNTFace(goregular.TTF, 0, nil)
		mf.list = append(mf.list, f)
	}
	mf.primary = mf.list[0]
	return mf
}

// fallbackFor finds a face for rune r not covered by the matched list.
func (db *FontDB) fallbackFor(r rune, weight int, style Style, stretch int) Face {
	return db.fallbackForCJK(r, weight, style, stretch, 0)
}

// fallbackForLang is fallbackFor preferring the CJK fallback fonts of lang
// (a BCP 47 tag) for Han ideographs and CJK scripts/symbols.
func (db *FontDB) fallbackForLang(r rune, weight int, style Style, stretch int, lang string) Face {
	var lc byte
	if lang != "" && isCJKFallbackRune(r) {
		lc = cjkFallbackLang(lang)
	}
	return db.fallbackForCJK(r, weight, style, stretch, lc)
}

// fallbackForCJK is fallbackFor with a pre-parsed CJK script tag ('j', 'k', 't', 's', or 0).
func (db *FontDB) fallbackForCJK(r rune, weight int, style Style, stretch int, lc byte) Face {
	if lc != 0 && !isCJKFallbackRune(r) {
		lc = 0
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	k := fallbackKey{r, weight, style, lc}
	if e, ok := db.fallback[k]; ok {
		if e == nil {
			return nil
		}
		return db.faceFor(e, weight, style, stretch)
	}
	if len(db.fallback) > 1<<14 {
		clear(db.fallback)
	}
	db.ensureScanned()
	try := func(faces []*faceEntry) *faceEntry {
		var cov []*faceEntry
		for _, e := range faces {
			if db.hasRune(e, r) {
				cov = append(cov, e)
			}
		}
		if len(cov) == 0 {
			return nil
		}
		return matchInFamily(cov, weight, style, stretch)
	}
	var found *faceEntry
	if lc != 0 {
		for _, fam := range db.plat.cjkFallback[lc] {
			if found = try(db.byKey[db.famKey(fam)]); found != nil {
				break
			}
		}
	}
	if found == nil {
		for _, fam := range db.plat.fallback {
			if found = try(db.byKey[db.famKey(fam)]); found != nil {
				break
			}
		}
	}
	if found == nil {
		// Any indexed face covering r; group by family for matching.
		// Web fonts are never used as system fallback (as in Chromium).
		fams := map[string][]*faceEntry{}
		var keys []string
		for _, e := range db.entries {
			if e.origin != 2 && db.hasRune(e, r) {
				if _, ok := fams[e.key]; !ok {
					keys = append(keys, e.key)
				}
				fams[e.key] = append(fams[e.key], e)
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			found = matchInFamily(fams[keys[0]], weight, style, stretch)
		}
	}
	db.fallback[k] = found
	if found == nil {
		return nil
	}
	return db.faceFor(found, weight, style, stretch)
}

// Families returns the sorted list of known family names (scanning system
// fonts if needed).
func (db *FontDB) Families() []string {
	var parent []string
	if db.parent != nil {
		parent = db.parent.Families()
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.ensureScanned()
	seen := map[string]bool{}
	var out []string
	for _, f := range parent {
		seen[f] = true
		out = append(out, f)
	}
	for _, e := range db.entries {
		if !seen[e.family] {
			seen[e.family] = true
			out = append(out, e.family)
		}
	}
	sort.Strings(out)
	return out
}

// WebFontDescriptor holds @font-face descriptors. Zero values mean CSS
// initial values (weight 400, normal style, stretch 100%, all code points).
type WebFontDescriptor struct {
	Weight        [2]int // range (min, max); [0,0] = 400; equal values = single weight
	Style         Style
	Stretch       [2]int // percentage range
	UnicodeRanges [][2]rune
	// Features and Variations are the font-feature-settings and
	// font-variation-settings descriptors, applied before the CSS
	// properties' settings.
	Features   []Feature
	Variations []Variation
	// SizeAdjust scales glyphs and metrics (size-adjust); 0 means 1.
	SizeAdjust float64
	// Metric overrides (ascent-override, descent-override,
	// line-gap-override), fractions of the size-adjusted font size.
	AscentOverride, DescentOverride, LineGapOverride MetricOverride
	// Block reports that font-display gives the face a block period:
	// text waiting for it is invisible until WebFace.EndBlock
	// (AddPendingWebFont only).
	Block bool
	// BlockUntil, when set, is a time after which a load starting has no
	// block period (Chromium ends font-display: auto's block period 2 s
	// after the navigation started).
	BlockUntil time.Time
}

// MaxWebFontBytes caps @font-face payload sizes (compressed or not).
var MaxWebFontBytes = 32 << 20

// AddWebFont registers an @font-face font (TTF, OTF, TTC index 0, WOFF or
// WOFF2) under the CSS family name. The data is validated by parsing it.
func (db *FontDB) AddWebFont(family string, data []byte, desc WebFontDescriptor) (Face, error) {
	if normKey(family) == "" {
		return nil, errors.New("text: empty font family")
	}
	if len(data) > MaxWebFontBytes {
		return nil, fmt.Errorf("text: web font too large (%d bytes)", len(data))
	}
	raw, err := woff.Decode(data)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFontBytes {
		return nil, errors.New("text: decoded font too large")
	}
	face, err := newSFNTFace(raw, 0, nil)
	if err != nil {
		return nil, err
	}
	e := &faceEntry{family: strings.Trim(strings.TrimSpace(family), `"'`), data: raw, origin: 2}
	desc.applyTo(e)
	face.setAdjust(newFaceAdjust(desc))
	face.family, face.weight, face.style, face.stretch = e.family, e.weight, e.style, e.stretch
	if e.unicode != nil {
		face.cover = e.unicode
	}
	e.vax = face.entryAxes() // variable web font: Match instances it within the descriptor ranges
	db.mu.Lock()
	db.addEntry(e)
	e.face = face
	clear(db.fallback)
	db.gen++
	db.mu.Unlock()
	return face, nil
}

// Generation changes whenever faces are added to the database, so that
// callers caching Match results (layout) can tell when to match again.
func (db *FontDB) Generation() uint64 {
	if db == nil {
		return 0
	}
	var pg uint64
	if db.parent != nil {
		pg = db.parent.Generation()
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.gen + pg
}

// MatchedFace is the result of FontDB.Match: the primary face plus the
// faces of the remaining families, used for per-character fallback.
type MatchedFace struct {
	db      *FontDB
	doc     *FontDB // the document database of a document match (else nil)
	primary Face
	list    []Face
	weight  int
	style   Style
	stretch int
}

func (m *MatchedFace) Metrics() Metrics                  { return m.primary.Metrics() }
func (m *MatchedFace) Family() string                    { return m.primary.Family() }
func (m *MatchedFace) Weight() int                       { return m.primary.Weight() }
func (m *MatchedFace) Style() Style                      { return m.primary.Style() }
func (m *MatchedFace) Stretch() int                      { return m.primary.Stretch() }
func (m *MatchedFace) GlyphIndex(r rune) (GlyphID, bool) { return m.primary.GlyphIndex(r) }
func (m *MatchedFace) Advance(g GlyphID) float64         { return m.primary.Advance(g) }
func (m *MatchedFace) Kern(a, b GlyphID) float64         { return m.primary.Kern(a, b) }
func (m *MatchedFace) GlyphPath(g GlyphID) *gfx.Path     { return m.primary.GlyphPath(g) }
func (m *MatchedFace) ID() uint64                        { return m.primary.ID() }
func (m *MatchedFace) Synthetic() (bool, bool)           { return syntheticFlags(m.primary) }

// Primary returns the first matched face.
func (m *MatchedFace) Primary() Face { return m.primary }

// Faces returns the matched faces in family-list order.
func (m *MatchedFace) Faces() []Face { return m.list }

// FaceForRune returns the face that renders r: the first listed face with
// a glyph, else a system fallback face, else the primary (which renders
// .notdef).
func (m *MatchedFace) FaceForRune(r rune) Face {
	return m.FaceForRuneLang(r, "")
}

// FaceForRuneLang is FaceForRune using BCP 47 language tag lang to pick
// the locale-appropriate CJK fallback font for CJK characters.
func (m *MatchedFace) FaceForRuneLang(r rune, lang string) Face {
	var lc byte
	if lang != "" && isCJKFallbackRune(r) {
		lc = cjkFallbackLang(lang)
	}
	return m.faceForRuneCJK(r, lc)
}

func (m *MatchedFace) faceForRuneCJK(r rune, lc byte) Face {
	blocked := false
	cl := []rune{r}
	for _, f := range m.list {
		rf, b := coverFace(f, cl)
		if rf != nil {
			if blocked {
				return invisible(rf)
			}
			return rf
		}
		blocked = blocked || b
	}
	var out Face = m.primary
	if m.db != nil {
		if f := m.db.fallbackForCJK(r, m.weight, m.style, m.stretch, lc); f != nil {
			out = f
		}
	}
	if blocked {
		return invisible(out)
	}
	return out
}
