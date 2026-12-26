package darwin

// Pure-logic tests (no build tag): run on every OS.

import (
	"image"
	"image/color"
	"math"
	"reflect"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func TestDOMCode(t *testing.T) {
	cases := map[uint16]string{
		0x00: "KeyA", 0x08: "KeyC", 0x12: "Digit1", 0x1D: "Digit0", 0x24: "Enter", 0x30: "Tab",
		0x31: "Space", 0x33: "Backspace", 0x35: "Escape", 0x37: "MetaLeft", 0x36: "MetaRight",
		0x38: "ShiftLeft", 0x3C: "ShiftRight", 0x3A: "AltLeft", 0x3D: "AltRight",
		0x3B: "ControlLeft", 0x3E: "ControlRight", 0x39: "CapsLock", 0x7B: "ArrowLeft",
		0x7E: "ArrowUp", 0x75: "Delete", 0x72: "Insert", 0x7A: "F1", 0x6F: "F12",
		0x52: "Numpad0", 0x4C: "NumpadEnter", 0x47: "NumLock", 0x0A: "IntlBackslash",
		0x5D: "IntlYen", 0x5E: "IntlRo", 0x32: "Backquote", 0x2A: "Backslash",
	}
	for kc, want := range cases {
		if got := DOMCode(kc); got != want {
			t.Errorf("DOMCode(%#x) = %q, want %q", kc, got, want)
		}
	}
	if DOMCode(0xFF) != "" {
		t.Error("unknown keycode should map to empty code")
	}
	// Every named key also has a code.
	for kc := range namedKeys {
		if DOMCode(kc) == "" {
			t.Errorf("named key %#x has no DOM code", kc)
		}
	}
}

func TestModsFromFlags(t *testing.T) {
	f := uint64(flagShift | flagCommand | flagOption | flagControl | flagCapsLock | flagFunction | devLCmd)
	m := ModsFromFlags(f)
	want := ptypes.ModShift | ptypes.ModMeta | ptypes.ModAlt | ptypes.ModCtrl | ptypes.ModCapsLock
	if m != want {
		t.Fatalf("got %v want %v", m, want)
	}
	if ModsFromFlags(0) != 0 {
		t.Fatal("no flags should give no mods")
	}
}

func TestKeyValue(t *testing.T) {
	cases := []struct {
		kc         uint16
		chars, cim string
		mods       ptypes.Mods
		want       string
	}{
		{0x00, "a", "a", 0, "a"},
		{0x00, "A", "A", ptypes.ModShift, "A"},
		{0x00, "å", "a", ptypes.ModAlt, "å"},
		{0x00, "\x01", "a", ptypes.ModCtrl, "a"},
		{0x08, "c", "c", ptypes.ModMeta, "c"},
		{0x00, "A", "A", ptypes.ModMeta | ptypes.ModShift, "A"},
		{0x0E, "", "e", ptypes.ModAlt, "Dead"}, // Option+E dead key
		{0x24, "\r", "\r", 0, "Enter"},
		{0x7B, "\uF702", "\uF702", 0, "ArrowLeft"},
		{0x7A, "\uF704", "\uF704", 0, "F1"},
		{0x31, " ", " ", 0, " "},
		{0x33, "\x7f", "\x7f", 0, "Backspace"},
		{0x37, "", "", ptypes.ModMeta, "Meta"},
		{0x52, "0", "0", 0, "0"},
		{0x47, "\uF739", "\uF739", 0, "Clear"},
		{0x99, "\uF7FF", "\uF7FF", 0, "Unidentified"},
		{0x00, "\x01", "\x01", ptypes.ModCtrl, "Unidentified"},
	}
	for _, c := range cases {
		if got := KeyValue(c.kc, c.chars, c.cim, c.mods); got != c.want {
			t.Errorf("KeyValue(%#x, %q, %q, %v) = %q, want %q", c.kc, c.chars, c.cim, c.mods, got, c.want)
		}
	}
}

func TestModifierKeyDown(t *testing.T) {
	cases := []struct {
		kc    uint16
		flags uint64
		want  bool
	}{
		{kvkShift, flagShift | devLShift, true},
		{kvkShift, 0, false},
		// Right shift still held after releasing the left one.
		{kvkShift, flagShift | devRShift, false},
		{kvkRightShift, flagShift | devRShift, true},
		{kvkCommand, flagCommand | devLCmd, true},
		{kvkRightCommand, flagCommand | devLCmd, false},
		{kvkControl, flagControl | devLCtl, true},
		{kvkRightControl, flagControl | devRCtl, true},
		{kvkOption, flagOption | devLAlt, true},
		{kvkRightOption, flagOption, true}, // no device bits: generic flag
		{kvkCapsLock, flagCapsLock, true},
		{kvkCapsLock, 0, false},
		{kvkFunction, flagFunction, true},
		{0x00, flagShift, false},
	}
	for _, c := range cases {
		if got := ModifierKeyDown(c.kc, c.flags); got != c.want {
			t.Errorf("ModifierKeyDown(%#x, %#x) = %v, want %v", c.kc, c.flags, got, c.want)
		}
	}
	k, ok := ModifierKeyEvent(kvkRightCommand, flagCommand|devRCmd)
	if !ok || k.Key != "Meta" || k.Code != "MetaRight" || !k.Down || !k.Mods.Meta() {
		t.Fatalf("ModifierKeyEvent: %+v %v", k, ok)
	}
	if _, ok := ModifierKeyEvent(0x00, 0); ok {
		t.Fatal("KeyA is not a modifier")
	}
}

func TestKeyEventFor(t *testing.T) {
	k := KeyEventFor(0x00, "a", "a", flagShift, true, true)
	if k.Code != "KeyA" || k.Key != "a" || !k.Down || !k.Repeat || k.Keycode != 0 || !k.Mods.Shift() {
		t.Fatalf("%+v", k)
	}
	if k := KeyEventFor(0x00, "a", "a", 0, false, true); k.Repeat {
		t.Fatal("release must not be a repeat")
	}
}

func TestF13ToF24(t *testing.T) {
	// F13-F20 have HIToolbox virtual key codes (DOMCode + KeyValue).
	vkCases := []struct {
		kc   uint16
		ch   string
		want string
	}{
		{0x69, "\uF710", "F13"},
		{0x6B, "\uF711", "F14"},
		{0x71, "\uF712", "F15"},
		{0x6A, "\uF713", "F16"},
		{0x40, "\uF714", "F17"},
		{0x4F, "\uF715", "F18"},
		{0x50, "\uF716", "F19"},
		{0x5A, "\uF717", "F20"},
	}
	flags := uint64(flagShift | flagCommand)
	for _, tc := range vkCases {
		if got := DOMCode(tc.kc); got != tc.want {
			t.Errorf("DOMCode(%#x) = %q, want %q", tc.kc, got, tc.want)
		}
		ev := KeyEventFor(tc.kc, tc.ch, tc.ch, flags, true, false)
		if ev.Key != tc.want || ev.Code != tc.want || ev.Mods != ptypes.ModShift|ptypes.ModMeta {
			t.Errorf("KeyEventFor(%#x) = %+v, want Key/Code=%q Shift+Meta", tc.kc, ev, tc.want)
		}
	}
	// F21-F24 have no kVK_* constant in HIToolbox; AppKit reports them
	// via NSF21FunctionKey..NSF24FunctionKey (U+F718..U+F71B).
	appKitCases := []struct {
		ch   string
		want string
	}{
		{"\uF718", "F21"},
		{"\uF719", "F22"},
		{"\uF71A", "F23"},
		{"\uF71B", "F24"},
	}
	for _, tc := range appKitCases {
		ev := KeyEventFor(0xFF, tc.ch, tc.ch, flags, true, false)
		if ev.Key != tc.want || ev.Mods != ptypes.ModShift|ptypes.ModMeta {
			t.Errorf("KeyEventFor(0xFF, %q) = %+v, want Key=%q Shift+Meta", tc.ch, ev, tc.want)
		}
	}
}

func TestSyntheticShortcut(t *testing.T) {
	d, u, ok := SyntheticShortcut("copy:")
	if !ok || d.Key != "c" || d.Code != "KeyC" || d.Mods != ptypes.ModMeta || !d.Down || u.Down {
		t.Fatalf("%+v %+v %v", d, u, ok)
	}
	d, _, ok = SyntheticShortcut("redo:")
	if !ok || d.Mods != ptypes.ModMeta|ptypes.ModShift || d.Key != "z" {
		t.Fatalf("redo: %+v", d)
	}
	if _, _, ok := SyntheticShortcut("bogus:"); ok {
		t.Fatal("unknown selector")
	}
}

func TestFilterText(t *testing.T) {
	cases := map[string]string{
		"abc": "abc", "a\rb": "ab", "\uF700x": "x", "日本": "日本", "\x7f": "", "a\xffb": "ab", "": "",
	}
	for in, want := range cases {
		if got := FilterText(in); got != want {
			t.Errorf("FilterText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSwizzleToBGRA(t *testing.T) {
	src := []byte{
		1, 2, 3, 4, 5, 6, 7, 8, 99, 99, // stride 10: 2 pixels + padding
		9, 10, 11, 12, 13, 14, 15, 16, 99, 99,
	}
	dst := make([]byte, 16)
	SwizzleToBGRA(dst, 8, src, 10, 2, 2, true)
	want := []byte{3, 2, 1, 255, 7, 6, 5, 255, 11, 10, 9, 255, 15, 14, 13, 255}
	if !reflect.DeepEqual(dst, want) {
		t.Fatalf("opaque: got %v want %v", dst, want)
	}
	SwizzleToBGRA(dst, 8, src, 10, 2, 2, false)
	want = []byte{3, 2, 1, 4, 7, 6, 5, 8, 11, 10, 9, 12, 15, 14, 13, 16}
	if !reflect.DeepEqual(dst, want) {
		t.Fatalf("alpha: got %v want %v", dst, want)
	}
	// Inconsistent sizes never panic.
	SwizzleToBGRA(dst, 8, src[:5], 10, 2, 2, true)
	SwizzleToBGRA(dst[:3], 8, src, 10, 2, 2, true)
	SwizzleToBGRA(dst, 2, src, 10, 2, 2, true)
	SwizzleToBGRA(nil, 0, nil, 0, -1, 5, true)
}

func TestPremultipliedBGRA(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{200, 100, 50, 128})
	img.SetNRGBA(1, 0, color.NRGBA{10, 20, 30, 255})
	pix, w, h := PremultipliedBGRA(img)
	if w != 2 || h != 1 || len(pix) != 8 {
		t.Fatalf("size %dx%d len %d", w, h, len(pix))
	}
	// 200*128/255 ≈ 100, 100*128/255 ≈ 50, 50*128/255 ≈ 25
	near := func(a, b byte) bool { return int(a)-int(b) <= 1 && int(b)-int(a) <= 1 }
	if !near(pix[0], 25) || !near(pix[1], 50) || !near(pix[2], 100) || pix[3] != 128 {
		t.Fatalf("premultiplied pixel %v", pix[:4])
	}
	if !reflect.DeepEqual(pix[4:], []byte{30, 20, 10, 255}) {
		t.Fatalf("opaque pixel %v", pix[4:])
	}
	if p, _, _ := PremultipliedBGRA(nil); p != nil {
		t.Fatal("nil image")
	}
	big := image.NewRGBA(image.Rect(0, 0, 5000, 2))
	if _, w, h := PremultipliedBGRA(big); w != maxIconSize || h != 2 {
		t.Fatalf("clamp: %dx%d", w, h)
	}
}

func TestCopyRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range src.Pix {
		src.Pix[i] = byte(i)
	}
	dst := make([]byte, 4*4*4)
	r := image.Rect(1, 1, 3, 3)
	CopyRGBA(dst, 16, src.Pix, src.Stride, src.PixOffset(1, 1), r)
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			o := y*16 + 4*x
			in := image.Pt(x, y).In(r)
			if in && dst[o] != src.Pix[o] || !in && dst[o] != 0 {
				t.Fatalf("pixel %d,%d = %d", x, y, dst[o])
			}
		}
	}
	// Sub-image source with non-zero origin.
	sub := src.SubImage(image.Rect(2, 2, 4, 4)).(*image.RGBA)
	dst2 := make([]byte, 4*4*4)
	CopyRGBA(dst2, 16, sub.Pix, sub.Stride, sub.PixOffset(2, 2), image.Rect(2, 2, 4, 4))
	if dst2[2*16+8] != src.Pix[2*16+8] || dst2[3*16+12] != src.Pix[3*16+12] {
		t.Fatal("sub-image copy")
	}
	CopyRGBA(dst2[:10], 16, sub.Pix, sub.Stride, 0, image.Rect(0, 0, 4, 4)) // short dst: no panic
}

