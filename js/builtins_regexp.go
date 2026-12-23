package js

import (
	"strings"
	"unsafe"

	"browser/js/internal/wtf8"
	"browser/js/regexp"
)

type regexpObj struct {
	re     *regexp.Regexp
	source *jsString
	flags  string
	// legacy is the Runtime whose %RegExp% created this object directly
	// (literal, RegExp(...), new RegExp(...)), nil for subclass instances:
	// [[Realm]] + [[LegacyFeaturesEnabled]] of the legacy RegExp features.
	legacy *Runtime
}

// regexpBytesPerUnit estimates the memory used while compiling a pattern,
// per code unit of its source.
const regexpBytesPerUnit = 1024

func (rt *Runtime) compileRegexp(pattern *jsString, flags string) (*regexp.Regexp, error) {
	fl, err := regexp.ParseFlags(flags)
	if err != nil {
		return nil, rt.newError(SyntaxErrorKind, "Invalid regular expression flags '%s'", flags)
	}
	// A compiled pattern is far larger than its source (several hundred
	// bytes of syntax tree and program per atom); account for big ones.
	if n := pattern.Len(); n > 1<<12 && n <= regexp.MaxPatternLength {
		if err := rt.chargeMem(n * regexpBytesPerUnit); err != nil {
			return nil, err
		}
	}
	re, err := regexp.Compile(pattern.units(), fl)
	if err != nil {
		return nil, rt.newError(SyntaxErrorKind, "%s", err.Error())
	}
	re.SetStepLimit(int64(rt.regexpStepLimit))
	re.SetInterrupt(func() bool { return rt.interruptFlag.Load() == flagInterrupt })
	return re, nil
}

// SetRegExpStepLimit bounds the backtracking work of a single regexp
// match (default 50M steps); exceeding it throws a RangeError.
func (rt *Runtime) SetRegExpStepLimit(n int) { rt.regexpStepLimit = n }

func (rt *Runtime) newRegExpObject(proto *Object, re *regexp.Regexp, source *jsString, flags string) *Object {
	rt.alloc(allocObject)
	o := &Object{shape: rt.emptyShape, proto: proto, class: classRegExp, internal: &regexpObj{re: re, source: source, flags: flags}}
	o.addSlot(wkey("lastIndex"), pWritable, Int(0))
	return o
}

func (rt *Runtime) regexpFromSite(site *regexpSite) (Value, error) {
	var re *regexp.Regexp
	src := newFlatString(site.pattern)
	if site.compiled != nil {
		re = site.compiled.(*regexp.Regexp)
		re.SetStepLimit(int64(rt.regexpStepLimit))
		if !site.armed {
			re.SetInterrupt(func() bool { return rt.interruptFlag.Load() == flagInterrupt })
			site.armed = true
		}
	} else {
		var err error
		re, err = rt.compileRegexp(src, site.flags)
		if err != nil {
			return Undefined, err
		}
		site.compiled = re
	}
	o := rt.newRegExpObject(rt.regexpProto, re, src, site.flags)
	o.internal.(*regexpObj).legacy = rt
	return o.Value(), nil
}

// regexpCreate implements RegExpCreate(P, F).
func (rt *Runtime) regexpCreate(p, f Value) (*Object, error) {
	o, err := rt.regexpInitialize(rt.regexpProto, p, f)
	if o != nil {
		o.internal.(*regexpObj).legacy = rt
	}
	return o, err
}

func (rt *Runtime) regexpInitialize(proto *Object, p, f Value) (*Object, error) {
	src := emptyString
	if p.kind != KindUndefined {
		var err error
		src, err = rt.toString(p)
		if err != nil {
			return nil, err
		}
	}
	flags := ""
	if f.kind != KindUndefined {
		fs, err := rt.toString(f)
		if err != nil {
			return nil, err
		}
		flags = fs.GoString()
	}
	re, err := rt.compileRegexp(src, flags)
	if err != nil {
		return nil, err
	}
	return rt.newRegExpObject(proto, re, src, flags), nil
}

func thisRegexp(v Value) *regexpObj {
	if v.kind == KindObject && v.obj().class == classRegExp {
		r, _ := v.obj().internal.(*regexpObj)
		return r
	}
	return nil
}

func (rt *Runtime) getLastIndex(o *Object) (int64, error) {
	if o.ex == nil {
		if s := o.shape.lookup(wkey("lastIndex")); s == 0 && o.slots[0].kind == KindNumber {
			f := o.slots[0].num
			if f >= 0 && f < 1<<53 && f == float64(int64(f)) {
				return int64(f), nil
			}
		}
	}
	v, err := o.getV(rt, wkey("lastIndex"))
	if err != nil {
		return 0, err
	}
	return rt.toLength(v)
}

