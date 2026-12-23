package svg

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
)

type bboxMode int

const (
	bboxFill bboxMode = iota
	bboxStroke
)

// bboxOf returns n's bounding box in its own user space (inside its
// transform). Empty content yields a zero Rect.
func (r *renderer) bboxOf(cx *ctx, n *dom.Node, cs *css.ComputedStyle, mode bboxMode) geom.Rect {
	b, _ := r.bboxContent(cx, n, cs, mode)
	return b
}

func (r *renderer) bboxContent(cx *ctx, n *dom.Node, cs *css.ComputedStyle, mode bboxMode) (geom.Rect, bool) {
	if cx.depth >= MaxDepth || !r.charge(1) {
		return geom.Rect{}, false
	}
	switch n.LocalName {
	case "rect", "circle", "ellipse", "line", "polyline", "polygon", "path":
		pd := r.shapeGeometry(cx, n, cs)
		if pd == nil || pd.path == nil || pd.path.Empty() {
			return geom.Rect{}, false
		}
		b := pd.path.Bounds()
		if mode == bboxStroke && cs.Stroke.Kind != css.PaintNone {
			w := r.strokeWidth(cx, cs) / 2
			if cs.StrokeLinejoin == css.StrokeLinejoinMiter || cs.StrokeLinecap == css.StrokeLinecapSquare {
				w *= math.Min(math.Max(cs.StrokeMiterlimit, math.Sqrt2), 4)
			}
			b = b.Inset(-w, -w, -w, -w)
		}
		return b, true
	case "text":
		tl := r.layoutText(cx, n, cs)
		if tl == nil || len(tl.glyphs) == 0 {
			return geom.Rect{}, false
		}
		return tl.bbox, true
	case "image":
		src, ok := r.imageSourceOf(n)
		var sp *imageSource
		if ok {
			sp = &src
		}
		vp, ok := r.imageRect(cx, n, cs, sp)
		return vp, ok
	case "use":
		target := r.useTarget(n)
		if target == nil || cx.useDepth >= MaxUseDepth || r.active[target] || target.Contains(n) {
			return geom.Rect{}, false
		}
		r.active[target] = true
		defer delete(r.active, target)
		defer r.enterDoc(target)()
		sub := *cx
		sub.useDepth++
		sub.depth++
		switch target.LocalName {
		case "symbol", "svg":
			tcs := r.st.compute(target, cs)
			return r.viewportBBox(&sub, n, target, tcs, mode)
		}
		return r.bboxChild(&sub, target, cs, mode)
	case "svg":
		return r.viewportBBox(cx, nil, n, cs, mode)
	case "foreignObject":
		return r.foreignBox(cx, cs)
	case "g", "a", "switch", "symbol", "clipPath", "mask", "marker", "pattern", "defs":
		var out geom.Rect
		has := false
		sub := *cx
		sub.depth++
		add := func(c *dom.Node) {
			if b, ok := r.bboxChild(&sub, c, cs, mode); ok {
				if !has {
					out, has = b, true
				} else {
					out = out.Union(b)
				}
			}
		}
		if n.LocalName == "switch" {
			if c := switchChild(n); c != nil {
				add(c)
			}
			return out, has
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == dom.ElementNode && c.Namespace == dom.NamespaceSVG {
				add(c)
			}
		}
		return out, has
	}
	return geom.Rect{}, false
}

// bboxChild returns the bbox of child c (style computed from parent style
// ps) in the parent's user space.
func (r *renderer) bboxChild(cx *ctx, c *dom.Node, ps *css.ComputedStyle, mode bboxMode) (geom.Rect, bool) {
	switch c.LocalName {
	case "g", "a", "switch", "svg", "use", "rect", "circle", "ellipse", "line", "polyline", "polygon", "path", "text", "image", "foreignObject":
	default:
		return geom.Rect{}, false
	}
	ccs := r.st.compute(c, ps)
	if displayNone(ccs) || !conditionsOK(c) {
		return geom.Rect{}, false
	}
	b, ok := r.bboxContent(cx, c, ccs, mode)
	if !ok {
		return geom.Rect{}, false
	}
	lc := r.lenCtx(cx, ccs)
	bb := b
	m := r.localTransform(c, ccs, lc, func() geom.Rect { return bb })
	if c.LocalName == "use" {
		x := attrLength(r.av(c), "x", Length{}).resolve(lc, axisX)
		y := attrLength(r.av(c), "y", Length{}).resolve(lc, axisY)
		m = m.Mul(geom.Translate(x, y))
	}
	return m.TransformRect(b), true
}

// viewportBBox computes the bbox of an svg/symbol's children mapped into
// its viewport (use is the referencing <use>, or nil).
func (r *renderer) viewportBBox(cx *ctx, use, n *dom.Node, cs *css.ComputedStyle, mode bboxMode) (geom.Rect, bool) {
	lc := r.lenCtx(cx, cs)
	var vp geom.Rect
	if n.LocalName == "svg" {
		x := resolveCSS(cs.X, lc, axisX)
		y := resolveCSS(cs.Y, lc, axisY)
		w, h := lc.vpW, lc.vpH
		if !cs.Width.IsAuto() {
			w = resolveCSS(cs.Width, lc, axisX)
		}
		if !cs.Height.IsAuto() {
			h = resolveCSS(cs.Height, lc, axisY)
		}
		vp = geom.RectXYWH(x, y, w, h)
	} else {
		w := attrLength(r.av(n), "width", Length{V: 100, U: uPct})
		h := attrLength(r.av(n), "height", Length{V: 100, U: uPct})
		vp = geom.RectXYWH(attrLength(r.av(n), "x", Length{}).resolve(lc, axisX), attrLength(r.av(n), "y", Length{}).resolve(lc, axisY), w.resolve(lc, axisX), h.resolve(lc, axisY))
	}
	if use != nil {
		if s, ok := r.getAttr(use, "width"); ok {
			if l, ok := parseLength(s); ok {
				vp.Max.X = vp.Min.X + l.resolve(lc, axisX)
			}
		}
		if s, ok := r.getAttr(use, "height"); ok {
			if l, ok := parseLength(s); ok {
				vp.Max.Y = vp.Min.Y + l.resolve(lc, axisY)
			}
		}
	}
	inner := geom.Translate(vp.Min.X, vp.Min.Y)
	sub := *cx
	vb, st := parseViewBox(r.getAttrS(n, "viewBox"))
	if st == vbDisabled {
		return geom.Rect{}, false
	}
	if st == vbValid {
		inner = ViewBoxTransform(vb, ParseAspect(r.getAttrS(n, "preserveAspectRatio")), vp)
		sub.vpW, sub.vpH = vb.W(), vb.H()
	} else {
		sub.vpW, sub.vpH = vp.W(), vp.H()
	}
	sub.depth++
	var out geom.Rect
	has := false
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != dom.ElementNode || c.Namespace != dom.NamespaceSVG {
			continue
		}
		if b, ok := r.bboxChild(&sub, c, cs, mode); ok {
			b = inner.TransformRect(b)
			if !has {
				out, has = b, true
			} else {
				out = out.Union(b)
			}
		}
	}
	if has && n.LocalName == "svg" && use == nil {
		// The element's own transform is applied by the caller.
		_ = out
	}
	return out, has
}
