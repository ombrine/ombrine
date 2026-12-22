package text

import (
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func webTestFont(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "oracle", "fonts", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// testRoot is a root database without system fonts (deterministic).
func testRoot() *FontDB {
	db := newFontDB("linux", nil)
	return db
}

func TestDocumentDBIsolation(t *testing.T) {
	root := testRoot()
	a, b := root.NewDocumentDB(), root.NewDocumentDB()
	if _, err := a.AddWebFont("WF Box", webTestFont(t, "wfbox.ttf"), WebFontDescriptor{}); err != nil {
		t.Fatal(err)
	}
	if f := a.Match([]string{"WF Box"}, 400, StyleNormal, 100); baseFace(f).Family() != "WF Box" {
		t.Fatalf("doc a: %s", baseFace(f).Family())
	}
	for _, db := range []*FontDB{root, b} {
		if f := db.Match([]string{"WF Box"}, 400, StyleNormal, 100); baseFace(f).Family() == "WF Box" {
			t.Fatal("web font leaked out of its document database")
		}
	}
	if a.Generation() == b.Generation() {
		t.Error("generation did not change")
	}
}

func TestPendingWebFontLazyAndBlock(t *testing.T) {
	root := testRoot()
	db := root.NewDocumentDB()
	var needs atomic.Int32
	desc := WebFontDescriptor{Block: true, UnicodeRanges: [][2]rune{{0x41, 0x5A}}} // A-Z only
	wf, err := db.AddPendingWebFont("WF Box", desc, func() { needs.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	face := db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100)
	// lowercase text is outside the range: no load
	if gs := Shape(face, 20, "abc", ShapeOptions{}); len(gs) != 3 || IsInvisible(gs[0].Face) {
		t.Fatalf("lowercase: %+v", gs)
	}
	if needs.Load() != 0 || wf.Status() != WebFaceUnloaded {
		t.Fatalf("load requested for uncovered text (%d, %v)", needs.Load(), wf.Status())
	}
	gs := Shape(face, 20, "aBc", ShapeOptions{})
	if needs.Load() != 1 || wf.Status() != WebFaceLoading {
		t.Fatalf("load not requested: %d %v", needs.Load(), wf.Status())
	}
	if len(gs) != 3 || !IsInvisible(gs[1].Face) || IsInvisible(gs[0].Face) || IsInvisible(gs[2].Face) {
		t.Fatalf("block period: B should be invisible: %+v", gs)
	}
	if p := gs[1].Face.GlyphPath(gs[1].ID); !p.Empty() {
		t.Error("invisible glyph has an outline")
	}
	if gs[1].Advance <= 0 {
		t.Error("invisible glyph reserves no advance")
	}
	// swap period: visible fallback
	g0 := db.Generation()
	wf.EndBlock()
	if db.Generation() == g0 {
		t.Error("EndBlock did not bump the generation")
	}
	face = db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100)
	gs = Shape(face, 20, "aBc", ShapeOptions{})
	if IsInvisible(gs[1].Face) || baseFace(gs[1].Face).Family() == "WF Box" {
		t.Fatalf("swap period: %+v", gs[1])
	}
	if err := wf.SetData(webTestFont(t, "wfbox.ttf")); err != nil {
		t.Fatal(err)
	}
	face = db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100)
	gs = Shape(face, 20, "aBc", ShapeOptions{})
	if baseFace(gs[1].Face).Family() != "WF Box" || math.Abs(gs[1].Advance-12) > 0.01 {
		t.Fatalf("loaded: %s adv %v", baseFace(gs[1].Face).Family(), gs[1].Advance)
	}
	if baseFace(gs[0].Face).Family() == "WF Box" {
		t.Error("unicode-range not honoured after load")
	}
	if needs.Load() != 1 {
		t.Errorf("need called %d times", needs.Load())
	}
}

func TestPendingWebFontFailed(t *testing.T) {
	db := testRoot().NewDocumentDB()
	wf, _ := db.AddPendingWebFont("WF Box", WebFontDescriptor{Block: true}, func() {})
	face := db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100)
	if gs := Shape(face, 20, "x", ShapeOptions{}); !IsInvisible(gs[0].Face) {
		t.Fatal("not blocked")
	}
	if err := wf.SetData([]byte("not a font")); err == nil {
		t.Fatal("bad data accepted")
	}
	wf.SetFailed()
	face = db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100)
	if gs := Shape(face, 20, "x", ShapeOptions{}); IsInvisible(gs[0].Face) || baseFace(gs[0].Face).Family() != "Go" {
		t.Fatalf("failed face still used: %+v", gs)
	}
}

