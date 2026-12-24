package ui

import (
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// UI#1: switching to a tab whose edited address text is shorter than the
// previous tab's caret position must not panic while painting.
func TestSwitchTabClampsAddressCaret(t *testing.T) {
	h := startBrowse(t, Config{Home: "about:blank"})
	var panicVal any
	h.call(func() {
		defer func() {
			panicVal = recover()
		}()
		h.b.focusAddress()
		h.b.addr = []rune("ab")
		h.b.caret, h.b.anchor = 2, 2
		h.b.newTab("")
		h.b.focusAddress()
		h.b.addr = []rune("https://www.example.com/very/long/path")
		h.b.caret, h.b.anchor = len(h.b.addr), len(h.b.addr)
		h.b.switchTab(0)
		h.b.render()
		h.b.addrKey(platform.KeyEvent{Key: "x", Text: "x", Down: true})
	})
	if panicVal != nil {
		t.Fatalf("switchTab + render panicked: %v", panicVal)
	}
	var got string
	var caret int
	h.call(func() { got, caret = string(h.b.addr), h.b.caret })
	if got != "abx" || caret != 3 {
		t.Fatalf("address after switch+type = %q caret %d, want \"abx\" caret 3", got, caret)
	}
	// themeMu must be free (render released it). The window's ticker (or
	// another test's window) may be painting right now and hold it for a
	// moment: retry for up to 2 s; a leaked lock stays held.
	locked := false
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if themeMu.TryLock() {
			locked = true
			break
		}
	}
	if !locked {
		t.Fatal("themeMu left locked")
	}
	themeMu.Unlock()
}

// UI#3: Escape in fullscreen always leaves fullscreen first, whatever
// overlay (hidden find bar, print preview, bookmark editor) is open.
func TestEscapeAlwaysLeavesFullscreen(t *testing.T) {
	srv := browsePagesServer(t)

	t.Run("findbar", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/find"})
		h.waitTitle("Page find")
		h.key("f", "f", accelMod())
		h.key("F11", "", 0)
		h.typeText("alpha")
		var q string
		h.call(func() { q = h.b.curFind().field.text() })
		if q != "" {
			t.Errorf("hidden find bar took keys in fullscreen: %q", q)
		}
		h.key("Escape", "", 0)
		var fs bool
		h.call(func() { fs = h.b.fullscreen })
		if fs {
			t.Error("Escape did not leave fullscreen")
		}
	})

	t.Run("print", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/root"})
		h.waitTitle("Page root")
		h.call(func() {
			h.b.applyFullscreen(true)
			h.b.openPrint(h.b.cur(), true)
		})
		h.key("Escape", "", 0)
		var fs bool
		h.call(func() { fs = h.b.fullscreen })
		if fs {
			t.Error("Escape with print preview open did not leave fullscreen")
		}
	})

	t.Run("bmeditor", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/root"})
		h.waitTitle("Page root")
		h.key("d", "d", accelMod())
		h.call(func() { h.b.applyFullscreen(true) })
		var edit bool
		h.call(func() { edit = h.b.fx.edit != nil })
		if edit {
			t.Error("entering fullscreen left the bookmark editor open")
		}
		h.key("Escape", "", 0)
		var fs bool
		h.call(func() { fs = h.b.fullscreen })
		if fs {
			t.Error("Escape did not leave fullscreen")
		}
	})
}

// UI#10: address bar, find bar and bookmark editor input.
func TestAddressFindBookmarkInput(t *testing.T) {
	srv := browsePagesServer(t)

	t.Run("AltEnterSuggestionNewTab", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/root"})
		h.waitTitle("Page root")
		h.key("l", "l", accelMod())
		h.typeText(srv.URL + "/other")
		waitUntil(t, "dropdown open", func() bool {
			var ok bool
			h.call(func() { ok = h.b.suggestOpen() })
			return ok
		})
		h.key("Enter", "", platform.ModAlt)
		var n int
		var first string
		var firstEditing bool
		h.call(func() {
			n = len(h.b.tabs)
			first = h.b.tabs[0].url
			firstEditing = h.b.tabs[0].editing
		})
		if n != 2 {
			t.Fatalf("Alt+Enter on a URL suggestion: %d tabs, want 2", n)
		}
		if !strings.HasSuffix(first, "/root") || firstEditing {
			t.Errorf("first tab url %q editing %v, want /root and not editing", first, firstEditing)
		}
	})

	t.Run("CtrlLClearsFindFocus", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/find"})
		h.waitTitle("Page find")
		h.key("f", "f", accelMod())
		h.key("l", "l", accelMod())
		h.key("Escape", "", 0)
		h.key("Escape", "", 0) // first Escape restores the URL, second blurs
		var addr, find bool
		h.call(func() { addr, find = h.b.addrFocus, h.b.fx.findFocus })
		if find {
			t.Errorf("after Ctrl+F, Ctrl+L, Escape: findFocus stuck (addrFocus=%v)", addr)
		}
	})

	t.Run("StarKeyboardOpensEditor", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/root"})
		h.waitTitle("Page root")
		h.call(func() { _, _ = h.b.prof.Bookmarks().Add(srv.URL+"/root", "Root") })
		h.call(func() { h.b.activateChrome("star") })
		var still, editor bool
		h.call(func() {
			_, still = h.b.prof.Bookmarks().Find(srv.URL + "/root")
			editor = h.b.fx.edit != nil
		})
		if !still || !editor {
			t.Errorf("keyboard star: bookmarked=%v editor=%v, want true, true", still, editor)
		}
	})

	t.Run("BookmarkURLEditNoSearch", func(t *testing.T) {
		h := startBrowse(t, Config{Home: srv.URL + "/root"})
		h.waitTitle("Page root")
		var id int64
		h.call(func() {
			x, _ := h.b.prof.Bookmarks().Add(srv.URL+"/root", "Root")
			id = x.ID
			h.b.openEditor(id, false, true)
			h.b.fx.edit.url.set("exam ple.com")
			h.b.closeEditor(true)
		})
		var saved string
		h.call(func() {
			if x, ok := h.b.prof.Bookmarks().Get(id); ok {
				saved = x.URL
			}
		})
		if saved != srv.URL+"/root" {
			t.Errorf("invalid URL edit saved %q, want the old URL kept", saved)
		}
		h.call(func() {
			h.b.openEditor(id, false, true)
			h.b.fx.edit.url.set("example.org/x")
			h.b.closeEditor(true)
			if x, ok := h.b.prof.Bookmarks().Get(id); ok {
				saved = x.URL
			}
		})
		if saved != "https://example.org/x" {
			t.Errorf("valid URL edit saved %q", saved)
		}
	})
}
