package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"browser/platform"
)

func TestAddressBarEditingAndUndo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>addr-edit</title><body>ok</body>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("addr-edit")

	send := func(k, text string, m platform.Mods) {
		h.call(func() {
			h.b.handleKey(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
			h.b.handleKey(platform.KeyEvent{Key: k, Mods: m})
		})
	}
	state := func() (s string, anchor, caret int) {
		h.call(func() { s, anchor, caret = string(h.b.addr), h.b.anchor, h.b.caret })
		return
	}

	// Focus address bar and set known URL text at end.
	h.call(func() {
		h.b.focusAddress()
		h.b.addr = []rune("https://example.com/foo/bar")
		h.b.anchor = len(h.b.addr)
		h.b.caret = len(h.b.addr)
	})

	// Word movement (Ctrl+ArrowLeft / Ctrl+ArrowRight on Linux/Windows).
	send("ArrowLeft", "", platform.ModCtrl)
	if _, a, c := state(); a != 24 || c != 24 {
		t.Fatalf("Ctrl+ArrowLeft from end: anchor=%d caret=%d, want 24", a, c)
	}
	send("ArrowLeft", "", platform.ModCtrl|platform.ModShift)
	if _, a, c := state(); a != 24 || c != 20 {
		t.Fatalf("Ctrl+Shift+ArrowLeft: anchor=%d caret=%d, want 24..20", a, c)
	}
	send("ArrowRight", "", platform.ModCtrl)
	if _, a, c := state(); a != 23 || c != 23 {
		t.Fatalf("Ctrl+ArrowRight: anchor=%d caret=%d, want 23", a, c)
	}

	// Word deletion (Ctrl+Backspace) and Undo/Redo (Ctrl+Z / Ctrl+Shift+Z / Ctrl+Y).
	h.call(func() {
		h.b.anchor = len(h.b.addr)
		h.b.caret = len(h.b.addr)
	})
	send("Backspace", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/foo/" {
		t.Fatalf("after Ctrl+Backspace: %q, want %q", s, "https://example.com/foo/")
	}
	send("z", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/foo/bar" {
		t.Fatalf("after Ctrl+Z undo: %q, want %q", s, "https://example.com/foo/bar")
	}
	send("z", "", platform.ModCtrl|platform.ModShift)
	if s, _, _ := state(); s != "https://example.com/foo/" {
		t.Fatalf("after Ctrl+Shift+Z redo: %q, want %q", s, "https://example.com/foo/")
	}
	send("z", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/foo/bar" {
		t.Fatalf("after second Ctrl+Z: %q, want %q", s, "https://example.com/foo/bar")
	}
	send("y", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/foo/" {
		t.Fatalf("after Ctrl+Y redo: %q, want %q", s, "https://example.com/foo/")
	}
	// Ctrl+Delete forward word delete + undo.
	h.call(func() { h.b.anchor, h.b.caret = 8, 8 }) // right before "example"
	send("Delete", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://.com/foo/" {
		t.Fatalf("after Ctrl+Delete: %q, want %q", s, "https://.com/foo/")
	}
	send("z", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/foo/" {
		t.Fatalf("after undo of Ctrl+Delete: %q, want %q", s, "https://example.com/foo/")
	}
	// Typing coalesces and undoes back to before the typed run.
	h.call(func() { h.b.anchor, h.b.caret = len(h.b.addr), len(h.b.addr) })
	for _, ch := range []string{"q", "u", "x"} {
		send(ch, ch, 0)
	}
	if s, _, _ := state(); s != "https://example.com/foo/qux" {
		t.Fatalf("after typing qux: %q, want %q", s, "https://example.com/foo/qux")
	}
	send("z", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/foo/" {
		t.Fatalf("after undo of typed run: %q, want %q", s, "https://example.com/foo/")
	}
	// Undo stack is bounded at maxAddrUndo entries.
	h.call(func() {
		for i := 0; i < maxAddrUndo+25; i++ {
			h.b.addr = []rune(fmt.Sprintf("https://example.com/%d", i))
			h.b.anchor, h.b.caret = len(h.b.addr), len(h.b.addr)
			h.b.addrUndoPush(addrEditOther)
		}
		if n := len(h.b.fx.addrUndo.undo); n != maxAddrUndo {
			t.Errorf("undo stack len = %d, want %d", n, maxAddrUndo)
		}
	})
}

