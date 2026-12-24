package webapi

import (
	"math"
	"sort"
	"time"

	"browser/anim"
	"browser/dom"
	"browser/js"
)

// Web Animations API: Animation, AnimationEffect, KeyframeEffect,
// AnimationTimeline, DocumentTimeline, AnimationPlaybackEvent,
// CSSAnimation, CSSTransition, Element.animate/getAnimations,
// document.timeline/getAnimations. The timing model is implemented here
// (waapi_timing.go, waapi_anim.go); rendering goes through the document's
// anim.Timeline (script effects composed after CSS animations and
// transitions), reached through the optional AnimationTimelineHost.

// AnimationTimelineHost is an optional Host extension giving script
// animations access to the document's anim.Timeline (the one installed as
// style.Resolver.Override).
//
// AnimationTimeline returns the timeline (created on demand, with
// res.Override = tl.Apply, exactly as for CSS animations) and now, the
// current value of the clock the engine passes to tl.Update, read at call
// time. webapi installs its effect source with tl.SetScriptSource and
// reports whether it needs frames with tl.SetScriptRunning (included in
// tl.Running()).
//
// InvalidateAnimationStyles is called after animated values changed: the
// host drops the cached styles of nodes and their descendants
// (Resolver.InvalidateElements; nodes nil: every style,
// Resolver.InvalidateStyles) and schedules relayout and repaint.
//
// The engine must also call Window.UpdateAnimations once per rendering
// step, before the requestAnimationFrame callbacks.
type AnimationTimelineHost interface {
	AnimationTimeline() (tl *anim.Timeline, now time.Duration)
	InvalidateAnimationStyles(nodes []*dom.Node)
}

const waStateKey = "webapi.waapi"

// Bounds.
const (
	waMaxTracked = 20000 // animations processed per frame
	waMaxEvents  = 10000 // queued animation events
	// waEventPassBudget bounds the wall time of one frame's animation
	// event dispatch (checked between events): the events left over wait
	// for the next frame, so that input, rendering, Stop and Close
	// interleave with handlers that run long (each has its own script
	// time limit), as for timers and animation frame callbacks.
	waEventPassBudget = 16 * time.Millisecond
)

type waEvent struct {
	a        *waAnimation
	typ      string
	cur, tl  nullable
	when     nullable
	position int
}

// waState is the per-document Web Animations state.
type waState struct {
	w       *Window
	helpers *js.Object

	now      float64 // timeline time of the latest update (ms, performance.now() timebase)
	haveNow  bool
	inUpdate bool

	docTimeline *waTimeline
	tracked     []*waAnimation // non-idle animations, creation order
	events      []waEvent
	seq         uint64

	tl         *anim.Timeline
	effects    []*anim.ScriptEffect
	lastSample map[*waAnimation]sampleRec

	css        map[any]*waAnimation // CSS animation/transition objects by anim key
	offset     float64              // timeline ms minus anim clock ms
	haveOffset bool

	fallbackTimer bool
}

// waState returns the window's state (nil when create is false and none
// exists yet).
func (w *Window) waState(create bool) *waState {
	if w.doc == nil {
		return nil
	}
	if st, ok := w.doc.Node.UserData(waStateKey).(*waState); ok {
		return st
	}
	if !create {
		return nil
	}
	st := &waState{w: w, css: map[any]*waAnimation{}}
	w.doc.Node.SetUserData(waStateKey, st)
	return st
}

const waHelperSrc = `(function(){
"use strict";
const then = Promise.prototype.then, keys = Object.keys, it = Symbol.iterator;
const noop = () => {};
return {
  markHandled: (p) => { then.call(p, undefined, noop); },
  keys: (o) => keys(o),
  iterMethod: (o) => o[it],
  collect: (o, m, max) => {
    const out = [];
    for (const x of {[it]() { return m.call(o); }}) {
      if (out.length >= max) break;
      out[out.length] = x;
    }
    return out;
  },
};
})()`

