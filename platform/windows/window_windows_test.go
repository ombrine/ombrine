//go:build windows

package windows

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// Integration tests: they create real windows. Run them on Windows or
// under wine (on a private Xvfb display, never the user's), e.g.
//
//	GOOS=windows go test -c -o win.test.exe ./platform/windows
//	Xvfb :91 -nolisten tcp & DISPLAY=:91 wine win.test.exe -test.v

var (
	procSendInput                = user32.NewProc("SendInput")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procSetCursorPos             = user32.NewProc("SetCursorPos")
	procGetCursorInfo            = user32.NewProc("GetCursorInfo")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procSetFocus                 = user32.NewProc("SetFocus")
	procImmSetCompositionStringW = imm32.NewProc("ImmSetCompositionStringW")
)

func openTest(t *testing.T, w, h int) *Window {
	t.Helper()
	win, err := Open("ombrine test ✓", w, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { win.Close() })
	return win
}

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

// collect gathers events of type T for d.
func collect[T ptypes.Event](win *Window, d time.Duration) []T {
	var out []T
	timeout := time.After(d)
	for {
		select {
		case e, ok := <-win.Events():
			if !ok {
				return out
			}
			if v, ok := e.(T); ok {
				out = append(out, v)
			}
		case <-timeout:
			return out
		}
	}
}

func drain(win *Window, d time.Duration) {
	timeout := time.After(d)
	for {
		select {
		case <-win.Events():
		case <-timeout:
			return
		}
	}
}

// readWindow reads the client area back from the window DC.
func readWindow(t *testing.T, hwnd uintptr, w, h int) *image.RGBA {
	t.Helper()
	hdc, _, _ := procGetDC.Call(hwnd)
	if hdc == 0 {
		t.Fatal("GetDC failed")
	}
	defer procReleaseDC.Call(hwnd, hdc)
	mem, _, _ := procCreateCompatibleDC.Call(hdc)
	defer procDeleteDC.Call(mem)
	bi := bitmapInfo{Header: bitmapInfoHeader{BiWidth: int32(w), BiHeight: -int32(h), BiPlanes: 1, BiBitCount: 32}}
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	var p unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&p)), 0, 0)
	if bmp == 0 {
		t.Fatal("CreateDIBSection failed")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	defer procSelectObject.Call(mem, old)
	procBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), hdc, 0, 0, srcCopy)
	procGdiFlush.Call()
	bits := unsafe.Slice((*byte)(p), w*h*4)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(bits); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = bits[i+2], bits[i+1], bits[i], 255
	}
	return img
}

func pattern(w, h int, seed uint8) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x*255/w) ^ seed, uint8(y*255/h) + seed, uint8((x+y)*7) ^ seed, 255})
		}
	}
	return img
}

func comparePixels(t *testing.T, got, want *image.RGBA, r image.Rectangle) {
	t.Helper()
	bad := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			g, w := got.RGBAAt(x, y), want.RGBAAt(x, y)
			if g != w {
				if bad < 5 {
					t.Errorf("pixel (%d,%d) = %v, want %v", x, y, g, w)
				}
				bad++
			}
		}
	}
	if bad > 0 {
		t.Fatalf("%d pixels differ in %v", bad, r)
	}
}

func waitExpose(t *testing.T, win *Window) {
	waitEvent(t, win, "expose", func(e ptypes.Event) bool { _, ok := e.(ptypes.ExposeEvent); return ok })
}

func TestPresentReadback(t *testing.T) {
	win := openTest(t, 240, 160)
	waitExpose(t, win)
	w, h := win.Size()
	if w != 240 || h != 160 {
		var rc rect
		procGetClientRect.Call(win.hwnd, uintptr(unsafe.Pointer(&rc)))
		t.Fatalf("Size = %dx%d, client rect %+v", w, h, rc)
	}
	img := pattern(w, h, 0)
	if err := win.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	comparePixels(t, readWindow(t, win.hwnd, w, h), img, img.Rect)

	// Dirty-rect present: only the rect changes.
	img2 := pattern(w, h, 0x5a)
	dirty := image.Rect(30, 20, 130, 90)
	if err := win.Present(img2, dirty); err != nil {
		t.Fatal(err)
	}
	got := readWindow(t, win.hwnd, w, h)
	comparePixels(t, got, img2, dirty)
	comparePixels(t, got, img, image.Rect(0, 0, w, 20))
	comparePixels(t, got, img, image.Rect(130, 20, w, h))

	// Expose-style repaint from the DIB (no application involvement).
	procInvalidateRect.Call(win.hwnd, 0, 0)
	procUpdateWindow.Call(win.hwnd)
	got = readWindow(t, win.hwnd, w, h)
	comparePixels(t, got, img2, dirty)
	comparePixels(t, got, img, image.Rect(0, 0, w, 20))

	// Out-of-bounds and odd rectangles must not panic.
	if err := win.Present(img, image.Rect(-50, -50, 5000, 5000)); err != nil {
		t.Fatal(err)
	}
	if err := win.Present(image.NewRGBA(image.Rect(10, 10, 20, 20)), image.Rect(0, 0, 100, 100)); err != nil {
		t.Fatal(err)
	}
	if err := win.Present(nil, image.Rect(0, 0, 1, 1)); err == nil {
		t.Fatal("nil image accepted")
	}
}

