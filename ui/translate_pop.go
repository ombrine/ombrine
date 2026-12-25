package ui

import (
	"context"
	"net/url"
	"strings"
	"unicode/utf8"

	"browser/a11y"
	"browser/assistant"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// "Translate selection" (page context menu, when the assistant can run
// in the window and the page is a web page): one model call without
// tools, the selection wrapped as untrusted data; the translation shows
// as plain text in a small popup near the pointer, with Copy and a close
// button (Escape and a click elsewhere close it too). Nothing is sent
// before the user picks the entry; the popup is chrome, out of the
// page's reach.

const (
	xlPopW        = 380.0
	xlPopMaxLines = 16
	xlPopLineH    = 18.0
)

// xlPop is the open popup.
type xlPop struct {
	tab      *tab
	at       geom.Point // anchor (chrome px)
	from, to string
	text     string // the translation
	err      string
	busy     bool
	cancel   context.CancelFunc
	hover    string
	lines    []string // wrapped text (cached for w)
	linesW   float64
}

// xlMenuEntry adds "Translate selection" to the page's context menu.
func (b *Browser) xlMenuEntry(t *tab, m engine.ContextMenu, es []menuEntry) []menuEntry {
	sel := strings.TrimSpace(m.Selection)
	if sel == "" || t == nil || !assistPageAllowed(m.PageURL) || !assistPageAllowed(m.FrameURL) {
		return es
	}
	if ok, _ := b.assistEnabledFor(t); !ok {
		return es
	}
	frame := m.FrameURL
	at := b.devPt(b.mouseX, b.mouseY)
	return append(es, menuEntry{label: i18n.T("translate_pop.translate_selection", "Translate selection"), act: func() {
		if b.tabIndex(t) >= 0 {
			b.xlTranslateSelection(t, frame, sel, at)
		}
	}})
}

// xlTranslateSelection starts the translation of sel (selected in the
// document at frame) and opens the popup.
func (b *Browser) xlTranslateSelection(t *tab, frame, sel string, at geom.Point) {
	if ok, _ := b.assistEnabledFor(t); !ok {
		return
	}
	c, have := b.currentChoice()
	if !have {
		return
	}
	x := b.assistApp()
	s := x.settings()
	pc, ok := s.Provider(c.provider)
	if !ok {
		return
	}
	b.xlClosePop()
	from := ""
	if t.xl != nil && t.xl.info.URL == t.url {
		from = assistant.LanguageName(t.xl.info.Lang)
	}
	if from == "" {
		if tag, _ := engine.DetectLanguage(sel); tag != "" {
			from = assistant.LanguageName(tag)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), xlBatchTimeout)
	pop := &xlPop{tab: t, at: at, from: from, to: b.assistTranslateLang(), busy: true, cancel: cancel}
	b.xl.pop = pop
	origin := ""
	if u, err := url.Parse(frame); err == nil {
		origin = u.Scheme + "://" + u.Host
	}
	model := c.model
	host := providerHost(s, pc.ID)
	go func() {
		defer cancel()
		var text, msg string
		prov, err := assistant.NewProviderSession(x.withHeaders(pc), x.key(pc.ID), model, assistant.NewSessionID())
		if err == nil {
			text, _, err = assistant.TranslateText(ctx, prov, model, assistant.TranslateOptions{Target: pop.to, Source: pop.from, Origin: origin}, sel)
		}
		if err != nil {
			msg = assistErrText(err, pc.DisplayName(), host)
		}
		b.postUser(func() {
			if b.xl.pop != pop {
				return
			}
			pop.busy, pop.text, pop.err, pop.lines = false, text, msg, nil
			b.fxDirty()
		})
	}()
	b.fxDirty()
}

// xlClosePop closes the popup (and stops its request).
func (b *Browser) xlClosePop() {
	if p := b.xl.pop; p != nil {
		p.cancel()
		b.xl.pop = nil
		b.fxDirty()
	}
}

// xlPopBody is the popup's text.
func (p *xlPop) body() string {
	switch {
	case p.busy:
		return i18n.T("translate_pop.translating", "Translating…")
	case p.err != "":
		return p.err
	}
	return p.text
}

// xlPopLayout returns the popup's rectangle, its wrapped lines and its
// buttons (chrome px).
func (b *Browser) xlPopLayout(pnt *painter) (r geom.Rect, lines []string, copyR, closeR geom.Rect, ok bool) {
	p := b.xl.pop
	if p == nil || b.cur() != p.tab || !b.chromeShown() {
		return
	}
	w := min(xlPopW, b.uiW()-16)
	if w < 120 {
		return
	}
	if p.lines == nil || p.linesW != w {
		p.lines, p.linesW = xlWrap(pnt, p.body(), w-28, xlPopMaxLines), w
	}
	lines = p.lines
	h := 36 + float64(len(lines))*xlPopLineH + 44
	x := min(max(p.at.X, 8), b.uiW()-w-8)
	y := p.at.Y + 12
	if y+h > b.uiH()-8 {
		y = max(b.chromeUIH()+4, p.at.Y-h-12)
	}
	r = geom.RectXYWH(x, y, w, h)
	closeR = geom.RectXYWH(r.Max.X-30, r.Min.Y+8, 22, 22)
	if !p.busy && p.err == "" && p.text != "" && b.clip != nil {
		cw := pnt.measure(i18n.T("common.copy", "Copy")) + 2*sessionBtnPad
		copyR = geom.RectXYWH(r.Max.X-14-cw, r.Max.Y-36, cw, jsBarBtnH)
	}
	return r, lines, copyR, closeR, true
}

// xlWrap breaks s into lines at most w wide (words longer than a line,
// such as text without spaces, are cut by runes); at most max lines, the
// last ending with "…" when more is left.
func xlWrap(p *painter, s string, w float64, maxLines int) []string {
	s = clipRunes(s, 8000)
	var out []string
	full := false
	add := func(l string) {
		if len(out) >= maxLines {
			full = true
			return
		}
		out = append(out, l)
	}
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			if full {
				break
			}
			cand := word
			if line != "" {
				cand = line + " " + word
			}
			if p.measure(cand) <= w {
				line = cand
				continue
			}
			if line != "" {
				add(line)
				line = ""
			}
			// a word too long for a line: cut by runes
			for p.measure(word) > w && !full {
				n := len(word)
				for n > 1 && p.measure(word[:n]) > w {
					n -= max(1, n/8)
					for n > 1 && !utf8.RuneStart(word[n]) {
						n--
					}
				}
				if n <= 0 {
					n = len(word)
				}
				add(word[:n])
				word = word[n:]
			}
			line = word
		}
		if !full && (line != "" || para == "") {
			add(line)
		}
		if full {
			break
		}
	}
	if full && len(out) > 0 {
		out[len(out)-1] += "…"
	}
	return out
}

