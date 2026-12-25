package js

import (
	"math"
	"strings"
)

// ---- Function ----

func (rt *Runtime) functionToString(fo *Object) *jsString {
	fd := fo.fn
	if fd != nil && fd.kind == fkClosure && fd.code != nil && fd.code.source != nil {
		c := fd.code
		text := c.source.Text
		if c.srcString != nil {
			return c.srcString
		}
		if c.srcStart >= 0 && c.srcEnd <= len(text) && c.srcStart < c.srcEnd {
			c.srcString = newStringFromGo(text[c.srcStart:c.srcEnd])
			return c.srcString
		}
	}
	name := ""
	if fd != nil && fd.kind == fkBound {
		// "bound f" is not a PropertyName: the NativeFunction syntax
		// allows no name here (V8 prints this too)
		return newStringFromGo("function () { [native code] }")
	}
	if v, ok := fo.getOwnDataNoSide(wkey("name")); ok && v.kind == KindString {
		name = v.str().GoString()
	}
	return newStringFromGo("function " + name + "() { [native code] }")
}

func (rt *Runtime) initFunction() {
	fp := rt.functionProto
	ctor := rt.newNativeCtor("Function", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		return rt.createDynamicFunction(args, nt, false, false)
	}, fp)
	rt.functionCtor = ctor
	rt.setGlobal("Function", ctor.Value())

	gfc := rt.newNativeCtor("GeneratorFunction", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		return rt.createDynamicFunction(args, nt, false, true)
	}, nil)
	gfc.proto = ctor
	gfc.setOwn(wkey("prototype"), rt.generatorFunctionProto.Value(), 0)
	rt.generatorFunctionProto.setOwn(wkey("constructor"), gfc.Value(), pConfigurable)
	afc := rt.newNativeCtor("AsyncFunction", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		return rt.createDynamicFunction(args, nt, true, false)
	}, nil)
	afc.proto = ctor
	afc.setOwn(wkey("prototype"), rt.asyncFunctionProto.Value(), 0)
	rt.asyncFunctionProto.setOwn(wkey("constructor"), afc.Value(), pConfigurable)
	agfc := rt.newNativeCtor("AsyncGeneratorFunction", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		return rt.createDynamicFunction(args, nt, true, true)
	}, nil)
	agfc.proto = ctor
	agfc.setOwn(wkey("prototype"), rt.asyncGeneratorFunctionProto.Value(), 0)
	rt.asyncGeneratorFunctionProto.setOwn(wkey("constructor"), agfc.Value(), pConfigurable)

	rt.defineMethod(fp, "call", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if !this.IsCallable() {
			return Undefined, rt.typeError("Function.prototype.call was called on %s, which is %s and not a function", rt.v8Str(this), v8TypeArticle(this))
		}
		var rest []Value
		if len(args) > 1 {
			rest = args[1:]
		}
		return rt.call(this.obj(), arg(args, 0), rest)
	})
	rt.defineMethod(fp, "apply", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if !this.IsCallable() {
			return Undefined, rt.typeError("Function.prototype.apply was called on %s, which is %s and not a function", rt.v8Str(this), v8TypeArticle(this))
		}
		al := arg(args, 1)
		if al.IsNullish() {
			return rt.call(this.obj(), arg(args, 0), nil)
		}
		list, err := rt.createListFromArrayLike(al)
		if err != nil {
			return Undefined, err
		}
		return rt.call(this.obj(), arg(args, 0), list)
	})
	rt.defineMethod(fp, "bind", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if !this.IsCallable() {
			return Undefined, rt.typeError("Bind must be called on a function")
		}
		target := this.obj()
		// bound-function chains are bounded to keep Go recursion in check
		depth := 0
		for t := target; t.fn != nil && t.fn.kind == fkBound; t = t.fn.bound.target {
			depth++
			if depth > 1000 {
				return Undefined, rt.rangeError("Maximum bound function chain length exceeded")
			}
		}
		var rest []Value
		if len(args) > 1 {
			rest = args[1:]
		}
		bf, err := rt.boundFunction(target, arg(args, 0), rest)
		if err != nil {
			return Undefined, err
		}
		l := 0.0
		has, err := target.hasOwnProperty(rt, wkey("length"))
		if err != nil {
			return Undefined, err
		}
		if has {
			lv, err := target.getV(rt, wkey("length"))
			if err != nil {
				return Undefined, err
			}
			if lv.kind == KindNumber {
				n := toIntegerOrInfinity(lv.num)
				if n > float64(len(rest)) {
					l = n - float64(len(rest))
				}
			}
		}
		bf.addSlot(wkey("length"), pConfigurable, Number(l))
		nv, err := target.getV(rt, wkey("name"))
		if err != nil {
			return Undefined, err
		}
		name := emptyString
		if nv.kind == KindString {
			name = nv.str()
		}
		bf.addSlot(wkey("name"), pConfigurable, strVal(concatStrings(newFlatString("bound "), name)))
		return bf.Value(), nil
	})
	rt.defineMethod(fp, "toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if !this.IsCallable() {
			return Undefined, rt.typeError("Function.prototype.toString requires that 'this' be a Function")
		}
		return strVal(rt.functionToString(this.obj())), nil
	})
	hi := rt.newNativeFunc("[Symbol.hasInstance]", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		r, err := rt.ordinaryHasInstance(this, arg(args, 0))
		return Bool(r), err
	})
	fp.setOwn(SymKey(SymHasInstance), hi.Value(), 0)
	rt.initRestrictedFunctionProps(fp)
}

