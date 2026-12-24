// Package text provides fonts, font matching, shaping and text drawing on
// top of gfx: a FontDB (embedded Go fonts + system fonts + web fonts) with
// CSS font matching and per-glyph fallback, simple shaping (cmap, kerning,
// spacing), glyph outline caching, and line/grapheme segmentation helpers.
package text

import (
	"bytes"
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"browser/gfx"
	"browser/gfx/text/ot"
	"browser/gfx/text/sfnt"
	"browser/internal/geom"
)

// GlyphID is a glyph index within a face.
type GlyphID uint16

// Style is the CSS font-style.
type Style int

const (
	StyleNormal Style = iota
	StyleItalic
	StyleOblique
)

func (s Style) String() string {
	switch s {
	case StyleItalic:
		return "italic"
	case StyleOblique:
		return "oblique"
	}
	return "normal"
}

// Metrics are font-wide vertical metrics in em units (multiply by the font
// size in px). Ascent is the distance above the baseline, Descent below
// (both positive). Underline/strikeout positions are offsets from the
// baseline, positive downward (so the underline is typically positive and
// the strikeout negative).
type Metrics struct {
	Ascent, Descent, LineGap float64
	XHeight, CapHeight       float64
	// HasXHeight / HasCapHeight: the heights come from the font (OS/2),
	// not the 0.5 / 0.7 defaults
	HasXHeight, HasCapHeight bool
	UnderlinePosition        float64
	UnderlineThickness       float64
	StrikeoutPosition        float64
	StrikeoutThickness       float64
	ItalicAngle              float64 // degrees, counter-clockwise (negative for right-leaning)
	UnitsPerEm               int
}

// LineHeight returns the "normal" line height in em units.
func (m Metrics) LineHeight() float64 { return m.Ascent + m.Descent + m.LineGap }

// Face is a font face independent of size. All lengths are in em units.
type Face interface {
	Metrics() Metrics
	Family() string
	Weight() int
	Style() Style
	Stretch() int // percentage (100 = normal)
	// GlyphIndex maps a rune; ok=false if the face has no glyph for it.
	GlyphIndex(r rune) (GlyphID, bool)
	// Advance returns the horizontal advance of g.
	Advance(g GlyphID) float64
	// Kern returns the pair adjustment between consecutive glyphs a, b.
	Kern(a, b GlyphID) float64
	// GlyphPath returns the outline of g with the pen at the origin and y
	// pointing down. The returned path is shared and must not be modified.
	GlyphPath(g GlyphID) *gfx.Path
	// ID uniquely identifies the face within the process (cache keys).
	ID() uint64
}

// SyntheticFace is implemented by faces that request synthetic styling.
type SyntheticFace interface {
	Synthetic() (bold, oblique bool)
}

var faceIDs atomic.Uint64

// sfntFace implements Face over browser/gfx/text/sfnt, our hardened font
// parser. sfnt never panics on malformed fonts; the recover guards around
// its calls are defense in depth.
type sfntFace struct {
	f       *sfnt.Font
	id      uint64
	family  string
	weight  int
	style   Style
	stretch int
	metrics Metrics
	upem    float64
	ppem    float64    // quantization grid of metrics and outlines (1/ppem em), see quantize
	cover   runeRanges // optional explicit coverage restriction (unicode-range)

	bufPool sync.Pool

	mu       sync.Mutex
	runeMap  map[rune]int32 // glyph id, -1 = missing
	advances map[GlyphID]float64
	paths    map[GlyphID]*gfx.Path
	bounds   map[GlyphID]glyphBounds // GlyphPath bounds (glyphbounds.go)
	kerns    map[uint32]float64

	ligs ligatureTable // GSUB standard ligatures (read-only after load)

	// adj holds @font-face size-adjust, metric overrides and feature/
	// variation descriptors (webfont.go); nil for other faces
	adj *faceAdjust

	// data is the whole font file (shared, read-only) and index the face
	// index inside a collection; used to read extra tables (layout,
	// color, variations) that sfnt does not expose.
	data  []byte
	index int
	dirMu sync.Mutex
	dir   *sfntDir
	// lazy are big bitmap tables (sbix, CBDT) of a system font left in
	// its file and read per glyph (lazyfont.go); nil for most faces.
	lazy *lazyTables

	// color font tables (COLR/CPAL, CBDT, sbix), parsed lazily; see colorglyph.go
	colorOnce sync.Once
	color     *colorTables

	// variable fonts (see variable.go): vsh is the variation data shared
	// with all instances (parsed lazily under vonce); vi is non-nil only
	// for non-default instances.
	vonce sync.Once
	vsh   *varShared
	vi    *varInst

	otInst *ot.Font  // layout font with this instance's coordinates (otface.go)
	ots    otState   // layout tables of this face as a variation root (otface.go)
	fast   fastCache // lock-free Latin-1 cmap and advance caches (otface.go)
}

