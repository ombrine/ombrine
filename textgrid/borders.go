package textgrid

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
)

// Borders: in text mode every visible border is one cell thick (engine's
// text-mode style override), so a box's border is the outermost ring of
// the cells its border box covers. Its strokes are OR-ed into the cells
// (Cell.Line): adjacent boxes and table cells join as ┬ ├ ┼.

// edgeCol / edgeRow return the cell boundary nearest to a device edge.
func edgeCol(x float64) int { return int(math.Floor(x/CellW + 0.5)) }
func edgeRow(y float64) int { return int(math.Floor(y/CellH + 0.5)) }

// cellRect returns the cells of a device rectangle by rounding its edges
// to cell boundaries (at least one cell for a non-empty rectangle).
func cellRect(r geom.Rect) Rect {
	if !finiteRect(r) {
		return Rect{}
	}
	cr := Rect{C0: edgeCol(r.Min.X), R0: edgeRow(r.Min.Y), C1: edgeCol(r.Max.X), R1: edgeRow(r.Max.Y)}
	if r.W() > 0 && cr.C1 <= cr.C0 {
		cr.C1 = cr.C0 + 1
	}
	if r.H() > 0 && cr.R1 <= cr.R0 {
		cr.R1 = cr.R0 + 1
	}
	return cr
}

func (g *Grid) clip(r Rect) Rect {
	r.C0, r.C1 = clampInt(r.C0, 0, g.Cols), clampInt(r.C1, 0, g.Cols)
	r.R0, r.R1 = clampInt(r.R0, 0, g.Rows), clampInt(r.R1, 0, g.Rows)
	return r
}

type borderSide struct {
	on    bool
	col   Color
	style uint8 // LineDouble / LineHeavy
}

func sideOf(w float64, st css.BorderStyle, c css.Color) borderSide {
	if !(w > 0) || st == css.BorderStyleNone || st == css.BorderStyleHidden || c.A == 0 {
		return borderSide{}
	}
	s := borderSide{on: true, col: RGB(c.R, c.G, c.B)}
	switch st {
	case css.BorderStyleDouble:
		s.style = LineDouble
	}
	return s
}

// stroke ORs line bits into cell (c, r) and marks it as a border cell.
func (g *Grid) stroke(c, r int, bits uint8, col Color) {
	if c < 0 || r < 0 || c >= g.Cols || r >= g.Rows {
		return
	}
	cell := &g.Cells[r*g.Cols+c]
	cell.Line |= bits
	cell.Attr |= Border
	if col.Valid() {
		cell.LineFG = col
	}
}

// markBorder marks a cell as a border cell without strokes (the band an
// inline box's border would occupy).
func (g *Grid) markBorder(c, r int) {
	if c < 0 || r < 0 || c >= g.Cols || r >= g.Rows {
		return
	}
	g.Cells[r*g.Cols+c].Attr |= Border
}

// drawBox draws the border of the cells of rectangle b with sides
// top, right, bottom, left.
func (g *Grid) drawBox(b Rect, s [4]borderSide, round [4]bool) {
	if b.Empty() {
		return
	}
	top, right, bottom, left := s[0], s[1], s[2], s[3]
	lastC, lastR := b.C1-1, b.R1-1
	// horizontal lines
	for _, h := range []struct {
		side borderSide
		row  int
	}{{top, b.R0}, {bottom, lastR}} {
		if !h.side.on || (h.row == lastR && h.row == b.R0 && h.side == bottom && top.on) {
			continue
		}
		for c := b.C0; c <= lastC; c++ {
			var bits uint8
			if c > b.C0 || !left.on {
				bits |= LineLeft
			}
			if c < lastC || !right.on {
				bits |= LineRight
			}
			g.stroke(c, h.row, bits|h.side.style, h.side.col)
		}
	}
	for _, v := range []struct {
		side borderSide
		col  int
	}{{left, b.C0}, {right, lastC}} {
		if !v.side.on || (v.col == lastC && v.col == b.C0 && v.side == right && left.on) {
			continue
		}
		for r := b.R0; r <= lastR; r++ {
			var bits uint8
			if r > b.R0 || !top.on {
				bits |= LineUp
			}
			if r < lastR || !bottom.on {
				bits |= LineDown
			}
			g.stroke(v.col, r, bits|v.side.style, v.side.col)
		}
	}
	// rounded corners
	corners := [4][2]int{{b.C0, b.R0}, {lastC, b.R0}, {lastC, lastR}, {b.C0, lastR}}
	for i, k := range corners {
		if round[i] && k[0] >= 0 && k[1] >= 0 && k[0] < g.Cols && k[1] < g.Rows {
			cell := &g.Cells[k[1]*g.Cols+k[0]]
			if d := cell.Line & 15; d == LineRight|LineDown || d == LineLeft|LineDown || d == LineRight|LineUp || d == LineLeft|LineUp {
				cell.Line |= LineRound
			}
		}
	}
}

