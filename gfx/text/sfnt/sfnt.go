package sfnt

import (
	"errors"
	"sort"
)

// Limits. They are generous for real fonts (see the system font tests) and
// keep every hostile font bounded in time and memory.
const (
	// MaxFileSize caps the input passed to Parse/ParseIndex.
	MaxFileSize = 256 << 20
	// MaxTables caps the table directory of one font.
	MaxTables = 512
	// MaxCollectionFonts caps the number of fonts in a TTC/OTC.
	MaxCollectionFonts = 512
	// MaxGlyphPoints caps the points of one glyph (glyf: after composite
	// flattening; CFF: path segments).
	MaxGlyphPoints = 1 << 16
	// MaxCompositeDepth caps glyf composite nesting.
	MaxCompositeDepth = 8
	// MaxComponents caps the components visited while loading one glyph.
	MaxComponents = 1024
	// MaxCharstringOps is the per-glyph budget of executed Type 2
	// charstring tokens (operators and operands, subroutines included).
	MaxCharstringOps = 50000
	// MaxSubrDepth caps charstring subroutine nesting.
	MaxSubrDepth = 10
	// MaxFDs caps the FDArray of a CID-keyed CFF/CFF2 font.
	MaxFDs = 1024
	// MaxNameLen caps the bytes of one decoded name string.
	MaxNameLen = 1024
)

// Errors.
var (
	ErrFormat      = errors.New("sfnt: malformed font")
	ErrUnsupported = errors.New("sfnt: unsupported font")
	ErrTooLarge    = errors.New("sfnt: font exceeds limits")
	ErrNotFound    = errors.New("sfnt: glyph not found")
	ErrBudget      = errors.New("sfnt: glyph exceeds processing budget")
)

// GlyphID is a glyph index.
type GlyphID uint16

// Tag is a 4-byte table tag.
type Tag uint32

// MakeTag returns the tag of a 4-character string.
func MakeTag(s string) Tag {
	var t Tag
	for i := 0; i < 4; i++ {
		c := byte(' ')
		if i < len(s) {
			c = s[i]
		}
		t = t<<8 | Tag(c)
	}
	return t
}

func (t Tag) String() string {
	return string([]byte{byte(t >> 24), byte(t >> 16), byte(t >> 8), byte(t)})
}

var (
	tagHead = MakeTag("head")
	tagHhea = MakeTag("hhea")
	tagHmtx = MakeTag("hmtx")
	tagVhea = MakeTag("vhea")
	tagVmtx = MakeTag("vmtx")
	tagMaxp = MakeTag("maxp")
	tagOS2  = MakeTag("OS/2")
	tagPost = MakeTag("post")
	tagName = MakeTag("name")
	tagCmap = MakeTag("cmap")
	tagLoca = MakeTag("loca")
	tagGlyf = MakeTag("glyf")
	tagCFF  = MakeTag("CFF ")
	tagCFF2 = MakeTag("CFF2")
	tagKern = MakeTag("kern")
)

type tableRec struct {
	tag    Tag
	off, n int
}

// OutlineFormat tells how glyph outlines are stored.
type OutlineFormat int

const (
	OutlineNone OutlineFormat = iota // no outlines (e.g. bitmap-only)
	OutlineGlyf                      // TrueType quadratic (glyf/loca)
	OutlineCFF                       // CFF (version 1) Type 2 charstrings
	OutlineCFF2                      // CFF2 charstrings (with blend)
)

// Font is a parsed sfnt font. It is immutable and safe for concurrent use;
// glyph loading takes a caller-owned Buffer.
//
// Parsing validates the table directory and the tables needed for metrics,
// character mapping and outlines; per-glyph data (glyf entries, charstrings,
// cmap groups) is validated when it is read, so Parse cost and memory do
// not grow with the glyph count.
type Font struct {
	data   view // whole file (collection members share it)
	tables []tableRec

	head Head
	hhea HHea
	vhea *HHea
	maxp Maxp

	numGlyphs   int
	numHMetrics int
	hmtx        view
	numVMetrics int
	vmtx        view

	format   OutlineFormat
	locaLong bool
	loca     view
	glyf     view
	cff      *cffFont

	cmap cmapInfo
	kern []kernSub

	os2  *OS2
	post *Post
}

// IsCollection reports whether data starts with a TTC/OTC header.
func IsCollection(data []byte) bool {
	return len(data) >= 4 && string(data[:4]) == "ttcf"
}

// NumFonts returns the number of fonts in data (1 for a single font).
func NumFonts(data []byte) (int, error) {
	if !IsCollection(data) {
		if len(data) < 12 {
			return 0, ErrFormat
		}
		return 1, nil
	}
	v := view(data)
	if len(v) < 12 {
		return 0, ErrFormat
	}
	n := toInt(v.u32(8))
	if n <= 0 {
		return 0, ErrFormat
	}
	if n > MaxCollectionFonts {
		return 0, ErrTooLarge
	}
	if !v.has(12, 4*n) {
		return 0, ErrFormat
	}
	return n, nil
}

