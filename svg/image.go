package svg

import (
	"image"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/resource"
)

// resolveURL resolves a URL attribute value against the document base.
func (r *renderer) resolveURL(u string) string {
	u = strings.TrimSpace(u)
	if r.ext != nil {
		if s, ok := r.ext.ResolveURL(u); ok {
			return s
		}
		return u
	}
	if r.doc != nil {
		if s, ok := r.doc.ResolveURL(u); ok {
			return s
		}
	}
	return u
}

// loadImage fetches a raster image through the resource provider.
func (r *renderer) loadImage(n *dom.Node, u string) (image.Image, bool) {
	if u == "" || !r.extAllowsURL(u) {
		return nil, false
	}
	url := r.resolveURL(u)
	img, ok := r.res.Image(n, url)
	if !ok || img == nil || img.Bounds().Empty() {
		return nil, false
	}
	if _, can := r.res.(resource.ImageOrientationProvider); can && n != nil && r.st != nil {
		if cs := r.st.styleOf(n); cs != nil && cs.ImageOrientation == css.ImageOrientationNone {
			img = resource.ImageForOrientation(r.res, n, url, img, true)
		}
	}
	return img, true
}

// loadSVGImage fetches a standalone SVG document through the provider.
func (r *renderer) loadSVGImage(u string) (*dom.Document, bool) {
	if u == "" || r.imgDepth >= MaxImageDepth || !r.extAllowsURL(u) {
		return nil, false
	}
	doc, ok := r.res.SVGImage(r.resolveURL(u))
	if !ok || doc == nil || r.activeDocs[doc] {
		return nil, false
	}
	return doc, true
}

// imageGeometry returns the image viewport rectangle and, when available,
// the raster or SVG source.
type imageSource struct {
	raster image.Image
	svg    *dom.Document
	w, h   float64 // intrinsic size
	ratio  float64
}

func (r *renderer) imageSourceOf(n *dom.Node) (imageSource, bool) {
	h, ok := r.href(n)
	if !ok {
		return imageSource{}, false
	}
	if img, ok := r.loadImage(n, h); ok {
		b := img.Bounds()
		return imageSource{raster: img, w: float64(b.Dx()), h: float64(b.Dy()), ratio: float64(b.Dx()) / float64(b.Dy())}, true
	}
	if doc, ok := r.loadSVGImage(h); ok {
		root := doc.DocumentElement()
		if !isSVG(root, "svg") {
			return imageSource{}, false
		}
		w, hh, ratio, ok := intrinsicFromAttrs(root)
		s := imageSource{svg: doc, w: w, h: hh, ratio: ratio}
		if !ok || (w <= 0 && hh <= 0 && ratio <= 0) {
			s.w, s.h, s.ratio = 300, 150, 2
		} else {
			switch {
			case s.w <= 0 && s.h > 0 && s.ratio > 0:
				s.w = s.h * s.ratio
			case s.h <= 0 && s.w > 0 && s.ratio > 0:
				s.h = s.w / s.ratio
			case s.w <= 0 && s.h <= 0:
				s.w = 300
				s.h = 300 / s.ratio
			case s.w <= 0:
				s.w = 300
			case s.h <= 0:
				s.h = 150
			}
		}
		return s, true
	}
	return imageSource{}, false
}

// imageRect resolves the <image> viewport (x, y, width, height; auto sizes
// come from the intrinsic dimensions).
func (r *renderer) imageRect(cx *ctx, n *dom.Node, cs *css.ComputedStyle, src *imageSource) (geom.Rect, bool) {
	lc := r.lenCtx(cx, cs)
	x := resolveCSS(cs.X, lc, axisX)
	y := resolveCSS(cs.Y, lc, axisY)
	wAuto, hAuto := cs.Width.IsAuto(), cs.Height.IsAuto()
	var w, h float64
	if !wAuto {
		w = resolveCSS(cs.Width, lc, axisX)
	}
	if !hAuto {
		h = resolveCSS(cs.Height, lc, axisY)
	}
	if wAuto || hAuto {
		if src == nil {
			return geom.Rect{}, false
		}
		switch {
		case wAuto && hAuto:
			w, h = src.w, src.h
		case wAuto:
			if src.ratio > 0 {
				w = h * src.ratio
			} else {
				w = src.w
			}
		case hAuto:
			if src.ratio > 0 {
				h = w / src.ratio
			} else {
				h = src.h
			}
		}
	}
	if !(w > 0 && h > 0) {
		return geom.Rect{}, false
	}
	return geom.RectXYWH(x, y, w, h), true
}

