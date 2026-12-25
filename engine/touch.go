package engine

import (
	"math"
	"strings"
	"sync"
	"time"

	"browser/css"
	"browser/dom"
	"browser/platform"
	"browser/webapi"
)

// Touch input (Touch Events, Pointer Events with pointerType "touch").
//
// The ui recognises gestures itself on touch screens
// (platform.TouchEventer) and drives the page through:
//
//   - SendTouch (or SendInput with a platform.TouchEvent): every raw
//     touch event. The engine fires pointerover/enter/down, touchstart,
//     pointermove, touchmove, pointerup/out/leave, touchend and
//     pointercancel/touchcancel, and reports through the returned
//     channel whether a listener called preventDefault (Chrome's touch
//     ack: a non-passive touchstart or touchmove listener can keep the
//     browser from scrolling or zooming). Pointer events come before the
//     touch events of the same change, as in Chrome. A touch is
//     implicitly captured by its pointerdown target; the target of every
//     Touch is the element hit at touchstart.
//   - Tap: the compatibility mouse events (mousemove, mousedown,
//     mouseup) and click after a tap that no listener cancelled.
//   - LongPress: the contextmenu event and the browser's context menu.
//   - TouchScroll: drag and fling scrolling of the scroller under the
//     finger, without wheel events.
//
// Once the ui pans or zooms with a touch sequence it sends the
// following moves with panning set: touchmove is then not cancelable
// and the touches' pointers get pointercancel (Pointer Events: the
// browser took the pointer over), after which they fire no more pointer
// events.
//
// Bounds: at most platform.MaxTouchPoints touches, coalesced queued
// moves, frame descent depth maxTouchFrameDepth.

// TouchAllow is the set of browser gestures a touch-action allows.
type TouchAllow uint8

const (
	TouchPanX      TouchAllow = 1 << iota // horizontal panning
	TouchPanY                             // vertical panning
	TouchZoom                             // pinch zoom
	TouchDoubleTap                        // double-tap zoom (touch-action auto only)

	TouchAllowAll = TouchPanX | TouchPanY | TouchZoom | TouchDoubleTap
)

// TouchAck is the page's answer to a touch event (SendTouch).
type TouchAck struct {
	// Prevented: a listener cancelled the touchstart, touchmove or
	// touchend (the browser must not pan or zoom, nor tap after a
	// cancelled touchstart or touchend).
	Prevented bool
	// Allow: for a touchstart, the effective touch-action at the touch's
	// target (intersection over the element and its ancestors, through
	// frames). TouchAllowAll for other events.
	Allow TouchAllow
	// Dropped: the page did not handle the event (closed, or no
	// document).
	Dropped bool
}

const maxTouchFrameDepth = 8

// touchPt is one touch of the current sequence (loop goroutine).
type touchPt struct {
	id         int // platform finger id
	pid        int // pointerId
	ds         *docState
	target     *dom.Node // hit at touchstart: target of every Touch
	hover      *dom.Node // current pointer event target (boundary events)
	capture    *dom.Node // pointer capture target
	pendCap    *dom.Node // pending pointer capture target
	offX, offY float64   // origin of ds in top-level client CSS px
	sx, sy     float64   // top-level client CSS px
	cx, cy     float64   // client CSS px in ds
	rx, ry     float64   // contact radius, CSS px
	force      float64
	stylus     bool
	primary    bool
	ptrGone    bool // pointercancel fired: no more pointer events
}

type touchSlot struct {
	ev      platform.TouchEvent
	panning bool
	chans   []chan TouchAck
}

type scrollSlot struct {
	x, y   int
	fx     int // x for the compositor (visual viewport offset applied)
	dx, dy float64
	since  time.Time // waiting for a commit since (touchScrollTask)
}

// touchState is Page.tch.
type touchState struct {
	// mu guards the queued slots (any goroutine)
	mu         sync.Mutex
	pendMove   *touchSlot
	pendScroll *scrollSlot
	syncQueued bool // a task to sync a compositor touch scroll is queued

	// loop goroutine
	pts          []*touchPt
	nextPID      int
	panning      bool     // option of the event being handled
	ack          TouchAck // result of the event being handled
	seqPrevented bool     // touchstart/touchend cancelled or touchcancel: no tap, no context menu
	compatOff    bool     // pointerdown cancelled: a tap fires click only
	compat       bool     // a tap's compatibility mouse events are being dispatched
	lastPID      int

	sel   touchSelState  // touch text selection (touchsel.go)
	ind   scrollIndState // overlay scroll indicators (touchind.go)
	forms formSheetState // ui pickers of form controls (touchforms.go)
	rng   rangeDrag      // a range input's thumb drag (rangeinput.go)
}

