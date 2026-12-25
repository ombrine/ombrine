package ui

import (
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/a11y"
	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

type csdResizeCall struct {
	edge   platform.ResizeEdge
	serial uint32
}

type csdMenuCall struct {
	x, y   int
	serial uint32
}

// fakeCSDWindow wraps a fancyWindow with platform.WindowFramer
// to exercise client-side window management in ui tests.
type fakeCSDWindow struct {
	*fancyWindow

	mu        sync.Mutex
	state     platform.WindowFrameState
	cursor    platform.Cursor
	moves     []uint32
	resizes   []csdResizeCall
	minimizes int
	maxReqs   []bool
	menus     []csdMenuCall
}

var (
	_ platform.WindowFramer = (*fakeCSDWindow)(nil)
	_ platform.Scaler       = (*fakeCSDWindow)(nil)
)

func newFakeCSDWindow(w, h int, scale float64, csd bool) *fakeCSDWindow {
	if scale <= 0 {
		scale = 1
	}
	return &fakeCSDWindow{
		fancyWindow: newFancy(w, h, scale),
		state:       platform.WindowFrameState{ClientDecorated: csd},
	}
}

func (w *fakeCSDWindow) SetCursor(c platform.Cursor) {
	w.mu.Lock()
	w.cursor = c
	w.mu.Unlock()
	w.fancyWindow.SetCursor(c)
}

func (w *fakeCSDWindow) Cursor() platform.Cursor {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cursor
}

func (w *fakeCSDWindow) WindowFrameState() platform.WindowFrameState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

func (w *fakeCSDWindow) SetFrameState(st platform.WindowFrameState) {
	w.mu.Lock()
	w.state = st
	w.mu.Unlock()
	w.Inject(platform.WindowFrameEvent{State: st})
}

func (w *fakeCSDWindow) StartMove(serial uint32) {
	w.mu.Lock()
	w.moves = append(w.moves, serial)
	w.mu.Unlock()
}

func (w *fakeCSDWindow) StartResize(edge platform.ResizeEdge, serial uint32) {
	w.mu.Lock()
	w.resizes = append(w.resizes, csdResizeCall{edge: edge, serial: serial})
	w.mu.Unlock()
}

func (w *fakeCSDWindow) Minimize() {
	w.mu.Lock()
	w.minimizes++
	w.mu.Unlock()
}

func (w *fakeCSDWindow) SetMaximized(on bool) {
	w.mu.Lock()
	w.maxReqs = append(w.maxReqs, on)
	w.mu.Unlock()
}

func (w *fakeCSDWindow) ShowWindowMenu(x, y int, serial uint32) {
	w.mu.Lock()
	w.menus = append(w.menus, csdMenuCall{x: x, y: y, serial: serial})
	w.mu.Unlock()
}

func (w *fakeCSDWindow) resetLog() {
	w.mu.Lock()
	w.moves = nil
	w.resizes = nil
	w.minimizes = 0
	w.maxReqs = nil
	w.menus = nil
	w.mu.Unlock()
}

func (w *fakeCSDWindow) snapshotLog() (moves []uint32, resizes []csdResizeCall, minimizes int, maxReqs []bool, menus []csdMenuCall) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]uint32(nil), w.moves...), append([]csdResizeCall(nil), w.resizes...), w.minimizes,
		append([]bool(nil), w.maxReqs...), append([]csdMenuCall(nil), w.menus...)
}

func startCSDUI(t *testing.T, win *fakeCSDWindow) (*Browser, chan error) {
	t.Helper()
	b, rawDone := startMenuUI(t, Config{Window: win, Home: "about:blank", Profile: profile.OpenInMemory(), Quiet: true})
	done := make(chan error, 1)
	closed := make(chan struct{})
	go func() {
		done <- <-rawDone
		close(closed)
	}()
	t.Cleanup(func() {
		select {
		case <-closed:
		default:
			quitUI(t, win.fancyWindow, done)
		}
	})
	return b, done
}

func clickAt(win *fakeCSDWindow, x, y int, button, buttons int, serial uint32) {
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: x, Y: y, Button: button, Buttons: buttons, Kind: platform.MouseDown, Serial: serial})
	win.Inject(platform.MouseEvent{X: x, Y: y, Button: button, Buttons: 0, Kind: platform.MouseUp})
}