// renderImage renders an <image> element.
func (r *renderer) renderImage(cx *ctx, n *dom.Node, cs *css.ComputedStyle) {
	src, ok := r.imageSourceOf(n)
	if !ok {
		return
	}
	vp, ok := r.imageRect(cx, n, cs, &src)
	if !ok {
		return
	}
	lc := r.lenCtx(cx, cs)
	bb := func() geom.Rect { return vp }
	local := r.localTransform(n, cs, lc, bb)
	par, _ := r.getAttr(n, "preserveAspectRatio")
	a := ParseAspect(par)
	r.paintElement(cx, n, cs, local, bb, func(cc *ctx) {
		if cs.Visibility != css.VisibilityVisible {
			return
		}
		c := cc.c
		c.Save()
		defer c.Restore()
		c.SetTransform(cc.ctm)
		if src.raster != nil {
			b := src.raster.Bounds()
			dst := fitRect(float64(b.Dx()), float64(b.Dy()), a, vp)
			if a.Slice {
				c.ClipRect(vp)
			}
			filt := gfx.FilterBilinear
			switch cs.ImageRendering {
			case css.ImageRenderingPixelated, css.ImageRenderingCrispEdges:
				filt = gfx.FilterNearest
			}
			c.DrawImageFilter(src.raster, geom.RectXYWH(float64(b.Min.X), float64(b.Min.Y), float64(b.Dx()), float64(b.Dy())), dst, filt)
			return
		}
		// SVG image: render its root into the viewport. The image's own
		// viewBox maps into the rectangle fitted per preserveAspectRatio.
		r.renderSVGImage(cc, src, vp, a)
	})
}

// ImageProvider, if set (by the engine), wraps the resource provider used
// to render an SVG document nested as an image (<image href=x.svg>, also
// inside inline SVG): an SVG document used as an image must not load
// external resources (HTML/SVG "secure animated mode"), whatever the
// provider of the outer render allows.
var ImageProvider func(resource.Provider) resource.Provider

// renderSVGImage renders a standalone SVG document into vp.
func (r *renderer) renderSVGImage(cx *ctx, src imageSource, vp geom.Rect, a Aspect) {
	doc := src.svg
	root := doc.DocumentElement()
	res := r.res
	if ImageProvider != nil {
		res = ImageProvider(res) // SVG-as-image: restricted resources
	}
	sub := newRenderer(root, newResolverFor(doc), res)
	sub.imgDepth = r.imgDepth + 1
	sub.hostScale = r.hostScale
	for d := range r.activeDocs {
		sub.activeDocs[d] = true
	}
	sub.activeDocs[doc] = true
	if r.doc != nil {
		sub.activeDocs[r.doc] = true
	}
	sub.work = r.work / 2
	sub.pixels = r.pixels
	if t, ok := r.imageTime(doc); ok {
		sub.anim = imageSnapshot(doc, t)
		sub.animTime, sub.hasTime = t, true
	}
	c := cx.c
	c.Save()
	c.SetTransform(cx.ctm)
	c.ClipRect(vp)
	// The image's intrinsic box is fitted into vp; if the SVG has a
	// viewBox it is then mapped by its own preserveAspectRatio, otherwise
	// the image's preserveAspectRatio scales the intrinsic box.
	box := fitRect(src.w, src.h, a, vp)
	if _, st := parseViewBox(sub.getAttrS(root, "viewBox")); st == vbValid {
		// SVG 2 §12.3: the referenced root's viewBox is mapped with the
		// <image>'s preserveAspectRatio.
		box = vp
		sub.aspect = &a
	}
	sub.renderRoot(c, root, cx.ctm, box)
	c.Restore()
	r.work -= (r.work / 2) - sub.work
	if r.work < 0 {
		r.work = 0
	}
	r.pixels = sub.pixels
}

// imageTime returns the animation time for an SVG document used as an
// image inside this render: the provider's DocumentClock if any, else the
// time of the host document's animations.
func (r *renderer) imageTime(doc *dom.Document) (float64, bool) {
	if dc, ok := r.res.(DocumentClock); ok {
		if t, ok := dc.SVGDocumentTime(doc); ok {
			return t, true
		}
	}
	if r.hasTime {
		return r.animTime, true
	}
	return 0, false
}
