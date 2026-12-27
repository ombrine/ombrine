package engine

import (
	"time"

	"browser/dom"
)

// Undo and redo of user edits (Ctrl+Z / Ctrl+Y, ⌘Z / ⇧⌘Z; editkeys.go).
//
// One history per document, belonging to the text control or editing
// host edited last (an edit elsewhere starts a new one, as does focus
// moving to a control whose history this is not):
//
//   - text controls keep diffs (start, deleted, inserted runes, and the
//     selection before the edit); typing, and runs of Backspace or
//     Delete, coalesce into one step until the caret moves or the run
//     stops being contiguous. A step is
//     only applied while the control's value is still the one the last
//     edit left (script that sets the value drops the history).
//   - editing hosts keep snapshots: deep clones of the host's children
//     taken just before an edit (a run of typing, Backspace or Delete
//     shares one), plus
//     the selection as child-index paths. Undo swaps the snapshot's nodes
//     in and keeps the replaced children as the redo snapshot, so undo
//     and redo move nodes rather than cloning. Any DOM mutation inside
//     the host other than the engine's own edits (script, listeners)
//     drops the history, since a snapshot would revert it.
//
// Undo and redo fire a cancelable beforeinput (historyUndo/historyRedo),
// then input, like Chrome. Bounds: undoDepth steps per list, undoRunes
// runes of text-control history, hosts larger than undoHostNodes nodes
// are not recorded and undoNodes nodes in all are kept.

const (
	undoDepth     = 100
	undoRunes     = 1 << 22
	undoHostNodes = 5000
	undoNodes     = 50000
)

type tcStep struct {
	start         int // rune index of the change
	del, ins      []rune
	anchor, caret int    // selection to restore
	kind          string // inputType of a coalescing step ("" if none)
}

type ceSnap struct {
	kids          []*dom.Node // detached children of the host
	nodes         int
	anchor, focus []int // selection paths from the host (nil: unknown)
}

type undoState struct {
	node     *dom.Node // control or editing host the history belongs to
	tcAfter  string    // text control: value after the last change
	tc, tcRe []tcStep
	ce, ceRe []ceSnap
	runes    int
	nodes    int
	sealed   bool   // the next edit starts a new step
	ceKind   string // inputType of the last host step if it coalesces
	ceDirty  bool   // the host changed outside the engine's edits
	applying bool   // an engine edit of the host is running
}

func (st *undoState) reset(n *dom.Node) {
	*st = undoState{node: n}
}

// coalesces reports whether consecutive edits of inputType merge into one
// undo step.
func coalesces(inputType string) bool {
	switch inputType {
	case "insertText", "deleteContentBackward", "deleteContentForward":
		return true
	}
	return false
}

// undoSeal ends the current typing step (caret movement).
func (ds *docState) undoSeal() { ds.in.undo.sealed = true }

// undoMutation notes a DOM mutation for the editing-host history.
func (ds *docState) undoMutation(m dom.MutationRecord) {
	st := &ds.in.undo
	if st.applying || st.node == nil || (len(st.ce) == 0 && len(st.ceRe) == 0) || m.Target == nil {
		return
	}
	if !st.node.IsConnected() || st.node.IsInclusiveAncestorOf(m.Target) {
		st.ceDirty = true
	}
}

// ---------------------------------------------------------------------------
// Text controls

