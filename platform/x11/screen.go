package x11

import (
	"image"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// Screen geometry (platform.ScreenInfoer): the RandR 1.5 monitor holding
// most of the window (the root window without RandR), the EWMH work area
// (_NET_WORKAREA of the current desktop, clipped to that monitor) and the
// window frame (the client's root position extended by
// _NET_FRAME_EXTENTS). The monitor list and the work area are cached for
// a second (and dropped when _NET_WORKAREA changes); the window position
// is read on every call.

// screenCacheTTL bounds how long the monitor list and work area are reused.
const screenCacheTTL = time.Second

// screenState is the per-window cache (guarded by mu).
type screenState struct {
	mu      sync.Mutex
	at      time.Time
	mons    []capMonitor
	root    image.Rectangle
	work    image.Rectangle // root coordinates; empty: unknown
	atomsOK bool
	// _NET_WORKAREA, _NET_FRAME_EXTENTS, _NET_CURRENT_DESKTOP (0: absent)
	workArea, frameExtents, curDesktop uint32
}

// ScreenInfo implements platform.ScreenInfoer.
func (w *Window) ScreenInfo() (ptypes.ScreenInfo, bool) {
	w.mu.Lock()
	closed, cw, ch := w.closed, w.w, w.h
	w.mu.Unlock()
	if closed {
		return ptypes.ScreenInfo{}, false
	}
	c, s := w.c, &w.scr
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureAtoms(c)
	root := c.screen.Root
	trCk, _ := c.send(newReq(capOpTranslateCoordinates, 0, 12).u32(w.id).u32(root).u16(0).u16(0), nil, true)
	var exCk *cookie
	if s.frameExtents != 0 {
		exCk, _ = c.send(newReq(opGetProperty, 0, 20).u32(w.id).u32(s.frameExtents).u32(atomCardinal).u32(0).u32(4), nil, true)
	}
	if s.mons == nil || time.Since(s.at) > screenCacheTTL {
		s.refresh(c)
	}
	var client image.Rectangle
	if data, err := capWait(c, trCk); err == nil {
		if p, err := parseTranslate(data); err == nil && cw > 0 && ch > 0 {
			client = image.Rect(p.X, p.Y, p.X+cw, p.Y+ch)
		}
	}
	var ext [4]int
	if exCk != nil {
		if data, err := capWait(c, exCk); err == nil {
			if v := cardinals(data, 4); len(v) == 4 {
				for i := range ext {
					ext[i] = int(min(v[i], 4096))
				}
			}
		}
	}
	return x11ScreenInfo(s.mons, s.root, s.work, client, ext)
}

// ensureAtoms interns the screen atoms once (s.mu held).
func (s *screenState) ensureAtoms(c *conn) {
	if s.atomsOK {
		return
	}
	if a, err := c.internAtoms([]string{"_NET_WORKAREA", "_NET_FRAME_EXTENTS", "_NET_CURRENT_DESKTOP"}, true); err == nil && len(a) == 3 {
		s.workArea, s.frameExtents, s.curDesktop = a[0], a[1], a[2]
	}
	s.atomsOK = true
}

// refresh re-reads the monitors, the root size and the work area.
func (s *screenState) refresh(c *conn) {
	s.at = time.Now()
	s.mons = capMonitors(c)
	if s.mons == nil {
		s.mons = []capMonitor{} // no RandR 1.5: cached as "none"
	}
	s.root = capRootRect(c)
	s.work = image.Rectangle{}
	if s.workArea == 0 {
		return
	}
	root := c.screen.Root
	var dkCk *cookie
	if s.curDesktop != 0 {
		dkCk, _ = c.send(newReq(opGetProperty, 0, 20).u32(root).u32(s.curDesktop).u32(atomCardinal).u32(0).u32(1), nil, true)
	}
	waCk, _ := c.send(newReq(opGetProperty, 0, 20).u32(root).u32(s.workArea).u32(atomCardinal).u32(0).u32(4*32), nil, true)
	desk := 0
	if dkCk != nil {
		if data, err := capWait(c, dkCk); err == nil {
			if v := cardinals(data, 1); len(v) == 1 && v[0] < 32 {
				desk = int(v[0])
			}
		}
	}
	if data, err := capWait(c, waCk); err == nil {
		v := cardinals(data, 4*32)
		if len(v) < 4*(desk+1) {
			desk = 0
		}
		if len(v) >= 4*(desk+1) {
			x, y, ww, hh := v[4*desk], v[4*desk+1], v[4*desk+2], v[4*desk+3]
			if ww > 0 && hh > 0 && ww < 1<<16 && hh < 1<<16 && x < 1<<16 && y < 1<<16 {
				s.work = image.Rect(int(x), int(y), int(x+ww), int(y+hh))
			}
		}
	}
}

// noteRootProperty handles a root window PropertyNotify: a new work area
// drops the cache and emits a ScreenEvent (event goroutine).
func (w *Window) noteRootProperty(atom uint32) {
	s := &w.scr
	s.mu.Lock()
	hit := atom != 0 && atom == s.workArea
	if hit {
		s.at = time.Time{}
	}
	s.mu.Unlock()
	if hit {
		w.emit(ptypes.ScreenEvent{})
	}
}

// cardinals decodes up to max 32-bit CARDINAL values of a GetProperty
// reply (nil when the reply is not format 32 CARDINAL).
func cardinals(data []byte, max int) []uint32 {
	typ, format, val, err := parsePropertyReply(data)
	if err != nil || typ != atomCardinal || format != 32 {
		return nil
	}
	n := min(len(val)/4, max)
	out := make([]uint32, n)
	for i := range out {
		out[i] = le.Uint32(val[4*i:])
	}
	return out
}

// x11ScreenInfo assembles the screen geometry: the frame is client
// extended by ext (left, right, top, bottom); the monitor is the one
// sharing the largest area with the frame (else the primary, else the
// first; root without monitors) and the work area is work clipped to it
// (the monitor when unknown or disjoint).
func x11ScreenInfo(mons []capMonitor, root, work, client image.Rectangle, ext [4]int) (ptypes.ScreenInfo, bool) {
	var frame image.Rectangle
	if !client.Empty() {
		frame = image.Rect(client.Min.X-ext[0], client.Min.Y-ext[2], client.Max.X+ext[1], client.Max.Y+ext[3])
	}
	mon, best := image.Rectangle{}, -1
	for _, m := range mons {
		if m.rect.Empty() {
			continue
		}
		a := 0
		if in := m.rect.Intersect(frame); !in.Empty() {
			a = in.Dx() * in.Dy()
		}
		if a > best || (a == best && m.primary) {
			mon, best = m.rect, a
		}
	}
	if mon.Empty() {
		mon = root
	}
	if mon.Empty() {
		return ptypes.ScreenInfo{}, false
	}
	wk := work.Intersect(mon)
	if wk.Empty() {
		wk = mon
	}
	return ptypes.ScreenInfo{Monitor: mon, Work: wk, Frame: frame}, true
}
