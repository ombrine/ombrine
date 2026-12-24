package android

import (
	"math"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// Gesture fallback: until the ui handles TouchEvents itself
// (ptypes.TouchEventer), the backend turns touches into the mouse and
// wheel events a desktop ui understands:
//
//   - tap: a left click at the finger;
//   - long press (450 ms without moving): a right click (context menu)
//     and a haptic tick;
//   - drag: pixel WheelEvents following the finger;
//   - fling: WheelEvents decaying like Android's scroller after the
//     finger leaves at speed;
//   - pinch: Ctrl+WheelEvents (page zoom steps).
//
// A mouse (Chromebook, desktop mode) is passed through as mouse events.

const (
	touchSlopDP     = 8 // movement before a touch becomes a drag
	longPressDelay  = 450 * time.Millisecond
	flingMinDP      = 250.0 // dp/s
	flingStopDP     = 20.0  // dp/s
	flingTau        = 0.33  // s, velocity decay time constant
	flingFrame      = 16 * time.Millisecond
	flingMaxTime    = 4 * time.Second
	velocityWindow  = 100 // ms of samples used for the fling velocity
	pinchWheelScale = 90.0
)

type sample struct {
	t    int64
	x, y float64
}

type gestures struct {
	mu     sync.Mutex
	emit   func(ptypes.Event)
	haptic func()
	scale  float64 // device px per dp

	down      bool
	id        int
	x0, y0    float64
	lx, ly    float64
	scrolling bool
	consumed  bool // long press fired or pinch happened: no tap at the end
	samples   []sample
	gen       int // bumped on every down: stale timers do nothing
	mouseDown bool

	pinching  bool
	pinchBase float64
	pinchLast float64 // last log(distance ratio) turned into wheel

	flingStop chan struct{}
}

func newGestures(emit func(ptypes.Event), haptic func()) *gestures {
	return &gestures{emit: emit, haptic: haptic, scale: 1}
}

func (g *gestures) setScale(s float64) {
	g.mu.Lock()
	if s > 0 {
		g.scale = s
	}
	g.mu.Unlock()
}

// handle processes one MotionEvent.
func (g *gestures) handle(t touch) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(t.ptrs) == 0 {
		return
	}
	if t.ptrs[0].tool == toolMouse {
		g.mouse(t)
		return
	}
	switch t.action {
	case actDown:
		g.stopFlingLocked()
		p := t.ptrs[0]
		g.down, g.id, g.scrolling, g.consumed, g.pinching = true, p.id, false, false, false
		g.x0, g.y0, g.lx, g.ly = p.x, p.y, p.x, p.y
		g.samples = append(g.samples[:0], sample{t.time, p.x, p.y})
		g.gen++
		gen := g.gen
		time.AfterFunc(longPressDelay, func() { g.longPress(gen) })
	case actPointerDown:
		if !g.down || len(t.ptrs) < 2 {
			return
		}
		g.gen++ // no long press
		g.pinching, g.consumed, g.scrolling = true, true, false
		g.pinchBase = dist(t.ptrs[0], t.ptrs[1])
		g.pinchLast = 0
	case actMove:
		if !g.down {
			return
		}
		if g.pinching {
			if len(t.ptrs) >= 2 && g.pinchBase > 1 {
				g.pinchMove(t.ptrs[0], t.ptrs[1], t.meta)
			}
			return
		}
		p, ok := findPtr(t.ptrs, g.id)
		if !ok {
			return
		}
		g.samples = append(g.samples, sample{t.time, p.x, p.y})
		if len(g.samples) > 64 {
			g.samples = append(g.samples[:0], g.samples[len(g.samples)-32:]...)
		}
		slop := touchSlopDP * g.scale
		if !g.scrolling && (math.Abs(p.x-g.x0) > slop || math.Abs(p.y-g.y0) > slop) {
			g.scrolling = true
			g.gen++ // cancels the long press
			g.lx, g.ly = g.x0, g.y0
		}
		if g.scrolling && !g.consumed {
			dx, dy := g.lx-p.x, g.ly-p.y
			g.lx, g.ly = p.x, p.y
			if dx != 0 || dy != 0 {
				g.emit(ptypes.WheelEvent{X: int(p.x), Y: int(p.y), DX: dx, DY: dy, DeltaMode: ptypes.DeltaPixel, Mods: modsFromMeta(t.meta)})
			}
		}
	case actPointerUp:
		// one finger of a pinch left: the gesture stays consumed
		if g.pinching && len(t.ptrs) <= 2 {
			g.pinching = false
			if len(t.ptrs) == 2 && t.index >= 0 && t.index <= 1 {
				left := t.ptrs[1-t.index]
				g.id, g.lx, g.ly = left.id, left.x, left.y
			}
			g.samples = g.samples[:0]
		}
	case actUp:
		if !g.down {
			return
		}
		p := t.ptrs[0]
		g.down = false
		g.gen++
		switch {
		case g.consumed:
		case g.scrolling:
			g.samples = append(g.samples, sample{t.time, p.x, p.y})
			vx, vy := velocity(g.samples)
			if math.Hypot(vx, vy) > flingMinDP*g.scale {
				g.startFlingLocked(p.x, p.y, vx, vy)
			}
		default:
			x, y := int(p.x), int(p.y)
			mods := modsFromMeta(t.meta)
			g.emit(ptypes.MouseEvent{X: x, Y: y, Kind: ptypes.MouseMove, Mods: mods})
			g.emit(ptypes.MouseEvent{X: x, Y: y, Button: ptypes.ButtonLeft, Buttons: ptypes.ButtonsLeft, Kind: ptypes.MouseDown, Mods: mods})
			g.emit(ptypes.MouseEvent{X: x, Y: y, Button: ptypes.ButtonLeft, Kind: ptypes.MouseUp, Mods: mods})
		}
	case actCancel:
		g.down, g.pinching = false, false
		g.gen++
	}
}

