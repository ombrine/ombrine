package ui

import (
	"testing"
	"time"
)

// An automatic-download prompt of a background tab waits until the tab
// is shown; closing the tab refuses it without the user's answer.
func TestDownloadPromptWaitsForTab(t *testing.T) {
	b := &Browser{}
	fg, bg, other := &tab{}, &tab{}, &tab{}
	b.tabs, b.active = []*tab{fg, bg, other}, 0
	type ans struct{ allow, user bool }
	got := map[string][]ans{}
	decide := func(name string) func(bool, bool) {
		return func(allow, user bool) { got[name] = append(got[name], ans{allow, user}) }
	}
	b.addTabDownloadPrompt(bg, "https://bg.example", decide("bg"))
	if len(b.dl.prompts) != 0 || len(b.dl.waiting) != 1 || b.dl.open {
		t.Fatalf("background prompt shown: %d shown, %d waiting, open %v", len(b.dl.prompts), len(b.dl.waiting), b.dl.open)
	}
	b.addTabDownloadPrompt(fg, "https://fg.example", decide("fg"))
	if len(b.dl.prompts) != 1 || !b.dl.open {
		t.Fatal("foreground prompt not shown")
	}
	// the user shows the background tab: its prompt shows, the other waits
	b.active = 1
	b.downloadsTick()
	if len(b.dl.prompts) != 1 || b.dl.prompts[0].origin != "https://bg.example" || len(b.dl.waiting) != 1 || !b.dl.open {
		t.Fatalf("after switching: shown %+v, waiting %d", b.dl.prompts, len(b.dl.waiting))
	}
	b.dl.opened = time.Now().Add(-permInputDelay - time.Millisecond)
	b.downloadsAction("prompt:0:allow")
	if a := got["bg"]; len(a) != 1 || !a[0].allow || !a[0].user {
		t.Fatalf("bg answer %+v", a)
	}
	// closing a tab refuses its waiting prompt, not as the user's answer
	b.dlTabClosed(fg)
	if a := got["fg"]; len(a) != 1 || a[0].allow || a[0].user {
		t.Fatalf("fg answer %+v", a)
	}
	if len(b.dl.prompts)+len(b.dl.waiting) != 0 {
		t.Fatal("prompts left")
	}
	_ = other
}
