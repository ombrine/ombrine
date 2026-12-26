package ui

import (
	"image"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Fullscreen, IME, PRIMARY selection, window icon and bookmarks.

// ---------------------------------------------------------------------------
// Fullscreen

// toggleFullscreen implements F11.
func (b *Browser) toggleFullscreen() {
	b.setFullscreen(!b.fullscreen)
}

// setFullscreen asks the window to enter or leave fullscreen. Windows
// without platform.Fullscreener get an in-window fullscreen (the chrome
// is hidden). The state is applied by syncFullscreen when the backend
// reports it (ResizeEvent), with a delayed re-check for backends whose
// size does not change.
func (b *Browser) setFullscreen(on bool) {
	fs, ok := b.win.(platform.Fullscreener)
	if !ok {
		b.applyFullscreen(on)
		return
	}
	if err := fs.SetFullscreen(on); err != nil {
		b.applyFullscreen(on)
		return
	}
	time.AfterFunc(400*time.Millisecond, func() { b.post(b.syncFullscreen) })
}

// syncFullscreen reads the window's fullscreen state (after a resize).
func (b *Browser) syncFullscreen() {
	if fs, ok := b.win.(platform.Fullscreener); ok {
		b.applyFullscreen(fs.IsFullscreen())
	}
}

// applyFullscreen hides or shows the chrome and keeps the pages'
// document.fullscreenElement in sync.
func (b *Browser) applyFullscreen(on bool) {
	if on == b.fullscreen {
		return
	}
	b.fullscreen = on
	if on {
		b.startFullscreenNotice()
		// the chrome is hidden: its find bar, menus and bubbles must
		// not keep taking keys
		b.fx.findFocus = false
		b.closeEditor(false)
		b.closeMenus()
	} else {
		b.fsNoticeUntil = time.Time{}
	}
	b.updateChromeHeight()
	if t := b.cur(); t != nil && on {
		t.page.SetFullscreenState(true)
	}
	if !on {
		for _, t := range b.tabs {
			t.page.SetFullscreenState(false)
		}
	}
	b.resizePage()
}

// pageFullscreen handles element.requestFullscreen() / exitFullscreen()
// of tab t; origin is the origin of the fullscreen document. The notice
// names that origin, never t.url: the address bar may show the URL of a
// pending navigation while the previous document is still on screen.
func (b *Browser) pageFullscreen(t *tab, on bool, origin string) {
	if b.cur() != t {
		if on {
			t.page.SetFullscreenState(false) // background tabs cannot go fullscreen
		}
		return
	}
	if on {
		b.fsNoticeHost = noticeHost(origin)
	}
	if on == b.fullscreen {
		if on {
			t.page.SetFullscreenState(true)
			b.startFullscreenNotice() // the page now controls the whole screen
		}
		return
	}
	b.setFullscreen(on)
}

// Fullscreen notice: every time the window enters fullscreen (F11 or a
// page's requestFullscreen) a bubble at the top says how to leave it, for
// fsNoticeDuration, so a page cannot pass itself off as the browser
// chrome or the desktop unnoticed. For a page it names the page's host.
var fsNoticeDuration = 3500 * time.Millisecond

func (b *Browser) startFullscreenNotice() {
	b.fsNoticeText = i18n.T("features.fs_notice", "Press Esc to exit full screen")
	if h := b.fsNoticeHost; h != "" {
		// Left-elide long hostnames so both the registrable domain and the
		// "Press Esc to exit full screen" instruction remain visible.
		if p := b.painter(nil); p != nil {
			maxW := b.uiW() - 56
			suffix := i18n.T("features.fs_notice_site", "{site} is now full screen. Press Esc to exit full screen", "site", "")
			avail := maxW - p.measure(suffix)
			if avail < 60 {
				avail = 60
			}
			h = elideHostLeft(p, h, avail)
		}
		b.fsNoticeText = i18n.T("features.fs_notice_site", "{site} is now full screen. Press Esc to exit full screen", "site", h)
	}
	b.fsNoticeHost = ""
	b.fsNoticeUntil = time.Now().Add(fsNoticeDuration)
	b.dirtyPg = true
	time.AfterFunc(fsNoticeDuration+20*time.Millisecond, func() { b.post(b.tickFullscreenNotice) })
}

// fullscreenNoticeShown reports whether the notice is on screen.
func (b *Browser) fullscreenNoticeShown() bool {
	return b.fullscreen && !b.fsNoticeUntil.IsZero() && time.Now().Before(b.fsNoticeUntil)
}

// tickFullscreenNotice removes an expired notice (repaints the page).
func (b *Browser) tickFullscreenNotice() {
	if !b.fsNoticeUntil.IsZero() && !time.Now().Before(b.fsNoticeUntil) {
		b.fsNoticeUntil = time.Time{}
		b.dirtyPg = true
	}
}

// fullscreenNoticeRect is the bubble in chrome px.
func (b *Browser) fullscreenNoticeRect(p *painter) geom.Rect {
	w := math.Min(p.measure(b.fsNoticeText)+40, b.uiW()-16)
	return geom.RectXYWH((b.uiW()-w)/2, 24, w, 40)
}

// paintFullscreenNotice draws the notice over the page and returns the
// window rectangle to present (empty when not shown).
func (b *Browser) paintFullscreenNotice() image.Rectangle {
	if !b.fullscreenNoticeShown() || b.buf == nil {
		return image.Rectangle{}
	}
	p := b.painter(b.buf)
	r := b.fullscreenNoticeRect(p)
	p.round(r, 8, colToast)
	p.text(b.fsNoticeText, r.Min.X+20, p.baseline(r.Min.Y, r.H()), r.W()-40, colToastText)
	dr := image.Rect(int(r.Min.X*b.scale)-1, int(r.Min.Y*b.scale)-1, int(math.Ceil(r.Max.X*b.scale))+1, int(math.Ceil(r.Max.Y*b.scale))+1)
	return dr.Intersect(b.buf.Rect)
}

// ---------------------------------------------------------------------------
// IME (platform.TextInput / CompositionEvent)

// handleComposition shows the preedit in the address bar or forwards the
// composition to the page (which draws it inline in the focused field).
func (b *Browser) handleComposition(e platform.CompositionEvent) {
	if b.assistComposition(e) { // assistant_a11y.go: the assistant panel's input
		b.preedit = ""
		return
	}
	if b.saveFieldComposition(e) { // phone_savefield.go: the file dialog's path field
		b.preedit = ""
		return
	}
	if b.chromeFieldComposition(e) { // phone_chrome.go: find bar, bookmark editor
		b.preedit = ""
		return
	}
	if b.addrFocus {
		switch e.Kind {
		case platform.CompositionUpdate:
			if len(e.Text) > 1024 {
				break
			}
			b.preedit = e.Text
		default:
			b.preedit = ""
		}
		b.dirtyCh = true
		b.updateTextInputRect()
		return
	}
	b.preedit = ""
	if t := b.cur(); t != nil {
		t.page.SendInput(e)
	}
}

// updateTextInputRect tells the input method where the caret is: in the
// address bar, or the focused editable element of the page (reported by
// the engine through OnCaretRect, page device px).
func (b *Browser) updateTextInputRect() {
	if b.textInput == nil {
		return
	}
	var r image.Rectangle
	if cr, ok := b.assistCaretDev(); ok { // assistant_a11y.go
		if ts, ok := b.textInput.(platform.TextInputStater); ok && b.curPrivate() {
			ts.SetTextInputState(platform.TextInputState{
				Kind:       platform.TextInputText,
				NoLearning: true,
				Rect:       cr,
				CompStart:  -1,
				CompEnd:    -1,
			})
			return
		}
		b.textInput.SetTextInputRect(cr)
		return
	}
	switch {
	case b.saveFieldInput(): // phone_savefield.go: the file dialog's path field (soft keyboards)
		return
	case b.addrFocus && b.chromeShown():
		ar := b.addressRect()
		cx := b.addrTextX() - b.addrScroll() + b.painter(nil).measure(string(b.addr[:b.caret]))
		r = image.Rect(int(cx*b.scale), int((ar.Min.Y+7)*b.scale), int(cx*b.scale)+1, int(math.Ceil((ar.Max.Y-7)*b.scale)))
		if b.addrTextInputState(r) { // mobile.go: soft keyboards
			return
		}
	case b.chromeFieldInput(): // phone_chrome.go: find bar, bookmark editor (soft keyboards)
		return
	case b.caretOK:
		if b.pageTextInputState() { // textinput_page.go: soft keyboards
			return
		}
		r = b.caretRect.Add(b.pageOrigin()) // vtabs.go
		if pi, ok := b.textInput.(platform.PageTextInput); ok {
			pi.SetPageTextInputRect(r, b.pageInputDoc()) // textinput_page.go
			return
		}
	default:
		b.hideTextInput() // mobile.go: no editable has the focus
		return
	}
	b.textInput.SetTextInputRect(r)
}

// addrScroll is the horizontal text offset that keeps the address-bar
// caret visible (chrome px).
func (b *Browser) addrScroll() float64 {
	if !b.addrFocus {
		return 0
	}
	b.clampAddrSel()
	ar := b.addressRect()
	cx := b.painter(nil).measure(string(b.addr[:b.caret]) + b.preedit)
	if cx > ar.W()-60 {
		return cx - (ar.W() - 60)
	}
	return 0
}

// clampAddrSel keeps the address-bar caret and anchor inside b.addr
// (code that replaces b.addr may leave them past its end).
func (b *Browser) clampAddrSel() {
	n := len(b.addr)
	b.caret = max(0, min(b.caret, n))
	b.anchor = max(0, min(b.anchor, n))
}

// ---------------------------------------------------------------------------
// PRIMARY selection

// uiPrimaryWriter serializes chrome WritePrimary calls on one goroutine
// and coalesces rapid selection changes to the latest text, matching
// engine's primaryWriter.
type uiPrimaryWriter struct {
	mu      sync.Mutex
	pending *string
	running bool
}

func (b *Browser) writePrimary(s string) {
	ps := b.primary
	if ps == nil || s == "" {
		return
	}
	w := &b.primW
	w.mu.Lock()
	w.pending = &s
	if w.running {
		w.mu.Unlock()
		return
	}
	w.running = true
	w.mu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				w.mu.Lock()
				w.running = false
				w.mu.Unlock()
			}
		}()
		for {
			w.mu.Lock()
			if w.pending == nil {
				w.running = false
				w.mu.Unlock()
				return
			}
			t := *w.pending
			w.pending = nil
			w.mu.Unlock()
			_ = ps.WritePrimary(t)
		}
	}()
}

