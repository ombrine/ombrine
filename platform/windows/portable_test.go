package windows

import (
	"image"
	"image/color"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func TestScanToCode(t *testing.T) {
	for sc, want := range map[uint16]string{
		0x1E: "KeyA", 0x02: "Digit1", 0x1C: "Enter", 0xE01C: "NumpadEnter", 0x2A: "ShiftLeft",
		0x36: "ShiftRight", 0xE01D: "ControlRight", 0xE048: "ArrowUp", 0x48: "Numpad8",
		0xE05B: "MetaLeft", 0x56: "IntlBackslash", 0x45: "Pause", 0xE045: "NumLock", 0x7777: "",
	} {
		if got := scanToCode(sc); got != want {
			t.Errorf("scanToCode(%#x) = %q, want %q", sc, got, want)
		}
	}
}

func TestVKNames(t *testing.T) {
	for vk, want := range map[uint32]string{0x0D: "Enter", 0x25: "ArrowLeft", 0x70: "F1", 0x41: "", 0x20: "", 0x60: ""} {
		if got := vkToKey(vk); got != want {
			t.Errorf("vkToKey(%#x) = %q, want %q", vk, got, want)
		}
	}
}

func TestF13ToF24(t *testing.T) {
	cases := []struct {
		sc   uint16
		vk   uint32
		want string
	}{
		{0x0064, 0x7C, "F13"},
		{0x0065, 0x7D, "F14"},
		{0x0066, 0x7E, "F15"},
		{0x0067, 0x7F, "F16"},
		{0x0068, 0x80, "F17"},
		{0x0069, 0x81, "F18"},
		{0x006A, 0x82, "F19"},
		{0x006B, 0x83, "F20"},
		{0x006C, 0x84, "F21"},
		{0x006D, 0x85, "F22"},
		{0x006E, 0x86, "F23"},
		{0x0076, 0x87, "F24"},
	}
	for _, tc := range cases {
		if got := scanToCode(tc.sc); got != tc.want {
			t.Errorf("scanToCode(%#04x) = %q, want %q", tc.sc, got, tc.want)
		}
		if got := vkToKey(tc.vk); got != tc.want {
			t.Errorf("vkToKey(%#02x) = %q, want %q", tc.vk, got, tc.want)
		}
	}
}

func TestUTF16(t *testing.T) {
	var d utf16Decoder
	if _, ok := d.feed(0xD83D); ok || !d.pending() {
		t.Fatal("high surrogate should wait")
	}
	if r, ok := d.feed(0xDE00); !ok || r != '😀' {
		t.Fatalf("pair = %U %v", r, ok)
	}
	if r, ok := d.feed(0xDE00); !ok || r != 0xFFFD {
		t.Fatalf("lone low = %U", r)
	}
	u := []uint16{'a', 0xD83D, 0xDE00, 'b', 0, 'c'}
	if s := decodeUTF16(u); s != "a😀b" {
		t.Fatalf("decode = %q", s)
	}
	if s := decodeUTF16([]uint16{'x', 0xD800}); s != "x\uFFFD" {
		t.Fatalf("trailing lone = %q", s)
	}
	// cursor after "a😀" (3 units) = 1+4 bytes
	if c := utf16CursorToByte(u, 3); c != 5 {
		t.Fatalf("cursor = %d", c)
	}
	if c := utf16CursorToByte(u, 2); c != 1 { // mid-pair counts as before the pair
		t.Fatalf("mid-pair cursor = %d", c)
	}
}

func TestLineEndings(t *testing.T) {
	if s := lfToCRLF("a\nb\r\nc\n"); s != "a\r\nb\r\nc\r\n" {
		t.Fatalf("lfToCRLF = %q", s)
	}
	if s := crlfToLF("a\r\nb\rc\r\n"); s != "a\nb\rc\n" {
		t.Fatalf("crlfToLF = %q", s)
	}
}

func TestPrintable(t *testing.T) {
	for s, want := range map[string]bool{"a": true, "é😀": true, "": false, "\r": false, "\x7f": false, "a\tb": false} {
		if isPrintable(s) != want {
			t.Errorf("isPrintable(%q) != %v", s, want)
		}
	}
}

func TestQueueCoalesceAndOrder(t *testing.T) {
	q := newEvQueue()
	q.push(ptypes.MouseEvent{X: 1, Kind: ptypes.MouseMove})
	q.push(ptypes.MouseEvent{X: 2, Kind: ptypes.MouseMove})
	q.push(ptypes.MouseEvent{X: 3, Kind: ptypes.MouseDown})
	q.push(ptypes.WheelEvent{DY: 10})
	q.push(ptypes.WheelEvent{DY: 5})
	q.push(ptypes.CloseEvent{})
	q.end()
	out := make(chan ptypes.Event, 10)
	q.run(out, make(chan struct{}))
	var got []ptypes.Event
	for e := range out {
		got = append(got, e)
	}
	if len(got) != 4 {
		t.Fatalf("got %d events: %v", len(got), got)
	}
	if m := got[0].(ptypes.MouseEvent); m.X != 2 {
		t.Fatalf("move not coalesced to latest: %+v", m)
	}
	if w := got[2].(ptypes.WheelEvent); w.DY != 15 {
		t.Fatalf("wheel not summed: %+v", w)
	}
}

func TestQueueBoundsAndClose(t *testing.T) {
	q := newEvQueue()
	for i := 0; i < hardQueueLimit+100; i++ {
		q.push(ptypes.KeyEvent{Key: "a", Down: i%2 == 0})
	}
	if len(q.items) != hardQueueLimit || q.dropped != 100 {
		t.Fatalf("items %d dropped %d", len(q.items), q.dropped)
	}
	// A blocked consumer must not block push; closing stops run.
	out := make(chan ptypes.Event)
	closing := make(chan struct{})
	done := make(chan struct{})
	go func() { q.run(out, closing); close(done) }()
	q.push(ptypes.CloseEvent{})
	close(closing)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not stop")
	}
	if _, ok := <-out; ok {
		t.Fatal("channel not closed")
	}
}

func TestIconPixels(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = 0
	}
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetNRGBA(x, y, color.NRGBA{200, 100, 50, 128})
		}
	}
	p := iconPixels(img, 16)
	if len(p) != 16*16*4 {
		t.Fatal(len(p))
	}
	// straight alpha BGRA, within rounding
	if b, g, r, a := p[0], p[1], p[2], p[3]; a != 128 || absd(r, 200) > 2 || absd(g, 100) > 2 || absd(b, 50) > 2 {
		t.Fatalf("pixel = %v %v %v %v", b, g, r, a)
	}
	d := defaultIconPixels(32)
	if d[(16*32+16)*4+3] != 255 || d[3] != 0 {
		t.Fatal("default icon: centre should be opaque, corner transparent")
	}
}

func absd(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

func TestScaleFromDPI(t *testing.T) {
	t.Setenv("BROWSER_SCALE", "")
	if s := scaleFromDPI(144); s != 1.5 {
		t.Fatal(s)
	}
	if s := scaleFromDPI(0); s != 1 {
		t.Fatal(s)
	}
	t.Setenv("BROWSER_SCALE", "2")
	if s := scaleFromDPI(96); s != 2 {
		t.Fatal(s)
	}
}
