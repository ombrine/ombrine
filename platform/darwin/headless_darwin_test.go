//go:build darwin && !ios

package darwin

// Headless darwin tests: they need the Objective-C runtime, Foundation
// and CoreGraphics but no WindowServer connection, so they run over SSH
// (e.g. on an Apple Silicon host without a GUI session). They check the
// parts most likely to break: purego's objc_msgSend struct ABI (NSRect /
// NSRange / NSPoint arguments and returns, both calling into
// Objective-C and being called back), class creation, NSString
// conversion and the CoreGraphics image path.

import (
	"errors"
	"image"
	"runtime"
	"sync"
	"testing"
	"unsafe"
)

func mustLoad(t *testing.T) {
	t.Helper()
	if err := load(); err != nil {
		t.Fatalf("load: %v", err)
	}
}

func TestHeadlessLoad(t *testing.T) {
	mustLoad(t)
	for _, c := range []string{"NSObject", "NSString", "NSApplication", "NSWindow", "NSView", "NSEvent",
		"NSCursor", "NSPasteboard", "NSMenu", "NSMenuItem", "NSTrackingArea", "NSImage", "NSArray",
		"NSAttributedString", "NSGraphicsContext", "NSValue", "NSAppearance", "NSDistributedNotificationCenter"} {
		if class(c) == 0 {
			t.Errorf("class %s not found", c)
		}
	}
	if mainQueue == 0 {
		t.Error("_dispatch_main_q not resolved")
	}
	if nsPasteboardTypeString == 0 {
		t.Error("NSPasteboardTypeString not resolved")
	}
	if kCGColorSpaceSRGB == 0 {
		t.Error("kCGColorSpaceSRGB not resolved")
	}
	if objc_getProtocol("NSTextInputClient") == 0 {
		t.Error("protocol NSTextInputClient not found: interpretKeyEvents: would not reach insertText:")
	}
	t.Logf("GUI session available: %v, arch %s", GUIAvailable(), runtime.GOARCH)
}

func TestHeadlessNotMainThread(t *testing.T) {
	mustLoad(t)
	if IsMainThread() {
		t.Fatal("test goroutines must not run on the main thread")
	}
	if app.running.Load() {
		t.Skip("event loop running (GUI mode)")
	}
	if err := mainSync(func() {}); !errors.Is(err, ErrNoMainLoop) {
		t.Fatalf("mainSync without loop: %v", err)
	}
	if _, err := Open("x", 10, 10); err == nil {
		t.Fatal("Open without RunMain must fail")
	}
}

func TestHeadlessNSString(t *testing.T) {
	mustLoad(t)
	withPool(func() {
		for _, s := range []string{"", "a", "héllo ✓ 世界 😀", "nul\x00inside"} {
			if got := goString(nsString(s)); got != s {
				t.Errorf("roundtrip %q -> %q", s, got)
			}
		}
		if got := goString(nsString("a\xffb")); got != "a\uFFFDb" {
			t.Errorf("invalid UTF-8: %q", got)
		}
		// NSAttributedString is unwrapped.
		as := msg(msg(class("NSAttributedString"), "alloc"), "initWithString:", nsString("attr"))
		if got := goString(as); got != "attr" {
			t.Errorf("attributed: %q", got)
		}
		release(as)
	})
}

// Values recorded by the ABI test class.
var abi struct {
	mu        sync.Mutex
	str       string
	sel, repl nsRange
}

