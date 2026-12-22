package text

import (
	"math"
	"sync"
	"unicode/utf8"

	"browser/gfx/text/ot"
	"browser/gfx/text/segment"
)

// Shape converts s into positioned glyphs using face (a MatchedFace from
// FontDB.Match provides per-cluster font fallback), at size px. Cluster
// indices are byte offsets into s; in logical order they never decrease
// (glyphs of a reordered or ligated syllable share the cluster of its
// first character). Newlines and other control characters produce no
// glyphs; tabs render as spaces (layout handles tab stops).
//
// Text is itemized into runs of one face and script; each run is shaped
// with the OpenType engine (package ot): GSUB/GPOS features chosen per
// script and language, complex-script shapers, and the CSS feature
// settings in opts. Emoji clusters (VS16, ZWJ sequences, flags, skin
// tones, Emoji_Presentation characters) use a color emoji font when one
// is available.
func Shape(face Face, size float64, s string, opts ShapeOptions) Glyphs {
	if face == nil || !(size > 0) || math.IsInf(size, 0) {
		return nil
	}
	if _, ok := baseFace(face).(*sfntFace); !ok {
		return shapeSimple(face, size, s, opts)
	}
	sh := shaperPool.Get().(*shaper)
	defer shaperPool.Put(sh)
	return sh.shape(face, size, s, opts)
}

type shaper struct {
	runes []rune
	offs  []int
	buf   ot.Buffer
	feats []ot.FeatureSetting
}

var shaperPool = sync.Pool{New: func() any { return &shaper{} }}

type shapeRun struct {
	face   Face
	script ot.Script
	start  int // rune index
	end    int
}

func (sh *shaper) shape(face Face, size float64, s string, opts ShapeOptions) Glyphs {
	// decode
	sh.runes = sh.runes[:0]
	sh.offs = sh.offs[:0]
	for i, r := range s {
		if r == '\t' {
			r = ' '
		}
		if r < 0x20 || (r >= 0x7F && r < 0xA0) {
			continue
		}
		if opts.RTL {
			if m, ok := segment.MirrorRune(r); ok {
				r = m
			}
		}
		sh.runes = append(sh.runes, r)
		sh.offs = append(sh.offs, i)
	}
	out := make(Glyphs, 0, len(sh.runes))
	if len(sh.runes) == 0 {
		return out
	}
	sh.features(opts)
	runs := sh.itemize(face)
	for _, r := range runs {
		out = sh.shapeRun(out, r, size, s, opts)
	}
	finishGlyphs(out, s, opts)
	return out
}

func (sh *shaper) features(opts ShapeOptions) {
	f := sh.feats[:0]
	if opts.NoKerning {
		f = append(f, ot.FeatureSetting{Tag: "kern", Value: 0})
	}
	if opts.NoLigatures {
		f = append(f, ot.FeatureSetting{Tag: "liga", Value: 0}, ot.FeatureSetting{Tag: "clig", Value: 0})
	}
	if opts.LetterSpacing != 0 {
		for _, t := range []string{"liga", "clig", "dlig", "hlig", "calt"} {
			f = append(f, ot.FeatureSetting{Tag: t, Value: 0})
		}
	}
	for _, uf := range opts.Features {
		if len(uf.Tag) == 4 {
			f = append(f, ot.FeatureSetting{Tag: uf.Tag, Value: uf.Value})
		}
	}
	sh.feats = f
}

// clusterEnd returns the end of the cluster starting at rune index i: a
// base followed by marks, joiners, variation selectors, emoji modifiers,
// tags, ZWJ + pictographic, or a regional indicator pair.
func clusterEnd(rs []rune, i int) int {
	n := len(rs)
	j := i + 1
	if ot.IsRegionalIndicator(rs[i]) && j < n && ot.IsRegionalIndicator(rs[j]) {
		j++
	}
	for j < n {
		r := rs[j]
		switch {
		case r < 0x300:
			return j
		case r == 0x200D:
			j++
			if j < n && ot.IsExtendedPictographic(rs[j]) {
				j++
			}
			continue
		case r == 0x200C, r >= 0x1F3FB && r <= 0x1F3FF, r >= 0xE0020 && r <= 0xE007F,
			r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF:
			j++
			continue
		case ot.IsMark(r):
			j++
			continue
		}
		return j
	}
	return j
}

