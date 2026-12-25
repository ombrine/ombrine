package ui

import (
	"image"
	"math"
	"time"

	"browser/gfx"
	"browser/internal/geom"
)

// Page frames in the ui.
//
// The ui keeps no copy of a tab's frame: Config.OnFrame only records the
// changed region, and painting reads the engine's copy of the presented
// frame (engine.Page.ReadFrame) straight into the window buffer. A hidden
// tab has no frame at all (the engine frees its buffers, as Chromium
// evicts the compositor frames of background tabs); on the phone layout
// it keeps a small snapshot of the top of its page for the tab switcher
// (tab.snap), made once when it is hidden. When a tab is shown, the page
// area keeps showing what it showed (the previous tab) until the tab's
// first frame arrives, at most tabSwitchHold, as Chromium does on a tab
// switch (tabRebuildHold when the page has to lay out again first).

const (
	// tabSnapW is the width of a hidden tab's snapshot (device px):
	// about a tab switcher card on a phone.
	tabSnapW = 512
	// tabSwitchHold bounds how long a tab switch keeps the previous
	// tab's pixels while the new tab's first frame is painted.
	tabSwitchHold = 300 * time.Millisecond
	// tabRebuildHold is the bound for a tab whose page gave its layout
	// back under memory pressure and lays out again before its first
	// frame (engine.Page.LayoutPending): several hundred milliseconds
	// for a large document.
	tabRebuildHold = time.Second
)

// snapTab makes t's tab switcher snapshot from its current frame (UI
// goroutine, before t is hidden). Off the phone layout nothing uses it.
func (b *Browser) snapTab(t *tab) {
	if t == nil || t.page == nil || !b.phoneLayout() || b.isTabPrivate(t) {
		return
	}
	var snap *image.RGBA
	t.page.ReadFrame(func(img *image.RGBA, _ image.Rectangle) {
		if img != nil && !img.Rect.Empty() {
			snap = tabSnapshot(img)
		}
	})
	if snap != nil {
		b.videoLayerSnap(snap) // videolayer.go
		t.mu.Lock()
		t.snap = snap // (a new image: swThumb caches by pointer)
		t.mu.Unlock()
	}
}

// tabSnapshot downscales the top of src (at the switcher cards' aspect
// ratio) to tabSnapW px wide.
func tabSnapshot(src *image.RGBA) *image.RGBA {
	sr := src.Rect
	dw := min(tabSnapW, sr.Dx())
	sh := math.Min(float64(sr.Dy()), float64(sr.Dx())*swThumbAR)
	dh := max(1, int(math.Round(float64(dw)*sh/float64(sr.Dx()))))
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	c := gfx.NewCanvas(img)
	c.DrawImage(src, geom.RectXYWH(float64(sr.Min.X), float64(sr.Min.Y), float64(sr.Dx()), sh),
		geom.RectXYWH(0, 0, float64(dw), float64(dh)), true)
	return img
}

// holdPage reports whether the page area must keep its pixels because t
// was just shown and has no frame yet (a repaint is scheduled for when
// the hold ends).
func (b *Browser) holdPage(t *tab) bool {
	if t.shownAt.IsZero() {
		return false
	}
	d := time.Since(t.shownAt)
	left := holdLeft(d, d >= tabSwitchHold && t.page != nil && t.page.LayoutPending())
	if left <= 0 {
		return false
	}
	time.AfterFunc(left+time.Millisecond, func() { b.post(func() { b.dirtyPg = true }) })
	return true
}

// holdLeft is how much longer a tab shown d ago, still without a frame,
// keeps the previous pixels: until tabSwitchHold, and from then on only
// while its page is rebuilding its layout (asked when the first hold
// ends: a pressure trim can take the layout just after the switch), at
// most until tabRebuildHold.
func holdLeft(d time.Duration, rebuilding bool) time.Duration {
	switch {
	case d < tabSwitchHold:
		return tabSwitchHold - d
	case rebuilding && d < tabRebuildHold:
		return tabRebuildHold - d
	}
	return 0
}

// tabHasFrame reports whether t's page has a presented frame (tests).
func tabHasFrame(t *tab) bool {
	ok := false
	t.page.ReadFrame(func(img *image.RGBA, _ image.Rectangle) { ok = img != nil })
	return ok
}
