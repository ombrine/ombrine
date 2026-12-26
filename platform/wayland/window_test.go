//go:build linux

package wayland

import (
	"image"
	"image/color"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/compose"
	"browser/platform/internal/ptypes"
	"browser/platform/internal/xkb"
)

func init() {
	if os.Getenv("BROWSER_WAYLAND_VERBOSE") == "" {
		os.Setenv("BROWSER_WAYLAND_QUIET", "1")
	}
}

func openFake(t *testing.T, s *fakeServer, w, h int) *Window {
	t.Helper()
	win, err := OpenDisplay(s.path, "Test ✓", w, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { win.Close() })
	return win
}

func waitEvent(t *testing.T, win *Window, what string, pred func(ptypes.Event) bool) ptypes.Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-win.Events():
			if !ok {
				t.Fatalf("events closed waiting for %s", what)
			}
			if pred(e) {
				return e
			}
		case <-deadline:
			t.Fatalf("timeout waiting for %s", what)
		}
	}
}

func waitSnapshot(t *testing.T, s *fakeServer, pred func(*image.RGBA) bool) *image.RGBA {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case img := <-s.snapshots:
			if pred(img) {
				return img
			}
		case <-deadline:
			t.Fatal("timeout waiting for a committed frame")
			return nil
		}
	}
}

func pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), uint8(x ^ y), 255})
		}
	}
	return img
}

func sameRGB(a, b *image.RGBA, r image.Rectangle) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			pa, pb := a.RGBAAt(x, y), b.RGBAAt(x, y)
			if pa.R != pb.R || pa.G != pb.G || pa.B != pb.B {
				return false
			}
		}
	}
	return true
}

func TestFakeOpenPresent(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 64, 48)
	s.waitReq(t, "xdg_toplevel.set_title", func(r fakeReq) bool { return r.args[0].s == "Test ✓" })
	s.waitReq(t, "xdg_toplevel.set_app_id", func(r fakeReq) bool { return r.args[0].s == AppID })
	s.waitReq(t, "zxdg_toplevel_decoration_v1.set_mode", func(r fakeReq) bool { return r.args[0].u == decorationModeServerSide })
	if w, h := win.Size(); w != 64 || h != 48 {
		t.Fatalf("size %dx%d", w, h)
	}
	if win.ScaleFactor() != 1 {
		t.Fatalf("scale %v", win.ScaleFactor())
	}
	// The initial blank frame.
	waitSnapshot(t, s, func(img *image.RGBA) bool { return img.RGBAAt(5, 5) == color.RGBA{255, 255, 255, 255} })
	p := pattern(64, 48)
	if err := win.Present(p, p.Rect); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, s, func(img *image.RGBA) bool { return img.Rect.Dx() == 64 && sameRGB(img, p, p.Rect) })
	// Partial updates with double buffering: the other buffer must catch
	// up with every earlier change.
	q := pattern(64, 48)
	for i := 0; i < 6; i++ {
		r := image.Rect(i*8, i*6, i*8+10, i*6+10)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				q.SetRGBA(x, y, color.RGBA{uint8(i * 40), 0, 200, 255})
			}
		}
		if err := win.Present(q, r); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitSnapshot(t, s, func(img *image.RGBA) bool { return sameRGB(img, q, q.Rect) })
	win.SetTitle("second")
	s.waitReq(t, "xdg_toplevel.set_title", func(r fakeReq) bool { return r.args[0].s == "second" })
	win.SetTitle(strings.Repeat("é", 5000))
	s.waitReq(t, "xdg_toplevel.set_title", func(r fakeReq) bool { return len(r.args[0].s) <= 1024 })
}

