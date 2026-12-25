package ui

import (
	"image"
	"image/color"
	"math"
	"strings"

	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The browser's own chrome on touch screens and in the phone layout
// (phone_layout.go): what the overlays drawn by the chrome need there
// beyond their mouse and keyboard handling.
//
//   - Touches on an overlay over the page (find bar, bookmark editor,
//     bubbles, infobars) belong to the chrome, not the page
//     (touchOverChrome, from touchPageAt).
//   - A tap gives no hover: the hovered toolbar button's tooltip and the
//     link URL status bubble would stay on screen after the finger lifts.
//   - The chrome's text fields (find bar, bookmark editor) are described
//     to a soft keyboard (platform.TextInputStater, Android) like the
//     address bar (mobile.go addrTextInputState), with the composition
//     drawn in the field. The find bar's keyboard opens with the bar;
//     the bookmark editor's only once its field is tapped (adding a
//     bookmark from the menu must not raise a keyboard).
//   - The system Back button closes the topmost overlay before handleBack
//     (mobile.go) goes back in the tab's history (backCloseOverlay).
//   - Menus show no keyboard shortcuts, the unfocused address bar no
//     scheme and no "www." (as Chrome on Android), the tab switcher has
//     "Close all tabs".

// touchOverChrome reports whether a touch at window device px x, y lands
// on a chrome overlay drawn over the page.
func (b *Browser) touchOverChrome(x, y float64) bool {
	if b.fx.edit != nil {
		return true // a tap outside the bookmark editor closes it (editMouse), as a click does
	}
	pt := geom.Pt(x/b.scale, y/b.scale)
	for _, r := range b.overlayRects() { // browse.go
		if r.Contains(pt) {
			return true
		}
	}
	return false
}

// touchUnhover forgets the hover a tap's synthetic mouse move left on the
// chrome (no tooltip, no hover highlight stays after the finger lifts).
func (b *Browser) touchUnhover() {
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	if f := b.curFind(); f != nil && f.hover != "" {
		f.hover = ""
		b.fxDirty()
	}
	if e := b.fx.edit; e != nil && e.hover != "" {
		e.hover = ""
		b.fxDirty()
	}
}

// pageStatus is the status bubble text for the page's status s (the URL
// of the hovered link): none on a touch screen, where a tap's
// compatibility mouse events would leave it on screen.
func (b *Browser) pageStatus(s string) string {
	if b.tch.on {
		return ""
	}
	return s
}

// phoneAddrPre is the part of an unfocused address before the
// registrable domain (addr_elide.go splitAddrHost) as the phone layout
// shows it: no http or https scheme and no "www." (the site icon tells
// whether the connection is secure); other subdomains stay.
func phoneAddrPre(pre string) string {
	switch {
	case strings.HasPrefix(pre, "https://"):
		pre = pre[len("https://"):]
	case strings.HasPrefix(pre, "http://"):
		pre = pre[len("http://"):]
	default:
		return pre
	}
	return strings.TrimPrefix(pre, "www.")
}

// phoneMenuEntries are list menu entries without keyboard shortcut hints
// (other hints, such as a host, stay).
func phoneMenuEntries(entries []menuEntry) []menuEntry {
	var out []menuEntry
	for i, e := range entries {
		if !isShortcutHint(e.hint) {
			continue
		}
		if out == nil {
			out = append([]menuEntry(nil), entries...)
		}
		out[i].hint = ""
	}
	if out == nil {
		return entries
	}
	return out
}

// isShortcutHint reports whether a menu hint is a keyboard shortcut
// (Ctrl+R, Alt+←, ⌘S, Ctrl+Shift+I, F12, Esc).
func isShortcutHint(h string) bool {
	if h == "" {
		return false
	}
	if strings.ContainsAny(h, "⌘⌥⇧⌃") {
		return true
	}
	for _, m := range []string{i18n.T("common.key_ctrl", "Ctrl") + "+", "Ctrl+", "Alt+", "Shift+"} {
		if strings.HasPrefix(h, m) {
			return true
		}
	}
	if h == "Esc" || h == "Delete" || h == "Del" {
		return true
	}
	if len(h) >= 2 && len(h) <= 3 && h[0] == 'F' && strings.Trim(h[1:], "0123456789") == "" {
		return true
	}
	return false
}

// --- the system Back button ---

// backCloseOverlay closes the topmost overlay that handleBack (mobile.go)
// does not know: bubbles, the bookmark editor, the save dialog, the
// element picker, page dialogs and print preview, the find bar and the
// unresponsive-page bar (phone_hang.go). The ☰ sheet, fullscreen and the
// focused address bar are left to handleBack. Overlays whose Escape key
// does the right thing get an Escape. True if it closed one.
func (b *Browser) backCloseOverlay() bool {
	t := b.cur()
	esc := func() {
		b.handleKey(platform.KeyEvent{Key: "Escape", Code: "Escape", Down: true})
		b.handleKey(platform.KeyEvent{Key: "Escape", Code: "Escape"})
	}
	switch {
	case b.popupOpen() || b.fullscreen || b.addrFocus:
		return false
	case b.tabOverlayOpen() || b.epickLive() || b.dl.save != nil || b.xl.pop != nil:
		esc()
	case b.dl.open:
		b.closeDownloadsBubble()
	case b.fx.edit != nil:
		b.closeEditor(!b.fx.edit.dialog) // as Escape: the bubble keeps what it added
	case b.pw.bubble != nil:
		b.pwCloseBubble() // "Not now": the offer stays behind the key icon
	case b.perm.capMenu != nil:
		b.perm.capMenu = nil
		b.fxDirty()
	case t != nil && (t.dialog != nil || t.print != nil):
		esc() // cancels the dialog, closes print preview
	case b.as != nil && b.as.open && b.phoneLayout(): // the assistant's full-width sheet
		b.toggleAssistant()
	case b.findShown():
		b.closeFindBar(true)
	case b.hangBarShown(): // phone_hang.go
		b.hangWait()
	default:
		return false
	}
	b.dirtyCh = true
	return true
}

// --- soft keyboards for the chrome's text fields ---

// chromeIME is the chrome text field described to the soft keyboard
// (phoneUI.ime).
type chromeIME struct {
	f     *textField // the focused field (nil: none)
	armed bool       // its keyboard may show (opened so, or tapped)
	sent  bool
	last  platform.TextInputState
}

// chromeField is a focused chrome text field.
type chromeField struct {
	f      *textField
	r      geom.Rect // its text area (chrome px), as painted
	kind   platform.TextInputKind
	action platform.TextInputAction
	auto   bool // the keyboard opens with the focus (else after a tap on the field)
}

// focusedChromeField returns the chrome text field with the keyboard
// focus, if any.
func (b *Browser) focusedChromeField() (chromeField, bool) {
	if b.addrFocus || !b.chromeShown() || b.fx.menu != nil || b.popupOpen() || b.tabSwitcherOpen() {
		return chromeField{}, false
	}
	if e := b.fx.edit; e != nil {
		nr, ur, _ := e.rows()
		if e.focus == 1 && !ur.Empty() {
			return chromeField{f: &e.url, r: ur.Inset(8, 2, 8, 2), kind: platform.TextInputURL, action: platform.ActionDone}, true
		}
		return chromeField{f: &e.name, r: nr.Inset(8, 2, 8, 2), kind: platform.TextInputText, action: platform.ActionDone}, true
	}
	if b.fx.findFocus && b.findShown() {
		f := b.curFind()
		r, _ := b.findBarRect()
		return chromeField{f: &f.field, r: b.findLayout(r).field.Inset(2, 0, 2, 0), kind: platform.TextInputSearch, action: platform.ActionSearch, auto: true}, true
	}
	return chromeField{}, false
}

// chromeIMESync follows the chrome field focus after each event
// (Browser.handle): a field that gains the focus is described to the
// keyboard (once armed), one that loses it hands the keyboard back to
// the page or closes it. Only for windows with soft keyboards.
func (b *Browser) chromeIMESync(ev platform.Event) {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return
	}
	st := &b.ph.ime
	cf, ok := b.focusedChromeField()
	if !ok {
		if st.f != nil {
			st.f.pre = ""
			*st = chromeIME{}
			b.updateTextInputRect() // the page's field, or none: the keyboard closes
		}
		return
	}
	if cf.f != st.f {
		if st.f != nil {
			st.f.pre = ""
		}
		*st = chromeIME{f: cf.f, armed: cf.auto}
	}
	if te, ok := ev.(platform.TouchEvent); ok && te.Phase == platform.TouchEnd && te.Changed >= 0 && te.Changed < len(te.Points) {
		p := te.Points[te.Changed]
		if cf.r.Inset(-10, -10, -10, -10).Contains(geom.Pt(p.X/b.scale, p.Y/b.scale)) {
			st.armed = true // a tap on the field
		}
	}
	if st.armed {
		b.updateTextInputRect() // chromeFieldInput
	}
}

