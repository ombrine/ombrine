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

// rxState holds per-Runtime regexp caches (see rt.rxs()).
type rxState struct {
	m         regexp.Match // reused result of regexpMatch (valid until the next match)
	instShape *Shape       // shape of a RegExp instance with only lastIndex
	// flag accessors of RegExp.prototype as installed: slot and getter
	flagSlots [9]int
	flagGets  [9]*Object
	// match array shapes (index, input, groups[, indices]) built on
	// rt.arrayShape
	matchShape, matchShapeD *Shape
	// compiled regexps by (source, flags) for RegExp(...) calls
	cache      map[rxKey]*regexp.Regexp
	cacheUnits int
}

type rxKey struct{ src, flags string }

// Bounds of the compiled-regexp cache: only short patterns are cached and
// the cache is dropped when it holds too much source.
const (
	rxCacheMaxPattern = 256
	rxCacheMaxUnits   = 1 << 15
)

var rxFlagNames = [9]string{"flags", "hasIndices", "global", "ignoreCase", "multiline", "dotAll", "unicode", "unicodeSets", "sticky"}

func (rt *Runtime) rxs() *rxState {
	if rt.rx == nil {
		rt.rx = &rxState{}
	}
	return rt.rx
}

// regexpGroupsShape returns the shape of re's match groups object (a
// null-prototype object with one property per group name, in order),
// cached on re.
type rxGroupsShape struct {
	rt    *Runtime
	shape *Shape
	keys  []PropertyKey
}

func (rt *Runtime) regexpGroupsShape(re *regexp.Regexp, names []string) *rxGroupsShape {
	if g, ok := re.Aux().(*rxGroupsShape); ok && g.rt == rt {
		return g
	}
	g := &rxGroupsShape{rt: rt, shape: rt.emptyShape}
	for _, name := range names {
		k := PropertyKey{name: wtf8.FromGo(name)}
		g.keys = append(g.keys, k)
		g.shape = g.shape.withProp(k, pDefault)
	}
	re.SetAux(g)
	return g
}

func (rt *Runtime) compileRegexp(pattern *jsString, flags string) (*regexp.Regexp, error) {
	cacheable := pattern.Len() <= rxCacheMaxPattern
	var key rxKey
	if cacheable {
		key = rxKey{pattern.flat(), flags}
		if re := rt.rxs().cache[key]; re != nil {
			re.SetStepLimit(int64(rt.regexpStepLimit))
			return re, nil
		}
	}
	re, err := rt.compileRegexpUncached(pattern, flags)
	if err == nil && cacheable {
		x := rt.rxs()
		if x.cache == nil || x.cacheUnits > rxCacheMaxUnits {
			x.cache = map[rxKey]*regexp.Regexp{}
			x.cacheUnits = 0
		}
		x.cache[key] = re
		x.cacheUnits += pattern.Len() + 16
	}
	return re, err
}

