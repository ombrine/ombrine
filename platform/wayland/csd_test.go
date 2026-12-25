//go:build linux

package wayland

import (
	"image"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func globalsWithoutDecoration() []fakeGlobal {
	var out []fakeGlobal
	for _, g := range defaultGlobals() {
		if g.iface == "zxdg_decoration_manager_v1" {
			continue
		}
		out = append(out, g)
	}
	return out
}

func requireFramer(t *testing.T, win *Window) ptypes.WindowFramer {
	t.Helper()
	wf, ok := any(win).(ptypes.WindowFramer)
	if !ok {
		t.Fatal("wayland.Window does not implement ptypes.WindowFramer")
	}
	return wf
}

// TestFakeCSDNoDecorationManager tests the GNOME/mutter case where the
// compositor offers no zxdg_decoration_manager_v1 global: client-side
// decorations are active, and move, resize, minimize, maximize/restore,
// window menu and set_window_geometry requests work over the wire.
func TestFakeCSDNoDecorationManager(t *testing.T) {
	s := newFakeServer(t, globalsWithoutDecoration())
	win := openFake(t, s, 640, 480)
	wf := requireFramer(t, win)

	st := wf.WindowFrameState()
	if !st.ClientDecorated || st.Maximized || st.Fullscreen || st.Tiled != 0 {
		t.Fatalf("initial frame state = %+v, want ClientDecorated only", st)
	}

	// set_window_geometry sent on initial present.
	s.waitReq(t, "xdg_surface.set_window_geometry", func(r fakeReq) bool {
		return r.args[0].i() == 0 && r.args[1].i() == 0 && r.args[2].i() == 640 && r.args[3].i() == 480
	})

	ptr := s.object("wl_pointer")
	seat := s.object("wl_seat")
	surf := s.surf()

	// Pointer enters and presses button 1: MouseEvent carries serial,
	// and StartMove sends xdg_toplevel.move(seat, serial).
	s.send(newMsg(ptr, 0).u32(s.nextSerial()).u32(surf).fixed(200).fixed(15))
	waitEvent(t, win, "enter", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseEnter
	})

	moveSerial := uint32(42)
	s.send(newMsg(ptr, 3).u32(moveSerial).u32(0).u32(btnLeft).u32(1))
	ev := waitEvent(t, win, "down", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown && m.Button == ptypes.ButtonLeft
	}).(ptypes.MouseEvent)
	if ev.Serial != moveSerial {
		t.Fatalf("MouseEvent.Serial = %d, want %d", ev.Serial, moveSerial)
	}
	wf.StartMove(ev.Serial)
	r := s.waitReq(t, "xdg_toplevel.move", nil)
	if r.args[0].u != seat || r.args[1].u != moveSerial {
		t.Fatalf("xdg_toplevel.move args = (%d, %d), want (%d, %d)", r.args[0].u, r.args[1].u, seat, moveSerial)
	}

	// All 8 resize edges send matching xdg_toplevel.resize_edge values.
	edges := []struct {
		edge ptypes.ResizeEdge
		want uint32
	}{
		{ptypes.ResizeEdgeTop, 1},
		{ptypes.ResizeEdgeBottom, 2},
		{ptypes.ResizeEdgeLeft, 4},
		{ptypes.ResizeEdgeTopLeft, 5},
		{ptypes.ResizeEdgeBottomLeft, 6},
		{ptypes.ResizeEdgeRight, 8},
		{ptypes.ResizeEdgeTopRight, 9},
		{ptypes.ResizeEdgeBottomRight, 10},
	}
	for i, tc := range edges {
		ser := uint32(100 + i)
		wf.StartResize(tc.edge, ser)
		req := s.waitReq(t, "xdg_toplevel.resize", nil)
		if req.args[0].u != seat || req.args[1].u != ser || req.args[2].u != tc.want {
			t.Fatalf("edge %v: resize args = (%d, %d, %d), want (%d, %d, %d)",
				tc.edge, req.args[0].u, req.args[1].u, req.args[2].u, seat, ser, tc.want)
		}
	}

	// Contradictory or empty edges are ignored (never sent on the wire).
	wf.StartResize(ptypes.ResizeEdgeNone, 200)
	wf.StartResize(ptypes.ResizeEdgeTop|ptypes.ResizeEdgeBottom, 201)
	wf.StartResize(ptypes.ResizeEdgeLeft|ptypes.ResizeEdgeRight, 202)
	wf.Minimize()
	// Minimize arrives without any intervening resize request.
	for {
		select {
		case req := <-s.reqs:
			if req.iface+"."+req.name == "xdg_toplevel.resize" {
				t.Fatalf("unexpected resize for invalid edge: %+v", req.args)
			}
			if req.iface+"."+req.name == "xdg_toplevel.set_minimized" {
				goto afterMin
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for xdg_toplevel.set_minimized")
		}
	}
afterMin:

	// Maximize / unset_maximized and configure state tracking.
	wf.SetMaximized(true)
	s.waitReq(t, "xdg_toplevel.set_maximized", nil)
	s.configure(s.tl(), s.xs(), 1920, 1080, []uint32{toplevelStateMaximized})
	fe := waitEvent(t, win, "maximized frame", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && f.State.Maximized
	}).(ptypes.WindowFrameEvent)
	if !fe.State.ClientDecorated || !fe.State.Maximized {
		t.Fatalf("frame state after maximize = %+v", fe.State)
	}
	// Resize is skipped while maximized.
	wf.StartResize(ptypes.ResizeEdgeRight, 210)
	wf.SetMaximized(false)
	for {
		select {
		case req := <-s.reqs:
			if req.iface+"."+req.name == "xdg_toplevel.resize" {
				t.Fatalf("unexpected resize while maximized: %+v", req.args)
			}
			if req.iface+"."+req.name == "xdg_toplevel.unset_maximized" {
				goto afterUnmax
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for xdg_toplevel.unset_maximized")
		}
	}
afterUnmax:
	s.configure(s.tl(), s.xs(), 640, 480, nil)
	waitEvent(t, win, "unmaximized frame", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && !f.State.Maximized
	})

	// ShowWindowMenu converts device pixels to logical coordinates at scale 2.
	out := s.object("wl_output")
	s.send(newMsg(out, 3).i32(2))
	s.send(newMsg(out, 2))
	s.send(newMsg(surf, 0).u32(out))
	waitEvent(t, win, "scale 2", func(e ptypes.Event) bool {
		se, ok := e.(ptypes.ScaleEvent)
		return ok && se.Scale == 2
	})
	menuSerial := uint32(333)
	wf.ShowWindowMenu(240, 28, menuSerial)
	mr := s.waitReq(t, "xdg_toplevel.show_window_menu", nil)
	if mr.args[0].u != seat || mr.args[1].u != menuSerial || mr.args[2].i() != 120 || mr.args[3].i() != 14 {
		t.Fatalf("show_window_menu args = (%d, %d, %d, %d), want (%d, %d, 120, 14)",
			mr.args[0].u, mr.args[1].u, mr.args[2].i(), mr.args[3].i(), seat, menuSerial)
	}
}

