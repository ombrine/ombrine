package ui

import (
	"image"
	"math"
	"time"

	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Tab switcher of the phone layout (phone_layout.go): the tab-count
// button opens a full-screen grid of tab cards (favicon, title, a
// thumbnail of the tab's last frame). Tap a card to switch to it, its ×
// or a sideways swipe closes it, "+" opens a new tab, the ⋮ menu has
// "Close all tabs" (phone_chrome.go), Done, Escape or the system Back
// button close the switcher. The grid scrolls with
// vertical drags (wheel events from the platform's gesture fallback).
// While it is open the current page is hidden (it stops painting).

const (
	swHeadH     = 56.0  // header row
	swPad       = 12.0  // around and between cards
	swMinCardW  = 150.0 // cards per row: as many of this width as fit, at least 2
	swTitleH    = 48.0  // card title row (also the × target's size)
	swThumbAR   = 1.25  // thumbnail height / width
	swDoneW     = 80.0
	swSwipeIdle = 250 * time.Millisecond // a wheel pause that ends a drag
	swMaxThumb  = 1024                   // largest thumbnail side (device px)
)

// tabSwitcher is the switcher's state (phoneUI.sw).
type tabSwitcher struct {
	open   bool
	scroll float64 // chrome px
	press  swHit   // target of the pending press
	// drag: the current wheel gesture (axis locked by its first event)
	dragAxis  int // 0 none, 1 horizontal (swipe a card), 2 vertical (scroll)
	dragTab   *tab
	dragDX    float64 // horizontal offset of dragTab's card (chrome px)
	lastWheel time.Time
	thumbs    map[*tab]*swThumb
	dirty     bool
	menu      bool // the ⋮ menu is open (phone_chrome.go)
}

type swThumb struct {
	src  *image.RGBA // frame it was made from
	w, h int
	img  *image.RGBA
}

// swHit is a switcher target.
type swHit struct {
	kind int // 0 none, 1 new tab, 2 done, 3 card, 4 card close, 5 ⋮, 6 close all
	t    *tab
}

const (
	swNone = iota
	swPlus
	swPlusPriv // new private tab (header button or ⋮ menu)
	swDone
	swCard
	swClose
	swMenu         // the ⋮ button (phone_chrome.go)
	swClosePrivate // its "Close private tabs" row
	swCloseAll     // its "Close all tabs" row
)

func (b *Browser) tabSwitcherOpen() bool { return b.ph.sw.open }

// openTabSwitcher shows the switcher (the tab-count button).
func (b *Browser) openTabSwitcher() {
	if !b.ph.on || b.ph.sw.open {
		return
	}
	b.closePopup()
	b.closeMenus()
	b.closeSuggest()
	if b.addrFocus {
		b.blurAddress()
	}
	b.hideTextInput() // mobile.go
	sw := &b.ph.sw
	*sw = tabSwitcher{open: true, dirty: true, thumbs: sw.thumbs}
	if sw.thumbs == nil {
		sw.thumbs = map[*tab]*swThumb{}
	}
	// thumbnails are remade from the frames as they are now; tabs that
	// are gone are forgotten
	for t := range sw.thumbs {
		if !b.hasTab(t) {
			delete(sw.thumbs, t)
		} else {
			sw.thumbs[t].src = nil
		}
	}
	b.swScrollTo(b.cur())
	if t := b.cur(); t != nil {
		b.snapTab(t) // framemem.go: before the engine frees its frame
		t.page.SetVisible(false)
	}
	b.syncSecureWindow()
	b.dirtyCh = true
}

// closeTabSwitcher hides the switcher and shows the current page again.
func (b *Browser) closeTabSwitcher() {
	if !b.ph.sw.open {
		return
	}
	b.ph.sw.open = false
	b.ph.sw.dragTab = nil
	if t := b.cur(); t != nil {
		t.page.SetVisible(!b.winHidden) // winstate.go
	}
	b.syncSecureWindow()
	b.dirtyCh, b.dirtyPg = true, true
}

// --- layout ---

type swLayout struct {
	plus, plusPriv, done geom.Rect
	cols                 int
	cardW                float64
	cardH                float64
	contentH             float64 // height of the grid (scrollable)
}

func (b *Browser) swLayout() swLayout {
	W := b.uiW()
	var L swLayout
	L.plus = geom.RectXYWH(4, (swHeadH-phBtnS)/2, phBtnS, phBtnS)
	if b.canOpenPrivateTabs() {
		L.plusPriv = geom.RectXYWH(4+phBtnS, (swHeadH-phBtnS)/2, phBtnS, phBtnS)
	}
	L.done = geom.RectXYWH(W-4-swDoneW, (swHeadH-phBtnS)/2, swDoneW, phBtnS)
	L.cols = max(2, int((W-swPad)/(swMinCardW+swPad)))
	L.cardW = math.Max(1, (W-swPad*float64(L.cols+1))/float64(L.cols))
	L.cardH = swTitleH + math.Round(L.cardW*swThumbAR)
	rows := (len(b.tabs) + L.cols - 1) / L.cols
	L.contentH = swPad + float64(rows)*(L.cardH+swPad)
	return L
}

// swCardRect is the card of tab index i (chrome px, scrolled).
func (b *Browser) swCardRect(L swLayout, i int) geom.Rect {
	col, row := i%L.cols, i/L.cols
	x := swPad + float64(col)*(L.cardW+swPad)
	y := swHeadH + swPad + float64(row)*(L.cardH+swPad) - b.ph.sw.scroll
	if t := b.tabs[i]; t == b.ph.sw.dragTab {
		x += b.ph.sw.dragDX
	}
	return geom.RectXYWH(x, y, L.cardW, L.cardH)
}

// swCloseRect is the × of a card.
func swCloseRect(card geom.Rect) geom.Rect {
	return geom.RectXYWH(card.Max.X-swTitleH, card.Min.Y, swTitleH, swTitleH)
}

func (b *Browser) swMaxScroll(L swLayout) float64 {
	return math.Max(0, L.contentH-(b.uiH()-swHeadH))
}

// swScrollTo scrolls so tab t's card is visible.
func (b *Browser) swScrollTo(t *tab) {
	i := b.tabIndex(t)
	if i < 0 {
		return
	}
	L := b.swLayout()
	sw := &b.ph.sw
	sw.scroll = 0
	r := b.swCardRect(L, i)
	if over := r.Max.Y + swPad - b.uiH(); over > 0 {
		sw.scroll = math.Min(over, b.swMaxScroll(L))
	}
}

func (b *Browser) swHitAt(pt geom.Point) swHit {
	L := b.swLayout()
	if h, ok := b.swMenuHit(pt); ok { // phone_chrome.go
		return h
	}
	if pt.Y < swHeadH {
		switch {
		case L.plus.Contains(pt):
			return swHit{kind: swPlus}
		case !L.plusPriv.Empty() && L.plusPriv.Contains(pt):
			return swHit{kind: swPlusPriv}
		case L.done.Contains(pt):
			return swHit{kind: swDone}
		}
		return swHit{}
	}
	for i, t := range b.tabs {
		r := b.swCardRect(L, i)
		if !r.Contains(pt) {
			continue
		}
		if swCloseRect(r).Contains(pt) {
			return swHit{kind: swClose, t: t}
		}
		return swHit{kind: swCard, t: t}
	}
	return swHit{}
}

// --- input ---

// tabSwitcherMouse takes every mouse event while the switcher is open.
func (b *Browser) tabSwitcherMouse(e platform.MouseEvent) bool {
	sw := &b.ph.sw
	if !sw.open {
		return false
	}
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	switch e.Kind {
	case platform.MouseDown:
		sw.press = swHit{}
		if e.Button == platform.ButtonLeft {
			sw.press = b.swHitAt(pt)
		}
		if sw.menu && sw.press.kind != swMenu && sw.press.kind != swCloseAll && sw.press.kind != swClosePrivate && sw.press.kind != swPlusPriv {
			sw.menu, sw.dirty, b.dirtyCh = false, true, true // a press elsewhere closes the menu
			sw.press = swHit{}
		}
	case platform.MouseUp:
		pressed := sw.press
		sw.press = swHit{}
		if e.Button != platform.ButtonLeft || pressed.kind == swNone || b.swHitAt(pt) != pressed {
			return true
		}
		b.swActivate(pressed)
	}
	return true
}

// swActivate runs a tapped target.
func (b *Browser) swActivate(h swHit) {
	sw := &b.ph.sw
	sw.dirty, b.dirtyCh = true, true
	switch h.kind {
	case swPlus:
		b.closeTabSwitcher()
		b.openNewTab() // newtab.go: focuses the address bar (soft keyboard)
	case swPlusPriv:
		sw.menu = false
		b.closeTabSwitcher()
		b.openNewPrivateTab()
	case swDone:
		b.closeTabSwitcher()
	case swCard:
		if i := b.tabIndex(h.t); i >= 0 {
			b.switchTab(i)
			b.closeTabSwitcher()
		}
	case swClose:
		b.swCloseTab(h.t)
	case swMenu:
		sw.menu = !sw.menu
	case swClosePrivate:
		sw.menu = false
		b.closePrivateTabs()
	case swCloseAll:
		b.swCloseAll() // phone_chrome.go
	}
}

// swCloseTab closes t from the switcher. The last tab is replaced by a
// new tab page rather than closing the window (as phone browsers do).
func (b *Browser) swCloseTab(t *tab) {
	i := b.tabIndex(t)
	if i < 0 {
		return
	}
	sw := &b.ph.sw
	if sw.dragTab == t {
		sw.dragTab, sw.dragDX = nil, 0
	}
	if len(b.tabs) == 1 {
		nt := b.newTab("")
		if nt == nil {
			return
		}
		b.loadNewTabPage(nt)
		if sw.open {
			nt.page.SetVisible(false) // switchTab showed it
		}
	}
	b.closeTabAsk(b.tabIndex(t)) // beforeunload.go
	if b.hasTab(t) && t.unload != nil {
		// the page asks before closing: show its dialog
		if j := b.tabIndex(t); j >= 0 {
			b.switchTab(j)
		}
		b.closeTabSwitcher()
		return
	}
	delete(sw.thumbs, t)
	if sw.open {
		if c := b.cur(); c != nil {
			c.page.SetVisible(false) // closeTab switched tabs
		}
		L := b.swLayout()
		sw.scroll = math.Min(sw.scroll, b.swMaxScroll(L))
	}
	sw.dirty, b.dirtyCh = true, true
}

// tabSwitcherWheel scrolls the grid (vertical drags) or swipes a card
// sideways (horizontal drags: far enough closes its tab).
func (b *Browser) tabSwitcherWheel(e platform.WheelEvent) bool {
	sw := &b.ph.sw
	if !sw.open {
		return false
	}
	if e.Mods.Ctrl() || math.IsNaN(e.DX) || math.IsNaN(e.DY) || math.IsInf(e.DX, 0) || math.IsInf(e.DY, 0) {
		return true // pinch zoom: nothing to zoom here
	}
	dx, dy := e.DX, e.DY
	switch e.DeltaMode {
	case platform.DeltaLine:
		dx, dy = dx*40*b.scale, dy*40*b.scale
	case platform.DeltaPage:
		dx, dy = dx*b.uiH()*b.scale, dy*b.uiH()*b.scale
	}
	dx, dy = dx/b.scale, dy/b.scale // chrome px
	now := time.Now()
	if now.Sub(sw.lastWheel) > swSwipeIdle {
		b.swEndDrag()
	}
	sw.lastWheel = now
	if sw.dragAxis == 0 {
		sw.dragAxis = 2
		if math.Abs(dx) > math.Abs(dy) {
			sw.dragAxis = 1
			if h := b.swHitAt(geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)); h.t != nil {
				sw.dragTab, sw.dragDX = h.t, 0
			}
		}
	}
	L := b.swLayout()
	switch sw.dragAxis {
	case 1:
		if sw.dragTab == nil {
			return true
		}
		sw.dragDX -= dx // the card follows the finger
		if math.Abs(sw.dragDX) > L.cardW*0.45 {
			t := sw.dragTab
			sw.dragTab, sw.dragDX = nil, 0
			b.swCloseTab(t)
		} else {
			b.swIdleCheck()
		}
	case 2:
		sw.scroll = math.Max(0, math.Min(sw.scroll+dy, b.swMaxScroll(L)))
	}
	sw.dirty, b.dirtyCh = true, true
	return true
}

