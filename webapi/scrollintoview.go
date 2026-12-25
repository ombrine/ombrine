package webapi

import (
	"math"

	"browser/dom"
	"browser/js"
)

// Element.scrollIntoView / scrollIntoViewIfNeeded and the scroll that
// follows focus() (CSSOM View "scroll a target into view").
//
// The engine scrolls every scroll container ancestor and the viewport
// (ScrollIntoViewer); hosts without it get a viewport-only fallback here.

// ScrollAlign is a ScrollLogicalPosition (block/inline option), plus the
// "center if needed" alignment of focus() and scrollIntoViewIfNeeded().
type ScrollAlign uint8

const (
	ScrollAlignStart ScrollAlign = iota
	ScrollAlignCenter
	ScrollAlignEnd
	ScrollAlignNearest
	// ScrollAlignCenterIfNeeded: no scroll when the target is fully
	// visible, nearest edge when partially visible, centred when hidden
	ScrollAlignCenterIfNeeded
)

// ScrollBehavior is the CSSOM View ScrollBehavior enum (auto, instant, smooth).
type ScrollBehavior uint8

const (
	ScrollBehaviorAuto ScrollBehavior = iota
	ScrollBehaviorInstant
	ScrollBehaviorSmooth
)

// ScrollIntoViewOptions are the parsed scrollIntoView() options.
type ScrollIntoViewOptions struct {
	Block, Inline ScrollAlign
	Behavior      ScrollBehavior
	// NearestContainer (container: "nearest") scrolls only the nearest
	// scroll container ancestor (or the viewport).
	NearestContainer bool
}

// ScrollIntoViewer is implemented by hosts that scroll a target into view
// through all its scroll containers (scroll-margin/scroll-padding aware).
type ScrollIntoViewer interface {
	ScrollIntoView(n *dom.Node, o ScrollIntoViewOptions)
}

// ScrollAlignDelta returns how far a scroll container must scroll on one
// axis to align the target span [tMin,tMax] in the scrollport span
// [pMin,pMax]. startIsMin tells whether the axis' start edge is the
// minimum coordinate (false for the inline axis in rtl, the block axis in
// vertical-rl).
func ScrollAlignDelta(a ScrollAlign, tMin, tMax, pMin, pMax float64, startIsMin bool) float64 {
	if math.IsNaN(tMin+tMax+pMin+pMax) || math.IsInf(tMin+tMax+pMin+pMax, 0) {
		return 0
	}
	if !startIsMin {
		switch a {
		case ScrollAlignStart:
			a = ScrollAlignEnd
		case ScrollAlignEnd:
			a = ScrollAlignStart
		}
	}
	nearest := func() float64 {
		ts, ps := tMax-tMin, pMax-pMin
		switch {
		case tMin >= pMin && tMax <= pMax, tMin < pMin && tMax > pMax:
			return 0 // fully visible, or covering the scrollport
		case tMin < pMin && ts <= ps, tMax > pMax && ts > ps:
			return tMin - pMin
		case tMin < pMin && ts > ps, tMax > pMax && ts <= ps:
			return tMax - pMax
		}
		return 0
	}
	switch a {
	case ScrollAlignStart:
		return tMin - pMin
	case ScrollAlignEnd:
		return tMax - pMax
	case ScrollAlignCenter:
		return (tMin+tMax)/2 - (pMin+pMax)/2
	case ScrollAlignNearest:
		return nearest()
	case ScrollAlignCenterIfNeeded:
		if tMax <= pMin || tMin >= pMax {
			return (tMin+tMax)/2 - (pMin+pMax)/2
		}
		return nearest()
	}
	return 0
}

func scrollAlignOf(s string) (ScrollAlign, bool) {
	switch s {
	case "start":
		return ScrollAlignStart, true
	case "center":
		return ScrollAlignCenter, true
	case "end":
		return ScrollAlignEnd, true
	case "nearest":
		return ScrollAlignNearest, true
	}
	return 0, false
}

func scrollBehaviorOf(s string) (ScrollBehavior, bool) {
	switch s {
	case "auto":
		return ScrollBehaviorAuto, true
	case "instant":
		return ScrollBehaviorInstant, true
	case "smooth":
		return ScrollBehaviorSmooth, true
	}
	return 0, false
}

