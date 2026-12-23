package webapi

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/js"
)

// JS bindings of the Web Animations API (installed by installExtAPIs).

func (w *Window) installWebAnimations() {
	st := func() *waState { return w.waState(true) }
	animOf := func(c *Call) *waAnimation { return HostAs[*waAnimation](c) }
	effectOf := func(c *Call) *waEffect { return HostAs[*waEffect](c) }
	timelineOf := func(c *Call) *waTimeline { return HostAs[*waTimeline](c) }

	// timelines
	at := w.DefineClass("AnimationTimeline", "", nil, 0)
	at.Getter("currentTime", func(c *Call) js.Value { return nullableValue(timelineOf(c).current()) })
	at.Getter("duration", func(c *Call) js.Value { return js.Null })
	w.DefineClass("DocumentTimeline", "AnimationTimeline", func(c *Call) js.Value {
		origin := 0.0
		if v := c.Arg(0); !v.IsNullish() {
			dict := v.Object()
			if dict == nil {
				c.TypeError("Failed to construct 'DocumentTimeline': The provided value is not of type 'DocumentTimelineOptions'.")
			}
			if ov := c.Get(dict, "originTime"); !ov.IsUndefined() {
				origin = c.restrictedDouble(ov, "originTime")
			}
		}
		t := &waTimeline{st: st(), origin: origin, obj: c.This.Object()}
		c.This.Object().SetHost(t)
		return js.Undefined
	}, 0)
	w.classes["Document"].Getter("timeline", func(c *Call) js.Value {
		c.Doc()
		return st().defaultTimeline().obj.Value()
	})

	// effects
	ae := w.DefineClass("AnimationEffect", "", nil, 0)
	ae.Method("getTiming", 0, func(c *Call) js.Value { return w.timingValue(effectOf(c), false) })
	ae.Method("getComputedTiming", 0, func(c *Call) js.Value { return w.timingValue(effectOf(c), true) })
	ae.Method("updateTiming", 0, func(c *Call) js.Value {
		e := effectOf(c)
		v := c.Arg(0)
		if !v.IsNullish() && !v.IsObject() {
			c.TypeError("The provided value is not of type 'OptionalEffectTiming'.")
		}
		in := c.readTiming(v.Object())
		if e.css != nil {
			return js.Undefined // CSS-owned timing is read-only here
		}
		c.applyTiming(&e.timing, in)
		e.changed()
		return js.Undefined
	})
	ke := w.DefineClass("KeyframeEffect", "AnimationEffect", func(c *Call) js.Value {
		s := st()
		if len(c.Args) == 1 {
			src, ok := ArgHost[*waEffect](c, 0)
			if !ok {
				c.TypeError("Failed to construct 'KeyframeEffect': parameter 1 is not of type 'KeyframeEffect'.")
			}
			e := s.newEffect(c.This.Object())
			e.target, e.pseudo, e.composite, e.timing = src.target, src.pseudo, src.composite, src.timing
			e.iterComp = src.iterComp
			e.keyframes = append([]waKeyframe(nil), src.keyframes...)
			if src.css != nil {
				e.timing = src.timing
			}
			return js.Undefined
		}
		c.Need(2)
		target := c.nullableElement(0)
		if v := c.Arg(1); !v.IsNullish() && !v.IsObject() {
			c.TypeError("Failed to construct 'KeyframeEffect': The provided value is not of type 'object'.")
		}
		opts := c.readEffectOptions(c.Arg(2), false)
		e := s.newEffect(c.This.Object())
		c.initEffect(e, target, c.Arg(1), opts)
		return js.Undefined
	}, 3)
	ke.Prop("target", func(c *Call) js.Value {
		e := effectOf(c)
		if e.target == nil {
			return js.Null
		}
		return w.Wrap(e.target)
	}, func(c *Call, v js.Value) {
		e := effectOf(c)
		var n *dom.Node
		if !v.IsNullish() {
			n = w.nodeOf(v)
			if n == nil || n.Type != dom.ElementNode {
				c.TypeError("The provided value is not of type 'Element'.")
			}
		}
		if e.css != nil || n == e.target {
			return
		}
		e.target = n
		e.gen++
		e.changed()
	})
	ke.Prop("pseudoElement", func(c *Call) js.Value {
		e := effectOf(c)
		if e.pseudo == "" {
			return js.Null
		}
		return Str(e.pseudo)
	}, func(c *Call, v js.Value) {
		e := effectOf(c)
		p := ""
		if !v.IsNull() {
			p = c.normalizePseudo(w.toStr(v))
		}
		if e.css != nil || p == e.pseudo {
			return
		}
		e.pseudo = p
		e.gen++
		e.changed()
	})
	ke.Prop("composite", func(c *Call) js.Value { return Str(effectOf(c).composite) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "replace" || s == "add" || s == "accumulate" {
			e := effectOf(c)
			if e.composite != s {
				e.composite = s
				e.changed()
			}
		}
	})
	ke.Prop("iterationComposite", func(c *Call) js.Value { return Str(effectOf(c).iterComp) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "replace" || s == "accumulate" {
			e := effectOf(c)
			if e.iterComp != s {
				e.iterComp = s
				e.changed()
			}
		}
	})
	ke.Method("getKeyframes", 0, func(c *Call) js.Value { return w.keyframesValue(effectOf(c).keyframes) })
	ke.Method("setKeyframes", 1, func(c *Call) js.Value {
		e := effectOf(c)
		if v := c.Arg(0); !v.IsNullish() && !v.IsObject() {
			c.TypeError("The provided value is not of type 'object'.")
		}
		kfs := c.processKeyframes(c.Arg(0))
		if e.css != nil {
			return js.Undefined
		}
		e.keyframes = kfs
		e.gen++
		e.changed()
		return js.Undefined
	})

	// Animation
	an := w.DefineClass("Animation", "EventTarget", func(c *Call) js.Value {
		s := st()
		var e *waEffect
		if v := c.Arg(0); !v.IsNullish() {
			var ok bool
			if e, ok = ArgHost[*waEffect](c, 0); !ok {
				c.TypeError("Failed to construct 'Animation': parameter 1 is not of type 'AnimationEffect'.")
			}
		}
		tl := s.defaultTimeline()
		if c.Has(1) {
			tl = c.timelineArg(c.Arg(1))
		}
		a := s.newAnimation(c.This.Object())
		a.setTimeline(tl)
		if e != nil && e.css == nil {
			a.setEffect(e)
		}
		return js.Undefined
	}, 0)
	an.Prop("id", func(c *Call) js.Value { return Str(animOf(c).id) }, func(c *Call, v js.Value) { animOf(c).id = w.toStr(v) })
	an.Prop("effect", func(c *Call) js.Value {
		a := animOf(c)
		if a.effect == nil {
			return js.Null
		}
		return a.effect.obj.Value()
	}, func(c *Call, v js.Value) {
		a := animOf(c)
		var e *waEffect
		if !v.IsNullish() {
			var ok bool
			if o := v.Object(); o != nil {
				e, ok = o.Host().(*waEffect)
			}
			if !ok {
				c.TypeError("The provided value is not of type 'AnimationEffect'.")
			}
		}
		if a.css != nil || e != nil && e.css != nil {
			return
		}
		a.setEffect(e)
		a.st.changed()
	})
	an.Prop("timeline", func(c *Call) js.Value {
		a := animOf(c)
		if a.timeline == nil {
			return js.Null
		}
		return a.timeline.obj.Value()
	}, func(c *Call, v js.Value) {
		a := animOf(c)
		t := c.timelineArg(v)
		if a.css != nil {
			return
		}
		a.setTimeline(t)
		a.st.changed()
	})
	an.Prop("startTime", func(c *Call) js.Value {
		a := animOf(c)
		if a.css != nil {
			return nullableValue(a.cssStart())
		}
		return nullableValue(a.start)
	}, func(c *Call, v js.Value) {
		a := animOf(c)
		t := c.nullableTime(v, "startTime")
		if a.css != nil {
			return
		}
		a.setStartTime(t)
		a.st.changed()
	})
	an.Prop("currentTime", func(c *Call) js.Value { return nullableValue(animOf(c).currentTime()) }, func(c *Call, v js.Value) {
		a := animOf(c)
		t := c.nullableTime(v, "currentTime")
		if a.css != nil {
			return
		}
		c.Check(a.setCurrentTime(t))
		a.st.changed()
	})
	an.Prop("playbackRate", func(c *Call) js.Value { return Num(animOf(c).rate) }, func(c *Call, v js.Value) {
		a := animOf(c)
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'playbackRate' property on 'Animation': The provided double value is non-finite.")
		}
		if a.css != nil {
			return
		}
		a.setPlaybackRate(f)
		a.st.changed()
	})
	an.Getter("playState", func(c *Call) js.Value { return Str(animOf(c).playState()) })
	an.Getter("replaceState", func(c *Call) js.Value { return Str(animOf(c).replace) })
	an.Getter("pending", func(c *Call) js.Value { return Bool(animOf(c).pending()) })
	an.Getter("ready", func(c *Call) js.Value { return animOf(c).ready.Value() })
	an.Getter("finished", func(c *Call) js.Value { return animOf(c).finished.Value() })
	an.Handlers("finish", "cancel", "remove")
	method := func(name string, n int, fn func(c *Call, a *waAnimation)) {
		an.Method(name, n, func(c *Call) js.Value {
			a := animOf(c)
			if a.css != nil {
				return js.Undefined // CSS-owned animations are not controllable yet
			}
			fn(c, a)
			a.st.track(a)
			a.st.changed()
			return js.Undefined
		})
	}
	method("cancel", 0, func(c *Call, a *waAnimation) { a.cancel() })
	method("finish", 0, func(c *Call, a *waAnimation) { c.Check(a.finish()) })
	method("play", 0, func(c *Call, a *waAnimation) { c.Check(a.play(true)) })
	method("pause", 0, func(c *Call, a *waAnimation) { c.Check(a.pause()) })
	method("reverse", 0, func(c *Call, a *waAnimation) { c.Check(a.reverse()) })
	method("updatePlaybackRate", 1, func(c *Call, a *waAnimation) {
		c.Need(1)
		f := c.Num(0)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		a.updatePlaybackRate(f)
	})
	method("persist", 0, func(c *Call, a *waAnimation) { a.replace = "persisted" })
	method("commitStyles", 0, func(c *Call, a *waAnimation) { c.commitStyles(a) })

	w.DefineClass("CSSAnimation", "Animation", nil, 0).Getter("animationName", func(c *Call) js.Value {
		a := animOf(c)
		if a.css == nil || a.css.info.Transition {
			return Str("")
		}
		return Str(a.css.info.Name)
	})
	w.DefineClass("CSSTransition", "Animation", nil, 0).Getter("transitionProperty", func(c *Call) js.Value {
		a := animOf(c)
		if a.css == nil || !a.css.info.Transition {
			return Str("")
		}
		return Str(a.css.info.Name)
	})

	// AnimationPlaybackEvent
	pe := w.DefineClass("AnimationPlaybackEvent", "Event", func(c *Call) js.Value {
		c.Need(1)
		ev := dom.NewEvent(c.Str(0), false, false)
		ev.Interface = "AnimationPlaybackEvent"
		ev.TimeStamp = w.nowMS()
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		ev.Detail = d
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct 'AnimationPlaybackEvent': The provided value is not of type 'AnimationPlaybackEventInit'.")
		}
		w.initEventDict(c, ev, dict)
		for _, k := range []string{"currentTime", "timelineTime"} {
			v := js.Null
			if dict != nil {
				if x := c.Get(dict, k); !x.IsNullish() {
					v = Num(noNegZero(c.restrictedDouble(x, k)))
				}
			}
			d.setValue(k, v)
		}
		c.This.Object().SetHost(ev)
		return js.Undefined
	}, 1)
	evData := func(c *Call, k string) js.Value {
		e := HostAs[*dom.Event](c)
		if d := eventData(e); d != nil {
			if v := d.value(k); !v.IsUndefined() {
				return v
			}
		}
		return js.Null
	}
	pe.Getter("currentTime", func(c *Call) js.Value { return evData(c, "currentTime") })
	pe.Getter("timelineTime", func(c *Call) js.Value { return evData(c, "timelineTime") })

	// Element.animate / getAnimations, document.getAnimations
	el := w.classes["Element"]
	el.Method("animate", 1, func(c *Call) js.Value {
		n := c.Node()
		if n.Type != dom.ElementNode {
			c.TypeError("Illegal invocation")
		}
		c.Need(1)
		if v := c.Arg(0); !v.IsNullish() && !v.IsObject() {
			c.TypeError("Failed to execute 'animate' on 'Element': The provided value is not of type 'object'.")
		}
		s := st()
		opts := c.readEffectOptions(c.Arg(1), true)
		tl := s.defaultTimeline()
		if opts.hasTimeline {
			tl = c.timelineArg(opts.timeline)
		}
		e := s.newEffect(nil)
		c.initEffect(e, n, c.Arg(0), opts)
		obj := w.rt.NewHostObject(w.classes["Animation"].JS, nil)
		a := s.newAnimation(obj)
		a.setTimeline(tl)
		a.setEffect(e)
		a.id = opts.id
		c.Check(a.play(true))
		s.changed()
		return a.value()
	})
	getAnims := func(c *Call, root *dom.Node, subtree bool) js.Value {
		s := st()
		list := s.getAnimations(root, subtree)
		vals := make([]js.Value, len(list))
		for i, a := range list {
			vals[i] = a.value()
		}
		return w.NewArray(vals...)
	}
	el.Method("getAnimations", 0, func(c *Call) js.Value {
		n := c.Node()
		subtree := false
		if v := c.Arg(0); !v.IsNullish() {
			if o := v.Object(); o != nil {
				subtree = w.toBool(c.Get(o, "subtree"))
			} else {
				c.TypeError("The provided value is not of type 'GetAnimationsOptions'.")
			}
		}
		return getAnims(c, n, subtree)
	})
	w.classes["Document"].Method("getAnimations", 0, func(c *Call) js.Value {
		d := c.Doc()
		return getAnims(c, &d.Node, true)
	})
	if sr := w.classes["ShadowRoot"]; sr != nil {
		sr.Method("getAnimations", 0, func(c *Call) js.Value { return getAnims(c, c.Node(), true) })
	}
}

