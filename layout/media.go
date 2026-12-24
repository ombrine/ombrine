package layout

import (
	"browser/css"
	"image"
	"math"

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

// MediaFrameScaler is optionally implemented by a MediaProvider whose
// frames can be produced at the size they are painted at (a live camera
// frame converted from YUV straight to the displayed size, instead of a
// full-size RGBA frame the painter scales down on every frame).
type MediaFrameScaler interface {
	// MediaFrameScaled returns the current frame of a <video> at w x h
	// pixels, or at another size (a frame not smaller than w x h, media
	// that cannot be scaled); nil as MediaFrame.
	MediaFrameScaled(n *dom.Node, w, h int) image.Image
}

// MediaHardwareLayerer is optionally implemented by a MediaProvider
// whose <video> elements can render on a dedicated hardware Surface
// behind the page (Android). When MediaHardwareLayer(n) returns true,
// paintReplaced punches a transparent hole (RGBA(0,0,0,0)) instead of
// drawing a software frame, while still painting controls and captions
// on top.
type MediaHardwareLayerer interface {
	MediaHardwareLayer(n *dom.Node) bool
}

// paintVideoFrame paints the current frame of n into dst (user space,
// smooth scaling). When the provider scales frames and the transform
// only scales and translates, the frame is requested at dst's device
// size, snapped to whole pixels, and copied 1:1 (painted is true).
// Otherwise it returns the frame for the caller to draw.
func (p *painter) paintVideoFrame(mp MediaProvider, n *dom.Node, dst geom.Rect) (frame image.Image, painted bool) {
	fs, ok := mp.(MediaFrameScaler)
	m := p.c.Transform()
	if !ok || p.c.VectorSink() != nil || m.B != 0 || m.C != 0 || !(m.A > 0) || !(m.D > 0) {
		return mp.MediaFrame(n), false
	}
	d := m.TransformRect(dst)
	x0, y0 := math.Round(d.Min.X), math.Round(d.Min.Y)
	x1, y1 := math.Round(d.Max.X), math.Round(d.Max.Y)
	const lim = 1 << 14
	if !(x1-x0 >= 1 && y1-y0 >= 1 && x1-x0 <= lim && y1-y0 <= lim && math.Abs(x0) <= 1<<24 && math.Abs(y0) <= 1<<24) {
		return mp.MediaFrame(n), false
	}
	w, h := int(x1-x0), int(y1-y0)
	frame = fs.MediaFrameScaled(n, w, h)
	if frame == nil {
		return nil, false
	}
	if b := frame.Bounds(); b.Dx() != w || b.Dy() != h {
		return frame, false
	}
	p.c.Save()
	p.c.SetTransform(geom.Identity)
	p.c.DrawImage(frame, imgRect(frame), geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x1, y1)}, true)
	p.c.Restore()
	return frame, true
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
