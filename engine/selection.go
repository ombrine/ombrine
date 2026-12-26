package engine

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout"
)

// Text selection in page content (outside form fields).
//
// The document's selection is the dom.Selection shared with webapi
// (window.getSelection()). Points map to text positions with
// layout.Tree.TextPositionAt, and layout paints the selection
// (Tree.Selection, ::selection colors). When layout finds no text near
// the point, the engine falls back to its own mapping: it takes the
// fragments of text nodes (Tree.ClientRects), distributes the node's
// rendered text over them by measuring with the node's font, and picks
// the nearest character.

// textPos is a boundary point in a text node (UTF-16 offset, as in DOM).
type textPos struct {
	node *dom.Node
	off  int
}

func (t textPos) valid() bool { return t.node != nil && t.node.IsConnected() }

// fragText is the part of a text node shown on one line fragment.
type fragText struct {
	rect       geom.Rect // document coordinates
	start, end int       // rune offsets into the node's data
}

// textLayout is the line layout of one text node.
type textLayout struct {
	node  *dom.Node
	runes []rune
	frags []fragText
	face  text.Face
	size  float64
	opts  text.ShapeOptions
	upper bool
	lower bool
}

func (tl *textLayout) measure(a, b int) float64 {
	if a >= b || tl.face == nil {
		return 0
	}
	s := string(tl.runes[a:b])
	switch {
	case tl.upper:
		s = strings.ToUpper(s)
	case tl.lower:
		s = strings.ToLower(s)
	}
	return text.Measure(tl.face, tl.size, collapseForMeasure(s), tl.opts)
}

func collapseForMeasure(s string) string {
	if !strings.ContainsAny(s, "\n\t\r") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		return r
	}, s)
}

func isCollapsible(r rune) bool { return r == ' ' || r == '\n' || r == '\t' || r == '\r' || r == '\f' }

// textLayoutOf computes the fragments of text node n (nil if not rendered).
func (ds *docState) textLayoutOf(t *layout.Tree, n *dom.Node) *textLayout {
	rects := t.ClientRects(n)
	if len(rects) == 0 || n.Parent == nil {
		return nil
	}
	cs := ds.res.Style(n.Parent)
	if cs == nil {
		return nil
	}
	tl := &textLayout{node: n, runes: []rune(n.Data)}
	st := text.StyleNormal
	switch cs.FontStyle.Kind {
	case css.FontStyleKindItalic:
		st = text.StyleItalic
	case css.FontStyleKindOblique:
		st = text.StyleOblique
	}
	tl.face = ds.fontDB().Match(cs.FontFamily, int(cs.FontWeight), st, int(cs.FontStretch))
	tl.size = cs.FontSize
	if tl.size <= 0 {
		tl.size = 16
	}
	if !cs.LetterSpacing.IsNormal() {
		tl.opts.LetterSpacing = cs.LetterSpacing.ResolvePx(tl.size)
	}
	tl.upper = cs.TextTransform == css.TextTransformUppercase
	tl.lower = cs.TextTransform == css.TextTransformLowercase
	collapse := cs.WhiteSpaceCollapse == css.WhiteSpaceCollapseCollapse
	// distribute the characters over the fragments
	i := 0
	skipWS := func() {
		if collapse {
			for i < len(tl.runes) && isCollapsible(tl.runes[i]) {
				i++
			}
		} else if i < len(tl.runes) && tl.runes[i] == '\n' {
			i++
		}
	}
	if collapse && (n.PrevSibling == nil || isBlockish(n.PrevSibling)) {
		skipWS()
	}
	for k, r := range rects {
		start := i
		if k == len(rects)-1 {
			tl.frags = append(tl.frags, fragText{rect: r, start: start, end: len(tl.runes)})
			break
		}
		// take characters while they fit the fragment's width
		w := r.W() + 0.5
		end := start
		for end < len(tl.runes) {
			if !collapse && tl.runes[end] == '\n' {
				break
			}
			next := end + 1
			if tl.measure(start, next) > w {
				break
			}
			end = next
		}
		if end == start && end < len(tl.runes) {
			end++
		}
		tl.frags = append(tl.frags, fragText{rect: r, start: start, end: end})
		i = end
		skipWS()
	}
	return tl
}

// isBlockByStyle reports whether n is a block-level boundary for
// selection (triple-click) based on its computed display value.
func (ds *docState) isBlockByStyle(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	if cs := ds.res.Style(n); cs != nil {
		if cs.Display.IsBlockLevel() {
			return true
		}
		if cs.Display.IsInlineLevel() || cs.Display.IsContents() {
			return false
		}
		if cs.Display.IsInternal() {
			switch cs.Display.Inner {
			case css.DisplayTableCell, css.DisplayTableCaption:
				return true
			}
		}
	}
	return isBlockish(n)
}

