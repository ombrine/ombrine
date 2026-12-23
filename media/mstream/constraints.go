package mstream

import (
	"math"
	"slices"
)

// SupportedConstraints is what navigator.mediaDevices.getSupportedConstraints()
// reports, in alphabetical order (Chromium 156's list).
var SupportedConstraints = []string{
	"aspectRatio", "autoGainControl", "brightness", "channelCount", "colorTemperature", "contrast",
	"deviceId", "displaySurface", "echoCancellation", "exposureCompensation", "exposureMode",
	"exposureTime", "facingMode", "focusDistance", "focusMode", "frameRate", "groupId", "height",
	"iso", "latency", "noiseSuppression", "pan", "pointsOfInterest", "resizeMode", "restrictOwnAudio",
	"sampleRate", "sampleSize", "saturation", "sharpness", "suppressLocalAudioPlayback", "tilt",
	"torch", "voiceIsolation", "whiteBalanceMode", "width", "zoom",
}

// Constraint value limits applied by the JS bindings (FuzzConstraints):
// anything larger is truncated, so a hostile page cannot make selection
// expensive.
const (
	MaxConstraintStrings = 64   // strings in one exact/ideal list
	MaxConstraintString  = 1024 // bytes per string
	MaxAdvancedSets      = 64   // advanced constraint sets
	MaxConstraintNames   = 128  // properties per constraint set
)

// numRange returns the closed range a numeric constraint allows
// ([-inf, +inf] when it has no exact/min/max). A NaN bound makes the
// range empty.
func (c Constraint) numRange() (lo, hi float64) {
	lo, hi = math.Inf(-1), math.Inf(1)
	if c.ExactNum != nil {
		lo, hi = *c.ExactNum, *c.ExactNum
	}
	if c.Min != nil && *c.Min > lo {
		lo = *c.Min
	}
	if c.Max != nil && *c.Max < hi {
		hi = *c.Max
	}
	if c.ExactNum != nil && math.IsNaN(*c.ExactNum) || c.Min != nil && math.IsNaN(*c.Min) || c.Max != nil && math.IsNaN(*c.Max) {
		return 1, 0
	}
	return lo, hi
}

// hasRequired reports whether c has a mandatory part (exact/min/max).
func (c Constraint) hasRequired() bool {
	return c.ExactNum != nil || c.Min != nil || c.Max != nil || c.ExactBool != nil || len(c.Exact) > 0
}

// idealNum returns the numeric ideal value.
func (c Constraint) idealNum() (float64, bool) {
	if c.IdealNum == nil || math.IsNaN(*c.IdealNum) || math.IsInf(*c.IdealNum, 0) {
		return 0, false
	}
	return *c.IdealNum, true
}

// numFitness is the spec's fitness distance for a numeric ideal.
func numFitness(actual, ideal float64) float64 {
	if actual == ideal {
		return 0
	}
	d := math.Max(math.Abs(actual), math.Abs(ideal))
	if d == 0 {
		return 0
	}
	return math.Abs(actual-ideal) / d
}

// strAllows reports whether value satisfies the exact list of c.
func (c Constraint) strAllows(v string) bool {
	return len(c.Exact) == 0 || slices.Contains(c.Exact, v)
}

// strFitness is 0 when c has no ideal list or v is in it, else 1.
func (c Constraint) strFitness(v string) float64 {
	if len(c.Ideal) == 0 || slices.Contains(c.Ideal, v) {
		return 0
	}
	return 1
}

// boolAllows checks an exact boolean.
func (c Constraint) boolAllows(v bool) bool { return c.ExactBool == nil || *c.ExactBool == v }

// boolFitness is 1 when c has an ideal boolean different from v.
func (c Constraint) boolFitness(v bool) float64 {
	if c.IdealBool != nil && *c.IdealBool != v {
		return 1
	}
	return 0
}

// asExact turns the bare (ideal) values of an advanced set into exact
// ones: in advanced sets every value is mandatory.
func asExact(cs ConstraintSet) ConstraintSet {
	out := make(ConstraintSet, len(cs))
	for k, c := range cs {
		if c.IdealNum != nil && c.ExactNum == nil {
			c.ExactNum = c.IdealNum
		}
		if c.IdealBool != nil && c.ExactBool == nil {
			c.ExactBool = c.IdealBool
		}
		if len(c.Ideal) > 0 && len(c.Exact) == 0 {
			c.Exact = c.Ideal
		}
		c.IdealNum, c.IdealBool, c.Ideal = nil, nil, nil
		out[k] = c
	}
	return out
}

// Empty reports whether no constraint is set.
func (c Constraints) Empty() bool { return len(c.Basic) == 0 && len(c.Advanced) == 0 }

// Num returns a pointer to v (constraint construction helper).
func Num(v float64) *float64 { return &v }

// Bool returns a pointer to v.
func Bool(v bool) *bool { return &v }

// overconstrained builds the error for a property.
func overconstrained(name string) *OverconstrainedError {
	return &OverconstrainedError{Constraint: name}
}
