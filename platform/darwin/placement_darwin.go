//go:build darwin && !ios

package darwin

import (
	"time"

	"browser/platform/internal/ptypes"
)

// Window placement on macOS (placement.go has the portable part): the
// window opens at a saved content rect fitted to a current screen's
// visible frame, and "maximized" is the window's zoomed state (zoom:,
// the standard frame being the screen's visible frame). AppKit's own
// window restoration is not used: the windows have no restoration class
// or frame autosave name, so nothing else moves them at launch.

// maxScreens bounds the screens read from [NSScreen screens].
const maxScreens = 32

// primaryHeight returns the primary screen's height (Cocoa's y flip;
// main thread).
func primaryHeight() float64 {
	primary := msg(msg(class("NSScreen"), "screens"), "firstObject")
	if primary == 0 {
		return 0
	}
	return msgRect(primary, "frame").H
}

// screenList returns every screen's frame and visible frame, the primary
// first (main thread).
func screenList() []screenRects {
	arr := msg(class("NSScreen"), "screens")
	if arr == 0 {
		return nil
	}
	n := int(msg(arr, "count"))
	var out []screenRects
	for i := 0; i < n && i < maxScreens; i++ {
		s := msg(arr, "objectAtIndex:", uint64(i))
		if s == 0 {
			continue
		}
		f, v := msgRect(s, "frame"), msgRect(s, "visibleFrame")
		out = append(out, screenRects{frame: Rect{f.X, f.Y, f.W, f.H}, visible: Rect{v.X, v.Y, v.W, v.H}})
	}
	return out
}

// openFrame returns the frame of a window opened with o and a content
// size of cw×ch points; false: no position (center it). Main thread,
// w.nswin set.
func (w *Window) openFrame(cw, ch int, o ptypes.OpenOptions) (nsRect, bool) {
	if !o.HasPos {
		return nsRect{}, false
	}
	ph := primaryHeight()
	probe := msgRect(w.nswin, "frameRectForContentRect:", nsRect{0, 0, float64(cw), float64(ch)})
	cr, ok := openContentRect(ph, screenList(), cw, ch, o, probe.H-float64(ch))
	if !ok {
		return nsRect{}, false
	}
	fr := msgRect(w.nswin, "frameRectForContentRect:", nsRect{cr.X, cr.Y, cr.W, cr.H})
	if !rectOK(Rect{fr.X, fr.Y, fr.W, fr.H}) {
		return nsRect{}, false
	}
	return fr, true
}

// placedNormal records the window's current content rect as its normal
// frame (main thread, once the window is placed in create).
func (w *Window) placedNormal() {
	if w.nswin == 0 {
		return
	}
	content := cocoaToTop(primaryHeight(), w.contentTop())
	w.mu.Lock()
	w.place.setNormal(content)
	w.mu.Unlock()
}

// zoomOpen zooms a window being opened maximized; its current frame
// stays the normal one (main thread).
func (w *Window) zoomOpen() {
	if w.nswin == 0 || msgBool(w.nswin, "isZoomed") {
		return
	}
	msg(w.nswin, "zoom:", uintptr(0))
}

// contentTop returns the window's content rect in top-left points
// (main thread).
func (w *Window) contentTop() Rect {
	fr := msgRect(w.nswin, "frame")
	c := msgRect(w.nswin, "contentRectForFrameRect:", fr)
	return Rect{c.X, c.Y, c.W, c.H}
}

// updatePlacement re-reads the window's frame and state into w.place
// (main thread; on every resize, move, screen and miniaturize change).
func (w *Window) updatePlacement() {
	if w.nswin == 0 {
		return
	}
	ph := primaryHeight()
	content := cocoaToTop(ph, w.contentTop())
	var disp Rect
	if scr := msg(w.nswin, "screen"); scr != 0 {
		f := msgRect(scr, "frame")
		disp = Rect{f.X, f.Y, f.W, f.H}
	}
	zoomed := msgBool(w.nswin, "isZoomed")
	mini := msgBool(w.nswin, "isMiniaturized")
	fs := w.fsTransition || w.isFullscreenNow()
	w.mu.Lock()
	w.place.observe(content, cocoaToTop(ph, disp), zoomed, mini, fs, time.Now())
	w.mu.Unlock()
}

// placementFullscreen follows a full-screen transition (main thread,
// from fullscreenEvent).
func (w *Window) placementFullscreen(phase string, entering bool) {
	if w.nswin == 0 {
		return
	}
	zoomed := msgBool(w.nswin, "isZoomed")
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case phase == "will":
		w.place.fullscreenStarting(entering, zoomed && !w.fullscreen, now)
	case phase == "did" && !entering, phase == "fail" && entering:
		w.place.fullscreenEnded(now)
	}
}

// Placement implements platform.Placer (the state read at the last
// frame or state change).
func (w *Window) Placement() (ptypes.Placement, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ptypes.Placement{}, false
	}
	return w.place.placement()
}

// delegateShouldZoom is windowShouldZoom:toFrame: (the zoom button with
// Option, a title bar double click, Window › Zoom, zoom:): the frame
// before zooming is the normal one.
func delegateShouldZoom(self, cmd, win uintptr, to nsRect) bool {
	defer recoverCallback("windowShouldZoom:toFrame:")
	if w := windowFor(self); w != nil && w.nswin != 0 {
		ph := primaryHeight()
		content := cocoaToTop(ph, w.contentTop())
		zoomed := msgBool(w.nswin, "isZoomed")
		w.mu.Lock()
		w.place.zoomStarting(content, zoomed, time.Now())
		w.mu.Unlock()
	}
	return true
}

// delegatePlacement is windowDidMiniaturize: and windowDidDeminiaturize:.
func delegatePlacement(self, cmd, note uintptr) {
	defer recoverCallback("window*Miniaturize:")
	if w := windowFor(self); w != nil {
		w.updatePlacement()
		w.updateHidden() // hidden_darwin.go
	}
}
