package textgrid

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
)

// isControl reports the form controls that are drawn lynx-style.
func isControl(n *dom.Node) bool {
	switch {
	case n.IsHTMLElement("input"):
		return n.InputType() != "hidden"
	case n.IsHTMLElement("select"), n.IsHTMLElement("button"):
		return true
	}
	return false
}

func textType(t string) bool {
	switch t {
	case "text", "search", "url", "tel", "email", "password", "number", "", "date", "time", "datetime-local",
		"month", "week", "color", "range":
		return true
	}
	return false
}

// kindOf classifies an interactive element; ok is false for elements
// that are not interactive.
func kindOf(n *dom.Node) (ElemKind, bool) {
	if n.Namespace != dom.NamespaceHTML {
		if n.Namespace == dom.NamespaceSVG && n.LocalName == "a" && n.IsFocusableByDefault() {
			return ElemLink, true
		}
		return 0, false
	}
	switch n.LocalName {
	case "a", "area":
		if n.HasAttribute("href") {
			return ElemLink, true
		}
	case "iframe", "frame":
		// frames are not painted in text mode: a link to the document
		if u := n.ResolveURLAttr("src"); strings.HasPrefix(u, "http:") || strings.HasPrefix(u, "https:") || strings.HasPrefix(u, "file:") {
			return ElemLink, true
		}
	case "input":
		switch t := n.InputType(); t {
		case "hidden":
			return 0, false
		case "checkbox":
			return ElemCheckbox, true
		case "radio":
			return ElemRadio, true
		case "submit", "reset", "button", "image":
			return ElemButton, true
		case "file":
			return ElemFile, true
		default:
			return ElemText, true
		}
	case "textarea":
		return ElemTextArea, true
	case "select":
		return ElemSelect, true
	case "button":
		return ElemButton, true
	case "summary":
		if n.IsFocusableByDefault() {
			return ElemOther, true
		}
	}
	if n.IsContentEditable() && (n.Parent == nil || !n.Parent.IsContentEditable()) {
		return ElemTextArea, true
	}
	if v, ok := n.GetAttribute("tabindex"); ok {
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 {
			return ElemOther, true
		}
	}
	switch n.GetAttr("role") {
	case "button", "link", "checkbox", "tab", "menuitem", "option", "switch":
		return ElemOther, true
	}
	return 0, false
}

func clipText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		r := []rune(s)
		s = string(r[:n])
	}
	return s
}

