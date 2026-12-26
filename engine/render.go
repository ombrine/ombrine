package engine

import (
	"context"
	"image"
	"math"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

const renderBlockLimit = 3 * time.Second

// renderingObserver is implemented by script windows with ResizeObserver,
// IntersectionObserver and matchMedia listeners (webapi).
type renderingObserver interface {
	UpdateRenderingObservers()
}

// layoutTree brings style and layout up to date and returns the tree.
func (ds *docState) layoutTree() *layout.Tree {
	if ds.unloaded || ds.p.aborting() {
		return ds.tree
	}
	if ds.p.hl.held.Load() {
		// a hidden page that gave its layout back is asked for it
		// (hiddenlayout.go)
		ds.p.layoutDemand()
	}
	ds.syncViewportMeta() // viewport.go: a meta viewport parsed since the last frame
	vp := ds.viewport()
	if ds.tree != nil && ds.treeVer == ds.renderVer() && ds.treeRes == ds.resGen && ds.treeSheets == ds.sheetGen && ds.treeVP == vp {
		return ds.tree
	}
	if ds.layoutBusy {
		return ds.tree
	}
	ds.layoutBusy = true
	defer func() { ds.layoutBusy = false }()
	defer ds.p.guardLayout()() // membudget.go
	if ds.treeVP != vp {
		ds.res.SetMedia(ds.mediaEnv())
	}
	ds.cbFlush() // keyed content-blocking selectors found since the last frame (contentblock.go)
	ver, res, sheets, anim, img, font := ds.renderVer(), ds.resGen, ds.sheetGen, ds.animGen, ds.imgGen, ds.fontGen
	var styleL, styleP uint64
	ds.p.safely("style", func() { styleL, styleP = ds.res.Settle() })
	stale := false // the previous tree may be half updated (a panic)
	// animOnly: every resGen bump since the tree was built came from
	// animated styles, which the resolver restyles and diffs like any
	// other style change (the layout and paint generations tell)
	animOnly := res-ds.treeRes == anim-ds.treeAnim
	if ds.tree != nil && animOnly && ds.treeSheets == sheets && ds.treeVP == vp && styleL == ds.treeStyleL {
		// only element states changed (Version bumps without mutation
		// records), and the resolver restyled what depends on them
		reuse := styleP == ds.treeStyleP
		if !reuse {
			// paint-only style changes: a layout tree that can update
			// its boxes in place skips relayout (see engine/TODO.md)
			if rp, ok := any(ds.tree).(interface{ RestylePaint([]*dom.Node) bool }); ok {
				done := false
				ds.p.safely("restyle", func() { reuse, done = rp.RestylePaint(ds.res.PaintChanges()), true })
				stale = !done
			}
		}
		if reuse {
			if styleP != ds.treeStyleP {
				// the tree changed in place: cached tiles must compare
				// their band hashes again
				ds.p.tiles.recheck(ds)
			}
			ds.treeVer, ds.treeStyleP = ver, styleP
			ds.treeRes, ds.treeAnim = res, anim
			return ds.tree
		}
	}
	var t *layout.Tree
	// incremental layout: unchanged subtrees of the previous tree are
	// reused (layout/incremental.go). Animated styles alone (every
	// animation frame) change style pointers, which the carry-over
	// compares: they keep the tree. <img> display changes (image
	// arrivals) rebuild the boxes of those elements only
	// (layout.Tree.NoteImagesChanged), web font changes those of the
	// text using the changed families (layout.Tree.NoteFontsChanged:
	// every change of the font database goes through fontsChanged);
	// other resource changes (SVG documents of unknown users, dark mode)
	// lay out afresh.
	imgOnly := res-ds.treeRes == anim-ds.treeAnim+img-ds.treeImg+font-ds.treeFont && !ds.imgDirtyAll && !ds.fontFamsAll
	prev := ds.tree
	if ds.treeRes != res && !imgOnly || stale {
		prev = nil
	}
	nImg, allImg := len(ds.imgDirty), ds.imgDirtyAll // (layout may add more: kept for the next)
	nFont, allFont := len(ds.fontFams), ds.fontFamsAll
	if prev != nil && img != ds.treeImg {
		prev.NoteImagesChanged(ds.imgDirty)
	}
	if prev != nil && (font != ds.treeFont || nFont > 0) {
		// (with the generation the database reached: a change made
		// some other way makes the layout start from scratch)
		prev.NoteFontsChanged(ds.fontFams, ds.fontDB().Generation())
	}
	ds.layouts++
	ds.p.safely("layout", func() { t = layout.Relayout(prev, ds.doc, ds.res, provider{ds}, vp) })
	if t == nil && prev != nil {
		// a panic while reusing the previous tree leaves it unusable
		ds.p.safely("layout", func() { t = layout.Relayout(nil, ds.doc, ds.res, provider{ds}, vp) })
	}
	if t == nil {
		return ds.tree
	}
	// element scroll offsets live in the engine (user scrolling and the
	// webapi ElementScroller hook both go through setElementScroll)
	for n, s := range ds.elemScroll {
		if !n.IsConnected() {
			delete(ds.elemScroll, n)
			continue
		}
		t.SetScroll(n, s[0], s[1])
		nx, ny := t.ScrollPosition(n)
		if nx != s[0] || ny != s[1] {
			ds.elemScroll[n] = [2]float64{nx, ny}
			ds.elemScrollGen++
			if t.IsScrollContainer(n) || (n.IsHTMLElement("select") && isListBox(n)) {
				ds.pendingScroll(n)
				if ds.smoothScrolls[n] == nil {
					ds.pendingScrollEnd(n)
				}
			}
		}
	}
	t.SetScroll(nil, ds.scrollX, ds.scrollY)
	if ds.parseDone || ds.loadFired {
		nx, ny := t.ScrollPosition(nil)
		if nx != ds.scrollX || ny != ds.scrollY {
			ds.scrollX, ds.scrollY = nx, ny
			ds.pendingScroll(nil)
			if ds.smoothScrolls[nil] == nil {
				ds.pendingScrollEnd(nil)
			}
		}
	}
	if ds.tree != t {
		// the old tree paints no more: its paint memos go (they hold an
		// entry per display item)
		ds.tree.DropPaintMemos()
	}
	ds.tree, ds.treeVer, ds.treeRes, ds.treeSheets, ds.treeVP = t, ver, res, sheets, vp
	ds.treeAnim = anim
	ds.treeImg = img
	ds.imgDirty = append(ds.imgDirty[:0], ds.imgDirty[nImg:]...)
	if allImg {
		ds.imgDirtyAll = false
	}
	// (the families changed before this layout: it used their new faces)
	ds.treeFont = font
	ds.fontFams = append(ds.fontFams[:0], ds.fontFams[nFont:]...)
	if allFont {
		ds.fontFamsAll = false
	}
	ds.treeStyleL, ds.treeStyleP = styleL, styleP
	if ds.restoreScroll != nil {
		ds.tryRestoreScroll(t) // Back/Forward/reload: restore as soon as it fits (doc.go)
	}
	return t
}

// renderBlocked reports whether painting waits for stylesheets.
func (ds *docState) renderBlocked() bool {
	if ds.loadFired || time.Since(ds.start) > renderBlockLimit {
		return false
	}
	for _, sl := range ds.sheets {
		if !sl.applied && sl.renderBlock {
			return true
		}
	}
	if ds.scriptRenderBlocked() {
		return true
	}
	return ds.doc.Body() == nil && !ds.parseDone
}

func (p *Page) wantsFrame() bool {
	if p.cur == nil {
		return false
	}
	if p.dirty || p.scrolled {
		return true
	}
	if p.tiles.more && p.queueLen() == 0 {
		return true // bands to prepaint for the compositor (tiles.go)
	}
	for _, ds := range p.allDocs() {
		if ds.renderThrottled {
			// a hidden cross-origin frame asks for no rendering
			// (framethrottle.go); scroll events still fire
			if len(ds.in.scrollEvents) > 0 || len(ds.in.scrollEndEvents) > 0 || ds.hasSmoothScrolls() {
				return true
			}
			continue
		}
		if ds.in.caretVisible() && ds.in.blinkPhase() != ds.in.paintedPhase {
			return true
		}
		// (a hidden page runs no animation frame callbacks: hiddentrim.go)
		if !p.hidden && ds.win.HasAnimationFrameCallbacks() || ds.renderVer() != ds.frameVer || ds.resGen != ds.frameRes ||
			len(ds.in.scrollEvents) > 0 || len(ds.in.scrollEndEvents) > 0 || ds.hasSmoothScrolls() ||
			ds.animPending || ds.animFull || ds.animationsRunning() || ds.smilDue() {
			return true
		}
	}
	return false
}

// Rendering-step scheduling.
//
// Style and layout are not incremental, so a rendering step costs time
// proportional to the document. While the parser runs, the page renders
// the way Chrome does: not before the first paint is worth it, then only
// at a rate that leaves most of the time to the parser.
//
//   - Before the first rendering step of a document that is still being
//     parsed, nothing is laid out until parsing finishes or
//     firstPaintDelay has passed since the document was created.
//   - While parsing, a step runs at most every parseRenderGap, and not
//     before parseRenderScale times the cost of the previous step has
//     passed since it ended (adaptive back-off: a 200 ms layout of a
//     large partial document lets the parser run for 800 ms).
//   - After parsing, steps run every frameInterval, but never sooner
//     than half the previous step's cost after it ended when that cost
//     exceeds a frame, so a page whose layout takes longer than a frame
//     still leaves time for tasks. The cost excludes animation frame
//     callbacks: a frame that runs them is painted (Chrome semantics).
//
// Frames that are not due for layout still run requestAnimationFrame
// callbacks and CSS animation updates at the normal frame rate.
const (
	firstPaintDelay   = 300 * time.Millisecond
	parseRenderGap    = 100 * time.Millisecond
	parseRenderScale  = 4
	maxRenderBackoff  = 2 * time.Second
	idleRenderBackoff = 2 // after parsing: wait cost/idleRenderBackoff
)

// renderSched is the rendering-step scheduling state of a page.
type renderSched struct {
	end      time.Time     // when the last full rendering step ended
	cost     time.Duration // duration of the last full rendering step
	laidOut  uint64        // generation of the last document laid out by a step
	lightRun time.Time     // last light step (callbacks only)
	// cb is the time the current full step spent in animation frame
	// callbacks; it is not part of cost (Chrome semantics: a frame that
	// runs rAF callbacks is painted, so expensive callbacks must not turn
	// the next frames into light steps that draw but never paint).
	cb time.Duration
}

// parsingDoc reports whether the current top-level document is still
// being parsed.
func (p *Page) parsingDoc() (*docState, bool) {
	ds := p.cur
	return ds, ds != nil && ds.parsing && !ds.parseDone && !ds.aborted && !ds.unloaded
}

// layoutDelay returns how long to wait, from now, before a full
// rendering step is due (0: due now).
func (p *Page) layoutDelay() time.Duration {
	now := time.Now()
	wait := frameInterval - now.Sub(p.lastFrame)
	ds, parsing := p.parsingDoc()
	var gap time.Duration
	switch {
	case parsing && p.sched.laidOut != ds.gen:
		// a parser waiting for the network leaves the loop idle: paint
		// the partial document now (streamparse.go)
		if d := firstPaintDelay - now.Sub(ds.start); d > wait && !ds.parserStarved() {
			wait = d
		}
	case parsing:
		gap = max(parseRenderGap, parseRenderScale*p.sched.cost)
	case p.sched.cost > frameInterval && p.queueLen() > 0:
		// Only back off after an expensive full step when tasks are
		// waiting on the queue; sleeping while the loop is idle wastes
		// frame budget and drops animation frames.
		gap = p.sched.cost / idleRenderBackoff
	}
	gap = min(gap, maxRenderBackoff)
	if p.hidden {
		// a background tab: one rendering step per hiddenFrameInterval
		// (hiddentrim.go)
		gap = max(gap, hiddenFrameInterval)
	}
	if d := gap - now.Sub(p.sched.end); d > wait {
		wait = d
	}
	return max(wait, 0)
}

// frameWait is how long the event loop may sleep before the next
// rendering step (light or full) is due, given that one is wanted.
func (p *Page) frameWait() time.Duration {
	d := p.layoutDelay()
	if d > 0 && p.wantsLightFrame() {
		if l := frameInterval - time.Since(p.lastFrame); l < d {
			d = l
		}
	}
	return d
}

// wantsLightFrame reports whether animation frame callbacks or CSS
// animations want a light (callbacks-only) step while layout is backed
// off. After parsing, documents with animation frame callbacks wait for
// a full step instead of running rAF without painting (which discards
// canvas/WebGL draws and halves presented FPS).
func (p *Page) wantsLightFrame() bool {
	if p.hidden {
		return false // hiddentrim.go
	}
	_, parsing := p.parsingDoc()
	want := false
	for _, ds := range p.allDocs() {
		if ds.renderThrottled {
			continue
		}
		if ds.win.HasAnimationFrameCallbacks() {
			if !parsing {
				return false
			}
			want = true
		} else if ds.animationsRunning() || ds.hasSmoothScrolls() {
			want = true
		}
	}
	return want
}

// maybeRender runs a rendering step if one is due.
func (p *Page) maybeRender(force bool) bool {
	if p.closing.Load() {
		return false
	}
	if !force && !p.wantsFrame() {
		return false
	}
	if !force && p.layoutDelay() > 0 {
		if time.Since(p.lastFrame) < frameInterval || !p.wantsLightFrame() {
			return false
		}
		// layout is not due yet: run the callbacks of this frame only
		p.lastFrame = time.Now()
		p.gpuHintFrame() // gpuhint.go: WebGL frame timing
		p.safely("render", p.lightStep)
		return true
	}
	start := time.Now()
	p.lastFrame = start
	p.sched.cb = 0
	p.gpuHintFrame() // gpuhint.go
	p.safely("render", p.renderStep)
	p.safely("platform", p.afterRender)
	p.sched.end = time.Now()
	p.sched.cost = max(p.sched.end.Sub(start)-p.sched.cb, 0)
	if ds := p.cur; ds != nil && ds.tree != nil {
		p.sched.laidOut = ds.gen
		if ds.shownAt.IsZero() && !p.hidden { // a background tab shows nothing yet (SetVisible)
			ds.shownAt = p.sched.end
		}
	}
	return true
}

// lightStep is the part of a rendering step that does not lay out:
// scroll events, animation frame callbacks and the CSS animation and
// SMIL timelines.
func (p *Page) lightStep() {
	ds := p.cur
	if ds == nil {
		return
	}
	now := time.Now()
	for _, d := range p.allDocs() {
		if d.unloaded {
			continue
		}
		d.advanceSmoothScrolls(now)
		d.fireScrollEvents()
		if d.unloaded || p.closing.Load() {
			continue
		}
		d.fireScrollEndEvents()
		if d.unloaded || p.closing.Load() {
			continue
		}
		if !d.renderThrottled { // hidden cross-origin frame (framethrottle.go)
			d.updateWebAnimations() // waapi.go: before animation frame callbacks
			if d.win.HasAnimationFrameCallbacks() && !d.scriptRenderBlocked() && !p.hidden {
				ts := float64(time.Since(d.start).Microseconds()) / 1000
				d.win.RunAnimationFrameCallbacks(ts)
				d.checkpoint()
			}
			d.commitWebAnimations() // waapi.go: pending play/pause tasks
			d.updateAnimations()
			d.updateSMIL()
		}
		d.tree.RememberPositionOptions() // anchor positioning: the layouts since the last frame
		if p.cur != ds {
			return
		}
	}
}

// renderStep is "update the rendering" for the page and its frames:
// scroll events, animation frame callbacks, layout, rendering observers
// and painting (only the animated image boxes when nothing else changed).
func (p *Page) renderStep() {
	p.tiles.more = false // (set again by paintTiled: tiles.go)
	ds := p.cur
	if ds == nil {
		return
	}
	now := time.Now()
	docs := p.allDocs()
	for _, d := range docs {
		if d.unloaded {
			continue
		}
		d.advanceSmoothScrolls(now)
		d.fireScrollEvents()
		if d.unloaded || p.closing.Load() {
			continue
		}
		d.fireScrollEndEvents()
		if d.unloaded || p.closing.Load() {
			continue
		}
		if !d.renderThrottled { // hidden cross-origin frame (framethrottle.go)
			d.updateWebAnimations() // waapi.go: before animation frame callbacks
			if d.win.HasAnimationFrameCallbacks() && !d.scriptRenderBlocked() && !p.hidden {
				cbStart := time.Now()
				ts := float64(cbStart.Sub(d.start).Microseconds()) / 1000
				d.win.RunAnimationFrameCallbacks(ts)
				d.checkpoint()
				p.sched.cb += time.Since(cbStart)
			}
			d.commitWebAnimations() // waapi.go: pending play/pause tasks
			d.updateAnimations()
			d.updateSMIL()
		}
		if p.cur != ds {
			return
		}
	}
	if ds.doc.Version != ds.titleVer {
		ds.titleVer = ds.doc.Version
		t := ds.doc.Title()
		if t != p.title {
			p.title = t
			p.histSnap.dirty.Store(true) // the current entry's title (sessionhist.go)
			if p.cfg.OnTitle != nil {
				p.cfg.OnTitle(t)
			}
		}
		if p.cfg.Profile != nil && t != "" && t != ds.histTitle && ds.historyTitled() {
			ds.histTitle = t
			p.cfg.Profile.History().SetTitle(p.urlStr, t)
		}
	}
	p.vvCheck(ds) // viewport.go: <meta name="viewport">
	if ds.renderBlocked() {
		return
	}
	if p.layoutHeld() {
		// a hidden page that gave its layout back lays out on demand
		// only (hiddenlayout.go): styles, and what follows that needs
		// no layout
		p.settleHeld()
	}
	tree := ds.stepTree()
	if tree != nil {
		ds.updateFrameSizes()
		ds.flushAutofocus(tree)
	}
	if p.cfg.Spell != nil {
		for _, d := range p.allDocs() {
			if !d.unloaded {
				d.spellTick() // spellcheck.go
			}
		}
	}
	for _, d := range p.allDocs() {
		if !d.unloaded {
			d.tree.RememberPositionOptions() // anchor positioning: last successful position options
		}
	}
	for _, d := range p.allDocs() {
		if ro, ok := d.win.(renderingObserver); ok && !d.unloaded && d.tree != nil {
			// ResizeObserver, IntersectionObserver and matchMedia change
			// events, once per rendering step after layout; callbacks may
			// change the DOM, so layout is brought up to date again
			p.safely("rendering observers", ro.UpdateRenderingObservers)
			d.checkpoint()
			if p.cur != ds {
				return
			}
		}
	}
	tree = ds.stepTree()
	if tree != nil {
		ds.updateFrameSizes()
		ds.afValidateMenu()       // autofill dropdown: still on screen (autofill.go)
		p.updateFrameThrottling() // framethrottle.go: from the next step
	}
	for _, d := range p.allDocs() {
		d.startNearLazyImages() // lazyimg.go
	}
	// animation-only frames repaint just the animated boxes
	animOnly := !p.dirty && ds.animPending && !ds.animFull
	docs = p.allDocs()
	for _, d := range docs {
		if d.renderVer() != d.frameVer || d.resGen != d.frameRes || d.in.caretVisible() && d.in.blinkPhase() != d.in.paintedPhase {
			animOnly = false
		}
		if d != ds && (d.animPending || d.animFull) {
			animOnly = false
		}
	}
	// content: something other than the top-level viewport scroll offset
	// changed since the last frame (tile cache invalidation)
	content := p.dirty
	for _, d := range docs {
		if d.renderVer() != d.frameVer || d.resGen != d.frameRes {
			content = true
		}
		if d != ds && (d.animPending || d.animFull || d.in.caretVisible() && d.in.blinkPhase() != d.in.paintedPhase) {
			content = true
		}
	}
	// animated images and SMIL animations change pixels without bumping
	// doc.Version or resGen (the flags are taken below): bump paintGen so
	// FrameState (vpcache.go) and compAnimCache (companim.go) notice.
	for _, d := range docs {
		if d.animPending || d.animFull || d.smilDue() {
			d.paintGen++
		}
	}
	animRect, animFull, _ := ds.takeAnimDirty()
	for _, d := range docs {
		if d != ds {
			d.takeAnimDirty()
		}
		d.frameVer, d.frameRes = d.renderVer(), d.resGen
		d.in.paintedPhase = d.in.blinkPhase()
	}
	if (content || p.scrolled) && !p.layoutHeld() {
		p.textFrame() // text mode (textgrid.go)
	}
	p.dirty, p.scrolled = false, false
	if p.cfg.OnFrame == nil || tree == nil || p.hidden {
		// hidden (background tab): no painting; SetVisible(true) marks
		// the page dirty and the next step paints afresh
		p.direct.valid = false
		return
	}
	if t := p.cfg.Tracer; t != nil {
		t.Begin("paint")
		defer t.End("paint")
	}
	p.frameDmgOK = false // (set by the partial paths below)
	p.paintSeq++
	if sx, sy, ok := p.snapScroll(ds, tree); ok {
		// a fractional root scroll offset is painted at the nearest
		// whole device pixel (as Chromium snaps the scroll translation),
		// so that the frame can come from the tile cache and the
		// compositor; hit testing and script keep the exact offset
		fx, fy := ds.scrollX, ds.scrollY
		ds.scrollX, ds.scrollY = sx, sy
		tree.SetScroll(nil, sx, sy)
		defer func() {
			ds.scrollX, ds.scrollY = fx, fy
			tree.SetScroll(nil, fx, fy)
		}()
	}
	p.updateVideoLayers(ds, tree)
	p.tiles.noPresent, p.tiles.skipPresent = false, false
	if p.paintTiled(ds, tree, content, animRect, animFull) {
		if p.tiles.skipPresent {
			// the compositor already presented the exact complete frame for
			// this offset (tiles.go / compositor.go)
			p.tiles.skipPresent = false
			p.hl.pending.Store(false)
			return
		}
		if p.tiles.noPresent {
			// a fling raster step or superseded loop frame: the compositor
			// presents (tilefling.go / compositor.go)
			p.tiles.noPresent = false
			p.comp.requestFrame()
			return
		}
		p.deliver()
		return
	}
	p.tiles.stats.direct++
	if p.paintDamaged(ds, tree, content, animRect, animFull) { // damage.go
		p.deliver()
		return
	}
	if animOnly && p.frame != nil && p.frame.Rect.Dx() == p.devW && p.frame.Rect.Dy() == p.devH {
		p.direct.valid = false
		if _, ok := p.paintRegion(ds, tree, animRect); ok {
			p.deliver()
		}
		return
	}
	p.paintFrame(ds, tree)
	p.recordDirect(ds, tree)
	p.deliver()
}

// deliver hands p.frame to OnFrame with the region that changed since the
// last delivered frame (nothing when no pixel changed).
func (p *Page) deliver() {
	p.frames++
	frameGen, presented := p.present(p.frame) // compositor.go
	p.hl.pending.Store(false)                 // hiddenlayout.go: LayoutPending
	if !presented {
		p.clearCompAnims()
		return
	}
	if ds := p.cur; ds != nil {
		p.syncCompAnims(ds, ds.tree, frameGen) // companim.go
	}
}

// paintFrame paints the viewport into the page's frame buffer.
func (p *Page) paintFrame(ds *docState, tree *layout.Tree) *image.RGBA {
	w, h := p.devW, p.devH
	if p.frame == nil || p.frame.Rect.Dx() != w || p.frame.Rect.Dy() != h {
		p.frame = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	ds.paintInto(p.frame, tree, ds.scrollX, ds.scrollY, true)
	return p.frame
}

// paintRegion repaints the document region r (document coordinates) into
// the existing frame buffer and returns the changed device rectangle.
func (p *Page) paintRegion(ds *docState, tree *layout.Tree, r geom.Rect) (image.Rectangle, bool) {
	dpr := p.dpr
	sx, sy := ds.scrollX, ds.scrollY
	dev := image.Rect(int(math.Floor((r.Min.X-sx)*dpr))-1, int(math.Floor((r.Min.Y-sy)*dpr))-1,
		int(math.Ceil((r.Max.X-sx)*dpr))+1, int(math.Ceil((r.Max.Y-sy)*dpr))+1).Intersect(p.frame.Rect)
	if dev.Empty() {
		return dev, false
	}
	img := p.frame
	for y := dev.Min.Y; y < dev.Max.Y; y++ {
		row := img.Pix[img.PixOffset(dev.Min.X, y):img.PixOffset(dev.Max.X, y)]
		for i := range row {
			row[i] = 0xff
		}
	}
	ds.syncAnimBuffers()
	ds.prepareImages(r)
	c := gfx.NewCanvas(img)
	c.SetMipCache(ds.mipCache())
	c.ClipRect(geom.Rect{Min: geom.Pt(float64(dev.Min.X), float64(dev.Min.Y)), Max: geom.Pt(float64(dev.Max.X), float64(dev.Max.Y))})
	c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
	docR := geom.Rect{Min: geom.Pt(float64(dev.Min.X)/dpr+sx, float64(dev.Min.Y)/dpr+sy), Max: geom.Pt(float64(dev.Max.X)/dpr+sx, float64(dev.Max.Y)/dpr+sy)}
	ds.framesPainted = map[*dom.Node]bool{}
	ds.syncSelection(tree)
	c.Save()
	tree.Paint(c, docR)
	c.Restore()
	ds.paintFrames(c)
	ds.paintEditing(c)
	c.SetTransform(geom.Scale(dpr, dpr))
	ds.paintPopup(c)
	return dev, true
}

// paintInto paints the document with the given scroll offset; overlays
// adds caret, selection and popups.
func (ds *docState) paintInto(img *image.RGBA, tree *layout.Tree, sx, sy float64, overlays bool) {
	fillWhite(img)
	ds.syncAnimBuffers()
	dpr := ds.p.dpr
	vw, vh := float64(img.Rect.Dx())/dpr, float64(img.Rect.Dy())/dpr
	ds.prepareImages(geom.RectXYWH(sx, sy, vw, vh))
	if overlays {
		ds.syncSelection(tree)
	} else {
		tree.Selection = nil
	}
	var c *gfx.Canvas
	for workers := rasterWorkers(); ; workers = 1 {
		c = gfx.NewCanvas(img)
		c.SetMipCache(ds.mipCache())
		c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
		ds.framesPainted = map[*dom.Node]bool{}
		c.BeginParallel(workers) // tiles.go
		c.Save()
		// grown vertically like the tile cache's bands so that both cull the
		// same items (pixel-identical results)
		tree.Paint(c, geom.RectXYWH(sx, sy-layout.BandMargin, vw, vh+2*layout.BandMargin))
		c.Restore()
		ds.paintFrames(c)
		c.Flush()
		if workers < 2 || !replayFailed(c) {
			break
		}
		// a panic in parallel rasterization left the image partially
		// painted: paint it again directly (the painter contains panics)
		fillWhite(img)
	}
	if !overlays {
		return
	}
	c = gfx.NewCanvas(img)
	c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
	ds.paintEditing(c)
	c.SetTransform(geom.Scale(dpr, dpr))
	ds.paintPopup(c)
}

func fillWhite(img *image.RGBA) {
	pix := img.Pix
	if len(pix) == 0 {
		return
	}
	row := img.Rect.Dx() * 4
	for i := 0; i < row && i < len(pix); i++ {
		pix[i] = 0xff
	}
	for y := 1; y < img.Rect.Dy(); y++ {
		copy(pix[y*img.Stride:y*img.Stride+row], pix[:row])
	}
}

// paintEditing paints the selection and caret of the focused text field
// (and the spelling markers of checked fields).
func (ds *docState) paintEditing(c *gfx.Canvas) {
	ds.paintSpelling(c) // spellcheck.go
	in := &ds.in
	n := in.editNode
	if n == nil || !n.IsConnected() || ds.doc.Focused() != n {
		ds.paintEditableCaret(c)
		ds.paintBrowseCaret(c) // caretbrowse.go
		return
	}
	g, ok := ds.fieldGeometry(n)
	if !ok {
		return
	}
	r := ds.syncEdit(n)
	c.Save()
	c.ClipRect(g.content.Inset(-2, -2, -2, -2))
	s0, s1 := in.selection()
	if s0 != s1 {
		a := ds.caretRect(n, g, r, s0)
		b := ds.caretRect(n, g, r, s1)
		sel := gfx.SolidRGBA(51, 144, 255, 90)
		if a.Min.Y == b.Min.Y {
			// RTL fields: the selection end may be left of its start
			c.FillRect(geom.Rect{Min: geom.Pt(math.Min(a.Min.X, b.Min.X), a.Min.Y), Max: geom.Pt(math.Max(a.Min.X, b.Min.X), b.Max.Y)}, sel)
		} else {
			c.FillRect(geom.Rect{Min: a.Min, Max: geom.Pt(g.content.Max.X, a.Max.Y)}, sel)
			c.FillRect(geom.Rect{Min: geom.Pt(g.content.Min.X, a.Max.Y), Max: geom.Pt(g.content.Max.X, b.Min.Y)}, sel)
			c.FillRect(geom.Rect{Min: geom.Pt(g.content.Min.X, b.Min.Y), Max: geom.Pt(b.Min.X, b.Max.Y)}, sel)
		}
	}
	if ds.paintPreedit(c, n, g, r) {
		c.Restore()
		return
	}
	on := in.winFocused && in.blinkPhase() == 0
	if on && s0 == s1 && !n.IsReadOnly() {
		cr := ds.caretRect(n, g, r, in.caret)
		cr.Max.X = cr.Min.X + math.Max(1, 1/ds.p.dpr)
		col := gfx.SolidRGBA(0, 0, 0, 255)
		if cs := g.cs; cs != nil {
			cc := cs.Color
			if !cs.CaretColor.Auto {
				cc = cs.CaretColor.Color
			}
			col = gfx.SolidRGBA(cc.R, cc.G, cc.B, 255)
		}
		c.FillRect(cr, col)
	}
	c.Restore()
}

// ---------------------------------------------------------------------------
// Screenshots and idle detection

// WaitIdle waits until the current document fired load, no fetches are in
// flight and the task queue has been quiet for a short while.
func (p *Page) WaitIdle(ctx context.Context) error {
	quiet := 0
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return ErrClosed
		case <-tick.C:
		}
		idle := false
		ok := p.do(ctx, "probe", func(d *Doc) {
			ds := d.ds
			p.mu.Lock()
			nav := p.nav
			p.mu.Unlock()
			idle = ds != nil && nav == nil && (ds.loadFired || ds.aborted) && p.fetch.inflight.Load() == 0 &&
				time.Since(p.busyUntil) > 30*time.Millisecond && !p.comp.animating()
			for _, d := range p.allDocs() {
				if d.hasSmoothScrolls() || len(d.in.scrollEvents) > 0 || len(d.in.scrollEndEvents) > 0 {
					idle = false
				}
				if d.lazyCheckDue() {
					idle = false // a rendering step decides which lazy images load
					p.dirty = true
				}
			}
		})
		if !ok {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return ErrClosed
		}
		if idle {
			quiet++
			if quiet >= 3 {
				return nil
			}
		} else {
			quiet = 0
		}
	}
}