// tcRecord adds the change of control n from old to value nvs (selection
// before it: anchor, caret) to the history.
func (ds *docState) tcRecord(n *dom.Node, old []rune, nvs string, anchor, caret int, inputType string) {
	nv := []rune(nvs)
	st := &ds.in.undo
	if st.node != n || len(st.ce) > 0 || len(st.ceRe) > 0 ||
		(len(st.tc) > 0 || len(st.tcRe) > 0) && string(old) != st.tcAfter {
		st.reset(n) // another element, or the value was set by script since
	}
	p := 0
	for p < len(old) && p < len(nv) && old[p] == nv[p] {
		p++
	}
	s := 0
	for s < len(old)-p && s < len(nv)-p && old[len(old)-1-s] == nv[len(nv)-1-s] {
		s++
	}
	del, ins := old[p:len(old)-s], nv[p:len(nv)-s]
	st.tcAfter = nvs
	st.tcRe = nil
	if len(del) == 0 && len(ins) == 0 {
		return
	}
	kind := ""
	if coalesces(inputType) {
		kind = inputType
	}
	k := len(st.tc) - 1
	var top *tcStep
	if k >= 0 && kind != "" && !st.sealed && st.tc[k].kind == kind && len(st.tc[k].del)+len(st.tc[k].ins) < 4096 {
		top = &st.tc[k]
	}
	switch {
	case top != nil && kind == "insertText" && len(del) == 0 && top.start+len(top.ins) == p:
		top.ins = append(top.ins, ins...)
	case top != nil && kind == "deleteContentBackward" && len(ins) == 0 && len(top.ins) == 0 && p+len(del) == top.start:
		top.del = append(append([]rune(nil), del...), top.del...)
		top.start = p
	case top != nil && kind == "deleteContentForward" && len(ins) == 0 && len(top.ins) == 0 && p == top.start:
		top.del = append(top.del, del...)
	default:
		st.tc = append(st.tc, tcStep{start: p, del: append([]rune(nil), del...), ins: append([]rune(nil), ins...),
			anchor: anchor, caret: caret, kind: kind})
	}
	st.runes += len(del) + len(ins)
	st.sealed = false
	for len(st.tc) > 1 && (len(st.tc) > undoDepth || st.runes > undoRunes) {
		st.runes -= len(st.tc[0].del) + len(st.tc[0].ins)
		st.tc = st.tc[1:]
	}
	if st.runes > undoRunes { // one huge step
		st.reset(n)
	}
}

// tcHistory undoes (or redoes) the last step of control n. Called from
// document.execCommand (ds.in.execCmd > 0) it fires no beforeinput.
func (ds *docState) tcHistory(n *dom.Node, redo bool) {
	st := &ds.in.undo
	if st.node != n {
		return
	}
	from, to := &st.tc, &st.tcRe
	typ := "historyUndo"
	if redo {
		from, to, typ = &st.tcRe, &st.tc, "historyRedo"
	}
	if len(*from) == 0 {
		return
	}
	v := n.EditText()
	if v != st.tcAfter {
		st.reset(n) // changed by script since
		return
	}
	s := (*from)[len(*from)-1]
	r := []rune(v)
	if s.start < 0 || s.start+len(s.ins) > len(r) || string(r[s.start:s.start+len(s.ins)]) != string(s.ins) {
		st.reset(n)
		return
	}
	if n.IsReadOnly() || n.IsDisabled() {
		return
	}
	bi := dom.NewEvent("beforeinput", true, true)
	bi.Interface = "InputEvent"
	bi.Composed = true
	bi.Detail = &InputDetail{InputType: typ, IsComposing: ds.composing()}
	if ds.in.execCmd == 0 && !ds.dispatch(n, bi) || !ds.current() || ds.in.editNode != n {
		return
	}
	if n.EditText() != v || st.node != n || len(*from) == 0 {
		st.reset(n)
		return
	}
	*from = (*from)[:len(*from)-1]
	in := &ds.in
	inv := tcStep{start: s.start, del: s.ins, ins: s.del, anchor: in.anchor, caret: in.caret}
	nv := string(r[:s.start]) + string(s.del) + string(r[s.start+len(s.ins):])
	n.SetEditText(nv)
	nv = n.EditText()
	ds.afTyped(n, string(r), nv) // password manager (autofill.go)
	in.editValue = nv
	st.tcAfter = nv
	*to = append(*to, inv)
	st.sealed = true
	l := len([]rune(nv))
	in.anchor, in.caret = min(max(s.anchor, 0), l), min(max(s.caret, 0), l)
	in.blinkStart = time.Now()
	ds.p.dirty = true
	ie := dom.NewEvent("input", true, false)
	ie.Interface = "InputEvent"
	ie.Composed = true
	ie.Detail = &InputDetail{InputType: typ, IsComposing: ds.composing()}
	ds.dispatch(n, ie)
	if ds.current() {
		ds.afEdited(n) // password manager (autofill.go)
		ds.revealFieldCaret(n)
	}
}

