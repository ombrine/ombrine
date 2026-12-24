package engine

import (
	"image"
	"math"
	"sync"
	"time"

	"browser/platform"
)

// Mobile viewport (Config.MobileViewport: the ui on a touch screen).
//
// As in mobile Chrome, the top-level document is laid out in a layout
// viewport whose width comes from <meta name="viewport"> (viewportmeta.go):
// 980 CSS px without one, the device width in CSS px for
// width=device-width. The page is shown at a page scale (1 = one CSS px
// per device-independent pixel): initially it fits the layout viewport to
// the screen width, and pinch zoom changes it between the meta's minimum
// and maximum scales.
//
// The engine renders at dpr = base DPR × scale (Config.DPR and SetZoom
// give the base: display scale × browser zoom). When zoomed in, the page
// is rendered into a frame wider than the window, layoutW × dpr device
// px, so the layout viewport keeps its width and nothing reflows; the
// visual viewport is the window-wide part of that frame at the visual
// offset ox, which panning moves before the document scrolls. The frame
// keeps the window's height: vertical panning is document scrolling, and
// the layout viewport's height is the visible height (window / dpr).
//
// The visual viewport is applied between the engine's frames and
// Config.OnFrame (vvOnFrame): frames are copied, cropped at ox and handed
// on. During a pinch the last frame is shown scaled by the gesture's
// transform (a presenter goroutine, without the page loop), and once the
// fingers lift the page re-renders at the new scale, as Chrome re-rasters
// after the gesture.
//
// devicePixelRatio, the resolution media features and screen sizes use the
// base DPR (cssDPR), not the page scale, as in Chrome.
//
// Desktop pages (MobileViewport false) are unaffected: every entry point
// returns at once.

// Pinch and zoom limits.
const (
	// maxVirtualFactor bounds the rendered frame's width to this many
	// window widths (memory: the frame, its copy and the tile bands
	// grow with it); scales beyond it are not offered.
	maxVirtualFactor = 4
	maxVirtualW      = 16384
	// vvSettleTimeout ends the scaled display after a pinch if no frame
	// at the new scale arrives (a hidden or hung page).
	vvSettleTimeout = 1500 * time.Millisecond
	// doubleTapScale is the scale (relative to fitting the layout
	// viewport) a double tap zooms to when at the minimum scale.
	doubleTapFactor = 2.5
)

// vvState is a page's mobile viewport state.
type vvState struct {
	on bool // Config.MobileViewport (fixed for the page's life)

	// loop goroutine only
	ds         *docState // the document the spec was resolved for
	ver        uint64    // its doc.Version at the last meta scan
	content    string
	hasMeta    bool
	internal   bool // an internal about: page: always device-width
	userScaled bool // the user zoomed: keep the scale on resize and meta changes

	mu       sync.Mutex // guards the fields below (any goroutine)
	desktop  bool       // desktop site: the meta viewport is ignored (SetDesktopSite)
	spec     viewportSpec
	baseDPR  float64
	winW     int // the page area, device px
	winH     int
	scale    float64 // applied page scale
	dpr      float64 // applied render dpr (= p.dpr)
	virtW    int     // applied frame width (= p.devW)
	ox       int     // visual offset in the frame, device px (0..virtW-winW)
	g        vvGesture
	settling bool // after a pinch: show the transformed frame until the new scale's frame arrives
	applied  bool // the loop applied the pinch's scale (settling ends at the next frame)
	settleN  uint64
	// frameRect: bounds of the last frame (virtW × winH; its pixels are
	// compositor.prev, framemem.go)
	frameRect image.Rectangle
	out       *image.RGBA // the window-sized frame handed to OnFrame
	// outLast: the last frame handed on was out (else the engine's frame,
	// passed through); readDirty: what changed in out since the last
	// Page.ReadFrame (framemem.go)
	outLast   bool
	readDirty image.Rectangle
	onFrame   func(img *image.RGBA, dirty image.Rectangle)
	kick      chan struct{} // wakes the presenter goroutine
}

// vvGesture is a pinch in progress: the frame is shown with out = k·v + t
// (v frame px, out window px); the frame point (ax, ay) stays under the
// fingers' midpoint.
type vvGesture struct {
	on     bool
	cum    float64 // cumulative scale factor asked for
	k      float64 // applied (clamped) factor
	tx, ty float64
	ax, ay float64
}

