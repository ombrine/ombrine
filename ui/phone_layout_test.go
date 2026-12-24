package ui

import (
	"image"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/geom"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// Phone layout (phone_layout.go, tabswitcher.go) on a headless touch
// window, and the desktop layout left as it was.

// touchWin is a headless window that is a touch screen with a display
// scale (a phone or a tablet).
type touchWin struct {
	*syncWin
	scale float64
	touch bool
}

func (w *touchWin) ScaleFactor() float64 { return w.scale }

// touchOnlyWin adds platform.TouchEventer.
type touchOnlyWin struct{ *touchWin }

func (w *touchOnlyWin) SetTouchEvents(bool) {}

func startTouch(t *testing.T, w, h int, scale float64, touch bool, cfg Config) *bh {
	t.Helper()
	sw := &syncWin{Window: headless.New(w, h), ev: make(chan platform.Event)}
	tw := &touchWin{syncWin: sw, scale: scale, touch: touch}
	var win platform.Window = tw
	if touch {
		win = &touchOnlyWin{tw}
	}
	hh := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg.Window, cfg.Width, cfg.Height, cfg.Scripting, cfg.Quiet = win, w, h, true, true
	started := make(chan *Browser, 1)
	go func() { hh.done <- run(cfg, func(b *Browser) { started <- b }) }()
	hh.b = <-started
	t.Cleanup(hh.quit)
	return hh
}

// tapAt clicks at a chrome px point.
func (h *bh) tapUI(pt geom.Point) {
	var s float64
	h.call(func() { s = h.b.scale })
	h.clickAt(int(pt.X*s), int(pt.Y*s))
}

func assertTarget(t *testing.T, name string, r geom.Rect) {
	t.Helper()
	if r.Empty() || r.W() < phBtnS-0.01 || r.H() < phBtnS-0.01 {
		t.Errorf("%s: touch target %v, want at least %vx%v dp", name, r, phBtnS, phBtnS)
	}
}

func TestPhoneLayoutGeometry(t *testing.T) {
	// a 400x800 dp phone at scale 2
	h := startTouch(t, 800, 1600, 2, true, Config{})
	h.call(func() {
		b := h.b
		if !b.phoneLayout() {
			t.Fatal("phone layout not used on a 400 dp touch window")
		}
		if want := int(phToolH * b.scale); b.ch != want {
			t.Errorf("chrome height %d px, want %d (one 56 dp toolbar)", b.ch, want)
		}
		R := b.phoneToolbarRects()
		assertTarget(t, "menu", R.menu)
		assertTarget(t, "tabs", R.tabs)
		if b.jsShown() {
			assertTarget(t, "js", R.js)
		}
		ar := b.addressRect()
		if ar.H() < phBtnS || ar.W() < 150 {
			t.Errorf("address bar %v: want a wide 48 dp target", ar)
		}
		for _, r := range []geom.Rect{R.menu, R.tabs, R.js, ar} {
			if !r.Empty() && (r.Min.Y < 0 || r.Max.Y > phToolH || r.Max.X > b.uiW()) {
				t.Errorf("toolbar item %v outside the toolbar", r)
			}
		}
		if !R.tabs.Empty() && ar.Max.X > R.tabs.Min.X && ar.Max.X > R.js.Min.X && !R.js.Empty() {
			t.Errorf("address bar %v overlaps the buttons", ar)
		}
		for _, n := range []string{"back", "forward", "reload"} {
			if !b.buttonRect(n).Empty() {
				t.Errorf("%s button shown in the phone toolbar", n)
			}
		}
		if got := b.buttonAt(R.tabs.Min.X+R.tabs.W()/2, R.tabs.Min.Y+R.tabs.H()/2); got != "tabs" {
			t.Errorf("buttonAt(tab count) = %q", got)
		}
		if got := b.buttonAt(R.menu.Min.X+R.menu.W()/2, R.menu.Min.Y+R.menu.H()/2); got != "menu" {
			t.Errorf("buttonAt(menu) = %q", got)
		}
		if got := b.buttonAt(ar.Min.X+ar.W()/2, 10); got != "" {
			t.Errorf("buttonAt(address bar top) = %q, want none (no tab strip)", got)
		}
		b.vt.prefs.On = true
		if b.vtabsOn() {
			t.Error("vertical tabs on in the phone layout")
		}
		b.vt.prefs.On = false
		b.fx.barOn = true
		if b.barShown() || b.chromeUIH() != phToolH {
			t.Error("bookmarks bar shown in the phone layout")
		}
		b.fx.barOn = false
		if b.addrFocus {
			t.Error("the start-up tab focused the address bar (soft keyboard at launch)")
		}
	})
	h.browseShot("ui-phone-start.png")
	// the menu: a bottom sheet of touch-sized rows
	var mr geom.Rect
	h.call(func() { mr = h.b.menuButtonRect() })
	h.tapUI(geom.Pt(mr.Min.X+mr.W()/2, mr.Min.Y+mr.H()/2))
	h.call(func() {
		b := h.b
		if b.pop.kind != popupMenu {
			t.Fatalf("menu not open: %v", b.pop.kind)
		}
		items := b.popupItems()
		r, rows := b.popupRect(items)
		if r.Min.X < 0 || r.Max.X > b.uiW() || r.Max.Y > b.uiH() || r.Min.Y < phToolH {
			t.Errorf("menu sheet %v outside the window below the toolbar", r)
		}
		ids := map[string]bool{}
		for i, it := range items {
			ids[it.id] = true
			if it.focusable() && rows[i].H() < phRowH {
				t.Errorf("menu row %q is %v dp tall", it.id, rows[i].H())
			}
		}
		for _, id := range []string{"forward", "reload", "newtab", "bookmarks", "history", "downloads", "find", "settings"} {
			if !ids[id] {
				t.Errorf("menu has no %q row", id)
			}
		}
	})
	h.browseShot("ui-phone-menu.png")
	h.win.Inject(platform.CommandEvent{Name: platform.CommandBack})
	h.call(func() {
		if h.b.popupOpen() {
			t.Error("Back did not close the menu")
		}
	})
	// list menus (context menus) get touch rows
	h.call(func() {
		b := h.b
		b.openMenu([]menuEntry{{label: "Open link in new tab"}, {sep: true}, {label: "Copy link address"}}, geom.RectXYWH(100, 300, 0, 0), false, false)
		m := b.fx.menu
		if m == nil {
			t.Fatal("no list menu")
		}
		for i, r := range m.rows() {
			if !m.entries[i].sep && r.H() < phRowH {
				t.Errorf("context menu row %d is %v dp tall", i, r.H())
			}
		}
	})
	h.browseShot("ui-phone-ctxmenu.png")
	h.win.Inject(platform.CommandEvent{Name: platform.CommandBack})
	h.call(func() {
		if h.b.fx.menu != nil {
			t.Error("Back did not close the context menu")
		}
	})
	// suggestions: full-width rows
	h.call(func() {
		b := h.b
		b.focusAddress()
		b.fx.sugg = suggestState{open: true, items: []suggestItem{{kind: sSearch, title: "a"}, {kind: sURL, url: "https://a.example/"}}, tab: b.cur(), hover: -1}
		r, ok := b.suggestRect()
		if !ok || r.Min.X != 0 || r.W() != b.uiW() || b.suggestRow(1).H() < phRowH {
			t.Errorf("suggestions %v (ok %v), row %v: want full-width touch rows", r, ok, b.suggestRow(1))
		}
		b.fxDirty()
	})
	h.browseShot("ui-phone-suggest.png")
	h.call(func() {
		h.b.closeSuggest()
		h.b.blurAddress()
	})
}

func TestPhoneLandscapeAndTablet(t *testing.T) {
	// landscape phone: still the phone layout (smallest side 400 dp)
	h := startTouch(t, 1600, 800, 2, true, Config{})
	h.call(func() {
		if !h.b.phoneLayout() {
			t.Error("landscape phone: no phone layout")
		}
		h.b.openPopup(popupMenu, false)
		r, _ := h.b.popupRect(h.b.popupItems())
		if r.Max.Y > h.b.uiH()+0.01 || r.Min.Y < phToolH {
			t.Errorf("landscape menu %v does not fit under the toolbar (window %vx%v)", r, h.b.uiW(), h.b.uiH())
		}
	})
	h.browseShot("ui-phone-landscape-menu.png")
	h.call(func() { h.b.closePopup() })
	// a tablet: desktop layout
	h2 := startTouch(t, 1600, 2400, 2, true, Config{})
	h2.call(func() {
		if h2.b.phoneLayout() {
			t.Error("800 dp tablet uses the phone layout")
		}
	})
}

func TestDesktopLayoutUnchanged(t *testing.T) {
	// a small desktop window (no touch) keeps the desktop chrome
	h := startTouch(t, 500, 700, 1, false, Config{})
	h.call(func() {
		b := h.b
		if b.phoneLayout() {
			t.Fatal("phone layout on a desktop window")
		}
		if b.ch != int(chromeH) {
			t.Errorf("chrome height %d, want %d", b.ch, int(chromeH))
		}
		back := b.buttonRect("back")
		want := geom.RectXYWH(tbNavX+(tbSlotW-tbBtnS)/2, tabH+(toolH-tbBtnS)/2, tbBtnS, tbBtnS)
		if back != want {
			t.Errorf("back button %v, want %v", back, want)
		}
		if ar := b.addressRect(); ar.Min.X != tbAddrX || ar.Min.Y != tabH+6 || ar.H() != toolH-12 {
			t.Errorf("address bar %v moved", ar)
		}
		if p := b.painter(nil); p.size != 13 {
			t.Errorf("chrome font size %v, want 13", p.size)
		}
		if !b.addrFocus {
			t.Error("desktop start-up tab no longer focuses the address bar")
		}
		b.openPopup(popupMenu, false)
		_, rows := b.popupRect(b.popupItems())
		if len(rows) == 0 || rows[0].H() != popItemH {
			t.Errorf("desktop menu rows changed: %v", rows)
		}
		b.closePopup()
	})
}

func TestPhoneTabSwitcher(t *testing.T) {
	srv := browsePagesServer(t)
	h := startTouch(t, 800, 1600, 2, true, Config{})
	h.call(func() { h.b.newTab(srv.URL + "/one") })
	h.waitTitle("Page one")
	h.call(func() { h.b.newTab(srv.URL + "/find") })
	h.waitTitle("Page find")
	h.call(func() {
		if len(h.b.tabs) != 3 || h.b.active != 2 {
			t.Fatalf("tabs %d active %d", len(h.b.tabs), h.b.active)
		}
	})
	var tr geom.Rect
	h.call(func() { tr = h.b.phoneTabsRect() })
	h.tapUI(geom.Pt(tr.Min.X+tr.W()/2, tr.Min.Y+tr.H()/2))
	var L swLayout
	h.call(func() {
		if !h.b.tabSwitcherOpen() {
			t.Fatal("tab count button did not open the switcher")
		}
		L = h.b.swLayout()
		if L.cols < 2 {
			t.Errorf("%d columns", L.cols)
		}
		r := h.b.swCardRect(L, 0)
		assertTarget(t, "card close", swCloseRect(r))
		assertTarget(t, "new tab", L.plus)
		assertTarget(t, "done", L.done)
		h.b.render()
	})
	h.browseShot("ui-phone-switcher.png")
	// tap card 0: switch to it, the switcher closes
	var c0 geom.Rect
	h.call(func() { c0 = h.b.swCardRect(L, 0) })
	h.tapUI(geom.Pt(c0.Min.X+c0.W()/2, c0.Max.Y-20))
	h.call(func() {
		if h.b.tabSwitcherOpen() || h.b.active != 0 {
			t.Errorf("after tapping card 0: open %v active %d", h.b.tabSwitcherOpen(), h.b.active)
		}
	})
	// close card 1 with its ×
	h.tapUI(geom.Pt(tr.Min.X+tr.W()/2, tr.Min.Y+tr.H()/2))
	var x1 geom.Rect
	var t1 *tab
	h.call(func() { x1 = swCloseRect(h.b.swCardRect(L, 1)); t1 = h.b.tabs[1] })
	h.tapUI(geom.Pt(x1.Min.X+x1.W()/2, x1.Min.Y+x1.H()/2))
	h.call(func() {
		if len(h.b.tabs) != 2 || h.b.hasTab(t1) || !h.b.tabSwitcherOpen() {
			t.Errorf("after ×: %d tabs, closed %v, open %v", len(h.b.tabs), !h.b.hasTab(t1), h.b.tabSwitcherOpen())
		}
	})
	// swipe card 1 sideways: closes it
	var c1 geom.Rect
	var s float64
	h.call(func() { c1 = h.b.swCardRect(L, 1); t1 = h.b.tabs[1]; s = h.b.scale })
	x, y := int((c1.Min.X+c1.W()/2)*s), int((c1.Min.Y+c1.H()/2)*s)
	for i := 0; i < 10; i++ {
		h.win.Inject(platform.WheelEvent{X: x, Y: y, DX: -40 * s, DeltaMode: platform.DeltaPixel})
	}
	h.call(func() {
		if h.b.hasTab(t1) || len(h.b.tabs) != 1 {
			t.Errorf("swipe did not close the card: %d tabs", len(h.b.tabs))
		}
	})
	// closing the last tab leaves a new tab, not a closed window
	var t0 *tab
	h.call(func() { x1 = swCloseRect(h.b.swCardRect(L, 0)); t0 = h.b.tabs[0] })
	h.tapUI(geom.Pt(x1.Min.X+x1.W()/2, x1.Min.Y+x1.H()/2))
	h.call(func() {
		if h.b.quit || len(h.b.tabs) != 1 || h.b.hasTab(t0) {
			t.Errorf("closing the last tab: quit %v, %d tabs", h.b.quit, len(h.b.tabs))
		}
	})
	// "+" opens a new tab with the address bar focused
	h.tapUI(geom.Pt(L.plus.Min.X+L.plus.W()/2, L.plus.Min.Y+L.plus.H()/2))
	h.call(func() {
		if h.b.tabSwitcherOpen() || len(h.b.tabs) != 2 || !h.b.addrFocus {
			t.Errorf("after +: open %v, %d tabs, focus %v", h.b.tabSwitcherOpen(), len(h.b.tabs), h.b.addrFocus)
		}
		h.b.blurAddress()
	})
	// Back closes the switcher
	h.tapUI(geom.Pt(tr.Min.X+tr.W()/2, tr.Min.Y+tr.H()/2))
	h.win.Inject(platform.CommandEvent{Name: platform.CommandBack})
	h.call(func() {
		if h.b.tabSwitcherOpen() {
			t.Error("Back did not close the switcher")
		}
		// the page is shown again over the whole page area
		h.b.render()
		if h.b.buf == nil || h.b.buf.Rect != image.Rect(0, 0, h.b.w, h.b.h) {
			t.Error("no frame")
		}
	})
}

// TestPhoneInternalPagesShots renders the bookmarks, history and
// downloads pages at phone width (UI_SHOT_DIR only: a visual check of
// engine/internalmobile.go).
func TestPhoneInternalPagesShots(t *testing.T) {
	if shotDir() == "" {
		t.Skip("UI_SHOT_DIR not set")
	}
	prof := profile.OpenInMemory()
	defer prof.Close()
	prof.Bookmarks().AddFolder(0, -1, "Recipes") // errors: just no folder in the shot
	for i, s := range []string{"news.example", "mail.example", "a-very-long-host-name-for-wrapping.example"} {
		prof.Bookmarks().Add("https://"+s+"/", "Bookmark "+s)
		prof.History().Add("https://"+s+"/page", "Visited "+s, time.Now().Add(-time.Duration(i)*time.Hour))
	}
	h := startTouch(t, 800, 1600, 2, true, Config{Profile: prof})
	for _, u := range []string{"about:bookmarks", "about:history", "about:downloads"} {
		h.call(func() { h.b.navigateInput(h.b.cur(), u) })
		waitUntil(t, u, func() bool {
			var ok bool
			h.call(func() { t := h.b.cur(); ok = t != nil && t.url == u && !t.loading })
			return ok
		})
		time.Sleep(300 * time.Millisecond)
		h.browseShot("ui-phone-" + u[len("about:"):] + ".png")
	}
}

// TestSingleWindowMenus: no new-window items where a second window
// cannot open (Android).
func TestSingleWindowMenus(t *testing.T) {
	old := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	defer func() { singleWindowPlatform = old }()
	h := startTouch(t, 800, 1600, 2, true, Config{})
	h.call(func() {
		for _, e := range h.b.pageMenuEntries(h.b.cur(), engine.ContextMenu{LinkURL: "https://a.example/"}) {
			if strings.Contains(e.label, "window") {
				t.Errorf("link menu offers %q on a single-window platform", e.label)
			}
		}
	})
}