// TestCSDWindowControlsAndHitRegions checks the minimize, maximize/restore
// and close buttons' hit regions, click actions and accessibility nodes.
func TestCSDWindowControlsAndHitRegions(t *testing.T) {
	win := newFakeCSDWindow(900, 600, 1, true)
	b, done := startCSDUI(t, win)

	// Locate the three window control buttons in the right end of the tab strip.
	findStripName := func(want string) (geom.Point, bool) {
		var pt geom.Point
		var ok bool
		onUI(t, b, func() {
			for x := b.uiW() - 1; x >= 0; x -= 2 {
				if b.stripHit(geom.Pt(x, 15)) == want {
					// scan to find horizontal center of this hit region
					hi := x
					lo := x
					for lo > 0 && b.stripHit(geom.Pt(lo-1, 15)) == want {
						lo--
					}
					pt = geom.Pt((lo+hi)/2, 15)
					ok = true
					return
				}
			}
		})
		return pt, ok
	}

	minPt, okMin := findStripName("winmin")
	maxPt, okMax := findStripName("winmax")
	clsPt, okCls := findStripName("winclose")
	srchPt, okSrch := findStripName("tabsearch")
	if !okMin || !okMax || !okCls || !okSrch {
		t.Fatalf("missing strip controls: min=%v max=%v close=%v search=%v", okMin, okMax, okCls, okSrch)
	}
	if !(srchPt.X < minPt.X && minPt.X < maxPt.X && maxPt.X < clsPt.X) {
		t.Fatalf("button order wrong: search=%.0f min=%.0f max=%.0f close=%.0f", srchPt.X, minPt.X, maxPt.X, clsPt.X)
	}

	// Minimize button click.
	clickAt(win, int(minPt.X), int(minPt.Y), platform.ButtonLeft, platform.ButtonsLeft, 11)
	waitUntil(t, "minimize", func() bool {
		_, _, mins, _, _ := win.snapshotLog()
		return mins == 1
	})

	// Maximize button click -> SetMaximized(true).
	clickAt(win, int(maxPt.X), int(maxPt.Y), platform.ButtonLeft, platform.ButtonsLeft, 12)
	waitUntil(t, "maximize true", func() bool {
		_, _, _, maxs, _ := win.snapshotLog()
		return len(maxs) == 1 && maxs[0]
	})

	// Compositor reports maximized; clicking winmax again -> SetMaximized(false).
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true, Maximized: true})
	onUI(t, b, func() {})
	clickAt(win, int(maxPt.X), int(maxPt.Y), platform.ButtonLeft, platform.ButtonsLeft, 13)
	waitUntil(t, "maximize false", func() bool {
		_, _, _, maxs, _ := win.snapshotLog()
		return len(maxs) == 2 && !maxs[1]
	})

	// Accessibility tree exposes Minimize, Restore (while maximized) and Close.
	b.Hub().SetActive(true)
	onUI(t, b, func() { b.dirtyCh = true; b.a11ySync() })
	var foundMin, foundRestore, foundClose bool
	b.Hub().Root().Read(func(v a11y.View) {
		var walk func(id a11y.NodeID)
		walk = func(id a11y.NodeID) {
			n := v.Node(id)
			if n == nil {
				return
			}
			if n.Role == a11y.RoleButton {
				switch n.Name {
				case "Minimize":
					foundMin = true
				case "Restore":
					foundRestore = true
				case "Close":
					if n.Bounds.Min.X > 700 { // window close button, not tab close
						foundClose = true
					}
				}
			}
			for _, cid := range n.Children {
				walk(cid)
			}
		}
		walk(axWindow)
	})
	if !foundMin || !foundRestore || !foundClose {
		t.Errorf("a11y CSD buttons missing: min=%v restore=%v close=%v", foundMin, foundRestore, foundClose)
	}

	// Accessibility DoDefault actions route through chromeAction -> activateChrome -> stripClick.
	win.resetLog()
	if !b.Hub().Root().Do(a11y.Action{Kind: a11y.DoDefault, Node: axWinMin}) {
		t.Fatal("a11y DoDefault on axWinMin returned false")
	}
	waitUntil(t, "a11y minimize", func() bool {
		_, _, mins, _, _ := win.snapshotLog()
		return mins == 1
	})
	if !b.Hub().Root().Do(a11y.Action{Kind: a11y.DoDefault, Node: axWinMax}) {
		t.Fatal("a11y DoDefault on axWinMax returned false")
	}
	waitUntil(t, "a11y restore", func() bool {
		_, _, _, maxs, _ := win.snapshotLog()
		return len(maxs) == 1 && !maxs[0]
	})

	// Close button closes the window cleanly.
	clickAt(win, int(clsPt.X), int(clsPt.Y), platform.ButtonLeft, platform.ButtonsLeft, 14)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("window close button did not close the window")
	}
}

