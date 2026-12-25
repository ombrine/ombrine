package layout

import (
	"math"
	"sort"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
)

// queryGen returns a fresh generation for spatial matrix caching.
func (t *Tree) queryGen() int {
	return t.nextGen()
}

// paintGenSeq numbers spatial matrix generations across all trees: the
// spatial nodes of carried boxes outlive their tree, so a per-tree count
// could repeat the generation a node cached its matrix for.
var paintGenSeq atomic.Int64

// nextGen returns a fresh generation for spatial matrix caching.
func (t *Tree) nextGen() int {
	t.paintGen = int(paintGenSeq.Add(1))
	return t.paintGen
}

func (t *Tree) docRectOf(b *Box, r geom.Rect, gen int) geom.Rect {
	if t.outer != nil { // foreignObject content (foreignquery.go)
		return t.outer.Mul(b.sp.worldMatrix(gen)).TransformRect(r)
	}
	if b.sp == nil {
		return r
	}
	m := b.sp.worldMatrix(gen)
	if m.A == 1 && m.B == 0 && m.C == 0 && m.D == 1 {
		// a translation (scroll offsets, no transform): the common case
		// of script rect queries
		return r.Translate(m.E, m.F)
	}
	return m.TransformRect(r)
}

// BorderBox returns the border box of n's first box in document coordinates
// (transforms and element scroll offsets applied; bounding box for
// transformed boxes). Inline boxes return the union of their fragments.
func (t *Tree) BorderBox(n *dom.Node) (geom.Rect, bool) {
	if t == nil || n == nil {
		return geom.Rect{}, false
	}
	b := t.boxOf[n]
	if b == nil {
		return t.foreignBorderBox(n)
	}
	gen := t.queryGen()
	if b.kind == kindTable && b.Parent != nil && b.Parent.kind == kindTableWrapper {
		b = b.Parent.tableGridOrSelf()
	}
	if b.kind == kindInline || b.kind == kindText {
		rs := t.ClientRects(n)
		if len(rs) == 0 {
			return geom.Rect{}, false
		}
		u := rs[0]
		for _, r := range rs[1:] {
			u = u.Union(r)
		}
		return u, true
	}
	return t.docRectOf(b, borderRect(b), gen), true
}

func (w *Box) tableGridOrSelf() *Box {
	if g := tableGrid(w); g != nil {
		return g
	}
	return w
}

// ClientRects returns one rect per fragment (getClientRects).
func (t *Tree) ClientRects(n *dom.Node) []geom.Rect {
	if t == nil || n == nil {
		return nil
	}
	b := t.boxOf[n]
	if b == nil {
		return t.foreignClientRects(n)
	}
	gen := t.queryGen()
	if n.Type == dom.TextNode || b.kind == kindText {
		var out []geom.Rect
		root := b.ifcRoot
		if root == nil && b.Parent != nil {
			root = b.Parent.ifcRoot
			if b.Parent.lines != nil {
				root = b.Parent
			}
		}
		if root == nil {
			return nil
		}
		for _, ln := range root.lines {
			for _, fr := range ln.frags {
				if fr.kind == fragText && fr.box == b {
					out = append(out, t.docRectOf(b, geom.RectXYWH(b.ax+fr.x, b.ay+fr.y, fr.w, fr.h), gen))
				}
			}
		}
		return out
	}
	if b.kind == kindInline {
		var out []geom.Rect
		for _, r := range inlineClientRects(b) {
			out = append(out, t.docRectOf(b, r, gen))
		}
		if len(out) == 0 {
			// empty inline on no line: a zero-size rect at its origin
			out = append(out, t.docRectOf(b, geom.RectXYWH(b.ax, b.ay, 0, 0), gen))
		}
		return out
	}
	if b.kind == kindTableWrapper {
		if g := tableGrid(b); g != nil {
			b = g
		}
	}
	return []geom.Rect{t.docRectOf(b, borderRect(b), gen)}
}

