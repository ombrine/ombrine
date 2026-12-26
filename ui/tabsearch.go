package ui

import (
	"math"
	"strings"
	"time"

	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Tab search (Ctrl+Shift+A or the button at the right of the tab strip):
// a filterable list of the window's tabs, as in Chromium.

type tabSearch struct {
	text   []rune
	sel    int // selected row
	scroll int // first visible row
	hover  int
	hoverX bool // pointer over the row's close button
}

const (
	searchPanelW = 360.0
	searchRowH   = 44.0
	searchRows   = 8
	searchFieldH = 40.0
	maxSearchIn  = 256
)

func (b *Browser) openTabSearch() {
	if !b.chromeShown() {
		return
	}
	b.closeTabOverlays()
	b.acc.kfocus = ""
	b.tx.search = &tabSearch{hover: -1}
	b.tx.cardTab, b.tx.hoverTab = nil, nil
	b.blinkStart = time.Now()
	b.overlayChanged()
}

// searchResults returns the tabs matching the filter (case-insensitive
// substring of the title or URL), most recently used first like
// Chromium.
func (b *Browser) searchResults() []*tab {
	s := b.tx.search
	q := strings.ToLower(strings.TrimSpace(string(s.text)))
	var out []*tab
	curPriv := b.curPrivate()
	for _, t := range b.tabs {
		if b.isTabPrivate(t) != curPriv {
			continue
		}
		u := t.url
		if t.x.disc != nil {
			u = t.x.disc.url
		}
		if q == "" || strings.Contains(strings.ToLower(tabTitle(t)), q) || strings.Contains(strings.ToLower(u), q) {
			out = append(out, t)
		}
	}
	// most recently active first (the active tab first)
	cur := b.cur()
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && searchBefore(out[j], out[j-1], cur); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func searchBefore(a, c, cur *tab) bool {
	if a == cur {
		return true
	}
	if c == cur {
		return false
	}
	return a.x.lastActive.After(c.x.lastActive)
}

func (b *Browser) searchRect() geom.Rect {
	if b.tx.search == nil {
		return geom.Rect{}
	}
	n := len(b.searchResults())
	rows := max(1, min(n, searchRows))
	h := searchFieldH + 1 + float64(rows)*searchRowH + 8
	w := math.Min(searchPanelW, b.uiW()-8)
	x := math.Max(4, b.uiW()-w-4-b.csdControlsW())
	return geom.RectXYWH(x, tabH+2, w, h)
}

func (b *Browser) searchRowRect(r geom.Rect, k int) geom.Rect {
	return geom.RectXYWH(r.Min.X, r.Min.Y+searchFieldH+1+4+float64(k)*searchRowH, r.W(), searchRowH)
}

func (b *Browser) paintSearch(p *painter) {
	s := b.tx.search
	r := b.searchRect()
	p.panel(r, 8)
	field := geom.RectXYWH(r.Min.X+10, r.Min.Y+6, r.W()-20, searchFieldH-12)
	base := p.baseline(field.Min.Y, field.H())
	// magnifier
	var c gfx.Path
	c.Circle(field.Min.X+8, field.Min.Y+field.H()/2-1, 5)
	p.c.Stroke(&c, gfx.StrokeStyle{Width: 1.5}, colIcon)
	p.line(field.Min.X+11.5, field.Min.Y+field.H()/2+2.5, field.Min.X+15, field.Min.Y+field.H()/2+6, 1.5, colIcon)
	tx := field.Min.X + 24
	txt := string(s.text)
	if txt == "" {
		p.text(i18n.T("tabsearch.placeholder", "Search tabs"), tx, base, field.W()-30, colTextDim)
	} else {
		p.text(txt, tx, base, field.W()-30, colText)
	}
	if (time.Since(b.blinkStart)/(530*time.Millisecond))%2 == 0 {
		cx := tx + math.Min(p.measure(txt), field.W()-30)
		p.rect(geom.RectXYWH(cx, field.Min.Y+5, 1.2, field.H()-10), colText)
	}
	p.rect(geom.RectXYWH(r.Min.X+1, r.Min.Y+searchFieldH, r.W()-2, 1), colBorder)
	res := b.searchResults()
	if len(res) == 0 {
		p.text(i18n.T("tabsearch.no_results", "No tabs found"), r.Min.X+16, p.baseline(r.Min.Y+searchFieldH+5, searchRowH), 0, colTextDim)
		return
	}
	for k := 0; k < searchRows && s.scroll+k < len(res); k++ {
		i := s.scroll + k
		t := res[i]
		row := b.searchRowRect(r, k)
		if i == s.sel {
			p.rect(row, colSelRow)
		} else if i == s.hover {
			p.rect(row, colHover)
		}
		ix, iy := row.Min.X+14, row.Min.Y+(row.H()-16)/2
		if t.icon != nil {
			ib := t.icon.Bounds()
			p.c.DrawImage(t.icon, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())),
				geom.RectXYWH(ix, iy, 16, 16), true)
		} else {
			p.globe(ix+8, iy+8, colTextDim)
		}
		u := t.url
		if t.x.disc != nil {
			u = t.x.disc.url
		}
		host := noticeHost(u)
		if host == "" {
			host = clipRunes(displayURL(u), 200)
		}
		if t.x.disc != nil {
			host = i18n.T("tabsearch.inactive", "{host} · inactive", "host", host)
		}
		p.text(tabTitle(t), row.Min.X+42, row.Min.Y+19, row.W()-80, colText)
		p.text(host, row.Min.X+42, row.Min.Y+36, row.W()-80, colTextDim)
		if i == s.hover || i == s.sel {
			cr := searchCloseRect(row)
			if i == s.hover && s.hoverX {
				p.round(cr.Inset(-4, -4, -4, -4), 9, colHover)
			}
			p.cross(cr.Min.X+5, cr.Min.Y+5, 3.5, 1.4, colTextDim)
		}
	}
}