// Screenshot waits for load and idle (bounded by ctx) and returns the
// viewport rendered at the current DPR. If ctx expires first, whatever is
// rendered so far is returned.
func (p *Page) Screenshot(ctx context.Context) (*image.RGBA, error) {
	return p.capture(ctx, false)
}

// ScreenshotFull is Screenshot of the whole document height (capped at
// 16384 CSS px).
func (p *Page) ScreenshotFull(ctx context.Context) (*image.RGBA, error) {
	return p.capture(ctx, true)
}

const (
	// lazyCaptureWait bounds how long a full-page capture waits for
	// loading="lazy" images in the captured area to finish loading.
	lazyCaptureWait      = 5 * time.Second
	maxLazyCaptureRounds = 4
)

func (p *Page) capture(ctx context.Context, full bool) (*image.RGBA, error) {
	_ = p.WaitIdle(ctx)
	return p.snapshotWith(ctx, full)
}

// Snapshot renders the current state immediately (no waiting for load).
// For full-page captures (full == true), deferred loading="lazy" images
// inside the captured area are started and awaited (bounded) before
// painting, and the viewport scrollbar is omitted.
func (p *Page) Snapshot(full bool) (*image.RGBA, error) {
	return p.snapshotWith(context.Background(), full)
}

func (p *Page) snapshotWith(ctx context.Context, full bool) (*image.RGBA, error) {
	if full {
		p.prepareForFullCapture(ctx)
	}
	ch := make(chan *image.RGBA, 1)
	if !p.post("rendering", func() {
		var out *image.RGBA
		p.safely("snapshot", func() { out = p.snapshot(full) })
		ch <- out
	}) {
		return nil, ErrClosed
	}
	t := time.NewTimer(15 * time.Second)
	defer t.Stop()
	select {
	case img := <-ch:
		if img == nil {
			return nil, ErrClosed
		}
		return img, nil
	case <-t.C:
		return nil, context.DeadlineExceeded
	case <-p.done:
		return nil, ErrClosed
	}
}

