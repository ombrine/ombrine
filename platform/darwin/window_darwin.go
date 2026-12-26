//go:build darwin && !ios

package darwin

import (
	"errors"
	"image"
	"sync"

	"browser/platform/internal/ptypes"
)

// Window is a Cocoa NSWindow whose content view displays the RGBA back
// buffer passed to Present. It implements platform.Window and the
// optional platform.Clipboard, Scaler, Fullscreener, Iconer and
// TextInput interfaces. All methods are goroutine-safe; AppKit calls are
// marshalled to the main thread.
type Window struct {
	q *eventQueue

	// AppKit objects (+1 retained); touched only on the main thread.
	nswin, view, delegate, tracking uintptr

	mu          sync.Mutex // guards the fields below
	pxW, pxH    int        // backing-store (view) size in device pixels
	scale       float64    // backingScaleFactor
	store       []byte     // RGBA copy of the presented frame, stride 4*pxW
	dirty       image.Rectangle
	flushQueued bool
	fullscreen  bool
	closed      bool
	textRect    image.Rectangle // caret rect for the IME (device px)
	inline      bool            // SetPreeditInline
	scr         ptypes.ScreenInfo
	scrOK       bool       // scr is known (screen_darwin.go)
	place       placeState // placement (placement.go, placement_darwin.go)
	hidden      bool       // miniaturized or occluded (hidden_darwin.go)

	// Main-thread-only input state.
	ime          textState
	buttons      int
	cursor       ptypes.Cursor
	cursorHidden bool
	mouseInside  bool
	fsTransition bool // a full-screen animation is running
	fsWant       int  // -1: none; 0/1: state requested during a transition
	deadKeys     map[uint16]bool

	dialogs dialogSet // open file dialogs (filedialog_darwin.go)
}

var (
	_ ptypes.Window       = (*Window)(nil)
	_ ptypes.Clipboard    = (*Window)(nil)
	_ ptypes.Scaler       = (*Window)(nil)
	_ ptypes.Fullscreener = (*Window)(nil)
	_ ptypes.Iconer       = (*Window)(nil)
	_ ptypes.TextInput    = (*Window)(nil)
	_ ptypes.Placer       = (*Window)(nil)
)

// NSWindow style masks and constants.
const (
	styleTitled         = 1 << 0
	styleClosable       = 1 << 1
	styleMiniaturizable = 1 << 2
	styleResizable      = 1 << 3
	styleFullScreen     = 1 << 14

	backingBuffered = 2

	collectionFullScreenPrimary = 1 << 7

	// NSTrackingAreaOptions
	trackMouseEnteredAndExited = 0x01
	trackMouseMoved            = 0x02
	trackCursorUpdate          = 0x04
	trackActiveAlways          = 0x80
	trackInVisibleRect         = 0x200
)

// Open creates a window with a client area of w×h points (logical
// pixels; the backing store is ScaleFactor times larger on Retina
// displays). RunMain must be running the event loop.
func Open(title string, w, h int) (*Window, error) {
	return OpenWith(title, w, h, ptypes.OpenOptions{})
}

// OpenWith is Open at a saved placement (platform.OpenWith): o.X, o.Y
// are the content's top left in points from the primary screen's top
// left, fitted to a current screen's visible frame; o.Maximized zooms
// the window, w×h staying its normal size (placement_darwin.go).
func OpenWith(title string, w, h int, o ptypes.OpenOptions) (*Window, error) {
	if err := load(); err != nil {
		return nil, ErrNoGUI
	}
	if !app.running.Load() {
		if !GUIAvailable() {
			return nil, ErrNoGUI
		}
		return nil, ErrNoMainLoop
	}
	w = max(1, min(w, maxDim))
	h = max(1, min(h, maxDim))
	win := &Window{q: newEventQueue(256), scale: 1, fsWant: -1, deadKeys: map[uint16]bool{}}
	var err error
	if e := mainSync(func() { err = win.create(title, w, h, o) }); e != nil {
		err = e
	}
	if err != nil {
		win.q.close()
		return nil, err
	}
	return win, nil
}

