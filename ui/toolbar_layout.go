package ui

import (
	"math"
	"runtime"
	"time"

	"browser/a11y"
	"browser/internal/brand"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// Toolbar layout: one place decides where every toolbar button goes.
//
// Left to right: back, forward, reload, the address bar, then the page
// actions (bookmark star, content-blocking shield, JavaScript button and
// its "remember" pin), a small gap, and the browser buttons (the
// "Private" label of private windows, theme, AI assistant, downloads,
// ☰ menu). Every icon button takes one 32 px slot and a 30x30 hit
// target centred in it, so hover circles, focus rings and gaps match;
// edges are snapped to whole device pixels at any display scale.
//
// Some buttons are optional (toolbarOptional): the user hides them from
// the toolbar's context menu or about:settings (toolbar_custom.go). When
// the window is too narrow for the address bar to keep its minimum width
// (tbMinAddrW), visible optional buttons collapse into the ☰ menu in
// tbOverflowOrder (least used first). The JavaScript button, its pin, the
// Private label and the menu never collapse.

const (
	tbSlotW    = 32.0 // toolbar space of an icon button
	tbBtnS     = 30.0 // its hit target (square, centred in the slot)
	tbNavX     = 6.0  // left edge of the back button's slot
	tbEdge     = 5.0  // right margin after the menu button's slot
	tbAddrGap  = 4.0  // between the address bar and the first button slot
	tbGroupGap = 8.0  // between the page actions and the browser buttons
	tbTipDelay = 450 * time.Millisecond
)

// tbItem indexes the buttons right of the address bar.
type tbItem uint8

const (
	tbStar tbItem = iota
	tbShield
	tbJS
	tbPin
	tbPrivate
	tbTheme
	tbAssist
	tbDownloads
	tbMenu
	tbCount
)

// tbNames are the items' names (Browser.hoverBtn, focus.go items).
var tbNames = [tbCount]string{"star", "shield", "js", "jspin", "private", "theme", "assistant", "downloads", "menu"}

// tbOverflowOrder is the order in which buttons collapse into the menu
// when the window is narrow.
var tbOverflowOrder = [...]tbItem{tbTheme, tbAssist, tbShield, tbStar, tbDownloads}

const (
	tbPageGroup = 1<<tbStar | 1<<tbShield | 1<<tbJS | 1<<tbPin
	// tbOptionalMask: the buttons the user may hide
	tbOptionalMask = 1<<tbStar | 1<<tbShield | 1<<tbPin | 1<<tbTheme | 1<<tbAssist | 1<<tbDownloads
)

func tbItemByName(name string) (tbItem, bool) {
	for i, n := range tbNames {
		if n == name {
			return tbItem(i), true
		}
	}
	return 0, false
}

// tbLayout is the toolbar's geometry (chrome px).
type tbLayout struct {
	addr geom.Rect
	r    [tbCount]geom.Rect // empty: not in the toolbar
	vis  uint16             // items placed
	over uint16             // items collapsed into the menu for want of room
}

// tbMinAddrW is the width the address bar keeps before buttons collapse:
// 40% of the window, at least 200 and at most 480 px.
func tbMinAddrW(w float64) float64 { return math.Max(200, math.Min(480, 0.4*w)) }

// tbPresent returns the items the current state offers, before the
// user's choices and the overflow.
func (b *Browser) tbPresent() uint16 {
	p := uint16(1<<tbTheme | 1<<tbAssist | 1<<tbMenu)
	if t := b.cur(); t != nil && bookmarkable(t.url) {
		// internal pages have no star: no empty slot, no phantom tooltip
		p |= 1 << tbStar
	}
	if b.contentBlocker() != nil {
		p |= 1 << tbShield
	}
	if b.jsShown() {
		p |= 1<<tbJS | 1<<tbPin
	}
	if b.privateLabelShown() {
		p |= 1 << tbPrivate
	}
	if b.downloadsButtonWanted() {
		p |= 1 << tbDownloads
	}
	return p
}

// tbRightWidth is the toolbar width right of the address bar for the
// visible items vis (privW: the width of the Private or container label).
func tbRightWidth(vis uint16, privW float64) float64 {
	w := tbEdge + tbAddrGap
	for i := tbItem(0); i < tbCount; i++ {
		if vis&(1<<i) == 0 {
			continue
		}
		if i == tbPrivate {
			w += privW
		} else {
			w += tbSlotW
		}
	}
	if vis&tbPageGroup != 0 {
		w += tbGroupGap
	}
	return w
}

// tbAddrX is the address bar's left edge.
const tbAddrX = tbNavX + 3*tbSlotW + 8

// toolbarLayout computes the layout for the current window and state.
func (b *Browser) toolbarLayout() tbLayout {
	if b.phoneLayout() {
		return b.phoneToolbarLayout() // phone_layout.go
	}
	var L tbLayout
	w := b.uiW()
	vis := b.tbPresent() &^ (b.tb.hidden & tbOptionalMask)
	minW := tbMinAddrW(w)
	privW := b.privateLabelSpace() // private.go: a container label fits its name
	for w-tbAddrX-tbRightWidth(vis, privW) < minW {
		dropped := false
		for _, it := range tbOverflowOrder {
			if vis&(1<<it) != 0 {
				vis &^= 1 << it
				L.over |= 1 << it
				dropped = true
				break
			}
		}
		if !dropped {
			break
		}
	}
	L.vis = vis
	y := tabH + (toolH-tbBtnS)/2
	x := w - tbEdge
	place := func(it tbItem) {
		if vis&(1<<it) == 0 {
			return
		}
		x -= tbSlotW
		L.r[it] = b.tbSnap(geom.RectXYWH(x+(tbSlotW-tbBtnS)/2, y, tbBtnS, tbBtnS))
	}
	place(tbMenu)
	place(tbDownloads)
	place(tbAssist)
	place(tbTheme)
	if vis&(1<<tbPrivate) != 0 {
		x -= privW
		L.r[tbPrivate] = b.tbSnap(geom.RectXYWH(x+3, tabH+(toolH-28)/2, privW-6, 28))
	}
	if vis&tbPageGroup != 0 {
		x -= tbGroupGap
	}
	place(tbPin)
	place(tbJS)
	place(tbShield)
	place(tbStar)
	aw := math.Max(0, x-tbAddrGap-tbAddrX)
	L.addr = b.tbSnap(geom.RectXYWH(tbAddrX, tabH+6, aw, toolH-12))
	return L
}

// tbSnap moves r's edges to whole device pixels.
func (b *Browser) tbSnap(r geom.Rect) geom.Rect {
	s := b.scale
	if s <= 0 || math.IsNaN(s) || math.IsInf(s, 0) {
		return r
	}
	f := func(v float64) float64 { return math.Round(v*s) / s }
	return geom.Rect{Min: geom.Pt(f(r.Min.X), f(r.Min.Y)), Max: geom.Pt(f(r.Max.X), f(r.Max.Y))}
}

// toolbarItemRect returns the rectangle of a toolbar item ("" names and
// hidden or collapsed items: empty).
func (b *Browser) toolbarItemRect(it tbItem) geom.Rect {
	if it >= tbCount {
		return geom.Rect{}
	}
	return b.toolbarLayout().r[it]
}

// toolbarShows reports whether the named optional button has a place in
// the toolbar now (not hidden by the user, not collapsed into the menu).
// Non-optional names report true.
func (b *Browser) toolbarShows(name string) bool {
	it, ok := tbItemByName(name)
	if !ok || (1<<it)&tbOptionalMask == 0 {
		return true
	}
	L := b.toolbarLayout()
	return L.vis&(1<<it) != 0
}

// toolbarAnchor is where a popup of the named button opens: the button,
// or the menu button while it is hidden or collapsed.
func (b *Browser) toolbarAnchor(name string) geom.Rect {
	L := b.toolbarLayout()
	if it, ok := tbItemByName(name); ok && !L.r[it].Empty() {
		return L.r[it]
	}
	return L.r[tbMenu]
}

// toolbarNavRect is the back, forward or reload button.
func (b *Browser) toolbarNavRect(name string) geom.Rect {
	if b.phoneLayout() {
		return geom.Rect{} // phone_layout.go: no back/forward/reload buttons
	}
	i := 0
	switch name {
	case "back":
	case "forward":
		i = 1
	case "reload":
		i = 2
	default:
		return geom.Rect{}
	}
	x := tbNavX + float64(i)*tbSlotW + (tbSlotW-tbBtnS)/2
	return b.tbSnap(geom.RectXYWH(x, tabH+(toolH-tbBtnS)/2, tbBtnS, tbBtnS))
}

// tbIsIcon reports whether name is a round toolbar icon button (focus
// ring shape, focus.go).
func tbIsIcon(name string) bool {
	switch name {
	case "back", "forward", "reload", "assistant":
		return true
	case "private":
		return false
	}
	_, ok := tbItemByName(name)
	return ok
}

// assistButtonShown reports whether the AI assistant button is in the
// toolbar.
func (b *Browser) assistButtonShown() bool {
	return b.chromeShown() && !b.toolbarItemRect(tbAssist).Empty()
}

// starShown reports whether the bookmark star is in the toolbar (it is
// drawn only for bookmarkable pages).
func (b *Browser) starShown() bool { return !b.toolbarItemRect(tbStar).Empty() }

// paintStarButton draws the bookmark star (paintChrome).
func (b *Browser) paintStarButton(p *painter) {
	t := b.cur()
	if t == nil || !bookmarkable(t.url) || !b.starShown() {
		return
	}
	sr := b.starRect()
	on := b.isBookmarked(t)
	if b.hoverBtn == "star" {
		p.round(sr.Inset(1, 1, 1, 1), 14, colHover)
	}
	col := colIcon // an empty star is enabled, not dimmed
	if on {
		col = colFocus
	}
	p.star(sr.Min.X+sr.W()/2, sr.Min.Y+sr.H()/2, 8, on, col)
}

// --- tooltips ---

// toolbarTooltip is the tooltip of a toolbar button other than the
// JavaScript, pin and theme buttons (jsbutton.go has those), with its
// keyboard shortcut.
func (b *Browser) toolbarTooltip(name string) string {
	mac := runtime.GOOS == "darwin"
	t := b.cur()
	switch name {
	case "back":
		key := "Alt+Left"
		if mac {
			key = "⌘["
		}
		return i18n.T("toolbar_layout.back_tip", "Back ({key})", "key", key)
	case "forward":
		key := "Alt+Right"
		if mac {
			key = "⌘]"
		}
		return i18n.T("toolbar_layout.forward_tip", "Forward ({key})", "key", key)
	case "reload":
		if t != nil && (t.loading || t.hung) {
			return i18n.T("toolbar_layout.stop_tip", "Stop loading (Esc)")
		}
		return i18n.T("toolbar_layout.reload_tip", "Reload ({key})", "key", accelLabel(false, "R"))
	case "star":
		if t != nil && b.isBookmarked(t) {
			return i18n.T("toolbar_layout.edit_bookmark_tip", "Edit bookmark ({key})", "key", accelLabel(false, "D"))
		}
		return i18n.T("toolbar_layout.bookmark_tip", "Bookmark this tab ({key})", "key", accelLabel(false, "D"))
	case "shield":
		return b.shieldAX(func(_ a11y.NodeID, _, n string, _ bool, _ geom.Rect) a11y.Node { return a11y.Node{Name: n} }).Name
	case "assistant":
		return i18n.T("toolbar_layout.assistant_tip", "AI assistant ({key})", "key", assistShortcut())
	case "downloads":
		return i18n.T("toolbar_layout.downloads_tip", "Downloads")
	case "menu":
		if mac {
			return i18n.T("toolbar_layout.menu_tip_mac", "Customize and control {name}", "name", brand.Name)
		}
		return i18n.T("toolbar_layout.menu_tip", "Customize and control {name} (Alt+F)", "name", brand.Name)
	case "siteinfo":
		if b.tabSecurityKind(t) == siteSecureUserCA { // siteinfo.go
			return i18n.T("siteinfo.secure_user_ca", "Secure connection, verified by a certificate you added")
		}
		return i18n.T("toolbar_layout.siteinfo_tip", "View site information")
	}
	return ""
}

// toolbarTipReady sets the tooltip of the hovered toolbar button once
// the pointer rested on it for tbTipDelay (paintJSOverlay); false while
// none is due.
func (b *Browser) toolbarTipReady(text *string, anchor *geom.Rect) bool {
	name := b.hoverBtn
	st := &b.tb
	if name != st.tipName {
		st.tipName, st.tipSince = name, time.Now()
		if name != "" {
			time.AfterFunc(tbTipDelay+10*time.Millisecond, func() { b.post(func() { b.dirtyCh = true }) })
		}
		return false
	}
	if name == "" || b.pressBtn != "" || time.Since(st.tipSince) < tbTipDelay {
		return false
	}
	s := b.toolbarTooltip(name)
	r, ok := b.chromeItemRect(name)
	if s == "" || !ok || r.Empty() {
		return false
	}
	*text, *anchor = s, r
	return true
}
