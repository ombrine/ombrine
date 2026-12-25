package svg

import (
	"image"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
)

// clipChild is one contributing shape of a <clipPath>.
type clipChild struct {
	path *gfx.Path
	m    geom.Matrix // path space → device
	rule gfx.FillRule
	clip *dom.Node // nested clip-path on the child
	bbox geom.Rect // child bbox (for nested objectBoundingBox clips)
	ctm  geom.Matrix
}

// clipChildren collects the shapes of clipPath el for an element whose
// user space maps to device space by ctm.
func (r *renderer) clipChildren(cx *ctx, el *dom.Node, bbox func() geom.Rect) ([]clipChild, geom.Matrix, bool) {
	ccs := r.st.styleOf(el)
	lc := r.lenCtx(cx, ccs)
	m := cx.ctm.Mul(r.localTransform(el, ccs, lc, nil))
	if u, _ := r.getAttr(el, "clipPathUnits"); strings.TrimSpace(u) == "objectBoundingBox" {
		b := bbox()
		if b.W() <= 0 || b.H() <= 0 {
			return nil, m, false
		}
		m = m.Mul(bboxMatrix(b))
	}
	if !invertible(m) {
		return nil, m, false
	}
	sub := *cx
	sub.ctm = m
	var out []clipChild
	for c := el.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != dom.ElementNode || c.Namespace != dom.NamespaceSVG || !r.charge(1) {
			continue
		}
		node, ccss := c, r.st.compute(c, ccs)
		extra := geom.Identity
		if c.LocalName == "use" {
			// A <use> may reference shapes or text directly.
			t := r.hrefElement(c)
			if t == nil || displayNone(ccss) || !conditionsOK(c) {
				continue
			}
			ulc := r.lenCtx(&sub, ccss)
			x := attrLength(r.av(c), "x", Length{}).resolve(ulc, axisX)
			y := attrLength(r.av(c), "y", Length{}).resolve(ulc, axisY)
			extra = r.localTransform(c, ccss, ulc, nil).Mul(geom.Translate(x, y))
			node = t
			ccss = r.st.compute(t, ccss)
		}
		switch node.LocalName {
		case "rect", "circle", "ellipse", "line", "polyline", "polygon", "path", "text":
		default:
			continue
		}
		if displayNone(ccss) || ccss.Visibility != css.VisibilityVisible || !conditionsOK(node) {
			continue
		}
		var p *gfx.Path
		var b geom.Rect
		if node.LocalName == "text" {
			tl := r.layoutText(&sub, node, ccss)
			if tl == nil {
				continue
			}
			p = tl.outline()
			b = tl.bbox
		} else {
			pd := r.shapeGeometry(&sub, node, ccss)
			if pd == nil || pd.path == nil || pd.path.Empty() {
				continue
			}
			p = pd.path
			b = p.Bounds()
		}
		clc := r.lenCtx(&sub, ccss)
		bb := b
		cm := m.Mul(extra).Mul(r.localTransform(node, ccss, clc, func() geom.Rect { return bb }))
		if !invertible(cm) {
			continue
		}
		ch := clipChild{path: p, m: cm, rule: fillRule(ccss.ClipRule), bbox: b, ctm: cm}
		if ccss.ClipPath.Kind == css.ShapeURL {
			if ne := r.refElement(ccss.ClipPath.URL); isSVG(ne, "clipPath") {
				ch.clip = ne
			}
		}
		out = append(out, ch)
	}
	return out, m, true
}

// applyClip applies a clip-path to the canvas (fast path) or returns a
// device-space coverage mask. ok is false when nothing is visible.
func (r *renderer) applyClip(cx *ctx, n *dom.Node, e effects, bbox func() geom.Rect) (*image.Alpha, bool) {
	c := cx.c
	if e.shape != nil {
		p, ok := basicShapePath(e.shape, bbox(), r.lenCtx(cx, nil))
		if !ok {
			return nil, true
		}
		c.SetTransform(cx.ctm)
		c.ClipPath(p, fillRule(e.shape.FillRule))
		return nil, true
	}
	el := e.clip
	if !r.enter(el) {
		return nil, false // reference cycle: element not rendered
	}
	defer r.leave(el)
	kids, _, ok := r.clipChildren(cx, el, bbox)
	if !ok || len(kids) == 0 {
		return nil, false
	}
	ccs := r.st.styleOf(el)
	selfClip := r.refClipOf(ccs)
	if len(kids) == 1 && kids[0].clip == nil && selfClip == nil {
		c.SetTransform(kids[0].m)
		c.ClipPath(kids[0].path, kids[0].rule)
		return nil, true
	}
	bounds := deviceBounds(c)
	a := r.clipMaskKids(cx, el, bbox, kids, bounds)
	if a == nil {
		return nil, false
	}
	return a, true
}

