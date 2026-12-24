package winprint

import "testing"

// Picking a standard paper drops a driver default's custom size and form
// name, which would override dmPaperSize.
func TestApplyClearsCustomPaperFields(t *testing.T) {
	p := &Printer{Papers: []Paper{{Name: "A4", ID: 9, W: 210, H: 297}}}
	for _, o := range []JobOptions{{PaperID: 9}, {PaperW: 210, PaperH: 297}} {
		d := newDevmode(0)
		d.set16(dmOffPaperSize, 256, dmPaperSize)
		d.set16(dmOffPaperWidth, 1000, dmPaperWidth)
		d.set16(dmOffPaperLength, 1500, dmPaperLength)
		d.set16(dmOffOrientation, 1, dmFormName) // just the flag
		d.apply(o, p)
		if f := d.fields(); f&(dmPaperWidth|dmPaperLength|dmFormName) != 0 || f&dmPaperSize == 0 || d.i16(dmOffPaperSize) != 9 {
			t.Errorf("%+v: fields %#x paper %d", o, f, d.i16(dmOffPaperSize))
		}
	}
	// a custom size keeps width/length but drops the form name
	d := newDevmode(0)
	d.set16(dmOffOrientation, 1, dmFormName)
	d.apply(JobOptions{PaperW: 123, PaperH: 456}, p)
	if f := d.fields(); f&dmFormName != 0 || f&(dmPaperWidth|dmPaperLength) != dmPaperWidth|dmPaperLength {
		t.Errorf("custom size fields %#x", f)
	}
}
