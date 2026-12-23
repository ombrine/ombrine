package layout

// Multi-column layout (CSS Multi-column Layout 1), basic implementation.
//
// A multicol container lays out its content as a single column of the
// used column width, then fragments the result into columns: the content
// is cut into unbreakable pieces (line boxes, and monolithic blocks such
// as replaced elements, flex/grid containers, tables and floats), the
// column height is balanced (or taken from a definite height), and each
// piece is moved into its column. Blocks whose pieces all land in the same
// column move as a whole, so their backgrounds and borders follow; blocks
// that straddle a column break keep a single box at their original
// position. column-span: all children (direct block children only) split
// the content into column sets and are laid out at the container's full
// width.

import (
	"math"

	"browser/css"
	"browser/internal/geom"
)

const (
	maxColumns      = 1000
	maxColumnPieces = 200000
)

// multicol is the per-container state.
type multicol struct {
	n          int     // used column count
	colW, gap  float64 // used column width and gap
	full       float64 // the container's content width
	extra      float64 // padding added during layout to narrow the content box
	rules      []geom.Rect
	ruleStyle  css.BorderStyle
	ruleColor  css.Color
	ruleWidth  float64
	ruleOffset float64
}

// isMulticol reports whether b is a multi-column container.
func isMulticol(b *Box) bool {
	if b.Parent == nil || (b.kind != kindBlock && b.kind != kindCell) {
		return false
	}
	cs := b.Style
	return !cs.ColumnCount.Auto && cs.ColumnCount.Value > 0 || !cs.ColumnWidth.IsAuto() && !cs.ColumnWidth.IsNormal()
}

// columnGap returns the used column gap (normal = 1em in multicol).
func columnGap(cs *css.ComputedStyle, cw float64) float64 {
	if cs.ColumnGap.IsNormal() {
		return cs.FontSize
	}
	if cs.ColumnGap.HasPercent() {
		return math.Max(0, cs.ColumnGap.ResolvePx(cw))
	}
	return math.Max(0, cs.ColumnGap.Value)
}

// setupMulticol computes the used column count and width (§3.4) and
// narrows b's content box to one column for the layout pass.
func (l *lctx) setupMulticol(b *Box) *multicol {
	if !isMulticol(b) {
		return nil
	}
	cs := b.Style
	U := b.contentW()
	G := columnGap(cs, U)
	n := 1
	cw := 0.0
	hasW := !cs.ColumnWidth.IsAuto() && !cs.ColumnWidth.IsNormal()
	if hasW {
		cw = math.Max(1, cs.ColumnWidth.ResolvePx(U))
	}
	switch {
	case hasW && cs.ColumnCount.Auto:
		n = int(math.Floor((U + G) / (cw + G)))
	case hasW:
		n = min(cs.ColumnCount.Value, int(math.Floor((U+G)/(cw+G))))
	default:
		n = cs.ColumnCount.Value
	}
	n = max(1, min(n, maxColumns))
	W := math.Max(0, (U-float64(n-1)*G)/float64(n))
	mc := &multicol{n: n, colW: W, gap: G, full: U, extra: U - W}
	mc.ruleStyle, mc.ruleColor, mc.ruleWidth = cs.ColumnRuleStyle, cs.ColumnRuleColor, cs.ColumnRuleWidth
	b.padding.Right += mc.extra
	return mc
}

// colPiece is an unbreakable piece of a multicol container's content.
type colPiece struct {
	top, bot float64 // in the container's coordinates
	box      *Box    // monolithic box (or the spanner), nil for a line
	line     *lineBox
	spanner  bool
	forced   bool    // a forced column break precedes the piece (break-before / break-after)
	dx, dy   float64 // assigned shift
	setBot   float64 // bottom of the piece's column set (container coordinates, after the shift)
}

// colNode records the piece range of a container box for shifting.
type colNode struct {
	box        *Box
	top        float64 // border-box top in container coordinates
	from, to   int
	kids       []*colNode
	lines      bool // the pieces are box's own lines
	lineFrom   int
	monolithic bool
}

type colCollector struct {
	pieces    []colPiece
	budget    int
	forceNext bool // the next piece follows a forced break
}

func (cc *colCollector) add(p colPiece) int {
	if len(cc.pieces) >= maxColumnPieces {
		return -1
	}
	p.forced, cc.forceNext = cc.forceNext && !p.spanner, false
	cc.pieces = append(cc.pieces, p)
	return len(cc.pieces) - 1
}

