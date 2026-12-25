package ot

import (
	"fmt"
	"sort"
)

// FontFuncs provides character mapping and metrics (font units).
type FontFuncs interface {
	// NominalGlyph maps a character through the cmap.
	NominalGlyph(r rune) (uint16, bool)
	// Advance returns the horizontal advance of g in font units.
	Advance(g uint16) float64
}

// VariationGlypher is optionally implemented by FontFuncs (cmap format 14).
type VariationGlypher interface {
	VariationGlyph(r, vs rune) (uint16, bool)
}

// Extentser is optionally implemented by FontFuncs: glyph bounds in font
// units, y up. Used for fallback mark positioning.
type Extentser interface {
	Extents(g uint16) (xMin, yMin, xMax, yMax float64, ok bool)
}

// LegacyKerner is optionally implemented by FontFuncs: pair kerning from
// the 'kern' table, used when GPOS has no kern feature.
type LegacyKerner interface {
	LegacyKern(a, b uint16) float64
}

// Params are the shaping parameters of one run.
type Params struct {
	Script   Script // ISO 15924 code; "" = detect from the text
	Language string // BCP 47
	RTL      bool
	Features []FeatureSetting
}

type shapeCtx struct {
	f      *Font
	ff     FontFuncs
	buf    *Buffer
	plan   *plan
	rtl    bool
	script Script
	vs     VariationGlypher
	ext    Extentser
}

// Shape shapes buf (characters in logical order) into glyphs in visual
// order with positions. It never panics: on internal failure the buffer
// is shaped with plain cmap mapping and advances, and an error returned.
func (f *Font) Shape(ff FontFuncs, buf *Buffer, p Params) (err error) {
	if f == nil {
		f = New(nil, nil, nil)
	}
	orig := append([]GlyphInfo(nil), buf.Info...)
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("ot: shaping panic: %v", r)
			buf.Info = orig
			simpleShape(ff, buf, p.RTL)
		}
	}()
	f.shape(ff, buf, p)
	if buf.failed {
		err = fmt.Errorf("ot: shaping budget exceeded")
	}
	return err
}

// simpleShape maps characters to nominal glyphs with default advances.
func simpleShape(ff FontFuncs, buf *Buffer, rtl bool) {
	w := 0
	for _, in := range buf.Info {
		if IsDefaultIgnorable(in.Codepoint) {
			continue
		}
		g, _ := ff.NominalGlyph(in.Codepoint)
		in.Glyph = g
		buf.Info[w] = in
		w++
	}
	buf.Info = buf.Info[:w]
	buf.Pos = make([]GlyphPos, w)
	for i := range buf.Info {
		buf.Pos[i].XAdvance = ff.Advance(buf.Info[i].Glyph)
	}
	if rtl {
		buf.reverseRange(0, len(buf.Info))
	}
}

// DetectScript returns the first strong script of the buffer content.
func DetectScript(rs []rune) Script {
	for _, r := range rs {
		s := ScriptOf(r)
		if s != ScriptCommon && s != ScriptInherited && s != ScriptUnknown {
			return s
		}
	}
	return ScriptCommon
}

