package engine

import (
	"time"
	"weak"

	"browser/internal/gctune"
	"browser/layout"
)

// Background tabs: what a hidden page (SetVisible(false)) still does and
// keeps.
//
// Rendering. A hidden page paints nothing (renderStep), and like every
// browser it runs no requestAnimationFrame callbacks: they stay queued
// and run in the first frame after the page is shown again. Its rendering
// steps (style, layout, rendering observers, CSS animation events, lazy
// image loading) run at most once per hiddenFrameInterval instead of
// every frame, so a background tab whose scripts keep changing the
// document costs one layout a second, not sixty. Layout forced by script
// (offsetWidth, getBoundingClientRect) is not delayed.
//
// Memory. The pixels go at once (framemem.go: frames, bands, compositor
// buffers). A page that stays hidden for hiddenTrimAfter also drops what
// is cheap to rebuild when it is shown: the decoded bitmaps of still
// images (their encoded bytes are kept; they are decoded again right
// before they are painted, imagebudget.go), rasterized SVG images and the
// paint cache (image reductions and resampled copies, paintcache.go),
// also in its back/forward cache. From then on, until it is shown, still
// images that arrive are not decoded either (decodeBudgeted returns them
// deferred, as when the image budget is full): a page loading in the
// background holds their encoded bytes only. Script that needs pixels
// (canvas drawImage, createImageBitmap) still decodes on demand.
//
// Layout. Under memory pressure (TrimMemory) a hidden page gives back
// its layout trees and display lists as well, and from then on its
// rendering steps bring styles up to date but lay nothing out: layout
// comes back when a script or the browser asks for it, or when the page
// is shown (hiddenlayout.go, which also has a timer for it, turned off).
//
// Nothing a script can observe changes except timing that browsers do
// not promise for hidden documents.
//
// State (loop goroutine): Page.hidden; Page.hidAt, when the page was
// hidden (zero while visible); Page.hideGen, bumped at every change, for
// timers armed at one visibility state to recognise that it ended.
// Other policies for background tabs (timer throttling) read these
// rather than keeping their own copy.

var (
	// hiddenFrameInterval is the least time between two rendering steps
	// of a hidden page (a variable for tests).
	hiddenFrameInterval = time.Second
	// hiddenTrimAfter is how long a page stays hidden before trimHidden
	// (a variable for tests; <= 0: never). Phones trim sooner.
	hiddenTrimAfter = 30 * time.Second
)

func init() {
	if gctune.BudgetScale() < 1 { // a phone (mobilemem.go)
		hiddenTrimAfter = 10 * time.Second
	}
}

// noteVisibility is called by SetVisible after p.hidden changed (loop
// goroutine): it ends the trimmed state of a page that is shown and
// schedules the trim of one that was hidden.
func (p *Page) noteVisibility() {
	p.hideGen++
	p.hidAt = time.Time{}
	p.hidTrimmed.Store(false)
	p.layoutVisibility() // hiddenlayout.go
	if p.hidden {
		p.hidAt = time.Now()
	}
	if !p.hidden || hiddenTrimAfter <= 0 {
		return
	}
	gen := p.hideGen
	// (weak: a pending timer must not keep a closed page alive)
	wp := weak.Make(p)
	time.AfterFunc(hiddenTrimAfter, func() {
		p := wp.Value()
		if p == nil {
			return
		}
		p.post("rendering", func() {
			if p.hidden && p.hideGen == gen {
				p.trimHidden()
			}
		})
	})
}

// trimHidden frees the decoded images and cached paint of a page that
// has been hidden for hiddenTrimAfter (loop goroutine).
func (p *Page) trimHidden() {
	if p.printDoc != nil {
		// a print session paints its laid-out job later, without the
		// paint pass that decodes discarded bitmaps again
		return
	}
	p.hidTrimmed.Store(true)
	for _, d := range p.allDocs() {
		for i := 0; i < paintCacheEntries && d.pcache.evictLRU(d, ^uint64(0)); i++ {
		}
		layout.TrimPaintCache(d.doc, -1)
		d.evictDecoded()
	}
	p.bfTrimImages()
}

// syncRoom reports whether the current paint pass may still decode a
// bitmap on the event loop. One cheap decode (cheapDecode) is short, but a
// page shown again after trimHidden has dozens in its first frame: the
// decodes of one pass together stay within about syncDecodeMax, and the
// rest run on worker goroutines and show a frame or two later (as
// Chromium's image decodes do after a tab switch).
func (m *pageMem) syncRoom() bool {
	if m.syncAt != m.tick {
		m.syncAt, m.syncSpent = m.tick, 0
	}
	return m.syncSpent < time.Duration(syncDecodeMax.Load())
}

// evictDecoded discards every decoded bitmap of d that can be made
// again: still raster images that kept their encoded bytes, and SVG
// images rasterized for canvas. Animated images keep their frames.
func (d *docState) evictDecoded() {
	for _, e := range d.images {
		if e.raster != nil && e.rasterCost > 0 {
			d.releaseImageBytes(e.rasterCost)
			e.raster, e.rasterCost = nil, 0
		}
		if e.rgba != nil && !e.evicted && !e.decoding && e.enc != nil && e.cost > 0 {
			d.evictImage(e)
		}
	}
}
