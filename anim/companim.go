package anim

import (
	"math"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
)

// TransformStop is one keyframe stop of a compositor-eligible transform
// animation (immutable once constructed, safe to read off the loop).
type TransformStop struct {
	Offset    float64
	Transform css.TransformList
	Timing    css.TimingFunction
	HasTiming bool
}

// TransformAnim is a read-only snapshot of an active CSS animation that
// animates only the transform property with replace composition, suitable
// for driving on the compositor goroutine while the event loop is busy.
type TransformAnim struct {
	Key        any
	Node       *dom.Node
	Base       *css.ComputedStyle
	BaseList   css.TransformList
	Pending    bool
	Start      time.Duration // timeline time (pauses included); 0 while Pending
	Delay      float64
	Duration   float64
	Iterations float64 // may be +Inf
	Direction  css.AnimationDirection
	Fill       css.AnimationFillMode
	Timing     css.TimingFunction
	Stops      []TransformStop // sorted, includes implicit 0 and 1 stops
}

// maxTransformAnimSnapshot bounds the animations inspected per frame.
const maxTransformAnimSnapshot = 32

// maxTimingPoints bounds copied linear() easing stops.
const maxTimingPoints = 256

func cloneTimingFunction(tf css.TimingFunction) css.TimingFunction {
	if len(tf.Points) > 0 {
		pts := tf.Points
		if len(pts) > maxTimingPoints {
			pts = pts[:maxTimingPoints]
		}
		tf.Points = append([]css.LinearStop(nil), pts...)
	}
	return tf
}

// TransformAnims returns the active CSS animations of tl that animate
// transform alone (no transitions, no script effects, replace composition,
// not paused, finite or infinite positive duration). The returned stops
// are deep copies safe to evaluate on another goroutine.
func (tl *Timeline) TransformAnims() []TransformAnim {
	if tl == nil || len(tl.order) == 0 {
		return nil
	}
	var out []TransformAnim
	for _, e := range tl.order {
		if len(out) >= maxTransformAnimSnapshot {
			break
		}
		n, st := e.n, e.st
		if n == nil || st == nil || tl.elems[n] != st || !n.IsConnected() {
			continue
		}
		if len(st.trans) != 0 || len(st.anims) != 1 || tl.HasScriptEffects(n) {
			continue
		}
		base := st.base
		if base == nil || base.Display == css.DisplayNone {
			continue
		}
		// Keep individual transform properties (translate/rotate/scale) on
		// the main loop so transform alone defines the animated matrix.
		if !base.Translate.None || !base.Rotate.None || !base.Scale.None {
			continue
		}
		a := st.anims[0]
		if a == nil || a.rule == nil || a.paused || (a.playPending && a.wantPaused) ||
			a.ph == phaseDone || !(a.dur > 0) || math.IsInf(a.dur, 0) ||
			!(a.iters > 0) || math.IsNaN(a.delay) || math.IsInf(a.delay, 0) ||
			math.IsNaN(a.offset) || math.IsInf(a.offset, 0) || math.Abs(a.offset) > 1e8 ||
			a.comp != css.CompositeReplace {
			continue
		}
		if a.kfBase == nil || (a.kfBase != base && a.kfBase != st.composedBase) ||
			len(a.kfList) == 0 || len(a.kfStyles) != len(a.kfList) {
			continue
		}
		stops, ok := extractTransformStops(a, base)
		if !ok {
			continue
		}
		var start time.Duration
		if !a.pending {
			start = a.start + time.Duration(a.offset*float64(time.Second))
		}
		out = append(out, TransformAnim{
			Key:        a,
			Node:       n,
			Base:       base,
			BaseList:   css.CloneTransformList(base.Transform),
			Pending:    a.pending,
			Start:      start,
			Delay:      a.delay,
			Duration:   a.dur,
			Iterations: a.iters,
			Direction:  a.dir,
			Fill:       a.fill,
			Timing:     cloneTimingFunction(a.tf),
			Stops:      stops,
		})
	}
	return out
}

