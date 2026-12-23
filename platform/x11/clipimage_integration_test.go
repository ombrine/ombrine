package x11

import (
	"strings"
	"testing"
	"time"
)

// "Copy image": the CLIPBOARD offers image/png (and only that) while it
// holds an image; text writes replace it.
func TestX11ClipboardImage(t *testing.T) {
	a, ela := openTest(t, 50, 50)
	b, elb := openTest(t, 50, 50)
	waitExpose(t, a)
	waitExpose(t, b)
	drainEvents(a)
	drainEvents(b)
	// the payload is ASCII so convertSel's text decoding keeps it intact
	small := "\x89PNG-like small payload"
	big := strings.Repeat("0123456789abcdef", 1<<16) // 1 MiB: served with INCR
	for _, data := range []string{small, big} {
		if err := a.WriteClipboardImage([]byte(data)); err != nil {
			t.Fatal(err)
		}
		a.clip.mu.Lock()
		pngAtom := a.clip.pngAtom
		a.clip.mu.Unlock()
		if pngAtom == 0 {
			t.Fatal("image/png not interned")
		}
		b.clip.rmu.Lock()
		got, err := b.convertSel(b.atoms.clipboard, pngAtom)
		_, textErr := b.convertSel(b.atoms.clipboard, b.atoms.utf8String)
		b.clip.rmu.Unlock()
		if err != nil || got != data && !(data == small && got == strings.ToValidUTF8(small, "\uFFFD")) {
			t.Fatalf("image/png: %d bytes, %v (want %d)", len(got), err, len(data))
		}
		if textErr != ErrClipboardEmpty {
			t.Errorf("UTF8_STRING while holding an image: %v", textErr)
		}
	}
	// TARGETS lists image/png
	b.clip.rmu.Lock()
	c := b.c
	drain(b.clip.notify)
	r := newReq(opConvertSelection, 0, 20).u32(b.id).u32(b.atoms.clipboard).u32(b.atoms.targets).u32(b.atoms.clipProp).u32(0)
	if err := c.sendVoid(r); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.clip.notify:
	case <-time.After(3 * time.Second):
		t.Fatal("no SelectionNotify for TARGETS")
	}
	typ, format, val, _, err := c.getProperty(b.id, b.atoms.clipProp, true, 0, 0, 64)
	b.clip.rmu.Unlock()
	if err != nil || typ != atomAtom || format != 32 || len(val) != 8 || le.Uint32(val[4:]) != a.clip.pngAtom {
		t.Errorf("TARGETS: typ %d format %d %x %v", typ, format, val, err)
	}
	// a text write replaces the image
	if err := a.WriteClipboard("text again"); err != nil {
		t.Fatal(err)
	}
	if got, err := b.ReadClipboard(); err != nil || got != "text again" {
		t.Errorf("text after image: %q %v", got, err)
	}
	if err := a.WriteClipboardImage(nil); err == nil {
		t.Error("empty image accepted")
	}
	time.Sleep(50 * time.Millisecond)
	if msgs := append(ela.get(), elb.get()...); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}
