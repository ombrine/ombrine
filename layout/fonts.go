package layout

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/gfx/text"
)

// fontInfo is a matched face at a size with scaled metrics (px).
type fontInfo struct {
	face                  text.Face
	size                  float64
	ascent, descent, gap  float64
	xHeight, capHeight    float64
	ulPos, ulThick        float64
	strikePos, strikeThik float64
	space                 float64
	zeroW                 float64
	smcp                  atomic.Int32 // 0 unknown, 1 face has smcp, 2 not
}

func (f *fontInfo) normalLineHeight() float64 {
	return f.ascent + f.descent + f.gap
}

type fontKey struct {
	db      *text.FontDB
	dbGen   uint64 // FontDB generation (web fonts added later rematch)
	family  string
	weight  int
	style   text.Style
	stretch int
	size    float64
}

// fontCacheT caches matched fonts across layouts. There is one per font
// database (text.FontDB.Attached), never a global one keyed by the
// database: a document database holds the document's web fonts, whose load
// callbacks reference the page, so a global cache kept closed pages alive.
type fontCacheT struct {
	mu sync.Mutex
	m  map[fontKey]*fontInfo
}

type fontCacheID struct{}

var nilDBFonts = &fontCacheT{m: map[fontKey]*fontInfo{}} // for a nil database

func fontCacheOf(db *text.FontDB) *fontCacheT {
	if db == nil {
		return nilDBFonts
	}
	return db.Attached(fontCacheID{}, func() any { return &fontCacheT{m: map[fontKey]*fontInfo{}} }).(*fontCacheT)
}

func styleOf(cs *css.ComputedStyle) text.Style {
	switch cs.FontStyle.Kind {
	case css.FontStyleKindItalic:
		return text.StyleItalic
	case css.FontStyleKindOblique:
		return text.StyleOblique
	}
	return text.StyleNormal
}

func fontSizeOf(cs *css.ComputedStyle) float64 {
	s := cs.FontSize
	if !(s >= 0) || math.IsInf(s, 0) {
		return 16
	}
	if s > 10000 {
		s = 10000
	}
	return s
}

// font returns the font for a computed style.
func (l *lctx) font(cs *css.ComputedStyle) *fontInfo {
	size := fontSizeOf(cs)
	w := int(cs.FontWeight)
	if w <= 0 {
		w = 400
	}
	st := int(cs.FontStretch)
	if st <= 0 {
		st = 100
	}
	fam := ""
	if len(cs.FontFamily) == 1 {
		fam = cs.FontFamily[0]
	} else if len(cs.FontFamily) > 1 {
		fam = strings.Join(cs.FontFamily, "\x00")
	}
	key := fontKey{l.fonts, l.fontGen, fam, w, styleOf(cs), st, size}
	if f := l.fontLocal[key]; f != nil {
		return f
	}
	fc := fontCacheOf(l.fonts)
	fc.mu.Lock()
	f := fc.m[key]
	fc.mu.Unlock()
	if f == nil {
		f = newFontInfo(l.fonts, cs.FontFamily, w, styleOf(cs), st, size)
		fc.mu.Lock()
		if len(fc.m) > 4096 {
			clear(fc.m)
		}
		fc.m[key] = f
		fc.mu.Unlock()
	}
	l.fontLocal[key] = f
	return f
}

func newFontInfo(db *text.FontDB, families []string, weight int, style text.Style, stretch int, size float64) *fontInfo {
	face := db.Match(families, weight, style, stretch)
	f := &fontInfo{face: face, size: size}
	if face == nil {
		f.ascent, f.descent = size*0.8, size*0.2
		f.space = size * 0.25
		f.zeroW = size * 0.5
		return f
	}
	m := text.MetricsAt(face, size)
	f.ascent, f.descent, f.gap = roundFontMetrics(m.Ascent, m.Descent, m.LineGap)
	if f.ascent+f.descent <= 0 {
		f.ascent, f.descent = size*0.8, size*0.2
	}
	f.xHeight = m.XHeight
	if f.xHeight <= 0 {
		f.xHeight = size * 0.5
	}
	f.capHeight = m.CapHeight
	if f.capHeight <= 0 {
		f.capHeight = size * 0.7
	}
	f.ulPos, f.ulThick = m.UnderlinePosition, m.UnderlineThickness
	if f.ulThick <= 0 {
		f.ulThick = math.Max(1, size/14)
	}
	if f.ulPos <= 0 {
		f.ulPos = size * 0.1
	}
	f.strikePos, f.strikeThik = m.StrikeoutPosition, m.StrikeoutThickness
	if f.strikePos >= 0 {
		f.strikePos = -f.xHeight / 2
	}
	if f.strikeThik <= 0 {
		f.strikeThik = f.ulThick
	}
	f.space = text.Measure(face, size, " ", text.ShapeOptions{})
	f.zeroW = text.Measure(face, size, "0", text.ShapeOptions{})
	return f
}