func TestCoordinates(t *testing.T) {
	r := PxToPoints(image.Rect(10, 20, 30, 60), 2)
	if r != (Rect{5, 10, 10, 20}) {
		t.Fatalf("PxToPoints %+v", r)
	}
	b := image.Rect(0, 0, 100, 100)
	if got := PointsToPx(Rect{5, 10, 10, 20}, 2, b); got != image.Rect(10, 20, 30, 60) {
		t.Fatalf("PointsToPx %v", got)
	}
	if got := PointsToPx(Rect{0.3, 0.3, 1, 1}, 1, b); got != image.Rect(0, 0, 2, 2) {
		t.Fatalf("PointsToPx rounding %v", got)
	}
	if got := PointsToPx(Rect{-5, -5, 500, 500}, 1.5, b); got != b {
		t.Fatalf("PointsToPx clip %v", got)
	}
	if got := PointsToPx(Rect{0, 0, 1e300, 1}, 1, b); got.Empty() {
		t.Fatal("huge rect should clip, not vanish")
	}
	x, y := PointToPx(10.75, 3.2, 2)
	if x != 21 || y != 6 {
		t.Fatalf("PointToPx %d,%d", x, y)
	}
	if w, h := PixelSize(800, 600, 2); w != 1600 || h != 1200 {
		t.Fatalf("PixelSize %d %d", w, h)
	}
	if w, h := PixelSize(0, 1e9, 1); w != 1 || h != maxDim {
		t.Fatalf("PixelSize clamp %d %d", w, h)
	}
}

