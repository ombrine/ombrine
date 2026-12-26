package layout

import (
	"image"
	"math"
	"runtime"
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
)

// CSS Masking: mask-image layers (url() images, SVG images, gradients and
// references to SVG <mask> elements) with mask-size / position / repeat /
// origin / clip / mode / composite, plus clip-path: url(#svgClipPath).
// Masks are applied as a device-space coverage mask on the element's
// effect group (gfx.LayerOptions.Mask).

// maxMaskPixels bounds the device area of one mask.
const maxMaskPixels = 16 << 20

// maskParallel enables striped parallel rasterization for large CSS
// mask-image layers (tests turn it off to verify pixel identity).
var maskParallel = true

// groupMask computes the coverage mask of the effect group it (current
// canvas transform = the box's space). It may narrow the canvas clip to the
// mask painting area. hidden reports that nothing of the group is visible.
func (p *painter) groupMask(it *ditem) (mask *image.Alpha, hidden bool) {
	b := it.box
	if b == nil {
		return nil, false
	}
	cs := b.Style
	layers := cs.MaskLayers()
	g := makeGeom(cs, borderRect(b), b.border, b.padding)
	if layers != nil {
		// content outside the union of the mask painting areas is clipped
		var area geom.Rect
		noClip := false
		for _, l := range layers {
			if l.Clip == css.BoxAreaNoClip {
				noClip = true
				break
			}
			r, _ := maskArea(&g, l.Clip)
			if area.Empty() {
				area = r
			} else {
				area = area.Union(r)
			}
		}
		if !noClip {
			if area.Empty() {
				return nil, true
			}
			p.c.ClipRect(area)
		}
	}
	cb := p.c.ClipBounds()
	rc := image.Rect(int(math.Floor(cb.Min.X)), int(math.Floor(cb.Min.Y)), int(math.Ceil(cb.Max.X)), int(math.Ceil(cb.Max.Y)))
	if rc.Empty() {
		return nil, true
	}
	if rc.Dx()*rc.Dy() > maxMaskPixels {
		return nil, false // too large to mask: paint unmasked
	}
	m := p.c.Transform()
	var acc *image.Alpha
	if layers != nil {
		acc = p.maskLayersAlpha(b, layers, &g, m, rc)
	}
	if cs.ClipPath.Kind == css.ShapeURL {
		if el := p.t.localRef(cs.ClipPath.URL); isSVGElement(el, "clipPath") {
			ca := p.svgClipAlpha(b, el, m, rc)
			if ca == nil {
				return nil, true
			}
			if acc == nil {
				acc = ca
			} else {
				mulAlphaInto(acc, ca)
			}
		}
	}
	if acc != nil && allZero(acc) {
		return nil, true
	}
	return acc, false
}

func maskArea(g *boxGeom, a css.BoxArea) (geom.Rect, gfx.CornerRadii) {
	switch a {
	case css.BoxAreaPaddingBox, css.BoxAreaContentBox:
		return g.area(a)
	case css.BoxAreaNoClip:
		return geom.Rect{Min: geom.Pt(-1e6, -1e6), Max: geom.Pt(1e6, 1e6)}, gfx.CornerRadii{}
	}
	return g.border, g.rBorder
}

// maskLayersAlpha renders and composites the mask layers (bottom-most
// first) into one coverage mask over rc.
func (p *painter) maskLayersAlpha(b *Box, layers []css.MaskLayer, g *boxGeom, m geom.Matrix, rc image.Rectangle) *image.Alpha {
	acc := image.NewAlpha(rc)
	first := true
	for i := len(layers) - 1; i >= 0; i-- {
		l := layers[i]
		la := p.maskLayerAlpha(b, l, g, m, rc)
		op := l.Composite
		if first {
			op = css.CompositeOpAdd
			first = false
		}
		compositeAlpha(acc, la, op)
	}
	return acc
}