// forcedColumnBreak reports break values that force a column break in
// a multi-column container on screen (CSS Fragmentation 3 §3.1: always
// breaks the innermost fragmentation context).
func forcedColumnBreak(v css.BreakValue) bool {
	return v == css.BreakValueColumn || v == css.BreakValueAlways
}

// monolithicBox reports whether a block-level box is laid out in one
// piece.
func monolithicBox(c *Box) bool {
	switch c.kind {
	case kindBlock:
		return c.float != css.FloatNone || c.inline
	case kindCell:
		return true
	}
	return true // replaced, flex, grid, table wrapper, ...
}

// collect gathers the pieces of box (at offset off from the container).
func (cc *colCollector) collect(b *Box, off float64, depth int, top bool) *colNode {
	node := &colNode{box: b, from: len(cc.pieces)}
	cc.budget--
	if depth > 200 || cc.budget < 0 {
		node.to = len(cc.pieces)
		return node
	}
	if len(b.lines) > 0 {
		node.lines = true
		node.lineFrom = len(cc.pieces)
		for _, ln := range b.lines {
			cc.add(colPiece{top: off + ln.y, bot: off + ln.y + ln.h, line: ln})
		}
	}
	for _, c := range b.Kids {
		if c.abspos || c.kind == kindText || c.kind == kindInline || c.kind == kindBR || c.kind == kindWBR || c.kind == kindMarker {
			continue
		}
		if c.inline && len(b.lines) > 0 {
			continue // atomic inlines move with their line
		}
		cy := off + c.Y
		if forcedColumnBreak(c.Style.BreakBefore) {
			cc.forceNext = true
		}
		if top && c.Style.ColumnSpan == css.ColumnSpanAll && c.float == css.FloatNone && c.kind != kindCell {
			cc.add(colPiece{top: cy - c.margin.Top, bot: cy + c.H + c.margin.Bottom, box: c, spanner: true})
			node.kids = append(node.kids, &colNode{box: c, from: len(cc.pieces) - 1, to: len(cc.pieces), monolithic: true})
			continue
		}
		if monolithicBox(c) || (len(c.Kids) == 0 && len(c.lines) == 0) {
			i := cc.add(colPiece{top: cy, bot: cy + c.H, box: c})
			if i >= 0 {
				node.kids = append(node.kids, &colNode{box: c, from: i, to: i + 1, monolithic: true})
			}
		} else {
			k := cc.collect(c, cy, depth+1, false)
			k.top = cy
			node.kids = append(node.kids, k)
		}
		if forcedColumnBreak(c.Style.BreakAfter) {
			cc.forceNext = true
		}
	}
	node.to = len(cc.pieces)
	return node
}

// columnsNeeded is the number of columns greedy filling needs at column
// height h.
func columnsNeeded(ps []colPiece, h float64) int {
	if len(ps) == 0 {
		return 1
	}
	n := 1
	s := ps[0].top
	for k, p := range ps {
		if (p.forced && k > 0) || (p.bot-s > h+0.01 && p.top > s+0.01) {
			n++
			s = p.top
		}
	}
	return n
}

