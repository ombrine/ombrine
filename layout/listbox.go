package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
)

// List boxes: a <select multiple>, or a <select size=N> with N > 1, is
// drawn as a list of its items (Chromium's list box) instead of a drop-
// down: one row per option and per optgroup label (options of a group
// indented), each row the select font's normal line height, as the
// intrinsic size counts them (natural: rows * line height). Selected
// options are highlighted (accent colour while the select has focus, grey
// otherwise). The list scrolls vertically: Tree.SetScroll and
// ScrollPosition on the select move it (the engine keeps the offset with
// the other element scroll offsets), and an overlay scrollbar shows when
// the items do not fit. Hit testing returns the select; the engine maps a
// point to an item with ListBoxItemAt.

// maxListBoxItems bounds the rows of one list box.
const maxListBoxItems = 5000

// IsListBox reports whether select element n is drawn as a list box.
func IsListBox(n *dom.Node) bool {
	if n == nil || !n.IsHTMLElement("select") {
		return false
	}
	return n.HasAttribute("multiple") || attrInt(n, "size", 0, 0, 1000) > 1
}

// ListBoxItems returns the rows of list box sel in order: option
// children, and optgroup children followed by their options.
func ListBoxItems(sel *dom.Node) []*dom.Node {
	var out []*dom.Node
	for c := sel.FirstChild; c != nil && len(out) < maxListBoxItems; c = c.NextSibling {
		switch {
		case c.IsHTMLElement("option"):
			out = append(out, c)
		case c.IsHTMLElement("optgroup"):
			out = append(out, c)
			for o := c.FirstChild; o != nil && len(out) < maxListBoxItems; o = o.NextSibling {
				if o.IsHTMLElement("option") {
					out = append(out, o)
				}
			}
		}
	}
	return out
}

// listBox returns n's box if n is a list box laid out as a replaced
// select, and its row height.
func (t *Tree) listBox(n *dom.Node) (*Box, float64, bool) {
	if t == nil || n == nil || !IsListBox(n) {
		return nil, 0, false
	}
	b := t.boxOf[n]
	if b == nil || b.repl == nil || b.repl.kind != replSelect || b.Style == nil || t.lc == nil {
		return nil, 0, false
	}
	rowH := t.lc.font(b.Style).normalLineHeight()
	if !(rowH > 0) || rowH > 1e4 {
		return nil, 0, false
	}
	return b, rowH, true
}

// listBoxContent returns the content box size of list box b.
func listBoxContent(b *Box) (w, h float64) {
	return math.Max(0, b.W-b.border.H()-b.padding.H()), math.Max(0, b.H-b.border.V()-b.padding.V())
}

// listBoxMaxScroll returns the largest scroll offset of list box b.
func listBoxMaxScroll(b *Box, rowH float64, items int) float64 {
	_, ch := listBoxContent(b)
	return math.Max(0, float64(items)*rowH-ch)
}

// ListBoxMetrics returns the row height of list box n and the number of
// rows that fit its content box (at least 1); ok is false if n is not a
// laid-out list box.
func (t *Tree) ListBoxMetrics(n *dom.Node) (rowH float64, visible int, ok bool) {
	b, rowH, ok := t.listBox(n)
	if !ok {
		return 0, 0, false
	}
	_, ch := listBoxContent(b)
	return rowH, max(1, int(ch/rowH)), true
}

// ListBoxItemAt returns the index in ListBoxItems(n) of the row at point
// (lx, ly) in n's border-box coordinates (as HitTest reports them), or -1
// if the point is not over a row (padding, the scrollbar, below the last
// row). Points above or below the content box give -2 and -3 (the
// engine's drag selection scrolls then).
func (t *Tree) ListBoxItemAt(n *dom.Node, lx, ly float64, items int) int {
	b, rowH, ok := t.listBox(n)
	if !ok {
		return -1
	}
	cw, ch := listBoxContent(b)
	x := lx - b.border.Left - b.padding.Left
	y := ly - b.border.Top - b.padding.Top
	switch {
	case y < 0:
		return -2
	case y >= ch:
		return -3
	case x < 0 || x >= cw || listBoxMaxScroll(b, rowH, items) > 0 && x >= cw-scrollbarW:
		return -1
	}
	i := int((y + b.scrollY()) / rowH)
	if i < 0 || i >= items {
		return -1
	}
	return i
}

// setListBoxScroll sets the scroll offset of list box n (SetScroll);
// false if n is not a list box.
func (t *Tree) setListBoxScroll(n *dom.Node, y float64) bool {
	b, rowH, ok := t.listBox(n)
	if !ok {
		return false
	}
	b.setScrollPos(0, clampRange(y, 0, listBoxMaxScroll(b, rowH, len(ListBoxItems(n)))))
	return true
}