// TestFakeCSDDecorationModes checks server-side vs client-side decoration
// negotiation via zxdg_decoration_manager_v1 and runtime mode switches.
func TestFakeCSDDecorationModes(t *testing.T) {
	s := newFakeServer(t, defaultGlobals())
	var decoID atomic.Uint32
	s.setOnRequest(func(r fakeReq) bool {
		if r.iface == "zxdg_decoration_manager_v1" && r.name == "get_toplevel_decoration" {
			decoID.Store(r.args[0].u)
		}
		if r.iface == "zxdg_toplevel_decoration_v1" && r.name == "set_mode" {
			// Compositor grants server-side decorations before the first configure.
			s.send(newMsg(r.obj, 0).u32(decorationModeServerSide))
		}
		return false
	})
	win := openFake(t, s, 400, 300)
	wf := requireFramer(t, win)
	if st := wf.WindowFrameState(); st.ClientDecorated {
		t.Fatalf("expected ClientDecorated=false with server-side decorations, got %+v", st)
	}

	// Compositor dynamically switches to client-side mode (1).
	s.send(newMsg(decoID.Load(), 0).u32(1))
	s.configure(s.tl(), s.xs(), 400, 300, nil)
	fe := waitEvent(t, win, "client-side switch", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && f.State.ClientDecorated
	}).(ptypes.WindowFrameEvent)
	if !fe.State.ClientDecorated {
		t.Fatalf("expected ClientDecorated=true, got %+v", fe.State)
	}

	// Switch back to server-side mode (2).
	s.send(newMsg(decoID.Load(), 0).u32(decorationModeServerSide))
	s.configure(s.tl(), s.xs(), 400, 300, nil)
	waitEvent(t, win, "server-side switch", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && !f.State.ClientDecorated
	})
}

