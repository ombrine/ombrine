package engine

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/platform"
)

const (
	caretBlink    = 530 * time.Millisecond
	dblClickTime  = 500 * time.Millisecond
	lineScroll    = 40.0
	scrollbarHitW = 12.0
)

type scrollDrag struct {
	node     *dom.Node // nil = viewport
	vertical bool
	startPos float64 // pointer position at start (viewport CSS px)
	startScr float64
	ratio    float64 // scroll px per pointer px
	moved    bool    // true once the drag changed the scroll offset
}

type inputState struct {
	hover      *dom.Node
	hitMemo    hitMemo // last hit test (hitmemo.go)
	mx, my     float64 // pointer, viewport CSS px
	haveMouse  bool
	buttons    int
	pressed    *dom.Node
	clickCount int
	lastClick  time.Time
	lastClickX float64
	lastClickY float64
	mods       platform.Mods
	lb         listBoxState // <select multiple> list boxes (listbox.go)
	ta         selTypeahead // <select> type-ahead prefix (selectkeys.go)

	// text editing of the focused input/textarea
	editNode     *dom.Node
	ceHost       *dom.Node // focused contenteditable editing host (editable.go)
	cb           bool      // caret browsing on (caretbrowse.go)
	cbStrict     bool      // caret-browsing move in progress: only rendered leaves count (ceVisible)
	undo         undoState // undo/redo of user edits (editundo.go)
	execCmd      int       // document.execCommand editing in progress (no beforeinput; clipevents.go)
	caret        int       // rune index
	anchor       int       // selection anchor (== caret when no selection)
	editValue    string
	focusValue   string
	validation   string // reported bad input on the focused control
	blinkStart   time.Time
	selecting    bool
	winFocused   bool
	paintedPhase int

	drag            *scrollDrag
	scrollEvents    map[*dom.Node]bool
	scrollEndEvents map[*dom.Node]scrollInput
	scrollKey       string
	wheelUntil      time.Time
	popup           *selectPopup

	captureFrame *docState // frame receiving the pointer while a button is held
	hoverFrame   *docState // frame under the pointer

	// pointer capture (pointercapture.go)
	captureTarget  *dom.Node
	pendingCapture *dom.Node

	// text selection in page content
	selDragging bool
	selAnchor   textPos

	// pointer position of the last left or right press and whether the pointer
	// then moved past dragThreshold with the button held: a press-drag
	// on a link or image would start a drag in browsers, so it dispatches
	// no click (and never follows the link)
	pressX, pressY float64
	pressDragged   bool

	// drag and drop (dnd.go): the candidate source of a left press, and
	// the drag in progress
	dragCand   *dom.Node
	dragSel    bool    // the candidate is a selection drag
	dragSelPos textPos // press point of a selection-drag candidate
	dnd        *dndState

	// type-ahead search on a focused closed select
	typeAhead    string
	typeAheadSel *dom.Node
	typeAheadAt  time.Time
}

// dragThreshold is how far (CSS px, per axis) the pointer may move with
// the button held before a press on a link or image becomes a drag
// (Chrome: 4 px for links, 5 for images).
const dragThreshold = 4

func (in *inputState) blinkPhase() int {
	return int((time.Since(in.blinkStart) / caretBlink) % 2)
}

func (in *inputState) caretVisible() bool {
	return (in.editNode != nil || in.ceHost != nil || in.cb) && in.winFocused
}

func (in *inputState) nodeRemoved(ds *docState, root *dom.Node) {
	if in.hover != nil && root.IsInclusiveAncestorOf(in.hover) {
		ds.clearInspectHover()
		in.hover = nil
	}
	if in.pressed != nil && root.IsInclusiveAncestorOf(in.pressed) {
		in.pressed = nil
	}
	if in.dragCand != nil && root.IsInclusiveAncestorOf(in.dragCand) {
		in.dragCand = nil
	}
	if in.pendingCapture != nil && root.IsInclusiveAncestorOf(in.pendingCapture) {
		in.pendingCapture = nil
	}
	if in.editNode != nil && root.IsInclusiveAncestorOf(in.editNode) {
		in.editNode = nil
		in.validation = ""
	}
	if in.ceHost != nil && root.IsInclusiveAncestorOf(in.ceHost) {
		in.ceHost = nil
	}
	if in.popup != nil && root.IsInclusiveAncestorOf(in.popup.sel) {
		in.popup = nil
	}
	ds.afNodeRemoved(root) // password manager: SPA sign-in (autofill.go)
}

// handleInput dispatches a platform event (loop goroutine).
func (p *Page) handleInput(ev platform.Event) {
	if p.platInputPre(ev) {
		return // consumed (IME composition, Escape leaving fullscreen)
	}
	defer p.platInputPost(ev)
	switch e := ev.(type) {
	case platform.ResizeEvent:
		p.resize(e.W, e.H)
		return
	case platform.ExposeEvent:
		p.dirty = true
		return
	}
	ds := p.cur
	if ds == nil || ds.unloaded {
		return
	}
	switch e := ev.(type) {
	case platform.MouseEvent:
		ds.in.mods = e.Mods
		ds.handleMouse(e)
	case platform.WheelEvent:
		ds.in.mods = e.Mods
		if e.Mods.Ctrl() {
			// Ctrl+wheel zooms (the browser's business, wheelzoom.go):
			// the page sees the event but nothing scrolls
			ds.zoomWheel(e)
			break
		}
		ds.handleWheel(e)
	case platform.KeyEvent:
		if !e.Down {
			for _, d := range p.allDocs() {
				if d.in.scrollKey == e.Key {
					d.in.scrollKey = ""
				}
			}
		}
		kd := p.keyTarget()
		kd.in.mods = e.Mods
		kd.handleKey(e)
	case platform.TouchEvent:
		p.handleTouch(e) // touch.go
	case platform.FocusEvent:
		for _, d := range p.allDocs() {
			if !e.Focused {
				d.in.scrollKey = ""
			}
			d.in.winFocused = e.Focused
			d.in.blinkStart = time.Now()
		}
		p.dirty = true
	}
}

