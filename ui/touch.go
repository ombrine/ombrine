package ui

import (
	"image"
	"math"
	"os"
	"time"

	"browser/engine"
	"browser/internal/geom"
	"browser/platform"
)

// Touch screens (platform.TouchEventer, Android). The ui asks the
// backend for raw TouchEvents (initTouch) and recognises the gestures
// itself (touchgesture.go):
//
//   - On the chrome (tabs, toolbar, address bar, menus, overlays) the
//     gestures become what the backend's fallback sends: a tap is a
//     left click, a long press a right click (and a haptic tick), a drag
//     and a fling pixel WheelEvents, a pinch Ctrl+wheel.
//   - On the page every touch goes to the page first
//     (engine.Page.SendTouch: Touch Events and Pointer Events). A tap
//     is the page's compatibility mouse events and click, at once (no
//     double-tap delay: there is no double-tap zoom yet), unless the
//     page cancelled the touchstart or touchend (engine.Page.Tap). A
//     long press opens the page's context menu (Page.LongPress) with a
//     haptic tick. A drag scrolls the scroller under the finger
//     (Page.TouchScroll) and flings on, and a pinch zooms
//     (touchPinch), unless the page cancelled the touchstart or the
//     first touchmove, or touch-action forbids it. As in Chrome the
//     browser waits for the page's answer only when it is about to
//     pan or zoom, and at most touchAckTimeout: a slow page cannot
//     freeze scrolling; the waiting happens off the ui goroutine.
//
// OMBRINE_TOUCH=fallback in the environment keeps the backend's
// gesture fallback (debugging).

// touchAckTimeout bounds the wait for the page's answer to a touchstart
// or touchmove before the browser pans or zooms anyway (Chrome: 200 ms
// on desktop-class pages).
const touchAckTimeout = 200 * time.Millisecond

type consent uint8

const (
	consentNone consent = iota
	consentPending
	consentGranted
	consentDenied
)

// touchUI is Browser.tch (ui goroutine).
type touchUI struct {
	on        bool
	rec       *gestureRec
	seq       *touchSeq
	gen       int
	flingStop chan struct{}
	tap       *pendingTap  // a tap waiting for a second one (double-tap zoom)
	ov        touchOverlay // selection handles, scroll indicators, picker sheets (touchsel.go)
}

// touchSeq is one touch sequence (first finger down to last finger up).
type touchSeq struct {
	gen    int
	t      *tab        // nil: the chrome has the sequence
	origin image.Point // page origin at the start (window device px)
	mods   platform.Mods

	startAt   time.Time
	startTime int64 // the touch events' clock at the start

	// the page's answers: channels until received
	startCh, moveCh, zoomCh    <-chan engine.TouchAck
	startRes, moveRes, zoomRes *engine.TouchAck
	lastMoveCh                 <-chan engine.TouchAck
	starts                     int  // touchstarts sent
	waiting                    bool // a goroutine waits for the answers

	pan, zoom consent
	allow     engine.TouchAllow
	panning   bool // the browser pans or zooms: moves go uncancelable

	pendDX, pendDY float64 // pan waiting for consent
	pendVX, pendVY float64 // fling of a pan that ended waiting for consent
	pendX, pendY   float64
	pendScale      float64 // pinch waiting for consent
	pinchOn        bool
}

// initTouch switches a touch-screen window to raw touch events.
func (b *Browser) initTouch() {
	te, ok := b.win.(platform.TouchEventer)
	if !ok || os.Getenv("OMBRINE_TOUCH") == "fallback" {
		return
	}
	te.SetTouchEvents(true)
	b.tch.on = true
}

// touchPoints is engine.Config.MaxTouchPoints for this window's pages.
func (b *Browser) touchPoints() int {
	if b.tch.on {
		return platform.MaxTouchPoints
	}
	return 0
}

