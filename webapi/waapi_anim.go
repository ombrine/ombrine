package webapi

import (
	"math"

	"browser/dom"
	"browser/js"
)

// The Animation object and its timing procedures (Web Animations Level 1
// §4.4): hold time, start time, pending play and pause tasks (run at the
// next "update animations and send events"), playback rate changes, the
// finished state and its promise and events.

type waTimeline struct {
	st     *waState
	obj    *js.Object
	origin float64 // originTime (ms, performance.now() timebase)
}

// current is the timeline's current time (the frame time of the latest
// animation update, see waState.timeNow).
func (t *waTimeline) current() nullable {
	if t == nil {
		return unresolved
	}
	return some(t.st.timeNow() - t.origin)
}

type finState uint8

const (
	finPending finState = iota
	finResolved
	finRejected
)

type waAnimation struct {
	Target
	st  *waState
	seq uint64 // position in the global animation list (composite order)
	id  string

	effect   *waEffect
	timeline *waTimeline

	start, hold  nullable
	rate         float64
	pendingRate  nullable
	pendingPlay  bool
	pendingPause bool
	prevCurrent  nullable

	ready                     *js.Object
	readyResolve, readyReject func(js.Value)
	readyPending              bool
	finished                  *js.Object
	finResolve, finReject     func(js.Value)
	fin                       finState
	finishTok                 uint64
	finishQueued              bool

	replace string // active, removed, persisted
	css     *cssLink
	tracked bool
}

func (st *waState) newAnimation(obj *js.Object) *waAnimation {
	st.seq++
	a := &waAnimation{st: st, seq: st.seq, rate: 1, replace: "active"}
	a.obj = obj
	obj.SetHost(a)
	a.newReady(false)
	a.newFinished()
	return a
}

func (a *waAnimation) value() js.Value { return a.obj.Value() }

func (a *waAnimation) newReady(pending bool) {
	p, res, rej := a.st.w.NewPromise()
	a.ready, a.readyResolve, a.readyReject, a.readyPending = p, res, rej, pending
	if !pending {
		res(a.value())
	}
}

func (a *waAnimation) resolveReady() {
	if a.readyPending {
		a.readyPending = false
		a.readyResolve(a.value())
	}
}

func (a *waAnimation) newFinished() {
	p, res, rej := a.st.w.NewPromise()
	a.finished, a.finResolve, a.finReject, a.fin = p, res, rej, finPending
}

func (a *waAnimation) abortError() js.Value {
	return a.st.w.newDOMException("AbortError", "The user aborted a request.")
}

// ---------------------------------------------------------------------------
// derived values

func (a *waAnimation) timelineTime() nullable { return a.timeline.current() }

func (a *waAnimation) pending() bool {
	if a.css != nil {
		a.cssRefresh()
		return !a.css.gone && a.css.info.Pending
	}
	return a.pendingPlay || a.pendingPause
}

// unconstrained is the current time ignoring the hold time.
func (a *waAnimation) unconstrained() nullable {
	tt := a.timelineTime()
	if !tt.ok || !a.start.ok {
		return unresolved
	}
	return some(noNegZero((tt.v - a.start.v) * a.rate))
}

func (a *waAnimation) currentTime() nullable {
	if a.css != nil {
		return a.cssCurrent()
	}
	if a.hold.ok {
		return a.hold
	}
	return a.unconstrained()
}

func (a *waAnimation) effectiveRate() float64 {
	if a.pendingRate.ok {
		return a.pendingRate.v
	}
	return a.rate
}

func (a *waAnimation) effectEnd() float64 {
	if a.effect == nil {
		return 0
	}
	return a.effect.timing.endTime()
}

func (a *waAnimation) playState() string {
	if a.css != nil {
		return a.cssPlayState()
	}
	cur := a.currentTime()
	if !cur.ok && !a.start.ok && !a.pending() {
		return "idle"
	}
	if a.pendingPause || (!a.start.ok && !a.pendingPlay) {
		return "paused"
	}
	r := a.effectiveRate()
	if cur.ok && (r > 0 && cur.v >= a.effectEnd() || r < 0 && cur.v <= 0) {
		return "finished"
	}
	return "running"
}

// effectSample evaluates the associated effect at the current time.
func (a *waAnimation) effectSample() sample {
	if a.effect == nil {
		return sample{}
	}
	return a.effect.timing.sample(a.currentTime(), a.rate < 0)
}