func (p *Page) resize(w, h int) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return
	}
	if v := &p.responsive; v.owner != nil {
		if v.winW != w || v.winH != h {
			v.winW, v.winH = w, h
			p.fitResponsive()
		}
		return
	}
	if p.vv.on {
		p.vvResize(w, h) // viewport.go
		return
	}
	if w == p.devW && h == p.devH {
		return
	}
	p.comp.invalidate()
	p.devW, p.devH = w, h
	if p.cur != nil {
		p.cur.viewportChanged()
	}
	p.dirty = true
}

// hit returns the element at a viewport point and the local point.
func (ds *docState) hit(vx, vy float64) (*dom.Node, geom.Point) {
	t := ds.layoutTree()
	var n *dom.Node
	var local geom.Point
	if t != nil {
		n, local = ds.hitNode(t, vx, vy)
		if n != nil && n.IsHTMLElement("select") {
			n = listBoxHit(t, n, local) // the option row of a list box (listbox.go)
		}
	}
	for n != nil && n.Type != dom.ElementNode {
		n = n.Parent
	}
	if n == nil {
		if b := ds.doc.Body(); b != nil {
			n = b
		} else {
			n = ds.doc.DocumentElement()
		}
	}
	return n, local
}

func (ds *docState) mouseDetail(button int, local geom.Point) *MouseDetail {
	in := &ds.in
	d := &MouseDetail{
		ClientX: in.mx, ClientY: in.my, PageX: in.mx + ds.scrollX, PageY: in.my + ds.scrollY,
		ScreenX: in.mx, ScreenY: in.my, OffsetX: local.X, OffsetY: local.Y,
		Button: button, Buttons: in.buttons, PointerType: "mouse", PointerID: 1, IsPrimary: true,
	}
	d.Ctrl, d.Shift, d.Alt, d.Meta = modsDetail(in.mods)
	ds.p.touchCompatDetail(d) // a tap's compatibility events (touch.go)
	return d
}

func setRelated(ev *dom.Event, n *dom.Node) {
	if n != nil {
		ev.RelatedTarget = n
	}
}

func (ds *docState) fireMouse(target *dom.Node, typ string, bubbles, cancelable bool, d *MouseDetail, related *dom.Node) bool {
	if target == nil || ds.p.touchCompatSkip(typ) { // touch.go
		return true
	}
	iface := "MouseEvent"
	cp := *d
	if strings.HasPrefix(typ, "pointer") || strings.HasSuffix(typ, "pointercapture") {
		iface = "PointerEvent"
		// the click count belongs to mouse and click events: pointer
		// events report detail 0 (Pointer Events 3)
		cp.Detail = 0
		if typ != "pointerdown" && typ != "pointerup" {
			// no button changed state (Pointer Events: button -1)
			cp.Button = -1
		}
	}
	ev := mouseEvent(typ, bubbles, cancelable, &cp, iface)
	setRelated(ev, related)
	return ds.dispatch(target, ev)
}

// updateHover moves the hover chain to target, firing over/out/enter/leave.
func (ds *docState) updateHover(target *dom.Node, d *MouseDetail) {
	old := ds.in.hover
	if old != nil && (!old.IsConnected() || old.OwnerDocument != ds.doc) {
		old = nil
	}
	if old == target {
		return
	}
	ds.in.hover = target
	ds.mediaHoverChanged(old, target) // default media controls (media.go)
	// :hover matches the new chain before the boundary events fire (a
	// mouseover listener sees the hover style)
	if target != nil && target.IsConnected() {
		ds.doc.SetHover(target)
	} else {
		ds.doc.SetHover(nil)
	}
	if old != nil {
		ds.fireMouse(old, "pointerout", true, true, d, target)
		ds.fireMouse(old, "mouseout", true, true, d, target)
		depth := 0
		for n := old; n != nil && n.Type == dom.ElementNode && depth < 1000; n = n.Parent {
			depth++
			if target != nil && n.IsInclusiveAncestorOf(target) {
				break
			}
			ds.fireMouse(n, "pointerleave", false, false, d, target)
			ds.fireMouse(n, "mouseleave", false, false, d, target)
		}
	}
	if target != nil {
		ds.fireMouse(target, "pointerover", true, true, d, old)
		ds.fireMouse(target, "mouseover", true, true, d, old)
		var chain []*dom.Node
		for n := target; n != nil && n.Type == dom.ElementNode && len(chain) < 1000; n = n.Parent {
			if old != nil && n.IsInclusiveAncestorOf(old) {
				break
			}
			chain = append(chain, n)
		}
		for i := len(chain) - 1; i >= 0; i-- {
			ds.fireMouse(chain[i], "pointerenter", false, false, d, old)
			ds.fireMouse(chain[i], "mouseenter", false, false, d, old)
		}
	}
	if ds.in.hover == target && !(target != nil && target.IsConnected()) {
		ds.doc.SetHover(nil)
	}
}