// borders draws the borders of every element with a box.
func (r *renderer) borders() {
	g := r.g
	n := 0
	r.doc.Walk(func(el *dom.Node) bool {
		if el.Type != dom.ElementNode {
			return true
		}
		if el.Namespace == dom.NamespaceSVG || el.Namespace == dom.NamespaceMathML {
			return false
		}
		n++
		if n > 500000 {
			return false
		}
		_, bw, _, ok := r.tree.BoxEdges(el)
		if !ok || bw[0]+bw[1]+bw[2]+bw[3] <= 0 {
			return true
		}
		cs := r.res.Style(el)
		if cs == nil || cs.Visibility != css.VisibilityVisible {
			return true
		}
		if isControl(el) {
			return true // drawn as [ ] (elems.go)
		}
		sides := [4]borderSide{
			sideOf(bw[0], cs.BorderTopStyle, cs.BorderTopColor),
			sideOf(bw[1], cs.BorderRightStyle, cs.BorderRightColor),
			sideOf(bw[2], cs.BorderBottomStyle, cs.BorderBottomColor),
			sideOf(bw[3], cs.BorderLeftStyle, cs.BorderLeftColor),
		}
		if !sides[0].on && !sides[1].on && !sides[2].on && !sides[3].on {
			return true
		}
		if cs.Display.IsInlineFlow() {
			// fragments: the left border on the first, the right on the last
			rects := r.tree.ClientRects(el)
			if len(rects) == 0 {
				return true
			}
			first, last := g.clip(cellRect(rects[0])), g.clip(cellRect(rects[len(rects)-1]))
			if sides[3].on && !first.Empty() {
				for row := first.R0; row < first.R1; row++ {
					g.stroke(first.C0, row, LineUp|LineDown|sides[3].style, sides[3].col)
				}
			}
			if sides[1].on && !last.Empty() {
				for row := last.R0; row < last.R1; row++ {
					g.stroke(last.C1-1, row, LineUp|LineDown|sides[1].style, sides[1].col)
				}
			}
			return true
		}
		bb, ok := r.tree.BorderBox(el)
		if !ok || bb.Empty() {
			return true
		}
		b := cellRect(bb)
		if cs.BorderCollapse == css.BorderCollapseCollapse && cs.Display.IsInternal() {
			// collapsed table borders: the border box edges are the
			// centres of the shared borders; neighbours draw on the
			// same cells and their strokes join
			b = Rect{C0: int(math.Floor(bb.Min.X / CellW)), R0: int(math.Floor(bb.Min.Y / CellH)),
				C1: int(math.Floor(bb.Max.X/CellW)) + 1, R1: int(math.Floor(bb.Max.Y/CellH)) + 1}
		}
		if b.C1-b.C0 > 2*g.Cols+4 || b.R1-b.R0 > MaxRows {
			return true
		}
		round := [4]bool{
			cs.BorderTopLeftRadius.H.Value > 0, cs.BorderTopRightRadius.H.Value > 0,
			cs.BorderBottomRightRadius.H.Value > 0, cs.BorderBottomLeftRadius.H.Value > 0,
		}
		g.drawBox(b, sides, round)
		return true
	})
}