func TestMouseAndWheel(t *testing.T) {
	if DOMButton(0) != ptypes.ButtonLeft || DOMButton(1) != ptypes.ButtonRight ||
		DOMButton(2) != ptypes.ButtonMiddle || DOMButton(3) != ptypes.ButtonBack ||
		DOMButton(4) != ptypes.ButtonForward || DOMButton(9) != -1 {
		t.Fatal("DOMButton")
	}
	if DOMButtonsBit(ptypes.ButtonRight) != ptypes.ButtonsRight || DOMButtonsBit(ptypes.ButtonMiddle) != ptypes.ButtonsMiddle || DOMButtonsBit(-1) != 0 {
		t.Fatal("DOMButtonsBit")
	}
	dx, dy := WheelDeltas(1.5, -3, true, 2)
	if dx != -3 || dy != 6 {
		t.Fatalf("precise %v %v", dx, dy)
	}
	dx, dy = WheelDeltas(0, 1, false, 1)
	if dx != 0 || dy != -40 {
		t.Fatalf("lines %v %v", dx, dy)
	}
	dx, _ = WheelDeltas(1e300, 0, true, 1)
	if dx != -maxWheelDelta {
		t.Fatalf("clamp %v", dx)
	}
	if ClassifyWheelPhase(phaseBegan, 0) != WheelPhaseBegan || ClassifyWheelPhase(phaseChanged, 0) != WheelPhaseChanged ||
		ClassifyWheelPhase(phaseEnded, 0) != WheelPhaseEnded || ClassifyWheelPhase(0, phaseChanged) != WheelPhaseMomentum ||
		ClassifyWheelPhase(0, phaseEnded) != WheelPhaseMomentumEnded || ClassifyWheelPhase(0, 0) != WheelPhaseNone {
		t.Fatal("ClassifyWheelPhase")
	}
}