// emojiPresentation reports whether a cluster should render as a color
// emoji (UTS #51 presentation rules).
func emojiPresentation(cl []rune) bool {
	base := cl[0]
	if base < 0x23 || (len(cl) == 1 && base < 0x231A) {
		// nothing below U+231A has default emoji presentation; sequences
		// (keycaps, VS16) are checked below
		return false
	}
	text := false
	for _, r := range cl[1:] {
		switch {
		case r == 0xFE0F, r == 0x20E3:
			return ot.IsEmoji(base) || base == 0x20E3
		case r == 0xFE0E:
			text = true
		case r >= 0x1F3FB && r <= 0x1F3FF:
			return true
		case r == 0x200D:
			return ot.IsExtendedPictographic(base)
		case r >= 0xE0020 && r <= 0xE007F:
			return base == 0x1F3F4 // tag sequence flags
		}
	}
	if text {
		return false
	}
	if ot.IsRegionalIndicator(base) {
		return len(cl) >= 2
	}
	return ot.IsEmojiPresentation(base)
}

func sameFace(a, b Face) bool {
	if a == b {
		return true
	}
	if isInvisible(a) != isInvisible(b) {
		return false
	}
	if baseFace(a) != baseFace(b) {
		return false
	}
	ab, ao := syntheticFlags(a)
	bb, bo := syntheticFlags(b)
	return ab == bb && ao == bo
}

func faceCovers(f Face, cl []rune) bool {
	for _, r := range cl {
		if ot.IsDefaultIgnorable(r) || r == 0x20E3 {
			continue
		}
		if _, ok := f.GlyphIndex(r); !ok {
			return false
		}
	}
	return true
}

// itemize splits the text into runs of one face and one script.
func (sh *shaper) itemize(face Face) []shapeRun {
	rs := sh.runes
	mf, _ := face.(*MatchedFace)
	var list []Face
	if mf != nil {
		list = mf.list
	} else {
		list = []Face{face}
	}
	var runs []shapeRun
	var cur shapeRun
	curScript := ot.ScriptCommon
	// first strong script for leading common characters
	for _, r := range rs {
		if sc := ot.ScriptOf(r); sc != ot.ScriptCommon && sc != ot.ScriptInherited && sc != ot.ScriptUnknown {
			curScript = sc
			break
		}
	}
	var last Face
	lastColor := false
	// segmented web font families pick a face per character by
	// unicode-range: no shortcut keeps ASCII in the previous run's face
	segmented := false
	for _, f := range list {
		if _, ok := f.(*segFace); ok {
			segmented = true
		}
	}
	for i := 0; i < len(rs); {
		j := clusterEnd(rs, i)
		cl := rs[i:j]
		base := cl[0]
		var f Face
		emoji := emojiPresentation(cl)
		if emoji {
			f = emojiFace(list, mf, base)
		}
		if f == nil {
			// ASCII (spaces, digits, punctuation) stays in the previous
			// run's face for shaping continuity, except after emoji:
			// color fonts carry wide spaces and emoji-style digits.
			if last != nil && !segmented && base < 0x80 && !isASCIILetter(base) && j == i+1 && !lastColor && !isInvisible(last) {
				if _, ok := last.GlyphIndex(base); ok {
					f = last
				}
			}
		}
		blocked := false
		if f == nil {
			for _, lf := range list {
				rf, b := coverFace(lf, cl)
				if rf != nil {
					f = rf
					break
				}
				blocked = blocked || b
			}
		}
		if f == nil {
			if mf != nil {
				f = mf.FaceForRune(base)
			} else {
				f = face
			}
		}
		if blocked {
			// the web font for this text is in its font-display
			// block period: reserve the fallback's advances, draw nothing
			f = invisible(f)
		}
		if f != last {
			last, lastColor = f, isColorFace(f)
		}
		sc := ot.ScriptOf(base)
		if sc == ot.ScriptCommon || sc == ot.ScriptInherited || sc == ot.ScriptUnknown {
			sc = curScript
			if emoji || isColorFace(f) {
				// emoji clusters never take the script of the text
				// before them: an Indic shaper would break ZWJ
				// sequences and regional-indicator flags apart
				sc = ot.ScriptCommon
			}
		} else {
			curScript = sc
		}
		if cur.face == nil {
			cur = shapeRun{face: f, script: sc, start: i, end: j}
		} else if sameFace(cur.face, f) && cur.script == sc {
			cur.end = j
		} else {
			runs = append(runs, cur)
			cur = shapeRun{face: f, script: sc, start: i, end: j}
		}
		i = j
	}
	if cur.face != nil {
		runs = append(runs, cur)
	}
	return runs
}

func isASCIILetter(r rune) bool { return r|0x20 >= 'a' && r|0x20 <= 'z' }

// emojiFace returns a color font covering base: a listed color face, else
// the database's emoji family.
func emojiFace(list []Face, mf *MatchedFace, base rune) Face {
	for _, f := range list {
		if isColorFace(f) {
			if _, ok := f.GlyphIndex(base); ok {
				return f
			}
		}
	}
	if mf == nil || mf.db == nil {
		return nil
	}
	return mf.db.emojiFace(base, mf.weight, mf.style, mf.stretch)
}

