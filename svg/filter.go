package svg

import (
	"image"
	"image/color"
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/internal/geom"
)

// fimg is a filter result: an image (Bounds = its subregion in filter
// pixel space) tagged with its color space.
type fimg struct {
	img    *image.RGBA
	linear bool
	alt    *image.RGBA // cached conversion to the opposite color space
}

// fspace maps filter user space to filter pixel space: an axis-aligned
// scale+translate (u → (u.x*kx+tx, u.y*ky+ty)).
type fspace struct {
	kx, ky, tx, ty float64
}

func (s fspace) m() geom.Matrix { return geom.Matrix{A: s.kx, D: s.ky, E: s.tx, F: s.ty} }

func (s fspace) rect(r geom.Rect) image.Rectangle {
	d := s.m().TransformRect(r)
	return image.Rect(int(floorF(d.Min.X+1e-6)), int(floorF(d.Min.Y+1e-6)), int(ceilF(d.Max.X-1e-6)), int(ceilF(d.Max.Y-1e-6)))
}

func floorF(v float64) float64 { return math.Floor(clampCoord(v)) }
func ceilF(v float64) float64  { return math.Ceil(clampCoord(v)) }

// drawFiltered renders draw through the element's filter list and
// composites the result onto cx.c.
func (r *renderer) drawFiltered(cx *ctx, n *dom.Node, cs *css.ComputedStyle, filters []css.FilterFunc, bbox func() geom.Rect, draw func(cc *ctx)) {
	if !r.charge(10) {
		return
	}
	ctm := cx.ctm
	direct := ctm.B == 0 && ctm.C == 0
	var sp fspace
	var toDevice geom.Matrix
	if direct {
		sp = fspace{kx: ctm.A, ky: ctm.D, tx: ctm.E, ty: ctm.F}
		toDevice = geom.Identity
	} else {
		sx := math.Hypot(ctm.A, ctm.B)
		sy := math.Hypot(ctm.C, ctm.D)
		sp = fspace{kx: sx, ky: sy}
		toDevice = ctm.Mul(geom.Scale(1/sx, 1/sy))
	}
	// Device clip bounds mapped into filter space bound the work area.
	clip := deviceBounds(cx.c)
	var limit image.Rectangle
	if direct {
		limit = clip
	} else if inv, ok := toDevice.Invert(); ok {
		cb := inv.TransformRect(geom.Rect{Min: geom.Pt(float64(clip.Min.X), float64(clip.Min.Y)), Max: geom.Pt(float64(clip.Max.X), float64(clip.Max.Y))})
		limit = image.Rect(int(floorF(cb.Min.X)), int(floorF(cb.Min.Y)), int(ceilF(cb.Max.X)), int(ceilF(cb.Max.Y)))
	} else {
		return
	}
	const pad = 256
	limit = limit.Inset(-pad)

	// Overall filter region: the first url() filter's region, otherwise
	// the bbox expanded for the shorthand functions.
	var region geom.Rect
	haveRegion := false
	for _, f := range filters {
		if f.Kind == css.FilterURL {
			el := r.refElement(f.URL)
			if el == nil {
				return
			}
			fr, ok := r.filterRegion(cx, el, bbox)
			if !ok {
				return
			}
			region = fr
			haveRegion = true
			break
		}
	}
	if !haveRegion {
		b := r.bboxOf(&ctx{vpW: cx.vpW, vpH: cx.vpH, depth: cx.depth}, n, cs, bboxStroke)
		grow := 0.0
		for _, f := range filters {
			switch f.Kind {
			case css.FilterBlur:
				grow += 3 * f.Amount
			case css.FilterDropShadow:
				grow += 3*f.Shadow.Blur + math.Abs(f.Shadow.OffsetX) + math.Abs(f.Shadow.OffsetY)
			}
		}
		region = b.Inset(-grow, -grow, -grow, -grow)
	}
	R := sp.rect(region).Intersect(limit)
	if R.Empty() {
		return
	}
	// Lower the resolution of huge regions.
	for int64(R.Dx())*int64(R.Dy()) > int64(MaxBufferPixels) {
		sp.kx /= 2
		sp.ky /= 2
		sp.tx /= 2
		sp.ty /= 2
		toDevice = toDevice.Mul(geom.Scale(2, 2))
		direct = false
		R = sp.rect(region)
		lim := image.Rect(limit.Min.X/2, limit.Min.Y/2, limit.Max.X/2+1, limit.Max.Y/2+1)
		limit = lim
		R = R.Intersect(limit)
		if R.Empty() {
			return
		}
	}
	if !r.chargePixels(R) {
		return
	}
	// BackgroundImage: the backdrop already painted on the current target
	// (the nearest group/layer), resampled into filter space on demand.
	target := cx.c.Target()
	bgDirect, bgToDevice := direct, toDevice
	prevBackdrop := r.filterBackdrop
	r.filterBackdrop = func(rc image.Rectangle) *image.RGBA {
		out := image.NewRGBA(rc)
		if target == nil || rc.Empty() {
			return out
		}
		if bgDirect {
			tb := target.Bounds().Intersect(rc)
			for y := tb.Min.Y; y < tb.Max.Y; y++ {
				copy(out.Pix[out.PixOffset(tb.Min.X, y):out.PixOffset(tb.Max.X, y)], target.Pix[target.PixOffset(tb.Min.X, y):target.PixOffset(tb.Max.X, y)])
			}
			return out
		}
		inv, ok := bgToDevice.Invert()
		if !ok {
			return out
		}
		oc := gfx.NewCanvas(out)
		oc.SetTransform(inv)
		tb := target.Bounds()
		tr := geom.Rect{Min: geom.Pt(float64(tb.Min.X), float64(tb.Min.Y)), Max: geom.Pt(float64(tb.Max.X), float64(tb.Max.Y))}
		oc.DrawImage(target, tr, tr, true)
		return out
	}
	defer func() { r.filterBackdrop = prevBackdrop }()
	src := image.NewRGBA(R)
	sc := gfx.NewCanvas(src)
	sub := *cx
	sub.c = sc
	sub.ctm = sp.m()
	draw(&sub)

	cur := &fimg{img: src}
	for i, f := range filters {
		if i >= 32 {
			break
		}
		if f.Kind == css.FilterURL {
			el := r.refElement(f.URL)
			if el == nil {
				return
			}
			res := r.applyFilterElement(cx, n, cs, el, bbox, sp, R, cur)
			if res == nil {
				return
			}
			cur = res
		} else {
			if !r.charge(10) || !r.chargePixels(R) {
				break
			}
			cur = applyFilterFunc(f, sp, R, cur)
		}
		if cur == nil || cur.img == nil {
			return
		}
	}
	out := cur.img
	if cur.linear {
		out = filter.Copy(out, out.Bounds())
		filter.ToSRGB(out)
	}
	ob := out.Bounds()
	if ob.Empty() {
		return
	}
	rect := geom.Rect{Min: geom.Pt(float64(ob.Min.X), float64(ob.Min.Y)), Max: geom.Pt(float64(ob.Max.X), float64(ob.Max.Y))}
	cx.c.SetTransform(toDevice)
	cx.c.DrawImage(out, rect, rect, !direct)
}

