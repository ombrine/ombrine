package pdffont

import (
	"os"
	"sync"
	"testing"
)

// TestConcurrentUse exercises every font type from several goroutines
// (meaningful under -race): lazily built maps and pooled buffers must be
// safe, and results must not depend on interleaving.
func TestConcurrentUse(t *testing.T) {
	t1, err := ParseType1(testFont().binary())
	if err != nil {
		t.Fatal(err)
	}
	otf, err := os.ReadFile("testdata/cidcff.otf")
	if err != nil {
		t.Fatal(err)
	}
	tables, _ := readTables(otf)
	cff, err := ParseCFF(tables["CFF "])
	if err != nil {
		t.Fatal(err)
	}
	ttData, _ := os.ReadFile("testdata/dejavusub.ttf")
	tt, err := ParseTrueType(ttData)
	if err != nil {
		t.Fatal(err)
	}
	want1, _, _ := t1.Glyph("Aacute")
	want2, _, _ := cff.Glyph(1)
	want3, _ := tt.Glyph(1)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if s, _, _ := t1.Glyph("Aacute"); segStr(s) != segStr(want1) {
					t.Error("type1 mismatch")
				}
				if s, _, _ := cff.Glyph(1); segStr(s) != segStr(want2) {
					t.Error("cff mismatch")
				}
				if s, _ := tt.Glyph(1); segStr(s) != segStr(want3) {
					t.Error("tt mismatch")
				}
				cff.GlyphByCID(1461)
				tt.GlyphByName("A")
				tt.GlyphName(2)
				GlyphToUnicode("uni20AC")
				UnicodeToGlyphName('A')
			}
		}()
	}
	wg.Wait()
}