// create builds the NSWindow and view (main thread).
func (w *Window) create(title string, cw, ch int, o ptypes.OpenOptions) error {
	rect := nsRect{0, 0, float64(cw), float64(ch)}
	style := uint64(styleTitled | styleClosable | styleMiniaturizable | styleResizable)
	nswin := msg(class("NSWindow"), "alloc")
	nswin = msg(nswin, "initWithContentRect:styleMask:backing:defer:", rect, style, uint64(backingBuffered), false)
	if nswin == 0 {
		return errors.New("darwin: cannot create NSWindow")
	}
	msg(nswin, "setReleasedWhenClosed:", false)
	view := msg(msg(class("BrowserGoView"), "alloc"), "initWithFrame:", rect)
	if view == 0 {
		release(nswin)
		return errors.New("darwin: cannot create view")
	}
	delegate := allocInit("BrowserGoWindowDelegate")
	w.nswin, w.view, w.delegate = nswin, view, delegate

	app.mu.Lock()
	if app.windows == nil {
		app.windows = map[uintptr]*Window{}
	}
	app.windows[view] = w
	app.windows[delegate] = w
	app.mu.Unlock()

	tr := msg(class("NSTrackingArea"), "alloc")
	tr = msg(tr, "initWithRect:options:owner:userInfo:", nsRect{},
		uint64(trackMouseEnteredAndExited|trackMouseMoved|trackCursorUpdate|trackActiveAlways|trackInVisibleRect),
		view, uintptr(0))
	if tr != 0 {
		msg(view, "addTrackingArea:", tr)
		w.tracking = tr
	}

	msg(nswin, "setContentView:", view)
	msg(nswin, "setDelegate:", delegate)
	msg(nswin, "setCollectionBehavior:", uint64(collectionFullScreenPrimary))
	if msgBool(nswin, "respondsToSelector:", sel("setTabbingMode:")) {
		const nsWindowTabbingModeDisallowed = 2
		msg(nswin, "setTabbingMode:", int64(nsWindowTabbingModeDisallowed))
	}
	registerDragTypes(view) // drop_darwin.go
	msg(nswin, "setTitle:", nsString(sanitizeTitle(title)))
	if fr, ok := w.openFrame(cw, ch, o); ok { // placement_darwin.go
		msg(nswin, "setFrame:display:", fr, false)
	} else {
		msg(nswin, "center")
	}
	msg(nswin, "makeFirstResponder:", view)
	w.updateGeometry(false)
	w.placedNormal() // placement_darwin.go
	if o.Maximized {
		w.zoomOpen()
	}
	becomeForegroundApp()
	msg(nswin, "makeKeyAndOrderFront:", uintptr(0))
	if o.Maximized && !msgBool(nswin, "isZoomed") {
		w.zoomOpen()
	}
	activateApp()
	return nil
}

func sanitizeTitle(s string) string { return truncateUTF8(FilterText(s), 4096) }

// updateGeometry re-reads the view size and scale (main thread) and
// reallocates the backing store; with notify it emits ScaleEvent /
// ResizeEvent on change.
func (w *Window) updateGeometry(notify bool) {
	if w.view == 0 {
		return
	}
	b := msgRect(w.view, "bounds")
	scale := 1.0
	if w.nswin != 0 {
		scale = msgF64(w.nswin, "backingScaleFactor")
	}
	if !(scale > 0 && scale <= 16) {
		scale = 1
	}
	pw, ph := PixelSize(b.W, b.H, scale)
	w.mu.Lock()
	scaleChanged := scale != w.scale
	sizeChanged := pw != w.pxW || ph != w.pxH
	w.scale = scale
	if sizeChanged {
		ns := make([]byte, 4*pw*ph)
		for i := 3; i < len(ns); i += 4 {
			ns[i-3], ns[i-2], ns[i-1], ns[i] = 0xFF, 0xFF, 0xFF, 0xFF
		}
		if w.store != nil {
			cr := image.Rect(0, 0, min(pw, w.pxW), min(ph, w.pxH))
			CopyRGBA(ns, 4*pw, w.store, 4*w.pxW, 0, cr)
		}
		w.store, w.pxW, w.pxH = ns, pw, ph
	}
	w.mu.Unlock()
	w.readScreen(notify) // screen_darwin.go
	if !notify {
		return
	}
	if scaleChanged {
		w.q.push(ptypes.ScaleEvent{Scale: scale})
	}
	if sizeChanged || scaleChanged {
		w.q.push(ptypes.ResizeEvent{W: pw, H: ph})
	}
}

// Size returns the client-area size in device pixels.
func (w *Window) Size() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pxW, w.pxH
}

// ScaleFactor returns the backing scale factor (2 on Retina displays).
func (w *Window) ScaleFactor() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scale
}

// Events returns the event channel; it is closed by Close.
func (w *Window) Events() <-chan ptypes.Event { return w.q.out }

