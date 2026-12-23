package js

import "browser/js/regexp"

// Legacy RegExp static properties (RegExp.$1-$9, input/$_, lastMatch/$&,
// lastParen/$+, leftContext/$`, rightContext/$'), per the "legacy RegExp
// features" proposal that every browser engine implements. RegExpBuiltinExec
// records the last successful match of a regexp created by this realm's
// %RegExp% (not a subclass) and invalidates the statics after a match by
// any other regexp. Recording is lazy and allocation-free: the input string
// and the match record are kept; the accessors build substrings when read.

type legacyRegExp struct {
	input   *jsString     // input of the last match; nil before the first one
	m       *regexp.Match // the last match (&buf or nil)
	buf     regexp.Match
	inputV  *jsString // value assigned to RegExp.input, until the next match
	invalid bool      // a non-legacy regexp matched last: accessors throw
}

// recordLegacyMatch implements UpdateLegacyRegExpStaticProperties (or
// InvalidateLegacyRegExpStaticProperties for a regexp without legacy
// features) after a successful match of r on s.
func (rt *Runtime) recordLegacyMatch(r *regexpObj, s *jsString, m *regexp.Match) {
	l := rt.legacyRE
	if l == nil {
		l = &legacyRegExp{}
		rt.legacyRE = l
	}
	l.inputV = nil
	if r.legacy != rt {
		l.invalid = true
		l.input, l.m = nil, nil
		return
	}
	l.invalid = false
	// m may be a reused record: keep a copy
	l.buf.Indices = append(l.buf.Indices[:0], m.Indices...)
	l.input, l.m = s, &l.buf
}

// legacy returns the recorded statics (an empty record before the first
// match).
func (rt *Runtime) legacy() *legacyRegExp {
	if rt.legacyRE == nil {
		rt.legacyRE = &legacyRegExp{}
	}
	return rt.legacyRE
}

// group returns capture group i of the last match ("" if it did not
// participate or does not exist).
func (l *legacyRegExp) group(i int) Value {
	if l.m == nil || i >= len(l.m.Indices) || l.m.Indices[i][0] < 0 {
		return strVal(emptyString)
	}
	p := l.m.Indices[i]
	return strVal(l.input.Substring(p[0], p[1]))
}

func (rt *Runtime) initRegExpLegacy(ctor *Object) {
	checkThis := func(rt *Runtime, this Value) error {
		// the receiver must be %RegExp% itself (not a subclass)
		if this.kind != KindObject || this.obj() != rt.regexpCtor {
			return rt.typeError("RegExp legacy static accessor called on incompatible receiver")
		}
		return nil
	}
	getter := func(get func(l *legacyRegExp) Value) nativeFn {
		// GetLegacyRegExpStaticProperty
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if err := checkThis(rt, this); err != nil {
				return Undefined, err
			}
			l := rt.legacy()
			if l.invalid {
				return Undefined, rt.typeError("RegExp legacy static properties are unavailable after a match by a RegExp subclass")
			}
			return get(l), nil
		}
	}
	input := getter(func(l *legacyRegExp) Value {
		switch {
		case l.inputV != nil:
			return strVal(l.inputV)
		case l.input != nil:
			return strVal(l.input)
		}
		return strVal(emptyString)
	})
	setInput := func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		// SetLegacyRegExpStaticProperty: only [[RegExpInput]] changes
		if err := checkThis(rt, this); err != nil {
			return Undefined, err
		}
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		rt.legacy().inputV = s
		return Undefined, nil
	}
	lastMatch := getter(func(l *legacyRegExp) Value { return l.group(0) })
	lastParen := getter(func(l *legacyRegExp) Value {
		if l.m == nil || len(l.m.Indices) <= 1 {
			return strVal(emptyString)
		}
		return l.group(len(l.m.Indices) - 1)
	})
	leftContext := getter(func(l *legacyRegExp) Value {
		if l.m == nil {
			return strVal(emptyString)
		}
		return strVal(l.input.Substring(0, l.m.Indices[0][0]))
	})
	rightContext := getter(func(l *legacyRegExp) Value {
		if l.m == nil {
			return strVal(emptyString)
		}
		return strVal(l.input.Substring(l.m.Indices[0][1], l.input.n))
	})
	// an alias ($_, $&, ...) shares its long name's accessor functions,
	// whose names are valid NativeFunction syntax ("get lastMatch")
	ig, is := rt.newNativeFunc("get input", 0, input), rt.newNativeFunc("set input", 1, setInput)
	ctor.setOwnAccessor(wkey("input"), ig, is, pConfigurable)
	ctor.setOwnAccessor(wkey("$_"), ig, is, pConfigurable)
	for _, p := range []struct {
		names [2]string
		get   nativeFn
	}{
		{[2]string{"lastMatch", "$&"}, lastMatch},
		{[2]string{"lastParen", "$+"}, lastParen},
		{[2]string{"leftContext", "$`"}, leftContext},
		{[2]string{"rightContext", "$'"}, rightContext},
	} {
		g := rt.newNativeFunc("get "+p.names[0], 0, p.get)
		ctor.setOwnAccessor(wkey(p.names[0]), g, nil, pConfigurable)
		ctor.setOwnAccessor(wkey(p.names[1]), g, nil, pConfigurable)
	}
	for i := 1; i <= 9; i++ {
		i := i
		rt.defineGetter(ctor, "$"+string(rune('0'+i)), getter(func(l *legacyRegExp) Value { return l.group(i) }))
	}
}
