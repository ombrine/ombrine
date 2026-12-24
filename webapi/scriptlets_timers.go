package webapi

// Timer, animation frame, event listener, window.open, and eval scriptlets:
//   - no-setTimeout-if / no-setInterval-if
//   - adjust-setTimeout / adjust-setInterval
//   - no-requestAnimationFrame-if
//   - prevent-addEventListener
//   - prevent-window-open
//   - noeval-if

import (
	"math"
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
)

// ---------------------------------------------------------------------------
// no-setTimeout-if / no-setInterval-if / adjust-setTimeout / adjust-setInterval

type delayCond struct {
	any    bool
	negate bool
	ms     int64
}

func parseDelayCond(raw string) delayCond {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "*" {
		return delayCond{any: true}
	}
	neg := false
	if strings.HasPrefix(raw, "!") {
		neg = true
		raw = raw[1:]
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return delayCond{any: true}
	}
	return delayCond{negate: neg, ms: n}
}

func (d delayCond) match(delayMS float64) bool {
	if d.any {
		return true
	}
	cur := int64(math.Floor(delayMS))
	if math.IsNaN(delayMS) || delayMS < 0 {
		cur = 0
	}
	hit := cur == d.ms
	if d.negate {
		return !hit
	}
	return hit
}

type timerFilterRule struct {
	needle *scriptletMatcher
	delay  delayCond
}

type timerAdjustRule struct {
	needle *scriptletMatcher
	delay  delayCond
	boost  float64
}

func (w *Window) addTimerFilter(st *scriptletState, args []string, repeat bool) {
	r := &timerFilterRule{
		needle: compilePattern(argAt(args, 0), true),
		delay:  parseDelayCond(argAt(args, 1)),
	}
	if repeat {
		st.noInterval = append(st.noInterval, r)
	} else {
		st.noTimeout = append(st.noTimeout, r)
	}
}

func (w *Window) addTimerAdjust(st *scriptletState, args []string, repeat bool) {
	boost := 0.05 // uBO default
	if raw := strings.TrimSpace(argAt(args, 2)); raw != "" {
		if f, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			if f < 0.001 {
				f = 0.001
			}
			if f > 50 {
				f = 50
			}
			boost = f
		}
	}
	r := &timerAdjustRule{
		needle: compilePattern(argAt(args, 0), true),
		delay:  parseDelayCond(argAt(args, 1)),
		boost:  boost,
	}
	if repeat {
		st.adjustInterval = append(st.adjustInterval, r)
	} else {
		st.adjustTimeout = append(st.adjustTimeout, r)
	}
}

// scriptletCheckTimer checks no-setTimeout-if / no-setInterval-if and
// adjust-setTimeout / adjust-setInterval. Returns (adjustedDelay, blocked).
func (w *Window) scriptletCheckTimer(repeat bool, handler js.Value, src string, delayMS float64) (float64, bool) {
	st := w.scr
	if st == nil {
		return delayMS, false
	}
	filters := st.noTimeout
	adjusts := st.adjustTimeout
	if repeat {
		filters = st.noInterval
		adjusts = st.adjustInterval
	}
	if len(filters) == 0 && len(adjusts) == 0 {
		return delayMS, false
	}
	// Stringify callback once on demand.
	cbText := src
	cbReady := !handler.IsCallable()
	getText := func() string {
		if !cbReady {
			cbText = w.rt.ToGoString(handler)
			cbReady = true
		}
		return cbText
	}
	for _, r := range filters {
		if r.delay.match(delayMS) && r.needle.Match(getText()) {
			return delayMS, true
		}
	}
	for _, r := range adjusts {
		if r.delay.match(delayMS) && r.needle.Match(getText()) {
			delayMS *= r.boost
		}
	}
	return delayMS, false
}

// ---------------------------------------------------------------------------
// no-requestAnimationFrame-if

type rafFilterRule struct {
	needle *scriptletMatcher
}

func (w *Window) addRAFFilter(st *scriptletState, args []string) {
	st.noRAF = append(st.noRAF, &rafFilterRule{
		needle: compilePattern(argAt(args, 0), true),
	})
}

