package layout

import (
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// ::first-letter and ::first-line.
//
// ::first-letter is generated at box-tree construction: the first text box
// of the block container's first formatted line is split, and the letter
// (with surrounding punctuation) moves into an inline (or floated) box
// styled by the pseudo-element.
//
// ::first-line is applied during inline layout: text items that end up on
// the first line of the block container get a style derived from the
// ::first-line style (see firstLineStyle / layoutInlineContent).

// firstLetter splits off the ::first-letter of block container b.
func (bd *builder) firstLetter(b *Box, n *dom.Node) {
	ps := bd.r.PseudoBox(n, css.PseudoFirstLetter)
	if ps == nil || ps.Display.IsNone() {
		return
	}
	tb, _ := findFirstText(b, 0)
	if tb == nil || tb.Parent == nil {
		return
	}
	s := tb.text
	// leading white space stays in front of the letter
	i := 0
	for i < len(s) {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if !isSpaceRune(r) {
			break
		}
		i += sz
	}
	lead := s[:i]
	j := i
	// leading punctuation
	for j < len(s) {
		r, sz := utf8.DecodeRuneInString(s[j:])
		if !unicode.IsPunct(r) {
			break
		}
		j += sz
	}
	// the letter itself (with combining marks)
	if j < len(s) {
		_, sz := utf8.DecodeRuneInString(s[j:])
		j += sz
		for j < len(s) {
			r, sz := utf8.DecodeRuneInString(s[j:])
			if !unicode.Is(unicode.Mn, r) && !unicode.Is(unicode.Me, r) {
				break
			}
			j += sz
		}
	}
	// trailing punctuation
	for j < len(s) {
		r, sz := utf8.DecodeRuneInString(s[j:])
		if !unicode.IsPunct(r) || r == '-' {
			break
		}
		j += sz
	}
	letter := s[i:j]
	if letter == "" {
		return
	}
	parent := tb.Parent
	idx := -1
	for k, c := range parent.Kids {
		if c == tb {
			idx = k
			break
		}
	}
	if idx < 0 {
		return
	}
	kind := kindInline
	inline := true
	if ps.Float != css.FloatNone || ps.Display.Outer != css.DisplayOuterInline {
		kind = kindBlock
		inline = ps.Float == css.FloatNone && ps.Display.Outer == css.DisplayOuterInline
	}
	fb := bd.newBox(tb.Node, ps, kind)
	fb.pseudo = css.PseudoFirstLetter
	fb.inline = inline
	fb.depth = parent.depth + 1
	bd.setupOutOfFlow(fb)
	if fb.abspos {
		fb.abspos, fb.fixed = false, false // not applicable to ::first-letter
	}
	ft := bd.newBox(tb.Node, ps, kindText)
	ft.pseudo = css.PseudoFirstLetter
	ft.inline = true
	ft.text = transformText(letter, ps.TextTransform)
	ft.setDomOff(tb.domOff() + len(lead))
	fb.add(ft)
	var add []*Box
	if lead != "" {
		lb := bd.newBox(tb.Node, tb.Style, kindText)
		lb.inline = true
		lb.text = lead
		lb.setDomOff(tb.domOff())
		add = append(add, lb)
	}
	add = append(add, fb)
	tb.text = s[j:]
	tb.setDomOff(tb.domOff() + j)
	kids := make([]*Box, 0, len(parent.Kids)+len(add))
	kids = append(kids, parent.Kids[:idx]...)
	for _, a := range add {
		a.Parent = parent
		a.depth = parent.depth + 1
		ft.depth = fb.depth + 1
		kids = append(kids, a)
	}
	kids = append(kids, parent.Kids[idx:]...)
	parent.Kids = kids
}

// pseudoMatches reports whether any style rule targets pseudo-element p of
// n (Resolver.PseudoStyle also returns a style when nothing matches).
func pseudoMatches(r *style.Resolver, n *dom.Node, p css.PseudoElement) bool {
	if r == nil || r.Engine == nil || n == nil {
		return false
	}
	return r.Engine.HasMatchingRules(style.Element(n), p)
}

// findFirstText returns the text box holding the first typographic letter
// of b's first formatted line. stop reports that the first line starts
// with something else (an atomic inline, a line break, ...).
func findFirstText(b *Box, depth int) (tb *Box, stop bool) {
	if depth > 32 {
		return nil, true
	}
	for _, c := range b.Kids {
		if c.abspos || c.float != css.FloatNone {
			continue
		}
		switch {
		case c.kind == kindText:
			if allSpace(c.text) {
				continue
			}
			return c, true
		case c.kind == kindBR:
			return nil, true
		case c.kind == kindWBR:
			continue
		case c.kind == kindInline:
			if c.pseudo == css.PseudoFirstLetter || c.pseudo == css.PseudoMarker {
				return nil, true
			}
			if t, st := findFirstText(c, depth+1); t != nil || st {
				return t, true
			}
		case c.kind == kindBlock && !c.inline && c.repl == nil:
			if c.pseudo == css.PseudoFirstLetter {
				return nil, true
			}
			t, _ := findFirstText(c, depth+1)
			return t, true
		default:
			return nil, true
		}
	}
	return nil, false
}

func allSpace(s string) bool {
	for _, r := range s {
		if !isSpaceRune(r) {
			return false
		}
	}
	return true
}

// firstLineStyle returns the ::first-line style that applies to the first
// line of IFC root, or nil. The first line of a block container may be in
// a descendant block (its first in-flow child, recursively).
func (l *lctx) firstLineStyle(root *Box) (fl, origin *css.ComputedStyle) {
	if l.r == nil {
		return nil, nil
	}
	b := root
	for depth := 0; b != nil && depth < 32; depth++ {
		if b.Node != nil && !b.anon && b.pseudo == css.PseudoNone && b.Node.Type == dom.ElementNode && b.isBlockContainer() {
			if ps := l.r.PseudoBox(b.Node, css.PseudoFirstLine); ps != nil {
				return ps, b.Style
			}
		}
		p := b.Parent
		if p == nil || !p.isBlockContainer() || b.inline || !b.inFlow() {
			return nil, nil
		}
		// b must be the first in-flow child of p
		for _, c := range p.Kids {
			if c == b {
				break
			}
			if c.inFlow() && !isCollapsibleWS(c) {
				return nil, nil
			}
		}
		b = p
	}
	return nil, nil
}

// firstLineDerived applies the ::first-line properties that differ from
// the originating block's style (bs) onto the item style s.
func firstLineDerived(s, fl, bs *css.ComputedStyle) *css.ComputedStyle {
	d := s.Clone()
	if fl.Color != bs.Color {
		d.Color = fl.Color
	}
	// currentcolor fill/stroke follow d.Color at paint time
	if f := fl.WebkitTextFillColor; !f.Current && f != bs.WebkitTextFillColor {
		d.WebkitTextFillColor = f
	}
	if f := fl.WebkitTextStrokeColor; !f.Current && f != bs.WebkitTextStrokeColor {
		d.WebkitTextStrokeColor = f
	}
	if fl.WebkitTextStrokeWidth != bs.WebkitTextStrokeWidth {
		d.WebkitTextStrokeWidth = fl.WebkitTextStrokeWidth
	}
	if fl.FontSize != bs.FontSize {
		d.FontSize = fl.FontSize
	}
	if fl.LineHeight != bs.LineHeight {
		d.LineHeight = fl.LineHeight
	}
	if fl.FontWeight != bs.FontWeight {
		d.FontWeight = fl.FontWeight
	}
	if fl.FontStyle != bs.FontStyle {
		d.FontStyle = fl.FontStyle
	}
	if fl.FontStretch != bs.FontStretch {
		d.FontStretch = fl.FontStretch
	}
	if fl.FontVariantCaps != bs.FontVariantCaps {
		d.FontVariantCaps = fl.FontVariantCaps
	}
	if !sameStrings(fl.FontFamily, bs.FontFamily) {
		d.FontFamily = fl.FontFamily
	}
	if fl.LetterSpacing != bs.LetterSpacing {
		d.LetterSpacing = fl.LetterSpacing
	}
	if fl.WordSpacing != bs.WordSpacing {
		d.WordSpacing = fl.WordSpacing
	}
	if fl.TextDecorationLine != bs.TextDecorationLine {
		d.TextDecorationLine = fl.TextDecorationLine
		d.TextDecorationColor = fl.TextDecorationColor
		d.TextDecorationStyle = fl.TextDecorationStyle
	}
	if len(fl.TextShadow) != len(bs.TextShadow) || len(fl.TextShadow) > 0 {
		d.TextShadow = fl.TextShadow
	}
	if !fl.BackgroundColor.IsTransparent() {
		d.BackgroundColor = fl.BackgroundColor
	}
	return d
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// firstLineChangesMetrics reports whether the derived first-line styles
// can change line breaking (otherwise only paint properties change).
func firstLineChangesMetrics(fl, bs *css.ComputedStyle) bool {
	return fl.FontSize != bs.FontSize || fl.LineHeight != bs.LineHeight || fl.FontWeight != bs.FontWeight || fl.FontStyle != bs.FontStyle ||
		fl.FontStretch != bs.FontStretch || fl.FontVariantCaps != bs.FontVariantCaps || !sameStrings(fl.FontFamily, bs.FontFamily) ||
		fl.LetterSpacing != bs.LetterSpacing || fl.WordSpacing != bs.WordSpacing
}
