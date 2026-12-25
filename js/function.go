package js

type funcKind uint8

const (
	fkNative funcKind = iota
	fkClosure
	fkBound
	fkProxy
)

type nativeFn func(rt *Runtime, this Value, args []Value, newTarget *Object) (Value, error)

// NativeFunc is the signature of Go functions callable from JS.
type NativeFunc func(rt *Runtime, this Value, args []Value) (Value, error)

type funcData struct {
	kind      funcKind
	plain     bool   // closure callable inline by the VM
	instSlots uint8  // constructors: named properties instances end up with (slots presizing)
	fast      uint8  // natives: a builtin opCall runs directly (vm_fastcall.go)
	noFrame   bool   // natives: not shown in stack traces (stacktrace.go)
	builtinID uint16 // 1-based index in Runtime.builtins for initRealm built-ins
	native    nativeFn
	code      *FuncCode
	env       *Env
	home      *Object
	fields    *Object    // class instance field initializer
	lexFunc   *Object    // arrows: enclosing non-arrow function
	bound     *boundFunc // fkBound
	hostClass *Class
}

// boundFunc is the state of a bound function exotic object.
type boundFunc struct {
	target *Object
	this   Value
	args   []Value
}

func arg(args []Value, i int) Value {
	if i < len(args) {
		return args[i]
	}
	return Undefined
}

// newNativeFunc creates a builtin function object.
func (rt *Runtime) newNativeFunc(name string, length int, fn nativeFn) *Object {
	rt.alloc(allocObject)
	rt.nNative++
	o := &Object{shape: rt.emptyShape, proto: rt.functionProto, class: classFunction, flags: ofCallable}
	o.fn = &funcData{kind: fkNative, native: fn}
	if rt.inInit && len(rt.builtins) < 0xffff {
		rt.builtins = append(rt.builtins, o)
		o.fn.builtinID = uint16(len(rt.builtins))
	}
	o.addSlot(wkey("length"), pConfigurable, Int(length))
	o.addSlot(wkey("name"), pConfigurable, wstr(name))
	return o
}

// newNativeCtor creates a builtin constructor with a prototype object.
func (rt *Runtime) newNativeCtor(name string, length int, fn nativeFn, proto *Object) *Object {
	o := rt.newNativeFunc(name, length, fn)
	o.flags |= ofConstructor
	if proto != nil {
		o.addSlot(wkey("prototype"), 0, proto.Value())
		proto.setOwn(wkey("constructor"), o.Value(), pWritable|pConfigurable)
	}
	return o
}

// NewFunction creates a JS function backed by a Go function.
func (rt *Runtime) NewFunction(name string, length int, fn NativeFunc) *Object {
	f := rt.newNativeFunc(name, length, rt.wrapNative(fn))
	f.fn.noFrame = true // host functions have no frame in stack traces
	return f
}

// defineMethod installs a non-enumerable builtin method.
func (rt *Runtime) defineMethod(o *Object, name string, length int, fn nativeFn) *Object {
	f := rt.newNativeFunc(name, length, fn)
	o.setOwn(wkey(name), f.Value(), pWritable|pConfigurable)
	return f
}

func (rt *Runtime) defineMethodSym(o *Object, sym *Symbol, name string, length int, fn nativeFn) *Object {
	f := rt.newNativeFunc(name, length, fn)
	o.setOwn(SymKey(sym), f.Value(), pWritable|pConfigurable)
	return f
}

func (rt *Runtime) defineGetter(o *Object, name string, fn nativeFn) {
	g := rt.newNativeFunc("get "+name, 0, fn)
	o.setOwnAccessor(wkey(name), g, nil, pConfigurable)
}

func (rt *Runtime) defineGetterSym(o *Object, sym *Symbol, name string, fn nativeFn) {
	g := rt.newNativeFunc("get "+name, 0, fn)
	o.setOwnAccessor(SymKey(sym), g, nil, pConfigurable)
}

func (rt *Runtime) defineAccessorPair(o *Object, name string, get, set nativeFn) {
	g := rt.newNativeFunc("get "+name, 0, get)
	var s *Object
	if set != nil {
		s = rt.newNativeFunc("set "+name, 1, set)
	}
	o.setOwnAccessor(wkey(name), g, s, pConfigurable)
}