// swEndDrag ends the current wheel gesture: a card swiped not far
// enough springs back.
func (b *Browser) swEndDrag() {
	sw := &b.ph.sw
	sw.dragAxis = 0
	if sw.dragTab != nil || sw.dragDX != 0 {
		sw.dragTab, sw.dragDX = nil, 0
		sw.dirty, b.dirtyCh = true, true
	}
}

// swIdleCheck springs a swiped card back once the drag pauses.
func (b *Browser) swIdleCheck() {
	time.AfterFunc(swSwipeIdle+20*time.Millisecond, func() {
		b.post(func() {
			if sw := &b.ph.sw; sw.open && sw.dragTab != nil && time.Since(sw.lastWheel) > swSwipeIdle {
				b.swEndDrag()
			}
		})
	})
}

// tabSwitcherKey: Escape closes the switcher; it takes every key while
// open.
func (b *Browser) tabSwitcherKey(e platform.KeyEvent) bool {
	if !b.ph.sw.open {
		return false
	}
	if e.Down && e.Key == "Escape" {
		if b.ph.sw.menu {
			b.ph.sw.menu, b.ph.sw.dirty, b.dirtyCh = false, true, true
		} else {
			b.closeTabSwitcher()
		}
	}
	return true
}

// --- painting ---

// paintTabSwitcher draws the switcher over the whole window when it
// changed or anything under it was repainted; it returns what to
// present.
func (b *Browser) paintTabSwitcher(dirty image.Rectangle) image.Rectangle {
	sw := &b.ph.sw
	if !sw.open {
		return dirty
	}
	if !sw.dirty && dirty.Empty() {
		return dirty
	}
	sw.dirty = false
	p := b.painter(b.buf)
	W, H := b.uiW(), b.uiH()
	p.rect(geom.RectXYWH(0, 0, W, H), colChrome)
	L := b.swLayout()
	p.c.Save()
	p.c.ClipRect(geom.RectXYWH(0, swHeadH, W, math.Max(0, H-swHeadH)))
	cur := b.cur()
	for i, t := range b.tabs {
		r := b.swCardRect(L, i)
		if r.Max.Y < swHeadH || r.Min.Y > H {
			continue
		}
		b.swPaintCard(p, t, r, t == cur)
	}
	p.c.Restore()
	// header
	p.rect(geom.RectXYWH(0, 0, W, swHeadH), colToolbar)
	p.rect(geom.RectXYWH(0, swHeadH-1, W, 1), colBorder)
	pc := L.plus.Min.Add(geom.Pt(L.plus.W()/2, L.plus.H()/2))
	p.plus(pc.X, pc.Y, 8, 2, colIcon)
	if !L.plusPriv.Empty() {
		pp := L.plusPriv.Min.Add(geom.Pt(L.plusPriv.W()/2, L.plusPriv.H()/2))
		paintPrivateGlyph(p, pp.X, pp.Y, colFocus)
	}
	title := i18n.T("tabswitcher.n_tabs", "{n, plural, one {# tab} other {# tabs}}", "n", len(b.tabs))
	if b.curPrivate() {
		title = i18n.T("tabswitcher.private_n_tabs", "Private: {n, plural, one {# tab} other {# tabs}}", "n", len(b.tabs))
	}
	tw := p.measure(title)
	base := p.baseline(0, swHeadH)
	leftEdge := L.plus.Max.X + 4
	if !L.plusPriv.Empty() {
		leftEdge = L.plusPriv.Max.X + 4
	}
	rightEdge := W - 4 - swDoneW - phBtnS - 4
	maxTW := math.Max(1, rightEdge-leftEdge)
	tx := math.Max(leftEdge, math.Min((W-tw)/2, rightEdge-math.Min(tw, maxTW)))
	p.text(title, tx, base, maxTW, colText)
	done := i18n.T("common.done", "Done")
	p.text(done, L.done.Min.X+(L.done.W()-p.measure(done))/2, base, 0, colLink)
	b.swPaintMenu(p) // phone_chrome.go: ⋮ and its menu
	return image.Rect(0, 0, b.w, b.h)
}

