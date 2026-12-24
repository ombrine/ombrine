// Package resource defines how rendering code (layout, svg) obtains
// externally loaded resources from the engine without importing it.
//
// Provider is the contract: decoded images by element and URL, parsed SVG
// documents used as images, canvas bitmaps and the font database. The
// engine implements it; ImageDensityProvider (srcset density) and
// FrameProvider (painting nested browsing contexts) are optional
// extensions it may also implement. Null is a Provider with no resources,
// for tests and tools.
package resource

import (
	"image"

	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// Provider is implemented by the engine. All methods must be cheap and
// non-blocking: return ok=false while a resource is loading or broken, and
// the engine re-runs layout/paint when it arrives.
type Provider interface {
	// Image returns a decoded raster image for url (resolved, absolute),
	// requested on behalf of element n (may be nil for CSS backgrounds).
	Image(n *dom.Node, url string) (img image.Image, ok bool)
	// SVGImage returns a parsed standalone SVG document for url.
	SVGImage(url string) (doc *dom.Document, ok bool)
	// Canvas returns the current bitmap of a <canvas> element, or nil.
	Canvas(n *dom.Node) *image.RGBA
	// Fonts returns the font database (system + embedded + @font-face).
	Fonts() *text.FontDB
}

// ImageDensityProvider is optionally implemented by a Provider whose
// <img> elements select srcset candidates: the current pixel density of
// element n's image (HTML "current pixel density": its natural size is
// the pixel size divided by it; 1 when no candidate density applies).
type ImageDensityProvider interface {
	ImageDensity(n *dom.Node) float64
}

// FrameProvider is optionally implemented by a Provider whose documents
// can contain nested browsing contexts (<iframe>, <frame>). Layout checks
// for it with a type assertion when painting a frame element.
type FrameProvider interface {
	// PaintFrame paints the document shown by frame element n into
	// content, the frame's content box in the canvas' current user space
	// (the caller's transform, clip, opacity layers and so on apply). The
	// provider clips to content and paints the frame's background, so
	// layout must not paint its placeholder when PaintFrame returns true.
	// It returns false if n has no nested document; layout then paints
	// its placeholder. The content size becomes the frame's viewport.
	PaintFrame(c *gfx.Canvas, n *dom.Node, content geom.Rect) bool
}

// ImageOrientationProvider is optionally implemented by a Provider whose
// raster images carry an EXIF orientation. Image (and the element image
// of an <img>) returns the pixels already oriented: CSS
// image-orientation: from-image, the initial value. For
// image-orientation: none, layout and svg ask UnorientedImage for the
// same image (resolved as Image(n, url) resolves it) as stored, without
// its orientation. It returns nil when that image has no orientation, is
// not decoded, or is not CORS-same-origin with the document (the
// orientation of a cross-origin image is always applied).
type ImageOrientationProvider interface {
	UnorientedImage(n *dom.Node, url string) image.Image
}

// ImageForOrientation returns img, the image res returned for (n, url),
// as CSS image-orientation shows it: with none set, the provider's
// unoriented image when it has one.
func ImageForOrientation(res Provider, n *dom.Node, url string, img image.Image, none bool) image.Image {
	if !none || img == nil {
		return img
	}
	if p, ok := res.(ImageOrientationProvider); ok {
		if u := p.UnorientedImage(n, url); u != nil {
			return u
		}
	}
	return img
}

// Null is a Provider with no resources (fonts: a default FontDB).
type Null struct{ DB *text.FontDB }

func (Null) Image(*dom.Node, string) (image.Image, bool) { return nil, false }
func (Null) SVGImage(string) (*dom.Document, bool)       { return nil, false }
func (Null) Canvas(*dom.Node) *image.RGBA                { return nil }
func (n Null) Fonts() *text.FontDB {
	if n.DB == nil {
		return defaultDB()
	}
	return n.DB
}

var shared *text.FontDB

func defaultDB() *text.FontDB {
	if shared == nil {
		shared = text.NewFontDB()
	}
	return shared
}
