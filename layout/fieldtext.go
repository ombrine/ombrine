package layout

import (
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
)

// The text of a textarea is painted by its replaced box, not laid out as
// child boxes. fieldText measures it so that it counts as the box's
// scrollable overflow (scrollHeight, scrollbars, SetScroll), and
// FieldMetrics gives the engine the values the text is painted with, so
// that its caret stands where the glyphs are.

// fieldText is the wrapped text of a textarea box, with what it was
// computed from.
type fieldText struct {
	label string
	w     float64
	cs    *css.ComputedStyle
	font  *fontInfo

	lines [][2]int // visual lines, at most maxWrapLines
	textW float64  // widest line where lines may overflow (else 0)
	lineH float64
}

// matches reports whether m is the text label wrapped to width w in
// style cs.
func (m *fieldText) matches(label string, w float64, cs *css.ComputedStyle, f *fontInfo) bool {
	return m != nil && m.w == w && m.cs == cs && m.font == f && m.label == label
}

func isTextarea(b *Box) bool { return b.repl != nil && b.repl.kind == replTextarea }

// fieldText returns the wrapped text of textarea box b (nil if b is none
// or cannot be measured). It is kept on the box: a new value makes a new
// box.
func (t *Tree) fieldText(b *Box) *fieldText {
	if !isTextarea(b) || b.vert != vertNone || b.Style == nil || t.lc == nil {
		return nil
	}
	l, cs, r := t.lc, b.Style, b.repl
	f := l.font(cs)
	if f.face == nil {
		return nil
	}
	w := b.contentW()
	if r.text.matches(r.label, w, cs, f) {
		return r.text
	}
	shape := func(x string) text.Glyphs { return l.shape(cs, f, x, false, "") }
	fw := FieldWrapOf(cs)
	m := &fieldText{label: r.label, w: w, cs: cs, font: f, lineH: l.lineHeight(cs, f)}
	m.lines = WrapFieldLines(r.label, w, fw, maxWrapLines, shape)
	if (fw.NoWrap || !fw.BreakWord) && cs.Direction != css.DirectionRtl {
		m.textW = fieldTextWidth(r.label, m.lines, fw.NoWrap, shape)
	}
	r.text = m
	return m
}

// fieldTextWidth returns the width of the widest of lines. The work is
// bounded: the longest line is always measured (a very long one from its
// start), the others while they add up to at most fieldWrapWindow bytes.
func fieldTextWidth(s string, lines [][2]int, spaces bool, shape func(string) text.Glyphs) float64 {
	line := func(i int) string {
		x := s[lines[i][0]:lines[i][1]]
		if !spaces {
			x = strings.TrimRight(x, " ") // they hang
		}
		return x
	}
	longest := -1
	for i, ln := range lines {
		if longest < 0 || ln[1]-ln[0] > lines[longest][1]-lines[longest][0] {
			longest = i
		}
	}
	if longest < 0 {
		return 0
	}
	x := line(longest)
	width := 0.0
	if len(x) > fieldWrapWindow {
		k := fieldWrapSeam(x, 0, fieldWrapWindow)
		width = shape(x[:k]).Width() * float64(len(x)) / float64(k)
	} else if x != "" {
		width = shape(x).Width()
	}
	budget := fieldWrapWindow
	for i := range lines {
		if i == longest {
			continue
		}
		x := line(i)
		if budget -= len(x); budget < 0 {
			break
		}
		if x != "" {
			width = math.Max(width, shape(x).Width())
		}
	}
	return clampf(width)
}

// fieldOverflow returns the rectangle the text of textarea b takes in
// b's border-box coordinates, unscrolled.
func (t *Tree) fieldOverflow(b *Box) (r geom4, ok bool) {
	m := t.fieldText(b)
	if m == nil {
		return geom4{}, false
	}
	x, y := b.contentX(), b.contentY()
	return geom4{x, y, x + math.Max(m.w, m.textW), y + clampf(float64(len(m.lines))*m.lineH)}, true
}

// FieldMetrics are the values the text of a form control is painted with.
type FieldMetrics struct {
	Face            text.Face
	Size            float64
	Ascent, Descent float64
	LineHeight      float64
	// Opts are the shaping options (letter-spacing, font features, ...)
	// of left-to-right text.
	Opts text.ShapeOptions
	// Top, Right, Bottom and Left are the distances of the content box
	// from the border box: borders, padding and scrollbar gutters.
	Top, Right, Bottom, Left float64
}

// FieldMetrics returns the text metrics of form control n; ok is false if
// n has no box or no font.
func (t *Tree) FieldMetrics(n *dom.Node) (m FieldMetrics, ok bool) {
	if t == nil || n == nil || t.lc == nil {
		return m, false
	}
	b := t.boxOf[n]
	if b == nil || b.repl == nil || b.Style == nil {
		return m, false
	}
	f := t.lc.font(b.Style)
	if f.face == nil {
		return m, false
	}
	e := b.border.Add(b.padding)
	m.Face, m.Size, m.Ascent, m.Descent = f.face, f.size, f.ascent, f.descent
	m.LineHeight = t.lc.lineHeight(b.Style, f)
	m.Opts = t.lc.shapeOpts(b.Style, false)
	m.Top, m.Right, m.Bottom, m.Left = e.Top, e.Right, e.Bottom, e.Left
	return m, true
}