// cssDPR is the device pixel ratio pages see (devicePixelRatio, the
// resolution media features, screen sizes): the base DPR on a mobile
// viewport, else the page's dpr (loop goroutine).
func (p *Page) cssDPR() float64 {
	if p.vv.on {
		p.vv.mu.Lock()
		d := p.vv.baseDPR
		p.vv.mu.Unlock()
		if d > 0 {
			return d
		}
	}
	return p.dpr
}

// vvInit sets up the mobile viewport from the Config (NewPage, before the
// loop starts).
func (p *Page) vvInit() {
	vv := &p.vv
	if !p.cfg.MobileViewport {
		return
	}
	vv.on = true
	vv.baseDPR = p.dpr
	vv.winW, vv.winH = p.devW, p.devH
	vv.kick = make(chan struct{}, 1)
	vv.onFrame = p.cfg.OnFrame
	if vv.onFrame != nil {
		p.cfg.OnFrame = p.vvOnFrame
	}
	if f := p.cfg.OnCaretRect; f != nil {
		p.cfg.OnCaretRect = func(r image.Rectangle, ok bool) {
			vv.mu.Lock()
			ox := vv.ox
			vv.mu.Unlock()
			f(r.Sub(image.Pt(ox, 0)), ok)
		}
	}
	if f := p.cfg.OnVideoLayers; f != nil {
		p.cfg.OnVideoLayers = func(layers []VideoLayer) {
			if len(layers) == 0 {
				f(nil)
				return
			}
			vv.mu.Lock()
			ox, winW, winH := vv.ox, vv.winW, vv.winH
			g := vv.g
			vv.mu.Unlock()
			vp := image.Rect(0, 0, winW, winH)
			out := make([]VideoLayer, len(layers))
			for i, l := range layers {
				if g.on {
					xform := func(r image.Rectangle) image.Rectangle {
						return image.Rect(
							int(math.Round(float64(r.Min.X)*g.k+g.tx)),
							int(math.Round(float64(r.Min.Y)*g.k+g.ty)),
							int(math.Round(float64(r.Max.X)*g.k+g.tx)),
							int(math.Round(float64(r.Max.Y)*g.k+g.ty)),
						)
					}
					l.Dst = xform(l.Dst)
					l.Clip = xform(l.Clip).Intersect(vp)
				} else {
					l.Dst = l.Dst.Sub(image.Pt(ox, 0))
					l.Clip = l.Clip.Sub(image.Pt(ox, 0)).Intersect(vp)
				}
				l.Visible = l.Visible && !l.Clip.Empty() && !l.Dst.Empty()
				out[i] = l
			}
			f(out)
		}
	}
	vv.spec = p.vvSpec("", false)
	vv.scale = vv.spec.Initial
	p.dpr, p.devW = p.vvGeometry(vv.scale)
	vv.dpr, vv.virtW = p.dpr, p.devW
	go p.vvPresenter()
}

// vvSpec resolves a meta viewport for the current window and base DPR,
// with the maximum scale bounded by the frame width limit (vv.mu held or
// before the loop starts).
func (p *Page) vvSpec(content string, has bool) viewportSpec {
	vv := &p.vv
	base := vv.baseDPR
	if !(base > 0) {
		base = 1
	}
	if vv.desktop && !vv.internal {
		has = false
	}
	var m viewportMeta
	if has {
		m = parseViewportMeta(content)
	}
	sp := resolveViewport(m, has, float64(vv.winW)/base, float64(vv.winH)/base)
	capW := math.Min(float64(maxVirtualFactor*vv.winW), maxVirtualW)
	if lim := capW / (sp.LayoutW * base); sp.Max > lim {
		sp.Max = math.Max(lim, sp.Min)
		sp.Initial = sp.clampScale(sp.Initial)
		if sp.Max-sp.Min < 1e-6 {
			sp.Scalable = false
		}
	}
	return sp
}

// vvGeometry returns the render dpr and frame width for a scale: the
// frame is layoutW × dpr wide, at least the window, and dpr is adjusted
// so that it holds exactly the layout viewport (vv.mu held or before the
// loop starts).
func (p *Page) vvGeometry(scale float64) (dpr float64, virtW int) {
	vv := &p.vv
	base := vv.baseDPR
	if !(base > 0) {
		base = 1
	}
	lw := vv.spec.LayoutW
	if !(lw >= 1) {
		lw = defaultLayoutWidth
	}
	virtW = int(math.Round(lw * base * scale))
	if virtW <= vv.winW+1 {
		virtW = vv.winW
	}
	virtW = min(virtW, maxVirtualW, maxVirtualFactor*max(vv.winW, 1))
	return float64(virtW) / lw, virtW
}

