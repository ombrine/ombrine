package engine

import (
	"image"
	"math"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

// Touch text selection (phones, as in Chrome for Android).
//
// On a touch screen the ui does not open the context menu on a long
// press: it calls TouchLongPress, which fires contextmenu (as Chrome
// does) and, unless a listener cancelled it,
//
//   - on a link, an image or a media element opens the context menu
//     (Config.OnContextMenu) as a right click would;
//   - in a text field or an editing host focuses it and selects the
//     word under the finger (a caret only when there is no word);
//   - on page text selects the word under the finger.
//
// A selection made this way is a touch selection: after every rendering
// step the engine reports its extent (Config.OnTouchSelection: the
// caret rectangles of both ends in page-viewport device px, through the
// visual viewport like OnCaretRect) so that the ui can draw selection
// handles and an action toolbar over the page. TouchSelectionMove moves
// one end to a point (handle drags), TouchSelectionCommand runs Copy,
// Cut, Paste or Select all on it (the context menu commands), and
// TouchSelectionClear ends it. The touch selection also ends by itself
// when the selection collapses (a tap elsewhere), focus leaves the
// field, or the document goes away.
//
// The selection itself is the one the mouse makes: the document's
// dom.Selection for page text and editing hosts, the engine's caret and
// anchor for text fields (selection.go, edit.go).

// TouchPress is what a long press did (TouchLongPress).
type TouchPress uint8

const (
	TouchPressNone      TouchPress = iota // nothing (cancelled, blank space)
	TouchPressMenu                        // the context menu opened (link, image, media)
	TouchPressSelection                   // a word of page text is selected
	TouchPressEditable                    // a word (or the caret) in an editable field
)

// TouchSelection is the touch selection's extent (Config.OnTouchSelection).
type TouchSelection struct {
	Active bool
	// Start and End are the caret rectangles of the selection's start
	// and end, in device pixels of the page viewport (the end may be
	// outside it).
	Start, End image.Rectangle
	Editable   bool // in an editable field (Cut, Paste)
	Password   bool // a password field (no Copy, no Cut)
	Collapsed  bool // a caret only (a long press in a field without a word)
	CanPaste   bool
	// Text is the selected text (at most 4 KiB; empty for passwords).
	Text string
}

// touchSelState is Page.tch.sel (loop goroutine).
type touchSelState struct {
	on       bool
	ds       *docState
	node     *dom.Node // the text field or editing host (nil: page text)
	ce       bool      // node is an editing host
	caretOK  bool      // a collapsed selection keeps it on (no word under the long press)
	fixed    textPos   // handle drag: the end that stays (page text, editing host)
	fixedIdx int       // handle drag in a text field: the rune index that stays
	last     TouchSelection
	known    bool
	textKey  [4]any // the range whose Text is cached
	text     string
}

// maxTouchSelText bounds TouchSelection.Text.
const maxTouchSelText = 4096

// TouchLongPress handles a long press at x, y (page-area device px) on a
// touch screen (see above). The channel receives what it did
// (goroutine-safe).
func (p *Page) TouchLongPress(x, y int, mods platform.Mods) <-chan TouchPress {
	ch := make(chan TouchPress, 1)
	ok := p.post("user-interaction", func() {
		res := TouchPressNone
		defer func() { ch <- res }()
		if p.tch.seqPrevented || p.cur == nil || p.cur.unloaded {
			return
		}
		p.safely("touch long press", func() { res = p.touchLongPress(x, y, mods) })
	})
	if !ok {
		ch <- TouchPressNone
	}
	return ch
}

func (p *Page) touchLongPress(x, y int, mods platform.Mods) TouchPress {
	vx, vy := p.touchClient(float64(x), float64(y))
	ds, cx, cy, _, _ := p.touchDoc(vx, vy)
	ds.in.mx, ds.in.my, ds.in.mods = cx, cy, mods
	target, local := ds.hit(cx, cy)
	if target == nil {
		return TouchPressNone
	}
	p.tch.sel.reset()
	d := ds.mouseDetail(0, local)
	d.PointerType, d.PointerID = "touch", p.tch.lastPID
	if !ds.fireMouse(target, "contextmenu", true, true, d, nil) || !ds.current() {
		return TouchPressNone
	}
	if linkAncestor(target) != nil || target.IsHTMLElement("img") || mediaAncestor(target) != nil {
		ds.openContextMenu(target)
		if p.cfg.OnContextMenu != nil {
			return TouchPressMenu
		}
		return TouchPressNone
	}
	return ds.touchSelectAt(target, cx, cy)
}

// touchSelectAt selects the word at the viewport point (cx, cy) of ds,
// in the field or editing host of target or in page text.
func (ds *docState) touchSelectAt(target *dom.Node, cx, cy float64) TouchPress {
	p := ds.p
	in := &ds.in
	if f := focusableAncestor(target); f != nil && isTextControl(f) {
		if ds.doc.Focused() != f {
			ds.focus(f, false)
			if !ds.current() || ds.doc.Focused() != f {
				return TouchPressNone
			}
		}
		if in.editNode != f {
			return TouchPressNone
		}
		// a soft keyboard's composition ends first, keeping its text (as a
		// tap does): a selection elsewhere under an active composition
		// leaves the keyboard and the field disagreeing (textinput.go)
		p.imeSettle(ds, f)
		if !ds.current() || ds.doc.Focused() != f || in.editNode != f {
			return TouchPressNone
		}
		ds.syncEdit(f)
		in.mx, in.my = cx, cy
		idx, ok := ds.caretFromPoint(f)
		if !ok {
			return TouchPressNone
		}
		in.caret, in.anchor = idx, idx
		if f.InputType() != "password" {
			ds.selectWord()
		}
		in.blinkStart = time.Now()
		p.dirty = true
		p.tch.sel.begin(ds, f, false, in.caret == in.anchor)
		return TouchPressEditable
	}
	if host := editingHost(target); host != nil {
		if ds.doc.Focused() != host {
			ds.focus(host, false)
			if !ds.current() {
				return TouchPressNone
			}
		}
		pos, ok := ds.textPosAt(cx+ds.scrollX, cy+ds.scrollY)
		if ok && host.IsInclusiveAncestorOf(pos.node) {
			ds.selectWordAt(pos)
		} else {
			ds.ceEnsureCaret(host)
		}
		p.dirty = true
		p.tch.sel.begin(ds, host, true, ds.doc.Selection().IsCollapsed())
		return TouchPressEditable
	}
	x, y := cx+ds.scrollX, cy+ds.scrollY
	pos, ok := ds.textPosAt(x, y)
	if !ok || pos.node.Parent == nil || !ds.selectable(pos.node.Parent) || !ds.nearText(pos, x, y) {
		return TouchPressNone
	}
	if f := ds.doc.Focused(); f != nil && isTextControl(f) {
		// the page selection is not painted while a field has focus
		ds.focus(nil, false)
		if !ds.current() || !pos.valid() {
			return TouchPressNone
		}
	}
	ev := dom.NewEvent("selectstart", true, true)
	if !ds.dispatch(pos.node, ev) || !ds.current() || !pos.valid() {
		return TouchPressNone
	}
	ds.selectWordAt(pos)
	if ds.doc.Selection().IsCollapsed() {
		return TouchPressNone // whitespace, punctuation
	}
	p.tch.sel.begin(ds, nil, false, false)
	return TouchPressSelection
}

// nearText reports whether document point (x, y) is on or right beside
// the line of text position pos (textPosAt also maps points far from
// any text, which a long press must not select).
func (ds *docState) nearText(pos textPos, x, y float64) bool {
	t := ds.layoutTree()
	if t == nil {
		return false
	}
	r := t.CaretRect(pos.node, pos.off)
	if !finiteRectE(r) || r.H() <= 0 {
		return false
	}
	const slop = 16.0
	return y >= r.Min.Y-slop && y <= r.Max.Y+slop && math.Abs(x-r.Min.X) <= 2*slop
}

// TouchSelectionMove moves one end of the touch selection (handle 0: the
// start, 1: the end) to the point x, y (page-area device px). begin
// starts a handle drag: the other end stays where it is for the rest of
// the drag, so the ends may cross (goroutine-safe).
func (p *Page) TouchSelectionMove(handle int, x, y int, begin bool) {
	p.post("user-interaction", func() {
		p.safely("touch selection", func() { p.touchSelMove(handle, x, y, begin) })
	})
}

func (p *Page) touchSelMove(handle int, x, y int, begin bool) {
	st := &p.tch.sel
	ds := st.ds
	if !st.on || ds == nil || !ds.current() {
		return
	}
	vx, vy := p.touchClient(float64(x), float64(y))
	ox, oy, ok := ds.topOffset()
	if !ok {
		return
	}
	dx, dy := vx-ox, vy-oy // ds document coordinates
	in := &ds.in
	if st.node != nil && !st.ce {
		f := st.node
		if in.editNode != f || ds.doc.Focused() != f {
			st.on = false
			return
		}
		ds.syncEdit(f)
		if begin {
			s0, s1 := in.selection()
			st.fixedIdx = s0
			if handle == 0 {
				st.fixedIdx = s1
			}
		}
		in.mx, in.my = dx-ds.scrollX, dy-ds.scrollY
		idx, ok := ds.caretFromPoint(f)
		if !ok || idx == st.fixedIdx || in.anchor == st.fixedIdx && in.caret == idx {
			return
		}
		in.anchor, in.caret = st.fixedIdx, idx
		in.blinkStart = time.Now()
		st.caretOK = false
		p.dirty = true
		return
	}
	sel := ds.doc.Selection()
	r := sel.Range()
	if r == nil {
		return
	}
	if begin {
		st.fixed = textPos{r.StartContainer(), r.StartOffset()}
		if handle == 0 {
			st.fixed = textPos{r.EndContainer(), r.EndOffset()}
		}
	}
	if !st.fixed.valid() {
		return
	}
	pos, ok := ds.textPosAt(dx, dy)
	if !ok || pos == st.fixed {
		return
	}
	if st.ce && !st.node.IsInclusiveAncestorOf(pos.node) || !st.ce && (pos.node.Parent == nil || !ds.selectable(pos.node.Parent)) {
		return
	}
	if fn, fo := sel.Focus(); fn == pos.node && fo == pos.off {
		return
	}
	_ = sel.SetBaseAndExtent(st.fixed.node, st.fixed.off, pos.node, pos.off)
	st.caretOK = false
	p.dirty = true
}

// TouchSelectionCommand runs a context menu command (CmdCopy, CmdCut,
// CmdPaste, CmdSelectAll) on the touch selection (goroutine-safe). Copy
// of page text ends the touch selection, as in Chrome.
func (p *Page) TouchSelectionCommand(cmd string) {
	switch cmd {
	case CmdCopy, CmdCut, CmdPaste, CmdSelectAll:
	default:
		return
	}
	p.post("user-interaction", func() {
		st := &p.tch.sel
		ds := st.ds
		if !st.on || ds == nil || !ds.current() {
			return
		}
		p.safely("touch selection", func() {
			ctxMenuSeq++
			ds.ctxMenu = ctxMenuState{id: ctxMenuSeq, node: st.node, ce: st.ce, opened: time.Now()}
			ds.contextCommand(cmd, "")
			ds.ctxMenu.id = 0
			if !ds.current() {
				return
			}
			switch {
			case cmd == CmdCopy && st.node == nil:
				ds.doc.Selection().RemoveAllRanges()
				st.reset()
				p.dirty = true
			case cmd == CmdSelectAll:
				st.caretOK = false
			case cmd == CmdCut || cmd == CmdPaste:
				st.caretOK = true // the caret stays where the text went
			}
		})
	})
}

// TouchSelectionClear ends the touch selection; collapse also clears a
// page text selection (a tap elsewhere). Goroutine-safe.
func (p *Page) TouchSelectionClear(collapse bool) {
	p.post("user-interaction", func() {
		st := &p.tch.sel
		ds := st.ds
		if st.on && collapse && ds != nil && ds.current() && st.node == nil {
			ds.doc.Selection().RemoveAllRanges()
			p.dirty = true
		}
		if st.last.Active {
			p.dirty = true // a rendering step reports the end
		}
		st.reset()
	})
}

// reset ends the touch selection, keeping what was last reported.
func (st *touchSelState) reset() { *st = touchSelState{last: st.last, known: st.known} }

// begin starts a touch selection in ds (node: its text field or editing
// host, nil for page text).
func (st *touchSelState) begin(ds *docState, node *dom.Node, ce, caretOK bool) {
	*st = touchSelState{on: true, ds: ds, node: node, ce: ce, caretOK: caretOK, last: st.last, known: st.known}
}

// topOffset returns what to add to ds's document coordinates to get
// top-level client CSS px (scroll offsets and frame positions).
func (ds *docState) topOffset() (ox, oy float64, ok bool) {
	ox, oy = -ds.scrollX, -ds.scrollY
	depth := 0
	for d := ds; d.parent != nil; d = d.parent {
		if depth++; depth > 64 {
			return 0, 0, false
		}
		cr, ok := d.parent.frameContentRect(d.frameEl)
		if !ok {
			return 0, 0, false
		}
		ox += cr.Min.X - d.parent.scrollX
		oy += cr.Min.Y - d.parent.scrollY
	}
	return ox, oy, true
}

// reportTouchSelection calls OnTouchSelection when the touch selection's
// extent changed (after every rendering step).
func (p *Page) reportTouchSelection() {
	cb := p.cfg.OnTouchSelection
	st := &p.tch.sel
	if cb == nil || !st.on && !st.known {
		return
	}
	var ts TouchSelection
	if st.on && !p.hidden {
		var ok bool
		if ts, ok = p.touchSelGeometry(); !ok {
			st.reset()
			ts = TouchSelection{}
		}
	}
	if st.known && ts == st.last {
		return
	}
	st.known, st.last = true, ts
	cb(ts)
}

// touchSelGeometry computes the touch selection's extent; ok is false
// when it ended.
func (p *Page) touchSelGeometry() (TouchSelection, bool) {
	st := &p.tch.sel
	ds := st.ds
	var ts TouchSelection
	if ds == nil || !ds.current() {
		return ts, false
	}
	t := ds.layoutTree()
	if t == nil {
		return ts, false
	}
	var a, b geom.Rect
	if st.node != nil && !st.ce {
		f := st.node
		if ds.in.editNode != f || ds.doc.Focused() != f || !f.IsConnected() {
			return ts, false
		}
		g, ok := ds.fieldGeometry(f)
		if !ok {
			return ts, false
		}
		r := ds.syncEdit(f)
		s0, s1 := ds.in.selection()
		a, b = ds.caretRect(f, g, r, s0), ds.caretRect(f, g, r, s1)
		ts.Editable = !f.IsReadOnly()
		ts.Password = f.InputType() == "password"
		ts.Collapsed = s0 == s1
		if !ts.Password && s0 < s1 {
			ts.Text = clipText(string(r[s0:s1]), maxTouchSelText)
		}
	} else {
		r := ds.doc.Selection().Range()
		if r == nil {
			return ts, false
		}
		sn, so, en, eo := r.StartContainer(), r.StartOffset(), r.EndContainer(), r.EndOffset()
		if st.ce {
			if !st.node.IsConnected() || !st.node.IsInclusiveAncestorOf(sn) || ds.doc.Focused() != st.node {
				return ts, false
			}
			ts.Editable = true
		}
		ts.Collapsed = r.Collapsed()
		if ts.Collapsed && !st.ce {
			return ts, false
		}
		a = t.CaretRect(sn, so)
		b = endCaretRect(t, en, eo)
		if !ts.Collapsed {
			key := [4]any{sn, so, en, eo}
			if key != st.textKey {
				st.textKey, st.text = key, clipText(ds.selectedText(), maxTouchSelText)
			}
			ts.Text = st.text
		}
	}
	if ts.Collapsed && !st.caretOK {
		return ts, false
	}
	if !ts.Collapsed {
		st.caretOK = false
	}
	ts.CanPaste = ts.Editable && p.cfg.Clipboard != nil
	ox, oy, ok := ds.topOffset()
	if !ok || !finiteRectE(a) || !finiteRectE(b) || a.H() <= 0 || b.H() <= 0 {
		return ts, false
	}
	vvx := 0
	if p.vv.on {
		p.vv.mu.Lock()
		vvx = p.vv.ox
		p.vv.mu.Unlock()
	}
	dpr := p.dpr
	if !(dpr > 0) {
		dpr = 1
	}
	dev := func(v float64) int { return int(math.Max(-1e7, math.Min(1e7, v))) }
	conv := func(r geom.Rect) image.Rectangle {
		out := image.Rect(
			dev(math.Floor((r.Min.X+ox)*dpr))-vvx, dev(math.Floor((r.Min.Y+oy)*dpr)),
			dev(math.Ceil((r.Max.X+ox)*dpr))-vvx, dev(math.Ceil((r.Max.Y+oy)*dpr)))
		if out.Dx() < 1 {
			out.Max.X = out.Min.X + 1
		}
		if out.Dy() < 1 {
			out.Max.Y = out.Min.Y + 1
		}
		return out
	}
	ts.Active = true
	ts.Start, ts.End = conv(a), conv(b)
	return ts, true
}

// endCaretRect is the caret rectangle of a range's end boundary: for an
// element boundary, the end of the last text before it (CaretRect
// resolves element boundaries forward, which for an end is the next
// line or nothing).
func endCaretRect(t *layout.Tree, n *dom.Node, off int) geom.Rect {
	if n.Type == dom.TextNode || off <= 0 || off > n.ChildCount() {
		return t.CaretRect(n, off)
	}
	c := n.ChildAt(off - 1)
	for i := 0; c != nil && i < 10000; i++ {
		if c.Type == dom.TextNode {
			if len(c.Data) > 0 {
				if r := t.CaretRect(c, len16(c.Data)); finiteRectE(r) && r.H() > 0 {
					return r
				}
			}
		} else if c.LastChild != nil {
			c = c.LastChild
			continue
		}
		for c != nil && c.PrevSibling == nil && c != n {
			c = c.Parent
		}
		if c == nil || c == n {
			break
		}
		c = c.PrevSibling
	}
	return t.CaretRect(n, off)
}

// touchAfterRender reports the touch selection and the overlay scroll
// indicators after a rendering step (afterRender).
func (p *Page) touchAfterRender() {
	p.reportTouchSelection()
	p.reportScrollIndicator()
}
