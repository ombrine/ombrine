package webapi

import (
	"math"
	"strings"

	"browser/css"
)

// Web Animations timing model (Web Animations Level 1 §4): effect timing,
// phases, active time, iteration progress and easing. Times are in
// milliseconds. Pure functions, no JS.

// nullable is a possibly unresolved time value (IDL double?).
type nullable struct {
	v  float64
	ok bool
}

func some(v float64) nullable { return nullable{v: v, ok: true} }

var unresolved = nullable{}

// effectTiming holds the specified timing of an animation effect.
type effectTiming struct {
	delay, endDelay float64
	fill            string // none, forwards, backwards, both, auto
	iterationStart  float64
	iterations      float64
	duration        float64
	durationAuto    bool
	direction       string // normal, reverse, alternate, alternate-reverse
	easing          css.TimingFunction
	easingText      string
}

func defaultTiming() effectTiming {
	return effectTiming{fill: "auto", iterations: 1, durationAuto: true, direction: "normal",
		easing: css.EaseLinear, easingText: "linear"}
}

func (t *effectTiming) iterationDuration() float64 {
	if t.durationAuto {
		return 0
	}
	return t.duration
}

func (t *effectTiming) activeDuration() float64 {
	d := t.iterationDuration()
	if d == 0 || t.iterations == 0 {
		return 0
	}
	return d * t.iterations
}

func (t *effectTiming) endTime() float64 {
	e := t.delay + t.activeDuration() + t.endDelay
	if math.IsNaN(e) {
		return 0
	}
	return math.Max(e, 0)
}

// resolvedFill maps "auto" to "none" (keyframe effects).
func (t *effectTiming) resolvedFill() string {
	if t.fill == "auto" {
		return "none"
	}
	return t.fill
}

type effectPhase int

const (
	phaseIdle effectPhase = iota // local time unresolved
	phaseBefore
	phaseActive
	phaseAfter
)

// sample is the result of evaluating an effect at a local time.
type sample struct {
	phase     effectPhase
	active    nullable // active time
	overall   nullable // overall progress
	simple    nullable // simple iteration progress
	iteration nullable // current iteration
	progress  nullable // transformed progress (iteration progress)
	forwards  bool     // current direction
}

// sample evaluates the timing model at local time local; backwards is
// the animation direction (playback rate < 0).
func (t *effectTiming) sample(local nullable, backwards bool) sample {
	var s sample
	if !local.ok || math.IsNaN(local.v) {
		return s
	}
	end := t.endTime()
	ad := t.activeDuration()
	ba := math.Max(math.Min(t.delay, end), 0)
	aa := math.Max(math.Min(t.delay+ad, end), 0)
	lt := local.v
	switch {
	case lt < ba || (backwards && lt == ba):
		s.phase = phaseBefore
	case lt > aa || (!backwards && lt == aa):
		s.phase = phaseAfter
	default:
		s.phase = phaseActive
	}
	fill := t.resolvedFill()
	switch s.phase {
	case phaseBefore:
		if fill == "backwards" || fill == "both" {
			s.active = some(math.Max(lt-t.delay, 0))
		}
	case phaseActive:
		s.active = some(lt - t.delay)
	case phaseAfter:
		if fill == "forwards" || fill == "both" {
			s.active = some(math.Max(math.Min(lt-t.delay, ad), 0))
		}
	}
	if !s.active.ok {
		return s
	}
	// overall progress
	var op float64
	if d := t.iterationDuration(); d == 0 {
		if s.phase == phaseBefore {
			op = 0
		} else {
			op = t.iterations
		}
	} else {
		op = s.active.v / d
	}
	op += t.iterationStart
	if math.IsNaN(op) {
		return sample{phase: s.phase}
	}
	s.overall = some(op)
	// simple iteration progress
	var sp float64
	if math.IsInf(op, 0) {
		sp = math.Mod(t.iterationStart, 1)
	} else {
		sp = math.Mod(op, 1)
	}
	if sp == 0 && (s.phase == phaseActive || s.phase == phaseAfter) && s.active.v == ad && t.iterations != 0 {
		sp = 1
	}
	s.simple = some(sp)
	// current iteration
	var ci float64
	switch {
	case s.phase == phaseAfter && math.IsInf(t.iterations, 1):
		ci = math.Inf(1)
	case sp == 1:
		ci = math.Floor(op) - 1
	default:
		ci = math.Floor(op)
	}
	s.iteration = some(ci)
	// directed progress
	fw := true
	switch t.direction {
	case "reverse":
		fw = false
	case "alternate", "alternate-reverse":
		d := ci
		if t.direction == "alternate-reverse" {
			d++
		}
		if !math.IsInf(d, 0) && math.Mod(d, 2) != 0 {
			fw = false
		}
	}
	s.forwards = fw
	dp := sp
	if !fw {
		dp = 1 - sp
	}
	before := (s.phase == phaseBefore && fw) || (s.phase == phaseAfter && !fw)
	s.progress = some(evalEasing(t.easing, dp, before))
	return s
}

// evalEasing applies an easing function with the "before flag" of step
// easing functions (CSS Easing §3.1.1).
func evalEasing(tf css.TimingFunction, x float64, before bool) float64 {
	if tf.Kind != css.TimingSteps {
		return tf.Eval(x)
	}
	n := tf.Steps
	if n < 1 {
		n = 1
	}
	step := math.Floor(x * float64(n))
	if tf.StepPos == css.StepJumpStart || tf.StepPos == css.StepJumpBoth {
		step++
	}
	if before && math.Mod(x*float64(n), 1) == 0 {
		step--
	}
	if x >= 0 && step < 0 {
		step = 0
	}
	jumps := float64(n)
	switch tf.StepPos {
	case css.StepJumpBoth:
		jumps = float64(n + 1)
	case css.StepJumpNone:
		jumps = float64(n - 1)
		if jumps < 1 {
			jumps = 1
		}
	}
	if x <= 1 && step > jumps {
		step = jumps
	}
	return step / jumps
}

// maxEasingLen bounds easing strings (linear() lists).
const maxEasingLen = 8192

// parseEasing parses an <easing-function> (the easing member of
// EffectTiming and keyframes). ok is false for invalid input, lists,
// CSS-wide keywords and var().
func parseEasing(s string) (css.TimingFunction, string, bool) {
	if len(s) > maxEasingLen {
		return css.TimingFunction{}, "", false
	}
	if strings.TrimSpace(s) == "" {
		return css.TimingFunction{}, "", false
	}
	ds := css.ParseDeclarations("animation-timing-function:" + s)
	if len(ds) != 1 || ds[0].Name != "animation-timing-function" || ds[0].Important {
		return css.TimingFunction{}, "", false
	}
	r, ok := css.ParseRule("@keyframes x{0%{"+ds[0].String()+"}}", nil)
	if !ok {
		return css.TimingFunction{}, "", false
	}
	kr, ok := r.(*css.KeyframesRule)
	if !ok || len(kr.Keyframes) != 1 {
		return css.TimingFunction{}, "", false
	}
	// a list ("ease, linear") parses as a list: reject it
	if topLevelComma(ds[0].ValueText()) {
		return css.TimingFunction{}, "", false
	}
	tf, ok := kr.Keyframes[0].TimingFunction()
	if !ok {
		return css.TimingFunction{}, "", false
	}
	return tf, tf.String(), true
}

// topLevelComma reports whether s has a comma outside parentheses.
func topLevelComma(s string) bool {
	depth := 0
	for _, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}