// SendTouch delivers a raw touch event (goroutine-safe). panning: the
// browser is panning or zooming with this sequence (see above). The
// channel (buffered) receives exactly one TouchAck, after the page's
// listeners ran. Queued moves are coalesced: a move posted while an
// earlier move with the same fingers and option is still queued
// replaces it, and both channels get the answer to the merged move.
func (p *Page) SendTouch(ev platform.TouchEvent, panning bool) <-chan TouchAck {
	ch := make(chan TouchAck, 1)
	ev = sanitizeTouch(ev)
	t := &p.tch
	t.mu.Lock()
	if ev.Phase == platform.TouchMove {
		if s := t.pendMove; s != nil && s.panning == panning && sameFingers(s.ev, ev) {
			s.ev = ev
			if len(s.chans) < 16 {
				s.chans = append(s.chans, ch)
			} else {
				ch <- TouchAck{Allow: TouchAllowAll}
			}
			t.mu.Unlock()
			return ch
		}
	}
	s := &touchSlot{ev: ev, panning: panning, chans: []chan TouchAck{ch}}
	if ev.Phase == platform.TouchMove {
		t.pendMove = s
	} else {
		t.pendMove = nil
	}
	t.mu.Unlock()
	take := func() (platform.TouchEvent, []chan TouchAck) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.pendMove == s {
			t.pendMove = nil
		}
		chans := s.chans
		s.chans = nil
		return s.ev, chans
	}
	if !p.post("user-interaction", func() {
		e, chans := take()
		ack := TouchAck{Dropped: true}
		p.safely("touch", func() { ack = p.runTouch(e, s.panning) })
		for _, c := range chans {
			c <- ack
		}
	}) {
		_, chans := take()
		for _, c := range chans {
			c <- TouchAck{Dropped: true}
		}
	}
	return ch
}

// sanitizeTouch copies ev's points (the caller may reuse the slice) and
// drops what is out of bounds: more than MaxTouchPoints points,
// non-finite or absurd coordinates.
func sanitizeTouch(ev platform.TouchEvent) platform.TouchEvent {
	n := min(len(ev.Points), platform.MaxTouchPoints)
	pts := make([]platform.TouchPoint, 0, n)
	changed := -1
	for i := 0; i < n; i++ {
		pt := ev.Points[i]
		if !finiteIn(pt.X, 1e6) || !finiteIn(pt.Y, 1e6) {
			continue
		}
		if !finiteIn(pt.Pressure, 1e3) || pt.Pressure < 0 {
			pt.Pressure = 0
		}
		if !finiteIn(pt.Radius, 1e4) || pt.Radius < 0 {
			pt.Radius = 0
		}
		if i == ev.Changed {
			changed = len(pts)
		}
		pts = append(pts, pt)
	}
	ev.Points, ev.Changed = pts, changed
	return ev
}

func finiteIn(v, lim float64) bool { return !math.IsNaN(v) && v >= -lim && v <= lim }

func sameFingers(a, b platform.TouchEvent) bool {
	if len(a.Points) != len(b.Points) {
		return false
	}
	for i := range a.Points {
		if a.Points[i].ID != b.Points[i].ID {
			return false
		}
	}
	return true
}

// runTouch handles one touch event as platform input (loop goroutine).
func (p *Page) runTouch(e platform.TouchEvent, panning bool) TouchAck {
	t := &p.tch
	t.panning = panning
	t.ack = TouchAck{Allow: TouchAllowAll, Dropped: p.cur == nil || p.cur.unloaded}
	p.handleInput(e) // (activation bookkeeping, then handleTouch)
	t.panning = false
	return t.ack
}

// touchClient maps a page-area device pixel point to top-level client
// CSS px, through the visual viewport (viewport.go).
func (p *Page) touchClient(x, y float64) (float64, float64) {
	if !(p.dpr > 0) {
		return x, y
	}
	return p.mapInputPoint(x, y)
}

// handleTouch dispatches a touch event (loop goroutine; from
// handleInput).
func (p *Page) handleTouch(e platform.TouchEvent) {
	t := &p.tch
	t.prune()
	switch e.Phase {
	case platform.TouchStart:
		if e.Changed < 0 || e.Changed >= len(e.Points) {
			return
		}
		p.touchStart(e, e.Points[e.Changed])
	case platform.TouchMove:
		p.touchMove(e)
	case platform.TouchEnd:
		if e.Changed < 0 || e.Changed >= len(e.Points) {
			return
		}
		p.touchEnd(e, e.Points[e.Changed])
	case platform.TouchCancel:
		p.touchCancel(e)
	}
}

