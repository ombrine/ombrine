package engine

import (
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

// List boxes (<select multiple>, <select size=N> with N > 1; drawn by
// layout/listbox.go) are changed with the mouse and the keyboard as in
// Chromium:
//
//   - Pointer events over a row target its <option> (or <optgroup>).
//   - A press on an option selects it alone; with Ctrl (⌘ on macOS) it
//     toggles the option; with Shift it selects the range from the
//     anchor (the option last pressed without Shift) to it, replacing
//     the selection (Ctrl+Shift adds the range to it). Dragging with the
//     button down extends the range to the row under the pointer, and
//     scrolls the list when the pointer leaves it above or below. The
//     selection changes at the press; input and change fire after
//     mouseup (before click) if it differs from the one before the press.
//   - Keys (the select focused): ArrowUp/ArrowDown, Home/End,
//     PageUp/PageDown move to an option and select it alone; with Shift
//     they extend the range from the anchor; Ctrl+Arrow moves without
//     selecting, and Space (Ctrl+Space) toggles that option. input and
//     change fire at once.
//   - A single-selection list box (size > 1 without multiple) selects
//     the option pressed, dragged over or moved to.
//
// The list scrolls by wheel (scroll.go) like a scroll container.

// listBoxDrag is a press in a list box, until mouseup.
type listBoxDrag struct {
	sel    *dom.Node
	items  []*dom.Node
	base   []bool // selectedness of the items at the press
	anchor int
	last   int
	ctrl   bool // the range is toggled to state, the rest keeps base
	state  bool
}

// listBoxState is a document's list box interaction state.
type listBoxState struct {
	drag *listBoxDrag
	// anchor and active option of the list box used last
	sel            *dom.Node
	anchor, active *dom.Node
}

// listBoxAncestor returns the list box that n (the select, or one of its
// options or optgroups) belongs to, or nil.
func listBoxAncestor(n *dom.Node) *dom.Node {
	for i := 0; n != nil && i < 4; n, i = n.Parent, i+1 {
		if n.IsHTMLElement("select") {
			if layout.IsListBox(n) {
				return n
			}
			return nil
		}
		if !n.IsHTMLElement("option") && !n.IsHTMLElement("optgroup") {
			return nil
		}
	}
	return nil
}

// listBoxHit refines a hit on list box sel (local: border-box point) to
// the row under the point.
func listBoxHit(t *layout.Tree, sel *dom.Node, local geom.Point) *dom.Node {
	if t == nil || !layout.IsListBox(sel) {
		return sel
	}
	items := layout.ListBoxItems(sel)
	if i := t.ListBoxItemAt(sel, local.X, local.Y, len(items)); i >= 0 {
		return items[i]
	}
	return sel
}

func indexOf(items []*dom.Node, n *dom.Node) int {
	if n == nil {
		return -1
	}
	for i, x := range items {
		if x == n {
			return i
		}
	}
	return -1
}

func selectable(n *dom.Node) bool { return n.IsHTMLElement("option") && !n.IsDisabled() }

func selectedness(items []*dom.Node) []bool {
	s := make([]bool, len(items))
	for i, it := range items {
		s[i] = it.IsHTMLElement("option") && it.Selected()
	}
	return s
}

// listBoxMouseDown handles a left press (default not prevented) at
// target; it reports whether target is in a list box (no text selection
// or drag starts then).
func (ds *docState) listBoxMouseDown(target *dom.Node) bool {
	sel := listBoxAncestor(target)
	if sel == nil {
		return false
	}
	lb := &ds.in.lb
	lb.drag = nil
	if sel.IsDisabled() {
		return true
	}
	if ds.p.tch.compat && ds.touchSelectSheet(sel) { // touchforms.go: a tap opens the ui's list sheet
		return true
	}
	items := layout.ListBoxItems(sel)
	i := indexOf(items, target)
	if i < 0 || !selectable(items[i]) {
		return true
	}
	multi := sel.IsMultipleSelect()
	mods := ds.in.mods
	d := &listBoxDrag{sel: sel, items: items, base: selectedness(items), anchor: i, last: -1, state: true}
	anchor := -1
	if lb.sel == sel {
		anchor = indexOf(items, lb.anchor)
	}
	switch {
	case multi && mods.Shift() && anchor >= 0:
		d.anchor = anchor
		d.ctrl = ds.p.accel(mods)
	case multi && ds.p.accel(mods):
		d.ctrl, d.state = true, !items[i].Selected()
		lb.anchor = items[i]
	default:
		lb.anchor = items[i]
	}
	lb.sel, lb.active = sel, items[i]
	lb.drag = d
	ds.listBoxApply(d, i)
	return true
}

// listBoxApply selects the range from the anchor to item i.
func (ds *docState) listBoxApply(d *listBoxDrag, i int) {
	if i < 0 || i >= len(d.items) || i == d.last {
		return
	}
	d.last = i
	if !d.sel.IsMultipleSelect() {
		if selectable(d.items[i]) && !d.items[i].Selected() {
			d.items[i].SetSelected(true)
			ds.p.dirty = true
		}
		ds.in.lb.active = d.items[i]
		return
	}
	lo, hi := min(d.anchor, i), max(d.anchor, i)
	for k, it := range d.items {
		if !selectable(it) {
			continue
		}
		want := false
		switch {
		case k >= lo && k <= hi:
			want = d.state
		case d.ctrl:
			want = d.base[k]
		}
		if it.Selected() != want {
			it.SetSelected(want)
			ds.p.dirty = true
		}
	}
	ds.in.lb.active = d.items[i]
}

// listBoxDragMove extends a press's range to the row under the pointer
// (button held).
func (ds *docState) listBoxDragMove() {
	d := ds.in.lb.drag
	t := ds.layoutTree()
	if d == nil || t == nil || !d.sel.IsConnected() {
		return
	}
	bb, ok := t.BorderBox(d.sel)
	if !ok {
		return
	}
	lx, ly := ds.in.mx+ds.scrollX-bb.Min.X, ds.in.my+ds.scrollY-bb.Min.Y
	i := t.ListBoxItemAt(d.sel, lx, ly, len(d.items))
	rowH, visible, ok := t.ListBoxMetrics(d.sel)
	if !ok {
		return
	}
	_, sy := t.ScrollPosition(d.sel)
	switch i {
	case -2: // above: scroll up a row, extend to the first visible row
		ds.setElementScroll(d.sel, 0, sy-rowH)
		_, sy = t.ScrollPosition(d.sel)
		i = int(sy / rowH)
	case -3: // below
		ds.setElementScroll(d.sel, 0, sy+rowH)
		_, sy = t.ScrollPosition(d.sel)
		i = min(len(d.items)-1, int(sy/rowH)+visible-1)
	}
	if i >= 0 {
		ds.listBoxApply(d, i)
	}
}

// listBoxMouseUp ends a press: input and change fire if the selection
// changed.
func (ds *docState) listBoxMouseUp() {
	d := ds.in.lb.drag
	ds.in.lb.drag = nil
	if d == nil || !d.sel.IsConnected() {
		return
	}
	now := selectedness(d.items)
	for k := range now {
		if now[k] != d.base[k] {
			ds.listBoxChanged(d.sel)
			return
		}
	}
}

func (ds *docState) listBoxChanged(sel *dom.Node) {
	ev := dom.NewEvent("input", true, false)
	ev.Composed = true
	ds.dispatch(sel, ev)
	if ds.current() && sel.IsConnected() {
		ds.dispatch(sel, dom.NewEvent("change", true, false))
	}
}

// listBoxKey handles a key (default not prevented) for focused list box
// f; false for other elements and keys.
func (ds *docState) listBoxKey(f *dom.Node, k platform.KeyEvent) bool {
	if f == nil || !layout.IsListBox(f) || f.IsDisabled() || k.Mods.Alt() || k.Mods.Meta() && !ds.p.macKeys() {
		return false
	}
	t := ds.layoutTree()
	items := layout.ListBoxItems(f)
	if len(items) == 0 {
		return false
	}
	lb := &ds.in.lb
	if lb.sel != f {
		lb.sel, lb.anchor, lb.active = f, nil, nil
	}
	cur := indexOf(items, lb.active)
	if cur < 0 {
		for i, it := range items {
			if it.IsHTMLElement("option") && it.Selected() {
				cur = i
				break
			}
		}
	}
	visible := 1
	if t != nil {
		if _, v, ok := t.ListBoxMetrics(f); ok {
			visible = v
		}
	}
	// next selectable item from i in direction dir (bounded by the ends)
	step := func(i, dir, n int) int {
		best := -1
		for j := i + dir; j >= 0 && j < len(items) && n > 0; j += dir {
			if selectable(items[j]) {
				best = j
				n--
			}
		}
		return best
	}
	to := -1
	switch k.Key {
	case "ArrowDown":
		to = step(cur, 1, 1)
		if cur < 0 {
			to = step(-1, 1, 1)
		}
	case "ArrowUp":
		to = step(cur, -1, 1)
		if cur < 0 {
			to = step(len(items), -1, 1)
		}
	case "PageDown":
		to = step(max(cur, -1), 1, max(1, visible-1))
	case "PageUp":
		to = step(min(max(cur, 0), len(items)), -1, max(1, visible-1))
	case "Home":
		to = step(-1, 1, 1)
	case "End":
		to = step(len(items), -1, 1)
	case " ":
		if !f.IsMultipleSelect() || cur < 0 || !selectable(items[cur]) {
			return f.IsMultipleSelect()
		}
		it := items[cur]
		if ds.p.accel(k.Mods) || !it.Selected() {
			it.SetSelected(!it.Selected())
			lb.anchor = it
			ds.p.dirty = true
			ds.listBoxChanged(f)
		}
		return true
	default:
		r := typeaheadRune(k) // selectkeys.go: selects the match alone
		if r == 0 {
			return false
		}
		to = ds.typeahead(f, items, cur, r)
		k.Mods &^= platform.ModShift
	}
	if to < 0 {
		return true
	}
	lb.active = items[to]
	ds.listBoxEnsureVisible(f, to)
	multi := f.IsMultipleSelect()
	if multi && ds.p.accel(k.Mods) && !k.Mods.Shift() {
		ds.p.dirty = true // moves the active option only
		return true
	}
	before := selectedness(items)
	d := &listBoxDrag{sel: f, items: items, base: before, anchor: to, last: -1, state: true}
	if a := indexOf(items, lb.anchor); multi && k.Mods.Shift() && a >= 0 {
		d.anchor = a
	} else {
		lb.anchor = items[to]
	}
	ds.listBoxApply(d, to)
	now := selectedness(items)
	for i := range now {
		if now[i] != before[i] {
			ds.listBoxChanged(f)
			break
		}
	}
	return true
}

// listBoxEnsureVisible scrolls list box sel so that item i is visible.
func (ds *docState) listBoxEnsureVisible(sel *dom.Node, i int) {
	t := ds.layoutTree()
	if t == nil {
		return
	}
	rowH, visible, ok := t.ListBoxMetrics(sel)
	if !ok {
		return
	}
	_, sy := t.ScrollPosition(sel)
	top := float64(i) * rowH
	switch {
	case top < sy:
		ds.setElementScroll(sel, 0, top)
	case top+rowH > sy+float64(visible)*rowH:
		ds.setElementScroll(sel, 0, top+rowH-float64(visible)*rowH)
	}
}

// isListBox reports whether select n is drawn as a list box.
func isListBox(n *dom.Node) bool { return layout.IsListBox(n) }