func (rt *Runtime) setLastIndex(o *Object, i int64) error {
	if o.ex == nil && o.shape.lookup(wkey("lastIndex")) == 0 && o.shape.props[0].flags&pWritable != 0 {
		o.slots[0] = Number(float64(i))
		return nil
	}
	return rt.setProp(o, wkey("lastIndex"), Number(float64(i)))
}

func (rt *Runtime) regexpError(err error) error {
	switch err {
	case regexp.ErrInterrupted:
		if e := rt.checkInterrupt(); e != nil {
			return e
		}
		return rt.rangeError("Regular expression execution interrupted")
	case regexp.ErrStepLimit, regexp.ErrBacktrackLimit:
		return rt.rangeError("Maximum regular expression backtracking limit exceeded")
	}
	return rt.rangeError("%s", err.Error())
}

// regexpBuiltinExec implements RegExpBuiltinExec; returns Null on failure.
func (rt *Runtime) regexpBuiltinExec(o *Object, r *regexpObj, s *jsString) (Value, error) {
	m, idx, err := rt.regexpMatch(o, r, s)
	if err != nil || m == nil {
		return Null, err
	}
	return rt.buildMatchArray(r, s, m, idx), nil
}

// regexpMatch runs the matcher honoring lastIndex/global/sticky.
func (rt *Runtime) regexpMatch(o *Object, r *regexpObj, s *jsString) (*regexp.Match, int, error) {
	li, err := rt.getLastIndex(o)
	if err != nil {
		return nil, 0, err
	}
	fl := r.re.Flags()
	global, sticky := fl.Global, fl.Sticky
	if !global && !sticky {
		li = 0
	}
	if li > int64(s.n) {
		if global || sticky {
			if err := rt.setLastIndex(o, 0); err != nil {
				return nil, 0, err
			}
		}
		return nil, 0, nil
	}
	m, err := r.re.ExecErr(s.units(), int(li))
	if err != nil {
		return nil, 0, rt.regexpError(err)
	}
	if m == nil {
		if global || sticky {
			if err := rt.setLastIndex(o, 0); err != nil {
				return nil, 0, err
			}
		}
		return nil, 0, nil
	}
	if global || sticky {
		if err := rt.setLastIndex(o, int64(m.Indices[0][1])); err != nil {
			return nil, 0, err
		}
	}
	rt.recordLegacyMatch(r, s, m)
	return m, m.Indices[0][0], nil
}

func (rt *Runtime) buildMatchArray(r *regexpObj, s *jsString, m *regexp.Match, idx int) Value {
	n := len(m.Indices)
	elems := make([]Value, n)
	for i, p := range m.Indices {
		if p[0] < 0 {
			elems[i] = Undefined
		} else {
			elems[i] = strVal(s.Substring(p[0], p[1]))
		}
	}
	a := rt.newArrayFromSlice(elems)
	a.addSlot(wkey("index"), pDefault, Int(idx))
	a.addSlot(wkey("input"), pDefault, strVal(s))
	groups := Undefined
	names := r.re.NamedGroups()
	if len(names) > 0 {
		g := rt.newObjectProto(nil)
		for _, name := range names {
			gi := m.Names[name]
			v := Undefined
			if gi >= 0 && gi < n {
				v = elems[gi]
			}
			g.setOwn(PropertyKey{name: wtf8.FromGo(name)}, v, pDefault)
		}
		groups = g.Value()
	}
	a.addSlot(wkey("groups"), pDefault, groups)
	if r.re.Flags().HasIndices {
		ind := make([]Value, n)
		for i, p := range m.Indices {
			if p[0] < 0 {
				ind[i] = Undefined
			} else {
				ind[i] = rt.NewArray(Int(p[0]), Int(p[1])).Value()
			}
		}
		ia := rt.newArrayFromSlice(ind)
		ig := Undefined
		if len(names) > 0 {
			g := rt.newObjectProto(nil)
			for _, name := range names {
				gi := m.Names[name]
				v := Undefined
				if gi >= 0 && gi < n {
					v = ind[gi]
				}
				g.setOwn(PropertyKey{name: wtf8.FromGo(name)}, v, pDefault)
			}
			ig = g.Value()
		}
		ia.addSlot(wkey("groups"), pDefault, ig)
		a.addSlot(wkey("indices"), pDefault, ia.Value())
	}
	return a.Value()
}