// touchPageAt returns the tab whose page is under the window point when
// the page (not the chrome or an overlay) would take a press there.
func (b *Browser) touchPageAt(x, y float64) *tab {
	t := b.cur()
	if t == nil || t.dialog != nil || t.print != nil || b.popupOpen() || b.pop.eatUp || b.fx.menu != nil || b.ag.prompt != nil || b.tabSwitcherOpen() ||
		b.epickLive() || b.dl.save != nil || b.dl.open || b.tabOverlayOpen() || b.suggestOpen() {
		return nil
	}
	ix, iy := int(x), int(y)
	if r := b.jsui.hintRect; !r.Empty() && !b.jsui.hintOff && r.Contains(geom.Pt(x/b.scale, y/b.scale)) {
		return nil
	}
	if b.sbar != nil && b.chromeShown() && b.sessionBarRect().Contains(b.devPt(ix, iy)) {
		return nil
	}
	if b.touchOverChrome(x, y) { // phone_chrome.go: find bar, bubbles, infobars
		return nil
	}
	if b.as != nil && b.as.open {
		if _, in := b.assistLocal(ix, iy); in {
			return nil
		}
	}
	o := b.pageOrigin()
	pw, ph := b.pageSize()
	if !image.Pt(ix, iy).In(image.Rect(o.X, o.Y, o.X+pw, o.Y+ph)) {
		return nil
	}
	return t
}

// handleTouch handles a raw touch event (platform.TouchEvent).
func (b *Browser) handleTouch(e platform.TouchEvent) {
	tc := &b.tch
	if tc.rec == nil {
		tc.rec = newGestureRec(touchSlopDP * b.scale)
	}
	if len(e.Points) > platform.MaxTouchPoints {
		e.Points = e.Points[:platform.MaxTouchPoints]
		if e.Changed >= len(e.Points) {
			return
		}
	}
	if e.Phase == platform.TouchStart && !tc.rec.Active() {
		b.touchBegin(e)
	}
	s := tc.seq
	if s == nil {
		return
	}
	s.mods = e.Mods
	if s.t != nil {
		b.touchToPage(s, e)
	}
	for _, g := range tc.rec.Feed(e) {
		b.touchGesture(s, g)
	}
	if !tc.rec.Active() {
		if s.pinchOn {
			b.touchPinchEnd(s.t)
			s.pinchOn = false
		}
		tc.seq = nil
	}
}

// touchBegin starts a sequence at its first finger.
func (b *Browser) touchBegin(e platform.TouchEvent) {
	tc := &b.tch
	b.stopFling()
	tc.rec.slop = touchSlopDP * b.scale
	tc.gen++
	s := &touchSeq{gen: tc.gen, startAt: time.Now(), startTime: e.Time, pendScale: 1}
	tc.seq = s
	if e.Changed >= 0 && e.Changed < len(e.Points) {
		p := e.Points[e.Changed]
		if pt := tc.tap; pt != nil && math.Hypot(p.X-pt.x, p.Y-pt.y) >= doubleTapSlop*b.scale {
			b.flushTap() // too far for a double tap
		}
		if b.touchOverlayBegin(s, p.X, p.Y) { // touchsel.go: the overlay takes the sequence
		} else if t := b.touchPageAt(p.X, p.Y); t != nil {
			s.t, s.origin = t, b.pageOrigin()
			b.mouseX, b.mouseY = int(p.X), int(p.Y)
			b.chromeFocusMouse(platform.MouseEvent{X: int(p.X), Y: int(p.Y), Kind: platform.MouseDown})
			if b.addrFocus {
				b.blurAddress() // as a press on the page (handleMouse)
				b.dirtyCh = true
			}
		}
	}
	gen := tc.gen
	time.AfterFunc(longPressMS*time.Millisecond+10*time.Millisecond, func() {
		b.postUser(func() {
			if tc.gen != gen || tc.seq != s || tc.rec == nil {
				return
			}
			now := s.startTime + time.Since(s.startAt).Milliseconds()
			for _, g := range tc.rec.Tick(now) {
				b.touchGesture(s, g)
			}
		})
	})
}

