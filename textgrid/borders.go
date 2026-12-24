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
// The right half of a wide character keeps no strokes (they would be
// drawn after the character, shifting the row).
func (g *Grid) stroke(c, r int, bits uint8, col Color) {
	if c < 0 || r < 0 || c >= g.Cols || r >= g.Rows {
		return
	}
	i := r*g.Cols + c
	cell := &g.Cells[i]
	if cell.R == 0 && cell.W == 0 && c > 0 && g.Cells[i-1].W == 2 {
		return
	}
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

// borderBox is the border of an element's box in cells: the ring of
// cells of rectangle b (block boxes), or the left side of the first and
// the right side of the last fragment (inline boxes).
type borderBox struct {
	b           Rect
	sides       [4]borderSide // top, right, bottom, left
	round       [4]bool
	inline      bool
	first, last Rect // inline: first and last fragment
	// px: the border box in device pixels (inline: the first fragment;
	// pxLast the last one)
	px, pxLast geom.Rect
	collapsed  bool // a table part with collapsed borders
	state      uint8
}

// borderBox.state
const (
	boxPending uint8 = iota // its border has not been painted yet
	boxHidden               // painted invisibly (opacity 0, clipped out) so far
	boxDrawn                // drawn into the cells
)

// strokes calls fn for every stroke of the border (on-grid cells only;
// a tall or wide offscreen box costs no loop per cell).
func (g *Grid) strokes(x *borderBox, fn func(c, r int, bits uint8, col Color)) {
	if x.inline {
		if s := x.sides[3]; s.on && !x.first.Empty() && x.first.C0 >= 0 && x.first.C0 < g.Cols {
			for row := max(x.first.R0, 0); row < min(x.first.R1, g.Rows); row++ {
				fn(x.first.C0, row, LineUp|LineDown|s.style, s.col)
			}
		}
		if s := x.sides[1]; s.on && !x.last.Empty() && x.last.C1-1 >= 0 && x.last.C1-1 < g.Cols {
			for row := max(x.last.R0, 0); row < min(x.last.R1, g.Rows); row++ {
				fn(x.last.C1-1, row, LineUp|LineDown|s.style, s.col)
			}
		}
		return
	}
	b := x.b
	if b.Empty() {
		return
	}
	top, right, bottom, left := x.sides[0], x.sides[1], x.sides[2], x.sides[3]
	lastC, lastR := b.C1-1, b.R1-1
	// horizontal lines
	for _, h := range [2]struct {
		side borderSide
		row  int
	}{{top, b.R0}, {bottom, lastR}} {
		if !h.side.on || (h.row == lastR && h.row == b.R0 && h.side == bottom && top.on) || h.row < 0 || h.row >= g.Rows {
			continue
		}
		for c := max(b.C0, 0); c <= min(lastC, g.Cols-1); c++ {
			var bits uint8
			if c > b.C0 || !left.on {
				bits |= LineLeft
			}
			if c < lastC || !right.on {
				bits |= LineRight
			}
			fn(c, h.row, bits|h.side.style, h.side.col)
		}
	}
	for _, v := range [2]struct {
		side borderSide
		col  int
	}{{left, b.C0}, {right, lastC}} {
		if !v.side.on || (v.col == lastC && v.col == b.C0 && v.side == right && left.on) || v.col < 0 || v.col >= g.Cols {
			continue
		}
		for r := max(b.R0, 0); r <= min(lastR, g.Rows-1); r++ {
			var bits uint8
			if r > b.R0 || !top.on {
				bits |= LineUp
			}
			if r < lastR || !bottom.on {
				bits |= LineDown
			}
			fn(v.col, r, bits|v.side.style, v.side.col)
		}
	}
}

// drawBorder draws the border into the cells, except those skip reports
// (nil: none).
func (g *Grid) drawBorder(x *borderBox, skip func(i int) bool) {
	g.strokes(x, func(c, r int, bits uint8, col Color) {
		if skip == nil || !skip(r*g.Cols+c) {
			g.stroke(c, r, bits, col)
		}
	})
	if x.inline {
		return
	}
	// rounded corners
	b := x.b
	lastC, lastR := b.C1-1, b.R1-1
	corners := [4][2]int{{b.C0, b.R0}, {lastC, b.R0}, {lastC, lastR}, {b.C0, lastR}}
	for i, k := range corners {
		if x.round[i] && k[0] >= 0 && k[1] >= 0 && k[0] < g.Cols && k[1] < g.Rows {
			if skip != nil && skip(k[1]*g.Cols+k[0]) {
				continue
			}
			cell := &g.Cells[k[1]*g.Cols+k[0]]
			if d := cell.Line & 15; d == LineRight|LineDown || d == LineLeft|LineDown || d == LineRight|LineUp || d == LineLeft|LineUp {
				cell.Line |= LineRound
			}
		}
	}
}

// drawBox draws the border of the cells of rectangle b with sides
// top, right, bottom, left.
func (g *Grid) drawBox(b Rect, s [4]borderSide, round [4]bool) {
	g.drawBorder(&borderBox{b: b, sides: s, round: round}, nil)
}

// Limits on the borders of one render.
const (
	maxBorderElems = 500000  // elements visited
	maxBorderBoxes = 1 << 17 // bordered boxes kept
)

// borders collects the borders of every element with a box (in the flat
// tree: shadow trees too) and marks the cells each one strokes. They are
// drawn while painting, when the painter paints them (paint order: an
// opaque box painted later, a dialog or a menu, hides the lines under
// it, see cellPainter.Fill), and the ones it never paints at the end
// (finishBorders).
func (r *renderer) borders() {
	g := r.g
	p := r.p
	n := 0
	walkFlat(&r.doc.Node, func(el *dom.Node) bool {
		if el.Type != dom.ElementNode {
			return true
		}
		if el.Namespace == dom.NamespaceSVG || el.Namespace == dom.NamespaceMathML {
			return false
		}
		n++
		if n > maxBorderElems || len(p.bx) >= maxBorderBoxes {
			return false
		}
		cs := r.res.Style(el)
		if cs == nil {
			return true
		}
		if cs.Opacity < 0.05 && !cs.Display.IsContents() {
			return false // invisible with all it contains
		}
		_, bw, _, ok := r.tree.BoxEdges(el)
		if !ok || bw[0]+bw[1]+bw[2]+bw[3] <= 0 {
			return true
		}
		if cs.Visibility != css.VisibilityVisible {
			return true
		}
		if isControl(el) {
			return true // drawn as [ ] (elems.go)
		}
		x := borderBox{sides: [4]borderSide{
			sideOf(bw[0], cs.BorderTopStyle, cs.BorderTopColor),
			sideOf(bw[1], cs.BorderRightStyle, cs.BorderRightColor),
			sideOf(bw[2], cs.BorderBottomStyle, cs.BorderBottomColor),
			sideOf(bw[3], cs.BorderLeftStyle, cs.BorderLeftColor),
		}}
		if !x.sides[0].on && !x.sides[1].on && !x.sides[2].on && !x.sides[3].on {
			return true
		}
		if cs.Display.IsInlineFlow() {
			// fragments: the left border on the first, the right on the last
			rects := r.tree.ClientRects(el)
			if len(rects) == 0 {
				return true
			}
			x.inline = true
			x.first, x.last = g.clip(cellRect(rects[0])), g.clip(cellRect(rects[len(rects)-1]))
			x.px, x.pxLast = rects[0], rects[len(rects)-1]
			p.addBorder(x)
			return true
		}
		bb, ok := r.tree.BorderBox(el)
		if !ok || bb.Empty() {
			return true
		}
		b := cellRect(bb)
		x.px = bb
		if cs.BorderCollapse == css.BorderCollapseCollapse && cs.Display.IsInternal() {
			x.collapsed = true
			// collapsed table borders: the border box edges are the
			// centres of the shared borders; neighbours draw on the
			// same cells and their strokes join
			b = Rect{C0: int(math.Floor(bb.Min.X / CellW)), R0: int(math.Floor(bb.Min.Y / CellH)),
				C1: int(math.Floor(bb.Max.X/CellW)) + 1, R1: int(math.Floor(bb.Max.Y/CellH)) + 1}
		}
		if b.C1-b.C0 > 2*g.Cols+4 || b.R1-b.R0 > MaxRows {
			return true
		}
		if b.C1 <= 0 || b.R1 <= 0 || b.C0 >= g.Cols || b.R0 >= g.Rows {
			return true // entirely off the grid
		}
		x.b = b
		x.round = [4]bool{
			cs.BorderTopLeftRadius.H.Value > 0, cs.BorderTopRightRadius.H.Value > 0,
			cs.BorderBottomRightRadius.H.Value > 0, cs.BorderBottomLeftRadius.H.Value > 0,
		}
		p.addBorder(x)
		return true
	})
}

// Occlusion: borders are drawn in paint order. borders() collects them
// and records, for each cell, the boxes whose border strokes it. A fill
// or stroke of the painter that lies only on such cells and has the
// geometry of a side of one of them paints that box's border (in text
// mode every side is a band of cells): the box is drawn then. An opaque
// fill painted later (a dialog, a cookie banner, an open menu, a sticky
// header) erases the lines under it; its own border, painted after its
// background, is drawn over it.

const (
	ownerCovered   = 1 << 31 // cellPainter.head: an opaque fill covered the cell
	maxBorderWork  = 1 << 26 // cells and links borderEvent visits per render
	maxBorderLinks = 1 << 21 // (cell, box) pairs kept
	maxCellBoxes   = 32      // boxes looked at per cell
)

// borderLink is an entry of the list of the boxes stroking a cell.
type borderLink struct{ box, next uint32 }

// addBorder keeps a border and links the cells it strokes to it.
func (p *cellPainter) addBorder(x borderBox) {
	g := p.g
	if p.head == nil {
		p.head = make([]uint32, len(g.Cells))
		p.links = make([]borderLink, 1, 1024) // 0: end of a list
	}
	p.bx = append(p.bx, x)
	o := uint32(len(p.bx))
	g.strokes(&p.bx[o-1], func(c, r int, _ uint8, _ Color) {
		i := r*g.Cols + c
		if len(p.links) >= maxBorderLinks || p.head[i]&^ownerCovered == uint32(len(p.links)-1) && p.links[len(p.links)-1].box == o {
			return
		}
		p.links = append(p.links, borderLink{box: o, next: p.head[i]})
		p.head[i] = uint32(len(p.links) - 1)
	})
}

// onBorder reports whether cell i is on the border of a box not drawn
// yet, or on a line still shown.
func (p *cellPainter) onBorder(i int) bool {
	l := p.head[i] &^ ownerCovered
	if l == 0 {
		return false
	}
	if p.g.Cells[i].Line != 0 {
		return true
	}
	for n := 0; l != 0 && n < maxCellBoxes; n++ {
		p.bwork++
		if p.bx[p.links[l].box-1].state != boxDrawn {
			return true
		}
		l = p.links[l].next
	}
	return false
}

// borderEvent reports whether the cells of device rectangle d (what a
// fill or stroke of the painter covers) are all on borders not hidden
// yet: the painter is painting a box's border. The box whose side has
// d's geometry is drawn now if visible is set, else (opacity 0, clipped
// out) remembered as hidden. side is d before clips other than the last
// one (the side's).
func (p *cellPainter) borderEvent(d, side geom.Rect, visible bool) bool {
	if p.head == nil || p.bwork > maxBorderWork {
		return false
	}
	g := p.g
	// the cells as borders() rounds a box's edges (not the cells whose
	// centres d holds: a side half a cell off the grid would miss them)
	cr := g.clip(cellRect(d))
	c0, r0, c1, r1 := cr.C0, cr.R0, cr.C1, cr.R1
	if c0 >= c1 || r0 >= r1 {
		return false
	}
	for r := r0; r < r1; r++ {
		for c := c0; c < c1; c++ {
			p.bwork++
			if !p.onBorder(r*g.Cols + c) {
				return false
			}
		}
	}
	mark := func(x *borderBox) {
		if visible {
			g.drawBorder(x, nil)
			x.state = boxDrawn
		} else if x.state == boxPending {
			x.state = boxHidden
		}
	}
	// the boxes painting it stroke its first cell
	found := false
	l := p.head[r0*g.Cols+c0] &^ ownerCovered
	for n := 0; l != 0 && n < maxCellBoxes; n++ {
		x := &p.bx[p.links[l].box-1]
		if x.state != boxDrawn && x.matches(side) {
			mark(x)
			found = true
		}
		l = p.links[l].next
	}
	if !found {
		// collapsed table borders are painted as lines across the
		// table (after the cells' backgrounds): the cells they run on
		for r := r0; r < r1; r++ {
			for c := c0; c < c1; c++ {
				l := p.head[r*g.Cols+c] &^ ownerCovered
				for n := 0; l != 0 && n < maxCellBoxes; n++ {
					p.bwork++
					if x := &p.bx[p.links[l].box-1]; x.collapsed && x.state != boxDrawn {
						mark(x)
					}
					l = p.links[l].next
				}
			}
		}
	}
	return true
}

// matches reports whether device rectangle d (a fill or stroke of the
// painter) is a side of the border: inside its box and as long as the
// side.
func (x *borderBox) matches(d geom.Rect) bool {
	const e = 3 // the painter extends side clips by 2px
	side := func(b geom.Rect) bool {
		if d.Min.X < b.Min.X-e || d.Min.Y < b.Min.Y-e || d.Max.X > b.Max.X+e || d.Max.Y > b.Max.Y+e {
			return false
		}
		return d.W() >= b.W()-2*e || d.H() >= b.H()-2*e
	}
	return side(x.px) || x.inline && side(x.pxLast)
}

// cover erases the border lines in cell i under an opaque fill.
func (p *cellPainter) cover(i int) {
	if p.head == nil || p.bwork > maxBorderWork {
		return
	}
	p.head[i] |= ownerCovered
	cell := &p.g.Cells[i]
	cell.Line = 0
	cell.Attr &^= Border
	cell.LineFG = 0
}

// finishBorders draws the borders the painter never painted (or that
// were not recognised: transformed boxes), except on the cells an
// opaque fill covered.
func (p *cellPainter) finishBorders() {
	g := p.g
	skip := func(i int) bool { return p.head[i]&ownerCovered != 0 }
	if p.bwork > maxBorderWork {
		skip = nil
	}
	for i := range p.bx {
		if x := &p.bx[i]; x.state == boxPending {
			g.drawBorder(x, skip)
			x.state = boxDrawn
		}
	}
}
