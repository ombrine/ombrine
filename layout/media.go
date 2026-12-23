package layout

import (
	"browser/css"
	"image"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
)

// MediaProvider is optionally implemented by a resource provider whose
// documents play media (<video>, <audio>; the engine, through webapi and
// media/pipeline).
type MediaProvider interface {
	// MediaFrame returns the current frame of a <video> (nil: none yet
	// or the poster shows).
	MediaFrame(n *dom.Node) image.Image
	// MediaSize returns the intrinsic size of a <video>'s media (0, 0
	// before its metadata): it overrides the poster's size.
	MediaSize(n *dom.Node) (w, h int)
	// MediaState summarises everything paintReplaced draws for n from
	// outside the tree (frame, captions, controls): while the value and
	// the element's item stay the same the pixels do not change. 0 means
	// unknown.
	MediaState(n *dom.Node) uint64
	// PaintMediaOverlay paints captions and the default controls of n
	// into its content box. It reports false when it painted nothing
	// for the controls (layout then draws its static fallback).
	PaintMediaOverlay(c *gfx.Canvas, n *dom.Node, content geom.Rect) bool
}

// mediaSig is volatileSig for <video>/<audio>: the item's hash with the
// provider's media state (frame generation, controls, captions).
func (t *Tree) mediaSig(it *ditem, gen int) uint64 {
	var st uint64
	if mp, ok := t.res.(MediaProvider); ok {
		st = mp.MediaState(it.box.Node)
		if st == 0 {
			return 0
		}
	}
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var h hasher
	h.reset()
	t.hashItem(&h, it, gen)
	h.wu(st)
	if v := h.Sum64(); v != 0 {
		return v
	}
	return 1
}
