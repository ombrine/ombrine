package engine

import (
	"image"
	"strconv"
	"strings"

	"browser/dom"
	"browser/imagecodec"
	"browser/svg"
)

// ImageForWebGL implements webapi.WebGLImageHost: the decoded image of an
// <img> for texImage2D. Unlike ImageFor (premultiplied 8-bit RGBA for
// painting and 2D canvas), a still raster image is decoded again from its
// encoded bytes and returned in the decoder's own model (straight-alpha
// NRGBA, 16-bit NRGBA64/Gray16, ...), because WebGL uploads keep the
// colour of transparent pixels and the full precision unless the page
// asks for premultiplied alpha. An SVG image without an intrinsic size is
// 0x0, as in Chromium. nil when the image is not available.
func (h *host) ImageForWebGL(n *dom.Node) image.Image { return h.ds.imageForWebGL(n) }

func (ds *docState) imageForWebGL(n *dom.Node) image.Image {
	if n == nil {
		return nil
	}
	u, ok := ds.imgCurrent(n)
	if !ok {
		return nil
	}
	e := ds.images[u]
	if e == nil || e.state != imgOK {
		return nil
	}
	if e.svg != nil {
		if root := e.svg.DocumentElement(); root != nil {
			if iw, ih, _, ok := svg.IntrinsicSize(root, nil); !ok || iw <= 0 || ih <= 0 {
				// no natural size: the element's width/height attributes
				// (as Chromium), else 0x0
				w, h := imgAttrDim(n, "width"), imgAttrDim(n, "height")
				if w <= 0 || h <= 0 {
					return image.NewRGBA(image.Rectangle{})
				}
				var m image.Image
				ds.p.safely("svg raster", func() { m = svg.RenderDocument(e.svg, w, h, restrictSVGImage(provider{ds})) })
				if m == nil {
					return image.NewRGBA(image.Rectangle{})
				}
				return m
			}
		}
		return ds.imageFor(n)
	}
	if e.anim == nil && e.rgba != nil && len(e.enc) > 0 && !e.decodeBroken {
		var m image.Image
		t := forceAcquireDecode(&ds.p.mem, e.work)
		ds.p.safely("image decode", func() {
			// texImage uploads the image as displayed by default
			// (image-orientation: from-image): upright, in the decoder's
			// own colour model (imagecodec.Orient keeps it)
			img, _, _, err := imagecodec.DecodeOriented(e.enc, imagecodec.Options{Limits: stillLimits()})
			if err == nil && img != nil {
				m = img
			}
		})
		t.release()
		if m != nil {
			return m
		}
	}
	return ds.imageFor(n)
}

// imgAttrDim is a positive integer width/height content attribute of an
// <img>, capped at 4096 (0: absent or invalid).
func imgAttrDim(n *dom.Node, name string) int {
	v, ok := n.GetAttribute(name)
	if !ok {
		return 0
	}
	d, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || d <= 0 {
		return 0
	}
	return min(d, 4096)
}