// regexpExec implements RegExpExec (calls user exec if overridden).
func (rt *Runtime) regexpExec(o *Object, s *jsString) (Value, error) {
	exec, err := o.getV(rt, wkey("exec"))
	if err != nil {
		return Undefined, err
	}
	if exec.IsCallable() {
		if exec.obj() == rt.regexpExecFn {
			if r := thisRegexp(o.Value()); r != nil {
				return rt.regexpBuiltinExec(o, r, s)
			}
		}
		res, err := rt.call(exec.obj(), o.Value(), []Value{strVal(s)})
		if err != nil {
			return Undefined, err
		}
		if res.kind != KindObject && res.kind != KindNull {
			return Undefined, rt.typeError("object null or function expected from exec")
		}
		return res, nil
	}
	r := thisRegexp(o.Value())
	if r == nil {
		return Undefined, rt.typeError("RegExp exec method called on incompatible receiver")
	}
	return rt.regexpBuiltinExec(o, r, s)
}

// pristineRegexp reports whether o uses the builtin exec and flags.
func (rt *Runtime) pristineRegexp(o *Object) *regexpObj {
	r := thisRegexp(o.Value())
	if r == nil || o.proto != rt.regexpProto || o.shape.lookup(wkey("exec")) >= 0 || o.shape.lookup(wkey("flags")) >= 0 {
		return nil
	}
	rp := rt.regexpProto
	if rt.regexpProtoVersion != rp.shape.version || rt.regexpProtoShape != rp.shape {
		return nil
	}
	// exec is a writable data property: assigning it keeps the shape
	if e := rp.slots[rt.regexpExecSlot]; e.kind != KindObject || e.obj() != rt.regexpExecFn {
		return nil
	}
	return r
}

func advanceIndex(s *jsString, i int64, unicode bool) int64 {
	if !unicode || i+1 >= int64(s.n) {
		return i + 1
	}
	_, size := s.CodePointAt(int(i))
	return i + int64(size)
}

func (rt *Runtime) regexpFlagsString(o *Object) (string, error) {
	fv, err := o.getV(rt, wkey("flags"))
	if err != nil {
		return "", err
	}
	fs, err := rt.toString(fv)
	if err != nil {
		return "", err
	}
	return fs.GoString(), nil
}