// listBoxScrollInfo is ScrollInfo for a list box.
func (t *Tree) listBoxScrollInfo(n *dom.Node) (sw, sh, cw, ch float64, ok bool) {
	b, rowH, ok := t.listBox(n)
	if !ok {
		return 0, 0, 0, 0, false
	}
	cw, ch = listBoxContent(b)
	return cw, math.Max(ch, float64(len(ListBoxItems(n)))*rowH), cw, ch, true
}

// listBoxSelBg is the background of selected options while the list box
// does not have focus (Chromium's inactive list box selection).
var (
	listBoxSelBgLight = css.Color{R: 0xce, G: 0xce, B: 0xce, A: 255}
	listBoxSelBgDark  = css.Color{R: 0x54, G: 0x54, B: 0x54, A: 255}
	listBoxSelFgLight = css.Color{R: 0x10, G: 0x10, B: 0x10, A: 255}
	listBoxSelFgDark  = css.Color{R: 0xff, G: 0xff, B: 0xff, A: 255}
	listBoxDisabled   = css.Color{R: 0x80, G: 0x80, B: 0x80, A: 255}
	white             = css.Color{R: 0xff, G: 0xff, B: 0xff, A: 255}
)

// paintListBox paints the rows of list box b into its content box.
func (p *painter) paintListBox(b *Box, content geom.Rect) {
	n := b.Node
	rowH := 0.0
	if p.t.lc != nil {
		rowH = p.t.lc.font(b.Style).normalLineHeight()
	}
	if n == nil || !(rowH > 0) || rowH > 1e4 {
		return
	}
	cs := b.Style
	items := ListBoxItems(n)
	dark := p.t.usedDark(cs)
	focused := n.HasState(dom.StateFocus)
	disabledSel := n.IsDisabled()
	sh := float64(len(items)) * rowH
	scroll := clampRange(b.scrollY(), 0, math.Max(0, sh-content.H()))
	first := int(scroll / rowH)
	textW := content.W()
	if sh > content.H()+0.5 {
		textW = math.Max(0, textW-scrollbarW)
	}
	for i := first; i < len(items); i++ {
		y := content.Min.Y + float64(i)*rowH - scroll
		if y >= content.Max.Y {
			break
		}
		it := items[i]
		row := geom.RectXYWH(content.Min.X, y, textW, rowH)
		col := cs.Color
		var ocs *css.ComputedStyle
		if p.t.r != nil {
			ocs = p.t.r.Style(it)
		}
		if ocs != nil {
			col = ocs.Color
			if ocs.BackgroundColor.A > 0 {
				p.c.FillRect(row, solid(ocs.BackgroundColor))
			}
		}
		label, indent := "", 2.0
		if it.IsHTMLElement("optgroup") {
			label, _ = it.GetAttribute("label")
		} else {
			label = it.OptionText()
			if it.Parent != nil && it.Parent.IsHTMLElement("optgroup") {
				indent = 2 + 16
			}
			if it.Selected() {
				switch {
				case focused && !disabledSel && !it.IsDisabled():
					p.c.FillRect(row, solid(p.t.ctl(cs).accentOf(cs)))
					col = white
				case dark:
					p.c.FillRect(row, solid(listBoxSelBgDark))
					col = listBoxSelFgDark
				default:
					p.c.FillRect(row, solid(listBoxSelBgLight))
					col = listBoxSelFgLight
				}
			}
		}
		if it.IsDisabled() || disabledSel {
			col = listBoxDisabled
		}
		if label != "" {
			tr := row
			tr.Min.X += indent
			p.c.Save()
			p.c.ClipRect(row)
			p.textLeft(cs, label, tr, col)
			p.c.Restore()
		}
	}
	if sh > content.H()+0.5 {
		p.drawBars(p.t.sb(cs), content, content.W(), sh, 0, scroll, false, true, nil)
	}
}

// listBoxSig adds what a list box paints from outside the box tree to a
// volatile signature: the rows' text and state, focus and scroll offset.
func listBoxSig(h *hasher, b *Box) bool {
	n := b.Node
	items := ListBoxItems(n)
	if len(items) > 1000 {
		return false
	}
	if n.HasState(dom.StateFocus) {
		h.wb(0x51)
	}
	h.wu(math.Float64bits(b.scrollY()))
	for _, it := range items {
		if it.IsHTMLElement("optgroup") {
			l, _ := it.GetAttribute("label")
			h.ws(l)
			continue
		}
		h.ws(it.OptionText())
		switch {
		case it.Selected() && it.IsDisabled():
			h.wb(3)
		case it.Selected():
			h.wb(1)
		case it.IsDisabled():
			h.wb(2)
		default:
			h.wb(0)
		}
	}
	return true
}