func (b *Browser) swPaintCard(p *painter, t *tab, r geom.Rect, active bool) {
	priv := b.isTabPrivate(t)
	cardBg, textCol, iconCol := colToolbar, colText, colIcon
	if priv {
		cardBg, textCol, iconCol = themePrivate.Toolbar, themePrivate.Text, themePrivate.Icon
	}
	p.round(r, 10, cardBg)
	if active {
		ring := colFocus
		if priv {
			ring = themePrivate.Focus
		}
		p.strokeRound(r.Inset(-1.5, -1.5, -1.5, -1.5), 11.5, 3, ring)
	} else if priv {
		p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 10, 1.5, themePrivate.Focus)
	} else {
		p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 10, 1, colBorder)
	}
	// title row: favicon (or private glyph), title, ×
	cy := r.Min.Y + swTitleH/2
	if priv {
		paintPrivateGlyph(p, r.Min.X+18, cy, themePrivate.Focus)
	} else {
		ic := t.icon
		if ic == nil {
			ic = b.iconFor(t.url)
		}
		b.paintIcon(p, ic, glyphPage, r.Min.X+10, cy-8)
	}
	cr := swCloseRect(r)
	p.text(clipRunes(tabTitle(t), 200), r.Min.X+32, p.baseline(r.Min.Y, swTitleH), math.Max(1, cr.Min.X-r.Min.X-32), textCol)
	p.cross(cr.Min.X+cr.W()/2, cr.Min.Y+cr.H()/2, 5, 1.8, iconCol)
	// thumbnail (never captured or shown for private tabs)
	tr := geom.Rect{Min: geom.Pt(r.Min.X+4, r.Min.Y+swTitleH), Max: geom.Pt(r.Max.X-4, r.Max.Y-4)}
	if tr.Empty() {
		return
	}
	if priv {
		p.rect(tr, themePrivate.Chrome)
		cx, cy := tr.Min.X+tr.W()/2, tr.Min.Y+tr.H()/2-10
		paintPrivateGlyph(p, cx, cy, themePrivate.Focus)
		lbl := i18n.T("tabswitcher.private_card", "Private tab")
		lw := p.measure(lbl)
		p.text(lbl, tr.Min.X+math.Max(6, (tr.W()-lw)/2), cy+26, math.Max(1, tr.W()-12), themePrivate.TextDim)
		return
	}
	if th := b.swThumb(t, tr); th != nil {
		p.rect(tr, colPageBg)
		ib := th.img.Bounds()
		p.c.DrawImage(th.img, geom.RectXYWH(0, 0, float64(ib.Dx()), float64(ib.Dy())), tr, true)
	} else {
		p.rect(tr, colChrome) // never shown or discarded: no white card in dark mode
	}
}

