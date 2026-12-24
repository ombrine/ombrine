package tui

import (
	"strings"
	"testing"
)

// TestKeyTableOverlay: the ? overlay is the key table, row for row, and
// fits the overlay box (66 columns inside, 24-row terminal).
func TestKeyTableOverlay(t *testing.T) {
	lines := strings.Split(helpText, "\n")
	i := 0
	for _, g := range keyTable {
		if g.Name == "" || len(g.Keys) == 0 {
			t.Fatalf("empty group %q", g.Name)
		}
		for _, k := range g.Keys {
			if i >= len(lines) || !strings.HasPrefix(lines[i], k.Keys+" ") || !strings.HasSuffix(lines[i], k.What) {
				t.Fatalf("overlay line %d %q does not show %q / %q", i, lines[i], k.Keys, k.What)
			}
			if textWidth(lines[i]) > 66 {
				t.Errorf("overlay line too wide (%d): %q", textWidth(lines[i]), lines[i])
			}
			i++
		}
	}
	if i != len(lines) {
		t.Fatalf("overlay has %d lines, table %d rows", len(lines), i)
	}
	if len(lines)+2 > 22 {
		t.Fatalf("overlay of %d lines does not fit a 24-row terminal", len(lines))
	}
}

// TestTUIHelpStartPage: without an address the TUI starts on about:help
// (the keys, from the same table); a new empty tab opens it too.
func TestTUIHelpStartPage(t *testing.T) {
	r := startTUI(t, "", 100, 90) // tall enough for the whole page
	r.waitText("Press g to open an address")
	for _, g := range keyTable {
		r.waitText(g.Name)
	}
	r.waitText(keyTable[0].Keys[0].What)
	r.waitText("Bookmarks")
	r.waitText("-help")
	// t, then Enter on the empty prompt: a new tab on the help page
	r.ft.send("t")
	r.waitText("New tab URL:")
	r.ft.send(keyEnter)
	r.waitText("2:Help")
	r.waitText("Press g to open an address")
}