// extractTransformStops verifies that a's keyframes animate only transform
// with replace composition and builds the sorted stop list (including
// implicit 0 and 1 stops from base).
func extractTransformStops(a *animation, base *css.ComputedStyle) ([]TransformStop, bool) {
	var stops []TransformStop
	for i, e := range a.kfList {
		ks := a.kfStyles[i]
		if ks == nil {
			return nil, false
		}
		if comp, ok := e.Keyframe.Composition(); ok && comp != css.CompositeReplace {
			return nil, false
		}
		hasTransform := false
		for _, name := range e.Keyframe.Properties() {
			if strings.HasPrefix(name, "animation") || strings.HasPrefix(name, "transition") || strings.HasPrefix(name, "--") {
				continue
			}
			if name != "transform" {
				return nil, false
			}
			hasTransform = true
		}
		if !hasTransform {
			continue
		}
		// Reject 3D/perspective transforms that require full projection.
		if ks.Transform.Has3D() {
			return nil, false
		}
		tf, hasTF := e.Keyframe.TimingFunction()
		if hasTF {
			tf = cloneTimingFunction(tf)
		}
		stops = append(stops, TransformStop{
			Offset:    e.Offset,
			Transform: css.CloneTransformList(ks.Transform),
			Timing:    tf,
			HasTiming: hasTF,
		})
	}
	if len(stops) == 0 || base.Transform.Has3D() {
		return nil, false
	}
	if stops[0].Offset > 0 {
		stops = append([]TransformStop{{Offset: 0, Transform: css.CloneTransformList(base.Transform)}}, stops...)
	}
	if stops[len(stops)-1].Offset < 1 {
		stops = append(stops, TransformStop{Offset: 1, Transform: css.CloneTransformList(base.Transform)})
	}
	if len(stops) < 2 {
		return nil, false
	}
	return stops, true
}

// EvalTransform evaluates a at elapsed seconds (time since start, pauses
// excluded; delay is subtracted here). It returns the interpolated
// transform list, whether the animation is still active (running), and
// whether evaluation succeeded. Pure and goroutine-safe.
func (a *TransformAnim) EvalTransform(elapsed float64) (list css.TransformList, running bool, ok bool) {
	if a == nil || len(a.Stops) < 2 || !(a.Duration > 0) || math.IsInf(a.Duration, 0) ||
		!(a.Iterations > 0) || math.IsNaN(elapsed) || math.IsInf(elapsed, 0) {
		return nil, false, false
	}
	local := elapsed - a.Delay
	ad := math.Inf(1)
	if !math.IsInf(a.Iterations, 1) {
		ad = a.Duration * a.Iterations
	}
	var iter int
	var p float64
	apply := false
	switch {
	case local < 0:
		running = true
		if a.Fill == css.AnimationFillModeBackwards || a.Fill == css.AnimationFillModeBoth {
			apply, iter, p = true, 0, 0
		}
	case local >= ad:
		running = false
		if a.Fill == css.AnimationFillModeForwards || a.Fill == css.AnimationFillModeBoth {
			apply = true
			it := math.Ceil(a.Iterations) - 1
			iter = int(math.Max(0, math.Min(it, 1e9)))
			p = a.Iterations - float64(iter)
			if p == 0 {
				p = 1
			}
		}
	default:
		running = true
		apply = true
		f := math.Min(math.Floor(local/a.Duration), 1e9)
		iter = int(f)
		p = local/a.Duration - f
	}
	if !apply {
		return a.BaseList, running, true
	}
	rev := false
	switch a.Direction {
	case css.AnimationDirectionReverse:
		rev = true
	case css.AnimationDirectionAlternate:
		rev = iter%2 == 1
	case css.AnimationDirectionAlternateReverse:
		rev = iter%2 == 0
	}
	if rev {
		p = 1 - p
	}
	stops := a.Stops
	i := 0
	for i+1 < len(stops)-1 && p >= stops[i+1].Offset {
		i++
	}
	s0, s1 := stops[i], stops[i+1]
	if p >= 1 {
		s0, s1 = stops[len(stops)-2], stops[len(stops)-1]
	}
	var seg float64
	if s1.Offset > s0.Offset {
		seg = (p - s0.Offset) / (s1.Offset - s0.Offset)
	} else {
		seg = 1
	}
	seg = math.Min(1, math.Max(0, seg))
	tf := a.Timing
	if s0.HasTiming {
		tf = s0.Timing
	}
	l, ok := css.InterpolateTransformList(s0.Transform, s1.Transform, eased(tf, seg))
	if !ok {
		return nil, false, false
	}
	return l, running, true
}

// ScriptGen returns the generation counter of script-driven (Web Animations)
// effects on tl (0 when none have been installed).
func (tl *Timeline) ScriptGen() uint64 {
	if tl == nil || tl.script == nil {
		return 0
	}
	return tl.script.gen
}

// HasOtherActivity reports whether tl has active or recently-updated
// animations, transitions, or script effects on any element outside
// eligible. Used by the compositor transform-animation cache to avoid
// reusing a stale backdrop or sprite when other animations are changing
// pixels without bumping non-animation generations.
func (tl *Timeline) HasOtherActivity(eligible map[*dom.Node]bool) bool {
	if tl == nil {
		return false
	}
	if tl.scriptRunning() {
		return true
	}
	for _, n := range tl.dirty {
		if n != nil && !eligible[n] {
			return true
		}
	}
	for _, e := range tl.order {
		if e.n != nil && e.st != nil && tl.elems[e.n] == e.st && !eligible[e.n] {
			return true
		}
	}
	return false
}