// swThumb returns t's thumbnail for rect tr (chrome px), made from the
// snapshot taken when it was hidden (framemem.go; nil: none, e.g. a tab
// never shown).
func (b *Browser) swThumb(t *tab, tr geom.Rect) *swThumb {
	sw := &b.ph.sw
	if sw.thumbs == nil {
		sw.thumbs = map[*tab]*swThumb{}
	}
	dw := min(swMaxThumb, max(1, int(math.Round(tr.W()*b.scale))))
	dh := min(swMaxThumb, max(1, int(math.Round(tr.H()*b.scale))))
	t.mu.Lock()
	defer t.mu.Unlock()
	src := t.snap
	if src == nil || src.Rect.Empty() {
		return sw.thumbs[t] // an older thumbnail, if any
	}
	if th := sw.thumbs[t]; th != nil && th.src == src && th.w == dw && th.h == dh {
		return th
	}
	// the top of the page, at the card's aspect ratio
	sr := src.Rect
	sh := math.Min(float64(sr.Dy()), float64(sr.Dx())*float64(dh)/float64(dw))
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	c := gfx.NewCanvas(img)
	c.DrawImage(src, geom.RectXYWH(float64(sr.Min.X), float64(sr.Min.Y), float64(sr.Dx()), sh),
		geom.RectXYWH(0, 0, float64(dw), float64(dw)*sh/float64(sr.Dx())), true)
	th := &swThumb{src: src, w: dw, h: dh, img: img}
	sw.thumbs[t] = th
	return th
}
