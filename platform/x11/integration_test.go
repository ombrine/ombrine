package x11

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// Integration tests run only against an explicitly named test display
// (never the user's $DISPLAY), e.g.:
//
//	Xvfb :91 -screen 0 1280x800x24 &
//	BROWSER_X11_TEST_DISPLAY=:91 go test ./platform/x11/
func testDisplay(t *testing.T) string {
	d := os.Getenv("BROWSER_X11_TEST_DISPLAY")
	if d == "" {
		t.Skip("BROWSER_X11_TEST_DISPLAY not set (start Xvfb and point it there)")
	}
	return d
}

type errLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *errLog) logf(f string, a ...any) {
	l.mu.Lock()
	l.msgs = append(l.msgs, fmt.Sprintf(f, a...))
	l.mu.Unlock()
}

func (l *errLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.msgs...)
}

func openTest(t *testing.T, w, h int) (*Window, *errLog) {
	t.Helper()
	win, err := OpenDisplay(testDisplay(t), "ombrine test ✓", w, h)
	if err != nil {
		t.Fatal(err)
	}
	el := &errLog{}
	win.c.logf = el.logf
	t.Cleanup(func() { win.Close() })
	return win, el
}

// waitEvent waits for an event satisfying pred, discarding others.
func waitEvent(t *testing.T, win *Window, what string, pred func(ptypes.Event) bool) ptypes.Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-win.Events():
			if !ok {
				t.Fatalf("event channel closed waiting for %s", what)
			}
			if pred(e) {
				return e
			}
		case <-timeout:
			t.Fatalf("timeout waiting for %s", what)
		}
	}
}

func waitExpose(t *testing.T, win *Window) {
	waitEvent(t, win, "expose", func(e ptypes.Event) bool { _, ok := e.(ptypes.ExposeEvent); return ok })
}

func pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 7), uint8(y * 3), uint8((x ^ y) * 5), 255})
		}
	}
	return img
}

func compare(t *testing.T, got, want *image.RGBA, r image.Rectangle) {
	t.Helper()
	bad := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			g := got.RGBAAt(x-r.Min.X, y-r.Min.Y)
			w := want.RGBAAt(x, y)
			if g != w {
				if bad < 5 {
					t.Errorf("pixel (%d,%d): got %v want %v", x, y, g, w)
				}
				bad++
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d mismatching pixels", bad)
	}
}