// TestCSDDragDoubleClickAndWindowMenu verifies drag-slop move, double-click
// maximize toggle, and right-click window menu on both the horizontal tab strip
// and the vertical-tabs title row.
func TestCSDDragDoubleClickAndWindowMenu(t *testing.T) {
	origNow := csdNow
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	csdNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	t.Cleanup(func() { csdNow = origNow })

	win := newFakeCSDWindow(900, 600, 1, true)
	b, _ := startCSDUI(t, win)

	// Empty drag area in horizontal tab strip (well right of the single tab and +).
	dragX, dragY := 500, 15
	var hit string
	onUI(t, b, func() { hit = b.stripHit(geom.Pt(float64(dragX), float64(dragY))) })
	if hit != "" {
		t.Fatalf("expected empty drag area at (%d,%d), got %q", dragX, dragY, hit)
	}

	// Drag past dragSlop sends StartMove with that press's serial.
	win.Inject(platform.MouseEvent{X: dragX, Y: dragY, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 101})
	win.Inject(platform.MouseEvent{X: dragX + 10, Y: dragY, Buttons: platform.ButtonsLeft, Kind: platform.MouseMove})
	waitUntil(t, "StartMove", func() bool {
		moves, _, _, _, _ := win.snapshotLog()
		return len(moves) == 1 && moves[0] == 101
	})
	win.Inject(platform.MouseEvent{X: dragX + 10, Y: dragY, Kind: platform.MouseLeave})
	win.Inject(platform.MouseEvent{X: dragX, Y: dragY, Kind: platform.MouseEnter})

	// Stationary double-click toggles maximize (does NOT send a second move).
	clickAt(win, dragX, dragY, platform.ButtonLeft, platform.ButtonsLeft, 102)
	advance(100 * time.Millisecond)
	clickAt(win, dragX, dragY, platform.ButtonLeft, platform.ButtonsLeft, 103)
	waitUntil(t, "double-click maximize", func() bool {
		_, _, _, maxs, _ := win.snapshotLog()
		return len(maxs) == 1 && maxs[0]
	})
	moves, _, _, _, _ := win.snapshotLog()
	if len(moves) != 1 {
		t.Fatalf("moves after double-click = %v, want only [101]", moves)
	}

	// Update state to maximized; double-click unmaximizes.
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true, Maximized: true})
	onUI(t, b, func() {})
	win.resetLog()
	advance(1 * time.Second)
	clickAt(win, dragX, dragY, platform.ButtonLeft, platform.ButtonsLeft, 104)
	advance(100 * time.Millisecond)
	clickAt(win, dragX, dragY, platform.ButtonLeft, platform.ButtonsLeft, 105)
	waitUntil(t, "double-click unmaximize", func() bool {
		_, _, _, maxs, _ := win.snapshotLog()
		return len(maxs) == 1 && !maxs[0]
	})

	// Right-click on empty drag area sends ShowWindowMenu.
	win.Inject(platform.MouseEvent{X: dragX, Y: dragY, Button: platform.ButtonRight, Buttons: platform.ButtonsRight, Kind: platform.MouseDown, Serial: 106})
	waitUntil(t, "ShowWindowMenu", func() bool {
		_, _, _, _, menus := win.snapshotLog()
		return len(menus) == 1 && menus[0] == (csdMenuCall{x: dragX, y: dragY, serial: 106})
	})

	// Vertical tabs mode: title row also supports move, double-click and window menu.
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true})
	onUI(t, b, func() { b.setVerticalTabs(true) })
	win.resetLog()

	vtX, vtY := 450, 15
	win.Inject(platform.MouseEvent{X: vtX, Y: vtY, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 201})
	win.Inject(platform.MouseEvent{X: vtX + 10, Y: vtY, Buttons: platform.ButtonsLeft, Kind: platform.MouseMove})
	waitUntil(t, "vtabs StartMove", func() bool {
		moves, _, _, _, _ := win.snapshotLog()
		return len(moves) == 1 && moves[0] == 201
	})
	win.Inject(platform.MouseEvent{X: vtX, Y: vtY, Button: platform.ButtonRight, Buttons: platform.ButtonsRight, Kind: platform.MouseDown, Serial: 202})
	waitUntil(t, "vtabs ShowWindowMenu", func() bool {
		_, _, _, _, menus := win.snapshotLog()
		return len(menus) == 1 && menus[0] == (csdMenuCall{x: vtX, y: vtY, serial: 202})
	})
}