// TestFakeCSDTiledAndFullscreenStates checks that tiled_* and fullscreen
// states are tracked in WindowFrameState and prevent invalid resizes/moves.
func TestFakeCSDTiledAndFullscreenStates(t *testing.T) {
	s := newFakeServer(t, globalsWithoutDecoration())
	win := openFake(t, s, 600, 400)
	wf := requireFramer(t, win)

	// Half-tiled on left (left + top + bottom tiled; right free).
	const (
		stateTiledLeft   = 5
		stateTiledRight  = 6
		stateTiledTop    = 7
		stateTiledBottom = 8
	)
	s.configure(s.tl(), s.xs(), 960, 1080, []uint32{stateTiledLeft, stateTiledTop, stateTiledBottom})
	fe := waitEvent(t, win, "half-tiled", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && f.State.Tiled != 0
	}).(ptypes.WindowFrameEvent)
	wantTiled := ptypes.ResizeEdgeLeft | ptypes.ResizeEdgeTop | ptypes.ResizeEdgeBottom
	if fe.State.Tiled != wantTiled {
		t.Fatalf("Tiled = %v, want %v", fe.State.Tiled, wantTiled)
	}

	// Tiled edges are masked out: Left is skipped, TopLeft is skipped,
	// TopRight becomes Right (only the untiled edge), Right succeeds.
	wf.StartResize(ptypes.ResizeEdgeLeft, 401)
	wf.StartResize(ptypes.ResizeEdgeTopLeft, 402)
	wf.StartResize(ptypes.ResizeEdgeTopRight, 403)
	r := s.waitReq(t, "xdg_toplevel.resize", nil)
	if r.args[1].u != 403 || r.args[2].u != uint32(ptypes.ResizeEdgeRight) {
		t.Fatalf("half-tiled resize = serial %d edge %d, want serial 403 edge %d", r.args[1].u, r.args[2].u, ptypes.ResizeEdgeRight)
	}

	// Fully tiled: all resize edges skipped.
	s.configure(s.tl(), s.xs(), 960, 1080, []uint32{stateTiledLeft, stateTiledRight, stateTiledTop, stateTiledBottom})
	waitEvent(t, win, "full-tiled", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && f.State.Tiled == (ptypes.ResizeEdgeLeft|ptypes.ResizeEdgeRight|ptypes.ResizeEdgeTop|ptypes.ResizeEdgeBottom)
	})
	wf.StartResize(ptypes.ResizeEdgeRight, 404)

	// Fullscreen: both move and resize skipped.
	s.configure(s.tl(), s.xs(), 1920, 1080, []uint32{toplevelStateFullscreen})
	waitEvent(t, win, "fullscreen", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && f.State.Fullscreen
	})
	wf.StartMove(405)
	wf.StartResize(ptypes.ResizeEdgeBottomRight, 406)

	// Send a marker request (Minimize) and ensure none of 404/405/406 went out.
	wf.Minimize()
	for {
		select {
		case req := <-s.reqs:
			switch req.iface + "." + req.name {
			case "xdg_toplevel.move", "xdg_toplevel.resize":
				t.Fatalf("unexpected %s.%s while tiled/fullscreen: %+v", req.iface, req.name, req.args)
			case "xdg_toplevel.set_minimized":
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for sentinel set_minimized")
		}
	}
}