func (rt *Runtime) initRegExp() {
	rp := rt.regexpProto
	ctor := rt.newNativeCtor("RegExp", 2, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		pattern, flags := arg(args, 0), arg(args, 1)
		patIsRe, err := isRegExp(rt, pattern)
		if err != nil {
			return Undefined, err
		}
		if nt == nil {
			nt = rt.regexpCtor
			if patIsRe && flags.kind == KindUndefined {
				c, err := pattern.obj().getV(rt, wkey("constructor"))
				if err != nil {
					return Undefined, err
				}
				if c.kind == KindObject && c.obj() == nt {
					return pattern, nil
				}
			}
		}
		var p, f Value
		if r := thisRegexp(pattern); r != nil {
			p = strVal(r.source)
			if flags.kind == KindUndefined {
				f = strVal(newFlatString(r.flags))
			} else {
				f = flags
			}
		} else if patIsRe {
			p, err = pattern.obj().getV(rt, wkey("source"))
			if err != nil {
				return Undefined, err
			}
			if flags.kind == KindUndefined {
				f, err = pattern.obj().getV(rt, wkey("flags"))
				if err != nil {
					return Undefined, err
				}
			} else {
				f = flags
			}
		} else {
			p, f = pattern, flags
		}
		proto, err := rt.getPrototypeFromCtor(nt, rt.regexpProto)
		if err != nil {
			return Undefined, err
		}
		o, err := rt.regexpInitialize(proto, p, f)
		if err != nil {
			return Undefined, err
		}
		if nt == rt.regexpCtor {
			o.internal.(*regexpObj).legacy = rt
		}
		return o.Value(), nil
	}, rp)
	rt.regexpCtor = ctor
	rt.setGlobal("RegExp", ctor.Value())
	rt.initRegExpLegacy(ctor)
	rt.defineMethod(ctor, "escape", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		if v.kind != KindString {
			return Undefined, rt.typeError("RegExp.escape requires a string")
		}
		return strVal(regexpEscape(v.str())), nil
	})
	rt.defineGetterSym(ctor, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})

	rt.regexpExecFn = rt.defineMethod(rp, "exec", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		r := thisRegexp(this)
		if r == nil {
			return Undefined, rt.typeError("RegExp.prototype.exec called on incompatible receiver %s", rt.describeValue(this))
		}
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		return rt.regexpBuiltinExec(this.obj(), r, s)
	})
	rt.defineMethod(rp, "test", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype.test called on incompatible receiver")
		}
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		o := this.obj()
		if r := rt.pristineRegexp(o); r != nil {
			m, _, err := rt.regexpMatch(o, r, s)
			return Bool(m != nil), err
		}
		res, err := rt.regexpExec(o, s)
		if err != nil {
			return Undefined, err
		}
		return Bool(res.kind != KindNull), nil
	})
	rt.defineMethod(rp, "toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype.toString called on incompatible receiver")
		}
		sv, err := this.obj().getV(rt, wkey("source"))
		if err != nil {
			return Undefined, err
		}
		src, err := rt.toString(sv)
		if err != nil {
			return Undefined, err
		}
		fv, err := this.obj().getV(rt, wkey("flags"))
		if err != nil {
			return Undefined, err
		}
		fl, err := rt.toString(fv)
		if err != nil {
			return Undefined, err
		}
		b := newStringBuilder()
		b.appendUnit('/')
		b.appendStr(src)
		b.appendUnit('/')
		b.appendStr(fl)
		return strVal(b.String()), nil
	})
	rt.defineMethod(rp, "compile", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		r := thisRegexp(this)
		if r == nil {
			return Undefined, rt.typeError("RegExp.prototype.compile called on incompatible receiver")
		}
		if r.legacy != rt {
			return Undefined, rt.typeError("RegExp.prototype.compile called on a RegExp subclass instance or a RegExp of another realm")
		}
		p, f := arg(args, 0), arg(args, 1)
		if pr := thisRegexp(p); pr != nil {
			if f.kind != KindUndefined {
				return Undefined, rt.typeError("Cannot supply flags when constructing one RegExp from another")
			}
			p, f = strVal(pr.source), strVal(newFlatString(pr.flags))
		}
		no, err := rt.regexpInitialize(rt.regexpProto, p, f)
		if err != nil {
			return Undefined, err
		}
		*r = *no.internal.(*regexpObj)
		r.legacy = rt
		return this, rt.setLastIndex(this.obj(), 0)
	})
	flagGetter := func(name string, ch byte) {
		rt.defineGetter(rp, name, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			r := thisRegexp(this)
			if r == nil {
				if this.kind == KindObject && this.obj() == rt.regexpProto {
					return Undefined, nil
				}
				return Undefined, rt.typeError("RegExp.prototype.%s getter called on non-RegExp", name)
			}
			return Bool(strings.IndexByte(r.flags, ch) >= 0), nil
		})
	}
	flagGetter("dotAll", 's')
	flagGetter("global", 'g')
	flagGetter("hasIndices", 'd')
	flagGetter("ignoreCase", 'i')
	flagGetter("multiline", 'm')
	flagGetter("sticky", 'y')
	flagGetter("unicode", 'u')
	flagGetter("unicodeSets", 'v')
	rt.defineGetter(rp, "flags", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype.flags getter called on non-object")
		}
		var b strings.Builder
		for _, p := range []struct {
			name string
			ch   byte
		}{{"hasIndices", 'd'}, {"global", 'g'}, {"ignoreCase", 'i'}, {"multiline", 'm'}, {"dotAll", 's'}, {"unicode", 'u'}, {"unicodeSets", 'v'}, {"sticky", 'y'}} {
			v, err := this.obj().getV(rt, wkey(p.name))
			if err != nil {
				return Undefined, err
			}
			if toBoolean(v) {
				b.WriteByte(p.ch)
			}
		}
		return strVal(newFlatString(b.String())), nil
	})
	rt.defineGetter(rp, "source", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		r := thisRegexp(this)
		if r == nil {
			if this.kind == KindObject && this.obj() == rt.regexpProto {
				return strVal(newFlatString("(?:)")), nil
			}
			return Undefined, rt.typeError("RegExp.prototype.source getter called on non-RegExp")
		}
		return strVal(escapeRegExpSource(r.source)), nil
	})

	// Symbol.match
	rt.defineMethodSym(rp, SymMatch, "[Symbol.match]", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype[Symbol.match] called on non-object")
		}
		o := this.obj()
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		flags, err := rt.regexpFlagsString(o)
		if err != nil {
			return Undefined, err
		}
		if !strings.Contains(flags, "g") {
			return rt.regexpExec(o, s)
		}
		fullUnicode := strings.ContainsAny(flags, "uv")
		if err := rt.setLastIndex(o, 0); err != nil {
			return Undefined, err
		}
		var out []Value
		pr := rt.pristineRegexp(o)
		for {
			var matchStr *jsString
			if pr != nil {
				m, _, err := rt.regexpMatch(o, pr, s)
				if err != nil {
					return Undefined, err
				}
				if m == nil {
					break
				}
				matchStr = s.Substring(m.Indices[0][0], m.Indices[0][1])
			} else {
				res, err := rt.regexpExec(o, s)
				if err != nil {
					return Undefined, err
				}
				if res.kind == KindNull {
					break
				}
				mv, err := res.obj().getV(rt, idxKey(0))
				if err != nil {
					return Undefined, err
				}
				matchStr, err = rt.toString(mv)
				if err != nil {
					return Undefined, err
				}
			}
			out = append(out, strVal(matchStr))
			if matchStr.n == 0 {
				li, err := rt.getLastIndex(o)
				if err != nil {
					return Undefined, err
				}
				if err := rt.setLastIndex(o, advanceIndex(s, li, fullUnicode)); err != nil {
					return Undefined, err
				}
			}
			if len(out)&0xfff == 0 {
				if err := rt.checkInterrupt(); err != nil {
					return Undefined, err
				}
			}
		}
		if out == nil {
			return Null, nil
		}
		return rt.newArrayFromSlice(out).Value(), nil
	})
	// Symbol.matchAll
	rt.defineNativeIterNext(rt.regexpStringIteratorProto, "RegExp String Iterator")
	rt.defineMethodSym(rp, SymMatchAll, "[Symbol.matchAll]", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype[Symbol.matchAll] called on non-object")
		}
		o := this.obj()
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		c, err := rt.speciesConstructor(o, rt.regexpCtor)
		if err != nil {
			return Undefined, err
		}
		flags, err := rt.regexpFlagsString(o)
		if err != nil {
			return Undefined, err
		}
		mv, err := rt.construct(c, []Value{o.Value(), strVal(newStringFromGo(flags))}, nil)
		if err != nil {
			return Undefined, err
		}
		matcher := mv.obj()
		li, err := rt.getLastIndex(o)
		if err != nil {
			return Undefined, err
		}
		if err := rt.setLastIndex(matcher, li); err != nil {
			return Undefined, err
		}
		global := strings.Contains(flags, "g")
		fullUnicode := strings.ContainsAny(flags, "uv")
		done := false
		return rt.newNativeIterator(rt.regexpStringIteratorProto, func() (Value, bool, error) {
			if done {
				return Undefined, true, nil
			}
			res, err := rt.regexpExec(matcher, s)
			if err != nil {
				return Undefined, true, err
			}
			if res.kind == KindNull {
				done = true
				return Undefined, true, nil
			}
			if !global {
				done = true
				return res, false, nil
			}
			m0, err := res.obj().getV(rt, idxKey(0))
			if err != nil {
				return Undefined, true, err
			}
			ms, err := rt.toString(m0)
			if err != nil {
				return Undefined, true, err
			}
			if ms.n == 0 {
				li, err := rt.getLastIndex(matcher)
				if err != nil {
					return Undefined, true, err
				}
				if err := rt.setLastIndex(matcher, advanceIndex(s, li, fullUnicode)); err != nil {
					return Undefined, true, err
				}
			}
			return res, false, nil
		}).Value(), nil
	})
	// Symbol.search
	rt.defineMethodSym(rp, SymSearch, "[Symbol.search]", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype[Symbol.search] called on non-object")
		}
		o := this.obj()
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		prev, err := o.getV(rt, wkey("lastIndex"))
		if err != nil {
			return Undefined, err
		}
		if !sameValue(prev, Int(0)) {
			if err := rt.setProp(o, wkey("lastIndex"), Int(0)); err != nil {
				return Undefined, err
			}
		}
		res, err := rt.regexpExec(o, s)
		if err != nil {
			return Undefined, err
		}
		cur, err := o.getV(rt, wkey("lastIndex"))
		if err != nil {
			return Undefined, err
		}
		if !sameValue(cur, prev) {
			if err := rt.setProp(o, wkey("lastIndex"), prev); err != nil {
				return Undefined, err
			}
		}
		if res.kind == KindNull {
			return Int(-1), nil
		}
		return res.obj().getV(rt, wkey("index"))
	})
	// Symbol.replace
	rt.defineMethodSym(rp, SymReplace, "[Symbol.replace]", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype[Symbol.replace] called on non-object")
		}
		return rt.regexpReplace(this.obj(), arg(args, 0), arg(args, 1))
	})
	// Symbol.split
	rt.defineMethodSym(rp, SymSplit, "[Symbol.split]", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("RegExp.prototype[Symbol.split] called on non-object")
		}
		return rt.regexpSplit(this.obj(), arg(args, 0), arg(args, 1))
	})
	rt.regexpProtoShape = rp.shape
	rt.regexpProtoVersion = rp.shape.version
	rt.regexpExecSlot = rp.shape.lookup(wkey("exec"))
}

