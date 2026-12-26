//go:build darwin && !ios

package darwin

import "browser/platform/internal/ptypes"

// readScreen re-reads the window's screen geometry (main thread): the
// NSScreen showing the window, its visibleFrame (without the menu bar
// and the Dock) and the window frame, converted by ScreenFromCocoa. With
// notify a ScreenEvent is emitted when anything changed.
func (w *Window) readScreen(notify bool) {
	if w.nswin == 0 {
		return
	}
	scr := msg(w.nswin, "screen")
	if scr == 0 {
		scr = msg(class("NSScreen"), "mainScreen")
	}
	primary := msg(msg(class("NSScreen"), "screens"), "firstObject")
	if scr == 0 || primary == 0 {
		return
	}
	cv := func(r nsRect) Rect { return Rect{r.X, r.Y, r.W, r.H} }
	ph := msgRect(primary, "frame").H
	si, ok := ScreenFromCocoa(ph, cv(msgRect(scr, "frame")), cv(msgRect(scr, "visibleFrame")),
		cv(msgRect(w.nswin, "frame")), msgF64(scr, "backingScaleFactor"))
	w.mu.Lock()
	changed := ok != w.scrOK || si != w.scr
	w.scr, w.scrOK = si, ok
	w.mu.Unlock()
	w.updatePlacement() // placement_darwin.go
	if notify && changed {
		w.q.push(ptypes.ScreenEvent{})
	}
}

// ScreenInfo implements platform.ScreenInfoer (the geometry read at the
// last resize, move or screen change).
func (w *Window) ScreenInfo() (ptypes.ScreenInfo, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scr, w.scrOK
}

// delegateMove is windowDidMove:.
func delegateMove(self, cmd, note uintptr) {
	defer recoverCallback("windowDidMove:")
	if w := windowFor(self); w != nil {
		w.readScreen(true)
	}
}
