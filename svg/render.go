package svg

import (
	"image"
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// Resource limits (per Render / RenderDocument call).
var (
	// MaxElements bounds element visits (including <use> instances).
	MaxElements = 200000
	// MaxUseInstances bounds the number of <use> instantiations.
	MaxUseInstances = 20000
	// MaxUseDepth bounds nesting of <use> references.
	MaxUseDepth = 32
	// MaxDepth bounds element nesting during rendering.
	MaxDepth = 256
	// MaxRefDepth bounds nesting of paint servers, markers, clip paths,
	// masks and filters referencing each other.
	MaxRefDepth = 12
	// MaxImageDepth bounds SVG-in-SVG image nesting.
	MaxImageDepth = 4
	// MaxOffscreenPixels bounds the total pixels allocated for offscreen
	// buffers (masks, filters, patterns) during one render.
	MaxOffscreenPixels int64 = 1 << 27
	// MaxBufferPixels bounds a single offscreen buffer (filter region,
	// pattern tile, mask).
	MaxBufferPixels = 1 << 24
	// MaxPatternTile bounds a pattern tile side in pixels.
	MaxPatternTile = 4096
)

// UserLanguages are the user's preferred languages for systemLanguage.
var UserLanguages = []string{"en"}

// renderer holds per-call state.
type renderer struct {
	res      resource.Provider
	rs       *style.Resolver
	st       *styler
	doc      *dom.Document
	root     *dom.Node
	fonts    *text.FontDB
	work     int
	uses     int
	pixels   int64
	active   map[*dom.Node]bool
	refDepth int
	imgDepth int
	ids      map[string]*dom.Node
	// ext is the external resource document whose content is being
	// processed (a <use> instance of it): local references resolve in it
	ext        *dom.Document
	screenW    float64
	screenH    float64
	hostScale  float64 // scale of the host transform (CSS px → device px)
	textCache  map[*dom.Node]*textLayout
	pathCache  map[*dom.Node]*pathData
	activeDocs map[*dom.Document]bool
	standalone bool    // apply root group effects (standalone documents)
	aspect     *Aspect // preserveAspectRatio override for the root (SVG images)
	anim       *animSnap
	animCache  map[animKey]string
	animTime   float64 // document time of anim (nested SVG images use it)
	hasTime    bool
	// filterBackdrop samples the canvas backdrop for BackgroundImage
	// while a filtered element renders.
	filterBackdrop func(image.Rectangle) *image.RGBA
}

// ctx is the per-element rendering context.
type ctx struct {
	c        *gfx.Canvas
	ctm      geom.Matrix // user space → device space
	vpW, vpH float64     // nearest viewport size in user units
	depth    int
	useDepth int
	useHost  *dom.Node // outermost <use> when rendering an instance
	ctxPaint *paintCtx // context-fill / context-stroke source
}

// paintCtx is the context element for context-fill/context-stroke.
type paintCtx struct {
	n    *dom.Node
	cs   *css.ComputedStyle
	bbox func() geom.Rect
	cx   *ctx
}

func newRenderer(root *dom.Node, rs *style.Resolver, res resource.Provider) *renderer {
	if res == nil {
		res = defaultProvider()
	}
	if rs == nil && root != nil && root.OwnerDocument != nil {
		// Presentation attributes need a cascade; without a resolver from
		// the caller use one for the document (UA + document sheets).
		rs = style.NewResolver(root.OwnerDocument)
	}
	r := &renderer{
		res:        res,
		rs:         rs,
		root:       root,
		active:     map[*dom.Node]bool{},
		work:       MaxElements,
		textCache:  map[*dom.Node]*textLayout{},
		pathCache:  map[*dom.Node]*pathData{},
		activeDocs: map[*dom.Document]bool{},
		hostScale:  1,
	}
	if root != nil {
		r.doc = root.OwnerDocument
	}
	r.anim = snapshotFor(rs, res)
	if r.anim != nil {
		r.animTime, r.hasTime = r.anim.time, true
	}
	r.st = newStyler(rs)
	r.st.rd = r
	r.fonts = res.Fonts()
	if r.fonts == nil {
		r.fonts = defaultFonts()
	}
	if rs != nil {
		m := rs.Engine.Media()
		r.screenW, r.screenH = m.Width, m.Height
	}
	return r
}

// lookup finds an element by id in the render root's tree.
func (r *renderer) lookup(id string) *dom.Node {
	if id == "" || r.root == nil {
		return nil
	}
	if r.ext != nil {
		return r.ext.GetElementByID(id)
	}
	top := r.root.Root()
	if r.doc != nil && top == r.doc.Root() {
		return r.doc.GetElementByID(id)
	}
	if r.ids == nil {
		r.ids = map[string]*dom.Node{}
		top.Walk(func(x *dom.Node) bool {
			if x.Type == dom.ElementNode {
				if v, ok := r.getAttr(x, "id"); ok && v != "" {
					if _, dup := r.ids[v]; !dup {
						r.ids[v] = x
					}
				}
			}
			return true
		})
	}
	return r.ids[id]
}

// fragmentID extracts the local id of a same-document reference: "#id" or
// "<this document's URL>#id". External references return "".
func (r *renderer) fragmentID(u string) string {
	u = strings.TrimSpace(u)
	i := strings.IndexByte(u, '#')
	if i < 0 {
		return ""
	}
	if i > 0 && r.ext != nil {
		// inside an external document: only references to itself
		extURL := r.ext.URL
		if j := strings.IndexByte(extURL, '#'); j >= 0 {
			extURL = extURL[:j]
		}
		if extURL == "" || u[:i] != extURL {
			return ""
		}
		return unescapeID(u[i+1:])
	}
	if i > 0 {
		docURL := ""
		if r.doc != nil {
			docURL = r.doc.URL
			if base := r.doc.BaseURL(); base != nil {
				b := *base
				b.Fragment = ""
				if u[:i] == b.String() {
					return u[i+1:]
				}
			}
		}
		if j := strings.IndexByte(docURL, '#'); j >= 0 {
			docURL = docURL[:j]
		}
		if u[:i] != docURL {
			return ""
		}
	}
	return unescapeID(u[i+1:])
}

func unescapeID(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// refElement resolves a url(#id) reference to an SVG element.
func (r *renderer) refElement(u string) *dom.Node {
	id := r.fragmentID(u)
	if id == "" {
		return nil
	}
	n := r.lookup(id)
	if n == nil || n.Namespace != dom.NamespaceSVG {
		return nil
	}
	return n
}

// href returns an element's href (SVG 2 plain href wins over xlink:href).
func href(n *dom.Node) (string, bool) {
	if v, ok := n.GetAttributeNS("", "href"); ok {
		return v, true
	}
	if v, ok := n.GetAttributeNS(dom.NamespaceXLink, "href"); ok {
		return v, true
	}
	return "", false
}

// hrefElement resolves an element's href to a same-document SVG element.
func (r *renderer) hrefElement(n *dom.Node) *dom.Node {
	h, ok := r.href(n)
	if !ok {
		return nil
	}
	h = strings.TrimSpace(h)
	if !strings.Contains(h, "#") {
		return nil
	}
	return r.refElement(h)
}

// enter marks a referenced element active (cycle detection); it returns
// false if the element is already being processed or nesting is too deep.
func (r *renderer) enter(n *dom.Node) bool {
	if r.active[n] || r.refDepth >= MaxRefDepth {
		return false
	}
	r.active[n] = true
	r.refDepth++
	return true
}

func (r *renderer) leave(n *dom.Node) {
	delete(r.active, n)
	r.refDepth--
}

// charge consumes element budget.
func (r *renderer) charge(n int) bool {
	if r.work < n {
		r.work = 0
		return false
	}
	r.work -= n
	return true
}

// chargePixels accounts for an offscreen allocation.
func (r *renderer) chargePixels(rc image.Rectangle) bool {
	p := int64(rc.Dx()) * int64(rc.Dy())
	if p <= 0 || p > int64(MaxBufferPixels) || r.pixels+p > MaxOffscreenPixels {
		return false
	}
	r.pixels += p
	return true
}

// lenCtx builds the length context for an element.
func (r *renderer) lenCtx(cx *ctx, cs *css.ComputedStyle) *lenCtx {
	lc := &lenCtx{vpW: cx.vpW, vpH: cx.vpH, screenW: r.screenW, screenH: r.screenH, fontSize: 16, rootFontSize: 16}
	if cs != nil {
		lc.fontSize = cs.FontSize
		lc.rootFontSize = cs.RootFontSize()
	}
	if lc.screenW <= 0 {
		lc.screenW = cx.vpW
	}
	if lc.screenH <= 0 {
		lc.screenH = cx.vpH
	}
	return lc
}

func isSVG(n *dom.Node, local string) bool {
	return n != nil && n.Type == dom.ElementNode && n.Namespace == dom.NamespaceSVG && n.LocalName == local
}

func displayNone(cs *css.ComputedStyle) bool {
	return cs.Display.Outer == css.DisplayOuterNone
}

// conditionsOK evaluates conditional processing attributes.
func conditionsOK(n *dom.Node) bool {
	if v, ok := n.GetAttribute("requiredExtensions"); ok {
		exts := splitList(v)
		if len(exts) == 0 {
			return false
		}
		for _, e := range exts {
			if !supportedExtension(e) {
				return false
			}
		}
	}
	if v, ok := n.GetAttribute("systemLanguage"); ok {
		langs := splitList(v)
		match := false
		for _, l := range langs {
			l = strings.ToLower(strings.TrimSpace(l))
			for _, u := range UserLanguages {
				u = strings.ToLower(u)
				if l == u || strings.HasPrefix(l, u+"-") {
					match = true
				}
			}
		}
		if !match {
			return false
		}
	}
	return true
}

// supportedExtension reports support for requiredExtensions URIs: the
// XHTML namespace once the engine has wired foreignObject rendering.
func supportedExtension(s string) bool {
	return RenderForeignObject != nil && (s == dom.NamespaceHTML || s == "http://www.w3.org/1999/xhtml")
}

// renderChildren renders the element children of n.
func (r *renderer) renderChildren(cx *ctx, n *dom.Node, cs *css.ComputedStyle) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == dom.ElementNode {
			r.renderNode(cx, c, cs)
		}
		if r.work <= 0 {
			return
		}
	}
}

