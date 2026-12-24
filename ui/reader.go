package ui

import (
	"browser/a11y"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Reader view button: shown inside the right end of the address bar
// while the engine detected an article in the current tab
// (engine.Page.ReaderState), highlighted while the reader view is shown.
// A click, F9 or Ctrl+Alt+R (⌘⌥R) toggles the reader view
// (engine/reader.go); the reader page's own toolbar sets its theme, font
// size and line width.

// readerConfigure wires the tab's reader state changes to a repaint
// (newEnginePage).
func (b *Browser) readerConfigure(t *tab, cfg *engine.Config) {
	cfg.OnReader = func(engine.ReaderState) {
		t.post(func(b *Browser) { b.dirtyCh = true })
	}
}

// readerState returns the current tab's reader state.
func (b *Browser) readerState() engine.ReaderState {
	t := b.cur()
	if t == nil || t.page == nil {
		return engine.ReaderState{}
	}
	return t.page.ReaderState()
}

// readerShown reports whether the reader button is shown.
func (b *Browser) readerShown() bool {
	if !b.chromeShown() || b.addrFocus || tabPending(b.cur()) {
		// the reader state is the committed document's: not shown
		// next to a pending URL (siteinfo.go)
		return false
	}
	st := b.readerState()
	return st.Available || st.Active
}

// readerRect is the reader button, left of the capture and key icons.
func (b *Browser) readerRect() geom.Rect {
	kr := b.pwKeyRect()
	x := kr.Min.X
	if b.pwKeyShown() {
		x -= 30
	}
	if b.captureIconShown() {
		x -= 30
	}
	return geom.RectXYWH(x, kr.Min.Y, 28, kr.H())
}

// toggleReader toggles the current tab's reader view.
func (b *Browser) toggleReader() {
	t := b.cur()
	if t == nil || t.page == nil {
		return
	}
	st := t.page.ReaderState()
	if !st.Available && !st.Active {
		return
	}
	t.page.ToggleReader()
}

// paintReaderButton draws the reader button (paintChrome).
func (b *Browser) paintReaderButton(p *painter) {
	if !b.readerShown() {
		return
	}
	r := b.readerRect()
	active := b.readerState().Active
	p.round(r, r.H()/2, colField)
	if b.hoverBtn == "reader" {
		p.round(r, r.H()/2, colHover)
	}
	col := colIcon
	if active {
		col = colFocus
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	// a page with text lines
	page := geom.RectXYWH(cx-6, cy-7.5, 12, 15)
	if active {
		p.round(page, 2, col)
		for i := 0; i < 4; i++ {
			w := 7.0
			if i == 3 {
				w = 4.5
			}
			p.rect(geom.RectXYWH(cx-3.5, cy-4.5+float64(i)*3, w, 1.3), colOnAccent)
		}
		return
	}
	p.strokeRound(page.Inset(0.7, 0.7, 0.7, 0.7), 2, 1.4, col)
	for i := 0; i < 4; i++ {
		w := 6.0
		if i == 3 {
			w = 4
		}
		p.rect(geom.RectXYWH(cx-3, cy-4.5+float64(i)*3, w, 1.3), col)
	}
}

// readerMouse handles the reader button. True if consumed.
func (b *Browser) readerMouse(e platform.MouseEvent) bool {
	pt := b.devPt(e.X, e.Y)
	on := b.readerShown() && b.readerRect().Contains(pt)
	if !on {
		if b.hoverBtn == "reader" {
			b.hoverBtn = ""
			b.dirtyCh = true
		}
		return false
	}
	if b.hoverBtn != "reader" {
		b.hoverBtn = "reader"
		b.dirtyCh = true
	}
	if e.Kind == platform.MouseDown && e.Button == platform.ButtonLeft {
		b.toggleReader()
	}
	return true
}

// readerShortcut handles F9 and Ctrl+Alt+R (⌘⌥R on macOS).
func (b *Browser) readerShortcut(e platform.KeyEvent) bool {
	ctrl, alt, shift := accelMods(e.Mods), e.Mods.Alt(), e.Mods.Shift()
	if e.Key == "F9" && !ctrl && !alt && !shift || ctrl && alt && !shift && (e.Key == "r" || e.Key == "R" || e.Code == "KeyR") {
		b.toggleReader()
		return true
	}
	return false
}

// readerAXName is the reader button's accessible name.
func (b *Browser) readerAXName() string {
	if b.readerState().Active {
		return i18n.T("reader.close", "Close reader view")
	}
	return i18n.T("reader.enter", "Enter reader view")
}

// axReader is the reader button's accessibility node id.
const axReader a11y.NodeID = 34

// readerAX is the reader button's accessibility node (a toggle button).
func (b *Browser) readerAX(btn func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node) a11y.Node {
	n := btn(axReader, "reader", b.readerAXName(), true, b.readerRect())
	n.Role = a11y.RoleToggleButton
	n.States |= a11y.StatePressable
	if b.readerState().Active {
		n.States |= a11y.StatePressed
	}
	n.KeyShortcuts = "F9"
	return n
}
