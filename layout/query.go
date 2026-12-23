package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
)

// queryGen returns a fresh generation for spatial matrix caching.
func (t *Tree) queryGen() int {
	t.paintGen++
	return t.paintGen
}

func (t *Tree) docRectOf(b *Box, r geom.Rect, gen int) geom.Rect {
	if b.sp == nil {
		return r
	}
	return b.sp.worldMatrix(gen).TransformRect(r)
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
		return geom.Rect{}, false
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
		return nil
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
		for _, r := range inlineRects(b) {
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

// Offset implements offsetParent / offsetLeft / offsetTop / offsetWidth /
// offsetHeight (layout positions, ignoring transforms and scrolling).
func (t *Tree) Offset(n *dom.Node) (parent *dom.Node, r geom.Rect) {
	if t == nil || n == nil {
		return nil, geom.Rect{}
	}
	b := t.boxOf[n]
	if b == nil {
		return nil, geom.Rect{}
	}
	var x, y, w, h float64
	if b.kind == kindInline {
		rs := inlineRects(b)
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
	if t.doc != nil && (n == t.doc.Body() || n == t.doc.DocumentElement()) || b.fixed {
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
		if t.doc != nil && pn == t.doc.Body() {
			pb = p
			break
		}
	}
	if pb == nil {
		return nil, geom.RectXYWH(x, y, w, h)
	}
	if t.doc != nil && pb.Node == t.doc.Body() && !pb.isPositioned() {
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

// inVerticalRoot reports whether b lies inside the content of a vertical
// writing-mode root (vertical.go).
func inVerticalRoot(b *Box) bool {
	for a, n := b.Parent, 0; a != nil && n < 100000; a, n = a.Parent, n+1 {
		if a.vert != vertNone {
			return true
		}
	}
	return false
}

// verticalToPhysical maps rect r of box b from the layout coordinates of
// its enclosing vertical roots to physical document coordinates.
func verticalToPhysical(b *Box, r geom.Rect) geom.Rect {
	for a, n := b.Parent, 0; a != nil && n < 100000; a, n = a.Parent, n+1 {
		if a.vert != vertNone {
			m := geom.Translate(a.ax, a.ay).Mul(a.vmat).Mul(geom.Translate(-a.ax, -a.ay))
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
		if t != nil && t.doc != nil {
			if de := t.doc.DocumentElement(); de != nil {
				return de, geom.Pt(x, y)
			}
		}
		return nil, geom.Point{}
	}
	return nodeOf(b), lp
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
	gen := t.queryGen()
	pt := geom.Pt(x, y)
	items := t.dl.items
	for i := len(items) - 1; i >= 0; i-- {
		it := &items[i]
		if !it.hit || it.box == nil {
			continue
		}
		b := it.box
		if it.kind == dText {
			cs := it.fr.style
			if cs == nil || cs.Visibility != css.VisibilityVisible || cs.PointerEvents == css.PointerEventsNone {
				continue
			}
		} else if !hittable(b) {
			continue
		}
		inv, ok := it.sp.worldMatrix(gen).Invert()
		if !ok {
			continue
		}
		lp := inv.Apply(pt)
		if !rectContains(it.rect, lp) {
			continue
		}
		if it.kind == dBox || it.kind == dReplaced {
			radii := borderRadii(b.Style, b.W, b.H)
			if !radii.IsZero() && !inRoundRect(it.rect, radii, lp) {
				continue
			}
		}
		if !t.inClipChain(it.clip, pt, gen) {
			continue
		}
		local := geom.Pt(lp.X-b.ax, lp.Y-b.ay)
		if it.kind == dReplaced && b.repl != nil && b.repl.kind == replSVG && SVGHitTest != nil && b.Node != nil {
			g := makeGeom(b.Style, borderRect(b), b.border, b.padding)
			if n := SVGHitTest(b.Node, t.r, g.content, lp); n != nil {
				return b, local, n
			}
		}
		if ib := blockInInlineAt(b, local); ib != nil {
			return ib, geom.Pt(lp.X-ib.ax, lp.Y-ib.ay), nil
		}
		return b, local, nil
	}
	return nil, geom.Point{}, nil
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
		oy -= c.relY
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
		inv, ok := c.sp.worldMatrix(gen).Invert()
		if !ok {
			return false
		}
		lp := inv.Apply(pt)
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
	if b == nil {
		return "default"
	}
	var cs *css.ComputedStyle
	if inner != nil && t.r != nil {
		cs = t.r.Style(inner)
	}
	if cs == nil {
		cs = b.Style
		if b.kind == kindText && b.Parent != nil {
			cs = b.Style
		}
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

// GridTracks returns the used sizes (px, in track order, implicit and
// collapsed tracks included) of the columns and rows of grid container n.
// ok is false when n is not a laid-out grid container.
func (t *Tree) GridTracks(n *dom.Node) (cols, rows []float64, ok bool) {
	if t == nil || n == nil {
		return nil, nil, false
	}
	b := t.boxOf[n]
	if b == nil || b.kind != kindGrid || b.gridCols == nil && b.gridRows == nil {
		return nil, nil, false
	}
	return append([]float64(nil), b.gridCols...), append([]float64(nil), b.gridRows...), true
}

// GridLineNames returns the names the track lists give to each line of
// GridTracks' columns and rows (len(tracks)+1 entries each, nil when no
// line has a name). ok is false when n is not a laid-out grid container.
func (t *Tree) GridLineNames(n *dom.Node) (cols, rows [][]string, ok bool) {
	if t == nil || n == nil {
		return nil, nil, false
	}
	b := t.boxOf[n]
	if b == nil || b.kind != kindGrid || b.gridCols == nil && b.gridRows == nil {
		return nil, nil, false
	}
	return b.gridColNames, b.gridRowNames, true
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
		p.Right = math.Max(0, p.Right-b.sbW)
		p.Bottom = math.Max(0, p.Bottom-b.sbH)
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