// parseScrollArgs parses the arguments of window/Element scroll(), scrollTo(),
// and scrollBy(): either (options?: ScrollToOptions) or (x, y). Non-finite
// numeric coordinates are normalized to 0 per CSSOM View. Invalid dictionary
// or ScrollBehavior enum values throw a TypeError via c.
func (w *Window) parseScrollArgs(c *Call) (x, y float64, hasX, hasY bool, b ScrollBehavior) {
	if len(c.Args) == 0 {
		return 0, 0, false, false, ScrollBehaviorAuto
	}
	if len(c.Args) >= 2 {
		x, y = finiteOr(c.Num(0), 0), finiteOr(c.Num(1), 0)
		return x, y, true, true, ScrollBehaviorAuto
	}
	a0 := c.Arg(0)
	if a0.IsNullish() {
		return 0, 0, false, false, ScrollBehaviorAuto
	}
	o := a0.Object()
	if o == nil {
		c.TypeError("The provided value is not of type 'ScrollToOptions'.")
	}
	// dictionary members are read in lexicographic order: behavior, left, top
	if v := c.Get(o, "behavior"); !v.IsUndefined() {
		s := w.toStr(v)
		sb, ok := scrollBehaviorOf(s)
		if !ok {
			c.TypeError("Failed to read the 'behavior' property from 'ScrollOptions': The provided value '%s' is not a valid enum value of type ScrollBehavior.", s)
		}
		b = sb
	}
	if v := c.Get(o, "left"); !v.IsUndefined() {
		x = finiteOr(w.toNum(v), 0)
		hasX = true
	}
	if v := c.Get(o, "top"); !v.IsUndefined() {
		y = finiteOr(w.toNum(v), 0)
		hasY = true
	}
	return x, y, hasX, hasY, b
}

// parseScrollIntoViewArg converts scrollIntoView's argument (boolean or
// ScrollIntoViewOptions dictionary); bad enum values are a TypeError
// (error message returned) when strict.
func (w *Window) parseScrollIntoViewArg(opt js.Value) (ScrollIntoViewOptions, string) {
	o := ScrollIntoViewOptions{Block: ScrollAlignStart, Inline: ScrollAlignNearest}
	if opt.IsBool() {
		if !opt.BoolValue() {
			o.Block = ScrollAlignEnd
		}
		return o, ""
	}
	obj := opt.Object()
	if obj == nil {
		return o, ""
	}
	enum := func(key string, ok func(string) bool) (string, string) {
		v, err := obj.Get(w.rt, key)
		if err != nil || v.IsUndefined() {
			return "", ""
		}
		s := w.toStr(v)
		if !ok(s) {
			typ := "ScrollLogicalPosition"
			switch key {
			case "behavior":
				typ = "ScrollBehavior"
			case "container":
				typ = "ScrollIntoViewContainer"
			}
			return "", "Failed to execute 'scrollIntoView' on 'Element': Failed to read the '" + key + "' property from 'ScrollIntoViewOptions': The provided value '" + s + "' is not a valid enum value of type " + typ + "."
		}
		return s, ""
	}
	isAlign := func(s string) bool { _, ok := scrollAlignOf(s); return ok }
	// dictionary members are read in lexicographic order
	s, msg := enum("behavior", func(s string) bool { _, ok := scrollBehaviorOf(s); return ok })
	if msg != "" {
		return o, msg
	}
	if s != "" {
		o.Behavior, _ = scrollBehaviorOf(s)
	}
	s, msg = enum("block", isAlign)
	if msg != "" {
		return o, msg
	}
	if s != "" {
		o.Block, _ = scrollAlignOf(s)
	}
	s, msg = enum("container", func(s string) bool { return s == "all" || s == "nearest" })
	if msg != "" {
		return o, msg
	}
	o.NearestContainer = s == "nearest"
	s, msg = enum("inline", isAlign)
	if msg != "" {
		return o, msg
	}
	if s != "" {
		o.Inline, _ = scrollAlignOf(s)
	}
	return o, ""
}

// scrollIntoViewOpts scrolls n into view with the given alignment.
func (w *Window) scrollIntoViewOpts(n *dom.Node, o ScrollIntoViewOptions) {
	if dw := w.docWindow(n); dw != nil {
		dw.scrollIntoViewOpts(n, o) // a same-origin frame's node: its own window scrolls
		return
	}
	if siv, ok := w.host.(ScrollIntoViewer); ok {
		siv.ScrollIntoView(n, o)
		return
	}
	// fallback: the viewport only
	r, ok := w.clientRect(n)
	if !ok {
		return
	}
	if res := w.host.Resolver(); res != nil {
		if cs := res.Style(n); cs != nil {
			r.Min.X -= cs.ScrollMarginLeft.ResolvePx(0)
			r.Min.Y -= cs.ScrollMarginTop.ResolvePx(0)
			r.Max.X += cs.ScrollMarginRight.ResolvePx(0)
			r.Max.Y += cs.ScrollMarginBottom.ResolvePx(0)
		}
	}
	sx, sy := w.host.Scroll()
	vw, vh := w.host.Viewport()
	dx := ScrollAlignDelta(o.Inline, r.Min.X, r.Max.X, 0, vw, true)
	dy := ScrollAlignDelta(o.Block, r.Min.Y, r.Max.Y, 0, vh, true)
	if dx != 0 || dy != 0 {
		w.host.ScrollTo(math.Max(0, sx+dx), math.Max(0, sy+dy))
	}
}

// focusScroll scrolls a newly focused element into view (focus() without
// preventScroll), centred if it is not visible.
func (w *Window) focusScroll(n *dom.Node, opt js.Value) {
	if o := opt.Object(); o != nil {
		if v, err := o.Get(w.rt, "preventScroll"); err == nil && w.rt.ToBoolean(v) {
			return
		}
	}
	w.scrollIntoViewOpts(n, ScrollIntoViewOptions{Block: ScrollAlignCenterIfNeeded, Inline: ScrollAlignCenterIfNeeded})
}
