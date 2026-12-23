package text

import "testing"

func TestCellFace(t *testing.T) {
	db := NewCellFontDB()
	f := db.Match([]string{"Arial", "serif"}, 400, StyleNormal, 100)
	cf, ok := f.(*CellFace)
	if !ok {
		t.Fatalf("Match = %T, want *CellFace", f)
	}
	if cf.Bold() || cf.Italic() {
		t.Fatal("regular face marked bold/italic")
	}
	if b := db.Match(nil, 700, StyleItalic, 100).(*CellFace); !b.Bold() || !b.Italic() {
		t.Fatal("bold italic face not marked")
	}
	if d := db.NewDocumentDB().Match([]string{"x"}, 400, StyleNormal, 100); d != f {
		t.Fatal("document database does not return the cell face")
	}
	for _, c := range []struct {
		s string
		w float64
	}{
		{"ab", 16}, {"日本", 32}, {"e\u0301", 8}, {"\U0001F600", 16}, {"\U0001F600x\U00020000", 40}, {"", 0},
		{"a\u200db", 16},
	} {
		if w := Measure(f, 16, c.s, ShapeOptions{}); w != c.w {
			t.Errorf("Measure(%q) = %v, want %v", c.s, w, c.w)
		}
	}
	g := Shape(f, 16, "a\U0001F600日", ShapeOptions{})
	var got []rune
	for _, gl := range g {
		got = append(got, gl.Face.(*CellFace).CellRune(gl.ID))
	}
	if string(got) != "a\U0001F600日" {
		t.Fatalf("CellRune round trip = %q", string(got))
	}
	// ordinary databases are not affected
	if _, ok := NewFontDB().Match([]string{"monospace"}, 400, StyleNormal, 100).(*CellFace); ok {
		t.Fatal("ordinary database returned a cell face")
	}
}