// filterRegion returns the filter region in the element's user space.
func (r *renderer) filterRegion(cx *ctx, el *dom.Node, bbox func() geom.Rect) (geom.Rect, bool) {
	chain := r.filterChain(el)
	fcs := r.st.styleOf(el)
	lc := r.lenCtx(cx, fcs)
	units, _ := r.chainAttr(chain, "filterUnits")
	obb := strings.TrimSpace(units) != "userSpaceOnUse"
	get := func(name string, def Length, ax axis) float64 {
		l := def
		if s, ok := r.chainAttr(chain, name); ok {
			if v, ok := parseLength(s); ok {
				l = v
			}
		}
		if obb {
			return l.fraction(lc)
		}
		return l.resolve(lc, ax)
	}
	x := get("x", Length{V: -10, U: uPct}, axisX)
	y := get("y", Length{V: -10, U: uPct}, axisY)
	w := get("width", Length{V: 120, U: uPct}, axisX)
	h := get("height", Length{V: 120, U: uPct}, axisY)
	if obb {
		b := bbox()
		if b.W() <= 0 || b.H() <= 0 {
			return geom.Rect{}, false
		}
		x, y, w, h = b.Min.X+x*b.W(), b.Min.Y+y*b.H(), w*b.W(), h*b.H()
	}
	if !(w > 0 && h > 0) {
		return geom.Rect{}, false
	}
	return geom.RectXYWH(x, y, w, h), true
}

func (r *renderer) filterChain(el *dom.Node) []*dom.Node {
	var out []*dom.Node
	for _, e := range r.hrefChain(el) {
		if e.LocalName == "filter" {
			out = append(out, e)
		}
	}
	return out
}

// applyFilterFunc applies a CSS filter shorthand function.
func applyFilterFunc(f css.FilterFunc, sp fspace, R image.Rectangle, in *fimg) *fimg {
	src := in.img
	if in.linear {
		src = filter.Copy(src, src.Bounds())
		filter.ToSRGB(src)
	}
	ks := math.Sqrt(math.Abs(sp.kx * sp.ky))
	var out *image.RGBA
	switch f.Kind {
	case css.FilterBlur:
		out = filter.GaussianBlur(src, R, f.Amount*math.Abs(sp.kx), f.Amount*math.Abs(sp.ky), filter.EdgeNone)
	case css.FilterDropShadow:
		c := f.Shadow.Color
		out = filter.DropShadow(src, R, f.Shadow.OffsetX*sp.kx, f.Shadow.OffsetY*sp.ky, f.Shadow.Blur*ks/2, color.NRGBA{c.R, c.G, c.B, c.A})
	case css.FilterBrightness:
		out = filter.ColorMatrix(src, R, filter.Brightness(f.Amount))
	case css.FilterContrast:
		out = filter.ColorMatrix(src, R, filter.Contrast(f.Amount))
	case css.FilterGrayscale:
		out = filter.ColorMatrix(src, R, filter.Grayscale(f.Amount))
	case css.FilterHueRotate:
		out = filter.ColorMatrix(src, R, filter.HueRotate(f.Amount))
	case css.FilterInvert:
		out = filter.ColorMatrix(src, R, filter.Invert(f.Amount))
	case css.FilterOpacity:
		out = filter.ColorMatrix(src, R, filter.Opacity(f.Amount))
	case css.FilterSaturate:
		out = filter.ColorMatrix(src, R, filter.Saturate(f.Amount))
	case css.FilterSepia:
		out = filter.ColorMatrix(src, R, filter.Sepia(f.Amount))
	default:
		return in
	}
	return &fimg{img: out}
}