// createListFromArrayLike implements CreateListFromArrayLike.
func (rt *Runtime) createListFromArrayLike(v Value) ([]Value, error) {
	if v.kind != KindObject {
		return nil, rt.typeError("CreateListFromArrayLike called on non-object")
	}
	o := v.obj()
	if o.class == classArray && o.ex == nil && len(o.elems) == int(o.alen) {
		n := len(o.elems)
		if n > 1<<24 {
			return nil, rt.rangeError("Too many arguments in function call")
		}
		if err := rt.chargeMem(n * 32); err != nil {
			return nil, err
		}
		out := make([]Value, n)
		for i := 0; i < n; i++ {
			// re-read o.elems: a hole's getter may have grown, shrunk or
			// migrated the elements
			if i < len(o.elems) && o.elems[i].kind != kindEmpty {
				out[i] = o.elems[i]
				continue
			}
			if err := rt.checkInterrupt(); err != nil {
				return nil, err
			}
			e, err := o.get(rt, idxKey(uint32(i)), v)
			if err != nil {
				return nil, err
			}
			out[i] = e
		}
		return out, nil
	}
	n, err := rt.lengthOf(o)
	if err != nil {
		return nil, err
	}
	if n > 1<<24 {
		return nil, rt.rangeError("Too many arguments in function call")
	}
	if err := rt.chargeMem(int(n) * 32); err != nil {
		return nil, err
	}
	out := make([]Value, n)
	for i := int64(0); i < n; i++ {
		if err := rt.tick(i); err != nil {
			return nil, err
		}
		out[i], err = o.get(rt, idxKey(uint32(i)), v)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ---- Errors ----

func (rt *Runtime) installErrorCause(o *Object, opts Value) error {
	if opts.kind == KindObject {
		has, err := opts.obj().hasProperty(rt, wkey("cause"))
		if err != nil {
			return err
		}
		if has {
			c, err := opts.obj().getV(rt, wkey("cause"))
			if err != nil {
				return err
			}
			o.setOwn(wkey("cause"), c, pWritable|pConfigurable)
		}
	}
	return nil
}

func (rt *Runtime) initErrors() {
	for k := GenericError; k < numErrorKinds; k++ {
		kind := k
		var proto *Object
		if kind == GenericError {
			proto = rt.newObjectProto(rt.objectProto)
			rt.errorProto = proto
		} else {
			proto = rt.newObjectProto(rt.errorProto)
		}
		rt.errorProtos[kind] = proto
		length := 1
		if kind == AggregateError {
			length = 2
		}
		ctor := rt.newNativeCtor(kind.String(), length, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
			if nt == nil {
				nt = rt.errorCtors[kind]
			}
			p, err := rt.getPrototypeFromCtor(nt, rt.errorProtos[kind])
			if err != nil {
				return Undefined, err
			}
			o := rt.newObjectProto(p)
			o.class = classError
			d := &errorData{done: true}
			o.internal = d
			rt.defineStackAccessor(o)
			msgArg, optArg := arg(args, 0), arg(args, 1)
			if kind == AggregateError {
				msgArg, optArg = arg(args, 1), arg(args, 2)
			}
			if msgArg.kind != KindUndefined {
				s, err := rt.toString(msgArg)
				if err != nil {
					return Undefined, err
				}
				o.setOwn(wkey("message"), strVal(s), pWritable|pConfigurable)
				d.msg = s
			}
			if err := rt.installErrorCause(o, optArg); err != nil {
				return Undefined, err
			}
			if kind == AggregateError {
				var errs []Value
				if err := rt.iterate(arg(args, 0), func(v Value) error {
					if len(errs) >= maxDenseElems {
						return rt.rangeError("Invalid array length")
					}
					errs = append(errs, v)
					if len(errs)&0xfff == 0 {
						if err := rt.chargeMem(0x1000 * int(sizeValue)); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					return Undefined, err
				}
				o.setOwn(wkey("errors"), rt.newArrayFromSlice(errs).Value(), pWritable|pConfigurable)
			}
			// the frames of the error's constructors (everything down to
			// new.target's) are not part of its stack
			if limit, ok := rt.stackTraceLimit(); ok {
				d.trace, d.captured, d.done = rt.snapshotStack(0, nt, limit), true, false
			}
			return o.Value(), nil
		}, proto)
		ctor.fn.noFrame = true
		if kind != GenericError {
			ctor.proto = rt.errorCtors[GenericError]
		}
		rt.errorCtors[kind] = ctor
		proto.setOwn(wkey("name"), strVal(newFlatString(kind.String())), pWritable|pConfigurable)
		proto.setOwn(wkey("message"), strVal(emptyString), pWritable|pConfigurable)
		rt.setGlobal(kind.String(), ctor.Value())
	}
	rt.defineMethod(rt.errorProto, "toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.badThis("Error.prototype.toString", this)
		}
		s, err := rt.errorToString(this.obj())
		if err != nil {
			return Undefined, err
		}
		return strVal(s), nil
	})
	ec := rt.errorCtors[GenericError]
	rt.defineMethod(ec, "captureStackTrace", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.captureStackTrace(args)
	})
	rt.defineMethod(ec, "isError", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		return Bool(v.kind == KindObject && v.obj().class == classError), nil
	})
	ec.setOwn(wkey("stackTraceLimit"), Int(defaultStackLimit), pDefault)
}

