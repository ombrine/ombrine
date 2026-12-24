package layout

// Vertical writing modes (CSS Writing Modes 3), basic implementation.
//
// A block container whose writing-mode is vertical while its parent's is
// horizontal (an orthogonal flow root) lays out its content in a logical,
// horizontal coordinate space: the logical width is the physical content
// height. The result is mapped onto the physical box by a rotation in the
// spatial tree (vertical-rl / sideways-rl: 90° clockwise; sideways-lr:
// 90° counter-clockwise), so glyphs are set sideways as text-orientation:
// mixed does for non-CJK text, and painting, hit testing and geometry
// queries follow the rotation. For vertical-lr the block axis is mirrored
// after layout so that blocks and lines progress left to right.
//
// Descendants of the root get "logicalized" styles: their physical
// margins, padding, borders, sizes and insets are rotated into the
// logical space (and their writing-mode becomes horizontal-tb).

import (
	"math"

	"browser/css"
	"browser/internal/geom"
	"browser/layout/fc"
)

const (
	vertNone uint8 = iota
	vertRL         // vertical-rl, sideways-rl
	vertLR         // vertical-lr (mirrored block axis)
	vertSLR        // sideways-lr
)

func vertKind(wm css.WritingMode) uint8 {
	switch wm {
	case css.WritingModeVerticalRl, css.WritingModeSidewaysRl:
		return vertRL
	case css.WritingModeVerticalLr:
		return vertLR
	case css.WritingModeSidewaysLr:
		return vertSLR
	}
	return vertNone
}

// isVerticalRoot reports whether b is an orthogonal flow root handled by
// layoutVertical.
func isVerticalRoot(b *Box) bool {
	if b.kind != kindBlock && b.kind != kindGrid || vertKind(b.Style.WritingMode) == vertNone {
		return false
	}
	return b.Parent == nil || b.Parent.Style.WritingMode == css.WritingModeHorizontalTb
}

// logicalStyle returns cs with its physical box properties rotated into
// the logical space of writing mode k, and a horizontal writing mode.
func logicalStyle(cs *css.ComputedStyle, k uint8) *css.ComputedStyle {
	s := cs.Clone()
	s.WritingMode = css.WritingModeHorizontalTb
	// text-emphasis marks: the physical side becomes the logical one
	s.TextEmphasisPosition = 0
	if !cs.TextEmphasisOver() {
		s.TextEmphasisPosition = css.TextEmphasisUnder
	}
	// logical (top, right, bottom, left) = physical sides
	var top, right, bottom, left int // indexes into physical [top right bottom left]
	switch k {
	case vertRL:
		top, right, bottom, left = 1, 2, 3, 0
	case vertLR:
		top, right, bottom, left = 3, 2, 1, 0
	case vertSLR:
		top, right, bottom, left = 3, 0, 1, 2
	default:
		return s
	}
	m := [4]css.Length{cs.MarginTop, cs.MarginRight, cs.MarginBottom, cs.MarginLeft}
	s.MarginTop, s.MarginRight, s.MarginBottom, s.MarginLeft = m[top], m[right], m[bottom], m[left]
	p := [4]css.Length{cs.PaddingTop, cs.PaddingRight, cs.PaddingBottom, cs.PaddingLeft}
	s.PaddingTop, s.PaddingRight, s.PaddingBottom, s.PaddingLeft = p[top], p[right], p[bottom], p[left]
	ins := [4]css.Length{cs.Top, cs.Right, cs.Bottom, cs.Left}
	s.Top, s.Right, s.Bottom, s.Left = ins[top], ins[right], ins[bottom], ins[left]
	bw := [4]float64{cs.BorderTopWidth, cs.BorderRightWidth, cs.BorderBottomWidth, cs.BorderLeftWidth}
	s.BorderTopWidth, s.BorderRightWidth, s.BorderBottomWidth, s.BorderLeftWidth = bw[top], bw[right], bw[bottom], bw[left]
	bs := [4]css.BorderStyle{cs.BorderTopStyle, cs.BorderRightStyle, cs.BorderBottomStyle, cs.BorderLeftStyle}
	s.BorderTopStyle, s.BorderRightStyle, s.BorderBottomStyle, s.BorderLeftStyle = bs[top], bs[right], bs[bottom], bs[left]
	bc := [4]css.Color{cs.BorderTopColor, cs.BorderRightColor, cs.BorderBottomColor, cs.BorderLeftColor}
	s.BorderTopColor, s.BorderRightColor, s.BorderBottomColor, s.BorderLeftColor = bc[top], bc[right], bc[bottom], bc[left]
	s.Width, s.Height = cs.Height, cs.Width
	s.MinWidth, s.MinHeight = cs.MinHeight, cs.MinWidth
	s.MaxWidth, s.MaxHeight = cs.MaxHeight, cs.MaxWidth
	// corners: logical corner (a, b) is the physical corner of the
	// physical sides mapped from logical top/bottom and left/right
	r := map[[2]int]css.Radius{{0, 3}: cs.BorderTopLeftRadius, {0, 1}: cs.BorderTopRightRadius, {2, 1}: cs.BorderBottomRightRadius, {2, 3}: cs.BorderBottomLeftRadius}
	corner := func(v, h int) css.Radius {
		pv, ph := [4]int{top, right, bottom, left}[v], [4]int{top, right, bottom, left}[h]
		if pv == 1 || pv == 3 { // logical top/bottom is a physical left/right side
			pv, ph = ph, pv
			rr := r[[2]int{pv, ph}]
			rr.H, rr.V = rr.V, rr.H
			return rr
		}
		return r[[2]int{pv, ph}]
	}
	s.BorderTopLeftRadius, s.BorderTopRightRadius = corner(0, 3), corner(0, 1)
	s.BorderBottomRightRadius, s.BorderBottomLeftRadius = corner(2, 1), corner(2, 3)
	return s
}

