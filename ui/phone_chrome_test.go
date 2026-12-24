package ui

import (
	"image"
	"strings"
	"testing"

	"browser/internal/geom"
	"browser/platform"
	"browser/platform/headless"
)

// Phone chrome (phone_chrome.go, phone_hang.go) on a headless touch
// window with a soft keyboard.

// imeWin is a touch window that takes soft keyboard state
// (platform.TextInputStater, as Android's).
type imeWin struct {
	*touchOnlyWin
	states []platform.TextInputState // UI goroutine
}

func (w *imeWin) SetTextInputRect(image.Rectangle)            {}
func (w *imeWin) SetPreeditInline(bool)                       {}
func (w *imeWin) SetTextInputState(s platform.TextInputState) { w.states = append(w.states, s) }

func (w *imeWin) last() platform.TextInputState {
	if len(w.states) == 0 {
		return platform.TextInputState{}
	}
	return w.states[len(w.states)-1]
}

// startIME starts a phone-sized browser (411x914 dp) on an imeWin.
func startIME(t *testing.T) (*bh, *imeWin) {
	t.Helper()
	const w, h, scale = 1080, 2400, 2.625
	sw := &syncWin{Window: headless.New(w, h), ev: make(chan platform.Event)}
	iw := &imeWin{touchOnlyWin: &touchOnlyWin{&touchWin{syncWin: sw, scale: scale, touch: true}}}
	hh := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Window: iw, Width: w, Height: h, Scripting: true, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { hh.done <- run(cfg, func(b *Browser) { started <- b }) }()
	hh.b = <-started
	t.Cleanup(hh.quit)
	return hh, iw
}

func TestPhoneChromeHelpers(t *testing.T) {
	for h, want := range map[string]bool{
		"": false, "Ctrl+R": true, "Alt+←": true, "⌘S": true, "Ctrl+Shift+I": true, "F12": true, "F3": true,
		"Esc": true, "example.com": false, "Fr": false, "3 items": false,
	} {
		if got := isShortcutHint(h); got != want {
			t.Errorf("isShortcutHint(%q) = %v, want %v", h, got, want)
		}
	}
	for in, want := range map[string]string{
		"https://www.": "", "https://en.": "en.", "http://": "", "http://www.news.": "news.", "file://": "file://", "ftp://www.": "ftp://www.",
	} {
		if got := phoneAddrPre(in); got != want {
			t.Errorf("phoneAddrPre(%q) = %q, want %q", in, got, want)
		}
	}
	in := []menuEntry{{label: "Back", hint: "Alt+←"}, {label: "History item", hint: "example.com"}}
	out := phoneMenuEntries(in)
	if out[0].hint != "" || out[1].hint != "example.com" || in[0].hint != "Alt+←" {
		t.Errorf("phoneMenuEntries: %+v (input %+v)", out, in)
	}
}

// TestPhoneSheetFitsLandscape: the ⋮ sheet of a landscape phone fits in
// the window, every row inside it.
func TestPhoneSheetFitsLandscape(t *testing.T) {
	h := startTouch(t, 2400, 1080, 2.625, true, Config{})
	h.call(func() {
		b := h.b
		b.openPopup(popupMenu, false)
		items := b.popupItems()
		r, rows := b.popupRect(items)
		if r.Max.Y > b.uiH()+0.01 || r.Min.Y < phToolH {
			t.Errorf("sheet %v outside the window under the toolbar (%vx%v)", r, b.uiW(), b.uiH())
		}
		for i, rr := range rows {
			if rr.Min.Y < r.Min.Y-0.01 || rr.Max.Y > r.Max.Y+0.01 {
				t.Errorf("row %d (%s) %v outside the sheet %v", i, items[i].label, rr, r)
			}
		}
	})
	h.browseShot("ui-phone-sheet-landscape.png")
}

