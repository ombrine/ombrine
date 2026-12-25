package webaudio

import (
	"errors"
	"math"
	"sort"
	"sync/atomic"
)

// AutomationRate of an AudioParam.
type AutomationRate int

const (
	ARate AutomationRate = iota // one value per sample
	KRate                       // one value per render quantum
)

type eventKind int

const (
	evSetValue eventKind = iota
	evLinearRamp
	evExpRamp
	evSetTarget
	evSetCurve
)

type paramEvent struct {
	kind  eventKind
	time  float64 // event time (ramps: end time)
	value float64
	tau   float64   // setTarget time constant
	curve []float32 // setValueCurve values
	dur   float64   // setValueCurve duration
	cut   float64   // > 0: curve truncated at this time (cancelAndHoldAtTime)
}

// end returns when a curve stops (time+dur, or its truncation point).
func (e *paramEvent) end() float64 {
	if e.cut > 0 {
		return e.cut
	}
	return e.time + e.dur
}

// maxParamEvents bounds the automation list of one param (hostile pages
// can schedule millions of events).
const maxParamEvents = 1 << 16

// Errors for invalid automation calls (the binding maps them to
// RangeError / NotSupportedError / TypeError).
var (
	ErrRange        = errors.New("webaudio: value out of range")
	ErrNotSupported = errors.New("webaudio: overlapping automation")
	ErrTooMany      = errors.New("webaudio: too many automation events")
)

// Param is an AudioParam. Its methods must be called with the context
// lock held (the binding does that through Context.Do).
type Param struct {
	ctx           *Context
	owner         *Node
	Name          string
	Default       float64
	Min, Max      float64
	Rate          AutomationRate
	FixedRate     bool    // automationRate cannot change (e.g. AudioBufferSourceNode.playbackRate is k-rate only)
	intrinsic     float64 // value attribute when no automation applies
	last          float64 // value at the start of the most recent quantum
	events        []paramEvent
	inputs        []conn // audio-rate modulation inputs (connected node outputs)
	values        [Quantum]float32
	constantValue bool // values[] is constant this quantum
	// implicitAt is the time of the setValueAtTime event that the value
	// setter implies when no automation is scheduled (-1: none). Values
	// do not depend on it (the intrinsic value covers it); it only feeds
	// sampleAccurate, as that event stays in Chromium's timeline.
	implicitAt float64
	// curveBytes tracks the total byte size of all scheduled evSetCurve
	// slices retained in events (atomic so budget pruning can read it
	// without taking the context lock).
	curveBytes atomic.Int64
}

// CurveBytes returns the total byte size of scheduled value-curve slices
// currently retained by p.
func (p *Param) CurveBytes() int64 { return p.curveBytes.Load() }

// dropTail clears and discards events[i:] so cancelled curve slices can be
// collected immediately, and updates curveBytes.
func (p *Param) dropTail(i int) {
	var dropped int64
	for k := i; k < len(p.events); k++ {
		dropped += int64(len(p.events[k].curve)) * 4
	}
	clear(p.events[i:])
	p.events = p.events[:i]
	if dropped > 0 {
		p.curveBytes.Add(-dropped)
	}
}

func newParam(ctx *Context, name string, def, lo, hi float64, rate AutomationRate) *Param {
	return &Param{ctx: ctx, Name: name, Default: def, Min: lo, Max: hi, Rate: rate, intrinsic: def, last: def, implicitAt: -1}
}

// Value returns the value attribute.
func (p *Param) Value() float64 {
	if len(p.events) == 0 {
		return p.intrinsic
	}
	return p.last
}

// SetValue sets the value attribute: the intrinsic value, plus an
// implicit setValueAtTime(v, currentTime) as the spec requires.
func (p *Param) SetValue(v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	p.intrinsic = v
	p.last = p.clamp(v)
	if len(p.events) > 0 {
		p.SetValueAtTime(v, p.ctx.currentTimeLocked())
	}
}

