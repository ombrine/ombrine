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
	if b.kind != kindBlock && b.kind != kindGrid && b.kind != kindFlex || vertKind(b.Style.WritingMode) == vertNone {
		return false
	}
	return b.Parent == nil || b.Parent.Style.WritingMode == css.WritingModeHorizontalTb
}

// logicalStyle returns cs with its physical box properties rotated into
// the logical space of writing mode k, and a horizontal writing mode.
func logicalStyle(cs *css.ComputedStyle, k uint8) *css.ComputedStyle {
	s := cs.Clone()
	s.WritingMode = css.WritingModeHorizontalTb
	// sideways-rl uses an alphabetic baseline (CSS Writing Modes §4.2),
	// unlike vertical-rl/lr which use a central baseline unless sideways.
	if cs.WritingMode == css.WritingModeSidewaysRl {
		s.TextOrientation = css.TextOrientationSideways
	}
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
	// In vertical writing modes, align-* runs horizontally (left/right
	// map to logical start/end). justify-* runs vertically along the inline
	// axis where left/right mean line-left/line-right, so justify-* stays.
	// For a column flex container, the main/cross axes swap: justify-content
	// runs horizontally (block axis) and align-items/align-content run
	// vertically (inline axis).
	rotAlign := func(a css.Alignment) css.Alignment {
		switch a.Keyword {
		case css.AlignKeywordLeft:
			if k == vertRL {
				a.Keyword = css.AlignKeywordEnd
			} else {
				a.Keyword = css.AlignKeywordStart
			}
		case css.AlignKeywordRight:
			if k == vertRL {
				a.Keyword = css.AlignKeywordStart
			} else {
				a.Keyword = css.AlignKeywordEnd
			}
		}
		return a
	}
	s.AlignSelf = rotAlign(cs.AlignSelf)
	if cs.Display.IsFlexContainer() && (cs.FlexDirection == css.FlexDirectionColumn || cs.FlexDirection == css.FlexDirectionColumnReverse) {
		s.JustifyContent = rotAlign(cs.JustifyContent)
	} else {
		s.AlignItems = rotAlign(cs.AlignItems)
		s.AlignContent = rotAlign(cs.AlignContent)
	}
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
	type oppKey struct {
		s  *css.ComputedStyle
		pa css.Alignment
	}
	oppCache := map[oppKey]*css.ComputedStyle{}
	type item struct {
		b     *Box
		k     uint8 // writing mode of the enclosing vertical root (0: none)
		vroot *Box  // enclosing vertical root (nil when k == vertNone)
	}
	stack := []item{{root, 0, nil}}
	for n := 0; len(stack) > 0 && n < 4_000_000; n++ {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		b, k, vroot := it.b, it.k, it.vroot
		if k == vertNone && t.keptTree(b) && b.nsub > 0 && b.sflags&subVert == 0 {
			continue // an unchanged subtree without vertical writing modes
		}
		// An abspos box whose containing block escapes outside the vertical
		// root is laid out and painted in that outer CB's space (without
		// vroot's vmat), so it must not be logicalized into vroot's space.
		if k != vertNone && b.abspos && !insideRoot(absCB(b), vroot) {
			k, vroot = vertNone, nil
		}
		kidK, kidRoot := k, vroot
		if k == vertNone {
			if isVerticalRoot(b) {
				kidK = vertKind(b.Style.WritingMode)
				b.vert = kidK
				kidRoot = b
			}
		} else if b.Style != nil {
			bk := vertKind(b.Style.WritingMode)
			isColFlexChild := b.Parent != nil && b.Parent.Style != nil && b.Parent.kind == kindFlex &&
				(b.Parent.Style.FlexDirection == css.FlexDirectionColumn || b.Parent.Style.FlexDirection == css.FlexDirectionColumnReverse)
			if bk == k {
				orig := b.Style
				ls := cache[orig]
				if ls == nil {
					ls = logicalStyle(orig, k)
					cache[orig] = ls
				}
				if isColFlexChild && (orig.AlignSelf.Keyword == css.AlignKeywordLeft || orig.AlignSelf.Keyword == css.AlignKeywordRight) {
					ls = ls.Clone()
					ls.AlignSelf = orig.AlignSelf
				}
				b.Style = ls
			} else if b.Parent != nil && b.Parent.Style != nil && b.Parent.kind == kindFlex && b.Parent.vert == k {
				// A direct child of a vertical flex container with a different
				// writing mode (e.g. horizontal-tb or vertical-lr inside
				// vertical-rl): rotate its physical box properties into the
				// container's logical space and resolve self-start/self-end from
				// its own writing mode and direction.
				orig := b.Style
				ls := logicalStyle(orig, k)
				if isColFlexChild && (orig.AlignSelf.Keyword == css.AlignKeywordLeft || orig.AlignSelf.Keyword == css.AlignKeywordRight) {
					ls.AlignSelf = orig.AlignSelf
				} else {
					ls.AlignSelf = mapChildSelfAlign(orig.AlignSelf, orig, b.Parent.Style, k)
				}
				if !isColFlexChild && ((k == vertRL && bk == vertLR) || (k == vertLR && bk == vertRL)) {
					a := ls.AlignSelf
					if a.Keyword == css.AlignKeywordAuto {
						if pk := b.Parent.Style.AlignItems.Keyword; pk == css.AlignKeywordBaseline || pk == css.AlignKeywordLastBaseline {
							a = b.Parent.Style.AlignItems
						}
					}
					switch a.Keyword {
					case css.AlignKeywordBaseline:
						a.Keyword = css.AlignKeywordLastBaseline
						ls.AlignSelf = a
					case css.AlignKeywordLastBaseline:
						a.Keyword = css.AlignKeywordBaseline
						ls.AlignSelf = a
					}
				}
				b.Style = ls
			} else if (k == vertRL && bk == vertLR) || (k == vertLR && bk == vertRL) {
				// Parallel vertical writing mode with opposite block-flow
				// direction: logicalize dimensions into k's space and flip
				// self-start/self-end and first/last baseline alignment.
				var pa css.Alignment
				if b.Style.AlignSelf.Keyword == css.AlignKeywordAuto && b.Parent != nil && b.Parent.Style != nil {
					if pk := b.Parent.Style.AlignItems.Keyword; pk == css.AlignKeywordBaseline || pk == css.AlignKeywordLastBaseline {
						pa = b.Parent.Style.AlignItems
					}
				}
				ok := oppKey{b.Style, pa}
				ls := oppCache[ok]
				if ls == nil {
					ls = logicalStyle(b.Style, k)
					a := ls.AlignSelf
					if a.Keyword == css.AlignKeywordAuto && pa.Keyword != 0 {
						a = pa
					}
					switch a.Keyword {
					case css.AlignKeywordSelfStart:
						a.Keyword = css.AlignKeywordEnd
					case css.AlignKeywordSelfEnd:
						a.Keyword = css.AlignKeywordStart
					case css.AlignKeywordBaseline:
						a.Keyword = css.AlignKeywordLastBaseline
					case css.AlignKeywordLastBaseline:
						a.Keyword = css.AlignKeywordBaseline
					}
					ls.AlignSelf = a
					oppCache[ok] = ls
				}
				b.Style = ls
			}
		}
		for i := len(b.Kids) - 1; i >= 0; i-- {
			stack = append(stack, item{b.Kids[i], kidK, kidRoot})
		}
		if b.marker() != nil {
			stack = append(stack, item{b.marker(), kidK, kidRoot})
		}
	}
}

