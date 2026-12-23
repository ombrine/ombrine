package layout

import (
	"math"
	"strings"
	"sync"

	"browser/css"
	"browser/gfx/text"
)

// FontRatios returns a css.Engine.FontRatios hook: the ex, ch, cap and ic
// sizes of a style's primary font in db (the first available font of its
// font-family list, as text is laid out): ex from the OS/2 x-height (or
// the bounds of "x"), cap from the cap height (or "H"), ch and ic from the
// advances of "0" and "水".
func FontRatios(db func() *text.FontDB) func(cs *css.ComputedStyle) css.FontRatios {
	return func(cs *css.ComputedStyle) css.FontRatios {
		var d *text.FontDB
		if db != nil {
			d = db()
		}
		if d == nil || cs == nil {
			return css.FontRatios{}
		}
		w := int(cs.FontWeight)
		if w <= 0 {
			w = 400
		}
		st := int(cs.FontStretch)
		if st <= 0 {
			st = 100
		}
		key := ratioKey{d, d.Generation(), strings.Join(cs.FontFamily, "\x00"), w, styleOf(cs), st}
		rc := d.Attached(ratioCacheID{}, func() any { return &ratioCacheT{m: map[ratioKey]css.FontRatios{}} }).(*ratioCacheT)
		rc.mu.Lock()
		r, ok := rc.m[key]
		rc.mu.Unlock()
		if ok {
			return r
		}
		r = measureRatios(d.Match(cs.FontFamily, w, styleOf(cs), st))
		rc.mu.Lock()
		if len(rc.m) > 1024 {
			clear(rc.m)
		}
		rc.m[key] = r
		rc.mu.Unlock()
		return r
	}
}

type ratioKey struct {
	db      *text.FontDB
	gen     uint64
	family  string
	weight  int
	style   text.Style
	stretch int
}

// ratioCacheT caches font ratios per font database (text.FontDB.Attached;
// see fontCacheT for why not globally).
type ratioCacheT struct {
	mu sync.Mutex
	m  map[ratioKey]css.FontRatios
}

type ratioCacheID struct{}

// measureRatios measures face in em; zero fields mean "unknown" (the css
// package falls back to fixed ratios).
func measureRatios(face text.Face) (r css.FontRatios) {
	if face == nil {
		return r
	}
	defer func() {
		if recover() != nil { // defense in depth: never fail a style
			r = css.FontRatios{}
		}
	}()
	m := face.Metrics()
	r.Ex, r.Cap = m.XHeight, m.CapHeight
	// heights missing from the font: measure the glyphs instead
	if !m.HasXHeight {
		r.Ex = glyphHeight(face, 'x')
	}
	if !m.HasCapHeight {
		r.Cap = glyphHeight(face, 'H')
	}
	r.Ch = advanceEm(face, '0')
	r.Ic = advanceEm(face, '水')
	return r
}

// advanceEm and glyphHeight read the face in em (Advance and GlyphPath
// are in em units); 0 when the face has no glyph for ch.
func advanceEm(face text.Face, ch rune) float64 {
	g, ok := face.GlyphIndex(ch)
	if !ok {
		return 0
	}
	return face.Advance(g)
}

func glyphHeight(face text.Face, ch rune) float64 {
	g, ok := face.GlyphIndex(ch)
	if !ok {
		return 0
	}
	p := face.GlyphPath(g)
	if p == nil {
		return 0
	}
	h := -p.Bounds().Min.Y // y points down: the glyph top above the baseline
	if !(h > 0) || math.IsInf(h, 0) {
		return 0
	}
	return h
}
