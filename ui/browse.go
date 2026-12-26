package ui

import (
	"image"
	"math"
	"strings"
	"time"

	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

// Everyday browsing features: address-bar suggestions (suggest.go), the
// bookmarks bar (bookmarkbar.go) and the bookmark editor (bmedit.go),
// list menus (listmenu.go) for bookmark folders, context menus and the
// back/forward history lists (navmenu.go), recently closed tabs
// (closedtabs.go) and the find bar (findbar.go). This file holds their
// shared state and the few hooks browser.go calls.
//
// Overlays (the suggestion dropdown, menus, the bookmark editor, the find
// bar) are painted by paintBrowse after the page and the chrome. When the
// set of overlays changes, the page and chrome under the old ones are
// repainted first.

// browseState is Browser.fx.
type browseState struct {
	inited bool
	barOn  bool   // the bookmarks bar is shown (Prefs.ShowBookmarksBar)
	unsub  func() // the prefs subscription (stopBrowse)
	// menuUnsub: the menu bar's New Regular Window watch (alwaysprivate.go)
	menuUnsub func()

	menu    *listMenu // open list menu (with its submenus)
	menuEat bool      // swallow the release of the click that closed a menu
	press   menuPress

	sugg     suggestState
	addrUndo addrUndoState // addr_edit.go: undo/redo history for the address bar
	edit     *bmEditor
	bar      barState
	drag     bmDrag

	closed []closedTab

	icons    map[string]image.Image // favicon by origin (nil value: none known)
	iconsGen uint64                 // profile favicon store generation the cache matches

	findFocus bool                // the find bar's field has the keyboard focus
	finds     map[*tab]*findState // per-tab find bar state (findbar.go)
	lastFind  string              // last search (pre-fills a new find bar)

	longSeq uint64 // back/forward long press (navmenu.go)

	dirty bool              // overlays changed: repaint (see fxDirty)
	shown []image.Rectangle // device rectangles the overlays covered last frame
}

// fxDirty asks for the overlays to be repainted at the next render.
func (b *Browser) fxDirty() {
	b.fx.dirty = true
	b.dirtyCh = true // makes the loop render
}

// initBrowse subscribes to the bookmarks bar setting (run after the
// settings are loaded).
func (b *Browser) initBrowse() {
	if b.fx.inited {
		return
	}
	b.fx.inited = true
	b.fx.menuUnsub = b.watchAppMenu() // alwaysprivate.go: macOS File › New Regular Window
	b.fx.icons = map[string]image.Image{}
	b.fx.bar.hover, b.fx.bar.press = -1, -1
	if b.prof == nil {
		return
	}
	ps := b.prof.Prefs()
	b.fx.barOn = ps.Get().ShowBookmarksBar
	b.updateChromeHeight()
	b.fx.unsub = ps.Subscribe(func(c profile.PrefsChange) {
		if c.Old.ShowBookmarksBar != c.New.ShowBookmarksBar {
			on := c.New.ShowBookmarksBar
			b.postUser(func() { b.setBarShown(on) })
		}
	})
}

// stopBrowse ends the prefs subscription of a closing window: the
// profile outlives its windows and would otherwise keep the window (and
// its tabs' pages) reachable.
func (b *Browser) stopBrowse() {
	if b.fx.unsub != nil {
		b.fx.unsub()
		b.fx.unsub = nil
	}
	if b.fx.menuUnsub != nil {
		b.fx.menuUnsub()
		b.fx.menuUnsub = nil
	}
}

// chromeUIH is the chrome height in chrome px: tabs, toolbar and the
// bookmarks bar when shown.
func (b *Browser) chromeUIH() float64 {
	h := b.toolbarBottom() + b.agentBarUIH() + b.sessionBarUIH() // agent_ui.go: the AI agent bar; sessionbar.go
	if b.fx.barOn && !b.phoneLayout() {                          // phone_layout.go: no bookmarks bar
		return h + barH
	}
	return h
}

// browseShortcut handles the features' browser shortcuts (before the
// built-in ones). True if consumed.
func (b *Browser) browseShortcut(e platform.KeyEvent) bool {
	ctrl, shift := accelMods(e.Mods), e.Mods.Shift()
	key := strings.ToLower(e.Key)
	switch {
	case ctrl && !shift && key == "f":
		b.openFindBar()
	case e.Key == "F3" && !ctrl, ctrl && key == "g":
		b.findNext(shift)
	case ctrl && shift && key == "b":
		b.toggleBookmarksBar()
	case ctrl && shift && key == "t":
		b.reopenClosedTab()
	case ctrl && !shift && key == "d":
		b.starClicked(true)
	case e.Key == "Escape" && !b.addrFocus && b.findShown():
		b.closeFindBar(true)
	default:
		return false
	}
	return true
}

// browseKey routes keys to the features' overlays and the suggestion
// dropdown, ahead of the browser shortcuts. True if consumed.
func (b *Browser) browseKey(e platform.KeyEvent) bool {
	if b.menuKey(e) {
		return true
	}
	if b.xlPopKey(e) { // translate_pop.go: Escape closes the popup
		return true
	}
	if b.fx.edit != nil {
		return b.editKey(e)
	}
	if b.permKey(e) { // permission.go: prompt bubble, screen picker
		return true
	}
	if b.pw.bubble != nil && b.pwKey(e) { // passwords.go
		return true
	}
	if b.fx.findFocus && !b.addrFocus && b.chromeShown() {
		if e.Key == "F6" && !e.Mods.Alt() && !e.Mods.Meta() {
			// let chromeFocusKey's paneCycle see findFocus still set so
			// F6 / Shift+F6 step cleanly out of the find bar
			return false
		}
		return b.findKey(e)
	}
	if !b.addrFocus {
		b.addrUndoReset()
		return false
	}
	if e.Down {
		macLineJump := addrEditGOOS == "darwin" && e.Mods.Meta() && !e.Mods.Ctrl() && !e.Mods.Alt() &&
			(e.Key == "ArrowUp" || e.Key == "ArrowDown")
		if !macLineJump && b.suggestKey(e) {
			return true
		}
		return b.addrEditKey(e) // addr_edit.go: word/Mac/Emacs editing and undo/redo
	}
	return false
}

// browseMouse routes mouse input to the overlays, the bookmarks bar and
// the back/forward buttons. True if consumed.
func (b *Browser) browseMouse(e platform.MouseEvent) bool {
	if e.Kind == platform.MouseDown && !b.addrFocus {
		b.addrUndoReset()
	}
	if b.menuMouse(e) {
		return true
	}
	if b.pkPanelMouse(e) { // passkey.go: the prompt also covers the toolbar
		return true
	}
	if b.authPanelMouse(e) { // authdialog.go: so does the sign-in prompt
		return true
	}
	if b.fx.drag.active || b.fx.drag.pending {
		if b.dragMouse(e) {
			return true
		}
	}
	if b.fx.edit != nil && b.editMouse(e) {
		return true
	}
	if b.permMouse(e) { // permission.go: prompt, picker, capture icon and bar
		return true
	}
	if b.notifMouse(e) { // notifications.go: notification toasts
		return true
	}
	if b.hangBarMouse(e) { // phone_hang.go
		return true
	}
	if b.pwMouse(e) { // passwords.go: key icon and save bubble
		return true
	}
	if b.xlPopMouse(e) { // translate_pop.go: "Translate selection" popup
		return true
	}
	if b.readerMouse(e) { // reader.go: reader view button
		return true
	}
	if b.xlChipMouse(e) { // translate.go: translate button
		return true
	}
	if b.jsBarMouse(e) { // jsinfobar.go: "This page needs JavaScript"
		return true
	}
	if b.gpuBarMouse(e) { // gpuinfobar.go: slow 3D graphics
		return true
	}
	if b.xlBarMouse(e) { // translate_bar.go: translation bar
		return true
	}
	if b.suggestMouse(e) {
		return true
	}
	if b.findMouse(e) {
		return true
	}
	if b.barMouse(e) {
		return true
	}
	if b.newTabButtonMouse(e) {
		return true
	}
	return b.navButtonMouse(e)
}

// browseWheel scrolls an open menu (true if consumed).
func (b *Browser) browseWheel(e platform.WheelEvent) bool {
	if b.menuWheel(e) {
		return true
	}
	pt := b.devPt(e.X, e.Y)
	for _, r := range b.overlayRects() {
		if r.Contains(pt) {
			return true
		}
	}
	return false
}

// overlayRects returns the chrome rectangles of the visible overlays.
func (b *Browser) overlayRects() []geom.Rect {
	var rs []geom.Rect
	if r, ok := b.suggestRect(); ok {
		rs = append(rs, r)
	}
	if r, ok := b.findBarRect(); ok {
		rs = append(rs, r)
	}
	if r, ok := b.jsBarRect(); ok { // jsinfobar.go
		rs = append(rs, r)
	}
	if r, ok := b.gpuBarRect(); ok { // gpuinfobar.go
		rs = append(rs, r)
	}
	if r, ok := b.xlBarRect(); ok { // translate_bar.go
		rs = append(rs, r)
	}
	if r, ok := b.xlPopRect(); ok { // translate_pop.go
		rs = append(rs, r)
	}
	if b.fx.edit != nil {
		rs = append(rs, b.fx.edit.rect)
	}
	rs = append(rs, b.permRects()...)  // permission.go
	rs = append(rs, b.notifRects()...) // notifications.go
	if r, ok := b.pwBubbleRect(); ok { // passwords.go
		rs = append(rs, r)
	}
	if r, ok := b.hangBarRect(); ok { // phone_hang.go
		rs = append(rs, r)
	}
	if r, ok := b.pkPanelRect(); ok { // passkey.go: passkey prompt (chrome panel)
		rs = append(rs, r)
	}
	if r, ok := b.authPanelRect(); ok { // authdialog.go: HTTP sign-in prompt
		rs = append(rs, r)
	}
	for _, m := range b.menuChain() {
		rs = append(rs, m.rect)
	}
	if r, ok := b.dragRect(); ok {
		rs = append(rs, r)
	}
	return rs
}

// paintBrowse draws the overlays when they changed or when dirty (device
// px, what render repainted) overlaps them; it returns the device
// rectangle to present. Overlays paint opaque panels, so a changed
// overlay is repainted in place; when the overlays' rectangles change,
// the page and chrome under the old ones are repainted first.
func (b *Browser) paintBrowse(dirty image.Rectangle) image.Rectangle {
	b.syncSuggest()
	if b.buf == nil {
		return image.Rectangle{}
	}
	rs := b.overlayRects()
	devs := make([]image.Rectangle, len(rs))
	var cur image.Rectangle
	for i, r := range rs {
		devs[i] = b.chromeDevRect(r.Inset(-6, -3, -6, -8))
		cur = cur.Union(devs[i])
	}
	moved := !sameRects(devs, b.fx.shown)
	if !b.fx.dirty && !moved && !dirty.Overlaps(cur) {
		return image.Rectangle{}
	}
	// overlays are translucent at their edges (shadows): what is under
	// the old and new ones comes back first, so repainting never darkens
	out := cur
	under := append(append([]image.Rectangle{}, b.fx.shown...), devs...)
	for _, r := range b.fx.shown {
		out = out.Union(r)
	}
	b.restoreUnder(under)
	b.fx.dirty = false
	b.fx.shown = devs
	if len(rs) == 0 {
		return out
	}
	p := b.painter(b.buf)
	b.paintJSBar(p)  // jsinfobar.go
	b.paintGPUBar(p) // gpuinfobar.go
	b.paintXLBar(p)  // translate_bar.go
	b.paintFindBar(p)
	b.paintSuggest(p)
	b.paintBookmarkEditor(p)
	b.paintPwBubble(p) // passwords.go
	b.paintPerm(p)     // permission.go
	b.paintNotifs(p)   // notifications.go
	b.paintHangBar(p)  // phone_hang.go
	b.paintXLPop(p)    // translate_pop.go
	b.paintMenus(p)
	b.paintDrag(p)
	b.paintPKPanel(p)   // passkey.go: on top of everything
	b.paintAuthPanel(p) // authdialog.go: likewise
	return out
}

// restoreUnder repaints the page and the chrome under the device
// rectangles rs (before overlays are painted again).
func (b *Browser) restoreUnder(rs []image.Rectangle) {
	t := b.cur()
	chrome := false
	for _, r := range rs {
		if r.Empty() {
			continue
		}
		if r.Min.Y < b.ch {
			chrome = true
		}
		if t != nil && t.dialog != nil {
			b.paintPage()
			b.paintDialog(t)
			break
		}
		if pr := r.Intersect(image.Rect(0, b.ch, b.w, b.h)); !pr.Empty() {
			b.paintPageRect(pr.Sub(b.pageOrigin())) // vtabs.go: page origin right of the side tabs
		}
	}
	if chrome && b.chromeShown() {
		b.paintChrome()
	}
	b.pop.dirty = true // the ☰ menu repaints over it
}

func sameRects(a, b []image.Rectangle) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func timeNow() time.Time { return time.Now() }

// devPt converts window device px to chrome px.
func (b *Browser) devPt(x, y int) geom.Point {
	return geom.Pt(float64(x)/b.scale, float64(y)/b.scale)
}

// absDist is the larger of |dx| and |dy|.
func absDist(x0, y0, x1, y1 int) float64 {
	return math.Max(math.Abs(float64(x1-x0)), math.Abs(float64(y1-y0)))
}

// blinkTick keeps the caret of a focused overlay field blinking (UI
// ticker).
func (b *Browser) blinkTick() {
	if b.fx.edit != nil || b.pw.bubble != nil || b.fx.findFocus && b.findShown() {
		b.fxDirty()
	}
}