// prune forgets touches whose document went away.
func (t *touchState) prune() {
	k := 0
	for _, pt := range t.pts {
		if pt.ds != nil && pt.ds.current() {
			t.pts[k] = pt
			k++
		}
	}
	clear(t.pts[k:])
	t.pts = t.pts[:k]
}

func (t *touchState) find(id int) *touchPt {
	for _, pt := range t.pts {
		if pt.id == id {
			return pt
		}
	}
	return nil
}

func (t *touchState) remove(pt *touchPt) {
	for i, q := range t.pts {
		if q == pt {
			copy(t.pts[i:], t.pts[i+1:])
			t.pts[len(t.pts)-1] = nil
			t.pts = t.pts[:len(t.pts)-1]
			return
		}
	}
}

// touchDoc finds the document under the top-level client point and the
// point in it.
func (p *Page) touchDoc(vx, vy float64) (ds *docState, cx, cy, offX, offY float64) {
	ds = p.cur
	cx, cy = vx, vy
	for i := 0; i < maxTouchFrameDepth; i++ {
		child, r := ds.frameAt(cx, cy)
		if child == nil {
			break
		}
		cx -= r.Min.X
		cy -= r.Min.Y
		offX += r.Min.X
		offY += r.Min.Y
		ds = child
	}
	return ds, cx, cy, offX, offY
}

func (pt *touchPt) setPos(p *Page, tp platform.TouchPoint) {
	pt.sx, pt.sy = p.touchClient(tp.X, tp.Y)
	pt.cx, pt.cy = pt.sx-pt.offX, pt.sy-pt.offY
	dpr := p.dpr
	if dpr <= 0 {
		dpr = 1
	}
	pt.rx = tp.Radius / dpr
	pt.ry = pt.rx
	pt.force = tp.Pressure
	if pt.force > 1 {
		pt.force = 1
	}
}

func (p *Page) touchStart(e platform.TouchEvent, tp platform.TouchPoint) {
	t := &p.tch
	ds := p.cur
	if ds == nil || ds.unloaded {
		return
	}
	if old := t.find(tp.ID); old != nil {
		t.remove(old) // its end was lost
	}
	if len(t.pts) == 0 {
		t.seqPrevented, t.compatOff = false, false
	}
	if len(t.pts) >= platform.MaxTouchPoints {
		return
	}
	vx, vy := p.touchClient(tp.X, tp.Y)
	d, cx, cy, offX, offY := p.touchDoc(vx, vy)
	target, _ := d.hit(cx, cy)
	if target == nil {
		return
	}
	t.nextPID++
	if t.nextPID < 2 || t.nextPID > 1<<30 {
		t.nextPID = 2 // (1 is the mouse)
	}
	pt := &touchPt{id: tp.ID, pid: t.nextPID, ds: d, target: target, offX: offX, offY: offY,
		stylus: tp.Tool == platform.ToolStylus || tp.Tool == platform.ToolEraser, primary: len(t.pts) == 0}
	pt.setPos(p, tp)
	t.pts = append(t.pts, pt)
	t.lastPID = pt.pid
	t.ack.Allow = touchAllowAt(d, target)

	// pointer events: implicit capture by the pointerdown target, set
	// before the pointerdown listeners run (Pointer Events §11)
	pt.pendCap = target
	p.ptrBoundary(pt, target, e.Mods, 1)
	if !d.current() {
		return
	}
	if !p.firePtr(pt, "pointerdown", target, e.Mods, 0, 1) && pt.primary {
		t.compatOff = true // no compatibility mouse events for this tap
	}
	if !d.current() {
		return
	}
	if p.fireTouch(pt, "touchstart", []*touchPt{pt}, e.Mods, true) {
		t.seqPrevented = true
		t.ack.Prevented = true
	} else if !t.compatOff && d.current() && p.rangeTouchStart(pt) {
		t.ack.Allow &= TouchZoom // the drag moves the thumb (rangeinput.go)
	} else if !t.compatOff && d.current() && d.pdf != nil && d.pdf.startSidebarTouchDrag(pt) {
		t.ack.Allow = 0 // the drag resizes the PDF sidebar (pdfview.go)
	}
}

