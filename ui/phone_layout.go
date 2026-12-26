package ui

import (
	"math"
	"strconv"

	"browser/internal/androidenv"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/internal/iosenv"
	"browser/platform"
)

// Phone layout: on a phone-sized touch screen (Android, or any window
// implementing platform.TouchEventer whose screen's smallest side is
// under phMaxSW dp) the chrome follows mobile Chrome and Firefox:
//
//   - one toolbar row phToolH tall: the address bar (site icon, URL), the
//     JavaScript button, a tab-count button that opens the full-screen
//     tab switcher (tabswitcher.go) and the ⋮ menu; no tab strip, no
//     back/forward/reload buttons (the system Back button goes back,
//     ui/mobile.go; Forward and Reload are in the menu), no bookmarks
//     bar or vertical tabs;
//   - popups (☰ menu, site information, shield, …) open as a bottom
//     sheet with rows at least phRowH tall, list menus (context menus)
//     get phRowH rows, and the address bar suggestions are full-width
//     rows of phSuggRowH;
//   - a new tab at start-up does not focus the address bar (no soft
//     keyboard at launch); "+" and New tab do.
//
// Chrome px are dp on Android (the UI scale is the display density), so
// the sizes below are the Material touch sizes. Desktop and tablet
// layouts are untouched: every hook elsewhere is gated by phoneLayout().

const (
	phMaxSW     = 600.0 // smallest screen side (dp) below which a touch screen is a phone
	phToolH     = 56.0  // toolbar height
	phBtnS      = 48.0  // toolbar button (touch target, square)
	phEdge      = 4.0   // right margin after the menu button
	phAddrX     = 8.0   // address bar's left edge
	phAddrGap   = 4.0   // between the address bar and the first button
	phAddrH     = 48.0  // address bar height (touch target)
	phRowH      = 48.0  // popup and list menu rows
	phSuggRowH  = 52.0  // address bar suggestions
	phMenuW     = 360.0 // list menus (context menus): at least this wide when room
	phFontSize  = 15.0  // chrome text size (desktop: 13)
	phSheetCols = 3     // most columns of a bottom sheet that does not fit (landscape)
)

// phoneUI is the phone layout state of a window (Browser.ph).
type phoneUI struct {
	on      bool // the phone layout is in use (phoneSync)
	touch   bool // the window is a touch screen (decided once)
	touchOK bool // touch was decided
	sw      tabSwitcher
	ime     chromeIME // phone_chrome.go: the chrome text field the soft keyboard edits
	sv      saveIME   // phone_savefield.go: the file dialog's path field
	// hangWait: the tab whose unresponsive-page bar the user dismissed
	// with Wait (phone_hang.go)
	hangWait *tab
}

// phoneLayout reports whether the window uses the phone layout.
func (b *Browser) phoneLayout() bool { return b.ph.on }

// phoneSync decides whether the phone layout applies to the current
// window and screen size (updateChromeHeight calls it, so a rotation or
// a resize re-decides it before the chrome height is computed). The
// screen's smallest side is used when the window knows its monitor, so a
// tablet whose window shrinks for the soft keyboard stays a tablet.
func (b *Browser) phoneSync() {
	if !b.ph.touchOK && b.win != nil {
		_, te := b.win.(platform.TouchEventer)
		b.ph.touch = te || androidenv.Active() || iosenv.Active()
		b.ph.touchOK = true
	}
	on := false
	if b.ph.touch && b.win != nil && b.scale > 0 {
		var w, h int
		if s, ok := b.win.(platform.ScreenInfoer); ok {
			if si, ok := s.ScreenInfo(); ok && !si.Monitor.Empty() {
				w, h = si.Monitor.Dx(), si.Monitor.Dy()
			}
		}
		if w <= 0 || h <= 0 {
			w, h = b.win.Size()
		}
		sw := float64(min(w, h)) / b.scale
		on = w > 0 && h > 0 && sw < phMaxSW
	}
	if on != b.ph.on {
		b.ph.on = on
		if !on {
			b.closeTabSwitcher()
		}
		b.syncSecureWindow()
		b.dirtyCh, b.dirtyPg = true, true
	}
}

// uiFontSize is the chrome text size.
func (b *Browser) uiFontSize() float64 {
	if b.ph.on {
		return phFontSize
	}
	return 13
}

// toolbarBand is the toolbar's top and height (chrome px).
func (b *Browser) toolbarBand() (top, h float64) {
	if b.ph.on {
		return 0, phToolH
	}
	return tabH, toolH
}

// toolbarBottom is the bottom of the tab strip and toolbar (chrome px),
// where the bookmarks bar and the infobars start.
func (b *Browser) toolbarBottom() float64 {
	if b.ph.on {
		return phToolH
	}
	return chromeH
}