// vvCheck re-reads the top-level document's meta viewport when the DOM
// changed and applies a new layout viewport (renderStep, loop).
func (p *Page) vvCheck(ds *docState) {
	vv := &p.vv
	if !vv.on || ds == nil || ds.parent != nil || ds.doc == nil {
		return
	}
	newDoc := ds != vv.ds
	if !newDoc && ds.doc.Version == vv.ver {
		return
	}
	vv.ds, vv.ver = ds, ds.doc.Version
	content, has := findViewportMeta(ds.doc)
	vv.internal = false
	if ds.pdf != nil && !ds.pdf.closed.Load() {
		// built-in PDF viewer: keep the viewer UI at device width and 100%;
		// pinch zoom zooms the PDF pages instead (pdfzoom.go)
		content, has, vv.internal = "width=device-width, initial-scale=1, maximum-scale=1, user-scalable=no", true, true
	} else if u := ds.url; u != nil && u.Scheme == "about" && u.Opaque != "blank" && u.Opaque != "srcdoc" {
		// internal pages are laid out for the screen whatever their head
		content, has, vv.internal = "width=device-width, initial-scale=1", true, true
	}
	if !newDoc && content == vv.content && has == vv.hasMeta {
		return
	}
	vv.content, vv.hasMeta = content, has
	if newDoc {
		vv.userScaled = false
	}
	p.vvResolve(newDoc)
}

// syncViewportMeta applies the top-level document's <meta name="viewport">
// at once, as Chromium does when the parser inserts it, so that scripts
// running before the next rendering step (parser-blocking scripts in the
// body, DOMContentLoaded handlers) see the layout viewport it asks for in
// innerWidth, clientWidth, matchMedia and media-dependent styles, not the
// 980 px default (loop). Not during layout: the viewport change drops the
// tree being built.
func (ds *docState) syncViewportMeta() {
	p := ds.p
	if !p.vv.on || ds.parent != nil || ds != p.cur || ds.layoutBusy || ds.unloaded {
		return
	}
	p.vvCheck(ds)
}

// vvResolve recomputes the spec (meta, window, base DPR changed) and
// applies the resulting scale (loop). reset: a new document, back to the
// initial scale and offset.
func (p *Page) vvResolve(reset bool) {
	vv := &p.vv
	vv.mu.Lock()
	old := vv.spec
	vv.spec = p.vvSpec(vv.content, vv.hasMeta)
	scale := vv.spec.Initial
	if !reset && vv.userScaled && old.LayoutW == vv.spec.LayoutW {
		scale = vv.spec.clampScale(vv.scale)
	}
	ox := vv.ox
	if reset {
		ox = 0
	}
	vv.mu.Unlock()
	p.vvApply(scale, ox)
}

// vvApply makes scale and visual offset ox current (loop): the render dpr
// and frame width change, and the document relayouts when they did.
func (p *Page) vvApply(scale float64, ox int) {
	vv := &p.vv
	vv.mu.Lock()
	scale = vv.spec.clampScale(scale)
	dpr, virtW := p.vvGeometry(scale)
	base := vv.baseDPR
	if base > 0 {
		scale = dpr / base // (vvGeometry rounds the frame width)
	}
	resized := scale != vv.scale || dpr != vv.dpr
	vv.scale, vv.dpr, vv.virtW = scale, dpr, virtW
	vv.ox = min(max(ox, 0), virtW-vv.winW)
	winH := vv.winH
	changed := dpr != p.dpr || virtW != p.devW || winH != p.devH
	if vv.settling {
		vv.applied = true
		if !changed {
			// no frame at a new scale will come: show the plain frame
			vv.settling, vv.g.on = false, false
			p.vvKickLocked()
		}
	}
	vv.mu.Unlock()
	if changed {
		p.dpr = dpr
		p.comp.invalidate()
		p.devW, p.devH = virtW, winH
		if p.cur != nil {
			p.cur.viewportChanged()
		}
		p.invalidate()
	}
	if resized {
		p.vvNotify(true, false)
	}
}

