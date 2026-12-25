package ui

import (
	"image"
	"math"
	"runtime"
	"strings"

	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The ☰ menu at the right of the toolbar and the shared popup machinery
// it uses with the site information popup (siteinfo.go). Popups are drawn
// by our chrome over the page; while one is open it receives all mouse
// and key input: clicks outside close it (and do not reach the page),
// Escape closes it, Up/Down/Home/End move the keyboard focus and
// Enter/Space activate.

// Menu hooks for features implemented elsewhere in ui (findbar.go,
// downloads.go): an item is shown only when its hook is set (in init).
var (
	menuFind      func(b *Browser) // "Find…" (Ctrl+F)
	menuDownloads func(b *Browser) // "Downloads" (Ctrl+J); nil opens about:downloads
	// "Recently closed" (closedtabs.go)
	menuRecentlyClosed func(b *Browser)
)

const (
	menuBtnW   = btnW + 2 // toolbar space taken by the menu button
	menuW      = 280.0
	siteInfoW  = 330.0
	popItemH   = 30.0
	popSepH    = 9.0
	popPad     = 6.0
	popRadius  = 8.0
	popMaxRows = 64
	popMaxW    = 620.0 // a popup grows to fit its widest row up to this
)

type popupKind int

const (
	popupNone popupKind = iota
	popupMenu
	popupSiteInfo
	popupShield     // content blocking (shield.go)
	popupTheme      // light/dark menu (themebutton.go)
	popupToolbar    // show/hide toolbar buttons (toolbar_custom.go)
	popupJS         // JavaScript trust tiers (jstier.go)
	popupUAIdentity // browser identity for a site (uaidentity.go)
	popupAutoplay   // autoplay setting of a site (autoplay.go)
)

type itemKind int

const (
	itemAction   itemKind = iota // label + shortcut hint
	itemSep                      // separator line
	itemZoom                     // Zoom  − 100% +
	itemToggle                   // label, state text, switch
	itemLink                     // blue link text
	itemHeader                   // bold-ish title (not focusable)
	itemSecurity                 // icon + connection text (not focusable)
	itemRadio                    // label with a check mark when on (one of a group)
	itemNote                     // secondary status text (not focusable)
)

// popItem is one row of a popup.
type popItem struct {
	kind     itemKind
	id       string
	label    string
	hint     string // shortcut (itemAction) or state text (itemToggle)
	on       bool   // itemToggle state
	disabled bool
	sub      bool     // itemAction: opens another menu (chevron, as list menu submenus)
	icon     siteKind // itemSecurity
	act      func()
}

func (it popItem) height() float64 {
	switch it.kind {
	case itemSep:
		return popSepH
	case itemZoom:
		return 34
	case itemToggle, itemSecurity:
		return 42
	case itemHeader:
		return 34
	}
	return popItemH
}

func (it popItem) focusable() bool {
	switch it.kind {
	case itemAction, itemZoom, itemLink, itemRadio:
		return !it.disabled
	case itemToggle:
		return !it.disabled
	}
	return false
}

// popupState is the open popup (Browser.pop).
type popupState struct {
	kind   popupKind
	hover  int     // row under the pointer (-1: none)
	focus  int     // keyboard focus row (-1: none)
	sub    int     // zoom row: 0 = −, 1 = reset, 2 = +; hovered/focused part
	press  int     // row pressed (-1: none)
	scroll float64 // vertical scroll offset when the popup exceeds the window height
	// eatUp: the button press that closed the popup; its release is
	// swallowed too
	eatUp bool
	dirty bool
	tab   *tab   // site info: the tab it describes
	url   string // site info: the URL it describes
	shown image.Rectangle
}

func (b *Browser) popupOpen() bool { return b.pop.kind != popupNone }

func (b *Browser) openPopup(k popupKind, keyboard bool) {
	b.closePopup()
	if !b.chromeShown() {
		return
	}
	if b.addrFocus {
		b.blurAddress()
	}
	b.pop = popupState{kind: k, hover: -1, focus: -1, press: -1, sub: 1, dirty: true}
	if k == popupSiteInfo || k == popupShield {
		if t := b.cur(); t != nil {
			// the document on screen, also while a navigation is
			// pending (siteinfo.go tabDocURL)
			b.pop.tab, b.pop.url = t, tabDocURL(t)
		}
	}
	if keyboard {
		b.pop.focus = b.nextFocus(-1, 1)
	}
	b.dirtyCh = true
}

func (b *Browser) closePopup() {
	if b.pop.kind == popupNone {
		return
	}
	eat := b.pop.eatUp
	b.pop = popupState{eatUp: eat}
	b.dirtyCh, b.dirtyPg = true, true
}

func (b *Browser) togglePopup(k popupKind) {
	if b.pop.kind == k {
		b.closePopup()
		return
	}
	b.openPopup(k, false)
}

// popupItems returns the rows of the open popup.
func (b *Browser) popupItems() []popItem {
	switch b.pop.kind {
	case popupMenu:
		if b.phoneLayout() {
			return b.phoneMenuItems() // phone_layout.go
		}
		return b.menuItems()
	case popupSiteInfo:
		return b.siteInfoItems()
	case popupShield:
		return b.shieldItems() // shield.go
	case popupTheme:
		return b.themeItems() // themebutton.go
	case popupToolbar:
		return b.toolbarCustomItems() // toolbar_custom.go
	case popupJS:
		return b.jsTierItems() // jstier.go
	case popupUAIdentity:
		return b.uaIDItems() // uaidentity.go
	case popupAutoplay:
		return b.autoplayItems() // autoplay.go
	}
	return nil
}

func accelLabel(shift bool, key string) string {
	if runtime.GOOS == "darwin" {
		if shift {
			return "⇧⌘" + key
		}
		return "⌘" + key
	}
	ctrl := i18n.T("common.key_ctrl", "Ctrl") // German: Strg
	if shift {
		return ctrl + "+" + i18n.T("menu.key_shift", "Shift") + "+" + key
	}
	return ctrl + "+" + key
}

func (b *Browser) menuItems() []popItem {
	items := []popItem{
		{kind: itemAction, id: "newtab", label: i18n.T("menu.new_tab", "New tab"), hint: accelLabel(false, "T"), act: func() {
			b.closePopup()
			b.openNewTab() // newtab.go
		}},
	}
	items = append(items, b.newWindowItems()...) // alwaysprivate.go: new window, private window, regular window
	items = append(items, []popItem{
		{kind: itemSep},
		// as in Chromium, the passwords come right above the history
		{kind: itemAction, id: "passwords", label: i18n.T("menu.passwords", "Passwords"), act: func() {
			b.closePopup()
			b.openInternal("about:passwords") // passwords.go: the password manager page
		}},
		{kind: itemAction, id: "history", label: i18n.T("menu.history", "History"), hint: historyShortcut(), act: func() { // appmenu.go
			b.closePopup()
			b.openInternal("about:history")
		}},
	}...)
	if menuRecentlyClosed != nil {
		items = append(items, popItem{kind: itemAction, id: "recentlyclosed", label: i18n.T("menu.recently_closed", "Recently closed"), sub: true, act: func() {
			b.closePopup()
			menuRecentlyClosed(b)
		}})
	}
	items = append(items, []popItem{
		{kind: itemAction, id: "bookmarks", label: i18n.T("menu.bookmarks", "Bookmarks"), hint: accelLabel(true, "O"), act: func() {
			b.closePopup()
			b.openInternal("about:bookmarks")
		}},
	}...)
	dl := popItem{kind: itemAction, id: "downloads", label: i18n.T("menu.downloads", "Downloads"), act: func() {
		b.closePopup()
		if menuDownloads != nil {
			menuDownloads(b)
		} else {
			b.openInternal("about:downloads") // engine's downloads page
		}
	}}
	if menuDownloads != nil {
		dl.hint = accelLabel(false, "J")
	}
	items = append(items, dl)
	items = append(items, popItem{kind: itemSep}, popItem{kind: itemZoom, id: "zoom", label: i18n.T("menu.zoom", "Zoom"), disabled: b.cur() == nil})
	items = append(items, popItem{kind: itemSep})
	items = append(items, popItem{kind: itemAction, id: "save", label: i18n.T("menu.save_page", "Save page as…"), hint: accelLabel(false, "S"), disabled: !b.canSavePage(b.cur()), act: func() {
		b.closePopup()
		b.savePage(b.cur()) // savepage.go
	}})
	items = append(items, popItem{kind: itemAction, id: "print", label: i18n.T("menu.print", "Print…"), hint: accelLabel(false, "P"), disabled: b.cur() == nil, act: func() {
		b.closePopup()
		b.openPrint(b.cur(), false) // print.go
	}})
	items = append(items, popItem{kind: itemAction, id: "savepdf", label: i18n.T("menu.save_pdf", "Save as PDF…"), disabled: b.cur() == nil, act: func() {
		b.closePopup()
		b.saveAsPDF(b.cur()) // savepage.go: remembered print settings, no preview
	}})
	if menuFind != nil {
		items = append(items, popItem{kind: itemAction, id: "find", label: i18n.T("menu.find", "Find…"), hint: accelLabel(false, "F"), act: func() {
			b.closePopup()
			menuFind(b)
		}})
	}
	items = append(items, popItem{kind: itemSep},
		popItem{kind: itemAction, id: "welcome", label: i18n.T("menu.welcome", "Welcome and tour"), act: func() {
			b.closePopup()
			b.openWelcome() // firstrun.go
		}},
		popItem{kind: itemAction, id: "settings", label: i18n.T("common.settings", "Settings"), act: func() {
			b.closePopup()
			b.openSettings("about:settings")
		}},
		popItem{kind: itemSep},
		popItem{kind: itemAction, id: "exit", label: i18n.T("menu.exit", "Exit"), hint: accelLabel(false, "Q"), act: func() {
			b.closePopup()
			if b.app != nil {
				b.app.quitAll() // every window, like Ctrl+Q (windows.go)
			} else {
				b.quit = true
			}
		}},
	)
	return b.withToolbarOverflow(items) // toolbar_custom.go: buttons that did not fit
}

// openSettings shows u (an about:settings URL) like Chromium: in the tab
// already showing the settings, else in the current tab if it is blank,
// else in a new tab.
func (b *Browser) openSettings(u string) {
	priv := b.curPrivate()
	var t *tab
	for i, x := range b.tabs {
		if strings.HasPrefix(x.url, "about:settings") && b.isTabPrivate(x) == priv {
			b.switchTab(i)
			t = x
			break
		}
	}
	if t == nil {
		if c := b.cur(); c != nil && isNewTabURL(c.url) && !c.loading {
			t = c
		} else {
			if priv {
				b.withPrivateTab(func() { t = b.newTab("") })
			} else {
				t = b.newTab("")
			}
			if t == nil {
				return
			}
		}
	} else if t.url == u {
		return
	}
	b.blurAddress()
	b.setAddrOptimistic(t, u)
	b.userAction(t).Navigate(u)
}

// --- geometry ---

func (b *Browser) menuButtonRect() geom.Rect { return b.toolbarItemRect(tbMenu) } // toolbar_layout.go

// popupWidth is the open popup's width (chrome px): its kind's base
// width, grown so that every row's text fits (translations run longer
// than English), at most popMaxW.
func (b *Browser) popupWidth(items []popItem) float64 {
	w := menuW
	if b.pop.kind == popupSiteInfo || b.pop.kind == popupShield || b.pop.kind == popupJS || b.pop.kind == popupUAIdentity || b.pop.kind == popupAutoplay {
		w = siteInfoW
	}
	p := b.painter(nil)
	for _, it := range items {
		w = math.Max(w, popItemNeed(p, it))
	}
	return math.Min(w, popMaxW)
}

// popItemNeed is the row width it needs to show its text whole (the
// arithmetic of paintPopItem).
func popItemNeed(p *painter, it popItem) float64 {
	switch it.kind {
	case itemAction, itemLink, itemRadio:
		hw := 0.0
		if it.sub {
			hw = 14
		}
		if it.hint != "" {
			hw += p.measure(it.hint)
		}
		return p.measure(it.label) + 48 + hw
	case itemToggle:
		return math.Max(p.measure(it.label), p.measure(it.hint)) + 90
	case itemHeader:
		if it.id == "host" {
			return 0 // elided on the left on purpose (addr_elide.go)
		}
		return p.measure(it.label) + 33
	case itemNote:
		return p.measure(it.label) + 32
	case itemSecurity:
		return p.measure(it.label) + 58
	}
	return 0
}

// popupRect returns the popup's rectangle (chrome px) and its rows.
func (b *Browser) popupRect(items []popItem) (geom.Rect, []geom.Rect) {
	if b.phoneLayout() {
		return b.phonePopupRect(items) // phone_layout.go: bottom sheet
	}
	w := math.Min(b.popupWidth(items), b.uiW()-8)
	contentH := 0.0
	for _, it := range items {
		contentH += it.height()
	}
	top := chromeH - 3
	h := contentH + popPad*2
	if avail := b.uiH() - top - 4; avail >= popItemH+popPad*2 && h > avail {
		h = avail
	}
	maxScroll := math.Max(0, contentH-(h-popPad*2))
	b.pop.scroll = clampF(b.pop.scroll, 0, maxScroll)
	var x float64
	switch b.pop.kind {
	case popupSiteInfo, popupUAIdentity, popupAutoplay:
		x = b.addressRect().Min.X
	case popupShield:
		x = b.toolbarAnchor("shield").Max.X - w // the menu button while the shield is not shown
	case popupTheme:
		x = b.toolbarAnchor("theme").Max.X - w // themebutton.go
	case popupToolbar:
		x = b.toolbarCustomX(w) // toolbar_custom.go
	case popupJS:
		x = b.toolbarAnchor("js").Max.X - w // jstier.go
	default:
		x = b.menuButtonRect().Max.X - w
	}
	x = math.Max(4, math.Min(x, b.uiW()-w-4))
	r := geom.RectXYWH(x, top, w, h)
	rows := make([]geom.Rect, len(items))
	y := r.Min.Y + popPad - b.pop.scroll
	for i, it := range items {
		rows[i] = geom.RectXYWH(r.Min.X, y, w, it.height())
		y += it.height()
	}
	return r, rows
}

// popupEnsureVisible scrolls an overflowing popup so row i stays inside it.
func (b *Browser) popupEnsureVisible(items []popItem, i int) {
	if i < 0 || i >= len(items) || b.phoneLayout() {
		return
	}
	r, rows := b.popupRect(items)
	top, bot := r.Min.Y+popPad, r.Max.Y-popPad
	if rows[i].Min.Y < top {
		b.pop.scroll -= top - rows[i].Min.Y
	} else if rows[i].Max.Y > bot {
		b.pop.scroll += rows[i].Max.Y - bot
	}
	_, _ = b.popupRect(items) // clamp scroll
}

// popupWheel scrolls an overflowing desktop popup under the pointer.
func (b *Browser) popupWheel(e platform.WheelEvent) {
	if !b.popupOpen() || b.phoneLayout() {
		return
	}
	items := b.popupItems()
	r, _ := b.popupRect(items)
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	if !r.Contains(pt) {
		return
	}
	step := e.DY
	if e.DeltaMode == platform.DeltaLine {
		step *= popItemH
	} else if step != 0 && math.Abs(step) < popItemH {
		step = math.Copysign(popItemH*2, step)
	}
	before := b.pop.scroll
	b.pop.scroll += step
	_, _ = b.popupRect(items) // clamp scroll
	if b.pop.scroll != before {
		b.pop.dirty = true
	}
}

// zoomParts returns the −, percentage and + hit rectangles of a zoom row.
func zoomParts(row geom.Rect) [3]geom.Rect {
	cy := row.Min.Y + (row.H()-26)/2
	plus := geom.RectXYWH(row.Max.X-14-30, cy, 30, 26)
	pct := geom.RectXYWH(plus.Min.X-64, cy, 64, 26)
	minus := geom.RectXYWH(pct.Min.X-30, cy, 30, 26)
	return [3]geom.Rect{minus, pct, plus}
}

func (b *Browser) zoomPercent() int {
	return b.tabZoomPercent(b.cur())
}

func (b *Browser) nextFocus(from, dir int) int {
	items := b.popupItems()
	n := len(items)
	if n == 0 {
		return -1
	}
	i := from
	for range n {
		i += dir
		if i < 0 {
			i = n - 1
		}
		if i >= n {
			i = 0
		}
		if items[i].focusable() {
			return i
		}
	}
	return -1
}

// --- input ---

// activate runs row i (sub: zoom part).
func (b *Browser) activateItem(items []popItem, i, sub int) {
	if i < 0 || i >= len(items) || !items[i].focusable() {
		return
	}
	it := items[i]
	b.pop.dirty = true
	b.dirtyCh = true
	if it.kind == itemZoom {
		switch sub {
		case 0:
			b.zoom(-1)
		case 2:
			b.zoom(1)
		default:
			b.zoom(0)
		}
		return
	}
	if it.act != nil {
		it.act()
	}
}

// popupKey handles keys for popups: Alt+F, Alt+E and F10 open the menu;
// an open popup takes every key. True if consumed.
func (b *Browser) popupKey(e platform.KeyEvent) bool {
	key := strings.ToLower(e.Key)
	if !b.popupOpen() {
		if e.Down && b.chromeShown() && (e.Mods.Alt() && !e.Mods.Ctrl() && !e.Mods.Meta() && (key == "f" || key == "e") || e.Key == "F10" && e.Mods == 0) {
			b.openPopup(popupMenu, true)
			return true
		}
		return false
	}
	if !e.Down {
		return true
	}
	if accelMods(e.Mods) && e.Key != "Control" && e.Key != "Meta" && e.Key != "Shift" {
		// browser shortcuts still work: the popup closes first
		b.closePopup()
		return false
	}
	items := b.popupItems()
	p := &b.pop
	p.dirty, b.dirtyCh = true, true
	switch e.Key {
	case "Escape":
		b.closePopup()
	case "ArrowDown", "Tab":
		if e.Key == "Tab" && e.Mods.Shift() {
			p.focus = b.nextFocus(p.focus, -1)
		} else {
			p.focus = b.nextFocus(p.focus, 1)
		}
		p.sub = 1
		b.popupEnsureVisible(items, p.focus)
	case "ArrowUp":
		p.focus = b.nextFocus(p.focus, -1)
		p.sub = 1
		b.popupEnsureVisible(items, p.focus)
	case "Home":
		p.focus = b.nextFocus(-1, 1)
		b.popupEnsureVisible(items, p.focus)
	case "End":
		p.focus = b.nextFocus(len(items), -1)
		b.popupEnsureVisible(items, p.focus)
	case "ArrowLeft", "ArrowRight":
		if p.focus >= 0 && p.focus < len(items) && items[p.focus].kind == itemZoom {
			if e.Key == "ArrowLeft" {
				p.sub = max(0, p.sub-1)
			} else {
				p.sub = min(2, p.sub+1)
			}
		}
	case "Enter", " ", "Space":
		b.activateItem(items, p.focus, p.sub)
	case "Alt", "F10":
		if e.Key == "F10" || key == "alt" {
			b.closePopup()
		}
	default:
		if e.Mods.Alt() && (key == "f" || key == "e") && p.kind == popupMenu {
			b.closePopup()
		}
	}
	return true
}

// popupMouse routes mouse events while a popup is open (or while the
// release of the press that closed one is pending). True if consumed.
func (b *Browser) popupMouse(e platform.MouseEvent) bool {
	if b.pop.eatUp && !b.popupOpen() {
		switch e.Kind {
		case platform.MouseUp:
			b.pop.eatUp = false
			b.pressBtn = ""
			return true
		case platform.MouseDown:
			b.pop.eatUp = false // stale (the release was never seen)
		}
		return false
	}
	if !b.popupOpen() {
		return false
	}
	if !b.chromeShown() || (b.pop.kind == popupSiteInfo || b.pop.kind == popupShield) && b.pop.tab != b.cur() {
		b.closePopup()
		return false
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	pt := geom.Pt(x, y)
	items := b.popupItems()
	r, rows := b.popupRect(items)
	p := &b.pop
	hit, sub := -1, 1
	clip := r.Inset(popPad, 0, popPad, 0)
	if clip.Contains(pt) {
		for i, rr := range rows {
			if rr.Contains(pt) && items[i].focusable() {
				hit = i
				if items[i].kind == itemZoom {
					sub = -1
					for j, zr := range zoomParts(rr) {
						if zr.Contains(pt) {
							sub = j
						}
					}
					if sub < 0 {
						hit = -1 // the "Zoom" label itself does nothing
						sub = 1
					}
				}
			}
		}
	}
	if hit != p.hover || hit >= 0 && sub != p.sub {
		p.hover = hit
		if hit >= 0 {
			p.sub = sub
			p.focus = -1
		}
		p.dirty, b.dirtyCh = true, true
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if !r.Contains(pt) {
			// outside: close, and keep the click from the page or the
			// button under it
			b.pop.eatUp = true
			b.closePopup()
			return true
		}
		p.press = hit
	case platform.MouseUp:
		pressed := p.press
		p.press = -1
		if e.Button == platform.ButtonLeft && hit >= 0 && hit == pressed {
			b.activateItem(items, hit, sub)
		}
	case platform.MouseLeave:
		p.hover = -1
		p.dirty = true
	}
	return true
}

// --- painting ---

// popup colours (colPopup, colPopupLine, …) are theme tokens (theme.go)

// paintPopup draws the open popup over the window buffer when it changed
// or when dirty (device px, what the rest of render repainted) overlaps
// it, and returns the device rectangle drawn.
func (b *Browser) paintPopup(dirty image.Rectangle) image.Rectangle {
	if !b.popupOpen() {
		return image.Rectangle{}
	}
	if !b.chromeShown() || (b.pop.kind == popupSiteInfo || b.pop.kind == popupShield) && b.pop.tab != b.cur() {
		b.closePopup()
		b.paintPage()
		return image.Rect(0, b.ch, b.w, b.h)
	}
	items := b.popupItems()
	r, rows := b.popupRect(items)
	dev := image.Rect(int(math.Floor((r.Min.X-6)*b.scale)), int(math.Floor((r.Min.Y-2)*b.scale)),
		int(math.Ceil((r.Max.X+6)*b.scale)), int(math.Ceil((r.Max.Y+8)*b.scale))).Intersect(image.Rect(0, 0, b.w, b.h))
	if !b.pop.dirty && !dirty.Overlaps(dev) {
		return image.Rectangle{}
	}
	// repaint what is under the popup first: its translucent shadow must
	// not accumulate, and a smaller popup must uncover the old area
	under := dev.Union(b.pop.shown)
	b.pop.dirty = false
	b.pop.shown = dev
	drawn := under
	if t := b.cur(); t != nil && t.dialog != nil {
		b.paintPage()
		b.paintDialog(t)
		drawn = drawn.Union(image.Rect(0, b.ch, b.w, b.h))
	} else if pg := under.Intersect(image.Rect(0, b.ch, b.w, b.h)); !pg.Empty() {
		drawn = drawn.Union(b.paintPageRect(pg.Sub(b.pageOrigin()))) // vtabs.go
	}
	if under.Min.Y < b.ch+int(3*b.scale)+1 {
		b.paintChrome()
		drawn = drawn.Union(image.Rect(0, 0, b.w, b.ch+int(3*b.scale)+1))
	}
	p := b.painter(b.buf)
	// soft shadow
	for i := 1.0; i <= 4; i++ {
		p.round(r.Inset(-i, -i+1.5, -i, -i-1.5), popRadius+i, colShadow)
	}
	p.round(r, popRadius, colPopup)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), popRadius, 1, colPopupLine)
	clip := r.Inset(popPad-1, 1, popPad-1, 1)
	p.c.Save()
	p.c.ClipRect(clip)
	contentH := 0.0
	for i, it := range items {
		contentH += it.height()
		row := rows[i]
		if row.Max.Y <= clip.Min.Y || row.Min.Y >= clip.Max.Y {
			continue
		}
		hl := it.focusable() && (i == b.pop.hover || i == b.pop.focus)
		b.paintPopItem(p, it, row, hl, i)
	}
	p.c.Restore()
	if !b.phoneLayout() {
		innerH := r.H() - popPad*2
		if contentH > innerH+0.5 && innerH > 16 {
			th := math.Max(24, innerH*innerH/contentH)
			ty := r.Min.Y + popPad + (innerH-th)*b.pop.scroll/(contentH-innerH)
			p.round(geom.RectXYWH(r.Max.X-5, ty, 3, th), 1.5, colIconOff)
		}
	}
	return drawn
}