// ---------------------------------------------------------------------------
// Editing hosts

// cePath returns the boundary point (n, o) as a child-index path from
// host (nil if n is not inside host).
func cePath(host, n *dom.Node, o int) []int {
	var rev []int
	for i := 0; n != nil && n != host; i, n = i+1, n.Parent {
		if i > ceDepthLimit*16 {
			return nil
		}
		rev = append(rev, n.Index())
	}
	if n != host {
		return nil
	}
	path := make([]int, 0, len(rev)+1)
	for i := len(rev) - 1; i >= 0; i-- {
		path = append(path, rev[i])
	}
	return append(path, o)
}

// ceResolve turns a cePath back into a boundary point.
func ceResolve(host *dom.Node, path []int) (cePos, bool) {
	if len(path) == 0 {
		return cePos{}, false
	}
	n := host
	for _, i := range path[:len(path)-1] {
		if n = n.ChildAt(i); n == nil {
			return cePos{}, false
		}
	}
	o := path[len(path)-1]
	if o < 0 || o > n.Length() {
		return cePos{}, false
	}
	return cePos{n, o}, true
}

// ceSelPaths returns the selection as paths from host.
func (ds *docState) ceSelPaths(host *dom.Node) (anchor, focus []int) {
	sel := ds.doc.Selection()
	if sel.Range() == nil {
		return nil, nil
	}
	an, ao := sel.Anchor()
	fn, fo := sel.Focus()
	return cePath(host, an, ao), cePath(host, fn, fo)
}

// ceRestoreSel sets the selection from paths taken by ceSelPaths.
func (ds *docState) ceRestoreSel(host *dom.Node, anchor, focus []int) {
	f, ok := ceResolve(host, focus)
	if !ok {
		ds.collapse(ceLastPos(host))
		return
	}
	if a, ok := ceResolve(host, anchor); ok {
		_ = ds.doc.Selection().SetBaseAndExtent(a.n, a.o, f.n, f.o)
		return
	}
	ds.collapse(f)
}

// ceCountNodes counts the nodes below host, stopping past limit.
func ceCountNodes(host *dom.Node, limit int) int {
	k := 0
	n := host.FirstChild
	for n != nil && k <= limit {
		k++
		if n.FirstChild != nil {
			n = n.FirstChild
			continue
		}
		for n != nil && n != host && n.NextSibling == nil {
			n = n.Parent
		}
		if n == nil || n == host {
			break
		}
		n = n.NextSibling
	}
	return k
}

// ceUndoBegin prepares the history for an edit of host of inputType: a
// snapshot of the host (nil when the edit continues the last step's run
// or the host is too large to record).
func (ds *docState) ceUndoBegin(host *dom.Node, inputType string) *ceSnap {
	st := &ds.in.undo
	if st.node != host || st.ceDirty {
		st.reset(host)
	}
	if coalesces(inputType) && inputType == st.ceKind && !st.sealed && len(st.ce) > 0 {
		if r := ds.doc.Selection().Range(); r != nil && r.Collapsed() {
			return nil
		}
	}
	k := ceCountNodes(host, undoHostNodes)
	if k > undoHostNodes {
		st.reset(host)
		return nil
	}
	s := &ceSnap{nodes: k}
	s.anchor, s.focus = ds.ceSelPaths(host)
	for c := host.FirstChild; c != nil; c = c.NextSibling {
		s.kids = append(s.kids, c.CloneSilent(true))
	}
	return s
}

// ceUndoEnd records a finished edit of host (snap from ceUndoBegin).
func (ds *docState) ceUndoEnd(host *dom.Node, snap *ceSnap, inputType string) {
	st := &ds.in.undo
	if st.node != host {
		return
	}
	if snap == nil {
		if !(coalesces(inputType) && inputType == st.ceKind && len(st.ce) > 0) {
			st.reset(host) // unrecordable edit: older snapshots no longer apply
		}
		return
	}
	st.ce = append(st.ce, *snap)
	st.nodes += snap.nodes
	for _, s := range st.ceRe {
		st.nodes -= s.nodes
	}
	st.ceRe = nil
	st.ceKind = ""
	if coalesces(inputType) {
		st.ceKind = inputType
	}
	st.sealed = false
	for len(st.ce) > 1 && (len(st.ce) > undoDepth || st.nodes > undoNodes) {
		st.nodes -= st.ce[0].nodes
		st.ce = st.ce[1:]
	}
}

