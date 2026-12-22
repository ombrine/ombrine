package engine

import (
	"image"
	"math"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/style"
	"browser/svg"
	"browser/webapi"
)

// SMIL animation (svg/README.md): every document owns an svg.Timeline
// attached to its style.Resolver, so layout's inline-SVG rendering and
// hit testing see the animated values. The timeline starts at
// DOMContentLoaded and is advanced once per rendering step, after CSS
// animations and before layout. Documents without animation elements
// never create or update one (smilState.seen stays false: it is set by
// nodeInserted when an animation element is connected).
//
// SVG documents used as images (<img src=a.svg>, CSS images) animate
// through the svg.DocumentClock implementation of the resource provider:
// their time starts when they are first painted, and while an animated
// image document keeps being painted the engine repaints at display rate.

type smilState struct {
	tl      *svg.Timeline
	res     *style.Resolver // resolver tl is attached to
	seen    bool            // an animation element was inserted (sticky)
	started bool            // the first Update ran

	rootsVer uint64      // doc.Version rootsList was computed for
	roots    []*dom.Node // outermost <svg> elements containing animations

	// SVG image documents (DocumentClock)
	seq    uint64 // rendering steps (paint generations)
	images map[*dom.Document]*svgImageClock
}

type svgImageClock struct {
	start    time.Time
	animated bool
	lastSeq  uint64 // smilState.seq when last painted
	raster   *image.RGBA
	rasterT  float64
}

const maxSVGImageClocks = 256

// smilClock is the clock passed to Timeline.Update (seconds since the
// document was created).
func (ds *docState) smilClock() float64 { return time.Since(ds.start).Seconds() }

// smilTimeline returns the document's timeline, creating and attaching it
// on first use and re-attaching it if the resolver changed.
func (ds *docState) smilTimeline() *svg.Timeline {
	s := &ds.smil
	if s.tl == nil {
		s.tl = svg.NewTimeline()
	}
	if ds.res != nil && s.res != ds.res {
		if s.res != nil {
			svg.AttachTimeline(s.res, nil)
		}
		svg.AttachTimeline(ds.res, s.tl)
		s.res = ds.res
	}
	return s.tl
}

// smilDestroy detaches the timeline (document destroyed).
func (ds *docState) smilDestroy() {
	s := &ds.smil
	if s.res != nil {
		svg.AttachTimeline(s.res, nil)
		s.res = nil
	}
	s.images = nil
	s.roots = nil
}

// smilNoteInserted is called by nodeInserted for SVG elements.
func (ds *docState) smilNoteInserted(n *dom.Node) {
	switch n.LocalName {
	case "animate", "set", "animateTransform", "animateMotion", "animateColor":
		ds.smil.seen = true
	}
}

// smilActive reports whether the document timeline is in use.
func (ds *docState) smilActive() bool {
	return ds.smil.seen && ds.dclFired && !ds.unloaded && ds.res != nil
}

// updateSMIL advances the document timeline and the clocks of animated SVG
// images and schedules the repaint (rendering step, before layout).
func (ds *docState) updateSMIL() {
	if ds.unloaded || ds.res == nil {
		return
	}
	ds.updateSVGImages()
	if !ds.smilActive() {
		return
	}
	tl := ds.smilTimeline()
	ds.smil.started = true
	var changed bool
	ds.p.safely("smil", func() { changed = tl.Update(ds.doc, ds.smilClock()) })
	for _, ev := range tl.TakeEvents() {
		ds.queueTimeEvent(ev)
	}
	if !changed {
		return
	}
	if tl.AffectsLayout() || ds.tree == nil {
		ds.resGen++ // relayout and full repaint
		return
	}
	ds.markSMILDirty()
}

// markSMILDirty adds the boxes of the outermost <svg> elements that
// contain animations to the repaint region (the whole viewport if none
// has a box).
func (ds *docState) markSMILDirty() {
	s := &ds.smil
	if s.rootsVer != ds.doc.Version || s.roots == nil {
		s.rootsVer = ds.doc.Version
		s.roots = smilRoots(ds.doc)
	}
	var r geom.Rect
	found := false
	for _, n := range s.roots {
		if !n.IsConnected() {
			continue
		}
		b, ok := ds.tree.BorderBox(n)
		if !ok || b.Empty() {
			continue
		}
		// generous margin: strokes, markers and filters may paint outside
		b = b.Inset(-8, -8, -8, -8)
		if !found {
			r, found = b, true
		} else {
			r = r.Union(b)
		}
	}
	if !found {
		ds.animFull = true
		return
	}
	if ds.animRect.Empty() {
		ds.animRect = r
	} else {
		ds.animRect = ds.animRect.Union(r)
	}
	ds.animPending = true
}

// smilRoots returns the outermost <svg> elements containing animation
// elements (the document element when it is the svg root). Bounded walk.
func smilRoots(doc *dom.Document) []*dom.Node {
	seen := map[*dom.Node]bool{}
	roots := []*dom.Node{}
	count := 0
	doc.Walk(func(n *dom.Node) bool {
		count++
		if count > svg.MaxAnimScanNodes || len(roots) > 256 {
			return false
		}
		if n.Type != dom.ElementNode || n.Namespace != dom.NamespaceSVG {
			return true
		}
		switch n.LocalName {
		case "animate", "set", "animateTransform", "animateMotion", "animateColor":
		default:
			return true
		}
		var root *dom.Node
		depth := 0
		for a := n.Parent; a != nil && depth < 4096; a = a.Parent {
			depth++
			if a.Type == dom.ElementNode && a.Namespace == dom.NamespaceSVG && a.LocalName == "svg" {
				root = a
			}
		}
		if root != nil && !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
		return false
	})
	return roots
}