// TestCSDResizeEdgesAndCursors verifies hover cursors and StartResize on all
// 8 edges/corners, HiDPI scaling, and skipping when maximized/fullscreen/tiled.
func TestCSDResizeEdgesAndCursors(t *testing.T) {
	// Test at scale 2 (logical 500x400, device 1000x800).
	win := newFakeCSDWindow(1000, 800, 2, true)
	b, _ := startCSDUI(t, win)

	cases := []struct {
		name string
		x, y int // device px
		edge platform.ResizeEdge
		cur  platform.Cursor
	}{
		{"top", 500, 2, platform.ResizeEdgeTop, platform.CursorNResize},
		{"bottom", 500, 798, platform.ResizeEdgeBottom, platform.CursorSResize},
		{"left", 2, 400, platform.ResizeEdgeLeft, platform.CursorWResize},
		{"right", 998, 400, platform.ResizeEdgeRight, platform.CursorEResize},
		{"top-left", 4, 4, platform.ResizeEdgeTopLeft, platform.CursorNWResize},
		{"top-right", 996, 4, platform.ResizeEdgeTopRight, platform.CursorNEResize},
		{"bottom-left", 4, 796, platform.ResizeEdgeBottomLeft, platform.CursorSWResize},
		{"bottom-right", 996, 796, platform.ResizeEdgeBottomRight, platform.CursorSEResize},
	}
	for i, tc := range cases {
		win.resetLog()
		win.Inject(platform.MouseEvent{X: tc.x, Y: tc.y, Kind: platform.MouseMove})
		waitUntil(t, "cursor "+tc.name, func() bool { return win.Cursor() == tc.cur })
		ser := uint32(300 + i)
		win.Inject(platform.MouseEvent{X: tc.x, Y: tc.y, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: ser})
		waitUntil(t, "resize "+tc.name, func() bool {
			_, res, _, _, _ := win.snapshotLog()
			return len(res) == 1 && res[0].edge == tc.edge && res[0].serial == ser
		})
	}

	// Moving back to interior restores default cursor.
	win.Inject(platform.MouseEvent{X: 500, Y: 400, Kind: platform.MouseMove})
	waitUntil(t, "interior cursor", func() bool { return win.Cursor() == platform.CursorDefault })

	// Maximized: resize edges disabled.
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true, Maximized: true})
	onUI(t, b, func() {})
	win.resetLog()
	clickAt(win, 998, 400, platform.ButtonLeft, platform.ButtonsLeft, 401)
	onUI(t, b, func() {})
	if cur := win.Cursor(); cur != platform.CursorDefault {
		t.Errorf("maximized edge cursor = %v, want default", cur)
	}
	if _, res, _, _, _ := win.snapshotLog(); len(res) != 0 {
		t.Errorf("maximized edge triggered resize: %+v", res)
	}

	// Half-tiled (left/top/bottom tiled): left skipped, right still works.
	win.SetFrameState(platform.WindowFrameState{
		ClientDecorated: true,
		Tiled:           platform.ResizeEdgeLeft | platform.ResizeEdgeTop | platform.ResizeEdgeBottom,
	})
	onUI(t, b, func() {})
	win.resetLog()
	clickAt(win, 2, 400, platform.ButtonLeft, platform.ButtonsLeft, 402)
	onUI(t, b, func() {})
	if _, res, _, _, _ := win.snapshotLog(); len(res) != 0 {
		t.Errorf("tiled left edge triggered resize: %+v", res)
	}
	win.Inject(platform.MouseEvent{X: 998, Y: 400, Kind: platform.MouseMove})
	waitUntil(t, "untiled right cursor", func() bool { return win.Cursor() == platform.CursorEResize })
	win.Inject(platform.MouseEvent{X: 998, Y: 400, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 403})
	waitUntil(t, "untiled right resize", func() bool {
		_, res, _, _, _ := win.snapshotLog()
		return len(res) == 1 && res[0].edge == platform.ResizeEdgeRight && res[0].serial == 403
	})

	// Fully tiled: all edges disabled.
	win.SetFrameState(platform.WindowFrameState{
		ClientDecorated: true,
		Tiled:           platform.ResizeEdgeLeft | platform.ResizeEdgeRight | platform.ResizeEdgeTop | platform.ResizeEdgeBottom,
	})
	onUI(t, b, func() {})
	win.resetLog()
	clickAt(win, 998, 400, platform.ButtonLeft, platform.ButtonsLeft, 404)
	onUI(t, b, func() {})
	if cur := win.Cursor(); cur != platform.CursorDefault {
		t.Errorf("fully tiled cursor = %v, want default", cur)
	}
	if _, res, _, _, _ := win.snapshotLog(); len(res) != 0 {
		t.Errorf("fully tiled triggered resize: %+v", res)
	}
}