func (p *Page) touchMove(e platform.TouchEvent) {
	t := &p.tch
	var moved []*touchPt
	for _, tp := range e.Points {
		pt := t.find(tp.ID)
		if pt == nil {
			continue
		}
		ox, oy, of := pt.sx, pt.sy, pt.force
		pt.setPos(p, tp)
		if math.Abs(pt.sx-ox) > 1e-3 || math.Abs(pt.sy-oy) > 1e-3 || pt.force != of {
			moved = append(moved, pt)
		}
	}
	if len(moved) == 0 {
		return
	}
	for _, pt := range moved {
		if pt.ptrGone || !pt.ds.current() {
			continue
		}
		if t.panning {
			p.ptrCancel(pt, e.Mods)
			continue
		}
		p.processTouchCapture(pt, e.Mods)
		target := pt.capture
		if target == nil || !target.IsConnected() {
			target, _ = pt.ds.hit(pt.cx, pt.cy)
		}
		p.ptrBoundary(pt, target, e.Mods, 1)
		if pt.ds.current() {
			p.firePtr(pt, "pointermove", target, e.Mods, -1, 1)
		}
		p.rangeTouchMove(pt) // rangeinput.go
		if pt.ds.current() && pt.ds.pdf != nil {
			pt.ds.pdf.moveSidebarTouchDrag(pt) // pdfview.go
		}
	}
	// one touchmove per target
	for len(moved) > 0 {
		tg := moved[0].target
		var grp, rest []*touchPt
		for _, pt := range moved {
			if pt.target == tg {
				grp = append(grp, pt)
			} else {
				rest = append(rest, pt)
			}
		}
		moved = rest
		if grp[0].ds.current() && p.fireTouch(grp[0], "touchmove", grp, e.Mods, !t.panning) {
			t.ack.Prevented = true
		}
	}
}

func (p *Page) touchEnd(e platform.TouchEvent, tp platform.TouchPoint) {
	t := &p.tch
	pt := t.find(tp.ID)
	if pt == nil {
		return
	}
	pt.setPos(p, tp)
	pt.force = 0
	if !pt.ptrGone && pt.ds.current() {
		p.processTouchCapture(pt, e.Mods)
		target := pt.capture
		if target == nil || !target.IsConnected() {
			target, _ = pt.ds.hit(pt.cx, pt.cy)
		}
		p.firePtr(pt, "pointerup", target, e.Mods, 0, 0)
		p.ptrRelease(pt, e.Mods)
	}
	t.remove(pt)
	p.rangeTouchEnd(pt) // rangeinput.go
	if pt.ds.current() && pt.ds.pdf != nil {
		pt.ds.pdf.endSidebarTouchDrag(pt, true) // pdfview.go
	}
	if pt.ds.current() && p.fireTouch(pt, "touchend", []*touchPt{pt}, e.Mods, !t.panning) {
		t.seqPrevented = true
		t.ack.Prevented = true
	}
}

func (p *Page) touchCancel(e platform.TouchEvent) {
	t := &p.tch
	pts := t.pts
	t.pts = nil
	t.seqPrevented = true
	p.rangeTouchEnd(nil) // rangeinput.go
	for _, d := range p.allDocs() {
		if d.pdf != nil {
			d.pdf.endSidebarTouchDrag(nil, false) // pdfview.go
		}
	}
	for _, pt := range pts {
		if !pt.ptrGone && pt.ds.current() {
			p.ptrCancel(pt, e.Mods)
		}
	}
	for len(pts) > 0 {
		tg := pts[0].target
		var grp, rest []*touchPt
		for _, pt := range pts {
			if pt.target == tg {
				grp = append(grp, pt)
			} else {
				rest = append(rest, pt)
			}
		}
		pts = rest
		if grp[0].ds.current() {
			p.fireTouch(grp[0], "touchcancel", grp, e.Mods, false)
		}
	}
}

// ptrCancel fires pointercancel and ends the pointer (the browser took
// it over).
func (p *Page) ptrCancel(pt *touchPt, mods platform.Mods) {
	target := pt.capture
	if target == nil || !target.IsConnected() {
		target = pt.hover
	}
	if target == nil || !target.IsConnected() {
		target = pt.target
	}
	p.firePtr(pt, "pointercancel", target, mods, -1, 0)
	p.ptrRelease(pt, mods)
	pt.ptrGone = true
}

// ptrRelease ends a pointer after pointerup or pointercancel: implicit
// release of the capture, then pointerout and pointerleave (a touch
// pointer leaves when it is lifted).
func (p *Page) ptrRelease(pt *touchPt, mods platform.Mods) {
	pt.pendCap = nil
	p.processTouchCapture(pt, mods)
	p.ptrBoundary(pt, nil, mods, 0)
}