func TestFakeConfigureResizeClose(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 100, 80)
	tl, xs := s.tl(), s.xs()
	s.configure(tl, xs, 300, 200, []uint32{4})
	waitEvent(t, win, "resize", func(e ptypes.Event) bool { r, ok := e.(ptypes.ResizeEvent); return ok && r.W == 300 && r.H == 200 })
	s.waitReq(t, "xdg_surface.ack_configure", nil)
	p := pattern(300, 200)
	win.Present(p, p.Rect)
	waitSnapshot(t, s, func(img *image.RGBA) bool { return img.Rect.Dx() == 300 && sameRGB(img, p, p.Rect) })
	// Fullscreen request and state.
	if err := win.SetFullscreen(true); err != nil {
		t.Fatal(err)
	}
	s.waitReq(t, "xdg_toplevel.set_fullscreen", nil)
	s.configure(tl, xs, 640, 480, []uint32{toplevelStateFullscreen, 4})
	waitEvent(t, win, "fullscreen resize", func(e ptypes.Event) bool { r, ok := e.(ptypes.ResizeEvent); return ok && r.W == 640 })
	if !win.IsFullscreen() {
		t.Fatal("not fullscreen")
	}
	win.SetFullscreen(false)
	s.waitReq(t, "xdg_toplevel.unset_fullscreen", nil)
	// A hostile size is clamped.
	s.configure(tl, xs, 1<<30, 1<<30, nil)
	waitEvent(t, win, "clamped resize", func(e ptypes.Event) bool {
		r, ok := e.(ptypes.ResizeEvent)
		return ok && r.W <= maxBufferDim && r.H <= maxBufferDim && r.W*r.H <= maxBufferPixels
	})
	s.send(newMsg(tl, 1)) // close
	waitEvent(t, win, "close", func(e ptypes.Event) bool { _, ok := e.(ptypes.CloseEvent); return ok })
	win.Close()
	for range win.Events() {
	}
}

func TestFakeFramePacing(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 40, 30)
	waitSnapshot(t, s, func(*image.RGBA) bool { return true })
	s.mu.Lock()
	s.holdFrames = true
	s.mu.Unlock()
	// The blank frame's callback was answered; this present commits and
	// its callback is held, so the next ones are deferred and coalesced.
	p := pattern(40, 30)
	win.Present(p, p.Rect)
	waitSnapshot(t, s, func(*image.RGBA) bool { return true })
	for i := 0; i < 5; i++ {
		p.SetRGBA(i, 0, color.RGBA{1, 2, 3, 255})
		win.Present(p, image.Rect(i, 0, i+1, 1))
	}
	select {
	case <-s.snapshots:
		t.Fatal("commit while a frame callback was pending")
	case <-time.After(100 * time.Millisecond):
	}
	s.mu.Lock()
	s.holdFrames = false
	s.mu.Unlock()
	s.releaseFrames()
	waitSnapshot(t, s, func(img *image.RGBA) bool { return sameRGB(img, p, p.Rect) })
	select {
	case <-s.snapshots:
		t.Fatal("deferred presents were not coalesced into one commit")
	case <-time.After(100 * time.Millisecond):
	}
	// A compositor that never releases buffers: at most 3 are allocated.
	s.mu.Lock()
	s.holdFrames = false
	s.mu.Unlock()
	s.setOnRequest(func(r fakeReq) bool { return false })
	for i := 0; i < 20; i++ {
		win.Present(p, p.Rect)
	}
	win.mu.Lock()
	n := len(win.bufs)
	win.mu.Unlock()
	if n > 3 {
		t.Fatalf("%d buffers allocated", n)
	}
}