// logicalizeVertical replaces the styles of the descendants of vertical
// roots with logical styles. It runs after the box tree is built.
func (t *Tree) logicalizeVertical(root *Box) {
	if root == nil {
		return
	}
	cache := map[*css.ComputedStyle]*css.ComputedStyle{}
	type item struct {
		b *Box
		k uint8 // writing mode of the enclosing vertical root (0: none)
	}
	stack := []item{{root, 0}}
	for n := 0; len(stack) > 0 && n < 4_000_000; n++ {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		b, k := it.b, it.k
		if k == vertNone && t.keptTree(b) && b.nsub > 0 && b.sflags&subVert == 0 {
			continue // an unchanged subtree without vertical writing modes
		}
		kidK := k
		if k == vertNone {
			if isVerticalRoot(b) {
				kidK = vertKind(b.Style.WritingMode)
				b.vert = kidK
			}
		} else if b.Style != nil && vertKind(b.Style.WritingMode) == k {
			ls := cache[b.Style]
			if ls == nil {
				ls = logicalStyle(b.Style, k)
				cache[b.Style] = ls
			}
			b.Style = ls
		}
		for i := len(b.Kids) - 1; i >= 0; i-- {
			stack = append(stack, item{b.Kids[i], kidK})
		}
		if b.marker() != nil {
			stack = append(stack, item{b.marker(), kidK})
		}
	}
}