func (w *Window) scriptletBlockRAF(fn js.Value) bool {
	st := w.scr
	if st == nil || len(st.noRAF) == 0 {
		return false
	}
	text := w.rt.ToGoString(fn)
	for _, r := range st.noRAF {
		if r.needle.Match(text) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// prevent-addEventListener (aeld)

type aelFilterRule struct {
	typeMatch     *scriptletMatcher
	listenerMatch *scriptletMatcher
	elementsSel   string
}

func (w *Window) addPreventAEL(st *scriptletState, args []string) {
	named := parseNamedArgs(args, 2)
	elems := ""
	if named != nil {
		elems = strings.TrimSpace(named["elements"])
	}
	st.preventAEL = append(st.preventAEL, &aelFilterRule{
		typeMatch:     compilePattern(argAt(args, 0), true),
		listenerMatch: compilePattern(argAt(args, 1), true),
		elementsSel:   elems,
	})
}

func (w *Window) scriptletBlockAEL(target dom.EventTarget, typ string, cb js.Value) bool {
	st := w.scr
	if st == nil || len(st.preventAEL) == 0 {
		return false
	}
	cbText := ""
	cbReady := false
	getText := func() string {
		if !cbReady {
			cbText = w.rt.ToGoString(cb)
			cbReady = true
		}
		return cbText
	}
	for _, r := range st.preventAEL {
		if !r.typeMatch.Match(typ) {
			continue
		}
		if !r.listenerMatch.Match(getText()) {
			continue
		}
		if r.elementsSel != "" && !aelTargetMatches(target, r.elementsSel) {
			continue
		}
		return true
	}
	return false
}

func aelTargetMatches(t dom.EventTarget, sel string) bool {
	switch sel {
	case "window":
		_, ok := t.(*Window)
		return ok
	case "document":
		if n, ok := t.(*dom.Node); ok && n.Type == dom.DocumentNode {
			return true
		}
		_, ok := t.(*dom.Document)
		return ok
	}
	if n, ok := t.(*dom.Node); ok && n.Type == dom.ElementNode {
		ok, err := n.Matches(sel)
		return err == nil && ok
	}
	return false
}

// ---------------------------------------------------------------------------
// prevent-window-open (nowoif)

type openFilterRule struct {
	pattern     *scriptletMatcher
	replacement string // "obj" -> decoy window object; otherwise null
}

func (w *Window) addPreventWindowOpen(st *scriptletState, args []string) {
	// uBO syntax: prevent-window-open(pattern[, delay[, replacement]])
	repl := strings.TrimSpace(argAt(args, 2))
	if repl == "" {
		if a1 := strings.TrimSpace(argAt(args, 1)); a1 == "obj" {
			repl = "obj"
		}
	}
	st.preventOpen = append(st.preventOpen, &openFilterRule{
		pattern:     compilePattern(argAt(args, 0), true),
		replacement: repl,
	})
}

// scriptletPreventOpen checks prevent-window-open rules. If blocked, returns
// the replacement value (null or a minimal decoy object) and true.
func (w *Window) scriptletPreventOpen(u string) (js.Value, bool) {
	st := w.scr
	if st == nil || len(st.preventOpen) == 0 {
		return js.Undefined, false
	}
	for _, r := range st.preventOpen {
		if r.pattern.Match(u) {
			if r.replacement == "obj" {
				return w.newDecoyWindow(u), true
			}
			return js.Null, true
		}
	}
	return js.Undefined, false
}

func (w *Window) newDecoyWindow(u string) js.Value {
	obj := w.rt.NewObject()
	noop := w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
		return js.Undefined, nil
	}).Value()
	obj.DefineDataProperty("closed", js.Bool(false), true, true, true)
	obj.DefineDataProperty("focus", noop, true, true, true)
	obj.DefineDataProperty("blur", noop, true, true, true)
	obj.DefineDataProperty("close", noop, true, true, true)
	obj.DefineDataProperty("postMessage", noop, true, true, true)
	loc := w.rt.NewObject()
	loc.DefineDataProperty("href", js.String(u), true, true, true)
	loc.DefineDataProperty("assign", noop, true, true, true)
	loc.DefineDataProperty("replace", noop, true, true, true)
	obj.DefineDataProperty("location", loc.Value(), true, true, true)
	return obj.Value()
}

// ---------------------------------------------------------------------------
// noeval-if (prevent-eval-if)

func (w *Window) addNoEvalIf(st *scriptletState, args []string) {
	st.noEval = append(st.noEval, compilePattern(argAt(args, 0), true))
}

func (w *Window) installNoEvalHook() {
	origEval, err := w.global.Get(w.rt, "eval")
	if err != nil || !origEval.IsCallable() {
		return
	}
	wrapped := w.rt.NewFunction("eval", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) == 0 {
			return js.Undefined, nil
		}
		arg := args[0]
		if !arg.IsString() {
			return rt.Call(origEval, this, args...)
		}
		code := arg.StringValue()
		if w.scr != nil {
			for _, m := range w.scr.noEval {
				if m.Match(code) {
					return js.Undefined, nil
				}
			}
		}
		return rt.Call(origEval, this, args...)
	})
	w.global.DefineDataProperty("eval", wrapped.Value(), true, false, true)
}