func (ds *docState) handleMouse(e platform.MouseEvent) {
	p := ds.p
	in := &ds.in
	dpr := p.dpr
	in.mx, in.my = float64(e.X)/dpr, float64(e.Y)/dpr
	in.buttons = e.Buttons
	switch e.Kind {
	case platform.MouseLeave:
		in.haveMouse = false
		d := ds.mouseDetail(0, geom.Point{})
		if dd := in.dnd; dd != nil {
			// the drag left the window: no current target until it returns
			if dd.current != nil {
				ds.fireDrag(dd.current, "dragleave", false, d, dd.data, nil)
			}
			if in.dnd == dd {
				dd.current, dd.immediate, dd.op = nil, nil, "none"
			}
			return
		}
		ds.updateHover(nil, d)
		p.setStatus("")
		return
	case platform.MouseEnter:
		in.haveMouse = true
		return
	}
	in.haveMouse = true

	// popup and scrollbar drags take the pointer
	if in.popup != nil && ds.popupMouse(e) {
		return
	}
	if in.drag != nil {
		if e.Kind == platform.MouseMove {
			ds.dragScroll()
			return
		}
		if e.Kind == platform.MouseUp {
			d := in.drag
			in.drag = nil
			if d.moved {
				ds.pendingScrollEnd(d.node)
			}
			return
		}
	}
	if v := ds.gallery; v != nil && !v.listing && !v.grid {
		if e.Kind == platform.MouseDown && e.Button == platform.ButtonLeft && in.my >= 52 {
			v.dragging, v.mx, v.my = true, in.mx, in.my
			return
		}
		if v.dragging {
			if e.Kind == platform.MouseMove && e.Buttons&1 != 0 {
				v.pan(in.mx, in.my)
			} else {
				v.dragging = false
			}
			return
		}
	}
	if ds.pdf != nil && ds.pdf.isMouseDragging() {
		if e.Kind == platform.MouseMove {
			if e.Buttons&1 == 0 {
				ds.pdf.endSidebarDrag(true)
			} else {
				ds.pdf.moveSidebarDrag(in.mx)
			}
			ds.updateCursorStatus()
			return
		}
		if e.Kind == platform.MouseUp && e.Button == platform.ButtonLeft {
			moved := ds.pdf.endSidebarDrag(true)
			in.pressed = nil
			in.pressDragged = false
			ds.doc.SetActive(nil)
			ds.updateCursorStatus()
			if !moved && in.clickCount == 2 {
				ds.pdf.resetSidebarWidth()
			}
			return
		}
	}
	if e.Kind == platform.MouseDown && e.Button == platform.ButtonLeft && ds.startScrollbarDrag() {
		return
	}
	if in.captureTarget == nil && in.pendingCapture == nil && ds.routeMouseToFrame(e) {
		return
	}
	if e.Kind == platform.MouseDown && ds.parent == nil {
		p.focusDoc = nil
	}

	target, local := ds.hit(in.mx, in.my)
	d := ds.mouseDetail(e.Button, local)
	if e.Kind == platform.MouseDown && d.PointerType == "touch" && in.pendingCapture == nil {
		in.pendingCapture = target // implicit capture of direct manipulation pointers
	}
	if in.pendingCapture != in.captureTarget {
		ds.processPointerCapture(d)
		if !ds.current() {
			return
		}
	}
	captured := ds.captured()
	if c := captured; c != nil {
		target = c
	}

	switch e.Kind {
	case platform.MouseMove:
		if in.dnd != nil {
			if e.Buttons&1 == 0 {
				ds.dndFinish(d, false) // the button was released elsewhere
			} else {
				ds.dndMove(d)
			}
			return
		}
		if in.dragCand != nil && e.Buttons&1 != 0 && ds.dndPastThreshold() {
			if ds.dndStart(d) {
				return
			}
		}
		if in.pressed != nil && e.Buttons&3 != 0 && ds.dndPastThreshold() {
			in.pressDragged = true
		}
		ds.updateHover(target, d)
		ds.mediaPointerMove(target, d) // media controls: idle hide, seek bar drag (media_ui.go)
		ds.fireMouse(target, "pointermove", true, true, d, nil)
		ds.fireMouse(target, "mousemove", true, true, d, nil)
		ds.rangeMouseMove(e.Buttons&1 != 0) // rangeinput.go
		if in.lb.drag != nil && ds.current() {
			if e.Buttons&1 != 0 {
				ds.listBoxDragMove() // listbox.go
			} else {
				ds.listBoxMouseUp() // the button was released elsewhere
			}
		}
		if in.selecting && in.editNode != nil && e.Buttons&1 != 0 {
			if idx, ok := ds.caretFromPoint(in.editNode); ok {
				in.caret = idx
				in.blinkStart = time.Now()
				p.dirty = true
				ds.revealFieldCaret(in.editNode)
			}
		} else if in.selDragging && e.Buttons&1 != 0 {
			ds.selectionMouseMove()
		}
		ds.updateCursorStatus()
	case platform.MouseDown:
		ds.updateHover(target, d)
		now := time.Now()
		if now.Sub(in.lastClick) < dblClickTime && math.Abs(in.mx-in.lastClickX) < 5 && math.Abs(in.my-in.lastClickY) < 5 {
			in.clickCount++
		} else {
			in.clickCount = 1
		}
		in.lastClick, in.lastClickX, in.lastClickY = now, in.mx, in.my
		d.Detail = in.clickCount
		in.pressed = target
		in.dragCand, in.dragSel = nil, false
		if e.Button == platform.ButtonLeft || e.Button == platform.ButtonRight {
			in.pressX, in.pressY, in.pressDragged = in.mx, in.my, false
		}
		ok := ds.fireMouse(target, "pointerdown", true, true, d, nil)
		ok2 := ds.fireMouse(target, "mousedown", true, true, d, nil)
		if !ds.current() {
			return
		}
		if ok && ok2 && e.Button == platform.ButtonLeft && ds.mediaPress(target, d) {
			// a seek bar or volume drag starts (media_ui.go): no selection
		} else if ok && ok2 && e.Button == platform.ButtonLeft && ds.rangePress(target) {
			// a range input's thumb follows the pointer (rangeinput.go)
		} else if ok && ok2 && e.Button == platform.ButtonLeft && ds.pdf != nil && ds.pdf.startSidebarMouseDrag(target, in.mx, in.clickCount) {
			// PDF sidebar resize drag starts (pdfview.go): no text selection
		} else if ok && ok2 && e.Button == platform.ButtonLeft && ds.game != nil && ds.game.onMouseDown(target) {
			// Deep run canvas press (deeprun.go): immediate swim, no text selection
		} else if ok && ok2 && e.Button == platform.ButtonLeft {
			ds.mouseDownDefault(target)
			if ds.current() && ds.listBoxMouseDown(target) { // listbox.go
				// a list box selects options: no text selection, no drag
			} else if ds.current() && !ds.dndCandidate(target) {
				ds.selectionMouseDown(target)
				if in.dragCand != nil {
					in.selDragging = false // a draggable element drags, it does not select
				}
			}
		} else if ok && !ok2 && e.Button == platform.ButtonLeft && ds.selectionAllowed() &&
			target != nil && target.IsConnected() && focusableAncestor(target) == nil &&
			editingHost(target) == nil && mediaAncestor(target) == nil && selectAncestor(target) == nil &&
			draggableTrue(target) == nil && draggableAncestor(target) == nil && !target.IsHTMLElement("canvas") {
			// Recover only selection, without restoring focus or drag actions.
			ds.selectionMouseDown(target)
		}
		if target != nil && target.IsConnected() && e.Button == platform.ButtonLeft {
			ds.doc.SetActive(target)
		}
	case platform.MouseUp:
		ds.mediaRelease(e.Button == platform.ButtonLeft) // media_ui.go
		if e.Button == platform.ButtonLeft {
			ds.rangeRelease() // rangeinput.go
		}
		if in.dnd != nil {
			ds.dndFinish(d, true)
			return
		}
		if in.dragCand != nil && in.dragSel && e.Button == platform.ButtonLeft {
			// a press inside the selection that did not drag: a click
			// there collapses the selection
			if p := in.dragSelPos; p.valid() {
				_ = ds.doc.Selection().Collapse(p.node, p.off)
				ds.p.dirty = true
			}
		}
		in.dragCand, in.dragSel = nil, false
		d.Detail = in.clickCount
		ds.fireMouse(target, "pointerup", true, true, d, nil)
		ds.fireMouse(target, "mouseup", true, true, d, nil)
		if !ds.current() {
			return
		}
		if e.Button == platform.ButtonLeft && in.lb.drag != nil {
			ds.listBoxMouseUp() // input and change before click (listbox.go)
			if !ds.current() {
				return
			}
		}
		if in.buttons == 0 && (in.pendingCapture != nil || in.captureTarget != nil) {
			// implicit release after pointerup
			in.pendingCapture = nil
			ds.processPointerCapture(d)
			if !ds.current() {
				return
			}
		}
		in.selecting = false
		in.selDragging = false
		pressed := in.pressed
		in.pressed = nil
		dragged := in.pressDragged
		in.pressDragged = false
		ds.doc.SetActive(nil)
		if e.Button == platform.ButtonRight && d.Shift && target != nil {
			ds.openContextMenu(target)
			return
		}
		if pressed == nil || target == nil {
			return
		}
		if dragged && e.Button == platform.ButtonLeft && draggableAncestor(pressed) != nil {
			// a link/image drag (we have no drag and drop; the drag
			// selected text instead): no click, no navigation
			return
		}
		clickTarget := commonAncestor(pressed, target)
		if clickTarget == nil {
			return
		}
		if inDisabledControl(clickTarget) {
			// disabled form controls get no click (HTML: "must prevent
			// any click events ... from being dispatched")
			return
		}
		switch e.Button {
		case platform.ButtonLeft:
			ds.click(clickTarget, d)
			if in.clickCount == 2 && ds.current() {
				ds.fireMouse(clickTarget, "dblclick", true, true, d, nil)
			}
		case platform.ButtonMiddle:
			if ds.fireMouse(clickTarget, "auxclick", true, true, d, nil) {
				if link := linkAncestor(clickTarget); link != nil {
					ds.followLink(link, true)
				}
			}
		case platform.ButtonRight:
			ds.fireMouse(clickTarget, "auxclick", true, true, d, nil)
			appGesture := captured != nil || dragged || ds.dndPastThreshold() ||
				target.IsHTMLElement("canvas") || pressed.IsHTMLElement("canvas")
			if ds.current() && ds.userMenu(clickTarget, d, appGesture) {
				ds.openContextMenu(target) // contextmenu.go
			}
		case platform.ButtonBack:
			ds.post("navigation", func() { ds.p.historyGo(-1) })
		case platform.ButtonForward:
			ds.post("navigation", func() { ds.p.historyGo(1) })
		}
	}
}