// ---- Symbol ----

func (rt *Runtime) thisSymbol(v Value, method string) (*Symbol, error) {
	if v.kind == KindSymbol {
		return v.sym(), nil
	}
	if v.kind == KindObject && v.obj().class == classSymbol {
		return v.obj().prim().sym(), nil
	}
	return nil, rt.typeError("%s requires that 'this' be a Symbol", method)
}

func (rt *Runtime) initSymbol() {
	sp := rt.symbolProto
	ctor := rt.newNativeCtor("Symbol", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt != nil {
			return Undefined, rt.typeError("Symbol is not a constructor")
		}
		s := &Symbol{id: nextSymbolID()}
		if d := arg(args, 0); d.kind != KindUndefined {
			ds, err := rt.toString(d)
			if err != nil {
				return Undefined, err
			}
			s.desc = ds
		}
		return symVal(s), nil
	}, sp)
	rt.symbolCtor = ctor
	rt.setGlobal("Symbol", ctor.Value())
	for _, w := range wellKnownSymbols {
		ctor.setOwn(wkey(w.name), symVal(w.sym), 0)
	}
	rt.defineMethod(ctor, "for", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		key := s.flat()
		reg := rt.ag().symbols
		if sym, ok := reg[key]; ok {
			return symVal(sym), nil
		}
		if err := rt.chargeMem(len(key) + 128); err != nil {
			return Undefined, err
		}
		sym := &Symbol{desc: s, registered: true, id: nextSymbolID()}
		reg[key] = sym
		return symVal(sym), nil
	})
	rt.defineMethod(ctor, "keyFor", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		if v.kind != KindSymbol {
			return Undefined, rt.typeError("%s is not a symbol", rt.v8Str(v))
		}
		if v.sym().registered {
			return strVal(v.sym().desc), nil
		}
		return Undefined, nil
	})
	rt.defineMethod(sp, "toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisSymbol(this, "Symbol.prototype.toString")
		if err != nil {
			return Undefined, err
		}
		return strVal(s.descriptiveString()), nil
	})
	rt.defineMethod(sp, "valueOf", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisSymbol(this, "Symbol.prototype.valueOf")
		if err != nil {
			return Undefined, err
		}
		return symVal(s), nil
	})
	rt.defineGetter(sp, "description", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisSymbol(this, "Symbol.prototype.description")
		if err != nil {
			return Undefined, err
		}
		if s.desc == nil {
			return Undefined, nil
		}
		return strVal(s.desc), nil
	})
	tp := rt.newNativeFunc("[Symbol.toPrimitive]", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisSymbol(this, "Symbol.prototype [ @@toPrimitive ]")
		if err != nil {
			return Undefined, err
		}
		return symVal(s), nil
	})
	sp.setOwn(SymKey(SymToPrimitive), tp.Value(), pConfigurable)
	sp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Symbol")), pConfigurable)
}

// ---- Boolean ----

func (rt *Runtime) initBoolean() {
	bp := rt.booleanProto
	ctor := rt.newNativeCtor("Boolean", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		b := Bool(toBoolean(arg(args, 0)))
		if nt == nil {
			return b, nil
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.booleanProto, classBoolean)
		if err != nil {
			return Undefined, err
		}
		o.ext().primitive = b
		return o.Value(), nil
	}, bp)
	rt.booleanCtor = ctor
	rt.setGlobal("Boolean", ctor.Value())
	thisBool := func(rt *Runtime, v Value, method string) (bool, error) {
		if v.kind == KindBool {
			return v.num != 0, nil
		}
		if v.kind == KindObject && v.obj().class == classBoolean {
			return v.obj().prim().num != 0, nil
		}
		return false, rt.typeError("Boolean.prototype.%s requires that 'this' be a Boolean", method)
	}
	rt.defineMethod(bp, "toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		b, err := thisBool(rt, this, "toString")
		if err != nil {
			return Undefined, err
		}
		if b {
			return strVal(strTrue), nil
		}
		return strVal(strFalse), nil
	})
	rt.defineMethod(bp, "valueOf", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		b, err := thisBool(rt, this, "valueOf")
		return Bool(b), err
	})
}

// ---- Reflect ----