func TestFakeScale(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 100, 50)
	out := s.object("wl_output")
	surf := s.surf()
	s.send(newMsg(out, 3).i32(2))
	s.send(newMsg(out, 2))
	s.send(newMsg(surf, 0).u32(out)) // enter
	waitEvent(t, win, "scale", func(e ptypes.Event) bool { se, ok := e.(ptypes.ScaleEvent); return ok && se.Scale == 2 })
	waitEvent(t, win, "resize", func(e ptypes.Event) bool { r, ok := e.(ptypes.ResizeEvent); return ok && r.W == 200 && r.H == 100 })
	p := pattern(200, 100)
	win.Present(p, p.Rect)
	s.waitReq(t, "wl_surface.set_buffer_scale", func(r fakeReq) bool { return r.args[0].i() == 2 })
	waitSnapshot(t, s, func(img *image.RGBA) bool { return img.Rect.Dx() == 200 })
	// Pointer coordinates are converted to device pixels.
	ptr := s.object("wl_pointer")
	s.send(newMsg(ptr, 0).u32(s.nextSerial()).u32(surf).fixed(10.5).fixed(20))
	waitEvent(t, win, "enter", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseEnter && m.X == 21 && m.Y == 40
	})
	// preferred_buffer_scale overrides output scales.
	s.send(newMsg(surf, 2).i32(3))
	waitEvent(t, win, "scale 3", func(e ptypes.Event) bool { se, ok := e.(ptypes.ScaleEvent); return ok && se.Scale == 3 })
	if w, h := win.Size(); w != 300 || h != 150 {
		t.Fatalf("size %dx%d", w, h)
	}
}

func TestFakeFractionalScale(t *testing.T) {
	g := append(defaultGlobals(), fakeGlobal{20, "wp_viewporter", 1}, fakeGlobal{21, "wp_fractional_scale_manager_v1", 1})
	s := newFakeServer(t, g)
	win := openFake(t, s, 100, 60)
	frac := s.object("wp_fractional_scale_v1")
	if frac == 0 {
		t.Fatal("no fractional scale object")
	}
	s.send(newMsg(frac, 0).u32(180)) // 1.5
	waitEvent(t, win, "scale", func(e ptypes.Event) bool { se, ok := e.(ptypes.ScaleEvent); return ok && se.Scale == 1.5 })
	if w, h := win.Size(); w != 150 || h != 90 {
		t.Fatalf("size %dx%d", w, h)
	}
	p := pattern(150, 90)
	win.Present(p, p.Rect)
	s.waitReq(t, "wp_viewport.set_destination", func(r fakeReq) bool { return r.args[0].i() == 100 && r.args[1].i() == 60 })
	waitSnapshot(t, s, func(img *image.RGBA) bool { return img.Rect.Dx() == 150 && img.Rect.Dy() == 90 })
	// Out-of-range values are ignored.
	s.send(newMsg(frac, 0).u32(0))
	s.send(newMsg(frac, 0).u32(1 << 30))
	time.Sleep(50 * time.Millisecond)
	if win.ScaleFactor() != 1.5 {
		t.Fatalf("scale %v", win.ScaleFactor())
	}
}

func loadKeymap(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../internal/xkb/testdata/" + name)
	if err != nil {
		t.Skip("keymap fixture missing:", err)
	}
	return b
}

func keyEvent(t *testing.T, win *Window, down bool) ptypes.KeyEvent {
	t.Helper()
	e := waitEvent(t, win, "key", func(e ptypes.Event) bool { k, ok := e.(ptypes.KeyEvent); return ok && k.Down == down })
	return e.(ptypes.KeyEvent)
}