// vvResize applies a new page-area size (loop; resize).
func (p *Page) vvResize(w, h int) {
	vv := &p.vv
	vv.mu.Lock()
	vv.winW, vv.winH = w, h
	vv.mu.Unlock()
	p.vvResolve(false)
}

// vvSetBase applies a new base DPR (loop; SetZoom).
func (p *Page) vvSetBase(dpr float64) {
	vv := &p.vv
	vv.mu.Lock()
	vv.baseDPR = dpr
	vv.mu.Unlock()
	p.vvResolve(false)
}

// vvNotify fires the visualViewport's resize and/or scroll events on the
// top-level window (loop).
func (p *Page) vvNotify(resized, scrolled bool) {
	ds := p.cur
	if ds == nil || ds.win == nil {
		return
	}
	if vc, ok := ds.win.(interface{ VisualViewportChanged(resized, scrolled bool) }); ok {
		ds.post("rendering", func() {
			if p.cur == ds && !ds.unloaded {
				p.safely("visualViewport", func() { vc.VisualViewportChanged(resized, scrolled) })
				ds.checkpoint()
			}
		})
	}
}

// VisualViewportMetrics reports the visual viewport of a top-level
// document on a mobile viewport, in CSS px: its offset in the layout
// viewport, its size and the page scale (webapi visualViewport,
// innerWidth). ok is false otherwise (the layout viewport is the visual
// viewport).
func (h *host) VisualViewportMetrics() (offsetLeft, offsetTop, width, height, scale float64, ok bool) {
	h.ds.syncViewportMeta()
	p := h.ds.p
	if !p.vv.on || h.ds.parent != nil || h.ds != p.cur {
		return 0, 0, 0, 0, 1, false
	}
	vv := &p.vv
	vv.mu.Lock()
	defer vv.mu.Unlock()
	if !(vv.dpr > 0) {
		return 0, 0, 0, 0, 1, false
	}
	// (lw·win/virtW: exactly the layout width at the minimum scale)
	lw, vw := vv.spec.LayoutW, float64(max(vv.virtW, 1))
	return float64(vv.ox) / vv.dpr, 0, lw * float64(vv.winW) / vw, lw * float64(vv.winH) / vw, vv.scale, true
}

// PageScale reports the page scale of a mobile viewport and its limits
// (1, 1, 1 without one). Goroutine-safe.
func (p *Page) PageScale() (scale, minScale, maxScale float64) {
	if !p.vv.on {
		return 1, 1, 1
	}
	vv := &p.vv
	vv.mu.Lock()
	defer vv.mu.Unlock()
	return vv.scale, vv.spec.Min, vv.spec.Max
}

// SetDesktopSite shows the page as "Desktop site" does in mobile
// browsers: <meta name="viewport"> is ignored (a 980 CSS px layout
// viewport, zoomable) and documents loaded from now on send and report
// the desktop form of the page's browser identity (Chrome's desktop
// User-Agent, netload.DesktopSiteUA, by default; uaidentity.go) instead
// of the mobile one. The ui reloads the page after a change. Goroutine-safe; no
// effect without a mobile viewport.
func (p *Page) SetDesktopSite(on bool) {
	if !p.vv.on {
		return
	}
	p.vv.mu.Lock()
	p.vv.desktop = on
	p.vv.mu.Unlock()
	p.post("rendering", func() {
		p.vv.userScaled = false
		p.vvResolve(true)
	})
}

// desktopSite reports SetDesktopSite's setting (any goroutine).
func (p *Page) desktopSite() bool {
	if !p.vv.on {
		return false
	}
	p.vv.mu.Lock()
	defer p.vv.mu.Unlock()
	return p.vv.desktop
}

// (The UA of desktop-site pages: uaForTop, uaidentity.go.)

// DesktopSite reports SetDesktopSite's setting.
func (p *Page) DesktopSite() bool { return p.desktopSite() }

// mapInputPoint converts a page-area point in device px to client CSS px
// of the top-level document, through the visual viewport (loop).
func (p *Page) mapInputPoint(x, y float64) (cssX, cssY float64) {
	if p.vv.on {
		p.vv.mu.Lock()
		x += float64(p.vv.ox)
		p.vv.mu.Unlock()
	}
	return x / p.dpr, y / p.dpr
}