func (rt *Runtime) initReflect() {
	r := rt.NewObject()
	rt.setGlobal("Reflect", r.Value())
	r.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Reflect")), pConfigurable)
	needObj := func(rt *Runtime, v Value, fn string) (*Object, error) {
		if v.kind != KindObject {
			return nil, rt.typeError("Reflect.%s called on non-object", fn)
		}
		return v.obj(), nil
	}
	m := func(name string, n int, f nativeFn) { rt.defineMethod(r, name, n, f) }
	m("apply", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f := arg(args, 0)
		if !f.IsCallable() {
			return Undefined, rt.typeError("Function.prototype.apply was called on %s, which is %s and not a function", rt.v8Str(f), v8TypeArticle(f))
		}
		list, err := rt.createListFromArrayLike(arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		return rt.call(f.obj(), arg(args, 1), list)
	})
	m("construct", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f := arg(args, 0)
		if f.kind != KindObject || !f.obj().isConstructor() {
			return Undefined, rt.typeError("%s is not a constructor", rt.v8Str(f))
		}
		nt := f.obj()
		if len(args) > 2 {
			n := args[2]
			if n.kind != KindObject || !n.obj().isConstructor() {
				return Undefined, rt.typeError("%s is not a constructor", rt.v8Str(n))
			}
			nt = n.obj()
		}
		list, err := rt.createListFromArrayLike(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return rt.construct(f.obj(), list, nt)
	})
	m("defineProperty", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "defineProperty")
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		d, err := rt.toPropertyDescriptor(arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		ok, err := o.defineOwnProperty(rt, k, d)
		return Bool(ok), err
	})
	m("deleteProperty", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "deleteProperty")
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		ok, err := o.deleteProp(rt, k)
		return Bool(ok), err
	})
	m("get", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "get")
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		recv := o.Value()
		if len(args) > 2 {
			recv = args[2]
		}
		return o.get(rt, k, recv)
	})
	m("getOwnPropertyDescriptor", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "getOwnPropertyDescriptor")
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		d, ok, err := o.getOwnProperty(rt, k)
		if err != nil || !ok {
			return Undefined, err
		}
		return rt.fromPropertyDescriptor(d).Value(), nil
	})
	m("getPrototypeOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "getPrototypeOf")
		if err != nil {
			return Undefined, err
		}
		p, err := o.getPrototypeOf(rt)
		if err != nil || p == nil {
			return Null, err
		}
		return p.Value(), nil
	})
	m("has", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "has")
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		ok, err := o.hasProperty(rt, k)
		return Bool(ok), err
	})
	m("isExtensible", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "isExtensible")
		if err != nil {
			return Undefined, err
		}
		ok, err := o.isExtensibleM(rt)
		return Bool(ok), err
	})
	m("ownKeys", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "ownKeys")
		if err != nil {
			return Undefined, err
		}
		keys, err := o.ownKeys(rt)
		if err != nil {
			return Undefined, err
		}
		out := make([]Value, len(keys))
		for i, k := range keys {
			out[i] = k.toValue()
		}
		return rt.newArrayFromSlice(out).Value(), nil
	})
	m("preventExtensions", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "preventExtensions")
		if err != nil {
			return Undefined, err
		}
		ok, err := o.preventExtensions(rt)
		return Bool(ok), err
	})
	m("set", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "set")
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		recv := o.Value()
		if len(args) > 3 {
			recv = args[3]
		}
		ok, err := o.set(rt, k, arg(args, 2), recv)
		return Bool(ok), err
	})
	m("setPrototypeOf", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := needObj(rt, arg(args, 0), "setPrototypeOf")
		if err != nil {
			return Undefined, err
		}
		p := arg(args, 1)
		if p.kind != KindObject && p.kind != KindNull {
			return Undefined, rt.typeError("Object prototype may only be an Object or null: %s", rt.v8Str(p))
		}
		var proto *Object
		if p.kind == KindObject {
			proto = p.obj()
		}
		ok, err := o.setPrototypeOf(rt, proto)
		return Bool(ok), err
	})
}

// ---- iterators ----

func (rt *Runtime) newArrayIterator(o *Object, kind int) *Object {
	rt.alloc(allocObject)
	x := &arrayIterObj{it: arrayIter{obj: o, kind: kind}}
	x.o = Object{shape: rt.emptyShape, proto: rt.arrayIteratorProto, class: classIterator, internal: &x.it}
	return &x.o
}

// arrayIterObj allocates an array iterator and its state together.
type arrayIterObj struct {
	o  Object
	it arrayIter
}

func (rt *Runtime) arrayIterStep(ai *arrayIter) (Value, bool, error) {
	o := ai.obj
	if o == nil {
		return Undefined, true, nil
	}
	n, err := rt.arrayIterLen(o)
	if err != nil {
		return Undefined, true, err
	}
	i := ai.idx
	if i >= n {
		ai.obj = nil
		return Undefined, true, nil
	}
	ai.idx++
	if ai.kind == 1 {
		return Number(float64(i)), false, nil
	}
	v, err := rt.arrayIterElem(o, i)
	if err != nil {
		return Undefined, true, err
	}
	if ai.kind == 0 {
		return v, false, nil
	}
	return rt.NewArray(Number(float64(i)), v).Value(), false, nil
}