func TestAddressBarMacEmacsKeys(t *testing.T) {
	oldGOOS := addrEditGOOS
	addrEditGOOS = "darwin"
	t.Cleanup(func() { addrEditGOOS = oldGOOS })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>mac-addr</title><body>ok</body>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("mac-addr")

	send := func(k, text string, m platform.Mods) {
		h.call(func() {
			h.b.handleKey(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
			h.b.handleKey(platform.KeyEvent{Key: k, Mods: m})
		})
	}
	state := func() (s string, anchor, caret int) {
		h.call(func() { s, anchor, caret = string(h.b.addr), h.b.anchor, h.b.caret })
		return
	}

	h.call(func() {
		h.b.focusAddress()
		h.b.addr = []rune("https://example.com/alpha/beta")
		h.b.anchor = len(h.b.addr)
		h.b.caret = len(h.b.addr)
	})

	// Option+ArrowLeft / Option+ArrowRight move by word.
	send("ArrowLeft", "", platform.ModAlt)
	if _, a, c := state(); a != 26 || c != 26 {
		t.Fatalf("Option+Left: anchor=%d caret=%d, want 26", a, c)
	}
	send("ArrowLeft", "", platform.ModAlt|platform.ModShift)
	if _, a, c := state(); a != 26 || c != 20 {
		t.Fatalf("Option+Shift+Left: anchor=%d caret=%d, want 26..20", a, c)
	}
	send("ArrowRight", "", platform.ModAlt)
	if _, a, c := state(); a != 25 || c != 25 {
		t.Fatalf("Option+Right: anchor=%d caret=%d, want 25", a, c)
	}

	// Cmd+ArrowLeft / Cmd+ArrowRight / Cmd+ArrowUp / Cmd+ArrowDown jump to line edges.
	send("ArrowLeft", "", platform.ModMeta)
	if _, a, c := state(); a != 0 || c != 0 {
		t.Fatalf("Cmd+Left: anchor=%d caret=%d, want 0", a, c)
	}
	send("ArrowRight", "", platform.ModMeta)
	if _, a, c := state(); a != 30 || c != 30 {
		t.Fatalf("Cmd+Right: anchor=%d caret=%d, want 30", a, c)
	}
	send("ArrowUp", "", platform.ModMeta)
	if _, a, c := state(); a != 0 || c != 0 {
		t.Fatalf("Cmd+Up: anchor=%d caret=%d, want 0", a, c)
	}
	send("ArrowDown", "", platform.ModMeta)
	if _, a, c := state(); a != 30 || c != 30 {
		t.Fatalf("Cmd+Down: anchor=%d caret=%d, want 30", a, c)
	}

	// Emacs Ctrl+A/E/B/F movements and Shift selection.
	send("a", "", platform.ModCtrl)
	if _, a, c := state(); a != 0 || c != 0 {
		t.Fatalf("Ctrl+A: anchor=%d caret=%d, want 0", a, c)
	}
	send("f", "", platform.ModCtrl)
	if _, a, c := state(); a != 1 || c != 1 {
		t.Fatalf("Ctrl+F: anchor=%d caret=%d, want 1", a, c)
	}
	send("f", "", platform.ModCtrl|platform.ModShift)
	if _, a, c := state(); a != 1 || c != 2 {
		t.Fatalf("Ctrl+Shift+F: anchor=%d caret=%d, want 1..2", a, c)
	}
	send("b", "", platform.ModCtrl)
	if _, a, c := state(); a != 1 || c != 1 {
		t.Fatalf("Ctrl+B collapses selection: anchor=%d caret=%d, want 1", a, c)
	}
	send("e", "", platform.ModCtrl)
	if _, a, c := state(); a != 30 || c != 30 {
		t.Fatalf("Ctrl+E: anchor=%d caret=%d, want 30", a, c)
	}

	// Emacs Ctrl+H (backspace), Ctrl+D (delete fwd), Ctrl+K (kill to end), Option+Backspace, Cmd+Backspace, Cmd+Z / Shift+Cmd+Z.
	send("h", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/alpha/bet" {
		t.Fatalf("Ctrl+H: %q", s)
	}
	send("b", "", platform.ModCtrl)
	send("d", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/alpha/be" {
		t.Fatalf("Ctrl+D: %q", s)
	}
	send("ArrowLeft", "", platform.ModAlt) // before "be"
	send("k", "", platform.ModCtrl)
	if s, _, _ := state(); s != "https://example.com/alpha/" {
		t.Fatalf("Ctrl+K: %q", s)
	}
	send("Backspace", "", platform.ModAlt)
	if s, _, _ := state(); s != "https://example.com/" {
		t.Fatalf("Option+Backspace: %q", s)
	}
	send("Backspace", "", platform.ModMeta)
	if s, _, _ := state(); s != "" {
		t.Fatalf("Cmd+Backspace: %q, want empty", s)
	}
	send("z", "", platform.ModMeta)
	if s, _, _ := state(); s != "https://example.com/" {
		t.Fatalf("Cmd+Z: %q, want %q", s, "https://example.com/")
	}
	send("z", "", platform.ModMeta|platform.ModShift)
	if s, _, _ := state(); s != "" {
		t.Fatalf("Shift+Cmd+Z: %q, want empty", s)
	}
}