func TestResize(t *testing.T) {
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	ow, oh := adjustRect(320, 260, winStyle, winExStyle, win.dpi())
	procSetWindowPos.Call(win.hwnd, 0, 0, 0, uintptr(ow), uintptr(oh), swpNoMove|swpNoZOrder|swpNoActivate)
	e := waitEvent(t, win, "resize", func(e ptypes.Event) bool {
		r, ok := e.(ptypes.ResizeEvent)
		return ok && r.W == 320 && r.H == 260
	})
	_ = e
	if w, h := win.Size(); w != 320 || h != 260 {
		t.Fatalf("Size = %dx%d", w, h)
	}
	// The enlarged area was never presented: an expose is requested.
	waitExpose(t, win)
	img := pattern(320, 260, 3)
	win.Present(img, img.Rect)
	comparePixels(t, readWindow(t, win.hwnd, 320, 260), img, img.Rect)
}

func TestTitleAndClose(t *testing.T) {
	win := openTest(t, 120, 80)
	win.SetTitle("héllo ✓ wörld\x00!")
	var buf [256]uint16
	deadline := time.Now().Add(3 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		n, _, _ := procGetWindowTextW.Call(win.hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		got = syscall.UTF16ToString(buf[:n])
		if got == "héllo ✓ wörld!" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got != "héllo ✓ wörld!" {
		t.Fatalf("title = %q", got)
	}
	postMessage(win.hwnd, wmClose, 0, 0)
	waitEvent(t, win, "close", func(e ptypes.Event) bool { _, ok := e.(ptypes.CloseEvent); return ok })
	if err := win.Close(); err != nil {
		t.Fatal(err)
	}
	for range win.Events() {
	}
	if err := win.Present(pattern(10, 10, 0), image.Rect(0, 0, 10, 10)); err != ErrClosed {
		t.Fatalf("Present after Close = %v", err)
	}
	win.SetTitle("after close") // must not block or panic
	win.SetCursor(ptypes.CursorPointer)
	if err := win.Close(); err != nil {
		t.Fatal(err)
	}
}

func wheelWParam(d int) uintptr { return uintptr(uint16(int16(d))) << 16 }

func mkLParam(x, y int) uintptr { return uintptr(uint16(int16(x))) | uintptr(uint16(int16(y)))<<16 }

func TestMousePosted(t *testing.T) {
	// Park the real pointer away from the new window (which opens near
	// the top-left corner) so that real motion does not interleave.
	sw, _, _ := procGetSystemMetrics.Call(0)
	sh, _, _ := procGetSystemMetrics.Call(1)
	procSetCursorPos.Call(sw-1, sh-1)
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	drain(win, 100*time.Millisecond)
	h := win.hwnd
	postMessage(h, wmMouseMove, 0, mkLParam(10, 20))
	postMessage(h, wmMouseMove, 0, mkLParam(10, 20)) // duplicate: dropped
	postMessage(h, wmLButtonDown, mkLButton, mkLParam(11, 21))
	postMessage(h, wmMouseMove, mkLButton, mkLParam(-5, 300)) // dragged outside
	postMessage(h, wmLButtonUp, 0, mkLParam(-5, 300))
	postMessage(h, wmRButtonDown, mkRButton|mkShift, mkLParam(50, 60))
	postMessage(h, wmRButtonUp, mkShift, mkLParam(50, 60))
	postMessage(h, wmXButtonDown, mkXButton1|xbutton1<<16, mkLParam(5, 5))
	postMessage(h, wmXButtonUp, xbutton1<<16, mkLParam(5, 5))
	postMessage(h, wmMButtonDown, mkMButton, mkLParam(7, 8))
	postMessage(h, wmMButtonUp, 0, mkLParam(7, 8))
	evs := collect[ptypes.MouseEvent](win, 700*time.Millisecond)
	type ev struct {
		k     ptypes.MouseKind
		x, y  int
		b, bs int
	}
	want := []ev{
		{ptypes.MouseEnter, 10, 20, 0, 0},
		{ptypes.MouseMove, 10, 20, 0, 0},
		{ptypes.MouseDown, 11, 21, ptypes.ButtonLeft, ptypes.ButtonsLeft},
		{ptypes.MouseMove, -5, 300, 0, ptypes.ButtonsLeft},
		{ptypes.MouseUp, -5, 300, ptypes.ButtonLeft, 0},
		{ptypes.MouseDown, 50, 60, ptypes.ButtonRight, ptypes.ButtonsRight},
		{ptypes.MouseUp, 50, 60, ptypes.ButtonRight, 0},
		{ptypes.MouseDown, 5, 5, ptypes.ButtonBack, ptypes.ButtonsBack},
		{ptypes.MouseUp, 5, 5, ptypes.ButtonBack, 0},
		{ptypes.MouseDown, 7, 8, ptypes.ButtonMiddle, ptypes.ButtonsMiddle},
		{ptypes.MouseUp, 7, 8, ptypes.ButtonMiddle, 0},
	}
	var got []ev
	if len(evs) == 0 || evs[0].Kind != ptypes.MouseEnter {
		t.Errorf("first event is not an enter: %+v", evs)
	}
	for i, e := range evs {
		// With the real pointer outside the window, Windows reports a
		// leave right after TrackMouseEvent; the next synthetic message
		// then re-enters. Only the first enter is checked.
		if e.Kind == ptypes.MouseLeave || (e.Kind == ptypes.MouseEnter && i > 0) {
			continue
		}
		got = append(got, ev{e.Kind, e.X, e.Y, e.Button, e.Buttons})
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("mouse events:\n got %v\nwant %v", got, want)
	}
	for _, e := range evs {
		if e.Kind == ptypes.MouseDown && e.Button == ptypes.ButtonRight && !e.Mods.Shift() {
			// MK_SHIFT is in wParam but mods come from the thread key state:
			// posted messages do not change it, so only check no panic.
			_ = e
		}
	}

	// Wheel: lParam carries screen coordinates.
	pt := point{30, 40}
	procClientToScreen.Call(h, uintptr(unsafe.Pointer(&pt)))
	postMessage(h, wmMouseWheel, wheelWParam(-120), mkLParam(int(pt.X), int(pt.Y)))
	postMessage(h, wmMouseHWheel, wheelWParam(60), mkLParam(int(pt.X), int(pt.Y)))
	wh := collect[ptypes.WheelEvent](win, 500*time.Millisecond)
	// Pending wheel events at the same position are coalesced (deltas
	// summed), so the two may arrive as one event.
	var dx, dy float64
	for _, e := range wh {
		if e.X != 30 || e.Y != 40 || e.DeltaMode != ptypes.DeltaPixel {
			t.Fatalf("wheel event: %+v", e)
		}
		dx += e.DX
		dy += e.DY
	}
	if len(wh) == 0 || dy <= 0 || dx <= 0 {
		t.Fatalf("wheel events: %+v", wh)
	}
	t.Logf("wheel: notch down DY=%v, half notch right DX=%v (scale %v)", dy, dx, win.ScaleFactor())
}

func keyLParam(sc uint16, ext, up, repeat bool) uintptr {
	lp := uintptr(1) | uintptr(sc&0xFF)<<16
	if ext {
		lp |= 1 << 24
	}
	if repeat || up {
		lp |= 1 << 30
	}
	if up {
		lp |= 1 << 31
	}
	return lp
}

func TestKeyboardPosted(t *testing.T) {
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	drain(win, 100*time.Millisecond)
	h := win.hwnd
	// Post one message at a time (as real input arrives) so that the
	// characters TranslateMessage generates follow their key-down.
	type pm struct {
		msg    uint32
		wp, lp uintptr
	}
	var evs []ptypes.KeyEvent
	for _, m := range []pm{
		{wmKeyDown, 'A', keyLParam(0x1E, false, false, false)},
		{wmKeyDown, 'A', keyLParam(0x1E, false, false, true)},
		{wmKeyUp, 'A', keyLParam(0x1E, false, true, false)},
		{wmKeyDown, vkReturn, keyLParam(0x1C, false, false, false)},
		{wmKeyUp, vkReturn, keyLParam(0x1C, false, true, false)},
		{wmKeyDown, 0x25, keyLParam(0x4B, true, false, false)},     // ArrowLeft
		{wmKeyDown, vkReturn, keyLParam(0x1C, true, false, false)}, // NumpadEnter
		{wmKeyDown, '1', keyLParam(0x02, false, false, false)},
		{wmKeyDown, vkSpace, keyLParam(0x39, false, false, false)},
		{wmKeyDown, 0x70, keyLParam(0x3B, false, false, false)}, // F1
		{wmChar, 0xD83D, 0}, // orphan surrogate pair
		{wmChar, 0xDE00, 0},
		{wmUniChar, 0x1F600, 0},
	} {
		postMessage(h, m.msg, m.wp, m.lp)
		evs = append(evs, collect[ptypes.KeyEvent](win, 80*time.Millisecond)...)
	}
	type kv struct {
		Key, Code, Text string
		Down, Repeat    bool
	}
	want := []kv{
		{"a", "KeyA", "a", true, false},
		{"a", "KeyA", "a", true, true},
		{"a", "KeyA", "", false, false},
		{"Enter", "Enter", "", true, false},
		{"Enter", "Enter", "", false, false},
		{"ArrowLeft", "ArrowLeft", "", true, false},
		{"Enter", "NumpadEnter", "", true, false},
		{"1", "Digit1", "1", true, false},
		{" ", "Space", " ", true, false},
		{"F1", "F1", "", true, false},
		{"😀", "", "😀", true, false},
		{"😀", "", "", false, false},
		{"😀", "", "😀", true, false},
		{"😀", "", "", false, false},
	}
	var got []kv
	for _, e := range evs {
		got = append(got, kv{e.Key, e.Code, e.Text, e.Down, e.Repeat})
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("key events:\n got %+v\nwant %+v", got, want)
	}
}

// --- SendInput (real input path, needs the window in the foreground) ---

type keybdInput struct {
	Vk, Scan    uint16
	Flags, Time uint32
	Extra       uintptr
	_           [8]byte
}

type kbInput struct {
	Type uint32
	Ki   keybdInput
}

type mouseInput struct {
	Dx, Dy                 int32
	MouseData, Flags, Time uint32
	Extra                  uintptr
}

type msInput struct {
	Type uint32
	Mi   mouseInput
}

const (
	inputMouse          = 0
	inputKeyboard       = 1
	keyeventfKeyUp      = 0x0002
	keyeventfUnicode    = 0x0004
	keyeventfScancode   = 0x0008
	mouseeventfMove     = 0x0001
	mouseeventfLeftDown = 0x0002
	mouseeventfLeftUp   = 0x0004
	mouseeventfWheel    = 0x0800
)

func sendKeys(in []kbInput) uintptr {
	if len(in) == 0 {
		return 0
	}
	r, _, _ := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	return r
}

func sendMouse(in []msInput) uintptr {
	r, _, _ := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	return r
}

func foreground(t *testing.T, win *Window) {
	t.Helper()
	for i := 0; i < 50; i++ {
		procSetForegroundWindow.Call(win.hwnd)
		procBringWindowToTop.Call(win.hwnd)
		if fg, _, _ := procGetForegroundWindow.Call(); fg == win.hwnd {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Skip("cannot bring the test window to the foreground (SendInput would go elsewhere)")
}

func TestSendInputKeyboard(t *testing.T) {
	if unsafe.Sizeof(kbInput{}) != unsafe.Sizeof(msInput{}) {
		t.Fatalf("INPUT size mismatch %d %d", unsafe.Sizeof(kbInput{}), unsafe.Sizeof(msInput{}))
	}
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	foreground(t, win)
	drain(win, 200*time.Millisecond)
	n := sendKeys([]kbInput{
		{Type: inputKeyboard, Ki: keybdInput{Vk: vkShift, Scan: 0x2A}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: 'B', Scan: 0x30}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: 'B', Scan: 0x30, Flags: keyeventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: vkShift, Scan: 0x2A, Flags: keyeventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: vkControl, Scan: 0x1D}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: 'C', Scan: 0x2E}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: 'C', Scan: 0x2E, Flags: keyeventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{Vk: vkControl, Scan: 0x1D, Flags: keyeventfKeyUp}},
		// Unicode input, including a surrogate pair.
		{Type: inputKeyboard, Ki: keybdInput{Scan: 'é', Flags: keyeventfUnicode}},
		{Type: inputKeyboard, Ki: keybdInput{Scan: 'é', Flags: keyeventfUnicode | keyeventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{Scan: 0xD83D, Flags: keyeventfUnicode}},
		{Type: inputKeyboard, Ki: keybdInput{Scan: 0xD83D, Flags: keyeventfUnicode | keyeventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{Scan: 0xDE80, Flags: keyeventfUnicode}},
		{Type: inputKeyboard, Ki: keybdInput{Scan: 0xDE80, Flags: keyeventfUnicode | keyeventfKeyUp}},
	})
	if n == 0 {
		t.Skip("SendInput refused")
	}
	evs := collect[ptypes.KeyEvent](win, time.Second)
	var log []string
	var text string
	var sawShiftB, sawCtrlC bool
	for _, e := range evs {
		log = append(log, fmt.Sprintf("%v %q %q %q %v", e.Down, e.Key, e.Code, e.Text, e.Mods))
		text += e.Text
		if e.Down && e.Key == "B" && e.Code == "KeyB" && e.Mods.Shift() && e.Text == "B" {
			sawShiftB = true
		}
		if e.Down && e.Code == "KeyC" && e.Key == "c" && e.Mods.Ctrl() && e.Text == "" {
			sawCtrlC = true
		}
	}
	t.Logf("events:\n%s", joinLines(log))
	if !sawShiftB || !sawCtrlC {
		t.Errorf("missing Shift+B (%v) or Ctrl+C (%v)", sawShiftB, sawCtrlC)
	}
	if text != "Bé🚀" {
		t.Errorf("text = %q, want %q", text, "Bé🚀")
	}
}

func joinLines(s []string) string {
	out := ""
	for _, l := range s {
		out += "  " + l + "\n"
	}
	return out
}

func TestSendInputMouseAndCursor(t *testing.T) {
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	foreground(t, win)
	pt := point{100, 75}
	procClientToScreen.Call(win.hwnd, uintptr(unsafe.Pointer(&pt)))
	procSetCursorPos.Call(uintptr(pt.X), uintptr(pt.Y))
	win.SetCursor(ptypes.CursorPointer)
	waitEvent(t, win, "enter", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseEnter
	})
	sendMouse([]msInput{
		{Type: inputMouse, Mi: mouseInput{Flags: mouseeventfLeftDown}},
		{Type: inputMouse, Mi: mouseInput{Flags: mouseeventfLeftUp}},
		{Type: inputMouse, Mi: mouseInput{Flags: mouseeventfWheel, MouseData: uint32(0xFFFFFFFF - 59)}}, // -60: half notch
	})
	e := waitEvent(t, win, "down", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown
	}).(ptypes.MouseEvent)
	if e.X != 100 || e.Y != 75 || e.Button != ptypes.ButtonLeft {
		t.Errorf("down = %+v", e)
	}
	wh := waitEvent(t, win, "wheel", func(e ptypes.Event) bool { _, ok := e.(ptypes.WheelEvent); return ok }).(ptypes.WheelEvent)
	if wh.DY <= 0 || wh.X != 100 || wh.Y != 75 {
		t.Errorf("wheel = %+v", wh)
	}
	t.Logf("half-notch wheel DY = %v", wh.DY)

	// The pointer cursor should be showing.
	type cursorInfo struct {
		CbSize, Flags uint32
		HCursor       uintptr
		Pt            point
	}
	time.Sleep(100 * time.Millisecond)
	hand, _, _ := procLoadCursorW.Call(0, idcHand)
	ci := cursorInfo{}
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r != 0 {
		if ci.HCursor != hand {
			t.Errorf("cursor = %#x, want hand %#x", ci.HCursor, hand)
		}
	} else {
		t.Log("GetCursorInfo unavailable")
	}
}

func TestClipboard(t *testing.T) {
	win := openTest(t, 100, 80)
	for _, s := range []string{"héllo\nwörld 😀\n", "", "x\x00y", string(make([]byte, 0))} {
		if err := win.WriteClipboard(s); err != nil {
			t.Fatal(err)
		}
		got, err := win.ReadClipboard()
		if err != nil {
			t.Fatal(err)
		}
		want := s
		if s == "x\x00y" {
			want = "xy"
		}
		if got != want {
			t.Fatalf("clipboard = %q, want %q", got, want)
		}
	}
	// Concurrent use from several goroutines must be safe.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				win.WriteClipboard(fmt.Sprint(i, j))
				win.ReadClipboard()
			}
		}(i)
	}
	wg.Wait()
}