// rawTable returns the bytes of table tag of this face (a sub-slice of the
// shared font data; do not modify), or nil if absent or larger than max.
func (f *sfntFace) rawTable(tag string, max int) []byte {
	if f == nil || f.data == nil {
		return nil
	}
	f.dirMu.Lock()
	if f.dir == nil {
		d, err := openDir(bytes.NewReader(f.data), int64(len(f.data)), f.index)
		if err != nil {
			f.dirMu.Unlock()
			return nil
		}
		f.dir = d
	}
	d := f.dir
	f.dirMu.Unlock()
	t, ok := d.tables[tag]
	if !ok || int64(t.length) > int64(max) || int64(t.off)+int64(t.length) > int64(len(f.data)) {
		return nil
	}
	return f.data[t.off : t.off+t.length : t.off+t.length]
}

// emPPEM*64 is the grid (1/32768 em) to which font-unit metrics and
// outline coordinates are rounded when converted to em units. It is the
// 26.6 fixed point at 512 ppem that the previous x/image-based loader
// produced, kept so text renders bit-identically.
const emPPEM = 512

// quantize converts font units to em units on the 1/ppem grid, rounding
// half away from zero exactly like the former integer conversion
// (x*ppem ± upem/2) / upem.
func (f *sfntFace) quantize(units float64) float64 {
	v := units * f.ppem
	h := math.Floor(f.upem / 2)
	if v >= 0 {
		v = math.Trunc((v + h) / f.upem)
	} else {
		v = math.Trunc((v - h) / f.upem)
	}
	return v / f.ppem
}

const (
	maxRuneCache = 1 << 14
	maxPathCache = 1 << 13
	maxKernCache = 1 << 14
	maxGlyphPts  = 1 << 16
	maxFontBytes = 64 << 20
)

func (f *sfntFace) buf() *sfnt.Buffer {
	if b, ok := f.bufPool.Get().(*sfnt.Buffer); ok {
		return b
	}
	return new(sfnt.Buffer)
}

// newSFNTFace parses font data (TTF/OTF, or collection index idx).
func newSFNTFace(data []byte, idx int, meta *fontMeta) (face *sfntFace, err error) {
	if len(data) > maxFontBytes {
		return nil, fmt.Errorf("text: font too large (%d bytes)", len(data))
	}
	defer func() {
		if r := recover(); r != nil {
			face, err = nil, fmt.Errorf("text: font parser panic: %v", r)
		}
	}()
	if !sfnt.IsCollection(data) {
		idx = 0
	}
	f, err := sfnt.ParseIndex(data, idx)
	if err != nil {
		return nil, err
	}
	if meta == nil {
		d, err := openDir(bytes.NewReader(data), int64(len(data)), idx)
		if err != nil {
			return nil, err
		}
		m, err := readMeta(d)
		if err != nil {
			return nil, err
		}
		meta = &m
	}
	upem := float64(f.UnitsPerEm())
	if !(upem >= 16 && upem <= 16384) {
		return nil, errBadFont
	}
	fc := &sfntFace{
		f: f, id: faceIDs.Add(1), family: meta.Family, weight: meta.Weight, stretch: widthClassToPercent(meta.Width),
		upem: upem, ppem: emPPEM * 64,
		runeMap: map[rune]int32{}, advances: map[GlyphID]float64{}, paths: map[GlyphID]*gfx.Path{}, kerns: map[uint32]float64{},
	}
	if meta.Italic {
		fc.style = StyleItalic
	} else if meta.Oblique {
		fc.style = StyleOblique
	}
	fc.data, fc.index = data, idx
	fc.metrics = fc.computeMetrics(meta)
	fc.ligs = loadLigatures(data, idx)
	return fc, nil
}

func widthClassToPercent(w int) int {
	switch w {
	case 1:
		return 50
	case 2:
		return 62
	case 3:
		return 75
	case 4:
		return 87
	case 6:
		return 112
	case 7:
		return 125
	case 8:
		return 150
	case 9:
		return 200
	}
	return 100
}