// TestPhoneFindBar: the find bar is touch-sized, touches on it go to the
// chrome, its keyboard opens with it, a composition shows and searches,
// and Back closes the bar without going back in the tab's history.
func TestPhoneFindBar(t *testing.T) {
	srv := browsePagesServer(t)
	h, iw := startIME(t)
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/one") })
	h.waitTitle("Page one")
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/find") })
	h.waitTitle("Page find")
	var fr geom.Rect
	h.call(func() {
		b := h.b
		b.openFindBar()
		var ok bool
		fr, ok = b.findBarRect()
		if !ok {
			t.Fatal("no find bar")
		}
		fp := b.findLayout(fr)
		for name, r := range map[string]geom.Rect{"prev": fp.prev, "next": fp.next, "close": fp.close} {
			assertTarget(t, name, r)
		}
		if fr.W() < b.uiW()-0.01 {
			t.Errorf("find bar %v not the window's width %v", fr, b.uiW())
		}
		s := b.scale
		if b.touchPageAt((fr.Min.X+20)*s, (fr.Min.Y+fr.H()/2)*s) != nil {
			t.Error("a touch on the find bar goes to the page")
		}
	})
	h.win.Inject(platform.KeyEvent{Key: "Shift", Down: false}) // any event: chromeIMESync runs after it
	h.call(func() {
		st := iw.last()
		if st.Kind != platform.TextInputSearch {
			t.Errorf("find bar keyboard state %+v, want a search field", st)
		}
	})
	h.win.Inject(platform.CompositionEvent{Kind: platform.CompositionStart})
	h.win.Inject(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "alp"})
	h.call(func() {
		f := h.b.curFind()
		st := iw.last()
		if f.field.pre != "alp" || f.query != "alp" {
			t.Errorf("composition: pre %q query %q", f.field.pre, f.query)
		}
		if st.Text != "alp" || st.CompStart != 0 || st.CompEnd != 3 {
			t.Errorf("composition state %+v", st)
		}
	})
	h.browseShot("ui-phone-findbar.png")
	h.win.Inject(platform.CompositionEvent{Kind: platform.CompositionEnd})
	h.key("alpha", "alpha", 0)
	h.call(func() {
		f := h.b.curFind()
		if f.field.text() != "alpha" || f.field.pre != "" {
			t.Errorf("after commit: %q pre %q", f.field.text(), f.field.pre)
		}
	})
	h.win.Inject(platform.CommandEvent{Name: platform.CommandBack})
	h.call(func() {
		if h.b.findShown() {
			t.Error("Back left the find bar open")
		}
		if st := iw.last(); st.Kind != platform.TextInputNone {
			t.Errorf("keyboard state after closing the find bar %+v", st)
		}
	})
	if _, title := h.shown(); title != "Page find" {
		t.Errorf("Back navigated to %q", title)
	}
}

// TestPhoneHangBar: an unresponsive page shows the Wait/Stop bar rather
// than the desktop status text; Back is Wait.
func TestPhoneHangBar(t *testing.T) {
	h := startTouch(t, 1080, 2400, 2.625, true, Config{})
	h.call(func() {
		b := h.b
		tb := b.cur()
		tb.hung = true
		if !b.hangBarShown() {
			t.Fatal("no hang bar")
		}
		_, _, wait, stop := b.hangBarParts(b.painter(nil))
		if wait.H() < phBtnS-0.01 || stop.H() < phBtnS-0.01 || stop.Min.X < wait.Max.X-0.01 {
			t.Errorf("stop %v wait %v", stop, wait)
		}
		if strings.Contains(tb.status, "Esc") {
			t.Errorf("desktop hang text on a phone: %q", tb.status)
		}
		b.fxDirty()
	})
	h.browseShot("ui-phone-hangbar.png")
	h.call(func() {
		b := h.b
		b.cur().hung = true // (the UI ticker may have seen the idle page meanwhile)
		if !b.phoneBack() || b.hangBarShown() {
			t.Error("Back did not dismiss the hang bar")
		}
	})
}

// TestPhoneSwitcherCloseAll: the switcher's ⋮ menu closes every tab and
// leaves one new tab page.
func TestPhoneSwitcherCloseAll(t *testing.T) {
	srv := browsePagesServer(t)
	h := startTouch(t, 1080, 2400, 2.625, true, Config{})
	h.call(func() {
		h.b.newTab(srv.URL + "/one")
		h.b.newTab(srv.URL + "/two")
		h.b.openTabSwitcher()
	})
	var btn, row geom.Rect
	h.call(func() { btn, _ = h.b.swMenuRects() })
	h.tapUI(geom.Pt(btn.Min.X+btn.W()/2, btn.Min.Y+btn.H()/2))
	h.call(func() {
		_, row = h.b.swMenuRects()
		if row.Empty() {
			t.Fatal("⋮ did not open the switcher menu")
		}
	})
	h.browseShot("ui-phone-switcher-menu.png")
	h.tapUI(geom.Pt(row.Min.X+row.W()/2, row.Min.Y+row.H()/2))
	h.call(func() {
		if h.b.tabSwitcherOpen() || len(h.b.tabs) != 1 {
			t.Errorf("after Close all: open %v, %d tabs, url %q", h.b.tabSwitcherOpen(), len(h.b.tabs), h.b.cur().url)
		}
	})
}

