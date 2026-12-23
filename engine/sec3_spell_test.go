package engine

import (
	"strings"
	"testing"

	"browser/platform"
)

// PS-1 (security review 3): the page's lang attribute reached the spell
// checker unbounded (a 1 MiB lang became part of every cached result).
// A tag that cannot be a language tag must reach the checker as "".
func TestSec3SpellLangBounded(t *testing.T) {
	tp, fs, cr := spellPage(t, `<textarea id=t cols=40 rows=3 lang="en-`+strings.Repeat("x", 1<<16)+`"></textarea>`)
	tp.click("t")
	tp.typeText("teh cat ")
	waitRanges(tp, "t", "[0,3]")
	r := tp.boxOf("t")
	x, y := r.Min.X+8, r.Min.Y+10 // over "teh"
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: 2})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
	var m ContextMenu
	tp.waitFor("context menu", func(*Doc) bool { var ok bool; m, ok = cr.last(); return ok })
	if len(m.SpellLang) > 35 {
		t.Errorf("context menu SpellLang of %d bytes", len(m.SpellLang))
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, l := range fs.langs {
		if len(l) > 35 {
			t.Fatalf("lang of %d bytes passed to the spell checker", len(l))
		}
	}
	if len(fs.langs) == 0 {
		t.Fatal("no check ran")
	}
}