// touchToPage sends a raw touch event to the sequence's page.
func (b *Browser) touchToPage(s *touchSeq, e platform.TouchEvent) {
	pe := e
	pe.Points = make([]platform.TouchPoint, len(e.Points))
	for i, p := range e.Points {
		p.X -= float64(s.origin.X)
		p.Y -= float64(s.origin.Y)
		pe.Points[i] = p
	}
	ch := s.t.page.SendTouch(pe, s.panning)
	switch e.Phase {
	case platform.TouchStart:
		s.starts++
		switch s.starts {
		case 1:
			s.startCh = ch
		case 2:
			s.zoomCh = ch // the second finger: its answer decides a pinch
		}
	case platform.TouchMove:
		if !s.panning {
			s.lastMoveCh = ch
		}
	}
}

// touchGesture acts on a recognised gesture.
func (b *Browser) touchGesture(s *touchSeq, g gesture) {
	if b.tselGesture(s, g) { // touchsel.go: handle drags, the toolbar, sheets
		return
	}
	if s.t == nil {
		b.chromeGesture(s, g)
		return
	}
	if g.Kind != gTap && g.Kind != gPinchEnd && b.tch.tap != nil {
		b.flushTap() // not a double tap
	}
	t := s.t
	px, py := g.X-float64(s.origin.X), g.Y-float64(s.origin.Y)
	switch g.Kind {
	case gTap:
		b.mouseX, b.mouseY = int(g.X), int(g.Y)
		b.tselTap(t) // touchsel.go: a tap clears the touch selection
		b.touchTap(s, g)
		b.dirtyCh = true
	case gLongPress:
		b.mouseX, b.mouseY = int(g.X), int(g.Y)
		b.tselLongPress(s, t, int(px), int(py)) // touchsel.go: select a word, or the context menu
	case gPanStart:
		if s.pan == consentGranted {
			break
		}
		if s.panning { // after a pinch the browser already has the sequence
			s.pan = consentGranted
			break
		}
		s.pan = consentPending
		if s.moveCh == nil && s.moveRes == nil {
			s.moveCh = s.lastMoveCh
		}
		b.touchConsent(s)
	case gPan:
		switch s.pan {
		case consentGranted:
			b.touchScroll(s, g.X, g.Y, g.DX, g.DY)
		case consentPending:
			s.pendDX += g.DX
			s.pendDY += g.DY
			s.pendX, s.pendY = g.X, g.Y
		}
	case gPanEnd:
		switch s.pan {
		case consentGranted:
			b.touchFling(s, px, py, g.VX, g.VY)
			s.pan = consentNone
		case consentPending:
			s.pendVX, s.pendVY, s.pendX, s.pendY = g.VX, g.VY, g.X, g.Y
		}
	case gPinchStart:
		s.zoom = consentPending
		s.pendScale = 1
		s.pendX, s.pendY = g.X, g.Y
		b.touchConsent(s)
	case gPinch:
		switch s.zoom {
		case consentGranted:
			b.touchPinch(t, g.Scale, px, py)
			s.pinchOn = true
		case consentPending:
			s.pendScale *= g.Scale
			s.pendX, s.pendY = g.X, g.Y
		}
	case gPinchEnd:
		if s.pinchOn {
			b.touchPinchEnd(t)
			s.pinchOn = false
		}
	case gCancel:
		if s.pinchOn {
			b.touchPinchEnd(t)
			s.pinchOn = false
		}
	}
}

// touchFling flings the page on from a pan's release velocity.
func (b *Browser) touchFling(s *touchSeq, px, py, vx, vy float64) {
	vx, vy = s.filter(vx, vy)
	page := s.t.page
	b.startFling(vx, vy, func(dx, dy float64) {
		page.TouchScroll(int(px), int(py), dx, dy) // goroutine-safe
	})
}

