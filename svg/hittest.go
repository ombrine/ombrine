package svg

import (
	"image"
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
)

// hitNode returns the topmost element under device point p within n, or nil.
func (r *renderer) hitNode(cx *ctx, n *dom.Node, ps *css.ComputedStyle, p geom.Point) *dom.Node {
	if n.Namespace != dom.NamespaceSVG || cx.depth >= MaxDepth || !r.charge(1) {
		return nil
	}
	switch n.LocalName {
	case "g", "a", "svg", "switch", "use", "rect", "circle", "ellipse", "line", "polyline", "polygon", "path", "text", "image", "foreignObject":
	default:
		return nil
	}
	cs := r.st.compute(n, ps)
	if displayNone(cs) || !conditionsOK(n) {
		return nil
	}
	sub := *cx
	sub.depth++
	cx = &sub
	lc := r.lenCtx(cx, cs)
	target := func(x *dom.Node) *dom.Node {
		if cx.useHost != nil {
			return cx.useHost
		}
		return x
	}
	switch n.LocalName {
	case "foreignObject":
		return r.hitForeignObject(cx, n, cs, p)
	case "g", "a", "switch":
		bb := r.lazyBBox(cx, n, cs)
		m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb))
		if !invertible(m) || !r.hitClip(cx, n, cs, m, bb, p) {
			return nil
		}
		cc := *cx
		cc.ctm = m
		if n.LocalName == "switch" {
			if c := switchChild(n); c != nil {
				return r.hitNode(&cc, c, cs, p)
			}
			return nil
		}
		return r.hitChildren(&cc, n, cs, p)
	case "svg":
		x := resolveCSS(cs.X, lc, axisX)
		y := resolveCSS(cs.Y, lc, axisY)
		w, h := lc.vpW, lc.vpH
		if !cs.Width.IsAuto() {
			w = resolveCSS(cs.Width, lc, axisX)
		}
		if !cs.Height.IsAuto() {
			h = resolveCSS(cs.Height, lc, axisY)
		}
		return r.hitViewport(cx, n, cs, geom.RectXYWH(x, y, w, h), nil, p)
	case "use":
		t := r.useTarget(n)
		if t == nil || cx.useDepth >= MaxUseDepth || r.active[t] || t.Contains(n) {
			return nil
		}
		x := attrLength(r.av(n), "x", Length{}).resolve(lc, axisX)
		y := attrLength(r.av(n), "y", Length{}).resolve(lc, axisY)
		bb := r.lazyBBox(cx, n, cs)
		m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb)).Mul(geom.Translate(x, y))
		if !invertible(m) || !r.hitClip(cx, n, cs, m, bb, p) {
			return nil
		}
		r.active[t] = true
		defer delete(r.active, t)
		defer r.enterDoc(t)()
		cc := *cx
		cc.ctm = m
		cc.useDepth++
		if cc.useHost == nil {
			cc.useHost = n
		}
		switch t.LocalName {
		case "symbol", "svg":
			tcs := r.st.compute(t, cs)
			tlc := r.lenCtx(&cc, tcs)
			w := attrLength(r.av(t), "width", Length{V: 100, U: uPct})
			h := attrLength(r.av(t), "height", Length{V: 100, U: uPct})
			if s, ok := r.getAttr(n, "width"); ok {
				if l, ok := parseLength(s); ok {
					w = l
				}
			}
			if s, ok := r.getAttr(n, "height"); ok {
				if l, ok := parseLength(s); ok {
					h = l
				}
			}
			vp := geom.RectXYWH(attrLength(r.av(t), "x", Length{}).resolve(tlc, axisX), attrLength(r.av(t), "y", Length{}).resolve(tlc, axisY), w.resolve(tlc, axisX), h.resolve(tlc, axisY))
			return r.hitViewport(&cc, t, tcs, vp, nil, p)
		}
		return r.hitNode(&cc, t, cs, p)
	case "text":
		tl := r.layoutText(cx, n, cs)
		if tl == nil || len(tl.glyphs) == 0 {
			return nil
		}
		bb := func() geom.Rect { return tl.bbox }
		m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb))
		inv, ok := m.Invert()
		if !ok || !r.hitClip(cx, n, cs, m, bb, p) {
			return nil
		}
		up := inv.Apply(p)
		if cs.PointerEvents == css.PointerEventsBoundingBox {
			if tl.bbox.Contains(up) {
				return target(n)
			}
			return nil
		}
		for k := len(tl.glyphs) - 1; k >= 0; k-- {
			g := &tl.glyphs[k]
			if g.hidden {
				continue
			}
			f, s := wantsHit(g.owner.cs)
			if !f && !s {
				continue
			}
			gm := geom.Translate(g.x, g.y).Mul(rotM(g.rot))
			gi, ok := gm.Invert()
			if !ok {
				continue
			}
			lp := gi.Apply(up)
			if geom.RectXYWH(0, -g.asc, g.adv, g.asc+g.desc).Contains(lp) {
				return target(g.owner.n)
			}
		}
		return nil
	case "image":
		src, ok := r.imageSourceOf(n)
		var sp *imageSource
		if ok {
			sp = &src
		}
		vp, ok := r.imageRect(cx, n, cs, sp)
		if !ok {
			return nil
		}
		bb := func() geom.Rect { return vp }
		m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb))
		inv, ok := m.Invert()
		if !ok || !r.hitClip(cx, n, cs, m, bb, p) {
			return nil
		}
		vis := cs.Visibility == css.VisibilityVisible
		switch cs.PointerEvents {
		case css.PointerEventsNone:
			return nil
		case css.PointerEventsAuto, css.PointerEventsVisiblePainted, css.PointerEventsVisibleFill, css.PointerEventsVisibleStroke, css.PointerEventsVisible:
			if !vis {
				return nil
			}
		}
		if vp.Contains(inv.Apply(p)) {
			return target(n)
		}
		return nil
	}
	// Shapes.
	pd := r.shapeGeometry(cx, n, cs)
	if pd == nil || pd.path == nil || pd.path.Empty() {
		return nil
	}
	bb := func() geom.Rect { return pd.path.Bounds() }
	m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb))
	inv, ok := m.Invert()
	if !ok || !r.hitClip(cx, n, cs, m, bb, p) {
		return nil
	}
	up := inv.Apply(p)
	if cs.PointerEvents == css.PointerEventsBoundingBox {
		if pd.path.Bounds().Contains(up) {
			return target(n)
		}
		return nil
	}
	wantFill, wantStroke := wantsHit(cs)
	if wantFill && pd.path.Contains(up, fillRule(cs.FillRule)) {
		return target(n)
	}
	if wantStroke {
		cc := *cx
		cc.ctm = m
		if st, ok := r.strokeStyle(&cc, n, cs, nil); ok {
			if st.NonScaling {
				dp := pd.path.Transformed(m)
				st.NonScaling = false
				if gfx.StrokeToPath(dp, st, 0.1).Contains(p, gfx.NonZero) {
					return target(n)
				}
			} else {
				tol := 0.1 / m.ScaleFactor()
				if !(tol > 0) || !finite(tol) {
					tol = 0.1
				}
				if gfx.StrokeToPath(pd.path, st, tol).Contains(up, gfx.NonZero) {
					return target(n)
				}
			}
		}
	}
	return nil
}

