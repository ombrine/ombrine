package ui

import (
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// List menus: the drop-down lists of the bookmarks bar (folders, the
// overflow chevron), cascading submenus, context menus, the back/forward
// history lists and the recently closed tabs. A menu opens below (or
// beside) an anchor rectangle; submenus open to the right of their row.
// While a menu is open it takes all mouse and key input (like the ☰
// menu in menu.go): a click outside closes the whole chain and is not
// passed on, Escape/Left close the deepest menu, Up/Down/Home/End move,
// Right/Enter open a submenu, Enter activates.

const (
	lmRowH    = 28.0
	lmSepH    = 9.0
	lmPad     = 6.0
	lmMinW    = 200.0
	lmMaxW    = 420.0
	lmMaxRows = 400 // rows built per menu (folders with more show "…")
)

type glyph int

const (
	glyphNone glyph = iota
	glyphPage
	glyphFolder
	glyphTab
	glyphSearch
	glyphHistory
)

// menuEntry is one row of a list menu.
type menuEntry struct {
	label    string
	hint     string      // right-aligned (shortcut, host)
	icon     image.Image // favicon (nil: glyph)
	glyph    glyph
	swatch   gfx.Paint // a colored dot (container colors): in the icon slot, else at the right
	sep      bool
	disabled bool
	bold     bool
	sub      func() []menuEntry // opens a submenu (folders)
	act      func()
	ctx      func(x, y float64) // right click (bookmark context menu)
	bmID     int64              // bookmark shown by the row (drag source)
}

func (e menuEntry) height() float64 {
	if e.sep {
		return lmSepH
	}
	return lmRowH
}

func (e menuEntry) focusable() bool { return !e.sep && !e.disabled }

type listMenu struct {
	entries []menuEntry
	rect    geom.Rect // chrome px
	top     int       // first visible row (scrolled)
	hover   int
	focus   int
	child   *listMenu
	childAt int  // row whose submenu is open (-1)
	touch   bool // touch-sized rows (phone_layout.go)
}

// openMenu opens a menu with entries next to anchor (chrome px): below it
// (or above when there is no room), or to its right when side is set
// (submenus). It replaces any open list menu.
func (b *Browser) openMenu(entries []menuEntry, anchor geom.Rect, side, keyboard bool) {
	b.closePopup() // the ☰ menu / site info
	m := b.newMenu(entries, anchor, side)
	if m == nil {
		return
	}
	if keyboard {
		m.focus = m.next(-1, 1)
	}
	b.fx.menu = m
	b.fxDirty()
}

func (b *Browser) newMenu(entries []menuEntry, anchor geom.Rect, side bool) *listMenu {
	if len(entries) == 0 {
		return nil
	}
	if len(entries) > lmMaxRows {
		entries = append(entries[:lmMaxRows:lmMaxRows], menuEntry{label: "…", disabled: true})
	}
	if b.phoneLayout() {
		entries = phoneMenuEntries(entries) // phone_chrome.go: no keyboard shortcuts
	}
	p := b.painter(nil)
	w := lmMinW
	for _, e := range entries {
		ew := 34 + p.measure(clipRunes(e.label, 120)) + 20
		if e.hint != "" {
			ew += p.measure(e.hint) + 24
		}
		if e.sub != nil {
			ew += 16
		}
		if e.swatch != nil && (e.icon != nil || e.glyph != glyphNone) {
			ew += 18
		}
		w = math.Max(w, ew)
	}
	w = math.Min(w, math.Min(lmMaxW, b.uiW()-8))
	touch := b.phoneLayout() // phone_layout.go: touch-sized rows
	if touch {
		w = math.Max(w, math.Min(phMenuW, b.uiW()-16))
	}
	h := 2 * lmPad
	for _, e := range entries {
		h += lmEntryH(e, touch)
	}
	maxH := b.uiH() - 8
	if h > maxH {
		h = maxH
	}
	var x, y float64
	if side {
		x, y = anchor.Max.X-2, anchor.Min.Y-lmPad
		if x+w > b.uiW()-4 {
			x = anchor.Min.X - w + 2
		}
	} else {
		x, y = anchor.Min.X, anchor.Max.Y+2
		if y+h > b.uiH()-4 && anchor.Min.Y-2-h >= 4 {
			y = anchor.Min.Y - 2 - h
		}
	}
	x = math.Max(4, math.Min(x, b.uiW()-w-4))
	y = math.Max(4, math.Min(y, b.uiH()-h-4))
	return &listMenu{entries: entries, rect: geom.RectXYWH(x, y, w, h), hover: -1, focus: -1, childAt: -1, touch: touch}
}

func (m *listMenu) next(from, dir int) int {
	n := len(m.entries)
	i := from
	for range n {
		i += dir
		if i < 0 {
			i = n - 1
		}
		if i >= n {
			i = 0
		}
		if m.entries[i].focusable() {
			return i
		}
	}
	return -1
}

// rows returns the visible rows' rectangles (index → rect).
func (m *listMenu) rows() map[int]geom.Rect {
	out := map[int]geom.Rect{}
	y := m.rect.Min.Y + lmPad
	for i := m.top; i < len(m.entries); i++ {
		h := lmEntryH(m.entries[i], m.touch)
		if y+h > m.rect.Max.Y-lmPad+0.5 {
			break
		}
		out[i] = geom.RectXYWH(m.rect.Min.X, y, m.rect.W(), h)
		y += h
	}
	return out
}

func (m *listMenu) visibleRows() int { return len(m.rows()) }

// ensureVisible scrolls row i into view.
func (m *listMenu) ensureVisible(i int) {
	if i < 0 {
		return
	}
	if i < m.top {
		m.top = i
		return
	}
	for m.top < i {
		if _, ok := m.rows()[i]; ok {
			return
		}
		m.top++
	}
}

func (m *listMenu) rowAt(pt geom.Point) int {
	if !m.rect.Contains(pt) {
		return -1
	}
	for i, r := range m.rows() {
		if r.Contains(pt) && m.entries[i].focusable() {
			return i
		}
	}
	return -1
}

// chain returns the open menus, root first.
func (b *Browser) menuChain() []*listMenu {
	var out []*listMenu
	for m := b.fx.menu; m != nil && len(out) < 16; m = m.child {
		out = append(out, m)
	}
	return out
}

func (b *Browser) closeMenus() {
	if b.fx.menu == nil {
		return
	}
	b.fx.menu = nil
	b.fxDirty()
}

// openSub opens the submenu of row i of m.
func (b *Browser) openSub(m *listMenu, i int, keyboard bool) {
	if m.childAt == i && m.child != nil {
		return
	}
	m.child, m.childAt = nil, -1
	if i < 0 || i >= len(m.entries) || m.entries[i].sub == nil {
		return
	}
	r, ok := m.rows()[i]
	if !ok {
		return
	}
	entries := m.entries[i].sub()
	if len(entries) == 0 {
		entries = []menuEntry{{label: i18n.T("listmenu.empty", "(empty)"), disabled: true}}
	}
	c := b.newMenu(entries, r, true)
	if c == nil {
		return
	}
	if keyboard {
		c.focus = c.next(-1, 1)
	}
	m.child, m.childAt = c, i
	b.fxDirty()
}

func (b *Browser) activateEntry(m *listMenu, i int) {
	if i < 0 || i >= len(m.entries) || !m.entries[i].focusable() {
		return
	}
	e := m.entries[i]
	if e.sub != nil && e.act == nil {
		b.openSub(m, i, true)
		return
	}
	b.closeMenus()
	if e.act != nil {
		e.act()
	}
}

// menuMouse routes mouse input while a list menu is open. True if
// consumed.
func (b *Browser) menuMouse(e platform.MouseEvent) bool {
	if b.fx.menuEat && b.fx.menu == nil {
		switch e.Kind {
		case platform.MouseUp:
			b.fx.menuEat = false
			b.pressBtn = ""
			return true
		case platform.MouseDown:
			b.fx.menuEat = false
		}
		return false
	}
	if b.fx.menu == nil {
		return false
	}
	if b.fx.drag.active {
		return false // dragging a bookmark out of a menu: the bar handles it
	}
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	chain := b.menuChain()
	// deepest menu under the pointer
	var m *listMenu
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].rect.Contains(pt) {
			m = chain[i]
			break
		}
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseMove:
		if m == nil {
			return true
		}
		i := m.rowAt(pt)
		if i != m.hover {
			m.hover, m.focus = i, -1
			b.fxDirty()
		}
		if i >= 0 && m.entries[i].sub != nil {
			b.openSub(m, i, false)
		} else if i >= 0 && m.child != nil {
			m.child, m.childAt = nil, -1
			b.fxDirty()
		}
		if e.Buttons&platform.ButtonsLeft != 0 && i >= 0 && m.entries[i].bmID != 0 && b.fx.press.menu == m && b.fx.press.row == i {
			b.maybeStartMenuDrag(e, m.entries[i].bmID)
		}
	case platform.MouseDown:
		if m == nil {
			b.fx.menuEat = true
			b.closeMenus()
			return true
		}
		i := m.rowAt(pt)
		b.fx.press = menuPress{menu: m, row: i, x: e.X, y: e.Y}
		if e.Button == platform.ButtonRight && i >= 0 && m.entries[i].ctx != nil {
			ctx := m.entries[i].ctx
			b.fx.press = menuPress{}
			ctx(pt.X, pt.Y)
		}
	case platform.MouseUp:
		pr := b.fx.press
		b.fx.press = menuPress{}
		if m == nil || e.Button != platform.ButtonLeft && e.Button != platform.ButtonMiddle {
			return true
		}
		i := m.rowAt(pt)
		if i < 0 || pr.menu != m || pr.row != i {
			return true
		}
		if e.Button == platform.ButtonMiddle {
			if id := m.entries[i].bmID; id != 0 {
				b.closeMenus()
				b.openBookmark(id, true)
			}
			return true
		}
		b.activateEntry(m, i)
	case platform.MouseLeave:
		for _, x := range chain {
			x.hover = -1
		}
		b.fxDirty()
	}
	return true
}