func TestIMEComposition(t *testing.T) {
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	win.SetTextInputRect(image.Rect(20, 30, 21, 50))
	drain(win, 100*time.Millisecond)
	h := win.hwnd
	set := func(f *imeFake) { win.call(func() { win.imeFake = f }) }
	set(&imeFake{comp: []uint16{'n', 'i'}, cursor: 2})
	sendMessage(h, wmIMEStartComposition, 0, 0)
	sendMessage(h, wmIMEComposition, 0, gcsCompStr|gcsCursorPos)
	set(&imeFake{comp: []uint16{0x4F60}, cursor: 1})
	sendMessage(h, wmIMEComposition, 0, gcsCompStr|gcsCursorPos)
	set(&imeFake{result: []uint16{0x4F60, 0x597D}})
	sendMessage(h, wmIMEComposition, 0, gcsResultStr)
	sendMessage(h, wmIMEEndComposition, 0, 0)
	sendMessage(h, wmIMEChar, 0x4F60, 0) // must be swallowed (already delivered)
	set(nil)
	var got []string
	timeout := time.After(700 * time.Millisecond)
loop:
	for {
		select {
		case e := <-win.Events():
			switch e := e.(type) {
			case ptypes.CompositionEvent:
				got = append(got, fmt.Sprintf("comp %v %q %d", e.Kind, e.Text, e.Cursor))
			case ptypes.KeyEvent:
				got = append(got, fmt.Sprintf("key %v %q %q", e.Down, e.Key, e.Text))
			}
		case <-timeout:
			break loop
		}
	}
	want := []string{
		`comp start "" 0`,
		`comp update "ni" 2`,
		`comp update "你" 3`,
		`comp end "" 0`,
		`key true "你好" "你好"`,
		`key false "你好" ""`,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("IME events:\n got %q\nwant %q", got, want)
	}
}

