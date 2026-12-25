package ui

import "browser/engine"

// forgetTab drops this window's per-tab state of a closed tab: the
// per-tab maps and the bars and bubbles that point at it (closeTab).
// The maps used to prune closed tabs only when a new tab was added
// past a slack of 4 to 8 entries, so up to 8 closed tabs, and with each
// its whole page (DOM, JS heap, images), stayed alive (found by
// cmd/soak; ui/soakleak_test.go).
func (b *Browser) forgetTab(t *tab) {
	delete(b.pw.tabs, t) // passwords.go
	if b.pw.bubble != nil && b.pw.bubble.tab == t {
		b.pwCloseBubble()
	}
	delete(b.fx.finds, t)              // findbar.go
	delete(b.gpubar.pending, t)        // gpuinfobar.go
	delete(b.jsbar.hidden, t)          // jsinfobar.go
	if s := b.perm.tabs[t]; s != nil { // permission.go
		for _, pp := range s.pending {
			pp.finish(engine.PermissionDecision{})
		}
		delete(b.perm.tabs, t)
	}
	if b.gpubar.tab == t {
		b.gpubar.tab = nil
	}
	if b.jsbar.tab == t {
		b.jsbar.tab = nil
	}
	if b.xl.tab == t { // translate_bar.go
		b.xl.tab = nil
	}
	if b.xl.confirm == t {
		b.xl.confirm = nil
	}
	if b.xl.pop != nil && b.xl.pop.tab == t {
		b.xlClosePop()
	}
	if t.xl != nil && t.xl.run != nil {
		t.xl.run.cancel()
		t.xl.run = nil
	}
}