// renderNode renders one element with parent style ps.
func (r *renderer) renderNode(cx *ctx, n *dom.Node, ps *css.ComputedStyle) {
	if n.Namespace != dom.NamespaceSVG || cx.depth >= MaxDepth || !r.charge(1) {
		return
	}
	switch n.LocalName {
	case "g", "a", "svg", "switch", "use", "rect", "circle", "ellipse", "line", "polyline", "polygon", "path", "text", "image", "foreignObject":
	default:
		return
	}
	cs := r.st.compute(n, ps)
	if displayNone(cs) || !conditionsOK(n) {
		return
	}
	sub := *cx
	sub.depth++
	switch n.LocalName {
	case "g", "a":
		r.renderGroup(&sub, n, cs, func(cc *ctx) { r.renderChildren(cc, n, cs) })
	case "switch":
		r.renderGroup(&sub, n, cs, func(cc *ctx) {
			if c := switchChild(n); c != nil {
				r.renderNode(cc, c, cs)
			}
		})
	case "svg":
		r.renderNestedSVG(&sub, n, cs)
	case "use":
		r.renderUse(&sub, n, cs)
	case "text":
		r.renderText(&sub, n, cs)
	case "image":
		r.renderImage(&sub, n, cs)
	case "foreignObject":
		r.renderForeignObject(&sub, n, cs)
	default:
		r.renderShape(&sub, n, cs)
	}
}