func (w *Window) waHelper(name string) js.Value {
	st := w.waState(true)
	if st.helpers == nil {
		v, err := w.rt.RunScript("webapi:waapi", waHelperSrc)
		if err != nil {
			panic("webapi: waapi helper script failed: " + err.Error())
		}
		st.helpers = v.Object()
	}
	v, err := st.helpers.Get(w.rt, name)
	if err != nil || !v.IsCallable() {
		panic("webapi: unknown waapi helper " + name)
	}
	return v
}

func (st *waState) markHandled(p *js.Object) {
	if p != nil {
		st.w.callHelper2("markHandled", p.Value())
	}
}

func (w *Window) callHelper2(name string, args ...js.Value) {
	_, _ = w.rt.Call(w.waHelper(name), js.Undefined, args...)
}

// timeNow is the timeline time: the frame time of the latest animation
// update while animations run (so that it does not change within a
// frame), the current time otherwise.
func (st *waState) timeNow() float64 {
	if !st.haveNow || (!st.inUpdate && !st.needsFrames()) {
		now := st.w.nowMS()
		if !st.haveNow || now > st.now {
			st.now = now
		}
		st.haveNow = true
	}
	return st.now
}

// needsFrames reports whether animations progress or have pending work.
func (st *waState) needsFrames() bool {
	if len(st.events) > 0 {
		return true
	}
	for _, a := range st.tracked {
		if a.pending() || a.finishQueued {
			return true
		}
		if a.timeline != nil && a.start.ok && !a.hold.ok && a.rate != 0 {
			return true // running
		}
	}
	return false
}

func (st *waState) track(a *waAnimation) {
	if a.tracked || a.css != nil {
		return
	}
	if len(st.tracked) >= waMaxTracked {
		st.compact(true)
		if len(st.tracked) >= waMaxTracked {
			return
		}
	}
	a.tracked = true
	st.tracked = append(st.tracked, a)
}

// compact drops animations that need no more per-frame work: idle ones,
// and finished ones whose effect is no longer in effect (force: every
// finished one, oldest first, when the list is full).
func (st *waState) compact(force bool) {
	keep := st.tracked[:0]
	for _, a := range st.tracked {
		drop := false
		ps := a.playState()
		switch {
		case ps == "idle" && !a.pending():
			drop = true
		case ps == "finished" && a.fin == finResolved && !a.finishQueued:
			drop = force || !a.effectSample().active.ok || a.replace == "removed"
		}
		if drop && !st.hasEvents(a) {
			a.tracked = false
			continue
		}
		keep = append(keep, a)
	}
	for i := len(keep); i < len(st.tracked); i++ {
		st.tracked[i] = nil
	}
	st.tracked = keep
}

func (st *waState) hasEvents(a *waAnimation) bool {
	for _, e := range st.events {
		if e.a == a {
			return true
		}
	}
	return false
}

func (st *waState) queueEvent(e waEvent) {
	if len(st.events) >= waMaxEvents {
		return
	}
	e.position = len(st.events)
	st.events = append(st.events, e)
	st.scheduleFrame()
}

// host returns the timeline host and its timeline (nil without one),
// installing the effect source on a new timeline.
func (st *waState) host() (AnimationTimelineHost, *anim.Timeline, time.Duration) {
	h, ok := st.w.host.(AnimationTimelineHost)
	if !ok {
		return nil, nil, 0
	}
	tl, now := h.AnimationTimeline()
	if tl != nil && tl != st.tl {
		st.tl = tl
		tl.SetScriptSource(st.w.host.Resolver(), st.collectEffects)
	}
	return h, tl, now
}

// changed is called after script changed animation state: the animated
// styles are recomputed and frames are scheduled as needed.
func (st *waState) changed() {
	h, tl, _ := st.host()
	if tl != nil {
		tl.InvalidateScript()
		tl.SetScriptRunning(st.needsFrames())
		h.InvalidateAnimationStyles(nil)
	}
	st.lastSample = st.samples()
	st.scheduleFrame()
}

// scheduleFrame asks for a rendering step when animations need one. A
// host without AnimationTimelineHost never calls UpdateAnimations, so a
// timer stands in for it.
func (st *waState) scheduleFrame() {
	if !st.needsFrames() {
		return
	}
	st.w.host.RequestRender()
	if _, ok := st.w.host.(AnimationTimelineHost); ok {
		if st.tl != nil {
			st.tl.SetScriptRunning(true)
		}
		return
	}
	if st.fallbackTimer || st.w.closed {
		return
	}
	st.fallbackTimer = true
	st.w.addTimer(16, false, func() {
		st.fallbackTimer = false
		st.w.UpdateAnimations(st.w.nowMS())
	})
}