// navButtons are the back, forward and reload buttons the toolbar shows.
func (b *Browser) navButtons() []string {
	if b.ph.on {
		return nil
	}
	return []string{"back", "forward", "reload"}
}

// phoneRects is the phone toolbar's geometry (chrome px; an empty rect:
// not shown).
type phoneRects struct {
	addr, js, tabs, menu geom.Rect
}

func (b *Browser) phoneToolbarRects() phoneRects {
	var R phoneRects
	w := b.uiW()
	y := (phToolH - phBtnS) / 2
	x := w - phEdge
	next := func() geom.Rect {
		x -= phBtnS
		return b.tbSnap(geom.RectXYWH(x, y, phBtnS, phBtnS))
	}
	R.menu = next()
	R.tabs = next()
	if b.jsShown() {
		R.js = next()
	}
	aw := math.Max(0, x-phAddrGap-phAddrX)
	R.addr = b.tbSnap(geom.RectXYWH(phAddrX, (phToolH-phAddrH)/2, aw, phAddrH))
	return R
}

// phoneToolbarLayout is toolbarLayout for the phone layout: the items
// other code asks for by tbItem (menu, JavaScript) and the address bar.
func (b *Browser) phoneToolbarLayout() tbLayout {
	R := b.phoneToolbarRects()
	var L tbLayout
	L.addr = R.addr
	L.r[tbMenu] = R.menu
	L.vis = 1 << tbMenu
	if !R.js.Empty() {
		L.r[tbJS] = R.js
		L.vis |= 1 << tbJS
	}
	return L
}

// phoneTabsRect is the tab-count button.
func (b *Browser) phoneTabsRect() geom.Rect { return b.phoneToolbarRects().tabs }

// phoneButtonAt is buttonAt for the phone toolbar (chrome px).
func (b *Browser) phoneButtonAt(pt geom.Point) string {
	if !b.chromeShown() || pt.Y < 0 || pt.Y >= phToolH {
		return ""
	}
	R := b.phoneToolbarRects()
	switch {
	case R.tabs.Contains(pt):
		return "tabs"
	case R.menu.Contains(pt):
		return "menu"
	}
	if n := b.jsButtonAt(pt); n != "" {
		return n
	}
	if b.siteIconShown() && b.siteIconRect().Contains(pt) {
		return "siteinfo"
	}
	return ""
}