func (f *Font) shape(ff FontFuncs, buf *Buffer, p Params) {
	n := len(buf.Info)
	buf.ops = 0
	buf.failed = false
	buf.maxOps = max(minOps, n*maxOpsFactor)
	buf.maxLen = max(minMaxLen, n*maxLenFactor)
	buf.rtl = p.RTL
	buf.serial = 0
	script := p.Script
	if script == "" {
		rs := make([]rune, 0, min(n, 64))
		for i := 0; i < n && i < 64; i++ {
			rs = append(rs, buf.Info[i].Codepoint)
		}
		script = DetectScript(rs)
	}
	pl := f.getPlan(script, p.Language, p.RTL, p.Features)
	sc := &shapeCtx{f: f, ff: ff, buf: buf, plan: pl, rtl: p.RTL, script: script}
	sc.vs, _ = ff.(VariationGlypher)
	sc.ext, _ = ff.(Extentser)

	setUnicodeProps(buf)
	if pl.shaper.insertDottedCircle {
		// done by the shaper's syllable code
	}
	formClusters(buf)
	if pl.shaper.preprocess != nil {
		pl.shaper.preprocess(sc)
	}
	sc.normalize()
	for i := range buf.Info {
		buf.Info[i].Mask = pl.globalMask
	}
	if pl.shaper.setupMasks != nil {
		pl.shaper.setupMasks(sc)
	}
	// glyph properties
	f.setGlyphProps(buf)

	// GSUB, or AAT morx for fonts that have only that (Apple Color Emoji)
	if f.gsub == nil && f.morx != nil {
		sc.applyMorx()
	} else {
		sc.applyStages(0)
	}
	if pl.shaper.postprocessGlyphs != nil {
		pl.shaper.postprocessGlyphs(sc)
	}

	// positioning
	if cap(buf.Pos) >= len(buf.Info) {
		buf.Pos = buf.Pos[:len(buf.Info)]
		clear(buf.Pos)
	} else {
		buf.Pos = make([]GlyphPos, len(buf.Info))
	}
	for i := range buf.Info {
		buf.Pos[i].XAdvance = ff.Advance(buf.Info[i].Glyph)
	}
	if pl.zeroMarks == zeroMarksEarly {
		zeroMarkWidths(buf, false)
	}
	sc.applyStages(1)
	if pl.zeroMarks == zeroMarksLate {
		zeroMarkWidths(buf, !pl.applyGPOS && !buf.rtl)
	}
	if pl.fallbackPos && sc.ext != nil {
		sc.fallbackMarkPosition()
	}
	if !pl.hasGPOSKern && !pl.kernOff {
		if k, ok := ff.(LegacyKerner); ok {
			legacyKern(buf, k)
		}
	}
	propagateAttachments(buf.Pos, buf.rtl)
	hideIgnorables(buf)
	if buf.rtl {
		buf.reverseRange(0, len(buf.Info))
	}
}

func (sc *shapeCtx) applyStages(table int) {
	lt := sc.f.gsub
	if table == 1 {
		lt = sc.f.gpos
	}
	c := &applyCtx{f: sc.f, lt: lt, buf: sc.buf, gpos: table == 1, rtl: sc.rtl}
	for _, st := range sc.plan.stages[table] {
		if lt != nil {
			for _, l := range st.lookups {
				if sc.buf.failed {
					break
				}
				if !sc.bufferMayMatch(lt, l.index) {
					continue
				}
				c.applyLookupPass(l.index, l.mask, l.autoZWJ, l.autoZWNJ, l.perSyllable, l.random)
			}
		}
		if st.pause != nil && !sc.buf.failed {
			st.pause(sc)
		}
	}
}

// bufferMayMatch is a cheap check that some glyph may start the lookup.
func (sc *shapeCtx) bufferMayMatch(lt *layoutTable, li int) bool {
	if li >= len(lt.lookups) {
		return false
	}
	d := lt.lookups[li].digest
	for i := range sc.buf.Info {
		if d.may(sc.buf.Info[i].Glyph) {
			return true
		}
	}
	return false
}

func (f *Font) setGlyphProps(buf *Buffer) {
	for i := range buf.Info {
		g := &buf.Info[i]
		if f.hasGlyphClasses {
			g.props = f.glyphPropsFor(g.Glyph)
		} else {
			// synthesize from Unicode: non-spacing marks are marks
			if g.gc() == GCMn && !g.isIgnorable() {
				g.props = gpMark
			} else {
				g.props = gpBase
			}
		}
	}
}

// ---- unicode properties and clusters ----

