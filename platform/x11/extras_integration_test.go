package x11

import (
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/platform/internal/compose"
	"browser/platform/internal/ptypes"
)

// spareKeycodes returns n keycodes without any keysym.
func spareKeycodes(t *testing.T, km *keymap, n int) []byte {
	t.Helper()
	var out []byte
	for i := km.count - 1; i >= 0 && len(out) < n; i-- {
		kc := byte(int(km.minKeycode) + i)
		empty := true
		for col := 0; col < km.per; col++ {
			if km.sym(kc, col) != 0 {
				empty = false
			}
		}
		if empty {
			out = append(out, kc)
		}
	}
	if len(out) < n {
		t.Skip("no spare keycodes")
	}
	return out
}

// changeKeyboardMapping sets column 0 and 1 of keycode kc to ks.
func changeKeyboardMapping(c *conn, per int, kc byte, ks uint32) error {
	r := newReq(100 /* ChangeKeyboardMapping */, 1, 4+4*per).u8(kc).u8(byte(per)).zero(2)
	for col := 0; col < per; col++ {
		if col < 2 {
			r.u32(ks)
		} else {
			r.u32(0)
		}
	}
	return c.sendVoid(r)
}

func TestX11ComposeXTEST(t *testing.T) {
	testDisplay(t)
	tb, err := compose.Parse([]byte("<dead_acute> <e> : \"é\"\n<Multi_key> <a> <e> : \"æ\"\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	old := loadCompose
	loadCompose = func() *compose.Table { return tb }
	defer func() { loadCompose = old }()

	win, el := openTest(t, 200, 100)
	if e, err := win.c.queryExtension("XTEST"); err != nil || !e.present {
		t.Skip("XTEST not available")
	}
	waitExpose(t, win)
	focus(t, win)
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { f, ok := e.(ptypes.FocusEvent); return ok && f.Focused })
	km := win.keymap()
	spare := spareKeycodes(t, km, 2)
	deadKC, multiKC := spare[0], spare[1]
	c := win.c
	if err := changeKeyboardMapping(c, km.per, deadKC, 0xfe51); err != nil {
		t.Fatal(err)
	}
	if err := changeKeyboardMapping(c, km.per, multiKC, 0xff20); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		changeKeyboardMapping(c, km.per, deadKC, 0)
		changeKeyboardMapping(c, km.per, multiKC, 0)
		c.sync()
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		k := win.keymap()
		_, _, ok1 := k.keycodeForKeysym(0xfe51)
		_, _, ok2 := k.keycodeForKeysym(0xff20)
		if ok1 && ok2 {
			break
		}
		if time.Now().After(deadline) {
			km2, err := c.loadKeymap()
			_, _, ok3 := km2.keycodeForKeysym(0xfe51)
			t.Fatalf("keymap not reloaded after ChangeKeyboardMapping (direct reload: %v %v; spare %v; errors %v)", ok3, err, spare, el.get())
		}
		time.Sleep(20 * time.Millisecond)
	}
	kc := func(ks uint32) byte {
		k, _, ok := win.keymap().keycodeForKeysym(ks)
		if !ok {
			t.Fatalf("no keycode for %#x", ks)
		}
		return k
	}
	tap := func(code byte) {
		c.xtestFakeInput(xtestKeyPress, code, 0, 0)
		c.xtestFakeInput(xtestKeyRelease, code, 0, 0)
	}
	nextDown := func() ptypes.KeyEvent {
		return waitEvent(t, win, "keydown", func(e ptypes.Event) bool {
			k, ok := e.(ptypes.KeyEvent)
			return ok && k.Down
		}).(ptypes.KeyEvent)
	}
	expect := func(key, text string) {
		t.Helper()
		k := nextDown()
		if k.Key != key || k.Text != text {
			t.Errorf("keydown: got key %q text %q, want %q %q", k.Key, k.Text, key, text)
		}
	}
	tap(deadKC)
	expect("Dead", "")
	tap(kc('e'))
	expect("é", "é")
	tap(kc('e'))
	expect("e", "e")
	tap(multiKC)
	expect("Compose", "")
	tap(kc('a'))
	expect("a", "")
	tap(kc('e'))
	expect("æ", "æ")
	// Cancelled sequence: the breaking key inserts nothing.
	tap(deadKC)
	expect("Dead", "")
	tap(kc('q'))
	expect("q", "")
	tap(kc('q'))
	expect("q", "q")
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

func TestX11XftDPI(t *testing.T) {
	d := testDisplay(t)
	t.Setenv("BROWSER_SCALE", "")
	other, err := dial(d)
	if err != nil {
		t.Fatal(err)
	}
	defer other.close()
	atoms, err := other.internAtoms([]string{"RESOURCE_MANAGER"}, false)
	if err != nil {
		t.Fatal(err)
	}
	rm, root := atoms[0], other.screen.Root
	typ, _, orig, _, err := other.getProperty(root, rm, false, 0, 0, maxResourceBytes/4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if typ == atomString {
			other.changeProperty(propModeReplace, root, rm, atomString, 8, orig)
		} else {
			other.sendVoid(newReq(opDeleteProperty, 0, 8).u32(root).u32(rm))
		}
		other.sync()
	})
	other.changeProperty(propModeReplace, root, rm, atomString, 8, []byte("Xft.antialias:\t1\nXft.dpi:\t96\n"))
	other.sync()

	win, _ := openTest(t, 100, 100)
	if s := win.ScaleFactor(); s != 1 {
		t.Fatalf("initial scale %v", s)
	}
	other.changeProperty(propModeReplace, root, rm, atomString, 8, []byte("Xft.antialias:\t1\nXft.dpi:\t192\n*.foo: bar\n"))
	other.sync()
	ev := waitEvent(t, win, "scale event", func(e ptypes.Event) bool { _, ok := e.(ptypes.ScaleEvent); return ok }).(ptypes.ScaleEvent)
	if ev.Scale != 2 || win.ScaleFactor() != 2 {
		t.Fatalf("scale event %v, ScaleFactor %v", ev.Scale, win.ScaleFactor())
	}
	// A new window reads it at startup; $BROWSER_SCALE overrides.
	w2, _ := openTest(t, 50, 50)
	if s := w2.ScaleFactor(); s != 2 {
		t.Errorf("new window scale %v", s)
	}
	t.Setenv("BROWSER_SCALE", "1.25")
	w3, _ := openTest(t, 50, 50)
	if s := w3.ScaleFactor(); s != 1.25 {
		t.Errorf("BROWSER_SCALE scale %v", s)
	}
	var _ ptypes.Scaler = win
}