// TestSegmentedFamily: faces of one family split by unicode-range (Google
// Fonts subsets) are used per character; only the needed subset loads.
func TestSegmentedFamily(t *testing.T) {
	db := testRoot().NewDocumentDB()
	var wideNeed, narrowNeed atomic.Int32
	wide, _ := db.AddPendingWebFont("Seg", WebFontDescriptor{UnicodeRanges: [][2]rune{{0x41, 0x5A}}}, func() { wideNeed.Add(1) })
	narrow, _ := db.AddPendingWebFont("Seg", WebFontDescriptor{UnicodeRanges: [][2]rune{{0x61, 0x7A}}}, func() { narrowNeed.Add(1) })
	face := db.Match([]string{"Seg"}, 400, StyleNormal, 100)
	Shape(face, 10, "AB", ShapeOptions{})
	if wideNeed.Load() != 1 || narrowNeed.Load() != 0 {
		t.Fatalf("needs %d %d", wideNeed.Load(), narrowNeed.Load())
	}
	wide.SetData(webTestFont(t, "wfwide.ttf"))
	narrow.SetData(webTestFont(t, "wfnarrow.ttf"))
	face = db.Match([]string{"Seg"}, 400, StyleNormal, 100)
	gs := Shape(face, 10, "AAaa", ShapeOptions{})
	if w := gs.Width(); math.Abs(w-24) > 0.01 {
		t.Fatalf("width %v, want 24 (2×9 + 2×3)", w)
	}
}

func TestSizeAdjustAndOverrides(t *testing.T) {
	db := testRoot().NewDocumentDB()
	data := webTestFont(t, "wfbox.ttf")
	if _, err := db.AddWebFont("Plain", data, WebFontDescriptor{}); err != nil {
		t.Fatal(err)
	}
	desc := WebFontDescriptor{SizeAdjust: 0.5, AscentOverride: MetricOverride{true, 0.9}, LineGapOverride: MetricOverride{true, 0.1}}
	if _, err := db.AddWebFont("Adj", data, desc); err != nil {
		t.Fatal(err)
	}
	plain := db.Match([]string{"Plain"}, 400, StyleNormal, 100)
	adj := db.Match([]string{"Adj"}, 400, StyleNormal, 100)
	if pw, aw := Measure(plain, 20, "AAA", ShapeOptions{}), Measure(adj, 20, "AAA", ShapeOptions{}); math.Abs(pw-36) > 0.01 || math.Abs(aw-18) > 0.01 {
		t.Fatalf("widths %v %v, want 36 18", pw, aw)
	}
	m := adj.Metrics()
	if math.Abs(m.Ascent-0.45) > 1e-9 || math.Abs(m.Descent-0.1) > 1e-9 || math.Abs(m.LineGap-0.05) > 1e-9 {
		t.Fatalf("metrics %+v", m)
	}
	gs := Shape(adj, 20, "A", ShapeOptions{})
	if gs[0].Size != 10 {
		t.Errorf("glyph size %v, want 10", gs[0].Size)
	}
}