// TestFakeCSDFallbackPressSerial checks that passing serial 0 uses the
// latest pointer button press serial (not a subsequent keyboard serial)
// and refuses to send serial 0 before any button press.
func TestFakeCSDFallbackPressSerial(t *testing.T) {
	s := newFakeServer(t, globalsWithoutDecoration())
	win := openFake(t, s, 300, 200)
	wf := requireFramer(t, win)

	// Before any pointer button press, serial 0 must not send move.
	wf.StartMove(0)

	ptr := s.object("wl_pointer")
	kb := s.object("wl_keyboard")
	surf := s.surf()
	s.send(newMsg(ptr, 0).u32(10).u32(surf).fixed(50).fixed(10))
	waitEvent(t, win, "enter", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseEnter
	})
	s.send(newMsg(ptr, 3).u32(77).u32(0).u32(btnLeft).u32(1))
	waitEvent(t, win, "down", func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown
	})
	// Subsequent keyboard press updates lastSerial to 88, but pressSerial stays 77.
	s.send(newMsg(kb, 1).u32(87).u32(surf).array(nil))
	s.send(newMsg(kb, 3).u32(88).u32(0).u32(30).u32(1))
	waitEvent(t, win, "key", func(e ptypes.Event) bool {
		k, ok := e.(ptypes.KeyEvent)
		return ok && k.Down
	})

	wf.StartMove(0)
	r := s.waitReq(t, "xdg_toplevel.move", nil)
	if r.args[1].u != 77 {
		t.Fatalf("fallback move serial = %d, want 77 (pointer press serial)", r.args[1].u)
	}
}

// TestFakeCSDDecorationLatchedUntilConfigure verifies the xdg-decoration-v1
// double-buffering rule: zxdg_toplevel_decoration_v1.configure must not take
// effect or emit WindowFrameEvent until the following xdg_surface.configure
// (and after ack_configure). Also checks hostile decoration mode values.
func TestFakeCSDDecorationLatchedUntilConfigure(t *testing.T) {
	s := newFakeServer(t, defaultGlobals())
	var decoID atomic.Uint32
	s.setOnRequest(func(r fakeReq) bool {
		if r.iface == "zxdg_decoration_manager_v1" && r.name == "get_toplevel_decoration" {
			decoID.Store(r.args[0].u)
		}
		if r.iface == "zxdg_toplevel_decoration_v1" && r.name == "set_mode" {
			s.send(newMsg(r.obj, 0).u32(decorationModeServerSide))
		}
		return false
	})
	win := openFake(t, s, 400, 300)
	wf := requireFramer(t, win)
	if st := wf.WindowFrameState(); st.ClientDecorated {
		t.Fatalf("expected initial ClientDecorated=false, got %+v", st)
	}

	// Send zxdg_toplevel_decoration_v1.configure(client=1) WITHOUT xdg_surface.configure.
	s.send(newMsg(decoID.Load(), 0).u32(decorationModeClientSide))
	if err := win.c.roundtrip(); err != nil {
		t.Fatalf("roundtrip after deco configure: %v", err)
	}
	if st := wf.WindowFrameState(); st.ClientDecorated {
		t.Fatalf("decoration configure took effect before xdg_surface.configure: %+v", st)
	}
	select {
	case ev := <-win.Events():
		if f, ok := ev.(ptypes.WindowFrameEvent); ok {
			t.Fatalf("unexpected WindowFrameEvent before xdg_surface.configure: %+v", f)
		}
	default:
	}

	// Now send xdg_toplevel.configure(500, 400) + xdg_surface.configure:
	// ack_configure must be sent and WindowFrameEvent emitted with ClientDecorated=true.
	s.configure(s.tl(), s.xs(), 500, 400, nil)
	s.waitReq(t, "xdg_surface.ack_configure", nil)
	fe := waitEvent(t, win, "latched CSD frame event", func(e ptypes.Event) bool {
		f, ok := e.(ptypes.WindowFrameEvent)
		return ok && f.State.ClientDecorated
	}).(ptypes.WindowFrameEvent)
	if !fe.State.ClientDecorated {
		t.Fatalf("expected ClientDecorated=true after configure, got %+v", fe.State)
	}
	// Present at new size must send updated set_window_geometry(0, 0, 500, 400).
	img := image.NewRGBA(image.Rect(0, 0, 500, 400))
	if err := win.Present(img, img.Rect); err != nil {
		t.Fatalf("Present after resize: %v", err)
	}
	s.waitReq(t, "xdg_surface.set_window_geometry", func(r fakeReq) bool {
		return r.args[0].i() == 0 && r.args[1].i() == 0 && r.args[2].i() == 500 && r.args[3].i() == 400
	})

	// Hostile/unknown decoration mode values must not panic and default to CSD.
	for _, mode := range []uint32{0, 99, 0xffffffff} {
		s.send(newMsg(decoID.Load(), 0).u32(mode))
		s.configure(s.tl(), s.xs(), 500, 400, nil)
		s.waitReq(t, "xdg_surface.ack_configure", nil)
		if err := win.c.roundtrip(); err != nil {
			t.Fatalf("roundtrip after hostile mode %d: %v", mode, err)
		}
		if st := wf.WindowFrameState(); !st.ClientDecorated {
			t.Fatalf("hostile mode %d: expected ClientDecorated=true, got %+v", mode, st)
		}
	}
}