func escapeRegExpSource(s *jsString) *jsString {
	if s.n == 0 {
		return newFlatString("(?:)")
	}
	f := s.flat()
	if !strings.ContainsAny(f, "/\n\r\u2028\u2029") {
		return s
	}
	b := newStringBuilder()
	inClass := false
	for i := 0; i < s.n; i++ {
		c := s.At(i)
		switch {
		case c == '\\':
			b.appendUnit(c)
			if i+1 < s.n {
				i++
				b.appendUnit(s.At(i))
			}
			continue
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			b.appendASCII("\\/")
			continue
		case c == '\n':
			b.appendASCII("\\n")
			continue
		case c == '\r':
			b.appendASCII("\\r")
			continue
		case c == 0x2028:
			b.appendASCII("\\u2028")
			continue
		case c == 0x2029:
			b.appendASCII("\\u2029")
			continue
		}
		b.appendUnit(c)
	}
	return b.String()
}

func (rt *Runtime) regexpReplace(o *Object, sv, rv Value) (Value, error) {
	s, err := rt.toString(sv)
	if err != nil {
		return Undefined, err
	}
	fnRepl := rv.IsCallable()
	var replStr *jsString
	if !fnRepl {
		replStr, err = rt.toString(rv)
		if err != nil {
			return Undefined, err
		}
	}
	flags, err := rt.regexpFlagsString(o)
	if err != nil {
		return Undefined, err
	}
	global := strings.Contains(flags, "g")
	fullUnicode := strings.ContainsAny(flags, "uv")
	if global {
		if err := rt.setLastIndex(o, 0); err != nil {
			return Undefined, err
		}
	}
	type result struct {
		matched  *jsString
		pos      int
		captures []Value
		groups   Value
	}
	var results []result
	pr := rt.pristineRegexp(o)
	for {
		if pr != nil {
			m, idx, err := rt.regexpMatch(o, pr, s)
			if err != nil {
				return Undefined, err
			}
			if m == nil {
				break
			}
			res := result{matched: s.Substring(m.Indices[0][0], m.Indices[0][1]), pos: idx, groups: Undefined}
			for _, p := range m.Indices[1:] {
				if p[0] < 0 {
					res.captures = append(res.captures, Undefined)
				} else {
					res.captures = append(res.captures, strVal(s.Substring(p[0], p[1])))
				}
			}
			if names := pr.re.NamedGroups(); len(names) > 0 {
				g := rt.newObjectProto(nil)
				for _, name := range names {
					gi := m.Names[name]
					v := Undefined
					if gi > 0 && gi <= len(res.captures) {
						v = res.captures[gi-1]
					}
					g.setOwn(PropertyKey{name: wtf8.FromGo(name)}, v, pDefault)
				}
				res.groups = g.Value()
			}
			results = append(results, res)
			if len(results)&0xfff == 0 {
				if err := rt.chargeMem(0x1000 * (int(unsafe.Sizeof(res)) + 64 + 32*len(res.captures))); err != nil {
					return Undefined, err
				}
			}
			if !global {
				break
			}
			if res.matched.n == 0 {
				li, err := rt.getLastIndex(o)
				if err != nil {
					return Undefined, err
				}
				if err := rt.setLastIndex(o, advanceIndex(s, li, fullUnicode)); err != nil {
					return Undefined, err
				}
			}
		} else {
			rv, err := rt.regexpExec(o, s)
			if err != nil {
				return Undefined, err
			}
			if rv.kind == KindNull {
				break
			}
			ro := rv.obj()
			nc, err := rt.lengthOf(ro)
			if err != nil {
				return Undefined, err
			}
			if nc > 1<<16 {
				nc = 1 << 16
			}
			m0, err := ro.getV(rt, idxKey(0))
			if err != nil {
				return Undefined, err
			}
			matched, err := rt.toString(m0)
			if err != nil {
				return Undefined, err
			}
			res := result{matched: matched}
			pv, err := ro.getV(rt, wkey("index"))
			if err != nil {
				return Undefined, err
			}
			pf, err := rt.toIntegerOrInfinity(pv)
			if err != nil {
				return Undefined, err
			}
			res.pos = int(max(min(pf, float64(s.n)), 0))
			for i := int64(1); i < nc; i++ {
				c, err := ro.getV(rt, idxKey(uint32(i)))
				if err != nil {
					return Undefined, err
				}
				if c.kind != KindUndefined {
					cs, err := rt.toString(c)
					if err != nil {
						return Undefined, err
					}
					c = strVal(cs)
				}
				res.captures = append(res.captures, c)
			}
			res.groups, err = ro.getV(rt, wkey("groups"))
			if err != nil {
				return Undefined, err
			}
			results = append(results, res)
			if len(results)&0xfff == 0 {
				if err := rt.chargeMem(0x1000 * (int(unsafe.Sizeof(res)) + 64 + 32*len(res.captures))); err != nil {
					return Undefined, err
				}
			}
			if !global {
				break
			}
			if matched.n == 0 {
				li, err := rt.getLastIndex(o)
				if err != nil {
					return Undefined, err
				}
				if err := rt.setLastIndex(o, advanceIndex(s, li, fullUnicode)); err != nil {
					return Undefined, err
				}
			}
		}
		if len(results)&0xfff == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
		}
	}
	b := newStringBuilder()
	next := 0
	for _, r := range results {
		var repl *jsString
		if fnRepl {
			cargs := []Value{strVal(r.matched)}
			cargs = append(cargs, r.captures...)
			cargs = append(cargs, Int(r.pos), strVal(s))
			if r.groups.kind != KindUndefined {
				cargs = append(cargs, r.groups)
			}
			v, err := rt.call(rv.obj(), Undefined, cargs)
			if err != nil {
				return Undefined, err
			}
			repl, err = rt.toString(v)
			if err != nil {
				return Undefined, err
			}
		} else {
			g := r.groups
			if g.kind != KindUndefined {
				if _, err := rt.ToObject(g); err != nil {
					return Undefined, err
				}
			}
			repl, err = rt.getSubstitution(r.matched, s, r.pos, r.captures, g, replStr)
			if err != nil {
				return Undefined, err
			}
		}
		if r.pos >= next {
			b.appendStr(s.Substring(next, r.pos))
			b.appendStr(repl)
			next = r.pos + r.matched.n
		}
		if b.len() > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		if err := rt.chargeBuilder(b); err != nil {
			return Undefined, err
		}
	}
	if next < s.n {
		b.appendStr(s.Substring(next, s.n))
	}
	return strVal(b.String()), nil
}

