package engine

import (
	"image"

	"browser/dom"
	"browser/layout"
	"browser/resource"
	"browser/svg"
)

// init connects package svg to layout's inline-SVG and SVG-image hooks,
// and layout to svg's foreignObject hooks.
func init() {
	layout.RenderSVG = svg.Render
	layout.SVGIntrinsicSize = svg.IntrinsicSize
	layout.SVGHitTest = svg.HitTest
	// SVG documents used as images never load external resources
	// (restrictSVGImage, engine/images.go)
	svg.ImageProvider = restrictSVGImage
	layout.RenderSVGDocument = func(doc *dom.Document, w, h int, res resource.Provider) *image.RGBA {
		if pr, ok := res.(provider); ok {
			return pr.ds.svgRaster(doc, w, h) // cached, charged (paintcache.go)
		}
		return svg.RenderDocument(doc, w, h, restrictSVGImage(res))
	}
	// <foreignObject>: svg.RenderForeignObject / HitTestForeignObject
	layout.InstallSVGHooks()
}