// Present copies the dirty rectangle of img into the window's backing
// store and asks AppKit to redraw that part of the view. The store
// keeps the last frame, so AppKit can redraw (expose, un-minimize)
// without the application.
func (w *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	if img == nil {
		return errors.New("darwin: nil image")
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return ErrClosed
	}
	r := dirty.Intersect(img.Rect).Intersect(image.Rect(0, 0, w.pxW, w.pxH))
	if !r.Empty() {
		CopyRGBA(w.store, 4*w.pxW, img.Pix, img.Stride, img.PixOffset(r.Min.X, r.Min.Y), r)
		w.dirty = w.dirty.Union(r)
	}
	queue := !w.dirty.Empty() && !w.flushQueued
	if queue {
		w.flushQueued = true
	}
	w.mu.Unlock()
	if queue {
		mainAsync(w.flush)
	}
	return nil
}

// flush invalidates the accumulated dirty rectangle (main thread).
func (w *Window) flush() {
	w.mu.Lock()
	d, scale := w.dirty, w.scale
	w.dirty = image.Rectangle{}
	w.flushQueued = false
	closed := w.closed
	w.mu.Unlock()
	if closed || w.view == 0 || d.Empty() {
		return
	}
	p := PxToPoints(d, scale)
	msg(w.view, "setNeedsDisplayInRect:", nsRect{p.X, p.Y, p.W, p.H})
}

// SetTitle sets the window title.
func (w *Window) SetTitle(title string) {
	t := sanitizeTitle(title)
	mainAsync(func() {
		if w.nswin != 0 {
			msg(w.nswin, "setTitle:", nsString(t))
		}
	})
}

// SetCursor sets the pointer shape shown over the window.
func (w *Window) SetCursor(c ptypes.Cursor) {
	mainAsync(func() {
		w.cursor = c
		w.applyCursor()
	})
}

// applyCursor shows the current cursor if the pointer is over the view
// (main thread).
func (w *Window) applyCursor() {
	nsc := class("NSCursor")
	if !w.mouseInside || w.view == 0 {
		if w.cursorHidden {
			msg(nsc, "unhide")
			w.cursorHidden = false
		}
		return
	}
	if w.cursor == ptypes.CursorNone {
		if !w.cursorHidden {
			msg(nsc, "hide")
			w.cursorHidden = true
		}
		return
	}
	if w.cursorHidden {
		msg(nsc, "unhide")
		w.cursorHidden = false
	}
	cur := uintptr(0)
	for _, name := range CursorSelectors(w.cursor) {
		s := sel(name)
		if msgBool(nsc, "respondsToSelector:", s) {
			if cur = send(nsc, s); cur != 0 {
				break
			}
		}
	}
	if cur == 0 {
		cur = msg(nsc, "arrowCursor")
	}
	msg(cur, "set")
}

// Close closes the window and the event channel. Safe to call twice.
func (w *Window) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()
	w.dialogs.closeAll() // their replies: cancelled
	_ = mainSync(func() {
		app.mu.Lock()
		delete(app.windows, w.view)
		delete(app.windows, w.delegate)
		app.mu.Unlock()
		if w.cursorHidden {
			msg(class("NSCursor"), "unhide")
			w.cursorHidden = false
		}
		if w.nswin != 0 {
			msg(w.nswin, "setDelegate:", uintptr(0))
			msg(w.nswin, "orderOut:", uintptr(0))
			msg(w.nswin, "close")
		}
		if w.view != 0 && w.tracking != 0 {
			msg(w.view, "removeTrackingArea:", w.tracking)
		}
		release(w.tracking)
		release(w.view)
		release(w.delegate)
		release(w.nswin)
		w.tracking, w.view, w.delegate, w.nswin = 0, 0, 0, 0
	})
	w.q.close()
	w.mu.Lock()
	w.store = nil
	w.mu.Unlock()
	return nil
}

// --- Clipboard -------------------------------------------------------------

func pasteboardType() uintptr {
	if nsPasteboardTypeString != 0 {
		return nsPasteboardTypeString
	}
	return nsString("public.utf8-plain-text")
}

// ReadClipboard returns the text on the general pasteboard.
func (w *Window) ReadClipboard() (string, error) {
	var s string
	err := mainSync(func() {
		pb := msg(class("NSPasteboard"), "generalPasteboard")
		if pb == 0 {
			return
		}
		s = goString(msg(pb, "stringForType:", pasteboardType()))
	})
	return s, err
}