func (rt *Runtime) regexpSplit(o *Object, sv, limv Value) (Value, error) {
	s, err := rt.toString(sv)
	if err != nil {
		return Undefined, err
	}
	c, err := rt.speciesConstructor(o, rt.regexpCtor)
	if err != nil {
		return Undefined, err
	}
	flags, err := rt.regexpFlagsString(o)
	if err != nil {
		return Undefined, err
	}
	unicode := strings.ContainsAny(flags, "uv")
	newFlags := flags
	if !strings.Contains(flags, "y") {
		newFlags += "y"
	}
	spv, err := rt.construct(c, []Value{o.Value(), strVal(newStringFromGo(newFlags))}, nil)
	if err != nil {
		return Undefined, err
	}
	splitter := spv.obj()
	lim := uint32(0xFFFFFFFF)
	if limv.kind != KindUndefined {
		lim, err = rt.toUint32(limv)
		if err != nil {
			return Undefined, err
		}
	}
	var out []Value
	if lim == 0 {
		return rt.NewArray().Value(), nil
	}
	size := s.n
	if size == 0 {
		z, err := rt.regexpExec(splitter, s)
		if err != nil {
			return Undefined, err
		}
		if z.kind != KindNull {
			return rt.NewArray().Value(), nil
		}
		return rt.NewArray(strVal(s)).Value(), nil
	}
	p, q := 0, 0
	pr := rt.pristineRegexp(splitter)
	for q < size {
		var e int
		var caps []Value
		if pr != nil {
			// fast path: search forward without stepping one index at a time
			re := pr.re
			fl := re.Flags()
			_ = fl
			m, err := rt.searchFrom(pr, s, q)
			if err != nil {
				return Undefined, err
			}
			if m == nil {
				break
			}
			q = m.Indices[0][0]
			if q >= size {
				break
			}
			rt.recordLegacyMatch(pr, s, m)
			e = min(m.Indices[0][1], size)
			if e == p {
				q = int(advanceIndex(s, int64(q), unicode))
				continue
			}
			for _, ip := range m.Indices[1:] {
				if ip[0] < 0 {
					caps = append(caps, Undefined)
				} else {
					caps = append(caps, strVal(s.Substring(ip[0], ip[1])))
				}
			}
		} else {
			if err := rt.setLastIndex(splitter, int64(q)); err != nil {
				return Undefined, err
			}
			z, err := rt.regexpExec(splitter, s)
			if err != nil {
				return Undefined, err
			}
			if z.kind == KindNull {
				q = int(advanceIndex(s, int64(q), unicode))
				continue
			}
			li, err := rt.getLastIndex(splitter)
			if err != nil {
				return Undefined, err
			}
			e = int(min(li, int64(size)))
			if e == p {
				q = int(advanceIndex(s, int64(q), unicode))
				continue
			}
			nc, err := rt.lengthOf(z.obj())
			if err != nil {
				return Undefined, err
			}
			for i := int64(1); i < nc && i < 1<<16; i++ {
				cv, err := z.obj().getV(rt, idxKey(uint32(i)))
				if err != nil {
					return Undefined, err
				}
				caps = append(caps, cv)
			}
		}
		out = append(out, strVal(s.Substring(p, q)))
		if uint32(len(out)) == lim {
			return rt.newArrayFromSlice(out).Value(), nil
		}
		p = e
		for _, cv := range caps {
			out = append(out, cv)
			if uint32(len(out)) == lim {
				return rt.newArrayFromSlice(out).Value(), nil
			}
		}
		q = p
		if len(out)&0xfff == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
		}
	}
	out = append(out, strVal(s.Substring(p, size)))
	return rt.newArrayFromSlice(out).Value(), nil
}