// TestFakeCSDShowWindowMenuClampingAndFractionalScale checks ShowWindowMenu
// coordinate clamping and conversion under fractional scaling, plus updated
// set_window_geometry after a resize configure.
func TestFakeCSDShowWindowMenuClampingAndFractionalScale(t *testing.T) {
	globs := append(globalsWithoutDecoration(),
		fakeGlobal{20, "wp_viewporter", 1},
		fakeGlobal{21, "wp_fractional_scale_manager_v1", 1},
	)
	s := newFakeServer(t, globs)
	win := openFake(t, s, 600, 400)
	wf := requireFramer(t, win)

	// Set fractional scale 1.5 (180/120).
	frac := s.object("wp_fractional_scale_v1")
	s.send(newMsg(frac, 0).u32(180))
	waitEvent(t, win, "fractional scale 1.5", func(e ptypes.Event) bool {
		se, ok := e.(ptypes.ScaleEvent)
		return ok && se.Scale == 1.5
	})

	seat := s.object("wl_seat")
	// Fractional conversion: (300, 45) / 1.5 = (200, 30).
	wf.ShowWindowMenu(300, 45, 501)
	r := s.waitReq(t, "xdg_toplevel.show_window_menu", nil)
	if r.args[0].u != seat || r.args[1].u != 501 || r.args[2].i() != 200 || r.args[3].i() != 30 {
		t.Fatalf("fractional show_window_menu = (%d,%d,%d,%d), want (%d,501,200,30)",
			r.args[0].u, r.args[1].u, r.args[2].i(), r.args[3].i(), seat)
	}

	// Negative coordinates clamp to (0, 0).
	wf.ShowWindowMenu(-100, -50, 502)
	r = s.waitReq(t, "xdg_toplevel.show_window_menu", nil)
	if r.args[2].i() != 0 || r.args[3].i() != 0 {
		t.Fatalf("negative show_window_menu = (%d,%d), want (0,0)", r.args[2].i(), r.args[3].i())
	}

	// Coordinates past window bounds clamp to logical (600, 400).
	wf.ShowWindowMenu(9999, 8888, 503)
	r = s.waitReq(t, "xdg_toplevel.show_window_menu", nil)
	if r.args[2].i() != 600 || r.args[3].i() != 400 {
		t.Fatalf("overflow show_window_menu = (%d,%d), want (600,400)", r.args[2].i(), r.args[3].i())
	}

	// Resize window to logical 800x500 -> Present sends updated set_window_geometry.
	s.configure(s.tl(), s.xs(), 800, 500, nil)
	waitEvent(t, win, "resize 800x500", func(e ptypes.Event) bool {
		re, ok := e.(ptypes.ResizeEvent)
		return ok && re.W == 1200 && re.H == 750
	})
	img := image.NewRGBA(image.Rect(0, 0, 1200, 750))
	if err := win.Present(img, img.Rect); err != nil {
		t.Fatalf("Present 1200x750: %v", err)
	}
	s.waitReq(t, "xdg_surface.set_window_geometry", func(r fakeReq) bool {
		return r.args[0].i() == 0 && r.args[1].i() == 0 && r.args[2].i() == 800 && r.args[3].i() == 500
	})
}
