package ui

import (
	"fmt"
	"strings"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// Keyboard navigation of the chrome, as in Chromium:
//
//   - F6 / Shift+F6 (Ctrl+F6 too) cycle the panes, in Chromium's order:
//     the address bar, the bookmarks bar (when shown), the infobars (when
//     shown), the page content and the AI assistant panel (when open).
//   - Alt+Shift+T focuses the toolbar (its first enabled button).
//   - Tab / Shift+Tab walk the chrome items in order: the tab strip (one
//     stop, the focused tab), back, forward, reload/stop, site
//     information, address bar, bookmark star, menu, then the bookmarks
//     bar (one stop); Tab from the last item enters the page, Shift+Tab
//     from the tab strip too.
//   - Left/Right move within the toolbar (over the address bar, which
//     only Tab enters, as Chromium's roving toolbar focus), the tab strip
//     (tabs, new tab, tab search), the bookmarks bar and an infobar's
//     buttons; Home/End jump to the ends.
//   - The infobars (session restore, "This page needs JavaScript") follow
//     the bookmarks bar in Tab order, one stop per button.
//   - Enter/Space activate the focused button (select the focused tab).
//   - Escape returns focus to the page.
//
// Disabled buttons are skipped. The keyboard-focused item gets a focus
// ring (focus-visible semantics: a mouse press clears it). The address
// bar keeps its own focus state (Browser.addrFocus); chromeAcc.kfocus is
// the focused chrome button, "" when the address bar or the page has
// focus.

// chromeAcc is the keyboard focus and accessibility state of the chrome
// (focus.go, a11y.go).
type chromeAcc struct {
	kfocus string // focused chrome item ("back", "tab3", "newtab", ...)
	ax     *chromeAX
}

// toolbarItems returns the enabled toolbar items in Tab order.
func (b *Browser) toolbarItems() []string {
	if !b.chromeShown() {
		return nil
	}
	t := b.cur()
	var out []string
	if t != nil && t.back {
		out = append(out, "back")
	}
	if t != nil && t.fwd {
		out = append(out, "forward")
	}
	if t != nil {
		out = append(out, "reload")
	}
	if b.siteIconShown() {
		out = append(out, "siteinfo")
	}
	out = append(out, "addr")
	if b.readerShown() {
		out = append(out, "reader") // reader.go
	}
	if b.xlChipShown() {
		out = append(out, "xlchip") // translate.go
	}
	if t != nil && bookmarkable(t.url) && b.starShown() {
		out = append(out, "star")
	}
	if b.shieldShown() {
		out = append(out, "shield") // shield.go
	}
	if b.chromeShown() { // jsbutton.go
		if v := b.jsViewOf(t); b.jsShown() && v.usable {
			out = append(out, "js")
			if v.pinEnabled() && b.toolbarShows("jspin") {
				out = append(out, "jspin")
			}
		}
		if b.toolbarShows("theme") {
			out = append(out, "theme")
		}
	}
	if b.assistButtonShown() {
		out = append(out, "assistant") // assistant_panel.go
	}
	if b.downloadsButtonShown() {
		out = append(out, "downloads") // downloads.go
	}
	out = append(out, "menu")
	return out
}

// tabStripItems returns the tab strip items in arrow order.
func (b *Browser) tabStripItems() []string {
	if !b.chromeShown() {
		return nil
	}
	if b.vtabsOn() {
		return b.vtFocusItems() // vtabs.go
	}
	L := b.layoutStrip()
	out := make([]string, 0, len(b.tabs)+2)
	for i, r := range L.tabs {
		if !r.Empty() { // tabs of a collapsed group are hidden
			out = append(out, fmt.Sprintf("tab%d", i))
		}
	}
	return append(out, "newtab", "tabsearch")
}

// barItems returns the bookmarks bar items in arrow order (none when
// the bar is hidden).
func (b *Browser) barItems() []string {
	if !b.barShown() {
		return nil
	}
	b.layoutBar(b.painter(nil))
	st := &b.fx.bar
	out := make([]string, 0, len(st.items)+2)
	for i := range st.items {
		out = append(out, "bm"+itoa(i))
	}
	if !st.chevron.Empty() {
		out = append(out, "bmchev")
	}
	if !st.other.Empty() {
		out = append(out, "bmother")
	}
	return out
}

func isBarItem(name string) bool { return strings.HasPrefix(name, "bm") }

// infobarItems returns the buttons of the shown infobars in Tab order:
// the session bar (sessionbar.go), then the JavaScript bar
// (jsinfobar.go).
func (b *Browser) infobarItems() []string {
	var out []string
	if b.sessionBarShown() && b.chromeShown() {
		out = append(out, "sessbarbtn")
		if b.sbar.kind == sessionBarProfileInUse {
			out = append(out, "sessbarbtn2") // profilelocked.go
		}
		out = append(out, "sessbarclose")
	}
	if b.jsBarShown() {
		out = append(out, "jsbaralways")
		if _, once := b.jsBarLabels(); once != "" {
			out = append(out, "jsbaronce")
		}
		out = append(out, "jsbarclose")
	}
	out = append(out, b.gpuBarItems()...) // gpuinfobar.go
	return append(out, b.xlBarItems()...) // translate_bar.go
}

// isInfobarItem reports whether name is an infobar button.
func isInfobarItem(name string) bool {
	return strings.HasPrefix(name, "sessbar") || strings.HasPrefix(name, "jsbar") || isGPUBarItem(name) || isXLBarItem(name)
}

// isStripItem reports whether name is a tab strip item.
func isStripItem(name string) bool {
	return strings.HasPrefix(name, "tab") && name != "tabstrip" || name == "newtab"
}

// focusedItem is the chrome item with keyboard focus ("addr" for the
// address bar, "" when the page has focus).
func (b *Browser) focusedItem() string {
	if b.addrFocus {
		return "addr"
	}
	return b.acc.kfocus
}

// itemValid reports whether name still names an existing, enabled item.
func (b *Browser) itemValid(name string) bool {
	for _, s := range b.tabStripItems() {
		if s == name {
			return true
		}
	}
	for _, s := range b.toolbarItems() {
		if s == name {
			return true
		}
	}
	for _, s := range b.barItems() {
		if s == name {
			return true
		}
	}
	for _, s := range b.infobarItems() {
		if s == name {
			return true
		}
	}
	return false
}

// setChromeFocus moves keyboard focus to a chrome item ("" = the page).
func (b *Browser) setChromeFocus(name string) {
	if b.fx.findFocus {
		b.fx.findFocus = false
		if f := b.curFind(); f != nil {
			f.focus = ""
		}
		b.fxDirty()
	}
	switch name {
	case "addr":
		b.acc.kfocus = ""
		if !b.addrFocus {
			b.focusAddress()
		}
	case "", "page":
		b.acc.kfocus = ""
		if b.addrFocus {
			b.blurAddress()
		}
	default:
		if b.addrFocus {
			b.blurAddress()
		}
		b.acc.kfocus = name
	}
	b.dirtyCh = true
}

// focusPage gives the keyboard to the page. With dir != 0 the focus
// enters the page as by Tab (1) or Shift+Tab (-1) from the chrome: the
// key is forwarded so the page focuses its first (last) focusable
// element when nothing in it has focus yet.
func (b *Browser) focusPage(dir int) {
	b.setChromeFocus("")
	t := b.cur()
	if t == nil || dir == 0 || t.dialog != nil {
		return
	}
	var m platform.Mods
	if dir < 0 {
		m = platform.ModShift
	}
	t.page.SendInput(platform.KeyEvent{Key: "Tab", Code: "Tab", Mods: m, Down: true})
	t.page.SendInput(platform.KeyEvent{Key: "Tab", Code: "Tab", Mods: m})
}

// tabStops is the Tab order: the tab strip (one stop) then the toolbar.
func (b *Browser) tabStops() []string {
	stops := []string{}
	if b.chromeShown() && len(b.tabs) > 0 {
		stops = append(stops, "tabstrip")
	}
	stops = append(stops, b.toolbarItems()...)
	if len(b.barItems()) > 0 {
		stops = append(stops, "barstrip")
	}
	return append(stops, b.infobarItems()...)
}

// tabStripStop returns the item the tab strip stop lands on: the
// focused strip item if any, else the active tab.
func (b *Browser) tabStripStop() string {
	if f := b.acc.kfocus; isStripItem(f) {
		return f
	}
	return fmt.Sprintf("tab%d", b.active)
}

// tabMove moves focus one Tab stop forward (dir 1) or back (-1).
func (b *Browser) tabMove(dir int) {
	stops := b.tabStops()
	cur := b.focusedItem()
	if isStripItem(cur) {
		cur = "tabstrip"
	}
	if isBarItem(cur) {
		cur = "barstrip"
	}
	i := -1
	for j, s := range stops {
		if s == cur {
			i = j
		}
	}
	if i < 0 {
		// focus is in the page (or on a vanished item)
		if dir > 0 && len(stops) > 0 {
			i = -1
		} else {
			i = len(stops)
		}
	}
	i += dir
	if i < 0 || i >= len(stops) {
		b.focusPage(dir)
		return
	}
	next := stops[i]
	switch next {
	case "tabstrip":
		next = fmt.Sprintf("tab%d", b.active)
	case "barstrip":
		next = b.barItems()[0]
	}
	b.setChromeFocus(next)
}

// arrowMove moves focus within the focused item's group (toolbar or tab
// strip): dir ±1, or ±2 for Home/End.
func (b *Browser) arrowMove(dir int) {
	cur := b.acc.kfocus
	group := b.toolbarItems()
	if isStripItem(cur) {
		group = b.tabStripItems()
	}
	if isBarItem(cur) {
		group = b.barItems()
	}
	switch {
	case strings.HasPrefix(cur, "sessbar"), strings.HasPrefix(cur, "jsbar"), isGPUBarItem(cur), isXLBarItem(cur):
		group = group[:0:0]
		for _, s := range b.infobarItems() {
			if s[:5] == cur[:5] { // the same bar
				group = append(group, s)
			}
		}
	case !isStripItem(cur) && !isBarItem(cur):
		// the toolbar: arrows step over the address bar (a text field
		// would keep them as caret moves)
		group = group[:0:0]
		for _, s := range b.toolbarItems() {
			if s != "addr" {
				group = append(group, s)
			}
		}
	}
	i := -1
	for j, s := range group {
		if s == cur {
			i = j
		}
	}
	if i < 0 || len(group) == 0 {
		return
	}
	switch dir {
	case 2:
		i = len(group) - 1
	case -2:
		i = 0
	default:
		i = (i + dir + len(group)) % len(group)
	}
	b.setChromeFocus(group[i])
}

// activateChrome runs a chrome item as a click would.
func (b *Browser) activateChrome(name string) {
	t := b.cur()
	switch {
	case name == "back" && t != nil:
		b.userAction(t).Back()
	case name == "forward" && t != nil:
		b.userAction(t).Forward()
	case name == "reload" && t != nil:
		if b.stopHung(t) {
			break
		}
		if t.loading {
			b.userAction(t).Stop()
		} else {
			b.userAction(t).Reload()
		}
	case name == "star":
		b.starClicked(true) // bmedit.go: like a click (opens the editor; never deletes)
	case name == "reader":
		b.toggleReader() // reader.go
	case name == "xlchip":
		b.xlChipClick() // translate.go
	case name == "menu":
		b.openPopup(popupMenu, true)
	case name == "siteinfo":
		b.openPopup(popupSiteInfo, true)
	case name == "shield":
		b.openPopup(popupShield, true)
	case name == "theme":
		b.openPopup(popupTheme, true) // themebutton.go
	case name == "js" || name == "jspin":
		b.jsActivate(name) // jsbutton.go
	case name == "downloads":
		b.toggleDownloadsBubble() // downloads.go
	case name == "assistant":
		b.toggleAssistant() // assistant_panel.go
	case name == "newtab":
		b.acc.kfocus = ""
		b.stripClick(name) // new tab, address bar focused
	case name == "tabsearch":
		b.stripClick(name)
	case name == "winmin", name == "winmax", name == "winclose":
		b.stripClick(name)
	case name == "addr":
		b.setChromeFocus("addr")
	case name == "bmchev":
		st := &b.fx.bar
		b.openMenu(b.bookmarkEntries(st.over), st.chevron, false, true)
	case name == "bmother":
		b.openMenu(b.folderEntries(profile.OtherFolderID), b.fx.bar.other, false, true)
	case isBarItem(name):
		if i, ok := hitIndex(name, "bm"); ok && i >= 0 && i < len(b.fx.bar.items) {
			it := b.fx.bar.items[i]
			if it.bm.Folder {
				entries := b.folderEntries(it.bm.ID)
				if len(entries) == 0 {
					entries = []menuEntry{{label: i18n.T("focus.empty", "(empty)"), disabled: true}}
				}
				b.openMenu(entries, it.rect, false, true)
			} else {
				b.openBookmark(it.bm.ID, false)
			}
		}
	case strings.HasPrefix(name, "agent"):
		b.agentChromeAction(name) // agent_ui.go
	case strings.HasPrefix(name, "sessbar"):
		b.sessionBarAction(name) // sessionbar.go
	case strings.HasPrefix(name, "jsbar"):
		b.jsBarAction(strings.TrimPrefix(name, "jsbar")) // jsinfobar.go
	case isGPUBarItem(name):
		b.gpuBarAction(strings.TrimPrefix(name, "gpubar")) // gpuinfobar.go
	case isXLBarItem(name):
		b.xlBarAction(strings.TrimPrefix(name, "xlbar")) // translate_bar.go
	case strings.HasPrefix(name, "xlpop"):
		b.xlPopAction(strings.TrimPrefix(name, "xlpop")) // translate_pop.go
	case strings.HasPrefix(name, "tabgroup"):
		b.vtActivate(name) // vtabs.go: a group header of the side list
	case strings.HasPrefix(name, "close"):
		if _, ok := hitIndex(name, "close"); ok {
			b.stripClick(name)
			if b.acc.kfocus != "" && !b.itemValid(b.acc.kfocus) {
				b.acc.kfocus = fmt.Sprintf("tab%d", b.active)
			}
		}
	case strings.HasPrefix(name, "tab"):
		if i, ok := hitIndex(name, "tab"); ok {
			b.switchTab(i)
		}
	}
	b.dirtyCh = true
}

// chromeFocusKey handles keyboard navigation of the chrome; true if the
// key was consumed (key-ups of keys the chrome handled included).
func (b *Browser) chromeFocusKey(e platform.KeyEvent) bool {
	if b.addrFocus {
		b.acc.kfocus = ""
	}
	if b.acc.kfocus != "" && !b.itemValid(b.acc.kfocus) {
		// the item vanished (disabled, tab closed, chrome hidden)
		items := b.toolbarItems()
		switch {
		case isStripItem(b.acc.kfocus) && b.chromeShown() && len(b.tabs) > 0:
			b.acc.kfocus = fmt.Sprintf("tab%d", b.active)
		case len(items) > 0 && items[0] != "addr":
			// a toolbar button became disabled: its neighbour takes over
			b.acc.kfocus = items[0]
		default:
			b.acc.kfocus = ""
		}
		b.dirtyCh = true
	}
	mods := e.Mods
	plain := !mods.Ctrl() && !mods.Alt() && !mods.Meta()
	switch {
	case e.Key == "F6" && !mods.Alt() && !mods.Meta():
		if e.Down {
			b.paneCycle(mods.Shift())
		}
		return true
	case mods.Alt() && mods.Shift() && !mods.Ctrl() && strings.EqualFold(e.Key, "t"):
		if e.Down && b.chromeShown() {
			items := b.toolbarItems()
			if len(items) > 0 {
				b.setChromeFocus(items[0])
			}
		}
		return true
	}
	focus := b.focusedItem()
	if focus == "" {
		return false // the page has the keyboard
	}
	if focus == "addr" {
		// the address bar edits text; only Tab leaves it
		if e.Key == "Tab" && plain {
			if e.Down {
				if mods.Shift() {
					b.tabMove(-1)
				} else {
					b.tabMove(1)
				}
			}
			return true
		}
		return false
	}
	// a chrome button has the keyboard: every key stays in the chrome
	if !e.Down {
		return true
	}
	if b.vtabsFocusKey(e, focus) { // vtabs.go: Up/Down, group headers, Delete
		return true
	}
	switch {
	case e.Key == "Tab" && plain:
		if mods.Shift() {
			b.tabMove(-1)
		} else {
			b.tabMove(1)
		}
	case e.Key == "ArrowLeft" && plain:
		b.arrowMove(-1)
	case e.Key == "ArrowRight" && plain:
		b.arrowMove(1)
	case e.Key == "Home" && plain:
		b.arrowMove(-2)
	case e.Key == "End" && plain:
		b.arrowMove(2)
	case (e.Key == "Enter" || e.Key == " " || e.Code == "Space") && plain:
		b.activateChrome(focus)
	case (e.Key == "ContextMenu" || e.Key == "F10" && mods.Shift()) && b.toolbarCtxKey(focus):
		// toolbar_custom.go: show/hide toolbar buttons
	case e.Key == "Escape":
		b.focusPage(0)
	default:
		// browser shortcuts still work; nothing reaches the page
		b.shortcut(e)
	}
	return true
}

// paneCycle implements F6: address bar -> bookmarks bar (when shown) ->
// infobars -> permission / downloads bubble (when shown) -> page ->
// AI assistant panel -> address bar; Shift+F6 goes the other way.
func (b *Browser) paneCycle(back bool) {
	if !b.chromeShown() {
		b.focusPage(0)
		return
	}
	// Chromium's pane order: the toolbar's address bar, the bookmarks
	// bar, the infobars, open chrome bubbles (permission / downloads),
	// the page (then the side panel)
	panes := []string{"addr"}
	if bar := b.barItems(); len(bar) > 0 {
		panes = append(panes, bar[0])
	}
	infobar := -1
	if ib := b.infobarItems(); len(ib) > 0 {
		infobar = len(panes)
		panes = append(panes, ib[0])
	}
	permPane := -1
	if b.perm.bubble != nil {
		permPane = len(panes)
		panes = append(panes, "permbubble")
	}
	dlPane := -1
	if b.dl.open {
		dlPane = len(panes)
		panes = append(panes, "dlbubble")
	}
	pageIdx := len(panes)
	panes = append(panes, "")
	findPane := -1
	if b.findShown() {
		findPane = len(panes)
		panes = append(panes, "findbar")
	}
	if b.as != nil && b.as.open && b.assistW() > 0 {
		panes = append(panes, "assistpane") // assistant_a11y.go: the AI assistant panel
	}
	cur := b.focusedItem()
	i := pageIdx
	switch {
	case b.as != nil && b.as.focus && b.as.open:
		i = len(panes) - 1
		b.as.focus = false
		b.as.dirty = true
	case b.fx.findFocus && findPane >= 0:
		i = findPane
		b.fx.findFocus = false
		if f := b.curFind(); f != nil {
			f.focus = ""
		}
		b.fxDirty()
	case b.perm.bubble != nil && b.perm.bubble.focused && permPane >= 0:
		i = permPane
		b.perm.bubble.focused = false
		b.fxDirty()
	case b.dl.open && b.dl.focus != "" && dlPane >= 0:
		i = dlPane
		b.dl.focus = ""
		b.dl.dirty = true
	case isBarItem(cur):
		i = 1
	case isInfobarItem(cur) && infobar >= 0:
		i = infobar
	case cur != "":
		i = 0 // anywhere in the toolbar or tab strip
	}
	if back {
		i = (i + len(panes) - 1) % len(panes)
	} else {
		i = (i + 1) % len(panes)
	}
	switch panes[i] {
	case "assistpane":
		b.focusAssistPane()
	case "findbar":
		b.setChromeFocus("")
		if f := b.curFind(); f != nil && f.open {
			b.fx.findFocus = true
			f.focus = ""
			f.field.selectAll()
			f.field.blink = timeNow()
			b.fxDirty()
		}
	case "permbubble":
		b.setChromeFocus("")
		if bb := b.perm.bubble; bb != nil {
			bb.focused = true
			if bb.focus == "" {
				bb.focus = "block"
			}
			b.fxDirty()
		}
	case "dlbubble":
		b.setChromeFocus("")
		b.dlFocusFirst()
	case "":
		b.focusPage(0)
	default:
		b.setChromeFocus(panes[i])
	}
}

// chromeFocusMouse drops the keyboard focus ring on a mouse press.
func (b *Browser) chromeFocusMouse(e platform.MouseEvent) {
	if e.Kind == platform.MouseDown && b.acc.kfocus != "" {
		b.acc.kfocus = ""
		b.dirtyCh = true
	}
}

// chromeItemRect returns the chrome px rectangle of an item.
func (b *Browser) chromeItemRect(name string) (geom.Rect, bool) {
	switch name {
	case "back", "forward", "reload":
		return b.buttonRect(name), true
	case "addr":
		return b.addressRect(), true
	case "star":
		return b.starRect(), true
	case "reader":
		return b.readerRect(), b.readerShown() // reader.go
	case "xlchip":
		return b.xlChipRect(), b.xlChipShown() // translate.go
	case "menu":
		return b.menuButtonRect(), true
	case "siteinfo":
		return b.siteIconRect(), true
	case "shield":
		return b.shieldRect(), true
	case "js", "jspin", "theme":
		return b.jsButtonRect(name), name == "theme" || b.jsShown()
	case "downloads":
		return b.downloadsButtonRect(), b.downloadsButtonShown()
	case "assistant":
		return b.assistButtonRect(), b.assistButtonShown()
	case "sessbarbtn", "sessbarclose", "sessbarbtn2":
		if !b.sessionBarShown() {
			return geom.Rect{}, false
		}
		if name == "sessbarbtn2" {
			return b.sessionBarSecond(b.painter(nil)), b.sbar.kind == sessionBarProfileInUse // profilelocked.go
		}
		btn, cls := b.sessionBarButtons(b.painter(nil)) // sessionbar.go
		if name == "sessbarbtn" {
			return btn, true
		}
		return cls, true
	}
	if isInfobarItem(name) {
		return geom.Rect{}, false // jsinfobar.go draws its own ring (it is an overlay)
	}
	if isBarItem(name) {
		st := &b.fx.bar
		switch name {
		case "bmchev":
			return st.chevron, !st.chevron.Empty()
		case "bmother":
			return st.other, !st.other.Empty()
		}
		if i, ok := hitIndex(name, "bm"); ok && i >= 0 && i < len(st.items) {
			return st.items[i].rect, true
		}
		return geom.Rect{}, false
	}
	if b.vtabsOn() && isStripItem(name) {
		return geom.Rect{}, false // vtabs_paint.go: the side list draws its focus ring
	}
	L := b.layoutStrip()
	switch name {
	case "newtab":
		return L.plus, true
	case "tabsearch":
		return L.search, true
	}
	if i, ok := hitIndex(name, "close"); ok && i >= 0 && i < len(L.tabs) && !L.tabs[i].Empty() {
		return tabCloseRect(L.tabs[i]).Inset(-3, -3, -3, -3), true
	}
	if i, ok := hitIndex(name, "tab"); ok && i >= 0 && i < len(L.tabs) && !L.tabs[i].Empty() {
		return L.tabs[i], true
	}
	return geom.Rect{}, false
}

// paintFocusRing draws the keyboard focus ring around the focused
// chrome button (the address bar draws its own).
func (b *Browser) paintFocusRing(p *painter) {
	name := b.acc.kfocus
	if name == "" || b.addrFocus || !b.itemValid(name) {
		return
	}
	r, ok := b.chromeItemRect(name)
	if !ok || r.Empty() {
		return
	}
	rad := 8.0
	switch {
	case strings.HasPrefix(name, "sessbar"):
		// outside the button: a ring inside would vanish on its accent fill
		paintOuterFocusRing(p, r)
		return
	case strings.HasPrefix(name, "tab"):
		rad = 7
	case tbIsIcon(name): // toolbar_layout.go: round icon buttons
		r = r.Inset(1, 1, 1, 1)
		rad = r.H() / 2
	}
	p.strokeRound(r.Inset(1, 1, 1, 1), rad, 2, colFocus)
}

// paintOuterFocusRing draws a focus ring just outside button r (buttons
// filled with the accent colour: the infobars').
func paintOuterFocusRing(p *painter, r geom.Rect) {
	p.strokeRound(r.Inset(-3, -3, -3, -3), 7, 2, colFocus)
}