// collectEffects is the anim.Timeline script effect source: the effects
// of the tracked animations in composite order, sampled at the timeline
// time.
func (st *waState) collectEffects() []*anim.ScriptEffect {
	out := st.effects[:0]
	for _, a := range st.tracked {
		e := a.effect
		if e == nil || e.target == nil || e.pseudo != "" || a.replace == "removed" || len(e.keyframes) == 0 {
			continue
		}
		s := a.effectSample()
		if !s.progress.ok {
			continue
		}
		se := e.scriptEffect()
		se.Progress = s.progress.v
		se.Iteration = 0
		if s.iteration.ok {
			se.Iteration = s.iteration.v
		}
		out = append(out, se)
	}
	if len(out) < len(st.effects) {
		clear(st.effects[len(out):]) // effects of dropped animations
	}
	st.effects = out
	return out
}

type sampleRec struct {
	target *dom.Node
	p      float64 // NaN: not in effect
	gen    uint64
}

// samples records the animated state of the tracked animations, to find
// the elements whose animated values changed between frames.
func (st *waState) samples() map[*waAnimation]sampleRec {
	m := make(map[*waAnimation]sampleRec, len(st.tracked))
	for _, a := range st.tracked {
		e := a.effect
		if e == nil || e.target == nil {
			continue
		}
		p := math.NaN()
		if a.replace != "removed" && e.pseudo == "" {
			if s := a.effectSample(); s.progress.ok {
				p = s.progress.v
			}
		}
		m[a] = sampleRec{e.target, p, e.gen}
	}
	return m
}