func (r *renderer) refClipOf(cs *css.ComputedStyle) *dom.Node {
	if cs.ClipPath.Kind == css.ShapeURL {
		if ne := r.refElement(cs.ClipPath.URL); isSVG(ne, "clipPath") {
			return ne
		}
	}
	return nil
}

// clipMask rasterizes clipPath el into a coverage mask over bounds.
func (r *renderer) clipMask(cx *ctx, el *dom.Node, bbox func() geom.Rect, bounds image.Rectangle) *image.Alpha {
	if bounds.Empty() {
		return nil
	}
	kids, _, ok := r.clipChildren(cx, el, bbox)
	if !ok {
		return nil
	}
	return r.clipMaskKids(cx, el, bbox, kids, bounds)
}

func (r *renderer) clipMaskKids(cx *ctx, el *dom.Node, bbox func() geom.Rect, kids []clipChild, bounds image.Rectangle) *image.Alpha {
	if bounds.Empty() || !r.chargePixels(bounds) {
		return nil
	}
	out := image.NewAlpha(bounds)
	for _, k := range kids {
		if !r.charge(1) {
			break
		}
		kb := k.m.TransformRect(k.path.Bounds())
		krc := image.Rect(int(floorF(kb.Min.X))-1, int(floorF(kb.Min.Y))-1, int(ceilF(kb.Max.X))+1, int(ceilF(kb.Max.Y))+1).Intersect(bounds)
		if krc.Empty() {
			continue
		}
		if !r.chargePixels(krc) {
			break
		}
		a := gfx.RasterizeMask(k.path, k.m, k.rule, krc)
		if k.clip != nil {
			if r.enter(k.clip) {
				sub := *cx
				sub.ctm = k.ctm
				kbb := k.bbox
				na := r.clipMask(&sub, k.clip, func() geom.Rect { return kbb }, krc)
				r.leave(k.clip)
				if na == nil {
					continue
				}
				a = mulAlpha(a, na)
			} else {
				continue
			}
		}
		for y := krc.Min.Y; y < krc.Max.Y; y++ {
			so := (y - krc.Min.Y) * a.Stride
			do := (y-bounds.Min.Y)*out.Stride + (krc.Min.X - bounds.Min.X)
			w := krc.Dx()
			for x := 0; x < w; x++ {
				if v := a.Pix[so+x]; v > out.Pix[do+x] {
					out.Pix[do+x] = v
				}
			}
		}
	}
	if self := r.refClipOf(r.st.styleOf(el)); self != nil {
		if !r.enter(self) {
			return nil
		}
		na := r.clipMask(cx, self, bbox, bounds)
		r.leave(self)
		if na == nil {
			return nil
		}
		out = mulAlpha(out, na)
	}
	return out
}

// basicShapePath builds a CSS basic shape (circle(), ellipse(), inset(),
// polygon(), path()) relative to reference box b.
func basicShapePath(s *css.BasicShape, b geom.Rect, lc *lenCtx) (*gfx.Path, bool) {
	w, h := b.W(), b.H()
	rl := &lenCtx{vpW: w, vpH: h, fontSize: lc.fontSize, rootFontSize: lc.rootFontSize, screenW: lc.screenW, screenH: lc.screenH}
	p := gfx.NewPath()
	pos := func() (float64, float64) {
		return b.Min.X + resolveCSS(s.Center.X, rl, axisX), b.Min.Y + resolveCSS(s.Center.Y, rl, axisY)
	}
	radius := func(l css.Length, cx, cy float64, ax axis) float64 {
		dx := []float64{cx - b.Min.X, b.Max.X - cx}
		dy := []float64{cy - b.Min.Y, b.Max.Y - cy}
		closestX, farX := min(dx[0], dx[1]), max(dx[0], dx[1])
		closestY, farY := min(dy[0], dy[1]), max(dy[0], dy[1])
		switch l.Unit {
		case css.UnitAuto: // closest-side
			switch ax {
			case axisX:
				return closestX
			case axisY:
				return closestY
			}
			return min(closestX, closestY)
		case css.UnitNone: // farthest-side
			switch ax {
			case axisX:
				return farX
			case axisY:
				return farY
			}
			return max(farX, farY)
		}
		return resolveCSS(l, rl, ax)
	}
	switch s.Kind {
	case css.ShapeCircle:
		cx, cy := pos()
		rr := 0.0
		if len(s.Args) > 0 {
			rr = radius(s.Args[0], cx, cy, axisOther)
		} else {
			rr = radius(css.Length{Unit: css.UnitAuto}, cx, cy, axisOther)
		}
		if rr <= 0 {
			return nil, false
		}
		p.Circle(cx, cy, rr)
	case css.ShapeEllipse:
		cx, cy := pos()
		rx := radius(css.Length{Unit: css.UnitAuto}, cx, cy, axisX)
		ry := radius(css.Length{Unit: css.UnitAuto}, cx, cy, axisY)
		if len(s.Args) > 1 {
			rx = radius(s.Args[0], cx, cy, axisX)
			ry = radius(s.Args[1], cx, cy, axisY)
		}
		if rx <= 0 || ry <= 0 {
			return nil, false
		}
		p.EllipseShape(cx, cy, rx, ry)
	case css.ShapeInset:
		var a [4]float64
		for i := 0; i < 4; i++ {
			if len(s.Args) == 0 {
				break
			}
			var l css.Length
			switch {
			case i < len(s.Args):
				l = s.Args[i]
			case i == 2:
				l = s.Args[0]
			case i == 3 && len(s.Args) > 1:
				l = s.Args[1]
			default:
				l = s.Args[0]
			}
			ax := axisY
			if i%2 == 1 {
				ax = axisX
			}
			a[i] = resolveCSS(l, rl, ax)
		}
		x0, y0 := b.Min.X+a[3], b.Min.Y+a[0]
		x1, y1 := b.Max.X-a[1], b.Max.Y-a[2]
		if x1 <= x0 || y1 <= y0 {
			return nil, false
		}
		p.Rect(x0, y0, x1-x0, y1-y0)
	case css.ShapePolygon:
		for i := 0; i+1 < len(s.Points); i += 2 {
			x := b.Min.X + resolveCSS(s.Points[i], rl, axisX)
			y := b.Min.Y + resolveCSS(s.Points[i+1], rl, axisY)
			if i == 0 {
				p.MoveTo(x, y)
			} else {
				p.LineTo(x, y)
			}
		}
		p.Close()
	case css.ShapePath:
		pd := parsePathData(s.Path)
		p = pd.path
		p.Transform(geom.Translate(b.Min.X, b.Min.Y))
	default:
		return nil, false
	}
	return p, true
}