// vvInput maps a mouse or wheel event's position through the visual
// viewport and lets a wheel event's horizontal delta pan it first
// (SendInput, any goroutine). ok is false when nothing is left of the
// event.
func (p *Page) vvInput(ev platform.Event) (platform.Event, bool) {
	if !p.vv.on {
		return ev, true
	}
	switch e := ev.(type) {
	case platform.MouseEvent:
		p.vv.mu.Lock()
		e.X += p.vv.ox
		p.vv.mu.Unlock()
		return e, true
	case platform.WheelEvent:
		if !e.Mods.Ctrl() && e.DX != 0 && e.DeltaMode == platform.DeltaPixel {
			e.DX, _ = p.vvPan(e.DX, 0)
			if e.DX == 0 && e.DY == 0 {
				return e, false
			}
		}
		p.vv.mu.Lock()
		e.X += p.vv.ox
		p.vv.mu.Unlock()
		return e, true
	}
	return ev, true
}

// vvPan moves the visual viewport horizontally inside the layout viewport
// by dx device px (positive: towards the right) and returns what it did
// not use. Any goroutine.
func (p *Page) vvPan(dx, dy float64) (restDX, restDY float64) {
	if !p.vv.on || math.IsNaN(dx) {
		return dx, dy
	}
	vv := &p.vv
	vv.mu.Lock()
	if vv.g.on || vv.settling || vv.virtW <= vv.winW {
		vv.mu.Unlock()
		return dx, dy
	}
	maxO := vv.virtW - vv.winW
	want := float64(vv.ox) + dx
	nox := int(math.Round(math.Min(math.Max(want, 0), float64(maxO))))
	used := float64(nox - vv.ox)
	if nox != vv.ox {
		vv.ox = nox
		p.vvKickLocked()
	}
	vv.mu.Unlock()
	if used != 0 {
		p.post("rendering", func() { p.vvNotify(false, true) })
	}
	if math.Abs(dx-used) < 0.5 {
		return 0, dy
	}
	return dx - used, dy
}

// visualPan is vvPan in CSS px for a top-level document (loop; touch
// scrolling chains to it before scrolling the viewport).
func (ds *docState) visualPan(dx, dy float64) (restDX, restDY float64) {
	p := ds.p
	if !p.vv.on || ds != p.cur || ds.parent != nil || !(p.dpr > 0) {
		return dx, dy
	}
	r, _ := p.vvPan(dx*p.dpr, 0)
	return r / p.dpr, dy
}

// PinchZoom changes the page scale by scaleDelta (relative to the
// previous call; the first call after PinchEnd starts a gesture) around
// the fingers' current midpoint (fx, fy), page-area device px; the
// midpoint's movement pans. The last frame is shown scaled until
// PinchEnd. Goroutine-safe; no effect without a mobile viewport or when
// the page is not zoomable.
func (p *Page) PinchZoom(scaleDelta, fx, fy float64) {
	if p.pdfPinchZoom(scaleDelta, fx, fy) {
		return
	}
	if !p.vv.on || !(scaleDelta > 0) || math.IsInf(scaleDelta, 0) || math.IsNaN(fx) || math.IsNaN(fy) {
		return
	}
	vv := &p.vv
	vv.mu.Lock()
	defer vv.mu.Unlock()
	if !vv.spec.Scalable || !(vv.scale > 0) {
		return
	}
	g := &vv.g
	if !g.on {
		if vv.settling {
			// a new pinch before the last one's frame arrived: go on
			// from the transform shown
			g.on = true
			vv.settling = false
			g.cum = g.k
		} else {
			*g = vvGesture{on: true, cum: 1, k: 1, tx: -float64(vv.ox)}
		}
		g.ax, g.ay = (fx-g.tx)/g.k, (fy-g.ty)/g.k
	}
	g.cum = math.Min(math.Max(g.cum*scaleDelta, 1e-3), 1e3)
	g.k = vv.spec.clampScale(vv.scale*g.cum) / vv.scale
	g.tx, g.ty = fx-g.k*g.ax, fy-g.k*g.ay
	p.vvClampGestureLocked()
	p.vvKickLocked()
}

// vvClampGestureLocked keeps the scaled frame covering the window
// horizontally (vv.mu held).
func (p *Page) vvClampGestureLocked() {
	vv := &p.vv
	g := &vv.g
	w := g.k * float64(vv.virtW)
	if w >= float64(vv.winW) {
		g.tx = math.Min(0, math.Max(g.tx, float64(vv.winW)-w))
	} else {
		g.tx = (float64(vv.winW) - w) / 2
	}
}