// paintXLPop draws the popup (paintBrowse).
func (b *Browser) paintXLPop(p *painter) {
	r, lines, copyR, closeR, ok := b.xlPopLayout(p)
	if !ok {
		return
	}
	pop := b.xl.pop
	p.panel(r, 8)
	title := i18n.T("translate_pop.title_into", "Translation into {to}", "to", langNameOfEnglish(pop.to))
	if pop.from != "" {
		title = i18n.T("translate_pop.title_from_into", "Translation from {from} into {to}", "from", langNameOfEnglish(pop.from), "to", langNameOfEnglish(pop.to))
	}
	ts := *p
	ts.size = 12
	ts.text(title, r.Min.X+14, r.Min.Y+24, r.W()-50, colTextDim)
	if pop.hover == "close" {
		p.round(closeR, 11, colHover)
	}
	p.cross(closeR.Min.X+11, closeR.Min.Y+11, 4, 1.4, colTextDim)
	col := colText
	if pop.err != "" {
		col = colError
	}
	for i, l := range lines {
		p.text(l, r.Min.X+14, r.Min.Y+36+float64(i)*xlPopLineH+13, r.W()-28, col)
	}
	if !copyR.Empty() {
		p.round(copyR, 4, colField)
		p.strokeRound(copyR.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		if pop.hover == "copy" {
			p.round(copyR, 4, colHover)
		}
		p.text(i18n.T("common.copy", "Copy"), copyR.Min.X+sessionBtnPad, p.baseline(copyR.Min.Y, copyR.H()), 0, colLink)
	}
}

// xlPopRect is the popup's rectangle (overlayRects).
func (b *Browser) xlPopRect() (geom.Rect, bool) {
	r, _, _, _, ok := b.xlPopLayout(b.painter(nil))
	return r, ok
}

// xlPopMouse handles the mouse over the popup; a press elsewhere closes
// it (and goes on to what is there).
func (b *Browser) xlPopMouse(e platform.MouseEvent) bool {
	pop := b.xl.pop
	if pop == nil {
		return false
	}
	r, _, copyR, closeR, ok := b.xlPopLayout(b.painter(nil))
	if !ok {
		if b.cur() != pop.tab || !b.hasTab(pop.tab) {
			b.xlClosePop()
		}
		return false
	}
	pt := b.devPt(e.X, e.Y)
	if !r.Contains(pt) {
		if e.Kind == platform.MouseDown {
			b.xlClosePop()
		}
		if pop.hover != "" {
			pop.hover = ""
			b.fxDirty()
		}
		return false
	}
	h := "body"
	switch {
	case closeR.Contains(pt):
		h = "close"
	case !copyR.Empty() && copyR.Contains(pt):
		h = "copy"
	}
	if h != pop.hover {
		pop.hover = h
		b.fxDirty()
	}
	if e.Kind == platform.MouseUp && e.Button == platform.ButtonLeft {
		b.xlPopAction(h)
	}
	return true
}

// xlPopAction runs a popup button.
func (b *Browser) xlPopAction(name string) {
	pop := b.xl.pop
	if pop == nil {
		return
	}
	switch name {
	case "close":
		b.xlClosePop()
	case "copy":
		if b.clip != nil && pop.text != "" {
			_ = b.clip.WriteClipboard(pop.text)
		}
	}
}

// xlPopKey: Escape closes the popup (browseKey).
func (b *Browser) xlPopKey(e platform.KeyEvent) bool {
	if b.xl.pop == nil || !e.Down || e.Key != "Escape" {
		return false
	}
	b.xlClosePop()
	return true
}

// Accessibility ids of the popup.
const (
	axXLPop      a11y.NodeID = 88
	axXLPopCopy  a11y.NodeID = 89
	axXLPopClose a11y.NodeID = 90
)

// xlPopAXNodes adds the popup to the chrome tree: a dialog named by its
// title whose description is the translation.
func (b *Browser) xlPopAXNodes(btn axBtnFunc, kids []a11y.NodeID, rest []a11y.Node) ([]a11y.NodeID, []a11y.Node) {
	r, _, copyR, closeR, ok := b.xlPopLayout(b.painter(nil))
	if !ok {
		return kids, rest
	}
	pop := b.xl.pop
	d := a11y.Node{ID: axXLPop, Parent: axWindow, Role: a11y.RoleDialog, Name: i18n.T("translate_pop.translation", "Translation"),
		NameFrom: a11y.NameFromAttribute, Description: clipRunes(pop.body(), 4000), States: a11y.StateShowing, Bounds: b.dev(r)}
	nodes := []a11y.Node{btn(axXLPopClose, "xlpopclose", i18n.T("common.close", "Close"), true, closeR)}
	if !copyR.Empty() {
		nodes = append(nodes, btn(axXLPopCopy, "xlpopcopy", i18n.T("common.copy", "Copy"), true, copyR))
	}
	for i := range nodes {
		nodes[i].Parent = axXLPop
		d.Children = append(d.Children, nodes[i].ID)
	}
	return append(kids, axXLPop), append(append(rest, d), nodes...)
}
