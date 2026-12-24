package ui

import (
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// placerWin is a headless window reporting a settable placement (a fake
// platform window for winstate.go).
type placerWin struct {
	*headless.Window
	mu sync.Mutex
	p  platform.Placement
	ok bool
}

func newPlacerWin(w, h int) *placerWin {
	return &placerWin{Window: headless.New(w, h), p: platform.Placement{W: w, H: h}, ok: true}
}

func (w *placerWin) Placement() (platform.Placement, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.p, w.ok
}

func (w *placerWin) set(p platform.Placement) {
	w.mu.Lock()
	w.p = p
	w.mu.Unlock()
}

// opened records the windows a run opened and their placement.
type opened struct {
	mu   sync.Mutex
	at   []platform.OpenOptions
	size []image.Point
	wins []*placerWin
}

// startPlacerUI starts a browser whose window reports placement p and
// whose further windows are placerWins opened with newWinAt.
func startPlacerUI(t *testing.T, cfg Config, p platform.Placement) (*uiHarness, *placerWin, *opened) {
	t.Helper()
	pw := newPlacerWin(800, 600)
	pw.set(p)
	h := &uiHarness{t: t, win: pw.Window, done: make(chan error, 1)}
	cfg.Window, cfg.Width, cfg.Height, cfg.Scripting, cfg.Quiet = pw, 800, 530, true, true
	op := &opened{}
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(cfg, func(b *Browser) {
			b.app.newWin = func(title string, w, hh int) (platform.Window, error) { return headless.New(w, hh), nil }
			b.app.newWinAt = func(title string, w, hh int, o platform.OpenOptions) (platform.Window, error) {
				nw := newPlacerWin(w, hh)
				op.mu.Lock()
				op.at = append(op.at, o)
				op.size = append(op.size, image.Pt(w, hh))
				op.wins = append(op.wins, nw)
				op.mu.Unlock()
				return nw, nil
			}
			started <- b
		})
	}()
	h.b = <-started
	t.Cleanup(func() {
		h.b.app.quitAll()
		h.quit()
	})
	return h, pw, op
}

// saveNow writes the session of h's window as at exit.
func saveNow(h *uiHarness) {
	h.call(func() {
		h.b.set.sessLast = nil
		h.b.saveSession(true)
	})
}

// The placement reported by the window is saved: normal bounds, maximized
// and display, for the window and as the last window; a minimized window
// is saved normal, a fullscreen one as it was before.
func TestWindowPlacementSaved(t *testing.T) {
	srv, _ := sessionServer(t)
	prof := openSessionProfile(t, t.TempDir(), profile.StartupRestore)
	defer prof.Close()
	ch := int(chromeH)
	disp := image.Rect(1920, 0, 1920+2560, 1440)
	h, pw, _ := startPlacerUI(t, Config{Profile: prof, Home: srv.URL + "/a"},
		platform.Placement{W: 900, H: 640 + ch, X: 2000, Y: 50, HasPos: true, Maximized: true, Display: disp})
	h.waitTitle("T/a")
	saveNow(h)
	want := profile.WindowGeometry{Width: 900, Height: 640, X: 2000, Y: 50, HasPos: true, Maximized: true,
		Display: profile.SessionRect{X: 1920, Y: 0, W: 2560, H: 1440}}
	st := prof.LoadSessionState()
	if len(st.Windows) != 1 || st.Windows[0].Geometry() != want {
		t.Fatalf("saved window: %+v", st.Windows)
	}
	if st.LastWindow != want {
		t.Errorf("last window: %+v", st.LastWindow)
	}
	// minimized (from maximized): restored normal
	pw.set(platform.Placement{W: 900, H: 640 + ch, Maximized: true, Minimized: true})
	saveNow(h)
	if g := prof.LoadSessionState().Windows[0].Geometry(); g.Maximized || g.HasPos || g.Width != 900 {
		t.Errorf("minimized window saved as %+v", g)
	}
	// fullscreen from a normal window: normal
	pw.set(platform.Placement{W: 700, H: 500 + ch, Fullscreen: true})
	saveNow(h)
	if g := prof.LoadSessionState().Windows[0].Geometry(); g.Maximized || g.Width != 700 || g.Height != 500 {
		t.Errorf("fullscreen window saved as %+v", g)
	}
	// hostile placement from a backend: not saved
	pw.set(platform.Placement{W: -5, H: 1 << 30, X: 1 << 40, HasPos: true})
	h.call(func() { h.b.set.placeOK = false })
	saveNow(h)
	if g := prof.LoadSessionState().Windows[0].Geometry(); g.HasPos || g.Width > 1<<14 || g.Width < 0 {
		t.Errorf("hostile placement saved as %+v", g)
	}
}