// processTouchCapture applies a changed pending capture target.
func (p *Page) processTouchCapture(pt *touchPt, mods platform.Mods) {
	ds := pt.ds
	if pc := pt.pendCap; pc != nil && (!pc.IsConnected() || pc.OwnerDocument != ds.doc) {
		pt.pendCap = nil
	}
	for i := 0; i < 4 && pt.pendCap != pt.capture && ds.current(); i++ {
		old := pt.capture
		pt.capture = pt.pendCap
		if old != nil {
			tg := old
			if !old.IsConnected() || old.OwnerDocument != ds.doc {
				tg = &ds.doc.Node
			}
			p.firePtr(pt, "lostpointercapture", tg, mods, -1, 0)
		}
		if c := pt.capture; c != nil && c.IsConnected() && ds.current() {
			p.firePtr(pt, "gotpointercapture", c, mods, -1, 0)
		}
	}
}

// ptrBoundary moves the pointer's target to n firing pointerout,
// pointerleave, pointerover and pointerenter.
func (p *Page) ptrBoundary(pt *touchPt, n *dom.Node, mods platform.Mods, buttons int) {
	old := pt.hover
	if old != nil && (!old.IsConnected() || old.OwnerDocument != pt.ds.doc) {
		old = nil
	}
	if old == n {
		return
	}
	pt.hover = n
	ds := pt.ds
	if old != nil {
		p.firePtr(pt, "pointerout", old, mods, -1, buttons)
		depth := 0
		for x := old; x != nil && x.Type == dom.ElementNode && depth < 1000 && ds.current(); x = x.Parent {
			depth++
			if n != nil && x.IsInclusiveAncestorOf(n) {
				break
			}
			p.firePtr(pt, "pointerleave", x, mods, -1, buttons)
		}
	}
	if n != nil && ds.current() {
		p.firePtr(pt, "pointerover", n, mods, -1, buttons)
		var chain []*dom.Node
		for x := n; x != nil && x.Type == dom.ElementNode && len(chain) < 1000; x = x.Parent {
			if old != nil && x.IsInclusiveAncestorOf(old) {
				break
			}
			chain = append(chain, x)
		}
		for i := len(chain) - 1; i >= 0 && ds.current(); i-- {
			p.firePtr(pt, "pointerenter", chain[i], mods, -1, buttons)
		}
	}
}

// firePtr dispatches a pointer event of touch pt at target; it reports
// whether no listener cancelled it.
func (p *Page) firePtr(pt *touchPt, typ string, target *dom.Node, mods platform.Mods, button, buttons int) bool {
	if target == nil {
		return true
	}
	bubbles, cancelable := true, true
	switch typ {
	case "pointerenter", "pointerleave":
		bubbles, cancelable = false, false
	case "pointercancel", "gotpointercapture", "lostpointercapture":
		cancelable = false
	}
	ptype := "touch"
	if pt.stylus {
		ptype = "pen"
	}
	pressure := 0.0
	if buttons != 0 {
		pressure = pt.force
		if pressure <= 0 {
			pressure = 0.5
		}
	}
	d := &webapi.EventData{
		ScreenX: pt.sx, ScreenY: pt.sy, ClientX: pt.cx, ClientY: pt.cy,
		Button: button, Buttons: buttons,
		PointerID: pt.pid, Width: math.Max(1, 2*pt.rx), Height: math.Max(1, 2*pt.ry), Pressure: pressure,
		PointerType: ptype, IsPrimary: pt.primary,
	}
	d.CtrlKey, d.ShiftKey, d.AltKey, d.MetaKey = modsDetail(mods)
	ev := dom.NewEvent(typ, bubbles, cancelable)
	ev.Composed = true
	ev.Interface = "PointerEvent"
	ev.Detail = d
	pt.ds.dispatch(target, ev)
	return !ev.DefaultPrevented()
}

// fireTouch dispatches a touch event at the target of changed[0] (all
// of changed share it); it reports whether a listener cancelled it.
func (p *Page) fireTouch(at *touchPt, typ string, changed []*touchPt, mods platform.Mods, cancelable bool) bool {
	ds := at.ds
	td := &webapi.TouchData{}
	for _, pt := range p.tch.pts {
		if pt.ds != ds {
			continue // touches in other documents are not listed
		}
		tp := pt.touchPoint()
		td.Touches = append(td.Touches, tp)
		if pt.target == at.target {
			td.TargetTouches = append(td.TargetTouches, tp)
		}
	}
	for _, pt := range changed {
		td.ChangedTouches = append(td.ChangedTouches, pt.touchPoint())
	}
	d := &webapi.EventData{Touch: td}
	d.CtrlKey, d.ShiftKey, d.AltKey, d.MetaKey = modsDetail(mods)
	ev := dom.NewEvent(typ, true, cancelable)
	ev.Composed = true
	ev.Interface = "TouchEvent"
	ev.Detail = d
	ds.dispatch(at.target, ev)
	return ev.DefaultPrevented()
}

