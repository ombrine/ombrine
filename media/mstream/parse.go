package mstream

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// Parsing of MediaTrackConstraints from JS values. The JS bindings wrap a
// js.Value in a Value; tests wrap decoded JSON. Only the members of the
// dictionaries are read (WebIDL dictionary conversion), never arbitrary
// keys, and every list is bounded (MaxConstraintStrings, MaxAdvancedSets),
// so a hostile page cannot make parsing expensive.

// ValueKind is the type of a JS value.
type ValueKind int

const (
	VUndefined ValueKind = iota
	VNull
	VBool
	VNumber
	VString
	VObject
	VArray
)

// Value is a read-only view of a JS value.
type Value interface {
	Kind() ValueKind
	Bool() bool            // ToBoolean
	Num() float64          // ToNumber (objects: NaN)
	Str() string           // ToString
	Get(name string) Value // object member (undefined when absent)
	Len() int              // array length
	Index(i int) Value
}

// ParseError is a constraint dictionary that WebIDL conversion rejects
// (a TypeError in JS).
type ParseError struct{ Msg string }

func (e *ParseError) Error() string { return e.Msg }

type propType int

const (
	pLong propType = iota
	pDouble
	pString
	pBool
	pEcho       // boolean or DOMString
	pBoolDouble // pan/tilt/zoom: boolean or ConstrainDouble
	pPoints     // pointsOfInterest: ignored
)

var propTypes = map[string]propType{
	"width": pLong, "height": pLong, "sampleRate": pLong, "sampleSize": pLong, "channelCount": pLong,
	"aspectRatio": pDouble, "frameRate": pDouble, "latency": pDouble,
	"exposureCompensation": pDouble, "exposureTime": pDouble, "colorTemperature": pDouble, "iso": pDouble,
	"brightness": pDouble, "contrast": pDouble, "saturation": pDouble, "sharpness": pDouble, "focusDistance": pDouble,
	"deviceId": pString, "groupId": pString, "facingMode": pString, "resizeMode": pString, "displaySurface": pString,
	"whiteBalanceMode": pString, "exposureMode": pString, "focusMode": pString,
	"autoGainControl": pBool, "noiseSuppression": pBool, "voiceIsolation": pBool, "suppressLocalAudioPlayback": pBool,
	"restrictOwnAudio": pBool, "torch": pBool,
	"echoCancellation": pEcho,
	"pan":              pBoolDouble, "tilt": pBoolDouble, "zoom": pBoolDouble,
	"pointsOfInterest": pPoints,
}

// ParseConstraints converts a MediaTrackConstraints value (or true, which
// means no constraints). ok is false for false/undefined/null ("not
// requested"). Legacy {mandatory, optional} dictionaries are accepted as
// Chromium still does.
func ParseConstraints(v Value) (c Constraints, ok bool, err error) {
	switch v.Kind() {
	case VUndefined, VNull:
		return c, false, nil
	case VObject, VArray:
	default:
		return c, v.Bool(), nil
	}
	if m, o := v.Get("mandatory"), v.Get("optional"); m.Kind() == VObject || o.Kind() == VArray {
		c, err = parseLegacy(m, o)
		return c, true, err
	}
	c.Basic, err = parseSet(v)
	if err != nil {
		return c, true, err
	}
	if a := v.Get("advanced"); a.Kind() != VUndefined {
		if a.Kind() != VArray {
			return c, true, &ParseError{"The provided value cannot be converted to a sequence."}
		}
		n := min(a.Len(), MaxAdvancedSets)
		for i := 0; i < n; i++ {
			s, err := parseSet(a.Index(i))
			if err != nil {
				return c, true, err
			}
			c.Advanced = append(c.Advanced, s)
		}
	}
	return c, true, nil
}

func parseSet(v Value) (ConstraintSet, error) {
	cs := ConstraintSet{}
	if v.Kind() == VUndefined || v.Kind() == VNull {
		return cs, nil
	}
	if v.Kind() != VObject && v.Kind() != VArray {
		return nil, &ParseError{"The provided value is not of type 'MediaTrackConstraintSet'."}
	}
	// WebIDL reads dictionary members in lexicographic order
	for _, name := range SupportedConstraints {
		m := v.Get(name)
		if m.Kind() == VUndefined {
			continue
		}
		c, err := parseConstraint(name, propTypes[name], m)
		if err != nil {
			return nil, err
		}
		cs[name] = c
	}
	return cs, nil
}

func toLong(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	f = math.Trunc(f)
	// ToInt32 wraps
	m := math.Mod(f, 4294967296)
	if m < 0 {
		m += 4294967296
	}
	if m >= 2147483648 {
		m -= 4294967296
	}
	return m
}

func parseNum(name string, t propType, v Value) (float64, error) {
	f := v.Num()
	if t == pLong {
		return toLong(f), nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, &ParseError{"Failed to read the '" + name + "' property from 'MediaTrackConstraintSet': The provided double value is non-finite."}
	}
	return f, nil
}

func parseStrings(v Value) []string {
	if v.Kind() == VArray {
		n := min(v.Len(), MaxConstraintStrings)
		out := make([]string, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, boundStr(v.Index(i).Str()))
		}
		return out
	}
	return []string{boundStr(v.Str())}
}

func boundStr(s string) string {
	if len(s) > MaxConstraintString {
		return s[:MaxConstraintString]
	}
	return s
}