// wantsHit reports which areas of an element are hit targets per
// pointer-events and visibility.
func wantsHit(cs *css.ComputedStyle) (fill, stroke bool) {
	vis := cs.Visibility == css.VisibilityVisible
	fillPainted := cs.Fill.Kind != css.PaintNone
	strokePainted := cs.Stroke.Kind != css.PaintNone
	switch cs.PointerEvents {
	case css.PointerEventsAuto, css.PointerEventsVisiblePainted:
		return vis && fillPainted, vis && strokePainted
	case css.PointerEventsVisibleFill:
		return vis, false
	case css.PointerEventsVisibleStroke:
		return false, vis
	case css.PointerEventsVisible:
		return vis, vis
	case css.PointerEventsPainted:
		return fillPainted, strokePainted
	case css.PointerEventsFill:
		return true, false
	case css.PointerEventsStroke:
		return false, true
	case css.PointerEventsAll:
		return true, true
	}
	return false, false
}

func (r *renderer) hitChildren(cx *ctx, n *dom.Node, cs *css.ComputedStyle, p geom.Point) *dom.Node {
	for c := n.LastChild; c != nil; c = c.PrevSibling {
		if c.Type == dom.ElementNode {
			if h := r.hitNode(cx, c, cs, p); h != nil {
				return h
			}
		}
		if r.work <= 0 {
			return nil
		}
	}
	return nil
}