func (pt *touchPt) touchPoint() webapi.TouchPoint {
	tt := "direct"
	if pt.stylus {
		tt = "stylus"
	}
	return webapi.TouchPoint{
		Identifier: pt.pid, Target: pt.target,
		ScreenX: pt.sx, ScreenY: pt.sy, ClientX: pt.cx, ClientY: pt.cy,
		PageX: pt.cx + pt.ds.scrollX, PageY: pt.cy + pt.ds.scrollY,
		RadiusX: pt.rx, RadiusY: pt.ry, Force: pt.force, TouchType: tt,
	}
}

// touchAllowAt computes the effective touch-action at n: the
// intersection of the touch-action of n and its ancestors, through the
// embedding frames.
func touchAllowAt(ds *docState, n *dom.Node) TouchAllow {
	allow := TouchAllowAll
	for i := 0; ds != nil && i <= maxTouchFrameDepth; i++ {
		depth := 0
		for x := n; x != nil && depth < 4096; x = x.Parent {
			depth++
			if x.Type != dom.ElementNode {
				continue
			}
			if cs := ds.res.Style(x); cs != nil {
				allow &= parseTouchAction(cs.TouchAction)
			}
		}
		n = ds.frameEl
		ds = ds.parent
	}
	return allow
}

func parseTouchAction(v css.TouchActions) TouchAllow {
	s := strings.TrimSpace(string(v))
	if s == "" || s == "auto" {
		return TouchAllowAll
	}
	var a TouchAllow
	for _, w := range strings.Fields(s) {
		switch w {
		case "none":
			return 0
		case "manipulation":
			a |= TouchPanX | TouchPanY | TouchZoom
		case "pan-x", "pan-left", "pan-right":
			a |= TouchPanX
		case "pan-y", "pan-up", "pan-down":
			a |= TouchPanY
		case "pinch-zoom":
			a |= TouchZoom
		}
	}
	return a
}

// ---------------------------------------------------------------------------
// Gestures the ui recognised

// Tap fires the compatibility mouse events and click of a tap at x, y
// (page-area device px) unless a listener cancelled the sequence's
// touchstart or touchend (goroutine-safe). A cancelled pointerdown
// suppresses the mouse events but not the click.
func (p *Page) Tap(x, y int, mods platform.Mods) {
	p.post("user-interaction", func() {
		t := &p.tch
		if t.seqPrevented || p.cur == nil || p.cur.unloaded {
			return
		}
		t.compat = true
		defer func() { t.compat = false }()
		for _, e := range []platform.MouseEvent{
			{X: x, Y: y, Kind: platform.MouseMove, Mods: mods},
			{X: x, Y: y, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Mods: mods},
			{X: x, Y: y, Button: platform.ButtonLeft, Kind: platform.MouseUp, Mods: mods},
		} {
			if ev, ok := p.vvInput(e); ok { // through the visual viewport, as SendInput (viewport.go)
				p.handleInput(ev)
			}
		}
	})
}

// touchCompatSkip reports whether a mouse or pointer event the mouse
// code fires is not dispatched while a tap's compatibility events are:
// the touch already had its pointer events, and a cancelled pointerdown
// suppresses the mouse events.
func (p *Page) touchCompatSkip(typ string) bool {
	if !p.tch.compat {
		return false
	}
	if strings.HasPrefix(typ, "pointer") || strings.HasSuffix(typ, "pointercapture") {
		return true
	}
	return p.tch.compatOff && strings.HasPrefix(typ, "mouse")
}

// touchCompatDetail marks the mouse detail of a tap's compatibility
// events as coming from the touch (click is a PointerEvent with
// pointerType "touch").
func (p *Page) touchCompatDetail(d *MouseDetail) {
	if p.tch.compat {
		d.PointerType, d.PointerID = "touch", p.tch.lastPID
	}
}