// Every window of a restored session opens with its own placement; the
// first window's placement comes from startupPlacement.
func TestWindowPlacementRestored(t *testing.T) {
	srv, _ := sessionServer(t)
	prof := openSessionProfile(t, t.TempDir(), profile.StartupRestore)
	defer prof.Close()
	g1 := profile.WindowGeometry{Width: 1000, Height: 700, X: 10, Y: 20, HasPos: true, Maximized: true, Display: profile.SessionRect{W: 1920, H: 1080}}
	g2 := profile.WindowGeometry{Width: 640, Height: 400, X: 2100, Y: 300, HasPos: true, Display: profile.SessionRect{X: 1920, W: 1280, H: 1024}}
	w1 := profile.SessionWindow{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/a"}}}}
	w1.SetGeometry(g1)
	w2 := profile.SessionWindow{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/b"}}}}
	w2.SetGeometry(g2)
	if err := prof.SaveSessionState(profile.SessionState{Windows: []profile.SessionWindow{w1, w2}}); err != nil {
		t.Fatal(err)
	}
	w, hh, o := startupPlacement(prof, 1280, 800)
	if w != 1000 || hh != 700 || o != (platform.OpenOptions{X: 10, Y: 20, HasPos: true, Maximized: true, Display: image.Rect(0, 0, 1920, 1080)}) {
		t.Errorf("first window: %dx%d %+v", w, hh, o)
	}
	h, _, op := startPlacerUI(t, Config{Profile: prof}, platform.Placement{W: 1000, H: 700 + int(chromeH)})
	waitUntil(t, "two windows", func() bool { return h.b.app.count() == 2 })
	op.mu.Lock()
	defer op.mu.Unlock()
	wantO := platform.OpenOptions{X: 2100, Y: 300, HasPos: true, Display: image.Rect(1920, 0, 1920+1280, 1024)}
	if len(op.at) != 1 || op.at[0] != wantO || op.size[0] != image.Pt(640, 400+int(chromeH)) {
		t.Errorf("second window opened with %v %+v", op.size, op.at)
	}
}

// Without a session to restore, the first window opens like the window
// that last wrote the session; an in-memory (private) profile has none.
func TestWindowPlacementLastWindow(t *testing.T) {
	prof := openSessionProfile(t, t.TempDir(), profile.StartupHome)
	defer prof.Close()
	if w, h, o := startupPlacement(prof, 1280, 800); w != 1280 || h != 800 || o != (platform.OpenOptions{}) {
		t.Errorf("no saved placement: %dx%d %+v", w, h, o)
	}
	last := profile.WindowGeometry{Width: 1100, Height: 750, X: -1500, Y: 100, HasPos: true, Maximized: true}
	if err := prof.SaveSessionState(profile.SessionState{LastWindow: last}); err != nil {
		t.Fatal(err)
	}
	w, h, o := startupPlacement(prof, 1280, 800)
	if w != 1100 || h != 750 || o != (platform.OpenOptions{X: -1500, Y: 100, HasPos: true, Maximized: true}) {
		t.Errorf("last window: %dx%d %+v", w, h, o)
	}
	if w, h, o := startupPlacement(profile.OpenInMemory(), 1280, 800); w != 1280 || h != 800 || o != (platform.OpenOptions{}) {
		t.Errorf("private profile: %dx%d %+v", w, h, o)
	}
}

// A private window's placement is never written.
func TestWindowPlacementPrivate(t *testing.T) {
	srv, _ := sessionServer(t)
	prof := openSessionProfile(t, t.TempDir(), profile.StartupRestore)
	defer prof.Close()
	h, _, op := startPlacerUI(t, Config{Profile: prof, Home: srv.URL + "/a"}, platform.Placement{W: 800, H: 530 + int(chromeH)})
	h.waitTitle("T/a")
	saveNow(h)
	var pb *Browser
	h.call(func() {
		var err error
		if pb, err = h.b.openPrivateWindow(); err != nil {
			t.Fatal(err)
		}
	})
	op.mu.Lock()
	pw := op.wins[0]
	op.mu.Unlock()
	pw.set(platform.Placement{W: 333, H: 333 + int(chromeH), X: 77, Y: 77, HasPos: true, Maximized: true})
	done := make(chan struct{})
	pb.postUser(func() {
		defer close(done)
		pb.set.sessLast = nil
		pb.saveSession(true)
		pb.tickSettings()
	})
	<-done
	time.Sleep(50 * time.Millisecond)
	st := prof.LoadSessionState()
	if st.LastWindow.Width == 333 || st.LastWindow.X == 77 {
		t.Errorf("private window placement saved: %+v", st.LastWindow)
	}
	for _, w := range st.Windows {
		if w.Width == 333 {
			t.Errorf("private window saved: %+v", w)
		}
	}
}

// Saved values are bounded before reaching the platform: a minimum
// size, no huge sizes or positions.
func TestWindowPlacementBounds(t *testing.T) {
	w, h, o := openPlacement(profile.WindowGeometry{Width: 10, Height: 5, X: 1 << 30, Y: 3, HasPos: true,
		Display: profile.SessionRect{W: -3, H: 1 << 30}}, 1280, 800)
	if w != minRestoreW || h != minRestoreH || o.HasPos || !o.Display.Empty() {
		t.Errorf("bounded: %dx%d %+v", w, h, o)
	}
	if _, ok := geometryFromPlacement(platform.Placement{W: 100, H: 10}, 50); ok {
		t.Error("placement smaller than the chrome accepted")
	}
	g, ok := geometryFromPlacement(platform.Placement{W: 100, H: 100, X: 5, Y: 1 << 20, HasPos: true, Display: image.Rect(0, 0, 1<<20, 10)}, 50)
	if !ok || g.HasPos || g.Display != (profile.SessionRect{}) || g.Height != 50 {
		t.Errorf("hostile placement: %+v %v", g, ok)
	}
}

// The backend clamp (platform.FitRect) with fake monitors: a window
// saved on a monitor that is gone comes back on screen, with a minimum
// size, inside the work area.
func TestWindowPlacementFitFakeMonitors(t *testing.T) {
	mons := []platform.Monitor{
		{Bounds: image.Rect(0, 0, 1920, 1080), Work: image.Rect(0, 0, 1920, 1040), Primary: true},
	}
	// saved on a second monitor at x 1920..4480 that is gone
	gone := image.Rect(1920, 0, 4480, 1440)
	r := platform.FitRect(image.Rect(2100, 100, 2100+1600, 100+1200), gone, mons, platform.Insets{})
	if !r.In(mons[0].Work) || r.Dx() != 1600 || r.Dy() != 1040 {
		t.Errorf("gone monitor: %v", r)
	}
	if r := platform.FitRect(image.Rect(100, 100, 105, 103), image.Rectangle{}, mons, platform.Insets{}); r.Dx() != minRestoreW || r.Dy() != minRestoreH {
		t.Errorf("minimum size: %v", r)
	}
}

// A window opened during a run (Ctrl+N, a private window) follows the
// window it was opened from, as in Chromium: its size, offset down and
// right (wrapping at the monitor's edge), or maximized on the same
// monitor; without a position (Wayland) only the size and state.
func TestWindowPlacementCascade(t *testing.T) {
	ch := int(chromeH)
	disp := image.Rect(1920, 0, 1920+1600, 1000)
	h, pw, op := startPlacerUI(t, Config{}, platform.Placement{W: 900, H: 600 + ch, X: 2000, Y: 100, HasPos: true, Display: disp})
	newWin := func() (platform.OpenOptions, image.Point) {
		t.Helper()
		n := 0
		op.mu.Lock()
		n = len(op.at)
		op.mu.Unlock()
		h.call(func() {
			if _, err := h.b.openWindow(nil, nil); err != nil {
				t.Fatal(err)
			}
		})
		op.mu.Lock()
		defer op.mu.Unlock()
		if len(op.at) != n+1 {
			t.Fatalf("%d windows opened", len(op.at)-n)
		}
		return op.at[n], op.size[n]
	}
	o, sz := newWin()
	if o != (platform.OpenOptions{X: 2020, Y: 120, HasPos: true, Display: disp}) || sz != image.Pt(900, 600+ch) {
		t.Errorf("cascaded: %v %+v", sz, o)
	}
	// near the bottom right: back to the monitor's top left
	pw.set(platform.Placement{W: 900, H: 600 + ch, X: 1920 + 690, Y: 390, HasPos: true, Display: disp})
	if o, _ := newWin(); o.X != 1940 || o.Y != 20 || o.Maximized {
		t.Errorf("wrapped: %+v", o)
	}
	// maximized: maximized on the same monitor, normal bounds kept
	pw.set(platform.Placement{W: 900, H: 600 + ch, X: 2000, Y: 100, HasPos: true, Maximized: true, Display: disp})
	if o, sz := newWin(); !o.Maximized || o.X != 2000 || o.Y != 100 || o.Display != disp || sz != image.Pt(900, 600+ch) {
		t.Errorf("maximized: %v %+v", sz, o)
	}
	// fullscreen from normal: a normal cascaded window
	pw.set(platform.Placement{W: 900, H: 600 + ch, X: 2000, Y: 100, HasPos: true, Fullscreen: true, Display: disp})
	if o, _ := newWin(); o.Maximized || o.X != 2020 {
		t.Errorf("from fullscreen: %+v", o)
	}
	// no position (Wayland): size and maximized only
	pw.set(platform.Placement{W: 700, H: 500 + ch, Maximized: true})
	if o, sz := newWin(); o.HasPos || !o.Maximized || sz != image.Pt(700, 500+ch) {
		t.Errorf("wayland: %v %+v", sz, o)
	}
	// a private window cascades too
	pw.set(platform.Placement{W: 900, H: 600 + ch, X: 2000, Y: 100, HasPos: true, Display: disp})
	h.call(func() {
		if _, err := h.b.openPrivateWindow(); err != nil {
			t.Fatal(err)
		}
	})
	op.mu.Lock()
	last := op.at[len(op.at)-1]
	op.mu.Unlock()
	if last.X != 2020 || last.Y != 120 {
		t.Errorf("private window: %+v", last)
	}
}

// A minimized (hidden) window hides its current tab like a background
// tab (visibilityState "hidden", timer throttling) and shows it again
// when restored; a tab switched to while hidden stays hidden.
func TestWindowHiddenHidesTab(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<title>L%s</title><script>document.title = "L" + document.visibilityState;
document.addEventListener("visibilitychange", () => { document.title = "V" + document.visibilityState })</script>`, r.URL.Path)
	}))
	defer srv.Close()
	h := startUIWith(t, Config{Home: srv.URL + "/a"})
	h.waitTitle("Lvisible")
	h.win.Inject(platform.WindowStateEvent{Hidden: true})
	h.waitTitle("Vhidden")
	h.win.Inject(platform.WindowStateEvent{Hidden: false})
	h.waitTitle("Vvisible")
	// a tab opened in front while the window is minimized stays hidden
	h.win.Inject(platform.WindowStateEvent{Hidden: true})
	h.waitTitle("Vhidden")
	h.call(func() { h.b.newTab(srv.URL + "/b") })
	h.waitTitle("Lhidden")
	h.win.Inject(platform.WindowStateEvent{Hidden: false})
	h.waitTitle("Vvisible")
}
