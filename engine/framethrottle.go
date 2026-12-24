package engine

import (
	"browser/internal/geom"
)

// Render throttling of hidden cross-origin frames.
//
// Chromium stops the rendering of a frame that is cross-origin to the
// top-level document while it is hidden: its frame element has no box
// (display: none, or inside a display: none subtree) or the box is
// entirely outside the top-level viewport (scrolled away, positioned
// offscreen). A throttled frame runs no requestAnimationFrame callbacks
// and no CSS animation, Web Animations or SMIL updates, and its changes
// ask for no rendering step; timers, events and networking go on. The
// subtree of a throttled frame is throttled too. Same-origin frames are
// never throttled (their script can observe the rendering synchronously),
// and neither are frames hidden only by visibility: hidden, nor zero-size
// frames inside the viewport (testdata/oracle/js/raf-throttle-hidden-frames).
// Ad frames below the fold commonly run animation loops: without this,
// every one of them kept the page producing rendering steps at the frame
// rate while it looked idle.
//
// The state is computed after layout in each full rendering step, from
// the layout trees of the frames' parents (no layout of its own), and
// applies from the next step, as Chromium updates it during the
// rendering lifecycle. A frame that stops being throttled marks the page
// dirty so that the next step renders it at once.

// maxThrottleDepth bounds the frame ancestry walked for one frame.
const maxThrottleDepth = 32

// updateFrameThrottling recomputes renderThrottled for every nested
// document of the page (parents before their frames: allDocs order).
func (p *Page) updateFrameThrottling() {
	docs := p.allDocs()
	for _, d := range docs[min(1, len(docs)):] {
		was := d.renderThrottled
		d.renderThrottled = d.computeRenderThrottled()
		if was && !d.renderThrottled {
			p.dirty = true // render what it skipped
		}
	}
}

// computeRenderThrottled reports whether nested document ds is throttled:
// its parent is, or it is cross-origin to the top-level document and
// hidden.
func (ds *docState) computeRenderThrottled() bool {
	if ds.parent == nil || ds.unloaded || ds.frameEl == nil {
		return false
	}
	if ds.parent.renderThrottled {
		return true
	}
	if sameOriginDocs(ds, ds.top()) {
		return false
	}
	return ds.hiddenForThrottling()
}

// hiddenForThrottling reports whether the frame element of nested
// document ds has no box, or its border box, clipped by the viewports
// of the frames above it, does not intersect the top-level viewport
// (edge-inclusive, as IntersectionObserver: a zero-size frame inside the
// viewport is visible). Transforms are applied (layout.Tree.BorderBox);
// overflow clips of ancestors are not (such a frame keeps rendering).
// Unknown geometry (no layout yet) counts as visible.
func (ds *docState) hiddenForThrottling() bool {
	child := ds
	var r geom.Rect // in child.parent's client coordinates
	first := true
	for depth := 0; child.parent != nil && depth < maxThrottleDepth; depth++ {
		par := child.parent
		t := par.tree
		if t == nil || par.unloaded || child.frameEl == nil {
			return false
		}
		bb, ok := t.BorderBox(child.frameEl)
		if !ok {
			return true // display: none or not rendered
		}
		bb = bb.Translate(-par.scrollX, -par.scrollY)
		if first {
			r, first = bb, false
		} else {
			// r was in child's client coordinates: child's viewport
			// starts at its frame element's content box
			off := bb.Min
			if cr, ok := par.frameContentRect(child.frameEl); ok {
				off = geom.Pt(cr.Min.X-par.scrollX, cr.Min.Y-par.scrollY)
			}
			r = r.Translate(off.X, off.Y)
		}
		var vw, vh float64
		if par.parent != nil {
			vw, vh = par.frameW, par.frameH
		} else {
			vp := par.viewport()
			vw, vh = vp.W, vp.H
		}
		if !(vw > 0 && vh > 0) {
			return false
		}
		// edge-inclusive intersection with par's viewport
		if r.Max.X < 0 || r.Max.Y < 0 || r.Min.X > vw || r.Min.Y > vh {
			return true
		}
		r = geom.Rect{Min: geom.Pt(max(r.Min.X, 0), max(r.Min.Y, 0)), Max: geom.Pt(min(r.Max.X, vw), min(r.Max.Y, vh))}
		child = par
	}
	return false
}