func TestCursorSelectors(t *testing.T) {
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		if len(CursorSelectors(c)) == 0 {
			t.Errorf("no selectors for %v", c)
		}
	}
	if CursorSelectors(-1)[0] != "arrowCursor" || CursorSelectors(999)[0] != "arrowCursor" {
		t.Fatal("out of range cursor")
	}
	if CursorSelectors(ptypes.CursorPointer)[0] != "pointingHandCursor" || CursorSelectors(ptypes.CursorText)[0] != "IBeamCursor" {
		t.Fatal("cursor mapping")
	}
	for c, want := range map[ptypes.Cursor]string{ptypes.CursorGrabbing: "closedHandCursor",
		ptypes.CursorCopy: "dragCopyCursor", ptypes.CursorAlias: "dragLinkCursor",
		ptypes.CursorContextMenu: "contextualMenuCursor", ptypes.CursorNoDrop: "operationNotAllowedCursor",
		ptypes.CursorVerticalText: "IBeamCursorForVerticalLayout"} {
		if got := CursorSelectors(c)[0]; got != want {
			t.Errorf("%v: %s, want %s", c, got, want)
		}
	}
	// Every list ends with a public selector, so a cursor never depends on
	// a private method alone.
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		sels := CursorSelectors(c)
		if last := sels[len(sels)-1]; last[0] == '_' {
			t.Errorf("%v: only private fallbacks %v", c, sels)
		}
	}
}