// arrayIterLen is the length an array iterator over o reads at each step.
func (rt *Runtime) arrayIterLen(o *Object) (int64, error) {
	if o.class == classArray && o.ex == nil {
		return int64(o.alen), nil
	}
	if o.class == classTypedArray {
		l, err := rt.typedArrayLength(o)
		return int64(l), err
	}
	return rt.lengthOf(o)
}

// arrayIterElem reads o[i] for an array iterator step.
func (rt *Runtime) arrayIterElem(o *Object, i int64) (Value, error) {
	if i < int64(len(o.elems)) && o.elems[i].kind != kindEmpty && o.ex == nil {
		return o.elems[i], nil
	}
	return o.get(rt, numKey(float64(i)), o.Value())
}

func (rt *Runtime) initIterators() {
	ip := rt.iteratorProto
	rt.defineMethodSym(ip, SymIterator, "[Symbol.iterator]", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
	rt.arrayIterNext = rt.defineMethod(rt.arrayIteratorProto, "next", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind == KindObject {
			if ai, ok := this.obj().internal.(*arrayIter); ok {
				v, done, err := rt.arrayIterStep(ai)
				if err != nil {
					return Undefined, err
				}
				return rt.iterResult(v, done).Value(), nil
			}
		}
		return Undefined, rt.badThis("Array Iterator.prototype.next", this)
	})
	rt.arrayIteratorProto.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Array Iterator")), pConfigurable)
	rt.initIteratorHelpers()
}

// simple native iterator objects for Map/Set/String/RegExp iterators
type nativeIter struct {
	next func() (Value, bool, error)
}

func (rt *Runtime) newNativeIterator(proto *Object, next func() (Value, bool, error)) *Object {
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: proto, class: classIterator, internal: &nativeIter{next: next}}
}

func (rt *Runtime) defineNativeIterNext(proto *Object, tag string) {
	defer func() {
		if rt.nativeIterNexts == nil {
			rt.nativeIterNexts = map[*Object]bool{}
		}
		if f, ok := proto.getOwnDataNoSide(wkey("next")); ok && f.kind == KindObject {
			rt.nativeIterNexts[f.obj()] = true
		}
	}()
	rt.defineMethod(proto, "next", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind == KindObject {
			if it, ok := this.obj().internal.(*nativeIter); ok && this.obj().proto != nil {
				if it.next == nil {
					return rt.iterResult(Undefined, true).Value(), nil
				}
				v, done, err := it.next()
				if err != nil {
					return Undefined, err
				}
				if done {
					it.next = nil
				}
				return rt.iterResult(v, done).Value(), nil
			}
		}
		if tag == "RegExp String Iterator" {
			return Undefined, rt.badThis("%RegExpStringIterator%.prototype.next", this)
		}
		return Undefined, rt.badThis(tag+".prototype.next", this)
	})
	proto.setOwn(SymKey(SymToStringTag), strVal(newFlatString(tag)), pConfigurable)
}

// ---- Iterator helpers (ES2025) ----

type iterRecord struct {
	it, next Value
	done     bool
}

func (rt *Runtime) getIteratorDirect(v Value) (*iterRecord, error) {
	if v.kind != KindObject {
		return nil, rt.typeError("%s is not an object", rt.v8Str(v))
	}
	next, err := v.obj().getV(rt, wkey("next"))
	if err != nil {
		return nil, err
	}
	return &iterRecord{it: v, next: next}, nil
}

// getIteratorFlattenable implements GetIteratorFlattenable(obj,
// reject-primitives).
func (rt *Runtime) getIteratorFlattenable(v Value) (*iterRecord, error) {
	if v.kind != KindObject {
		return nil, rt.typeError("%s is not an object", rt.v8Str(v))
	}
	m, err := rt.getMethod(v, SymKey(SymIterator))
	if err != nil {
		return nil, err
	}
	it := v
	if m != nil {
		it, err = rt.call(m, v, nil)
		if err != nil {
			return nil, err
		}
		if it.kind != KindObject {
			return nil, rt.typeError("%s is not an object", rt.v8Str(it))
		}
	}
	return rt.getIteratorDirect(it)
}