// roundFontMetrics rounds ascent, descent and line gap to whole pixels
// separately, as Blink does (FontMetrics::AscentDescentWithHacks): the
// line boxes, inline box content areas and line-height: normal then match
// Chromium's. Tiny fonts (ascent < 3px or ascent+descent < 2px) keep
// fractional values so that their baselines stay distinct.
func roundFontMetrics(asc, desc, gap float64) (float64, float64, float64) {
	if !(asc >= 0) || !(desc >= -asc) || math.IsInf(asc+desc, 0) {
		return asc, desc, gap
	}
	if asc < 3 || asc+desc < 2 {
		return asc, desc, math.Round(math.Max(0, gap))
	}
	return math.Round(asc), math.Round(desc), math.Round(math.Max(0, gap))
}

// measure returns the advance width of s in style cs.
func (l *lctx) measure(cs *css.ComputedStyle, s string) float64 {
	f := l.font(cs)
	if f.face == nil {
		return float64(len(s)) * f.size * 0.5
	}
	return l.shape(cs, f, s, false, "").Width()
}

// shape shapes s in style cs with font f (l.font(cs)), synthesizing small
// caps when the face has no smcp feature.
func (l *lctx) shape(cs *css.ComputedStyle, f *fontInfo, s string, rtl bool, lang string) text.Glyphs {
	if f == nil || f.face == nil {
		return nil
	}
	o := l.shapeOpts(cs, rtl)
	o.Language = lang
	return shapeWith(f, s, o, synthCapsFor(cs, f))
}

func (l *lctx) shapeOpts(cs *css.ComputedStyle, rtl bool) text.ShapeOptions {
	o := text.ShapeOptions{RTL: rtl, NoKerning: cs.FontKerning == css.FontKerningNone,
		NoLigatures: noLigatures(cs.FontVariantLigatures)}
	if !cs.LetterSpacing.IsNormal() {
		o.LetterSpacing = clampf(cs.LetterSpacing.ResolvePx(fontSizeOf(cs)))
	}
	if !cs.WordSpacing.IsNormal() {
		o.WordSpacing = clampf(cs.WordSpacing.ResolvePx(fontSizeOf(cs)))
	}
	o.Features = fontFeatures(cs)
	o.Variations = l.fontVariations(cs)
	return o
}