func bigText(n int) string {
	var sb strings.Builder
	for i := 0; sb.Len() < n; i++ {
		sb.WriteString("line ")
		sb.WriteString(strings.Repeat("κόσμε✓", i%7))
		sb.WriteByte(byte('a' + i%26))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func drainEvents(win *Window) {
	go func() {
		for range win.Events() {
		}
	}()
}

func TestX11IncrClipboard(t *testing.T) {
	a, ela := openTest(t, 50, 50)
	b, elb := openTest(t, 50, 50)
	waitExpose(t, a)
	waitExpose(t, b)
	drainEvents(a)
	drainEvents(b)
	text := bigText(3 << 20)
	if err := a.WriteClipboard(text); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := b.ReadClipboard()
	if err != nil {
		t.Fatal(err)
	}
	if got != text {
		t.Fatalf("INCR a->b: got %d bytes, want %d", len(got), len(text))
	}
	t.Logf("3 MiB INCR transfer in %v", time.Since(start))
	text2 := bigText(1<<20) + "end"
	if err := b.WriteClipboard(text2); err != nil {
		t.Fatal(err)
	}
	got, err = a.ReadClipboard()
	if err != nil || got != text2 {
		t.Fatalf("INCR b->a: %d bytes, %v", len(got), err)
	}
	// STRING target through INCR (Latin-1).
	latin := strings.Repeat("héllo ", 100000)
	if err := a.WriteClipboard(latin); err != nil {
		t.Fatal(err)
	}
	b.clip.rmu.Lock()
	s, err := b.convertSelection(atomString)
	b.clip.rmu.Unlock()
	if err != nil || s != latin {
		t.Errorf("STRING INCR: %d bytes %v", len(s), err)
	}
	time.Sleep(50 * time.Millisecond)
	if msgs := append(ela.get(), elb.get()...); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

func TestX11PrimarySelection(t *testing.T) {
	a, _ := openTest(t, 50, 50)
	b, _ := openTest(t, 50, 50)
	waitExpose(t, a)
	waitExpose(t, b)
	drainEvents(a)
	drainEvents(b)
	if err := a.WriteClipboard("clip text"); err != nil {
		t.Fatal(err)
	}
	if err := a.WritePrimary("primary ✓"); err != nil {
		t.Fatal(err)
	}
	if s, err := b.ReadPrimary(); err != nil || s != "primary ✓" {
		t.Errorf("ReadPrimary %q %v", s, err)
	}
	if s, err := b.ReadClipboard(); err != nil || s != "clip text" {
		t.Errorf("ReadClipboard %q %v", s, err)
	}
	if err := b.WritePrimary("from b"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	a.clip.mu.Lock()
	po, co := a.clip.primOwned, a.clip.owned
	a.clip.mu.Unlock()
	if po || !co {
		t.Errorf("after b took PRIMARY: a primOwned=%v owned=%v", po, co)
	}
	if s, err := a.ReadPrimary(); err != nil || s != "from b" {
		t.Errorf("a.ReadPrimary %q %v", s, err)
	}
	var _ ptypes.PrimarySelection = a
}

func TestX11WindowIcon(t *testing.T) {
	win, el := openTest(t, 50, 50)
	read := func() []byte {
		typ, format, val, _, err := win.c.getProperty(win.id, win.atoms.netWMIcon, false, 0, 0, 1<<16)
		if err != nil || typ != atomCardinal || format != 32 {
			t.Fatalf("_NET_WM_ICON: %v %d %v", typ, format, err)
		}
		return val
	}
	// The default icon is the logo at every size of defaultIconSizes
	// (16 = its dedicated small drawing): width, height, then ARGB.
	val := read()
	off := 0
	for _, n := range defaultIconSizes {
		if off+8 > len(val) || le.Uint32(val[off:]) != uint32(n) || le.Uint32(val[off+4:]) != uint32(n) {
			t.Fatalf("icon property %d bytes: no %d px icon at %d", len(val), n, off)
		}
		px := val[off+8:]
		// transparent corner, opaque Ink disc (#102B40) near the top,
		// matching the embedded rendering
		if p := le.Uint32(px); p>>24 != 0 {
			t.Errorf("%d px: corner %#x", n, p)
		}
		if p := le.Uint32(px[4*((n/8)*n+n/2):]); p != 0xff102b40 {
			t.Errorf("%d px: disc pixel %#x, want 0xff102b40", n, p)
		}
		off += 8 + 4*n*n
	}
	if off != len(val) {
		t.Errorf("icon property %d bytes, the %d sizes take %d", len(val), len(defaultIconSizes), off)
	}
	if want := encodeNetWMIcon(defaultIcons(1 << 30)); string(val) != string(want) {
		t.Error("icon property differs from the logo's encoding")
	}
	// SetIcon (any image) writes 16, 32 and 48 px.
	want := 4 * (2 + 16*16 + 2 + 32*32 + 2 + 48*48)
	img := image.NewRGBA(image.Rect(0, 0, 100, 60))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.SetRGBA(0, 0, color.RGBA{255, 0, 0, 255})
	if err := win.SetIcon(img); err != nil {
		t.Fatal(err)
	}
	win.c.sync()
	val = read()
	if len(val) != want || le.Uint32(val[8+4*5:]) != 0xffffffff {
		t.Errorf("SetIcon readback: %d bytes", len(val))
	}
	if err := win.SetIcon(image.NewRGBA(image.Rect(0, 0, 5000, 1))); err == nil {
		t.Error("oversized icon accepted")
	}
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
	var _ ptypes.Iconer = win
}

func TestX11FullscreenNoWM(t *testing.T) {
	win, el := openTest(t, 300, 200)
	if win.wmRunning() {
		t.Skip("a window manager is running")
	}
	waitExpose(t, win)
	if err := win.SetFullscreen(true); err != nil {
		t.Fatal(err)
	}
	sw, sh := int(win.c.screen.Width), int(win.c.screen.Height)
	waitEvent(t, win, "fullscreen resize", func(e ptypes.Event) bool {
		r, ok := e.(ptypes.ResizeEvent)
		return ok && r.W == sw && r.H == sh
	})
	if !win.IsFullscreen() {
		t.Error("IsFullscreen false")
	}
	if err := win.SetFullscreen(false); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, win, "restore resize", func(e ptypes.Event) bool {
		r, ok := e.(ptypes.ResizeEvent)
		return ok && r.W == 300 && r.H == 200
	})
	if win.IsFullscreen() {
		t.Error("IsFullscreen true after leaving")
	}
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
	var _ ptypes.Fullscreener = win
}
