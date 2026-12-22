package engine

import (
	"math"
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
}

type inputState struct {
	hover      *dom.Node
	mx, my     float64 // pointer, viewport CSS px
	haveMouse  bool
	buttons    int
	pressed    *dom.Node
	clickCount int
	lastClick  time.Time
	lastClickX float64
	lastClickY float64
	mods       platform.Mods

	// text editing of the focused input/textarea
	editNode     *dom.Node
	caret        int // rune index
	anchor       int // selection anchor (== caret when no selection)
	editValue    string
	focusValue   string
	blinkStart   time.Time
	selecting    bool
	winFocused   bool
	paintedPhase int

	drag         *scrollDrag
	scrollEvents map[*dom.Node]bool
	popup        *selectPopup

	captureFrame *docState // frame receiving the pointer while a button is held
	hoverFrame   *docState // frame under the pointer

	// text selection in page content
	selDragging bool
	selAnchor   textPos
}

func (in *inputState) blinkPhase() int {
	return int((time.Since(in.blinkStart) / caretBlink) % 2)
}

func (in *inputState) caretVisible() bool {
	return in.editNode != nil && in.winFocused
}

func (in *inputState) nodeRemoved(ds *docState, root *dom.Node) {
	if in.hover != nil && root.IsInclusiveAncestorOf(in.hover) {
		in.hover = nil
	}
	if in.pressed != nil && root.IsInclusiveAncestorOf(in.pressed) {
		in.pressed = nil
	}
	if in.editNode != nil && root.IsInclusiveAncestorOf(in.editNode) {
		in.editNode = nil
	}
	if in.popup != nil && root.IsInclusiveAncestorOf(in.popup.sel) {
		in.popup = nil
	}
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
		ds.handleWheel(e)
	case platform.KeyEvent:
		kd := p.keyTarget()
		kd.in.mods = e.Mods
		kd.handleKey(e)
	case platform.FocusEvent:
		for _, d := range p.allDocs() {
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
	if w == p.devW && h == p.devH {
		return
	}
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
		n, local = t.HitTest(vx+ds.scrollX, vy+ds.scrollY)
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
	return d
}

func setRelated(ev *dom.Event, n *dom.Node) {
	if n != nil {
		ev.RelatedTarget = n
	}
}

func (ds *docState) fireMouse(target *dom.Node, typ string, bubbles, cancelable bool, d *MouseDetail, related *dom.Node) bool {
	if target == nil {
		return true
	}
	iface := "MouseEvent"
	if strings.HasPrefix(typ, "pointer") {
		iface = "PointerEvent"
	}
	cp := *d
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
	if target != nil && target.IsConnected() {
		ds.doc.SetHover(target)
	} else {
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
			in.drag = nil
			return
		}
	}
	if e.Kind == platform.MouseDown && e.Button == platform.ButtonLeft && ds.startScrollbarDrag() {
		return
	}
	if ds.routeMouseToFrame(e) {
		return
	}
	if e.Kind == platform.MouseDown && ds.parent == nil {
		p.focusDoc = nil
	}

	target, local := ds.hit(in.mx, in.my)
	d := ds.mouseDetail(e.Button, local)

	switch e.Kind {
	case platform.MouseMove:
		ds.updateHover(target, d)
		ds.fireMouse(target, "pointermove", true, true, d, nil)
		ds.fireMouse(target, "mousemove", true, true, d, nil)
		if in.selecting && in.editNode != nil && e.Buttons&1 != 0 {
			if idx, ok := ds.caretFromPoint(in.editNode); ok {
				in.caret = idx
				in.blinkStart = time.Now()
				p.dirty = true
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
		ok := ds.fireMouse(target, "pointerdown", true, true, d, nil)
		ok2 := ds.fireMouse(target, "mousedown", true, true, d, nil)
		if !ds.current() {
			return
		}
		if ok && ok2 && e.Button == platform.ButtonLeft {
			ds.mouseDownDefault(target)
			if ds.current() {
				ds.selectionMouseDown(target)
			}
		}
		if target != nil && target.IsConnected() && e.Button == platform.ButtonLeft {
			ds.doc.SetActive(target)
		}
	case platform.MouseUp:
		d.Detail = in.clickCount
		ds.fireMouse(target, "pointerup", true, true, d, nil)
		ds.fireMouse(target, "mouseup", true, true, d, nil)
		if !ds.current() {
			return
		}
		in.selecting = false
		in.selDragging = false
		pressed := in.pressed
		in.pressed = nil
		ds.doc.SetActive(nil)
		if pressed == nil || target == nil {
			return
		}
		clickTarget := commonAncestor(pressed, target)
		if clickTarget == nil {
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
			ds.fireMouse(clickTarget, "contextmenu", true, true, d, nil)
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
		if sel := selectAncestor(target); sel != nil && !sel.IsDisabled() {
			ds.openSelectPopup(sel)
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
			if n.IsMultipleSelect() {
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
				ds.in.anchor, ds.in.caret = 0, len([]rune(f.Value()))
			}
			ds.in.selecting = true
			ds.in.blinkStart = time.Now()
			ds.p.dirty = true
		}
	}
}

func (ds *docState) updateCursorStatus() {
	p := ds.p
	in := &ds.in
	t := ds.layoutTree()
	if t == nil {
		return
	}
	x, y := in.mx+ds.scrollX, in.my+ds.scrollY
	cur := platform.CursorFromCSS(t.CursorAt(x, y))
	if in.popup != nil {
		cur = platform.CursorDefault
	}
	if cur != p.cursor {
		p.cursor = cur
		if p.cfg.OnCursor != nil {
			p.cfg.OnCursor(cur)
		}
	}
	status := ""
	if l := t.LinkAt(x, y); l != nil {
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
		if isTextControl(old) && old.Value() != ds.in.focusValue {
			ch := dom.NewEvent("change", true, false)
			ds.dispatch(old, ch)
		}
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
	ds.in.editNode = nil
	if n != nil && isTextControl(n) {
		v := n.Value()
		ds.in.editNode = n
		ds.in.editValue = v
		ds.in.focusValue = v
		l := len([]rune(v))
		ds.in.caret = l
		ds.in.anchor = l
		if keyboard {
			ds.in.anchor = 0
		}
		ds.in.blinkStart = time.Now()
		ds.in.winFocused = true
	}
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
	ds.in.editNode = nil
	if n != nil && isTextControl(n) {
		v := n.Value()
		ds.in.editNode = n
		ds.in.editValue = v
		ds.in.focusValue = v
		l := len([]rune(v))
		ds.in.caret, ds.in.anchor = l, l
		ds.in.blinkStart = time.Now()
		ds.in.winFocused = true
	}
	ds.p.dirty = true
}

// tabOrder returns the sequential focus navigation order.
func (ds *docState) tabOrder() []*dom.Node {
	t := ds.layoutTree()
	var pos, zero []*dom.Node
	count := 0
	// sequential focus navigation walks the flat tree (shadow trees in
	// place of their hosts' children, slotted nodes at their slots);
	// delegatesFocus hosts are skipped in favour of their delegates, which
	// the walk reaches inside the shadow tree
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		if count > 100000 || depth > 4096 {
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
			walk(c, depth+1)
		}
	}
	walk(&ds.doc.Node, 0)
	// stable sort positive tabindex
	for i := 1; i < len(pos); i++ {
		for j := i; j > 0 && pos[j].TabIndex() < pos[j-1].TabIndex(); j-- {
			pos[j], pos[j-1] = pos[j-1], pos[j]
		}
	}
	return append(pos, zero...)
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
	if f != nil && f == in.editNode && isTextControl(f) {
		if ds.editKey(f, k, isChar) {
			return
		}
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
		if f != nil && f.IsHTMLElement("select") {
			ds.openSelectPopup(f)
			return
		}
	case "ArrowUp", "ArrowDown":
		if f != nil && f.IsHTMLElement("select") && !f.IsMultipleSelect() {
			ds.cycleSelect(f, k.Key == "ArrowDown")
			return
		}
	case "Escape":
		return
	case "c", "C", "Insert":
		if k.Mods.Ctrl() && !k.Mods.Alt() && (f == nil || !isTextControl(f)) {
			ds.copySelection()
			return
		}
	case "a", "A":
		if k.Mods.Ctrl() && !k.Mods.Alt() && (f == nil || !isTextControl(f)) {
			ds.selectAll()
			return
		}
	}
	if f != nil && (f.IsHTMLElement("select") || isTextControl(f)) {
		if k.Key != "PageUp" && k.Key != "PageDown" {
			return
		}
	}
	ds.keyScroll(f, k)
}

func (ds *docState) keyScroll(f *dom.Node, k platform.KeyEvent) {
	vp := ds.viewport()
	dx, dy := 0.0, 0.0
	switch k.Key {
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
	case "Home":
		if !k.Mods.Ctrl() || true {
			ds.scrollTo(ds.scrollX, 0)
		}
		return
	case "End":
		if t := ds.layoutTree(); t != nil {
			_, h := t.DocumentSize()
			ds.scrollTo(ds.scrollX, h)
		}
		return
	default:
		return
	}
	start := f
	if start == nil {
		start = ds.in.hover
	}
	ds.scrollBy(start, dx, dy)
}
