//go:build linux

package wayland

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/xcursor"
)

func init() {
	// The other tests expect the drawn cursors, whatever themes the
	// machine has; TestFakeThemedCursor turns themes on.
	useXcursor = false
}

func TestFakeThemedCursor(t *testing.T) {
	d := t.TempDir()
	dir := filepath.Join(d, "t", "cursors")
	os.MkdirAll(dir, 0o755)
	mk := func(w, h, xh, yh int, seed uint32) xcursor.Image {
		pix := make([]uint32, w*h)
		for i := range pix {
			pix[i] = seed + uint32(i)
		}
		return xcursor.Image{Width: w, Height: h, XHot: xh, YHot: yh, Pix: pix}
	}
	small, large := mk(20, 30, 5, 7, 0x11000000), mk(40, 60, 10, 14, 0x22000000)
	os.WriteFile(filepath.Join(dir, "xterm"), xcursor.Encode([]xcursor.Image{small, large}, []int{24, 48}), 0o644)
	l := xcursor.NewLoader([]string{d})
	oldLoader := xcursorLoader
	xcursorLoader, useXcursor = func() *xcursor.Loader { return l }, true
	t.Cleanup(func() { xcursorLoader, useXcursor = oldLoader, false })
	t.Setenv("XCURSOR_THEME", "t")
	t.Setenv("XCURSOR_SIZE", "24")

	s := newFakeServer(t, nil) // no cursor-shape-v1
	win := openFake(t, s, 80, 60)
	ptr := s.object("wl_pointer")
	s.send(newMsg(ptr, 0).u32(s.nextSerial()).u32(s.surf()).fixed(5).fixed(6))
	win.SetCursor(ptypes.CursorText)
	r := s.waitReq(t, "wl_pointer.set_cursor", func(r fakeReq) bool {
		return !r.args[1].null && r.args[2].i() == 5 && r.args[3].i() == 7
	})
	s.mu.Lock()
	b := s.buffers[s.committed[r.args[1].u]]
	s.mu.Unlock()
	if b == nil || b.w != 20 || b.h != 30 || b.format != shmFormatARGB8888 {
		t.Fatalf("cursor buffer %+v", b)
	}
	for _, i := range []int{0, 19, 20*29 + 19} {
		x, y := i%20, i/20
		if got := binary.LittleEndian.Uint32(b.pool.data[b.off+y*b.stride+4*x:]); got != small.Pix[i] {
			t.Errorf("pixel %d,%d: %#x, want %#x", x, y, got, small.Pix[i])
		}
	}
	// Not in the theme: the drawn cursor (hotspot 12,12).
	win.SetCursor(ptypes.CursorMove)
	s.waitReq(t, "wl_pointer.set_cursor", func(r fakeReq) bool {
		return !r.args[1].null && r.args[2].i() == 12 && r.args[3].i() == 12
	})
}

func TestThemedCursorScale(t *testing.T) {
	d := t.TempDir()
	dir := filepath.Join(d, "t", "cursors")
	os.MkdirAll(dir, 0o755)
	img := func(n int) xcursor.Image {
		return xcursor.Image{Width: n + 1, Height: n, XHot: n / 2, YHot: n / 3, Pix: make([]uint32, (n+1)*n)}
	}
	os.WriteFile(filepath.Join(dir, "left_ptr"), xcursor.Encode([]xcursor.Image{img(24), img(48), img(72)}, []int{24, 48, 72}), 0o644)
	l := xcursor.NewLoader([]string{d})
	oldLoader := xcursorLoader
	xcursorLoader, useXcursor = func() *xcursor.Loader { return l }, true
	t.Cleanup(func() { xcursorLoader, useXcursor = oldLoader, false })
	t.Setenv("XCURSOR_THEME", "t")
	t.Setenv("XCURSOR_SIZE", "")
	for scale, want := range map[int]int{1: 24, 2: 48, 3: 72, 4: 72} {
		f, ok := themedCursor(ptypes.CursorDefault, scale)
		if !ok || f.Height != want {
			t.Errorf("scale %d: %v height %d, want %d", scale, ok, f.Height, want)
		}
	}
	if _, ok := themedCursor(ptypes.CursorNone, 1); ok {
		t.Error("none themed")
	}
	if _, ok := themedCursor(ptypes.CursorHelp, 1); ok {
		t.Error("help found in a theme without it")
	}
}

func TestCursorShapeTable(t *testing.T) {
	// wp_cursor_shape_device_v1.shape (version 1), in enum order from 1.
	v1 := []string{"default", "context_menu", "help", "pointer", "progress", "wait", "cell", "crosshair",
		"text", "vertical_text", "alias", "copy", "move", "no_drop", "not_allowed", "grab", "grabbing",
		"e_resize", "n_resize", "ne_resize", "nw_resize", "s_resize", "se_resize", "sw_resize", "w_resize",
		"ew_resize", "ns_resize", "nesw_resize", "nwse_resize", "col_resize", "row_resize", "all_scroll",
		"zoom_in", "zoom_out"}
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		v := cursorShapes[c]
		if c == ptypes.CursorNone {
			if v != 0 {
				t.Errorf("none: %d", v)
			}
			continue
		}
		if v < 1 || int(v) > len(v1) || v1[v-1] != strings.ReplaceAll(c.String(), "-", "_") {
			t.Errorf("%v: shape %d", c, v)
		}
		if d, ok := drawnAs[c]; ok {
			if _, chained := drawnAs[d]; chained {
				t.Errorf("%v: drawn as %v, itself mapped", c, d)
			}
		}
	}
}
