//go:build linux

package wayland

// Integration tests against a real compositor. They never use the
// session's $WAYLAND_DISPLAY: they run only when an explicitly named test
// compositor is given, e.g.
//
//	weston --backend=headless --socket=wayland-browsergo-test --idle-time=0 --no-config &
//	BROWSER_WAYLAND_TEST_DISPLAY=wayland-browsergo-test go test ./platform/wayland/

import (
	"image"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func testCompositor(t *testing.T) string {
	t.Helper()
	d := os.Getenv("BROWSER_WAYLAND_TEST_DISPLAY")
	if d == "" {
		t.Skip("BROWSER_WAYLAND_TEST_DISPLAY not set (start a headless compositor on a private socket)")
	}
	if wd := os.Getenv("WAYLAND_DISPLAY"); wd != "" && wd == d {
		t.Fatal("refusing to run against the session compositor")
	}
	return d
}

func openReal(t *testing.T, w, h int) *Window {
	t.Helper()
	win, err := OpenDisplay(testCompositor(t), "ombrine test", w, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { win.Close() })
	return win
}

func TestRealOpenPresent(t *testing.T) {
	win := openReal(t, 320, 200)
	w, h := win.Size()
	if w <= 0 || h <= 0 {
		t.Fatalf("size %dx%d", w, h)
	}
	t.Logf("size %dx%d scale %v decoration %d outputs %d", w, h, win.ScaleFactor(), win.decoration, len(win.outputs))
	// Many presents: frame callbacks pace them, buffers are recycled.
	p := pattern(w, h)
	start := time.Now()
	for i := 0; i < 120; i++ {
		r := image.Rect(i%w, 0, i%w+10, h)
		if err := win.Present(p, r); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := win.c.roundtrip(); err != nil {
		t.Fatal(err)
	}
	win.mu.Lock()
	nb := len(win.bufs)
	win.mu.Unlock()
	if nb > 3 {
		t.Fatalf("%d buffers", nb)
	}
	t.Logf("120 presents in %v with %d buffers", time.Since(start), nb)
	win.SetTitle("renamed ✓")
	win.SetCursor(ptypes.CursorText)
	if err := win.c.roundtrip(); err != nil {
		t.Fatal(err)
	}
}

func TestRealFullscreen(t *testing.T) {
	win := openReal(t, 300, 200)
	if err := win.SetFullscreen(true); err != nil {
		t.Fatal(err)
	}
	e := waitEvent(t, win, "fullscreen resize", func(e ptypes.Event) bool {
		rr, ok := e.(ptypes.ResizeEvent)
		w, h := win.Size()
		return ok && win.IsFullscreen() && rr.W == w && rr.H == h
	})
	r := e.(ptypes.ResizeEvent)
	p := pattern(r.W, r.H)
	win.Present(p, p.Rect)
	if !win.IsFullscreen() {
		t.Fatal("not fullscreen after configure")
	}
	t.Logf("fullscreen size %dx%d", r.W, r.H)
	// Let the (frame-paced) fullscreen commit reach the compositor first:
	// weston ignores unset_fullscreen before the state is applied.
	time.Sleep(100 * time.Millisecond)
	win.c.roundtrip()
	win.SetFullscreen(false)
	waitEvent(t, win, "restore", func(e ptypes.Event) bool {
		rr, ok := e.(ptypes.ResizeEvent)
		return ok && rr.W < r.W && !win.IsFullscreen()
	})
	if win.IsFullscreen() {
		t.Fatal("still fullscreen")
	}
}

func TestRealClipboard(t *testing.T) {
	a := openReal(t, 200, 100)
	if a.ddm == nil {
		t.Skip("no wl_data_device_manager")
	}
	// Without keyboard focus the compositor may refuse the selection;
	// check that the requests are accepted and our own copy reads back.
	text := strings.Repeat("wayland clipboard ✓ ", 1000)
	if err := a.WriteClipboard(text); err == errNoSelection {
		t.Skip("compositor has no seat (headless without input devices)")
	} else if err != nil {
		t.Fatal(err)
	}
	if got, err := a.ReadClipboard(); err != nil || got != text {
		t.Fatalf("read back: %v", err)
	}
	if err := a.c.roundtrip(); err != nil {
		t.Fatal(err)
	}
}

func TestRealMultipleWindows(t *testing.T) {
	var wins []*Window
	for i := 0; i < 3; i++ {
		wins = append(wins, openReal(t, 100+i*10, 80))
	}
	for _, w := range wins {
		p := pattern(w.Size())
		if err := w.Present(p, p.Rect); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range wins {
		w.Close()
		for range w.Events() {
		}
	}
}

func TestRealScale(t *testing.T) {
	win := openReal(t, 200, 100)
	// The surface enters an output (and may get preferred_buffer_scale)
	// once mapped.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && win.ScaleFactor() == 1 {
		time.Sleep(20 * time.Millisecond)
	}
	s := win.ScaleFactor()
	w, h := win.Size()
	lw, lh := win.LogicalSize()
	t.Logf("scale %v, buffer %dx%d, logical %dx%d", s, w, h, lw, lh)
	if w != int(float64(lw)*s+0.5) || h != int(float64(lh)*s+0.5) {
		t.Fatalf("buffer %dx%d does not match logical %dx%d at scale %v", w, h, lw, lh, s)
	}
	if want := os.Getenv("BROWSER_WAYLAND_TEST_SCALE"); want != "" && want != strings.TrimRight(strings.TrimRight(fmtFloat(s), "0"), ".") {
		t.Fatalf("scale %v, want %s", s, want)
	}
	p := pattern(w, h)
	if err := win.Present(p, p.Rect); err != nil {
		t.Fatal(err)
	}
	if err := win.c.roundtrip(); err != nil {
		t.Fatal(err)
	}
}

func fmtFloat(f float64) string { return strconv.FormatFloat(f, 'f', 3, 64) }