func TestFeatureDescriptor(t *testing.T) {
	db := testRoot().NewDocumentDB()
	data := webTestFont(t, "wficons.ttf")
	db.AddWebFont("Icons", data, WebFontDescriptor{})
	db.AddWebFont("IconsNoLiga", data, WebFontDescriptor{Features: []Feature{{"liga", 0}}})
	on := Shape(db.Match([]string{"Icons"}, 400, StyleNormal, 100), 20, "home", ShapeOptions{})
	off := Shape(db.Match([]string{"IconsNoLiga"}, 400, StyleNormal, 100), 20, "home", ShapeOptions{})
	if len(on) != 1 || math.Abs(on[0].Advance-20) > 0.01 {
		t.Fatalf("ligature: %+v", on)
	}
	if len(off) != 4 {
		t.Fatalf("liga 0 descriptor ignored: %d glyphs", len(off))
	}
	// the property still overrides the descriptor
	re := Shape(db.Match([]string{"IconsNoLiga"}, 400, StyleNormal, 100), 20, "home", ShapeOptions{Features: []Feature{{"liga", 1}}})
	if len(re) != 1 {
		t.Fatalf("property liga 1: %d glyphs", len(re))
	}
}

func TestLocalWebFont(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wfbox.ttf"), webTestFont(t, "wfbox.ttf"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := newFontDB("linux", []string{dir})
	db := root.NewDocumentDB()
	wf, _ := db.AddPendingWebFont("Loc", WebFontDescriptor{}, nil)
	if err := wf.SetLocal("No Such Font"); err == nil {
		t.Fatal("unknown local font accepted")
	}
	for _, name := range []string{"WF Box Regular", "wfbox-regular"} {
		if _, _, _, ok := root.localFont(name); !ok {
			t.Errorf("local(%q) not found", name)
		}
	}
	if err := wf.SetLocal("WFBox-Regular"); err != nil {
		t.Fatal(err)
	}
	if w := Measure(db.Match([]string{"Loc"}, 400, StyleNormal, 100), 10, "AA", ShapeOptions{}); math.Abs(w-12) > 0.01 {
		t.Fatalf("local face width %v", w)
	}
}

func TestWeightRangeMatching(t *testing.T) {
	db := testRoot().NewDocumentDB()
	db.AddWebFont("W", webTestFont(t, "wfwide.ttf"), WebFontDescriptor{Weight: [2]int{100, 500}})
	db.AddWebFont("W", webTestFont(t, "wfnarrow.ttf"), WebFontDescriptor{Weight: [2]int{600, 900}})
	if w := Measure(db.Match([]string{"W"}, 300, StyleNormal, 100), 10, "A", ShapeOptions{}); math.Abs(w-9) > 0.01 {
		t.Errorf("weight 300 → %v, want the 100-500 face", w)
	}
	if w := Measure(db.Match([]string{"W"}, 700, StyleNormal, 100), 10, "A", ShapeOptions{}); math.Abs(w-3) > 0.01 {
		t.Errorf("weight 700 → %v, want the 600-900 face", w)
	}
	if b, _ := syntheticFlags(baseFaceKeepSynth(db.Match([]string{"W"}, 700, StyleNormal, 100))); b {
		t.Error("synthetic bold for a face whose range covers 700")
	}
}

func baseFaceKeepSynth(f Face) Face {
	if m, ok := f.(*MatchedFace); ok {
		return m.primary
	}
	return f
}

func TestRemoveWebFace(t *testing.T) {
	db := testRoot().NewDocumentDB()
	wf, _ := db.AddPendingWebFont("R", WebFontDescriptor{}, nil)
	wf.SetData(webTestFont(t, "wfbox.ttf"))
	if baseFace(db.Match([]string{"R"}, 400, StyleNormal, 100)).Family() != "R" {
		t.Fatal("not matched")
	}
	wf.Remove()
	if baseFace(db.Match([]string{"R"}, 400, StyleNormal, 100)).Family() == "R" {
		t.Fatal("removed face matched")
	}
}