// switchChild returns the first direct child of a <switch> whose
// conditions evaluate to true.
func switchChild(n *dom.Node) *dom.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != dom.ElementNode || c.Namespace != dom.NamespaceSVG {
			continue
		}
		switch c.LocalName {
		case "g", "a", "svg", "switch", "use", "rect", "circle", "ellipse", "line", "polyline", "polygon", "path", "text", "image", "foreignObject":
		default:
			continue
		}
		if conditionsOK(c) {
			return c
		}
	}
	return nil
}

// renderGroup renders a container with its transform and effects.
func (r *renderer) renderGroup(cx *ctx, n *dom.Node, cs *css.ComputedStyle, draw func(cc *ctx)) {
	lc := r.lenCtx(cx, cs)
	bb := r.lazyBBox(cx, n, cs)
	m := r.localTransform(n, cs, lc, bb)
	r.paintElement(cx, n, cs, m, bb, draw)
}

// lazyBBox returns a memoized bounding box function for n in its own user
// space (inside its transform).
func (r *renderer) lazyBBox(cx *ctx, n *dom.Node, cs *css.ComputedStyle) func() geom.Rect {
	var done bool
	var b geom.Rect
	vpW, vpH := cx.vpW, cx.vpH
	return func() geom.Rect {
		if !done {
			done = true
			b = r.bboxOf(&ctx{vpW: vpW, vpH: vpH, depth: cx.depth, useDepth: cx.useDepth}, n, cs, bboxFill)
		}
		return b
	}
}