// TestIMEReal drives the real IMM32 path with ImmSetCompositionStringW
// when the installed IME supports it (skipped otherwise).
func TestIMEReal(t *testing.T) {
	if procImmSetCompositionStringW.Find() != nil {
		t.Skip("no ImmSetCompositionStringW")
	}
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	foreground(t, win)
	drain(win, 100*time.Millisecond)
	str := []uint16{'k', 'a', 0}
	var ok uintptr
	win.call(func() {
		himc, _, _ := procImmGetContext.Call(win.hwnd)
		if himc == 0 {
			return
		}
		defer procImmReleaseContext.Call(win.hwnd, himc)
		const scsSetStr = gcsCompReadStr | gcsCompStr
		ok, _, _ = procImmSetCompositionStringW.Call(himc, scsSetStr, uintptr(unsafe.Pointer(&str[0])), 4, 0, 0)
		if ok != 0 {
			procImmNotifyIME.Call(himc, niCompositionStr, cpsComplete, 0)
		}
	})
	if ok == 0 {
		t.Skip("IME does not accept ImmSetCompositionStringW")
	}
	var log []string
	timeout := time.After(time.Second)
loop:
	for {
		select {
		case e := <-win.Events():
			switch e := e.(type) {
			case ptypes.CompositionEvent:
				log = append(log, fmt.Sprintf("comp %v %q", e.Kind, e.Text))
			case ptypes.KeyEvent:
				log = append(log, fmt.Sprintf("key %v %q %q", e.Down, e.Key, e.Text))
			}
		case <-timeout:
			break loop
		}
	}
	t.Logf("real IME events: %q", log)
	if len(log) == 0 {
		t.Skip("IME produced no messages")
	}
}