// SetValueAttribute is the value attribute setter of the JS binding:
// SetValue, recording the implied setValueAtTime event even when no
// other automation is scheduled. (Node constructor options use SetValue:
// in Chromium they imply no event.)
func (p *Param) SetValueAttribute(v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	implicit := len(p.events) == 0
	p.SetValue(v)
	if implicit {
		p.implicitAt = p.ctx.currentTimeLocked()
	}
}

// sampleAccurate reports whether the param's values may change within
// the quantum at frame (Chromium's AudioParamHandler
// HasSampleAccurateValues: modulation inputs, or timeline events that
// run in this quantum, counting the value setter's implied event). The
// oscillator uses it to choose between its per-sample and constant
// frequency paths, whose rounding differs.
func (p *Param) sampleAccurate(frame int64) bool {
	if len(p.inputs) > 0 {
		return true
	}
	n := len(p.events)
	var first paramEvent
	if n > 0 {
		first = p.events[0]
	}
	if p.implicitAt >= 0 {
		if n == 0 || p.implicitAt <= first.time {
			first = paramEvent{kind: evSetValue, time: p.implicitAt}
		}
		n++
	}
	if n == 0 {
		return false
	}
	rate := p.ctx.rate
	now := float64(frame) / rate
	end := float64(frame+Quantum) / rate
	if first.time > end && (first.kind == evSetTarget || first.kind == evSetValue || first.kind == evSetCurve) {
		return false
	}
	if n >= 2 {
		return true
	}
	switch first.kind {
	case evSetTarget:
		return first.time <= end
	case evSetCurve:
		return first.time <= now && now < first.end()
	}
	return !(first.time < now)
}

// clamp limits a computed value to the nominal range. A NaN (from
// automation or modulation arithmetic on extreme values, e.g. Inf-Inf)
// becomes the default value, as Chromium's AudioParamHandler does, so
// processors never see a non-finite parameter.
func (p *Param) clamp(v float64) float64 {
	if v != v {
		v = p.Default
	}
	if v < p.Min {
		return p.Min
	}
	if v > p.Max {
		return p.Max
	}
	return v
}

// insert adds an event in time order. Events at the same time keep
// insertion order. A new event inside a value curve is an error.
func (p *Param) insert(e paramEvent) error {
	if len(p.events) >= maxParamEvents {
		return ErrTooMany
	}
	// Overlap with value curves: only the neighbours can overlap, since
	// curves never overlap other events.
	j := sort.Search(len(p.events), func(i int) bool { return p.events[i].time > e.time })
	if j > 0 {
		if o := &p.events[j-1]; o.kind == evSetCurve && e.time > o.time && e.time < o.end() {
			return ErrNotSupported
		}
	}
	if e.kind == evSetCurve && j < len(p.events) && p.events[j].time < e.time+e.dur {
		return ErrNotSupported
	}
	if e.kind == evSetCurve && j > 0 && p.events[j-1].time == e.time && p.events[j-1].kind == evSetCurve {
		return ErrNotSupported
	}
	if (e.kind == evLinearRamp || e.kind == evExpRamp) && (len(p.events) == 0 || p.events[0].time > e.time) {
		// A ramp with no preceding event starts at the current time and
		// value (as Chromium does).
		if now := p.ctx.currentTimeLocked(); now < e.time {
			p.events = append([]paramEvent{{kind: evSetValue, time: now, value: p.Value()}}, p.events...)
		}
	}
	i := sort.Search(len(p.events), func(i int) bool { return p.events[i].time > e.time })
	p.events = append(p.events, paramEvent{})
	copy(p.events[i+1:], p.events[i:])
	p.events[i] = e
	return nil
}

func checkTime(t float64) error {
	if t < 0 || math.IsNaN(t) || math.IsInf(t, 0) {
		return ErrRange
	}
	return nil
}

// SetValueAtTime schedules a step.
func (p *Param) SetValueAtTime(v, t float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	return p.insert(paramEvent{kind: evSetValue, time: t, value: v})
}