// TextClientRects returns the rects of the part [start, end) (DOM
// offsets) of text node n, in document coordinates: one per line fragment
// holding part of it, clipped to the offsets (Range.getClientRects of a
// partially selected text node). A collapsed range gives a zero-width
// rect at its position.
func (t *Tree) TextClientRects(n *dom.Node, start, end int) []geom.Rect {
	if t == nil || n == nil || n.Type != dom.TextNode || end < start {
		return nil
	}
	b := t.boxOf[n]
	if b == nil {
		return t.foreignTextClientRects(n, start, end)
	}
	root := b.ifcRoot
	if root == nil && b.Parent != nil {
		root = b.Parent.ifcRoot
		if b.Parent.lines != nil {
			root = b.Parent
		}
	}
	if root == nil {
		return nil
	}
	gen := t.queryGen()
	var out []geom.Rect
	for _, ln := range root.lines {
		lineStart := len(out)
		for _, fr := range ln.frags {
			if fr.kind != fragText || fr.box != b {
				continue
			}
			x0, x1 := 0.0, fr.w
			if _, da, db, tm := t.fragDOMRange(fr); tm != nil {
				a, c := max(da, start), min(db, end)
				if c < a || (c == a && (start != end || len(out) > 0)) {
					continue
				}
				pa, pc := max(tm.paraOf(a), fr.start), min(tm.paraOf(c), fr.end)
				x0, x1 = fragXAt(fr, pa), fragXAt(fr, max(pa, pc))
				if x1 < x0 {
					x0, x1 = x1, x0
				}
			}
			r := t.docRectOf(b, geom.RectXYWH(b.ax+fr.x+x0, b.ay+fr.y, x1-x0, fr.h), gen)
			if k := len(out) - 1; k >= lineStart && out[k].Min.Y == r.Min.Y && out[k].Max.Y == r.Max.Y &&
				math.Abs(out[k].Max.X-r.Min.X) < 0.01 {
				// adjacent word fragments of one line: one rect, as in Blink
				out[k].Max.X = r.Max.X
				continue
			}
			out = append(out, r)
		}
	}
	return out
}

// inlineClientRects returns the fragments of inline box b for CSSOM View
// queries, in document layout coordinates. When b holds block-level
// boxes (block-in-inline), the anonymous blocks wrapping them are
// fragments of b too, as in Blink: one rect per run of blocks with no line
// content between them, spanning the IFC root's content width and the
// blocks' border boxes. b's empty line fragments around them become
// empty rects at the top of the first and the bottom of the last block.
func inlineClientRects(b *Box) []geom.Rect {
	rs := inlineRects(b)
	root := b.ifcRoot
	if root == nil || root.ifc == nil {
		return rs
	}
	x0, w := root.ax+root.contentX(), root.contentW()
	// tops of the lines with content, to split runs of blocks
	var lineTops []float64
	var blocks []geom.Rect
	for i := range root.ifc.items {
		it := &root.ifc.items[i]
		if it.kind != itBlock || it.box == nil || !inlineAncestor(it.box, b, root) {
			continue
		}
		if lineTops == nil {
			lineTops = make([]float64, 0, len(root.lines))
			for _, ln := range root.lines {
				if ln.hasContent {
					lineTops = append(lineTops, root.ay+ln.y)
				}
			}
		}
		c := it.box
		_, ry := c.rel()
		r := geom.RectXYWH(x0, c.ay-ry, w, c.H)
		if n := len(blocks); n > 0 && !lineBetween(lineTops, blocks[n-1].Max.Y, r.Min.Y) {
			blocks[n-1] = blocks[n-1].Union(r)
			continue
		}
		if len(blocks) >= 1<<16 {
			break
		}
		blocks = append(blocks, r)
	}
	if len(blocks) == 0 {
		return rs
	}
	out := make([]geom.Rect, 0, len(rs)+len(blocks))
	var before, after bool
	for _, r := range rs {
		if r.W() > 0 {
			out = append(out, r)
		}
	}
	for _, ln := range root.lines {
		for _, fr := range ln.frags {
			if fr.kind == fragBox && fr.box == b && fr.w <= 0 {
				before = before || fr.startEdge
				after = after || fr.endEdge && !fr.startEdge
			}
		}
	}
	out = append(out, blocks...)
	if before {
		out = append(out, geom.RectXYWH(x0, blocks[0].Min.Y, 0, 0))
	}
	if after {
		out = append(out, geom.RectXYWH(x0, blocks[len(blocks)-1].Max.Y, 0, 0))
	}
	// document order: by top edge (line fragments and blocks do not
	// overlap; an empty rect sorts before the block starting there)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Min.Y != out[j].Min.Y {
			return out[i].Min.Y < out[j].Min.Y
		}
		return out[i].H() < out[j].H() && out[i].Min.Y < out[j].Max.Y
	})
	return out
}