func TestPanicRecovery(t *testing.T) {
	win := openTest(t, 100, 80)
	postMessage(win.hwnd, wmAppPanic, 0, 0)
	if err := win.call(func() {}); err != nil {
		t.Fatal(err)
	}
	if win.panics.Load() != 1 {
		t.Fatalf("panics = %d", win.panics.Load())
	}
	if err := win.call(func() { panic("in queued func") }); err != nil {
		t.Fatal(err)
	}
	win.SetTitle("still alive")
	if err := win.call(func() {}); err != nil {
		t.Fatal(err)
	}
	if win.panics.Load() != 2 {
		t.Fatalf("panics = %d", win.panics.Load())
	}
}

func TestFullscreenIconDPI(t *testing.T) {
	win := openTest(t, 200, 150)
	waitExpose(t, win)
	if big := sendMessage(win.hwnd, wmGetIcon, iconBig, 0); big == 0 {
		t.Error("no default big icon")
	}
	icon := image.NewNRGBA(image.Rect(0, 0, 48, 48))
	for i := range icon.Pix {
		icon.Pix[i] = 0xC0
	}
	old := sendMessage(win.hwnd, wmGetIcon, iconSmall, 0)
	if err := win.SetIcon(icon); err != nil {
		t.Fatal(err)
	}
	if nw := sendMessage(win.hwnd, wmGetIcon, iconSmall, 0); nw == 0 || nw == old {
		t.Errorf("icon not replaced: %#x -> %#x", old, nw)
	}
	if err := win.SetIcon(image.NewRGBA(image.Rect(0, 0, 0, 0))); err == nil {
		t.Error("empty icon accepted")
	}

	mw, _, _ := procGetSystemMetrics.Call(0) // SM_CXSCREEN
	mh, _, _ := procGetSystemMetrics.Call(1)
	if err := win.SetFullscreen(true); err != nil {
		t.Fatal(err)
	}
	if !win.IsFullscreen() {
		t.Fatal("not fullscreen")
	}
	waitEvent(t, win, "fullscreen resize", func(e ptypes.Event) bool {
		r, ok := e.(ptypes.ResizeEvent)
		return ok && r.W == int(mw) && r.H == int(mh)
	})
	if err := win.SetFullscreen(false); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, win, "restore resize", func(e ptypes.Event) bool {
		r, ok := e.(ptypes.ResizeEvent)
		return ok && r.W == 200 && r.H == 150
	})

	s0 := win.ScaleFactor()
	t.Logf("scale factor %v (dpi %d)", s0, win.dpi())
	if os.Getenv("BROWSER_SCALE") == "" {
		var wr rect
		procGetWindowRect.Call(win.hwnd, uintptr(unsafe.Pointer(&wr)))
		nr := rect{wr.Left, wr.Top, wr.Left + 400, wr.Top + 300}
		dpi, want := uintptr(144), 1.5
		if s0 == 1.5 {
			dpi, want = 192, 2
		}
		sendMessage(win.hwnd, wmDPIChanged, dpi|dpi<<16, uintptr(unsafe.Pointer(&nr)))
		e := waitEvent(t, win, "scale", func(e ptypes.Event) bool { _, ok := e.(ptypes.ScaleEvent); return ok })
		if e.(ptypes.ScaleEvent).Scale != want || win.ScaleFactor() != want {
			t.Fatalf("scale event %+v", e)
		}
		waitEvent(t, win, "resize after dpi change", func(e ptypes.Event) bool { _, ok := e.(ptypes.ResizeEvent); return ok })
	}
}