// nullableElement converts an Element? argument.
func (c *Call) nullableElement(i int) *dom.Node {
	if c.Arg(i).IsNullish() {
		return nil
	}
	return c.ElementArg(i)
}

// timelineArg converts an AnimationTimeline? value.
func (c *Call) timelineArg(v js.Value) *waTimeline {
	if v.IsNullish() {
		return nil
	}
	if o := v.Object(); o != nil {
		if t, ok := o.Host().(*waTimeline); ok {
			return t
		}
	}
	c.TypeError("The provided value is not of type 'AnimationTimeline'.")
	return nil
}

// nullableTime converts a double? time attribute value.
func (c *Call) nullableTime(v js.Value, member string) nullable {
	if v.IsNull() {
		return unresolved
	}
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Failed to set the '%s' property on 'Animation': The provided double value is non-finite.", member)
	}
	return some(f)
}

// initEffect runs the KeyframeEffect constructor steps.
func (c *Call) initEffect(e *waEffect, target *dom.Node, keyframes js.Value, opts effectOptions) {
	c.applyTiming(&e.timing, opts.timing)
	if opts.hasPseudo {
		e.pseudo = c.normalizePseudo(opts.pseudo)
	}
	e.composite = opts.composite
	e.iterComp = opts.iterComp
	e.target = target
	e.keyframes = c.processKeyframes(keyframes)
	e.gen++
}