// Parse parses a single font, or the first font of a collection.
func Parse(data []byte) (*Font, error) { return ParseIndex(data, 0) }

// ParseIndex parses font idx of a collection (idx must be 0 for a single
// font). The returned Font keeps a reference to data, which must not be
// modified afterwards.
func ParseIndex(data []byte, idx int) (*Font, error) {
	if len(data) > MaxFileSize {
		return nil, ErrTooLarge
	}
	v := view(data)
	off := 0
	if IsCollection(data) {
		n, err := NumFonts(data)
		if err != nil {
			return nil, err
		}
		if idx < 0 || idx >= n {
			return nil, ErrNotFound
		}
		off = toInt(v.u32(12 + 4*idx))
	} else if idx != 0 {
		return nil, ErrNotFound
	}
	f := &Font{data: v}
	if err := f.parseDir(off); err != nil {
		return nil, err
	}
	if err := f.parseTables(); err != nil {
		return nil, err
	}
	return f, nil
}

// parseDir reads and validates the table directory at off.
func (f *Font) parseDir(off int) error {
	h, ok := f.data.sub(off, 12)
	if !ok {
		return ErrFormat
	}
	switch h.u32(0) {
	case 0x00010000, 0x74727565 /* true */, 0x4F54544F /* OTTO */ :
	case 0x74746366: // nested ttcf
		return ErrFormat
	default:
		return ErrUnsupported
	}
	nt := int(h.u16(4))
	if nt > MaxTables {
		return ErrTooLarge
	}
	recs, ok := f.data.sub(off+12, 16*nt)
	if !ok {
		return ErrFormat
	}
	f.tables = make([]tableRec, 0, nt)
	seen := make(map[Tag]bool, nt)
	for i := 0; i < nt; i++ {
		tag := Tag(recs.u32(16 * i))
		o, n := toInt(recs.u32(16*i+8)), toInt(recs.u32(16*i+12))
		if seen[tag] {
			continue // duplicate tag: the first record wins
		}
		seen[tag] = true
		if !f.data.has(o, n) {
			return ErrFormat
		}
		f.tables = append(f.tables, tableRec{tag, o, n})
	}
	// Distinct tables must not partially overlap. Identical ranges (tools
	// alias identical tables) and empty tables are allowed.
	byOff := make([]tableRec, 0, len(f.tables))
	for _, t := range f.tables {
		if t.n > 0 {
			byOff = append(byOff, t)
		}
	}
	sort.Slice(byOff, func(i, j int) bool {
		if byOff[i].off != byOff[j].off {
			return byOff[i].off < byOff[j].off
		}
		return byOff[i].n < byOff[j].n
	})
	for i := 1; i < len(byOff); i++ {
		p, c := byOff[i-1], byOff[i]
		if c.off == p.off && c.n == p.n {
			continue
		}
		if c.off < p.off+p.n {
			return ErrFormat
		}
	}
	sort.Slice(f.tables, func(i, j int) bool { return f.tables[i].tag < f.tables[j].tag })
	return nil
}

func (f *Font) table(tag Tag) view {
	i := sort.Search(len(f.tables), func(i int) bool { return f.tables[i].tag >= tag })
	if i < len(f.tables) && f.tables[i].tag == tag {
		t := f.tables[i]
		v, _ := f.data.sub(t.off, t.n)
		return v
	}
	return nil
}

// Table returns the raw bytes of the table with the given tag (a shared,
// read-only sub-slice of the font data), or nil if the font has none.
func (f *Font) Table(tag string) []byte {
	v := f.table(MakeTag(tag))
	if v == nil {
		return nil
	}
	return []byte(v)
}

// HasTable reports whether the font has a table with the given tag.
func (f *Font) HasTable(tag string) bool {
	t := MakeTag(tag)
	i := sort.Search(len(f.tables), func(i int) bool { return f.tables[i].tag >= t })
	return i < len(f.tables) && f.tables[i].tag == t
}

// Tags returns the table tags of the font in sorted order.
func (f *Font) Tags() []string {
	out := make([]string, len(f.tables))
	for i, t := range f.tables {
		out[i] = t.tag.String()
	}
	return out
}