// elems collects the interactive elements, marks their cells and draws
// the form controls.
func (r *renderer) elems() {
	g := r.g
	focused := r.doc.Focused()
	links := 0
	var empty []int // elements showing no text (labelEmpty)
	k := 0
	r.doc.Walk(func(n *dom.Node) bool {
		if k++; k > 1000000 {
			return false
		}
		if n.IsHTMLElement("img") {
			r.image(n)
		}
		return true
	})
	r.doc.Walk(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return true
		}
		if len(g.Elems) >= maxElems {
			return false
		}
		kind, ok := kindOf(n)
		if !ok {
			return true
		}
		cs := r.res.Style(n)
		if cs == nil || cs.Visibility != css.VisibilityVisible || cs.PointerEvents == css.PointerEventsNone && kind == ElemLink ||
			r.transparent(n) {
			return kind != ElemSelect
		}
		e := Elem{Kind: kind, Node: n, MaxLength: -1, Focus: n == focused}
		var rects []Rect
		if kind == ElemLink || kind == ElemOther {
			for _, cr := range r.tree.ClientRects(n) {
				if rr := g.clip(cellRect(cr)); !rr.Empty() {
					rects = append(rects, rr)
				}
				if len(rects) > 64 {
					break
				}
			}
		} else if bb, ok := r.tree.BorderBox(n); ok && !bb.Empty() && bb.W() > 2 && bb.H() > 2 {
			// (a control of 1-2 px is visually hidden: sr-only)
			if rr := g.clip(cellRect(bb)); !rr.Empty() {
				rects = append(rects, rr)
			}
		}
		if n.IsHTMLElement("area") {
			rects = nil // image maps: listed, no cells
		}
		frame := n.IsHTMLElement("iframe") || n.IsHTMLElement("frame")
		if frame {
			if len(rects) == 0 || rects[0].C1-rects[0].C0 < 3 || rects[0].R1-rects[0].R0 < 1 {
				return true // hidden frames (trackers) are not listed
			}
			rects = []Rect{{C0: rects[0].C0, R0: rects[0].R0, C1: rects[0].C1, R1: rects[0].R0 + 1}}
		}
		if len(rects) > 0 && kind != ElemLink && kind != ElemOther && r.covered(n, rects[0]) {
			rects = nil // under an opaque overlay (a dialog)
		}
		if len(rects) == 0 && kind != ElemLink {
			return kind != ElemSelect
		}
		e.Rects = rects
		idx := int32(len(g.Elems) + 1)
		switch kind {
		case ElemLink:
			links++
			e.N = links
			e.URL = n.ResolveURLAttr("href")
			if frame {
				e.URL = n.ResolveURLAttr("src")
			} else if e.URL == "" {
				e.URL = strings.TrimSpace(n.GetAttr("href"))
			}
			e.Target = n.GetAttr("target")
			e.Download = n.HasAttribute("download")
		default:
			r.control(&e, cs)
		}
		e.Label = accLabel(n)
		if frame {
			l := e.Label
			if l == "" {
				if u, err := url.Parse(e.URL); err == nil && u.Host != "" {
					l = u.Host
				} else {
					l = clipText(e.URL, 60)
				}
			}
			e.Label = "frame: " + l
		}
		for _, rr := range rects {
			for row := rr.R0; row < rr.R1; row++ {
				for c := rr.C0; c < rr.C1; c++ {
					g.Cells[row*g.Cols+c].Elem = idx
				}
			}
		}
		if kind == ElemLink || kind == ElemOther || kind == ElemButton && n.IsHTMLElement("button") {
			e.Text = clipText(r.cellsText(rects), 500)
			if kind == ElemButton {
				e.Text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(e.Text), "["), "]"))
			}
		}
		if strings.TrimSpace(e.Text) == "" && len(rects) > 0 && (kind == ElemLink || kind == ElemOther || kind == ElemButton) &&
			(kind == ElemButton || !r.covered(n, rects[0])) {
			empty = append(empty, len(g.Elems))
		}
		if e.Focus {
			g.Focus = len(g.Elems)
		}
		g.Elems = append(g.Elems, e)
		return kind != ElemSelect // options are listed in the element
	})
	// labels last, so that they run on only into cells no element uses
	for _, i := range empty {
		r.labelEmpty(&g.Elems[i], int32(i+1))
	}
}

// maxHitTests bounds the overlay tests of a rendering.
const maxHitTests = 3000

// covered reports whether the middle of rr (a cell rectangle of element
// n) is under an opaque box that is neither n's ancestor nor inside it:
// a dialog or banner painted over the element, whose text the painter
// has already hidden. Controls and labels drawn by elems must not show
// through either.
func (r *renderer) covered(n *dom.Node, rr Rect) bool {
	if r.hits++; r.hits > maxHitTests {
		return false
	}
	x := (float64(rr.C0+rr.C1) / 2) * CellW
	y := (float64(rr.R0+rr.R1) / 2) * CellH
	hit, _ := r.tree.HitTest(x, y)
	if hit == nil || hit == n || n.Contains(hit) || hit.Contains(n) {
		return false
	}
	for d, e := 0, hit; e != nil && d < 64; d, e = d+1, e.Parent {
		if e.Contains(n) {
			return false // a common ancestor: nothing opaque on the way
		}
		if e.Type != dom.ElementNode {
			continue
		}
		if cs := r.res.Style(e); cs != nil && cs.BackgroundColor.A >= 230 {
			return true
		}
	}
	return false
}

// transparent reports an element under opacity 0 (itself or an
// ancestor): hidden controls overlaid on a styled label, as Wikipedia's
// menu checkboxes.
func (r *renderer) transparent(n *dom.Node) bool {
	for d := 0; n != nil && n.Type == dom.ElementNode && d < 64; d++ {
		if cs := r.res.Style(n); cs != nil && cs.Opacity < 0.05 {
			return true
		}
		n = n.Parent
	}
	return false
}