func TestFakeKeyboard(t *testing.T) {
	s := newFakeServer(t, nil)
	s.setKeymap(append(loadKeymap(t, "us.xkb"), 0)) // NUL-terminated as from xkbcommon
	km, err := xkb.Parse(s.keymapBytes())
	if err != nil {
		t.Fatal(err)
	}
	win := openFake(t, s, 50, 50)
	kb := s.object("wl_keyboard")
	surf := s.surf()
	s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(surf).array(nil))
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { f, ok := e.(ptypes.FocusEvent); return ok && f.Focused })
	key := func(code uint32, down bool) {
		st := uint32(0)
		if down {
			st = 1
		}
		s.send(newMsg(kb, 3).u32(s.nextSerial()).u32(0).u32(code).u32(st))
	}
	key(30, true) // KEY_A
	k := keyEvent(t, win, true)
	if k.Key != "a" || k.Text != "a" || k.Code != "KeyA" || k.Keycode != 38 {
		t.Fatalf("a: %+v", k)
	}
	key(30, false)
	if k := keyEvent(t, win, false); k.Key != "a" || k.Text != "" {
		t.Fatalf("a up: %+v", k)
	}
	shift := km.ModMask("Shift")
	s.send(newMsg(kb, 4).u32(s.nextSerial()).u32(shift).u32(0).u32(0).u32(0))
	key(30, true)
	if k := keyEvent(t, win, true); k.Key != "A" || k.Text != "A" || k.Mods&ptypes.ModShift == 0 {
		t.Fatalf("A: %+v", k)
	}
	key(30, false)
	keyEvent(t, win, false)
	ctrl := km.ModMask("Control")
	s.send(newMsg(kb, 4).u32(s.nextSerial()).u32(ctrl).u32(0).u32(0).u32(0))
	key(30, true)
	if k := keyEvent(t, win, true); k.Key != "a" || k.Text != "" || k.Mods&ptypes.ModCtrl == 0 {
		t.Fatalf("Ctrl+a: %+v", k)
	}
	key(30, false)
	keyEvent(t, win, false)
	s.send(newMsg(kb, 4).u32(s.nextSerial()).u32(0).u32(0).u32(0).u32(0))
	key(28, true) // Enter
	if k := keyEvent(t, win, true); k.Key != "Enter" || k.Text != "" || k.Code != "Enter" {
		t.Fatalf("Enter: %+v", k)
	}
	key(28, false)
	keyEvent(t, win, false)

	// Client-side repeat (fake compositor: rate 30/s, delay 200ms).
	key(31, true) // KEY_S
	if k := keyEvent(t, win, true); k.Repeat {
		t.Fatal("first press marked repeat")
	}
	rep := waitEvent(t, win, "repeat", func(e ptypes.Event) bool { k, ok := e.(ptypes.KeyEvent); return ok && k.Repeat })
	if rep.(ptypes.KeyEvent).Text != "s" {
		t.Fatalf("repeat %+v", rep)
	}
	key(31, false)
	keyEvent(t, win, false)
	time.Sleep(100 * time.Millisecond)
	for {
		select {
		case e := <-win.Events():
			if k, ok := e.(ptypes.KeyEvent); ok && k.Repeat {
				continue // in flight before the release
			}
			continue
		case <-time.After(150 * time.Millisecond):
		}
		break
	}
	select {
	case e := <-win.Events():
		t.Fatalf("event after release: %#v", e)
	case <-time.After(150 * time.Millisecond):
	}
	// Modifier keys do not repeat.
	key(42, true) // Shift_L
	if k := keyEvent(t, win, true); k.Key != "Shift" || k.Mods&ptypes.ModShift == 0 {
		t.Fatalf("Shift: %+v", k)
	}
	select {
	case e := <-win.Events():
		t.Fatalf("modifier repeated: %#v", e)
	case <-time.After(400 * time.Millisecond):
	}
	key(42, false)
	keyEvent(t, win, false)
	// Focus loss stops everything.
	s.send(newMsg(kb, 2).u32(s.nextSerial()).u32(surf))
	waitEvent(t, win, "unfocus", func(e ptypes.Event) bool { f, ok := e.(ptypes.FocusEvent); return ok && !f.Focused })
}