// lineBetween reports whether a content line starts in [y0, y1).
func lineBetween(tops []float64, y0, y1 float64) bool {
	for _, t := range tops {
		if t >= y0-0.01 && t < y1-0.01 {
			return true
		}
	}
	return false
}

// inlineAncestor reports whether inline box b is an ancestor of block c
// inside IFC root root, with only inline boxes between them.
func inlineAncestor(c, b, root *Box) bool {
	for x, n := c.Parent, 0; x != nil && x != root && n < maxLayoutDepth; x, n = x.Parent, n+1 {
		if x == b {
			return true
		}
		if x.kind != kindInline {
			return false
		}
	}
	return false
}

// Offset implements offsetParent / offsetLeft / offsetTop / offsetWidth /
// offsetHeight (layout positions, ignoring transforms and scrolling).
func (t *Tree) Offset(n *dom.Node) (parent *dom.Node, r geom.Rect) {
	if t == nil || n == nil {
		return nil, geom.Rect{}
	}
	b := t.boxOf[n]
	if b == nil {
		return t.foreignOffset(n)
	}
	var x, y, w, h float64
	if b.kind == kindInline {
		rs := inlineClientRects(b)
		if len(rs) > 0 {
			u := rs[0]
			for _, q := range rs[1:] {
				u = u.Union(q)
			}
			x, y, w, h = rs[0].Min.X, rs[0].Min.Y, u.W(), u.H()
		} else {
			x, y = b.ax, b.ay
		}
	} else {
		bb := b
		if bb.kind == kindTableWrapper {
			bb = bb.tableGridOrSelf()
		}
		x, y, w, h = bb.ax, bb.ay, bb.W, bb.H
	}
	if inVerticalRoot(b) {
		// content of vertical writing-mode roots is laid out unrotated
		r := verticalToPhysical(b, geom.RectXYWH(x, y, w, h))
		x, y, w, h = r.Min.X, r.Min.Y, r.W(), r.H()
	}
	var body *dom.Node
	if t.doc != nil {
		body = t.doc.Body()
	}
	if t.doc != nil && (n == body || n == t.doc.DocumentElement()) || b.fixed {
		return nil, geom.RectXYWH(x, y, w, h)
	}
	var pb *Box
	for p := b.Parent; p != nil; p = p.Parent {
		if p.Node == nil || p.anon || p.pseudo != css.PseudoNone {
			continue
		}
		pn := p.Node
		if p.isPositioned() || hasTransform(p.Style) {
			pb = p
			break
		}
		if b.Style.Position == css.PositionStatic && (pn.IsHTMLElement("td") || pn.IsHTMLElement("th") || pn.IsHTMLElement("table")) {
			pb = p
			break
		}
		if body != nil && pn == body {
			pb = p
			break
		}
	}
	if pb == nil {
		return nil, geom.RectXYWH(x, y, w, h)
	}
	if body != nil && pb.Node == body && !pb.isPositioned() {
		return pb.Node, geom.RectXYWH(x, y, w, h)
	}
	if pb.kind == kindTableWrapper {
		pb = pb.tableGridOrSelf()
	}
	if inVerticalRoot(pb) {
		o := verticalToPhysical(pb, geom.RectXYWH(pb.ax, pb.ay, pb.W, pb.H))
		return pb.Node, geom.RectXYWH(x-o.Min.X-pb.border.Left, y-o.Min.Y-pb.border.Top, w, h)
	}
	return pb.Node, geom.RectXYWH(x-pb.ax-pb.border.Left, y-pb.ay-pb.border.Top, w, h)
}