// chromeFieldInput describes the focused chrome field to a soft keyboard
// (updateTextInputRect); false when there is none (or its keyboard is
// not armed yet).
func (b *Browser) chromeFieldInput() bool {
	ts, ok := b.textInput.(platform.TextInputStater)
	if !ok {
		return false
	}
	st := &b.ph.ime
	cf, ok := b.focusedChromeField()
	if !ok || cf.f != st.f || !st.armed {
		return false
	}
	s := b.chromeFieldState(cf)
	if st.sent && s == st.last {
		return true
	}
	st.last, st.sent = s, true
	ts.SetTextInputState(s)
	return true
}

// chromeFieldState is the TextInputState of field cf: its text, the
// selection, the composition at the caret (UTF-16 offsets) and the
// caret rectangle (window device px).
func (b *Browser) chromeFieldState(cf chromeField) platform.TextInputState {
	f := cf.f
	c := min(f.caret, len(f.r))
	u16 := func(rs []rune) int { return utf16Len(string(rs)) }
	cx := cf.r.Min.X - f.scroll + b.painter(nil).measure(string(f.shown()[:c])+f.pre)
	cx = math.Max(cf.r.Min.X, math.Min(cx, cf.r.Max.X))
	st := platform.TextInputState{
		Kind:       cf.kind,
		Action:     cf.action,
		NoLearning: b.curPrivate() || f.secret,
		Rect:       image.Rect(int(cx*b.scale), int(cf.r.Min.Y*b.scale), int(cx*b.scale)+1, int(math.Ceil(cf.r.Max.Y*b.scale))),
		CompStart:  -1,
		CompEnd:    -1,
	}
	if f.pre != "" {
		cu, pu := u16(f.r[:c]), utf16Len(f.pre)
		st.Text = string(f.r[:c]) + f.pre + string(f.r[c:])
		st.SelStart, st.SelEnd = cu+pu, cu+pu
		st.CompStart, st.CompEnd = cu, cu+pu
	} else {
		s0, s1 := f.sel()
		st.Text = string(f.r)
		st.SelStart, st.SelEnd = u16(f.r[:s0]), u16(f.r[:s1])
	}
	if len(st.Text) > platform.MaxTextInputText {
		st.Text = "" // a huge field: no surrounding text, offsets still right
		st.TextStart = st.SelStart
	}
	return st
}

