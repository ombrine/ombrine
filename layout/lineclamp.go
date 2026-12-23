package layout

import (
	"math"

	"browser/css"
)

// Legacy -webkit-box and -webkit-line-clamp, as Blink lays them out:
//
//   - display: -webkit-box / -webkit-inline-box is a flex container whose
//     direction comes from -webkit-box-orient, its alignment from
//     -webkit-box-align / -webkit-box-pack; its inline-level children are
//     not blockified but wrapped together into anonymous items.
//   - with -webkit-box-orient: vertical and -webkit-line-clamp: N it is a
//     block container instead, whose size is cut after N lines (counting
//     lines of descendant blocks that are not independent formatting
//     contexts): the box, and each box holding the clamp line, ends after
//     that line (or after the border box of the child holding it, without
//     its margin). Later content is laid out and painted as usual, as
//     overflow; when there is some, the clamp line ends with an ellipsis.

// lineClampBox reports whether cs makes a line-clamping block container.
func lineClampBox(cs *css.ComputedStyle) bool {
	return cs.Display.Inner == css.DisplayInnerWebkitBox &&
		(cs.BoxOrient == css.BoxOrientVertical || cs.BoxOrient == css.BoxOrientBlockAxis) &&
		!cs.LineClamp.Auto && cs.LineClamp.Value > 0
}

// webkitBoxStyle returns the style a -webkit-box flex container is laid
// out with: the legacy box properties mapped onto their flexbox
// equivalents (the computed style itself is not changed).
func webkitBoxStyle(cs *css.ComputedStyle) *css.ComputedStyle {
	s := cs.Clone()
	s.FlexDirection = css.FlexDirectionRow
	if cs.BoxOrient == css.BoxOrientVertical || cs.BoxOrient == css.BoxOrientBlockAxis {
		s.FlexDirection = css.FlexDirectionColumn
	}
	s.FlexWrap = css.FlexWrapNowrap
	switch cs.BoxAlign {
	case css.BoxAlignStart:
		s.AlignItems = css.Alignment{Keyword: css.AlignKeywordFlexStart}
	case css.BoxAlignCenter:
		s.AlignItems = css.Alignment{Keyword: css.AlignKeywordCenter}
	case css.BoxAlignEnd:
		s.AlignItems = css.Alignment{Keyword: css.AlignKeywordFlexEnd}
	case css.BoxAlignBaseline:
		s.AlignItems = css.Alignment{Keyword: css.AlignKeywordBaseline}
	default:
		s.AlignItems = css.Alignment{Keyword: css.AlignKeywordStretch}
	}
	switch cs.BoxPack {
	case css.BoxPackCenter:
		s.JustifyContent = css.Alignment{Keyword: css.AlignKeywordCenter}
	case css.BoxPackEnd:
		s.JustifyContent = css.Alignment{Keyword: css.AlignKeywordFlexEnd}
	case css.BoxPackJustify:
		s.JustifyContent = css.Alignment{Keyword: css.AlignKeywordSpaceBetween}
	default:
		s.JustifyContent = css.Alignment{Keyword: css.AlignKeywordFlexStart}
	}
	return s
}

// clampState is the line-clamp context of the box being laid out.
type clampState struct {
	box  *Box
	left int // lines before the clamp point; <= 0: past it
	// seen holds left at the first line run of each IFC root, so that an
	// IFC laid out again (float retries, ::first-line) counts the same
	seen map[*Box]int
	root *Box     // IFC root of the clamp line
	line *lineBox // the clamp line
	more bool     // content lines follow the clamp line
}

// clampFlows reports whether b's lines count towards the active line
// clamp: in-flow block containers of the same formatting context.
func (l *lctx) clampFlows(b *Box) bool {
	c := l.clamp
	if b == c.box {
		return true
	}
	return (b.kind == kindBlock || b.kind == kindMarker) && !b.inline && !b.abspos && b.float == css.FloatNone && !b.establishesBFC()
}

// clampStartIFC is called when root's lines are (re)built.
func (l *lctx) clampStartIFC(root *Box) {
	c := l.clamp
	if c == nil {
		return
	}
	if v, ok := c.seen[root]; ok {
		c.left = v
		if v > 0 {
			c.root, c.line, c.more = nil, nil, false
		}
		return
	}
	if len(c.seen) < 1<<16 {
		c.seen[root] = c.left
	}
}

// clampLine counts a finished line.
func (l *lctx) clampLine(root *Box, ln *lineBox, hasContent bool) {
	c := l.clamp
	if !hasContent {
		return
	}
	if c.left <= 0 {
		c.more = true
		return
	}
	c.left--
	if c.left == 0 {
		c.root, c.line = root, ln
	}
}

// clampContentH returns the content height of block container b once its
// content is laid out: cut after the clamp line when b holds it.
func (l *lctx) clampContentH(b *Box, contentH float64) float64 {
	c := l.clamp
	if c.line == nil {
		return contentH
	}
	if c.root == b {
		return math.Max(0, c.line.y+c.line.h-b.contentY())
	}
	x := c.root
	for k := 0; x != nil && x.Parent != b; k++ {
		if k >= maxLayoutDepth {
			return contentH
		}
		x = x.Parent
	}
	if x == nil || !x.inFlow() {
		return contentH
	}
	return math.Max(0, x.Y+x.H-b.contentY())
}

// beginClamp sets up b's line-clamp context; endClamp ends it.
func (l *lctx) beginClamp(b *Box) *clampState {
	saved := l.clamp
	l.clamp = &clampState{box: b, left: b.Style.LineClamp.Value, seen: map[*Box]int{}}
	l.noCache++ // descendants must run their lines to be counted
	return saved
}

func (l *lctx) endClamp(saved *clampState) {
	c := l.clamp
	l.clamp = saved
	l.noCache--
	if c != nil && c.line != nil && c.more {
		l.ellipsizeLine(c.root, c.line, c.line.x+c.line.w)
	}
}

// hasEllipsis reports whether line ln already ends with a generated
// ellipsis.
func lineHasEllipsis(ln *lineBox) bool {
	n := len(ln.frags)
	return n > 0 && ln.frags[n-1].gen == "\u2026"
}