// compositeAlpha composites src (nil = transparent) onto dst in place with a
// mask-composite operator (Porter-Duff on coverage values).
func compositeAlpha(dst, src *image.Alpha, op css.CompositeOp) {
	for i, d := range dst.Pix {
		var s uint32
		if src != nil {
			s = uint32(src.Pix[i])
		}
		dd := uint32(d)
		var v uint32
		switch op {
		case css.CompositeOpSubtract:
			v = s * (255 - dd) / 255
		case css.CompositeOpIntersect:
			v = s * dd / 255
		case css.CompositeOpExclude:
			v = (s*(255-dd) + dd*(255-s)) / 255
		default: // add (source-over)
			v = s + dd*(255-s)/255
		}
		if v > 255 {
			v = 255
		}
		dst.Pix[i] = uint8(v)
	}
}

func mulAlphaInto(dst, src *image.Alpha) {
	r := dst.Rect
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := dst.PixOffset(x, y)
			var s uint32
			if (image.Point{X: x, Y: y}).In(src.Rect) {
				s = uint32(src.Pix[src.PixOffset(x, y)])
			}
			dst.Pix[i] = uint8(uint32(dst.Pix[i]) * s / 255)
		}
	}
}

func allZero(a *image.Alpha) bool {
	for _, v := range a.Pix {
		if v != 0 {
			return false
		}
	}
	return true
}

// maskLayerAlpha renders one mask layer into a coverage mask (nil: the
// layer is transparent black, e.g. an image that is not loaded).
func (p *painter) maskLayerAlpha(b *Box, l css.MaskLayer, g *boxGeom, m geom.Matrix, rc image.Rectangle) *image.Alpha {
	if l.Image == nil {
		return nil
	}
	if u, ok := l.Image.(*css.URLImage); ok {
		if el := p.t.localRef(u.URL); el != nil {
			if !isSVGElement(el, "mask") {
				return nil
			}
			return p.svgMaskAlpha(b, el, l.Mode, m, rc)
		}
	}
	img := image.NewRGBA(rc)
	c := gfx.NewCanvas(img)
	c.SetTransform(m)
	if maskParallel && rc.Dy() >= 32 && rc.Dx()*rc.Dy() >= 4096 {
		if n := runtime.GOMAXPROCS(0); n > 1 {
			c.BeginParallel(n)
		}
	}
	sub := &painter{t: p.t, c: c, base: p.base, gen: p.gen, dirty: p.dirty, sel: p.sel, selCache: p.selCache, hl: p.hl}
	clipR, clipRadii := maskArea(g, l.Clip)
	posR, _ := maskArea(g, l.Origin)
	if l.Origin == css.BoxAreaNoClip {
		posR = g.border
	}
	bl := css.BackgroundLayer{Image: l.Image, Position: l.Position, Size: l.Size, Repeat: l.Repeat,
		Attachment: css.BackgroundAttachmentScroll, Origin: l.Origin, Clip: l.Clip, BlendMode: css.BlendModeNormal}
	sub.paintBgLayer(b, bl, clipR, clipRadii, posR)
	c.Flush()
	if l.Mode == css.MaskModeLuminance {
		return gfx.LuminanceToAlpha(img)
	}
	return gfx.AlphaOf(img)
}