// chromeFieldComposition shows a soft keyboard's composition in the
// focused chrome field (the committed text arrives as a KeyEvent, which
// the field's key handler inserts). The find bar searches for the text
// with the composition as it is typed. True if consumed.
func (b *Browser) chromeFieldComposition(e platform.CompositionEvent) bool {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return false
	}
	cf, ok := b.focusedChromeField()
	if !ok {
		return false
	}
	f := cf.f
	switch e.Kind {
	case platform.CompositionStart, platform.CompositionUpdate:
		if len(e.Text) > 1024 {
			return true
		}
		if s0, s1 := f.sel(); s0 != s1 && e.Text != "" {
			// typing replaces the selection
			r := append(append([]rune{}, f.r[:s0]...), f.r[s1:]...)
			f.r, f.caret, f.anchor = r, s0, s0
		}
		f.pre = e.Text
	default:
		f.pre = ""
	}
	f.blink = timeNow()
	if fs := b.curFind(); fs != nil && f == &fs.field && f.pre != "" {
		if t := b.cur(); t != nil {
			c := min(f.caret, len(f.r))
			if q := string(f.r[:c]) + f.pre + string(f.r[c:]); q != fs.query {
				fs.query = q
				fs.res = engine.FindResult{Query: q}
				t.page.Find(q, engine.FindOptions{})
			}
		}
	}
	b.fxDirty()
	b.updateTextInputRect()
	return true
}