// queueTimeEvent dispatches a SMIL beginEvent/endEvent/repeatEvent
// (non-bubbling, not cancelable TimeEvent) at the animation element.
func (ds *docState) queueTimeEvent(e svg.AnimationEvent) {
	if e.Target == nil || e.Type == "" {
		return
	}
	ev := dom.NewEvent(e.Type, false, false)
	ev.IsTrusted = true
	ev.Interface = "TimeEvent"
	ev.Detail = &webapi.EventData{Detail: e.Detail}
	target := e.Target
	ds.post("dom-manipulation", func() {
		ds.p.safely("dispatch "+ev.Type, func() { ds.win.DispatchEvent(target, ev) })
	})
}

// smilTrigger resolves event-based begin/end conditions after a trusted
// DOM event (called from dispatch).
func (ds *docState) smilTrigger(target *dom.Node, typ, key string) {
	if target == nil || !ds.smilActive() || !ds.smil.started {
		return
	}
	switch typ {
	case "beginEvent", "endEvent", "repeatEvent":
		return // the timeline propagates its own events
	}
	tl := ds.smil.tl
	now := ds.smilClock()
	ds.p.safely("smil trigger", func() {
		tl.Trigger(target, typ, now)
		if key != "" {
			tl.TriggerAccessKey(key, now)
		}
	})
	ds.p.dirty = true // the next rendering step runs Update
}

// smilDue reports whether the document needs a rendering step for SMIL
// now: an animation is active (display rate), a scheduled begin is due,
// the timeline must start, or an animated SVG image is on screen.
func (ds *docState) smilDue() bool {
	if ds.unloaded || ds.p.hidden {
		return false
	}
	if ds.svgImagesAnimating() {
		return true
	}
	if !ds.smilActive() {
		return false
	}
	if !ds.smil.started {
		return true
	}
	now := ds.smilClock()
	t, ok := ds.smil.tl.NextUpdate(now)
	return ok && t <= now
}

// smilWake returns how long until the next scheduled SMIL update.
func (ds *docState) smilWake() (time.Duration, bool) {
	if ds.unloaded || ds.p.hidden || !ds.smilActive() || !ds.smil.started {
		return 0, false
	}
	now := ds.smilClock()
	t, ok := ds.smil.tl.NextUpdate(now)
	if !ok {
		return 0, false
	}
	d := time.Duration((t - now) * float64(time.Second))
	if d < 0 || math.IsNaN(t) {
		d = 0
	}
	return d, true
}

// ---------------------------------------------------------------------------
// SVG documents as images

// SVGDocumentTime implements svg.DocumentClock: seconds since the image
// document was first painted by this document.
func (pr provider) SVGDocumentTime(doc *dom.Document) (float64, bool) {
	ds := pr.ds
	if doc == nil || ds.unloaded {
		return 0, false
	}
	c := ds.svgImageClock(doc)
	c.lastSeq = ds.smil.seq
	if !c.animated {
		return 0, false
	}
	return time.Since(c.start).Seconds(), true
}

func (ds *docState) svgImageClock(doc *dom.Document) *svgImageClock {
	s := &ds.smil
	if c := s.images[doc]; c != nil {
		return c
	}
	if s.images == nil || len(s.images) >= maxSVGImageClocks {
		s.images = map[*dom.Document]*svgImageClock{}
	}
	c := &svgImageClock{start: time.Now(), animated: svg.HasAnimations(doc), lastSeq: s.seq}
	s.images[doc] = c
	return c
}

// svgImagesAnimating reports whether an animated SVG image was painted in
// the last rendering step.
func (ds *docState) svgImagesAnimating() bool {
	s := &ds.smil
	for _, c := range s.images {
		if c.animated && c.lastSeq+1 >= s.seq {
			return true
		}
	}
	return false
}

// updateSVGImages schedules the repaint of animated SVG images: a full
// repaint, or a relayout when one is used as a CSS image (layout caches
// their rasters per tree).
func (ds *docState) updateSVGImages() {
	s := &ds.smil
	if len(s.images) == 0 || ds.p.hidden {
		s.seq++
		return
	}
	animating := false
	bg := false
	for doc, c := range s.images {
		if !c.animated || c.lastSeq+1 < s.seq {
			continue
		}
		animating = true
		for _, e := range ds.images {
			if e.svg == doc && e.bgUse {
				bg = true
				break
			}
		}
	}
	s.seq++
	if !animating {
		return
	}
	if bg {
		ds.resGen++
		return
	}
	ds.animFull = true
}

// animatedSVGRaster returns the current frame of an animated SVG image for
// canvas drawImage (nil if doc has no animations).
func (ds *docState) animatedSVGRaster(doc *dom.Document, w, h int) *image.RGBA {
	c := ds.svgImageClock(doc)
	if !c.animated {
		return nil
	}
	t := time.Since(c.start).Seconds()
	if c.raster != nil && c.raster.Rect.Dx() == w && c.raster.Rect.Dy() == h && math.Abs(t-c.rasterT) < 0.004 {
		return c.raster
	}
	var img *image.RGBA
	ds.p.safely("svg raster", func() { img = svg.RenderDocumentAt(doc, w, h, restrictSVGImage(provider{ds}), t) })
	if img != nil {
		c.raster, c.rasterT = img, t
	}
	return img
}

// SVGTimeline implements webapi's optional SVG timeline host extension:
// the document timeline and the clock value used for Update (read now).
// Script calls that change the timeline (beginElement, pauseAnimations,
// ...) are followed by Host.RequestRender, so they take effect at the
// next rendering step.
func (h webHost) SVGTimeline() (*svg.Timeline, float64) {
	ds := h.ds
	if ds.unloaded {
		return nil, 0
	}
	return ds.smilTimeline(), ds.smilClock()
}
