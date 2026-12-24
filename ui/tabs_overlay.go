package ui

import (
	"image"
	"math"
	"time"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Tab overlays: the group editor (groupeditor.go), tab search
// (tabsearch.go), hover cards (hovercard.go), the memory-saver notice and
// the drag-out ghost. (The tab context menu is a list menu,
// listmenu.go.) They are painted last, over the chrome and the page;
// whenever their area changes the window is repainted under them
// (prepareTabOverlays).

// tabOverlayOpen reports whether a modal overlay (group editor, tab
// search) takes the mouse and keyboard.
func (b *Browser) tabOverlayOpen() bool {
	return b.tx.editor != nil || b.tx.search != nil
}

// closeTabOverlays closes the group editor and tab search.
func (b *Browser) closeTabOverlays() {
	if b.tabOverlayOpen() {
		b.tx.editor, b.tx.search = nil, nil
		b.overlayChanged()
	}
}

// overlayChanged schedules a repaint of the overlays and what is under
// them.
func (b *Browser) overlayChanged() {
	b.tx.ovDirty = true
	b.dirtyCh = true
}

// overlayMouse routes a mouse event to the open modal overlay; a press
// outside it closes it. Always consumed.
func (b *Browser) overlayMouse(e platform.MouseEvent, x, y float64) bool {
	pt := geom.Pt(x, y)
	switch {
	case b.tx.editor != nil:
		b.editorMouse(e, pt)
	case b.tx.search != nil:
		b.searchMouse(e, pt)
	}
	if e.Kind == platform.MouseUp {
		b.pressBtn = ""
	}
	return true
}

func (b *Browser) overlayWheel(e platform.WheelEvent) bool {
	if s := b.tx.search; s != nil {
		b.searchWheel(e)
	}
	return true
}

// tabOverlayKey gives keys to the open modal overlay; true if consumed.
func (b *Browser) tabOverlayKey(e platform.KeyEvent) bool {
	if !b.tabOverlayOpen() {
		return false
	}
	if !e.Down {
		return true
	}
	switch {
	case b.tx.editor != nil:
		b.editorKey(e)
	case b.tx.search != nil:
		b.searchKey(e)
	}
	return true
}

// overlayRect returns the area of every shown overlay in chrome px
// (shadow included).
func (b *Browser) overlayRect() geom.Rect {
	var r geom.Rect
	add := func(s geom.Rect) {
		if s.Empty() {
			return
		}
		s = s.Inset(-2, -6, -8, -6) // shadow
		if r.Empty() {
			r = s
		} else {
			r = r.Union(s)
		}
	}
	p := b.painter(nil)
	if b.tx.editor != nil {
		add(b.editorRect())
	}
	if b.tx.search != nil {
		add(b.searchRect())
	}
	add(b.cardRect(p))
	add(b.toastRect(p))
	add(b.ghostRect())
	return r
}

// tabDevRect converts a chrome-px rectangle to device px (rounded out).
func (b *Browser) tabDevRect(r geom.Rect) image.Rectangle {
	if r.Empty() {
		return image.Rectangle{}
	}
	s := b.scale
	return image.Rect(int(math.Floor(r.Min.X*s))-1, int(math.Floor(r.Min.Y*s))-1,
		int(math.Ceil(r.Max.X*s))+1, int(math.Ceil(r.Max.Y*s))+1).Intersect(image.Rect(0, 0, b.w, b.h))
}

// prepareTabOverlays runs at the start of render: when the overlays
// changed, everything is repainted under them.
func (b *Browser) prepareTabOverlays() {
	if !b.chromeShown() {
		b.closeTabOverlays()
		b.tx.cardTab, b.tx.hoverTab, b.tx.drag = nil, nil, nil
		b.tx.toast = ""
	}
	if sz := image.Pt(b.w, b.h); sz != b.tx.ovSize {
		b.tx.ovSize = sz
		b.closeTabOverlays()
	}
	cur := b.tabDevRect(b.overlayRect())
	if b.tx.ovDirty || cur != b.tx.ovPrev {
		if !cur.Union(b.tx.ovPrev).Empty() {
			b.dirtyCh, b.dirtyPg = true, true
		}
		b.tx.ovPrev = cur
		b.tx.ovDirty = false
	}
}

// paintTabOverlays paints the overlays when the frame touches them and
// returns the grown dirty rectangle.
func (b *Browser) paintTabOverlays(dirty image.Rectangle) image.Rectangle {
	cur := b.tx.ovPrev
	if cur.Empty() || !dirty.Overlaps(cur) {
		return dirty
	}
	p := b.painter(b.buf)
	if b.tx.drag != nil && b.tx.drag.detach {
		b.paintGhost(p)
	}
	if b.tx.cardTab != nil && !b.tabOverlayOpen() {
		b.paintCard(p)
	}
	b.paintToast(p)
	if b.tx.search != nil {
		b.paintSearch(p)
	}
	if b.tx.editor != nil {
		b.paintGroupEditor(p)
	}
	return dirty.Union(cur)
}

// panel draws a popup background with a soft shadow.
func (p *painter) panel(r geom.Rect, rad float64) {
	for i, a := range []uint8{10, 14, 20} {
		d := float64(3 - i)
		p.round(r.Inset(-d+1, -d, -d-2, -d), rad+d, withAlpha(colShadowBase, a))
	}
	p.round(r, rad, colField)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), rad, 1, colBorder)
}