// renderMask renders mask element el for an element and returns the
// resulting device-space coverage mask (nil: nothing visible).
func (r *renderer) renderMask(cx *ctx, el *dom.Node, bbox func() geom.Rect) *image.Alpha {
	return r.renderMaskIn(cx, el, bbox, deviceBounds(cx.c))
}

// renderMaskIn renders mask el restricted to the device rectangle limit.
func (r *renderer) renderMaskIn(cx *ctx, el *dom.Node, bbox func() geom.Rect, limit image.Rectangle) *image.Alpha {
	if !r.enter(el) {
		return nil
	}
	defer r.leave(el)
	mcs := r.st.styleOf(el)
	lc := r.lenCtx(cx, mcs)
	units, _ := r.getAttr(el, "maskUnits")
	obb := strings.TrimSpace(units) != "userSpaceOnUse"
	cunits, _ := r.getAttr(el, "maskContentUnits")
	cobb := strings.TrimSpace(cunits) == "objectBoundingBox"
	get := func(name string, def Length, ax axis) float64 {
		l := attrLength(r.av(el), name, def)
		if obb {
			return l.fraction(lc)
		}
		return l.resolve(lc, ax)
	}
	x := get("x", Length{V: -10, U: uPct}, axisX)
	y := get("y", Length{V: -10, U: uPct}, axisY)
	w := get("width", Length{V: 120, U: uPct}, axisX)
	h := get("height", Length{V: 120, U: uPct}, axisY)
	var b geom.Rect
	if obb || cobb {
		b = bbox()
		if b.W() <= 0 || b.H() <= 0 {
			return nil
		}
	}
	if obb {
		x, y, w, h = b.Min.X+x*b.W(), b.Min.Y+y*b.H(), w*b.W(), h*b.H()
	}
	if !(w > 0 && h > 0) {
		return nil
	}
	region := geom.RectXYWH(x, y, w, h)
	dr := cx.ctm.TransformRect(region)
	rc := image.Rect(int(floorF(dr.Min.X)), int(floorF(dr.Min.Y)), int(ceilF(dr.Max.X)), int(ceilF(dr.Max.Y))).Intersect(limit)
	if rc.Empty() || !r.chargePixels(rc) {
		return nil
	}
	img := image.NewRGBA(rc)
	mc := gfx.NewCanvas(img)
	mc.SetTransform(cx.ctm)
	mc.ClipRect(region)
	sub := *cx
	sub.c = mc
	sub.ctxPaint = nil
	if cobb {
		sub.ctm = cx.ctm.Mul(bboxMatrix(b))
	}
	r.renderChildren(&sub, el, mcs)
	var a *image.Alpha
	if mcs.MaskType == css.MaskTypeAlpha {
		a = gfx.AlphaOf(img)
	} else {
		a = gfx.LuminanceToAlpha(img)
	}
	// A mask on the mask element itself (SVG 2) multiplies in.
	if mu := maskURL(el, mcs); mu != "" {
		if ne := r.refElement(mu); isSVG(ne, "mask") {
			na := r.renderMaskIn(cx, ne, bbox, limit)
			if na == nil {
				return nil
			}
			a = mulAlpha(a, na)
		}
	}
	return a
}