// filter drops the scroll axes touch-action forbids.
func (s *touchSeq) filter(dx, dy float64) (float64, float64) {
	if s.allow&engine.TouchPanX == 0 {
		dx = 0
	}
	if s.allow&engine.TouchPanY == 0 {
		dy = 0
	}
	return dx, dy
}

func (b *Browser) touchScroll(s *touchSeq, x, y, dx, dy float64) {
	dx, dy = s.filter(dx, dy)
	if dx == 0 && dy == 0 {
		return
	}
	s.t.page.TouchScroll(int(x)-s.origin.X, int(y)-s.origin.Y, dx, dy)
}

// recvAck stores the answer on ch if it arrived (non-blocking).
func recvAck(ch *<-chan engine.TouchAck, res **engine.TouchAck) bool {
	if *res != nil {
		return true
	}
	if *ch == nil {
		return true // never sent (or not needed): no answer to wait for
	}
	select {
	case a := <-*ch:
		*res, *ch = &a, nil
		return true
	default:
		return false
	}
}

// touchConsent decides the pending pan or zoom once the page answered
// (or touchAckTimeout passed): at once when the answers are there, else
// from a goroutine that waits for them and posts back.
func (b *Browser) touchConsent(s *touchSeq) {
	if s.waiting {
		return // the waiting goroutine decides
	}
	ok := recvAck(&s.startCh, &s.startRes)
	ok = recvAck(&s.moveCh, &s.moveRes) && ok
	ok = recvAck(&s.zoomCh, &s.zoomRes) && ok
	if ok {
		b.touchDecide(s)
		return
	}
	s.waiting = true
	startCh, moveCh, zoomCh := s.startCh, s.moveCh, s.zoomCh
	s.startCh, s.moveCh, s.zoomCh = nil, nil, nil
	deadline := time.Now().Add(touchAckTimeout)
	go func() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		var res [3]*engine.TouchAck
		chans := [3]<-chan engine.TouchAck{startCh, moveCh, zoomCh}
	wait:
		for i, ch := range chans {
			if ch == nil {
				continue
			}
			select {
			case a := <-ch:
				res[i] = &a
			case <-timer.C:
				break wait
			}
		}
		b.postUser(func() {
			s.waiting = false
			if res[0] != nil {
				s.startRes = res[0]
			}
			if res[1] != nil {
				s.moveRes = res[1]
			}
			if res[2] != nil {
				s.zoomRes = res[2]
			}
			if b.tch.gen == s.gen { // (also when the fingers already lifted)
				b.touchConsent(s) // (answers that came meanwhile; timed out ones count as allowed)
			}
		})
	}()
}

// touchDecide settles pending consents from the answers received (a
// missing answer timed out: allowed).
func (b *Browser) touchDecide(s *touchSeq) {
	start := engine.TouchAck{Allow: engine.TouchAllowAll}
	if s.startRes != nil && !s.startRes.Dropped {
		start = *s.startRes
	}
	prevented := func(a *engine.TouchAck) bool { return a != nil && a.Prevented }
	s.allow = start.Allow
	if s.pan == consentPending {
		if start.Prevented || prevented(s.moveRes) || s.allow&(engine.TouchPanX|engine.TouchPanY) == 0 {
			s.pan = consentDenied
		} else {
			s.pan, s.panning = consentGranted, true
			dx, dy := s.pendDX, s.pendDY
			s.pendDX, s.pendDY = 0, 0
			b.touchScroll(s, s.pendX, s.pendY, dx, dy)
			if vx, vy := s.pendVX, s.pendVY; (vx != 0 || vy != 0) && b.tch.seq == nil {
				// the pan ended while waiting: its fling
				s.pendVX, s.pendVY = 0, 0
				b.touchFling(s, s.pendX-float64(s.origin.X), s.pendY-float64(s.origin.Y), vx, vy)
			}
		}
	}
	if s.zoom == consentPending {
		if start.Prevented || prevented(s.zoomRes) || s.allow&engine.TouchZoom == 0 {
			s.zoom = consentDenied
		} else {
			s.zoom, s.panning = consentGranted, true
			if sc := s.pendScale; sc != 1 && sc > 0 {
				b.touchPinch(s.t, sc, s.pendX-float64(s.origin.X), s.pendY-float64(s.origin.Y))
				s.pinchOn = true
			}
			s.pendScale = 1
		}
	}
}