// chromeFieldTextEdit applies a soft keyboard's direct edit to the
// focused chrome field (offsets: UTF-16 units of the field's text, as
// chromeFieldState reports them): setSelection, setComposingRegion (the
// region becomes the composition, as in the address bar: the next update
// replaces it, the commit puts it back) and deleteSurroundingText (the
// keyboard's Backspace; the find bar searches again). True if consumed.
func (b *Browser) chromeFieldTextEdit(e platform.TextEditEvent) bool {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return false
	}
	cf, ok := b.focusedChromeField()
	if !ok {
		return false
	}
	f := cf.f
	f.caret, f.anchor = max(0, min(f.caret, len(f.r))), max(0, min(f.anchor, len(f.r)))
	at := func(u int) int { return addrRuneAt(f.r, u) }
	switch e.Kind {
	case platform.TextEditSelect:
		f.pre = ""
		f.anchor, f.caret = at(e.Start), at(e.End)
	case platform.TextEditComposeRegion:
		s, t := at(e.Start), at(e.End)
		if s > t {
			s, t = t, s
		}
		if s == t || f.pre != "" {
			return true
		}
		f.pre = string(f.r[s:t])
		f.r = append(append([]rune{}, f.r[:s]...), f.r[t:]...)
		f.anchor, f.caret = s, s
	case platform.TextEditDelete:
		f.pre = ""
		s0, s1 := f.sel()
		end := at(addrUTF16(f.r[:s1]) + max(0, min(e.After, 2*len(f.r))))
		start := at(max(0, addrUTF16(f.r[:s0])-max(0, e.Before)))
		if start == s0 && end == s1 {
			return true
		}
		f.r = append(append(append([]rune{}, f.r[:start]...), f.r[s0:s1]...), f.r[end:]...)
		f.anchor, f.caret = start, start+(s1-s0)
		if fs, t := b.curFind(), b.cur(); fs != nil && t != nil && f == &fs.field {
			b.runFind(t, fs, false, false)
		}
	default:
		return true // Next/Previous: the fields' keys are Done and Search
	}
	f.blink = timeNow()
	b.fxDirty()
	b.updateTextInputRect()
	return true
}

// phoneFindLayout is findLayout for the phone layout: touch-sized
// buttons (findbar.go).
func phoneFindLayout(r geom.Rect) findParts {
	var fp findParts
	s := phBtnS
	y := r.Min.Y + (r.H()-s)/2
	fp.close = geom.RectXYWH(r.Max.X-phEdge-s, y, s, s)
	fp.next = geom.RectXYWH(fp.close.Min.X-s, y, s, s)
	fp.prev = geom.RectXYWH(fp.next.Min.X-s, y, s, s)
	fp.count = geom.RectXYWH(fp.prev.Min.X-72, r.Min.Y+8, 62, r.H()-16)
	fp.field = geom.RectXYWH(r.Min.X+phAddrX+8, r.Min.Y+8, math.Max(0, fp.count.Min.X-r.Min.X-phAddrX-8), r.H()-16)
	return fp
}

// --- tab switcher: ⋮ menu, Close all tabs ---

const swMenuW = 240.0

type swMenuRow struct {
	kind  int
	label string
	rect  geom.Rect
}

// swMenuLayout returns the switcher's ⋮ button and its menu rows (empty
// while the menu is closed).
func (b *Browser) swMenuLayout() (btn geom.Rect, rows []swMenuRow) {
	L := b.swLayout()
	btn = geom.RectXYWH(L.done.Min.X-phBtnS, L.done.Min.Y, phBtnS, phBtnS)
	if !b.ph.sw.menu {
		return btn, nil
	}
	w := math.Min(swMenuW, b.uiW()-8)
	x := b.uiW() - 4 - w
	y := swHeadH - 4 + popPad
	add := func(kind int, label string) {
		rows = append(rows, swMenuRow{kind: kind, label: label, rect: geom.RectXYWH(x, y, w, phRowH)})
		y += phRowH
	}
	if b.canOpenPrivateTabs() {
		add(swPlusPriv, i18n.T("phone_layout.new_private_tab", "New private tab"))
	}
	if b.hasPrivateTabs() {
		add(swClosePrivate, i18n.T("tabswitcher.close_private", "Close private tabs"))
	}
	add(swCloseAll, i18n.T("tabswitcher.close_all", "Close all tabs"))
	return btn, rows
}

