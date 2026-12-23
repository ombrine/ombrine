// Package headless is an in-memory platform.Window for tests and
// screenshot mode. Present composites into an internal framebuffer that
// can be read back; events are injected by the caller.
package headless

import (
	"errors"
	"image"
	"image/draw"
	"sync"

	"browser/platform/internal/ptypes"
)

// ErrClosed is returned when operating on a closed window.
var ErrClosed = errors.New("headless: window closed")

// Window is an in-memory window. It implements platform.Window and
// platform.Clipboard. All methods are goroutine-safe.
type Window struct {
	mu        sync.Mutex
	w, h      int
	fb        *image.RGBA
	title     string
	cursor    ptypes.Cursor
	presents  int
	lastDirty image.Rectangle
	clip      string
	closed    bool
	events    chan ptypes.Event
	sendMu    sync.RWMutex // held (read) while sending on events
	chClosed  bool         // guarded by sendMu
	closing   chan struct{}
	scheme    ptypes.ColorScheme
	schemeFn  func(ptypes.ColorScheme)
	titleDark bool
}

// New creates a w×h headless window. The event channel buffers 1024
// events.
func New(w, h int) *Window {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	return &Window{w: w, h: h, fb: image.NewRGBA(image.Rect(0, 0, w, h)),
		events: make(chan ptypes.Event, 1024), closing: make(chan struct{})}
}

// Size returns the window size.
func (win *Window) Size() (int, int) {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.w, win.h
}

// Present copies the dirty rect of img into the framebuffer (image
// coordinates are window coordinates).
func (win *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	if img == nil {
		return errors.New("headless: nil image")
	}
	win.mu.Lock()
	defer win.mu.Unlock()
	if win.closed {
		return ErrClosed
	}
	r := dirty.Intersect(img.Rect).Intersect(win.fb.Rect)
	if !r.Empty() {
		draw.Draw(win.fb, r, img, r.Min, draw.Src)
	}
	win.presents++
	win.lastDirty = r
	return nil
}

// SetTitle records the title.
func (win *Window) SetTitle(t string) {
	win.mu.Lock()
	win.title = t
	win.mu.Unlock()
}

// SetCursor records the cursor.
func (win *Window) SetCursor(c ptypes.Cursor) {
	win.mu.Lock()
	win.cursor = c
	win.mu.Unlock()
}

// Events returns the event channel (closed by Close).
func (win *Window) Events() <-chan ptypes.Event { return win.events }

// Close closes the window and its event channel.
func (win *Window) Close() error {
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return nil
	}
	win.closed = true
	close(win.closing) // unblocks pending Inject calls
	win.mu.Unlock()
	win.sendMu.Lock()
	win.chClosed = true
	close(win.events)
	win.sendMu.Unlock()
	return nil
}

// Inject queues an event. It blocks while the channel is full and returns
// ErrClosed if the window is (or gets) closed.
func (win *Window) Inject(e ptypes.Event) error {
	win.sendMu.RLock()
	defer win.sendMu.RUnlock()
	if win.chClosed {
		return ErrClosed
	}
	select {
	case win.events <- e:
		return nil
	case <-win.closing:
		return ErrClosed
	}
}

// Resize changes the window size (keeping the top-left framebuffer
// contents) and injects a ResizeEvent.
func (win *Window) Resize(w, h int) error {
	if w < 0 || h < 0 {
		return errors.New("headless: negative size")
	}
	win.mu.Lock()
	if win.closed {
		win.mu.Unlock()
		return ErrClosed
	}
	nfb := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(nfb, nfb.Rect, win.fb, image.Point{}, draw.Src)
	win.fb, win.w, win.h = nfb, w, h
	win.mu.Unlock()
	return win.Inject(ptypes.ResizeEvent{W: w, H: h})
}

// Image returns a copy of the framebuffer.
func (win *Window) Image() *image.RGBA {
	win.mu.Lock()
	defer win.mu.Unlock()
	out := image.NewRGBA(win.fb.Rect)
	copy(out.Pix, win.fb.Pix)
	return out
}

// Title returns the last title set.
func (win *Window) Title() string {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.title
}

// Cursor returns the last cursor set.
func (win *Window) Cursor() ptypes.Cursor {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.cursor
}

// PresentCount returns how many times Present was called, and the last
// (clipped) dirty rectangle.
func (win *Window) PresentCount() (int, image.Rectangle) {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.presents, win.lastDirty
}

// ReadClipboard returns the in-memory clipboard.
func (win *Window) ReadClipboard() (string, error) {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.clip, nil
}

// WriteClipboard sets the in-memory clipboard.
func (win *Window) WriteClipboard(s string) error {
	win.mu.Lock()
	win.clip = s
	win.mu.Unlock()
	return nil
}

// ColorScheme returns the simulated system color scheme (default: no
// preference). Window implements platform.ColorSchemer.
func (win *Window) ColorScheme() ptypes.ColorScheme {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.scheme
}

// SetColorSchemeHandler registers fn for SetColorScheme changes.
func (win *Window) SetColorSchemeHandler(fn func(ptypes.ColorScheme)) {
	win.mu.Lock()
	win.schemeFn = fn
	win.mu.Unlock()
}

// SetColorScheme simulates a system color scheme change (tests).
func (win *Window) SetColorScheme(cs ptypes.ColorScheme) {
	win.mu.Lock()
	if win.scheme == cs {
		win.mu.Unlock()
		return
	}
	win.scheme = cs
	fn := win.schemeFn
	win.mu.Unlock()
	if fn != nil {
		fn(cs)
	}
}

// SetTitleBarDark records the requested title bar theme
// (platform.TitleBarThemer).
func (win *Window) SetTitleBarDark(dark bool) {
	win.mu.Lock()
	win.titleDark = dark
	win.mu.Unlock()
}

// TitleBarDark returns the last SetTitleBarDark value.
func (win *Window) TitleBarDark() bool {
	win.mu.Lock()
	defer win.mu.Unlock()
	return win.titleDark
}
