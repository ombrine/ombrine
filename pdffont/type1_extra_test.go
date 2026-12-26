package pdffont

import (
	"bytes"
	"fmt"
	"math"
	"testing"
)

func TestType1ISOLatin1Encoding(t *testing.T) {
	f := testFont()
	f.encoding = "ISOLatin1Encoding def"
	ft, err := ParseType1(f.binary())
	if err != nil {
		t.Fatal(err)
	}
	enc := ft.Encoding()
	checks := map[int]string{
		0x20: "space",
		0x27: "quoteright",
		0x2D: "minus",
		0x41: "A",
		0x60: "quoteleft",
		0x7F: "",
		0x8F: "",
		0x90: "dotlessi",
		0x91: "grave",
		0x92: "acute",
		0x98: "dieresis",
		0x99: "",
		0x9A: "ring",
		0x9B: "cedilla",
		0x9C: "",
		0x9D: "hungarumlaut",
		0x9E: "ogonek",
		0x9F: "caron",
		0xA0: "space",
		0xA1: "exclamdown",
		0xAD: "hyphen",
		0xC0: "Agrave",
		0xC6: "AE",
		0xD7: "multiply",
		0xDF: "germandbls",
		0xE9: "eacute",
		0xF7: "divide",
		0xFF: "ydieresis",
	}
	for code, want := range checks {
		if got := enc[code]; got != want {
			t.Errorf("ISOLatin1Encoding[0x%02X] = %q, want %q", code, got, want)
		}
	}
}

// mmFont returns a Type 1 font cleartext + eexec with the given /WeightVector.
func mmFont(weightVec string, glyphName string, cs []byte) []byte {
	f := &t1Font{name: "MMTest"}
	f.glyph(".notdef", csEnc(0, 250, opHsbw, opEnd))
	f.glyph(glyphName, cs)
	clear := f.cleartext()
	if weightVec != "" {
		clear = bytes.Replace(clear,
			[]byte("/FontType 1 def\n"),
			[]byte(fmt.Sprintf("/FontType 1 def\n/WeightVector %s def\n", weightVec)),
			1)
	}
	return append(append(clear, f.eexec()...), t1Trailer...)
}

func TestType1MultipleMaster(t *testing.T) {
	// 2-master glyph:
	// hsbw: master0 = (20, 400), master1 = (60, 800) -> deltas = (+40, +400)
	// hlineto: master0 = 100, master1 = 300 -> delta = +200
	// With WeightVector [0.25 0.75]:
	//   sbx = 20 + 0.75*40 = 50
	//   wx  = 400 + 0.75*400 = 700
	//   dx  = 100 + 0.75*200 = 250
	cs2 := csEnc(
		20, 400, 40, 400, 4, 15, opOther, opPop, opPop, opHsbw,
		0, 0, opRmove,
		100, 200, 2, 14, opOther, opPop, opHline,
		100, opVline,
		-250, opHline,
		opClose, opEnd,
	)
	ft, err := ParseType1(mmFont("[0.25 0.75]", "A", cs2))
	if err != nil {
		t.Fatal(err)
	}
	segs, w, err := ft.Glyph("A")
	if err != nil {
		t.Fatal(err)
	}
	if w != 700 {
		t.Errorf("2-master width = %v, want 700", w)
	}
	want := "M50,0 L300,0 L300,100 L50,100 L50,0"
	if got := segStr(segs); got != want {
		t.Errorf("2-master outline:\n got %s\nwant %s", got, want)
	}

	// 4-master (2-axis) glyph with OtherSubr 15 (2 results):
	// WeightVector [0.1 0.2 0.3 0.4]
	// rmoveto: base=(10, 20), dx deltas=(100, 200, 300), dy deltas=(10, 20, 30)
	// x = 10 + 0.2*100 + 0.3*200 + 0.4*300 = 10 + 20 + 60 + 120 = 210
	// y = 20 + 0.2*10 + 0.3*20 + 0.4*30 = 20 + 2 + 6 + 12 = 40
	cs4 := csEnc(
		0, 500, opHsbw,
		10, 20, 100, 200, 300, 10, 20, 30, 8, 15, opOther, opPop, opPop, opRmove,
		50, opHline, 50, opVline, opClose, opEnd,
	)
	ft4, err := ParseType1(mmFont("[0.1 0.2 0.3 0.4]", "B", cs4))
	if err != nil {
		t.Fatal(err)
	}
	segs4, _, err := ft4.Glyph("B")
	if err != nil {
		t.Fatal(err)
	}
	want4 := "M210,40 L260,40 L260,90 L210,40"
	if got := segStr(segs4); got != want4 {
		t.Errorf("4-master outline:\n got %s\nwant %s", got, want4)
	}

	// 16-master (4-axis) OtherSubr 18 (6 results = 96 operands + 2 = 98 stack slots).
	var items []any
	items = append(items, 0, 500, opHsbw, 0, 0, opRmove)
	// 6 base values: 10, 0, 20, 30, 10, 0
	items = append(items, 10, 0, 20, 30, 10, 0)
	// 6 * 15 = 90 deltas: put +160 on master 15 for first coord only, 0 elsewhere
	for r := 0; r < 6; r++ {
		for m := 0; m < 15; m++ {
			if r == 0 && m == 14 {
				items = append(items, 160)
			} else {
				items = append(items, 0)
			}
		}
	}
	items = append(items, 96, 18, opOther, opPop, opPop, opPop, opPop, opPop, opPop, opRRcrv, opClose, opEnd)
	w16 := "[0.5 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0.5]"
	ft16, err := ParseType1(mmFont(w16, "C", csEnc(items...)))
	if err != nil {
		t.Fatal(err)
	}
	segs16, _, err := ft16.Glyph("C")
	if err != nil {
		t.Fatal(err)
	}
	// dx1 = 10 + 0.5*160 = 90 -> c1=(90,0), c2=(110,30), end=(120,30)
	want16 := "M0,0 C90,0,110,30,120,30 L0,0"
	if got := segStr(segs16); got != want16 {
		t.Errorf("16-master outline:\n got %s\nwant %s", got, want16)
	}

	// Hostile huge WeightVector causing overflow must fail cleanly (not NaN/Inf/panic).
	ftBad, err := ParseType1(mmFont("[0 1e300]", "A", csEnc(
		0, 500, opHsbw, 0, 0, opRmove,
		0, 1000000000, 2, 14, opOther, opPop, opHline, opClose, opEnd,
	)))
	if err != nil {
		t.Fatal(err)
	}
	segsBad, _, err := ftBad.Glyph("A")
	if err == nil {
		for _, s := range segsBad {
			for _, p := range s.Args {
				if math.IsInf(p.X, 0) || math.IsNaN(p.X) || math.IsInf(p.Y, 0) || math.IsNaN(p.Y) {
					t.Fatalf("non-finite point emitted: %+v", p)
				}
			}
		}
	}

	// MM stack overflow (>128 pushes) must still fail cleanly with ErrFormat.
	var push []any
	for i := 0; i < 140; i++ {
		push = append(push, 1)
	}
	ftOver, err := ParseType1(mmFont("[0.5 0.5]", "A", csEnc(push...)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ftOver.Glyph("A"); err == nil {
		t.Errorf("MM stack overflow: expected error, got nil")
	}
}
