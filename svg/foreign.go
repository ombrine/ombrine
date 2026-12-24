package svg

import (
	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// <foreignObject> (SVG 2 §15.2): its children are HTML laid out by package
// layout, which imports svg; the engine therefore wires these hooks to
// layout functions.

// RenderForeignObject, if set, lays out the children of fo as a block
// formatting context of size box.W()×box.H() and paints them with their
// top-left corner at box.Min. The canvas transform is the foreignObject's
// user space (its transform and ancestors' already applied) and the clip
// for overflow is already set. r is the document's resolver (HTML children
// get their styles from it), res the document's resources.
var RenderForeignObject func(c *gfx.Canvas, fo *dom.Node, r *style.Resolver, res resource.Provider, box geom.Rect)

// HitTestForeignObject, if set, returns the deepest HTML node under p
// (in the foreignObject's user space, same space as box), or nil. When it
// is unset or returns nil, hits inside box return the foreignObject
// itself, as in Chromium.
var HitTestForeignObject func(fo *dom.Node, r *style.Resolver, res resource.Provider, box geom.Rect, p geom.Point) *dom.Node

// foreignBox returns the foreignObject rectangle in its user space.
func (r *renderer) foreignBox(cx *ctx, cs *css.ComputedStyle) (geom.Rect, bool) {
	lc := r.lenCtx(cx, cs)
	if cs.Width.IsAuto() || cs.Height.IsAuto() {
		return geom.Rect{}, false
	}
	x := resolveCSS(cs.X, lc, axisX)
	y := resolveCSS(cs.Y, lc, axisY)
	w := resolveCSS(cs.Width, lc, axisX)
	h := resolveCSS(cs.Height, lc, axisY)
	if !(w > 0 && h > 0) || !finite(w+h+x+y) {
		return geom.Rect{}, false
	}
	return geom.RectXYWH(x, y, w, h), true
}

func clipsOverflow(cs *css.ComputedStyle) bool {
	return cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowAuto
}

// renderForeignObject renders a <foreignObject> through the layout hook.
func (r *renderer) renderForeignObject(cx *ctx, n *dom.Node, cs *css.ComputedStyle) {
	if r.ext != nil {
		return // external resource documents load nothing (svg/external.go)
	}
	box, ok := r.foreignBox(cx, cs)
	if !ok {
		return
	}
	lc := r.lenCtx(cx, cs)
	bb := func() geom.Rect { return box }
	local := r.localTransform(n, cs, lc, bb)
	hook := RenderForeignObject
	r.paintElement(cx, n, cs, local, bb, func(cc *ctx) {
		if hook == nil || cs.Visibility == css.VisibilityCollapse {
			return
		}
		c := cc.c
		c.Save()
		defer c.Restore()
		c.SetTransform(cc.ctm)
		if clipsOverflow(cs) {
			c.ClipRect(box)
		}
		if !r.charge(100) {
			return
		}
		func() {
			defer func() {
				// A failure inside layout must not take the SVG down.
				_ = recover()
			}()
			hook(c, n, r.rs, r.res, box)
		}()
		c.SetTransform(cc.ctm)
	})
}

// hitForeignObject hit-tests a <foreignObject> (m: user space → device).
func (r *renderer) hitForeignObject(cx *ctx, n *dom.Node, cs *css.ComputedStyle, p geom.Point) *dom.Node {
	if r.ext != nil {
		return nil // not rendered in external resource documents
	}
	box, ok := r.foreignBox(cx, cs)
	if !ok {
		return nil
	}
	lc := r.lenCtx(cx, cs)
	bb := func() geom.Rect { return box }
	m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb))
	inv, ok := m.Invert()
	if !ok || !r.hitClip(cx, n, cs, m, bb, p) {
		return nil
	}
	if cs.PointerEvents == css.PointerEventsNone {
		return nil
	}
	up := inv.Apply(p)
	if clipsOverflow(cs) && !box.Contains(up) {
		return nil
	}
	if HitTestForeignObject != nil {
		var h *dom.Node
		func() {
			defer func() { _ = recover() }()
			h = HitTestForeignObject(n, r.rs, r.res, box, up)
		}()
		if h != nil {
			if cx.useHost != nil {
				return cx.useHost
			}
			return h
		}
	}
	// the foreignObject's own area hits it (Chromium: its block box)
	if box.Contains(up) && cs.Visibility == css.VisibilityVisible {
		if cx.useHost != nil {
			return cx.useHost
		}
		return n
	}
	return nil
}

// ForeignObjectPlacement returns the rectangle of the <foreignObject> fo
// in its user space (box, the space RenderForeignObject paints in) and the
// matrix from that space to the canvas space in which fo's outermost
// <svg> occupies viewport (layout passes the <svg> content box), as
// getScreenCTM computes it: fo's transform and every ancestor's
// transform and viewBox are applied. ok is false when fo is not rendered:
// its width or height is auto or not positive, or fo or an ancestor is
// display: none, fails its conditional processing attributes, is not
// the chosen child of a <switch> or is not a rendered container (inside
// <defs>, <mask>, <clipPath>, <pattern>, <marker>, <symbol>, ...).
func ForeignObjectPlacement(fo *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect) (m geom.Matrix, box geom.Rect, ok bool) {
	if !isSVG(fo, "foreignObject") || !finite(viewport.Min.X+viewport.Min.Y+viewport.W()+viewport.H()) {
		return geom.Identity, geom.Rect{}, false
	}
	rd := newRenderer(fo, r, res)
	if r != nil {
		rd.st.share() // the caller's resolver (stylecache.go)
	}
	ch := svgChain(fo)
	if len(ch) == 0 || !isSVG(ch[0], "svg") || ch[len(ch)-1] != fo {
		return geom.Identity, geom.Rect{}, false
	}
	if p := ch[0].ParentElement(); p != nil && p.Namespace == dom.NamespaceSVG && p.LocalName != "foreignObject" {
		return geom.Identity, geom.Rect{}, false // under a non-svg SVG element
	}
	for i, x := range ch {
		if i < len(ch)-1 { // the containers between the root and fo
			switch x.LocalName {
			case "g", "a", "svg", "switch":
			default:
				return geom.Identity, geom.Rect{}, false
			}
		}
		if i > 0 && isSVG(ch[i-1], "switch") && switchChild(ch[i-1]) != x {
			return geom.Identity, geom.Rect{}, false
		}
		if displayNone(rd.st.styleOf(x)) || !conditionsOK(x) {
			return geom.Identity, geom.Rect{}, false
		}
	}
	cx, _, screen := rd.walkCTM(fo, viewport)
	box, ok = rd.foreignBox(cx, rd.st.styleOf(fo))
	if !ok || !finiteMatrix(screen) {
		return geom.Identity, geom.Rect{}, false
	}
	return screen, box, true
}

func finiteMatrix(m geom.Matrix) bool {
	return finite(m.A) && finite(m.B) && finite(m.C) && finite(m.D) && finite(m.E) && finite(m.F)
}