// primitive context
type fctx struct {
	r        *renderer
	cx       *ctx
	n        *dom.Node
	cs       *css.ComputedStyle
	bbox     geom.Rect
	sp       fspace
	region   image.Rectangle // filter region in pixels
	regionU  geom.Rect       // filter region in user units
	obb      bool            // primitiveUnits = objectBoundingBox
	source   *fimg
	alpha    *fimg
	results  map[string]*fimg
	bboxFn   func() geom.Rect
	last     *fimg
	lastRect image.Rectangle
	backdrop func(image.Rectangle) *image.RGBA
	bg       *fimg
	bgAlpha  *fimg
	paints   [2]*fimg
}

// paintInput returns the FillPaint/StrokePaint input: the filter region
// filled with the element's fill or stroke paint (SVG 1.1 §15.7.2).
func (fc *fctx) paintInput(stroke bool) *fimg {
	k := 0
	if stroke {
		k = 1
	}
	if fc.paints[k] != nil {
		return fc.paints[k]
	}
	if fc.cs == nil || !fc.r.chargePixels(fc.region) {
		out := &fimg{img: image.NewRGBA(image.Rectangle{})}
		fc.paints[k] = out
		return out
	}
	img := image.NewRGBA(fc.region)
	out := &fimg{img: img}
	fc.paints[k] = out
	p, op := fc.cs.Fill, fc.cs.FillOpacity
	if stroke {
		p, op = fc.cs.Stroke, fc.cs.StrokeOpacity
	}
	bb := fc.bbox
	if bb.Empty() && fc.bboxFn != nil {
		bb = fc.bboxFn()
	}
	paint, ok := fc.r.resolvePaint(fc.cx, fc.n, p, op, func() geom.Rect { return bb }, stroke)
	if !ok {
		return out
	}
	c := gfx.NewCanvas(img)
	c.SetTransform(fc.sp.m())
	c.FillRect(fc.regionU, paint)
	return out
}

func (fc *fctx) getInput(name string) *fimg {
	switch strings.TrimSpace(name) {
	case "", "\x00":
		if fc.last != nil {
			return fc.last
		}
		return fc.source
	case "SourceGraphic":
		return fc.source
	case "SourceAlpha":
		if fc.alpha == nil {
			fc.alpha = &fimg{img: alphaOnly(fc.source.img)}
		}
		return fc.alpha
	case "BackgroundImage", "BackgroundAlpha":
		if fc.bg == nil {
			var img *image.RGBA
			if fc.backdrop != nil && fc.r.chargePixels(fc.region) {
				img = fc.backdrop(fc.region)
			} else {
				img = image.NewRGBA(image.Rectangle{})
			}
			fc.bg = &fimg{img: img}
		}
		if strings.TrimSpace(name) == "BackgroundAlpha" {
			if fc.bgAlpha == nil {
				if fc.r.chargePixels(fc.bg.img.Bounds()) {
					fc.bgAlpha = &fimg{img: alphaOnly(fc.bg.img)}
				} else {
					fc.bgAlpha = &fimg{img: image.NewRGBA(image.Rectangle{})}
				}
			}
			return fc.bgAlpha
		}
		return fc.bg
	case "FillPaint", "StrokePaint":
		return fc.paintInput(strings.TrimSpace(name) == "StrokePaint")
	}
	if v, ok := fc.results[strings.TrimSpace(name)]; ok {
		return v
	}
	if fc.last != nil {
		return fc.last
	}
	return fc.source
}

func alphaOnly(src *image.RGBA) *image.RGBA {
	out := image.NewRGBA(src.Bounds())
	for i := 3; i < len(src.Pix); i += 4 {
		out.Pix[i] = src.Pix[i]
	}
	return out
}

// toSpace returns in converted to the requested color space (cached on in).
func toSpace(in *fimg, linear bool) *image.RGBA {
	if in == nil || in.img == nil {
		return nil
	}
	if in.linear == linear {
		return in.img
	}
	if in.alt != nil {
		return in.alt
	}
	c := filter.Copy(in.img, in.img.Bounds())
	if linear {
		filter.ToLinearRGB(c)
	} else {
		filter.ToSRGB(c)
	}
	in.alt = c
	return c
}

// num converts a primitive number in the x/y direction to pixels.
func (fc *fctx) px(v float64, ax axis) float64 {
	switch ax {
	case axisX:
		if fc.obb {
			v *= fc.bbox.W()
		}
		return v * fc.sp.kx
	case axisY:
		if fc.obb {
			v *= fc.bbox.H()
		}
		return v * fc.sp.ky
	}
	if fc.obb {
		v *= math.Sqrt((fc.bbox.W()*fc.bbox.W() + fc.bbox.H()*fc.bbox.H()) / 2)
	}
	return v * math.Sqrt(math.Abs(fc.sp.kx*fc.sp.ky))
}

