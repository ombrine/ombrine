package ipp

import "testing"

// A hostile printer's copies-supported upper bound must not make
// MaxCopies negative (0 means unknown).
func TestReviewNegativeMaxCopies(t *testing.T) {
	for _, hi := range []int32{-1154403783, -1, 0} {
		g := &Group{Tag: TagPrinterGroup, Attrs: []Attribute{{Name: "copies-supported", Values: []Value{{Tag: TagRange, Range: [2]int32{1, hi}}}}}}
		if p := printerFrom(g); p.MaxCopies != 0 {
			t.Errorf("copies-supported 1-%d: MaxCopies = %d, want 0", hi, p.MaxCopies)
		}
	}
	g := &Group{Tag: TagPrinterGroup, Attrs: []Attribute{{Name: "copies-supported", Values: []Value{{Tag: TagRange, Range: [2]int32{1, 1 << 30}}}}}}
	if p := printerFrom(g); p.MaxCopies != 9999 {
		t.Errorf("huge copies-supported: MaxCopies = %d, want 9999", p.MaxCopies)
	}
}

// MediaName never returns a name MediaSize cannot parse back (tiny
// dimensions used to print as "0").
func TestReviewMediaNameTinyDimension(t *testing.T) {
	if n := MediaName(0.004748214285714284, 1715.7333333333333); n != "" {
		if _, _, ok := MediaSize(n); !ok {
			t.Fatalf("MediaName = %q, which MediaSize rejects", n)
		}
	}
}
