package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/layout"
	"browser/profile"
	"browser/textgrid"
	"browser/tui/vt"
)

// TestPasswordsAndPasskeysKeyboardNav verifies text-mode start cursor
// position and spatial keyboard navigation (Left/Right/Up/Down, Enter,
// Backspace, Alt+Left, Alt+Right) across about:passwords and about:passkeys.
func TestPasswordsAndPasskeysKeyboardNav(t *testing.T) {
	// First check about:passkeys marks its own nav item as Current
	// (aria-current="page") so it is styled as the current page rather
	// than an ordinary blue link.
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	t.Cleanup(func() { layout.ScrollbarSize = old })

	prof := profile.OpenInMemory()
	t.Cleanup(func() { _ = prof.Close() })
	p := engine.NewPage(engine.Config{
		Width: 80 * int(textgrid.CellW), Height: 24 * int(textgrid.CellH), DPR: 1,
		Profile: prof, Fonts: engine.TextFonts(), TextMode: true,
	})
	t.Cleanup(func() { p.Close() })
	p.Navigate("about:passkeys")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	var g *textgrid.Grid
	if !p.Do(ctx, func(d *engine.Doc) { g = d.TextGrid() }) || g == nil {
		t.Fatal("no grid for about:passkeys")
	}
	var pkElem *textgrid.Elem
	for i := range g.Elems {
		if g.Elems[i].Kind == textgrid.ElemLink && g.Elems[i].URL == "about:passkeys" {
			pkElem = &g.Elems[i]
			break
		}
	}
	if pkElem == nil {
		t.Fatalf("about:passkeys nav link not found in grid elems: %+v", g.Elems)
	}
	if !pkElem.Current {
		t.Errorf("about:passkeys nav link Current=false, want true (aria-current=\"page\")")
	}
	a := &app{tabState: &tabState{grid: g, cur: -1}, cols: 80, rows: 24}
	if len(pkElem.Rects) > 0 {
		cell := a.cellAt(g, pkElem.Rects[0].C0, pkElem.Rects[0].R0, false)
		if cell.FG != vt.Default {
			t.Errorf("about:passkeys aria-current link got FG=%v, want Default", cell.FG)
		}
	}

	// End-to-end TUI keyboard navigation across about:passwords and about:passkeys.
	r := startTUI(t, "about:passwords", 80, 24)
	r.waitText("Saved passwords")
	// Initial focus on about:passwords skips the aria-current="page"
	// Passwords link and lands on Passkeys.
	r.waitRev("Passkeys")
	if rev := r.ft.emu.reversed(1, r.ft.rows-1); strings.Contains(rev, "Passwords") {
		t.Fatalf("about:passwords started focus on aria-current link: %q", rev)
	}

	// Left reaches Passwords, and a second Left stays on Passwords.
	r.ft.send(keyLeft)
	r.waitRev("Passwords")
	r.ft.send(keyLeft)
	time.Sleep(150 * time.Millisecond)
	r.waitRev("Passwords")

	// Right walks across the nav row: Passwords -> Passkeys -> Addresses -> Settings.
	r.ft.send(keyRight)
	r.waitRev("Passkeys")
	r.ft.send(keyRight)
	r.waitRev("Addresses")
	r.ft.send(keyRight)
	r.waitRev("Settings")

	// Left back to Passkeys and Enter follows it to about:passkeys.
	r.ft.send(keyLeft + keyLeft)
	r.waitRev("Passkeys")
	r.ft.send(keyEnter)
	r.waitText("Passkeys let you sign in")
	// Start cursor on about:passkeys lands on Passwords (first non-current link).
	r.waitRev("Passwords")

	// Right walks across the nav row on about:passkeys, Down moves to the
	// search form below, and Up returns to the nav row.
	r.ft.send(keyRight)
	r.waitRev("Passkeys")
	r.ft.send(keyRight)
	r.waitRev("Addresses")
	r.ft.send(keyDown)
	r.wait("search form focus", func(sc string) bool {
		return strings.Contains(sc, "text field") || strings.Contains(sc, "button [Search]")
	})
	r.ft.send(keyUp)
	r.wait("returned to nav row", func(string) bool {
		rev := r.ft.emu.reversed(1, r.ft.rows-1)
		return strings.Contains(rev, "Passwords") || strings.Contains(rev, "Passkeys") || strings.Contains(rev, "Addresses") || strings.Contains(rev, "Settings")
	})

	// Backspace goes back to about:passwords.
	r.ft.send(keyBackspace)
	r.waitText("Saved passwords")

	// Alt+Right goes forward to about:passkeys, and Alt+Left goes back again.
	r.ft.send(keyAltRight)
	r.waitText("Passkeys let you sign in")
	r.ft.send(keyAltLeft)
	r.waitText("Saved passwords")
}