// TestConcurrentStress hammers the API from several goroutines while
// the window is resized, checking for deadlocks and panics.
func TestConcurrentStress(t *testing.T) {
	win := openTest(t, 200, 150)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			img := pattern(400, 300, uint8(i))
			for j := 0; ; j++ {
				select {
				case <-stop:
					return
				default:
				}
				win.Present(img, image.Rect(j%50, j%40, 200+j%100, 150+j%80))
				win.SetTitle(fmt.Sprint("stress ", i, j))
				win.SetCursor(ptypes.Cursor(j % ptypes.NumCursors))
				win.SetTextInputRect(image.Rect(j%100, 10, j%100+1, 30))
				win.Size()
			}
		}(i)
	}
	go func() {
		for range win.Events() { // keep reading
		}
	}()
	for k := 0; k < 30; k++ {
		ow, oh := adjustRect(150+k*7, 100+k*5, winStyle, winExStyle, 96)
		procSetWindowPos.Call(win.hwnd, 0, 0, 0, uintptr(ow), uintptr(oh), swpNoMove|swpNoZOrder|swpNoActivate)
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock: workers did not stop")
	}
	if n := win.panics.Load(); n != 0 {
		t.Fatalf("%d panics: %v", n, win.lastPanic.Load())
	}
	if err := win.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMultipleWindows(t *testing.T) {
	a := openTest(t, 120, 90)
	b := openTest(t, 130, 100)
	waitExpose(t, a)
	waitExpose(t, b)
	ia, ib := pattern(120, 90, 1), pattern(130, 100, 2)
	a.Present(ia, ia.Rect)
	b.Present(ib, ib.Rect)
	comparePixels(t, readWindow(t, a.hwnd, 120, 90), ia, ia.Rect)
	comparePixels(t, readWindow(t, b.hwnd, 130, 100), ib, ib.Rect)
	a.Close()
	b.Present(ia, image.Rect(0, 0, 50, 50))
	comparePixels(t, readWindow(t, b.hwnd, 130, 100), ia, image.Rect(0, 0, 50, 50))
}