// WriteClipboard puts text on the general pasteboard.
func (w *Window) WriteClipboard(text string) error {
	var ok bool
	err := mainSync(func() {
		pb := msg(class("NSPasteboard"), "generalPasteboard")
		if pb == 0 {
			return
		}
		msg(pb, "clearContents")
		ok = msgBool(pb, "setString:forType:", nsString(text), pasteboardType())
	})
	if err == nil && !ok {
		err = errors.New("darwin: writing the pasteboard failed")
	}
	return err
}

// --- Fullscreen --------------------------------------------------------------

// SetFullscreen enters or leaves native full-screen mode (asynchronous;
// a ResizeEvent follows).
func (w *Window) SetFullscreen(on bool) error {
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return ErrClosed
	}
	mainAsync(func() {
		if w.nswin == 0 {
			return
		}
		if w.fsTransition {
			// toggleFullScreen: is ignored while AppKit animates; apply
			// the request when the transition ends.
			w.fsWant = 0
			if on {
				w.fsWant = 1
			}
			return
		}
		if w.isFullscreenNow() != on {
			msg(w.nswin, "toggleFullScreen:", uintptr(0))
		}
	})
	return nil
}

func (w *Window) isFullscreenNow() bool {
	return w.nswin != 0 && msg(w.nswin, "styleMask")&styleFullScreen != 0
}

// fullscreenEvent tracks full-screen transitions (main thread, from the
// window delegate). phase: "will" (a transition starts), "did" (ended),
// "fail" (AppKit could not switch).
func (w *Window) fullscreenEvent(phase string, entering bool) {
	w.placementFullscreen(phase, entering) // placement_darwin.go
	switch phase {
	case "will":
		w.fsTransition = true
		return
	case "did":
		w.mu.Lock()
		w.fullscreen = entering
		w.mu.Unlock()
	}
	w.fsTransition = false
	want := w.fsWant
	w.fsWant = -1
	if want >= 0 && (want == 1) != w.isFullscreenNow() {
		msg(w.nswin, "toggleFullScreen:", uintptr(0))
	}
	// The last windowDidResize: of a transition arrives before the
	// transition ends, while IsFullscreen still reports the old state; a
	// final ResizeEvent lets clients re-read it.
	w.mu.Lock()
	pw, ph := w.pxW, w.pxH
	w.mu.Unlock()
	if pw > 0 && ph > 0 {
		w.q.push(ptypes.ResizeEvent{W: pw, H: ph})
	}
}

// IsFullscreen reports whether the window is in full-screen mode (the
// state of the last completed transition; a ResizeEvent follows every
// transition).
func (w *Window) IsFullscreen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fullscreen
}

// --- Icon --------------------------------------------------------------------

// SetIcon sets the application (Dock) icon; macOS windows have no
// per-window icon.
func (w *Window) SetIcon(img image.Image) error {
	pix, iw, ih := PremultipliedBGRA(img)
	if pix == nil {
		return errors.New("darwin: empty icon image")
	}
	return mainSync(func() {
		cgimg := newCGImage(pix, iw, ih, 4*iw, false)
		if cgimg == 0 {
			return
		}
		defer cgImageRelease(cgimg)
		nsimg := msg(class("NSImage"), "alloc")
		nsimg = msg(nsimg, "initWithCGImage:size:", cgimg, nsSize{})
		if nsimg != 0 && app.nsApp != 0 {
			msg(app.nsApp, "setApplicationIconImage:", nsimg)
		}
		release(nsimg)
	})
}

// --- TextInput -----------------------------------------------------------

// SetTextInputRect records the caret rectangle (window device pixels)
// used to place the input method's candidate window.
func (w *Window) SetTextInputRect(r image.Rectangle) {
	w.mu.Lock()
	changed := w.textRect != r
	w.textRect = r
	w.mu.Unlock()
	if changed {
		mainAsync(func() {
			if w.view == 0 {
				return
			}
			if ic := msg(w.view, "inputContext"); ic != 0 {
				msg(ic, "invalidateCharacterCoordinates")
			}
		})
	}
}

// SetPreeditInline records whether the application draws the preedit.
// On macOS the client always draws marked text (NSTextInputClient has
// no system-drawn fallback window), so this only documents intent;
// CompositionEvents are emitted either way.
func (w *Window) SetPreeditInline(on bool) {
	w.mu.Lock()
	w.inline = on
	w.mu.Unlock()
}

// windowFor returns the Window owning an NSView or delegate object.
func windowFor(obj uintptr) *Window {
	app.mu.Lock()
	defer app.mu.Unlock()
	return app.windows[obj]
}