// commitStyles writes the animated values of a's effect into the target's
// inline style.
func (c *Call) commitStyles(a *waAnimation) {
	e := a.effect
	if e == nil || e.target == nil {
		return
	}
	n := e.target
	if e.pseudo != "" || !(n.IsHTML() || n.IsSVG()) {
		c.DOMError("NoModificationAllowedError", "Animation target is not styleable")
	}
	r := c.W.host.Resolver()
	if r == nil || !n.IsConnected() {
		c.DOMError("InvalidStateError", "Target element is not rendered.")
	}
	cs := r.Style(n)
	if cs == nil || cs.Display == css.DisplayNone {
		c.DOMError("InvalidStateError", "Target element is not rendered.")
	}
	st := a.st
	_, tl, _ := st.host()
	se := e.scriptEffect()
	s := a.effectSample()
	if s.progress.ok {
		se.Progress = s.progress.v
	} else {
		se.Progress = math.NaN()
	}
	out := cs
	if tl != nil && a.replace != "removed" {
		out = tl.EffectStyle(r, n, cs, se)
	}
	decl, ok := c.W.inlineStyle(n).Object().Host().(*styleDecl)
	if !ok {
		return
	}
	for _, p := range e.properties() {
		decl.setProperty(p, out.GetPropertyValue(p), "")
	}
}