// makeClosure instantiates a compiled function.
// closureShapeSet holds the shapes every closure starts with.
type closureShapeSet struct {
	lenName   *Shape // length, name
	withProto *Shape // length, name, prototype
	protoLazy *Shape // length, name, prototype not created yet (lazyProto)
	protoObj  *Shape // a constructor's prototype object: constructor
	lazy      Value  // the protoLazy placeholder of this Runtime
}

func (rt *Runtime) closureShapes() *closureShapeSet {
	if rt.clShapes == nil {
		ln := rt.emptyShape.withProp(wkey("length"), pConfigurable).withProp(wkey("name"), pConfigurable)
		rt.clShapes = &closureShapeSet{
			lenName:   ln,
			withProto: ln.withProp(wkey("prototype"), pWritable),
			protoLazy: ln.withProp(wkey("prototype"), pWritable|pAccessor|pLazy),
			protoObj:  rt.emptyShape.withProp(wkey("constructor"), pWritable|pConfigurable),
			lazy:      Value{kind: kindAccessor, ref: &lazyProto{rt: rt}},
		}
	}
	return rt.clShapes
}

// ctorPrototype returns the own "prototype" data property of the
// constructor fo for an inline [[Construct]] (getOwnDataNoSide). The slot
// is cached per shape: ordinary functions share closureShapes().withProto
// and class constructors a few shapes, so this avoids a lookup per new.
func (rt *Runtime) ctorPrototype(fo *Object) (Value, bool) {
	sh := fo.shape
	c := &rt.ctorProto
	for i := range c.shape {
		if c.shape[i] == sh && c.ver[i] == sh.version {
			return fo.slots[c.slot[i]], true
		}
	}
	if cs := rt.clShapes; cs != nil && sh == cs.protoLazy {
		// first new of a function whose prototype was not needed so far
		v := rt.funcPrototype(fo)
		fo.slots[2], fo.shape = v, cs.withProto
		return v, true
	}
	k := wkey("prototype")
	s := sh.lookup(k)
	if s < 0 || sh.props[s].flags&pAccessor != 0 || fo.ex != nil {
		return fo.getOwnDataNoSide(k)
	}
	if !sh.dict {
		i := c.next % uint8(len(c.shape))
		c.next = i + 1
		c.shape[i], c.ver[i], c.slot[i] = sh, sh.version, int32(s)
	}
	return fo.slots[s], true
}

// ctorProtoCache is the per-shape slot cache of ctorPrototype.
type ctorProtoCache struct {
	shape [2]*Shape
	ver   [2]uint32
	slot  [2]int32
	next  uint8
}

// Closures are allocated as one block: the function object, its own
// slots (length, name[, prototype]) and its funcData.
type (
	closure2 struct {
		o  Object
		s  [2]Value // must follow o (ofInline2)
		fd funcData
	}
	closure4 struct {
		o  Object
		s  [4]Value // must follow o (ofInline4)
		fd funcData
	}
)

func (rt *Runtime) makeClosure(code *FuncCode, env *Env, creator *Object) *Object {
	rt.alloc(allocClosure)
	proto := rt.functionProto
	switch {
	case code.isGen && code.isAsync:
		proto = rt.asyncGeneratorFunctionProto
	case code.isGen:
		proto = rt.generatorFunctionProto
	case code.isAsync:
		proto = rt.asyncFunctionProto
	}
	sh := rt.closureShapes()
	if code.nameVal.kind != KindString {
		code.nameVal = wstr(code.name)
	}
	isCtor := code.kind == 0 && !code.isArrow && !code.isGen && !code.isAsync || code.isClassCtor
	var o *Object
	var fd *funcData
	if isCtor || code.isGen {
		x := &closure4{}
		o, fd = &x.o, &x.fd
		o.slots = x.s[:3]
		o.flags = ofInline4
	} else {
		x := &closure2{}
		o, fd = &x.o, &x.fd
		o.slots = x.s[:2]
		o.flags = ofInline2
	}
	o.shape, o.proto, o.class = rt.emptyShape, proto, classFunction
	o.flags |= ofCallable
	fd.kind, fd.code, fd.env = fkClosure, code, env
	fd.plain = !code.isGen && !code.isAsync && !code.isClassCtor
	if code.isArrow && creator != nil {
		if creator.fn != nil && creator.fn.code != nil && creator.fn.code.isArrow {
			fd.lexFunc = creator.fn.lexFunc
		} else {
			fd.lexFunc = creator
		}
	}
	o.fn = fd
	if code.isClassCtor {
		o.flags |= ofClassCtor
	}
	if isCtor {
		o.flags |= ofConstructor
	}
	if isCtor && !code.isClassCtor || code.isGen {
		// the prototype object is created when first needed (lazyProto):
		// most functions are never constructed nor asked for it
		o.shape = sh.protoLazy
		o.slots[0], o.slots[1], o.slots[2] = Int(code.length), code.nameVal, sh.lazy
	} else {
		o.shape = sh.lenName
		o.slots = o.slots[:2]
		o.slots[0], o.slots[1] = Int(code.length), code.nameVal
	}
	return o
}