func setUnicodeProps(buf *Buffer) {
	info := buf.Info
	for i := 0; i < len(info); i++ {
		setCharProps(&info[i])
		r := info[i].Codepoint
		switch {
		case r >= 0x1F3FB && r <= 0x1F3FF:
			info[i].uprops |= upContinues
		case i > 0 && IsRegionalIndicator(r):
			if IsRegionalIndicator(info[i-1].Codepoint) && info[i-1].uprops&upContinues == 0 {
				info[i].uprops |= upContinues
			}
		case info[i].isZWJ():
			info[i].uprops |= upContinues
			if i+1 < len(info) && IsExtendedPictographic(info[i+1].Codepoint) {
				i++
				setCharProps(&info[i])
				info[i].uprops |= upContinues
			}
		case r >= 0xFF9E && r <= 0xFF9F, r >= 0xE0020 && r <= 0xE007F:
			info[i].uprops |= upContinues
		}
	}
}

func setCharProps(g *GlyphInfo) {
	r := g.Codepoint
	gc := GeneralCategory(r)
	p := uint16(gc)
	if r >= 0x80 {
		if IsDefaultIgnorable(r) {
			p |= upIgnorable
			switch {
			case r == 0x200C:
				p |= upZWNJ
			case r == 0x200D:
				p |= upZWJ
			case r >= 0x180B && r <= 0x180D, r == 0x180F, r >= 0xE0020 && r <= 0xE007F, r == 0x34F:
				p |= upHidden
			}
		}
		if gc == GCMn || gc == GCMc || gc == GCMe {
			p |= upContinues
			g.ccc = combiningClass(r)
		}
	}
	g.uprops = p
}

func formClusters(buf *Buffer) {
	info := buf.Info
	start := 0
	for i := 1; i <= len(info); i++ {
		if i == len(info) || info[i].uprops&upContinues == 0 {
			if i-start > 1 {
				buf.mergeClusters(start, i)
			}
			start = i
		}
	}
}

// ---- normalization ----

const (
	normNone = iota
	normDecomposed
	normComposed
	normComposedNoShortCircuit // always decompose (Indic split matras)
)

func isVariationSelector(r rune) bool {
	return (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) || (r >= 0x180B && r <= 0x180D) || r == 0x180F
}

// normalize maps characters to glyphs, decomposing characters the font
// lacks, reordering marks canonically, and recomposing where the font has
// precomposed glyphs.
func (sc *shapeCtx) normalize() {
	buf := sc.buf
	mode := sc.plan.shaper.normMode
	ff := sc.ff
	in := buf.Info
	out := buf.scratch[:0]
	for i := 0; i < len(in); i++ {
		g := in[i]
		r := g.Codepoint
		// variation selector sequences
		if i+1 < len(in) && isVariationSelector(in[i+1].Codepoint) {
			if sc.vs != nil {
				if gid, ok := sc.vs.VariationGlyph(r, in[i+1].Codepoint); ok {
					g.Glyph = gid
					if in[i+1].Cluster < g.Cluster {
						g.Cluster = in[i+1].Cluster
					}
					out = append(out, g)
					i++
					continue
				}
			}
			g.Glyph, _ = ff.NominalGlyph(r)
			out = append(out, g)
			vs := in[i+1]
			vs.Glyph, _ = ff.NominalGlyph(vs.Codepoint)
			out = append(out, vs)
			i++
			continue
		}
		gid, has := ff.NominalGlyph(r)
		if has && !(mode == normComposedNoShortCircuit && sc.plan.shaper.mustDecompose(r)) {
			g.Glyph = gid
			out = append(out, g)
			continue
		}
		if mode != normNone || !has {
			if d := sc.decomposeFull(r, 0); d != nil {
				for _, dr := range d {
					ng := g
					ng.Codepoint = dr
					setCharProps(&ng)
					ng.uprops |= g.uprops & upContinues
					ng.Glyph, _ = ff.NominalGlyph(dr)
					out = append(out, ng)
				}
				continue
			}
		}
		if !has {
			if sg, ok := spaceFallback(ff, r); ok {
				g.Glyph = sg
				g.aux = 1 // space fallback marker
				out = append(out, g)
				continue
			}
		}
		g.Glyph = gid
		out = append(out, g)
		if len(out) > buf.maxLen {
			buf.failed = true
			break
		}
	}
	buf.scratch = in[:0]
	buf.Info = out
	// canonical reordering of marks
	if mode != normNone && sc.plan.shaper.reorderMarks {
		reorderMarks(buf.Info)
	}
	if mode == normComposed || mode == normComposedNoShortCircuit {
		sc.recompose()
	}
}