// TestCSDInactiveWhenServerDecorated checks that when server-side decorations
// are in effect, no CSD buttons, resize edges or move requests are active, and
// right-clicking the empty tab strip still opens Ombrine's strip menu.
func TestCSDInactiveWhenServerDecorated(t *testing.T) {
	win := newFakeCSDWindow(900, 600, 1, false)
	b, _ := startCSDUI(t, win)

	onUI(t, b, func() {
		for x := b.uiW() - 1; x >= 0; x -= 4 {
			if hit := b.stripHit(geom.Pt(x, 15)); strings.HasPrefix(hit, "win") {
				t.Fatalf("unexpected CSD button %q when ClientDecorated=false", hit)
			}
		}
	})

	// Edge hover/press does nothing.
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 501})
	// Empty tab strip press does not start a move.
	win.Inject(platform.MouseEvent{X: 500, Y: 15, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 502})
	onUI(t, b, func() {})
	if moves, res, _, _, _ := win.snapshotLog(); len(moves) != 0 || len(res) != 0 {
		t.Fatalf("SSD mode sent moves=%v resizes=%v", moves, res)
	}

	// Right-click on empty tab strip opens Ombrine's strip menu, not ShowWindowMenu.
	win.Inject(platform.MouseEvent{X: 500, Y: 15, Button: platform.ButtonRight, Buttons: platform.ButtonsRight, Kind: platform.MouseDown, Serial: 503})
	waitUntil(t, "strip menu open", func() bool {
		var open bool
		onUI(t, b, func() { open = b.fx.menu != nil })
		return open
	})
	if _, _, _, _, menus := win.snapshotLog(); len(menus) != 0 {
		t.Fatalf("SSD mode sent ShowWindowMenu: %+v", menus)
	}

	// Dynamic switch from SSD to CSD enables buttons.
	onUI(t, b, func() { b.closeMenus() })
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true})
	waitUntil(t, "CSD enabled", func() bool {
		var hit string
		onUI(t, b, func() { hit = b.stripHit(geom.Pt(b.uiW()-20, 15)) })
		return hit == "winclose"
	})
}

