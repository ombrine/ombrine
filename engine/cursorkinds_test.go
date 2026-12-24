package engine

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"browser/platform"
)

// TestCursorKinds: every CSS cursor keyword reaches the UI as its own
// platform.Cursor (layout's keyword → platform.CursorFromCSS).
func TestCursorKinds(t *testing.T) {
	kinds := map[string]platform.Cursor{
		"zoom-in": platform.CursorZoomIn, "zoom-out": platform.CursorZoomOut, "grab": platform.CursorGrab,
		"grabbing": platform.CursorGrabbing, "copy": platform.CursorCopy, "alias": platform.CursorAlias,
		"cell": platform.CursorCell, "col-resize": platform.CursorColResize, "row-resize": platform.CursorRowResize,
		"n-resize": platform.CursorNResize, "s-resize": platform.CursorSResize, "e-resize": platform.CursorEResize,
		"w-resize": platform.CursorWResize, "ne-resize": platform.CursorNEResize, "nw-resize": platform.CursorNWResize,
		"se-resize": platform.CursorSEResize, "sw-resize": platform.CursorSWResize,
		"context-menu": platform.CursorContextMenu, "vertical-text": platform.CursorVerticalText,
		"no-drop": platform.CursorNoDrop, "all-scroll": platform.CursorAllScroll, "help": platform.CursorHelp,
		"progress": platform.CursorProgress, "not-allowed": platform.CursorNotAllowed,
	}
	var sb strings.Builder
	sb.WriteString(`<style>body{margin:0} div{height:20px}</style>`)
	var names []string
	for k := range kinds {
		names = append(names, k)
		fmt.Fprintf(&sb, `<div id="c-%s" style="cursor:%s"></div>`, k, k)
	}
	s := newServer(t, map[string]string{"/p": sb.String()})
	var mu sync.Mutex
	var cursor platform.Cursor
	tp := newTestPage(t, false, func(c *Config) {
		c.OnCursor = func(c platform.Cursor) { mu.Lock(); cursor = c; mu.Unlock() }
	})
	tp.load(s.URL + "/p")
	for _, k := range names {
		x, y := tp.center("c-" + k)
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		want := kinds[k]
		tp.waitFor("cursor "+k, func(d *Doc) bool { mu.Lock(); defer mu.Unlock(); return cursor == want })
		if want.String() != k {
			t.Errorf("%s: String %q", k, want.String())
		}
	}
}