func (rt *Runtime) initIteratorHelpers() {
	ip := rt.iteratorProto
	ctor := rt.newNativeCtor("Iterator", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil || nt == rt.global.shapeLookupCtor("Iterator") {
			if nt == nil {
				return Undefined, rt.typeError("Constructor Iterator requires 'new'")
			}
			return Undefined, rt.typeError("Abstract class Iterator not directly constructable")
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.iteratorProto, classObject)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	}, ip)
	rt.setGlobal("Iterator", ctor.Value())
	// Iterator.prototype[@@toStringTag] and .constructor are accessors
	// whose setters ignore the prototype itself (web compatibility).
	weird := func(key PropertyKey, name string, val Value) {
		g := rt.newNativeFunc("get "+name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			return val, nil
		})
		st := rt.newNativeFunc("set "+name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.kind != KindObject {
				suffix := name
				if name == "constructor" {
					suffix = ".constructor"
				}
				return Undefined, rt.typeError("set Iterator.prototype%s called on non-object", suffix)
			}
			o := this.obj()
			if o == ip {
				return Undefined, rt.typeError("Cannot assign to read only property of Iterator.prototype")
			}
			_, has, err := o.getOwnProperty(rt, key)
			if err != nil {
				return Undefined, err
			}
			if !has {
				ok, err := o.defineOwnProperty(rt, key, PropertyDescriptor{Value: arg(args, 0), HasValue: true, Writable: true, HasWritable: true,
					Enumerable: true, HasEnumerable: true, Configurable: true, HasConfigurable: true})
				if err != nil {
					return Undefined, err
				}
				if !ok {
					return Undefined, rt.typeError("Cannot define property")
				}
				return Undefined, nil
			}
			ok, err := o.set(rt, key, arg(args, 0), this)
			if err == nil && !ok {
				err = rt.typeError("Cannot assign to read only property")
			}
			return Undefined, err
		})
		ip.setOwnAccessor(key, g, st, pConfigurable)
	}
	weird(SymKey(SymToStringTag), "[Symbol.toStringTag]", strVal(newFlatString("Iterator")))
	weird(wkey("constructor"), "constructor", ctor.Value())

	hp := rt.iteratorHelperProto
	type helper struct {
		src   *iterRecord
		inner *iterRecord // flatMap: the active inner iterator
		step  func() (Value, bool, error)
		done  bool
		run   bool
		// started is set once next has run the helper's body
		started bool
	}
	rt.defineMethod(hp, "next", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		h, ok := this.objInternal().(*helper)
		if !ok {
			return Undefined, rt.badThis("Iterator Helper.prototype.next", this)
		}
		if h.run {
			return Undefined, rt.typeError("Generator is already running")
		}
		if h.done {
			return rt.iterResult(Undefined, true).Value(), nil
		}
		h.run = true
		h.started = true
		v, done, err := h.step()
		h.run = false
		if err != nil || done {
			h.done = true
			if err != nil {
				return Undefined, err
			}
			return rt.iterResult(Undefined, true).Value(), nil
		}
		return rt.iterResult(v, false).Value(), nil
	})
	rt.defineMethod(hp, "return", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		h, ok := this.objInternal().(*helper)
		if !ok {
			return Undefined, rt.badThis("Iterator Helper.prototype.return", this)
		}
		if h.run {
			return Undefined, rt.typeError("Generator is already running")
		}
		if !h.done {
			h.done = true
			// a started helper is resumed (and so running) while it closes
			h.run = h.started
			if h.inner != nil {
				if err := rt.iteratorClose(h.inner.it); err != nil {
					h.run = false
					if isCatchable(err) {
						rt.iteratorCloseQuiet(h.src.it)
					}
					return Undefined, err
				}
			}
			err := rt.iteratorClose(h.src.it)
			h.run = false
			if err != nil {
				return Undefined, err
			}
		}
		return rt.iterResult(Undefined, true).Value(), nil
	})
	hp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Iterator Helper")), pConfigurable)

	newHelper := func(src *iterRecord, step func() (Value, bool, error)) Value {
		rt.alloc(allocObject)
		return (&Object{shape: rt.emptyShape, proto: hp, class: classIterator, internal: &helper{src: src, step: step}}).Value()
	}
	srcNext := func(rt *Runtime, src *iterRecord) (Value, bool, error) {
		return rt.iterStepValues(src.it, src.next)
	}
	getFn := func(rt *Runtime, this Value, f Value, name string) (*iterRecord, *Object, error) {
		if this.kind != KindObject {
			return nil, nil, rt.typeError("Iterator.prototype.%s called on non-object", name)
		}
		if !f.IsCallable() {
			rt.iteratorCloseQuiet(this)
			if name == "flatMap" {
				return nil, nil, rt.typeError("Iterator.prototype.flatMap is not a function")
			}
			return nil, nil, rt.notCallable(f)
		}
		src, err := rt.getIteratorDirect(this)
		if err != nil {
			return nil, nil, err
		}
		return src, f.obj(), nil
	}
	closeWith := func(rt *Runtime, src *iterRecord, err error) error {
		if isCatchable(err) {
			rt.iteratorCloseQuiet(src.it)
		}
		return err
	}
	m := func(name string, n int, f nativeFn) { rt.defineMethod(ip, name, n, f) }
	m("map", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		src, fn, err := getFn(rt, this, arg(args, 0), "map")
		if err != nil {
			return Undefined, err
		}
		i := 0
		return newHelper(src, func() (Value, bool, error) {
			v, done, err := srcNext(rt, src)
			if err != nil || done {
				return Undefined, true, err
			}
			r, err := rt.call(fn, Undefined, []Value{v, Int(i)})
			i++
			if err != nil {
				return Undefined, true, closeWith(rt, src, err)
			}
			return r, false, nil
		}), nil
	})
	m("filter", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		src, fn, err := getFn(rt, this, arg(args, 0), "filter")
		if err != nil {
			return Undefined, err
		}
		i := 0
		return newHelper(src, func() (Value, bool, error) {
			for {
				v, done, err := srcNext(rt, src)
				if err != nil || done {
					return Undefined, true, err
				}
				r, err := rt.call(fn, Undefined, []Value{v, Int(i)})
				i++
				if err != nil {
					return Undefined, true, closeWith(rt, src, err)
				}
				if toBoolean(r) {
					return v, false, nil
				}
			}
		}), nil
	})
	takeDrop := func(name string, take bool) {
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.kind != KindObject {
				return Undefined, rt.typeError("Iterator.prototype.%s called on non-object", name)
			}
			n, err := rt.ToNumber(arg(args, 0))
			if err != nil {
				if isCatchable(err) {
					rt.iteratorCloseQuiet(this)
				}
				return Undefined, err
			}
			if n != n {
				rt.iteratorCloseQuiet(this)
				return Undefined, rt.rangeError("%s must be positive", rt.v8Str(arg(args, 0)))
			}
			lim := toIntegerOrInfinity(n)
			if lim < 0 || lim > maxSafeInt && lim < math.Inf(1) {
				rt.iteratorCloseQuiet(this)
				return Undefined, rt.rangeError("%s must be positive", rt.v8Str(arg(args, 0)))
			}
			src, err := rt.getIteratorDirect(this)
			if err != nil {
				return Undefined, err
			}
			remaining := lim
			return newHelper(src, func() (Value, bool, error) {
				if take {
					if remaining <= 0 {
						return Undefined, true, rt.iteratorClose(src.it)
					}
					remaining--
					return srcNext(rt, src)
				}
				for remaining > 0 {
					remaining--
					// IteratorStep: the values of dropped results are not read
					if !src.next.IsCallable() {
						return Undefined, true, rt.notCallable(src.next)
					}
					r, err := rt.call(src.next.obj(), src.it, nil)
					if err != nil {
						return Undefined, true, err
					}
					if r.kind != KindObject {
						return Undefined, true, rt.typeError("Iterator result %s is not an object", rt.v8Str(r))
					}
					d, err := r.obj().getV(rt, wkey("done"))
					if err != nil {
						return Undefined, true, err
					}
					if toBoolean(d) {
						return Undefined, true, nil
					}
					if int64(remaining)&1023 == 0 {
						if err := rt.checkInterrupt(); err != nil {
							return Undefined, true, err
						}
					}
				}
				return srcNext(rt, src)
			}), nil
		})
	}
	takeDrop("take", true)
	takeDrop("drop", false)
	m("flatMap", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		src, fn, err := getFn(rt, this, arg(args, 0), "flatMap")
		if err != nil {
			return Undefined, err
		}
		i := 0
		var h *helper
		hv := newHelper(src, func() (Value, bool, error) {
			for {
				if inner := h.inner; inner != nil {
					v, done, err := rt.iterStepValues(inner.it, inner.next)
					if err != nil {
						return Undefined, true, closeWith(rt, src, err)
					}
					if !done {
						return v, false, nil
					}
					h.inner = nil
				}
				v, done, err := srcNext(rt, src)
				if err != nil || done {
					return Undefined, true, err
				}
				mapped, err := rt.call(fn, Undefined, []Value{v, Int(i)})
				i++
				if err != nil {
					return Undefined, true, closeWith(rt, src, err)
				}
				inner, err := rt.getIteratorFlattenable(mapped)
				if err != nil {
					return Undefined, true, closeWith(rt, src, err)
				}
				h.inner = inner
			}
		})
		h = hv.obj().internal.(*helper)
		return hv, nil
	})
	consume := func(name string, n int, body func(rt *Runtime, src *iterRecord, fn *Object, args []Value) (Value, error)) {
		m(name, n, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			var src *iterRecord
			var fn *Object
			var err error
			if name == "toArray" || name == "reduce" {
				if this.kind != KindObject {
					return Undefined, rt.typeError("Iterator.prototype.%s called on non-object", name)
				}
				if name == "reduce" && !arg(args, 0).IsCallable() {
					rt.iteratorCloseQuiet(this)
					return Undefined, rt.notCallable(arg(args, 0))
				}
				src, err = rt.getIteratorDirect(this)
				if name == "reduce" {
					fn = arg(args, 0).obj()
				}
			} else {
				src, fn, err = getFn(rt, this, arg(args, 0), name)
			}
			if err != nil {
				return Undefined, err
			}
			return body(rt, src, fn, args)
		})
	}
	consume("toArray", 0, func(rt *Runtime, src *iterRecord, fn *Object, args []Value) (Value, error) {
		var out []Value
		charged := 0
		for {
			v, done, err := srcNext(rt, src)
			if err != nil {
				return Undefined, err
			}
			if done {
				return rt.newArrayFromSlice(out).Value(), nil
			}
			if len(out) >= maxDenseElems {
				return Undefined, rt.rangeError("Invalid array length")
			}
			out = append(out, v)
			if c := cap(out); c-charged >= 1<<12 {
				if err := rt.chargeMem((c - charged) * int(sizeValue)); err != nil {
					return Undefined, err
				}
				charged = c
			}
			if len(out)&0xffff == 0 {
				if err := rt.checkInterrupt(); err != nil {
					return Undefined, err
				}
			}
		}
	})
	consume("forEach", 1, func(rt *Runtime, src *iterRecord, fn *Object, args []Value) (Value, error) {
		for i := 0; ; i++ {
			v, done, err := srcNext(rt, src)
			if err != nil || done {
				return Undefined, err
			}
			if _, err := rt.call(fn, Undefined, []Value{v, Int(i)}); err != nil {
				return Undefined, closeWith(rt, src, err)
			}
		}
	})
	for _, mode := range []string{"some", "every", "find"} {
		mode := mode
		consume(mode, 1, func(rt *Runtime, src *iterRecord, fn *Object, args []Value) (Value, error) {
			for i := 0; ; i++ {
				v, done, err := srcNext(rt, src)
				if err != nil {
					return Undefined, err
				}
				if done {
					switch mode {
					case "some":
						return valFalse, nil
					case "every":
						return valTrue, nil
					}
					return Undefined, nil
				}
				r, err := rt.call(fn, Undefined, []Value{v, Int(i)})
				if err != nil {
					return Undefined, closeWith(rt, src, err)
				}
				t := toBoolean(r)
				if mode == "every" && !t {
					return valFalse, rt.iteratorClose(src.it)
				}
				if mode != "every" && t {
					if mode == "some" {
						return valTrue, rt.iteratorClose(src.it)
					}
					return v, rt.iteratorClose(src.it)
				}
			}
		})
	}
	consume("reduce", 1, func(rt *Runtime, src *iterRecord, fn *Object, args []Value) (Value, error) {
		var acc Value
		i := 0
		if len(args) > 1 {
			acc = args[1]
		} else {
			v, done, err := srcNext(rt, src)
			if err != nil {
				return Undefined, err
			}
			if done {
				return Undefined, rt.typeError("Reduce of a done iterator with no initial value")
			}
			acc = v
			i = 1
		}
		for ; ; i++ {
			v, done, err := srcNext(rt, src)
			if err != nil {
				return Undefined, err
			}
			if done {
				return acc, nil
			}
			acc, err = rt.call(fn, Undefined, []Value{acc, v, Int(i)})
			if err != nil {
				return Undefined, closeWith(rt, src, err)
			}
		}
	})
	// Iterator.from
	wrapProto := rt.newObjectProto(ip)
	type wrapped struct{ rec *iterRecord }
	rt.defineMethod(wrapProto, "next", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		w, ok := this.objInternal().(*wrapped)
		if !ok {
			return Undefined, rt.badThis("%WrapForValidIteratorPrototype%.next", this)
		}
		return rt.callValue(w.rec.next, w.rec.it, nil)
	})
	rt.defineMethod(wrapProto, "return", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		w, ok := this.objInternal().(*wrapped)
		if !ok {
			return Undefined, rt.badThis("%WrapForValidIteratorPrototype%.return", this)
		}
		m, err := rt.getMethod(w.rec.it, wkey("return"))
		if err != nil {
			return Undefined, err
		}
		if m == nil {
			return rt.iterResult(Undefined, true).Value(), nil
		}
		return rt.call(m, w.rec.it, nil)
	})
	rt.defineMethod(ctor, "from", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		var rec *iterRecord
		if o.kind == KindString {
			it, next, err := rt.vm.getIterator(o, false)
			if err != nil {
				return Undefined, err
			}
			rec = &iterRecord{it: it, next: next}
		} else {
			if o.kind != KindObject {
				return Undefined, rt.typeError("Iterator.from called on non-object")
			}
			m, err := rt.getMethod(o, SymKey(SymIterator))
			if err != nil {
				return Undefined, err
			}
			if m == nil {
				rec, err = rt.getIteratorDirect(o)
			} else {
				var it, next Value
				it, next, err = rt.vm.getIterator(o, false)
				rec = &iterRecord{it: it, next: next}
			}
			if err != nil {
				return Undefined, err
			}
		}
		if rec.it.kind == KindObject {
			isIt, err := rt.ordinaryHasInstance(ctor.Value(), rec.it)
			if err != nil {
				return Undefined, err
			}
			if isIt {
				return rec.it, nil
			}
		}
		rt.alloc(allocObject)
		return (&Object{shape: rt.emptyShape, proto: wrapProto, internal: &wrapped{rec}}).Value(), nil
	})
}

func (v Value) objInternal() any {
	if v.kind != KindObject {
		return nil
	}
	return v.obj().internal
}

func (g *Object) shapeLookupCtor(name string) *Object {
	if v, ok := g.getOwnDataNoSide(wkey(name)); ok && v.kind == KindObject {
		return v.obj()
	}
	return nil
}

var _ = strings.TrimSpace