// TestCSDScreenshots renders screenshots of the client-side decorated chrome
// to $CSD_SHOT_DIR (skipped when unset).
func TestCSDScreenshots(t *testing.T) {
	dir := os.Getenv("CSD_SHOT_DIR")
	if dir == "" {
		t.Skip("CSD_SHOT_DIR not set")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Ombrine on Wayland</title><body style="margin:0;padding:24px;font-family:sans-serif;background:#fafafa;color:#222"><h2>Client-side decorations</h2><p>Drag the tab strip, resize edges, or use the window controls.</p></body>`))
	}))
	defer srv.Close()

	type shotCase struct {
		name      string
		w, h      int
		scale     float64
		theme     string
		private   bool
		maximized bool
		vtabs     bool
		hover     string
	}
	cases := []shotCase{
		{"csd-light", 960, 220, 1, profile.ThemeLight, false, false, false, ""},
		{"csd-light-hover-close", 960, 220, 1, profile.ThemeLight, false, false, false, "winclose"},
		{"csd-light-maximized", 960, 220, 1, profile.ThemeLight, false, true, false, ""},
		{"csd-dark", 960, 220, 1, profile.ThemeDark, false, false, false, ""},
		{"csd-dark-hover-close", 960, 220, 1, profile.ThemeDark, false, false, false, "winclose"},
		{"csd-private", 960, 220, 1, profile.ThemeDark, true, false, false, ""},
		{"csd-vtabs-light", 960, 260, 1, profile.ThemeLight, false, false, true, ""},
		{"csd-hidpi-x2", 960, 220, 2, profile.ThemeLight, false, false, false, ""},
	}
	for _, tc := range cases {
		win := newFakeCSDWindow(int(float64(tc.w)*tc.scale), int(float64(tc.h)*tc.scale), tc.scale, true)
		if tc.maximized {
			win.state.Maximized = true
		}
		b, done := startMenuUI(t, Config{
			Window:  win,
			Home:    srv.URL + "/",
			Profile: profile.OpenInMemory(),
			Private: tc.private,
			Quiet:   true,
		})
		waitUntil(t, "page loaded", func() bool { return strings.HasPrefix(win.Title(), "Ombrine on Wayland") })
		time.Sleep(150 * time.Millisecond)
		onUI(t, b, func() {
			b.jsui.hintOff = true
			b.setThemePref(tc.theme)
			if tc.vtabs {
				b.setVerticalTabs(true)
			}
			b.hoverBtn = tc.hover
			b.dirtyCh = true
			b.dirtyPg = true
			b.render()
		})
		time.Sleep(80 * time.Millisecond)
		onUI(t, b, func() { b.dirtyCh = true; b.render() })
		img := win.Image()
		writeShotPNG(t, filepath.Join(dir, tc.name+".png"), img.SubImage(image.Rect(0, 0, img.Rect.Dx(), img.Rect.Dy())))
		quitUI(t, win.fancyWindow, done)
	}
}

// TestCSDResizeBlockedByOverlaysAndVTabsLeave verifies that csdResizeMouse
// does not hijack edge hovers/clicks while menus, editors, dialogs, prompts or
// pickers are open, clears vertical-tabs hover via vtLeave when entering the
// left resize edge, and clears armed resize edges when Buttons != 0.
func TestCSDResizeBlockedByOverlaysAndVTabsLeave(t *testing.T) {
	win := newFakeCSDWindow(900, 600, 1, true)
	b, _ := startCSDUI(t, win)

	// 1. Open list/strip menu (b.fx.menu != nil): hovering left edge must not
	// arm resize cursor, and clicking left edge must dismiss the menu without StartResize.
	onUI(t, b, func() { b.openStripMenu(200, 20) })
	win.resetLog()
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Kind: platform.MouseMove})
	onUI(t, b, func() {})
	if cur := win.Cursor(); cur != platform.CursorDefault {
		t.Fatalf("cursor with list menu open = %v, want default", cur)
	}
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 601})
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Button: platform.ButtonLeft, Buttons: 0, Kind: platform.MouseUp})
	waitUntil(t, "list menu dismissed", func() bool {
		var closed bool
		onUI(t, b, func() { closed = b.fx.menu == nil })
		return closed
	})
	if _, res, _, _, _ := win.snapshotLog(); len(res) != 0 {
		t.Fatalf("list menu open still triggered StartResize: %+v", res)
	}

	// 2. Other modal/overlay guards: bookmark editor, downloads bubble/save dialog,
	// agent prompt, element picker, assistant picker/mode menu/YOLO dialog.
	overlays := []struct {
		name  string
		open  func()
		close func()
	}{
		{"bookmark editor", func() { b.fx.edit = &bmEditor{} }, func() { b.fx.edit = nil }},
		{"downloads bubble", func() { b.dl.open = true }, func() { b.dl.open = false }},
		{"save dialog", func() { b.dl.save = &saveDialog{} }, func() { b.dl.save = nil }},
		{"agent prompt", func() { b.ag.prompt = &agentPrompt{} }, func() { b.ag.prompt = nil }},
		{"element picker", func() {
			tcur := b.cur()
			b.epick.on = true
			b.epick.t = tcur
			b.epick.url = tcur.url
		}, func() { b.epick.on = false }},
		{"assistant picker", func() { b.as.open = true; b.as.picker = true }, func() { b.as.picker = false; b.as.open = false }},
		{"assistant mode menu", func() { b.as.open = true; b.as.md.menu = true }, func() { b.as.md.menu = false; b.as.open = false }},
		{"assistant yolo dialog", func() { b.as.open = true; b.as.md.dlg = &yoloDialog{} }, func() { b.as.md.dlg = nil; b.as.open = false }},
	}
	for i, ov := range overlays {
		win.resetLog()
		var gotEdge platform.ResizeEdge
		onUI(t, b, func() {
			ov.open()
			b.handleMouse(platform.MouseEvent{X: 2, Y: 300, Kind: platform.MouseMove})
			b.handleMouse(platform.MouseEvent{X: 2, Y: 300, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: uint32(610 + i)})
			b.handleMouse(platform.MouseEvent{X: 2, Y: 300, Button: platform.ButtonLeft, Buttons: 0, Kind: platform.MouseUp})
			gotEdge = b.frame.resizeEdge
			b.pressBtn = ""
			ov.close()
		})
		if gotEdge != platform.ResizeEdgeNone {
			t.Errorf("%s: resizeEdge = %v, want none", ov.name, gotEdge)
		}
		if _, res, _, _, _ := win.snapshotLog(); len(res) != 0 {
			t.Errorf("%s: edge click triggered StartResize: %+v", ov.name, res)
		}
	}

	// 3. Vertical tabs hover cleared via vtLeave when entering left resize edge.
	onUI(t, b, func() {
		b.setVerticalTabs(true)
		b.vt.prefs.Collapsed = true
		b.vt.inside = true
		b.vt.hover = "vtab0"
		b.vt.expanded = true
	})
	win.Inject(platform.MouseEvent{X: 2, Y: 200, Kind: platform.MouseMove})
	waitUntil(t, "left resize cursor", func() bool { return win.Cursor() == platform.CursorWResize })
	var vtInside, vtExpanded bool
	var vtHover string
	onUI(t, b, func() {
		vtInside, vtHover, vtExpanded = b.vt.inside, b.vt.hover, b.vt.expanded
		b.setVerticalTabs(false)
	})
	if vtInside || vtHover != "" || vtExpanded {
		t.Fatalf("vtabs hover not cleared on left resize edge: inside=%v hover=%q expanded=%v",
			vtInside, vtHover, vtExpanded)
	}

	// 4. MouseMove with Buttons != 0 clears previously armed resizeEdge.
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Kind: platform.MouseMove})
	waitUntil(t, "armed left edge", func() bool { return win.Cursor() == platform.CursorWResize })
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Buttons: platform.ButtonsRight, Kind: platform.MouseMove})
	waitUntil(t, "cleared on Buttons!=0", func() bool { return win.Cursor() == platform.CursorDefault })
	var gotEdge platform.ResizeEdge
	onUI(t, b, func() { gotEdge = b.frame.resizeEdge })
	if gotEdge != platform.ResizeEdgeNone {
		t.Fatalf("resizeEdge after Buttons!=0 move = %v, want none", gotEdge)
	}
}

// TestCSDPointerOutsideNoResizeEdge verifies that WindowFrameEvent never arms
// a resize edge or resize cursor before the pointer enters or after MouseLeave.
func TestCSDPointerOutsideNoResizeEdge(t *testing.T) {
	// Start SSD so switching to CSD delivers a WindowFrameEvent while mouseX/Y == (0,0)
	// and the pointer has never entered the window.
	win := newFakeCSDWindow(900, 600, 1, false)
	b, _ := startCSDUI(t, win)

	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true})
	var edge platform.ResizeEdge
	onUI(t, b, func() { edge = b.frame.resizeEdge })
	if edge != platform.ResizeEdgeNone {
		t.Fatalf("resizeEdge armed before pointer enter: %v", edge)
	}
	if cur := win.Cursor(); cur != platform.CursorDefault {
		t.Fatalf("cursor armed before pointer enter: %v", cur)
	}

	// Pointer enters and hovers left edge, then leaves at (1, 300).
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Kind: platform.MouseEnter})
	waitUntil(t, "left resize cursor", func() bool { return win.Cursor() == platform.CursorWResize })
	win.Inject(platform.MouseEvent{X: 1, Y: 300, Kind: platform.MouseLeave})
	waitUntil(t, "default cursor on leave", func() bool { return win.Cursor() == platform.CursorDefault })

	// WindowFrameEvent while pointer is outside (tiled -> untiled) must not re-arm edge.
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true, Tiled: platform.ResizeEdgeRight})
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true})
	onUI(t, b, func() { edge = b.frame.resizeEdge })
	if edge != platform.ResizeEdgeNone {
		t.Fatalf("resizeEdge re-armed after MouseLeave: %v", edge)
	}
	if cur := win.Cursor(); cur != platform.CursorDefault {
		t.Fatalf("cursor re-armed after MouseLeave: %v", cur)
	}
}

// TestCSDCompositorFullscreenWithoutResize verifies that a compositor-initiated
// WindowFrameEvent{Fullscreen: true} without a ResizeEvent disables CSD and
// hides chrome, and Fullscreen: false restores both.
func TestCSDCompositorFullscreenWithoutResize(t *testing.T) {
	win := newFakeCSDWindow(900, 600, 1, true)
	b, _ := startCSDUI(t, win)

	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true, Fullscreen: true})
	waitUntil(t, "fullscreen applied", func() bool {
		var ok bool
		onUI(t, b, func() { ok = b.fullscreen && !b.csdOn() && !b.chromeShown() })
		return ok
	})

	// Edge hover/click in fullscreen must not arm cursor or resize.
	win.resetLog()
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: 2, Y: 300, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 701})
	onUI(t, b, func() {})
	if cur := win.Cursor(); cur != platform.CursorDefault {
		t.Fatalf("fullscreen cursor = %v, want default", cur)
	}
	if _, res, _, _, _ := win.snapshotLog(); len(res) != 0 {
		t.Fatalf("fullscreen triggered StartResize: %+v", res)
	}

	// Compositor leaves fullscreen without ResizeEvent: CSD and chrome return.
	win.SetFrameState(platform.WindowFrameState{ClientDecorated: true, Fullscreen: false})
	waitUntil(t, "fullscreen exited", func() bool {
		var ok bool
		onUI(t, b, func() { ok = !b.fullscreen && b.csdOn() && b.chromeShown() })
		return ok
	})
}

// TestCSDDeferredDragAndQuickDoubleDrag verifies that StartMove is deferred
// until dragSlop, that quick consecutive drags do not accidentally maximize,
// and that double-click timing/distance bounds are enforced deterministically.
func TestCSDDeferredDragAndQuickDoubleDrag(t *testing.T) {
	origNow := csdNow
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	csdNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	t.Cleanup(func() { csdNow = origNow })

	win := newFakeCSDWindow(900, 600, 1, true)
	b, _ := startCSDUI(t, win)
	dragX, dragY := 500, 15

	// Press without crossing dragSlop must NOT call StartMove.
	win.Inject(platform.MouseEvent{X: dragX, Y: dragY, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 801})
	win.Inject(platform.MouseEvent{X: dragX + 3, Y: dragY, Buttons: platform.ButtonsLeft, Kind: platform.MouseMove})
	onUI(t, b, func() {})
	if moves, _, _, _, _ := win.snapshotLog(); len(moves) != 0 {
		t.Fatalf("StartMove fired before dragSlop: %v", moves)
	}

	// Crossing dragSlop sends StartMove with original press serial (801).
	win.Inject(platform.MouseEvent{X: dragX + 10, Y: dragY, Buttons: platform.ButtonsLeft, Kind: platform.MouseMove})
	waitUntil(t, "first StartMove", func() bool {
		moves, _, _, _, _ := win.snapshotLog()
		return len(moves) == 1 && moves[0] == 801
	})
	// Compositor grab ends; 150ms later (< 400ms) user grabs the same surface-local
	// spot again and drags: must send a 2nd StartMove, NOT maximize!
	win.Inject(platform.MouseEvent{X: dragX + 10, Y: dragY, Kind: platform.MouseLeave})
	advance(150 * time.Millisecond)
	win.Inject(platform.MouseEvent{X: dragX, Y: dragY, Kind: platform.MouseEnter})
	win.Inject(platform.MouseEvent{X: dragX, Y: dragY, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: 802})
	win.Inject(platform.MouseEvent{X: dragX + 10, Y: dragY, Buttons: platform.ButtonsLeft, Kind: platform.MouseMove})
	waitUntil(t, "second StartMove", func() bool {
		moves, _, _, _, _ := win.snapshotLog()
		return len(moves) == 2 && moves[1] == 802
	})
	if _, _, _, maxs, _ := win.snapshotLog(); len(maxs) != 0 {
		t.Fatalf("quick consecutive drags accidentally maximized: %v", maxs)
	}

	// Stationary double-click (within 400ms & 6px) maximizes without sending StartMove.
	clickSync := func(x, y int, ser uint32) {
		onUI(t, b, func() {
			b.handleMouse(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
			b.handleMouse(platform.MouseEvent{X: x, Y: y, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown, Serial: ser})
			b.handleMouse(platform.MouseEvent{X: x, Y: y, Button: platform.ButtonLeft, Buttons: 0, Kind: platform.MouseUp})
		})
	}
	win.resetLog()
	advance(1 * time.Second)
	clickSync(dragX, dragY, 803)
	advance(150 * time.Millisecond)
	clickSync(dragX+2, dragY, 804)
	if _, _, _, maxs, _ := win.snapshotLog(); len(maxs) != 1 || !maxs[0] {
		t.Fatalf("double-click maximize = %v, want [true]", maxs)
	}
	if moves, _, _, _, _ := win.snapshotLog(); len(moves) != 0 {
		t.Fatalf("stationary double-click sent spurious StartMove: %v", moves)
	}

	// Expired double-click (> 400ms) must NOT maximize.
	win.resetLog()
	advance(1 * time.Second)
	clickSync(dragX, dragY, 805)
	advance(500 * time.Millisecond)
	clickSync(dragX, dragY, 806)
	if _, _, _, maxs, _ := win.snapshotLog(); len(maxs) != 0 {
		t.Fatalf("expired double-click triggered maximize: %v", maxs)
	}

	// Distant double-click (> 6px) must NOT maximize.
	win.resetLog()
	advance(1 * time.Second)
	clickSync(dragX, dragY, 807)
	advance(100 * time.Millisecond)
	clickSync(dragX+20, dragY, 808)
	if _, _, _, maxs, _ := win.snapshotLog(); len(maxs) != 0 {
		t.Fatalf("distant double-click triggered maximize: %v", maxs)
	}
}

// TestCSDResizeHitTinyWindow verifies that csdResizeHit never returns
// contradictory edge bitmasks (Top|Bottom or Left|Right) on tiny windows.
func TestCSDResizeHitTinyWindow(t *testing.T) {
	win := newFakeCSDWindow(11, 11, 1, true)
	b, _ := startCSDUI(t, win)

	sizes := [][2]int{{10, 10}, {11, 11}, {11, 100}, {100, 11}, {15, 15}, {23, 23}, {24, 24}, {30, 30}}
	onUI(t, b, func() {
		for _, sz := range sizes {
			b.w, b.h = sz[0], sz[1]
			for x := 0; x <= sz[0]; x++ {
				for y := 0; y <= sz[1]; y++ {
					edge := b.csdResizeHit(float64(x), float64(y))
					if edge&(platform.ResizeEdgeTop|platform.ResizeEdgeBottom) == platform.ResizeEdgeTop|platform.ResizeEdgeBottom {
						t.Errorf("size %dx%d at (%d,%d): contradictory Top|Bottom in edge %d", sz[0], sz[1], x, y, edge)
					}
					if edge&(platform.ResizeEdgeLeft|platform.ResizeEdgeRight) == platform.ResizeEdgeLeft|platform.ResizeEdgeRight {
						t.Errorf("size %dx%d at (%d,%d): contradictory Left|Right in edge %d", sz[0], sz[1], x, y, edge)
					}
				}
			}
		}
	})
}