// TestCursorSelectorsVerified: every NSCursor selector in the table was
// sent on macOS 26 (2026-12-24, one process per selector) and returned a
// cursor. respondsToSelector: does not protect against a method that
// raises: _moveCursor does, and aborted the browser on cursor: move. Add
// a selector here only after trying it on a real Mac.
func TestCursorSelectorsVerified(t *testing.T) {
	verified := map[string]bool{}
	for _, s := range []string{"arrowCursor", "pointingHandCursor", "IBeamCursor", "crosshairCursor",
		"_helpCursor", "operationNotAllowedCursor", "resizeLeftRightCursor", "resizeUpDownCursor",
		"_windowResizeNorthEastSouthWestCursor", "_windowResizeNorthWestSouthEastCursor",
		"openHandCursor", "closedHandCursor", "contextualMenuCursor", "IBeamCursorForVerticalLayout",
		"dragLinkCursor", "dragCopyCursor", "_windowResizeEastCursor", "_windowResizeWestCursor",
		"_windowResizeNorthCursor", "_windowResizeSouthCursor", "_windowResizeNorthEastCursor",
		"_windowResizeNorthWestCursor", "_windowResizeSouthEastCursor", "_windowResizeSouthWestCursor",
		"resizeUpCursor", "resizeDownCursor", "resizeLeftCursor", "resizeRightCursor",
		"columnResizeCursor", "rowResizeCursor", "zoomInCursor", "zoomOutCursor",
		"_waitCursor"} { // _waitCursor: not answered on macOS 26 (skipped), harmless on older
		verified[s] = true
	}
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		for _, s := range CursorSelectors(c) {
			if !verified[s] {
				t.Errorf("%v: selector %s not verified on a Mac", c, s)
			}
		}
	}
}

func TestUTF16(t *testing.T) {
	s := "a日😀b" // 1 + 1 + 2 + 1 UTF-16 units; 1 + 3 + 4 + 1 bytes
	if Utf16Len(s) != 5 {
		t.Fatalf("Utf16Len %d", Utf16Len(s))
	}
	want := map[int]int{-1: 0, 0: 0, 1: 1, 2: 4, 3: 8, 4: 8, 5: 9, 99: 9}
	for off, b := range want {
		if got := Utf16ToUTF8Offset(s, off); got != b {
			t.Errorf("Utf16ToUTF8Offset(%d) = %d, want %d", off, got, b)
		}
	}
}

