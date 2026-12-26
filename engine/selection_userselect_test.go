package engine

import (
	"testing"
)

// TestSelectAllAndCopyUserSelectNone checks that Ctrl+A (selectAll) and
// clipboard extraction (selectedText) respect CSS user-select: none (and
// explicit user-select: text overrides inside a user-select: none parent),
// matching Chromium.
func TestSelectAllAndCopyUserSelectNone(t *testing.T) {
	s := newServer(t, map[string]string{
		"/basic": `<!doctype html><body>
<div id=lead style="user-select:none">Toolbar title</div>
<div id=sb style="user-select:none"><p>Outline Chapter 1</p></div>
<main>
  <p id=p1>First paragraph</p>
  <p id=mid style="user-select:none">Skip me</p>
  <p id=p2>Second <span style="user-select:none">hidden</span> paragraph</p>
  <p id=p3>foo<span style="user-select:none">bar</span>baz</p>
  <div style="user-select:none">No <span style="user-select:text">Yes override</span> No2</div>
</main>
<footer id=trail style="user-select:none">Footer chrome</footer>
</body>`,
		"/allnone": `<!doctype html><body style="user-select:none"><p>Cannot select this</p></body>`,
	})
	cb := &memClipboard{}
	tp := newWebPage(t, func(c *Config) { c.Clipboard = cb })
	tp.load(s.URL + "/basic")

	// Ctrl+A + Ctrl+C skips all user-select:none subtrees and keeps user-select:text.
	tp.key("a", primaryMod())
	tp.key("c", primaryMod())
	var selText string
	var startsInLead, endsInTrail bool
	tp.do(func(d *Doc) {
		selText = d.ds.selectedText()
		r := d.Document().Selection().Range()
		if r != nil {
			lead := d.Document().GetElementByID("lead")
			trail := d.Document().GetElementByID("trail")
			startsInLead = lead.IsInclusiveAncestorOf(r.StartContainer())
			endsInTrail = trail.IsInclusiveAncestorOf(r.EndContainer())
		}
	})
	want := "First paragraph\nSecond paragraph\nfoobaz\nYes override"
	if selText != want {
		t.Errorf("selectedText() = %q, want %q", selText, want)
	}
	if cb.s != want {
		t.Errorf("clipboard = %q, want %q", cb.s, want)
	}
	if startsInLead {
		t.Error("selectAll range starts inside leading user-select:none element")
	}
	if endsInTrail {
		t.Error("selectAll range ends inside trailing user-select:none element")
	}

	// A selection created by script that spans across user-select:none also
	// omits the unselectable text on copy.
	tp.Eval(`getSelection().selectAllChildren(document.body)`)
	tp.do(func(d *Doc) {
		if got := d.ds.selectedText(); got != want {
			t.Errorf("selectedText() over full body range = %q, want %q", got, want)
		}
	})

	// When the entire body is user-select:none, selectAll selects nothing.
	tp.load(s.URL + "/allnone")
	tp.do(func(d *Doc) {
		d.ds.selectAll()
		r := d.Document().Selection().Range()
		if r != nil && !r.Collapsed() {
			t.Errorf("all-none page selected non-empty range: %q", d.Document().Selection().String())
		}
		if got := d.ds.selectedText(); got != "" {
			t.Errorf("all-none selectedText() = %q, want empty", got)
		}
	})
}
