package ui

import (
	"net/url"
	"strings"

	"browser/assistant"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
)

// Quick actions of the assistant panel, shown as chips above the input:
// Summarize page (Ask about page when the input has text), Translate
// page (into the language chosen in Settings, else the browser's
// language; the translation is shown in the panel) and Explain
// selection (the text selected on the page). The page context menu has
// "Ask assistant about selection". Page text and selections reach the
// model as untrusted data (assistant/quick.go).

type assistChip struct {
	name, label string
	r           geom.Rect
	disabled    bool
}

// assistTranslateLang returns the language "Translate page" uses.
func (b *Browser) assistTranslateLang() string {
	if x := b.assistApp(); x != nil {
		if n := assistant.LanguageName(x.settings().TranslateTo); n != "" {
			return n
		}
	}
	return assistBrowserLang()
}

// assistBrowserLang is the first of the browser's languages that
// Translate page knows (English if none).
func assistBrowserLang() string {
	for _, t := range netload.SystemLanguages() {
		if n := assistant.LanguageName(t); n != "" {
			return n
		}
	}
	return "English" // i18n:ignore: a language name for the model
}

// layoutChips places the quick-action chips in rows ending above bottom
// and returns the top of the first row.
func (b *Browser) layoutChips(p *painter, l *assistLayout, bottom float64) float64 {
	if ok, _ := b.assistEnabled(); !ok {
		return bottom + 6
	}
	ask := i18n.T("assistant_actions.summarize", "Summarize page")
	if strings.TrimSpace(b.as.field.text()) != "" {
		ask = i18n.T("assistant_actions.ask_page", "Ask about page")
	}
	cs := []assistChip{
		{name: "summarize", label: ask},
		{name: "translate", label: i18n.T("assistant_actions.translate", "Translate page")},
		{name: "explain", label: i18n.T("assistant_actions.explain", "Explain selection")},
	}
	t := b.cur()
	if t == nil || !assistPageAllowed(t.url) {
		for i := range cs {
			cs[i].disabled = true
		}
	}
	cs2 := *p
	cs2.size = 12
	// rows, top to bottom
	var rows [][]int
	x := assistPad
	for i := range cs {
		w := cs2.measure(cs[i].label) + 26
		if len(rows) == 0 || x+w > l.w-assistPad && x > assistPad {
			rows = append(rows, nil)
			x = assistPad
		}
		cs[i].r = geom.RectXYWH(x, 0, w, assistChipH)
		rows[len(rows)-1] = append(rows[len(rows)-1], i)
		x += w + 6
	}
	top := bottom - float64(len(rows))*(assistChipH+6) + 6
	for k, row := range rows {
		y := top + float64(k)*(assistChipH+6)
		for _, i := range row {
			cs[i].r.Min.Y, cs[i].r.Max.Y = y, y+assistChipH
		}
	}
	l.chips = cs
	return top
}

func (b *Browser) paintChips(p *painter, l assistLayout) {
	for _, c := range l.chips {
		cr := c.r
		bg := colSurface
		if b.as.hover == "chip:"+c.name && !c.disabled {
			bg = colHover
		}
		p.round(cr, cr.H()/2, bg)
		p.strokeRound(cr.Inset(0.5, 0.5, 0.5, 0.5), cr.H()/2, 1, colBorder)
		cs := *p
		cs.size = 12
		col := colText
		if c.disabled {
			col = colTextDim
		}
		cs.text(c.label, cr.Min.X+13, cs.baseline(cr.Min.Y, cr.H()), cr.W()-16, col)
	}
}

// assistQuickAction runs a chip.
func (b *Browser) assistQuickAction(name string) {
	q := strings.TrimSpace(b.as.field.text())
	switch name {
	case "summarize":
		b.assistSend(assistReq{kind: reqPage, q: q, shown: q})
	case "translate":
		b.assistSend(assistReq{kind: reqTranslate, lang: b.assistTranslateLang()})
	case "explain":
		t := b.cur()
		if t == nil || !assistPageAllowed(t.url) {
			b.assistSend(assistReq{kind: reqSelection}) // reports why not
			return
		}
		page, u := t.page, t.url
		page.SelectedText(assistant.MaxSelection, func(sel string) {
			b.postUser(func() { b.assistExplain(t, u, sel, q) })
		})
	}
}

// assistExplain sends "Explain selection" for text selected on tab t
// (whose URL was u when the selection was read).
func (b *Browser) assistExplain(t *tab, u, sel, q string) {
	if b.tabIndex(t) < 0 || t.url != u || b.cur() != t {
		return // the tab closed, navigated or became inactive meanwhile
	}
	if strings.TrimSpace(sel) == "" {
		b.as.addItem(&chatItem{kind: chatError, text: i18n.T("assistant_actions.select_first", "Select some text on the page first, then press Explain selection.")})
		b.as.dirty = true
		return
	}
	origin := ""
	if pu, err := url.Parse(u); err == nil {
		origin = pu.Scheme + "://" + pu.Host
	}
	b.assistSend(assistReq{kind: reqSelection, q: q, selection: sel, origin: origin})
}

// assistMenuEntry adds "Ask assistant about selection" to the page's
// context menu when text is selected on a web page and the assistant
// can run in this window.
func (b *Browser) assistMenuEntry(t *tab, m engine.ContextMenu, es []menuEntry) []menuEntry {
	sel := m.Selection
	if strings.TrimSpace(sel) == "" || t == nil || !assistPageAllowed(m.PageURL) || !assistPageAllowed(m.FrameURL) {
		return es
	}
	if ok, _ := b.assistEnabledFor(t); !ok {
		return es
	}
	frame := m.FrameURL
	return append(es, menuEntry{sep: true}, menuEntry{label: i18n.T("assistant_actions.ask_selection", "Ask assistant about selection"), act: func() {
		if b.tabIndex(t) < 0 || b.cur() != t {
			return
		}
		b.setAssistOpen(true)
		b.as.focus, b.as.kf = true, ""
		if b.addrFocus {
			b.blurAddress()
		}
		origin := ""
		if pu, err := url.Parse(frame); err == nil {
			origin = pu.Scheme + "://" + pu.Host
		}
		q := strings.TrimSpace(b.as.field.text())
		b.assistSend(assistReq{kind: reqSelection, q: q, selection: sel, origin: origin})
	}})
}
