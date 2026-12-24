package pdfread

import (
	"bytes"
	"errors"
	"runtime"
	"testing"
)

// Regression tests for G4 of the 2026-12-24 fuzz-gap static review:
// ASCIIHexDecode ignored the chain's remaining allowance, reserving half
// the raw stream before looking at a byte, and MaxStreamBytes was only
// enforced after the fact (with a task budget) or not at all (without).

func allocDuring(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func filterTestDoc(t *testing.T) *Document {
	t.Helper()
	doc, err := Open(buildPDF([]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [] /Count 0 >>"}, ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestASCIIHexObeysBudget(t *testing.T) {
	doc := filterTestDoc(t)
	big := bytes.Repeat([]byte("4142 "), 2<<20) // 10 MiB raw, 4 MiB decoded

	// A nearly exhausted task budget fails before allocating from the
	// raw size.
	b := &Budget{MaxDecoded: 64}
	var err error
	n := allocDuring(func() { _, err = doc.Decode(NewInlineStream(Dict{"Filter": Name("ASCIIHexDecode")}, big), b) })
	t.Logf("near-exhausted budget: allocated %d KiB, err %v", n>>10, err)
	if !errors.Is(err, ErrBudget) {
		t.Errorf("err = %v, want ErrBudget", err)
	}
	if n > 256<<10 {
		t.Errorf("allocated %d KiB for a 64-byte allowance", n>>10)
	}

	// An early end marker: the output is sized from the digits before it.
	early := append([]byte("41>"), big...)
	var out []byte
	n = allocDuring(func() {
		out, err = doc.Decode(NewInlineStream(Dict{"Filter": Name("ASCIIHexDecode")}, early), &Budget{})
	})
	t.Logf("early '>': allocated %d KiB", n>>10)
	if err != nil || string(out) != "A" {
		t.Errorf("early '>': %q, %v", out, err)
	}
	if n > 256<<10 {
		t.Errorf("early '>': allocated %d KiB for one byte of output", n>>10)
	}

	// The per-stage cap holds without a task budget (decodeChain passes
	// MaxStreamBytes as maxOut): checked here on the helper with a small
	// cap, which is what a nil budget hands it.
	if _, err := asciiHexDecodeMax([]byte("41424344454>"), 5); !errors.Is(err, ErrBudget) {
		t.Errorf("6 bytes under a 5-byte cap: err = %v", err)
	}
	if got, err := asciiHexDecodeMax([]byte("4142434445 4>"), 6); err != nil || string(got) != "ABCDE@" {
		t.Errorf("6 bytes under a 6-byte cap: %q %v", got, err)
	}
	if got := asciiHexDecode([]byte("48 65 6c6C6f7>")); string(got) != "Hellop" {
		t.Errorf("asciiHexDecode = %q", got)
	}
}

// ASCII85 'z' groups and full groups may not overshoot maxOut.
func TestASCII85ExactCap(t *testing.T) {
	if _, err := ascii85DecodeMax([]byte("zz~>"), 7); !errors.Is(err, ErrBudget) {
		t.Errorf("8 bytes under a 7-byte cap: %v", err)
	}
	if got, err := ascii85DecodeMax([]byte("zz~>"), 8); err != nil || len(got) != 8 {
		t.Errorf("8 bytes under an 8-byte cap: %d %v", len(got), err)
	}
	if _, err := ascii85DecodeMax([]byte("87cURD]i,\"Ebo7~>"), 10); !errors.Is(err, ErrBudget) {
		t.Errorf("11 bytes under a 10-byte cap: %v", err)
	}
}

// An exhausted budget (0 bytes left) must not reach the CCITT and JBIG2
// decoders as "0 = default cap".
func TestBilevelExhaustedBudget(t *testing.T) {
	doc := filterTestDoc(t)
	for _, f := range []Name{"CCITTFaxDecode", "JBIG2Decode"} {
		b := &Budget{MaxDecoded: 16}
		if err := b.ChargeDecoded(16); err != nil {
			t.Fatal(err)
		}
		s := NewInlineStream(Dict{"Filter": f, "Width": 64, "Height": 64}, []byte{0, 0, 0, 1, 0x30, 0, 1, 0, 0, 0, 0x13})
		if _, err := doc.Decode(s, b); !errors.Is(err, ErrBudget) {
			t.Errorf("%s with 0 bytes left: err = %v, want ErrBudget", f, err)
		}
	}
}
