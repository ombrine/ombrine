package ui

import (
	"context"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// TestUIInspectConsole: F12 opens the tab's console (about:inspect) next
// to it and switches back; it shows what the page logs from then on;
// Ctrl+Shift+I does the same; the context menu offers Inspect; a console
// only sees tabs of its own profile.
func TestUIInspectConsole(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>P</title><p id=x>page</p><script>console.log('before the console')</script>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/p")
	h.waitTitle("P")
	var page *tab
	h.call(func() { page = h.b.cur() })

	h.key("F12", "", 0)
	var insp *tab
	waitUntil(t, "console tab", func() bool {
		var c *tab
		h.call(func() {
			if x := h.b.cur(); x != page && len(h.b.tabs) == 2 && h.b.tabIndex(x) == 1 {
				c = x
			}
		})
		if c != nil && strings.HasPrefix(h.committed(c), "about:inspect?tab=") {
			insp = c
		}
		return insp != nil
	})
	body := func() string {
		var s string
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		insp.page.Do(ctx, func(d *engine.Doc) {
			if b := d.Document().Body(); b != nil {
				s = b.TextContent()
			}
		})
		return s
	}
	waitUntil(t, "console of P", func() bool { return strings.Contains(body(), "P ·") })
	page.page.Eval(`console.warn('logged after opening')`)
	waitUntil(t, "message shown", func() bool { return strings.Contains(body(), "logged after opening") })
	if dir := os.Getenv("UI_SHOT_DIR"); dir != "" {
		time.Sleep(500 * time.Millisecond)
		if f, err := os.Create(filepath.Join(dir, "inspect-console.png")); err == nil {
			_ = png.Encode(f, h.win.Image())
			f.Close()
		}
	}

	// F12 again: back to the page; Ctrl+Shift+I: to the console
	h.key("F12", "", 0)
	waitUntil(t, "back to the page", func() bool { ok := false; h.call(func() { ok = h.b.cur() == page }); return ok })
	if accelMod() == platform.ModMeta { // ⌘⌥I (by key code)
		h.win.Inject(platform.KeyEvent{Key: "ˆ", Code: "KeyI", Mods: platform.ModMeta | platform.ModAlt, Down: true})
		h.win.Inject(platform.KeyEvent{Key: "ˆ", Code: "KeyI", Mods: platform.ModMeta | platform.ModAlt})
	} else {
		h.key("I", "I", platform.ModCtrl|platform.ModShift)
	}
	waitUntil(t, "console again", func() bool { ok := false; h.call(func() { ok = h.b.cur() == insp && len(h.b.tabs) == 2 }); return ok })

	// the context menu's last entry
	var last menuEntry
	h.call(func() {
		es := h.b.pageMenuEntries(page, engine.ContextMenu{ID: 1, PageURL: srv.URL + "/p"})
		last = es[len(es)-1]
	})
	if last.label != "Inspect" || last.act == nil {
		t.Errorf("last context menu entry %q", last.label)
	}

	// profile isolation and the shared recorder
	inspReg.mu.Lock()
	e := inspReg.tabs[page]
	inspReg.mu.Unlock()
	if e == nil || !inspectKeeps(e.rec) {
		t.Fatal("the console's recorder is not kept attached")
	}
	if (inspectHost{prof: &profile.Profile{}}).InspectTab(e.id) != nil {
		t.Error("a console of another profile sees the tab")
	}
	if (inspectHost{prof: e.prof}).InspectTab(e.id) == nil {
		t.Error("the console does not see its tab")
	}
	if tabRecorder(page) != e.rec {
		t.Error("the agent control would get another recorder")
	}
	// closing the page forgets it; the console says so
	h.call(func() { h.b.closeTab(h.b.tabIndex(page)) })
	waitUntil(t, "closed", func() bool { return strings.Contains(body(), "inspected tab was closed") })
	inspReg.mu.Lock()
	_, still := inspReg.tabs[page]
	inspReg.mu.Unlock()
	if still {
		t.Error("closed tab still registered")
	}
}

// TestInspectShortcutKeys: the shortcut table keeps F12 and
// Ctrl+Shift+I for the console only.
func TestInspectShortcutKeys(t *testing.T) {
	b := &Browser{}
	for _, c := range []struct {
		e    platform.KeyEvent
		want bool
	}{
		{platform.KeyEvent{Key: "F12", Down: true}, true},
		{platform.KeyEvent{Key: "F12", Mods: platform.ModShift, Down: true}, false},
		{platform.KeyEvent{Key: "i", Down: true}, false},
		{platform.KeyEvent{Key: "i", Mods: platform.ModCtrl, Down: true}, false},
	} {
		if got := b.inspectShortcut(c.e); got != c.want {
			t.Errorf("%+v: %v, want %v", c.e, got, c.want)
		}
	}
}
