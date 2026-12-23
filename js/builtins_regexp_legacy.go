package js

import "browser/js/regexp"

// Legacy RegExp static properties (RegExp.$1-$9, input/$_, lastMatch/$&,
// lastParen/$+, leftContext/$`, rightContext/$'), per the "legacy RegExp
// features" proposal that every browser engine implements. RegExpBuiltinExec
// records the last successful match of a regexp created by this realm's
// %RegExp% (not a subclass) and invalidates the statics after a match by
// any other regexp. Recording is lazy: only the input string and the match
// indices are kept; the accessors build the substrings when read.

// legacyNGroups is the number of index pairs recorded: the whole match and
// $1-$9.
const legacyNGroups = 10

type legacyRegExp struct {
	input   *jsString // input of the last match; nil before the first one
	inputV  *jsString // value assigned to RegExp.input, until the next match
	invalid bool      // a non-legacy regexp matched last: accessors throw
	n       int       // number of groups in the match, including group 0
	idx     [legacyNGroups][2]int32
	last    [2]int32 // indices of the last group ($+), when n > 1
}

// recordLegacyMatch implements UpdateLegacyRegExpStaticProperties (or
// InvalidateLegacyRegExpStaticProperties for a regexp without legacy
// features) after a successful match of r on s.
func (rt *Runtime) recordLegacyMatch(r *regexpObj, s *jsString, m *regexp.Match) {
	l := &rt.legacyRE
	l.inputV = nil
	if r.legacy != rt {
		l.invalid = true
		l.input = nil
		return
	}
	l.invalid = false
	l.input = s
	n := len(m.Indices)
	l.n = n
	for i := range l.idx {
		if i < n {
			l.idx[i] = [2]int32{int32(m.Indices[i][0]), int32(m.Indices[i][1])}
		} else {
			l.idx[i] = [2]int32{-1, -1}
		}
	}
	if n > 1 {
		p := m.Indices[n-1]
		l.last = [2]int32{int32(p[0]), int32(p[1])}
	}
}

func (l *legacyRegExp) sub(p [2]int32) Value {
	if l.input == nil || p[0] < 0 {
		return strVal(emptyString)
	}
	return strVal(l.input.Substring(int(p[0]), int(p[1])))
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
			l := &rt.legacyRE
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
		rt.legacyRE.inputV = s
		return Undefined, nil
	}
	lastMatch := getter(func(l *legacyRegExp) Value { return l.sub(l.idx[0]) })
	lastParen := getter(func(l *legacyRegExp) Value {
		if l.n <= 1 {
			return strVal(emptyString)
		}
		return l.sub(l.last)
	})
	leftContext := getter(func(l *legacyRegExp) Value {
		if l.input == nil {
			return strVal(emptyString)
		}
		return strVal(l.input.Substring(0, int(l.idx[0][0])))
	})
	rightContext := getter(func(l *legacyRegExp) Value {
		if l.input == nil {
			return strVal(emptyString)
		}
		return strVal(l.input.Substring(int(l.idx[0][1]), l.input.n))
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
		rt.defineGetter(ctor, "$"+string(rune('0'+i)), getter(func(l *legacyRegExp) Value { return l.sub(l.idx[i]) }))
	}
}
