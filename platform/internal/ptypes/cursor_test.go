package ptypes

import "testing"

func TestCursorFromCSSRoundTrip(t *testing.T) {
	// Every CSS Basic UI cursor keyword has its own Cursor whose String is
	// the keyword.
	keywords := []string{"default", "none", "context-menu", "help", "pointer", "progress", "wait", "cell",
		"crosshair", "text", "vertical-text", "alias", "copy", "move", "no-drop", "not-allowed", "grab",
		"grabbing", "e-resize", "n-resize", "ne-resize", "nw-resize", "s-resize", "se-resize", "sw-resize",
		"w-resize", "ew-resize", "ns-resize", "nesw-resize", "nwse-resize", "col-resize", "row-resize",
		"all-scroll", "zoom-in", "zoom-out"}
	seen := map[Cursor]bool{}
	for _, k := range keywords {
		c := CursorFromCSS(k)
		if c.String() != k {
			t.Errorf("%s -> %v", k, c)
		}
		if seen[c] {
			t.Errorf("%s shares a Cursor", k)
		}
		seen[c] = true
	}
	if len(seen) != NumCursors {
		t.Errorf("%d keywords for %d cursors", len(seen), NumCursors)
	}
	for in, want := range map[string]Cursor{"auto": CursorDefault, "bogus": CursorDefault, "": CursorDefault,
		"-webkit-grab": CursorGrab, "-webkit-grabbing": CursorGrabbing, "-webkit-zoom-in": CursorZoomIn,
		"-webkit-zoom-out": CursorZoomOut, "hand": CursorPointer} {
		if got := CursorFromCSS(in); got != want {
			t.Errorf("%q -> %v, want %v", in, got, want)
		}
	}
	// The first 15 values are unchanged (stable numbering).
	if CursorGrab != 13 || CursorNone != 14 || CursorContextMenu != 15 {
		t.Error("cursor numbering changed")
	}
	if Cursor(-1).String() != "Cursor(-1)" || Cursor(NumCursors).String() == "" {
		t.Error("out of range String")
	}
}
