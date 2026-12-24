package engine

// SelectedText calls fn with the current selection of the page's
// keyboard-focused document: the selected part of the focused text field
// (never of a password field), else the selected page content; "" when
// nothing is selected or the page is closed. The text is cut at max
// bytes (on a rune boundary). fn runs on the page goroutine (the AI
// assistant's "Explain selection").
func (p *Page) SelectedText(max int, fn func(string)) {
	if fn == nil {
		return
	}
	if !p.post("user-interaction", func() {
		s := p.selectionText()
		if max > 0 && len(s) > max {
			cut := max
			for cut > 0 && s[cut]&0xC0 == 0x80 {
				cut--
			}
			s = s[:cut]
		}
		fn(s)
	}) {
		fn("")
	}
}