func TestFakeKeyboardF13ToF24(t *testing.T) {
	// Minimal XKB keymap with Shift, Super_L (Mod4) and FK13..FK24
	// (evdev KEY_F13..KEY_F24 = 183..194, XKB keycodes 191..202).
	const fkMap = `xkb_keymap {
xkb_keycodes "evdev" {
	minimum = 8; maximum = 255;
	<LFSH> = 50;
	<LWIN> = 133;
	<FK13> = 191; <FK14> = 192; <FK15> = 193; <FK16> = 194;
	<FK17> = 195; <FK18> = 196; <FK19> = 197; <FK20> = 198;
	<FK21> = 199; <FK22> = 200; <FK23> = 201; <FK24> = 202;
};
xkb_types "complete" {
	type "ONE_LEVEL" { modifiers= none; map[None]= Level1; };
};
xkb_compatibility "complete" {
	virtual_modifiers Super;
	interpret Super_L+AnyOfOrNone(all) { virtualModifier= Super; };
};
xkb_symbols "fkeys" {
	key <LFSH> { [ Shift_L ] };
	key <LWIN> { [ Super_L ] };
	key <FK13> { [ F13 ] }; key <FK14> { [ F14 ] };
	key <FK15> { [ F15 ] }; key <FK16> { [ F16 ] };
	key <FK17> { [ F17 ] }; key <FK18> { [ F18 ] };
	key <FK19> { [ F19 ] }; key <FK20> { [ F20 ] };
	key <FK21> { [ F21 ] }; key <FK22> { [ F22 ] };
	key <FK23> { [ F23 ] }; key <FK24> { [ F24 ] };
	modifier_map Shift { <LFSH> };
	modifier_map Mod4  { <LWIN> };
};
};`
	s := newFakeServer(t, nil)
	s.setKeymap([]byte(fkMap))
	km, err := xkb.Parse(s.keymapBytes())
	if err != nil {
		t.Fatal(err)
	}
	win := openFake(t, s, 50, 50)
	kb := s.object("wl_keyboard")
	surf := s.surf()
	s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(surf).array(nil))
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { f, ok := e.(ptypes.FocusEvent); return ok && f.Focused })

	mods := km.ModMask("Shift") | km.ModMask("Mod4")
	s.send(newMsg(kb, 4).u32(s.nextSerial()).u32(mods).u32(0).u32(0).u32(0))
	for n := 13; n <= 24; n++ {
		evdev := uint32(183 + (n - 13))
		want := "F" + strconv.Itoa(n)
		s.send(newMsg(kb, 3).u32(s.nextSerial()).u32(0).u32(evdev).u32(1))
		k := keyEvent(t, win, true)
		if k.Key != want || k.Code != want || k.Text != "" || k.Mods != ptypes.ModShift|ptypes.ModMeta {
			t.Fatalf("evdev %d (%s): got %+v", evdev, want, k)
		}
		s.send(newMsg(kb, 3).u32(s.nextSerial()).u32(0).u32(evdev).u32(0))
		if ku := keyEvent(t, win, false); ku.Key != want || ku.Code != want {
			t.Fatalf("evdev %d (%s) up: got %+v", evdev, want, ku)
		}
	}

	// Standard Linux xkeyboard-config inet maps <FK23> to XF86TouchpadOff
	// instead of F23; Code must still report "F23" with Shift+Meta.
	inetMap := strings.Replace(fkMap, "key <FK23> { [ F23 ] };", "key <FK23> { [ XF86TouchpadOff ] };", 1)
	s2 := newFakeServer(t, nil)
	s2.setKeymap([]byte(inetMap))
	win2 := openFake(t, s2, 50, 50)
	kb2 := s2.object("wl_keyboard")
	s2.send(newMsg(kb2, 1).u32(s2.nextSerial()).u32(s2.surf()).array(nil))
	waitEvent(t, win2, "focus2", func(e ptypes.Event) bool { f, ok := e.(ptypes.FocusEvent); return ok && f.Focused })
	s2.send(newMsg(kb2, 4).u32(s2.nextSerial()).u32(mods).u32(0).u32(0).u32(0))
	s2.send(newMsg(kb2, 3).u32(s2.nextSerial()).u32(0).u32(193).u32(1))
	k := keyEvent(t, win2, true)
	if k.Code != "F23" || k.Keysym != 0x1008ffb1 || k.Mods != ptypes.ModShift|ptypes.ModMeta {
		t.Fatalf("XF86TouchpadOff FK23: got %+v", k)
	}
	s2.send(newMsg(kb2, 3).u32(s2.nextSerial()).u32(0).u32(193).u32(0))
	keyEvent(t, win2, false)
}