// localTransform computes the element's transform: the CSS transform
// property when set by author CSS, otherwise the transform attribute, with
// transform-origin applied in either case.
func (r *renderer) localTransform(n *dom.Node, cs *css.ComputedStyle, lc *lenCtx, bbox func() geom.Rect) geom.Matrix {
	m := r.transformFrom(n, cs, lc, bbox, "transform")
	// animateMotion's supplemental transform applies on top of the
	// transform attribute (in the parent's user space).
	if mm, ok := r.motion(n); ok {
		m = mm.Mul(m)
		if !matrixFinite(m) {
			return geom.Identity
		}
	}
	return m
}

func (r *renderer) transformFrom(n *dom.Node, cs *css.ComputedStyle, lc *lenCtx, bbox func() geom.Rect, attr string) geom.Matrix {
	var m geom.Matrix
	set := false
	ref := geom.RectXYWH(0, 0, lc.vpW, lc.vpH)
	refFor := func() geom.Rect {
		switch cs.TransformBox {
		case css.TransformBoxFillBox, css.TransformBoxContentBox:
			if bbox != nil {
				return bbox()
			}
		case css.TransformBoxStrokeBox, css.TransformBoxBorderBox:
			if bbox != nil {
				return bbox()
			}
		}
		return ref
	}
	if attr == "transform" && cs != nil {
		if tl := cs.EffectiveTransform(); len(tl) > 0 {
			ref = refFor()
			m = tl.Matrix(ref.W(), ref.H())
			set = true
		}
	}
	if !set {
		s, ok := r.getAttr(n, attr)
		if !ok {
			return geom.Identity
		}
		mm, ok := parseTransform(s)
		if !ok {
			return geom.Identity
		}
		m = mm
		if attr != "transform" {
			return m
		}
		ref = refFor()
	}
	if cs != nil {
		ox := resolveCSS(cs.TransformOrigin.X, &lenCtx{vpW: ref.W(), vpH: ref.H(), fontSize: lc.fontSize, rootFontSize: lc.rootFontSize, screenW: lc.screenW, screenH: lc.screenH}, axisX) + ref.Min.X
		oy := resolveCSS(cs.TransformOrigin.Y, &lenCtx{vpW: ref.W(), vpH: ref.H(), fontSize: lc.fontSize, rootFontSize: lc.rootFontSize, screenW: lc.screenW, screenH: lc.screenH}, axisY) + ref.Min.Y
		if ox != 0 || oy != 0 {
			m = geom.Translate(ox, oy).Mul(m).Mul(geom.Translate(-ox, -oy))
		}
	}
	if !matrixFinite(m) {
		return geom.Identity
	}
	return m
}