// hitViewport hit-tests an svg/symbol viewport.
func (r *renderer) hitViewport(cx *ctx, n *dom.Node, cs *css.ComputedStyle, vp geom.Rect, extra *geom.Matrix, p geom.Point) *dom.Node {
	if vp.W() <= 0 || vp.H() <= 0 {
		return nil
	}
	vb, st := parseViewBox(r.getAttrS(n, "viewBox"))
	if st == vbDisabled {
		return nil
	}
	lc := r.lenCtx(cx, cs)
	bb := func() geom.Rect { return vp }
	m := cx.ctm.Mul(r.localTransform(n, cs, lc, bb))
	if extra != nil {
		m = m.Mul(*extra)
	}
	inv, ok := m.Invert()
	if !ok || !r.hitClip(cx, n, cs, m, bb, p) {
		return nil
	}
	if cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowAuto && !vp.Contains(inv.Apply(p)) {
		return nil
	}
	sub := *cx
	sub.ctm = m.Mul(geom.Translate(vp.Min.X, vp.Min.Y))
	sub.vpW, sub.vpH = vp.W(), vp.H()
	if st == vbValid {
		sub.ctm = m.Mul(ViewBoxTransform(vb, ParseAspect(r.getAttrS(n, "preserveAspectRatio")), vp))
		sub.vpW, sub.vpH = vb.W(), vb.H()
	}
	return r.hitChildren(&sub, n, cs, p)
}

// MaskHitThreshold is the mask coverage (0..1) at or above which a point
// inside a masked element counts as a hit.
var MaskHitThreshold = 0.5

// hitClip reports whether p passes the element's clip-path and mask
// (m maps the element's user space to device space).
func (r *renderer) hitClip(cx *ctx, n *dom.Node, cs *css.ComputedStyle, m geom.Matrix, bbox func() geom.Rect, p geom.Point) bool {
	return r.hitClipPath(cx, n, cs, m, bbox, p) && r.hitMask(cx, n, cs, m, bbox, p)
}

// hitMask approximates mask hit testing: the mask is rendered for the one
// device pixel under p and compared with MaskHitThreshold.
func (r *renderer) hitMask(cx *ctx, n *dom.Node, cs *css.ComputedStyle, m geom.Matrix, bbox func() geom.Rect, p geom.Point) bool {
	mu := maskURL(n, cs)
	if mu == "" {
		return true
	}
	el := r.refElement(mu)
	if !isSVG(el, "mask") {
		return true
	}
	if !finite(p.X) || !finite(p.Y) {
		return false
	}
	px, py := int(math.Floor(clampCoord(p.X))), int(math.Floor(clampCoord(p.Y)))
	limit := image.Rect(px, py, px+1, py+1)
	cc := *cx
	cc.ctm = m
	a := r.renderMaskIn(&cc, el, bbox, limit)
	if a == nil || !a.Rect.Overlaps(limit) {
		return false
	}
	return float64(a.AlphaAt(px, py).A)/255 >= MaskHitThreshold
}

// hitClipPath reports whether p passes the element's clip-path.
func (r *renderer) hitClipPath(cx *ctx, n *dom.Node, cs *css.ComputedStyle, m geom.Matrix, bbox func() geom.Rect, p geom.Point) bool {
	switch cs.ClipPath.Kind {
	case css.ShapeURL:
		el := r.refElement(cs.ClipPath.URL)
		if !isSVG(el, "clipPath") {
			return true
		}
		cc := *cx
		cc.ctm = m
		return r.clipContains(&cc, el, bbox, p)
	case css.ShapeInset, css.ShapeCircle, css.ShapeEllipse, css.ShapePolygon, css.ShapePath:
		s := cs.ClipPath
		path, ok := basicShapePath(&s, bbox(), r.lenCtx(cx, cs))
		if !ok {
			return true
		}
		inv, ok := m.Invert()
		return ok && path.Contains(inv.Apply(p), fillRule(s.FillRule))
	}
	_ = strings.TrimSpace
	return true
}

// clipContains reports whether device point p is inside clipPath el.
func (r *renderer) clipContains(cx *ctx, el *dom.Node, bbox func() geom.Rect, p geom.Point) bool {
	if !r.enter(el) {
		return false
	}
	defer r.leave(el)
	kids, _, ok := r.clipChildren(cx, el, bbox)
	if !ok {
		return false
	}
	in := false
	for _, k := range kids {
		inv, ok := k.m.Invert()
		if !ok || !k.path.Contains(inv.Apply(p), k.rule) {
			continue
		}
		if k.clip != nil {
			sub := *cx
			sub.ctm = k.ctm
			kb := k.bbox
			if !r.clipContains(&sub, k.clip, func() geom.Rect { return kb }, p) {
				continue
			}
		}
		in = true
		break
	}
	if !in {
		return false
	}
	if self := r.refClipOf(r.st.styleOf(el)); self != nil {
		return r.clipContains(cx, self, bbox, p)
	}
	return true
}
