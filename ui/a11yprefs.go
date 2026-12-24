package ui

import (
	"encoding/json"
	"image/color"

	"browser/css"
	"browser/engine"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// Caret browsing (F7) and the OS accessibility display preferences
// (reduced motion, contrast, forced colors), applied to every tab and to
// tabs opened later.
//
// F7 turns caret browsing on after a confirmation, as in Chrome ("Turn on
// caret browsing?" with "Don't ask again", kept in the profile's prefs as
// the "caretBrowsing" section); turning it off does not ask.

type a11yPrefsState struct {
	caret bool              // caret browsing on
	media engine.MediaPrefs // current media preferences (new tabs start with them)
	stop  func()            // stops watching the OS settings
}

// initA11yPrefs reads the OS settings and starts following their changes.
func (b *Browser) initA11yPrefs() {
	if b.cfg.Window != nil {
		return // injected window (tests): leave the session bus alone
	}
	if p, ok := platform.AccessibilityPreferences(); ok {
		b.a11yp.media = mediaPrefsFrom(p)
	}
	b.a11yp.stop = platform.WatchAccessibilityPreferences(func(p platform.AccessibilityPrefs) {
		m := mediaPrefsFrom(p)
		b.post(func() { b.setMediaPrefs(m) })
	})
}

func (b *Browser) stopA11yPrefs() {
	if b.a11yp.stop != nil {
		b.a11yp.stop()
		b.a11yp.stop = nil
	}
}

// setMediaPrefs applies new media preferences to every tab.
func (b *Browser) setMediaPrefs(m engine.MediaPrefs) {
	b.a11yp.media = m
	for _, t := range b.tabs {
		t.page.SetMediaPrefs(m)
	}
	b.dirtyCh = true
}

// caretPrefsKey is the prefs section of caret browsing:
// {"noAsk":true} once "Don't ask again" was accepted.
const caretPrefsKey = "caretBrowsing"

type caretPrefs struct {
	NoAsk bool `json:"noAsk,omitempty"`
}

// caretDialogTitle is the dialog's English title (tests);
// toggleCaretBrowsing shows it translated.
const caretDialogTitle = "Turn on caret browsing?" // i18n:ignore (tests)

func (b *Browser) caretPrefStore() *profile.PrefStore {
	return b.mainPrefs() // jsbutton.go: the regular profile's, private windows follow it
}

// caretNoAsk reports whether F7 turns caret browsing on without asking.
func (b *Browser) caretNoAsk() bool {
	var cp caretPrefs
	if ps := b.caretPrefStore(); ps != nil {
		if raw := ps.Extra(caretPrefsKey); len(raw) > 0 {
			_ = json.Unmarshal(raw, &cp)
		}
	}
	return cp.NoAsk
}

// toggleCaretBrowsing handles F7: off at once, on after the confirmation
// (unless "Don't ask again" was chosen).
func (b *Browser) toggleCaretBrowsing() {
	if b.a11yp.caret || b.caretNoAsk() {
		b.setCaretBrowsing(!b.a11yp.caret)
		return
	}
	t := b.cur()
	if t == nil || t.print != nil {
		return
	}
	if t.dialog != nil {
		return // a page dialog or this question is already shown
	}
	b.closePopup()
	if b.addrFocus {
		b.blurAddress()
	}
	b.acc.kfocus = "" // keys go to the dialog, not a focused chrome button (focus.go)
	d := &dialogState{
		req: engine.DialogRequest{Kind: "confirm", Message: i18n.T("a11yprefs.caret_text",
			"Pressing F7 turns caret browsing on or off. Caret browsing places a movable cursor in web pages, allowing you to select text with the keyboard."),
			OfferSuppress: true},
		reply:     make(chan engine.DialogResult, 1),
		title:     i18n.T("a11yprefs.caret_title", "Turn on caret browsing?"),
		checkText: i18n.T("a11yprefs.dont_ask", "Don't ask again"),
		okText:    i18n.T("a11yprefs.turn_on", "Turn on"),
	}
	d.onAnswer = func(r engine.DialogResult) {
		if !r.OK || r.Abort {
			return
		}
		if r.Suppress {
			if ps := b.caretPrefStore(); ps != nil {
				if raw, err := json.Marshal(caretPrefs{NoAsk: true}); err == nil {
					_ = ps.SetExtra(caretPrefsKey, raw)
				}
			}
		}
		b.setCaretBrowsing(true)
	}
	b.showDialog(t, d)
}

// setCaretBrowsing switches caret browsing for every tab.
func (b *Browser) setCaretBrowsing(on bool) {
	b.a11yp.caret = on
	for _, t := range b.tabs {
		t.page.SetCaretBrowsing(on)
	}
	if on && b.addrFocus {
		b.blurAddress() // the caret goes to the page, as in Chrome
	}
	b.dirtyCh = true
}

func cssColor(c color.RGBA) css.Color { return css.RGB(c.R, c.G, c.B) }

// mediaPrefsFrom converts the platform settings.
func mediaPrefsFrom(p platform.AccessibilityPrefs) engine.MediaPrefs {
	m := engine.MediaPrefs{
		ReducedMotion:       p.ReducedMotion,
		ReducedTransparency: p.ReducedTransparency,
		ForcedColors:        p.ForcedColors,
		Contrast:            p.Contrast,
	}
	if p.ForcedColors && p.Palette != nil {
		q := p.Palette
		pal := css.DefaultForcedPalette
		pal.Canvas, pal.CanvasText = cssColor(q.Canvas), cssColor(q.CanvasText)
		pal.LinkText, pal.VisitedText, pal.ActiveText = cssColor(q.LinkText), cssColor(q.VisitedText), cssColor(q.ActiveText)
		pal.ButtonFace, pal.ButtonText, pal.ButtonBorder = cssColor(q.ButtonFace), cssColor(q.ButtonText), cssColor(q.ButtonBorder)
		pal.Field, pal.FieldText = cssColor(q.Field), cssColor(q.FieldText)
		pal.Highlight, pal.HighlightText = cssColor(q.Highlight), cssColor(q.HighlightText)
		pal.SelectedItem, pal.SelectedItemText = pal.Highlight, pal.HighlightText
		pal.AccentColor, pal.AccentColorText = pal.Highlight, pal.HighlightText
		pal.Mark, pal.MarkText = pal.Highlight, pal.HighlightText
		pal.GrayText = cssColor(q.GrayText)
		m.Palette = &pal
	}
	return m
}