// applyFilterElement runs the primitives of a <filter>.
func (r *renderer) applyFilterElement(cx *ctx, n *dom.Node, cs *css.ComputedStyle, el *dom.Node, bbox func() geom.Rect, sp fspace, R image.Rectangle, in *fimg) *fimg {
	if !r.enter(el) {
		return nil
	}
	defer r.leave(el)
	chain := r.filterChain(el)
	region, ok := r.filterRegion(cx, el, bbox)
	if !ok {
		return nil
	}
	pr := sp.rect(region).Intersect(R)
	if pr.Empty() {
		return nil
	}
	pu, _ := r.chainAttr(chain, "primitiveUnits")
	fc := &fctx{r: r, cx: cx, n: n, cs: cs, sp: sp, region: pr, regionU: region, obb: strings.TrimSpace(pu) == "objectBoundingBox", results: map[string]*fimg{}, backdrop: r.filterBackdrop, bboxFn: bbox}
	if fc.obb {
		fc.bbox = bbox()
	}
	// Clip the source to the filter region.
	src := in.img
	if !src.Bounds().Eq(pr) {
		src = filter.Copy(toSpace(in, false), pr)
		fc.source = &fimg{img: src}
	} else {
		fc.source = &fimg{img: toSpace(in, false)}
	}
	var prims *dom.Node
	for _, e := range chain {
		if e.FirstElementChild() != nil {
			prims = e
			break
		}
	}
	if prims == nil {
		// No primitives: the element is not rendered (transparent result).
		return &fimg{img: image.NewRGBA(image.Rectangle{})}
	}
	count := 0
	for c := prims.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != dom.ElementNode || c.Namespace != dom.NamespaceSVG || !strings.HasPrefix(c.LocalName, "fe") {
			continue
		}
		count++
		if count > 200 || !r.charge(10) {
			break
		}
		pcs := r.st.styleOf(c)
		linear := pcs.ColorInterpolationFilters != css.ColorInterpolationSRGB
		sub, inputsRect := fc.subregion(c, pcs)
		if sub.Empty() {
			sub = image.Rectangle{}
		}
		if !r.chargePixels(pr) {
			break
		}
		res := fc.primitive(c, pcs, sub, linear, inputsRect)
		if res == nil {
			continue
		}
		if res.img != nil && !res.img.Bounds().Eq(sub) && !sub.Empty() {
			res.img = filter.Copy(res.img, sub)
		}
		fc.last = res
		fc.lastRect = sub
		if name, ok := r.getAttr(c, "result"); ok && strings.TrimSpace(name) != "" {
			fc.results[strings.TrimSpace(name)] = res
		}
	}
	if fc.last == nil {
		return &fimg{img: image.NewRGBA(image.Rectangle{})}
	}
	return fc.last
}

// subregion computes a primitive's subregion in pixels (clipped to the
// filter region). inputsRect is the default (union of input subregions).
func (fc *fctx) subregion(c *dom.Node, pcs *css.ComputedStyle) (image.Rectangle, image.Rectangle) {
	// Default: union of the subregions of referenced inputs, or the
	// filter region for standard inputs / no inputs.
	def := fc.region
	switch c.LocalName {
	case "feFlood", "feImage", "feTurbulence", "feTile":
		// No inputs, or feTile (which replicates its input): the default
		// subregion is the filter region (Filter Effects 1 §9.3).
		def = fc.region
	default:
		var u image.Rectangle
		first := true
		std := false
		for _, a := range []string{"in", "in2"} {
			if a == "in2" && !needsIn2(c.LocalName) {
				continue
			}
			v, _ := fc.r.getAttr(c, a)
			v = strings.TrimSpace(v)
			var rc image.Rectangle
			switch v {
			case "SourceGraphic", "SourceAlpha", "BackgroundImage", "BackgroundAlpha", "FillPaint", "StrokePaint":
				std = true
				continue
			case "":
				if fc.last == nil {
					std = true
					continue
				}
				rc = fc.lastRect
			default:
				if res, ok := fc.results[v]; ok && res.img != nil {
					rc = res.img.Bounds()
				} else if fc.last != nil {
					rc = fc.lastRect
				} else {
					std = true
					continue
				}
			}
			if first {
				u, first = rc, false
			} else {
				u = u.Union(rc)
			}
		}
		if c.LocalName == "feMerge" {
			nNodes := 0
			for m := c.FirstChild; m != nil; m = m.NextSibling {
				if !isSVG(m, "feMergeNode") {
					continue
				}
				nNodes++
				if nNodes > 64 || !fc.r.charge(1) {
					break
				}
				v, _ := fc.r.getAttr(m, "in")
				v = strings.TrimSpace(v)
				if res, ok := fc.results[v]; ok && res.img != nil {
					if first {
						u, first = res.img.Bounds(), false
					} else {
						u = u.Union(res.img.Bounds())
					}
				} else {
					std = true
				}
			}
		}
		if !first && !std {
			def = u
		}
	}
	lc := fc.r.lenCtx(fc.cx, pcs)
	defU := fc.regionU
	// Explicit attributes override per component.
	x0, y0, x1, y1 := float64(def.Min.X), float64(def.Min.Y), float64(def.Max.X), float64(def.Max.Y)
	userX := func(name string, ax axis) (float64, bool) {
		s, ok := fc.r.getAttr(c, name)
		if !ok {
			return 0, false
		}
		l, ok := parseLength(s)
		if !ok {
			return 0, false
		}
		if fc.obb {
			f := l.fraction(lc)
			if ax == axisX {
				return fc.bbox.Min.X + f*fc.bbox.W(), true
			}
			return fc.bbox.Min.Y + f*fc.bbox.H(), true
		}
		return l.resolve(lc, ax), true
	}
	userLen := func(name string, ax axis) (float64, bool) {
		s, ok := fc.r.getAttr(c, name)
		if !ok {
			return 0, false
		}
		l, ok := parseLength(s)
		if !ok {
			return 0, false
		}
		if fc.obb {
			f := l.fraction(lc)
			if ax == axisX {
				return f * fc.bbox.W(), true
			}
			return f * fc.bbox.H(), true
		}
		return l.resolve(lc, ax), true
	}
	_ = defU
	sp := fc.sp
	if x, ok := userX("x", axisX); ok {
		x0 = x*sp.kx + sp.tx
		if w, ok := userLen("width", axisX); ok {
			x1 = x0 + w*sp.kx
		}
	} else if w, ok := userLen("width", axisX); ok {
		x1 = x0 + w*sp.kx
	}
	if y, ok := userX("y", axisY); ok {
		y0 = y*sp.ky + sp.ty
		if h, ok := userLen("height", axisY); ok {
			y1 = y0 + h*sp.ky
		}
	} else if h, ok := userLen("height", axisY); ok {
		y1 = y0 + h*sp.ky
	}
	if x1 < x0 {
		x0, x1 = x1, x0
	}
	if y1 < y0 {
		y0, y1 = y1, y0
	}
	rc := image.Rect(int(math.Round(clampCoord(x0))), int(math.Round(clampCoord(y0))), int(math.Round(clampCoord(x1))), int(math.Round(clampCoord(y1))))
	return rc.Intersect(fc.region), def
}

