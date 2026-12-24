package engine

import (
	"math"
	"strings"

	"browser/dom"
	"browser/webapi"
)

// HTML drag and drop inside one document.
//
// A left press on an element with draggable="true" (or inside the
// document's text selection) makes it a drag candidate; when the pointer
// then moves past dragThreshold with the button held, dragstart fires at
// the source with a read/write DataTransfer (a selection drag carries the
// selected text as text/plain). Unless dragstart is cancelled the drag
// runs: pointercancel ends the pointer's events, and every pointer move
// fires drag at the source, dragenter at a new element under the pointer
// (which becomes the current target, as in Chromium: no fallback to the
// body), dragleave at the previous target, then dragover at the current
// target, whose cancellation (with the DataTransfer's dropEffect) or
// editability decides the drag operation.
// Releasing the button fires drop at the current target (text dropped on
// an editable target and not cancelled is inserted there as
// insertFromDrop) or dragleave when the operation is none, then dragend
// at the source. Escape cancels the drag. No mouseup/click follows a
// drag. Drags out of the window and across frames are not supported
// (drags into it from other applications: extdrag.go); links and images are not draggable by
// default here (a press-drag on them selects text instead).

// DragDetail is the Detail of drag events (DragEvent).
type DragDetail struct {
	MouseDetail
	Data *webapi.DragData
}

type dndState struct {
	source    *dom.Node
	data      *webapi.DragData
	immediate *dom.Node // element under the pointer
	current   *dom.Node // current target element
	op        string    // current drag operation
}

// draggableTrue returns the nearest inclusive ancestor of n with
// draggable="true" (nil if none, or draggable="false" comes first).
func draggableTrue(n *dom.Node) *dom.Node {
	for i := 0; n != nil && i < 4096; i, n = i+1, n.Parent {
		if n.Type != dom.ElementNode || !n.IsHTML() {
			continue
		}
		if v, ok := n.GetAttribute("draggable"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true":
				return n
			case "false":
				return nil
			}
		}
	}
	return nil
}

// dndCandidate records the drag candidate of a left press on target. It
// returns true for a press inside the text selection (a possible
// selection drag): the selection then stays until the button is released
// without a drag.
func (ds *docState) dndCandidate(target *dom.Node) bool {
	in := &ds.in
	in.dragCand, in.dragSel = nil, false
	if target == nil || in.mods.Shift() {
		return false
	}
	f := focusableAncestor(target)
	if isTextControl(f) || selectAncestor(target) != nil || editingHost(target) != nil {
		return false
	}
	if el := draggableTrue(target); el != nil {
		in.dragCand = el
		return false
	}
	sel := ds.doc.Selection()
	r := sel.Range()
	if r == nil || r.Collapsed() || in.clickCount != 1 {
		return false
	}
	pos, ok := ds.textPosAt(in.mx+ds.scrollX, in.my+ds.scrollY)
	if !ok || !ds.selectable(pos.node.Parent) {
		return false
	}
	if c1, err := r.ComparePoint(pos.node, pos.off); err != nil || c1 != 0 {
		return false
	}
	if (pos.node == r.StartContainer() && pos.off == r.StartOffset()) || (pos.node == r.EndContainer() && pos.off == r.EndOffset()) {
		return false
	}
	src := pos.node.Parent
	if src == nil || src.Type != dom.ElementNode {
		return false
	}
	in.dragCand, in.dragSel, in.dragSelPos = src, true, pos
	return true
}

// dndPastThreshold reports whether the pointer moved far enough from the
// press to start a drag.
func (ds *docState) dndPastThreshold() bool {
	in := &ds.in
	return math.Abs(in.mx-in.pressX) > dragThreshold || math.Abs(in.my-in.pressY) > dragThreshold
}