// spatialParent returns the ancestor whose coordinate space b is placed in:
// for an abspos box this is its containing block (skipping intermediate
// vertical roots it escapes), otherwise its parent box.
func spatialParent(b *Box) *Box {
	if b.abspos {
		return absCB(b)
	}
	return b.Parent
}

// inVerticalRoot reports whether b lies inside the content of a vertical
// writing-mode root (vertical.go).
func inVerticalRoot(b *Box) bool {
	for a, n := spatialParent(b), 0; a != nil && n < 100000; a, n = spatialParent(a), n+1 {
		if a.vert != vertNone {
			return true
		}
	}
	return false
}

// verticalToPhysical maps rect r of box b from the layout coordinates of
// its enclosing vertical roots to physical document coordinates.
func verticalToPhysical(b *Box, r geom.Rect) geom.Rect {
	for a, n := spatialParent(b), 0; a != nil && n < 100000; a, n = spatialParent(a), n+1 {
		if a.vert != vertNone {
			m := geom.Translate(a.ax, a.ay).Mul(a.vmat()).Mul(geom.Translate(-a.ax, -a.ay))
			r = m.TransformRect(r)
		}
	}
	return r
}

// HitTest returns the topmost node at document point (x, y) honoring
// pointer-events and visibility, and the point in the node's border-box
// coordinates.
func (t *Tree) HitTest(x, y float64) (*dom.Node, geom.Point) {
	b, lp, inner := t.hitBox(x, y)
	if inner != nil {
		return inner, lp
	}
	if b == nil {
		return t.missNode(x, y)
	}
	return nodeOf(b), lp
}

// missNode is the node hit where no box is: the topmost modal dialog when
// it is rendered (its ::backdrop covers the viewport, and the rest of the
// document is inert), else the document element.
func (t *Tree) missNode(x, y float64) (*dom.Node, geom.Point) {
	if t == nil || t.doc == nil {
		return nil, geom.Point{}
	}
	if m := t.doc.TopModalDialog(); m != nil {
		if r, ok := t.BorderBox(m); ok {
			return m, geom.Pt(x-r.Min.X, y-r.Min.Y)
		}
	}
	if de := t.doc.DocumentElement(); de != nil {
		return de, geom.Pt(x, y)
	}
	return nil, geom.Point{}
}

// nodeOf returns the DOM element for a box (the parent element for text and
// anonymous boxes, the originating element for pseudo-elements).
func nodeOf(b *Box) *dom.Node {
	for x := b; x != nil; x = x.Parent {
		if x.Node != nil && !x.anon {
			n := x.Node
			if n.Type == dom.TextNode {
				if p := n.ParentElement(); p != nil {
					return p
				}
				continue
			}
			return n
		}
	}
	return nil
}

func (t *Tree) hitBox(x, y float64) (*Box, geom.Point, *dom.Node) {
	if t == nil || t.displayList() == nil || !finite(x) || !finite(y) {
		return nil, geom.Point{}, nil
	}
	return t.hitBoxIndexed(x, y) // hitindex.go
}

// blockInInlineAt returns the inline box whose block-in-inline row (the
// full content width of IFC root b beside a block-level child of the
// inline, margins included) contains point p (b's border-box
// coordinates). Browsers hit the inline (its anonymous continuation) there.
func blockInInlineAt(b *Box, p geom.Point) *Box {
	if b.ifc == nil || len(b.lines) == 0 && len(b.ifc.items) == 0 {
		return nil
	}
	x0 := b.contentX()
	if p.X < x0 || p.X >= x0+b.contentW() {
		return nil
	}
	for i := range b.ifc.items {
		it := &b.ifc.items[i]
		if it.kind != itBlock || it.box == nil {
			continue
		}
		c := it.box
		if c.Parent == nil || c.Parent.kind != kindInline {
			continue
		}
		_, oy := inlineOrigin(c, b)
		_, ry := c.rel()
		oy -= ry
		if p.Y < oy-c.margin.Top || p.Y >= oy+c.H+c.margin.Bottom {
			continue
		}
		for x := c.Parent; x != nil && x != b && x.kind == kindInline; x = x.Parent {
			if hittable(x) {
				return x
			}
		}
		return nil
	}
	return nil
}