// TestManualEventLog opens a window and logs every event for
// $BROWSER_WIN_MANUAL seconds (skipped when unset). Used to drive a real
// IME or other input by hand (or with remote input) and inspect the
// resulting event stream. $BROWSER_WIN_INLINE=1 selects inline preedit.
func TestManualEventLog(t *testing.T) {
	secs := os.Getenv("BROWSER_WIN_MANUAL")
	if secs == "" {
		t.Skip("BROWSER_WIN_MANUAL not set")
	}
	d, err := time.ParseDuration(secs + "s")
	if err != nil {
		t.Fatal(err)
	}
	win := openTest(t, 500, 300)
	win.SetPreeditInline(os.Getenv("BROWSER_WIN_INLINE") == "1")
	win.SetTextInputRect(image.Rect(40, 60, 42, 84))
	if os.Getenv("BROWSER_WIN_IME") == "ja" {
		// Activate the Japanese keyboard (Microsoft IME) for this thread
		// and open it in Hiragana mode.
		loadKL := user32.NewProc("LoadKeyboardLayoutW")
		activateKL := user32.NewProc("ActivateKeyboardLayout")
		setOpen := imm32.NewProc("ImmSetOpenStatus")
		setConv := imm32.NewProc("ImmSetConversionStatus")
		win.call(func() {
			id, _ := syscall.UTF16PtrFromString("00000411")
			hkl, _, _ := loadKL.Call(uintptr(unsafe.Pointer(id)), 1 /* KLF_ACTIVATE */)
			activateKL.Call(hkl, 0)
			himc, _, _ := procImmGetContext.Call(win.hwnd)
			if himc != 0 {
				setOpen.Call(himc, 1)
				setConv.Call(himc, 1|8 /* IME_CMODE_NATIVE|IME_CMODE_FULLSHAPE */, 0)
				procImmReleaseContext.Call(win.hwnd, himc)
			}
			fmt.Printf("activated HKL %#x, himc %#x\n", hkl, himc)
		})
	}
	img := pattern(500, 300, 0)
	timeout := time.After(d)
	for {
		select {
		case e, ok := <-win.Events():
			if !ok {
				return
			}
			switch e := e.(type) {
			case ptypes.ExposeEvent, ptypes.ResizeEvent:
				w, h := win.Size()
				if img.Rect.Dx() != w || img.Rect.Dy() != h {
					img = pattern(w, h, 0)
				}
				win.Present(img, img.Rect)
			case ptypes.MouseEvent:
				if e.Kind == ptypes.MouseMove {
					continue
				}
			}
			fmt.Printf("%T %+v\n", e, e)
		case <-timeout:
			return
		}
	}
}