// cellsText returns the characters in the cells of rects.
func (r *renderer) cellsText(rects []Rect) string {
	var b strings.Builder
	for i, rr := range rects {
		if i > 0 {
			b.WriteByte(' ')
		}
		for row := rr.R0; row < rr.R1; row++ {
			if row > rr.R0 {
				b.WriteByte(' ')
			}
			for c := rr.C0; c < rr.C1; c++ {
				cell := r.g.Cells[row*r.g.Cols+c]
				if cell.R != 0 {
					b.WriteRune(cell.R)
				} else if cell.W == 0 && cell.Line == 0 && !(c > 0 && r.g.Cells[row*r.g.Cols+c-1].W == 2) {
					b.WriteByte(' ')
				}
			}
			if b.Len() > 4000 {
				return b.String()
			}
		}
	}
	return b.String()
}

// accLabel returns an element's label for when it shows no text.
func accLabel(n *dom.Node) string {
	for _, a := range []string{"aria-label", "title", "alt", "value"} {
		if v := strings.TrimSpace(n.GetAttr(a)); v != "" {
			return clipText(v, 200)
		}
	}
	// an image inside (icon links)
	var alt string
	k := 0
	n.Walk(func(c *dom.Node) bool {
		k++
		if alt != "" || k > 200 {
			return false
		}
		if c.Type == dom.ElementNode {
			if v := strings.TrimSpace(c.GetAttr("alt")); v != "" && c.IsHTMLElement("img") {
				alt = v
			} else if v := strings.TrimSpace(c.GetAttr("aria-label")); v != "" {
				alt = v
			} else if v := strings.TrimSpace(c.GetAttr("title")); v != "" {
				alt = v
			} else if c.Namespace == dom.NamespaceSVG && c.LocalName == "title" {
				alt = strings.TrimSpace(c.TextContent())
			}
		}
		return true
	})
	return clipText(alt, 200)
}

// labelEmpty writes the label of an element that shows no text (an icon
// link or button: "[label]"). The label may run on into blank cells to
// the right of the element, which then belong to it; with no room for a
// bracketed label a "*" marks the element.
func (r *renderer) labelEmpty(e *Elem, idx int32) {
	g := r.g
	rr := e.Rects[0]
	row := rr.R0 + (rr.R1-rr.R0-1)/2
	if rr.C1 <= rr.C0 || row < 0 || row >= g.Rows {
		return
	}
	if e.Kind == ElemButton && rr.C1-rr.C0 >= 3 && g.Cells[row*g.Cols+rr.C0].R == '[' {
		// an icon button: the label between its brackets
		c := rr.C0 + 1
		for _, ch := range e.Label {
			if c+cellWidthOf(ch) > rr.C1-1 {
				break
			}
			c += r.put(c, row, ch, 0)
		}
		return
	}
	lbl := []rune(e.Label)
	generic := false
	if len(lbl) == 0 && e.Kind == ElemLink {
		lbl, generic = []rune("link"), true
	}
	// room: the element's cells plus the blank cells after them
	end := rr.C1
	for end < g.Cols && end-rr.C0 < len(lbl)+2 {
		c := g.Cells[row*g.Cols+end]
		if c.R != 0 || c.Line != 0 || c.Elem != 0 || end > 0 && g.Cells[row*g.Cols+end-1].W == 2 {
			break
		}
		end++
	}
	text := []rune{'*'}
	if len(lbl) > 0 && end-rr.C0 >= 3 {
		w := 0
		k := 0
		for k < len(lbl) && w+cellWidthOf(lbl[k]) <= end-rr.C0-2 {
			w += cellWidthOf(lbl[k])
			k++
		}
		if k == len(lbl) || k >= 3 && !generic {
			text = append(append([]rune{'['}, lbl[:k]...), ']')
		}
	}
	c := rr.C0
	for _, ch := range text {
		cw := cellWidthOf(ch)
		if c+cw > end {
			break
		}
		r.put(c, row, ch, 0)
		for k := c; k < c+cw; k++ {
			g.Cells[row*g.Cols+k].Elem = idx
		}
		c += cw
	}
	if c > rr.C1 {
		e.Rects = append(e.Rects, Rect{C0: rr.C1, R0: row, C1: c, R1: row + 1})
	}
}