func defineABIClass(t *testing.T) uintptr {
	t.Helper()
	c, err := defineClass("BrowserGoABITest", "NSObject", nil, []method{
		{"rectPlusOne:", func(self, cmd uintptr, r nsRect) nsRect {
			return nsRect{r.X + 1, r.Y + 1, r.W + 1, r.H + 1}
		}, encRect + "@:" + encRect},
		{"rangeSwap:", func(self, cmd uintptr, r nsRange) nsRange {
			return nsRange{r.Len, r.Loc}
		}, encRange + "@:" + encRange},
		// Same shape as setMarkedText:selectedRange:replacementRange:.
		{"marked:sel:repl:", func(self, cmd, s uintptr, sel, repl nsRange) {
			abi.mu.Lock()
			abi.str, abi.sel, abi.repl = goString(s), sel, repl
			abi.mu.Unlock()
		}, "v@:@" + encRange + encRange},
		// Same shape as firstRectForCharacterRange:actualRange:.
		{"first:actual:", func(self, cmd uintptr, r nsRange, actual *nsRange) nsRect {
			if actual != nil {
				*actual = nsRange{r.Loc + 1, r.Len + 1}
			}
			return nsRect{float64(r.Loc), float64(r.Len), 10.5, 20.25}
		}, encRect + "@:" + encRange + "^" + encRange},
		// Same shape as characterIndexForPoint:.
		{"pointIndex:", func(self, cmd uintptr, p nsPoint) uint64 {
			return uint64(p.X*1000 + p.Y)
		}, "Q@:" + encPoint},
		{"yes", func(self, cmd uintptr) bool { return true }, "B@:"},
		{"panics", func(self, cmd uintptr) (r uint64) {
			defer recoverCallback("panics")
			r = 7
			panic("boom")
		}, "Q@:"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// markedArgs builds the arguments of a call shaped like
// setMarkedText:selectedRange:replacementRange: (id, NSRange, NSRange).
// purego v0.11.3 splits the second NSRange between r9 and the stack when
// calling into C on amd64 (SysV puts it entirely on the stack); a filler
// word that occupies r9 works around that. Only tests call such methods
// from Go: in production AppKit calls them, and purego's callback side
// reads the struct correctly.
func markedArgs(str uintptr, selRange, repl nsRange) []any {
	if runtime.GOARCH == "amd64" {
		return []any{str, selRange, uintptr(0), repl}
	}
	return []any{str, selRange, repl}
}

func TestHeadlessStructABI(t *testing.T) {
	mustLoad(t)
	c := defineABIClass(t)
	withPool(func() {
		obj := msg(msg(c, "alloc"), "init")
		defer release(obj)

		r := sendRect(obj, sel("rectPlusOne:"), nsRect{1.5, 2.5, 3.5, 4.5})
		if r != (nsRect{2.5, 3.5, 4.5, 5.5}) {
			t.Errorf("rectPlusOne: %+v", r)
		}
		rg := sendRange(obj, sel("rangeSwap:"), nsRange{3, 1 << 40})
		if rg != (nsRange{1 << 40, 3}) {
			t.Errorf("rangeSwap: %+v", rg)
		}
		send(obj, sel("marked:sel:repl:"), markedArgs(nsString("にほ"), nsRange{2, 0}, nsRange{nsNotFound, 0})...)
		abi.mu.Lock()
		if abi.str != "にほ" || abi.sel != (nsRange{2, 0}) || abi.repl != (nsRange{nsNotFound, 0}) {
			t.Errorf("marked: %q %+v %+v", abi.str, abi.sel, abi.repl)
		}
		abi.mu.Unlock()
		var actual nsRange
		fr := sendRect(obj, sel("first:actual:"), nsRange{4, 5}, unsafe.Pointer(&actual))
		if fr != (nsRect{4, 5, 10.5, 20.25}) || actual != (nsRange{5, 6}) {
			t.Errorf("first:actual: %+v %+v", fr, actual)
		}
		if n := send(obj, sel("pointIndex:"), nsPoint{12, 34}); n != 12034 {
			t.Errorf("pointIndex: %d", n)
		}
		if !msgBool(obj, "yes") {
			t.Error("BOOL return")
		}
		// A panicking callback must return normally to Objective-C.
		_ = send(obj, sel("panics"))
	})
}

// Struct arguments/returns of real Cocoa methods (NSValue geometry).
func TestHeadlessCocoaStructs(t *testing.T) {
	mustLoad(t)
	withPool(func() {
		nv := class("NSValue")
		in := nsRect{-1.25, 2.5, 640, 480.75}
		if got := sendRect(msg(nv, "valueWithRect:", in), sel("rectValue")); got != in {
			t.Errorf("rect: %+v", got)
		}
		pt := nsPoint{3.5, -7}
		if got := sendPoint(msg(nv, "valueWithPoint:", pt), sel("pointValue")); got != pt {
			t.Errorf("point: %+v", got)
		}
		sz := nsSize{800, 600}
		if got := sendSize(msg(nv, "valueWithSize:", sz), sel("sizeValue")); got != sz {
			t.Errorf("size: %+v", got)
		}
		rg := nsRange{7, 9}
		if got := sendRange(msg(nv, "valueWithRange:", rg), sel("rangeValue")); got != rg {
			t.Errorf("range: %+v", got)
		}
		// CGFloat return.
		num := msg(class("NSNumber"), "numberWithDouble:", 2.75)
		if f := msgF64(num, "doubleValue"); f != 2.75 {
			t.Errorf("double: %v", f)
		}
	})
}

// newBitmap creates a premultiplied BGRA bitmap context.
func newBitmap(t *testing.T, w, h int) (uintptr, []byte) {
	t.Helper()
	ctx := cgBitmapContextCreate(nil, uintptr(w), uintptr(h), 8, uintptr(4*w), colorSpace(), bitmapInfoPremultiplied)
	if ctx == 0 {
		t.Fatal("CGBitmapContextCreate failed")
	}
	p := cgBitmapContextGetData(ctx)
	if p == nil {
		t.Fatal("no bitmap data")
	}
	return ctx, unsafe.Slice((*byte)(p), 4*w*h)
}

func testStore(w, h int) []byte {
	store := make([]byte, 4*w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := 4 * (y*w + x)
			store[o], store[o+1], store[o+2], store[o+3] = byte(40*x+10), byte(50*y+5), byte(x*y+1), 0x80
		}
	}
	return store
}

// The store→CGImage path, drawn into a bitmap context and read back:
// row 0 of the bitmap memory is the top row.
func TestHeadlessRegionImage(t *testing.T) {
	mustLoad(t)
	const sw, sh = 5, 4
	store := testStore(sw, sh)
	r := image.Rect(1, 1, 4, 3)
	img := regionImage(store, sw, r)
	if img == 0 {
		t.Fatal("regionImage failed")
	}
	defer cgImageRelease(img)
	ctx, data := newBitmap(t, r.Dx(), r.Dy())
	defer cgContextRelease(ctx)
	cgContextSetBlendMode(ctx, cgBlendModeCopy)
	cgContextDrawImage(ctx, nsRect{0, 0, float64(r.Dx()), float64(r.Dy())}, img)
	for y := 0; y < r.Dy(); y++ {
		for x := 0; x < r.Dx(); x++ {
			so := 4 * ((y+r.Min.Y)*sw + x + r.Min.X)
			do := 4 * (y*r.Dx() + x)
			got := data[do : do+4]
			want := []byte{store[so+2], store[so+1], store[so], 0xFF}
			if string(got) != string(want) {
				t.Fatalf("pixel %d,%d: got %v want %v", x, y, got, want)
			}
		}
	}
}

// drawStore into a context set up like a flipped NSView (y down): the
// image must not come out upside down, and only the dirty rect is
// touched. Also exercises Retina scaling (scale 2: 1 point = 2 px).
func TestHeadlessDrawStoreFlipped(t *testing.T) {
	mustLoad(t)
	for _, scale := range []float64{1, 2} {
		const pw, ph = 6, 4
		w := &Window{pxW: pw, pxH: ph, scale: scale, store: testStore(pw, ph)}
		ctx, data := newBitmap(t, pw, ph)
		for i := range data {
			data[i] = 0
		}
		// The bitmap is in pixels; emulate a flipped view in points.
		cgContextTranslateCTM(ctx, 0, ph)
		cgContextScaleCTM(ctx, scale, -scale)
		dirty := image.Rect(2, 0, 6, 4) // px
		p := PxToPoints(dirty, scale)
		w.drawStore(ctx, nsRect{p.X, p.Y, p.W, p.H})
		for y := 0; y < ph; y++ {
			for x := 0; x < pw; x++ {
				o := 4 * (y*pw + x)
				got := data[o : o+4]
				var want []byte
				if image.Pt(x, y).In(dirty) {
					want = []byte{w.store[o+2], w.store[o+1], w.store[o], 0xFF}
				} else {
					want = []byte{0, 0, 0, 0}
				}
				if string(got) != string(want) {
					t.Fatalf("scale %v pixel %d,%d: got %v want %v", scale, x, y, got, want)
				}
			}
		}
		cgContextRelease(ctx)
	}
}

func TestHeadlessIconImage(t *testing.T) {
	mustLoad(t)
	src := image.NewRGBA(image.Rect(0, 0, 16, 16))
	pix, w, h := PremultipliedBGRA(src)
	img := newCGImage(pix, w, h, 4*w, false)
	if img == 0 {
		t.Fatal("newCGImage failed")
	}
	cgImageRelease(img)
	if newCGImage(pix, w, h, 1, false) != 0 || newCGImage(pix[:10], w, h, 4*w, false) != 0 {
		t.Fatal("bad sizes must be rejected")
	}
}
