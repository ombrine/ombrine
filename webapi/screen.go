package webapi

// screenInfo is the current screen geometry in CSS px: the host's
// (ScreenHost) when it knows the monitor, else Options.ScreenWidth/Height
// (default 1920x1080) with the whole screen available and no window frame.
func (w *Window) screenInfo() ScreenInfo {
	if h, ok := w.host.(ScreenHost); ok {
		if si, ok := h.ScreenInfo(); ok && si.Width > 0 && si.Height > 0 {
			if si.AvailWidth <= 0 || si.AvailHeight <= 0 {
				si.AvailLeft, si.AvailTop, si.AvailWidth, si.AvailHeight = 0, 0, si.Width, si.Height
			}
			return si
		}
	}
	sw, sh := w.opts.ScreenWidth, w.opts.ScreenHeight
	if sw <= 0 || sh <= 0 {
		sw, sh = 1920, 1080
	}
	return ScreenInfo{Width: sw, Height: sh, AvailWidth: sw, AvailHeight: sh}
}

// ScreenChanged tells the window that the monitor showing it (or its
// size, work area or the page's device pixel ratio) may have changed:
// matchMedia lists are re-evaluated and the Screen object fires "change"
// when its size or available area differs from the last notification.
// Window moves that only change screenX/outerWidth need no call: those
// getters read the host live.
func (w *Window) ScreenChanged() {
	if w.closed || w.screenTarget == nil {
		return
	}
	si := w.screenInfo()
	old := w.lastScreen
	w.lastScreen = si
	w.EvaluateMediaQueries()
	if si.Width == old.Width && si.Height == old.Height && si.AvailLeft == old.AvailLeft &&
		si.AvailTop == old.AvailTop && si.AvailWidth == old.AvailWidth && si.AvailHeight == old.AvailHeight {
		return
	}
	w.FireEvent(w.screenTarget, "change", false, false)
	w.orientationChanged(old, si) // screenorientation.go
	w.PerformMicrotaskCheckpoint()
}
