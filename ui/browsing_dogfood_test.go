package ui

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

func accelKeyName() string {
	if runtime.GOOS == "darwin" {
		return "Meta"
	}
	return "Control"
}

func TestBookmarkEditorModifierKeyKeepsBubbleOpen(t *testing.T) {
	srv := browsePagesServer(t)
	prof := profile.OpenInMemory()
	bm := prof.Bookmarks()
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL + "/star"})
	h.waitTitle("Page star")

	h.key("d", "d", accelMod())
	var open bool
	h.call(func() { open = h.b.fx.edit != nil })
	if !open {
		t.Fatal("bookmark editor did not open")
	}

	// Real OS backends deliver the bare Control/Meta keydown before the
	// letter key of Ctrl+A / Ctrl+V; the editor must stay open.
	h.win.Inject(platform.KeyEvent{Key: accelKeyName(), Mods: accelMod(), Down: true})
	h.win.Inject(platform.KeyEvent{Key: "a", Mods: accelMod(), Down: true})
	h.win.Inject(platform.KeyEvent{Key: "a", Mods: accelMod(), Down: false})
	h.win.Inject(platform.KeyEvent{Key: accelKeyName(), Mods: 0, Down: false})
	h.typeText("Renamed Star")
	h.key("Enter", "", 0)

	x, ok := bm.Find(srv.URL + "/star")
	if !ok {
		t.Fatal("bookmark missing")
	}
	if x.Title != "Renamed Star" {
		t.Fatalf("bookmark title = %q, want %q", x.Title, "Renamed Star")
	}
}

func TestPasswordBubbleModifierKeyKeepsBubbleOpen(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/first"})
	h.waitTitle("Page first")

	h.call(func() {
		bb := &pwBubble{
			kind:    pwBubbleOffer,
			tab:     h.b.cur(),
			focused: true,
			shown:   time.Now().Add(-time.Second),
		}
		bb.user.set("alice")
		h.b.pw.bubble = bb
	})
	h.win.Inject(platform.KeyEvent{Key: accelKeyName(), Mods: accelMod(), Down: true})
	h.win.Inject(platform.KeyEvent{Key: "a", Mods: accelMod(), Down: true})
	h.win.Inject(platform.KeyEvent{Key: "a", Mods: accelMod(), Down: false})
	h.win.Inject(platform.KeyEvent{Key: accelKeyName(), Mods: 0, Down: false})
	h.typeText("bob")

	var open bool
	var got string
	h.call(func() {
		if h.b.pw.bubble != nil {
			open = true
			got = h.b.pw.bubble.user.text()
		}
	})
	if !open {
		t.Fatal("password bubble closed on bare modifier keydown")
	}
	if got != "bob" {
		t.Fatalf("username = %q, want %q", got, "bob")
	}
}

func TestBookmarkEditorRemoveInFrench(t *testing.T) {
	prev := i18n.Current()
	i18n.SetLanguage("fr")
	t.Cleanup(func() { i18n.SetLanguage(prev) })

	srv := browsePagesServer(t)
	prof := profile.OpenInMemory()
	bm := prof.Bookmarks()
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL + "/star"})
	h.waitTitle("Page star")

	h.key("d", "d", accelMod())
	var lb geom2
	var folderLabels []string
	h.call(func() {
		e := h.b.fx.edit
		if e == nil {
			return
		}
		l, _ := e.buttons()
		lb = geom2{int(l.Min.X + l.W()/2), int(l.Min.Y + l.H()/2)}
		_, _, fr := e.rows()
		h.b.openFolderPicker(e, fr)
		if h.b.fx.menu != nil {
			for _, en := range h.b.fx.menu.entries {
				folderLabels = append(folderLabels, strings.TrimSpace(en.label))
			}
			h.b.closeMenus()
		}
	})
	wantBar := i18n.T("bmedit.bar", "Bookmarks bar")
	wantOther := i18n.T("bookmarkbar.other", "Other bookmarks")
	if len(folderLabels) < 2 || folderLabels[0] != wantBar || folderLabels[1] != wantOther {
		t.Errorf("folder picker root labels = %v, want [%q %q]", folderLabels, wantBar, wantOther)
	}
	// Clicking "Retirer" (Remove in French) must delete the bookmark.
	h.clickAt(lb.x, lb.y)
	if _, ok := bm.Find(srv.URL + "/star"); ok {
		t.Fatal("clicking localized Remove button kept the bookmark")
	}
}