// fontFeatures maps font-variant-* and font-feature-settings to OpenType
// feature settings (later entries win), or nil when all are normal.
func fontFeatures(cs *css.ComputedStyle) []text.Feature {
	lig, num, ea := cs.FontVariantLigatures, cs.FontVariantNumeric, cs.FontVariantEastAsian
	if (lig == "" || lig == "normal") && (num == "" || num == "normal") && (ea == "" || ea == "normal") &&
		cs.FontVariantCaps == css.FontVariantCapsNormal && cs.FontVariantPosition == css.FontVariantPositionNormal &&
		len(cs.FontFeatureSettings) == 0 {
		return nil
	}
	var out []text.Feature
	on := func(tags ...string) {
		for _, t := range tags {
			out = append(out, text.Feature{Tag: t, Value: 1})
		}
	}
	off := func(tags ...string) {
		for _, t := range tags {
			out = append(out, text.Feature{Tag: t, Value: 0})
		}
	}
	for _, kw := range strings.Fields(lig) {
		switch kw {
		case "none":
			off("liga", "clig", "dlig", "hlig", "calt")
		case "common-ligatures":
			on("liga", "clig")
		case "no-common-ligatures":
			off("liga", "clig")
		case "discretionary-ligatures":
			on("dlig")
		case "no-discretionary-ligatures":
			off("dlig")
		case "historical-ligatures":
			on("hlig")
		case "no-historical-ligatures":
			off("hlig")
		case "contextual":
			on("calt")
		case "no-contextual":
			off("calt")
		}
	}
	switch cs.FontVariantCaps {
	case css.FontVariantCapsSmallCaps:
		on("smcp")
	case css.FontVariantCapsAllSmallCaps:
		on("smcp", "c2sc")
	case css.FontVariantCapsPetiteCaps:
		on("pcap")
	case css.FontVariantCapsAllPetiteCaps:
		on("pcap", "c2pc")
	case css.FontVariantCapsUnicase:
		on("unic")
	case css.FontVariantCapsTitlingCaps:
		on("titl")
	}
	for _, kw := range strings.Fields(num) {
		switch kw {
		case "lining-nums":
			on("lnum")
		case "oldstyle-nums":
			on("onum")
		case "proportional-nums":
			on("pnum")
		case "tabular-nums":
			on("tnum")
		case "diagonal-fractions":
			on("frac")
		case "stacked-fractions":
			on("afrc")
		case "ordinal":
			on("ordn")
		case "slashed-zero":
			on("zero")
		}
	}
	for _, kw := range strings.Fields(ea) {
		switch kw {
		case "jis78":
			on("jp78")
		case "jis83":
			on("jp83")
		case "jis90":
			on("jp90")
		case "jis04":
			on("jp04")
		case "simplified":
			on("smpl")
		case "traditional":
			on("trad")
		case "full-width":
			on("fwid")
		case "proportional-width":
			on("pwid")
		case "ruby":
			on("ruby")
		}
	}
	switch cs.FontVariantPosition {
	case css.FontVariantPositionSub:
		on("subs")
	case css.FontVariantPositionSuper:
		on("sups")
	}
	for i, ff := range cs.FontFeatureSettings {
		if i >= 64 {
			break
		}
		if len(ff.Tag) != 4 {
			continue
		}
		v := ff.Value
		if !(v >= 0) {
			v = 0
		}
		if v > 65535 {
			v = 65535
		}
		out = append(out, text.Feature{Tag: ff.Tag, Value: int(v)})
	}
	return out
}

// fontVariations maps font-variation-settings and font-optical-sizing to
// variable-font axis settings (nil when there are none).
func (l *lctx) fontVariations(cs *css.ComputedStyle) []text.Variation {
	if len(cs.FontVariationSettings) == 0 && cs.FontOpticalSizing != css.FontOpticalSizingNone {
		return nil
	}
	var out []text.Variation
	if cs.FontOpticalSizing == css.FontOpticalSizingNone {
		if f := l.font(cs); f.face != nil {
			for _, a := range text.VariationAxes(f.face) {
				if a.Tag == "opsz" {
					out = append(out, text.Variation{Tag: "opsz", Value: a.Default})
				}
			}
		}
	}
	for i, v := range cs.FontVariationSettings {
		if i >= 64 {
			break
		}
		if len(v.Tag) == 4 && !math.IsNaN(v.Value) && !math.IsInf(v.Value, 0) {
			out = append(out, text.Variation{Tag: v.Tag, Value: v.Value})
		}
	}
	return out
}

// sameShaping reports whether two option sets shape text identically, so
// that adjacent items can be shaped together.
func sameShaping(a, b *text.ShapeOptions) bool {
	if a.LetterSpacing != b.LetterSpacing || a.WordSpacing != b.WordSpacing || a.NoKerning != b.NoKerning ||
		a.NoLigatures != b.NoLigatures || a.RTL != b.RTL || a.Language != b.Language ||
		len(a.Features) != len(b.Features) || len(a.Variations) != len(b.Variations) {
		return false
	}
	for i := range a.Features {
		if a.Features[i] != b.Features[i] {
			return false
		}
	}
	for i := range a.Variations {
		if a.Variations[i] != b.Variations[i] {
			return false
		}
	}
	return true
}

// synthCaps is the kind of synthesized small caps to apply.
type synthCaps uint8

const (
	capsNone  synthCaps = iota
	capsLower           // small-caps, petite-caps: lowercase letters become small capitals
	capsAll             // all-small-caps, all-petite-caps: all cased letters
	capsUpper           // unicase: uppercase letters become small capitals
)

// smallCapsScale is Blink's font size multiplier for synthesized small caps.
const smallCapsScale = 0.7

// synthCapsFor returns the small caps synthesis needed for cs with font f:
// none when the face has real small capitals (smcp).
func synthCapsFor(cs *css.ComputedStyle, f *fontInfo) synthCaps {
	var k synthCaps
	switch cs.FontVariantCaps {
	case css.FontVariantCapsSmallCaps, css.FontVariantCapsPetiteCaps:
		k = capsLower
	case css.FontVariantCapsAllSmallCaps, css.FontVariantCapsAllPetiteCaps:
		k = capsAll
	case css.FontVariantCapsUnicase:
		k = capsUpper
	default:
		return capsNone
	}
	if f.hasSmallCaps() {
		return capsNone
	}
	return k
}