func evs(es ...ptypes.Event) []ptypes.Event { return es }

func TestTextStatePlainKey(t *testing.T) {
	var ts textState
	k := KeyEventFor(0x00, "a", "a", 0, true, false)
	ts.BeginKey()
	ts.Insert("a")
	got := ts.EndKey(k)
	k.Text = "a"
	if !reflect.DeepEqual(got, evs(k)) {
		t.Fatalf("got %+v", got)
	}
	// Enter: interpretKeyEvents calls doCommandBySelector:, no text.
	k = KeyEventFor(0x24, "\r", "\r", 0, true, false)
	ts.BeginKey()
	got = ts.EndKey(k)
	if len(got) != 1 || got[0].(ptypes.KeyEvent).Text != "" || got[0].(ptypes.KeyEvent).Key != "Enter" {
		t.Fatalf("enter %+v", got)
	}
	// Option+A inserts "å" with Alt held (macOS text modifier).
	k = KeyEventFor(0x00, "å", "a", flagOption, true, false)
	ts.BeginKey()
	ts.Insert("å")
	if got = ts.EndKey(k); got[0].(ptypes.KeyEvent).Text != "å" || got[0].(ptypes.KeyEvent).Mods != ptypes.ModAltGraph {
		t.Fatalf("option %+v", got)
	}
	// Option+Left (no text) keeps Alt.
	k = KeyEventFor(0x7B, "\uF702", "\uF702", flagOption, true, false)
	ts.BeginKey()
	if got = ts.EndKey(k); got[0].(ptypes.KeyEvent).Mods != ptypes.ModAlt {
		t.Fatalf("option+left %+v", got)
	}
	// Control never yields text.
	k = KeyEventFor(0x00, "\x01", "a", flagControl, true, false)
	ts.BeginKey()
	ts.Insert("\x01")
	if got = ts.EndKey(k); got[0].(ptypes.KeyEvent).Text != "" {
		t.Fatalf("ctrl %+v", got)
	}
}

func TestTextStateDeadKey(t *testing.T) {
	var ts textState
	// Option+E: dead key → marked "´".
	k1 := KeyEventFor(0x0E, "", "e", flagOption, true, false)
	ts.BeginKey()
	ts.SetMarked("´", 1, 0)
	got := ts.EndKey(k1)
	k1.Key = "Dead"
	want := evs(k1,
		ptypes.CompositionEvent{Kind: ptypes.CompositionStart},
		ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: "´", Cursor: len("´")})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dead key:\n got %+v\nwant %+v", got, want)
	}
	if !ts.HasMarked() {
		t.Fatal("should be composing")
	}
	if l, n := ts.MarkedRange(); l != 0 || n != 1 {
		t.Fatalf("markedRange %d %d", l, n)
	}
	// E: commits "é".
	k2 := KeyEventFor(0x0E, "e", "e", 0, true, false)
	ts.BeginKey()
	ts.Insert("é")
	got = ts.EndKey(k2)
	k2.Key = "Process"
	want = evs(k2,
		ptypes.CompositionEvent{Kind: ptypes.CompositionEnd},
		ptypes.KeyEvent{Key: "é", Text: "é", Down: true},
		ptypes.KeyEvent{Key: "é", Down: false})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("commit:\n got %+v\nwant %+v", got, want)
	}
	if ts.HasMarked() {
		t.Fatal("composition should be over")
	}
	if l, _ := ts.MarkedRange(); l != nsNotFound {
		t.Fatal("markedRange should be NSNotFound")
	}
}

func TestTextStateDeadKeyThenOther(t *testing.T) {
	var ts textState
	ts.BeginKey()
	ts.SetMarked("´", 1, 0)
	ts.EndKey(ptypes.KeyEvent{Key: "Dead", Down: true})
	// "x" does not combine: the IME inserts "´" then "x" in one key.
	ts.BeginKey()
	ts.Insert("´")
	ts.Insert("x")
	got := ts.EndKey(KeyEventFor(0x07, "x", "x", 0, true, false))
	var text string
	for _, e := range got[1:] {
		if k, ok := e.(ptypes.KeyEvent); ok && k.Down {
			text += k.Text
		}
	}
	if got[0].(ptypes.KeyEvent).Key != "Process" || text != "´x" {
		t.Fatalf("got %+v", got)
	}
}

