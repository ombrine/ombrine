//go:build linux

package wayland

import (
	"image"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// A window opening maximized asks for it before its first commit (the
// compositor's first configure is then already maximized) and reports
// its normal size while maximized; a position is never sent.
func TestOpenMaximized(t *testing.T) {
	s := newFakeServer(t, nil)
	s.mu.Lock()
	s.configW, s.configH, s.configStates = 1920, 1050, []uint32{toplevelStateMaximized}
	s.mu.Unlock()
	win, err := OpenDisplayWith(s.path, "max", 900, 600, ptypes.OpenOptions{X: 50, Y: 60, HasPos: true, Maximized: true})
	if err != nil {
		t.Fatal(err)
	}
	defer win.Close()
	// set_maximized came before the first commit
	sawMax := false
	deadline := time.After(5 * time.Second)
loop:
	for {
		select {
		case r := <-s.reqs:
			switch r.iface + "." + r.name {
			case "xdg_toplevel.set_maximized":
				sawMax = true
			case "wl_surface.commit":
				break loop
			case "xdg_toplevel.move":
				t.Error("position requested")
			}
		case <-deadline:
			t.Fatal("no commit")
		}
	}
	if !sawMax {
		t.Fatal("set_maximized not sent before the first commit")
	}
	if lw, lh := win.LogicalSize(); lw != 1920 || lh != 1050 {
		t.Errorf("maximized size %dx%d", lw, lh)
	}
	p, ok := win.Placement()
	if !ok || !p.Maximized || p.W != 900 || p.H != 600 || p.HasPos || p.Fullscreen {
		t.Errorf("placement while maximized: %+v %v", p, ok)
	}
	if p.Display.Dx() != 1920 || p.Display.Dy() != 1080 {
		t.Errorf("display %v", p.Display)
	}
	// fullscreen from maximized: still reported maximized (the state to
	// restore), with the normal size
	s.configure(s.tl(), s.xs(), 1920, 1080, []uint32{toplevelStateFullscreen})
	waitEvent(t, win, "fullscreen resize", func(e ptypes.Event) bool { _, ok := e.(ptypes.ResizeEvent); return ok })
	if p, _ := win.Placement(); !p.Fullscreen || !p.Maximized || p.W != 900 {
		t.Errorf("placement while fullscreen: %+v", p)
	}
	// unmaximized with "client's choice": back to the normal size
	s.configure(s.tl(), s.xs(), 0, 0, nil)
	waitEvent(t, win, "restore resize", func(e ptypes.Event) bool { _, ok := e.(ptypes.ResizeEvent); return ok })
	if p, _ := win.Placement(); p.Maximized || p.Fullscreen || p.W != 900 || p.H != 600 {
		t.Errorf("placement restored: %+v", p)
	}
}

// A plain window does not ask to be maximized; a huge saved size is
// bounded by the output.
func TestOpenWithBoundsSize(t *testing.T) {
	s := newFakeServer(t, nil)
	win, err := OpenDisplayWith(s.path, "big", 5000, 4000, ptypes.OpenOptions{Display: image.Rect(0, 0, 1920, 1080)})
	if err != nil {
		t.Fatal(err)
	}
	defer win.Close()
	s.waitReq(t, "wl_surface.commit", nil)
	if lw, lh := win.LogicalSize(); lw != 1920 || lh != 1080 {
		t.Errorf("size %dx%d, want the output's", lw, lh)
	}
	if p, _ := win.Placement(); p.Maximized || p.W != 1920 {
		t.Errorf("placement %+v", p)
	}
}

// The xdg_toplevel "suspended" state (minimized or hidden) is reported
// as a WindowStateEvent, and its end too.
func TestSuspendedState(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 300, 200)
	isState := func(hidden bool) func(ptypes.Event) bool {
		return func(e ptypes.Event) bool { ws, ok := e.(ptypes.WindowStateEvent); return ok && ws.Hidden == hidden }
	}
	s.configure(s.tl(), s.xs(), 0, 0, []uint32{toplevelStateSuspended})
	waitEvent(t, win, "hidden", isState(true))
	s.configure(s.tl(), s.xs(), 0, 0, []uint32{toplevelStateMaximized})
	waitEvent(t, win, "shown", isState(false))
}