// emojiFace returns the face of the generic "emoji" family if it is a
// color font covering r.
func (db *FontDB) emojiFace(r rune, weight int, style Style, stretch int) Face {
	db.mu.Lock()
	faces := db.lookupFamily("emoji")
	var f Face
	if len(faces) > 0 {
		e := matchInFamily(faces, weight, StyleNormal, stretch)
		if db.hasRune(e, r) {
			if sf := db.load(e); sf != nil {
				f = sf
			}
		}
	}
	db.mu.Unlock()
	if f != nil && !isColorFace(f) {
		return nil
	}
	return f
}

func (sh *shaper) shapeRun(out Glyphs, r shapeRun, size float64, s string, opts ShapeOptions) Glyphs {
	face := r.face
	if len(opts.Variations) > 0 || hasOpsz(face) {
		face = Instance(face, withOpsz(face, opts.Variations, size))
	}
	sf, ok := baseFace(face).(*sfntFace)
	if ok && sf.adj != nil {
		size *= sf.adj.size // @font-face size-adjust
	}
	if !ok {
		// non-OpenType face: per-character shaping of the substring
		a := sh.offs[r.start]
		b := len(s)
		if r.end < len(sh.offs) {
			b = sh.offs[r.end]
		}
		for _, g := range shapeSimple(face, size, s[a:b], ShapeOptions{NoKerning: opts.NoKerning, NoLigatures: opts.NoLigatures}) {
			g.Cluster += a
			out = append(out, g)
		}
		return out
	}
	buf := &sh.buf
	buf.Reset()
	for i := r.start; i < r.end; i++ {
		buf.AddRune(sh.runes[i], sh.offs[i])
	}
	upem := float64(sf.metrics.UnitsPerEm)
	if upem <= 0 {
		upem = 1000
	}
	ff := &otFuncs{f: sf, upem: upem, cm: sf.otState().cmap}
	feats := sh.feats
	if sf.adj != nil && len(sf.adj.feats) > 0 {
		// @font-face font-feature-settings come before the properties'
		feats = append(append(make([]ot.FeatureSetting, 0, len(sf.adj.feats)+len(feats)), sf.adj.feats...), feats...)
	}
	sf.otFont().Shape(ff, buf, ot.Params{Script: r.script, Language: opts.Language, RTL: opts.RTL, Features: feats})
	scale := size / upem
	start := len(out)
	for i, gi := range buf.Info {
		p := buf.Pos[i]
		out = append(out, Glyph{Face: face, ID: GlyphID(gi.Glyph), Size: size, Cluster: gi.Cluster,
			Advance: p.XAdvance * scale, XOffset: p.XOffset * scale, YOffset: -p.YOffset * scale})
	}
	if opts.RTL {
		// back to logical order; finishGlyphs reverses the whole line
		g := out[start:]
		for a, b := 0, len(g)-1; a < b; a, b = a+1, b-1 {
			g[a], g[b] = g[b], g[a]
		}
	}
	return out
}

// finishGlyphs (glyphs in logical order) makes clusters monotonic, adds
// letter/word spacing per cluster, converts to visual order and sets pen
// positions.
func finishGlyphs(out Glyphs, s string, opts ShapeOptions) {
	for i := len(out) - 2; i >= 0; i-- {
		if out[i].Cluster > out[i+1].Cluster {
			out[i].Cluster = out[i+1].Cluster
		}
	}
	if opts.LetterSpacing != 0 || opts.WordSpacing != 0 {
		for i := range out {
			if i+1 < len(out) && out[i+1].Cluster == out[i].Cluster {
				continue // not the last glyph of its cluster
			}
			out[i].Advance += opts.LetterSpacing
			if opts.WordSpacing != 0 {
				c := out[i].Cluster
				if c >= 0 && c < len(s) {
					r, _ := utf8.DecodeRuneInString(s[c:])
					if isWordSeparator(r) {
						out[i].Advance += opts.WordSpacing
					}
				}
			}
		}
	}
	if opts.RTL {
		for a, b := 0, len(out)-1; a < b; a, b = a+1, b-1 {
			out[a], out[b] = out[b], out[a]
		}
	}
	x := 0.0
	for i := range out {
		out[i].X = x
		x += out[i].Advance
	}
}

// hasOpsz reports whether face has an optical size axis (applied
// automatically from the font size, as CSS font-optical-sizing: auto).
func hasOpsz(face Face) bool {
	sf, ok := baseFace(face).(*sfntFace)
	if !ok || sf.varData() == nil {
		return false
	}
	for _, a := range VariationAxes(face) {
		if a.Tag == "opsz" {
			return true
		}
	}
	return false
}

func withOpsz(face Face, vars []Variation, size float64) []Variation {
	if !hasOpsz(face) {
		return vars
	}
	for _, v := range vars {
		if v.Tag == "opsz" {
			return vars
		}
	}
	return append([]Variation{{Tag: "opsz", Value: size}}, vars...)
}
