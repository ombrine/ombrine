package layout

import (
	"browser/dom"
	"browser/internal/geom"
	"browser/svg"
)

// Geometry queries (getBoundingClientRect, getClientRects, offset*,
// client*/scroll* sizes) for the HTML content of SVG <foreignObject>
// elements. That content is laid out in a Tree of its own (foreign.go),
// never in the document's box tree, so a node without a box is looked up
// in the foreignObject tree of its nearest foreignObject ancestor, and
// its rects are mapped into document coordinates through the whole chain,
// as in Chromium: the <svg> box's transforms and scroll offsets, its
// content box, viewBox and preserveAspectRatio, the SVG transforms down
// to the foreignObject and its x/y. Nested foreignObjects (an inline
// <svg> inside foreignObject content) chain the same way.

// foreignOuter is Tree.outer: while a foreignObject tree answers a query,
// the matrix from its document coordinates to the host document's.
type foreignOuter = *geom.Matrix

// foreignObjectOf returns the nearest <foreignObject> ancestor of n, n
// having no box in t, or nil when n is not foreignObject content (an
// ancestor below any foreignObject has a box in t: n is simply not
// rendered).
func (t *Tree) foreignObjectOf(n *dom.Node) *dom.Node {
	for p, i := n.StyleParent(), 0; p != nil && i < maxLayoutDepth; p, i = p.StyleParent(), i+1 {
		if p.Type == dom.ElementNode && p.Namespace == dom.NamespaceSVG && p.LocalName == "foreignObject" {
			return p
		}
		if t.boxOf[p] != nil {
			return nil
		}
	}
	return nil
}

// outermostSVG returns the outermost <svg> of fo's SVG fragment (the
// replaced element laid out by the enclosing tree), or nil.
func outermostSVG(fo *dom.Node) *dom.Node {
	var root *dom.Node
	for p, i := fo.ParentElement(), 0; p != nil && p.Namespace == dom.NamespaceSVG && p.LocalName != "foreignObject" && i < maxLayoutDepth; p, i = p.ParentElement(), i+1 {
		if p.LocalName == "svg" {
			root = p
		}
	}
	return root
}

// locateBox finds the box of n in t or in the foreignObject tree laying
// it out and calls fn with that tree, the box, the matrix from the tree's
// document coordinates to t's and the foreignObject (nil for t itself).
// A foreignObject tree is locked during fn. It reports whether n was
// found.
func (t *Tree) locateBox(n *dom.Node, depth int, fn func(tr *Tree, b *Box, m geom.Matrix, fo *dom.Node)) bool {
	if b := t.boxOf[n]; b != nil {
		fn(t, b, geom.Identity, nil)
		return true
	}
	if depth >= maxForeignDepth || n.Type == dom.DocumentNode {
		return false
	}
	fo := t.foreignObjectOf(n)
	if fo == nil || fo.OwnerDocument == nil {
		return false
	}
	root := outermostSVG(fo)
	if root == nil {
		return false
	}
	found := false
	t.locateBox(root, depth+1, func(tr *Tree, rb *Box, m0 geom.Matrix, _ *dom.Node) {
		if rb.repl == nil || rb.repl.kind != replSVG || tr.r == nil {
			return
		}
		g := makeGeom(rb.Style, borderRect(rb), rb.border, rb.padding)
		sm, box, ok := svg.ForeignObjectPlacement(fo, tr.r, tr.res, g.content)
		if !ok || !foreignArgsOK(fo, tr.r, box) {
			return
		}
		e := acquireForeign(fo, tr.r, tr.res, box)
		if e == nil {
			return
		}
		defer e.mu.Unlock()
		sub := e.tree
		if sub == nil {
			return
		}
		b := sub.boxOf[n]
		if b == nil {
			return
		}
		m := m0.Mul(rb.sp.worldMatrix(tr.queryGen())).Mul(sm).Mul(geom.Translate(box.Min.X, box.Min.Y))
		found = true
		fn(sub, b, m, fo)
	})
	return found
}

// inForeign runs query on the foreignObject tree laying out n (which has
// no box in t), with that tree's rect queries mapped into t's document
// coordinates. It reports whether n was found; a panic in a query is
// contained.
func (t *Tree) inForeign(n *dom.Node, query func(sub *Tree, b *Box, fo *dom.Node)) (found bool) {
	if t == nil || n == nil || t.boxOf[n] != nil {
		return false
	}
	defer func() {
		if recover() != nil {
			found = false
		}
	}()
	return t.locateBox(n, 0, func(sub *Tree, b *Box, m geom.Matrix, fo *dom.Node) {
		if fo == nil {
			return
		}
		sub.outer = &m
		defer func() { sub.outer = nil }()
		query(sub, b, fo)
	})
}

func (t *Tree) foreignBorderBox(n *dom.Node) (r geom.Rect, ok bool) {
	if !t.inForeign(n, func(sub *Tree, _ *Box, _ *dom.Node) { r, ok = sub.BorderBox(n) }) {
		return geom.Rect{}, false
	}
	return r, ok
}

func (t *Tree) foreignClientRects(n *dom.Node) (rs []geom.Rect) {
	t.inForeign(n, func(sub *Tree, _ *Box, _ *dom.Node) { rs = sub.ClientRects(n) })
	return rs
}