func (ds *docState) fireDrag(target *dom.Node, typ string, cancelable bool, d *MouseDetail, data *webapi.DragData, related *dom.Node) bool {
	if target == nil || !target.IsConnected() {
		return true
	}
	dd := &DragDetail{MouseDetail: *d, Data: data}
	dd.Button = 0
	ev := mouseEvent(typ, true, cancelable, &dd.MouseDetail, "DragEvent")
	ev.Detail = dd
	setRelated(ev, related)
	return ds.dispatch(target, ev)
}

// dndStart fires dragstart for the candidate; true if a drag started (or
// the document went away).
func (ds *docState) dndStart(d *MouseDetail) bool {
	in := &ds.in
	src, selDrag := in.dragCand, in.dragSel
	in.dragCand, in.dragSel = nil, false
	if src == nil || !src.IsConnected() || src.OwnerDocument != ds.doc {
		return false
	}
	data := webapi.NewDragData()
	if selDrag {
		t := ds.selectedText()
		if t == "" {
			return false
		}
		data.SetData("text/plain", t)
	}
	data.SetMode(webapi.DragReadWrite)
	ok := ds.fireDrag(src, "dragstart", true, d, data, nil)
	if !ds.current() {
		return true
	}
	if !ok || !src.IsConnected() {
		return false
	}
	data.SetMode(webapi.DragProtected)
	in.dnd = &dndState{source: src, data: data, op: "none"}
	in.selDragging, in.selecting = false, false
	pt := in.pressed
	if pt == nil || !pt.IsConnected() {
		pt = src
	}
	ds.fireMouse(pt, "pointercancel", true, false, d, nil)
	if !ds.current() || in.dnd == nil {
		return true
	}
	ds.dndMove(d)
	return true
}

// dndEditable reports whether n accepts dropped text.
func dndEditable(n *dom.Node) bool {
	if n == nil {
		return false
	}
	if isTextControl(n) {
		return !n.IsReadOnly() && !n.IsDisabled()
	}
	return editingHost(n) != nil
}

// dndInitialEffect is the dropEffect a dragover starts with for the
// source's effectAllowed.
func dndInitialEffect(allowed string) string {
	switch allowed {
	case "none":
		return "none"
	case "link", "linkMove":
		return "link"
	case "move":
		return "move"
	}
	return "copy"
}

// dndAllowed reports whether drop effect op is compatible with allowed.
func dndAllowed(op, allowed string) bool {
	switch op {
	case "none":
		return false
	case "copy":
		return allowed == "copy" || allowed == "copyLink" || allowed == "copyMove" || allowed == "all" || allowed == "uninitialized"
	case "link":
		return allowed == "link" || allowed == "copyLink" || allowed == "linkMove" || allowed == "all" || allowed == "uninitialized"
	case "move":
		return allowed == "move" || allowed == "copyMove" || allowed == "linkMove" || allowed == "all" || allowed == "uninitialized"
	}
	return false
}

// dndMove processes a pointer move during a drag.
func (ds *docState) dndMove(d *MouseDetail) {
	in := &ds.in
	dd := in.dnd
	data := dd.data
	data.SetMode(webapi.DragProtected)
	if !ds.fireDrag(dd.source, "drag", true, d, data, nil) {
		if ds.current() && in.dnd == dd {
			dd.op = "none"
			ds.dndFinish(d, false)
		}
		return
	}
	if !ds.current() || in.dnd != dd {
		return
	}
	target, _ := ds.hit(in.mx, in.my)
	if target != dd.immediate {
		dd.immediate = target
		prev := dd.current
		ds.fireDrag(target, "dragenter", true, d, data, prev)
		if !ds.current() || in.dnd != dd {
			return
		}
		dd.current = target
		if prev != nil && prev != dd.current {
			ds.fireDrag(prev, "dragleave", false, d, data, dd.current)
			if !ds.current() || in.dnd != dd {
				return
			}
		}
	}
	cur := dd.current
	if cur == nil || !cur.IsConnected() {
		dd.current, dd.op = nil, "none"
		return
	}
	data.SetDropEffect(dndInitialEffect(data.EffectAllowed()))
	ok := ds.fireDrag(cur, "dragover", true, d, data, nil)
	if !ds.current() || in.dnd != dd {
		return
	}
	switch {
	case !ok:
		dd.op = data.DropEffect()
		if !dndAllowed(dd.op, data.EffectAllowed()) {
			dd.op = "none"
		}
	case dndEditable(cur) && data.Data("text/plain") != "":
		dd.op = "copy"
	default:
		dd.op = "none"
	}
	data.SetDropEffect(dd.op)
	ds.p.dirty = true
}