// swMenuRects returns the switcher's ⋮ button and its "Close all tabs"
// row (tests).
func (b *Browser) swMenuRects() (btn, row geom.Rect) {
	btn, rows := b.swMenuLayout()
	for _, r := range rows {
		if r.kind == swCloseAll {
			return btn, r.rect
		}
	}
	return btn, geom.Rect{}
}

// swMenuHit returns the ⋮ button or the menu row at pt.
func (b *Browser) swMenuHit(pt geom.Point) (swHit, bool) {
	btn, rows := b.swMenuLayout()
	for _, r := range rows {
		if r.rect.Contains(pt) {
			return swHit{kind: r.kind}, true
		}
	}
	if btn.Contains(pt) {
		return swHit{kind: swMenu}, true
	}
	return swHit{}, false
}

// swPaintMenu draws the ⋮ button and, when open, its menu.
func (b *Browser) swPaintMenu(p *painter) {
	btn, rows := b.swMenuLayout()
	cx, cy := btn.Min.X+btn.W()/2, btn.Min.Y+btn.H()/2
	if b.ph.sw.menu {
		p.round(btn.Inset(4, 4, 4, 4), 20, colHover)
	}
	for _, dy := range []float64{-6, 0, 6} {
		p.round(geom.RectXYWH(cx-2, cy+dy-2, 4, 4), 2, colIcon)
	}
	if len(rows) == 0 {
		return
	}
	first, last := rows[0].rect, rows[len(rows)-1].rect
	box := geom.Rect{Min: geom.Pt(first.Min.X, first.Min.Y-popPad), Max: geom.Pt(last.Max.X, last.Max.Y+popPad)}
	for i := 1.0; i <= 4; i++ {
		p.round(box.Inset(-i, -i+1.5, -i, -i-1.5), popRadius+i, colShadow)
	}
	p.round(box, popRadius, colPopup)
	p.strokeRound(box.Inset(0.5, 0.5, 0.5, 0.5), popRadius, 1, colPopupLine)
	for _, r := range rows {
		p.text(r.label, r.rect.Min.X+16, p.baseline(r.rect.Min.Y, r.rect.H()), r.rect.W()-32, colText)
	}
}

// swCloseAll closes every tab of the window from the switcher (the last
// one is replaced by a new tab page, swCloseTab) and shows that page. A
// page that asks before closing stops it there (its dialog shows).
func (b *Browser) swCloseAll() {
	sw := &b.ph.sw
	sw.menu = false
	for _, t := range append([]*tab(nil), b.tabs...) {
		if !sw.open {
			return // a page asks before closing (beforeunload)
		}
		b.swCloseTab(t)
	}
	b.closeTabSwitcher()
}

// pagePlaceholder paints tab t's tab switcher snapshot (framemem.go
// snapTab: the top of its last frame, downscaled) over the page area
// (window device px) while t has no frame, in the phone layout: after
// the tab switcher closes, or on a switch to a tab, its page may take a
// while to paint again (a busy page), and the area would otherwise stay
// blank, or keep the switcher's pixels. False when there is no snapshot.
func (b *Browser) pagePlaceholder(t *tab, area image.Rectangle) bool {
	if !b.phoneLayout() || b.buf == nil || area.Empty() {
		return false
	}
	t.mu.Lock()
	snap := t.snap
	t.mu.Unlock()
	if snap == nil || snap.Rect.Empty() {
		return false
	}
	fill(b.buf, area, color.RGBA(colPageBg))
	sr := snap.Rect
	w := float64(area.Dx()) / b.scale
	h := w * float64(sr.Dy()) / float64(sr.Dx())
	dst := geom.RectXYWH(float64(area.Min.X)/b.scale, float64(area.Min.Y)/b.scale, w, h)
	p := b.painter(b.buf)
	p.c.Save()
	p.c.ClipRect(geom.RectXYWH(dst.Min.X, dst.Min.Y, w, float64(area.Dy())/b.scale))
	p.c.DrawImage(snap, geom.RectXYWH(float64(sr.Min.X), float64(sr.Min.Y), float64(sr.Dx()), float64(sr.Dy())), dst, true)
	p.c.Restore()
	return true
}

// assistPageDevW is the width the page area gives up to the assistant
// panel (device px): none in the phone layout, where the panel is a
// full-width sheet over the page (assistant_panel.go assistW) and the
// page keeps its size underneath.
func (b *Browser) assistPageDevW() int {
	if b.phoneLayout() {
		return 0
	}
	return b.assistDevW()
}
