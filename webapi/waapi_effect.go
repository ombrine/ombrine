package webapi

import (
	"math"
	"strings"

	"browser/anim"
	"browser/css"
	"browser/dom"
	"browser/js"
)

// AnimationEffect / KeyframeEffect: timing dictionaries (EffectTiming,
// OptionalEffectTiming, KeyframeEffectOptions), getTiming,
// getComputedTiming, updateTiming, keyframes and target.

type waEffect struct {
	st        *waState
	obj       *js.Object
	anim      *waAnimation
	timing    effectTiming
	target    *dom.Node
	pseudo    string
	composite string
	iterComp  string // iterationComposite: replace or accumulate
	keyframes []waKeyframe
	gen       uint64 // bumped when keyframes or target change

	se         *anim.ScriptEffect
	seGen      uint64
	props      []string
	propsGen   uint64
	propsValid bool

	// CSS-owned effects (CSSAnimation/CSSTransition)
	css            *cssLink
	cssRule        *css.KeyframesRule
	cssFrom, cssTo string
}

func (st *waState) newEffect(obj *js.Object) *waEffect {
	e := &waEffect{st: st, timing: defaultTiming(), composite: "replace", iterComp: "replace"}
	if obj == nil {
		obj = st.w.rt.NewHostObject(st.w.classes["KeyframeEffect"].JS, e)
	} else {
		obj.SetHost(e)
	}
	e.obj = obj
	return e
}

func (e *waEffect) scriptEffect() *anim.ScriptEffect {
	if e.se == nil || e.seGen != e.gen {
		e.se = &anim.ScriptEffect{Keyframes: scriptKeyframes(e.keyframes)}
		e.seGen = e.gen
	}
	e.se.Target = e.target
	e.se.Composite = compositeOp(e.composite)
	e.se.Accumulate = e.iterComp == "accumulate"
	return e.se
}

// compositeOp maps a CompositeOperation string.
func compositeOp(s string) css.CompositeOperation {
	switch s {
	case "add":
		return css.CompositeAdd
	case "accumulate":
		return css.CompositeAccumulate
	}
	return css.CompositeReplace
}

// properties lists the effect's target properties (longhands).
func (e *waEffect) properties() []string {
	if !e.propsValid || e.propsGen != e.gen {
		e.props = anim.KeyframeProperties(e.scriptEffect().Keyframes)
		e.propsGen, e.propsValid = e.gen, true
	}
	return e.props
}

// localTime is the effect's local time (its animation's current time).
func (e *waEffect) localTime() nullable {
	if e.anim == nil {
		return unresolved
	}
	return e.anim.currentTime()
}

func (e *waEffect) sampleNow() sample {
	backwards := e.anim != nil && e.anim.rate < 0
	return e.timing.sample(e.localTime(), backwards)
}

// changed propagates a timing, keyframe or target change.
func (e *waEffect) changed() {
	if a := e.anim; a != nil && a.css == nil {
		a.updateFinished(false, false)
	}
	e.st.changed()
}

// ---------------------------------------------------------------------------
// timing dictionaries

var (
	fillModes      = map[string]bool{"none": true, "forwards": true, "backwards": true, "both": true, "auto": true}
	directionModes = map[string]bool{"normal": true, "reverse": true, "alternate": true, "alternate-reverse": true}
)

// timingInput is a converted (Optional)EffectTiming dictionary.
type timingInput struct {
	delay, endDelay, iterationStart, iterations *float64
	duration                                    *float64
	durationStr                                 *string
	direction, easing, fill                     *string
}

func (c *Call) restrictedDouble(v js.Value, member string) float64 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Failed to read the '%s' property from 'EffectTiming': The provided double value is non-finite.", member)
	}
	return f
}

// readTiming converts the EffectTiming members of dict (members in
// lexicographic order; absent members stay nil).
func (c *Call) readTiming(dict *js.Object) timingInput {
	var in timingInput
	if dict == nil {
		return in
	}
	if v := c.Get(dict, "delay"); !v.IsUndefined() {
		f := c.restrictedDouble(v, "delay")
		in.delay = &f
	}
	if v := c.Get(dict, "direction"); !v.IsUndefined() {
		s := c.W.toStr(v)
		if !directionModes[s] {
			c.TypeError("Failed to read the 'direction' property from 'EffectTiming': The provided value '%s' is not a valid enum value of type PlaybackDirection.", s)
		}
		in.direction = &s
	}
	if v := c.Get(dict, "duration"); !v.IsUndefined() {
		if v.IsNumber() {
			f := v.Float()
			in.duration = &f
		} else {
			s := c.W.toStr(v)
			in.durationStr = &s
		}
	}
	if v := c.Get(dict, "easing"); !v.IsUndefined() {
		s := c.W.toStr(v)
		in.easing = &s
	}
	if v := c.Get(dict, "endDelay"); !v.IsUndefined() {
		f := c.restrictedDouble(v, "endDelay")
		in.endDelay = &f
	}
	if v := c.Get(dict, "fill"); !v.IsUndefined() {
		s := c.W.toStr(v)
		if !fillModes[s] {
			c.TypeError("Failed to read the 'fill' property from 'EffectTiming': The provided value '%s' is not a valid enum value of type FillMode.", s)
		}
		in.fill = &s
	}
	if v := c.Get(dict, "iterationStart"); !v.IsUndefined() {
		f := c.restrictedDouble(v, "iterationStart")
		in.iterationStart = &f
	}
	if v := c.Get(dict, "iterations"); !v.IsUndefined() {
		f := c.W.toNum(v)
		in.iterations = &f
	}
	return in
}

