package windows

import (
	"testing"
	"time"
)

func bgraImage(w, h, stride int, fill byte) []byte {
	pix := make([]byte, stride*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := y*stride + x*4
			pix[o], pix[o+1], pix[o+2], pix[o+3] = fill, fill, fill, 0xff
		}
	}
	return pix
}

func paintRect(pix []byte, stride, x0, y0, x1, y1 int, b, g, r byte) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			o := y*stride + x*4
			pix[o], pix[o+1], pix[o+2] = b, g, r
		}
	}
}

func TestBlankFrame(t *testing.T) {
	const w, h = 1920, 1080
	stride := w*4 + 64
	black := bgraImage(w, h, stride, 0)
	if !blankFrame(black, stride, w, h) {
		t.Fatal("black frame not blank")
	}
	// near-black noise (dithering, limited range) still counts as black
	if !blankFrame(bgraImage(w, h, stride, 3), stride, w, h) {
		t.Fatal("near-black frame not blank")
	}
	// a pointer (48x48 at 150%) on a black frame is still blank
	withPtr := bgraImage(w, h, stride, 0)
	paintRect(withPtr, stride, 900, 500, 948, 548, 255, 255, 255)
	if !blankFrame(withPtr, stride, w, h) {
		t.Fatal("black frame with pointer not blank")
	}
	// a taskbar on a black wallpaper is content
	bar := bgraImage(w, h, stride, 0)
	paintRect(bar, stride, 0, h-48, w, h, 40, 40, 40)
	if blankFrame(bar, stride, w, h) {
		t.Fatal("taskbar frame counted as blank")
	}
	// a desktop is content
	if blankFrame(bgraImage(w, h, stride, 0x80), stride, w, h) {
		t.Fatal("grey frame counted as blank")
	}
	// a single coloured channel is content
	red := bgraImage(w, h, stride, 0)
	paintRect(red, stride, 0, 0, w, h, 0, 0, 200)
	if blankFrame(red, stride, w, h) {
		t.Fatal("red frame counted as blank")
	}
	// tiny frames sample every pixel
	if !blankFrame(bgraImage(3, 2, 12, 0), 12, 3, 2) || blankFrame(bgraImage(3, 2, 12, 9), 12, 3, 2) {
		t.Fatal("tiny frame misclassified")
	}
}

func TestBlankFrameMalformed(t *testing.T) {
	pix := make([]byte, 100)
	for _, c := range []struct{ stride, w, h int }{
		{0, 0, 0}, {16, 4, 0}, {8, 4, 1}, {16, 4, 100}, {-4, 4, 4}, {1 << 20, 1 << 16, 1},
	} {
		if blankFrame(pix, c.stride, c.w, c.h) {
			t.Errorf("malformed %+v counted as blank", c)
		}
	}
	if blankFrame(nil, 4, 1, 1) {
		t.Error("nil pixels counted as blank")
	}
}

func TestBlankProbe(t *testing.T) {
	t0 := time.Unix(1000, 0)
	// content at once: deliver, probe over
	var p blankProbe
	if v := p.observe(t0, false); v != blankDeliver || p.probing() {
		t.Fatalf("content frame: %v probing %v", v, p.probing())
	}
	if v := p.observe(t0.Add(time.Second), true); v != blankDeliver {
		t.Fatalf("after decision: %v", v)
	}

	// blank then content (a first black frame while starting up)
	p = blankProbe{}
	if v := p.observe(t0, true); v != blankHold {
		t.Fatalf("first blank: %v", v)
	}
	if v := p.observe(t0.Add(300*time.Millisecond), false); v != blankDeliver || p.probing() {
		t.Fatalf("content after blank: %v", v)
	}

	// sustained blank: hold, then ask GDI after blankProbeTime
	p = blankProbe{}
	for i := 0; i < 29; i++ {
		if v := p.observe(t0.Add(time.Duration(i)*33*time.Millisecond), true); v != blankHold {
			t.Fatalf("frame %d: %v", i, v)
		}
	}
	if v := p.observe(t0.Add(blankProbeTime), true); v != blankAskGDI {
		t.Fatalf("after probe time: %v", v)
	}
	if !p.settle(false) || p.probing() {
		t.Fatal("GDI shows content: must fall back")
	}

	// a really black screen: GDI agrees, keep the path
	p = blankProbe{}
	p.observe(t0, true)
	if v := p.observe(t0.Add(2*blankProbeTime), true); v != blankAskGDI {
		t.Fatalf("static black: %v", v)
	}
	if p.settle(true) {
		t.Fatal("GDI black too: must not fall back")
	}
	if v := p.observe(t0.Add(3*blankProbeTime), true); v != blankDeliver {
		t.Fatalf("after settle: %v", v)
	}

}