func (rt *Runtime) compileRegexpUncached(pattern *jsString, flags string) (*regexp.Regexp, error) {
	fl, err := regexp.ParseFlags(flags)
	if err != nil {
		return nil, rt.newError(SyntaxErrorKind, "Invalid flags supplied to RegExp constructor '%s'", flags)
	}
	// A compiled pattern is far larger than its source (several hundred
	// bytes of syntax tree and program per atom); account for big ones.
	preCharged := 0
	if n := pattern.Len(); n > 1<<12 && n <= regexp.MaxPatternLength {
		preCharged = n * regexpBytesPerUnit
		if err := rt.chargeMem(preCharged); err != nil {
			return nil, err
		}
	}
	re, err := regexp.Compile(pattern.units(), fl)
	if err != nil {
		return nil, rt.newError(SyntaxErrorKind, "%s", err.Error())
	}
	// Small v-mode patterns (e.g. repeated \p{RGI_Emoji}) can compile to
	// megabytes of instructions; always charge actual program size above preCharged.
	if sz := re.MemSize(); sz > preCharged {
		if err := rt.chargeMem(sz - preCharged); err != nil {
			return nil, err
		}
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
	x := rt.rxs()
	if x.instShape == nil {
		x.instShape = rt.emptyShape.withProp(wkey("lastIndex"), pWritable)
	}
	o := newObjectSlots(x.instShape, proto, 1)
	o.class = classRegExp
	o.internal = &regexpObj{re: re, source: source, flags: flags}
	o.slots = append(o.slots, Int(0))
	return o
}

// rxSite is what a regexp literal site caches after its first evaluation
// (site.compiled starts as the *regexp.Regexp the compiler produced, or
// nil).
type rxSite struct {
	re  *regexp.Regexp
	src *jsString
}

func (rt *Runtime) regexpFromSite(site *regexpSite) (Value, error) {
	var re *regexp.Regexp
	var src *jsString
	switch c := site.compiled.(type) {
	case *rxSite:
		re, src = c.re, c.src
		re.SetStepLimit(int64(rt.regexpStepLimit))
	case *regexp.Regexp:
		re = c
		src = newFlatString(site.pattern)
		re.SetStepLimit(int64(rt.regexpStepLimit))
		if !site.armed {
			re.SetInterrupt(func() bool { return rt.interruptFlag.Load() == flagInterrupt })
			site.armed = true
		}
		site.compiled = &rxSite{re: re, src: src}
	default:
		src = newFlatString(site.pattern)
		var err error
		re, err = rt.compileRegexp(src, site.flags)
		if err != nil {
			return Undefined, err
		}
		site.compiled = &rxSite{re: re, src: src}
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

// regexpMatch runs the matcher honoring lastIndex/global/sticky. The
// result is rt.rx.m, valid until the next regexpMatch or searchFrom.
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
	m := &rt.rxs().m
	var ok bool
	if s.ascii {
		ok, err = r.re.ExecASCIIInto(m, s.flat(), int(li))
	} else {
		ok, err = r.re.ExecInto(m, s.units(), int(li))
	}
	if err != nil {
		return nil, 0, rt.regexpError(err)
	}
	if !ok {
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
	x := rt.rxs()
	hasIndices := r.re.Flags().HasIndices
	if x.matchShape == nil {
		x.matchShape = rt.arrayShape.withProp(wkey("index"), pDefault).withProp(wkey("input"), pDefault).withProp(wkey("groups"), pDefault)
	}
	shape := x.matchShape
	if hasIndices {
		if x.matchShapeD == nil {
			x.matchShapeD = x.matchShape.withProp(wkey("indices"), pDefault)
		}
		shape = x.matchShapeD
	}
	rt.alloc(allocObject + 32*n)
	a := newObjectSlots(shape, rt.arrayProto, 4)
	a.class = classArray
	a.elems = elems
	a.alen = uint32(n)
	groups := Undefined
	names := r.re.NamedGroupsShared()
	if len(names) > 0 {
		groups = rt.matchGroups(r.re, names, m, elems)
	}
	a.slots = append(a.slots, Int(idx), strVal(s), groups)
	if hasIndices {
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
			ig = rt.matchGroups(r.re, names, m, ind)
		}
		ia.addSlot(wkey("groups"), pDefault, ig)
		a.slots = append(a.slots, ia.Value())
	}
	return a.Value()
}

// matchGroups builds a match's groups object: vals[g] for each group name
// (vals is indexed by group number).
func (rt *Runtime) matchGroups(re *regexp.Regexp, names []string, m *regexp.Match, vals []Value) Value {
	return rt.matchGroupsIdx(re, names, m.Indices, vals)
}

func (rt *Runtime) matchGroupsIdx(re *regexp.Regexp, names []string, ind [][2]int, vals []Value) Value {
	if len(names) >= maxShapeTransitions {
		// a dictionary object, as property-by-property creation makes
		g := rt.newObjectProto(nil)
		for _, name := range names {
			gi := re.GroupIndexOf(ind, name)
			v := Undefined
			if gi >= 0 && gi < len(vals) {
				v = vals[gi]
			}
			g.setOwn(PropertyKey{name: wtf8.FromGo(name)}, v, pDefault)
		}
		return g.Value()
	}
	gs := rt.regexpGroupsShape(re, names)
	rt.alloc(allocObject + 32*len(names))
	g := newObjectSlots(gs.shape, nil, len(names))
	for _, name := range names {
		gi := re.GroupIndexOf(ind, name)
		v := Undefined
		if gi >= 0 && gi < len(vals) {
			v = vals[gi]
		}
		g.slots = append(g.slots, v)
	}
	return g.Value()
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

// pristineFlags reports (returning its regexpObj) whether reading o's
// "flags" (and the individual flag properties) is unobservable and gives
// the regexp's own flags: o is a plain RegExp instance whose only own
// property is lastIndex, on an unmodified RegExp.prototype.
func (rt *Runtime) pristineFlags(o *Object) *regexpObj {
	r := rt.pristineRegexp(o)
	if r == nil {
		return nil
	}
	x := rt.rx
	if x == nil || o.shape != x.instShape || x.flagGets[0] == nil {
		return nil
	}
	rp := rt.regexpProto
	for i, sl := range x.flagSlots {
		a, ok := rp.slots[sl].ref.(*accessor)
		if !ok || a.get != x.flagGets[i] {
			return nil
		}
	}
	return r
}

// regexpGlobalUnicode returns whether o's flags contain g and u/v (as
// Get(o, "flags") reports them).
func (rt *Runtime) regexpGlobalUnicode(o *Object) (global, unicode bool, err error) {
	if r := rt.pristineFlags(o); r != nil {
		fl := r.re.Flags()
		return fl.Global, fl.Unicode || fl.UnicodeSets, nil
	}
	flags, err := rt.regexpFlagsString(o)
	if err != nil {
		return false, false, err
	}
	return strings.Contains(flags, "g"), strings.ContainsAny(flags, "uv"), nil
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
		s, err := rt.regexpEscape(v.str())
		if err != nil {
			return Undefined, err
		}
		return strVal(s), nil
	})
	rt.defineGetterSym(ctor, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})

	rt.regexpExecFn = rt.defineMethod(rp, "exec", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		r := thisRegexp(this)
		if r == nil {
			return Undefined, rt.typeError("RegExp.prototype.exec called on incompatible receiver %s", rt.v8Str(this))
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
		if src.n+fl.n+2 > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		if src.nb+fl.nb >= 1<<16 {
			if err := rt.chargeMem(src.nb + fl.nb + 2); err != nil {
				return Undefined, err
			}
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
		global, fullUnicode, err := rt.regexpGlobalUnicode(o)
		if err != nil {
			return Undefined, err
		}
		if !global {
			return rt.regexpExec(o, s)
		}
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
				// the matches collected so far: a slot (with append
				// growth) and a string each
				if err := rt.chargeMem(0x1000 * int(2*sizeValue+sizeString)); err != nil {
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
		if r := rt.pristineRegexp(o); r != nil && o.flags&ofExotic == 0 && o.shape.lookup(wkey("lastIndex")) == 0 && o.shape.props[0].flags&pWritable != 0 && o.slots[0].kind != kindAccessor {
			prev := o.slots[0]
			if !sameValue(prev, Int(0)) {
				o.slots[0] = Int(0)
			}
			m, idx, err := rt.regexpMatch(o, r, s)
			if err != nil {
				return Undefined, err
			}
			if !sameValue(o.slots[0], prev) {
				o.slots[0] = prev
			}
			if m == nil {
				return Int(-1), nil
			}
			return Int(idx), nil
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
	x := rt.rxs()
	x.instShape = rt.emptyShape.withProp(wkey("lastIndex"), pWritable)
	for i, name := range rxFlagNames {
		sl := rp.shape.lookup(wkey(name))
		a, ok := rp.slots[sl].ref.(*accessor)
		if sl < 0 || !ok {
			x.flagGets[0] = nil
			break
		}
		x.flagSlots[i], x.flagGets[i] = sl, a.get
	}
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
	global, fullUnicode, err := rt.regexpGlobalUnicode(o)
	if err != nil {
		return Undefined, err
	}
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
	resBytes := 0
	pr := rt.pristineRegexp(o)
	if pr != nil && !fnRepl {
		// No user code can run while matching or substituting: build
		// the result as matches are found.
		return rt.regexpReplaceString(o, pr, s, replStr, global, fullUnicode)
	}
	if pr != nil {
		return rt.regexpReplaceFunc(o, pr, s, rv.obj(), global, fullUnicode)
	}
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
			if names := pr.re.NamedGroupsShared(); len(names) > 0 {
				vals := make([]Value, 1, len(res.captures)+1)
				vals = append(vals, res.captures...)
				res.groups = rt.matchGroups(pr.re, names, m, vals)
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
				if err := rt.tick(i); err != nil {
					return Undefined, err
				}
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
			resBytes += int(unsafe.Sizeof(res)) + 64 + int(sizeValue)*len(res.captures)
			if resBytes >= 1<<16 {
				if err := rt.chargeMem(resBytes); err != nil {
					return Undefined, err
				}
				resBytes = 0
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

// regexpReplaceFunc is RegExp.prototype[Symbol.replace] for a pristine
// regexp and a replacer function. As the spec requires, all matches are
// found before the first call; only their indices are kept (the
// arguments are built per call).
func (rt *Runtime) regexpReplaceFunc(o *Object, pr *regexpObj, s *jsString, fn *Object, global, fullUnicode bool) (Value, error) {
	re := pr.re
	stride := re.GroupCount() + 1
	var ind [][2]int
	for count := 1; ; count++ {
		m, _, err := rt.regexpMatch(o, pr, s)
		if err != nil {
			return Undefined, err
		}
		if m == nil {
			break
		}
		ind = append(ind, m.Indices...)
		if !global {
			break
		}
		if m.Indices[0][0] == m.Indices[0][1] {
			if err := rt.setLastIndex(o, advanceIndex(s, int64(m.Indices[0][1]), fullUnicode)); err != nil {
				return Undefined, err
			}
		}
		if count&0xfff == 0 {
			if err := rt.chargeMem(0x1000 * 16 * stride); err != nil {
				return Undefined, err
			}
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
		}
	}
	if len(ind) == 0 {
		return strVal(s), nil
	}
	names := re.NamedGroupsShared()
	b := newStringBuilder()
	next := 0
	for k := 0; k+stride <= len(ind); k += stride {
		mi := ind[k : k+stride]
		pos, end := mi[0][0], mi[0][1]
		cargs := make([]Value, 0, stride+3)
		for _, p := range mi {
			if p[0] < 0 {
				cargs = append(cargs, Undefined)
			} else {
				cargs = append(cargs, strVal(s.Substring(p[0], p[1])))
			}
		}
		var groups Value
		if len(names) > 0 {
			groups = rt.matchGroupsIdx(re, names, mi, cargs)
		}
		cargs = append(cargs, Int(pos), strVal(s))
		if len(names) > 0 {
			cargs = append(cargs, groups)
		}
		v, err := rt.call(fn, Undefined, cargs)
		if err != nil {
			return Undefined, err
		}
		repl, err := rt.toString(v)
		if err != nil {
			return Undefined, err
		}
		if pos >= next {
			b.appendSub(s, next, pos)
			b.appendStr(repl)
			next = end
		}
		if b.len() > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		if err := rt.chargeBuilder(b); err != nil {
			return Undefined, err
		}
	}
	if b.len()+(s.n-next) > MaxStringLength {
		return Undefined, rt.rangeError("Invalid string length")
	}
	b.appendSub(s, next, s.n)
	if err := rt.chargeBuilder(b); err != nil {
		return Undefined, err
	}
	return strVal(b.String()), nil
}

// regexpReplaceString is RegExp.prototype[Symbol.replace] for a pristine
// regexp and a string replacement, done in one pass (the observable
// effects, lastIndex and the legacy statics, end up the same).
func (rt *Runtime) regexpReplaceString(o *Object, pr *regexpObj, s, repl *jsString, global, fullUnicode bool) (Value, error) {
	simple := strings.IndexByte(repl.flat(), '$') < 0
	b := newStringBuilder()
	next := 0
	var caps []Value
	count := 0
	for {
		m, idx, err := rt.regexpMatch(o, pr, s)
		if err != nil {
			return Undefined, err
		}
		if m == nil {
			break
		}
		end := m.Indices[0][1]
		if idx >= next {
			b.appendSub(s, next, idx)
			if simple {
				b.appendStr(repl)
			} else {
				caps = caps[:0]
				for _, p := range m.Indices[1:] {
					if p[0] < 0 {
						caps = append(caps, Undefined)
					} else {
						caps = append(caps, strVal(s.Substring(p[0], p[1])))
					}
				}
				groups := Undefined
				if names := pr.re.NamedGroupsShared(); len(names) > 0 {
					vals := make([]Value, 1, len(caps)+1)
					vals = append(vals, caps...)
					groups = rt.matchGroups(pr.re, names, m, vals)
				}
				r, err := rt.getSubstitution(s.Substring(idx, end), s, idx, caps, groups, repl)
				if err != nil {
					return Undefined, err
				}
				b.appendStr(r)
			}
			next = end
		}
		if b.len() > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		if err := rt.chargeBuilder(b); err != nil {
			return Undefined, err
		}
		if !global {
			count++
			break
		}
		if end == idx {
			if err := rt.setLastIndex(o, advanceIndex(s, int64(end), fullUnicode)); err != nil {
				return Undefined, err
			}
		}
		count++
		if count&0xfff == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
		}
	}
	if count == 0 {
		return strVal(s), nil
	}
	if b.len()+(s.n-next) > MaxStringLength {
		return Undefined, rt.rangeError("Invalid string length")
	}
	b.appendSub(s, next, s.n)
	if err := rt.chargeBuilder(b); err != nil {
		return Undefined, err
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
	var splitter *Object
	var pr *regexpObj
	var unicode bool
	if c == rt.regexpCtor {
		// The splitter would be new RegExp(o, flags+"y"): with pristine
		// flags nothing observable happens while creating it, and it
		// would match like o's own regexp (tried at each position).
		pr = rt.pristineFlags(o)
		if pr != nil && pr.legacy != rt {
			pr = nil // the splitter would update the legacy statics
		}
	}
	if pr != nil {
		fl := pr.re.Flags()
		unicode = fl.Unicode || fl.UnicodeSets
	} else {
		flags, err := rt.regexpFlagsString(o)
		if err != nil {
			return Undefined, err
		}
		unicode = strings.ContainsAny(flags, "uv")
		newFlags := flags
		if !strings.Contains(flags, "y") {
			newFlags += "y"
		}
		spv, err := rt.construct(c, []Value{o.Value(), strVal(newStringFromGo(newFlags))}, nil)
		if err != nil {
			return Undefined, err
		}
		splitter = spv.obj()
		pr = rt.pristineRegexp(splitter)
	}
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
		if splitter == nil {
			m, err := rt.searchFrom(pr, s, 0, true)
			if err != nil {
				return Undefined, err
			}
			if m != nil {
				rt.recordLegacyMatch(pr, s, m)
				return rt.NewArray().Value(), nil
			}
			return rt.NewArray(strVal(s)).Value(), nil
		}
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
	for iter := int64(0); q < size; iter++ {
		if err := rt.tick(iter); err != nil {
			return Undefined, err
		}
		var e int
		var caps []Value
		if pr != nil {
			// fast path: search forward without stepping one index at a time
			m, err := rt.searchFrom(pr, s, q, false)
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
				if err := rt.tick(i); err != nil {
					return Undefined, err
				}
				cv, err := z.obj().getV(rt, idxKey(uint32(i)))
				if err != nil {
					return Undefined, err
				}
				caps = append(caps, cv)
			}
		}
		if len(out) >= maxDenseElems {
			return Undefined, rt.rangeError("Invalid array length")
		}
		out = append(out, strVal(s.Substring(p, q)))
		if uint32(len(out)) == lim {
			return rt.newArrayFromSlice(out).Value(), nil
		}
		p = e
		if len(caps) > 0 {
			if len(out)+len(caps) > maxDenseElems {
				return Undefined, rt.rangeError("Invalid array length")
			}
			if err := rt.chargeMem((len(caps) + 1) * int(sizeValue)); err != nil {
				return Undefined, err
			}
		} else if len(out)&0xfff == 0 {
			if err := rt.chargeMem(0x1000 * int(sizeValue)); err != nil {
				return Undefined, err
			}
		}
		for _, cv := range caps {
			out = append(out, cv)
			if uint32(len(out)) == lim {
				return rt.newArrayFromSlice(out).Value(), nil
			}
		}
		q = p
		if err := rt.checkInterrupt(); err != nil {
			return Undefined, err
		}
	}
	out = append(out, strVal(s.Substring(p, size)))
	return rt.newArrayFromSlice(out).Value(), nil
}

// searchFrom finds the next match at or after position q as a sticky
// regexp tried at q, q+1, ... would (used by the split fast path; matches
// must start >= q). With only, just position q is tried. The result is
// rt.rx.m, valid until the next match.
func (rt *Runtime) searchFrom(r *regexpObj, s *jsString, q int, only bool) (*regexp.Match, error) {
	re := r.re
	m := &rt.rxs().m
	if s.ascii {
		f := s.flat()
		if re.Flags().Sticky || only {
			for i := q; i <= len(f); i++ {
				ok, err := re.ExecASCIIInto(m, f, i)
				if err != nil {
					return nil, rt.regexpError(err)
				}
				if ok {
					return m, nil
				}
				if only {
					break
				}
				if i&0xfff == 0 {
					if err := rt.checkInterrupt(); err != nil {
						return nil, err
					}
				}
			}
			return nil, nil
		}
		ok, err := re.ExecASCIIInto(m, f, q)
		if err != nil {
			return nil, rt.regexpError(err)
		}
		if !ok {
			return nil, nil
		}
		return m, nil
	}
	u := s.units()
	if re.Flags().Sticky || only {
		// sticky regexps match only at the start position: try each one
		for i := q; i <= len(u); i++ {
			ok, err := re.ExecInto(m, u, i)
			if err != nil {
				return nil, rt.regexpError(err)
			}
			if ok {
				return m, nil
			}
			if only {
				break
			}
			if i&0xfff == 0 {
				if err := rt.checkInterrupt(); err != nil {
					return nil, err
				}
			}
		}
		return nil, nil
	}
	ok, err := re.ExecInto(m, u, q)
	if err != nil {
		return nil, rt.regexpError(err)
	}
	if !ok {
		return nil, nil
	}
	return m, nil
}

// regexpEscape implements RegExp.escape (EncodeForRegExpEscape).
func (rt *Runtime) regexpEscape(s *jsString) (*jsString, error) {
	u := s.units()
	sb := newStringBuilder()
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
		if err := rt.tick(int64(i)); err != nil {
			return nil, err
		}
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
		if sb.len() > MaxStringLength {
			return nil, rt.rangeError("Invalid string length")
		}
		if err := rt.chargeBuilder(sb); err != nil {
			return nil, err
		}
	}
	return sb.String(), nil
}

func isRegexpEscWhite(c uint16) bool {
	switch c {
	case 0x20, 0xA0, 0xFEFF, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000:
		return true
	}
	return c >= 0x2000 && c <= 0x200A
}
