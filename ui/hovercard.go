package ui

import (
	"math"
	"time"

	"browser/internal/geom"
	"browser/internal/i18n"
)

// Tab hover cards: resting the pointer on a tab shows its title, address
// and state (discarded, playing audio, muted) under the strip.

const (
	cardW     = 280.0
	cardLineH = 18.0
)

// cardLines returns the text lines of t's hover card: title (up to two
// lines), host, state.
func (b *Browser) cardLines(p *painter, t *tab) (title []string, host, state string) {
	title = wrapDialogText(p, clipRunes(tabTitle(t), 300), cardW-24)
	if len(title) > 2 {
		title = title[:2]
		title[1] = clipRunes(title[1], max(0, len([]rune(title[1]))-1)) + "…"
	}
	u := t.url
	if t.x.disc != nil {
		u = t.x.disc.url
	}
	host = noticeHost(u)
	if host == "" {
		host = clipRunes(displayURL(u), 200)
	}
	switch {
	case t.x.disc != nil && !t.x.disc.restored: // (sessionrestore.go: a restored tab not loaded yet)
		state = i18n.T("hovercard.discarded", "This tab was discarded to save memory")
	case b.tabMuted(t) && t.x.audible:
		state = i18n.T("hovercard.muted", "Muted")
	case b.tabMuted(t):
		state = i18n.T("hovercard.site_muted", "Site muted")
	case t.x.audible:
		state = i18n.T("hovercard.playing", "Playing audio")
	}
	return
}

// cardMemory returns the formatted memory usage line of a loaded,
// non-discarded tab ("" when unavailable or zero).
func cardMemory(t *tab) string {
	if t == nil || t.page == nil || t.x.disc != nil {
		return ""
	}
	w := t.page.MemoryWeight()
	if w <= 0 {
		return ""
	}
	return i18n.T("hovercard.memory", "Memory usage: {size}", "size", i18n.Bytes(w))
}

// cardFooter returns the footer lines shown under the card's divider
// (tab state and, for loaded tabs, memory usage).
func (b *Browser) cardFooter(t *tab, state string) []string {
	var out []string
	if state != "" {
		out = append(out, state)
	}
	if mem := cardMemory(t); mem != "" {
		out = append(out, mem)
	}
	return out
}

func (b *Browser) cardRect(p *painter) geom.Rect {
	t := b.tx.cardTab
	if t == nil || b.tabOverlayOpen() || b.tx.drag != nil {
		return geom.Rect{}
	}
	i := b.tabIndex(t)
	if i < 0 {
		return geom.Rect{}
	}
	L := b.layoutStrip()
	tr := L.tabs[i]
	if tr.Empty() {
		return geom.Rect{}
	}
	title, host, state := b.cardLines(p, t)
	footer := b.cardFooter(t, state)
	h := 10 + float64(len(title))*cardLineH + 4
	if host != "" {
		h += cardLineH
	}
	if len(footer) > 0 {
		h += float64(len(footer))*cardLineH + 6
	}
	h += 8
	x := math.Max(4, math.Min(tr.Min.X, b.uiW()-cardW-4))
	return geom.RectXYWH(x, tabH+2, cardW, h)
}

func (b *Browser) paintCard(p *painter) {
	r := b.cardRect(p)
	if r.Empty() {
		return
	}
	t := b.tx.cardTab
	p.panel(r, 8)
	title, host, state := b.cardLines(p, t)
	footer := b.cardFooter(t, state)
	y := r.Min.Y + 10
	for _, l := range title {
		p.text(l, r.Min.X+12, p.baseline(y, cardLineH), r.W()-24, colText)
		y += cardLineH
	}
	y += 4
	if host != "" {
		p.text(elideHostLeft(p, host, r.W()-24), r.Min.X+12, p.baseline(y, cardLineH), r.W()-24, colTextDim) // addr_elide.go
		y += cardLineH
	}
	if len(footer) > 0 {
		y += 3
		p.rect(geom.RectXYWH(r.Min.X+1, y, r.W()-2, 1), colBorder)
		y += 3
		for _, line := range footer {
			p.text(line, r.Min.X+12, p.baseline(y, cardLineH), r.W()-24, colTextDim)
			y += cardLineH
		}
	}
}

// tickHoverCard shows the hover card once the pointer rested on a tab
// (UI ticker).
func (b *Browser) tickHoverCard() {
	t := b.tx.hoverTab
	if t == nil || b.tx.cardTab == t || b.tabOverlayOpen() || b.tx.press.on {
		return
	}
	if time.Since(b.tx.hoverAt) >= hoverDelay && b.tabIndex(t) >= 0 {
		b.tx.cardTab = t
		b.overlayChanged()
	}
}
