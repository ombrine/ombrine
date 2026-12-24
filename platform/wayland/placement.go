//go:build linux

package wayland

import (
	"image"

	"browser/platform/internal/ptypes"
)

// Window placement (ptypes.Placer, OpenWith). Wayland lets a client ask
// for the maximized state (xdg_toplevel.set_maximized, sent before the
// first commit so the first configure is already maximized) but never
// choose or learn its position: OpenOptions.X/Y are ignored and
// Placement.HasPos is always false. The normal size is the logical
// size while neither maximized nor fullscreen (window.go keeps it in
// savedW/savedH while it is).

const opToplevelSetMaximized = 9 // xdg_toplevel.set_maximized

// toplevelStateSuspended (xdg_toplevel v6): the surface is not visible
// (minimized, or covered where the compositor tracks it); reported as a
// WindowStateEvent. Wayland has no other minimized state.
const toplevelStateSuspended = 9

// fitOpenSize bounds a new window's logical size by the largest known
// output (its mode divided by its scale), keeping a minimum size.
func fitOpenSize(w, h int, outs []image.Point) (int, int) {
	var big image.Point
	for _, o := range outs {
		if o.X > 0 && o.Y > 0 && o.X*o.Y > big.X*big.Y {
			big = o
		}
	}
	if big.X > 0 {
		w = min(w, big.X)
		h = min(h, big.Y)
	}
	return max(w, min(ptypes.MinRestoreW, max(big.X, 1)), 1), max(h, min(ptypes.MinRestoreH, max(big.Y, 1)), 1)
}

// applyOpenOptions runs after the outputs are known, before the surface
// is created: it bounds the size (when a saved placement is restored)
// and remembers the normal size of a window opening maximized.
func (w *Window) applyOpenOptions(o ptypes.OpenOptions) {
	if o == (ptypes.OpenOptions{}) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var outs []image.Point
	for _, op := range w.outputs {
		r := outputRect(op.modeW, op.modeH, op.transform)
		s := max(1, op.scale)
		outs = append(outs, image.Pt(r.Dx()/s, r.Dy()/s))
	}
	w.lw, w.lh = fitOpenSize(w.lw, w.lh, outs)
	w.bw, w.bh = w.lw, w.lh
	w.wantMax = o.Maximized
	if o.Maximized {
		w.savedW, w.savedH = w.lw, w.lh
		w.prevLW, w.prevLH = w.lw, w.lh
	}
}

// requestOpenState sends set_maximized before the first commit.
func (w *Window) requestOpenState() {
	w.mu.Lock()
	m := w.wantMax
	w.mu.Unlock()
	if m {
		w.c.request(w.toplevel, opToplevelSetMaximized, nil)
	}
}

// Placement implements ptypes.Placer: the normal logical size (the units
// of Open), the maximized and fullscreen states and the output.
func (w *Window) Placement() (ptypes.Placement, bool) {
	w.mu.Lock()
	closed := w.closed
	p := ptypes.Placement{W: w.lw, H: w.lh, Maximized: w.maximized, Fullscreen: w.fullscreen}
	if w.maximized || w.fullscreen {
		switch {
		case w.savedW > 0 && w.savedH > 0:
			p.W, p.H = w.savedW, w.savedH
		case w.prevLW > 0 && w.prevLH > 0:
			p.W, p.H = w.prevLW, w.prevLH
		}
	}
	if w.fullscreen {
		p.Maximized = w.maxBeforeFull
	}
	w.mu.Unlock()
	if closed {
		return ptypes.Placement{}, false
	}
	if si, ok := w.ScreenInfo(); ok {
		p.Display = si.Monitor
	}
	return p, true
}