// fullCaptureHeight returns the CSS height and device pixel height of a
// full-page capture of ds's layout tree (capped at 16384 CSS px and
// 120M device pixels).
func (p *Page) fullCaptureHeight(ds *docState, tree *layout.Tree) (cssH float64, devH int) {
	_, dh := tree.DocumentSize()
	dh = math.Min(math.Max(dh, ds.viewport().H), 16384)
	hpx := int(math.Ceil(dh * p.dpr))
	if p.devW > 0 && int64(p.devW)*int64(hpx) > 120_000_000 {
		hpx = 120_000_000 / p.devW
	}
	if hpx < 1 {
		hpx = 1
	}
	return float64(hpx) / p.dpr, hpx
}

// startCaptureLazyImages starts deferred loading="lazy" images whose
// boxes intersect the full-page capture area [0, vp.W] x [0, capH]
// (treating the whole capture area as the viewport for lazy-load
// purposes, as Chromium's full-page screenshot does).
func (p *Page) startCaptureLazyImages() int {
	ds := p.cur
	if ds == nil || ds.unloaded || ds.aborted {
		return 0
	}
	// Lay out with NoScrollbars so box positions and capture height match
	// the full-page screenshot (no scrollbar gutter narrowing lines).
	prev := p.captureNoScrollbars
	p.captureNoScrollbars = true
	defer func() { p.captureNoScrollbars = prev }()
	tree := ds.layoutTree()
	if tree == nil {
		return 0
	}
	vp := ds.viewport()
	capH, _ := p.fullCaptureHeight(ds, tree)
	area := geom.RectXYWH(0, 0, vp.W, capH)
	started := ds.startLazyImagesIn(area)
	for _, sub := range p.allDocs() {
		if sub == ds || sub.unloaded || len(sub.lazy.pending) == 0 {
			continue
		}
		if sub.frameInCaptureArea(area) {
			if st := sub.layoutTree(); st != nil {
				svp := sub.viewport()
				sarea := geom.RectXYWH(sub.scrollX, sub.scrollY, svp.W, svp.H)
				started += sub.startLazyImagesIn(sarea)
			}
		}
	}
	return started
}

