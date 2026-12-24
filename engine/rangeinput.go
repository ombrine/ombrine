package engine

import (
	"math"
	"strconv"
	"strings"

	"browser/dom"
)

// <input type=range> by pointer: a press on the slider moves the thumb
// to the pointer and a drag moves it along, firing input at each change
// and change when the press ends, as in Chromium. The mouse drags while
// the button is held anywhere (the slider has the pointer); a touch drags
// from touchstart to touchend (the touch is captured by its pointerdown
// target), and a touch starting on a slider does not pan the page, so
// that the drag moves the thumb rather than scrolling. A tap (the
// compatibility mouse events after the touch) lands where the touch
// already put the thumb.

// rangeDrag is Page.tch.rng (loop goroutine).
type rangeDrag struct {
	ds    *docState
	el    *dom.Node
	pid   int // the touch's pointerId; 0: the mouse
	start string
}

// rangeInputAt returns the enabled range input n is in, or nil.
func rangeInputAt(n *dom.Node) *dom.Node {
	for i := 0; n != nil && i < 8; i, n = i+1, n.Parent {
		if n.IsHTMLElement("input") {
			if n.InputType() == "range" && !n.IsDisabled() {
				return n
			}
			return nil
		}
	}
	return nil
}

// rangePress starts a mouse drag on the slider target is in, moving the
// thumb to the pointer; false if target is not in one.
func (ds *docState) rangePress(target *dom.Node) bool {
	el := rangeInputAt(target)
	if el == nil {
		return false
	}
	if f := focusableAncestor(target); f != ds.doc.Focused() {
		ds.focus(f, false)
		if !ds.current() || !el.IsConnected() {
			return true
		}
	}
	ds.p.tch.rng = rangeDrag{ds: ds, el: el, start: el.Value()}
	ds.rangeSetFrom(el, ds.in.mx)
	return true
}

// rangeMouseMove follows the mouse while the button is held.
func (ds *docState) rangeMouseMove(held bool) {
	r := &ds.p.tch.rng
	if r.el == nil || r.ds != ds || r.pid != 0 {
		return
	}
	if !held {
		ds.rangeRelease()
		return
	}
	ds.rangeSetFrom(r.el, ds.in.mx)
}

// rangeRelease ends a mouse drag: change if the value changed.
func (ds *docState) rangeRelease() {
	r := ds.p.tch.rng
	if r.el == nil || r.ds != ds || r.pid != 0 {
		return
	}
	ds.p.tch.rng = rangeDrag{}
	ds.rangeChanged(r)
}

// rangeTouchStart starts a touch drag when pt began on a slider.
func (p *Page) rangeTouchStart(pt *touchPt) bool {
	el := rangeInputAt(pt.target)
	if el == nil || !pt.ds.current() {
		return false
	}
	p.tch.rng = rangeDrag{ds: pt.ds, el: el, pid: pt.pid, start: el.Value()}
	pt.ds.rangeSetFrom(el, pt.cx)
	return true
}

// rangeTouchMove follows the touch of a touch drag.
func (p *Page) rangeTouchMove(pt *touchPt) {
	r := &p.tch.rng
	if r.el == nil || r.pid != pt.pid || r.ds != pt.ds || !pt.ds.current() {
		return
	}
	pt.ds.rangeSetFrom(r.el, pt.cx)
}

// rangeTouchEnd ends the touch drag of pt (nil: any, a touchcancel).
func (p *Page) rangeTouchEnd(pt *touchPt) {
	r := p.tch.rng
	if r.el == nil || r.pid == 0 || pt != nil && r.pid != pt.pid {
		return
	}
	p.tch.rng = rangeDrag{}
	if r.ds.current() {
		r.ds.rangeChanged(r)
	}
}

func (ds *docState) rangeChanged(r rangeDrag) {
	if r.el.IsConnected() && r.el.Value() != r.start {
		ds.dispatch(r.el, dom.NewEvent("change", true, false))
	}
}

// rangeSetFrom sets slider el's value from the viewport x of the
// pointer (CSS px of ds) and fires input if it changed.
func (ds *docState) rangeSetFrom(el *dom.Node, vx float64) {
	if !el.IsConnected() || el.OwnerDocument != ds.doc {
		return
	}
	v, ok := ds.rangeValueAt(el, vx+ds.scrollX)
	if !ok || v == el.Value() {
		return
	}
	_ = el.SetValue(v)
	ds.p.dirty = true
	in := dom.NewEvent("input", true, false)
	in.Composed = true
	ds.dispatch(el, in)
}

// rangeValueAt is the value of slider el for the document x: the thumb
// travels over the content box less 8 px at each end (layout paintRange),
// snapped to the step.
func (ds *docState) rangeValueAt(el *dom.Node, x float64) (string, bool) {
	t := ds.layoutTree()
	if t == nil {
		return "", false
	}
	bb, ok := t.BorderBox(el)
	cs := ds.res.Style(el)
	if !ok || cs == nil || !finiteRectE(bb) {
		return "", false
	}
	w := bb.W()
	c := bb.Inset(0, cs.BorderRightWidth+cs.PaddingRight.ResolvePx(w), 0, cs.BorderLeftWidth+cs.PaddingLeft.ResolvePx(w))
	frac := 0.5
	if span := c.W() - 16; span > 0 {
		frac = math.Max(0, math.Min(1, (x-c.Min.X-8)/span))
	}
	num := func(name string, def float64) (float64, string) {
		s := strings.TrimSpace(el.GetAttr(name))
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e15 {
			return def, ""
		}
		return f, s
	}
	mn, mns := num("min", 0)
	mx, _ := num("max", 100)
	if mx < mn {
		mx = mn
	}
	step, steps := num("step", 1)
	if strings.EqualFold(strings.TrimSpace(el.GetAttr("step")), "any") || step <= 0 {
		step, steps = 0, ""
	}
	v := mn + frac*(mx-mn)
	if step > 0 {
		v = mn + math.Round((v-mn)/step)*step
		if v > mx {
			v -= step
		}
	}
	v = math.Max(mn, math.Min(mx, v))
	dec := max(decimals(steps), decimals(mns))
	if step == 0 {
		dec = 6
	}
	s := strconv.FormatFloat(v, 'f', min(dec, 10), 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return s, true
}

// decimals counts the digits after the point of a number's text.
func decimals(s string) int {
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		return 10
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}
