// Package svg renders SVG 1.1 / SVG 2 content from a DOM tree onto a gfx
// canvas: standalone .svg documents (parsed with package xml) and inline
// <svg> elements inside HTML (laid out by package layout).
//
// Styles come from a style.Resolver; SVG presentation attributes are
// mapped into the cascade by this package (see style.go). External
// resources (raster images, SVG images, fonts) come from a
// resource.Provider. All work is bounded: hostile documents cannot hang or
// crash the renderer (see the Max* limits).
package svg

import (
	"image"
	"math"
	"strings"
	"sync"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

var (
	defaultDBOnce sync.Once
	defaultDB     *text.FontDB
)

func defaultFonts() *text.FontDB {
	defaultDBOnce.Do(func() { defaultDB = text.NewFontDB() })
	return defaultDB
}

func defaultProvider() resource.Provider { return resource.Null{DB: defaultFonts()} }

func newResolverFor(doc *dom.Document) *style.Resolver {
	if doc == nil {
		return nil
	}
	return style.NewResolver(doc)
}

// Render draws the SVG element root (normally an <svg>; inline in HTML or
// the root of a standalone document) into viewport, given in the canvas'
// current user space (layout passes the <svg> content box). The canvas
// state is restored afterwards. r may be nil (no author styles); res may
// be nil (no external resources, default fonts).
//
// Group effects on the root element itself (opacity, filter, mask,
// clip-path, transform) are left to the caller (layout applies CSS
// effects to the box); RenderDocument applies them for standalone files.
func Render(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect) {
	if c == nil || root == nil || root.Type != dom.ElementNode {
		return
	}
	rd := newRenderer(root, r, res)
	if r != nil {
		rd.st.share() // the caller's resolver: styles carry over between renders (stylecache.go)
	}
	c.Save()
	defer c.Restore()
	rd.renderRoot(c, root, c.Transform(), viewport)
}

// RenderOptions configures RenderDocumentWith.
type RenderOptions struct {
	// Background is painted first (zero = transparent).
	Background css.Color
	// Scale multiplies the output size (device pixel ratio).
	Scale float64
	// Time, when HasTime is set, renders the document's SMIL animations
	// at that document time (seconds).
	Time    float64
	HasTime bool
	// Timeline, if set, supplies the animated values instead (the caller
	// has called Timeline.Update for this document).
	Timeline *Timeline
}

// RenderDocumentAt renders a standalone SVG document like RenderDocument
// with its SMIL animations sampled at document time t seconds (used for
// <img src=anim.svg> frames). Repeated calls for the same document reuse
// its timeline state, so increasing t is cheap.
func RenderDocumentAt(doc *dom.Document, w, h int, res resource.Provider, t float64) *image.RGBA {
	return RenderDocumentWith(doc, w, h, res, RenderOptions{Time: t, HasTime: true})
}

// RenderDocument renders a standalone SVG document into a new w×h image.
// If w or h is ≤ 0 the document's intrinsic size is used (defaulting to
// 300×150, aspect ratio preserved).
func RenderDocument(doc *dom.Document, w, h int, res resource.Provider) *image.RGBA {
	return RenderDocumentWith(doc, w, h, res, RenderOptions{})
}

// RenderDocumentWith is RenderDocument with options.
func RenderDocumentWith(doc *dom.Document, w, h int, res resource.Provider, opt RenderOptions) *image.RGBA {
	if doc == nil {
		pw, ph, ok := gfx.FitRaster(float64(w), float64(h), gfx.MaxRasterSide, gfx.MaxRasterPixels)
		if !ok {
			pw, ph = 0, 0
		}
		return image.NewRGBA(image.Rect(0, 0, pw, ph))
	}
	root := doc.DocumentElement()
	rs := style.NewResolver(doc)
	fw, fh := DocumentSize(doc, w, h)
	scale := opt.Scale
	if !(scale > 0) || !finite(scale) {
		scale = 1
	}
	// The raster is capped per side and in area (gfx.FitRaster): a larger
	// request renders the whole picture scaled down, aspect ratio kept.
	// The area is checked in float64 before any int conversion, so a page
	// asking for billions of pixels can neither wrap a product nor reach a
	// 16384×16384 (1 GiB) allocation.
	dw, dh := fw*scale, fh*scale
	pw, ph, ok := gfx.FitRaster(dw, dh, gfx.MaxRasterSide, gfx.MaxRasterPixels)
	if !ok {
		// an empty or non-finite side: an empty image, nothing to draw
		return image.NewRGBA(image.Rect(0, 0, emptyRasterSide(dw), emptyRasterSide(dh)))
	}
	if float64(pw) < math.Ceil(dw) || float64(ph) < math.Ceil(dh) {
		k := math.Min(float64(pw)/dw, float64(ph)/dh)
		scale *= k
		// the side that rounding did not limit shrinks to the picture
		pw = min(pw, max(1, int(math.Ceil(dw*k-1e-6))))
		ph = min(ph, max(1, int(math.Ceil(dh*k-1e-6))))
	}
	img := image.NewRGBA(image.Rect(0, 0, pw, ph))
	c := gfx.NewCanvas(img)
	if opt.Background.A > 0 {
		c.FillRect(geom.RectXYWH(0, 0, float64(pw), float64(ph)), solid(opt.Background, 1))
	}
	if !isSVG(root, "svg") {
		return img
	}
	rs.SetMedia(css.MediaEnv{Width: fw, Height: fh, DPR: scale})
	rd := newRenderer(root, rs, res)
	switch {
	case opt.Timeline != nil:
		rd.anim = opt.Timeline.snapshot()
		if rd.anim != nil {
			rd.animTime, rd.hasTime = rd.anim.time, true
		}
	case opt.HasTime:
		rd.anim = imageSnapshot(doc, opt.Time)
		rd.animTime, rd.hasTime = opt.Time, true
	default:
		if dc, ok := rd.res.(DocumentClock); ok {
			if t, ok := dc.SVGDocumentTime(doc); ok {
				rd.anim = imageSnapshot(doc, t)
				rd.animTime, rd.hasTime = t, true
			}
		}
	}
	rd.standalone = true
	rd.activeDocs[doc] = true
	base, vp := geom.Scale(scale, scale), geom.RectXYWH(0, 0, fw, fh)
	if sx, sy, ok := imageScale(rd, root, fw, fh); ok {
		base, vp = geom.Scale(scale*sx, scale*sy), geom.RectXYWH(0, 0, fw/sx, fh/sy)
	}
	rd.renderRoot(c, root, base, vp)
	return img
}

// emptyRasterSide is the size of one side of the empty image returned for
// a request with an empty or non-finite side: the other side's requested
// size (capped), 0 if it is not positive and finite.
func emptyRasterSide(d float64) int {
	if !(d > 0) || !finite(d) {
		return 0
	}
	return int(math.Min(math.Ceil(d), gfx.MaxRasterSide))
}

// imageScale returns the scale from an SVG image's layout size to its
// fw×fh destination when the root has no viewBox. Such an image is laid out
// at its intrinsic size and the picture is scaled to the destination like
// a raster image (non-uniformly if the aspect ratios differ), as Chromium
// and Gecko do; an axis without an absolute intrinsic size is laid out at
// the destination size and not scaled. With a viewBox, preserveAspectRatio
// maps it into the destination instead (renderRoot).
func imageScale(rd *renderer, root *dom.Node, fw, fh float64) (sx, sy float64, ok bool) {
	if _, st := parseViewBox(rd.getAttrS(root, "viewBox")); st != vbNone {
		return 1, 1, false
	}
	iw, ih, _, has := intrinsicFromAttrs(root)
	if !has {
		return 1, 1, false
	}
	sx, sy = 1, 1
	if iw > 0 {
		sx = fw / iw
	}
	if ih > 0 {
		sy = fh / ih
	}
	if !(sx > 0) || !(sy > 0) || !finite(sx) || !finite(sy) || sx == 1 && sy == 1 {
		return 1, 1, false
	}
	return sx, sy, true
}

// DocumentSize returns the size (CSS px) RenderDocument would use for the
// requested w×h.
func DocumentSize(doc *dom.Document, w, h int) (float64, float64) {
	fw, fh := float64(w), float64(h)
	if w > 0 && h > 0 {
		return fw, fh
	}
	var root *dom.Node
	if doc != nil {
		root = doc.DocumentElement()
	}
	iw, ih, ratio, ok := 0.0, 0.0, 0.0, false
	if isSVG(root, "svg") {
		iw, ih, ratio, ok = intrinsicFromAttrs(root)
	}
	if !ok {
		iw, ih, ratio = 0, 0, 0
	}
	switch {
	case w > 0:
		fw = float64(w)
		switch {
		case ratio > 0:
			fh = fw / ratio
		case ih > 0:
			fh = ih
		default:
			fh = 150
		}
	case h > 0:
		fh = float64(h)
		switch {
		case ratio > 0:
			fw = fh * ratio
		case iw > 0:
			fw = iw
		default:
			fw = 300
		}
	default:
		switch {
		case iw > 0 && ih > 0:
			fw, fh = iw, ih
		case iw > 0 && ratio > 0:
			fw, fh = iw, iw/ratio
		case ih > 0 && ratio > 0:
			fw, fh = ih*ratio, ih
		case iw > 0:
			fw, fh = iw, 150
		case ih > 0:
			fw, fh = 300, ih
		case ratio > 0:
			fw, fh = 300, 300/ratio
		default:
			fw, fh = 300, 150
		}
	}
	return fw, fh
}

// IntrinsicSize returns the intrinsic dimensions of an <svg> element from
// its width/height attributes (absolute lengths only; percentages and auto
// give 0) and the aspect ratio from those or from the viewBox. ok is false
// when nothing is known.
func IntrinsicSize(root *dom.Node, r *style.Resolver) (w, h float64, ratio float64, ok bool) {
	if root == nil || root.Type != dom.ElementNode {
		return 0, 0, 0, false
	}
	fs := 16.0
	if r != nil {
		if cs := r.Style(root); cs != nil {
			fs = cs.FontSize
		}
	}
	return intrinsicWithFont(root, fs)
}

func intrinsicFromAttrs(root *dom.Node) (w, h, ratio float64, ok bool) {
	return intrinsicWithFont(root, 16)
}

func intrinsicWithFont(root *dom.Node, fs float64) (w, h, ratio float64, ok bool) {
	lc := &lenCtx{fontSize: fs, rootFontSize: 16}
	dim := func(name string) float64 {
		s, has := root.GetAttribute(name)
		if !has {
			return 0
		}
		l, valid := parseLength(s)
		if !valid || l.U == uPct || l.U == uVw || l.U == uVh || l.U == uVmin || l.U == uVmax || l.V <= 0 {
			return 0
		}
		return l.resolve(lc, axisX)
	}
	w, h = dim("width"), dim("height")
	if w > 0 && h > 0 {
		ratio = w / h
	} else if vb, st := parseViewBox(root.GetAttr("viewBox")); st == vbValid {
		ratio = vb.W() / vb.H()
	}
	ok = w > 0 || h > 0 || ratio > 0
	return
}

// renderRoot renders root into viewport vp (user space of base).
func (r *renderer) renderRoot(c *gfx.Canvas, root *dom.Node, base geom.Matrix, vp geom.Rect) {
	r.hostScale = math.Sqrt(math.Abs(base.Det()))
	if !(r.hostScale > 0) || !finite(r.hostScale) {
		r.hostScale = 1
	}
	if r.screenW <= 0 {
		r.screenW, r.screenH = vp.W(), vp.H()
	}
	cx := &ctx{c: c, ctm: base, vpW: vp.W(), vpH: vp.H()}
	if root.Namespace != dom.NamespaceSVG {
		return
	}
	if root.LocalName != "svg" {
		r.renderNode(cx, root, r.st.styleOf(root.ParentElement()))
		return
	}
	cs := r.st.styleOf(root)
	if displayNone(cs) || vp.W() <= 0 || vp.H() <= 0 {
		return
	}
	vb, st := parseViewBox(r.getAttrS(root, "viewBox"))
	if st == vbDisabled {
		return
	}
	inner := geom.Translate(vp.Min.X, vp.Min.Y)
	if st == vbValid {
		a := ParseAspect(r.getAttrS(root, "preserveAspectRatio"))
		if r.aspect != nil {
			a = *r.aspect
		}
		inner = ViewBoxTransform(vb, a, vp)
		cx.vpW, cx.vpH = vb.W(), vb.H()
	}
	clip := cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowAuto
	draw := func(cc *ctx) {
		cc.c.Save()
		if clip {
			cc.c.SetTransform(cc.ctm)
			cc.c.ClipRect(vp)
		}
		sub := *cc
		sub.ctm = cc.ctm.Mul(inner)
		if invertible(sub.ctm) {
			r.renderChildren(&sub, root, cs)
		}
		cc.c.Restore()
	}
	if r.standalone {
		bb := r.lazyBBox(cx, root, cs)
		local := geom.Identity
		if s, ok := r.getAttr(root, "transform"); ok {
			if m, ok := parseTransform(s); ok {
				local = m
			}
		}
		r.paintElement(cx, root, cs, local, func() geom.Rect { return inner.TransformRect(bb()) }, draw)
		return
	}
	draw(cx)
}

// HitTest returns the topmost SVG element under point p (canvas user
// space, same space as viewport) honoring pointer-events, visibility,
// clip paths and transforms, or nil. Hits inside <use> instances return
// the <use> element. Fonts come from a default FontDB; use HitTestWith to
// supply the engine's resources.
func HitTest(root *dom.Node, r *style.Resolver, viewport geom.Rect, p geom.Point) *dom.Node {
	return HitTestWith(root, r, nil, viewport, p)
}

// HitTestWith is HitTest with an explicit resource provider.
func HitTestWith(root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect, p geom.Point) *dom.Node {
	if root == nil || root.Type != dom.ElementNode || root.Namespace != dom.NamespaceSVG {
		return nil
	}
	rd := newRenderer(root, r, res)
	if r != nil {
		rd.st.share() // stylecache.go
	}
	cx := &ctx{ctm: geom.Identity, vpW: viewport.W(), vpH: viewport.H()}
	if root.LocalName != "svg" {
		return rd.hitNode(cx, root, rd.st.styleOf(root.ParentElement()), p)
	}
	cs := rd.st.styleOf(root)
	if displayNone(cs) {
		return nil
	}
	vb, st := parseViewBox(rd.getAttrS(root, "viewBox"))
	if st == vbDisabled {
		return nil
	}
	clip := cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowAuto
	if clip && !viewport.Contains(p) {
		return nil
	}
	cx.ctm = geom.Translate(viewport.Min.X, viewport.Min.Y)
	if st == vbValid {
		cx.ctm = ViewBoxTransform(vb, ParseAspect(rd.getAttrS(root, "preserveAspectRatio")), viewport)
		cx.vpW, cx.vpH = vb.W(), vb.H()
	}
	return rd.hitChildren(cx, root, cs, p)
}

// LinkAt returns the nearest SVG <a> element (with an href) containing the
// element hit at p, or nil. The engine resolves its href for navigation.
func LinkAt(root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect, p geom.Point) *dom.Node {
	n := HitTestWith(root, r, res, viewport, p)
	for x := n; x != nil && x.Type == dom.ElementNode; x = x.ParentElement() {
		if isSVG(x, "a") {
			if _, ok := href(x); ok {
				return x
			}
		}
		if x == root {
			break
		}
	}
	return nil
}

// chain returns the ancestors of n from the outermost SVG <svg> down to n.
// A <foreignObject> ancestor ends the fragment: an <svg> in its content is
// an outermost <svg> of its own.
func svgChain(n *dom.Node) []*dom.Node {
	var out []*dom.Node
	for x := n; x != nil && x.Type == dom.ElementNode && x.Namespace == dom.NamespaceSVG; x = x.ParentElement() {
		if x != n && x.LocalName == "foreignObject" {
			break
		}
		out = append(out, x)
		if len(out) > MaxDepth*4 {
			break
		}
	}
	// Trim to the outermost svg element.
	last := -1
	for i, x := range out {
		if x.LocalName == "svg" {
			last = i
		}
	}
	if last >= 0 {
		out = out[:last+1]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// walkCTM computes, for element n, the context (viewport size) and the
// matrices from n's user space up to (a) the nearest viewport element's
// coordinate system and (b) the outermost viewport (screen), given the
// outermost <svg>'s viewport rectangle.
func (r *renderer) walkCTM(n *dom.Node, viewport geom.Rect) (cx *ctx, nearest, screen geom.Matrix) {
	ch := svgChain(n)
	cx = &ctx{ctm: geom.Identity, vpW: viewport.W(), vpH: viewport.H()}
	nearest = geom.Identity
	screen = geom.Identity
	for i, x := range ch {
		cs := r.st.styleOf(x)
		lc := r.lenCtx(cx, cs)
		var m geom.Matrix
		isViewport := x.LocalName == "svg" && x != n
		if x.LocalName == "svg" {
			var vp geom.Rect
			if i == 0 {
				vp = viewport
			} else {
				w, h := lc.vpW, lc.vpH
				if !cs.Width.IsAuto() {
					w = resolveCSS(cs.Width, lc, axisX)
				}
				if !cs.Height.IsAuto() {
					h = resolveCSS(cs.Height, lc, axisY)
				}
				vp = geom.RectXYWH(resolveCSS(cs.X, lc, axisX), resolveCSS(cs.Y, lc, axisY), w, h)
			}
			m = geom.Identity
			if i > 0 {
				m = r.localTransform(x, cs, lc, nil)
			}
			if isViewport {
				vb, st := parseViewBox(r.getAttrS(x, "viewBox"))
				if st == vbValid {
					m = m.Mul(ViewBoxTransform(vb, ParseAspect(r.getAttrS(x, "preserveAspectRatio")), vp))
					cx.vpW, cx.vpH = vb.W(), vb.H()
				} else {
					m = m.Mul(geom.Translate(vp.Min.X, vp.Min.Y))
					cx.vpW, cx.vpH = vp.W(), vp.H()
				}
			}
		} else {
			bb := r.lazyBBox(cx, x, cs)
			m = r.localTransform(x, cs, lc, bb)
		}
		screen = screen.Mul(m)
		if isViewport {
			nearest = m
		} else {
			nearest = nearest.Mul(m)
		}
	}
	cx.ctm = screen
	return cx, nearest, screen
}

// defaultViewport returns the viewport used by geometry queries when the
// caller does not supply one: the root's intrinsic size or 300×150.
func defaultViewport(n *dom.Node) geom.Rect {
	ch := svgChain(n)
	if len(ch) > 0 {
		w, h, ratio, ok := intrinsicFromAttrs(ch[0])
		if ok {
			switch {
			case w > 0 && h > 0:
			case w > 0 && ratio > 0:
				h = w / ratio
			case h > 0 && ratio > 0:
				w = h * ratio
			}
			if w > 0 && h > 0 {
				return geom.RectXYWH(0, 0, w, h)
			}
		}
	}
	return geom.RectXYWH(0, 0, 300, 150)
}

// BBox implements SVGGraphicsElement.getBBox(): the element's geometry
// bounding box in its own user space (excluding stroke, markers, clipping
// and its own transform).
func BBox(n *dom.Node, r *style.Resolver) geom.Rect {
	return BBoxWith(n, r, nil, geom.Rect{})
}

// BBoxWith is BBox with explicit resources and outermost viewport (zero
// viewport = intrinsic size).
func BBoxWith(n *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect) geom.Rect {
	if n == nil || n.Type != dom.ElementNode || n.Namespace != dom.NamespaceSVG {
		return geom.Rect{}
	}
	if viewport.Empty() {
		viewport = defaultViewport(n)
	}
	rd := newRenderer(n, r, res)
	cx, _, _ := rd.walkCTM(n.ParentElement(), viewport)
	if n.ParentElement() == nil || n.ParentElement().Namespace != dom.NamespaceSVG {
		cx = &ctx{ctm: geom.Identity, vpW: viewport.W(), vpH: viewport.H()}
	}
	cs := rd.st.styleOf(n)
	b, _ := rd.bboxContent(cx, n, cs, bboxFill)
	if n.LocalName == "use" {
		lc := rd.lenCtx(cx, cs)
		b = b.Translate(attrLength(rd.av(n), "x", Length{}).resolve(lc, axisX), attrLength(rd.av(n), "y", Length{}).resolve(lc, axisY))
	}
	return b
}

// CTM implements getCTM(): the matrix from n's user space (after its
// transform) to the coordinate system of its nearest viewport element.
func CTM(n *dom.Node, r *style.Resolver) geom.Matrix {
	if n == nil || n.Type != dom.ElementNode {
		return geom.Identity
	}
	rd := newRenderer(n, r, nil)
	_, nearest, _ := rd.walkCTM(n, defaultViewport(n))
	return nearest
}

// ScreenCTM implements getScreenCTM(): the matrix from n's user space to
// the canvas space in which the outermost <svg> occupies viewport.
func ScreenCTM(n *dom.Node, r *style.Resolver, viewport geom.Rect) geom.Matrix {
	if n == nil || n.Type != dom.ElementNode {
		return geom.Identity
	}
	rd := newRenderer(n, r, nil)
	_, _, screen := rd.walkCTM(n, viewport)
	return screen
}

// GeometryPath returns the outline of a shape element (path, rect,
// circle, ellipse, line, polyline, polygon) in its user space, or nil.
func GeometryPath(n *dom.Node, r *style.Resolver) *gfx.Path {
	if n == nil || n.Type != dom.ElementNode || n.Namespace != dom.NamespaceSVG {
		return nil
	}
	rd := newRenderer(n, r, nil)
	cx, _, _ := rd.walkCTM(n.ParentElement(), defaultViewport(n))
	pd := rd.shapeGeometry(cx, n, rd.st.styleOf(n))
	if pd == nil {
		return nil
	}
	return pd.path
}

// TotalLength implements SVGGeometryElement.getTotalLength().
func TotalLength(n *dom.Node, r *style.Resolver) float64 {
	p := GeometryPath(n, r)
	if p == nil {
		return 0
	}
	return p.Length(0)
}

// PointAtLength implements SVGGeometryElement.getPointAtLength(d).
func PointAtLength(n *dom.Node, r *style.Resolver, d float64) (geom.Point, bool) {
	p := GeometryPath(n, r)
	if p == nil {
		return geom.Point{}, false
	}
	pt, _, ok := p.PointAtLength(d, 0)
	return pt, ok
}

// ComputedTextLength implements getComputedTextLength() for a <text>
// element (sum of glyph advances).
func ComputedTextLength(n *dom.Node, r *style.Resolver, res resource.Provider) float64 {
	for x := n; x != nil && x.Type == dom.ElementNode; x = x.ParentElement() {
		if isSVG(x, "text") {
			rd := newRenderer(x, r, res)
			cx, _, _ := rd.walkCTM(x.ParentElement(), defaultViewport(x))
			tl := rd.layoutText(cx, x, rd.st.styleOf(x))
			if tl == nil {
				return 0
			}
			if x == n {
				return tl.length
			}
			// A tspan: sum the advances of its glyphs.
			sum := 0.0
			for _, g := range tl.glyphs {
				for e := g.owner; e != nil; e = e.parent {
					if e.n == n {
						sum += g.adv
						break
					}
				}
			}
			return sum
		}
	}
	return 0
}

// ParsePath parses SVG path data into a gfx path. ok is false when the
// data contains an error (the path then holds the segments before it).
func ParsePath(d string) (p *gfx.Path, ok bool) {
	pd := parsePathData(d)
	return pd.path, pd.errAt < 0
}

// ParseTransform parses an SVG transform attribute value.
func ParseTransform(s string) (geom.Matrix, bool) { return parseTransform(s) }

// IsLink reports whether n is an SVG <a> element with an href.
func IsLink(n *dom.Node) bool {
	if !isSVG(n, "a") {
		return false
	}
	_, ok := href(n)
	return ok
}

// LinkHref returns the href of an SVG <a> element (href or xlink:href).
func LinkHref(n *dom.Node) string {
	h, _ := href(n)
	return strings.TrimSpace(h)
}