// svgMaskAlpha renders an SVG <mask> element referenced from an HTML box:
// the user space is the border box (origin at its top-left), and the
// object bounding box is the border box.
func (p *painter) svgMaskAlpha(b *Box, el *dom.Node, mode css.MaskMode, m geom.Matrix, rc image.Rectangle) *image.Alpha {
	if RenderSVG == nil {
		return nil
	}
	bb := borderRect(b)
	w, h := bb.W(), bb.H()
	obb := strings.TrimSpace(el.GetAttr("maskUnits")) != "userSpaceOnUse"
	cobb := strings.TrimSpace(el.GetAttr("maskContentUnits")) == "objectBoundingBox"
	get := func(name string, def float64, base float64) float64 {
		v, pct, ok := parseSVGLen(el.GetAttr(name))
		if !ok {
			if obb {
				return def * base
			}
			return def * base
		}
		if pct {
			return v / 100 * base
		}
		if obb {
			return v * base
		}
		return v
	}
	x := get("x", -0.1, w)
	y := get("y", -0.1, h)
	rw := get("width", 1.2, w)
	rh := get("height", 1.2, h)
	if !(rw > 0) || !(rh > 0) {
		return nil
	}
	img := image.NewRGBA(rc)
	c := gfx.NewCanvas(img)
	user := m.Mul(geom.Translate(bb.Min.X, bb.Min.Y))
	c.SetTransform(user)
	c.ClipRect(geom.RectXYWH(x, y, rw, rh))
	content := user
	if cobb {
		content = user.Mul(geom.Scale(w, h))
	}
	vp := geom.RectXYWH(0, 0, w, h)
	n := 0
	for ch := el.FirstChild; ch != nil && n < 1000; ch = ch.NextSibling {
		if ch.Type != dom.ElementNode {
			continue
		}
		n++
		c.SetTransform(content)
		RenderSVG(c, ch, p.t.r, p.t.res, vp)
	}
	alpha := mode == css.MaskModeAlpha
	if mode == css.MaskModeMatchSource && p.t.r != nil {
		if ms := p.t.r.Style(el); ms != nil && ms.MaskType == css.MaskTypeAlpha {
			alpha = true
		}
	}
	if alpha {
		return gfx.AlphaOf(img)
	}
	return gfx.LuminanceToAlpha(img)
}

// parseSVGLen parses a plain SVG length attribute: a number with an
// optional px or % unit.
func parseSVGLen(s string) (v float64, pct, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false, false
	}
	if strings.HasSuffix(s, "%") {
		pct = true
		s = s[:len(s)-1]
	} else {
		s = strings.TrimSuffix(s, "px")
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || !finite(f) {
		return 0, false, false
	}
	return clampf(f), pct, true
}

// ---------------------------------------------------------------------------
// SVG documents used as CSS images (background-image / mask-image).

type svgRasterKey struct {
	doc  *dom.Document
	w, h int
}

const maxSVGCacheBytes = 64 << 20

// svgRaster rasterizes an SVG image document for an area of fw×fh device
// pixels, with a per-tree cache (bounded by maxSVGCacheBytes). CSS sizes
// and transforms can ask for any size: a raster beyond gfx.MaxRasterSide
// per side or maxMaskPixels in area is rendered scaled down (gfx.FitRaster,
// as Chromium caps raster sizes), so the result may be smaller than asked
// and the caller draws it into its destination rectangle.
func (t *Tree) svgRaster(doc *dom.Document, fw, fh float64) *image.RGBA {
	if doc == nil || RenderSVGDocument == nil {
		return nil
	}
	w, h, ok := gfx.FitRaster(fw, fh, gfx.MaxRasterSide, maxMaskPixels)
	if !ok {
		return nil
	}
	k := svgRasterKey{doc, w, h}
	if img, ok := t.svgCache[k]; ok {
		return img
	}
	img := RenderSVGDocument(doc, w, h, t.res)
	if img == nil {
		return nil
	}
	// charge what was allocated, not what was asked; the counter stays in
	// [0, maxSVGCacheBytes] (compared by subtraction: it cannot wrap)
	cost := len(img.Pix)
	if cost > maxSVGCacheBytes || img.Rect.Dx() != w || img.Rect.Dy() != h {
		return img // not cached (a smaller raster: the image budget was short)
	}
	if t.svgCache == nil || t.svgCacheBytes < 0 || cost > maxSVGCacheBytes-t.svgCacheBytes {
		t.svgCache = map[svgRasterKey]*image.RGBA{}
		t.svgCacheBytes = 0
	}
	t.svgCache[k] = img
	t.svgCacheBytes += cost
	return img
}

// svgNaturalSize returns the natural size / ratio of an SVG image document.
func svgNaturalSize(doc *dom.Document) (w, h, ratio float64) {
	if doc == nil || SVGIntrinsicSize == nil {
		return 0, 0, 0
	}
	root := doc.DocumentElement()
	if root == nil {
		return 0, 0, 0
	}
	w, h, ratio, ok := SVGIntrinsicSize(root, nil)
	if !ok {
		return 0, 0, 0
	}
	if w > 0 && h > 0 {
		ratio = w / h
	}
	return w, h, ratio
}
