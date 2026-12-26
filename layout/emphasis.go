package layout

import (
	"math"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// text-emphasis (CSS Text Decoration 3 §3), as Blink paints and lays it
// out:
//
//   - one mark per typographic character unit (grapheme) that can take
//     one (canTakeEmphasis), its ink centred on the unit's advance;
//   - the mark is the first grapheme of TextEmphasisStyle.Mark() in the
//     text's font at half its size, its em box (emBox) sitting on the
//     text's em box (over: mark baseline = baseline - em ascent - mark
//     em descent) or below it (under: baseline + em descent + mark em
//     ascent), in text-emphasis-color (measured against Chromium 156);
//   - marks do not change line heights, but lines move apart when a mark
//     sticks out of the line box further than the neighbouring line
//     leaves room (Blink's annotation overflow, emphasisShift).
//
// Vertical writing modes are laid out in a rotated logical space
// (vertical.go): logicalStyle turns right/left into over/under there, and
// the text's em box is centred on the central baseline (textEmBox).
// Text mode (engine/textgrid.go) turns emphasis off.

// emphMark is the shaped mark of a style (painter cache).
type emphMark struct {
	glyphs  text.Glyphs
	center  float64 // ink centre x of the mark (from its pen origin)
	ascent  float64 // em box of the mark font (emBox)
	descent float64
	ok      bool
}

// emphasisMark returns the shaped emphasis mark of text styled cs.
func (p *painter) emphasisMark(cs *css.ComputedStyle) *emphMark {
	if m, ok := p.emph[cs]; ok {
		return m
	}
	m := &emphMark{}
	if p.emph == nil {
		p.emph = map[*css.ComputedStyle]*emphMark{}
	}
	if len(p.emph) > 256 {
		clear(p.emph)
	}
	p.emph[cs] = m
	mark := firstGrapheme(cs.TextEmphasisStyle.Mark())
	if mark == "" || p.t.lc == nil {
		return m
	}
	ms := cs.Clone()
	ms.FontSize = fontSizeOf(cs) * 0.5 // Blink's kEmphasisMarkFontSizeMultiplier
	ms.LetterSpacing, ms.WordSpacing = css.LengthNormal, css.LengthNormal
	f := p.t.lc.font(ms)
	if f == nil || f.face == nil {
		return m
	}
	g := p.t.lc.shape(ms, f, mark, false, "")
	if len(g) == 0 {
		return m
	}
	m.glyphs = g
	m.ascent, m.descent = emBox(f)
	if b := g.Path(geom.Point{}).Bounds(); finiteRect(b) && b.W() > 0 {
		m.center = (b.Min.X + b.Max.X) / 2
	} else {
		m.center = g.Width() / 2
	}
	m.ok = true
	return m
}

// firstGrapheme returns the first grapheme cluster of s.
func firstGrapheme(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > 256 {
		s = s[:256]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	for _, b := range text.GraphemeBoundaries(s) {
		if b > 0 {
			return s[:b]
		}
	}
	return s
}

// canTakeEmphasis reports whether a character unit starting with r gets
// an emphasis mark: not spaces and separators (Z*), control characters,
// punctuation (P*), unassigned code points and the word separators the
// spec lists (as Chromium's Character::CanReceiveTextEmphasis).
func canTakeEmphasis(r rune) bool {
	if r < 0x80 {
		return r > ' ' && r != 0x7f && !unicode.IsPunct(r)
	}
	switch r {
	case 0x1361, 0x10100, 0x10101, 0x1039F, 0x0F0B, 0x0F0C:
		// Ethiopic wordspace, Aegean word separators, Ugaritic word
		// divider, Tibetan tshegs
		return false
	}
	if unicode.In(r, unicode.Z, unicode.Cc, unicode.P) {
		return false
	}
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.S, unicode.Cf, unicode.Co)
}

// emphasisCenters calls fn with the x offset (relative to the fragment's
// glyph origin) of the centre of every character unit of fr that takes
// an emphasis mark, in visual order. A glyph cluster holding several
// graphemes (a ligature) has its advance divided evenly among them.
func emphasisCenters(fr *frag, fn func(x float64)) {
	para := fragSource(fr)
	if para == "" || len(fr.glyphs) == 0 {
		return
	}
	spans := glyphSpans(fr)
	rtl := fr.level%2 == 1
	for i := 0; i < len(fr.glyphs); {
		s0, s1 := spans[i][0], spans[i][1]
		x0, x1 := fr.glyphs[i].X, fr.glyphs[i].X+fr.glyphs[i].Advance
		j := i + 1
		for ; j < len(fr.glyphs) && spans[j][0] == s0; j++ {
			g := fr.glyphs[j]
			x0, x1 = math.Min(x0, g.X), math.Max(x1, g.X+g.Advance)
		}
		i = j
		if s0 < 0 || s1 > len(para) || s0 >= s1 {
			continue
		}
		unit := para[s0:s1]
		bounds := []int{0, len(unit)}
		if utf8.RuneCountInString(unit) > 1 {
			bounds = text.GraphemeBoundaries(unit)
			if len(bounds) == 0 || bounds[0] != 0 {
				bounds = append([]int{0}, bounds...)
			}
			if bounds[len(bounds)-1] != len(unit) {
				bounds = append(bounds, len(unit))
			}
		}
		n := len(bounds) - 1
		if n <= 0 {
			continue
		}
		w := (x1 - x0) / float64(n)
		for k := 0; k < n; k++ {
			r, _ := utf8.DecodeRuneInString(unit[bounds[k]:])
			if !canTakeEmphasis(r) {
				continue
			}
			slot := float64(k)
			if rtl {
				slot = float64(n - 1 - k)
			}
			fn(x0 + (slot+0.5)*w)
		}
	}
}

// paintEmphasis paints the emphasis marks of a text fragment whose glyph
// origin is (ox, base). When selColor is non-nil and text-emphasis-color is
// currentcolor, marks whose center falls within [selX0, selX1] use selColor.
func (p *painter) paintEmphasis(it *ditem, cs *css.ComputedStyle, ox, base float64, selColor *css.Color, selX0, selX1 float64) {
	fr := it.fr
	if cs.TextEmphasisStyle.Shape == css.TextEmphasisNone || fr.font == nil || len(fr.glyphs) == 0 {
		return
	}
	col := cs.TextEmphasisColor
	if col.Current {
		col = cs.Color
	}
	if p.t.print != nil {
		col = p.t.printTextColor(col, cs) // paged.go
	}
	recolorSel := selColor != nil && cs.TextEmphasisColor.Current && !selColor.IsTransparent()
	if col.IsTransparent() && !recolorSel {
		return
	}
	m := p.emphasisMark(cs)
	if !m.ok {
		return
	}
	ea, ed := textEmBox(fr.font, inVerticalFlow(fr.box))
	y := base - ea - m.descent
	if !cs.TextEmphasisOver() {
		y = base + ed + m.ascent
	}
	paint := solid(col)
	emphasisCenters(fr, func(x float64) {
		if recolorSel && x >= selX0 && x <= selX1 {
			text.DrawText(p.c, m.glyphs, geom.Pt(ox+x-m.center, y), solid(*selColor))
			return
		}
		if col.IsTransparent() {
			return
		}
		text.DrawText(p.c, m.glyphs, geom.Pt(ox+x-m.center, y), paint)
	})
}

// paintEmphasisShadow paints text-shadow s cast by the emphasis marks of
// a text fragment (matching Blink's shadow looper).
func (p *painter) paintEmphasisShadow(it *ditem, cs *css.ComputedStyle, ox, base float64, s css.Shadow) {
	fr := it.fr
	if !hasEmphasis(cs) || fr.font == nil || len(fr.glyphs) == 0 || s.Color.IsTransparent() {
		return
	}
	m := p.emphasisMark(cs)
	if !m.ok {
		return
	}
	ea, ed := textEmBox(fr.font, inVerticalFlow(fr.box))
	y := base - ea - m.descent
	if !cs.TextEmphasisOver() {
		y = base + ed + m.ascent
	}
	if s.Blur <= 0 && !hasColorGlyphs(m.glyphs) {
		paint := solid(s.Color)
		emphasisCenters(fr, func(x float64) {
			text.DrawText(p.c, m.glyphs, geom.Pt(ox+x-m.center+s.OffsetX, y+s.OffsetY), paint)
		})
		return
	}
	mat := p.c.Transform()
	sc := p.deviceScale()
	cb := p.c.ClipBounds()
	k := (cb.W()+cb.H())/sc + fr.w + 6*s.Blur + 100
	p.c.Save()
	d := mat.ApplyVec(geom.Pt(s.OffsetX-k, s.OffsetY))
	p.c.SetShadow(gfx.Shadow{OffsetX: d.X, OffsetY: d.Y, Blur: s.Blur * sc, Color: nrgba(s.Color)})
	paint := solid(css.Color{R: s.Color.R, G: s.Color.G, B: s.Color.B, A: 255})
	emphasisCenters(fr, func(x float64) {
		text.DrawText(p.c, m.glyphs, geom.Pt(ox+x-m.center+k, y), paint)
	})
	p.c.Restore()
}

// textEmBox returns the em box of text in font f above and below its
// alphabetic baseline: emBox in horizontal writing modes; in vertical
// ones (sideways text in the rotated logical space) the em box centred
// on the central baseline, the middle of the ascent and descent, where
// Chromium places the marks.
func textEmBox(f *fontInfo, vertical bool) (asc, desc float64) {
	if !vertical {
		return emBox(f)
	}
	c := (f.ascent - f.descent) / 2
	return c + f.size/2, f.size/2 - c
}

// inVerticalFlow reports whether box b is laid out in the logical space
// of a vertical writing mode root (vertical.go).
func inVerticalFlow(b *Box) bool {
	for d := 0; b != nil && d < maxBoxDepth+16; d++ {
		if b.vert != vertNone {
			return true
		}
		b = b.Parent
	}
	return false
}

// emBox returns the ascent and descent of f's em box: the OS/2 typo
// ascender and descender scaled to sum to the font size (Blink's
// NormalizedTypoAscentAndDescent), else the ascent and descent so scaled.
func emBox(f *fontInfo) (asc, desc float64) {
	if f.face != nil {
		if fp, ok := text.FontProgramOf(f.face); ok && fp.Font != nil {
			if o := fp.Font.OS2(); o != nil && o.HasTypo {
				a, d := float64(o.TypoAscender), -float64(o.TypoDescender)
				if a >= 0 && d >= 0 && a+d > 0 {
					return f.size * a / (a + d), f.size * d / (a + d)
				}
			}
		}
	}
	if s := f.ascent + f.descent; s > 0 && f.ascent >= 0 && f.descent >= 0 {
		return f.size * f.ascent / s, f.size * f.descent / s
	}
	return f.size, 0
}

// hasEmphasis reports whether text styled cs draws emphasis marks.
func hasEmphasis(cs *css.ComputedStyle) bool {
	if cs == nil {
		return false
	}
	s := cs.TextEmphasisStyle
	return s.Shape != css.TextEmphasisNone && (s.Shape != css.TextEmphasisString || s.Str != "")
}

// emphasisShift returns how far a line moves down for the emphasis marks
// of its text (shift, possibly negative when it takes back room the
// previous line's marks used) and the space added below it (under), as
// Blink's ComputeAnnotationOverflow: the content extent of a line is the
// em boxes of its text (and the margin boxes of its atomic inlines)
// extended by the marks (half the font size, rounded); on the sides where
// marks sit, what sticks out of the line box is overflow, otherwise what
// the content leaves inside it is space. A line moves down by its over
// overflow less the previous line's under space; a line with under
// overflow gets that much room below, of which the next line takes back
// its over space. The first line of the IFC continues the line box right
// before it in the block flow (prevLineAnno), if any. lineTop and lineBot
// are relative to the root baseline. The IFC's state is kept in lb (emph,
// annoOK, annoPrev, annoEnd).
func (lb *lineBreaker) emphasisShift(parts []part, partNode []int, nodes []vnode, lineTop, lineBot float64, hasContent bool) (shift, under float64) {
	if lb.emph == 0 {
		lb.emph = 2
		lb.vertical = inVerticalFlow(lb.root)
		for i := range lb.d.items {
			if it := &lb.d.items[i]; it.kind == itText && hasEmphasis(it.style) {
				lb.emph = 1
				break
			}
		}
	}
	if lb.emph != 1 || !hasContent {
		return 0, 0
	}
	items := lb.d.items
	cOver, cUnder := 0.0, 0.0
	over, undr := false, false
	for k := range parts {
		pt := parts[k]
		if pt.it < 0 || pt.it >= len(items) || k >= len(partNode) {
			continue
		}
		it := &items[pt.it]
		n := &nodes[partNode[k]]
		switch it.kind {
		case itText:
			f := it.font
			if pt.to <= pt.from || f == nil {
				continue
			}
			do, du := emDiffs(f, lb.vertical)
			top, bot := n.abs-f.ascent+do, n.abs+f.descent-du
			if hasEmphasis(it.style) {
				e := math.Floor(fontSizeOf(it.style)/2 + 0.5)
				if it.style.TextEmphasisOver() {
					top -= e
					over = true
				} else {
					bot += e
					undr = true
				}
			}
			cOver, cUnder = math.Min(cOver, top), math.Max(cUnder, bot)
		case itAtomic:
			cOver, cUnder = math.Min(cOver, n.abs+n.top), math.Max(cUnder, n.abs+n.bot)
		}
	}
	if fs := fontSizeOf(lb.root.Style); cUnder-cOver < fs {
		// (an empty line: the em box of the root's font)
		half := math.Max(0, (lineBot-lineTop-fs)/2)
		cOver, cUnder = lineTop+half, lineBot-half
	}
	var oo, ou, so, su float64
	if over {
		oo = math.Max(0, lineTop-cOver)
	} else {
		so = math.Max(0, cOver-lineTop)
	}
	if undr {
		ou = math.Max(0, cUnder-lineBot)
	} else {
		su = math.Max(0, lineBot-cUnder)
	}
	prev, ok := lb.annoPrev, lb.annoOK && lb.annoEnd == lb.y && len(lb.lines) > 0
	if len(lb.lines) == 0 && (oo > 0 || so > 0) {
		var chain []*Box
		prev, ok = prevLineAnno(lb.root, &chain)
		// the layouts of the boxes climbed through depend on it
		// (incremental.go cachedLayout)
		if lb.l.annoDeps == nil {
			lb.l.annoDeps = map[*Box]annoDep{}
		}
		for _, b := range chain {
			lb.l.annoDeps[b] = annoDep{prev, ok}
		}
	}
	if ok {
		if prev < 0 {
			shift = oo - math.Min(so, -prev)
		} else {
			shift = math.Max(0, oo-prev)
		}
	}
	if !finite(shift) || !finite(ou) {
		return 0, 0
	}
	lb.annoPrev = su
	if ou > 0 {
		lb.annoPrev = -ou
	}
	// the caller adds shift, the line height and under to lb.y: the next
	// line continues this one unless something else moved lb.y (a block
	// in the inline content, floats)
	lb.annoOK, lb.annoEnd = true, lb.y+(shift+(lineBot-lineTop)+ou)
	return shift, ou
}

// emDiffs returns the em box overflow of a text fragment's font
// (Blink's AdjustTextOverUnderOffsetsForEmHeight): how much of its ascent
// and descent lie outside the em box, floored, never negative. In
// vertical writing modes the em box is centred in the ascent + descent
// (central baseline).
func emDiffs(f *fontInfo, vertical bool) (over, under float64) {
	if vertical {
		d := math.Max(0, math.Floor((f.ascent+f.descent-f.size)/2))
		return d, d
	}
	ea, ed := emBox(f)
	return math.Max(0, math.Floor(f.ascent-ea)), math.Max(0, math.Floor(f.descent-ed))
}

// lineAnnoUnder returns the under side of a laid-out line box as
// emphasisShift records it (lb.annoPrev): the space its content leaves
// above the line's bottom (>= 0), or minus the overflow of its under
// emphasis marks. fs is the IFC root's font size.
func lineAnnoUnder(ln *lineBox, fs float64, vertical bool) float64 {
	lineTop, lineBot := ln.y, ln.y+ln.h
	cOver, cUnder := ln.baseline, ln.baseline
	undr := false
	for _, fr := range ln.frags {
		switch fr.kind {
		case fragText:
			f := fr.font
			if f == nil || len(fr.glyphs) == 0 {
				continue
			}
			do, du := emDiffs(f, vertical)
			top, bot := fr.baseline-f.ascent+do, fr.baseline+f.descent-du
			cs := fr.style
			if cs == nil && fr.box != nil {
				cs = fr.box.Style
			}
			if hasEmphasis(cs) && !cs.TextEmphasisOver() {
				bot += math.Floor(fontSizeOf(cs)/2 + 0.5)
				undr = true
			}
			cOver, cUnder = math.Min(cOver, top), math.Max(cUnder, bot)
		case fragAtomic:
			cOver, cUnder = math.Min(cOver, fr.y), math.Max(cUnder, fr.y+fr.h)
		}
	}
	if cUnder-cOver < fs {
		half := math.Max(0, (lineBot-lineTop-fs)/2)
		cUnder = lineBot - half
	}
	if undr {
		return -math.Max(0, cUnder-lineBot)
	}
	return math.Max(0, lineBot-cUnder)
}

// annoDep is a recorded prevLineAnno result.
type annoDep struct {
	v  float64
	ok bool
}

// prevLineAnno returns lineAnnoUnder of the line box that comes right
// before the first line of IFC root in the block flow: the last line of
// the previous in-flow sibling (or of its last descendant), climbing to
// the parent when root is a first child. ok is false when something lies
// between them (margins, borders, padding, a block without lines, a new
// block formatting context): then Blink does not move the line either.
// chain, when not nil, receives root and the ancestors climbed through.
func prevLineAnno(root *Box, chain *[]*Box) (float64, bool) {
	b := root
	if b.kind != kindBlock && b.kind != kindCell {
		return 0, false // (list markers are laid out on their own)
	}
	for depth := 0; depth < 32; depth++ {
		if chain != nil {
			*chain = append(*chain, b)
		}
		if b.margin.Top != 0 || b.border.Top != 0 || b.padding.Top != 0 || b.Parent == nil || b.abspos {
			return 0, false
		}
		if depth > 0 && b.establishesBFC() {
			return 0, false
		}
		p := b.Parent
		if p.kind != kindBlock && p.kind != kindCell {
			return 0, false // flex/grid items, table parts: not one block flow
		}
		var prev *Box
		found := false
		for i, k := range p.Kids {
			if k == b {
				found = true
				for j := i - 1; j >= 0; j-- {
					if c := p.Kids[j]; c.inFlow() {
						prev = c
						break
					}
				}
				break
			}
		}
		if !found {
			return 0, false
		}
		if prev == nil {
			b = p
			continue
		}
		// the last line box at the bottom of prev
		for d := 0; d < 32 && prev != nil; d++ {
			if prev.margin.Bottom != 0 || prev.border.Bottom != 0 || prev.padding.Bottom != 0 || prev.inline {
				return 0, false
			}
			if n := len(prev.lines); n > 0 {
				ln := prev.lines[n-1]
				fs := 16.0
				if prev.Style != nil {
					fs = fontSizeOf(prev.Style)
				}
				a := lineAnnoUnder(ln, fs, inVerticalFlow(prev))
				if math.Abs(prev.H-(ln.y+ln.h+math.Max(0, -a))) > 0.01 {
					return 0, false
				}
				return a, true
			}
			if prev.kind != kindBlock || prev.establishesBFC() || len(prev.Kids) == 0 {
				return 0, false
			}
			var last *Box
			for j := len(prev.Kids) - 1; j >= 0; j-- {
				if c := prev.Kids[j]; c.inFlow() {
					last = c
					break
				}
			}
			if last == nil || math.Abs(prev.H-(last.Y+last.H)) > 0.01 {
				return 0, false
			}
			prev = last
		}
		return 0, false
	}
	return 0, false
}