// relevant: the effect is current or in effect and not replaced.
func (a *waAnimation) relevant() bool {
	if a.effect == nil || a.replace == "removed" {
		return false
	}
	s := a.effectSample()
	if s.active.ok {
		return true
	}
	switch s.phase {
	case phaseBefore:
		return a.rate >= 0
	case phaseActive:
		return a.playState() != "finished"
	case phaseAfter:
		return a.rate < 0
	}
	return false
}

func noNegZero(f float64) float64 {
	if f == 0 {
		return 0
	}
	return f
}

// ---------------------------------------------------------------------------
// procedures

// applyPendingRate applies any pending playback rate.
func (a *waAnimation) applyPendingRate() {
	if a.pendingRate.ok {
		a.rate = a.pendingRate.v
		a.pendingRate = unresolved
	}
}

// setCurrentTimeSilently implements "silently set the current time".
func (a *waAnimation) setCurrentTimeSilently(seek nullable) error {
	if !seek.ok {
		if a.currentTime().ok {
			return TypeErr("Failed to set the 'currentTime' property on 'Animation': currentTime may not be changed from resolved to unresolved")
		}
		return nil
	}
	tt := a.timelineTime()
	if a.hold.ok || !a.start.ok || !tt.ok || a.rate == 0 {
		a.hold = seek
	} else {
		a.start = some(tt.v - seek.v/a.rate)
	}
	if !tt.ok {
		a.start = unresolved
	}
	a.prevCurrent = unresolved
	return nil
}

// setCurrentTime implements "set the current time".
func (a *waAnimation) setCurrentTime(seek nullable) error {
	if err := a.setCurrentTimeSilently(seek); err != nil {
		return err
	}
	if a.pendingPause {
		a.hold = seek
		a.applyPendingRate()
		a.start = unresolved
		a.pendingPause = false
		a.resolveReady()
	}
	a.updateFinished(true, false)
	return nil
}

// setStartTime implements "set the start time".
func (a *waAnimation) setStartTime(t nullable) {
	tt := a.timelineTime()
	if !tt.ok && t.ok {
		a.hold = unresolved
	}
	prev := a.currentTime()
	a.applyPendingRate()
	a.start = t
	if t.ok {
		if a.rate != 0 {
			a.hold = unresolved
		}
	} else {
		a.hold = prev
	}
	if a.pending() {
		a.pendingPlay, a.pendingPause = false, false
		a.resolveReady()
	}
	a.updateFinished(true, false)
}

// play implements "play an animation".
func (a *waAnimation) play(autoRewind bool) error {
	abortedPause := a.pendingPause
	hasPendingReady := false
	seek := unresolved
	cur := a.currentTime()
	end := a.effectEnd()
	r := a.effectiveRate()
	if autoRewind {
		if r >= 0 && (!cur.ok || cur.v < 0 || cur.v >= end) {
			seek = some(0)
		} else if r < 0 && (!cur.ok || cur.v <= 0 || cur.v > end) {
			if math.IsInf(end, 1) {
				return DOMErr("InvalidStateError", "Cannot play reversed Animation with infinite target effect end.")
			}
			seek = some(end)
		}
	}
	if !seek.ok && !a.start.ok && !cur.ok {
		seek = some(0)
	}
	if seek.ok {
		a.hold = seek
	}
	if a.hold.ok {
		a.start = unresolved
	}
	if a.pending() {
		a.pendingPlay, a.pendingPause = false, false
		hasPendingReady = true
	}
	if !a.hold.ok && !seek.ok && !abortedPause && !a.pendingRate.ok {
		return nil
	}
	if !hasPendingReady {
		a.newReady(true)
	}
	a.pendingPlay = true
	a.updateFinished(false, false)
	return nil
}

// pause implements "pause an animation".
func (a *waAnimation) pause() error {
	if a.pendingPause {
		return nil
	}
	seek := unresolved
	if !a.currentTime().ok {
		if a.rate >= 0 {
			seek = some(0)
		} else {
			end := a.effectEnd()
			if math.IsInf(end, 1) {
				return DOMErr("InvalidStateError", "Cannot pause, Animation has infinite target effect end.")
			}
			seek = some(end)
		}
	}
	if seek.ok {
		a.hold = seek
	}
	hasPendingReady := false
	if a.pendingPlay {
		a.pendingPlay = false
		hasPendingReady = true
	}
	if !hasPendingReady {
		a.newReady(true)
	}
	a.pendingPause = true
	a.updateFinished(false, false)
	return nil
}