// PinchEnd ends a pinch: the page re-renders at the new scale (clamped),
// keeping what is under the window's top left corner in place.
// Goroutine-safe.
func (p *Page) PinchEnd() {
	if !p.vv.on {
		return
	}
	vv := &p.vv
	vv.mu.Lock()
	if !vv.g.on {
		vv.mu.Unlock()
		return
	}
	g := vv.g
	vv.g.on = false
	vv.settling, vv.applied = true, false
	vv.settleN++
	n := vv.settleN
	vv.mu.Unlock()
	time.AfterFunc(vvSettleTimeout, func() {
		vv.mu.Lock()
		if vv.settling && vv.settleN == n {
			vv.settling = false
			p.vvKickLocked()
		}
		vv.mu.Unlock()
	})
	p.post("user-interaction", func() { p.vvEndPinch(g) })
}

// vvEndPinch applies a finished pinch's transform (loop).
func (p *Page) vvEndPinch(g vvGesture) {
	ds := p.cur
	vv := &p.vv
	p.syncCompositorScroll()
	if ds == nil || ds.unloaded {
		vv.mu.Lock()
		vv.settling = false
		p.vvKickLocked()
		vv.mu.Unlock()
		return
	}
	vv.mu.Lock()
	oldDPR := vv.dpr
	newScale := vv.spec.clampScale(vv.scale * g.k)
	vv.mu.Unlock()
	// the frame point at the window's top left corner, in document CSS px
	docX := ds.scrollX + (-g.tx/g.k)/oldDPR
	docY := ds.scrollY + (-g.ty/g.k)/oldDPR
	vv.userScaled = true
	vv.mu.Lock()
	newDPR, _ := p.vvGeometry(newScale)
	vv.mu.Unlock()
	ox := int(math.Round((docX - ds.scrollX) * newDPR))
	p.vvApply(newScale, ox)
	vv.mu.Lock()
	ox = vv.ox
	vv.mu.Unlock()
	ds.scrollTo(docX-float64(ox)/p.dpr, docY)
	p.mainScrolled()
}

// DoubleTapZoom zooms in on the point (page-area device px) when at the
// minimum scale, else back out to it (Chrome zooms to the tapped block;
// this zooms by a fixed factor). Goroutine-safe.
func (p *Page) DoubleTapZoom(x, y float64) {
	if !p.vv.on || math.IsNaN(x) || math.IsNaN(y) {
		return
	}
	vv := &p.vv
	vv.mu.Lock()
	if !vv.spec.Scalable || vv.g.on || vv.settling || !(vv.scale > 0) {
		vv.mu.Unlock()
		return
	}
	target := vv.spec.Min
	if vv.scale < vv.spec.Min*1.05 {
		target = vv.spec.clampScale(vv.spec.Min * doubleTapFactor)
	}
	delta := target / vv.scale
	vv.mu.Unlock()
	p.PinchZoom(1, x, y)
	p.PinchZoom(delta, x, y)
	p.PinchEnd()
}

// vvKickLocked wakes the presenter (vv.mu held or not: never blocks).
func (p *Page) vvKickLocked() {
	select {
	case p.vv.kick <- struct{}{}:
	default:
	}
}

// vvPresenter redraws the visual viewport from the last frame when the
// offset or a gesture changes it, off the page loop, until the page
// closes.
func (p *Page) vvPresenter() {
	vv := &p.vv
	for {
		select {
		case <-p.done:
			return
		case <-vv.kick:
		}
		p.comp.mu.Lock() // (the frame: compositor.prev; order cp.mu, then vv.mu)
		vv.mu.Lock()
		if f := p.comp.prev; f != nil && vv.onFrame != nil {
			p.vvPresentLocked(f.Rect)
		}
		vv.mu.Unlock()
		p.comp.mu.Unlock()
	}
}