// click dispatches a trusted click; dom runs activation behaviour (links,
// checkboxes, submit buttons, labels, summary) through ActivationHook.
func (ds *docState) click(target *dom.Node, d *MouseDetail) {
	cp := *d
	// click is a PointerEvent (UI Events); dom runs activation behavior
	// for every MouseEvent subclass
	ev := mouseEvent("click", true, true, &cp, "PointerEvent")
	ok := ds.dispatch(target, ev)
	if ok && ds.current() {
		if ds.game != nil && ds.game.onCanvasClick(target, &cp) { // Deep run a11y/synthetic click (deeprun.go)
			return
		}
		if m := mediaAncestor(target); m != nil && ds.mediaClick(m, &cp) { // default media controls (media.go)
			return
		}
		if sel := selectAncestor(target); sel != nil && !sel.IsDisabled() {
			ds.openSelectPopup(sel)
		} else {
			ds.touchPickerSheet(target) // touchforms.go: date, time and color pickers on touch screens
		}
	}
}

func commonAncestor(a, b *dom.Node) *dom.Node {
	for n := a; n != nil; n = n.Parent {
		if n.IsInclusiveAncestorOf(b) {
			if n.Type == dom.ElementNode {
				return n
			}
			return nil
		}
	}
	return nil
}

// draggableAncestor returns the link or image a press on n would drag
// (draggable by default), nil if none or draggable="false".
func draggableAncestor(n *dom.Node) *dom.Node {
	for ; n != nil; n = n.Parent {
		if n.Type != dom.ElementNode {
			continue
		}
		if v, ok := n.GetAttribute("draggable"); ok && strings.EqualFold(strings.TrimSpace(v), "false") && n.IsHTML() {
			// not draggable: a selection drag; still never navigate
			if linkAncestor(n) != nil {
				return n
			}
			return nil
		}
		if n.IsHTMLElement("img") || linkAncestor(n) == n {
			return n
		}
	}
	return nil
}