// layoutVertical lays out a vertical root (see the package comment).
func (l *lctx) layoutVertical(b *Box, cbH, forcedH float64) blockResult {
	phys := b.Style
	bpH, bpV := b.border.H()+b.padding.H(), b.border.V()+b.padding.V()
	k := b.vert
	if k == vertNone {
		k = vertKind(phys.WritingMode)
		b.vert = k
	}
	ls := logicalStyle(phys, k)
	ls.Height, ls.MinHeight, ls.MaxHeight = css.Length{Unit: css.UnitAuto}, css.Length{}, css.Length{Unit: css.UnitNone}
	ls.Width = css.Length{Unit: css.UnitAuto}
	if b.kind == kindGrid {
		// border and padding stay physical (b.border/b.padding are zeroed
		// below): the grid's intrinsic sizes must not count them again
		ls.BorderTopWidth, ls.BorderRightWidth, ls.BorderBottomWidth, ls.BorderLeftWidth = 0, 0, 0, 0
		ls.PaddingTop, ls.PaddingRight, ls.PaddingBottom, ls.PaddingLeft = css.Length{}, css.Length{}, css.Length{}, css.Length{}
	}

	// physical content height = logical inline size
	var inline float64
	hasH := false
	if forcedH >= 0 {
		inline, hasH = math.Max(0, forcedH-bpV), true
	} else if h, ok := l.specH(b, cbH); ok {
		lo, hi := l.minMaxH(b, cbH)
		inline, hasH = math.Max(0, fc.ClampSize(h, lo, hi)-bpV), true
	}
	saveB, saveP := b.border, b.padding
	b.Style = ls
	b.border, b.padding = fc.Edges{}, fc.Edges{}
	if !hasH {
		avail := l.vp.H - bpV - b.margin.V()
		if cbH >= 0 {
			avail = cbH - bpV - b.margin.V()
		}
		if b.mm != nil {
			b.mm.gen = 0
		}
		mn, mx := l.contentWidths(b, -1)
		inline = math.Max(0, math.Min(mx, math.Max(mn, avail)))
		lo, hi := fc.MinMaxHeight(phys, cbH, bpV)
		inline = math.Max(0, fc.ClampSize(inline+bpV, lo, hi)-bpV)
	}
	b.W = inline
	f := &bfc{}
	if b.kind == kindGrid {
		// a vertical grid container: its rows run along the physical x
		// axis; a specified physical width is its definite block size
		forced := -1.0
		if w, ok := l.specW(b, b.lastCBW); ok && !phys.Width.IsAuto() {
			lo, hi := l.minMaxW(b, b.lastCBW)
			forced = math.Max(0, fc.ClampSize(w, lo, hi)-bpH)
		}
		l.layoutGrid(b, -1, forced)
	} else {
		l.layoutBlockContainer(b, f, 0, 0, -1, -1)
	}
	logicalH := b.H
	if fb := f.bottom(css.ClearBoth); fb > logicalH && !math.IsInf(fb, 0) {
		logicalH = fb
	}
	b.Style, b.border, b.padding = phys, saveB, saveP

	// physical width = logical block size, unless specified
	cw := logicalH
	if w, ok := l.specW(b, b.lastCBW); ok && !phys.Width.IsAuto() {
		lo, hi := l.minMaxW(b, b.lastCBW)
		cw = math.Max(0, fc.ClampSize(w, lo, hi)-bpH)
	} else if w, ok := absInsetWidth(b, phys); ok {
		// abspos with auto width and both left and right: the inset-
		// modified containing block decides the width (CSS 2.1 §10.3.7)
		lo, hi := l.minMaxW(b, b.lastCBW)
		cw = math.Max(0, fc.ClampSize(math.Max(w, bpH), lo, hi)-bpH)
	} else {
		lo, hi := l.minMaxW(b, b.lastCBW)
		cw = math.Max(0, fc.ClampSize(cw+bpH, lo, hi)-bpH)
	}
	if k == vertLR {
		mirrorBlockAxis(b, cw, 0)
	}
	b.W = clampf(cw + bpH)
	b.H = clampf(inline + bpV)
	ox, oy := b.border.Left+b.padding.Left, b.border.Top+b.padding.Top
	switch k {
	case vertSLR:
		b.rareData().vmat = geom.Matrix{A: 0, B: -1, C: 1, D: 0, E: ox, F: oy + inline}
	default:
		b.rareData().vmat = geom.Matrix{A: 0, B: 1, C: -1, D: 0, E: ox + cw, F: oy}
	}
	b.hasBase, b.lastOff = false, 0
	return simpleMargins(b)
}

// absInsetWidth returns the border-box width of an absolutely positioned
// box with an auto width whose left and right are both set, from its
// containing block width (lastCBW, set by layoutAbs).
// Orthogonal abspos children of a grid container keep their content
// width (Blink: their normal self-alignment does not stretch).
func absInsetWidth(b *Box, cs *css.ComputedStyle) (float64, bool) {
	if !b.abspos || !cs.Width.IsAuto() || b.lastCBW < 0 || b.Parent != nil && b.Parent.kind == kindGrid {
		return 0, false
	}
	left, okL := fc.Length(cs.Left, b.lastCBW)
	right, okR := fc.Length(cs.Right, b.lastCBW)
	if !okL || !okR {
		return 0, false
	}
	return b.lastCBW - left - right - b.margin.H(), true
}

// mirrorBlockAxis flips the logical y positions of b's content within a
// block size of h (recursively, so that every level is reversed).
func mirrorBlockAxis(b *Box, h float64, depth int) {
	if depth > maxLayoutDepth || (depth > 0 && b.mirrored) {
		return // cached boxes keep their mirrored content
	}
	b.mirrored = depth > 0
	for _, ln := range b.lines {
		ny := h - ln.y - ln.h
		d := ny - ln.y
		ln.y = ny
		ln.baseline += d
		for _, fr := range ln.frags {
			fr.y += d
			fr.baseline += d
			if fr.kind == fragAtomic && fr.box != nil {
				fr.box.Y += d
			}
		}
	}
	for _, c := range b.Kids {
		if c.kind == kindText || c.kind == kindInline || (c.inline && len(b.lines) > 0) {
			continue
		}
		if c.abspos {
			continue
		}
		c.Y = h - c.Y - c.H
		mirrorBlockAxis(c, c.H, depth+1)
	}
}