func isBlockish(n *dom.Node) bool {
	if n.Type != dom.ElementNode {
		return false
	}
	switch n.LocalName {
	case "br", "p", "div", "li", "ul", "ol", "table", "tr", "td", "h1", "h2", "h3", "h4", "h5", "h6", "pre", "blockquote", "section", "article", "header", "footer", "nav", "aside", "main", "hr", "dl", "dt", "dd", "form", "figure":
		return true
	}
	return false
}

// xToOffset returns the rune offset in fragment f nearest to document x.
func (tl *textLayout) xToOffset(f fragText, x float64) int {
	if x <= f.rect.Min.X {
		return f.start
	}
	if x >= f.rect.Max.X {
		return f.end
	}
	best, bestD := f.start, math.Inf(1)
	for i := f.start; i <= f.end; i++ {
		px := f.rect.Min.X + tl.measure(f.start, i)
		if d := math.Abs(px - x); d < bestD {
			best, bestD = i, d
		} else if px > x {
			break
		}
	}
	return best
}

// offsetX returns the document x of rune offset i within fragment f.
func (tl *textLayout) offsetX(f fragText, i int) float64 {
	if i <= f.start {
		return f.rect.Min.X
	}
	if i >= f.end {
		return f.rect.Max.X
	}
	return math.Min(f.rect.Min.X+tl.measure(f.start, i), f.rect.Max.X)
}

// runeToUTF16 converts a rune offset into s to a UTF-16 offset.
func runeToUTF16(r []rune, i int) int {
	n := 0
	for k := 0; k < i && k < len(r); k++ {
		n += max(1, utf16.RuneLen(r[k]))
	}
	return n
}

// utf16ToRune converts a UTF-16 offset to a rune offset.
func utf16ToRune(r []rune, off int) int {
	n := 0
	for k, c := range r {
		if n >= off {
			return k
		}
		l := utf16.RuneLen(c)
		if l < 0 {
			l = 1
		}
		n += l
	}
	return len(r)
}

// textNodesUnder collects the rendered text nodes under root (bounded).
func textNodesUnder(root *dom.Node, limit int) []*dom.Node {
	var out []*dom.Node
	root.Walk(func(n *dom.Node) bool {
		if len(out) >= limit {
			return false
		}
		if n.Type == dom.TextNode {
			if strings.TrimSpace(n.Data) != "" {
				out = append(out, n)
			}
			return false
		}
		if n.Type == dom.ElementNode {
			switch n.LocalName {
			case "script", "style", "template", "head", "title", "select", "textarea", "input":
				return false
			case "noscript":
				return noscriptShown(n) // descend only into shown content
			}
		}
		return true
	})
	return out
}

// noscriptShown reports whether a <noscript> element's content renders:
// when scripting is off for its document (JavaScript blocked for the
// site, a sandboxed or third-party frame), the parser builds it as
// ordinary markup and the UA sheet shows it, so selection, copy and
// editing must treat it as text (as agentapi_text.go does).
func noscriptShown(n *dom.Node) bool {
	return n.OwnerDocument != nil && !n.OwnerDocument.ScriptingEnabled
}

// textPosAt returns the text position nearest to the document point
// (x, y): the hit element's text if the point is on or beside a line of
// it, else the nearest line of an ancestor.
func (ds *docState) textPosAt(x, y float64) (textPos, bool) {
	t := ds.layoutTree()
	if t == nil {
		return textPos{}, false
	}
	if tn, off, ok := t.TextPositionAt(x, y); ok && tn != nil && tn.Type == dom.TextNode {
		return textPos{node: tn, off: off}, true
	}
	n, _ := t.HitTest(x, y)
	for n != nil && n.Type != dom.ElementNode {
		n = n.Parent
	}
	if n == nil {
		n = ds.doc.Body()
	}
	for level := 0; n != nil && level < 4; level++ {
		if pos, ok := ds.nearestTextIn(t, n, x, y); ok {
			return pos, true
		}
		n = n.Parent
		if n != nil && n.Type != dom.ElementNode {
			break
		}
	}
	return textPos{}, false
}

func (ds *docState) nearestTextIn(t *layout.Tree, root *dom.Node, x, y float64) (textPos, bool) {
	var best textPos
	bestD := math.Inf(1)
	found := false
	for _, tn := range textNodesUnder(root, 3000) {
		tl := ds.textLayoutOf(t, tn)
		if tl == nil {
			continue
		}
		for _, f := range tl.frags {
			r := f.rect
			var dy float64
			switch {
			case y < r.Min.Y:
				dy = r.Min.Y - y
			case y > r.Max.Y:
				dy = y - r.Max.Y
			}
			var dx float64
			switch {
			case x < r.Min.X:
				dx = r.Min.X - x
			case x > r.Max.X:
				dx = x - r.Max.X
			}
			// lines the pointer is vertically on win over horizontal distance
			d := dy*1000 + dx
			if d < bestD {
				bestD = d
				best = textPos{node: tn, off: runeToUTF16(tl.runes, tl.xToOffset(f, x))}
				found = true
			}
		}
	}
	return best, found
}