// LongPress fires contextmenu at x, y (page-area device px) and, unless
// cancelled, opens the context menu (Config.OnContextMenu). The channel
// receives whether the menu was opened (goroutine-safe).
func (p *Page) LongPress(x, y int, mods platform.Mods) <-chan bool {
	ch := make(chan bool, 1)
	ok := p.post("user-interaction", func() {
		opened := false
		defer func() { ch <- opened }()
		t := &p.tch
		if t.seqPrevented || p.cur == nil || p.cur.unloaded {
			return
		}
		p.safely("longpress", func() {
			vx, vy := p.touchClient(float64(x), float64(y))
			ds, cx, cy, _, _ := p.touchDoc(vx, vy)
			ds.in.mx, ds.in.my, ds.in.mods = cx, cy, mods
			target, local := ds.hit(cx, cy)
			if target == nil {
				return
			}
			d := ds.mouseDetail(0, local)
			d.PointerType, d.PointerID = "touch", t.lastPID
			if ds.fireMouse(target, "contextmenu", true, true, d, nil) && ds.current() {
				ds.openContextMenu(target)
				opened = p.cfg.OnContextMenu != nil
			}
		})
	})
	if !ok {
		ch <- false
	}
	return ch
}

// TouchScroll scrolls by dx, dy (device px, positive: content moves up
// or left, as a wheel delta) the scroller under x, y (page-area device
// px): the innermost scroll container that can move, chaining up to
// the viewport and out of frames. No wheel event is dispatched
// (goroutine-safe). The compositor scrolls the viewport at once when it
// can; queued scrolls are coalesced.
func (p *Page) TouchScroll(x, y int, dx, dy float64) {
	if !finiteIn(dx, 1e6) || !finiteIn(dy, 1e6) || dx == 0 && dy == 0 {
		return
	}
	// a zoomed-in mobile viewport pans horizontally first (viewport.go)
	if dx, _ = p.vvPan(dx, 0); dx == 0 && dy == 0 {
		return
	}
	p.inputMu.Lock()
	fast := false
	fx := x
	if dx == 0 && p.threadedScroll() {
		if me, ok := p.vvInput(platform.MouseEvent{X: x, Y: y}); ok {
			fx = me.(platform.MouseEvent).X
		}
		fast = p.comp.touchScroll(fx, y, dy)
	}
	p.inputMu.Unlock()
	t := &p.tch
	if fast {
		// the loop takes the compositor's scroll before its next task
		// (scroll events, script): make sure there is one
		t.mu.Lock()
		queued := t.syncQueued
		t.syncQueued = true
		t.mu.Unlock()
		if !queued && !p.post("user-interaction", func() {
			t.mu.Lock()
			t.syncQueued = false
			t.mu.Unlock()
		}) {
			t.mu.Lock()
			t.syncQueued = false
			t.mu.Unlock()
		}
		return
	}
	t.mu.Lock()
	if s := t.pendScroll; s != nil {
		s.x, s.y, s.fx = x, y, fx
		s.dx += dx
		s.dy += dy
		t.mu.Unlock()
		return
	}
	s := &scrollSlot{x: x, y: y, fx: fx, dx: dx, dy: dy}
	t.pendScroll = s
	t.mu.Unlock()
	p.postTouchScroll(s)
}

// touchDeferMax bounds how long a touch scroll waits on the loop for a
// commit the compositor can scroll (touchScrollTask).
const touchDeferMax = 100 * time.Millisecond

// postTouchScroll queues the loop task of touch scroll slot s (the
// pending slot, t.pendScroll).
func (p *Page) postTouchScroll(s *scrollSlot) {
	t := &p.tch
	if !p.post("user-interaction", func() { p.touchScrollTask(s) }) {
		t.mu.Lock()
		if t.pendScroll == s {
			t.pendScroll = nil
		}
		t.mu.Unlock()
	}
}

// touchScrollTask applies a touch scroll the compositor declined (loop
// goroutine).
func (p *Page) touchScrollTask(s *scrollSlot) {
	t := &p.tch
	t.mu.Lock()
	e := *s
	if t.pendScroll == s {
		t.pendScroll = nil
	}
	t.mu.Unlock()
	ds := p.cur
	if ds == nil || ds.unloaded {
		return
	}
	if e.dx == 0 && p.threadedScroll() {
		// the compositor may take it now that a frame was committed: a
		// scroll made here would drop the commit (mainScrolled) and
		// leave the rest of a fling to the loop, a frame at a time
		if p.comp.touchScroll(e.fx, e.y, e.dy) {
			return
		}
		// no commit yet (the loop scrolled, or the viewport layer was
		// animating while the page was not scrolled): wait for the next
		// rendering step's, a little
		now := time.Now()
		if e.since.IsZero() {
			e.since = now
		}
		if p.tiles.bands != nil && p.comp.softDecline() && now.Sub(e.since) < touchDeferMax {
			p.scrolled = true // (a rendering step commits)
			t.mu.Lock()
			if n := t.pendScroll; n != nil {
				// (a newer slot has its own task)
				n.dx += e.dx
				n.dy += e.dy
				if n.since.IsZero() || e.since.Before(n.since) {
					n.since = e.since
				}
				t.mu.Unlock()
				return
			}
			ns := e
			t.pendScroll = &ns
			t.mu.Unlock()
			p.postTouchScroll(&ns)
			return
		}
	}
	p.safely("touch scroll", func() {
		vx, vy := p.touchClient(float64(e.x), float64(e.y))
		dpr := p.dpr
		if dpr <= 0 {
			dpr = 1
		}
		ds.touchScrollBy(vx, vy, e.dx/dpr, e.dy/dpr, 0)
	})
}