func (f *sfntFace) computeMetrics(meta *fontMeta) Metrics {
	m := Metrics{UnitsPerEm: int(f.upem)}
	hh := f.f.HHea()
	asc, desc := float64(hh.Ascender), float64(hh.Descender)
	m.Ascent = f.quantize(asc)
	m.Descent = -f.quantize(desc)
	m.LineGap = f.quantize(asc-desc+float64(hh.LineGap)) - m.Ascent - m.Descent
	if meta.HasOS2 && meta.UseTypo && meta.TypoAscender > 0 {
		m.Ascent = float64(meta.TypoAscender) / f.upem
		m.Descent = math.Abs(float64(meta.TypoDesc)) / f.upem
		m.LineGap = math.Max(0, float64(meta.TypoLineGap)/f.upem)
	}
	if m.LineGap < 0 {
		m.LineGap = 0
	}
	if !(m.Ascent > 0) {
		m.Ascent = 0.8
	}
	if !(m.Descent >= 0) {
		m.Descent = 0.2
	}
	if meta.XHeight > 0 {
		m.XHeight = float64(meta.XHeight) / f.upem
		m.HasXHeight = true
	}
	if meta.CapHeight > 0 {
		m.CapHeight = float64(meta.CapHeight) / f.upem
		m.HasCapHeight = true
	}
	if !(m.XHeight > 0) {
		m.XHeight = 0.5
	}
	if !(m.CapHeight > 0) {
		m.CapHeight = 0.7
	}
	m.UnderlinePosition = 0.1
	m.UnderlineThickness = 0.05
	if pt := f.f.Post(); pt != nil {
		if pt.UnderlineThickness > 0 {
			m.UnderlineThickness = float64(pt.UnderlineThickness) / f.upem
			m.UnderlinePosition = -float64(pt.UnderlinePosition)/f.upem + m.UnderlineThickness/2
		}
		m.ItalicAngle = pt.ItalicAngle
	}
	m.StrikeoutThickness = m.UnderlineThickness
	m.StrikeoutPosition = -m.XHeight / 2
	if meta.StrikeSize > 0 {
		m.StrikeoutThickness = float64(meta.StrikeSize) / f.upem
		m.StrikeoutPosition = -float64(meta.StrikePos)/f.upem + m.StrikeoutThickness/2
	}
	return m
}

func (f *sfntFace) Metrics() Metrics { return f.metrics }
func (f *sfntFace) Family() string   { return f.family }
func (f *sfntFace) Weight() int      { return f.weight }
func (f *sfntFace) Style() Style     { return f.style }
func (f *sfntFace) Stretch() int     { return f.stretch }
func (f *sfntFace) ID() uint64       { return f.id }

func (f *sfntFace) GlyphIndex(r rune) (g GlyphID, ok bool) {
	if f.cover != nil && !f.cover.contains(r) {
		return 0, false
	}
	if v, ok := f.fast.glyph(r); ok {
		return GlyphID(max(v, 0)), v > 0
	}
	f.mu.Lock()
	v, hit := f.runeMap[r]
	f.mu.Unlock()
	if hit {
		f.fast.setGlyph(r, v)
		return GlyphID(max(v, 0)), v > 0
	}
	idx := int32(-1)
	func() {
		defer func() { recover() }()
		if gi := f.f.GlyphIndex(r); gi != 0 {
			idx = int32(gi)
		}
	}()
	f.mu.Lock()
	if len(f.runeMap) >= maxRuneCache {
		clear(f.runeMap)
	}
	f.runeMap[r] = idx
	f.mu.Unlock()
	f.fast.setGlyph(r, idx)
	return GlyphID(max(idx, 0)), idx > 0
}

func (f *sfntFace) Advance(g GlyphID) float64 {
	if v, ok := f.fast.advance(g); ok {
		return v
	}
	f.mu.Lock()
	v, hit := f.advances[g]
	f.mu.Unlock()
	if hit {
		f.fast.setAdvance(g, v)
		return v
	}
	adv := 0.0
	func() {
		defer func() { recover() }()
		if a, ok := f.varAdvance(g); ok { // variable-font instance
			adv = a
			return
		}
		if a, _, ok := f.f.HMetric(sfnt.GlyphID(g)); ok {
			adv = f.quantize(float64(a))
		}
	}()
	if !finite(adv) || adv < -10 || adv > 10 {
		adv = 0
	}
	f.mu.Lock()
	if len(f.advances) >= maxRuneCache {
		clear(f.advances)
	}
	f.advances[g] = adv
	f.mu.Unlock()
	f.fast.setAdvance(g, adv)
	return adv
}