func cellWidthOf(r rune) int {
	if w := runeWidth(r); w > 0 {
		return w
	}
	return 1
}

// put writes a character into cell (c, row), keeping its colours unless
// attr asks otherwise.
func (r *renderer) put(c, row int, ch rune, attr Attr) int {
	g := r.g
	w := cellWidthOf(ch)
	if c < 0 || row < 0 || row >= g.Rows || c+w > g.Cols {
		return w
	}
	i := row*g.Cols + c
	cell := &g.Cells[i]
	cell.R, cell.W = ch, uint8(w)
	cell.Attr = cell.Attr&^(Bold|Italic|Underline|Strike|Dim) | attr
	cell.Line = 0
	if g.Comb != nil {
		delete(g.Comb, i)
	}
	if w == 2 {
		g.Cells[i+1].R, g.Cells[i+1].W, g.Cells[i+1].Line = 0, 0, 0
	}
	return w
}

// control fills in a form control's state and draws it into its cells:
// text fields [value___], checkboxes [x], radios (*), selects [label v],
// buttons [label].
func (r *renderer) control(e *Elem, cs *css.ComputedStyle) {
	n := e.Node
	e.Disabled = n.IsDisabled()
	e.Name = n.GetAttr("name")
	if n.IsHTMLElement("input") {
		e.Type = n.InputType()
	}
	b := e.Rects[0]
	row := b.R0 + (b.R1-b.R0-1)/2
	if e.Kind == ElemTextArea {
		row = b.R0
	}
	inner := Rect{C0: b.C0, R0: row, C1: b.C1, R1: row + 1}
	_, bw, _, _ := r.tree.BoxEdges(n)
	brackets := bw[3] > 0 && bw[1] > 0 && b.C1-b.C0 >= 3
	if brackets && e.Kind != ElemTextArea {
		inner.C0++
		inner.C1--
	}
	var attr Attr
	if e.Disabled {
		attr = Dim
	}
	open, close := '[', ']'
	switch e.Kind {
	case ElemText, ElemFile:
		e.Value = n.Value()
		e.ReadOnly = n.HasAttribute("readonly")
		e.Placeholder = clipText(n.GetAttr("placeholder"), 200)
		if v, ok := n.GetAttribute("maxlength"); ok {
			if m, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && m >= 0 {
				e.MaxLength = m
			}
		}
		e.Field = inner
		if e.Kind == ElemFile {
			break // layout draws "No file chosen"
		}
		shown, fattr := e.Value, attr
		if e.Type == "password" {
			shown = strings.Repeat("*", utf8.RuneCountInString(e.Value))
		}
		if shown == "" && e.Placeholder != "" {
			shown, fattr = e.Placeholder, attr|Dim
		}
		c := inner.C0
		for _, ch := range shown {
			if c+cellWidthOf(ch) > inner.C1 {
				break
			}
			c += r.put(c, row, ch, fattr|Underline)
		}
		for ; c < inner.C1; c++ {
			r.put(c, row, '_', attr)
		}
	case ElemTextArea:
		e.Value, e.Type = n.Value(), "textarea"
		if !n.IsHTMLElement("textarea") {
			e.Value, e.Type = n.TextContent(), "contenteditable"
		}
		e.ReadOnly = n.HasAttribute("readonly")
		e.Placeholder = clipText(n.GetAttr("placeholder"), 200)
		e.Field = Rect{C0: b.C0 + 1, R0: b.R0 + 1, C1: b.C1 - 1, R1: b.R1 - 1}
		if e.Field.Empty() {
			e.Field = b
		}
		if bw[1] == 0 && bw[3] == 0 {
			// a borderless text area (a one-line search box): marked
			// like a text field, its text (painted) underlined and the
			// rest of its first row a ____ line
			e.Field = Rect{C0: b.C0, R0: b.R0, C1: b.C1, R1: b.R1}
			for c := b.C0; c < b.C1; c++ {
				cell := &r.g.Cells[b.R0*r.g.Cols+c]
				if cell.R == 0 && cell.Line == 0 && !(c > 0 && r.g.Cells[b.R0*r.g.Cols+c-1].W == 2) {
					r.put(c, b.R0, '_', attr)
				} else {
					cell.Attr |= Underline
				}
			}
		}
		brackets = false
	case ElemCheckbox, ElemRadio:
		e.Checked = n.Checked()
		mark := ' '
		if e.Checked {
			mark = 'x'
			if e.Kind == ElemRadio {
				mark = '*'
			}
		}
		if e.Kind == ElemRadio {
			open, close = '(', ')'
		}
		for c := inner.C0; c < inner.C1; c++ {
			r.put(c, row, ' ', attr)
			r.g.Cells[row*r.g.Cols+c].BG = 0
		}
		r.put(inner.C0+(inner.C1-inner.C0-1)/2, row, mark, attr|Bold)
		if !brackets && b.C1-b.C0 < 3 {
			// no room for brackets: the mark alone
			r.put(b.C0, row, mark, attr|Bold)
		}
	case ElemSelect:
		e.Multiple = n.IsMultipleSelect()
		group := ""
		for _, o := range n.Options() {
			if len(e.Options) >= 2000 {
				break
			}
			if p := o.Parent; p != nil && p.IsHTMLElement("optgroup") {
				group = clipText(p.GetAttr("label"), 100)
			} else {
				group = ""
			}
			e.Options = append(e.Options, Option{Label: clipText(o.OptionText(), 200), Selected: o.Selected(),
				Disabled: o.IsDisabled(), Group: group})
		}
		if so := n.SelectedOption(); so != nil {
			e.Value = clipText(so.OptionText(), 200)
		}
		e.Field = inner
		if !e.Multiple && b.R1-b.R0 <= 2 {
			c := inner.C0
			for _, ch := range e.Value {
				if c+cellWidthOf(ch) > inner.C1-1 {
					break
				}
				c += r.put(c, row, ch, attr)
			}
			for ; c < inner.C1-1; c++ {
				r.put(c, row, ' ', attr)
			}
			if inner.C1-1 >= inner.C0 {
				r.put(inner.C1-1, row, 'v', attr)
			}
		}
	case ElemButton:
		if n.IsHTMLElement("input") {
			e.Value = n.GetAttr("value")
			if e.Value == "" {
				switch e.Type {
				case "submit":
					e.Value = "Submit"
				case "reset":
					e.Value = "Reset"
				case "image":
					e.Value = n.GetAttr("alt")
				}
			}
			e.Text = clipText(e.Value, 200)
		}
	}
	if brackets {
		for rr := b.R0; rr < b.R1; rr++ {
			o, cl := ' ', ' '
			if rr == row {
				o, cl = open, close
			}
			r.put(b.C0, rr, o, attr)
			r.put(b.C1-1, rr, cl, attr)
			r.g.Cells[rr*r.g.Cols+b.C0].Attr &^= Border
			r.g.Cells[rr*r.g.Cols+b.C1-1].Attr &^= Border
		}
	}
}

// image draws an image's alternative text as [alt] over its box (the
// layout's broken-image box holds the alt text plus a little room).
func (r *renderer) image(n *dom.Node) {
	if r.opts.Images {
		return
	}
	alt, has := n.GetAttribute("alt")
	alt = clipText(alt, 300)
	if !has || alt == "" {
		return
	}
	bb, ok := r.tree.BorderBox(n)
	if !ok || bb.Empty() {
		return
	}
	b := r.g.clip(cellRect(bb))
	if b.Empty() {
		return
	}
	row := b.R0 + (b.R1-b.R0-1)/2
	label := []rune("[" + alt + "]")
	w := 0
	for _, ch := range label {
		w += cellWidthOf(ch)
	}
	if w > b.C1-b.C0 {
		// keep the alt text the layout placed, add brackets if there is room
		return
	}
	c := b.C0
	for c2 := b.C0; c2 < b.C1; c2++ {
		r.put(c2, row, ' ', 0)
	}
	for _, ch := range label {
		c += r.put(c, row, ch, 0)
	}
}
