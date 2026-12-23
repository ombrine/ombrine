package engine

import (
	"math"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/platform"
	"browser/webapi"
)

// Caret browsing (F7 in Chrome): a blinking caret in ordinary page text,
// moved with the keyboard like the caret of an editing host. The caret is
// the document's selection (collapsed; Shift+movement extends it), so
// window.getSelection(), copying and the accessibility tree see it.
//
//   - Arrow keys move by character and line, Ctrl+Left/Right by word,
//     Home/End to the line edges, Ctrl+Home/End to the document edges;
//     Shift extends the selection. Hidden content (no box) is skipped.
//   - A click puts the caret at the text position under the pointer (the
//     ordinary click selection, selection.go).
//   - When the caret enters a link or another focusable element, focus
//     moves to it (and leaves it when the caret does), so Enter follows
//     a link the caret is in. Tab focuses the next focusable element
//     after the caret (Shift+Tab: before it) and brings the caret there.
//   - Text fields and editing hosts keep their own caret and keys.
//
// The movement reuses the editing machinery of editable.go with the body
// as the "host" (ceOwns accepts non-editable content of a non-editable
// host); while a move is computed, ceVisible only counts rendered leaves
// (inputState.cbStrict). The caret is painted as an engine overlay, so
// the tiled paint cache is bypassed while caret browsing is on.

// SetCaretBrowsing turns caret browsing on or off for the page, its
// frames and documents loaded later. Goroutine-safe.
func (p *Page) SetCaretBrowsing(on bool) {
	p.post("user-interaction", func() {
		if p.caretBrowse == on {
			return
		}
		p.caretBrowse = on
		for _, ds := range p.allDocs() {
			ds.in.cb = on
			ds.in.blinkStart = time.Now()
		}
		if ds := p.keyTarget(); on && ds != nil && !ds.unloaded && ds.doc.ReadyState != "loading" {
			ds.cbEnsureCaret(ds.doc.Focused())
		}
		p.dirty = true
	})
}

// CaretBrowsing reports whether caret browsing is on (loop goroutine
// only; for tests use Page.Do).
func (d *Doc) CaretBrowsing() bool { return d.ds != nil && d.ds.p.caretBrowse }

// CaretBrowsePos returns the caret of caret browsing (see caretBrowsePos).
func (d *Doc) CaretBrowsePos() (n *dom.Node, offset int, ok bool) {
	if d.ds == nil {
		return nil, 0, false
	}
	return d.ds.caretBrowsePos()
}

// cbRoot is the caret-browsing host: the body (the root element without
// one).
func (ds *docState) cbRoot() *dom.Node {
	if b := ds.doc.Body(); b != nil {
		return b
	}
	return ds.doc.DocumentElement()
}

// caretBrowsePos returns the caret-browsing caret: a text node and a
// UTF-16 offset in it (a container and child offset when no text node is
// adjacent to the caret). ok is false when caret browsing is off, there
// is no caret, or the caret belongs to a text field or an editing host
// (their own caret).
func (ds *docState) caretBrowsePos() (n *dom.Node, offset int, ok bool) {
	if !ds.in.cb {
		return nil, 0, false
	}
	p, valid := ds.cbCaret()
	if !valid {
		return nil, 0, false
	}
	if p.n.Type == dom.TextNode {
		return p.n, p.o, true
	}
	root := ds.cbRoot()
	if l := ceLeafAfter(root, p); l != nil && l.Type == dom.TextNode {
		return l, 0, true
	}
	if l := ceLeafBefore(root, p); l != nil && l.Type == dom.TextNode {
		return l, l.Length(), true
	}
	return p.n, p.o, true
}

// cbCaret returns the selection focus when it is a caret-browsing
// position: in the document, inside the root, not in editable content.
func (ds *docState) cbCaret() (cePos, bool) {
	p, ok := ds.caretPos()
	if !ok || p.n == nil || !p.n.IsConnected() || p.n.OwnerDocument != ds.doc {
		return cePos{}, false
	}
	root := ds.cbRoot()
	if root == nil || !root.IsInclusiveAncestorOf(p.n) || editingHost(p.n) != nil {
		return cePos{}, false
	}
	return p, true
}

// cbRendered reports whether leaf n has a box (caret browsing skips
// hidden content).
func (ds *docState) cbRendered(n *dom.Node) bool {
	t := ds.layoutTree()
	if t == nil {
		return true
	}
	if n.Type == dom.TextNode {
		return len(t.ClientRects(n)) > 0
	}
	return t.BoxOf(n) != nil
}