func needsIn2(name string) bool {
	switch name {
	case "feComposite", "feBlend", "feDisplacementMap":
		return true
	}
	return false
}

// attrGetter reads (possibly animated) attributes.
type attrGetter interface {
	GetAttribute(string) (string, bool)
}

func attrNum(n attrGetter, name string, def float64) float64 {
	if s, ok := n.GetAttribute(name); ok {
		if v, ok := parseNumber(s); ok {
			return v
		}
	}
	return def
}

func nrgba(c css.Color, opacity float64) color.NRGBA {
	return color.NRGBA{c.R, c.G, c.B, uint8(float64(c.A)*clamp01(opacity) + 0.5)}
}

// linearColor converts a straight sRGB color to linearRGB.
func linearColor(c color.NRGBA) color.NRGBA {
	f := func(v uint8) uint8 {
		x := float64(v) / 255
		if x <= 0.04045 {
			x /= 12.92
		} else {
			x = math.Pow((x+0.055)/1.055, 2.4)
		}
		return uint8(x*255 + 0.5)
	}
	return color.NRGBA{f(c.R), f(c.G), f(c.B), c.A}
}

// primitive evaluates one filter primitive.
func (fc *fctx) primitive(c *dom.Node, pcs *css.ComputedStyle, sub image.Rectangle, linear bool, inputsRect image.Rectangle) *fimg {
	inAttr, hasIn := fc.r.getAttr(c, "in")
	if !hasIn {
		inAttr = ""
	}
	in := func() *image.RGBA { return toSpace(fc.getInput(inAttr), linear) }
	in2 := func() *image.RGBA {
		v, ok := fc.r.getAttr(c, "in2")
		if !ok {
			v = ""
		}
		return toSpace(fc.getInput(v), linear)
	}
	out := func(img *image.RGBA) *fimg { return &fimg{img: img, linear: linear} }
	edge := func(def filter.EdgeMode) filter.EdgeMode {
		switch v, _ := fc.r.getAttr(c, "edgeMode"); strings.TrimSpace(v) {
		case "duplicate":
			return filter.EdgeDuplicate
		case "wrap":
			return filter.EdgeWrap
		case "none":
			return filter.EdgeNone
		}
		return def
	}
	switch c.LocalName {
	case "feGaussianBlur":
		sx, sy := 0.0, 0.0
		if s, ok := fc.r.getAttr(c, "stdDeviation"); ok {
			a, b, ok := parseNumberOptionalNumber(s)
			if ok && a >= 0 && b >= 0 {
				sx, sy = a, b
			}
		}
		sx = math.Abs(fc.px(sx, axisX))
		sy = math.Abs(fc.px(sy, axisY))
		if sx == 0 && sy == 0 {
			// Filter Effects 1: a zero deviation disables the effect —
			// result is transparent black per SVG 1.1 / browsers.
			return out(image.NewRGBA(sub))
		}
		return out(filter.GaussianBlur(in(), sub, sx, sy, edge(filter.EdgeNone)))
	case "feOffset":
		dx := fc.px(attrNum(fc.r.av(c), "dx", 0), axisX)
		dy := fc.px(attrNum(fc.r.av(c), "dy", 0), axisY)
		return out(filter.Offset(in(), sub, dx, dy))
	case "feFlood":
		col := nrgba(pcs.FloodColor, pcs.FloodOpacity)
		if linear {
			col = linearColor(col)
		}
		return out(filter.Flood(sub, col, 1))
	case "feDropShadow":
		dx := fc.px(attrNum(fc.r.av(c), "dx", 2), axisX)
		dy := fc.px(attrNum(fc.r.av(c), "dy", 2), axisY)
		sx, sy := 2.0, 2.0
		if s, ok := fc.r.getAttr(c, "stdDeviation"); ok {
			if a, b, ok := parseNumberOptionalNumber(s); ok && a >= 0 && b >= 0 {
				sx, sy = a, b
			}
		}
		std := math.Sqrt(math.Abs(fc.px(sx, axisX) * fc.px(sy, axisY)))
		col := nrgba(pcs.FloodColor, pcs.FloodOpacity)
		if linear {
			col = linearColor(col)
		}
		return out(filter.DropShadow(in(), sub, dx, dy, std, col))
	case "feColorMatrix":
		typ, _ := fc.r.getAttr(c, "type")
		vals, _ := fc.r.getAttr(c, "values")
		nums, ok := parseNumberList(vals)
		m := filter.IdentityMatrix
		switch strings.TrimSpace(typ) {
		case "saturate":
			s := 1.0
			if ok && len(nums) == 1 {
				s = nums[0]
			}
			m = filter.SaturateMatrix(s)
		case "hueRotate":
			a := 0.0
			if ok && len(nums) == 1 {
				a = nums[0]
			}
			m = filter.HueRotateMatrix(a)
		case "luminanceToAlpha":
			m = filter.LuminanceToAlphaMatrix()
		default:
			if ok && len(nums) == 20 {
				copy(m[:], nums)
			}
		}
		return out(filter.ColorMatrix(in(), sub, m))
	case "feComposite":
		op := filter.CompositeOver
		switch v, _ := fc.r.getAttr(c, "operator"); strings.TrimSpace(v) {
		case "in":
			op = filter.CompositeIn
		case "out":
			op = filter.CompositeOut
		case "atop":
			op = filter.CompositeAtop
		case "xor":
			op = filter.CompositeXor
		case "arithmetic":
			op = filter.CompositeArithmetic
		case "lighter":
			op = filter.CompositeLighter
		}
		return out(filter.Composite(in(), in2(), sub, op, attrNum(fc.r.av(c), "k1", 0), attrNum(fc.r.av(c), "k2", 0), attrNum(fc.r.av(c), "k3", 0), attrNum(fc.r.av(c), "k4", 0)))
	case "feMerge":
		var layers []*image.RGBA
		for m := c.FirstChild; m != nil; m = m.NextSibling {
			if !isSVG(m, "feMergeNode") {
				continue
			}
			if len(layers) >= 64 || !fc.r.charge(1) {
				break
			}
			v, ok := fc.r.getAttr(m, "in")
			if !ok {
				v = ""
			}
			inImg := fc.getInput(v)
			if inImg != nil && inImg.img != nil && inImg.linear != linear && inImg.alt == nil {
				if !fc.r.chargePixels(inImg.img.Bounds()) {
					break
				}
			}
			layers = append(layers, toSpace(inImg, linear))
		}
		return out(filter.Merge(sub, layers...))
	case "feBlend":
		mode := filter.BlendNormal
		modes := map[string]filter.BlendMode{"multiply": filter.BlendMultiply, "screen": filter.BlendScreen, "overlay": filter.BlendOverlay,
			"darken": filter.BlendDarken, "lighten": filter.BlendLighten, "color-dodge": filter.BlendColorDodge, "color-burn": filter.BlendColorBurn,
			"hard-light": filter.BlendHardLight, "soft-light": filter.BlendSoftLight, "difference": filter.BlendDifference,
			"exclusion": filter.BlendExclusion, "hue": filter.BlendHue, "saturation": filter.BlendSaturation, "color": filter.BlendColor,
			"luminosity": filter.BlendLuminosity}
		if v, ok := fc.r.getAttr(c, "mode"); ok {
			if m, ok := modes[strings.TrimSpace(v)]; ok {
				mode = m
			}
		}
		return out(filter.Blend(in(), in2(), sub, mode))
	case "feMorphology":
		op := filter.Erode
		if v, _ := fc.r.getAttr(c, "operator"); strings.TrimSpace(v) == "dilate" {
			op = filter.Dilate
		}
		rx, ry := 0.0, 0.0
		if s, ok := fc.r.getAttr(c, "radius"); ok {
			if a, b, ok := parseNumberOptionalNumber(s); ok {
				rx, ry = a, b
			}
		}
		if rx < 0 || ry < 0 || (rx == 0 && ry == 0) {
			return out(filter.Copy(in(), sub))
		}
		irx := int(math.Min(math.Round(math.Abs(fc.px(rx, axisX))), filter.MaxMorphRadius))
		iry := int(math.Min(math.Round(math.Abs(fc.px(ry, axisY))), filter.MaxMorphRadius))
		return out(filter.Morphology(in(), sub, op, irx, iry))
	case "feComponentTransfer":
		fr, fg, fb, fa := filter.DefaultTransfer(filter.TransferIdentity), filter.DefaultTransfer(filter.TransferIdentity),
			filter.DefaultTransfer(filter.TransferIdentity), filter.DefaultTransfer(filter.TransferIdentity)
		for f := c.FirstChild; f != nil; f = f.NextSibling {
			if f.Type != dom.ElementNode || f.Namespace != dom.NamespaceSVG {
				continue
			}
			tf := fc.r.transferFunc(f)
			switch f.LocalName {
			case "feFuncR":
				fr = tf
			case "feFuncG":
				fg = tf
			case "feFuncB":
				fb = tf
			case "feFuncA":
				fa = tf
			}
		}
		return out(filter.ComponentTransfer(in(), sub, fr, fg, fb, fa))
	case "feTurbulence":
		bx, by := 0.0, 0.0
		if s, ok := fc.r.getAttr(c, "baseFrequency"); ok {
			if a, b, ok := parseNumberOptionalNumber(s); ok && a >= 0 && b >= 0 {
				bx, by = a, b
			}
		}
		oct := int(attrNum(fc.r.av(c), "numOctaves", 1))
		if oct > filter.MaxOctaves {
			oct = filter.MaxOctaves
		}
		typ, _ := fc.r.getAttr(c, "type")
		st, _ := fc.r.getAttr(c, "stitchTiles")
		// Pixel → filter user space (inverse of sp; obb primitive units
		// make the user space the bbox unit square).
		inv := geom.Matrix{A: 1 / fc.sp.kx, D: 1 / fc.sp.ky, E: -fc.sp.tx / fc.sp.kx, F: -fc.sp.ty / fc.sp.ky}
		if fc.obb && fc.bbox.W() > 0 && fc.bbox.H() > 0 {
			inv = geom.Matrix{A: 1 / fc.bbox.W(), D: 1 / fc.bbox.H(), E: -fc.bbox.Min.X / fc.bbox.W(), F: -fc.bbox.Min.Y / fc.bbox.H()}.Mul(inv)
		}
		tu := inv.TransformRect(geom.Rect{Min: geom.Pt(float64(sub.Min.X), float64(sub.Min.Y)), Max: geom.Pt(float64(sub.Max.X), float64(sub.Max.Y))})
		p := filter.TurbulenceParams{BaseFreqX: bx, BaseFreqY: by, NumOctaves: oct, Seed: attrNum(fc.r.av(c), "seed", 0),
			Stitch: strings.TrimSpace(st) == "stitch", FractalNoise: strings.TrimSpace(typ) == "fractalNoise",
			Transform: [6]float64{inv.A, inv.B, inv.C, inv.D, inv.E, inv.F}, Tile: [4]float64{tu.Min.X, tu.Min.Y, tu.W(), tu.H()}}
		// Turbulence output is defined in the primitive's color space.
		return out(filter.Turbulence(sub, p))
	case "feImage":
		return fc.feImage(c, pcs, sub, linear)
	case "feTile":
		src := fc.getInput(inAttr)
		img := toSpace(src, linear)
		if img == nil || img.Bounds().Empty() {
			return out(image.NewRGBA(sub))
		}
		return out(filter.Tile(img, img.Bounds(), sub))
	case "feDisplacementMap":
		scale := fc.px(attrNum(fc.r.av(c), "scale", 0), axisOther)
		ch := func(name string) filter.Channel {
			switch v, _ := fc.r.getAttr(c, name); strings.TrimSpace(v) {
			case "R":
				return filter.ChannelR
			case "G":
				return filter.ChannelG
			case "B":
				return filter.ChannelB
			}
			return filter.ChannelA
		}
		// in2 (the map) is used in its own color space per spec.
		v2, ok := fc.r.getAttr(c, "in2")
		if !ok {
			v2 = ""
		}
		m := fc.getInput(v2)
		return out(filter.DisplacementMap(in(), m.img, sub, scale, ch("xChannelSelector"), ch("yChannelSelector")))
	case "feConvolveMatrix":
		ox, oy := 3, 3
		if s, ok := fc.r.getAttr(c, "order"); ok {
			a, b, ok := parseNumberOptionalNumber(s)
			// each order is bounded before int conversion and the product:
			// order="4611686018427387904 4" wrapped ox*oy to 0
			if !ok || a != math.Trunc(a) || b != math.Trunc(b) || a < 1 || b < 1 ||
				a > filter.MaxConvolveKernel || b > filter.MaxConvolveKernel {
				return out(image.NewRGBA(sub))
			}
			ox, oy = int(a), int(b)
		}
		if ox*oy > filter.MaxConvolveKernel {
			return out(image.NewRGBA(sub))
		}
		ks, _ := fc.r.getAttr(c, "kernelMatrix")
		kern, ok := parseNumberList(ks)
		if !ok || len(kern) != ox*oy {
			return out(image.NewRGBA(sub))
		}
		div := attrNum(fc.r.av(c), "divisor", 0)
		tx := int(attrNum(fc.r.av(c), "targetX", float64(ox/2)))
		ty := int(attrNum(fc.r.av(c), "targetY", float64(oy/2)))
		if tx < 0 || tx >= ox || ty < 0 || ty >= oy {
			return out(image.NewRGBA(sub))
		}
		pa, _ := fc.r.getAttr(c, "preserveAlpha")
		return out(filter.ConvolveMatrix(in(), sub, ox, oy, kern, div, attrNum(fc.r.av(c), "bias", 0), tx, ty, edge(filter.EdgeDuplicate), strings.TrimSpace(pa) == "true"))
	case "feDiffuseLighting", "feSpecularLighting":
		light, ok := fc.light(c)
		if !ok {
			return out(image.NewRGBA(sub))
		}
		col := nrgba(pcs.LightingColor, 1)
		if linear {
			col = linearColor(col)
		}
		ss := attrNum(fc.r.av(c), "surfaceScale", 1)
		if c.LocalName == "feDiffuseLighting" {
			return out(filter.DiffuseLighting(in(), sub, ss, attrNum(fc.r.av(c), "diffuseConstant", 1), col, light))
		}
		return out(filter.SpecularLighting(in(), sub, ss, attrNum(fc.r.av(c), "specularConstant", 1), attrNum(fc.r.av(c), "specularExponent", 1), col, light))
	}
	// Unknown primitive: per spec the filter chain is in error → treat as
	// transparent black.
	return out(image.NewRGBA(sub))
}