// addrSelectionChanged publishes a non-empty address-bar selection as
// the PRIMARY selection (X11/Wayland "select to copy"). A collapsed
// selection leaves PRIMARY alone.
func (b *Browser) addrSelectionChanged() {
	if b.primary == nil || !b.addrFocus {
		return
	}
	s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
	if s0 == s1 || s1 > len(b.addr) {
		return
	}
	sel := string(b.addr[s0:s1])
	if sel == b.lastPrim {
		return
	}
	b.lastPrim = sel
	b.writePrimary(sel)
}

// pastePrimaryIntoAddress implements middle-click paste into the address
// bar at chrome x. The read may block (a stalled selection owner), so it
// runs on a goroutine and the text is inserted when it arrives (dropped
// if the user switched tabs meanwhile).
func (b *Browser) pastePrimaryIntoAddress(x float64) {
	if b.primary == nil {
		return
	}
	if !b.addrFocus {
		b.focusAddress()
	}
	idx := b.addrIndexAt(x)
	b.caret, b.anchor = idx, idx
	b.dirtyCh = true
	seq := b.navSeq
	ps := b.primary
	go func() {
		s, err := ps.ReadPrimary()
		if err != nil || s == "" {
			return
		}
		if len(s) > 8192 {
			s = s[:8192]
			for !utf8.ValidString(s) && len(s) > 0 {
				s = s[:len(s)-1]
			}
		}
		b.post(func() {
			if !b.addrFocus || b.navSeq != seq {
				return
			}
			s = strings.TrimSpace(strings.Map(func(r rune) rune {
				if r == '\n' || r == '\r' || r == '\t' {
					return ' '
				}
				if r < 0x20 || r == 0x7f {
					return -1
				}
				return r
			}, s))
			i := min(b.caret, len(b.addr))
			r := append([]rune{}, b.addr[:i]...)
			r = append(r, []rune(s)...)
			r = append(r, b.addr[i:]...)
			if len(r) > 8192 {
				return
			}
			b.addr = r
			b.caret = i + len([]rune(s))
			b.anchor = b.caret
			b.dirtyCh = true
		})
	}()
}