// effects describes an element's group effects.
type effects struct {
	opacity float64
	op      gfx.CompositeOp
	clip    *dom.Node       // <clipPath>
	shape   *css.BasicShape // CSS basic shape clip
	mask    *dom.Node       // <mask>
	filters []css.FilterFunc
	hidden  bool // a referenced effect is invalid in a way that hides the element
}

func (r *renderer) effectsOf(n *dom.Node, cs *css.ComputedStyle) effects {
	e := effects{opacity: cs.Opacity, op: blendOp(cs.MixBlendMode)}
	switch cs.ClipPath.Kind {
	case css.ShapeURL:
		if el := r.refElement(cs.ClipPath.URL); isSVG(el, "clipPath") {
			e.clip = el
		}
	case css.ShapeInset, css.ShapeCircle, css.ShapeEllipse, css.ShapePolygon, css.ShapePath:
		s := cs.ClipPath
		e.shape = &s
	}
	if mu := maskURL(n, cs); mu != "" {
		if el := r.refElement(mu); isSVG(el, "mask") {
			e.mask = el
		}
	}
	if len(cs.Filter) > 0 {
		e.filters = cs.Filter
		for _, f := range cs.Filter {
			if f.Kind == css.FilterURL {
				if el := r.refElement(f.URL); !isSVG(el, "filter") {
					// A reference to a missing/non-filter element disables
					// rendering of the element (Filter Effects 1 §7).
					e.hidden = true
				}
			}
		}
	}
	return e
}

// maskURL returns the element's mask reference: the first url() layer of
// mask-image (set by the mask/mask-image properties or the mask
// presentation attribute, which the styler maps to the mask shorthand).
func maskURL(n *dom.Node, cs *css.ComputedStyle) string {
	for _, im := range cs.MaskImage {
		if u, ok := im.(*css.URLImage); ok {
			return u.URL
		}
	}
	return ""
}

func blendOp(b css.BlendMode) gfx.CompositeOp {
	switch b {
	case css.BlendModeMultiply:
		return gfx.Multiply
	case css.BlendModeScreen:
		return gfx.Screen
	case css.BlendModeOverlay:
		return gfx.Overlay
	case css.BlendModeDarken:
		return gfx.Darken
	case css.BlendModeLighten:
		return gfx.Lighten
	case css.BlendModeColorDodge:
		return gfx.ColorDodge
	case css.BlendModeColorBurn:
		return gfx.ColorBurn
	case css.BlendModeHardLight:
		return gfx.HardLight
	case css.BlendModeSoftLight:
		return gfx.SoftLight
	case css.BlendModeDifference:
		return gfx.Difference
	case css.BlendModeExclusion:
		return gfx.Exclusion
	case css.BlendModeHue:
		return gfx.Hue
	case css.BlendModeSaturation:
		return gfx.Saturation
	case css.BlendModeColor:
		return gfx.Color
	case css.BlendModeLuminosity:
		return gfx.Luminosity
	case css.BlendModePlusLighter:
		return gfx.Lighter
	}
	return gfx.SourceOver
}