// applyTiming implements "update the timing properties of an animation
// effect": validation, then assignment.
func (c *Call) applyTiming(t *effectTiming, in timingInput) {
	if in.iterationStart != nil && *in.iterationStart < 0 {
		c.TypeError("iterationStart must be non-negative.")
	}
	if in.iterations != nil && (*in.iterations < 0 || math.IsNaN(*in.iterations)) {
		c.TypeError("iterationCount must be non-negative.")
	}
	if in.duration != nil && (*in.duration < 0 || math.IsNaN(*in.duration)) {
		c.TypeError("duration must be non-negative or auto.")
	}
	if in.durationStr != nil && *in.durationStr != "auto" {
		c.TypeError("duration must be non-negative or auto.")
	}
	var tf css.TimingFunction
	var text string
	if in.easing != nil {
		var ok bool
		tf, text, ok = parseEasing(*in.easing)
		if !ok {
			c.TypeError("'%s' is not a valid value for easing", *in.easing)
		}
	}
	if in.delay != nil {
		t.delay = *in.delay
	}
	if in.direction != nil {
		t.direction = *in.direction
	}
	if in.duration != nil {
		t.duration, t.durationAuto = *in.duration, false
	}
	if in.durationStr != nil {
		t.duration, t.durationAuto = 0, true
	}
	if in.easing != nil {
		t.easing, t.easingText = tf, text
	}
	if in.endDelay != nil {
		t.endDelay = *in.endDelay
	}
	if in.fill != nil {
		t.fill = *in.fill
	}
	if in.iterationStart != nil {
		t.iterationStart = *in.iterationStart
	}
	if in.iterations != nil {
		t.iterations = *in.iterations
	}
}

// effectOptions is a converted (unrestricted double or
// KeyframeEffectOptions/KeyframeAnimationOptions) argument.
type effectOptions struct {
	timing      timingInput
	composite   string
	iterComp    string
	pseudo      string
	hasPseudo   bool
	id          string
	timeline    js.Value
	hasTimeline bool
}

// readEffectOptions converts an options argument; animate selects the
// KeyframeAnimationOptions members (id, timeline).
func (c *Call) readEffectOptions(v js.Value, animate bool) effectOptions {
	o := effectOptions{composite: "replace", iterComp: "replace"}
	if v.IsNullish() {
		return o
	}
	dict := v.Object()
	if dict == nil {
		f := c.W.toNum(v)
		o.timing.duration = &f
		return o
	}
	o.timing = c.readTiming(dict)
	if cv := c.Get(dict, "composite"); !cv.IsUndefined() {
		s := c.W.toStr(cv)
		if s != "replace" && s != "add" && s != "accumulate" {
			c.TypeError("Failed to read the 'composite' property from 'KeyframeEffectOptions': The provided value '%s' is not a valid enum value of type CompositeOperation.", s)
		}
		o.composite = s
	}
	if cv := c.Get(dict, "iterationComposite"); !cv.IsUndefined() {
		s := c.W.toStr(cv)
		if s != "replace" && s != "accumulate" {
			c.TypeError("Failed to read the 'iterationComposite' property from 'KeyframeEffectOptions': The provided value '%s' is not a valid enum value of type IterationCompositeOperation.", s)
		}
		o.iterComp = s
	}
	if pv := c.Get(dict, "pseudoElement"); !pv.IsNullish() {
		o.pseudo, o.hasPseudo = c.W.toStr(pv), true
	}
	if animate {
		if iv := c.Get(dict, "id"); !iv.IsUndefined() {
			o.id = c.W.toStr(iv)
		}
		if tv := c.Get(dict, "timeline"); !tv.IsUndefined() {
			o.timeline, o.hasTimeline = tv, true
		}
	}
	return o
}

// normalizePseudo validates a pseudoElement value (SyntaxError).
func (c *Call) normalizePseudo(s string) string {
	switch strings.ToLower(s) {
	case "::before", ":before":
		return "::before"
	case "::after", ":after":
		return "::after"
	case "::marker":
		return "::marker"
	}
	c.DOMError("SyntaxError", "A valid pseudo-selector must be null or start with ::.")
	return ""
}

// timingValue builds getTiming() (computed: getComputedTiming()).
func (w *Window) timingValue(e *waEffect, computed bool) js.Value {
	t := &e.timing
	o := w.rt.NewObject()
	set := func(k string, v js.Value) { o.DefineDataProperty(k, v, true, true, true) }
	set("delay", Num(noNegZero(t.delay)))
	set("direction", Str(t.direction))
	if t.durationAuto && !computed {
		set("duration", Str("auto"))
	} else {
		set("duration", Num(t.iterationDuration()))
	}
	set("easing", Str(t.easingText))
	set("endDelay", Num(noNegZero(t.endDelay)))
	if computed {
		set("fill", Str(t.resolvedFill()))
	} else {
		set("fill", Str(t.fill))
	}
	set("iterationStart", Num(t.iterationStart))
	set("iterations", Num(t.iterations))
	if !computed {
		return o.Value()
	}
	s := e.sampleNow()
	set("activeDuration", Num(t.activeDuration()))
	set("currentIteration", nullableValue(s.iteration))
	set("endTime", Num(t.endTime()))
	set("localTime", nullableValue(e.localTime()))
	set("progress", nullableValue(s.progress))
	return o.Value()
}