func (b *Browser) paintPopItem(p *painter, it popItem, row geom.Rect, hl bool, i int) {
	lx := row.Min.X + 16
	switch it.kind {
	case itemSep:
		p.rect(geom.RectXYWH(row.Min.X, row.Min.Y+row.H()/2, row.W(), 1), colPopupLine)
	case itemAction, itemLink, itemRadio:
		if hl {
			p.rect(row, colPopHover)
		}
		if i == b.pop.focus && it.focusable() {
			p.strokeRound(row.Inset(2, 1, 2, 1), 4, 2, colFocus)
		}
		if it.kind == itemRadio && it.on {
			cx, cy := row.Max.X-24, row.Min.Y+row.H()/2
			p.line(cx-4, cy, cx-1, cy+3, 1.8, colFocus)
			p.line(cx-1, cy+3, cx+5, cy-4, 1.8, colFocus)
		}
		col := colText
		if it.kind == itemLink {
			col = colLink
		}
		if it.disabled {
			col = colIconOff
		}
		base := p.baseline(row.Min.Y, row.H())
		hw := 0.0
		if it.sub {
			// the same chevron as list menu submenus (listmenu.go)
			rx, cy := row.Max.X-16, row.Min.Y+row.H()/2
			p.line(rx-4, cy-4, rx, cy, 1.4, colIcon)
			p.line(rx, cy, rx-4, cy+4, 1.4, colIcon)
			hw = 14
		}
		if it.hint != "" {
			p.text(it.hint, row.Max.X-16-hw-p.measure(it.hint), base, 0, colTextDim)
			hw += p.measure(it.hint)
		}
		p.text(it.label, lx, base, row.W()-48-hw, col)
	case itemZoom:
		base := p.baseline(row.Min.Y, row.H())
		col := colText
		if it.disabled {
			col = colIconOff
		}
		p.text(it.label, lx, base, 0, col)
		parts := zoomParts(row)
		for j, zr := range parts {
			if (i == b.pop.hover || i == b.pop.focus) && j == b.pop.sub {
				p.round(zr, 5, colPopHover)
			}
		}
		if i == b.pop.focus {
			p.strokeRound(parts[b.pop.sub].Inset(0.5, 0.5, 0.5, 0.5), 5, 1.5, colFocus)
		}
		m, pc, pl := parts[0], parts[1], parts[2]
		p.line(m.Min.X+10, m.Min.Y+m.H()/2, m.Max.X-10, m.Min.Y+m.H()/2, 1.6, colIcon)
		p.plus(pl.Min.X+pl.W()/2, pl.Min.Y+pl.H()/2, 5, 1.6, colIcon)
		z := i18n.Format(i18n.Percent(b.zoomPercent()))
		p.text(z, pc.Min.X+(pc.W()-p.measure(z))/2, base, 0, col)
	case itemNote:
		p.text(it.label, lx, p.baseline(row.Min.Y, row.H()), row.W()-32, colTextDim)
	case itemHeader:
		label := it.label
		if it.id == "host" {
			label = elideHostLeft(p, label, row.W()-32) // addr_elide.go: the registrable domain stays visible
		}
		p.text(label, lx, p.baseline(row.Min.Y, row.H()), row.W()-32, colText)
		p.text(label, lx+0.4, p.baseline(row.Min.Y, row.H()), row.W()-32, colText) // faux bold
	case itemSecurity:
		cx, cy := lx+8, row.Min.Y+row.H()/2
		col := colIcon
		switch it.icon {
		case siteSecure:
			col = colSecure
		case siteSecureUserCA:
			col = colUserCA
		case siteInsecure:
			col = colWarn
		}
		b.paintSiteGlyph(p, it.icon, cx, cy, col)
		p.text(it.label, lx+26, p.baseline(row.Min.Y, row.H()), row.W()-58, colText)
	case itemToggle:
		if hl {
			p.rect(row, colPopHover)
		}
		col := colText
		if it.disabled {
			col = colTextDim
		}
		if it.hint == "" && b.phoneLayout() { // one line: centred, as the switch
			p.text(it.label, lx, p.baseline(row.Min.Y, row.H()), row.W()-90, col)
		} else {
			p.text(it.label, lx, row.Min.Y+17, row.W()-90, col)
			p.text(it.hint, lx, row.Min.Y+34, row.W()-90, colTextDim)
		}
		sw := geom.RectXYWH(row.Max.X-16-34, row.Min.Y+(row.H()-18)/2, 34, 18)
		track := colToggleOff
		if it.on {
			track = colFocus
		}
		if it.disabled {
			track = colToggleDisabled
		}
		p.round(sw, 9, track)
		kx := sw.Min.X + 9
		if it.on {
			kx = sw.Max.X - 9
		}
		var knob gfx.Path
		knob.Arc(kx, sw.Min.Y+9, 7, 0, 2*math.Pi, false)
		p.c.Fill(&knob, gfx.NonZero, colPopup)
		if i == b.pop.focus {
			p.strokeRound(sw.Inset(-2.5, -2.5, -2.5, -2.5), 11, 1.5, colFocus)
		}
	}
}

// paintMenuButton draws the ☰ button (three bars) at the toolbar's right.
func (b *Browser) paintMenuButton(p *painter) {
	if b.phoneLayout() {
		b.paintPhoneMenuButton(p) // phone_layout.go: ⋮
		return
	}
	r := b.menuButtonRect()
	if b.hoverBtn == "menu" || b.pop.kind == popupMenu {
		p.round(r.Inset(1, 1, 1, 1), 15, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	for _, dy := range []float64{-5, 0, 5} {
		p.line(cx-6.5, cy+dy, cx+6.5, cy+dy, 1.8, colIcon)
	}
}