// cbEnsureCaret places a caret when there is none: at the start of the
// focused element, else at the first text in the viewport, else at the
// start of the document. It reports whether a caret exists.
func (ds *docState) cbEnsureCaret(f *dom.Node) bool {
	if _, ok := ds.cbCaret(); ok {
		return true
	}
	root := ds.cbRoot()
	if root == nil {
		return false
	}
	var pos cePos
	switch {
	case f != nil && f != root && root.IsInclusiveAncestorOf(f) && !isTextControl(f) && editingHost(f) == nil:
		pos = ceFirstPos(f)
	default:
		if tp, ok := ds.textPosAt(ds.scrollX+1, ds.scrollY+1); ok && root.IsInclusiveAncestorOf(tp.node) && editingHost(tp.node) == nil {
			pos = cePos{tp.node, tp.off}
		} else {
			pos = ceFirstPos(root)
		}
	}
	if pos.n == nil {
		return false
	}
	ds.collapse(pos)
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
	_, ok := ds.cbCaret()
	return ok
}

// caretBrowseKey handles a key while caret browsing is on and neither a
// text field nor an editing host has the keys; true if consumed.
func (ds *docState) caretBrowseKey(f *dom.Node, k platform.KeyEvent) bool {
	if f != nil && (isTextControl(f) || editingHost(f) != nil || f.IsHTMLElement("select")) {
		return false
	}
	if k.Mods.Alt() || k.Mods.Meta() {
		return false
	}
	switch k.Key {
	case "Tab":
		if k.Mods.Ctrl() {
			return false
		}
		return ds.cbTab(f, k.Mods.Shift())
	case "ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End":
	default:
		return false
	}
	if f != nil && f.IsHTMLElement("input") && f.InputType() == "radio" {
		return false // arrows move between radio buttons
	}
	if !ds.cbEnsureCaret(f) {
		return false
	}
	ds.cbMove(k.Key, k.Mods.Shift(), k.Mods.Ctrl())
	return true
}

// cbMove moves the caret (shift: extends the selection).
func (ds *docState) cbMove(key string, shift, ctrl bool) {
	root := ds.cbRoot()
	p, ok := ds.cbCaret()
	if !ok || root == nil {
		return
	}
	sel := ds.doc.Selection()
	an, ao := sel.Anchor()
	ds.in.cbStrict = true
	var np cePos
	func() {
		defer func() { ds.in.cbStrict = false }()
		switch key {
		case "ArrowLeft", "ArrowRight":
			fwd := key == "ArrowRight"
			if r := sel.Range(); !shift && r != nil && !r.Collapsed() {
				if fwd {
					np = cePos{r.EndContainer(), r.EndOffset()}
				} else {
					np = cePos{r.StartContainer(), r.StartOffset()}
				}
			} else if ctrl {
				np = ds.ceWordStep(root, p, fwd)
			} else {
				np = ds.ceStep(root, p, fwd)
			}
		case "ArrowUp", "ArrowDown":
			np = ds.cbLineMove(root, p, key == "ArrowDown")
		case "Home", "End":
			end := key == "End"
			switch {
			case ctrl && end:
				np = ds.cbEdge(root, false)
			case ctrl:
				np = ds.cbEdge(root, true)
			default:
				np = ds.ceLineEdge(root, p, end)
			}
		}
	}()
	if np.n == nil || !np.n.IsConnected() || !ceOwns(root, np.n) {
		return
	}
	if shift && an != nil {
		_ = sel.SetBaseAndExtent(an, ao, np.n, np.o)
	} else {
		ds.collapse(np)
	}
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
	ds.cbScrollIntoView()
	if !shift {
		ds.cbFollowFocus()
	}
}

// cbEdge returns the first (or last) rendered caret position of root.
func (ds *docState) cbEdge(root *dom.Node, first bool) cePos {
	if first {
		if l := ds.ceVisibleAfter(root, cePos{root, 0}); l != nil {
			if l.Type == dom.TextNode {
				return cePos{l, 0}
			}
			return cePos{l.Parent, l.Index()}
		}
		return ceFirstPos(root)
	}
	if l := ds.ceVisibleBefore(root, cePos{root, root.ChildCount()}); l != nil {
		if l.Type == dom.TextNode {
			return cePos{l, l.Length()}
		}
		return cePos{l.Parent, l.Index() + 1}
	}
	return ceLastPos(root)
}

// cbLineMaxSteps bounds the probes of a line move.
const cbLineMaxSteps = 200

// cbLineMove moves the caret to the nearest line above or below through
// layout. Unlike ceLineMove it looks past gaps between blocks (margins,
// images) and stays put on the first or last line.
func (ds *docState) cbLineMove(root *dom.Node, p cePos, down bool) cePos {
	t := ds.layoutTree()
	if t == nil {
		return p
	}
	cr := t.CaretRect(p.n, p.o)
	if cr.H() <= 0 {
		return p
	}
	h := math.Max(cr.H(), 4)
	_, docH := t.DocumentSize()
	for i := 1; i <= cbLineMaxSteps; i++ {
		d := h / 2 * float64(i)
		y := cr.Min.Y - d
		if down {
			y = cr.Max.Y + d
		}
		if y < 0 || y > docH {
			break
		}
		tn, off, ok := t.TextPositionAt(cr.Min.X, y)
		if !ok || tn == nil || !ceOwns(root, tn) || !ds.cbRendered(tn) {
			continue
		}
		ncr := t.CaretRect(tn, off)
		if down && ncr.Min.Y > cr.Min.Y+0.5 || !down && ncr.Min.Y < cr.Min.Y-0.5 {
			return cePos{tn, off}
		}
	}
	return p
}