type menuPress struct {
	menu *listMenu
	row  int
	x, y int
}

// menuWheel scrolls the menu under the pointer.
func (b *Browser) menuWheel(e platform.WheelEvent) bool {
	if b.fx.menu == nil {
		return false
	}
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	for _, m := range b.menuChain() {
		if m.rect.Contains(pt) {
			if e.DY > 0 && m.top+m.visibleRows() < len(m.entries) {
				m.top = min(m.top+3, len(m.entries)-m.visibleRows())
			} else if e.DY < 0 {
				m.top = max(0, m.top-3)
			}
			m.child, m.childAt = nil, -1
			b.fxDirty()
		}
	}
	return true
}

// menuKey handles keys while a list menu is open. True if consumed.
func (b *Browser) menuKey(e platform.KeyEvent) bool {
	if b.fx.menu == nil {
		return false
	}
	if !e.Down {
		return true
	}
	if accelMods(e.Mods) && e.Key != "Control" && e.Key != "Meta" && e.Key != "Shift" {
		b.closeMenus()
		return false
	}
	chain := b.menuChain()
	m := chain[len(chain)-1]
	cur := m.focus
	if cur < 0 {
		cur = m.hover
	}
	b.fxDirty()
	switch e.Key {
	case "Escape":
		if len(chain) == 1 {
			b.closeMenus()
		} else {
			chain[len(chain)-2].child, chain[len(chain)-2].childAt = nil, -1
		}
	case "ArrowLeft":
		if len(chain) > 1 {
			chain[len(chain)-2].child, chain[len(chain)-2].childAt = nil, -1
		}
	case "ArrowDown", "Tab":
		m.focus, m.hover = m.next(cur, 1), -1
		if e.Key == "Tab" && e.Mods.Shift() {
			m.focus = m.next(cur, -1)
		}
		m.ensureVisible(m.focus)
	case "ArrowUp":
		m.focus, m.hover = m.next(cur, -1), -1
		m.ensureVisible(m.focus)
	case "Home":
		m.focus = m.next(-1, 1)
		m.ensureVisible(m.focus)
	case "End":
		m.focus = m.next(len(m.entries), -1)
		m.ensureVisible(m.focus)
	case "ArrowRight":
		if cur >= 0 && m.entries[cur].sub != nil {
			b.openSub(m, cur, true)
		}
	case "Enter", " ", "Space":
		b.activateEntry(m, cur)
	case "ContextMenu":
		if cur >= 0 && m.entries[cur].ctx != nil {
			if r, ok := m.rows()[cur]; ok {
				m.entries[cur].ctx(r.Min.X+20, r.Max.Y)
			}
		}
	}
	return true
}

