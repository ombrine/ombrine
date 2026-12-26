package ui

import (
	"fmt"
	"math"

	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Find in page: Ctrl+F (⌘F) opens the find bar at the top right of the
// page (pre-filled with the tab's last search, selected), typing searches
// incrementally (engine Page.Find: case-insensitive, rendered text across
// inline elements, hidden text skipped, all matches highlighted with the
// active one in its own colour and scrolled into view), Enter/F3/Ctrl+G
// go to the next match, Shift+Enter/Shift+F3/Ctrl+Shift+G to the previous
// one (F3 with the bar closed reopens it and moves on from the match left
// selected), Escape or × close the bar (the active match stays selected),
// and the viewport scrollbar shows a tick mark per match. The
// bar shows "3/17" (1000+ when the engine stops at its match cap). Each
// tab has its own find state.

const (
	findW = 400.0
	findH = 44.0
)

type findState struct {
	open  bool
	field textField
	res   engine.FindResult
	query string // query last sent to the engine
	focus string // keyboard-focused part: "" field, "prev", "next", "close"
	hover string
	press string
}

func (f *findState) controls() []string {
	out := []string{""}
	if f.res.Total > 0 {
		out = append(out, "prev", "next")
	}
	return append(out, "close")
}

func init() {
	menuFind = func(b *Browser) { b.openFindBar() }
}

// findOf returns tab t's find state (created on demand).
func (b *Browser) findOf(t *tab) *findState {
	if t == nil {
		return nil
	}
	if b.fx.finds == nil {
		b.fx.finds = map[*tab]*findState{}
	}
	f := b.fx.finds[t]
	if f == nil {
		f = &findState{}
		f.field.max = 1000
		b.fx.finds[t] = f
		// drop states of closed tabs
		if len(b.fx.finds) > len(b.tabs)+4 {
			for k := range b.fx.finds {
				if !b.hasTab(k) {
					delete(b.fx.finds, k)
				}
			}
		}
	}
	return f
}

func (b *Browser) curFind() *findState {
	t := b.cur()
	if t == nil || b.fx.finds == nil {
		return nil
	}
	return b.fx.finds[t]
}

func (b *Browser) findShown() bool {
	f := b.curFind()
	return f != nil && f.open && b.chromeShown()
}

// openFindBar opens (or focuses) the find bar of the current tab.
func (b *Browser) openFindBar() {
	t := b.cur()
	if t == nil {
		return
	}
	f := b.findOf(t)
	if !f.open {
		f.open = true
		last := b.fx.lastFind
		if b.isTabPrivate(t) {
			last = b.privTabs.lastFind
		}
		if f.field.text() == "" && last != "" {
			f.field.set(last)
		}
		f.query = ""
		b.runFind(t, f, false, false)
	}
	f.field.selectAll()
	f.field.blink = timeNow()
	if b.addrFocus {
		b.blurAddress()
	}
	b.acc.kfocus = ""
	b.closeSuggest()
	f.focus = ""
	b.fx.findFocus = true
	b.fxDirty()
}

// closeFindBar closes the current tab's find bar; selectActive keeps the
// active match selected (Escape).
func (b *Browser) closeFindBar(selectActive bool) {
	t := b.cur()
	f := b.curFind()
	if t == nil || f == nil || !f.open {
		return
	}
	f.open = false
	f.query = ""
	f.res = engine.FindResult{}
	b.fx.findFocus = false
	t.page.StopFind(selectActive)
	b.fxDirty()
}

// runFind sends the field's text to the engine: a new search when it
// changed, else (findNext) the next or previous match.
func (b *Browser) runFind(t *tab, f *findState, findNext, backward bool) {
	q := f.field.text()
	if q != "" {
		if b.isTabPrivate(t) {
			b.privTabs.lastFind = q
		} else {
			b.fx.lastFind = q
		}
	}
	if q != f.query {
		f.query = q
		f.res = engine.FindResult{Query: q}
		t.page.Find(q, engine.FindOptions{Backward: backward})
		b.fxDirty()
		return
	}
	if q == "" {
		return
	}
	if f.res.Final && f.res.Total == 0 {
		// nothing found (or a navigation ended the search): search again
		f.res = engine.FindResult{Query: q}
		t.page.Find(q, engine.FindOptions{Backward: backward})
		return
	}
	t.page.Find(q, engine.FindOptions{FindNext: findNext, Backward: backward})
}

// findNext implements F3 / Ctrl+G (backward with Shift).
func (b *Browser) findNext(backward bool) {
	t := b.cur()
	if t == nil {
		return
	}
	f := b.findOf(t)
	if !f.open {
		// Chrome: F3 with the bar closed reopens it and moves to the next
		// (previous) match: the new search starts at the match Escape left
		// selected, the move goes past it
		b.openFindBar()
		if f.field.text() != "" {
			b.runFind(t, f, true, backward)
		}
		return
	}
	b.runFind(t, f, true, backward)
}

// findResult applies an engine FindResult of tab t.
func (b *Browser) findResult(t *tab, r engine.FindResult) {
	f := b.fx.finds[t]
	if f == nil || !f.open || r.Query != f.query {
		return
	}
	f.res = r
	if r.Total == 0 && (f.focus == "prev" || f.focus == "next") {
		f.focus = ""
	}
	if b.cur() == t {
		b.fxDirty()
	}
}

// findKey handles keys while the find bar has the focus (it takes them
// all; browser shortcuts other than text editing still work).
func (b *Browser) findKey(e platform.KeyEvent) bool {
	t := b.cur()
	f := b.curFind()
	if t == nil || f == nil || !f.open {
		b.fx.findFocus = false
		return false
	}
	if !e.Down {
		return true
	}
	ctrl := accelMods(e.Mods)
	if e.Key == "F6" && !e.Mods.Alt() && !e.Mods.Meta() {
		// let F6 leave the find bar through chromeFocusKey's pane cycle
		b.fx.findFocus = false
		f.focus = ""
		b.fxDirty()
		return false
	}
	b.fxDirty()
	switch {
	case e.Key == "Escape":
		b.closeFindBar(true)
		return true
	case e.Key == "Tab" && !ctrl && !e.Mods.Alt() && !e.Mods.Meta():
		cs := f.controls()
		i := indexOf(cs, f.focus)
		d := 1
		if e.Mods.Shift() {
			d = -1
		}
		f.focus = cs[(i+d+len(cs))%len(cs)]
		return true
	case e.Key == "Enter":
		switch f.focus {
		case "prev":
			b.runFind(t, f, true, true)
		case "next":
			b.runFind(t, f, true, false)
		case "close":
			b.closeFindBar(true)
		default:
			b.runFind(t, f, true, e.Mods.Shift())
		}
		return true
	case (e.Key == " " || e.Code == "Space") && !ctrl && !e.Mods.Alt() && f.focus != "":
		switch f.focus {
		case "prev":
			b.runFind(t, f, true, true)
		case "next":
			b.runFind(t, f, true, false)
		case "close":
			b.closeFindBar(true)
		}
		return true
	case e.Key == "F3":
		b.runFind(t, f, true, e.Mods.Shift())
		return true
	}
	editKey := f.focus == "" && (!ctrl || len(e.Key) == 1 && (e.Key == "a" || e.Key == "A" || e.Key == "c" || e.Key == "C" || e.Key == "v" || e.Key == "V" || e.Key == "x" || e.Key == "X") ||
		e.Key == "Backspace" || e.Key == "ArrowLeft" || e.Key == "ArrowRight")
	if editKey {
		if used, changed := f.field.key(e, b.clip); used {
			if changed {
				b.runFind(t, f, false, false)
			}
			return true
		}
	}
	if ctrl || e.Key == "F11" || e.Key == "F5" || e.Mods.Alt() || isCopilotKey(e) {
		return b.shortcut(e) || true
	}
	return true // never to the page
}

// --- geometry, painting, mouse ---

func (b *Browser) findBarRect() (geom.Rect, bool) {
	if !b.findShown() {
		return geom.Rect{}, false
	}
	if b.phoneLayout() { // over the toolbar, touch-sized, as Chrome on Android (phone_chrome.go)
		top, h := b.toolbarBand()
		return geom.RectXYWH(0, top, b.uiW(), h), true
	}
	w := math.Min(findW, b.uiW()-16)
	return geom.RectXYWH(b.uiW()-w-16, b.chromeUIH()-1, w, findH), true
}

type findParts struct {
	field, count, prev, next, close geom.Rect
}

func (b *Browser) findLayout(r geom.Rect) findParts {
	var fp findParts
	if b.phoneLayout() {
		return phoneFindLayout(r) // phone_chrome.go
	}
	fp.close = geom.RectXYWH(r.Max.X-36, r.Min.Y+(r.H()-28)/2, 28, 28)
	fp.next = geom.RectXYWH(fp.close.Min.X-38, fp.close.Min.Y, 28, 28)
	fp.prev = geom.RectXYWH(fp.next.Min.X-30, fp.close.Min.Y, 28, 28)
	fp.count = geom.RectXYWH(fp.prev.Min.X-74, r.Min.Y+8, 66, r.H()-16)
	fp.field = geom.RectXYWH(r.Min.X+14, r.Min.Y+8, fp.count.Min.X-r.Min.X-14, r.H()-16)
	return fp
}

func (f *findState) countText() string {
	if f.query == "" {
		return ""
	}
	r := f.res
	if r.Total == 0 {
		if r.Final {
			return "0/0"
		}
		return ""
	}
	s := fmt.Sprintf("%d/%d", r.Active, r.Total)
	if r.Capped {
		s += "+"
	}
	return s
}

func (b *Browser) paintFindBar(p *painter) {
	r, ok := b.findBarRect()
	if !ok {
		return
	}
	f := b.curFind()
	if b.phoneLayout() { // in place of the toolbar
		p.rect(r, colToolbar)
		p.rect(geom.RectXYWH(r.Min.X, r.Max.Y-1, r.W(), 1), colBorder)
	} else {
		// attached to the toolbar: square top, rounded bottom
		for i := 1.0; i <= 3; i++ {
			p.round(r.Inset(-i, 0, -i, -i-1), 8+i, colShadow)
		}
		p.round(r, 8, colPopup)
		p.rect(geom.RectXYWH(r.Min.X, r.Min.Y, r.W(), 8), colPopup)
		p.strokeRound(r.Inset(0.5, -8, 0.5, 0.5), 8, 1, colPopupLine)
	}
	fp := b.findLayout(r)
	f.field.paint(p, fp.field.Inset(2, 0, 2, 0), b.fx.findFocus && f.focus == "", i18n.T("findbar.placeholder", "Find in page"))
	cnt := f.countText()
	if cnt != "" {
		col := colTextDim
		if f.res.Total == 0 {
			col = colWarn
		}
		cw := p.measure(cnt)
		p.text(cnt, fp.count.Max.X-cw, p.baseline(fp.count.Min.Y, fp.count.H()), 0, col)
	}
	p.rect(geom.RectXYWH(fp.prev.Min.X-6, r.Min.Y+10, 1, r.H()-20), colPopupLine)
	enabled := f.res.Total > 0
	for _, part := range []struct {
		name string
		rr   geom.Rect
	}{{"prev", fp.prev}, {"next", fp.next}, {"close", fp.close}} {
		if f.hover == part.name && (enabled || part.name == "close") {
			p.round(part.rr, part.rr.W()/2, colHover)
		}
		if b.fx.findFocus && f.focus == part.name && (enabled || part.name == "close") {
			p.strokeRound(part.rr.Inset(0.5, 0.5, 0.5, 0.5), part.rr.W()/2, 2, colFocus)
		}
		col := colIcon
		if !enabled && part.name != "close" {
			col = colIconOff
		}
		cx, cy := part.rr.Min.X+part.rr.W()/2, part.rr.Min.Y+part.rr.H()/2
		switch part.name {
		case "prev":
			p.line(cx-5, cy+3, cx, cy-2, 1.6, col)
			p.line(cx, cy-2, cx+5, cy+3, 1.6, col)
		case "next":
			p.line(cx-5, cy-2, cx, cy+3, 1.6, col)
			p.line(cx, cy+3, cx+5, cy-2, 1.6, col)
		case "close":
			p.cross(cx, cy, 4.5, 1.5, col)
		}
	}
}

// findMouse handles the mouse over the find bar. True if consumed.
func (b *Browser) findMouse(e platform.MouseEvent) bool {
	r, ok := b.findBarRect()
	if !ok {
		return false
	}
	t := b.cur()
	f := b.curFind()
	pt := b.devPt(e.X, e.Y)
	fp := b.findLayout(r)
	hit := ""
	switch {
	case !r.Contains(pt) || e.Kind == platform.MouseLeave:
	case fp.prev.Contains(pt):
		hit = "prev"
	case fp.next.Contains(pt):
		hit = "next"
	case fp.close.Contains(pt):
		hit = "close"
	default:
		hit = "field"
	}
	if hit != f.hover {
		f.hover = hit
		b.fxDirty()
	}
	if b.pressBtn != "" && b.pressBtn != "find" && hit != "" {
		return false
	}
	if hit == "" {
		if e.Kind == platform.MouseDown && b.fx.findFocus {
			b.fx.findFocus = false // focus goes to what was clicked
			b.fxDirty()
		}
		if b.pressBtn == "find" && e.Kind == platform.MouseUp {
			b.pressBtn = ""
			f.press = ""
			return true
		}
		if b.pressBtn == "find" && e.Kind == platform.MouseMove && f.press == "field" {
			f.field.caret = f.field.indexAt(b.painter(nil), fp.field.Min.X+2, pt.X)
			b.fxDirty()
			return true
		}
		return false
	}
	if b.inPage {
		// the pointer left the page for the bar
		t.page.SendInput(platform.MouseEvent{X: e.X, Y: e.Y - b.ch, Kind: platform.MouseLeave, Mods: e.Mods})
		b.inPage = false
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseDown:
		b.pressBtn = "find"
		f.press = hit
		if b.addrFocus {
			b.blurAddress()
		}
		b.fx.findFocus = true
		f.focus = ""
		if hit == "field" {
			f.field.caret = f.field.indexAt(b.painter(nil), fp.field.Min.X+2, pt.X)
			if !e.Mods.Shift() {
				f.field.anchor = f.field.caret
			}
			f.field.blink = timeNow()
		}
		b.fxDirty()
	case platform.MouseMove:
		if f.press == "field" && e.Buttons&platform.ButtonsLeft != 0 {
			f.field.caret = f.field.indexAt(b.painter(nil), fp.field.Min.X+2, pt.X)
			b.fxDirty()
		}
	case platform.MouseUp:
		pressed := f.press
		b.pressBtn, f.press = "", ""
		if pressed != hit || e.Button != platform.ButtonLeft {
			return true
		}
		switch hit {
		case "prev":
			b.runFind(t, f, true, true)
		case "next":
			b.runFind(t, f, true, false)
		case "close":
			b.closeFindBar(true)
		}
	}
	return true
}
