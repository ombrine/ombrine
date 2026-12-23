package vt

import (
	"bytes"
	"testing"
)

// T-5 (security review 3): in ASCII mode the screen writes no byte
// >= 0x80 (UTF-8 continuation bytes 0x80-0x9F are C1 controls to a
// terminal that is not in UTF-8 mode: "\u011d52;c;QUJD\u011c" would be
// an OSC 52 clipboard write there).
func TestSec3ScreenASCII(t *testing.T) {
	var out bytes.Buffer
	s := NewScreen(&out, 40, 3, Mono)
	s.SetASCII(true)
	s.Text(0, 0, "\u011d52;c;QUJD\u011c \u011b31m e\u0301", 0, 0, 0)
	s.Text(0, 1, "\u4e2d\u6587\u2026", 0, 0, 0)
	s.Set(0, 2, Cell{R: '\u250c'})
	s.Set(1, 2, Cell{R: '\u2500'})
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	raw := out.Bytes()
	if i := bytes.IndexFunc(raw, func(r rune) bool { return r >= 0x80 }); i >= 0 {
		t.Fatalf("non-ASCII byte at %d: %q", i, raw)
	}
	if !bytes.Contains(raw, []byte("?52;c;QUJD? ?31m e")) || !bytes.Contains(raw, []byte("+-")) {
		t.Fatalf("stand-ins missing: %q", raw)
	}
}
