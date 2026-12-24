package webapi

import (
	"image"

	"browser/dom"
)

// ImageDrawHost is an optional Host extension: the image of an <img> or
// SVG <image> as a 2D context drawImage/createPattern on canvas draws it.
// It follows the canvas element's computed CSS image-orientation (none:
// the pixels without their EXIF orientation, for CORS-same-origin images
// only), as Chromium does (csswg-drafts#4666; WPT drawImage-from-element-
// orientation-none). Host.ImageFor stays upright: naturalWidth/Height,
// createImageBitmap, WebGL and VideoFrame use the oriented image.
type ImageDrawHost interface {
	ImageForCanvas(img, canvas *dom.Node) image.Image
}

// imageForDraw is the image of an <img> or SVG <image> for imageSource:
// for a 2D context of a <canvas> element, as that canvas draws it.
func (w *Window) imageForDraw(c *Call, n *dom.Node) image.Image {
	if n.IsHTMLElement("img") || n.IsSVG() && n.LocalName == "image" {
		if ch, ok := c.Host().(*ctx2dHost); ok && ch.s != nil && ch.s.node != nil {
			if dh, ok := w.host.(ImageDrawHost); ok {
				return dh.ImageForCanvas(n, ch.s.node)
			}
		}
	}
	return w.host.ImageFor(n)
}