// menuRects returns the device rectangles of the open menus (with their
// shadows).
func (b *Browser) menuRects() image.Rectangle {
	var u image.Rectangle
	for _, m := range b.menuChain() {
		u = u.Union(b.chromeDevRect(m.rect.Inset(-6, -3, -6, -8)))
	}
	return u
}

// chromeDevRect converts a chrome rectangle to window device px.
func (b *Browser) chromeDevRect(r geom.Rect) image.Rectangle {
	return image.Rect(int(math.Floor(r.Min.X*b.scale)), int(math.Floor(r.Min.Y*b.scale)),
		int(math.Ceil(r.Max.X*b.scale)), int(math.Ceil(r.Max.Y*b.scale))).Intersect(image.Rect(0, 0, b.w, b.h))
}

// paintMenus draws the open list menus.
func (b *Browser) paintMenus(p *painter) {
	for _, m := range b.menuChain() {
		paintPanel(p, m.rect)
		rows := m.rows()
		for i, r := range rows {
			e := m.entries[i]
			if e.sep {
				p.rect(geom.RectXYWH(r.Min.X, r.Min.Y+r.H()/2, r.W(), 1), colPopupLine)
				continue
			}
			if e.focusable() && (i == m.hover || i == m.focus || i == m.childAt) {
				p.rect(r, colPopHover)
			}
			if e.focusable() && i == m.focus {
				p.strokeRound(r.Inset(2, 1, 2, 1), 4, 2, colFocus)
			}
			x := r.Min.X + 12
			cy := r.Min.Y + r.H()/2
			right := r.Max.X - 12
			if e.icon != nil || e.glyph != glyphNone {
				b.paintIcon(p, e.icon, e.glyph, x, cy-8)
				x += 24
				if e.swatch != nil {
					p.round(geom.RectXYWH(right-10, cy-5, 10, 10), 5, e.swatch)
					right -= 18
				}
			} else if e.swatch != nil {
				p.round(geom.RectXYWH(x+3, cy-5, 10, 10), 5, e.swatch)
				x += 24
			}
			col := colText
			if e.disabled {
				col = colTextDim
			}
			if e.sub != nil {
				p.line(right-4, cy-4, right, cy, 1.4, colIcon)
				p.line(right, cy, right-4, cy+4, 1.4, colIcon)
				right -= 14
			}
			if e.hint != "" {
				hw := math.Min(p.measure(e.hint), (right-x)/2)
				p.text(e.hint, right-hw, p.baseline(r.Min.Y, r.H()), hw, colTextDim)
				right -= hw + 12
			}
			p.text(e.label, x, p.baseline(r.Min.Y, r.H()), right-x, col)
		}
		// scroll hints
		if m.top > 0 {
			p.line(m.rect.Min.X+m.rect.W()/2-5, m.rect.Min.Y+5, m.rect.Min.X+m.rect.W()/2, m.rect.Min.Y+2, 1.4, colTextDim)
			p.line(m.rect.Min.X+m.rect.W()/2, m.rect.Min.Y+2, m.rect.Min.X+m.rect.W()/2+5, m.rect.Min.Y+5, 1.4, colTextDim)
		}
		if m.top+len(rows) < len(m.entries) {
			y := m.rect.Max.Y - 2
			p.line(m.rect.Min.X+m.rect.W()/2-5, y-3, m.rect.Min.X+m.rect.W()/2, y, 1.4, colTextDim)
			p.line(m.rect.Min.X+m.rect.W()/2, y, m.rect.Min.X+m.rect.W()/2+5, y-3, 1.4, colTextDim)
		}
	}
}

