package tui

import (
	"strings"
	"unicode"

	"browser/dom"
	"browser/engine"
	"browser/internal/i18n"
	"browser/textgrid"
	"browser/tui/vt"
)

// selectPopup is the option list of a select element.
type selectPopup struct {
	idx      int
	node     *dom.Node
	opts     []textgrid.Option
	sel      int    // highlighted option
	top      int    // first option shown
	chosen   []bool // multiple: toggled state
	multiple bool
	tabs     bool // the tab list (tabs.go), not a select element
}

func (a *app) openPopup(i int) {
	e := a.elem(i)
	if e == nil || len(e.Options) == 0 {
		a.setStatus(i18n.T("tui.popup.empty", "empty list"), true)
		return
	}
	pp := &selectPopup{idx: i, node: e.Node, opts: e.Options, multiple: e.Multiple, sel: -1}
	pp.chosen = make([]bool, len(e.Options))
	for k, o := range e.Options {
		pp.chosen[k] = o.Selected
		if o.Selected && pp.sel < 0 {
			pp.sel = k
		}
	}
	if pp.sel < 0 {
		pp.sel = 0
	}
	a.popup = pp
	a.mode = modeSelect
}

// popupBox returns the list box (screen cells): near the field, as wide
// as the longest option.
func (a *app) popupBox() (x, y, w, h int) {
	pp := a.popup
	markW := 2
	if pp.multiple {
		markW = 4 // "[ ] "
	}
	w = markW + 3
	for _, o := range pp.opts {
		// borders (2) + mark + label + 1 cell right margin
		w = max(w, textWidth(o.Label)+markW+3)
	}
	w = min(w, a.cols-2)
	h = min(len(pp.opts)+2, a.rows-2)
	x, y = 1, 1
	if pp.tabs {
		x, y = (a.cols-w)/2, max(1, (a.rows-h)/2)
	} else if e := a.elem(pp.idx); e != nil && len(e.Rects) > 0 {
		r := e.Rects[0]
		x = r.C0 - a.left
		y = r.R1 - a.top + a.pageTop()
		if y+h > a.rows-1 {
			y = r.R0 - a.top + a.pageTop() - h
		}
	}
	x = max(0, min(x, a.cols-w))
	y = max(1, min(y, a.rows-1-h))
	return
}

func (a *app) popupEvent(ev vt.Event) {
	pp := a.popup
	if pp == nil {
		a.mode = modeNormal
		return
	}
	_, _, _, h := a.popupBox()
	page := max(1, h-2)
	moveTo := func(k int) {
		n := len(pp.opts)
		k = max(0, min(k, n-1))
		pp.sel = k
	}
	choose := func() {
		n, i := pp.node, pp.sel
		a.popup, a.mode = nil, modeNormal
		if pp.tabs {
			a.switchTab(i)
			return
		}
		if pp.multiple {
			for k, o := range pp.opts {
				if pp.chosen[k] != o.Selected {
					k := k
					a.do(func(d *engine.Doc) { d.TextSelectOption(n, k) })
				}
			}
			return
		}
		if i >= 0 && i < len(pp.opts) && !pp.opts[i].Selected && !pp.opts[i].Disabled {
			a.do(func(d *engine.Doc) { d.TextSelectOption(n, i) })
		}
	}
	switch ev.Kind {
	case vt.EvMouse:
		x, y, w, h := a.popupBox()
		if ev.Action == vt.MousePress && ev.Button == vt.MouseLeft {
			if ev.X > x && ev.X < x+w-1 && ev.Y > y && ev.Y < y+h-1 {
				moveTo(pp.top + ev.Y - y - 1)
				if pp.multiple {
					pp.chosen[pp.sel] = !pp.chosen[pp.sel]
				} else {
					choose()
				}
			} else {
				a.popup, a.mode = nil, modeNormal
			}
		} else if ev.Button == vt.MouseWheelUp {
			moveTo(pp.sel - 3)
		} else if ev.Button == vt.MouseWheelDown {
			moveTo(pp.sel + 3)
		}
		return
	case vt.EvKey:
	default:
		return
	}
	switch ev.Key {
	case vt.KeyUp:
		moveTo(pp.sel - 1)
	case vt.KeyDown:
		moveTo(pp.sel + 1)
	case vt.KeyPgUp:
		moveTo(pp.sel - page)
	case vt.KeyPgDn:
		moveTo(pp.sel + page)
	case vt.KeyHome:
		moveTo(0)
	case vt.KeyEnd:
		moveTo(len(pp.opts) - 1)
	case vt.KeyEnter, vt.KeyRight:
		choose()
	case vt.KeyEscape, vt.KeyLeft:
		a.popup, a.mode = nil, modeNormal
	case vt.KeyDelete:
		if pp.tabs {
			a.closeTabFromList(pp.sel)
		}
	case vt.KeyRune:
		if pp.tabs && (ev.Rune == 'W' || ev.Rune == 'w' && ev.Mod&vt.ModCtrl != 0) {
			a.closeTabFromList(pp.sel)
			return
		}
		if ev.Rune == ' ' && pp.multiple {
			if !pp.opts[pp.sel].Disabled {
				pp.chosen[pp.sel] = !pp.chosen[pp.sel]
			}
			return
		}
		if ev.Mod&vt.ModCtrl != 0 && (ev.Rune == 'c' || ev.Rune == 'g') {
			a.popup, a.mode = nil, modeNormal
			return
		}
		// type-ahead: the next option starting with the letter
		r := unicode.ToLower(ev.Rune)
		n := len(pp.opts)
		for k := 1; k <= n; k++ {
			j := (pp.sel + k) % n
			if l := strings.TrimSpace(pp.opts[j].Label); l != "" && unicode.ToLower([]rune(l)[0]) == r {
				moveTo(j)
				break
			}
		}
	}
}

func textWidth(s string) int {
	n := 0
	for _, r := range s {
		n += max(0, vt.RuneWidth(r))
		if n > 10000 {
			break
		}
	}
	return n
}