// dndFinish ends the drag: drop (dropped=true and an operation) or
// cancellation, then dragend at the source.
func (ds *docState) dndFinish(d *MouseDetail, dropped bool) {
	in := &ds.in
	dd := in.dnd
	if dd == nil {
		return
	}
	in.dnd = nil
	in.pressed, in.pressDragged = nil, false
	in.selDragging, in.selecting = false, false
	ds.doc.SetActive(nil)
	data := dd.data
	cur := dd.current
	if cur != nil && !cur.IsConnected() {
		cur = nil
	}
	op := dd.op
	if dropped && op != "none" && cur != nil {
		data.SetMode(webapi.DragReadOnly)
		data.SetDropEffect(op)
		ok := ds.fireDrag(cur, "drop", true, d, data, nil)
		if !ds.current() {
			return
		}
		if ok {
			if dndEditable(cur) {
				ds.dndInsert(cur, data.Data("text/plain"))
				if !ds.current() {
					return
				}
			} else {
				op = "none"
			}
		} else {
			op = data.DropEffect()
			if !dndAllowed(op, data.EffectAllowed()) {
				op = "none"
			}
		}
	} else {
		op = "none"
		if cur != nil {
			data.SetMode(webapi.DragProtected)
			ds.fireDrag(cur, "dragleave", false, d, data, nil)
			if !ds.current() {
				return
			}
		}
	}
	data.SetMode(webapi.DragProtected)
	data.SetDropEffect(op)
	ds.fireDrag(dd.source, "dragend", false, d, data, nil)
	ds.p.dirty = true
}

// dndInsert inserts dropped text at the drop point of editable target n.
func (ds *docState) dndInsert(n *dom.Node, s string) {
	if s == "" {
		return
	}
	if isTextControl(n) {
		if ds.doc.Focused() != n {
			ds.focus(n, false)
			if !ds.current() || ds.doc.Focused() != n {
				return
			}
		}
		if n != ds.in.editNode {
			return
		}
		if idx, ok := ds.caretFromPoint(n); ok {
			ds.in.caret, ds.in.anchor = idx, idx
		}
		r := ds.syncEdit(n)
		s0, s1 := ds.in.selection()
		ds.edit(n, r, s, "insertFromDrop", s0, s1)
		return
	}
	h := editingHost(n)
	if h == nil {
		return
	}
	if ds.doc.Focused() != h {
		ds.focus(h, false)
		if !ds.current() {
			return
		}
	}
	if pos, ok := ds.textPosAt(ds.in.mx+ds.scrollX, ds.in.my+ds.scrollY); ok && editingHost(pos.node) == h {
		_ = ds.doc.Selection().Collapse(pos.node, pos.off)
	} else {
		ds.ceEnsureCaret(h)
	}
	if !ds.ceSelectionIn(h) {
		return
	}
	ds.ceInsertText(h, s, "insertFromDrop")
}

// dndKey handles a key press during a drag; true if consumed.
func (ds *docState) dndKey(key string) bool {
	if ds.in.dnd == nil {
		return false
	}
	if key == "Escape" {
		_, l := ds.hit(ds.in.mx, ds.in.my)
		ds.dndFinish(ds.mouseDetail(0, l), false)
	}
	return true
}
