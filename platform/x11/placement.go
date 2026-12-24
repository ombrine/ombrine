package x11

import (
	"image"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// Window placement (ptypes.Placer, OpenWith): a window opens at a saved
// position (CreateWindow x, y with USPosition|PPosition and StaticGravity
// in WM_NORMAL_HINTS, so the position is the client area's) and maximized
// (_NET_WM_STATE_MAXIMIZED_VERT/HORZ set before the window is mapped,
// EWMH). The normal (restored) bounds are tracked from ConfigureNotify
// while the window is neither maximized, fullscreen nor hidden: real
// events give the size, synthetic ones (sent by the window manager after
// a move) the root position; Placement also reads the position.

// plMaxRace: a configure recorded this shortly before the window became
// maximized or fullscreen was probably that change itself (window
// managers send the ConfigureNotify and the _NET_WM_STATE change in
// either order): the previous normal bounds are kept.
const plMaxRace = 700 * time.Millisecond

// plState is the placement state (guarded by mu).
type plState struct {
	mu             sync.Mutex
	normal, prev   image.Rectangle // normal client bounds (root coordinates when posOK)
	posOK, prevPos bool
	at             time.Time // when normal last changed
	maxV, maxH     bool      // _NET_WM_STATE_MAXIMIZED_VERT/HORZ
	hidden, fs     bool      // _NET_WM_STATE_HIDDEN, _FULLSCREEN
}

func (p *plState) special() bool { return p.maxV || p.maxH || p.hidden || p.fs }

// setNormal records new normal bounds (p.mu held).
func (p *plState) setNormal(r image.Rectangle, posOK bool) {
	if r == p.normal && posOK == p.posOK {
		return
	}
	p.prev, p.prevPos = p.normal, p.posOK
	p.normal, p.posOK, p.at = r, posOK, time.Now()
}

// fitMonitors returns the monitors with their work areas (_NET_WORKAREA
// clipped to each), for ptypes.FitRect.
func (w *Window) fitMonitors() []ptypes.Monitor {
	c, s := w.c, &w.scr
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureAtoms(c)
	if s.mons == nil || time.Since(s.at) > screenCacheTTL {
		s.refresh(c)
	}
	return x11FitMonitors(s.mons, s.root, s.work)
}

// x11FitMonitors converts RandR monitors (the root window without them)
// and the EWMH work area for ptypes.FitRect.
func x11FitMonitors(mons []capMonitor, root, work image.Rectangle) []ptypes.Monitor {
	var out []ptypes.Monitor
	add := func(b image.Rectangle, primary bool) {
		wk := work.Intersect(b)
		if wk.Empty() {
			wk = b
		}
		out = append(out, ptypes.Monitor{Bounds: b, Work: wk, Primary: primary})
	}
	for _, m := range mons {
		if !m.rect.Empty() && len(out) < 64 {
			add(m.rect, m.primary)
		}
	}
	if len(out) == 0 && !root.Empty() {
		add(root, true)
	}
	return out
}

// fitOpen returns the client rectangle of a window opening at o: fitted
// to a monitor's work area. Before the window is mapped its frame is
// unknown: a rectangle already inside a work area is kept as it is, one
// that had to move leaves room for a title bar.
func fitOpen(o ptypes.OpenOptions, w, h int, mons []ptypes.Monitor) image.Rectangle {
	r := image.Rect(o.X, o.Y, o.X+w, o.Y+h)
	f := ptypes.FitRect(r, o.Display, mons, ptypes.Insets{})
	if f.Min != r.Min {
		f = ptypes.FitRect(r, o.Display, mons, ptypes.Insets{Left: 4, Top: 32, Right: 4, Bottom: 4})
	}
	// X11 coordinates and sizes are 16-bit
	x, y := max(-32768, min(f.Min.X, 32767)), max(-32768, min(f.Min.Y, 32767))
	fw, fh := max(1, min(f.Dx(), 32767)), max(1, min(f.Dy(), 32767))
	return image.Rect(x, y, x+fw, y+fh)
}

// normalHints returns WM_NORMAL_HINTS: PSize and PMinSize, plus
// USPosition, PPosition and PWinGravity (StaticGravity) with a position.
func normalHints(x, y, w, h int, pos bool) []uint32 {
	hints := make([]uint32, 18)
	hints[0] = 1<<3 | 1<<4
	hints[3], hints[4] = uint32(w), uint32(h)
	hints[5], hints[6] = 32, 32
	if pos {
		const usPosition, pPosition, pWinGravity, staticGravity = 1 << 0, 1 << 2, 1 << 9, 10
		hints[0] |= usPosition | pPosition | pWinGravity
		hints[1], hints[2] = uint32(int32(x)), uint32(int32(y))
		hints[17] = staticGravity
	}
	return hints
}

// setOpenState sets _NET_WM_STATE before the window is mapped (EWMH: the
// window manager reads it at map time).
func (w *Window) setOpenState(o ptypes.OpenOptions) {
	a := &w.atoms
	if !o.Maximized || a.netWMState == 0 || a.netWMStateMaxVert == 0 || a.netWMStateMaxHorz == 0 {
		return
	}
	w.c.changeProperty(propModeReplace, w.id, a.netWMState, atomAtom, 32, u32list(a.netWMStateMaxVert, a.netWMStateMaxHorz))
	w.pl.mu.Lock()
	w.pl.maxV, w.pl.maxH = true, true
	w.pl.mu.Unlock()
}

// noteStates records the _NET_WM_STATE atoms read by
// updateFullscreenState (event goroutine) and reports a change of
// _NET_WM_STATE_HIDDEN (the window was minimized or shown again): it
// returns the WindowStateEvent to emit (nil: none), which the caller
// emits once it no longer holds fsMu.
func (w *Window) noteStates(states []uint32) (ev ptypes.Event) {
	a := &w.atoms
	var mv, mh, hid, fs bool
	for _, s := range states {
		switch {
		case s == 0:
		case s == a.netWMStateMaxVert:
			mv = true
		case s == a.netWMStateMaxHorz:
			mh = true
		case s == a.netWMStateHidden:
			hid = true
		case s == a.netWMStateFullscreen:
			fs = true
		}
	}
	p := &w.pl
	p.mu.Lock()
	was, wasHidden := p.special(), p.hidden
	p.maxV, p.maxH, p.hidden, p.fs = mv, mh, hid, fs
	if !was && p.special() && time.Since(p.at) < plMaxRace && !p.prev.Empty() {
		p.normal, p.posOK = p.prev, p.prevPos
	}
	p.mu.Unlock()
	if hid != wasHidden {
		return ptypes.WindowStateEvent{Hidden: hid} // minimized (iconified) or shown again
	}
	return nil
}

// noteConfigure records a ConfigureNotify of the window (event
// goroutine): synthetic events carry the root position.
func (w *Window) noteConfigure(x, y, cw, ch int, synthetic bool) {
	if cw <= 0 || ch <= 0 {
		return
	}
	p := &w.pl
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.special() {
		return
	}
	r := p.normal
	pos := p.posOK
	if synthetic {
		r, pos = image.Rect(x, y, x+cw, y+ch), true
	} else {
		r = image.Rect(r.Min.X, r.Min.Y, r.Min.X+cw, r.Min.Y+ch)
	}
	p.setNormal(r, pos)
}

// Placement implements ptypes.Placer.
func (w *Window) Placement() (ptypes.Placement, bool) {
	w.mu.Lock()
	closed, cw, ch := w.closed, w.w, w.h
	w.mu.Unlock()
	if closed {
		return ptypes.Placement{}, false
	}
	p := &w.pl
	p.mu.Lock()
	special := p.special()
	p.mu.Unlock()
	if !special && cw > 0 && ch > 0 {
		// the current geometry is the normal one: read the position
		root := w.c.screen.Root
		if data, err := w.c.roundTrip(newReq(capOpTranslateCoordinates, 0, 12).u32(w.id).u32(root).u16(0).u16(0)); err == nil {
			if pt, err := parseTranslate(data); err == nil {
				p.mu.Lock()
				if !p.special() {
					p.setNormal(image.Rect(pt.X, pt.Y, pt.X+cw, pt.Y+ch), true)
				}
				p.mu.Unlock()
			}
		}
	}
	var out ptypes.Placement
	if si, ok := w.ScreenInfo(); ok {
		out.Display = si.Monitor
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.normal
	if n.Empty() {
		n = image.Rect(0, 0, cw, ch)
	}
	out.W, out.H = n.Dx(), n.Dy()
	if p.posOK {
		out.X, out.Y, out.HasPos = n.Min.X, n.Min.Y, true
	}
	out.Maximized = p.maxV && p.maxH
	out.Minimized, out.Fullscreen = p.hidden, p.fs
	return out, true
}