func rectContains(r geom.Rect, p geom.Point) bool {
	return p.X >= r.Min.X && p.X < r.Max.X && p.Y >= r.Min.Y && p.Y < r.Max.Y
}

// inRoundRect tests p against a rounded rectangle.
func inRoundRect(r geom.Rect, radii gfx.CornerRadii, p geom.Point) bool {
	corners := [4]struct{ cx, cy, sx, sy float64 }{
		{r.Min.X + radii[0].X, r.Min.Y + radii[0].Y, -1, -1},
		{r.Max.X - radii[1].X, r.Min.Y + radii[1].Y, 1, -1},
		{r.Max.X - radii[2].X, r.Max.Y - radii[2].Y, 1, 1},
		{r.Min.X + radii[3].X, r.Max.Y - radii[3].Y, -1, 1},
	}
	for i, c := range corners {
		rx, ry := radii[i].X, radii[i].Y
		if rx <= 0 || ry <= 0 {
			continue
		}
		dx, dy := (p.X-c.cx)*c.sx, (p.Y-c.cy)*c.sy
		if dx > 0 && dy > 0 {
			if (dx*dx)/(rx*rx)+(dy*dy)/(ry*ry) > 1 {
				return false
			}
		}
	}
	return true
}

func (t *Tree) inClipChain(c *clipNode, pt geom.Point, gen int) bool {
	for n := 0; c != nil && n < 1024; c, n = c.parent, n+1 {
		inv, ok := invertFast(c.sp.worldMatrix(gen))
		if !ok {
			return false
		}
		lp := applyInv(inv, pt)
		if !rectContains(c.rect, lp) {
			return false
		}
		if !c.radii.IsZero() && !inRoundRect(c.rect, c.radii, lp) {
			return false
		}
		if c.path != nil && !c.path.Contains(lp, c.rule) {
			return false
		}
	}
	return true
}

// CursorAt returns the CSS cursor keyword for the point (document coords).
func (t *Tree) CursorAt(x, y float64) string {
	b, _, inner := t.hitBox(x, y)
	return t.cursorOf(b, inner)
}

func (t *Tree) cursorOf(b *Box, inner *dom.Node) string {
	if b == nil {
		return "default"
	}
	var cs *css.ComputedStyle
	if inner != nil && t.r != nil {
		cs = t.r.Style(inner)
	}
	if cs == nil {
		cs = b.Style
	}
	k := cs.Cursor.Kind
	if k != css.CursorKindAuto {
		return k.String()
	}
	for n := nodeOf(b); n != nil; n = n.StyleParent() { // flat tree (links around slots)
		if n.IsLink() {
			return "pointer"
		}
	}
	if b.kind == kindText {
		return "text"
	}
	if b.repl != nil && (b.repl.kind == replTextInput || b.repl.kind == replTextarea) {
		return "text"
	}
	return "default"
}

// LinkAt returns the link element (a/area with href) at the point.
func (t *Tree) LinkAt(x, y float64) *dom.Node {
	b, _, inner := t.hitBox(x, y)
	return linkOf(b, inner)
}

func linkOf(b *Box, inner *dom.Node) *dom.Node {
	var n *dom.Node
	if inner != nil {
		n = inner
	} else if b != nil {
		n = nodeOf(b)
	}
	for i := 0; n != nil && i < 1<<20; i++ {
		if n.Type == dom.ElementNode && n.IsLink() {
			return n
		}
		if p := n.StyleParent(); p != nil { // flat tree: crosses slots and shadow roots
			n = p
		} else {
			n = n.Parent
		}
	}
	return nil
}

// HitInfo is what HitTest, CursorAt and LinkAt return for one point.
type HitInfo struct {
	Node   *dom.Node  // HitTest
	Local  geom.Point // HitTest's point in the node's border-box coordinates
	Cursor string     // CursorAt
	Link   *dom.Node  // LinkAt
	// FrameAt
	Frame   *dom.Node
	FX, FY  float64
	FrameOK bool
}