// runPendingPlay is the pending play task at ready time readyTime.
func (a *waAnimation) runPendingPlay(readyTime float64) {
	a.pendingPlay = false
	if a.hold.ok {
		a.applyPendingRate()
		if a.rate == 0 {
			a.start = some(readyTime)
		} else {
			a.start = some(readyTime - a.hold.v/a.rate)
			a.hold = unresolved
		}
	} else if a.start.ok && a.pendingRate.ok {
		match := (readyTime - a.start.v) * a.rate
		a.applyPendingRate()
		if a.rate == 0 {
			a.hold = some(match)
		} else {
			a.start = some(readyTime - match/a.rate)
		}
	}
	a.resolveReady()
	a.updateFinished(false, false)
}

// runPendingPause is the pending pause task at ready time readyTime.
func (a *waAnimation) runPendingPause(readyTime float64) {
	a.pendingPause = false
	if a.start.ok && !a.hold.ok {
		a.hold = some(noNegZero((readyTime - a.start.v) * a.rate))
	}
	a.applyPendingRate()
	a.start = unresolved
	a.resolveReady()
	a.updateFinished(false, false)
}

// finish implements "finish an animation".
func (a *waAnimation) finish() error {
	r := a.effectiveRate()
	end := a.effectEnd()
	if r == 0 {
		return DOMErr("InvalidStateError", "Cannot finish Animation with a playbackRate of 0.")
	}
	if r > 0 && math.IsInf(end, 1) {
		return DOMErr("InvalidStateError", "Cannot finish Animation with an infinite target effect end.")
	}
	a.applyPendingRate()
	limit := 0.0
	if a.rate > 0 {
		limit = end
	}
	a.setCurrentTimeSilently(some(limit))
	if tt := a.timelineTime(); !a.start.ok && tt.ok {
		a.start = some(tt.v - limit/a.rate)
	}
	if a.pendingPause && a.start.ok {
		a.hold = unresolved
		a.pendingPause = false
		a.resolveReady()
	}
	if a.pendingPlay && a.start.ok {
		a.pendingPlay = false
		a.resolveReady()
	}
	a.updateFinished(true, true)
	return nil
}

// resetPending implements "reset an animation's pending tasks".
func (a *waAnimation) resetPending() {
	if !a.pending() {
		return
	}
	a.pendingPlay, a.pendingPause = false, false
	a.applyPendingRate()
	a.st.markHandled(a.ready)
	a.readyReject(a.abortError())
	a.newReady(false)
}

// cancel implements "cancel an animation".
func (a *waAnimation) cancel() {
	if a.playState() != "idle" {
		a.resetPending()
		a.st.markHandled(a.finished)
		if a.fin == finPending {
			a.finReject(a.abortError())
		}
		a.newFinished()
		a.finishTok++
		a.finishQueued = false
		tt := a.timelineTime()
		a.queueEvent("cancel", unresolved, tt, a.originRelative(tt))
	}
	a.hold, a.start = unresolved, unresolved
}

// reverse implements "reverse an animation".
func (a *waAnimation) reverse() error {
	if !a.timelineTime().ok {
		return DOMErr("InvalidStateError", "Cannot reverse an animation with no active timeline")
	}
	orig := a.pendingRate
	a.pendingRate = some(-a.effectiveRate())
	if err := a.play(true); err != nil {
		a.pendingRate = orig
		return err
	}
	return nil
}

// updatePlaybackRate implements "seamlessly update the playback rate".
func (a *waAnimation) updatePlaybackRate(r float64) {
	prev := a.playState()
	a.pendingRate = some(r)
	if a.pending() {
		return
	}
	switch prev {
	case "idle", "paused":
		a.applyPendingRate()
	case "finished":
		tt := a.timelineTime()
		unc := a.unconstrained()
		if r == 0 {
			a.start = tt
		} else if tt.ok && unc.ok {
			a.start = some(tt.v - unc.v/r)
		}
		a.applyPendingRate()
		a.updateFinished(false, false)
	default:
		a.play(false)
	}
}

// setPlaybackRate is the playbackRate setter.
func (a *waAnimation) setPlaybackRate(r float64) {
	a.pendingRate = unresolved
	prev := a.currentTime()
	a.rate = r
	if prev.ok {
		a.setCurrentTime(prev)
	}
}