func (g *gestures) mouse(t touch) {
	p := t.ptrs[0]
	x, y, mods := int(p.x), int(p.y), modsFromMeta(t.meta)
	switch t.action {
	case actDown:
		g.mouseDown = true
		g.emit(ptypes.MouseEvent{X: x, Y: y, Kind: ptypes.MouseMove, Mods: mods})
		g.emit(ptypes.MouseEvent{X: x, Y: y, Button: ptypes.ButtonLeft, Buttons: ptypes.ButtonsLeft, Kind: ptypes.MouseDown, Mods: mods})
	case actMove:
		b := 0
		if g.mouseDown {
			b = ptypes.ButtonsLeft
		}
		g.emit(ptypes.MouseEvent{X: x, Y: y, Buttons: b, Kind: ptypes.MouseMove, Mods: mods})
	case actUp, actCancel:
		if g.mouseDown {
			g.mouseDown = false
			g.emit(ptypes.MouseEvent{X: x, Y: y, Button: ptypes.ButtonLeft, Kind: ptypes.MouseUp, Mods: mods})
		}
	}
}

func (g *gestures) longPress(gen int) {
	g.mu.Lock()
	if gen != g.gen || !g.down || g.scrolling || g.pinching || g.consumed {
		g.mu.Unlock()
		return
	}
	g.consumed = true
	x, y := int(g.x0), int(g.y0)
	g.emit(ptypes.MouseEvent{X: x, Y: y, Kind: ptypes.MouseMove})
	g.emit(ptypes.MouseEvent{X: x, Y: y, Button: ptypes.ButtonRight, Buttons: ptypes.ButtonsRight, Kind: ptypes.MouseDown})
	g.emit(ptypes.MouseEvent{X: x, Y: y, Button: ptypes.ButtonRight, Kind: ptypes.MouseUp})
	haptic := g.haptic
	g.mu.Unlock()
	if haptic != nil {
		haptic()
	}
}

func (g *gestures) pinchMove(a, b touchPointer, meta int) {
	d := dist(a, b)
	if d < 1 {
		return
	}
	l := math.Log(d / g.pinchBase)
	delta := (g.pinchLast - l) * pinchWheelScale // spreading the fingers zooms in: negative DY
	if math.Abs(delta) < 1 {
		return
	}
	g.pinchLast = l
	g.emit(ptypes.WheelEvent{X: int((a.x + b.x) / 2), Y: int((a.y + b.y) / 2), DY: delta, DeltaMode: ptypes.DeltaPixel, Mods: modsFromMeta(meta) | ptypes.ModCtrl})
}