// LinearRampToValueAtTime schedules a linear ramp ending at t.
func (p *Param) LinearRampToValueAtTime(v, t float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	return p.insert(paramEvent{kind: evLinearRamp, time: t, value: v})
}

// ExponentialRampToValueAtTime schedules an exponential ramp ending at t.
func (p *Param) ExponentialRampToValueAtTime(v, t float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	if v == 0 {
		return ErrRange
	}
	return p.insert(paramEvent{kind: evExpRamp, time: t, value: v})
}

// SetTargetAtTime schedules an exponential approach to target.
func (p *Param) SetTargetAtTime(target, t, tau float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	if tau < 0 || math.IsNaN(tau) {
		return ErrRange
	}
	if tau == 0 {
		return p.SetValueAtTime(target, t)
	}
	return p.insert(paramEvent{kind: evSetTarget, time: t, value: target, tau: tau})
}

// SetValueCurveAtTime schedules a curve (at least 2 values).
func (p *Param) SetValueCurveAtTime(curve []float32, t, dur float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	if len(curve) < 2 || !(dur > 0) || math.IsInf(dur, 0) {
		return ErrRange
	}
	c := append([]float32(nil), curve...)
	if err := p.insert(paramEvent{kind: evSetCurve, time: t, value: float64(c[len(c)-1]), curve: c, dur: dur}); err != nil {
		return err
	}
	p.curveBytes.Add(int64(len(c)) * 4)
	return nil
}

// CancelScheduledValues removes events at or after t.
func (p *Param) CancelScheduledValues(t float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	i := sort.Search(len(p.events), func(i int) bool { return p.events[i].time >= t })
	// A curve that started before t but is still running is removed too.
	if i > 0 && p.events[i-1].kind == evSetCurve && p.events[i-1].end() > t {
		i--
	}
	p.dropTail(i)
	if p.implicitAt >= t {
		p.implicitAt = -1
	}
	return nil
}

// CancelAndHoldAtTime removes events after t and holds the value the
// automation had at t (a running value curve is truncated at t).
func (p *Param) CancelAndHoldAtTime(t float64) error {
	if err := checkTime(t); err != nil {
		return err
	}
	v := p.valueAt(t)
	i := sort.Search(len(p.events), func(i int) bool { return p.events[i].time >= t })
	if i > 0 && p.events[i-1].kind == evSetCurve && p.events[i-1].end() > t {
		e := &p.events[i-1]
		e.cut = t
		e.value = v
		p.dropTail(i)
		return nil
	}
	p.dropTail(i)
	return p.insert(paramEvent{kind: evSetValue, time: t, value: v})
}

// valueAt computes the automation value at time t (unclamped).
func (p *Param) valueAt(t float64) float64 {
	ev := p.events
	// i: index of the first event with time > t.
	i := sort.Search(len(ev), func(i int) bool { return ev[i].time > t })
	if i < len(ev) && (ev[i].kind == evLinearRamp || ev[i].kind == evExpRamp) {
		n := ev[i]
		t0, v0 := 0.0, p.intrinsic
		if i > 0 {
			if ev[i-1].kind == evSetTarget {
				t0, v0 = ev[i-1].time, p.startValue(i-1)
			} else {
				t0, v0 = p.endOfShallow(i - 1)
			}
		}
		if n.time <= t0 {
			return n.value
		}
		if n.kind == evLinearRamp {
			return v0 + (n.value-v0)*(t-t0)/(n.time-t0)
		}
		if v0 == 0 || v0*n.value < 0 {
			return v0
		}
		return v0 * math.Pow(n.value/v0, (t-t0)/(n.time-t0))
	}
	if i == 0 {
		return p.intrinsic
	}
	e := ev[i-1]
	switch e.kind {
	case evSetTarget:
		start := p.startValue(i - 1)
		return e.value + (start-e.value)*math.Exp(-(t-e.time)/e.tau)
	case evSetCurve:
		if t < e.end() {
			return curveAt(e, t)
		}
		return e.value
	}
	return e.value
}