// lazyProto stands in a function's "prototype" slot (shape protoLazy or
// one grown from it) until the property is read, described, or needed by
// new or instanceof: see lazyprop.go. One per Runtime.
type lazyProto struct{ rt *Runtime }

// funcPrototype creates the prototype object of the ordinary or
// generator function o: what makeClosure used to create eagerly.
func (rt *Runtime) funcPrototype(o *Object) Value {
	fd := o.fn
	if fd == nil || fd.code == nil {
		return Undefined
	}
	if fd.code.isGen {
		gp := rt.generatorProto
		if fd.code.isAsync {
			gp = rt.asyncGeneratorProto
		}
		return rt.newObjectProto(gp).Value()
	}
	rt.alloc(allocObject)
	p := newObjectSlots(rt.closureShapes().protoObj, rt.objectProto, 1)
	p.slots = append(p.slots, o.Value())
	return p.Value()
}

// protoResolved gives o, whose lazy "prototype" in slot s got its value,
// the shape with an ordinary data property there. Closures share
// protoLazy and switch to withProto; one that got more properties since
// is moved to the same chain grown from withProto. It reports false when
// the caller has to use a dictionary instead.
func (rt *Runtime) protoResolved(o *Object, s int) bool {
	sh := rt.closureShapes()
	cur := o.shape
	if cur == sh.protoLazy {
		o.shape = sh.withProto
		return true
	}
	const lazyAt = 2 // slot of prototype in protoLazy
	if cur.dict || s != lazyAt || len(cur.props) <= lazyAt || len(cur.props) > 24 || cur.props[lazyAt] != sh.protoLazy.props[lazyAt] ||
		cur.props[0] != sh.protoLazy.props[0] || cur.props[1] != sh.protoLazy.props[1] {
		return false
	}
	ns := sh.withProto
	for _, p := range cur.props[lazyAt+1:] {
		ns = ns.withProp(p.key, p.flags)
	}
	o.shape = ns
	return true
}

// setFunctionName implements SetFunctionName on a fresh function.
func (rt *Runtime) setFunctionName(f *Object, k PropertyKey, prefix string) {
	var name *jsString
	if k.sym != nil {
		if k.sym.desc == nil {
			name = emptyString
		} else {
			b := newStringBuilder()
			b.appendASCII("[")
			b.appendStr(k.sym.desc)
			b.appendASCII("]")
			name = b.String()
		}
	} else {
		name = newFlatString(k.name)
	}
	if prefix != "" {
		name = concatStrings(newFlatString(prefix+" "), name)
	}
	if s := f.shape.lookup(wkey("name")); s >= 0 {
		f.slots[s] = strVal(name)
		return
	}
	f.setOwn(wkey("name"), strVal(name), pConfigurable)
}

// enterCall increments the call depth, checking limits and interrupts.
func (rt *Runtime) enterCall() error {
	rt.callDepth++
	if rt.callDepth > rt.maxCallDepth {
		rt.callDepth--
		return rt.rangeError("Maximum call stack size exceeded")
	}
	if rt.interruptFlag.Load() != 0 {
		if err := rt.checkInterrupt(); err != nil {
			rt.callDepth--
			return err
		}
	}
	return nil
}

// enterNative charges one level of Go recursion inside a native (a walker
// descending into a nested value, as JSON.stringify and flat do) to the
// call depth; leaveNative must follow on every path. A walker's own depth
// limit is not enough: script called from deep inside the walk (toJSON, a
// getter, a reviver) can start another walk, and so on for every level of
// re-entry the VM allows, multiplying the limits until the Go stack
// overflows, which is fatal. The call depth is the one budget they share.
func (rt *Runtime) enterNative() error {
	if rt.callDepth >= rt.maxCallDepth {
		return rt.rangeError("Maximum call stack size exceeded")
	}
	rt.callDepth++
	return nil
}