// searchFrom finds the next match at or after position q, ignoring the
// sticky flag (used by the split fast path; matches must start >= q).
func (rt *Runtime) searchFrom(r *regexpObj, s *jsString, q int) (*regexp.Match, error) {
	re := r.re
	if re.Flags().Sticky {
		// sticky regexps: emulate by trying each position
		u := s.units()
		for i := q; i < len(u); i++ {
			m, err := re.ExecErr(u, i)
			if err != nil {
				return nil, rt.regexpError(err)
			}
			if m != nil {
				return m, nil
			}
			if i&0xfff == 0 {
				if err := rt.checkInterrupt(); err != nil {
					return nil, err
				}
			}
		}
		return nil, nil
	}
	m, err := re.ExecErr(s.units(), q)
	if err != nil {
		return nil, rt.regexpError(err)
	}
	return m, nil
}

// regexpEscape implements RegExp.escape (EncodeForRegExpEscape).
func regexpEscape(s *jsString) *jsString {
	u := s.units()
	var sb stringBuilder
	hex := "0123456789abcdef"
	x2 := func(c uint16) {
		sb.appendASCII("\\x")
		sb.appendASCII(string([]byte{hex[c>>4&15], hex[c&15]}))
	}
	u4 := func(c uint16) {
		sb.appendASCII("\\u")
		sb.appendASCII(string([]byte{hex[c>>12], hex[c>>8&15], hex[c>>4&15], hex[c&15]}))
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		if i == 0 && (c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			x2(c)
			continue
		}
		switch {
		case strings.ContainsRune("^$\\.*+?()[]{}|/", rune(c)) && c < 0x80:
			sb.appendASCII("\\")
			sb.appendUnit(c)
		case c == '\t':
			sb.appendASCII("\\t")
		case c == '\n':
			sb.appendASCII("\\n")
		case c == '\v':
			sb.appendASCII("\\v")
		case c == '\f':
			sb.appendASCII("\\f")
		case c == '\r':
			sb.appendASCII("\\r")
		case c < 0x80 && strings.ContainsRune(",-=<>#&!%:;@~'`\"", rune(c)):
			x2(c)
		case isRegexpEscWhite(c):
			if c <= 0xFF {
				x2(c)
			} else {
				u4(c)
			}
		case c >= 0xD800 && c <= 0xDBFF && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] <= 0xDFFF:
			sb.appendUnit(c)
			sb.appendUnit(u[i+1])
			i++
		case c >= 0xD800 && c <= 0xDFFF:
			u4(c)
		default:
			sb.appendUnit(c)
		}
	}
	return sb.String()
}

func isRegexpEscWhite(c uint16) bool {
	switch c {
	case 0x20, 0xA0, 0xFEFF, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000:
		return true
	}
	return c >= 0x2000 && c <= 0x200A
}