// paintPhoneButtons draws the tab-count button (paintChrome).
func (b *Browser) paintPhoneButtons(p *painter) {
	if !b.ph.on {
		return
	}
	r := b.phoneTabsRect()
	if r.Empty() {
		return
	}
	if b.pressBtn == "tabs" {
		p.round(r.Inset(4, 4, 4, 4), 20, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	box := geom.RectXYWH(cx-10, cy-10, 20, 20)
	col := colIcon
	if b.curPrivate() {
		col = colFocus
	}
	p.strokeRound(box, 4, 2, col)
	n := len(b.tabs)
	label := strconv.Itoa(n)
	if n > 99 {
		label = ":)"
	}
	old := p.size
	p.size = 12
	if n > 9 {
		p.size = 10
	}
	tw := p.measure(label)
	p.text(label, cx-tw/2, p.baseline(box.Min.Y, box.H()), 0, col)
	p.text(label, cx-tw/2+0.4, p.baseline(box.Min.Y, box.H()), 0, col) // faux bold
	p.size = old
	if b.curPrivate() {
		// small private badge at the top-right corner of the tab-count box
		p.round(geom.RectXYWH(cx+4, cy-14, 10, 10), 5, colFocus)
		p.round(geom.RectXYWH(cx+6, cy-10, 6, 1.5), 0.75, colOnAccent)
		p.round(geom.RectXYWH(cx+7, cy-12.5, 4, 2.5), 1, colOnAccent)
	}
}

// paintPhoneMenuButton draws the ⋮ menu button.
func (b *Browser) paintPhoneMenuButton(p *painter) {
	r := b.menuButtonRect()
	if r.Empty() {
		return
	}
	if b.pop.kind == popupMenu {
		p.round(r.Inset(4, 4, 4, 4), 20, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	for _, dy := range []float64{-6, 0, 6} {
		p.round(geom.RectXYWH(cx-2, cy+dy-2, 4, 4), 2, colIcon)
	}
}

// --- popups as bottom sheets ---

// phonePopItemH is a popup row's height in the phone layout: rows are at
// least rowH tall (phRowH, less in a sheet that would not fit).
func phonePopItemH(it popItem, rowH float64) float64 {
	h := it.height()
	if it.kind != itemSep && h < rowH {
		h = rowH
	}
	return h
}

// phMinSheetRowH is the shortest bottom sheet row, for a sheet that does
// not fit even in columns (a phone in landscape).
const phMinSheetRowH = 36.0

// phonePopupRect is popupRect for the phone layout: a bottom sheet the
// window's width, split into columns when it is taller than the space
// under the toolbar (landscape: as many as fit at 240 px each, at most
// phSheetCols), with shorter rows when even that does not fit.
func (b *Browser) phonePopupRect(items []popItem) (geom.Rect, []geom.Rect) {
	W, H := b.uiW(), b.uiH()
	top := float64(b.ch)/b.scale + 4
	avail := math.Max(phRowH, H-top-4)
	total := func(rowH float64) float64 {
		t := 0.0
		for _, it := range items {
			t += phonePopItemH(it, rowH)
		}
		return t
	}
	cols := 1
	if need := total(phRowH) + 2*popPad; need > avail {
		cols = max(1, min(phSheetCols, int(math.Ceil(need/avail)), int(W/240)))
	}
	// split points: a column ends once it holds its share of the height
	colOf := make([]int, len(items))
	split := func(rowH float64) (colH []float64, maxH float64) {
		colH = make([]float64, cols)
		all := total(rowH)
		acc, c := 0.0, 0
		for i, it := range items {
			h := phonePopItemH(it, rowH)
			if c < cols-1 && acc > 0 && acc+h/2 > all*float64(c+1)/float64(cols) {
				c++
			}
			colOf[i] = c
			colH[c] += h
			acc += h
		}
		for _, h := range colH {
			maxH = math.Max(maxH, h)
		}
		return colH, maxH
	}
	rowH := phRowH
	_, maxH := split(rowH)
	for maxH+2*popPad > avail && rowH > phMinSheetRowH {
		rowH = math.Max(phMinSheetRowH, rowH-4)
		_, maxH = split(rowH)
	}
	h := maxH + 2*popPad
	w := math.Max(0, W-8)
	y := math.Max(top, H-h-4)
	r := geom.RectXYWH(4, y, w, h)
	colW := w / float64(cols)
	rows := make([]geom.Rect, len(items))
	ys := make([]float64, cols)
	for i := range ys {
		ys[i] = r.Min.Y + popPad
	}
	for i, it := range items {
		c := colOf[i]
		ih := phonePopItemH(it, rowH)
		rows[i] = geom.RectXYWH(r.Min.X+float64(c)*colW, ys[c], colW, ih)
		ys[c] += ih
	}
	return r, rows
}

// phoneMenuItems are the ☰ (⋮) menu's rows in the phone layout.
func (b *Browser) phoneMenuItems() []popItem {
	t := b.cur()
	act := func(f func()) func() {
		return func() {
			b.closePopup()
			f()
		}
	}
	var items []popItem
	fwd := popItem{kind: itemAction, id: "forward", label: i18n.T("phone_layout.forward", "Forward"), disabled: t == nil || !t.fwd, act: act(func() {
		if t := b.cur(); t != nil {
			b.userAction(t).Forward()
		}
	})}
	reload := popItem{kind: itemAction, id: "reload", label: i18n.T("phone_layout.reload", "Reload"), disabled: t == nil, act: act(func() {
		t := b.cur()
		if t == nil || b.stopHung(t) {
			return
		}
		if t.loading {
			b.userAction(t).Stop()
		} else {
			b.userAction(t).Reload()
		}
	})}
	if t != nil && (t.loading || t.hung) {
		reload.label = i18n.T("phone_layout.stop", "Stop")
	}
	items = append(items, fwd, reload)
	if t != nil && bookmarkable(t.url) && b.bookmarks() != nil {
		label := i18n.T("phone_layout.add_bookmark", "Add bookmark")
		if b.isBookmarked(t) {
			label = i18n.T("phone_layout.edit_bookmark", "Edit bookmark")
		}
		items = append(items, popItem{kind: itemAction, id: "star", label: label, act: act(func() { b.starClicked(false) })})
	}
	items = append(items, popItem{kind: itemSep},
		popItem{kind: itemAction, id: "newtab", label: i18n.T("phone_layout.new_tab", "New tab"), act: act(func() { b.openNewTab() })},
	)
	if b.canOpenPrivateTabs() {
		items = append(items, popItem{kind: itemAction, id: "newprivate", label: i18n.T("phone_layout.new_private_tab", "New private tab"), act: act(func() { b.openNewPrivateTab() })})
	} else if b.canOpenWindows() && !singleWindowPlatform() && !b.privateWindow() && !b.cfg.Private {
		items = append(items, popItem{kind: itemAction, id: "newprivate", label: i18n.T("phone_layout.new_private_tab", "New private tab"), act: act(func() { b.openPrivateWindow() })})
	}
	items = append(items, popItem{kind: itemSep},
		popItem{kind: itemAction, id: "bookmarks", label: i18n.T("phone_layout.bookmarks", "Bookmarks"), act: act(func() { b.openInternal("about:bookmarks") })},
		popItem{kind: itemAction, id: "history", label: i18n.T("phone_layout.history", "History"), act: act(func() { b.openInternal("about:history") })},
		popItem{kind: itemAction, id: "downloads", label: i18n.T("phone_layout.downloads", "Downloads"), act: act(func() {
			if menuDownloads != nil {
				menuDownloads(b)
			} else {
				b.openInternal("about:downloads")
			}
		})},
		popItem{kind: itemSep},
	)
	if t != nil && platform.CanShare() && webURL(t.url) != "" {
		title, u := t.title, t.url
		items = append(items, popItem{kind: itemAction, id: "share", label: i18n.T("phone_layout.share", "Share…"), act: act(func() {
			go platform.ShareText(title, u) // the shell's share sheet; bounded by the platform
		})})
	}
	items = append(items, popItem{kind: itemAction, id: "find", label: i18n.T("phone_layout.find", "Find in page"), disabled: t == nil, act: act(func() {
		if menuFind != nil {
			menuFind(b)
		} else {
			b.openFindBar()
		}
	})})
	if phoneDesktopSite != nil && t != nil {
		on := phoneDesktopSite(b, t)
		items = append(items, popItem{kind: itemToggle, id: "desktopsite", label: i18n.T("phone_layout.desktop_site", "Desktop site"), on: on, act: func() {
			if t := b.cur(); t != nil && phoneSetDesktopSite != nil {
				phoneSetDesktopSite(b, t, !on)
			}
			b.closePopup()
		}})
	}
	items = append(items, popItem{kind: itemSep},
		popItem{kind: itemAction, id: "settings", label: i18n.T("common.settings", "Settings"), act: act(func() { b.openSettings("about:settings") })},
	)
	return items
}

// Desktop site hooks: the mobile user agent and viewport flag of a tab
// (set by the code that owns them; the menu row is shown only when both
// are set). phoneDesktopSite reports whether t asks for the desktop
// site; phoneSetDesktopSite changes it (and reloads).
var (
	phoneDesktopSite    func(b *Browser, t *tab) bool
	phoneSetDesktopSite func(b *Browser, t *tab, on bool)
)

// --- list menus, suggestions ---

// lmEntryH is a list menu row's height (touch: the phone layout).
func lmEntryH(e menuEntry, touch bool) float64 {
	if touch && !e.sep {
		return phRowH
	}
	return e.height()
}

// suggRowHeight is the height of an address bar suggestion row.
func (b *Browser) suggRowHeight() float64 {
	if b.ph.on {
		return phSuggRowH
	}
	return suggRowH
}

// phoneSuggestRect is the suggestion list in the phone layout: full
// width under the toolbar, n rows. The window shrinks while the soft
// keyboard is up, so rows past its bottom are simply not visible.
func (b *Browser) phoneSuggestRect(n int) geom.Rect {
	return geom.RectXYWH(0, float64(b.ch)/b.scale, b.uiW(), float64(n)*phSuggRowH+2*lmPad)
}

// phoneBack runs the system Back button for the overlays handleBack
// (mobile.go) does not know: the tab switcher, list menus (context
// menus), bubbles, page dialogs and the find bar. True if it closed one.
func (b *Browser) phoneBack() bool {
	switch {
	case b.touchBack(): // touchsel.go: a picker sheet, the touch selection
	case b.ph.sw.open && b.ph.sw.menu:
		b.ph.sw.menu, b.ph.sw.dirty = false, true // tabswitcher.go: its ⋮ menu
	case b.ph.sw.open:
		b.closeTabSwitcher()
	case b.fx.menu != nil:
		b.closeMenus()
	default:
		if !b.backCloseOverlay() { // phone_chrome.go: bubbles, dialogs, find bar
			return false
		}
	}
	b.dirtyCh = true
	return true
}

// singleWindowPlatform reports whether the platform has one window per
// application (Android, iOS): no new-window menu items, no second window
// (windows.go newApp). A variable for tests.
var singleWindowPlatform = func() bool { return androidenv.Active() || iosenv.Active() }

// windowsPossible reports whether new-window items belong in menus at
// all (they are shown disabled while the window limit is reached).
func (b *Browser) windowsPossible() bool { return !singleWindowPlatform() }

// phoneStartFocus reports whether a blank tab at start-up focuses the
// address bar: not on phones, where that would raise the soft keyboard
// over the new tab page at every launch.
func (b *Browser) phoneStartFocus() bool { return !b.ph.on }