func (rt *Runtime) leaveNative() { rt.callDepth-- }

// call implements Call(F, this, args).
func (rt *Runtime) call(fn *Object, this Value, args []Value) (Value, error) {
	fd := fn.fn
	if fd == nil || fn.flags&ofCallable == 0 {
		return Undefined, rt.typeError("%s is not a function", rt.describeValue(fn.Value()))
	}
	switch fd.kind {
	case fkNative:
		if err := rt.enterCall(); err != nil {
			return Undefined, err
		}
		if this.kind == KindObject {
			if h, ok := this.obj().ex.(*hostExotic); ok {
				if fw, ok := h.hooks.(HostCallForwarder); ok {
					if v, handled, err := h.hookForward(rt, fw, fn, args); handled {
						rt.callDepth--
						return v, err
					}
				}
			}
		}
		inNative, inflight := rt.mem.inNative, rt.mem.inflight
		rt.mem.inNative = true
		nn := len(rt.natives)
		rt.natives = append(rt.natives, nativeRec{fn: fn, this: this, depth: int32(len(rt.vm.frames))})
		v, err := fd.native(rt, this, args, nil)
		rt.natives[nn] = nativeRec{}
		rt.natives = rt.natives[:nn]
		rt.mem.inNative, rt.mem.inflight = inNative, inflight
		rt.callDepth--
		return v, err
	case fkClosure:
		code := fd.code
		if code.isClassCtor {
			return Undefined, rt.typeError("Class constructor %s cannot be invoked without 'new'", code.name)
		}
		if code.isGen {
			return rt.startGenerator(fn, this, args)
		}
		if code.isAsync {
			return rt.startAsync(fn, this, args)
		}
		return rt.vm.callClosure(fn, this, args, nil, false)
	case fkBound:
		// Fast path for a single-level bound function with no bound args:
		// avoids allocating the chain and argument slices.
		if b := fd.bound; b.target != nil && (b.target.fn == nil || b.target.fn.kind != fkBound) && len(b.args) == 0 {
			if err := rt.enterCall(); err != nil {
				return Undefined, err
			}
			v, err := rt.call(b.target, b.this, args)
			rt.callDepth--
			return v, err
		}
		// Unwrap bound function chains iteratively into one argument slice to
		// avoid quadratic O(D*K) transient allocations and Go stack growth,
		// while still charging the chain length to rt.callDepth.
		var chain []*boundFunc
		total := len(args)
		cur := fn
		for cur.fn != nil && cur.fn.kind == fkBound {
			b := cur.fn.bound
			if rt.callDepth+len(chain) >= rt.maxCallDepth {
				return Undefined, rt.rangeError("Maximum call stack size exceeded")
			}
			if b.target == nil {
				return Undefined, rt.typeError("not a function")
			}
			if len(b.args) > (1<<24)-total {
				return Undefined, rt.rangeError("Maximum call stack size exceeded")
			}
			total += len(b.args)
			chain = append(chain, b)
			cur = b.target
		}
		if rt.interruptFlag.Load() != 0 {
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
		}
		if total >= 1<<12 {
			if err := rt.chargeMem(total * int(sizeValue)); err != nil {
				return Undefined, err
			}
		}
		all := make([]Value, total)
		off := 0
		for i := len(chain) - 1; i >= 0; i-- {
			off += copy(all[off:], chain[i].args)
		}
		copy(all[off:], args)
		rt.callDepth += len(chain)
		v, err := rt.call(cur, chain[len(chain)-1].this, all)
		rt.callDepth -= len(chain)
		return v, err
	case fkProxy:
		return rt.proxyCall(fn, this, args)
	}
	return Undefined, rt.typeError("not a function")
}

// callValue calls v if callable.
func (rt *Runtime) callValue(v Value, this Value, args []Value) (Value, error) {
	if v.kind != KindObject || !v.obj().isCallable() {
		return Undefined, rt.typeError("%s is not a function", rt.describeValue(v))
	}
	return rt.call(v.obj(), this, args)
}