func (g *gestures) startFlingLocked(x, y, vx, vy float64) {
	stop := make(chan struct{})
	g.flingStop = stop
	scale := g.scale
	go func() {
		tk := time.NewTicker(flingFrame)
		defer tk.Stop()
		last := time.Now()
		start := last
		var accX, accY float64
		for {
			select {
			case <-stop:
				return
			case now := <-tk.C:
				dt := now.Sub(last).Seconds()
				last = now
				if dt <= 0 || dt > 0.1 {
					dt = flingFrame.Seconds()
				}
				decay := math.Exp(-dt / flingTau)
				// distance covered during dt with exponential decay
				accX += vx * flingTau * (1 - decay)
				accY += vy * flingTau * (1 - decay)
				vx, vy = vx*decay, vy*decay
				dx, dy := math.Trunc(accX), math.Trunc(accY)
				accX -= dx
				accY -= dy
				if dx != 0 || dy != 0 {
					// finger velocity is content velocity: scroll the other way
					g.emitIfFlinging(stop, ptypes.WheelEvent{X: int(x), Y: int(y), DX: -dx, DY: -dy, DeltaMode: ptypes.DeltaPixel})
				}
				if math.Hypot(vx, vy) < flingStopDP*scale || now.Sub(start) > flingMaxTime {
					return
				}
			}
		}
	}()
}

func (g *gestures) emitIfFlinging(stop chan struct{}, e ptypes.Event) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.flingStop == stop {
		g.emit(e)
	}
}

func (g *gestures) stopFlingLocked() {
	if g.flingStop != nil {
		close(g.flingStop)
		g.flingStop = nil
	}
}

// stop ends a running fling (lifecycle stop, connection lost).
func (g *gestures) stop() {
	g.mu.Lock()
	g.stopFlingLocked()
	g.gen++
	g.down = false
	g.mu.Unlock()
}

// velocity estimates the finger velocity (px/s) from the samples of
// the last velocityWindow ms (least squares would be smoother; the
// endpoints are good enough for a fallback).
func velocity(s []sample) (vx, vy float64) {
	if len(s) < 2 {
		return 0, 0
	}
	last := s[len(s)-1]
	i := len(s) - 2
	for i > 0 && last.t-s[i-1].t <= velocityWindow {
		i--
	}
	first := s[i]
	dt := float64(last.t-first.t) / 1000
	if dt <= 0.005 {
		return 0, 0
	}
	return (last.x - first.x) / dt, (last.y - first.y) / dt
}

func dist(a, b touchPointer) float64 { return math.Hypot(a.x-b.x, a.y-b.y) }

func findPtr(ps []touchPointer, id int) (touchPointer, bool) {
	for _, p := range ps {
		if p.id == id {
			return p, true
		}
	}
	return touchPointer{}, false
}

// touchEvent converts a MotionEvent to a raw TouchEvent (TouchEventer
// mode).
func touchEvent(t touch) ptypes.TouchEvent {
	ev := ptypes.TouchEvent{Changed: -1, Mods: modsFromMeta(t.meta), Time: t.time}
	switch t.action {
	case actDown, actPointerDown:
		ev.Phase, ev.Changed = ptypes.TouchStart, t.index
	case actUp, actPointerUp:
		ev.Phase, ev.Changed = ptypes.TouchEnd, t.index
	case actMove:
		ev.Phase = ptypes.TouchMove
	default:
		ev.Phase = ptypes.TouchCancel
	}
	ev.Points = make([]ptypes.TouchPoint, len(t.ptrs))
	for i, p := range t.ptrs {
		tool := ptypes.ToolFinger
		switch p.tool {
		case toolStylus:
			tool = ptypes.ToolStylus
		case toolMouse:
			tool = ptypes.ToolMouse
		case toolEraser:
			tool = ptypes.ToolEraser
		}
		pr := p.pressure
		if pr <= 0 && ev.Phase != ptypes.TouchEnd {
			pr = 1
		}
		ev.Points[i] = ptypes.TouchPoint{ID: p.id, X: p.x, Y: p.y, Pressure: pr, Radius: p.size / 2, Tool: tool}
	}
	return ev
}