// ceHistory undoes (or redoes) the last edit of editing host host.
func (ds *docState) ceHistory(host *dom.Node, redo bool) {
	st := &ds.in.undo
	if st.node != host {
		return
	}
	if st.ceDirty {
		st.reset(host)
		return
	}
	from, to := &st.ce, &st.ceRe
	typ := "historyUndo"
	if redo {
		from, to, typ = &st.ceRe, &st.ce, "historyRedo"
	}
	if len(*from) == 0 {
		return
	}
	ds.ceEdit(host, typ, "", false, func() bool {
		if st.node != host || st.ceDirty || len(*from) == 0 {
			st.reset(host)
			return false
		}
		s := (*from)[len(*from)-1]
		*from = (*from)[:len(*from)-1]
		cur := ceSnap{nodes: ceCountNodes(host, undoNodes)}
		if cur.nodes > undoNodes {
			st.reset(host) // grown too large to keep as the redo snapshot
			return false
		}
		cur.anchor, cur.focus = ds.ceSelPaths(host)
		for i := 0; host.FirstChild != nil && i < undoNodes; i++ {
			c := host.FirstChild
			c.Remove()
			if c.Parent != nil {
				st.reset(host)
				return true
			}
			cur.kids = append(cur.kids, c)
		}
		for _, c := range s.kids {
			if host.AppendChild(c) != nil {
				st.reset(host)
				return true
			}
		}
		ds.ceRestoreSel(host, s.anchor, s.focus)
		st.nodes += cur.nodes - s.nodes
		*to = append(*to, cur)
		st.ceKind = ""
		st.sealed = true
		return true
	})
}

// historyTarget returns the control or editing host whose history
// document.execCommand('undo'/'redo') acts on: the history's owner when
// it is the focused text control being edited, or an editing host
// containing the selection, with a step to undo (redo).
func (ds *docState) historyTarget(redo bool) *dom.Node {
	st := &ds.in.undo
	n := st.node
	if n == nil || !n.IsConnected() {
		return nil
	}
	if isTextControl(n) {
		l := st.tc
		if redo {
			l = st.tcRe
		}
		if len(l) == 0 || ds.doc.Focused() != n || ds.in.editNode != n || n.EditText() != st.tcAfter ||
			n.IsReadOnly() || n.IsDisabled() {
			return nil
		}
		return n
	}
	l := st.ce
	if redo {
		l = st.ceRe
	}
	if len(l) == 0 || st.ceDirty || !ds.ceValid(n) {
		return nil
	}
	fn, _ := ds.doc.Selection().Focus()
	if fn == nil || editingHost(fn) != n {
		return nil
	}
	return n
}

// execHistory runs execCommand('undo'/'redo'): the step is undone like
// the user's Ctrl+Z, firing input (historyUndo/historyRedo) but no
// beforeinput. It reports whether a step was applied.
func (ds *docState) execHistory(redo bool) bool {
	n := ds.historyTarget(redo)
	if n == nil {
		return false
	}
	st := &ds.in.undo
	if isTextControl(n) {
		k := len(st.tcRe) + len(st.tc)
		before := len(st.tcRe)
		if redo {
			before = len(st.tc)
		}
		ds.tcHistory(n, redo)
		after := len(st.tcRe)
		if redo {
			after = len(st.tc)
		}
		return st.node == n && after > before && len(st.tcRe)+len(st.tc) == k
	}
	before := len(st.ceRe)
	if redo {
		before = len(st.ce)
	}
	ds.ceHistory(n, redo)
	after := len(st.ceRe)
	if redo {
		after = len(st.ce)
	}
	return st.node == n && after > before
}