// mapChildSelfAlign maps self-start / self-end alignment a on a child with
// physical style cs inside a vertical flex container with physical style ps
// (vertKind k) to start / end in the container's logical coordinate space.
func mapChildSelfAlign(a css.Alignment, cs, ps *css.ComputedStyle, k uint8) css.Alignment {
	if a.Keyword != css.AlignKeywordSelfStart && a.Keyword != css.AlignKeywordSelfEnd {
		return a
	}
	row := ps.FlexDirection == css.FlexDirectionRow || ps.FlexDirection == css.FlexDirectionRowReverse
	ck := vertKind(cs.WritingMode)
	var same bool
	if row {
		// Cross axis is physical horizontal.
		parentStartRight := k == vertRL
		var childStartRight bool
		if ck == vertNone {
			childStartRight = cs.Direction == css.DirectionRtl
		} else {
			childStartRight = ck == vertRL
		}
		same = parentStartRight == childStartRight
	} else {
		// Cross axis is physical vertical.
		parentStartBottom := (k == vertSLR) != (ps.Direction == css.DirectionRtl)
		var childStartBottom bool
		if ck == vertNone {
			childStartBottom = false
		} else {
			childStartBottom = (ck == vertSLR) != (cs.Direction == css.DirectionRtl)
		}
		same = parentStartBottom == childStartBottom
	}
	if a.Keyword == css.AlignKeywordSelfStart {
		if same {
			a.Keyword = css.AlignKeywordStart
		} else {
			a.Keyword = css.AlignKeywordEnd
		}
	} else {
		if same {
			a.Keyword = css.AlignKeywordEnd
		} else {
			a.Keyword = css.AlignKeywordStart
		}
	}
	return a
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
	if b.kind == kindGrid || b.kind == kindFlex {
		// border and padding stay physical (b.border/b.padding are zeroed
		// below): the grid/flex intrinsic sizes must not count them again
		ls.BorderTopWidth, ls.BorderRightWidth, ls.BorderBottomWidth, ls.BorderLeftWidth = 0, 0, 0, 0
		ls.PaddingTop, ls.PaddingRight, ls.PaddingBottom, ls.PaddingLeft = css.Length{}, css.Length{}, css.Length{}, css.Length{}
	}
	if b.kind == kindFlex {
		ls.OverflowX, ls.OverflowY = phys.OverflowY, phys.OverflowX
		if r := phys.AspectRatio.Ratio; r > 0 && !math.IsInf(r, 0) {
			ls.AspectRatio.Ratio = 1 / r
			ls.AspectRatio.W, ls.AspectRatio.H = phys.AspectRatio.H, phys.AspectRatio.W
		}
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
	isIntrinsicKW := func(u css.Unit) bool {
		return u == css.UnitMinContent || u == css.UnitMaxContent || u == css.UnitFitContent
	}
	forcedW := -1.0
	if b.kind == kindFlex {
		if !phys.Width.IsAuto() && !isIntrinsicKW(phys.Width.Unit) {
			if w, ok := l.specW(b, b.lastCBW); ok {
				lo, hi := l.minMaxW(b, b.lastCBW)
				forcedW = math.Max(0, fc.ClampSize(w, lo, hi)-bpH)
			}
		} else if phys.Width.IsAuto() {
			if w, ok := absInsetWidth(b, phys); ok {
				lo, hi := l.minMaxW(b, b.lastCBW)
				forcedW = math.Max(0, fc.ClampSize(math.Max(w, bpH), lo, hi)-bpH)
			}
		}
		lo, hi := l.minMaxW(b, b.lastCBW)
		if lo > bpH {
			ls.MinHeight = css.Px(math.Max(0, lo-bpH))
		}
		if !math.IsInf(hi, 1) {
			ls.MaxHeight = css.Px(math.Max(0, hi-bpH))
		}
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
		var mn, mx float64
		if b.kind == kindFlex && forcedW >= 0 {
			ls.Height = css.Px(forcedW)
			mn, mx = l.contentWidths(b, -1)
			ls.Height = css.LengthAuto
		} else {
			mn, mx = l.contentWidths(b, -1)
		}
		inline = math.Max(0, math.Min(mx, math.Max(mn, avail)))
		lo, hi := fc.MinMaxHeight(phys, cbH, bpV)
		inline = math.Max(0, fc.ClampSize(inline+bpV, lo, hi)-bpV)
	}
	b.W = inline
	f := &bfc{}
	// A vertical root's block axis is physical width; if specified as a
	// definite size, pass it as forcedH to the logical layout so rows and
	// children with percentage block sizes resolve against it.
	// (b.Style is currently ls with auto width, so read phys directly;
	// subtract any content-box scrollbar gutter just like specW does.)
	forced := -1.0
	if !phys.Width.IsAuto() && !isIntrinsicKW(phys.Width.Unit) {
		bpW := bpH - b.contentBoxGutterW()
		if w, ok := fc.Width(phys, b.lastCBW, bpW); ok {
			lo, hi := fc.MinMaxWidth(phys, b.lastCBW, bpW)
			forced = math.Max(0, fc.ClampSize(w, lo, hi)-bpH)
		}
	}
	if b.kind == kindGrid {
		l.layoutGrid(b, -1, forced)
	} else if b.kind == kindFlex {
		l.layoutFlex(b, -1, forcedW)
	} else {
		l.layoutBlockContainer(b, f, 0, 0, -1, forced)
	}
	logicalH := b.H
	if fb := f.bottom(css.ClearBoth); fb > logicalH && !math.IsInf(fb, 0) {
		logicalH = fb
	}
	b.Style, b.border, b.padding = phys, saveB, saveP
	if b.kind == kindGrid || b.kind == kindFlex {
		// Escaping abspos children (whose CB is outside b) had their static
		// position recorded while b.border/padding were zeroed; update it
		// to b's physical content-box origin.
		for _, kc := range b.Kids {
			if kc.abspos && absCB(kc) != b {
				kc.setStatic(b.contentX(), b.contentY())
			}
		}
	}

	// physical width = logical block size, unless specified
	cw := logicalH
	if !phys.Width.IsAuto() && !isIntrinsicKW(phys.Width.Unit) {
		if w, ok := l.specW(b, b.lastCBW); ok {
			lo, hi := l.minMaxW(b, b.lastCBW)
			cw = math.Max(0, fc.ClampSize(w, lo, hi)-bpH)
		}
	} else if phys.Width.IsAuto() {
		if w, ok := absInsetWidth(b, phys); ok {
			// abspos with auto width and both left and right: the inset-
			// modified containing block decides the width (CSS 2.1 §10.3.7)
			lo, hi := l.minMaxW(b, b.lastCBW)
			cw = math.Max(0, fc.ClampSize(math.Max(w, bpH), lo, hi)-bpH)
		} else {
			lo, hi := l.minMaxW(b, b.lastCBW)
			cw = math.Max(0, fc.ClampSize(cw+bpH, lo, hi)-bpH)
		}
	} else {
		// width: min-content / max-content / fit-content on a vertical root
		// uses its block-axis size (logicalH), not inline contentWidths.
		lo, hi := fc.MinMaxWidth(phys, b.lastCBW, bpH)
		cw = math.Max(0, fc.ClampSize(cw+bpH, lo, hi)-bpH)
	}
	// For vertical grids and flex containers, lay out non-anchored abspos
	// boxes whose containing block is b while b is in logical coordinates, so
	// grid areas, cbRect, static alignment and vertLR mirroring operate in
	// the same logical space as in-flow items. Anchored boxes stay queued for
	// block.go after mirroring (anchor.go expects mirrored anchors).
	if (b.kind == kindGrid || b.kind == kindFlex) && l.isAbsCB(b) {
		var anchored []*Box
		if q := l.absq[b]; len(q) > 0 {
			rest := q[:0]
			for _, c := range q {
				if anchorRelevant(c.Style) {
					anchored = append(anchored, c)
				} else {
					rest = append(rest, c)
				}
			}
			l.absq[b] = rest
		}
		if len(l.absq[b]) > 0 {
			b.Style = ls
			b.border, b.padding = fc.Edges{}, fc.Edges{}
			b.W, b.H = inline, cw
			prevCB, prevPad := l.vertCB, l.vertPad
			l.vertCB = b
			switch k {
			case vertRL:
				l.vertPad = fc.Edges{Top: saveP.Right, Right: saveP.Bottom, Bottom: saveP.Left, Left: saveP.Top}
			case vertLR:
				l.vertPad = fc.Edges{Top: saveP.Left, Right: saveP.Bottom, Bottom: saveP.Right, Left: saveP.Top}
			case vertSLR:
				l.vertPad = fc.Edges{Top: saveP.Left, Right: saveP.Top, Bottom: saveP.Right, Left: saveP.Bottom}
			}
			l.layoutAbsFor(b)
			l.vertCB, l.vertPad = prevCB, prevPad
			b.Style, b.border, b.padding = phys, saveB, saveP
		}
		if len(anchored) > 0 {
			l.absq[b] = append(l.absq[b], anchored...)
		}
	}
	if k == vertLR {
		mirrorBlockAxis(b, b, cw, 0)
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
// root is the vertLR root being mirrored; abspos boxes whose containing
// block lies within root are mirrored with their containing coordinate
// space, while abspos boxes escaping above root are left untouched.
func mirrorBlockAxis(root, b *Box, h float64, depth int) {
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
		if c.abspos && ((root.kind != kindGrid && root.kind != kindFlex) || anchorRelevant(c.Style) || !insideRoot(absCB(c), root)) {
			continue
		}
		c.Y = h - c.Y - c.H
		mirrorBlockAxis(root, c, c.H, depth+1)
	}
}

func insideRoot(cb, root *Box) bool {
	for p, n := cb, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p == root {
			return true
		}
	}
	return false
}