func (r *renderer) transferFunc(fn *dom.Node) filter.TransferFunc {
	f := r.av(fn)
	typ, _ := f.GetAttribute("type")
	var t filter.TransferType
	switch strings.TrimSpace(typ) {
	case "table":
		t = filter.TransferTable
	case "discrete":
		t = filter.TransferDiscrete
	case "linear":
		t = filter.TransferLinear
	case "gamma":
		t = filter.TransferGamma
	default:
		t = filter.TransferIdentity
	}
	tf := filter.DefaultTransfer(t)
	if s, ok := f.GetAttribute("tableValues"); ok {
		if v, ok := parseNumberList(s); ok {
			tf.TableValues = v
		}
	}
	tf.Slope = attrNum(f, "slope", tf.Slope)
	tf.Intercept = attrNum(f, "intercept", tf.Intercept)
	tf.Amplitude = attrNum(f, "amplitude", tf.Amplitude)
	tf.Exponent = attrNum(f, "exponent", tf.Exponent)
	tf.Offset = attrNum(f, "offset", tf.Offset)
	if (t == filter.TransferTable || t == filter.TransferDiscrete) && len(tf.TableValues) == 0 {
		tf = filter.DefaultTransfer(filter.TransferIdentity)
	}
	return tf
}

// light reads the light source child of a lighting primitive.
func (fc *fctx) light(c *dom.Node) (filter.Light, bool) {
	for l := c.FirstChild; l != nil; l = l.NextSibling {
		if l.Type != dom.ElementNode || l.Namespace != dom.NamespaceSVG {
			continue
		}
		pt := func(xn, yn, zn string) (float64, float64, float64) {
			x, y, z := attrNum(fc.r.av(l), xn, 0), attrNum(fc.r.av(l), yn, 0), attrNum(fc.r.av(l), zn, 0)
			if fc.obb {
				x = fc.bbox.Min.X + x*fc.bbox.W()
				y = fc.bbox.Min.Y + y*fc.bbox.H()
				z *= math.Sqrt((fc.bbox.W()*fc.bbox.W() + fc.bbox.H()*fc.bbox.H()) / 2)
			}
			return x*fc.sp.kx + fc.sp.tx, y*fc.sp.ky + fc.sp.ty, z * math.Sqrt(math.Abs(fc.sp.kx*fc.sp.ky))
		}
		switch l.LocalName {
		case "feDistantLight":
			return filter.Light{Type: filter.DistantLight, Azimuth: attrNum(fc.r.av(l), "azimuth", 0), Elevation: attrNum(fc.r.av(l), "elevation", 0)}, true
		case "fePointLight":
			x, y, z := pt("x", "y", "z")
			return filter.Light{Type: filter.PointLight, X: x, Y: y, Z: z}, true
		case "feSpotLight":
			x, y, z := pt("x", "y", "z")
			px, py, pz := pt("pointsAtX", "pointsAtY", "pointsAtZ")
			lt := filter.Light{Type: filter.SpotLight, X: x, Y: y, Z: z, PointsAtX: px, PointsAtY: py, PointsAtZ: pz,
				SpecularExponent: attrNum(fc.r.av(l), "specularExponent", 1)}
			if s, ok := fc.r.getAttr(l, "limitingConeAngle"); ok {
				if v, ok := parseNumber(s); ok {
					lt.LimitingConeAngle = v
					lt.HasCone = true
				}
			}
			return lt, true
		}
	}
	return filter.Light{}, false
}