// HitInfo hit-tests document point (x, y) once and returns the results of
// HitTest, CursorAt, LinkAt and FrameAt there (the engine needs them all
// for every pointer move).
func (t *Tree) HitInfo(x, y float64) HitInfo {
	b, lp, inner := t.hitBox(x, y)
	h := HitInfo{Cursor: t.cursorOf(b, inner), Link: linkOf(b, inner)}
	h.Frame, h.FX, h.FY, h.FrameOK = frameOf(b, lp, inner)
	switch {
	case inner != nil:
		h.Node, h.Local = inner, lp
	case b != nil:
		h.Node, h.Local = nodeOf(b), lp
	default:
		h.Node, h.Local = t.missNode(x, y)
	}
	return h
}

// HitState identifies the layout state hit results depend on besides the
// DOM (dom.Document.Version) and the point: the display list generation
// and the scroll offsets set through SetScroll. Two queries of the same
// tree at the same point with equal HitStates (and an unchanged DOM)
// return the same results. ok is false when the display list is still to
// be built (nothing can be concluded).
func (t *Tree) HitState() (st [2]uint64, ok bool) {
	if t == nil || t.dlLazy || t.dl == nil {
		return st, false
	}
	return [2]uint64{uint64(t.dl.gen), t.scrollGen}, true
}

// GridTracks returns the used sizes (px, in track order, implicit and
// collapsed tracks included) of the columns and rows of grid container n.
// ok is false when n is not a laid-out grid container.
func (t *Tree) GridTracks(n *dom.Node) (cols, rows []float64, ok bool) {
	if t == nil || n == nil {
		return nil, nil, false
	}
	b := t.boxOf[n]
	if b == nil || b.kind != kindGrid || b.grid() == nil || b.grid().cols == nil && b.grid().rows == nil {
		return nil, nil, false
	}
	return append([]float64(nil), b.grid().cols...), append([]float64(nil), b.grid().rows...), true
}

// GridLineNames returns the names the track lists give to each line of
// GridTracks' columns and rows (len(tracks)+1 entries each, nil when no
// line has a name). ok is false when n is not a laid-out grid container.
func (t *Tree) GridLineNames(n *dom.Node) (cols, rows [][]string, ok bool) {
	if t == nil || n == nil {
		return nil, nil, false
	}
	b := t.boxOf[n]
	if b == nil || b.kind != kindGrid || b.grid() == nil || b.grid().cols == nil && b.grid().rows == nil {
		return nil, nil, false
	}
	return b.grid().colNames, b.grid().rowNames, true
}

// GridSubgridAxes reports whether grid container n is laid out as a
// subgrid (CSS Grid 2 §9) in its column and row axes; its GridTracks are
// then the adopted parent tracks and GridLineNames its own
// <line-name-list> names.
func (t *Tree) GridSubgridAxes(n *dom.Node) (cols, rows bool) {
	if t == nil || n == nil {
		return false, false
	}
	b := t.boxOf[n]
	if b == nil || b.kind != kindGrid || b.subgridOf() == nil || b.abspos || b.Parent == nil || b.Parent.kind != kindGrid {
		return false, false
	}
	sg, cs := b.subgridOf(), b.Style
	cols = sg.Cols != nil && len(sg.Cols.Names) >= 2 && cs.GridTemplateColumns.Subgrid
	rows = sg.Rows != nil && len(sg.Rows.Names) >= 2 && cs.GridTemplateRows.Subgrid
	return cols, rows
}