// touchScrollBy scrolls the scroller under the client point by dx, dy
// CSS px; it reports whether anything scrolled or the delta was
// contained.
func (ds *docState) touchScrollBy(vx, vy, dx, dy float64, depth int) bool {
	if child, r := ds.frameAt(vx, vy); child != nil && depth < maxTouchFrameDepth {
		el := child.frameEl
		if child.touchScrollBy(vx-r.Min.X, vy-r.Min.Y, dx, dy, depth+1) || !ds.current() || el == nil || !el.IsConnected() {
			return true
		}
		return ds.scrollBy(el, dx, dy)
	}
	target, _ := ds.hit(vx, vy)
	return ds.scrollBy(target, dx, dy)
}

// touchScroll scrolls the root scroller vertically by dy device px if
// the commit can show it (p.inputMu held). Listener regions do not
// matter (no wheel event is dispatched); nested scrollers decline. The
// delta is applied in steps below smoothMinDelta so that it is not
// animated.
func (cp *compositor) touchScroll(x, y int, dy float64) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.touchAt = time.Now()
	c := cp.c
	if c == nil || c.noFast != "" || cp.drag != nil || c.dpr <= 0 {
		why := "no commit"
		switch {
		case c == nil:
		case c.noFast != "":
			why = c.noFast
		case cp.drag != nil:
			why = "drag"
		default:
			why = "dpr"
		}
		if cp.stats.touchDeclined == nil {
			cp.stats.touchDeclined = map[string]int{}
		}
		cp.stats.touchDeclined[why]++
		return false
	}
	// steps of whole device pixels (the offsets stay whole: a step of
	// CSS px at a fractional device pixel ratio would land between
	// device pixels)
	maxStep := math.Max(1, math.Floor((smoothMinDelta-1)*c.dpr))
	rest := dy // device px
	for i := 0; rest != 0 && i < 256; i++ {
		step := math.Max(-maxStep, math.Min(maxStep, rest))
		if !cp.scrollWheelLocked(c, platform.WheelEvent{X: x, Y: y, DY: step / c.dpr, DeltaMode: platform.DeltaPixel}, true, true) {
			if i == 0 {
				if cp.stats.touchDeclined == nil {
					cp.stats.touchDeclined = map[string]int{}
				}
				cp.stats.touchDeclined["scroll: "+cp.lastDecline]++
			}
			return i > 0
		}
		rest -= step
	}
	return true
}

// touchMedia sets the media features of a touch-screen window (hover:
// none, pointer: coarse) on env.
func (ds *docState) touchMedia(env *css.MediaEnv) {
	if ds.p.cfg.MaxTouchPoints > 0 {
		env.NoHover, env.CoarsePointer = true, true
	}
}

// MaxTouchPoints implements webapi.TouchHost: navigator.maxTouchPoints,
// and the ontouch* handlers when > 0.
func (h *host) MaxTouchPoints() int {
	return min(max(h.ds.p.cfg.MaxTouchPoints, 0), platform.MaxTouchPoints)
}

// touchPointerCapture implements setPointerCapture (op 's'),
// releasePointerCapture ('r') and hasPointerCapture ('h') for touch
// pointers; handled is false for an id that is not a touch.
func (h *host) touchPointerCapture(el *dom.Node, id int, op byte) (res string, has, handled bool) {
	ds := h.editDoc(el)
	if ds == nil {
		return "", false, false
	}
	var pt *touchPt
	for _, q := range ds.p.tch.pts {
		if q.pid == id && !q.ptrGone {
			pt = q
		}
	}
	if pt == nil {
		return "", false, false
	}
	switch op {
	case 's':
		if !el.IsConnected() {
			return "InvalidStateError", false, true
		}
		if el.OwnerDocument == pt.ds.doc {
			pt.pendCap = el
		}
	case 'r':
		if pt.pendCap == el {
			pt.pendCap = nil
		}
	case 'h':
		return "", pt.pendCap == el, true
	}
	return "", false, true
}