// hasSmallCaps reports whether the font's face substitutes lowercase
// letters with the smcp feature (probed once by shaping "a").
func (f *fontInfo) hasSmallCaps() bool {
	switch f.smcp.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	has := false
	if f.face != nil {
		a := text.Shape(f.face, f.size, "a", text.ShapeOptions{})
		b := text.Shape(f.face, f.size, "a", text.ShapeOptions{Features: []text.Feature{{Tag: "smcp", Value: 1}}})
		has = len(a) == 1 && len(b) == 1 && a[0].ID != b[0].ID
	}
	if has {
		f.smcp.Store(1)
	} else {
		f.smcp.Store(2)
	}
	return has
}

// shapeWith shapes s with font f and options o, synthesizing small caps
// (uppercase letters at 70% size) for runs selected by caps.
func shapeWith(f *fontInfo, s string, o text.ShapeOptions, caps synthCaps) text.Glyphs {
	if caps == capsNone {
		return text.Shape(f.face, f.size, s, o)
	}
	small := func(r rune) bool {
		switch caps {
		case capsLower:
			return unicode.IsLower(r) && unicode.ToUpper(r) != r || r == 'ß'
		case capsAll:
			return unicode.IsLower(r) && unicode.ToUpper(r) != r || r == 'ß' || unicode.IsUpper(r)
		case capsUpper:
			return unicode.IsUpper(r)
		}
		return false
	}
	type seg struct {
		start, end int
		small      bool
	}
	var segs []seg
	for i, r := range s {
		sm := small(r)
		if n := len(segs); n > 0 && segs[n-1].small == sm {
			segs[n-1].end = i + utf8.RuneLen(r)
			continue
		}
		segs = append(segs, seg{i, i + max(1, utf8.RuneLen(r)), sm})
	}
	if len(segs) == 1 && !segs[0].small {
		return text.Shape(f.face, f.size, s, o)
	}
	parts := make([]text.Glyphs, len(segs))
	for k, sg := range segs {
		sub := s[sg.start:sg.end]
		if !sg.small {
			g := text.Shape(f.face, f.size, sub, o)
			for i := range g {
				g[i].Cluster += sg.start
			}
			parts[k] = g
			continue
		}
		// uppercase rune by rune, remembering where each came from
		var ub strings.Builder
		var from []int // byte offset in sub for each byte of ub
		for i, r := range sub {
			u := strings.ToUpper(string(r))
			if r == 'ß' {
				u = "SS"
			}
			for j := 0; j < len(u); j++ {
				from = append(from, i)
			}
			ub.WriteString(u)
		}
		g := text.Shape(f.face, f.size*smallCapsScale, ub.String(), o)
		for i := range g {
			c := g[i].Cluster
			if c >= 0 && c < len(from) {
				c = from[c]
			} else {
				c = len(sub)
			}
			g[i].Cluster = sg.start + c
		}
		parts[k] = g
	}
	if o.RTL {
		for a, b := 0, len(parts)-1; a < b; a, b = a+1, b-1 {
			parts[a], parts[b] = parts[b], parts[a]
		}
	}
	var out text.Glyphs
	x := 0.0
	for _, p := range parts {
		for _, g := range p {
			g.X = x + (g.X - p[0].X)
			out = append(out, g)
		}
		x += p.Width()
	}
	// re-base pen positions on the advances
	x = 0
	for i := range out {
		out[i].X = x
		x += out[i].Advance
	}
	return out
}

// lineHeight returns the used line-height of cs (px).
func (l *lctx) lineHeight(cs *css.ComputedStyle, f *fontInfo) float64 {
	switch cs.LineHeight.Kind {
	case css.LineHeightNumber:
		return clampf(cs.LineHeight.Value * f.size)
	case css.LineHeightLength:
		return clampf(cs.LineHeight.Value)
	}
	return f.normalLineHeight()
}

func itoa(i int) string { return strconv.Itoa(i) }

// noLigatures reports whether font-variant-ligatures turns off the
// standard ligatures.
func noLigatures(v string) bool {
	return v == "none" || strings.Contains(v, "no-common-ligatures")
}