// setTimeline implements "set the timeline of an animation" (Level 1).
func (a *waAnimation) setTimeline(t *waTimeline) {
	if t == a.timeline {
		return
	}
	a.timeline = t
	if a.start.ok {
		a.hold = unresolved
	}
	a.updateFinished(false, false)
}

// setEffect implements "set the associated effect of an animation".
func (a *waAnimation) setEffect(e *waEffect) {
	if e == a.effect {
		return
	}
	if e != nil && e.anim != nil && e.anim != a {
		e.anim.setEffect(nil)
	}
	if a.effect != nil {
		a.effect.anim = nil
	}
	a.effect = e
	if e != nil {
		e.anim = a
	}
	a.updateFinished(false, false)
}

// updateFinished implements "update an animation's finished state".
func (a *waAnimation) updateFinished(didSeek, sync bool) {
	var unc nullable
	if didSeek {
		unc = a.currentTime()
	} else {
		unc = a.unconstrained()
	}
	if unc.ok && a.start.ok && !a.pending() {
		end := a.effectEnd()
		switch {
		case a.rate > 0 && unc.v >= end:
			if didSeek {
				a.hold = unc
			} else if a.prevCurrent.ok {
				a.hold = some(math.Max(a.prevCurrent.v, end))
			} else {
				a.hold = some(end)
			}
		case a.rate < 0 && unc.v <= 0:
			if didSeek {
				a.hold = unc
			} else if a.prevCurrent.ok {
				a.hold = some(math.Min(a.prevCurrent.v, 0))
			} else {
				a.hold = some(0)
			}
		case a.rate != 0:
			if tt := a.timelineTime(); tt.ok {
				if didSeek && a.hold.ok {
					a.start = some(tt.v - a.hold.v/a.rate)
				}
				a.hold = unresolved
			}
		}
	}
	a.prevCurrent = a.currentTime()
	finished := a.playState() == "finished"
	if finished && a.fin != finResolved {
		if sync {
			a.finishTok++
			a.finishQueued = false
			a.finishNotify()
		} else if !a.finishQueued {
			a.finishQueued = true
			tok := a.finishTok
			a.st.w.rt.EnqueueJob(func() {
				if a.finishTok != tok {
					return
				}
				a.finishQueued = false
				a.finishNotify()
			})
		}
	}
	if !finished && a.fin == finResolved {
		a.newFinished()
	}
	a.st.track(a)
}

// finishNotify implements the "finish notification steps".
func (a *waAnimation) finishNotify() {
	if a.playState() != "finished" {
		return
	}
	if a.fin == finPending {
		a.fin = finResolved
		a.finResolve(a.value())
	}
	tt := a.timelineTime()
	when := unresolved
	if a.start.ok && a.rate != 0 {
		lim := 0.0
		if a.rate > 0 {
			lim = a.effectEnd()
		}
		when = a.originRelative(some(a.start.v + lim/a.rate))
	}
	a.queueEvent("finish", a.currentTime(), tt, when)
}

// originRelative converts a timeline time to the performance.now()
// timebase (event scheduling order).
func (a *waAnimation) originRelative(t nullable) nullable {
	if !t.ok || a.timeline == nil {
		return unresolved
	}
	// microsecond precision, so that equal times compare equal
	return some(math.Round((t.v+a.timeline.origin)*1000) / 1000)
}

// queueEvent queues an AnimationPlaybackEvent: on the document's pending
// animation event queue when the animation has a timeline, else as a task.
func (a *waAnimation) queueEvent(typ string, cur, tlTime, when nullable) {
	if a.timeline != nil {
		a.st.queueEvent(waEvent{a: a, typ: typ, cur: cur, tl: tlTime, when: when})
		return
	}
	a.st.w.Post("dom-manipulation", func() { a.dispatch(typ, cur, tlTime) })
}

func nullableValue(n nullable) js.Value {
	if !n.ok || math.IsNaN(n.v) {
		return js.Null
	}
	return Num(noNegZero(n.v))
}

// dispatch fires an AnimationPlaybackEvent at the animation.
func (a *waAnimation) dispatch(typ string, cur, tlTime nullable) {
	ev := dom.NewEvent(typ, false, false)
	ev.Interface = "AnimationPlaybackEvent"
	d := &EventData{}
	d.setValue("currentTime", nullableValue(cur))
	d.setValue("timelineTime", nullableValue(tlTime))
	ev.Detail = d
	a.st.w.DispatchTo(a, ev)
}