// paintElement applies the local transform and group effects (filter,
// clip-path, mask, opacity, mix-blend-mode) around draw.
func (r *renderer) paintElement(cx *ctx, n *dom.Node, cs *css.ComputedStyle, local geom.Matrix, bbox func() geom.Rect, draw func(cc *ctx)) {
	m := cx.ctm.Mul(local)
	if !invertible(m) {
		return
	}
	cc := *cx
	cc.ctm = m
	e := r.effectsOf(n, cs)
	if e.hidden || e.opacity <= 0 {
		return
	}
	needLayer := e.opacity < 1 || e.op != gfx.SourceOver
	if e.clip == nil && e.shape == nil && e.mask == nil && len(e.filters) == 0 && !needLayer {
		draw(&cc)
		return
	}
	c := cc.c
	c.Save()
	defer c.Restore()
	var maskA *image.Alpha
	if e.clip != nil || e.shape != nil {
		a, ok := r.applyClip(&cc, n, e, bbox)
		if !ok {
			return
		}
		maskA = a
	}
	if e.mask != nil {
		a := r.renderMask(&cc, e.mask, bbox)
		if a == nil {
			return
		}
		maskA = mulAlpha(maskA, a)
	}
	layered := false
	if maskA != nil || needLayer {
		c.PushLayerWith(gfx.LayerOptions{Opacity: e.opacity, Op: e.op, Mask: maskA})
		layered = true
	}
	if len(e.filters) > 0 {
		r.drawFiltered(&cc, n, cs, e.filters, bbox, draw)
	} else {
		draw(&cc)
	}
	if layered {
		c.PopLayer()
	}
}

// mulAlpha multiplies two device-space masks (nil means fully opaque).
func mulAlpha(a, b *image.Alpha) *image.Alpha {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	rc := a.Rect.Intersect(b.Rect)
	out := image.NewAlpha(rc)
	for y := rc.Min.Y; y < rc.Max.Y; y++ {
		ia := a.PixOffset(rc.Min.X, y)
		ib := b.PixOffset(rc.Min.X, y)
		io := out.PixOffset(rc.Min.X, y)
		for x := 0; x < rc.Dx(); x++ {
			out.Pix[io+x] = uint8((uint32(a.Pix[ia+x])*uint32(b.Pix[ib+x]) + 127) / 255)
		}
	}
	return out
}

// renderNestedSVG renders an inner <svg> element (a new viewport).
func (r *renderer) renderNestedSVG(cx *ctx, n *dom.Node, cs *css.ComputedStyle) {
	lc := r.lenCtx(cx, cs)
	x := resolveCSS(cs.X, lc, axisX)
	y := resolveCSS(cs.Y, lc, axisY)
	w, h := lc.vpW, lc.vpH
	if !cs.Width.IsAuto() {
		w = resolveCSS(cs.Width, lc, axisX)
	}
	if !cs.Height.IsAuto() {
		h = resolveCSS(cs.Height, lc, axisY)
	}
	r.renderViewport(cx, n, cs, geom.RectXYWH(x, y, w, h), nil)
}

// renderViewport renders the children of an svg/symbol element into the
// viewport vp (user units of the parent). extra is applied before the
// element's transform (used for <use> x/y).
func (r *renderer) renderViewport(cx *ctx, n *dom.Node, cs *css.ComputedStyle, vp geom.Rect, extra *geom.Matrix) {
	if vp.W() <= 0 || vp.H() <= 0 {
		return
	}
	vbs, _ := r.getAttr(n, "viewBox")
	vb, vbState := parseViewBox(vbs)
	if vbState == vbDisabled {
		return
	}
	lc := r.lenCtx(cx, cs)
	bb := func() geom.Rect { return vp }
	local := r.localTransform(n, cs, lc, bb)
	if extra != nil {
		local = extra.Mul(local)
	}
	inner := geom.Translate(vp.Min.X, vp.Min.Y)
	vpW, vpH := vp.W(), vp.H()
	if vbState == vbValid {
		par, _ := r.getAttr(n, "preserveAspectRatio")
		inner = ViewBoxTransform(vb, ParseAspect(par), vp)
		vpW, vpH = vb.W(), vb.H()
	}
	clip := cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowAuto
	r.paintElement(cx, n, cs, local, bb, func(cc *ctx) {
		cc.c.Save()
		if clip {
			cc.c.SetTransform(cc.ctm)
			cc.c.ClipRect(vp)
		}
		sub := *cc
		sub.ctm = cc.ctm.Mul(inner)
		sub.vpW, sub.vpH = vpW, vpH
		if invertible(sub.ctm) {
			r.renderChildren(&sub, n, cs)
		}
		cc.c.Restore()
	})
}