func (f *sfntFace) Kern(a, b GlyphID) float64 {
	key := uint32(a)<<16 | uint32(b)
	f.mu.Lock()
	v, hit := f.kerns[key]
	f.mu.Unlock()
	if hit {
		return v
	}
	k := 0.0
	func() {
		defer func() { recover() }()
		k = f.quantize(float64(f.f.Kern(sfnt.GlyphID(a), sfnt.GlyphID(b))))
	}()
	if !finite(k) || math.Abs(k) > 2 {
		k = 0
	}
	f.mu.Lock()
	if len(f.kerns) >= maxKernCache {
		clear(f.kerns)
	}
	f.kerns[key] = k
	f.mu.Unlock()
	return k
}

func (f *sfntFace) GlyphPath(g GlyphID) *gfx.Path {
	f.mu.Lock()
	p, hit := f.paths[g]
	f.mu.Unlock()
	if hit {
		return p
	}
	p = &gfx.Path{}
	func() {
		defer func() { recover() }()
		if f.varGlyphPath(g, p) { // variable-font instance
			return
		}
		b := f.buf()
		defer f.bufPool.Put(b)
		// CFF2 instances blend at their coordinates; other formats
		// ignore them (glyf variations are handled above).
		segs, err := f.f.LoadGlyphVar(b, sfnt.GlyphID(g), f.normCoords())
		if err != nil || len(segs) > maxGlyphPts {
			return
		}
		q := f.quantize
		ny := func(y float64) float64 { return 0 - q(y) } // y down; 0 - keeps +0
		for _, sg := range segs {
			a := &sg.Args
			switch sg.Op {
			case sfnt.SegMoveTo:
				p.Close()
				p.MoveTo(q(a[0].X), ny(a[0].Y))
			case sfnt.SegLineTo:
				p.LineTo(q(a[0].X), ny(a[0].Y))
			case sfnt.SegQuadTo:
				p.QuadTo(q(a[0].X), ny(a[0].Y), q(a[1].X), ny(a[1].Y))
			case sfnt.SegCubeTo:
				p.CubicTo(q(a[0].X), ny(a[0].Y), q(a[1].X), ny(a[1].Y), q(a[2].X), ny(a[2].Y))
			}
		}
		p.Close()
	}()
	f.mu.Lock()
	if len(f.paths) >= maxPathCache {
		clear(f.paths)
	}
	f.paths[g] = p
	f.mu.Unlock()
	return p
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// synthFace wraps a face to request synthetic bold and/or oblique.
type synthFace struct {
	Face
	bold, oblique bool
	id            uint64
}

func (s *synthFace) Synthetic() (bool, bool) { return s.bold, s.oblique }
func (s *synthFace) Weight() int {
	if s.bold {
		return 700
	}
	return s.Face.Weight()
}
func (s *synthFace) Style() Style {
	if s.oblique {
		return StyleOblique
	}
	return s.Face.Style()
}
func (s *synthFace) ID() uint64 { return s.Face.ID() }

func syntheticFlags(f Face) (bold, oblique bool) {
	if s, ok := f.(SyntheticFace); ok {
		return s.Synthetic()
	}
	return false, false
}

// baseFace unwraps fallback/synthetic wrappers.
func baseFace(f Face) Face {
	for {
		switch v := f.(type) {
		case *synthFace:
			f = v.Face
		case *invisibleFace:
			f = v.Face
		case *MatchedFace:
			f = v.primary
		default:
			return f
		}
	}
}

// syntheticObliqueSkew is tan(14°), the angle browsers use for synthetic oblique.
var syntheticObliqueSkew = math.Tan(14 * math.Pi / 180)

// glyphTransform returns the em→user transform for a glyph of face f at
// size, positioned at pen (x, y).
func glyphTransform(f Face, size, x, y float64) geom.Matrix {
	m := geom.Matrix{A: size, D: size, E: x, F: y}
	if _, obl := syntheticFlags(f); obl {
		// x' = x - skew*y (y is negative above the baseline → leans right)
		m.C = -syntheticObliqueSkew * size
	}
	return m
}