func parseConstraint(name string, t propType, v Value) (Constraint, error) {
	var c Constraint
	isObj := v.Kind() == VObject
	switch t {
	case pLong, pDouble:
		if !isObj {
			f, err := parseNum(name, t, v)
			if err != nil {
				return c, err
			}
			c.IdealNum = &f
			return c, nil
		}
		for _, k := range []struct {
			key string
			dst **float64
		}{{"exact", &c.ExactNum}, {"ideal", &c.IdealNum}, {"max", &c.Max}, {"min", &c.Min}} {
			m := v.Get(k.key)
			if m.Kind() == VUndefined {
				continue
			}
			f, err := parseNum(name, t, m)
			if err != nil {
				return c, err
			}
			*k.dst = &f
		}
	case pString:
		if !isObj {
			c.Ideal = parseStrings(v)
			return c, nil
		}
		if m := v.Get("exact"); m.Kind() != VUndefined {
			c.Exact = parseStrings(m)
			if len(c.Exact) == 0 {
				c.Exact = nil
			}
		}
		if m := v.Get("ideal"); m.Kind() != VUndefined {
			c.Ideal = parseStrings(m)
		}
	case pBool:
		if !isObj {
			b := v.Bool()
			c.IdealBool = &b
			return c, nil
		}
		if m := v.Get("exact"); m.Kind() != VUndefined {
			b := m.Bool()
			c.ExactBool = &b
		}
		if m := v.Get("ideal"); m.Kind() != VUndefined {
			b := m.Bool()
			c.IdealBool = &b
		}
	case pEcho:
		set := func(m Value, b **bool, s *[]string) {
			if m.Kind() == VBool {
				x := m.Bool()
				*b = &x
			} else {
				*s = []string{boundStr(m.Str())}
			}
		}
		if !isObj {
			set(v, &c.IdealBool, &c.Ideal)
			return c, nil
		}
		if m := v.Get("exact"); m.Kind() != VUndefined {
			set(m, &c.ExactBool, &c.Exact)
		}
		if m := v.Get("ideal"); m.Kind() != VUndefined {
			set(m, &c.IdealBool, &c.Ideal)
		}
	case pBoolDouble:
		if v.Kind() == VBool {
			b := v.Bool()
			c.IdealBool = &b
			return c, nil
		}
		if !isObj {
			f, err := parseNum(name, pDouble, v)
			if err != nil {
				return c, err
			}
			c.IdealNum = &f
			return c, nil
		}
		for _, k := range []struct {
			key string
			dst **float64
		}{{"exact", &c.ExactNum}, {"ideal", &c.IdealNum}, {"max", &c.Max}, {"min", &c.Min}} {
			if m := v.Get(k.key); m.Kind() != VUndefined {
				f, err := parseNum(name, pDouble, m)
				if err != nil {
					return c, err
				}
				*k.dst = &f
			}
		}
	case pPoints:
	}
	return c, nil
}

// legacy constraint names (Chromium's MediaConstraints "old style").
var legacyNum = map[string]struct {
	name string
	max  bool
}{
	"minWidth": {"width", false}, "maxWidth": {"width", true},
	"minHeight": {"height", false}, "maxHeight": {"height", true},
	"minAspectRatio": {"aspectRatio", false}, "maxAspectRatio": {"aspectRatio", true},
	"minFrameRate": {"frameRate", false}, "maxFrameRate": {"frameRate", true},
}

var legacyBool = map[string]string{
	"echoCancellation": "echoCancellation", "googEchoCancellation": "echoCancellation",
	"googAutoGainControl": "autoGainControl", "googNoiseSuppression": "noiseSuppression",
}

var legacyNames = func() []string {
	var out []string
	for k := range legacyNum {
		out = append(out, k)
	}
	for k := range legacyBool {
		out = append(out, k)
	}
	out = append(out, "sourceId", "chromeMediaSourceId")
	sort.Strings(out)
	return out
}()

func legacyValue(cs ConstraintSet, key string, v Value, exact bool) {
	if l, ok := legacyNum[key]; ok {
		f := v.Num()
		if v.Kind() == VString {
			f, _ = strconv.ParseFloat(strings.TrimSpace(v.Str()), 64)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return
		}
		c := cs[l.name]
		if !exact {
			// optional values are tried as exact advanced sets
			c.ExactNum = nil
		}
		if l.max {
			c.Max = &f
		} else {
			c.Min = &f
		}
		cs[l.name] = c
		return
	}
	if n, ok := legacyBool[key]; ok && exact {
		b := v.Bool()
		if v.Kind() == VString {
			b = v.Str() == "true"
		}
		c := cs[n]
		c.ExactBool = &b
		cs[n] = c
		return
	}
	if key == "sourceId" || key == "chromeMediaSourceId" {
		c := cs["deviceId"]
		c.Exact = []string{boundStr(v.Str())}
		cs["deviceId"] = c
	}
}

func parseLegacy(m, o Value) (Constraints, error) {
	var c Constraints
	c.Basic = ConstraintSet{}
	if m.Kind() == VObject {
		for _, k := range legacyNames {
			if v := m.Get(k); v.Kind() != VUndefined {
				legacyValue(c.Basic, k, v, true)
			}
		}
	}
	if o.Kind() == VArray {
		n := min(o.Len(), MaxAdvancedSets)
		for i := 0; i < n; i++ {
			e := o.Index(i)
			if e.Kind() != VObject {
				continue
			}
			cs := ConstraintSet{}
			for _, k := range legacyNames {
				if v := e.Get(k); v.Kind() != VUndefined {
					legacyValue(cs, k, v, false)
				}
			}
			if len(cs) > 0 {
				c.Advanced = append(c.Advanced, cs)
			}
		}
	}
	return c, nil
}

// Names returns the properties of cs in alphabetical order (the order
// getConstraints() reports them in).
func (cs ConstraintSet) Names() []string {
	out := make([]string, 0, len(cs))
	for k := range cs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