// fragmentColumns moves b's content into columns and returns the new
// content height.
func (l *lctx) fragmentColumns(b *Box, mc *multicol, contentH float64, hasDef bool, defH float64) float64 {
	b.padding.Right -= mc.extra
	cc := &colCollector{budget: 400000}
	cy := b.contentY()
	root := cc.collect(b, 0, 0, true)
	ps := cc.pieces
	fill := b.Style.ColumnFill
	step := mc.colW + mc.gap
	// colX is the x offset of column k from the first column's place
	// (the narrowed content box, at the left): columns flow from the
	// inline start, the right in RTL (§2, column boxes are ordered in the
	// inline base direction of the multicol container)
	rtl := b.Style.Direction == css.DirectionRtl
	colX := func(k int) float64 {
		if rtl {
			return float64(mc.n-1-k) * step
		}
		return float64(k) * step
	}
	mc.rules = nil
	T := cy // top of the next column set (container coordinates)
	i := 0
	for i <= len(ps) {
		// the pieces of this column set
		j := i
		for j < len(ps) && !ps[j].spanner {
			j++
		}
		seg := ps[i:j]
		if len(seg) > 0 {
			total := seg[len(seg)-1].bot - seg[0].top
			for _, p := range seg {
				total = math.Max(total, p.bot-seg[0].top)
			}
			var h float64
			if hasDef && fill == css.ColumnFillAuto {
				h = defH
			} else {
				lo := 0.0
				for _, p := range seg {
					lo = math.Max(lo, p.bot-p.top)
				}
				hi := math.Max(lo, total)
				// forced breaks may need more columns than there are
				// (overflow columns): balance those as well as possible
				target := max(mc.n, columnsNeeded(seg, hi))
				if columnsNeeded(seg, lo) <= target {
					h = lo
				} else {
					for k := 0; k < 30 && hi-lo > 0.5; k++ {
						mid := (lo + hi) / 2
						if columnsNeeded(seg, mid) <= target {
							hi = mid
						} else {
							lo = mid
						}
					}
					h = hi
				}
				if hasDef {
					h = math.Min(h, math.Max(defH-(T-cy), 0))
				}
			}
			h = math.Max(h, 1)
			col := 0
			s := seg[0].top
			used := 0.0
			for k := range seg {
				p := &seg[k]
				brk := p.bot-s > h+0.01 && p.top > s+0.01 && (col+1 < mc.n || hasDef)
				if (brk || (p.forced && k > 0)) && col+1 < maxColumns {
					used = math.Max(used, seg[k-1].bot-s)
					col++
					s = p.top
				}
				p.dx = colX(col)
				p.dy = T - s
			}
			used = math.Max(used, seg[len(seg)-1].bot-s)
			for _, p := range seg {
				used = math.Max(used, p.bot+p.dy-T)
			}
			setH := used
			if hasDef && fill == css.ColumnFillAuto {
				setH = math.Max(used, h)
			}
			for k := range seg {
				seg[k].setBot = T + setH
			}
			if col > 0 && mc.ruleStyle != css.BorderStyleNone && mc.ruleStyle != css.BorderStyleHidden && mc.ruleWidth > 0 {
				for k := 1; k <= col; k++ {
					x := b.contentX() + colX(k) - mc.gap/2
					if rtl {
						x += step // the gap right of column k
					}
					mc.rules = append(mc.rules, geom.RectXYWH(x-mc.ruleWidth/2, T, mc.ruleWidth, setH))
				}
			}
			T += setH
		}
		if j < len(ps) {
			sp := &ps[j]
			sp.dy = T - sp.top
			T += sp.bot - sp.top
			sp.setBot = T
		}
		i = j + 1
	}
	applyColumnShifts(root, ps, true, 0, 0)
	return math.Max(0, T-cy)
}

// applyColumnShifts moves the boxes and lines of node by their pieces'
// shifts: a box whose pieces all share one shift moves as a whole. A box
// that straddles a column break moves with its first piece and is cut at
// the end of that column set (its later fragments have no box). accX/accY
// is the shift already applied to an ancestor.
func applyColumnShifts(node *colNode, ps []colPiece, isRoot bool, accX, accY float64) {
	if node.from >= node.to {
		return
	}
	first := ps[node.from]
	dx, dy := first.dx, first.dy
	uniform := true
	for k := node.from + 1; k < node.to; k++ {
		if ps[k].dx != dx || ps[k].dy != dy {
			uniform = false
			break
		}
	}
	b := node.box
	if !isRoot {
		b.X += dx - accX
		b.Y += dy - accY
		if dx != accX || dy != accY {
			assignDirty(b.Parent)
		}
		if node.monolithic || uniform {
			return
		}
		// straddling: keep the first fragment only
		if h := first.setBot - (node.top + dy); h >= 0 && h < b.H {
			b.H = h
		}
		accX, accY = dx, dy
	}
	if node.lines {
		for k, ln := range b.lines {
			idx := node.lineFrom + k
			if idx >= len(ps) || ps[idx].line != ln {
				break
			}
			shiftLine(ln, ps[idx].dx-accX, ps[idx].dy-accY)
		}
	}
	for _, k := range node.kids {
		applyColumnShifts(k, ps, false, accX, accY)
	}
}

// shiftLine moves a line box with its fragments (and atomic inlines).
func shiftLine(ln *lineBox, dx, dy float64) {
	if dx == 0 && dy == 0 {
		return
	}
	ln.x += dx
	ln.y += dy
	ln.baseline += dy
	for _, fr := range ln.frags {
		fr.x += dx
		fr.y += dy
		fr.baseline += dy
		if fr.kind == fragAtomic && fr.box != nil {
			fr.box.X += dx
			fr.box.Y += dy
			if dx != 0 || dy != 0 {
				assignDirty(fr.box.Parent)
			}
		}
	}
}