// cbScrollIntoView scrolls the caret into view (nearest edge).
func (ds *docState) cbScrollIntoView() {
	p, ok := ds.cbCaret()
	if !ok {
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	cr := t.CaretRect(p.n, p.o)
	if cr.H() <= 0 {
		ds.scrollCaretIntoView(ds.cbRoot())
		return
	}
	el := p.n
	if el.Type != dom.ElementNode {
		el = el.Parent
	}
	if el == nil {
		return
	}
	cr = geom.Rect{Min: geom.Pt(cr.Min.X-2, cr.Min.Y-2), Max: geom.Pt(cr.Max.X+2, cr.Max.Y+2)}
	ds.scrollRectIntoView(el, cr, webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignNearest, Inline: webapi.ScrollAlignNearest}, 0)
}

// cbFocusTarget returns the focusable element containing the caret (a
// link, a tabindex element), nil if none.
func (ds *docState) cbFocusTarget() *dom.Node {
	p, ok := ds.cbCaret()
	if !ok {
		return nil
	}
	el := p.n
	if el.Type != dom.ElementNode {
		el = el.Parent
	} else if c := el.ChildAt(p.o); c != nil && c.Type == dom.ElementNode {
		el = c
	}
	f := focusableAncestor(el)
	if f == nil || f == ds.cbRoot() || f == ds.doc.DocumentElement() || isTextControl(f) || editingHost(f) != nil {
		return nil
	}
	return f
}

// cbFollowFocus moves focus to the focusable element the caret entered,
// or off the element it left (Chrome).
func (ds *docState) cbFollowFocus() {
	target := ds.cbFocusTarget()
	cur := ds.doc.Focused()
	if target == cur {
		return
	}
	if target != nil {
		ds.focus(target, false)
		return
	}
	if cur != nil && cur != ds.cbRoot() && !isTextControl(cur) && editingHost(cur) == nil {
		ds.focus(nil, false)
	}
}

// cbTab moves focus to the next (back: previous) focusable element after
// the caret when focus is not on an element, and brings the caret to the
// newly focused element.
func (ds *docState) cbTab(f *dom.Node, back bool) bool {
	root := ds.cbRoot()
	p, hasCaret := ds.cbCaret()
	if (f == nil || f == root) && hasCaret {
		order := ds.tabOrder()
		var next *dom.Node
		anchor := p.n
		if p.n.Type == dom.ElementNode {
			if c := p.n.ChildAt(p.o); c != nil {
				anchor = c
			}
		}
		if back {
			for i := len(order) - 1; i >= 0; i-- {
				if order[i].Precedes(anchor) && !order[i].IsInclusiveAncestorOf(anchor) {
					next = order[i]
					break
				}
			}
		} else {
			for _, n := range order {
				if anchor.Precedes(n) || n.IsInclusiveAncestorOf(anchor) {
					next = n
					break
				}
			}
		}
		if next == nil {
			return false // default: first/last element or out to the chrome
		}
		ds.focus(next, true)
	} else {
		ds.focusNext(back)
	}
	if !ds.current() {
		return true
	}
	if g := ds.doc.Focused(); g != nil && g != root && root != nil && root.IsInclusiveAncestorOf(g) &&
		!isTextControl(g) && editingHost(g) == nil {
		if ceAtomic(g) && g.Parent != nil {
			ds.collapse(cePos{g.Parent, g.Index()}) // before a button, image, ...
		} else {
			ds.collapse(ceFirstPos(g))
		}
		ds.in.blinkStart = time.Now()
		ds.p.dirty = true
	}
	return true
}

// paintBrowseCaret paints the caret-browsing caret (collapsed selection
// in non-editable content), blinking.
func (ds *docState) paintBrowseCaret(c *gfx.Canvas) {
	in := &ds.in
	if !in.cb || !in.winFocused || in.blinkPhase() != 0 || in.ceHost != nil {
		return
	}
	r := ds.doc.Selection().Range()
	if r == nil || !r.Collapsed() {
		return
	}
	if _, ok := ds.cbCaret(); !ok {
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	cr := t.CaretRect(r.StartContainer(), r.StartOffset())
	if cr.H() <= 0 {
		return
	}
	cr.Max.X = cr.Min.X + math.Max(1, 1/ds.p.dpr)
	el := r.StartContainer()
	if el.Type != dom.ElementNode {
		el = el.Parent
	}
	col := gfx.SolidRGBA(0, 0, 0, 255)
	if el != nil && ds.res != nil {
		if cs := ds.res.Style(el); cs != nil {
			cc := cs.Color
			if !cs.CaretColor.Auto {
				cc = cs.CaretColor.Color
			}
			col = gfx.SolidRGBA(cc.R, cc.G, cc.B, 255)
		}
	}
	c.FillRect(cr, col)
}