// inDisabledControl reports whether n is, or is inside, a disabled
// button, input, select or textarea.
func inDisabledControl(n *dom.Node) bool {
	for i := 0; n != nil && i < 4096; i, n = i+1, n.Parent {
		if n.Type != dom.ElementNode || !n.IsHTML() {
			continue
		}
		switch n.LocalName {
		case "button", "input", "select", "textarea":
			return n.IsDisabled()
		}
	}
	return false
}

func linkAncestor(n *dom.Node) *dom.Node {
	for ; n != nil; n = n.Parent {
		if n.Type == dom.ElementNode && (n.IsHTMLElement("a") || n.IsHTMLElement("area")) && n.HasAttribute("href") {
			return n
		}
		if n.Type == dom.ElementNode && n.IsSVG() && n.LocalName == "a" {
			return n
		}
	}
	return nil
}

func selectAncestor(n *dom.Node) *dom.Node {
	for ; n != nil; n = n.Parent {
		if n.IsHTMLElement("select") {
			if isListBox(n) { // listbox.go
				return nil
			}
			return n
		}
		if n.IsHTMLElement("option") || n.IsHTMLElement("optgroup") {
			continue
		}
		return nil
	}
	return nil
}

// focusableAncestor returns the element a click on n focuses: the nearest
// flat-tree inclusive ancestor that is focusable (and not disabled) or a
// delegatesFocus shadow host's delegate (dom.Node.ClickFocusTarget).
func focusableAncestor(n *dom.Node) *dom.Node {
	for i := 0; n != nil && i < 4096; i++ {
		f := n.ClickFocusTarget()
		if f == nil {
			return nil
		}
		if !f.IsDisabled() {
			return f
		}
		// a disabled control: keep looking above it
		if p := f.FlatTreeParent(); p != nil {
			n = p
		} else {
			n = f.ShadowIncludingParent()
		}
	}
	return nil
}

// mouseDownDefault implements focus changes and caret placement.
func (ds *docState) mouseDownDefault(target *dom.Node) {
	f := focusableAncestor(target)
	if f != ds.doc.Focused() {
		ds.focus(f, false)
	}
	if f != nil && isTextControl(f) && f == ds.in.editNode {
		if idx, ok := ds.caretFromPoint(f); ok {
			ds.in.caret = idx
			if !ds.in.mods.Shift() {
				ds.in.anchor = idx
			}
			if ds.in.clickCount == 2 {
				ds.selectWord()
			} else if ds.in.clickCount >= 3 {
				ds.in.anchor, ds.in.caret = 0, len([]rune(f.EditText()))
			}
			ds.in.selecting = true
			ds.in.blinkStart = time.Now()
			ds.p.dirty = true
		}
	}
	if f != nil && isTextControl(f) && ds.in.popup == nil {
		ds.afMouseDown(f) // autofill suggestions (autofill.go)
	}
}

func (ds *docState) updateCursorStatus() {
	p := ds.p
	in := &ds.in
	t := ds.layoutTree()
	if t == nil {
		return
	}
	h := ds.hitInfo(t, in.mx, in.my)
	cur := platform.CursorFromCSS(h.Cursor)
	if in.popup != nil {
		cur = platform.CursorDefault
	}
	if ds.pdf != nil && ds.pdf.isMouseDragging() {
		cur = platform.CursorColResize
	}
	if cur != p.cursor {
		p.cursor = cur
		if p.cfg.OnCursor != nil {
			p.cfg.OnCursor(cur)
		}
	}
	status := ""
	if l := h.Link; l != nil {
		status = l.ResolveURLAttr("href")
		if status == "" {
			status, _ = l.GetAttribute("href")
			if status == "" {
				status, _ = l.GetAttributeNS("http://www.w3.org/1999/xlink", "href")
			}
		}
	}
	p.setStatus(status)
}

func (p *Page) setStatus(s string) {
	if s == p.status {
		return
	}
	p.status = s
	if p.cfg.OnStatus != nil {
		p.cfg.OnStatus(s)
	}
}

// ---------------------------------------------------------------------------
// Focus

// commitField finishes sanitization before listeners can observe change.
func (ds *docState) commitField(n *dom.Node, blur bool) {
	if !isTextControl(n) {
		return
	}
	edited := n.CommitEdit()
	if edited {
		ds.p.dirty = true
	}
	if (edited || blur) && n.Value() != ds.in.focusValue {
		ds.in.focusValue = n.Value()
		ds.dispatch(n, dom.NewEvent("change", true, false))
	}
}