func TestFakeCompose(t *testing.T) {
	tbl, err := compose.Parse([]byte("<dead_acute> <e> : \"é\" eacute\n<Multi_key> <a> <e> : \"æ\"\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	old := composeFor
	composeFor = func() *compose.Table { return tbl }
	defer func() { composeFor = old }()
	s := newFakeServer(t, nil)
	s.setKeymap(loadKeymap(t, "intl.xkb"))
	km, err := xkb.Parse(s.keymapBytes())
	if err != nil {
		t.Fatal(err)
	}
	deadKC, deadMods, ok := km.KeycodeFor(0xfe51) // dead_acute
	if !ok {
		t.Skip("fixture has no dead_acute")
	}
	eKC, _, _ := km.KeycodeFor('e')
	win := openFake(t, s, 50, 50)
	kb := s.object("wl_keyboard")
	s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(s.surf()).array(nil))
	press := func(kc, mods uint32) ptypes.KeyEvent {
		s.send(newMsg(kb, 4).u32(s.nextSerial()).u32(mods).u32(0).u32(0).u32(0))
		s.send(newMsg(kb, 3).u32(s.nextSerial()).u32(0).u32(kc - 8).u32(1))
		k := keyEvent(t, win, true)
		s.send(newMsg(kb, 3).u32(s.nextSerial()).u32(0).u32(kc - 8).u32(0))
		keyEvent(t, win, false)
		return k
	}
	if k := press(deadKC, deadMods); k.Key != "Dead" || k.Text != "" {
		t.Fatalf("dead key: %+v", k)
	}
	if k := press(eKC, 0); k.Key != "é" || k.Text != "é" {
		t.Fatalf("composed: %+v", k)
	}
	if k := press(eKC, 0); k.Text != "e" {
		t.Fatalf("after compose: %+v", k)
	}
}

func TestFakePointer(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 80, 60)
	ptr := s.object("wl_pointer")
	surf := s.surf()
	s.send(newMsg(ptr, 0).u32(s.nextSerial()).u32(surf).fixed(5).fixed(6))
	waitEvent(t, win, "enter", func(e ptypes.Event) bool { m, ok := e.(ptypes.MouseEvent); return ok && m.Kind == ptypes.MouseEnter })
	// No cursor-shape manager: a drawn cursor on our own surface.
	r := s.waitReq(t, "wl_pointer.set_cursor", nil)
	if r.args[1].null {
		t.Fatal("drawn cursor without surface")
	}
	win.SetCursor(ptypes.CursorNone)
	s.waitReq(t, "wl_pointer.set_cursor", func(r fakeReq) bool { return r.args[1].null })
	win.SetCursor(ptypes.CursorText)
	s.waitReq(t, "wl_pointer.set_cursor", func(r fakeReq) bool { return !r.args[1].null && r.args[2].i() == 12 })

	s.send(newMsg(ptr, 2).u32(0).fixed(30.75).fixed(40))
	waitEvent(t, win, "move", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseMove && m.X == 30 && m.Y == 40
	})
	s.send(newMsg(ptr, 3).u32(s.nextSerial()).u32(0).u32(btnLeft).u32(1))
	waitEvent(t, win, "down", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown && m.Button == ptypes.ButtonLeft && m.Buttons == ptypes.ButtonsLeft
	})
	s.send(newMsg(ptr, 3).u32(s.nextSerial()).u32(0).u32(btnLeft).u32(0))
	waitEvent(t, win, "up", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseUp && m.Buttons == 0
	})
	s.send(newMsg(ptr, 3).u32(s.nextSerial()).u32(0).u32(btnSide).u32(1))
	waitEvent(t, win, "back", func(e ptypes.Event) bool { m, ok := e.(ptypes.MouseEvent); return ok && m.Button == ptypes.ButtonBack })
	// High-resolution wheel: half a notch.
	s.send(newMsg(ptr, 6).u32(axisSourceWheel))
	s.send(newMsg(ptr, 9).u32(axisVertical).i32(60))
	s.send(newMsg(ptr, 4).u32(0).u32(axisVertical).fixed(5))
	s.send(newMsg(ptr, 5))
	waitEvent(t, win, "wheel", func(e ptypes.Event) bool {
		w, ok := e.(ptypes.WheelEvent)
		return ok && w.DY == wheelStep/2 && w.DX == 0
	})
	// Touchpad: pixel deltas.
	s.send(newMsg(ptr, 6).u32(axisSourceFinger))
	s.send(newMsg(ptr, 4).u32(0).u32(axisHorizontal).fixed(-7.5))
	s.send(newMsg(ptr, 5))
	waitEvent(t, win, "finger", func(e ptypes.Event) bool { w, ok := e.(ptypes.WheelEvent); return ok && w.DX == -7.5 })
	// Unknown buttons and axes are ignored, events for other surfaces too.
	s.send(newMsg(ptr, 3).u32(s.nextSerial()).u32(0).u32(0x999).u32(1))
	s.send(newMsg(ptr, 4).u32(0).u32(77).fixed(1))
	s.send(newMsg(ptr, 5))
	s.send(newMsg(ptr, 1).u32(s.nextSerial()).u32(surf))
	waitEvent(t, win, "leave", func(e ptypes.Event) bool { m, ok := e.(ptypes.MouseEvent); return ok && m.Kind == ptypes.MouseLeave })
}