// ---------------------------------------------------------------------------
// Window icon: always the product logo, set by the platform backend (as
// Chrome and Firefox do); favicons are shown in the tabs only.

// ---------------------------------------------------------------------------
// Bookmarks and internal pages

// bookmarkable reports whether u can be bookmarked (web and file pages).
func bookmarkable(u string) bool {
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "file:")
}

// isBookmarked reports whether the current tab's page is bookmarked.
func (b *Browser) isBookmarked(t *tab) bool {
	if t == nil || b.prof == nil || !bookmarkable(t.url) {
		return false
	}
	_, ok := b.prof.Bookmarks().Find(t.url)
	return ok
}

// toggleBookmark implements Ctrl+D: bookmark the current page, or remove
// its bookmark.
func (b *Browser) toggleBookmark() {
	t := b.cur()
	if t == nil || b.prof == nil || !bookmarkable(t.url) {
		return
	}
	bm := b.prof.Bookmarks()
	if _, ok := bm.Find(t.url); ok {
		bm.RemoveURL(t.url)
	} else {
		title := t.title
		if title == "" {
			title = t.url
		}
		_, _ = bm.Add(t.url, title)
	}
	b.dirtyCh = true
}

// openInternal opens an internal page (about:history, ...) in the current
// tab, or in a new tab when the current one shows a web page.
func (b *Browser) openInternal(u string) {
	if u == "about:downloads" {
		b.closeDownloadsBubble()
	}
	t := b.cur()
	if t == nil || (!isNewTabURL(t.url) && !strings.HasPrefix(t.url, "about:")) {
		if b.curPrivate() {
			b.withPrivateTab(func() { t = b.newTab("") })
		} else {
			t = b.newTab("")
		}
		if t == nil {
			return
		}
	}
	b.blurAddress()
	b.setAddrOptimistic(t, u)
	b.userAction(t).Navigate(u)
}