// focus moves focus to n (nil = none), firing blur/focusout/focus/focusin
// and change for edited text fields.
func (ds *docState) focus(n *dom.Node, keyboard bool) {
	old := ds.doc.Focused()
	if old == n {
		return
	}
	if n != nil && (!n.IsConnected() || n.OwnerDocument != ds.doc) {
		return
	}
	if old != nil {
		ds.p.confirmComposition(ds, old) // compositionend before blur (ime.go)
		ds.commitField(old, true)
		ev := dom.NewEvent("blur", false, false)
		ev.Interface = "FocusEvent"
		ev.Composed = true
		setRelated(ev, n)
		ds.dispatch(old, ev)
		ev2 := dom.NewEvent("focusout", true, false)
		ev2.Interface = "FocusEvent"
		ev2.Composed = true
		setRelated(ev2, n)
		ds.dispatch(old, ev2)
	}
	if !ds.current() {
		return
	}
	if n != nil && !n.IsConnected() {
		n = nil
	}
	ds.doc.SetFocus(n, keyboard || (n != nil && isTextControl(n)))
	ds.storeEditSelection()
	ds.in.validation = ""
	ds.in.editNode = nil
	if n != nil && isTextControl(n) {
		v := n.EditText()
		ds.in.editNode = n
		ds.in.editValue = v
		ds.in.focusValue = n.Value()
		l := len([]rune(v))
		ds.in.caret = l
		ds.in.anchor = l
		if keyboard {
			ds.in.anchor = 0
		}
		ds.in.blinkStart = time.Now()
		ds.in.winFocused = true
	}
	ds.ceFocused(n, true)
	ds.p.dirty = true
	if n != nil {
		ev := dom.NewEvent("focus", false, false)
		ev.Interface = "FocusEvent"
		ev.Composed = true
		setRelated(ev, old)
		ds.dispatch(n, ev)
		ev2 := dom.NewEvent("focusin", true, false)
		ev2.Interface = "FocusEvent"
		ev2.Composed = true
		setRelated(ev2, old)
		ds.dispatch(n, ev2)
		if keyboard {
			ds.scrollIntoViewIfNeeded(n)
		}
	}
}

// focusChangedByScript updates editing state after script focus()/blur()
// (events were fired by the script window).
func (ds *docState) focusChangedByScript(n *dom.Node) {
	if old := ds.in.editNode; old != nil && old != n {
		ds.commitField(old, false)
		if !ds.current() || ds.doc.Focused() != n {
			return
		}
	}
	ds.storeEditSelection()
	ds.in.validation = ""
	ds.in.editNode = nil
	if n != nil && isTextControl(n) {
		v := n.EditText()
		ds.in.editNode = n
		ds.in.editValue = v
		ds.in.focusValue = n.Value()
		l := len([]rune(v))
		ds.in.caret, ds.in.anchor = l, l
		ds.in.blinkStart = time.Now()
		ds.in.winFocused = true
	}
	ds.ceFocused(n, true)
	ds.p.dirty = true
}

// tabOrder returns the sequential focus navigation order.
func (ds *docState) tabOrder() []*dom.Node {
	nodes, _ := ds.tabOrderWithin(100001)
	return nodes
}

// Use the browser's own focus traversal for Accessibility, with a
// smaller inspection budget. A partial list cannot establish positions.
func (ds *docState) tabOrderWithin(limit int) ([]*dom.Node, bool) {
	t := ds.layoutTree()
	var pos, zero []*dom.Node
	count := 0
	limited := false
	// sequential focus navigation walks the flat tree (shadow trees in
	// place of their hosts' children, slotted nodes at their slots);
	// delegatesFocus hosts are skipped in favour of their delegates, which
	// the walk reaches inside the shadow tree
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		if count >= limit || depth > 4096 {
			limited = true
			return
		}
		count++
		if n.Type == dom.ElementNode {
			if n.IsHTMLElement("template") {
				return
			}
			ok := n.IsFocusable() && !n.IsDisabled() && n.TabIndex() >= 0 &&
				!(n.IsHTMLElement("input") && n.InputType() == "hidden") &&
				(t == nil || t.BoxOf(n) != nil)
			if sr := n.ShadowRoot(); sr != nil && sr.Shadow() != nil && sr.Shadow().DelegatesFocus {
				ok = false
			}
			if ok {
				if n.TabIndex() > 0 {
					pos = append(pos, n)
				} else {
					zero = append(zero, n)
				}
			}
		} else if n.Type != dom.DocumentNode && n.Type != dom.DocumentFragmentNode {
			return
		}
		for c := range dom.FlatTreeChildren(n) {
			if count >= limit {
				limited = true
				break
			}
			walk(c, depth+1)
		}
	}
	walk(&ds.doc.Node, 0)
	slices.SortStableFunc(pos, func(a, b *dom.Node) int {
		return cmp.Compare(a.TabIndex(), b.TabIndex())
	})
	return append(pos, zero...), limited
}

func (ds *docState) focusNext(back bool) {
	order := ds.tabOrder()
	if len(order) == 0 {
		return
	}
	cur := ds.doc.Focused()
	idx := -1
	for i, n := range order {
		if n == cur {
			idx = i
			break
		}
	}
	var next int
	switch {
	case idx < 0 && back:
		next = len(order) - 1
	case idx < 0:
		next = 0
	case back && idx == 0, !back && idx == len(order)-1:
		ds.focus(nil, true) // focus leaves the document (to the browser chrome)
		return
	case back:
		next = idx - 1
	default:
		next = idx + 1
	}
	ds.focus(order[next], true)
}

