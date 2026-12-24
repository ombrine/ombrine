package ui

import "testing"

// The dirty flag of an overlay that is not shown asks for no render: a
// language change sets the assistant panel's flag also while the panel
// is closed, only painting the panel clears it, and the loop then
// rendered the window at every tick (20 times a second) for good.
func TestOverlayDirtyNeedsShownOverlay(t *testing.T) {
	h := startBrowse(t, Config{})
	h.call(func() {
		b := h.b
		if !b.assistDev().Empty() || !b.vtabsDev().Empty() || b.popupOpen() || b.dl.open || b.dl.save != nil {
			t.Error("an overlay is shown at the start")
			return
		}
		b.vt.dirty, b.as.dirty, b.dl.dirty, b.pop.dirty = true, true, true, true // (i18nTick)
		if b.overlayDirty() {
			t.Error("overlayDirty with no overlay shown")
		}
	})
}