// BoxEdges returns the used margins, borders and paddings of n's principal
// box (top, right, bottom, left, px). Scrollbar gutters are not included
// in the padding. For tables, margins are the table wrapper's and borders /
// paddings the table grid box's. ok is false when n has no box.
func (t *Tree) BoxEdges(n *dom.Node) (margin, border, padding [4]float64, ok bool) {
	if t == nil || n == nil {
		return
	}
	b := t.boxOf[n]
	if b == nil || b.kind == kindText {
		return
	}
	arr := func(e fc.Edges) [4]float64 { return [4]float64{e.Top, e.Right, e.Bottom, e.Left} }
	m, bo, p := b.margin, b.border, b.padding
	switch b.kind {
	case kindInline:
		cbW := 0.0
		if b.ifcRoot != nil {
			cbW = b.ifcRoot.contentW()
		}
		m, _ = fc.Margins(b.Style, cbW)
		bo, p = fc.Border(b.Style), fc.Padding(b.Style, cbW)
	case kindTableWrapper:
		if g := tableGrid(b); g != nil {
			bo, p = g.border, g.padding
		}
	default:
		p.Right = math.Max(0, p.Right-b.sbW())
		p.Bottom = math.Max(0, p.Bottom-b.sbH())
	}
	// Boxes logicalized inside a vertical writing-mode root store their
	// margins, borders and paddings in logical coordinates; rotate them
	// back to physical sides (inverse of logicalStyle in vertical.go).
	if b.vert == vertNone && b.Style != nil && b.Style.WritingMode == css.WritingModeHorizontalTb && t.r != nil {
		if orig := t.r.Style(n); orig != nil {
			if vk := vertKind(orig.WritingMode); vk != vertNone {
				for anc, steps := b.Parent, 0; anc != nil && steps < 100000; anc, steps = anc.Parent, steps+1 {
					if anc.vert == vertNone {
						continue
					}
					if anc.vert == vk || (anc.vert == vertRL && vk == vertLR) || (anc.vert == vertLR && vk == vertRL) {
						ak := anc.vert
						unrot := func(e fc.Edges) fc.Edges {
							switch ak {
							case vertRL:
								return fc.Edges{Top: e.Left, Right: e.Top, Bottom: e.Right, Left: e.Bottom}
							case vertLR:
								return fc.Edges{Top: e.Left, Right: e.Bottom, Bottom: e.Right, Left: e.Top}
							case vertSLR:
								return fc.Edges{Top: e.Right, Right: e.Bottom, Bottom: e.Left, Left: e.Top}
							}
							return e
						}
						m, bo, p = unrot(m), unrot(bo), unrot(p)
					}
					break
				}
			}
		}
	}
	return arr(m), arr(bo), arr(p), true
}

// ensure math is used
var _ = math.Abs

// FrameAt hit-tests document point (x, y) and, when the topmost box there
// is a frame element (<iframe>/<frame>), returns it with the point in the
// coordinates of its content box (the child document's viewport, before
// the child's scroll offset). Transforms, clips, pointer-events and
// occluding content are honored as for HitTest. ok is false when the
// point is not inside a frame's content box.
func (t *Tree) FrameAt(x, y float64) (frame *dom.Node, fx, fy float64, ok bool) {
	if t == nil {
		return nil, 0, 0, false
	}
	b, lp, inner := t.hitBox(x, y)
	return frameOf(b, lp, inner)
}

func frameOf(b *Box, lp geom.Point, inner *dom.Node) (frame *dom.Node, fx, fy float64, ok bool) {
	if b == nil || inner != nil || b.repl == nil || b.repl.kind != replIframe || b.Node == nil {
		return nil, 0, 0, false
	}
	fx = lp.X - b.border.Left - b.padding.Left
	fy = lp.Y - b.border.Top - b.padding.Top
	cw := b.W - b.border.H() - b.padding.H()
	ch := b.H - b.border.V() - b.padding.V()
	if fx < 0 || fy < 0 || fx >= cw || fy >= ch {
		return nil, 0, 0, false
	}
	return b.Node, fx, fy, true
}

// ContentBox returns the content box of n's first box in document
// coordinates (its bounding box when transformed).
func (t *Tree) ContentBox(n *dom.Node) (geom.Rect, bool) {
	if t == nil || n == nil {
		return geom.Rect{}, false
	}
	b := t.boxOf[n]
	if b == nil {
		return geom.Rect{}, false
	}
	br := borderRect(b)
	r := geom.RectXYWH(br.Min.X+b.border.Left+b.padding.Left, br.Min.Y+b.border.Top+b.padding.Top,
		math.Max(0, b.W-b.border.H()-b.padding.H()), math.Max(0, b.H-b.border.V()-b.padding.V()))
	return t.docRectOf(b, r, t.queryGen()), true
}