// prepareForFullCapture starts loading deferred lazy images in the
// full-page capture area and waits a bounded time for them to finish,
// re-checking a few times in case arrived images shift layout.
func (p *Page) prepareForFullCapture(ctx context.Context) {
	deadline := time.Now().Add(lazyCaptureWait)
	for round := 0; round < maxLazyCaptureRounds; round++ {
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return
		}
		started := 0
		if !p.do(ctx, "rendering", func(d *Doc) {
			started = p.startCaptureLazyImages()
		}) || started == 0 {
			return
		}
		for time.Now().Before(deadline) {
			loading := false
			if !p.do(ctx, "rendering", func(d *Doc) {
				for _, doc := range p.allDocs() {
					if doc.imagesLoading() {
						loading = true
						return
					}
				}
			}) || !loading {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-p.done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}

func (p *Page) snapshot(full bool) *image.RGBA {
	ds := p.cur
	w, h := p.devW, p.devH
	if ds == nil {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		fillWhite(img)
		return img
	}
	ds.fireScrollEvents()
	ds.fireScrollEndEvents()
	if ds.win.HasAnimationFrameCallbacks() {
		ds.win.RunAnimationFrameCallbacks(float64(time.Since(ds.start).Microseconds()) / 1000)
		ds.checkpoint()
	}
	if !full {
		tree := ds.layoutTree()
		if tree == nil {
			img := image.NewRGBA(image.Rect(0, 0, w, h))
			fillWhite(img)
			return img
		}
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		ds.paintInto(img, tree, ds.scrollX, ds.scrollY, true)
		return img
	}
	// Full-page captures omit the viewport scrollbar (no gutter narrowing
	// text and no scrollbar painted over only the top viewport height).
	prevNoSB := p.captureNoScrollbars
	p.captureNoScrollbars = true
	defer func() {
		p.captureNoScrollbars = prevNoSB
		if !prevNoSB && !p.cfg.NoScrollbars && !p.vv.on {
			p.invalidate()
		}
	}()
	tree := ds.layoutTree()
	if tree == nil {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		fillWhite(img)
		return img
	}
	_, hpx := p.fullCaptureHeight(ds, tree)
	img := image.NewRGBA(image.Rect(0, 0, w, hpx))
	ox, oy := ds.scrollX, ds.scrollY
	tree.SetScroll(nil, 0, 0)
	ds.paintInto(img, tree, 0, 0, false)
	tree.SetScroll(nil, ox, oy)
	return img
}
