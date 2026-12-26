//go:build darwin && !ios

package darwin

import "browser/platform/internal/ptypes"

// Hidden windows: a miniaturized window, or one AppKit reports as not
// visible at all (occlusionState without NSWindowOcclusionStateVisible:
// fully covered by other windows, on another Space, screen locked), is
// reported with a WindowStateEvent, as Chromium treats it: its tab is
// throttled like a background tab.

const occlusionStateVisible = 1 << 1 // NSWindowOcclusionStateVisible

// updateHidden re-reads the miniaturized and occlusion states (main
// thread) and emits a WindowStateEvent on change.
func (w *Window) updateHidden() {
	if w.nswin == 0 {
		return
	}
	hidden := msgBool(w.nswin, "isMiniaturized")
	if !hidden && msgBool(w.nswin, "respondsToSelector:", sel("occlusionState")) {
		hidden = msg(w.nswin, "occlusionState")&occlusionStateVisible == 0
	}
	w.mu.Lock()
	changed := hidden != w.hidden
	w.hidden = hidden
	w.mu.Unlock()
	if changed {
		w.q.push(ptypes.WindowStateEvent{Hidden: hidden})
	}
}

// delegateOcclusion is windowDidChangeOcclusionState:.
func delegateOcclusion(self, cmd, note uintptr) {
	defer recoverCallback("windowDidChangeOcclusionState:")
	if w := windowFor(self); w != nil {
		w.updateHidden()
	}
}