// changedTargets lists the targets whose samples differ.
func changedTargets(old, cur map[*waAnimation]sampleRec) []*dom.Node {
	var out []*dom.Node
	seen := map[*dom.Node]bool{}
	add := func(n *dom.Node) {
		if n != nil && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	same := func(a, b sampleRec) bool {
		return a.target == b.target && a.gen == b.gen && (a.p == b.p || math.IsNaN(a.p) && math.IsNaN(b.p))
	}
	for a, r := range cur {
		o, ok := old[a]
		if !ok || !same(o, r) {
			add(r.target)
			if ok {
				add(o.target)
			}
		}
	}
	for a, o := range old {
		if _, ok := cur[a]; !ok {
			add(o.target)
		}
	}
	return out
}

// UpdateAnimations runs "update animations and send events" for the
// document at time nowMS (performance.now() timebase): it updates the
// timelines and the finished states, removes replaced animations,
// performs a microtask checkpoint and dispatches the queued animation
// events. The engine calls it once per rendering step, before the
// requestAnimationFrame callbacks, and CommitAnimations after them.
func (w *Window) UpdateAnimations(nowMS float64) {
	st := w.waState(false)
	if st == nil || w.halted() {
		return
	}
	defer w.guard("UpdateAnimations", w.depth)
	if math.IsNaN(nowMS) || math.IsInf(nowMS, 0) {
		nowMS = w.nowMS()
	}
	if !st.haveNow || nowMS > st.now {
		st.now = nowMS
	}
	st.haveNow = true
	st.inUpdate = true
	work := append([]*waAnimation(nil), st.tracked...)
	for _, a := range work {
		a.updateFinished(false, false)
	}
	st.removeReplaced()
	st.restyle() // promise callbacks and event handlers see the new values
	w.PerformMicrotaskCheckpoint()
	st.dispatchEvents()
	st.inUpdate = false
	st.compact(false)
	st.restyle()
	st.scheduleFrame()
}

// restyle invalidates the styles of the elements whose animated values
// changed since the last call.
func (st *waState) restyle() {
	cur := st.samples()
	h, tl, _ := st.host()
	if tl != nil {
		if nodes := changedTargets(st.lastSample, cur); len(nodes) > 0 {
			tl.InvalidateScript()
			h.InvalidateAnimationStyles(nodes)
		}
		tl.SetScriptRunning(st.needsFrames())
	}
	st.lastSample = cur
}

// CommitAnimations runs the pending play and pause tasks of the animations
// that are ready, at the timeline time of the current frame (the
// animations started during this frame, including by animation frame
// callbacks, get this frame's time as start time), then performs a
// microtask checkpoint (ready promises). The engine calls it once per
// rendering step, after the requestAnimationFrame callbacks.
func (w *Window) CommitAnimations() {
	st := w.waState(false)
	if st == nil || w.closed {
		return
	}
	defer w.guard("CommitAnimations", w.depth)
	st.inUpdate = true
	ran := false
	work := append([]*waAnimation(nil), st.tracked...)
	for _, a := range work {
		tt := a.timelineTime()
		if !tt.ok {
			continue
		}
		if a.pendingPlay {
			a.runPendingPlay(tt.v)
			ran = true
		} else if a.pendingPause {
			a.runPendingPause(tt.v)
			ran = true
		}
	}
	st.inUpdate = false
	if ran {
		st.changed()
	}
	w.PerformMicrotaskCheckpoint()
}

func (st *waState) dispatchEvents() {
	// events queued by listeners go out with the next frame
	evs := st.events
	st.events = nil
	w := st.w
	sort.SliceStable(evs, func(i, j int) bool {
		a, b := evs[i].when, evs[j].when
		if a.ok != b.ok {
			return !a.ok
		}
		if a.ok && a.v != b.v {
			return a.v < b.v
		}
		return evs[i].position < evs[j].position
	})
	w.stopPass.Store(false)
	start := time.Now()
	for i, e := range evs {
		if w.halted() {
			return
		}
		if i > 0 && (w.stopPass.Load() || time.Since(start) >= waEventPassBudget) {
			// interrupted (Stop, Close, a terminated handler) or over the
			// pass budget: the rest goes out with the next frame, ahead
			// of the events queued meanwhile
			rest := append(evs[i:len(evs):len(evs)], st.events...)
			if len(rest) > waMaxEvents {
				rest = rest[:waMaxEvents]
			}
			for j := range rest {
				rest[j].position = j
			}
			st.events = rest
			st.scheduleFrame()
			return
		}
		e.a.dispatch(e.typ, e.cur, e.tl)
		w.PerformMicrotaskCheckpoint()
	}
}

// removeReplaced implements "remove replaced animations".
func (st *waState) removeReplaced() {
	type key struct {
		n      *dom.Node
		pseudo string
	}
	covered := map[key]map[string]bool{}
	var removed []*waAnimation
	for i := len(st.tracked) - 1; i >= 0; i-- {
		a := st.tracked[i]
		if !a.replaceable() {
			continue
		}
		k := key{a.effect.target, a.effect.pseudo}
		cov := covered[k]
		props := a.effect.properties()
		if cov != nil && a.replace == "active" {
			all := true
			for _, p := range props {
				if !cov[p] {
					all = false
					break
				}
			}
			if all {
				a.replace = "removed"
				removed = append(removed, a)
			}
		}
		if cov == nil {
			cov = map[string]bool{}
			covered[k] = cov
		}
		for _, p := range props {
			cov[p] = true
		}
	}
	for i := len(removed) - 1; i >= 0; i-- { // composite order
		a := removed[i]
		tt := a.timelineTime()
		a.queueEvent("remove", a.currentTime(), tt, a.originRelative(tt))
	}
}

// replaceable reports whether a can be replaced (or replace others).
func (a *waAnimation) replaceable() bool {
	if a.replace == "removed" || a.replace == "persisted" || a.css != nil || a.timeline == nil {
		return false
	}
	if a.effect == nil || a.effect.target == nil || a.playState() != "finished" {
		return false
	}
	return a.effectSample().active.ok
}

// docTimeline returns document.timeline.
func (st *waState) defaultTimeline() *waTimeline {
	if st.docTimeline == nil {
		t := &waTimeline{st: st}
		t.obj = st.w.rt.NewHostObject(st.w.classes["DocumentTimeline"].JS, t)
		st.docTimeline = t
	}
	return st.docTimeline
}