func TestTextStateCJK(t *testing.T) {
	var ts textState
	ts.BeginKey()
	ts.SetMarked("n", 1, 0)
	ts.EndKey(ptypes.KeyEvent{Key: "n", Down: true})
	ts.BeginKey()
	ts.SetMarked("に", 1, 0)
	got := ts.EndKey(ptypes.KeyEvent{Key: "i", Down: true})
	want := evs(ptypes.KeyEvent{Key: "Process", Down: true},
		ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: "に", Cursor: 3})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("update:\n got %+v\nwant %+v", got, want)
	}
	// Selection inside the preedit (UTF-16 → UTF-8 cursor).
	ts.SetMarked("日本語", 2, 1)
	got = ts.Take()
	if len(got) != 1 || got[0].(ptypes.CompositionEvent).Cursor != 6 {
		t.Fatalf("cursor %+v", got)
	}
	if l, n := ts.SelectedRange(); l != 2 || n != 1 {
		t.Fatalf("selectedRange %d %d", l, n)
	}
	// Out-of-range selection is clamped.
	ts.SetMarked("日本語", nsNotFound, nsNotFound)
	if l, n := ts.SelectedRange(); l != 3 || n != 0 {
		t.Fatalf("clamped selectedRange %d %d", l, n)
	}
	ts.Take()
	// unmarkText commits the marked text as is (outside a key press).
	ts.Unmark()
	got = ts.Take()
	want = evs(ptypes.CompositionEvent{Kind: ptypes.CompositionEnd},
		ptypes.KeyEvent{Key: "日本語", Text: "日本語", Down: true},
		ptypes.KeyEvent{Key: "日本語", Down: false})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unmark:\n got %+v\nwant %+v", got, want)
	}
}

func TestTextStateSubstring(t *testing.T) {
	var ts textState
	if _, _, _, ok := ts.Substring(0, 1); ok {
		t.Fatal("nothing marked")
	}
	ts.SetMarked("に😀ほ", 0, 0) // UTF-16: 1 + 2 + 1
	if s, l, n, ok := ts.Substring(1, 2); !ok || s != "😀" || l != 1 || n != 2 {
		t.Fatalf("got %q %d %d %v", s, l, n, ok)
	}
	if s, _, n, ok := ts.Substring(3, 99); !ok || s != "ほ" || n != 1 {
		t.Fatalf("clamp: %q %d %v", s, n, ok)
	}
	if _, _, _, ok := ts.Substring(4, 1); ok {
		t.Fatal("past end")
	}
	if _, _, _, ok := ts.Substring(nsNotFound, 1); ok {
		t.Fatal("NSNotFound")
	}
}

func TestTextStateCancelAndOutsideKey(t *testing.T) {
	var ts textState
	ts.SetMarked("abc", 3, 0)
	ts.SetMarked("", 0, 0) // user deleted the preedit
	got := ts.Take()
	want := evs(ptypes.CompositionEvent{Kind: ptypes.CompositionStart},
		ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: "abc", Cursor: 3},
		ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate},
		ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cancel:\n got %+v\nwant %+v", got, want)
	}
	// Dictation / character viewer: text without a key press.
	ts.Insert("😀")
	got = ts.Take()
	if len(got) != 2 || got[0].(ptypes.KeyEvent).Text != "😀" {
		t.Fatalf("outside key %+v", got)
	}
	// Take is empty during a key.
	ts.BeginKey()
	ts.SetMarked("x", 1, 0)
	if ts.Take() != nil {
		t.Fatal("Take during key")
	}
	ts.EndKey(ptypes.KeyEvent{})
	ts.Cancel()
	if ts.HasMarked() {
		t.Fatal("Cancel")
	}
	// Oversized input is bounded.
	big := make([]byte, maxMarkedText*2)
	for i := range big {
		big[i] = 'a'
	}
	ts.SetMarked(string(big), 0, 0)
	if len(ts.marked) > maxMarkedText {
		t.Fatal("marked text not bounded")
	}
}