func TestX11PresentReadback(t *testing.T) {
	win, el := openTest(t, 320, 200)
	waitExpose(t, win)
	if w, h := win.Size(); w != 320 || h != 200 {
		t.Fatalf("size %dx%d", w, h)
	}
	t.Logf("vendor %q release %d, depth %d bpp %d, bigreq=%v maxreq=%d words, detectable-autorepeat=%v",
		win.c.setup.Vendor, win.c.setup.Release, win.depth, win.pf.bpp, win.c.bigReq, win.c.maxReqLen, win.detectable)
	img := pattern(320, 200)
	if err := win.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	got, err := win.Capture(image.Rect(0, 0, 320, 200))
	if err != nil {
		t.Fatal(err)
	}
	compare(t, got, img, image.Rect(0, 0, 320, 200))

	// Dirty-rect present only touches that rect.
	img2 := image.NewRGBA(img.Rect)
	for i := range img2.Pix {
		img2.Pix[i] = 0xff
	}
	dirty := image.Rect(10, 20, 50, 60)
	if err := win.Present(img2, dirty); err != nil {
		t.Fatal(err)
	}
	got, err = win.Capture(image.Rect(0, 0, 320, 200))
	if err != nil {
		t.Fatal(err)
	}
	want := pattern(320, 200)
	for y := dirty.Min.Y; y < dirty.Max.Y; y++ {
		for x := dirty.Min.X; x < dirty.Max.X; x++ {
			want.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	compare(t, got, want, image.Rect(0, 0, 320, 200))
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

func TestX11ChunkedPresent(t *testing.T) {
	win, el := openTest(t, 400, 300)
	waitExpose(t, win)
	c := win.c
	img := pattern(400, 300)
	for _, tc := range []struct {
		name   string
		maxReq uint32
		big    bool
	}{
		{"rows", 4096, false}, // 16 KiB requests: ~10 rows per chunk
		{"tiles", 300, false}, // 1200 bytes: a row (1600 bytes) must be split
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.wmu.Lock()
			oldMax, oldBig := c.maxReqLen, c.bigReq
			c.maxReqLen, c.bigReq = tc.maxReq, tc.big
			c.wmu.Unlock()
			// Clear, then present the pattern in small requests.
			blank := image.NewRGBA(img.Rect)
			c.wmu.Lock()
			c.maxReqLen, c.bigReq = oldMax, oldBig
			c.wmu.Unlock()
			if err := win.Present(blank, blank.Rect); err != nil {
				t.Fatal(err)
			}
			c.wmu.Lock()
			c.maxReqLen, c.bigReq = tc.maxReq, tc.big
			c.wmu.Unlock()
			err := win.Present(img, image.Rect(3, 5, 397, 290))
			c.wmu.Lock()
			c.maxReqLen, c.bigReq = oldMax, oldBig
			c.wmu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			got, err := win.Capture(image.Rect(3, 5, 397, 290))
			if err != nil {
				t.Fatal(err)
			}
			compare(t, got, img, image.Rect(3, 5, 397, 290))
		})
	}
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

func TestX11BigRequest(t *testing.T) {
	win, el := openTest(t, 1200, 700)
	if !win.c.bigReq {
		t.Skip("BIG-REQUESTS not available")
	}
	waitExpose(t, win)
	img := pattern(1200, 700) // 3.3 MB: a single big request
	if err := win.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	got, err := win.Capture(img.Rect)
	if err != nil {
		t.Fatal(err)
	}
	compare(t, got, img, img.Rect)
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

func focus(t *testing.T, win *Window) {
	t.Helper()
	// SetInputFocus(revert-to Parent, window, CurrentTime)
	if err := win.c.sendVoid(newReq(opSetInputFocus, 2, 8).u32(win.id).u32(0)); err != nil {
		t.Fatal(err)
	}
	if err := win.c.sync(); err != nil {
		t.Fatal(err)
	}
}

func TestX11InputXTEST(t *testing.T) {
	testInput(t, true)
}

func TestX11InputXTESTNoXKB(t *testing.T) {
	useXKBAutoRepeat = false
	defer func() { useXKBAutoRepeat = true }()
	testInput(t, false)
}

func testInput(t *testing.T, xkb bool) {
	win, el := openTest(t, 300, 200)
	if win.detectable != xkb {
		t.Fatalf("detectable=%v want %v", win.detectable, xkb)
	}
	if e, err := win.c.queryExtension("XTEST"); err != nil || !e.present {
		t.Skip("XTEST not available")
	}
	waitExpose(t, win)
	focus(t, win)
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { f, ok := e.(ptypes.FocusEvent); return ok && f.Focused })
	c := win.c

	// Mouse: move, press/release left, wheel down, right click.
	c.xtestFakeInput(xtestMotion, 0, 40, 50)
	e := waitEvent(t, win, "motion", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseMove && m.X == 40 && m.Y == 50
	})
	_ = e
	c.xtestFakeInput(xtestButtonPress, 1, 0, 0)
	m := waitEvent(t, win, "button down", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown
	}).(ptypes.MouseEvent)
	if m.Button != ptypes.ButtonLeft || m.Buttons != ptypes.ButtonsLeft || m.X != 40 || m.Y != 50 {
		t.Errorf("down: %+v", m)
	}
	c.xtestFakeInput(xtestMotion, 0, 45, 55)
	mm := waitEvent(t, win, "drag", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseMove && m.X == 45
	}).(ptypes.MouseEvent)
	if mm.Buttons != ptypes.ButtonsLeft {
		t.Errorf("drag buttons: %+v", mm)
	}
	c.xtestFakeInput(xtestButtonRelease, 1, 0, 0)
	m = waitEvent(t, win, "button up", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseUp
	}).(ptypes.MouseEvent)
	if m.Button != ptypes.ButtonLeft || m.Buttons != 0 {
		t.Errorf("up: %+v", m)
	}
	c.xtestFakeInput(xtestButtonPress, 5, 0, 0)
	c.xtestFakeInput(xtestButtonRelease, 5, 0, 0)
	wh := waitEvent(t, win, "wheel", func(e ptypes.Event) bool { _, ok := e.(ptypes.WheelEvent); return ok }).(ptypes.WheelEvent)
	if wh.DY <= 0 || wh.DX != 0 || wh.X != 45 {
		t.Errorf("wheel: %+v", wh)
	}
	c.xtestFakeInput(xtestButtonPress, 3, 0, 0)
	c.xtestFakeInput(xtestButtonRelease, 3, 0, 0)
	m = waitEvent(t, win, "right down", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown
	}).(ptypes.MouseEvent)
	if m.Button != ptypes.ButtonRight || m.Buttons != ptypes.ButtonsRight {
		t.Errorf("right: %+v", m)
	}

	// Keyboard.
	km := win.keymap()
	kcA, _, ok := km.keycodeForKeysym('a')
	if !ok {
		t.Fatal("no keycode for 'a'")
	}
	kcShift, _, _ := km.keycodeForKeysym(ksShiftL)
	kcRet, _, _ := km.keycodeForKeysym(0xff0d)
	kcCtrl, _, _ := km.keycodeForKeysym(ksControlL)
	kcLeft, _, _ := km.keycodeForKeysym(0xff51)
	kcF5, _, _ := km.keycodeForKeysym(0xffc2)
	key := func(kc byte, down bool) {
		typ := byte(xtestKeyRelease)
		if down {
			typ = xtestKeyPress
		}
		if err := c.xtestFakeInput(typ, kc, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	nextKey := func() ptypes.KeyEvent {
		return waitEvent(t, win, "key", func(e ptypes.Event) bool { _, ok := e.(ptypes.KeyEvent); return ok }).(ptypes.KeyEvent)
	}
	key(kcA, true)
	key(kcA, false)
	if k := nextKey(); k.Key != "a" || k.Text != "a" || !k.Down || k.Code != "KeyA" || k.Mods != 0 {
		t.Errorf("a down: %+v", k)
	}
	if k := nextKey(); k.Key != "a" || k.Text != "" || k.Down {
		t.Errorf("a up: %+v", k)
	}
	key(kcShift, true)
	key(kcA, true)
	key(kcA, false)
	key(kcShift, false)
	if k := nextKey(); k.Key != "Shift" || k.Code != "ShiftLeft" || k.Mods != ptypes.ModShift || !k.Down {
		t.Errorf("shift down: %+v", k)
	}
	if k := nextKey(); k.Key != "A" || k.Text != "A" || k.Mods != ptypes.ModShift {
		t.Errorf("A: %+v", k)
	}
	nextKey()
	if k := nextKey(); k.Key != "Shift" || k.Down || k.Mods != 0 {
		t.Errorf("shift up: %+v", k)
	}
	key(kcCtrl, true)
	key(kcA, true)
	key(kcA, false)
	key(kcCtrl, false)
	nextKey()
	if k := nextKey(); k.Key != "a" || k.Text != "" || k.Mods != ptypes.ModCtrl {
		t.Errorf("ctrl+a: %+v", k)
	}
	nextKey()
	nextKey()
	for _, tc := range []struct {
		kc        byte
		key, code string
	}{{kcRet, "Enter", "Enter"}, {kcLeft, "ArrowLeft", "ArrowLeft"}, {kcF5, "F5", "F5"}} {
		key(tc.kc, true)
		key(tc.kc, false)
		if k := nextKey(); k.Key != tc.key || k.Code != tc.code || k.Text != "" {
			t.Errorf("%s: %+v", tc.key, k)
		}
		nextKey()
	}
	// Auto-repeat: hold the key past the server's repeat delay. Repeats
	// must be reported as Down+Repeat with no intermediate releases.
	key(kcA, true)
	time.Sleep(900 * time.Millisecond)
	key(kcA, false)
	if k := nextKey(); !k.Down || k.Repeat {
		t.Errorf("first press: %+v", k)
	}
	repeats := 0
	for {
		k := nextKey()
		if !k.Down {
			break
		}
		if !k.Repeat {
			t.Errorf("non-repeat press while held: %+v", k)
		}
		repeats++
	}
	t.Logf("auto-repeat events while held: %d", repeats)
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

func TestX11ClipboardBetweenWindows(t *testing.T) {
	a, _ := openTest(t, 50, 50)
	b, _ := openTest(t, 50, 50)
	waitExpose(t, a)
	waitExpose(t, b)
	text := "héllo, κόσμε — clipboard ✓"
	if err := a.WriteClipboard(text); err != nil {
		t.Fatal(err)
	}
	// Window a must keep servicing requests: drain its events.
	go func() {
		for range a.Events() {
		}
	}()
	got, err := b.ReadClipboard()
	if err != nil {
		t.Fatal(err)
	}
	if got != text {
		t.Fatalf("got %q want %q", got, text)
	}
	// STRING target (Latin-1 conversion).
	b.clip.rmu.Lock()
	s, err := b.convertSelection(atomString)
	b.clip.rmu.Unlock()
	if err != nil || s != "héllo, ????? ? clipboard ?" {
		t.Errorf("STRING: %q %v", s, err)
	}
	// Ownership moves to b.
	if err := b.WriteClipboard("second"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	a.clip.mu.Lock()
	owned := a.clip.owned
	a.clip.mu.Unlock()
	if owned {
		t.Error("a still thinks it owns the clipboard")
	}
	got, err = a.ReadClipboard()
	go func() {
		for range b.Events() {
		}
	}()
	_ = got
	_ = err
}

func TestX11CursorsTitleResizeClose(t *testing.T) {
	win, el := openTest(t, 120, 90)
	waitExpose(t, win)
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		win.SetCursor(c)
	}
	win.SetCursor(ptypes.CursorPointer)
	win.SetTitle("Ünïcode title ✓")
	// Verify _NET_WM_NAME.
	typ, format, val, _, err := win.c.getProperty(win.id, win.atoms.netWMName, false, 0, 0, 1024)
	if err != nil || typ != win.atoms.utf8String || format != 8 || string(val) != "Ünïcode title ✓" {
		t.Errorf("_NET_WM_NAME: %v %d %q %v", typ, format, val, err)
	}
	_, _, val, _, _ = win.c.getProperty(win.id, atomWMName, false, 0, 0, 1024)
	if string(val) != "\xdcn\xefcode title ?" {
		t.Errorf("WM_NAME: %q", val)
	}

	// Resize via ConfigureWindow (width|height).
	if err := win.c.sendVoid(newReq(opConfigureWindow, 0, 16).u32(win.id).u16(4 | 8).zero(2).u32(200).u32(150)); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, win, "resize", func(e ptypes.Event) bool { r, ok := e.(ptypes.ResizeEvent); return ok && r.W == 200 && r.H == 150 })
	if w, h := win.Size(); w != 200 || h != 150 {
		t.Errorf("size after resize %dx%d", w, h)
	}

	// WM_DELETE_WINDOW from another client.
	other, err := dial(testDisplay(t))
	if err != nil {
		t.Fatal(err)
	}
	defer other.close()
	var ev [32]byte
	ev[0] = evClientMessage
	ev[1] = 32
	le.PutUint32(ev[4:], win.id)
	le.PutUint32(ev[8:], win.atoms.wmProtocols)
	le.PutUint32(ev[12:], win.atoms.wmDeleteWindow)
	if err := other.sendEvent(false, win.id, 0, ev); err != nil {
		t.Fatal(err)
	}
	other.sync()
	waitEvent(t, win, "close", func(e ptypes.Event) bool { _, ok := e.(ptypes.CloseEvent); return ok })

	// An X error (bad window) is logged, not fatal.
	win.c.sendVoid(newReq(opMapWindow, 0, 4).u32(0x1fffffff))
	if err := win.c.sync(); err != nil {
		t.Fatal(err)
	}
	msgs := el.get()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "BadWindow") {
		t.Errorf("expected one BadWindow log, got %v", msgs)
	}
	if err := win.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-win.Events(); ok {
		// drain until closed
		for range win.Events() {
		}
	}
}