// feImage renders an external image or a referenced element.
func (fc *fctx) feImage(c *dom.Node, pcs *css.ComputedStyle, sub image.Rectangle, linear bool) *fimg {
	r := fc.r
	out := image.NewRGBA(sub)
	if sub.Empty() {
		return &fimg{img: out}
	}
	h, ok := r.href(c)
	if !ok {
		return &fimg{img: out}
	}
	h = strings.TrimSpace(h)
	oc := gfx.NewCanvas(out)
	if strings.HasPrefix(h, "#") {
		el := r.refElement(h)
		if el == nil || !r.enter(el) {
			return &fimg{img: out}
		}
		defer r.leave(el)
		// Rendered like a <use>: in the filtered element's user space
		// (or the bbox space with objectBoundingBox primitive units).
		m := fc.sp.m()
		if fc.obb {
			m = m.Mul(bboxMatrix(fc.bbox))
		}
		sub := &ctx{c: oc, ctm: m, vpW: fc.cx.vpW, vpH: fc.cx.vpH, depth: fc.cx.depth + 1}
		r.renderNode(sub, el, r.st.styleOf(el.ParentElement()))
		return &fimg{img: out}
	}
	img, ok := r.loadImage(c, h)
	if !ok {
		return &fimg{img: out}
	}
	b := img.Bounds()
	par, _ := r.getAttr(c, "preserveAspectRatio")
	a := ParseAspect(par)
	vp := geom.Rect{Min: geom.Pt(float64(sub.Min.X), float64(sub.Min.Y)), Max: geom.Pt(float64(sub.Max.X), float64(sub.Max.Y))}
	dst := fitRect(float64(b.Dx()), float64(b.Dy()), a, vp)
	oc.DrawImage(img, geom.RectXYWH(float64(b.Min.X), float64(b.Min.Y), float64(b.Dx()), float64(b.Dy())), dst, true)
	return &fimg{img: out}
}