// vvOnFrame is Config.OnFrame on a mobile viewport: it hands the visual
// viewport's part of the engine's frame on. It runs under p.comp.mu
// (presentLocked), right after compositor.prev became a copy of img: the
// presenter composes from that copy (framemem.go: no frame copy of its
// own).
func (p *Page) vvOnFrame(img *image.RGBA, dirty image.Rectangle) {
	vv := &p.vv
	vv.mu.Lock()
	defer vv.mu.Unlock()
	if vv.frameRect != img.Rect {
		vv.frameRect = img.Rect
		dirty = img.Rect
	} else {
		dirty = dirty.Intersect(img.Rect)
	}
	if vv.settling && vv.applied {
		vv.settling = false
		dirty = img.Rect
	}
	if !vv.g.on && !vv.settling && vv.ox == 0 && img.Rect == image.Rect(0, 0, vv.winW, vv.winH) {
		if vv.outLast { // (cp.mu is held: OnFrame runs under it)
			vv.outLast, vv.readDirty = false, image.Rectangle{}
			p.comp.readDirty = img.Rect
		}
		vv.onFrame(img, dirty)
		return
	}
	p.vvPresentLocked(dirty)
}

// vvPresentLocked composes the window-sized frame from the last
// presented frame (compositor.prev: cropped at the offset, or transformed
// by a gesture) and calls OnFrame with the window part of dirty, frame px
// (p.comp.mu and vv.mu held).
func (p *Page) vvPresentLocked(dirty image.Rectangle) {
	vv := &p.vv
	w, h := vv.winW, vv.winH
	frame := p.comp.prev
	if w <= 0 || h <= 0 || frame == nil {
		return
	}
	if vv.out == nil || vv.out.Rect.Dx() != w || vv.out.Rect.Dy() != h {
		vv.out = image.NewRGBA(image.Rect(0, 0, w, h))
		dirty = frame.Rect
	}
	src, dst := frame, vv.out
	if vv.g.on || vv.settling {
		scaleFrame(dst, src, vv.g.k, vv.g.tx, vv.g.ty)
		vv.outLast, vv.readDirty = true, dst.Rect
		vv.onFrame(dst, dst.Rect)
		return
	}
	ox := vv.ox
	r := dirty.Sub(image.Pt(ox, 0)).Intersect(dst.Rect)
	if dirty == src.Rect {
		r = dst.Rect
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := dst.Pix[y*dst.Stride+4*r.Min.X : y*dst.Stride+4*r.Max.X]
		sx0 := r.Min.X + ox
		if y >= src.Rect.Dy() {
			fillGray(row)
			continue
		}
		srow := src.Pix[y*src.Stride : y*src.Stride+4*src.Rect.Dx()]
		n := 0
		if sx0 < src.Rect.Dx() {
			n = copy(row, srow[4*sx0:])
		}
		fillGray(row[n:])
	}
	if !vv.outLast {
		vv.outLast, vv.readDirty = true, dst.Rect
	}
	if !r.Empty() {
		vv.readDirty = vv.readDirty.Union(r)
		vv.onFrame(dst, r)
	}
}

// scaleFrame draws src into dst with dst = k·src + (tx, ty), nearest
// pixel; what src does not cover is light gray.
func scaleFrame(dst, src *image.RGBA, k, tx, ty float64) {
	if !(k > 0) {
		k = 1
	}
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	cols := make([]int, w)
	for x := range cols {
		sx := int(math.Floor((float64(x) + 0.5 - tx) / k))
		if sx < 0 || sx >= sw {
			sx = -1
		}
		cols[x] = sx
	}
	for y := 0; y < h; y++ {
		row := dst.Pix[y*dst.Stride : y*dst.Stride+4*w]
		sy := int(math.Floor((float64(y) + 0.5 - ty) / k))
		if sy < 0 || sy >= sh {
			fillGray(row)
			continue
		}
		srow := src.Pix[sy*src.Stride:]
		for x, sx := range cols {
			if sx < 0 {
				row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = 0xee, 0xee, 0xee, 0xff
				continue
			}
			copy(row[4*x:4*x+4], srow[4*sx:4*sx+4])
		}
	}
}

func fillGray(row []uint8) {
	for i := 0; i+3 < len(row); i += 4 {
		row[i], row[i+1], row[i+2], row[i+3] = 0xee, 0xee, 0xee, 0xff
	}
}

// vvDropFrames frees the visual viewport's frame copies (hidden pages:
// SetVisible; the next frame is a full one).
func (p *Page) vvDropFrames() {
	if !p.vv.on {
		return
	}
	p.vv.mu.Lock()
	p.vv.frameRect, p.vv.out = image.Rectangle{}, nil
	p.vv.outLast, p.vv.readDirty = false, image.Rectangle{}
	p.vv.mu.Unlock()
}