// chromeGesture: the backend fallback's mapping, for the chrome.
func (b *Browser) chromeGesture(s *touchSeq, g gesture) {
	x, y, mods := int(g.X), int(g.Y), s.mods
	switch g.Kind {
	case gTap:
		b.handleMouse(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove, Mods: mods})
		b.handleMouse(platform.MouseEvent{X: x, Y: y, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Mods: mods})
		b.handleMouse(platform.MouseEvent{X: x, Y: y, Button: platform.ButtonLeft, Kind: platform.MouseUp, Mods: mods})
		b.touchUnhover() // phone_chrome.go: no hover tooltip after a tap
	case gLongPress:
		b.handleMouse(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove, Mods: mods})
		b.handleMouse(platform.MouseEvent{X: x, Y: y, Button: platform.ButtonRight, Buttons: platform.ButtonsRight, Kind: platform.MouseDown, Mods: mods})
		b.handleMouse(platform.MouseEvent{X: x, Y: y, Button: platform.ButtonRight, Kind: platform.MouseUp, Mods: mods})
		b.touchUnhover()
		b.hapticLongPress()
	case gPan:
		b.handle(platform.WheelEvent{X: x, Y: y, DX: g.DX, DY: g.DY, DeltaMode: platform.DeltaPixel, Mods: mods})
	case gPanEnd:
		b.startFling(g.VX, g.VY, func(dx, dy float64) {
			b.postUser(func() {
				b.handle(platform.WheelEvent{X: x, Y: y, DX: dx, DY: dy, DeltaMode: platform.DeltaPixel})
			})
		})
	case gPinch:
		if g.Scale > 0 {
			b.handle(platform.WheelEvent{X: x, Y: y, DY: -math.Log(g.Scale) * pinchWheelScale, DeltaMode: platform.DeltaPixel, Mods: mods | platform.ModCtrl})
		}
	}
}

// pinchWheelScale converts the log of a pinch's scale change to a
// Ctrl+wheel delta (device px), as the backend's fallback.
const pinchWheelScale = 90.0

// touchPinch zooms t's page by the factor scale (since the previous
// step) around fx, fy (page-area device px): the page scale of a mobile
// viewport (engine Page.PinchZoom: no reflow), else browser zoom steps
// as Ctrl+wheel.
func (b *Browser) touchPinch(t *tab, scale, fx, fy float64) {
	if !(scale > 0) || math.IsInf(scale, 0) {
		return
	}
	if b.mobileViewport() || t.page != nil && t.page.ShowsPDFViewer() { // mobileviewport.go, pdfzoom.go
		t.page.PinchZoom(scale, fx, fy)
		return
	}
	b.wheelZoom(platform.WheelEvent{DY: -math.Log(scale) * pinchWheelScale, DeltaMode: platform.DeltaPixel, Mods: platform.ModCtrl})
}

// touchPinchEnd ends a pinch on t's page.
func (b *Browser) touchPinchEnd(t *tab) {
	if b.mobileViewport() {
		t.page.PinchEnd()
	}
	b.zoomAcc = 0
}

// Double-tap zoom. On a page laid out wider than the screen (a mobile
// viewport that can zoom out below 1: no width=device-width) a tap waits
// doubleTapMS for a second one, which zooms (Page.DoubleTapZoom) instead
// of clicking. Pages with width=device-width, touch-action other than
// auto, or no mobile viewport get their click at once, as in Chrome.
const (
	doubleTapMS   = 300
	doubleTapSlop = 40 // dp between the two taps
)