func TestTooltipHiddenWhileBookmarkEditorOpen(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/star"})
	h.waitTitle("Page star")

	var tx, ty int
	h.call(func() { tx, ty = centerOf(h.b.jsButtonRect("theme"), h.b.scale) })
	h.win.Inject(platform.MouseEvent{X: tx, Y: ty, Kind: platform.MouseMove})
	waitUntil(t, "theme tooltip shown", func() bool {
		var k string
		h.call(func() { k = h.b.jsui.shownKey })
		return k != ""
	})

	// Open bookmark editor via keyboard while pointer stays on theme button.
	h.key("d", "d", accelMod())
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		var open bool
		var k string
		h.call(func() { open, k = h.b.fx.edit != nil, h.b.jsui.shownKey })
		if open && k == "" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	var k string
	h.call(func() { k = h.b.jsui.shownKey })
	t.Fatalf("tooltip stayed visible while bookmark editor open: shownKey=%q", k)
}

func TestDownloadsBubbleClosesOnCtrlJ(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/first"})
	h.waitTitle("Page first")

	h.call(func() { h.b.openDownloadsBubble(true) })
	var open bool
	h.call(func() { open = h.b.dl.open })
	if !open {
		t.Fatal("downloads bubble did not open")
	}
	h.key("j", "j", accelMod())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var u string
		var dlOpen bool
		h.call(func() {
			if c := h.b.cur(); c != nil {
				u = c.url
			}
			dlOpen = h.b.dl.open
		})
		if u == "about:downloads" && !dlOpen {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	var u string
	var dlOpen bool
	h.call(func() {
		if c := h.b.cur(); c != nil {
			u = c.url
		}
		dlOpen = h.b.dl.open
	})
	t.Fatalf("after Ctrl+J: url=%q dl.open=%v, want about:downloads and false", u, dlOpen)
}

func TestPopupClampsAndScrollsInShortWindow(t *testing.T) {
	srv := browsePagesServer(t)
	win := newFancy(900, 420, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/first", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Page first") })

	onUI(t, b, func() { b.openPopup(popupMenu, true) })
	var rMaxY, uiH, firstExitY float64
	onUI(t, b, func() {
		items := b.popupItems()
		r, rows := b.popupRect(items)
		rMaxY, uiH = r.Max.Y, b.uiH()
		firstExitY = rows[len(rows)-1].Max.Y
	})
	if rMaxY > uiH-4+0.1 {
		t.Fatalf("popup extends past window bottom: Max.Y=%.1f > %.1f", rMaxY, uiH-4)
	}
	if firstExitY <= rMaxY {
		t.Fatalf("expected menu to overflow 420px window for this test (exit=%.1f, rMaxY=%.1f)", firstExitY, rMaxY)
	}

	// Pressing End must scroll the last item (Exit) into the visible popup area.
	pressKey(win, "End", 0)
	onUI(t, b, func() {
		items := b.popupItems()
		r, rows := b.popupRect(items)
		last := rows[len(rows)-1]
		if last.Max.Y > r.Max.Y-popPad+0.1 || last.Min.Y < r.Min.Y+popPad-0.1 {
			t.Errorf("last item not scrolled into view: row=[%.1f,%.1f] popup=[%.1f,%.1f]",
				last.Min.Y, last.Max.Y, r.Min.Y, r.Max.Y)
		}
	})
	// Mouse wheel scrolling upward moves the last row back down.
	onUI(t, b, func() {
		items := b.popupItems()
		r, rows := b.popupRect(items)
		before := rows[len(rows)-1].Min.Y
		win.Inject(platform.WheelEvent{X: int(r.Min.X + 20), Y: int(r.Min.Y + 40), DY: -120})
		_ = before
	})
	waitUntil(t, "wheel scrolled popup up", func() bool {
		var ok bool
		onUI(t, b, func() {
			items := b.popupItems()
			r, rows := b.popupRect(items)
			ok = rows[len(rows)-1].Max.Y > r.Max.Y-popPad+1
		})
		return ok
	})
}
