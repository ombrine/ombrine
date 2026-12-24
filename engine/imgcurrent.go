package engine

import (
	"image"

	"browser/dom"
	"browser/layout"
)

var (
	_ layout.ElementImageProvider        = provider{}
	_ layout.ElementImageLoadingProvider = provider{}
)

// ElementImage implements layout.ElementImageProvider: the image of an
// <img> element's current request (HTML "update the image data": the
// srcset/<picture> candidate selected by updateImage, in the request mode
// of its crossorigin attribute; a pending request replaces it only when it
// completes). Layout uses it instead of guessing a URL from the
// attributes, so laying out an image whose selected source is still
// loading never starts another fetch (the first srcset candidate, or a
// no-cors duplicate of a CORS request). Elements of SVG image documents
// are not handled here: they keep svgImageProvider's restricted path.
func (pr provider) ElementImage(n *dom.Node) (image.Image, *dom.Document, bool) {
	ds := pr.ds
	if n == nil || !n.IsHTMLElement("img") || ds.isSVGImageDoc(n.OwnerDocument) {
		return nil, nil, false
	}
	sel, ok := ds.imgCurrent(n)
	if !ok && !ds.lazyDeferred(n) {
		ds.updateImage(n)
		sel, _ = ds.imgCurrent(n)
	}
	e := ds.images[sel]
	if sel != "" && e != nil && e.state == imgLoading {
		// the source changed: the old image stays until the new one
		// completes (imghold.go)
		if s, he, ok := ds.heldImage(n); ok {
			if s.img != nil {
				ds.noteMipSource(he)
			}
			return s.img, s.svg, true
		}
	}
	if sel == "" || e == nil || e.state != imgOK {
		return nil, nil, true
	}
	if e.img != nil {
		ds.noteMipSource(e) // reductions may be cached (paintcache.go)
		return e.img, nil, true
	}
	return nil, e.svg, true
}

// ElementImageLoading implements layout.ElementImageLoadingProvider: n's
// current request is still loading, or its lazy load is deferred (it has
// no image yet but is not broken). Layout then gives it no room and does
// not paint its alt text, as Chromium does until the request fails.
func (pr provider) ElementImageLoading(n *dom.Node) bool {
	ds := pr.ds
	if n == nil || !n.IsHTMLElement("img") || ds.isSVGImageDoc(n.OwnerDocument) {
		return false
	}
	sel, ok := ds.imgCurrent(n)
	if !ok || sel == "" {
		return ds.lazyDeferred(n)
	}
	e := ds.images[sel]
	return e != nil && e.state == imgLoading
}