func TestEventQueue(t *testing.T) {
	q := newIdleQueue(16)
	q.push(ptypes.MouseEvent{Kind: ptypes.MouseMove, X: 1})
	q.push(ptypes.MouseEvent{Kind: ptypes.MouseMove, X: 2})
	q.push(ptypes.KeyEvent{Key: "a", Down: true})
	q.push(ptypes.WheelEvent{DY: 1})
	q.push(ptypes.WheelEvent{DY: 2})
	q.push(ptypes.ResizeEvent{W: 1})
	q.push(ptypes.ResizeEvent{W: 2})
	q.push(ptypes.MouseEvent{Kind: ptypes.MouseMove, X: 3, Buttons: 1})
	want := evs(ptypes.MouseEvent{Kind: ptypes.MouseMove, X: 2}, ptypes.KeyEvent{Key: "a", Down: true},
		ptypes.WheelEvent{DY: 3}, ptypes.ResizeEvent{W: 2}, ptypes.MouseEvent{Kind: ptypes.MouseMove, X: 3, Buttons: 1})
	go q.run()
	var got []ptypes.Event
	timeout := time.After(5 * time.Second)
	for len(got) < len(want) {
		select {
		case e := <-q.out:
			got = append(got, e)
		case <-timeout:
			t.Fatalf("timeout, got %+v", got)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	q.close()
	q.close()
	if _, ok := <-q.out; ok {
		t.Fatal("channel should be closed")
	}
	q.push(ptypes.CloseEvent{}) // after close: ignored, no panic
}

// A blocked consumer must not block push, and close must not hang.
func TestEventQueueCloseWhileBlocked(t *testing.T) {
	q := newEventQueue(0)
	for i := 0; i < 100; i++ {
		q.push(ptypes.KeyEvent{Key: "a", Down: i%2 == 0})
	}
	done := make(chan struct{})
	go func() { q.close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("close hung")
	}
}

func TestEventQueueBounded(t *testing.T) {
	q := newIdleQueue(0) // no forwarder: inspect the pending items
	defer func() { go q.run(); q.close() }()
	for i := 0; i < hardQueueLimit+100; i++ {
		q.push(ptypes.KeyEvent{Key: "a", Down: i%2 == 0})
	}
	q.mu.Lock()
	n := len(q.items)
	q.mu.Unlock()
	if n > hardQueueLimit {
		t.Fatalf("queue grew to %d", n)
	}
	// Moves beyond the soft limit are dropped.
	if n < softQueueLimit {
		t.Fatalf("queue has %d < %d items", n, softQueueLimit)
	}
	q.mu.Lock()
	q.items = q.items[:softQueueLimit]
	q.mu.Unlock()
	q.push(ptypes.MouseEvent{Kind: ptypes.MouseDown})
	q.push(ptypes.MouseEvent{Kind: ptypes.MouseMove})
	q.mu.Lock()
	last := q.items[len(q.items)-1]
	q.mu.Unlock()
	if m, ok := last.(ptypes.MouseEvent); !ok || m.Kind != ptypes.MouseDown {
		t.Fatalf("last %+v", last)
	}
}

func TestMagnifyDelta(t *testing.T) {
	// zooming in (positive magnification) is a negative (upward) delta
	if d := MagnifyDelta(0.1, 1); d >= 0 || d < -9.6 || d > -9.4 {
		t.Fatalf("zoom in %v", d)
	}
	if d := MagnifyDelta(-0.1, 2); d <= 0 {
		t.Fatalf("zoom out %v", d)
	}
	for _, m := range []float64{0, -1, -5, math.NaN(), math.Inf(1)} {
		if d := MagnifyDelta(m, 1); d != 0 {
			t.Fatalf("MagnifyDelta(%v) = %v", m, d)
		}
	}
	if d := MagnifyDelta(1e300, 1e300); d != -maxWheelDelta {
		t.Fatalf("clamp %v", d)
	}
}