// selectable reports whether CSS user-select allows selecting text in n.
// Per CSS UI 4, user-select is non-inherited ("auto" resolves to the
// parent's used value), while an explicit "text", "all" or "contain"
// overrides an ancestor's "none".
func (ds *docState) selectable(n *dom.Node) bool {
	for depth := 0; n != nil && depth < 64; depth++ {
		if n.Type == dom.ElementNode {
			if cs := ds.res.Style(n); cs != nil && cs.UserSelect != css.UserSelectAuto {
				return cs.UserSelect != css.UserSelectNone
			}
		}
		n = n.Parent
	}
	return true
}

// selectionMouseDown starts a content selection (left button, default not
// prevented, not on a form control).
func (ds *docState) selectionMouseDown(target *dom.Node) {
	in := &ds.in
	sel := ds.doc.Selection()
	if target != nil && (isTextControl(focusableAncestor(target)) || selectAncestor(target) != nil) {
		sel.RemoveAllRanges()
		return
	}
	x, y := in.mx+ds.scrollX, in.my+ds.scrollY
	pos, ok := ds.textPosAt(x, y)
	if h := editingHost(target); h != nil && (!ok || editingHost(pos.node) != h) {
		// a press in an editing host away from its text (or in an empty
		// one) still puts the caret in it
		if !in.mods.Shift() || sel.Range() == nil {
			ds.ceMouseDownCaret(h)
		}
		return
	}
	if !ok || !ds.selectable(pos.node.Parent) {
		if !in.mods.Shift() {
			sel.RemoveAllRanges()
		}
		return
	}
	if in.mods.Shift() && sel.Range() != nil {
		an, ao := sel.Anchor()
		_ = sel.SetBaseAndExtent(an, ao, pos.node, pos.off)
		in.selAnchor = textPos{an, ao}
		in.selDragging = true
		return
	}
	switch {
	case in.clickCount == 2:
		ds.selectWordAt(pos)
		in.selDragging = false
	case in.clickCount >= 3:
		blk := pos.node.Parent
		host := editingHost(pos.node)
		for blk != nil && blk.Type == dom.ElementNode && blk != host && !ds.isBlockByStyle(blk) && blk.Parent != nil && blk.Parent.Type == dom.ElementNode {
			blk = blk.Parent
		}
		if blk != nil {
			_ = sel.SelectAllChildren(blk)
		}
		in.selDragging = false
	default:
		ev := dom.NewEvent("selectstart", true, true)
		if !ds.dispatch(pos.node, ev) || !ds.current() {
			return
		}
		_ = sel.Collapse(pos.node, pos.off)
		in.selAnchor = pos
		in.selDragging = true
	}
	ds.p.dirty = true
}

// selectionMouseMove extends the selection while dragging.
func (ds *docState) selectionMouseMove() {
	in := &ds.in
	if !in.selDragging || !in.selAnchor.valid() {
		return
	}
	pos, ok := ds.textPosAt(in.mx+ds.scrollX, in.my+ds.scrollY)
	if !ok {
		return
	}
	sel := ds.doc.Selection()
	an, ao := sel.Anchor()
	fn, fo := sel.Focus()
	if fn == pos.node && fo == pos.off && an == in.selAnchor.node && ao == in.selAnchor.off {
		return
	}
	_ = sel.SetBaseAndExtent(in.selAnchor.node, in.selAnchor.off, pos.node, pos.off)
	ds.p.dirty = true
}

// selectWordAt selects the word around pos.
func (ds *docState) selectWordAt(pos textPos) {
	r := []rune(pos.node.Data)
	i := utf16ToRune(r, pos.off)
	a, b := i, i
	for a > 0 && isWordRune(r[a-1]) {
		a--
	}
	for b < len(r) && isWordRune(r[b]) {
		b++
	}
	if a == b && b < len(r) && !unicode.IsSpace(r[b]) {
		b++
	}
	_ = ds.doc.Selection().SetBaseAndExtent(pos.node, runeToUTF16(r, a), pos.node, runeToUTF16(r, b))
	ds.p.dirty = true
}

