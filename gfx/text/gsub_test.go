package text

import (
	"os"
	"testing"
)

func gsubFixture() []byte {
	b := []byte{
		0, 1, 0, 0, 0, 10, 0, 12, 0, 26, // header: script 10, features 12, lookups 26
		0, 0, // ScriptList (empty)
		0, 1, 'l', 'i', 'g', 'a', 0, 8, // FeatureList: liga -> +8
		0, 0, 0, 1, 0, 0, // Feature: lookup 0
		0, 1, 0, 4, // LookupList: 1 lookup at +4
		0, 4, 0, 0, 0, 1, 0, 8, // Lookup: type 4, 1 subtable at +8
		0, 1, 0, 8, 0, 1, 0, 14, // LigatureSubst: coverage +8, 1 set at +14
		0, 1, 0, 1, 0, 5, // Coverage format 1: glyph 5
		0, 1, 0, 4, // LigatureSet: 1 ligature at +4
		0, 99, 0, 3, 0, 6, 0, 7, // Ligature: glyph 99 = 5 6 7
	}
	return b
}

type fakeLigFace struct {
	Face
	t ligatureTable
}

func (f *fakeLigFace) Advance(g GlyphID) float64      { return 0.5 }
func (f *fakeLigFace) ligatures(g GlyphID) []Ligature { return f.t[g] }

func TestGSUBLigatures(t *testing.T) {
	tab := parseGSUBLigatures(gsubFixture())
	ls := tab[5]
	if len(ls) != 1 || ls[0].Glyph != 99 || len(ls[0].Comps) != 2 || ls[0].Comps[0] != 6 || ls[0].Comps[1] != 7 {
		t.Fatalf("parsed ligatures: %+v", tab)
	}
	f := &fakeLigFace{t: tab}
	run := Glyphs{{Face: f, ID: 4, Cluster: 0, Advance: 5}, {Face: f, ID: 5, Cluster: 1, Advance: 5}, {Face: f, ID: 6, Cluster: 2, Advance: 5},
		{Face: f, ID: 7, Cluster: 3, Advance: 5}, {Face: f, ID: 5, Cluster: 4, Advance: 5}}
	out := applyLigatures(run, 10)
	if len(out) != 3 || out[1].ID != 99 || out[1].Cluster != 1 || out[1].Advance != 5 || out[2].X != 10 {
		t.Errorf("after ligatures: %+v", out)
	}
	// truncated / garbage tables never panic
	fx := gsubFixture()
	for n := 0; n < len(fx); n++ {
		parseGSUBLigatures(fx[:n])
	}
	junk := make([]byte, 64)
	for i := range junk {
		junk[i] = 0xff
	}
	junk[0], junk[1] = 0, 1
	parseGSUBLigatures(junk)
}

func TestGSUBRealFont(t *testing.T) {
	var data []byte
	var err error
	for _, p := range []string{
		"/usr/share/fonts/truetype/lato/Lato-Regular.ttf",
		"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
	} {
		data, err = os.ReadFile(p)
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Skip("neither Lato nor DejaVu Sans installed")
	}
	f, err := newSFNTFace(data, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g := Shape(f, 16, "fi", ShapeOptions{}); len(g) != 1 {
		t.Errorf("fi: %d glyphs, want 1 (ligature)", len(g))
	}
	if g := Shape(f, 16, "fi", ShapeOptions{NoLigatures: true}); len(g) != 2 {
		t.Errorf("fi without ligatures: %d glyphs", len(g))
	}
}