func TestFakeCursorShape(t *testing.T) {
	g := append(defaultGlobals(), fakeGlobal{22, "wp_cursor_shape_manager_v1", 1})
	s := newFakeServer(t, g)
	win := openFake(t, s, 80, 60)
	ptr := s.object("wl_pointer")
	s.send(newMsg(ptr, 0).u32(77).u32(s.surf()).fixed(5).fixed(6))
	s.waitReq(t, "wp_cursor_shape_device_v1.set_shape", func(r fakeReq) bool { return r.args[0].u == 77 && r.args[1].u == 1 })
	win.SetCursor(ptypes.CursorPointer)
	s.waitReq(t, "wp_cursor_shape_device_v1.set_shape", func(r fakeReq) bool { return r.args[1].u == 4 })
	win.SetCursor(ptypes.Cursor(999))
	s.waitReq(t, "wp_cursor_shape_device_v1.set_shape", func(r fakeReq) bool { return r.args[1].u == 1 })
}

func TestDrawnCursors(t *testing.T) {
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		if c == ptypes.CursorNone {
			continue
		}
		for _, sc := range []int{1, 2} {
			img, hot := drawCursor(c, sc)
			if img.Rect.Dx() != cursorSize*sc || !hot.In(image.Rect(0, 0, cursorSize, cursorSize)) {
				t.Fatalf("%v: bad image/hotspot", c)
			}
			black, white := 0, 0
			for i := 0; i < len(img.Pix); i += 4 {
				if img.Pix[i+3] == 255 {
					if img.Pix[i] == 0 {
						black++
					} else {
						white++
					}
				}
			}
			if black == 0 || white == 0 {
				t.Fatalf("%v@%d: black %d white %d", c, sc, black, white)
			}
		}
	}
}