// TestPhoneAssistantSheet: on a phone the assistant panel is a
// full-width sheet over the page, which keeps its size; Back closes it.
func TestPhoneAssistantSheet(t *testing.T) {
	h := startTouch(t, 1080, 2400, 2.625, true, Config{})
	h.call(func() {
		b := h.b
		pw0, _ := b.pageSize()
		b.toggleAssistant()
		if !b.as.open {
			t.Skip("no assistant panel")
		}
		if w := b.assistW(); w != b.uiW() {
			t.Errorf("assistant width %v, want the window's %v", w, b.uiW())
		}
		if pw, _ := b.pageSize(); pw != pw0 {
			t.Errorf("page width %d with the assistant open, want %d", pw, pw0)
		}
		if !b.phoneBack() || b.as.open {
			t.Error("Back did not close the assistant")
		}
	})
}

// TestPhoneChromeFieldTextEdit: a soft keyboard's setSelection,
// setComposingRegion and deleteSurroundingText act on the focused find
// bar (which searches again) and bookmark editor field, not the page.
func TestPhoneChromeFieldTextEdit(t *testing.T) {
	srv := browsePagesServer(t)
	h, iw := startIME(t)
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/find") })
	h.waitTitle("Page find")
	h.call(func() {
		b := h.b
		b.openFindBar()
		f := b.curFind()
		f.field.set("alphax")
		f.field.caret, f.field.anchor = 6, 6
		b.handle(platform.KeyEvent{Key: "Shift"}) // any event: the keyboard state follows
		// Backspace: delete before the caret
		b.handle(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 1})
		if f.field.text() != "alpha" || f.field.caret != 5 || f.query != "alpha" {
			t.Errorf("delete: %q caret %d query %q", f.field.text(), f.field.caret, f.query)
		}
		if st := iw.last(); st.Text != "alpha" || st.SelStart != 5 {
			t.Errorf("state after delete: %+v", st)
		}
		b.handle(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 1, End: 3})
		if s0, s1 := f.field.sel(); s0 != 1 || s1 != 3 {
			t.Errorf("select: %d..%d", s0, s1)
		}
		// the region becomes the composition; an update replaces it
		b.handle(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: 0, End: 5})
		if st := iw.last(); f.field.pre != "alpha" || st.CompStart != 0 || st.CompEnd != 5 || st.Text != "alpha" {
			t.Errorf("region: pre %q state %+v", f.field.pre, st)
		}
		b.handle(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "beta"})
		b.handle(platform.CompositionEvent{Kind: platform.CompositionEnd})
		b.handle(platform.KeyEvent{Key: "beta", Text: "beta", Down: true})
		b.handle(platform.KeyEvent{Key: "beta"})
		if f.field.text() != "beta" || f.field.pre != "" {
			t.Errorf("region replaced: %q pre %q", f.field.text(), f.field.pre)
		}
		// hostile offsets stay in the field
		b.handle(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: -9, End: 1 << 30})
		b.handle(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 1 << 30, After: 1 << 30})
		if f.field.text() != "beta" {
			t.Errorf("selection lost to the delete: %q", f.field.text())
		}
		b.closeFindBar(true)

		// the bookmark editor's name field
		x, _ := b.prof.Bookmarks().Add(srv.URL+"/find", "Pages")
		b.openEditor(x.ID, false, true)
		e := b.fx.edit
		if e == nil {
			t.Fatal("no bookmark editor")
		}
		e.name.caret, e.name.anchor = 5, 5
		b.handle(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 1})
		if e.name.text() != "Page" {
			t.Errorf("editor delete: %q", e.name.text())
		}
		b.closeEditor(false)
	})
}
