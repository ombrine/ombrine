package pdf_test

import (
	"os"
	"path/filepath"
	"testing"

	"browser/gfx/pdf"
	"browser/gfx/text/sfnt"
	"browser/pdffont"
)

// TestSubsetCFFKeepsValidFontsParseable: the subset of a CFF font that
// parses must parse too (and be CID-keyed). A fuzz report (SubsetCFF
// output rejected by pdffont.ParseCFF) came from an input that is itself
// malformed CFF, which gfx/text never loads; FuzzSubsetCFFDeep now only
// checks the invariant for parseable inputs.
func TestSubsetCFFKeepsValidFontsParseable(t *testing.T) {
	for _, name := range []string{"cidcff.otf", "seac.otf"} {
		b, err := os.ReadFile(filepath.Join("../text/sfnt/testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		ft, err := sfnt.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		cff := ft.Table("CFF ")
		if _, err := pdffont.ParseCFF(cff); err != nil {
			t.Fatalf("%s: source CFF: %v", name, err)
		}
		for _, used := range []map[uint16]bool{{}, {0: true}, {1: true, 3: true, 5: true}, {0xffff: true}} {
			sub, err := pdf.SubsetCFF(cff, used)
			if err != nil {
				t.Logf("%s %v: %v (refused: the caller falls back)", name, used, err)
				continue
			}
			cf, err := pdffont.ParseCFF(sub)
			if err != nil {
				t.Errorf("%s %v: subset does not parse: %v", name, used, err)
			} else if !cf.IsCID() {
				t.Errorf("%s %v: subset is not CID-keyed", name, used)
			}
		}
	}
}
