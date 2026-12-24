package engine

import (
	"image"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/imagecodec"
	"browser/netload"
	"browser/resource"
)

// EXIF orientation (CSS image-orientation). Still raster images are
// decoded upright once (decodeRasterStop, decodeStill: what every
// consumer gets, image-orientation: from-image, the initial value). For
// image-orientation: none the entry keeps a second bitmap, made on demand
// from the upright one and charged to the image budget, that follows the
// entry's discards and re-decodes (syncUnoriented). Cross-origin images
// never get it: their orientation is always applied (CSS Images 3).

var _ resource.ImageOrientationProvider = provider{}

// UnorientedImage implements resource.ImageOrientationProvider. It
// resolves (n, u) as Image does but never starts a load.
func (pr provider) UnorientedImage(n *dom.Node, u string) image.Image {
	ds := pr.ds
	if n != nil && ds.isSVGImageDoc(n.OwnerDocument) {
		return nil
	}
	var e *imgEntry
	if n != nil && n.IsHTMLElement("img") {
		sel, ok := ds.imgCurrent(n)
		if !ok {
			return nil
		}
		e = ds.images[sel]
	} else {
		if u == "" {
			return nil
		}
		abs := u
		if !strings.Contains(u, ":") {
			if r, err := netload.Resolve(ds.baseURL(), u); err == nil {
				abs = r.String()
			}
		}
		e = ds.images[abs]
	}
	if m := ds.unorientedOf(e); m != nil {
		return m
	}
	return nil
}

// ImageForCanvas implements webapi.ImageDrawHost: <img> img as a 2D
// context of canvas draws it, following the canvas element's computed
// image-orientation (Chromium; csswg-drafts#4666).
func (h *host) ImageForCanvas(img, canvas *dom.Node) image.Image {
	return h.ds.imageForCanvas(img, canvas)
}

func (ds *docState) imageForCanvas(n, canvas *dom.Node) image.Image {
	img := ds.imageFor(n)
	if img == nil || n == nil || canvas == nil || ds.res == nil {
		return img
	}
	if cs := ds.res.Style(canvas); cs == nil || cs.ImageOrientation != css.ImageOrientationNone {
		return img
	}
	if m := ds.unorientedSnapshot(n); m != nil {
		return m
	}
	return img
}

// unorientedSnapshot is unorientedOf for <img> n's current image, as a
// header later discards do not change (the caller keeps the pixels).
func (ds *docState) unorientedSnapshot(n *dom.Node) *image.RGBA {
	sel, ok := ds.imgCurrent(n)
	if !ok {
		return nil
	}
	if m := ds.unorientedOf(ds.images[sel]); m != nil && m.Stride != 0 {
		return rgbaSnapshot(m)
	}
	return nil
}

// orientation returns the EXIF orientation that decoding applied to e's
// bitmap (1: none), read once from the encoded bytes.
func (e *imgEntry) orientation() int {
	if e.orient == 0 {
		e.orient = 1
		if len(e.enc) > 0 {
			e.orient = int8(imagecodec.Orientation(e.enc))
		}
	}
	return int(e.orient)
}

// unorientedOf returns e's bitmap without its EXIF orientation, or nil
// when e is not a decoded still raster image, has no orientation or is
// not CORS-same-origin. The image keeps its identity across discards and
// re-decodes of e (it is a placeholder while e's bitmap is discarded).
func (ds *docState) unorientedOf(e *imgEntry) *image.RGBA {
	if e == nil || e.state != imgOK || e.rgba == nil || e.anim != nil || !e.clean || len(e.enc) == 0 {
		return nil
	}
	o := e.orientation()
	if o <= 1 {
		return nil
	}
	if e.unorient == nil {
		w, h := imagecodec.OrientedSize(e.rgba.Rect.Dx(), e.rgba.Rect.Dy(), o)
		if w <= 0 || h <= 0 {
			return nil
		}
		e.unorient = placeholderRGBA(w, h)
	}
	ds.syncUnoriented(e)
	return e.unorient
}

// syncUnoriented brings e.unorient (if any) up to date with e.rgba: a
// placeholder, and nothing charged, while the bitmap is discarded; made
// again from the bitmap after it was decoded again. Called by
// unorientedOf, evictImage and finishRedecode.
func (ds *docState) syncUnoriented(e *imgEntry) {
	u := e.unorient
	if u == nil {
		return
	}
	if e.rgba == nil || e.evicted || e.rgba.Stride == 0 || len(e.rgba.Pix) == 0 {
		if u.Stride != 0 {
			ds.releaseImageBytes(e.unorientCost)
			e.unorientCost, e.unorientOf = 0, nil
			u.Pix, u.Stride = make([]byte, 4*u.Rect.Dx()), 0
		}
		return
	}
	if u.Stride != 0 && e.unorientOf == &e.rgba.Pix[0] {
		return // made from the current pixels
	}
	need := int64(len(e.rgba.Pix))
	if !ds.reserveImageBytes(need) && !(ds.p.makeImageRoom(need, e) && ds.reserveImageBytes(need)) {
		return // stays a placeholder until there is room
	}
	if e.evicted || e.rgba.Stride == 0 || len(e.rgba.Pix) == 0 {
		ds.releaseImageBytes(need) // makeImageRoom cannot discard e, but be safe
		return
	}
	m := imagecodec.OrientRGBA(rgbaSnapshot(e.rgba), imagecodec.InverseOrientation(int(e.orient)))
	if m.Rect.Dx() != u.Rect.Dx() || m.Rect.Dy() != u.Rect.Dy() {
		ds.releaseImageBytes(need)
		return
	}
	ds.releaseImageBytes(e.unorientCost)
	e.unorientCost, e.unorientOf = need, &e.rgba.Pix[0]
	u.Pix, u.Stride = m.Pix, m.Stride
}