// renderUse renders a <use> element instance.
func (r *renderer) renderUse(cx *ctx, n *dom.Node, cs *css.ComputedStyle) {
	target := r.useTarget(n)
	if target == nil || cx.useDepth >= MaxUseDepth || r.uses >= MaxUseInstances {
		return
	}
	if target == n || target.Contains(n) || r.active[target] {
		return // cycle
	}
	r.uses++
	lc := r.lenCtx(cx, cs)
	x := attrLength(r.av(n), "x", Length{}).resolve(lc, axisX)
	y := attrLength(r.av(n), "y", Length{}).resolve(lc, axisY)
	bb := r.lazyBBox(cx, n, cs)
	local := r.localTransform(n, cs, lc, bb).Mul(geom.Translate(x, y))
	// The target is marked active only while its instance renders: the
	// effects set up by paintElement (filter regions, obb clips) need the
	// use element's bounding box, which walks into the target.
	r.paintElement(cx, n, cs, local, bb, func(cc *ctx) {
		r.active[target] = true
		defer delete(r.active, target)
		defer r.enterDoc(target)()
		sub := *cc
		sub.useDepth++
		if sub.useHost == nil {
			sub.useHost = n
		}
		sub.ctxPaint = &paintCtx{n: n, cs: cs, bbox: bb, cx: cc}
		r.renderInstance(&sub, n, target, cs)
	})
}

// renderInstance renders the element referenced by a <use>.
func (r *renderer) renderInstance(cx *ctx, use, target *dom.Node, useCS *css.ComputedStyle) {
	if target.Namespace != dom.NamespaceSVG || !r.charge(1) {
		return
	}
	switch target.LocalName {
	case "symbol", "svg":
		tcs := r.st.compute(target, useCS)
		if target.LocalName == "svg" && displayNone(tcs) {
			return
		}
		if !conditionsOK(target) {
			return
		}
		lc := r.lenCtx(cx, tcs)
		w, h := Length{V: 100, U: uPct}, Length{V: 100, U: uPct}
		if target.LocalName == "svg" {
			if !tcs.Width.IsAuto() {
				w = Length{V: resolveCSS(tcs.Width, lc, axisX)}
			}
			if !tcs.Height.IsAuto() {
				h = Length{V: resolveCSS(tcs.Height, lc, axisY)}
			}
		} else {
			w = attrLength(r.av(target), "width", w)
			h = attrLength(r.av(target), "height", h)
		}
		if s, ok := r.getAttr(use, "width"); ok {
			if l, ok := parseLength(s); ok {
				w = l
			}
		}
		if s, ok := r.getAttr(use, "height"); ok {
			if l, ok := parseLength(s); ok {
				h = l
			}
		}
		var vx, vy float64
		if target.LocalName == "svg" {
			vx = resolveCSS(tcs.X, lc, axisX)
			vy = resolveCSS(tcs.Y, lc, axisY)
		} else {
			vx = attrLength(r.av(target), "x", Length{}).resolve(lc, axisX)
			vy = attrLength(r.av(target), "y", Length{}).resolve(lc, axisY)
		}
		vp := geom.RectXYWH(vx, vy, w.resolve(lc, axisX), h.resolve(lc, axisY))
		r.renderViewport(cx, target, tcs, vp, nil)
	default:
		r.renderNode(cx, target, useCS)
	}
}

// strokeWidthPx resolves stroke-width to user units.
func (r *renderer) strokeWidth(cx *ctx, cs *css.ComputedStyle) float64 {
	return resolveCSS(cs.StrokeWidth, r.lenCtx(cx, cs), axisOther)
}

// deviceBounds converts the canvas clip box to an image rectangle.
func deviceBounds(c *gfx.Canvas) image.Rectangle {
	b := c.ClipBounds()
	return image.Rect(int(math.Floor(b.Min.X)), int(math.Floor(b.Min.Y)), int(math.Ceil(b.Max.X)), int(math.Ceil(b.Max.Y)))
}