// decomposeFull decomposes r if all parts have glyphs (recursively).
func (sc *shapeCtx) decomposeFull(r rune, depth int) []rune {
	if depth > 4 {
		return nil
	}
	if sc.plan.shaper.decompose != nil {
		if d := sc.plan.shaper.decompose(sc, r); d != nil {
			return d
		}
	}
	d := decompose(r)
	if len(d) == 0 {
		return nil
	}
	var out []rune
	for _, c := range d {
		if _, ok := sc.ff.NominalGlyph(c); ok {
			out = append(out, c)
			continue
		}
		sub := sc.decomposeFull(c, depth+1)
		if sub == nil {
			return nil
		}
		out = append(out, sub...)
	}
	return out
}

func reorderMarks(info []GlyphInfo) {
	for i := 0; i < len(info); i++ {
		if info[i].ccc == 0 {
			continue
		}
		j := i
		for j < len(info) && info[j].ccc != 0 && j-i < 32 {
			j++
		}
		if j-i > 1 {
			seg := info[i:j]
			sort.SliceStable(seg, func(a, b int) bool { return seg[a].ccc < seg[b].ccc })
		}
		i = j
	}
}

// recompose composes starter + mark pairs when the font has the composite
// (canonical composition with blocking).
func (sc *shapeCtx) recompose() {
	buf := sc.buf
	info := buf.Info
	w := 0
	starter := -1
	lastCCC := uint8(0)
	for i := 0; i < len(info); i++ {
		g := info[i]
		if starter >= 0 && g.isUnicodeMark() {
			blocked := w-1 != starter && (lastCCC >= g.ccc || g.ccc == 0)
			if !blocked {
				s := &info[starter]
				if c := sc.composePair(s.Codepoint, g.Codepoint); c != 0 {
					if gid, ok := sc.ff.NominalGlyph(c); ok {
						cl := min(s.Cluster, g.Cluster)
						cont := s.uprops & upContinues
						s.Codepoint = c
						s.Glyph = gid
						setCharProps(s)
						s.uprops |= cont
						s.Cluster = cl
						continue
					}
				}
			}
		}
		info[w] = g
		if g.ccc == 0 {
			starter = w
			lastCCC = 0
		} else {
			lastCCC = g.ccc
		}
		w++
	}
	buf.Info = info[:w]
}

func (sc *shapeCtx) composePair(a, b rune) rune {
	if sc.plan.shaper.compose != nil {
		return sc.plan.shaper.compose(sc, a, b)
	}
	if a < 0x41 || IsMark(a) && combiningClass(a) != 0 {
		return 0
	}
	return compose(a, b)
}

// spaceFallback maps Unicode spaces and a few punctuation characters to
// glyphs the font has.
func spaceFallback(ff FontFuncs, r rune) (uint16, bool) {
	switch {
	case r == 0xA0, r >= 0x2000 && r <= 0x200A, r == 0x202F, r == 0x205F, r == 0x3000:
		return ff.NominalGlyph(' ')
	case r == 0x2011:
		if g, ok := ff.NominalGlyph(0x2010); ok {
			return g, true
		}
		return ff.NominalGlyph('-')
	}
	return 0, false
}

// ---- positioning helpers ----