// ---------------------------------------------------------------------------
// Keyboard

func (ds *docState) handleKey(k platform.KeyEvent) {
	in := &ds.in
	if k.Down && k.Key == "Escape" && in.validation != "" {
		in.validation = ""
		ds.p.dirty = true
	}
	if in.popup != nil && k.Down {
		if ds.popupKey(k) {
			return
		}
	}
	target := ds.doc.Focused()
	if target == nil {
		target = ds.doc.Body()
		if target == nil {
			target = ds.doc.DocumentElement()
		}
	}
	if target == nil {
		return
	}
	if ds.controlShortcut(k, target) {
		return
	}
	if k.Down && in.dnd != nil && ds.dndKey(k.Key) {
		return
	}
	if !k.Down {
		ok := ds.dispatch(target, keyEvent("keyup", k))
		if ok && ds.current() && k.Key == " " {
			if f := ds.doc.Focused(); f != nil && isButtonLike(f) {
				ds.syntheticClick(f)
			}
		}
		return
	}
	ok := ds.dispatch(target, keyEvent("keydown", k))
	if !ds.current() {
		return
	}
	isChar := k.Text != "" && !k.Mods.Ctrl() && !k.Mods.Alt() && !k.Mods.Meta() && []rune(k.Text)[0] >= 0x20 && []rune(k.Text)[0] != 0x7f
	if ok && (isChar || k.Key == "Enter") {
		ok = ds.dispatch(target, keyEvent("keypress", k))
		if !ds.current() {
			return
		}
	}
	if !ok {
		return
	}
	f := ds.doc.Focused()
	if ds.preview != nil && ds.preview.View != nil && ds.previewKey(f, k) {
		return
	}
	if k.Key == "ArrowDown" && f != nil && f == in.editNode && !f.IsHTMLElement("textarea") && !k.Mods.Ctrl() && !k.Mods.Alt() && ds.afKeyOpen(f) {
		return // autofill suggestions (autofill.go)
	}
	if f != nil && f == in.editNode && isTextControl(f) {
		if ds.editKey(f, k, isChar) {
			return
		}
	} else if host := ds.ceKeyHost(f); host != nil {
		if ds.ceKey(host, k, isChar) {
			return
		}
	} else if in.cb && ds.caretBrowseKey(f, k) { // caretbrowse.go
		return
	}
	ds.keyDefault(f, k)
}

func isButtonLike(n *dom.Node) bool {
	if n.IsHTMLElement("button") || n.IsHTMLElement("summary") {
		return true
	}
	if n.IsHTMLElement("input") {
		switch n.InputType() {
		case "button", "submit", "reset", "image", "checkbox", "radio", "file", "color":
			return true
		}
	}
	return false
}

// syntheticClick fires a click as keyboard activation does.
func (ds *docState) syntheticClick(n *dom.Node) {
	d := ds.mouseDetail(0, geom.Point{})
	d.Detail = 0
	ds.click(n, d)
}

// keyDefault implements default actions of keys outside text editing.
func (ds *docState) keyDefault(f *dom.Node, k platform.KeyEvent) {
	if ds.mediaKey(f, k.Key, k.Mods.Ctrl(), k.Mods.Alt(), k.Mods.Meta()) { // media.go
		return
	}
	if ds.listBoxKey(f, k) { // listbox.go
		return
	}
	if ds.selectNavKey(f, k) { // selectkeys.go: Home/End/PageUp/PageDown, type-ahead
		return
	}
	if ds.gallery != nil && ds.gallery.key(k) {
		return
	}
	if ds.pdf != nil && ds.pdf.onKey(f, k) { // pdfview.go: sidebar resize handle
		return
	}
	if ds.game != nil && ds.game.onKey(f, k) { // deeprun.go: Deep run controls
		return
	}
	switch k.Key {
	case "Tab":
		if !k.Mods.Ctrl() && !k.Mods.Alt() {
			ds.focusNext(k.Mods.Shift())
		}
		return
	case "Enter":
		if f != nil {
			if linkAncestor(f) != nil && (f.IsHTMLElement("a") || f.IsHTMLElement("area")) {
				ds.syntheticClick(f)
				return
			}
			if f.IsHTMLElement("button") || f.IsHTMLElement("summary") || f.IsHTMLElement("input") && isButtonLike(f) && f.InputType() != "checkbox" && f.InputType() != "radio" {
				ds.syntheticClick(f)
				return
			}
		}
	case " ":
		if f != nil && isButtonLike(f) {
			return // click on keyup
		}
		if f != nil && f.IsHTMLElement("select") && !isListBox(f) {
			ds.openSelectPopup(f)
			return
		}
	case "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight":
		if f != nil && (k.Key == "ArrowUp" || k.Key == "ArrowDown") && f.IsHTMLElement("select") && !f.IsMultipleSelect() {
			ds.cycleSelect(f, k.Key == "ArrowDown")
			return
		}
		if f != nil && f.IsHTMLElement("input") && f.InputType() == "radio" && !k.Mods.Ctrl() && !k.Mods.Alt() && !k.Mods.Meta() {
			ds.radioArrow(f, k.Key == "ArrowDown" || k.Key == "ArrowRight")
			return
		}
	case "Escape":
		ds.dialogEscape()
		return
	case "c", "C", "Insert":
		if ds.p.accel(k.Mods) && (k.Key != "Insert" || !ds.p.macKeys()) && (f == nil || !isTextControl(f)) {
			ds.copySelection()
			return
		}
	case "x", "X":
		if ds.p.accel(k.Mods) && !k.Mods.Alt() && (f == nil || !isTextControl(f)) {
			ds.clipCopySelection(true) // the cut event; nothing to delete here
			return
		}
	case "v", "V":
		if ds.p.accel(k.Mods) && !k.Mods.Alt() && (f == nil || !isTextControl(f)) {
			ds.clipPasteDocument() // clipevents.go
			return
		}
	case "a", "A":
		if ds.p.accel(k.Mods) && (f == nil || !isTextControl(f)) {
			ds.selectAll()
			return
		}
	}
	if f != nil && f.IsHTMLElement("select") && !f.IsMultipleSelect() && ds.selectTypeAhead(f, k) {
		return
	}
	if f != nil && (f.IsHTMLElement("select") || isTextControl(f)) {
		if k.Key != "PageUp" && k.Key != "PageDown" {
			return
		}
	}
	ds.keyScroll(f, k)
}

