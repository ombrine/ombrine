package ui

import (
	"image/color"

	"browser/css"
	"browser/engine"
	"browser/platform"
)

// Caret browsing (F7) and the OS accessibility display preferences
// (reduced motion, contrast, forced colors), applied to every tab and to
// tabs opened later.
//
// F7 toggles caret browsing at once; Chrome asks for confirmation the
// first time, which this browser does not (no dialog, nothing persisted).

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

// toggleCaretBrowsing switches caret browsing for every tab.
func (b *Browser) toggleCaretBrowsing() {
	b.a11yp.caret = !b.a11yp.caret
	for _, t := range b.tabs {
		t.page.SetCaretBrowsing(b.a11yp.caret)
	}
	if b.a11yp.caret && b.addrFocus {
		b.blurAddress() // the caret goes to the page, as in Chrome
	}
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
