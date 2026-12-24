package ui

import (
	"path/filepath"
	"testing"

	"browser/download"
	"browser/platform"
)

// TestSaveFieldSoftKeyboard: the file dialog's path field is described
// to a soft keyboard, and its compositions and direct edits apply to the
// field (phone_savefield.go).
func TestSaveFieldSoftKeyboard(t *testing.T) {
	dir := t.TempDir()
	h, iw := startIME(t)
	want := filepath.Join(dir, "a.txt")
	u16 := func(s string) int { return utf16Len(s) }
	h.call(func() {
		b := h.b
		b.openSaveDialog(download.SaveRequest{Dir: dir, Name: "a.txt", Reply: func(string, bool) {}})
		b.handle(platform.FocusEvent{Focused: true}) // any event: the sync follows
		s := iw.last()
		if s.Kind != platform.TextInputURL || s.Action != platform.ActionDone || s.Text != want ||
			s.SelStart != u16(want) || s.CompStart != -1 || s.Rect.Empty() {
			t.Fatalf("dialog field: %+v", s)
		}

		// a composition at the caret, then its commit
		b.handle(platform.CompositionEvent{Kind: platform.CompositionStart})
		b.handle(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "bc"})
		s = iw.last()
		if s.Text != want+"bc" || s.CompStart != u16(want) || s.CompEnd != u16(want)+2 || s.SelStart != u16(want)+2 {
			t.Errorf("composing: %+v", s)
		}
		b.handle(platform.CompositionEvent{Kind: platform.CompositionEnd})
		b.handle(platform.KeyEvent{Key: "bc", Text: "bc", Down: true})
		b.handle(platform.KeyEvent{Key: "bc"})
		if got := string(b.dl.save.field); got != want+"bc" {
			t.Errorf("committed: %q", got)
		}
		if s = iw.last(); s.CompStart != -1 || s.Text != want+"bc" {
			t.Errorf("after commit: %+v", s)
		}

		// setComposingRegion over "bc", an update replaces it
		n := u16(want)
		b.handle(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: n, End: n + 2})
		if s = iw.last(); s.CompStart != n || s.CompEnd != n+2 {
			t.Errorf("region: %+v", s)
		}
		b.handle(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "x"})
		b.handle(platform.CompositionEvent{Kind: platform.CompositionEnd})
		b.handle(platform.KeyEvent{Key: "x", Text: "x", Down: true})
		b.handle(platform.KeyEvent{Key: "x"})
		if got := string(b.dl.save.field); got != want+"x" {
			t.Errorf("region replaced: %q", got)
		}

		// setSelection, deleteSurroundingText
		b.handle(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 0, End: 0})
		if d := b.dl.save; d.caret != 0 || d.anchor != 0 {
			t.Errorf("select: caret %d anchor %d", d.caret, d.anchor)
		}
		b.handle(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: n + 1, End: n + 1})
		b.handle(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 1, After: 0})
		if got := string(b.dl.save.field); got != want {
			t.Errorf("deleted: %q", got)
		}
		// hostile offsets stay in the field
		b.handle(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 1 << 30, After: 1 << 30})
		b.handle(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: -5, End: 1 << 30})
		if d := b.dl.save; len(d.field) != 0 || d.caret != 0 {
			t.Errorf("hostile edits: %q caret %d", string(d.field), d.caret)
		}

		// the focus leaves the field: the keyboard is handed back (closes)
		b.handle(platform.KeyEvent{Key: "Tab", Code: "Tab", Down: true})
		if s = iw.last(); s.Kind != platform.TextInputNone {
			t.Errorf("focus on the listing: %+v", s)
		}
		b.saveDialogDone("", false)
	})
}