type pendingTap struct {
	t      *tab
	x, y   float64 // window device px
	px, py int     // page-area device px
	mods   platform.Mods
	gen    int
}

// doubleTapZoomable reports whether taps on t's page wait for a double tap.
func (b *Browser) doubleTapZoomable(s *touchSeq) bool {
	if !b.mobileViewport() || s.startRes != nil && s.startRes.Allow&engine.TouchDoubleTap == 0 {
		return false
	}
	_, lo, hi := s.t.page.PageScale()
	return hi > lo && lo < 0.99
}

// touchTap handles a tap on the page.
func (b *Browser) touchTap(s *touchSeq, g gesture) {
	tc := &b.tch
	px, py := int(g.X)-s.origin.X, int(g.Y)-s.origin.Y
	if pt := tc.tap; pt != nil && pt.t == s.t && math.Hypot(g.X-pt.x, g.Y-pt.y) < doubleTapSlop*b.scale {
		tc.tap = nil
		s.t.page.DoubleTapZoom(float64(px), float64(py))
		return
	}
	b.flushTap()
	recvAck(&s.startCh, &s.startRes)
	if !b.doubleTapZoomable(s) {
		s.t.page.Tap(px, py, s.mods)
		return
	}
	tc.gen++
	pt := &pendingTap{t: s.t, x: g.X, y: g.Y, px: px, py: py, mods: s.mods, gen: tc.gen}
	tc.tap = pt
	time.AfterFunc(doubleTapMS*time.Millisecond, func() {
		b.postUser(func() {
			if tc.tap == pt {
				b.flushTap()
			}
		})
	})
}

// flushTap delivers a tap that was waiting for a double tap.
func (b *Browser) flushTap() {
	if pt := b.tch.tap; pt != nil {
		b.tch.tap = nil
		pt.t.page.Tap(pt.px, pt.py, pt.mods)
	}
}

// hapticLongPress gives the long-press tick where the window can.
func (b *Browser) hapticLongPress() {
	if h, ok := b.win.(platform.Haptics); ok {
		h.Haptic(platform.HapticLongPress)
	}
}

// startFling continues a pan at release velocity vx, vy (content px/s)
// with exponentially decaying speed; scroll (called from the fling's
// goroutine) applies each frame's whole-pixel delta. The next touch
// stops it.
func (b *Browser) startFling(vx, vy float64, scroll func(dx, dy float64)) {
	b.stopFling()
	sc := b.scale
	if !(sc > 0) {
		sc = 1
	}
	if sp := math.Hypot(vx, vy); sp < flingMinDP*sc || math.IsNaN(sp) {
		return
	} else if lim := maxFlingDP * sc; sp > lim {
		vx, vy = vx*lim/sp, vy*lim/sp
	}
	stop := make(chan struct{})
	b.tch.flingStop = stop
	go func() {
		tk := time.NewTicker(flingFrameMS * time.Millisecond)
		defer tk.Stop()
		start := time.Now()
		last := start
		var accX, accY float64
		for {
			select {
			case <-stop:
				return
			case now := <-tk.C:
				dt := now.Sub(last).Seconds()
				last = now
				if dt <= 0 || dt > 0.1 {
					dt = flingFrameMS / 1000.0
				}
				var mx, my float64
				mx, vx = flingStep(vx, dt)
				my, vy = flingStep(vy, dt)
				accX += mx
				accY += my
				dx, dy := math.Trunc(accX), math.Trunc(accY)
				accX -= dx
				accY -= dy
				if dx != 0 || dy != 0 {
					select {
					case <-stop:
						return
					default:
					}
					scroll(dx, dy)
				}
				if math.Hypot(vx, vy) < flingStopDP*sc || now.Sub(start) > flingMaxMS*time.Millisecond {
					return
				}
			}
		}
	}()
}

// stopFling stops a running fling.
func (b *Browser) stopFling() {
	if c := b.tch.flingStop; c != nil {
		close(c)
		b.tch.flingStop = nil
	}
}
