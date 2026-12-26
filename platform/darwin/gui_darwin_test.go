//go:build darwin && !ios

package darwin

// GUI darwin tests: real NSWindows, events, IME and clipboard. They need
// a logged-in GUI session (TestMain then runs them inside RunMain) and
// skip cleanly otherwise. Input is synthesized with NSEvent factory
// methods and -[NSWindow sendEvent:], so no Accessibility permission is
// needed.

import (
	"errors"
	"image"
	"image/color"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/ebitengine/purego"

	"browser/platform/internal/ptypes"
)

var (
	guiOnce sync.Once
	guiErr  string
)

// requireGUI skips the test unless the Cocoa event loop is running and
// answers within a few seconds (it never hangs the test binary).
func requireGUI(t *testing.T) {
	t.Helper()
	if !app.running.Load() {
		t.Skip("no GUI session (or BROWSER_DARWIN_NO_GUI set): gui test skipped")
	}
	guiOnce.Do(func() {
		done := make(chan error, 1)
		go func() { done <- mainSync(func() {}) }()
		select {
		case err := <-done:
			if err != nil {
				guiErr = err.Error()
			}
		case <-time.After(10 * time.Second):
			guiErr = "main thread does not respond"
		}
	})
	if guiErr != "" {
		t.Skip("GUI unusable: " + guiErr)
	}
}

func openTest(t *testing.T, w, h int) *Window {
	t.Helper()
	requireGUI(t)
	win, err := Open("ombrine darwin test", w, h)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { win.Close() })
	return win
}

// waitFor reads events until pred matches or the timeout expires.
func waitFor(t *testing.T, win *Window, what string, pred func(ptypes.Event) bool) ptypes.Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-win.Events():
			if !ok {
				t.Fatalf("events closed while waiting for %s", what)
			}
			if pred(e) {
				return e
			}
		case <-timeout:
			t.Fatalf("timeout waiting for %s", what)
		}
	}
}

// collect gathers the events arriving within d.
func collect(win *Window, d time.Duration) []ptypes.Event {
	var out []ptypes.Event
	timeout := time.After(d)
	for {
		select {
		case e, ok := <-win.Events():
			if !ok {
				return out
			}
			out = append(out, e)
		case <-timeout:
			return out
		}
	}
}

func drain(win *Window) { collect(win, 300*time.Millisecond) }

func TestGUIOpenSizeScale(t *testing.T) {
	win := openTest(t, 320, 200)
	s := win.ScaleFactor()
	w, h := win.Size()
	if s < 1 || s > 4 {
		t.Fatalf("scale %v", s)
	}
	if w != int(math.Round(320*s)) || h != int(math.Round(200*s)) {
		t.Fatalf("size %dx%d at scale %v", w, h, s)
	}
	t.Logf("size %dx%d px, scale %v", w, h, s)
}