// startValue returns the value just before event i begins.
func (p *Param) startValue(i int) float64 {
	if i == 0 {
		return p.intrinsic
	}
	// Bounded: setTarget chains evaluate the previous event's end only
	// (no recursion through further setTargets beyond one level).
	_, v := p.endOfShallow(i - 1)
	return v
}

// endOfShallow returns the time and value at which event i ends (a
// setTarget reports its target: callers needing its curve use
// startValue/valueAt).
func (p *Param) endOfShallow(i int) (float64, float64) {
	e := p.events[i]
	switch e.kind {
	case evSetCurve:
		return e.end(), e.value
	case evSetTarget:
		return e.time, e.value
	}
	return e.time, e.value
}

func curveAt(e paramEvent, t float64) float64 {
	n := len(e.curve)
	k := (t - e.time) / e.dur * float64(n-1)
	i := int(k)
	if i >= n-1 {
		return float64(e.curve[n-1])
	}
	if i < 0 {
		return float64(e.curve[0])
	}
	f := k - float64(i)
	return float64(e.curve[i]) + (float64(e.curve[i+1])-float64(e.curve[i]))*f
}

// compute fills p.values for the quantum starting at frame, adding the
// modulation inputs, and drops events that are entirely in the past.
func (p *Param) compute(frame int64) {
	rate := p.ctx.rate
	t0 := float64(frame) / rate
	if len(p.events) == 0 {
		v := float32(p.clamp(p.intrinsic))
		for i := range p.values {
			p.values[i] = v
		}
		p.constantValue = true
	} else if p.Rate == KRate {
		v := float32(p.clamp(p.valueAt(t0)))
		for i := range p.values {
			p.values[i] = v
		}
		p.constantValue = true
	} else {
		p.constantValue = false
		for i := range p.values {
			p.values[i] = float32(p.clamp(p.valueAt(t0 + float64(i)/rate)))
		}
	}
	p.last = float64(p.values[0])
	// The implied event stops mattering once it is in the past and alone,
	// or once a later scheduled event has started (Chromium drops it then).
	if p.implicitAt >= 0 && p.implicitAt < t0 && (len(p.events) == 0 || p.events[0].time <= t0 && p.events[0].time >= p.implicitAt) {
		p.implicitAt = -1
	}
	if len(p.inputs) > 0 {
		in := p.ctx.mixParamInputs(p)
		if in != nil {
			p.constantValue = false
			if p.Rate == KRate {
				v := p.values[0] + in[0]
				for i := range p.values {
					p.values[i] = float32(p.clamp(float64(v)))
				}
			} else {
				for i := range p.values {
					p.values[i] = float32(p.clamp(float64(p.values[i] + in[i])))
				}
			}
		}
	}
	p.prune(t0)
}

// prune drops events that can no longer influence values at or after t:
// with j the last event at or before t, only event j-1's end state still
// matters (as the start of j's segment), so earlier events go and j-1
// becomes a plain step to its end value.
func (p *Param) prune(t float64) {
	j := sort.Search(len(p.events), func(i int) bool { return p.events[i].time > t }) - 1
	if j < 1 {
		return
	}
	prev := p.events[j-1]
	if prev.kind == evSetTarget {
		return // its start value depends on the event before; rare, keep
	}
	te, ve := p.endOfShallow(j - 1)
	var dropped int64
	for k := 0; k < j; k++ {
		dropped += int64(len(p.events[k].curve)) * 4
	}
	if p.events[j].kind == evSetValue {
		n := copy(p.events, p.events[j:])
		clear(p.events[n:])
		p.events = p.events[:n]
	} else {
		p.events[j-1] = paramEvent{kind: evSetValue, time: te, value: ve}
		if j > 1 {
			n := copy(p.events, p.events[j-1:])
			clear(p.events[n:])
			p.events = p.events[:n]
		}
	}
	if dropped > 0 {
		p.curveBytes.Add(-dropped)
	}
}
