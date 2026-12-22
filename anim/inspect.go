package anim

import (
	"math"
	"time"

	"browser/css"
	"browser/dom"
)

// Read-only inspection of the running CSS animations and transitions, for
// the Web Animations API (CSSAnimation and CSSTransition objects returned
// by getAnimations).

// CSSAnimationInfo describes one CSS animation or transition of an
// element. Times are in seconds unless noted.
type CSSAnimationInfo struct {
	// Key identifies the animation or transition while it runs (the same
	// value across calls; compare with ==).
	Key        any
	Transition bool
	// Name is the animation-name, or the transitioned longhand.
	Name string
	// Index is the position in the element's animation-name list (CSS
	// animations) or in its transition list (CSS transitions).
	Index int
	// Pending: created by the last style change, its start time is set by
	// the next Update. Start is meaningless then and Elapsed is 0.
	Pending bool
	// Start is the timeline time at which the local time was 0 (pauses
	// included). Meaningless while Paused.
	Start time.Duration
	// Elapsed is the local time at the queried time: time since the start
	// minus pauses, delay included (negative delays are not added).
	Elapsed float64
	Paused  bool
	// Done: the active phase is over (events fired).
	Done bool

	Delay, Duration float64
	Iterations      float64 // may be +Inf
	Direction       string  // normal, reverse, alternate, alternate-reverse
	Fill            string  // none, forwards, backwards, both
	Easing          css.TimingFunction

	Rule     *css.KeyframesRule // CSS animations
	From, To string             // CSS transitions: serialized end point values
	// Base is the element's latest un-animated style (the values of the
	// implicit 0% and 100% keyframes).
	Base *css.ComputedStyle
}

// CSSAnimatedElements returns the elements that have CSS animations or
// transitions (in no particular order).
func (tl *Timeline) CSSAnimatedElements() []*dom.Node {
	if tl == nil {
		return nil
	}
	out := make([]*dom.Node, 0, len(tl.elems))
	for n, st := range tl.elems {
		if len(st.anims) > 0 || len(st.trans) > 0 {
			out = append(out, n)
		}
	}
	return out
}

// CSSAnimations describes n's CSS animations (in animation-name order)
// followed by its transitions, evaluated at timeline time now.
func (tl *Timeline) CSSAnimations(n *dom.Node, now time.Duration) []CSSAnimationInfo {
	if tl == nil || n == nil {
		return nil
	}
	st := tl.elems[n]
	if st == nil {
		return nil
	}
	var out []CSSAnimationInfo
	for i, a := range st.anims {
		info := CSSAnimationInfo{
			Key: a, Name: a.name, Index: i, Pending: a.pending, Paused: a.paused,
			Done: a.ph == phaseDone, Delay: a.delay, Duration: a.dur, Iterations: a.iters,
			Direction: directionName(a.dir), Fill: fillName(a.fill), Easing: a.tf, Rule: a.rule, Base: st.base,
		}
		if !a.pending {
			info.Elapsed = a.elapsed(now)
			info.Start = a.start + time.Duration(a.offset*float64(time.Second))
		}
		if math.IsNaN(info.Elapsed) {
			info.Elapsed = 0
		}
		out = append(out, info)
	}
	for i, t := range st.trans {
		if t.ph == phaseDone {
			continue
		}
		info := CSSAnimationInfo{
			Key: t, Transition: true, Name: t.prop, Index: i, Pending: t.pending,
			Delay: t.delay, Duration: t.dur, Iterations: 1, Direction: "normal", Fill: "backwards",
			Easing: t.tf, Start: t.start, Base: st.base,
		}
		if t.from != nil {
			info.From = t.from.GetPropertyValue(t.prop)
		}
		if t.to != nil {
			info.To = t.to.GetPropertyValue(t.prop)
		}
		if !t.pending {
			info.Elapsed = (now - t.start).Seconds()
		}
		out = append(out, info)
	}
	return out
}

func directionName(d css.AnimationDirection) string {
	switch d {
	case css.AnimationDirectionReverse:
		return "reverse"
	case css.AnimationDirectionAlternate:
		return "alternate"
	case css.AnimationDirectionAlternateReverse:
		return "alternate-reverse"
	}
	return "normal"
}

func fillName(f css.AnimationFillMode) string {
	switch f {
	case css.AnimationFillModeForwards:
		return "forwards"
	case css.AnimationFillModeBackwards:
		return "backwards"
	case css.AnimationFillModeBoth:
		return "both"
	}
	return "none"
}