// TestManualEditControl is a control experiment for IME debugging: it
// hosts a standard EDIT control (which supports IMEs natively) for
// $BROWSER_WIN_MANUAL_EDIT seconds with the Japanese IME activated, then
// prints its text.
func TestManualEditControl(t *testing.T) {
	secs := os.Getenv("BROWSER_WIN_MANUAL_EDIT")
	if secs == "" {
		t.Skip("BROWSER_WIN_MANUAL_EDIT not set")
	}
	d, _ := time.ParseDuration(secs + "s")
	done := make(chan string)
	go func() {
		runtime.LockOSThread()
		procCoInitializeEx.Call(0, coinitApartmentThreaded)
		cls, _ := syscall.UTF16PtrFromString("EDIT")
		title, _ := syscall.UTF16PtrFromString("edit control")
		hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)),
			wsOverlappedWindow|wsVisible|0x4 /* ES_MULTILINE */, 100, 100, 500, 300, 0, 0, 0, 0)
		loadKL := user32.NewProc("LoadKeyboardLayoutW")
		id, _ := syscall.UTF16PtrFromString("00000411")
		hkl, _, _ := loadKL.Call(uintptr(unsafe.Pointer(id)), 1)
		user32.NewProc("ActivateKeyboardLayout").Call(hkl, 0)
		procSetForegroundWindow.Call(hwnd)
		end := time.Now().Add(d)
		var m msgT
		for time.Now().Before(end) {
			if r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
				continue
			}
			time.Sleep(5 * time.Millisecond)
		}
		var buf [512]uint16
		n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), 512)
		procDestroyWindow.Call(hwnd)
		done <- syscall.UTF16ToString(buf[:n])
	}()
	fmt.Printf("edit text: %q\n", <-done)
}