const (
	zeroMarksNone = iota
	zeroMarksEarly
	zeroMarksLate
)

func zeroMarkWidths(buf *Buffer, adjustOffsets bool) {
	for i := range buf.Info {
		if buf.Info[i].isMark() {
			if adjustOffsets {
				buf.Pos[i].XOffset -= buf.Pos[i].XAdvance
				buf.Pos[i].YOffset -= buf.Pos[i].YAdvance
			}
			buf.Pos[i].XAdvance = 0
			buf.Pos[i].YAdvance = 0
		}
	}
}

func legacyKern(buf *Buffer, k LegacyKerner) {
	prev := -1
	for i := range buf.Info {
		if buf.Info[i].isMark() {
			continue
		}
		if prev >= 0 {
			if d := k.LegacyKern(buf.Info[prev].Glyph, buf.Info[i].Glyph); d != 0 {
				if buf.rtl {
					buf.Pos[i].XAdvance += d
				} else {
					buf.Pos[prev].XAdvance += d
				}
			}
		}
		prev = i
	}
}

func hideIgnorables(buf *Buffer) {
	w := 0
	for i := range buf.Info {
		if buf.Info[i].isIgnorable() {
			continue
		}
		buf.Info[w] = buf.Info[i]
		buf.Pos[w] = buf.Pos[i]
		w++
	}
	buf.Info = buf.Info[:w]
	buf.Pos = buf.Pos[:w]
}

// fallbackMarkPosition positions combining marks over their base using
// glyph extents when the font has no GPOS mark positioning.
func (sc *shapeCtx) fallbackMarkPosition() {
	buf := sc.buf
	info, pos := buf.Info, buf.Pos
	base := -1
	baseExt := false // the extents of base are known (looked up at its first mark)
	var bx0, by0, bx1, by1 float64
	var top, bottom float64
	pen := 0.0
	for i := range info {
		if !info[i].isMark() || !info[i].isUnicodeMark() {
			if ok := !info[i].isMark(); ok {
				base, baseExt = i, false
				pen = pos[i].XAdvance
			} else if base >= 0 {
				pen += pos[i].XAdvance
			}
			continue
		}
		if base < 0 || info[i].ccc == 0 {
			if base >= 0 {
				pen += pos[i].XAdvance
			}
			continue
		}
		if !baseExt {
			var has bool
			bx0, by0, bx1, by1, has = sc.ext.Extents(info[base].Glyph)
			if !has {
				base = -1
				continue
			}
			baseExt = true
			top, bottom = by1, by0
		}
		mx0, my0, mx1, my1, ok := sc.ext.Extents(info[i].Glyph)
		if !ok {
			pen += pos[i].XAdvance
			continue
		}
		// pen at the mark relative to the base origin (maintained in O(1))
		markPen := pen
		if buf.rtl {
			markPen = -(pen - pos[base].XAdvance + pos[i].XAdvance)
		}
		cx := (bx0+bx1)/2 - (mx0+mx1)/2
		gap := (by1 - by0) * 0.05
		if gap < 10 {
			gap = 10
		}
		switch c := info[i].ccc; {
		case c == 230 || c == 232 || c == 228 || c == 234 || c == 233 || c == 214 || (c >= 27 && c <= 35 && c != 33) || c == 36:
			pos[i].XOffset = cx - markPen
			pos[i].YOffset = top + gap - my0
			if pos[i].YOffset < 0 {
				pos[i].YOffset = 0
			}
			top += gap + (my1 - my0)
		case c == 220 || c == 218 || c == 222 || c == 202 || c == 233-1 || c == 26:
			pos[i].XOffset = cx - markPen
			pos[i].YOffset = bottom - gap - my1
			if pos[i].YOffset > 0 {
				pos[i].YOffset = 0
			}
			bottom -= gap + (my1 - my0)
		}
		pen += pos[i].XAdvance
	}
}