// parseTables parses the tables needed for metrics, mapping and outlines.
func (f *Font) parseTables() error {
	var err error
	if f.head, err = parseHead(f.table(tagHead)); err != nil {
		return err
	}
	if f.maxp, err = parseMaxp(f.table(tagMaxp)); err != nil {
		return err
	}
	f.numGlyphs = int(f.maxp.NumGlyphs)

	// Outlines.
	switch {
	case f.table(tagCFF2) != nil:
		c, err := parseCFF(f.table(tagCFF2), true, f.numGlyphs)
		if err != nil {
			return err
		}
		f.cff, f.format = c, OutlineCFF2
	case f.table(tagCFF) != nil:
		c, err := parseCFF(f.table(tagCFF), false, f.numGlyphs)
		if err != nil {
			return err
		}
		f.cff, f.format = c, OutlineCFF
	case f.table(tagGlyf) != nil && f.table(tagLoca) != nil:
		f.format = OutlineGlyf
		f.locaLong = f.head.IndexToLocFormat != 0
		f.loca, f.glyf = f.table(tagLoca), f.table(tagGlyf)
	}
	if f.cff != nil && f.cff.numGlyphs < f.numGlyphs {
		// maxp claims more glyphs than there are charstrings
		f.numGlyphs = f.cff.numGlyphs
	}
	if f.numGlyphs <= 0 {
		return ErrFormat
	}

	// Horizontal metrics (required).
	hh := f.table(tagHhea)
	if f.hhea, err = parseHHea(hh); err != nil {
		return err
	}
	f.numHMetrics, f.hmtx = metricsTable(f.table(tagHmtx), int(f.hhea.NumMetrics), f.numGlyphs)
	// Vertical metrics (optional).
	if vh, err := parseHHea(f.table(tagVhea)); err == nil {
		f.vhea = &vh
		f.numVMetrics, f.vmtx = metricsTable(f.table(tagVmtx), int(vh.NumMetrics), f.numGlyphs)
	}

	f.cmap = parseCmap(f.table(tagCmap))
	f.kern = parseKern(f.table(tagKern))
	f.os2 = parseOS2(f.table(tagOS2))
	f.post = parsePost(f.table(tagPost))
	return nil
}

// metricsTable clamps a long-metrics count to the bytes and glyphs present.
func metricsTable(t view, n, numGlyphs int) (int, view) {
	if n > numGlyphs {
		n = numGlyphs
	}
	if n > len(t)/4 {
		n = len(t) / 4
	}
	if n <= 0 {
		return 0, nil
	}
	return n, t
}

// NumGlyphs returns the number of glyphs.
func (f *Font) NumGlyphs() int { return f.numGlyphs }

// UnitsPerEm returns the design units per em (16..16384).
func (f *Font) UnitsPerEm() int { return int(f.head.UnitsPerEm) }

// OutlineFormat returns how outlines are stored.
func (f *Font) OutlineFormat() OutlineFormat { return f.format }

// Head returns the head table.
func (f *Font) Head() Head { return f.head }

// HHea returns the hhea table.
func (f *Font) HHea() HHea { return f.hhea }

// VHea returns the vhea table, or nil.
func (f *Font) VHea() *HHea { return f.vhea }

// Maxp returns the maxp table.
func (f *Font) Maxp() Maxp { return f.maxp }

// OS2 returns the OS/2 table, or nil if absent or malformed.
func (f *Font) OS2() *OS2 { return f.os2 }

// Post returns the post table, or nil if absent or malformed.
func (f *Font) Post() *Post { return f.post }

// Names returns the preferred family/style/full/PostScript names.
func (f *Font) Names() Names { return ParseNames(f.table(tagName)) }

// NameRecords returns every decodable name string with the given name ID
// (capped; see ParseNameRecords).
func (f *Font) NameRecords(id uint16) []NameRecord {
	return ParseNameRecords(f.table(tagName), id)
}

// HMetric returns the advance width and left side bearing of g.
func (f *Font) HMetric(g GlyphID) (advance uint16, lsb int16, ok bool) {
	return longMetric(f.hmtx, f.numHMetrics, f.numGlyphs, int(g))
}

// Advance returns the advance width of g in font units (0 if unknown).
func (f *Font) Advance(g GlyphID) int {
	a, _, _ := f.HMetric(g)
	return int(a)
}

// VMetric returns the advance height and top side bearing of g (ok=false
// without vhea/vmtx).
func (f *Font) VMetric(g GlyphID) (advance uint16, tsb int16, ok bool) {
	return longMetric(f.vmtx, f.numVMetrics, f.numGlyphs, int(g))
}

func longMetric(t view, n, numGlyphs, g int) (uint16, int16, bool) {
	if n <= 0 || g < 0 || g >= numGlyphs {
		return 0, 0, false
	}
	if g < n {
		return t.u16(4 * g), t.i16(4*g + 2), true
	}
	// Trailing glyphs reuse the last advance; their side bearings follow
	// the long metrics (missing bytes read as 0).
	return t.u16(4 * (n - 1)), t.i16(4*n + 2*(g-n)), true
}