func (t *Tree) foreignTextClientRects(n *dom.Node, start, end int) (rs []geom.Rect) {
	t.inForeign(n, func(sub *Tree, _ *Box, _ *dom.Node) { rs = sub.TextClientRects(n, start, end) })
	return rs
}

// foreignOffset is Offset for foreignObject content: offsets are layout
// positions in the foreignObject tree (no transforms), and the
// foreignObject is the offsetParent of content with no positioned
// ancestor below it, as in Chromium.
func (t *Tree) foreignOffset(n *dom.Node) (parent *dom.Node, r geom.Rect) {
	t.inForeign(n, func(sub *Tree, b *Box, fo *dom.Node) {
		parent, r = sub.Offset(n)
		if parent == nil && !b.fixed {
			parent = fo
		}
	})
	return parent, r
}

func (t *Tree) foreignScrollInfo(n *dom.Node) (sw, sh, cw, ch float64) {
	t.inForeign(n, func(sub *Tree, _ *Box, _ *dom.Node) { sw, sh, cw, ch = sub.ScrollInfo(n) })
	return
}

func (t *Tree) foreignOwnClip(n *dom.Node) (ca ClipAncestor, ok bool) {
	t.inForeign(n, func(sub *Tree, _ *Box, _ *dom.Node) { ca, ok = sub.OwnClip(n) })
	return ca, ok
}

func (t *Tree) foreignClipChain(n, stop *dom.Node) (clips []ClipAncestor, ok bool) {
	var rootSVG *dom.Node
	var stoppedInFO bool
	found := t.inForeign(n, func(sub *Tree, _ *Box, fo *dom.Node) {
		clips, ok = sub.ClipChain(n, stop)
		if stop != nil {
			for p, i := n.StyleParent(), 0; p != nil && i < maxClipChain; p, i = p.StyleParent(), i+1 {
				if p == stop {
					stoppedInFO = true
					break
				}
				if p == fo {
					break
				}
			}
		}
		if !stoppedInFO {
			rootSVG = outermostSVG(fo)
		}
	})
	if !found || !ok {
		return nil, false
	}
	if !stoppedInFO && rootSVG != nil && rootSVG != stop {
		if oc, has := t.OwnClip(rootSVG); has {
			clips = append(clips, oc)
		}
		if outer, has := t.ClipChain(rootSVG, stop); has {
			clips = append(clips, outer...)
		}
	}
	return clips, true
}

func (t *Tree) foreignCaretRect(node *dom.Node, offset int) (r geom.Rect, ok bool) {
	found := t.inForeign(node, func(sub *Tree, _ *Box, _ *dom.Node) {
		r = sub.CaretRect(node, offset)
		ok = !r.Empty()
	})
	return r, found && ok
}

func (t *Tree) foreignRangeRects(startNode *dom.Node, startOff int, endNode *dom.Node, endOff int) (rs []geom.Rect, ok bool) {
	found := t.inForeign(startNode, func(sub *Tree, _ *Box, fo *dom.Node) {
		if endNode == nil || !fo.IsShadowIncludingInclusiveAncestorOf(endNode) {
			return
		}
		rs = sub.RangeRects(startNode, startOff, endNode, endOff)
		ok = true
	})
	return rs, found && ok
}

func (t *Tree) foreignTextPositionAt(inner *dom.Node, x, y float64) (node *dom.Node, offset int, ok bool) {
	if t == nil || inner == nil {
		return nil, 0, false
	}
	defer func() {
		if recover() != nil {
			node, offset, ok = nil, 0, false
		}
	}()
	t.locateBox(inner, 0, func(sub *Tree, _ *Box, m geom.Matrix, fo *dom.Node) {
		if fo == nil {
			return
		}
		inv, invOK := m.Invert()
		if !invOK {
			return
		}
		lp := inv.Apply(geom.Pt(x, y))
		node, offset, ok = sub.TextPositionAt(lp.X, lp.Y)
	})
	return node, offset, ok
}

// SVGViewport returns, for an inline <svg> root laid out as replaced
// content (in this tree or in foreignObject content), its content box in
// layout coordinates (the viewport svg.Render and svg.ScreenCTM take)
// and the matrix from those coordinates to document coordinates: the
// box's transforms, scroll offsets and enclosing foreignObjects applied.
func (t *Tree) SVGViewport(root *dom.Node) (viewport geom.Rect, m geom.Matrix, ok bool) {
	if t == nil || root == nil {
		return geom.Rect{}, geom.Identity, false
	}
	defer func() {
		if recover() != nil {
			viewport, m, ok = geom.Rect{}, geom.Identity, false
		}
	}()
	t.locateBox(root, 0, func(tr *Tree, b *Box, m0 geom.Matrix, _ *dom.Node) {
		if b.repl == nil || b.repl.kind != replSVG {
			return
		}
		viewport = makeGeom(b.Style, borderRect(b), b.border, b.padding).content
		m = m0.Mul(b.sp.worldMatrix(tr.queryGen()))
		ok = true
	})
	if !ok {
		return geom.Rect{}, geom.Identity, false
	}
	return viewport, m, true
}