// ---------------------------------------------------------------------------
// Memory-saver notice and drag ghost

const toastDuration = 4 * time.Second

func (b *Browser) showToast(s string) {
	b.tx.toast = s
	b.tx.toastTill = time.Now().Add(toastDuration)
	b.overlayChanged()
}

func (b *Browser) toastRect(p *painter) geom.Rect {
	if b.tx.toast == "" {
		return geom.Rect{}
	}
	w := math.Min(p.measure(b.tx.toast)+32, b.uiW()-20)
	return geom.RectXYWH((b.uiW()-w)/2, chromeH+10, w, 32)
}

func (b *Browser) paintToast(p *painter) {
	r := b.toastRect(p)
	if r.Empty() {
		return
	}
	p.round(r, 8, colToast)
	p.text(b.tx.toast, r.Min.X+16, p.baseline(r.Min.Y, r.H()), r.W()-32, colToastText)
}

func (b *Browser) ghostRect() geom.Rect {
	d := b.tx.drag
	if d == nil || !d.detach {
		return geom.Rect{}
	}
	x, y := float64(b.mouseX)/b.scale, float64(b.mouseY)/b.scale
	return geom.RectXYWH(x-d.grabDX, y-12, tabMaxW, 54)
}

func (b *Browser) paintGhost(p *painter) {
	r := b.ghostRect()
	d := b.tx.drag
	if r.Empty() || d == nil {
		return
	}
	p.panel(r, 8)
	p.text(tabTitle(d.t), r.Min.X+12, p.baseline(r.Min.Y+2, 24), r.W()-24, colText)
	p.text(i18n.T("tabs_overlay.release_new_window", "Release to open in a new window"), r.Min.X+12, p.baseline(r.Min.Y+26, 24), r.W()-24, colTextDim)
}

// tickTabs runs on the UI ticker: hover cards, the memory saver, mute
// states, the notice timeout, caret blinking in the tab overlays and the
// spinners of loading background tabs.
func (b *Browser) tickTabs() {
	b.tickHoverCard()
	b.vtabsTick() // vtabs.go: expand the collapsed list on hover
	b.tickMemorySaver()
	b.tickMemGovernor() // memgovernor.go
	b.syncAllMute()
	if b.tx.toast != "" && time.Now().After(b.tx.toastTill) {
		b.tx.toast = ""
		b.overlayChanged()
	}
	if b.tabOverlayOpen() {
		phase := (time.Since(b.blinkStart) / (530 * time.Millisecond)) % 2
		if phase != b.tx.blink {
			b.tx.blink = phase
			b.overlayChanged()
		}
	}
	for _, t := range b.tabs {
		shown := b.tabAudioShown(t)
		if t.loading || shown != t.x.audioShown {
			t.x.audioShown = shown
			b.dirtyCh = true
		}
	}
}