func testSelection(t *testing.T, primary bool) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 50, 50)
	kb := s.object("wl_keyboard")
	s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(s.surf()).array(nil))
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { _, ok := e.(ptypes.FocusEvent); return ok })
	srcIface, devIface, offerIface := "wl_data_source", "wl_data_device", "wl_data_offer"
	setSel, sendEv, selEv := "wl_data_device.set_selection", uint16(1), uint16(5)
	write, read := win.WriteClipboard, win.ReadClipboard
	if primary {
		srcIface, devIface, offerIface = "zwp_primary_selection_source_v1", "zwp_primary_selection_device_v1", "zwp_primary_selection_offer_v1"
		setSel, sendEv, selEv = "zwp_primary_selection_device_v1.set_selection", 0, 1
		write, read = win.WritePrimary, win.ReadPrimary
	}
	// Copy: another client asks us for the data.
	text := strings.Repeat("héllo wörld ", 20000) // > pipe buffer
	if err := write(text); err != nil {
		t.Fatal(err)
	}
	s.waitReq(t, srcIface+".offer", func(r fakeReq) bool { return r.args[0].s == "text/plain;charset=utf-8" })
	r := s.waitReq(t, setSel, nil)
	src := r.args[0].u
	var p [2]int
	syscall.Pipe2(p[:], syscall.O_CLOEXEC)
	s.send(newMsg(src, sendEv).str("text/plain;charset=utf-8").fd(p[1]))
	syscall.Close(p[1])
	if got := string(readAllFD(t, p[0])); got != text {
		t.Fatalf("served %d bytes, want %d", len(got), len(text))
	}
	if got, err := read(); err != nil || got != text {
		t.Fatalf("own selection: %v", err)
	}
	// Paste: the compositor offers another client's data.
	dev := s.object(devIface)
	offer := s.newServerObject(offerIface)
	s.send(newMsg(dev, 0).u32(offer))
	s.send(newMsg(offer, 0).str("text/html"))
	s.send(newMsg(offer, 0).str("text/plain;charset=utf-8"))
	s.send(newMsg(dev, selEv).u32(offer))
	if primary {
		s.send(newMsg(src, 1)) // cancelled
	} else {
		s.send(newMsg(src, 2))
	}
	s.setOnRequest(func(r fakeReq) bool {
		if r.iface == offerIface && r.name == "receive" {
			fd := r.args[1].fd
			r.args[1].fd = -1
			go func() {
				syscall.Write(fd, []byte("pasted\xffok"))
				syscall.Close(fd)
			}()
			return true
		}
		return false
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := read()
		if err == nil && got == "pasted\uFFFDok" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("paste: %q %v", got, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// An owner that never writes times out instead of hanging.
	s.setOnRequest(func(r fakeReq) bool {
		if r.iface == offerIface && r.name == "receive" {
			fd := r.args[1].fd
			r.args[1].fd = -1 // keep it open, never write
			time.AfterFunc(time.Second, func() { syscall.Close(fd) })
			return true
		}
		return false
	})
	old := selectionTimeout
	selectionTimeout = 200 * time.Millisecond
	defer func() { selectionTimeout = old }()
	if _, err := read(); err == nil {
		t.Fatal("silent owner: no error")
	}
	// Selection cleared.
	s.send(newMsg(dev, selEv).u32(0))
	time.Sleep(50 * time.Millisecond)
	if _, err := read(); err != ErrClipboardEmpty {
		t.Fatalf("cleared selection: %v", err)
	}
}

func TestFakeClipboard(t *testing.T) { testSelection(t, false) }
func TestFakePrimary(t *testing.T)   { testSelection(t, true) }

func TestFakeMissingGlobals(t *testing.T) {
	s := newFakeServer(t, []fakeGlobal{{1, "wl_compositor", 4}})
	if _, err := OpenDisplay(s.path, "x", 10, 10); err == nil {
		t.Fatal("opened without wl_shm/xdg_wm_base")
	}
	// Minimal compositor: no seat, no outputs, old versions.
	s2 := newFakeServer(t, []fakeGlobal{{1, "wl_compositor", 1}, {2, "wl_shm", 1}, {3, "xdg_wm_base", 1}})
	win := openFake(t, s2, 20, 20)
	p := pattern(20, 20)
	if err := win.Present(p, p.Rect); err != nil {
		t.Fatal(err)
	}
	s2.waitReq(t, "wl_surface.damage", nil)
	win.SetCursor(ptypes.CursorText)
	if _, err := win.ReadClipboard(); err == nil {
		t.Fatal("clipboard without data device")
	}
	if err := win.WritePrimary("x"); err == nil {
		t.Fatal("primary without manager")
	}
}

func TestFakePing(t *testing.T) {
	s := newFakeServer(t, nil)
	openFake(t, s, 20, 20)
	s.send(newMsg(s.object("xdg_wm_base"), 0).u32(4242))
	s.waitReq(t, "xdg_wm_base.pong", func(r fakeReq) bool { return r.args[0].u == 4242 })
}
