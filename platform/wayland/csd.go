//go:build linux

package wayland

import (
	"math"

	"browser/platform/internal/ptypes"
)

// Client-side window management (ptypes.WindowFramer): xdg_toplevel
// move, resize, minimize, maximize/restore and show_window_menu, active
// whenever the compositor has not granted server-side decorations (such
// as GNOME/mutter, which omits zxdg_decoration_manager_v1).

var _ ptypes.WindowFramer = (*Window)(nil)

func (w *Window) frameStateLocked() ptypes.WindowFrameState {
	return ptypes.WindowFrameState{
		ClientDecorated: w.decoration != decorationModeServerSide,
		Maximized:       w.maximized,
		Fullscreen:      w.fullscreen,
		Tiled:           w.tiled,
	}
}

// WindowFrameState returns the current decoration, maximize, fullscreen
// and tiled state of the window.
func (w *Window) WindowFrameState() ptypes.WindowFrameState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.frameStateLocked()
}

// waylandResizeEdge validates edge for xdg_toplevel.resize, returning 0
// for empty or contradictory edges (top+bottom or left+right).
func waylandResizeEdge(e ptypes.ResizeEdge) uint32 {
	e &= ptypes.ResizeEdgeTop | ptypes.ResizeEdgeBottom | ptypes.ResizeEdgeLeft | ptypes.ResizeEdgeRight
	if e&(ptypes.ResizeEdgeTop|ptypes.ResizeEdgeBottom) == ptypes.ResizeEdgeTop|ptypes.ResizeEdgeBottom {
		return 0
	}
	if e&(ptypes.ResizeEdgeLeft|ptypes.ResizeEdgeRight) == ptypes.ResizeEdgeLeft|ptypes.ResizeEdgeRight {
		return 0
	}
	return uint32(e)
}

func (w *Window) seatAndPressSerial(serial uint32) (*object, uint32, bool) {
	in := w.inp.Load()
	if in == nil || w.toplevel == nil {
		return nil, 0, false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.seat == nil {
		return nil, 0, false
	}
	if serial == 0 {
		serial = in.pressSerial
	}
	if serial == 0 {
		return nil, 0, false
	}
	return in.seat, serial, true
}

// StartMove begins an interactive compositor-driven move using the
// serial of the triggering pointer button press.
func (w *Window) StartMove(serial uint32) {
	w.mu.Lock()
	blocked := w.closed || w.fullscreen
	w.mu.Unlock()
	if blocked {
		return
	}
	seat, ser, ok := w.seatAndPressSerial(serial)
	if !ok {
		return
	}
	w.c.request(w.toplevel, opToplevelMove, func(m *msg) { m.u32(seat.id).u32(ser) }, seat)
}

// StartResize begins an interactive compositor-driven resize on edge.
// Skipped when maximized, fullscreen or along tiled edges.
func (w *Window) StartResize(edge ptypes.ResizeEdge, serial uint32) {
	w.mu.Lock()
	blocked := w.closed || w.fullscreen || w.maximized
	tiled := w.tiled
	w.mu.Unlock()
	if blocked {
		return
	}
	we := waylandResizeEdge(edge &^ tiled)
	if we == 0 {
		return
	}
	seat, ser, ok := w.seatAndPressSerial(serial)
	if !ok {
		return
	}
	w.c.request(w.toplevel, opToplevelResize, func(m *msg) { m.u32(seat.id).u32(ser).u32(we) }, seat)
}

// Minimize asks the compositor to minimize the window.
func (w *Window) Minimize() {
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed || w.toplevel == nil {
		return
	}
	w.c.request(w.toplevel, opToplevelSetMinimized, nil)
}

// SetMaximized asks the compositor to maximize or restore the window.
func (w *Window) SetMaximized(on bool) {
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed || w.toplevel == nil {
		return
	}
	if on {
		w.c.request(w.toplevel, opToplevelSetMaximized, nil)
	} else {
		w.c.request(w.toplevel, opToplevelUnsetMaximized, nil)
	}
}

// ShowWindowMenu asks the compositor to open the system window menu at
// window device-pixel coordinates (x, y).
func (w *Window) ShowWindowMenu(x, y int, serial uint32) {
	w.mu.Lock()
	closed := w.closed
	s := w.scale
	lw, lh := w.lw, w.lh
	w.mu.Unlock()
	if closed {
		return
	}
	seat, ser, ok := w.seatAndPressSerial(serial)
	if !ok {
		return
	}
	if s <= 0 {
		s = 1
	}
	lx := max(0, min(int(math.Round(float64(x)/s)), lw))
	ly := max(0, min(int(math.Round(float64(y)/s)), lh))
	w.c.request(w.toplevel, opToplevelShowWindowMenu, func(m *msg) {
		m.u32(seat.id).u32(ser).i32(int32(lx)).i32(int32(ly))
	}, seat)
}