func searchCloseRect(row geom.Rect) geom.Rect {
	return geom.RectXYWH(row.Max.X-28, row.Min.Y+(row.H()-10)/2, 10, 10)
}

func (b *Browser) searchMouse(e platform.MouseEvent, pt geom.Point) {
	s := b.tx.search
	r := b.searchRect()
	res := b.searchResults()
	hover, hoverX := -1, false
	for k := 0; k < searchRows && s.scroll+k < len(res); k++ {
		row := b.searchRowRect(r, k)
		if row.Contains(pt) {
			hover = s.scroll + k
			hoverX = searchCloseRect(row).Inset(-5, -5, -5, -5).Contains(pt)
		}
	}
	if hover != s.hover || hoverX != s.hoverX {
		s.hover, s.hoverX = hover, hoverX
		b.overlayChanged()
	}
	if e.Kind != platform.MouseDown {
		return
	}
	if !r.Contains(pt) {
		// a press on the search button toggles the panel closed
		b.closeTabOverlays()
		return
	}
	if hover < 0 || e.Button != platform.ButtonLeft && e.Button != platform.ButtonMiddle {
		return
	}
	t := res[hover]
	if hoverX || e.Button == platform.ButtonMiddle {
		if i := b.tabIndex(t); i >= 0 {
			b.closeTab(i)
		}
		if b.tx.search != nil {
			s.sel = max(0, min(s.sel, len(b.searchResults())-1))
			b.overlayChanged()
		}
		return
	}
	b.closeTabOverlays()
	if i := b.tabIndex(t); i >= 0 {
		b.switchTab(i)
	}
}

func (b *Browser) searchWheel(e platform.WheelEvent) {
	s := b.tx.search
	n := len(b.searchResults())
	d := 1
	if e.DY < 0 {
		d = -1
	} else if e.DY == 0 {
		return
	}
	s.scroll = max(0, min(s.scroll+d, n-searchRows))
	b.overlayChanged()
}

func (b *Browser) searchKey(e platform.KeyEvent) {
	s := b.tx.search
	res := b.searchResults()
	b.blinkStart = time.Now()
	switch {
	case e.Key == "Escape", isCopilotKey(e) && !e.Repeat && b.copilotCommand().id == copilotActionTabSearch:
		b.closeTabOverlays()
		return
	case e.Key == "Enter":
		if s.sel >= 0 && s.sel < len(res) {
			t := res[s.sel]
			b.closeTabOverlays()
			if i := b.tabIndex(t); i >= 0 {
				b.switchTab(i)
			}
		}
		return
	case e.Key == "ArrowDown":
		if len(res) > 0 {
			s.sel = (s.sel + 1) % len(res)
		}
	case e.Key == "ArrowUp":
		if len(res) > 0 {
			s.sel = (s.sel - 1 + len(res)) % len(res)
		}
	case e.Key == "Backspace":
		if len(s.text) > 0 {
			s.text = s.text[:len(s.text)-1]
			s.sel, s.scroll = 0, 0
		}
	case e.Key == "Delete" && e.Mods.Shift(), accelMods(e.Mods) && strings.EqualFold(e.Key, "w"):
		// close the selected tab, like the row's close button
		if s.sel >= 0 && s.sel < len(res) {
			if i := b.tabIndex(res[s.sel]); i >= 0 {
				b.closeTab(i)
			}
			if b.tx.search == nil {
				return
			}
			s.sel = max(0, min(s.sel, len(b.searchResults())-1))
		}
	case accelMods(e.Mods) && strings.EqualFold(e.Key, "v") && b.clip != nil:
		if v, err := b.clip.ReadClipboard(); err == nil && len(s.text) < maxSearchIn {
			s.text = appendSearchRunes(s.text, v)
			s.sel, s.scroll = 0, 0
		}
	case e.Text != "" && !accelMods(e.Mods) && !e.Mods.Alt():
		s.text = appendSearchRunes(s.text, e.Text)
		s.sel, s.scroll = 0, 0
	default:
		return
	}
	if s.sel < s.scroll {
		s.scroll = s.sel
	} else if s.sel >= s.scroll+searchRows {
		s.scroll = s.sel - searchRows + 1
	}
	b.overlayChanged()
}

func appendSearchRunes(r []rune, s string) []rune {
	for _, c := range s {
		if len(r) >= maxSearchIn {
			break
		}
		if c < 0x20 || c == 0x7f {
			continue
		}
		r = append(r, c)
	}
	return r
}
