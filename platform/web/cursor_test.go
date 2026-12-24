package web

import (
	"testing"

	"browser/platform/internal/ptypes"
)

func TestCSSCursor(t *testing.T) {
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		name := cssCursor(c)
		if ptypes.CursorFromCSS(name) != c {
			t.Errorf("%d: %q does not map back", c, name)
		}
	}
	for c, want := range map[ptypes.Cursor]string{ptypes.CursorZoomIn: "zoom-in", ptypes.CursorGrabbing: "grabbing",
		ptypes.CursorNone: "none", ptypes.CursorSWResize: "sw-resize", -1: "default", 999: "default"} {
		if got := cssCursor(c); got != want {
			t.Errorf("%d: %q, want %q", c, got, want)
		}
	}
}
