package pdfrender

import (
	"math"
	"testing"

	"browser/pdfform"
	"browser/pdfread"
)

// OutlineWidth (layout's cheap measure, pdfform.OutlineMeasurer) agrees
// with the advance Outline returns.
func TestOutlineWidthMatchesOutline(t *testing.T) {
	d, err := pdfread.Open(pageDoc("", "<<>>"), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ff := New(d, Options{}).FormFonts()
	var _ pdfform.OutlineMeasurer = ff
	for _, s := range []string{"Ω", "ΩΩΩ αβγ", "日本語"} {
		ops, w := ff.Outline(s)
		if ops == nil {
			t.Skip("no system face")
		}
		if mw := ff.OutlineWidth(s); math.Abs(mw-w) > 1e-6 {
			t.Errorf("%q: OutlineWidth %v, Outline %v", s, mw, w)
		}
	}
	if ff.OutlineWidth("") != 0 {
		t.Error("empty string has a width")
	}
}
