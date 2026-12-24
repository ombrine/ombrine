package x11

import (
	"image"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// Placement against a real X server with an EWMH window manager (e.g.
// Xvfb plus openbox; skipped without a window manager):
//
//	Xvfb :91 -screen 0 1280x800x24 & DISPLAY=:91 openbox &
//	BROWSER_X11_TEST_DISPLAY=:91 go test -run Placement ./platform/x11/
func openPlaced(t *testing.T, w, h int, o ptypes.OpenOptions) *Window {
	t.Helper()
	win, err := OpenDisplayWith(testDisplay(t), "placement", w, h, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { win.Close() })
	if !win.wmRunning() {
		t.Skip("no EWMH window manager on the test display")
	}
	// wait for the window manager to frame the window (frame extents)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if si, ok := win.ScreenInfo(); ok && !si.Frame.Empty() {
			cw, ch := win.Size()
			if si.Frame.Dx() > cw || si.Frame.Dy() > ch {
				time.Sleep(300 * time.Millisecond)
				return win
			}
		}
	}
	t.Fatal("window not framed by the window manager")
	return nil
}

// waitPlacement polls Placement until ok(p) or a timeout.
func waitPlacement(t *testing.T, win *Window, what string, ok func(ptypes.Placement) bool) ptypes.Placement {
	t.Helper()
	var p ptypes.Placement
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		p, _ = win.Placement()
		if ok(p) {
			return p
		}
	}
	t.Fatalf("%s: placement %+v", what, p)
	return p
}

func TestPlacementPositionIntegration(t *testing.T) {
	win := openPlaced(t, 400, 300, ptypes.OpenOptions{X: 150, Y: 120, HasPos: true})
	p := waitPlacement(t, win, "position", func(p ptypes.Placement) bool { return p.HasPos && p.X == 150 && p.Y == 120 })
	if p.W != 400 || p.H != 300 || p.Maximized || p.Display.Empty() {
		t.Errorf("placement %+v", p)
	}
}

func TestPlacementMaximizedIntegration(t *testing.T) {
	win := openPlaced(t, 400, 300, ptypes.OpenOptions{X: 60, Y: 80, HasPos: true, Maximized: true})
	waitPlacement(t, win, "maximized size", func(ptypes.Placement) bool { w, h := win.Size(); return w > 1000 && h > 600 })
	p := waitPlacement(t, win, "maximized", func(p ptypes.Placement) bool { return p.Maximized })
	if p.W != 400 || p.H != 300 || !p.HasPos || p.X != 60 || p.Y != 80 {
		t.Errorf("normal bounds while maximized: %+v", p)
	}
	// the window manager's state, not only ours
	typ, format, val, _, err := win.c.getProperty(win.id, win.atoms.netWMState, false, atomAtom, 0, 64)
	n := 0
	for i := 0; err == nil && typ == atomAtom && format == 32 && i+4 <= len(val); i += 4 {
		if v := le.Uint32(val[i:]); v == win.atoms.netWMStateMaxVert || v == win.atoms.netWMStateMaxHorz {
			n++
		}
	}
	if n != 2 {
		t.Errorf("_NET_WM_STATE has %d maximized atoms", n)
	}
}

func TestPlacementOffscreenIntegration(t *testing.T) {
	win := openPlaced(t, 400, 300, ptypes.OpenOptions{X: 30000, Y: -20000, HasPos: true, Display: image.Rect(20000, -20000, 22000, -18000)})
	si, ok := win.ScreenInfo()
	if !ok {
		t.Skip("no screen info")
	}
	p := waitPlacement(t, win, "on screen", func(p ptypes.Placement) bool {
		return p.HasPos && image.Rect(p.X, p.Y, p.X+p.W, p.Y+p.H).In(si.Monitor)
	})
	if p.W != 400 || p.H != 300 {
		t.Errorf("size %+v", p)
	}
}

// Iconifying the window (ICCCM WM_CHANGE_STATE IconicState) reports a
// hidden WindowStateEvent once the window manager sets
// _NET_WM_STATE_HIDDEN; activating it again reports it visible.
func TestWindowStateHiddenIntegration(t *testing.T) {
	win := openPlaced(t, 300, 200, ptypes.OpenOptions{})
	atoms, err := win.c.internAtoms([]string{"WM_CHANGE_STATE"}, false)
	if err != nil {
		t.Fatal(err)
	}
	waitState := func(hidden bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case e := <-win.Events():
				if ws, ok := e.(ptypes.WindowStateEvent); ok && ws.Hidden == hidden {
					return
				}
			case <-deadline:
				t.Fatalf("no WindowStateEvent{Hidden: %v}", hidden)
			}
		}
	}
	var ev [32]byte
	ev[0] = evClientMessage
	ev[1] = 32
	le.PutUint32(ev[4:], win.id)
	le.PutUint32(ev[8:], atoms[0])
	le.PutUint32(ev[12:], 3) // IconicState
	const substructureNotify, substructureRedirect = 1 << 19, 1 << 20
	if err := win.c.sendEvent(false, win.c.screen.Root, substructureNotify|substructureRedirect, ev); err != nil {
		t.Fatal(err)
	}
	waitState(true)
	if p, _ := win.Placement(); !p.Minimized {
		t.Errorf("placement while iconified: %+v", p)
	}
	// restore: _NET_ACTIVE_WINDOW from a pager (source 2)
	act, err := win.c.internAtoms([]string{"_NET_ACTIVE_WINDOW"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ev = [32]byte{}
	ev[0] = evClientMessage
	ev[1] = 32
	le.PutUint32(ev[4:], win.id)
	le.PutUint32(ev[8:], act[0])
	le.PutUint32(ev[12:], 2)
	if err := win.c.sendEvent(false, win.c.screen.Root, substructureNotify|substructureRedirect, ev); err != nil {
		t.Fatal(err)
	}
	waitState(false)
}