// selectAll selects the selectable content of the document body (Ctrl+A
// outside text fields), excluding leading and trailing user-select: none
// subtrees as Chromium does.
func (ds *docState) selectAll() {
	root := ds.doc.Body()
	if root == nil {
		root = ds.doc.DocumentElement()
	}
	if root == nil {
		return
	}
	var first, last *dom.Node
	count := 0
	root.Walk(func(n *dom.Node) bool {
		count++
		if count > 200000 {
			return false
		}
		if n.Type == dom.ElementNode {
			switch n.LocalName {
			case "script", "style", "template", "head":
				return false
			case "noscript":
				return noscriptShown(n)
			}
			if cs := ds.res.Style(n); cs != nil && cs.Display.Outer == css.DisplayOuterNone {
				return false
			}
			return true
		}
		if n.Type != dom.TextNode || n.Data == "" || !ds.selectable(n.Parent) {
			return false
		}
		pre := false
		if n.Parent != nil {
			if cs := ds.res.Style(n.Parent); cs != nil && cs.WhiteSpaceCollapse != css.WhiteSpaceCollapseCollapse {
				pre = true
			}
		}
		if !pre && strings.TrimSpace(n.Data) == "" {
			return false
		}
		if first == nil {
			first = n
		}
		last = n
		return false
	})
	sel := ds.doc.Selection()
	if first == nil {
		sel.RemoveAllRanges()
	} else {
		endOff := len(utf16.Encode([]rune(last.Data)))
		_ = sel.SetBaseAndExtent(first, 0, last, endOff)
	}
	ds.p.dirty = true
}

// selectedText returns the selection as text for the clipboard: rendered
// text of the selected text nodes, whitespace collapsed (except in
// preformatted content), with line breaks between blocks.
func (ds *docState) selectedText() string {
	sel := ds.doc.Selection()
	r := sel.Range()
	if r == nil || r.Collapsed() {
		return ""
	}
	var b strings.Builder
	sn, so, en, eo := r.StartContainer(), r.StartOffset(), r.EndContainer(), r.EndOffset()
	root := r.CommonAncestorContainer()
	needNL := false
	space := false // collapsible white space seen since the last text: one space before the next
	count := 0
	root.Walk(func(n *dom.Node) bool {
		count++
		if count > 200000 || b.Len() > 4<<20 {
			return false
		}
		if n.Type == dom.ElementNode {
			switch n.LocalName {
			case "script", "style", "template", "head":
				return false
			case "noscript":
				if !noscriptShown(n) {
					return false
				}
			}
			if isBlockish(n) && r.IntersectsNode(n) && b.Len() > 0 {
				needNL = true
			}
			return true
		}
		if n.Type != dom.TextNode || !r.IntersectsNode(n) || !ds.selectable(n.Parent) {
			return false
		}
		s := n.Data
		u := utf16.Encode([]rune(s))
		a, z := 0, len(u)
		if n == sn {
			a = min(so, len(u))
		}
		if n == en {
			z = min(eo, len(u))
		}
		if a >= z {
			return false
		}
		s = string(utf16.Decode(u[a:z]))
		pre := false
		if n.Parent != nil {
			if cs := ds.res.Style(n.Parent); cs != nil && cs.WhiteSpaceCollapse != css.WhiteSpaceCollapseCollapse {
				pre = true
			}
		}
		trail := false
		if !pre {
			lead, last := isCollapsible(rune(u[a])), isCollapsible(rune(u[z-1]))
			s = strings.Join(strings.Fields(s), " ")
			if s == "" || lead {
				space = space || b.Len() > 0
			}
			if s == "" {
				return false
			}
			if space && !needNL {
				s = " " + s
			}
			trail = last // "one <a>two</a>": the space after "one" separates it
		}
		space = trail
		if needNL {
			cur := b.String()
			b.Reset()
			b.WriteString(strings.TrimRight(cur, " "))
			b.WriteByte('\n')
			s = strings.TrimLeft(s, " ")
			needNL = false
		}
		b.WriteString(s)
		return false
	})
	out := strings.TrimSpace(b.String())
	if !utf8.ValidString(out) {
		out = strings.ToValidUTF8(out, "\uFFFD")
	}
	return out
}

// copySelection runs the copy command on the page selection (Ctrl+C):
// the copy ClipboardEvent, then the selected text and HTML unless the page
// canceled it (clipevents.go).
func (ds *docState) copySelection() bool { return ds.clipCopySelection(false) }

// syncSelection hands the selection to layout for painting (nil when
// nothing is selected or a text field shows its own selection).
func (ds *docState) syncSelection(t *layout.Tree) {
	if t == nil {
		return
	}
	ds.syncFind(t) // find-in-page highlights (find.go)
	t.Selection = nil
	r := ds.doc.Selection().Range()
	if r == nil || r.Collapsed() {
		return
	}
	if f := ds.doc.Focused(); f != nil && isTextControl(f) {
		return
	}
	t.Selection = &layout.Selection{StartNode: r.StartContainer(), StartOffset: r.StartOffset(),
		EndNode: r.EndContainer(), EndOffset: r.EndOffset()}
}