// radioArrow moves focus and checkedness to the next (or previous)
// enabled, rendered radio button of f's group, wrapping around, the way
// browsers handle arrow keys on a radio button (a simulated click on the
// new radio, so input/change fire as for a click).
func (ds *docState) radioArrow(f *dom.Node, forward bool) {
	group := f.RadioGroup()
	if len(group) > 4096 {
		group = group[:4096]
	}
	idx := -1
	for i, r := range group {
		if r == f {
			idx = i
			break
		}
	}
	if idx < 0 || len(group) < 2 {
		return
	}
	t := ds.layoutTree()
	for step := 1; step < len(group); step++ {
		var i int
		if forward {
			i = (idx + step) % len(group)
		} else {
			i = (idx - step + len(group)) % len(group)
		}
		r := group[i]
		if r.IsDisabled() || !r.IsConnected() || (t != nil && t.BoxOf(r) == nil) {
			continue
		}
		ds.focus(r, true)
		if !ds.current() || ds.doc.Focused() != r {
			return
		}
		ds.syntheticClick(r)
		return
	}
}

// typeAheadTimeout is how long typed characters accumulate into one
// type-ahead search string on a closed select.
const typeAheadTimeout = time.Second

// selectTypeAhead selects the next option of a focused closed select
// whose label starts with the typed characters (HTML type-ahead: one
// repeated character cycles through the options starting with it).
func (ds *docState) selectTypeAhead(sel *dom.Node, k platform.KeyEvent) bool {
	in := &ds.in
	if k.Text == "" || k.Mods.Ctrl() || k.Mods.Alt() || k.Mods.Meta() {
		return false
	}
	r := []rune(k.Text)
	if len(r) != 1 || r[0] < 0x20 || r[0] == 0x7f || (r[0] == ' ' && in.typeAhead == "") {
		return false
	}
	now := time.Now()
	if in.typeAheadSel != sel || now.Sub(in.typeAheadAt) > typeAheadTimeout {
		in.typeAhead = ""
	}
	in.typeAheadSel, in.typeAheadAt = sel, now
	if len(in.typeAhead) < 64 {
		in.typeAhead += strings.ToLower(k.Text)
	}
	prefix := in.typeAhead
	// a run of one character cycles through the options starting with it
	same := true
	for _, c := range prefix {
		if c != []rune(prefix)[0] {
			same = false
			break
		}
	}
	opts := sel.Options()
	if len(opts) == 0 {
		return true
	}
	cur := sel.SelectedIndex()
	start := cur + 1
	if same {
		prefix = string([]rune(prefix)[:1])
	} else {
		start = max(cur, 0) // a longer prefix may still match the current option
	}
	for step := 0; step < len(opts) && step < 100000; step++ {
		i := (start + step) % len(opts)
		if i < 0 {
			i += len(opts)
		}
		o := opts[i]
		if o.IsDisabled() {
			continue
		}
		label := strings.ToLower(strings.TrimSpace(o.OptionText()))
		if strings.HasPrefix(label, prefix) {
			ds.setSelectIndex(sel, i)
			return true
		}
	}
	return true
}

func (ds *docState) keyScroll(f *dom.Node, k platform.KeyEvent) {
	vp := ds.viewport()
	dx, dy := 0.0, 0.0
	key := k.Key
	if ds.p.macKeys() && k.Mods.Meta() && !k.Mods.Ctrl() && !k.Mods.Alt() {
		// ⌘↑/⌘↓ go to the top/bottom of the page on macOS
		switch key {
		case "ArrowUp":
			key = "Home"
		case "ArrowDown":
			key = "End"
		default:
			return
		}
	}
	if ds.book != nil {
		switch key {
		case "ArrowLeft", "PageUp":
			ds.bookStep(-1)
			return
		case "ArrowRight", "PageDown":
			ds.bookStep(1)
			return
		}
	}
	switch key {
	case "ArrowDown":
		dy = lineScroll
	case "ArrowUp":
		dy = -lineScroll
	case "ArrowLeft":
		dx = -lineScroll
	case "ArrowRight":
		dx = lineScroll
	case "PageDown":
		dy = vp.H * 0.875
	case "PageUp":
		dy = -vp.H * 0.875
	case " ":
		dy = vp.H * 0.875
		if k.Mods.Shift() {
			dy = -dy
		}
	case "Home", "End":
		var y float64
		if key == "End" {
			t := ds.layoutTree()
			if t == nil {
				return
			}
			_, y = t.DocumentSize()
		}
		oldY := ds.scrollY
		ds.scrollTo(ds.scrollX, y)
		if ds.scrollY != oldY {
			ds.in.scrollKey = k.Key
			ds.tagScrollEnd(nil, scrollKeyboard)
		}
		return
	default:
		return
	}
	start := f
	if start == nil {
		start = ds.in.hover
	}
	ds.in.scrollKey = k.Key
	ds.scrollByOpts(start, dx, dy, scrollKeyboard)
}