// pattern: left half red, right half blue, green square at (10,10)-(30,30) px.
func pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= w/2 {
				c = color.RGBA{0, 0, 255, 255}
			}
			if x >= 10 && x < 30 && y >= 10 && y < 30 {
				c = color.RGBA{0, 255, 0, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// sample renders the view into a bitmap rep through drawRect: and
// returns the sRGB color at device pixel (x, y), top-left origin.
func sample(t *testing.T, win *Window, pts []image.Point) []color.RGBA {
	t.Helper()
	out := make([]color.RGBA, len(pts))
	err := mainSync(func() {
		b := msgRect(win.view, "bounds")
		rep := msg(win.view, "bitmapImageRepForCachingDisplayInRect:", b)
		if rep == 0 {
			t.Error("no bitmap rep")
			return
		}
		msg(win.view, "cacheDisplayInRect:toBitmapImageRep:", b, rep)
		rw, rh := int(msg(rep, "pixelsWide")), int(msg(rep, "pixelsHigh"))
		pw, ph := win.Size()
		srgb := msg(class("NSColorSpace"), "sRGBColorSpace")
		for i, p := range pts {
			x, y := p.X*rw/pw, p.Y*rh/ph
			c := msg(rep, "colorAtX:y:", int64(x), int64(y))
			if c == 0 {
				continue
			}
			c = msg(c, "colorUsingColorSpace:", srgb)
			if c == 0 {
				continue
			}
			f := func(name string) uint8 { return uint8(math.Round(255 * msgF64(c, name))) }
			out[i] = color.RGBA{f("redComponent"), f("greenComponent"), f("blueComponent"), f("alphaComponent")}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// near compares colors read back through the display's color management
// (the view draws sRGB; the window server converts to the display
// profile, so a pure sRGB red can read back as e.g. {255 38 0}): each
// channel that should be full must be bright, each that should be 0
// dark.
func near(a, b color.RGBA) bool {
	d := func(got, want uint8) bool {
		if want >= 128 {
			return got >= 190
		}
		return got <= 90
	}
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

func TestGUIPresentReadback(t *testing.T) {
	win := openTest(t, 200, 120)
	w, h := win.Size()
	img := pattern(w, h)
	if err := win.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	pts := []image.Point{{5, 5}, {w - 5, h - 5}, {20, 20}, {w/2 - 2, h / 2}, {w/2 + 2, h / 2}}
	want := []color.RGBA{{255, 0, 0, 255}, {0, 0, 255, 255}, {0, 255, 0, 255}, {255, 0, 0, 255}, {0, 0, 255, 255}}
	got := sample(t, win, pts)
	for i := range pts {
		if !near(got[i], want[i]) {
			t.Errorf("pixel %v: got %v want %v", pts[i], got[i], want[i])
		}
	}
	// Partial present: only the dirty rect changes.
	white := image.NewRGBA(img.Rect)
	for i := range white.Pix {
		white.Pix[i] = 0xFF
	}
	if err := win.Present(white, image.Rect(0, 0, 40, 40)); err != nil {
		t.Fatal(err)
	}
	got = sample(t, win, []image.Point{{20, 20}, {w - 5, h - 5}})
	if !near(got[0], color.RGBA{255, 255, 255, 255}) || !near(got[1], color.RGBA{0, 0, 255, 255}) {
		t.Errorf("after partial present: %v", got)
	}
	time.Sleep(200 * time.Millisecond) // let the async setNeedsDisplayInRect: run
}

func TestGUIResize(t *testing.T) {
	win := openTest(t, 200, 100)
	drain(win)
	s := win.ScaleFactor()
	if err := mainSync(func() { msg(win.nswin, "setContentSize:", nsSize{260, 140}) }); err != nil {
		t.Fatal(err)
	}
	e := waitFor(t, win, "ResizeEvent", func(e ptypes.Event) bool { _, ok := e.(ptypes.ResizeEvent); return ok })
	r := e.(ptypes.ResizeEvent)
	if r.W != int(math.Round(260*s)) || r.H != int(math.Round(140*s)) {
		t.Fatalf("resize %+v at scale %v", r, s)
	}
	if w, h := win.Size(); w != r.W || h != r.H {
		t.Fatalf("Size %dx%d after %+v", w, h, r)
	}
}

func TestGUIClipboard(t *testing.T) {
	win := openTest(t, 100, 100)
	old, _ := win.ReadClipboard()
	defer win.WriteClipboard(old)
	for _, s := range []string{"héllo ✓ 世界 😀", "", "line1\nline2"} {
		if err := win.WriteClipboard(s); err != nil {
			t.Fatalf("write %q: %v", s, err)
		}
		got, err := win.ReadClipboard()
		if err != nil || got != s {
			t.Fatalf("read: %q %v, want %q", got, err, s)
		}
	}
}

func TestGUITitleCursorIcon(t *testing.T) {
	win := openTest(t, 100, 100)
	win.SetTitle("Tïtle ✓")
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		win.SetCursor(c)
	}
	win.SetCursor(ptypes.CursorDefault)
	var title string
	if err := mainSync(func() { title = goString(msg(win.nswin, "title")) }); err != nil {
		t.Fatal(err)
	}
	if title != "Tïtle ✓" {
		t.Fatalf("title %q", title)
	}
	icon := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range icon.Pix {
		icon.Pix[i] = 0x80
	}
	if err := win.SetIcon(icon); err != nil {
		t.Fatal(err)
	}
}

// keyEventFn calls +[NSEvent keyEventWithType:...]: its last two
// arguments go on the stack, so it needs a typed registration for the
// Apple arm64 stack packing.
var (
	keyEventOnce sync.Once
	keyEventFn   func(cls, sel uintptr, typ uint64, loc nsPoint, flags uint64, ts float64, wn int64,
		ctx, chars, charsIM uintptr, repeat bool, keyCode uint16) uintptr
)

func postKey(t *testing.T, win *Window, down bool, chars, charsIM string, flags uint64, kc uint16) {
	t.Helper()
	keyEventOnce.Do(func() { purego.RegisterFunc(&keyEventFn, msgSendAddr) })
	err := mainSync(func() {
		typ := uint64(10) // NSEventTypeKeyDown
		if !down {
			typ = 11
		}
		wn := int64(msg(win.nswin, "windowNumber"))
		ev := keyEventFn(class("NSEvent"),
			sel("keyEventWithType:location:modifierFlags:timestamp:windowNumber:context:characters:charactersIgnoringModifiers:isARepeat:keyCode:"),
			typ, nsPoint{}, flags, 0, wn, 0, nsString(chars), nsString(charsIM), false, kc)
		if ev == 0 {
			t.Error("cannot create key event")
			return
		}
		msg(win.nswin, "sendEvent:", ev)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGUIKeyboard(t *testing.T) {
	win := openTest(t, 200, 100)
	drain(win)
	postKey(t, win, true, "a", "a", 0, 0x00)
	postKey(t, win, false, "a", "a", 0, 0x00)
	e := waitFor(t, win, "KeyA down", func(e ptypes.Event) bool {
		k, ok := e.(ptypes.KeyEvent)
		return ok && k.Down && k.Code == "KeyA"
	}).(ptypes.KeyEvent)
	if e.Key != "a" {
		t.Errorf("key %+v", e)
	}
	if e.Text != "a" {
		// interpretKeyEvents: needs an active input context (key window
		// of the active app); report rather than fail on a busy desktop.
		t.Logf("WARNING: no text from interpretKeyEvents (window key? app active?): %+v", e)
	}
	waitFor(t, win, "KeyA up", func(e ptypes.Event) bool {
		k, ok := e.(ptypes.KeyEvent)
		return ok && !k.Down && k.Code == "KeyA"
	})
	// Command shortcut: delivered as a key event with Meta and no text.
	postKey(t, win, true, "l", "l", flagCommand, 0x25)
	e = waitFor(t, win, "Cmd+L", func(e ptypes.Event) bool {
		k, ok := e.(ptypes.KeyEvent)
		return ok && k.Down && k.Code == "KeyL"
	}).(ptypes.KeyEvent)
	if !e.Mods.Meta() || e.Text != "" || e.Key != "l" {
		t.Errorf("Cmd+L: %+v", e)
	}
	postKey(t, win, false, "l", "l", flagCommand, 0x25)
	// Arrow key: named key, no text.
	postKey(t, win, true, "\uF702", "\uF702", flagFunction|flagNumericPad, 0x7B)
	e = waitFor(t, win, "ArrowLeft", func(e ptypes.Event) bool {
		k, ok := e.(ptypes.KeyEvent)
		return ok && k.Down && k.Code == "ArrowLeft"
	}).(ptypes.KeyEvent)
	if e.Key != "ArrowLeft" || e.Text != "" {
		t.Errorf("arrow: %+v", e)
	}
}

func postMouse(t *testing.T, win *Window, typ uint64, xPt, yPtFromTop float64) {
	t.Helper()
	err := mainSync(func() {
		cr := msgRect(msg(win.nswin, "contentView"), "frame")
		loc := nsPoint{xPt, cr.H - yPtFromTop} // window coordinates: origin bottom-left
		wn := int64(msg(win.nswin, "windowNumber"))
		ev := msg(class("NSEvent"),
			"mouseEventWithType:location:modifierFlags:timestamp:windowNumber:context:eventNumber:clickCount:pressure:",
			typ, loc, uint64(0), float64(0), wn, uintptr(0), int64(0), int64(1), float32(1))
		if ev == 0 {
			t.Error("cannot create mouse event")
			return
		}
		msg(win.nswin, "sendEvent:", ev)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGUIMouse(t *testing.T) {
	win := openTest(t, 200, 100)
	drain(win)
	s := win.ScaleFactor()
	postMouse(t, win, 1, 50, 30) // NSEventTypeLeftMouseDown
	e := waitFor(t, win, "MouseDown", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown
	}).(ptypes.MouseEvent)
	wx, wy := int(50*s), int(30*s)
	if e.X < wx-1 || e.X > wx+1 || e.Y < wy-1 || e.Y > wy+1 || e.Button != ptypes.ButtonLeft || e.Buttons != ptypes.ButtonsLeft {
		t.Errorf("down %+v, want ~(%d,%d)", e, wx, wy)
	}
	postMouse(t, win, 2, 50, 30) // NSEventTypeLeftMouseUp
	e = waitFor(t, win, "MouseUp", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseUp
	}).(ptypes.MouseEvent)
	if e.Buttons != 0 || e.Button != ptypes.ButtonLeft {
		t.Errorf("up %+v", e)
	}
}

// The NSTextInputClient methods called the way an input method calls
// them (through objc_msgSend, with NSRange struct arguments).
func TestGUITextInputClient(t *testing.T) {
	win := openTest(t, 200, 100)
	drain(win)
	if err := mainSync(func() {
		if !conformsTo(win.view, "NSTextInputClient") {
			t.Error("view does not conform to NSTextInputClient")
		}
		send(win.view, sel("setMarkedText:selectedRange:replacementRange:"), markedArgs(nsString("にほ"), nsRange{2, 0}, nsRange{nsNotFound, 0})...)
		if !msgBool(win.view, "hasMarkedText") {
			t.Error("hasMarkedText")
		}
		if r := sendRange(win.view, sel("markedRange")); r != (nsRange{0, 2}) {
			t.Errorf("markedRange %+v", r)
		}
		send(win.view, sel("insertText:replacementRange:"), nsString("日本"), nsRange{nsNotFound, 0})
	}); err != nil {
		t.Fatal(err)
	}
	want := []ptypes.Event{
		ptypes.CompositionEvent{Kind: ptypes.CompositionStart},
		ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: "にほ", Cursor: 6},
		ptypes.CompositionEvent{Kind: ptypes.CompositionEnd},
		ptypes.KeyEvent{Key: "日本", Text: "日本", Down: true},
		ptypes.KeyEvent{Key: "日本", Down: false},
	}
	for i, w := range want {
		e := waitFor(t, win, "composition event", func(e ptypes.Event) bool {
			switch e.(type) {
			case ptypes.CompositionEvent, ptypes.KeyEvent:
				return true
			}
			return false
		})
		if e != w {
			t.Fatalf("event %d: got %+v want %+v", i, e, w)
		}
	}
	// Candidate window placement.
	win.SetTextInputRect(image.Rect(20, 40, 22, 60))
	var r nsRect
	var actual nsRange
	if err := mainSync(func() {
		r = sendRect(win.view, sel("firstRectForCharacterRange:actualRange:"), nsRange{0, 1}, &actual)
	}); err != nil {
		t.Fatal(err)
	}
	if r.W <= 0 || r.H <= 0 || actual != (nsRange{0, 1}) {
		t.Errorf("firstRect %+v actual %+v", r, actual)
	}
}

func TestGUICloseEvent(t *testing.T) {
	requireGUI(t)
	win, err := Open("close test", 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	drain(win)
	if err := mainSync(func() { msg(win.nswin, "performClose:", uintptr(0)) }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, win, "CloseEvent", func(e ptypes.Event) bool { _, ok := e.(ptypes.CloseEvent); return ok })
	if err := win.Close(); err != nil {
		t.Fatal(err)
	}
	if err := win.Close(); err != nil {
		t.Fatal(err)
	}
	for range win.Events() {
	}
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	if err := win.Present(img, img.Rect); !errors.Is(err, ErrClosed) {
		t.Fatalf("Present after Close: %v", err)
	}
}

func TestGUIFullscreen(t *testing.T) {
	if testing.Short() {
		t.Skip("fullscreen animation is slow")
	}
	win := openTest(t, 200, 100)
	if err := win.SetFullscreen(true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for !win.IsFullscreen() && time.Now().Before(deadline) {
		collect(win, 100*time.Millisecond)
	}
	if !win.IsFullscreen() {
		t.Fatal("did not enter full screen")
	}
	win.SetFullscreen(false)
	deadline = time.Now().Add(8 * time.Second)
	for win.IsFullscreen() && time.Now().Before(deadline) {
		collect(win, 100*time.Millisecond)
	}
	if win.IsFullscreen() {
		t.Fatal("did not leave full screen")
	}
}