// paintPanel draws a popup panel (shadow, white rounded box, border).
func paintPanel(p *painter, r geom.Rect) {
	for i := 1.0; i <= 4; i++ {
		p.round(r.Inset(-i, -i+1.5, -i, -i-1.5), popRadius+i, colShadow)
	}
	p.round(r, popRadius, colPopup)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), popRadius, 1, colPopupLine)
}

// paintIcon draws a 16x16 favicon or glyph with its top-left at x, y.
func (b *Browser) paintIcon(p *painter, icon image.Image, g glyph, x, y float64) {
	if icon != nil {
		ib := icon.Bounds()
		p.c.DrawImage(icon, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())),
			geom.RectXYWH(x, y, 16, 16), true)
		return
	}
	switch g {
	case glyphFolder:
		var path gfx.Path
		path.MoveTo(x+1, y+3.5)
		path.LineTo(x+6, y+3.5)
		path.LineTo(x+7.5, y+5.5)
		path.LineTo(x+15, y+5.5)
		path.LineTo(x+15, y+13.5)
		path.LineTo(x+1, y+13.5)
		path.Close()
		p.c.Fill(&path, gfx.NonZero, colTextDim)
	case glyphPage, glyphTab:
		p.strokeRound(geom.RectXYWH(x+2.5, y+1.5, 11, 13), 1.5, 1.3, colIcon)
		if g == glyphTab {
			p.rect(geom.RectXYWH(x+2.5, y+1.5, 11, 3), colIcon)
		}
	case glyphSearch:
		var path gfx.Path
		path.Arc(x+7, y+7, 4.5, 0, 2*math.Pi, false)
		p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.6}, colIcon)
		p.line(x+10.3, y+10.3, x+14, y+14, 1.8, colIcon)
	case glyphHistory:
		var path gfx.Path
		path.Arc(x+8, y+8, 6, 0, 2*math.Pi, false)
		p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.4}, colIcon)
		p.line(x+8, y+4.5, x+8, y+8, 1.4, colIcon)
		p.line(x+8, y+8, x+10.5, y+9.5, 1.4, colIcon)
	}
}
