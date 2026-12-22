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
	if ds.unloaded {
		return ds.tree
	}
	vp := ds.viewport()
	if ds.tree != nil && ds.treeVer == ds.doc.Version && ds.treeRes == ds.resGen && ds.treeSheets == ds.sheetGen && ds.treeVP == vp {
		return ds.tree
	}
	if ds.layoutBusy {
		return ds.tree
	}
	ds.layoutBusy = true
	defer func() { ds.layoutBusy = false }()
	if ds.treeVP != vp {
		ds.res.SetMedia(ds.mediaEnv())
	}
	ver, res, sheets := ds.doc.Version, ds.resGen, ds.sheetGen
	var t *layout.Tree
	ds.p.safely("layout", func() { t = layout.Layout(ds.doc, ds.res, provider{ds}, vp) })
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
	}
	t.SetScroll(nil, ds.scrollX, ds.scrollY)
	if ds.parseDone || ds.loadFired {
		ds.scrollX, ds.scrollY = t.ScrollPosition(nil)
	}
	ds.tree, ds.treeVer, ds.treeRes, ds.treeSheets, ds.treeVP = t, ver, res, sheets, vp
	return t
}

// renderBlocked reports whether painting waits for stylesheets.
func (ds *docState) renderBlocked() bool {
	if ds.loadFired || time.Since(ds.start) > renderBlockLimit {
		return false
	}
	for _, sl := range ds.sheets {
		if !sl.applied {
			return true
		}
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
	for _, ds := range p.allDocs() {
		if ds.in.caretVisible() && ds.in.blinkPhase() != ds.in.paintedPhase {
			return true
		}
		if ds.win.HasAnimationFrameCallbacks() || ds.doc.Version != ds.frameVer || ds.resGen != ds.frameRes ||
			len(ds.in.scrollEvents) > 0 || ds.animPending || ds.animFull || ds.animationsRunning() || ds.smilDue() {
			return true
		}
	}
	return false
}

// maybeRender runs a rendering step if one is due.
func (p *Page) maybeRender(force bool) bool {
	if !force && (!p.wantsFrame() || time.Since(p.lastFrame) < frameInterval) {
		return false
	}
	p.lastFrame = time.Now()
	p.safely("render", p.renderStep)
	p.safely("platform", p.afterRender)
	return true
}

// renderStep is "update the rendering" for the page and its frames:
// scroll events, animation frame callbacks, layout, rendering observers
// and painting (only the animated image boxes when nothing else changed).
func (p *Page) renderStep() {
	ds := p.cur
	if ds == nil {
		return
	}
	docs := p.allDocs()
	for _, d := range docs {
		if d.unloaded {
			continue
		}
		d.fireScrollEvents()
		if d.win.HasAnimationFrameCallbacks() {
			ts := float64(time.Since(d.start).Microseconds()) / 1000
			d.win.RunAnimationFrameCallbacks(ts)
			d.checkpoint()
		}
		d.updateAnimations()
		d.updateSMIL()
		if p.cur != ds {
			return
		}
	}
	if ds.doc.Version != ds.titleVer {
		ds.titleVer = ds.doc.Version
		t := ds.doc.Title()
		if t != p.title {
			p.title = t
			if p.cfg.OnTitle != nil {
				p.cfg.OnTitle(t)
			}
		}
		if p.cfg.Profile != nil && t != "" && t != ds.histTitle {
			ds.histTitle = t
			p.cfg.Profile.History().SetTitle(p.urlStr, t)
		}
	}
	if ds.renderBlocked() {
		return
	}
	tree := ds.layoutTree()
	if tree != nil {
		ds.updateFrameSizes()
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
	tree = ds.layoutTree()
	if tree != nil {
		ds.updateFrameSizes()
	}
	// animation-only frames repaint just the animated boxes
	animOnly := !p.dirty && ds.animPending && !ds.animFull
	docs = p.allDocs()
	for _, d := range docs {
		if d.doc.Version != d.frameVer || d.resGen != d.frameRes || d.in.caretVisible() && d.in.blinkPhase() != d.in.paintedPhase {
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
		if d.doc.Version != d.frameVer || d.resGen != d.frameRes {
			content = true
		}
		if d != ds && (d.animPending || d.animFull || d.in.caretVisible() && d.in.blinkPhase() != d.in.paintedPhase) {
			content = true
		}
	}
	animRect, animFull, _ := ds.takeAnimDirty()
	for _, d := range docs {
		if d != ds {
			d.takeAnimDirty()
		}
		d.frameVer, d.frameRes = d.doc.Version, d.resGen
		d.in.paintedPhase = d.in.blinkPhase()
	}
	p.dirty, p.scrolled = false, false
	if p.cfg.OnFrame == nil || tree == nil {
		return
	}
	if p.paintTiled(ds, tree, content, animRect, animFull) {
		p.deliver()
		return
	}
	p.tiles.stats.direct++
	if animOnly && p.frame != nil && p.frame.Rect.Dx() == p.devW && p.frame.Rect.Dy() == p.devH {
		if _, ok := p.paintRegion(ds, tree, animRect); ok {
			p.deliver()
		}
		return
	}
	p.paintFrame(ds, tree)
	p.deliver()
}

// deliver hands p.frame to OnFrame with the region that changed since the
// last delivered frame (nothing when no pixel changed).
func (p *Page) deliver() {
	p.frames++
	if dirty := p.frameDiff(); !dirty.Empty() {
		p.cfg.OnFrame(p.frame, dirty)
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
	c := gfx.NewCanvas(img)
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
	c := gfx.NewCanvas(img)
	c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
	ds.framesPainted = map[*dom.Node]bool{}
	if overlays {
		ds.syncSelection(tree)
	} else {
		tree.Selection = nil
	}
	c.Save()
	// grown vertically like the tile cache's bands so that both cull the
	// same items (pixel-identical results)
	tree.Paint(c, geom.RectXYWH(sx, sy-layout.BandMargin, vw, vh+2*layout.BandMargin))
	c.Restore()
	ds.paintFrames(c)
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

// paintEditing paints the selection and caret of the focused text field.
func (ds *docState) paintEditing(c *gfx.Canvas) {
	in := &ds.in
	n := in.editNode
	if n == nil || !n.IsConnected() || ds.doc.Focused() != n {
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
			c.FillRect(geom.Rect{Min: a.Min, Max: geom.Pt(b.Min.X, b.Max.Y)}, sel)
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
				time.Since(p.busyUntil) > 30*time.Millisecond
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

func (p *Page) capture(ctx context.Context, full bool) (*image.RGBA, error) {
	_ = p.WaitIdle(ctx)
	return p.Snapshot(full)
}

// Snapshot renders the current state immediately (no waiting for load).
func (p *Page) Snapshot(full bool) (*image.RGBA, error) {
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

func (p *Page) snapshot(full bool) *image.RGBA {
	ds := p.cur
	w, h := p.devW, p.devH
	if ds == nil {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		fillWhite(img)
		return img
	}
	ds.fireScrollEvents()
	if ds.win.HasAnimationFrameCallbacks() {
		ds.win.RunAnimationFrameCallbacks(float64(time.Since(ds.start).Microseconds()) / 1000)
		ds.checkpoint()
	}
	tree := ds.layoutTree()
	if tree == nil {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		fillWhite(img)
		return img
	}
	if !full {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		ds.paintInto(img, tree, ds.scrollX, ds.scrollY, true)
		return img
	}
	_, dh := tree.DocumentSize()
	dh = math.Min(math.Max(dh, ds.viewport().H), 16384)
	hpx := int(math.Ceil(dh * p.dpr))
	if int64(w)*int64(hpx) > 120_000_000 {
		hpx = 120_000_000 / w
	}
	img := image.NewRGBA(image.Rect(0, 0, w, hpx))
	ox, oy := ds.scrollX, ds.scrollY
	tree.SetScroll(nil, 0, 0)
	ds.paintInto(img, tree, 0, 0, false)
	tree.SetScroll(nil, ox, oy)
	return img
}