// construct implements Construct(F, args, newTarget).
func (rt *Runtime) construct(fn *Object, args []Value, newTarget *Object) (Value, error) {
	if !fn.isConstructor() {
		return Undefined, rt.typeError("%s is not a constructor", rt.describeValue(fn.Value()))
	}
	if newTarget == nil {
		newTarget = fn
	}
	fd := fn.fn
	switch fd.kind {
	case fkNative:
		if err := rt.enterCall(); err != nil {
			return Undefined, err
		}
		inNative, inflight := rt.mem.inNative, rt.mem.inflight
		rt.mem.inNative = true
		nn := len(rt.natives)
		rt.natives = append(rt.natives, nativeRec{fn: fn, depth: int32(len(rt.vm.frames)), construct: true})
		v, err := fd.native(rt, Undefined, args, newTarget)
		rt.natives[nn] = nativeRec{}
		rt.natives = rt.natives[:nn]
		rt.mem.inNative, rt.mem.inflight = inNative, inflight
		rt.callDepth--
		return v, err
	case fkClosure:
		code := fd.code
		if code.isDerived {
			return rt.vm.callClosure(fn, empty, args, newTarget, true)
		}
		this, err := rt.ordinaryCreateFromCtor(newTarget, rt.objectProto, classObject)
		if err != nil {
			return Undefined, err
		}
		if n := fd.instSlots; n > 0 && newTarget == fn {
			this.slots = make([]Value, 0, n)
		}
		if fd.fields != nil {
			// the field initializers run as part of the constructor call
			nn := len(rt.natives)
			rt.natives = append(rt.natives, nativeRec{fn: fn, this: this.Value(), depth: int32(len(rt.vm.frames)), construct: true})
			_, err := rt.call(fd.fields, this.Value(), nil)
			rt.truncateNatives(nn)
			if err != nil {
				return Undefined, err
			}
		}
		return rt.vm.callClosure(fn, this.Value(), args, newTarget, true)
	case fkBound:
		if b := fd.bound; b.target != nil && (b.target.fn == nil || b.target.fn.kind != fkBound) && len(b.args) == 0 {
			if err := rt.enterCall(); err != nil {
				return Undefined, err
			}
			if newTarget == fn {
				newTarget = b.target
			}
			v, err := rt.construct(b.target, args, newTarget)
			rt.callDepth--
			return v, err
		}
		var chain []*boundFunc
		total := len(args)
		cur := fn
		for cur.fn != nil && cur.fn.kind == fkBound {
			b := cur.fn.bound
			if rt.callDepth+len(chain) >= rt.maxCallDepth {
				return Undefined, rt.rangeError("Maximum call stack size exceeded")
			}
			if b.target == nil {
				return Undefined, rt.typeError("not a constructor")
			}
			if len(b.args) > (1<<24)-total {
				return Undefined, rt.rangeError("Maximum call stack size exceeded")
			}
			if newTarget == cur {
				newTarget = b.target
			}
			total += len(b.args)
			chain = append(chain, b)
			cur = b.target
		}
		if rt.interruptFlag.Load() != 0 {
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
		}
		if total >= 1<<12 {
			if err := rt.chargeMem(total * int(sizeValue)); err != nil {
				return Undefined, err
			}
		}
		all := make([]Value, total)
		off := 0
		for i := len(chain) - 1; i >= 0; i-- {
			off += copy(all[off:], chain[i].args)
		}
		copy(all[off:], args)
		rt.callDepth += len(chain)
		v, err := rt.construct(cur, all, newTarget)
		rt.callDepth -= len(chain)
		return v, err
	case fkProxy:
		return rt.proxyConstruct(fn, args, newTarget)
	}
	return Undefined, rt.typeError("not a constructor")
}

// boundFunction implements BoundFunctionCreate.
func (rt *Runtime) boundFunction(target *Object, this Value, args []Value) (*Object, error) {
	proto, err := target.getPrototypeOf(rt)
	if err != nil {
		return nil, err
	}
	rt.alloc(allocObject)
	if len(args) > 0 {
		if err := rt.chargeMem(len(args) * int(sizeValue)); err != nil {
			return nil, err
		}
	}
	o := &Object{shape: rt.emptyShape, proto: proto, class: classFunction, flags: ofCallable}
	if target.isConstructor() {
		o.flags |= ofConstructor
	}
	o.fn = &funcData{kind: fkBound, bound: &boundFunc{target: target, this: this, args: append([]Value(nil), args...)}}
	return o, nil
}
