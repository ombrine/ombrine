package js

import (
	"browser/js/internal/wtf8"
)

// Call calls fn with the given this value and arguments.
func (rt *Runtime) Call(fn Value, this Value, args ...Value) (Value, error) {
	return rt.guard(func() (Value, error) {
		if !fn.IsCallable() {
			return Undefined, rt.typeError("%s is not a function", rt.describeValue(fn))
		}
		return rt.call(fn.obj(), this, append([]Value(nil), args...))
	})
}

// Construct calls fn as a constructor (new fn(...args)).
func (rt *Runtime) Construct(fn Value, args ...Value) (Value, error) {
	return rt.guard(func() (Value, error) {
		if fn.kind != KindObject || !fn.obj().isConstructor() {
			return Undefined, rt.typeError("%s is not a constructor", rt.describeValue(fn))
		}
		return rt.construct(fn.obj(), append([]Value(nil), args...), nil)
	})
}

// ConstructWithNewTarget is Reflect.construct(fn, args, newTarget): it
// calls fn as a constructor with an explicit new.target (nil means fn).
// Both must be constructors.
func (rt *Runtime) ConstructWithNewTarget(fn Value, newTarget *Object, args ...Value) (Value, error) {
	return rt.guard(func() (Value, error) {
		if fn.kind != KindObject || !fn.obj().isConstructor() {
			return Undefined, rt.typeError("%s is not a constructor", rt.describeValue(fn))
		}
		if newTarget != nil && !newTarget.isConstructor() {
			return Undefined, rt.typeError("%s is not a constructor", rt.describeValue(newTarget.Value()))
		}
		return rt.construct(fn.obj(), append([]Value(nil), args...), newTarget)
	})
}

// ConstructorFunc is a native function that may be called as a
// constructor. newTarget is the new.target of the call: nil for a plain
// call, the constructor itself (or a subclass, or whatever Reflect.construct
// passed) for `new`.
type ConstructorFunc func(rt *Runtime, this Value, args []Value, newTarget *Object) (Value, error)

// NewConstructor creates a native function that can be called with `new`.
// For a construct call, this is undefined and newTarget is non-nil; fn
// creates and returns the new object (rt.PrototypeFromNewTarget gives the
// prototype it should get). Returning a non-object from a construct call
// is a TypeError. A "prototype" property is not created: define one with
// DefineDataProperty if needed.
func (rt *Runtime) NewConstructor(name string, length int, fn ConstructorFunc) *Object {
	f := rt.newNativeFunc(name, length, func(rt *Runtime, this Value, args []Value, nt *Object) (v Value, err error) {
		vm := rt.vm
		frames, sp, handlers, depth, reentry := len(vm.frames), vm.sp, len(vm.handlers), rt.callDepth, vm.reentry
		natives := len(rt.natives)
		defer func() {
			if r := recover(); r != nil {
				vm.truncateFrames(frames)
				rt.truncateNatives(natives)
				vm.sp = sp
				vm.handlers = vm.handlers[:handlers]
				rt.callDepth = depth
				vm.reentry = reentry
				v = Undefined
				if ie, ok := r.(*InterruptedError); ok {
					err = ie
					return
				}
				err = rt.internalError(r)
			}
		}()
		v, err = fn(rt, this, args, nt)
		if err == nil && nt != nil && v.kind != KindObject {
			return Undefined, rt.typeError("%s constructor did not return an object", name)
		}
		return v, err
	})
	f.fn.noFrame = true
	f.flags |= ofConstructor
	return f
}

// PrototypeFromNewTarget returns newTarget.prototype if it is an object,
// else def (GetPrototypeFromConstructor). Use it in a ConstructorFunc so
// that subclasses get the right prototype.
func (rt *Runtime) PrototypeFromNewTarget(newTarget *Object, def *Object) (*Object, error) {
	var p *Object
	_, err := rt.guard(func() (Value, error) {
		var err error
		p, err = rt.getPrototypeFromCtor(newTarget, def)
		return Undefined, err
	})
	return p, err
}

// IsConstructor reports whether o can be called with new.
func (o *Object) IsConstructor() bool { return o != nil && o.isConstructor() }

// nilObjectError is the error for API calls made on a nil *Object.
func (rt *Runtime) nilObjectError() error {
	return rt.typeError("Cannot use a nil object")
}

// guardErr is guard for functions that only return an error.
func (rt *Runtime) guardErr(f func() error) error {
	_, err := rt.guard(func() (Value, error) { return Undefined, f() })
	return err
}

// Get reads a property (invoking getters / proxy traps).
func (o *Object) Get(rt *Runtime, key string) (Value, error) {
	return rt.guard(func() (Value, error) {
		if o == nil {
			return Undefined, rt.nilObjectError()
		}
		return o.get(rt, StrKey(key), o.Value())
	})
}

// GetKey reads a property by PropertyKey.
func (o *Object) GetKey(rt *Runtime, key PropertyKey) (Value, error) {
	return rt.guard(func() (Value, error) {
		if o == nil {
			return Undefined, rt.nilObjectError()
		}
		return o.get(rt, key, o.Value())
	})
}

// Set writes a property like a strict-mode assignment.
func (o *Object) Set(rt *Runtime, key string, v Value) error {
	return rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		return rt.setProp(o, StrKey(key), v)
	})
}

// SetKey writes a property by PropertyKey.
func (o *Object) SetKey(rt *Runtime, key PropertyKey, v Value) error {
	return rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		return rt.setProp(o, key, v)
	})
}

// Delete removes a property; reports whether it was deleted.
func (o *Object) Delete(rt *Runtime, key string) (bool, error) {
	var ok bool
	err := rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.deleteProp(rt, StrKey(key))
		return err
	})
	return ok, err
}

// Has reports whether the property exists on o or its prototype chain.
func (o *Object) Has(rt *Runtime, key string) (bool, error) {
	var ok bool
	err := rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.hasProperty(rt, StrKey(key))
		return err
	})
	return ok, err
}

// Keys returns the object's own enumerable string keys.
func (o *Object) Keys(rt *Runtime) ([]string, error) {
	var out []string
	err := rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		l, err := rt.enumerableOwn(o, 0)
		if err != nil {
			return err
		}
		for _, v := range l {
			out = append(out, v.str().GoString())
		}
		return nil
	})
	return out, err
}

// DefineDataProperty defines (or redefines) an own data property without
// invoking user code. Failures (non-configurable conflicts) are ignored.
func (o *Object) DefineDataProperty(key string, v Value, writable, enumerable, configurable bool) {
	if o == nil {
		return
	}
	k := StrKey(key)
	d := dataDesc(v, writable, enumerable, configurable)
	if o.ex == nil {
		if o.class == classArray && key == "length" {
			return
		}
		if _, ok := o.ordinaryGetOwn(k); !ok && o.extensible() {
			if idx, isIdx := arrayIndex(k.name); isIdx && o.class == classArray && idx >= o.alen {
				o.alen = idx + 1
			}
			o.storeNewPropNoCheck(k, flagsOf(writable, enumerable, configurable), v)
			return
		}
	}
	defer func() { recover() }()
	o.defineOwnProperty(nil, k, d)
}

// DefineAccessor defines an own accessor property.
func (o *Object) DefineAccessor(key string, get, set *Object, enumerable, configurable bool) {
	if o == nil {
		return
	}
	d := PropertyDescriptor{HasGet: true, HasSet: true, Enumerable: enumerable, HasEnumerable: true, Configurable: configurable, HasConfigurable: true}
	if get != nil {
		d.Get = get.Value()
	}
	if set != nil {
		d.Set = set.Value()
	}
	defer func() { recover() }()
	o.defineOwnProperty(nil, StrKey(key), d)
}

func (o *Object) storeNewPropNoCheck(k PropertyKey, f propFlags, v Value) {
	if i, ok := arrayIndex(k.name); ok && k.sym == nil {
		if o.flags&ofProtoWatched != 0 {
			o.invalidateWatchedProto()
		}
		if f == pDefault && o.flags&ofNoElems == 0 && int(i) == len(o.elems) && i < maxDenseElems {
			o.elems = append(o.elems, v)
			return
		}
		if len(o.elems) > 0 {
			o.moveElemsToShape()
		}
		o.flags |= ofNoElems
	}
	o.addSlot(k, f, v)
}

// SetPrototype sets o's prototype without invoking user code.
func (o *Object) SetPrototype(p *Object) bool { return o != nil && o.ordinarySetPrototypeOf(p) }

// IsArray reports whether o is an Array.
func (o *Object) IsArray() bool { return o != nil && o.class == classArray }

// IsFunction reports whether o is callable.
func (o *Object) IsFunction() bool { return o != nil && o.isCallable() }

// Len returns the length of an array (0 for other objects).
func (o *Object) Len() int {
	if o != nil && o.class == classArray {
		return int(o.alen)
	}
	return 0
}

// Index returns element i of an array-like object.
func (o *Object) Index(rt *Runtime, i int) (Value, error) {
	return rt.guard(func() (Value, error) {
		if o == nil {
			return Undefined, rt.nilObjectError()
		}
		return rt.getIdx(o, int64(i))
	})
}

// ---- strings ----

// StringValue on a Value returns its Go (UTF-8) form; ToGoString converts any value.
func (rt *Runtime) ToGoString(v Value) string {
	s, err := rt.ToString(v)
	if err != nil {
		return ""
	}
	return s
}

// StringFromUTF16 creates a JS string from UTF-16 code units.
func StringFromUTF16(u []uint16) Value {
	return strVal(newStringFromUnits(append([]uint16(nil), u...)))
}

// UTF16 returns the UTF-16 code units of a string value (nil otherwise).
func (v Value) UTF16() []uint16 {
	if v.kind != KindString {
		return nil
	}
	return append([]uint16(nil), v.str().units()...)
}

// ---- host classes ----

// ClassDef describes a host (DOM) class.
type ClassDef struct {
	Name        string
	Parent      *Class
	Constructor NativeFunc // nil => "Illegal constructor"
	Length      int
}

// Class is a host class: constructor + prototype whose instances carry a
// Go value.
type Class struct {
	rt    *Runtime
	def   ClassDef
	ctor  *Object
	proto *Object
}

// ConstructorLast makes the class prototype list its "constructor"
// property after the members it has now, as Blink installs an
// interface's constructor after its attributes and operations (properties
// added later come after it). Call it once the members are defined.
func (c *Class) ConstructorLast() {
	p := c.proto
	if p.ex != nil || p.class != classHost {
		return
	}
	p.flags |= ofCtorLast | ofKeyOrder
	p.alen = uint32(len(p.shape.props)) // unused by non-arrays: see ordinaryOwnKeys
}

// DefineClass creates a host class. The constructor is not installed on
// the global object; use Global().DefineDataProperty for that.
func (rt *Runtime) DefineClass(def ClassDef) *Class {
	c := &Class{rt: rt, def: def}
	parentProto := rt.objectProto
	parentCtor := rt.functionProto
	if def.Parent != nil {
		parentProto = def.Parent.proto
		parentCtor = def.Parent.ctor
	}
	c.proto = rt.newObjectProto(parentProto)
	c.proto.class = classHost
	c.ctor = rt.newNativeFunc(def.Name, def.Length, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if c.def.Constructor == nil {
			if nt != nil {
				return Undefined, rt.typeError("Failed to construct '%s': Illegal constructor", c.def.Name)
			}
			return Undefined, rt.typeError("Illegal constructor")
		}
		if nt == nil {
			return Undefined, rt.typeError("Failed to construct '%s': Please use the 'new' operator, this DOM object constructor cannot be called as a function.", c.def.Name)
		}
		proto, err := rt.getPrototypeFromCtor(nt, c.proto)
		if err != nil {
			return Undefined, err
		}
		rt.alloc(allocObject)
		obj := &Object{shape: rt.emptyShape, proto: proto, class: classHost}
		obj.fn = nil
		r, err := c.def.Constructor(rt, obj.Value(), args)
		if err != nil {
			return Undefined, err
		}
		if r.kind == KindObject {
			if r.obj() != obj && proto != c.proto && r.obj().proto == c.proto {
				// subclass construction: keep the subclass prototype
				r.obj().proto = proto
			}
			return r, nil
		}
		return obj.Value(), nil
	})
	c.ctor.flags |= ofConstructor
	c.ctor.fn.noFrame = true
	c.ctor.fn.hostClass = c
	c.ctor.proto = parentCtor
	c.ctor.setOwn(wkey("prototype"), c.proto.Value(), 0)
	c.proto.setOwn(wkey("constructor"), c.ctor.Value(), pWritable|pConfigurable)
	c.proto.setOwn(SymKey(SymToStringTag), strVal(newStringFromGo(def.Name)), pConfigurable)
	if rt.hostClasses == nil {
		rt.hostClasses = map[*Class]bool{}
	}
	rt.hostClasses[c] = true
	return c
}

// Prototype returns the class prototype object.
func (c *Class) Prototype() *Object { return c.proto }

// Ctor returns the constructor function.
func (c *Class) Ctor() *Object { return c.ctor }

// Name returns the class name.
func (c *Class) Name() string { return c.def.Name }

func (rt *Runtime) wrapNative(fn NativeFunc) nativeFn {
	return func(rt *Runtime, this Value, args []Value, _ *Object) (v Value, err error) {
		vm := rt.vm
		frames, sp, handlers, depth, reentry := len(vm.frames), vm.sp, len(vm.handlers), rt.callDepth, vm.reentry
		natives := len(rt.natives)
		defer func() {
			if r := recover(); r != nil {
				vm.truncateFrames(frames)
				rt.truncateNatives(natives)
				vm.sp = sp
				vm.handlers = vm.handlers[:handlers]
				rt.callDepth = depth
				vm.reentry = reentry
				v = Undefined
				if ie, ok := r.(*InterruptedError); ok {
					err = ie
					return
				}
				err = rt.internalError(r)
			}
		}()
		return fn(rt, this, args)
	}
}

// Method adds a prototype method.
func (c *Class) Method(name string, length int, fn NativeFunc) {
	c.rt.defineMethod(c.proto, name, length, c.rt.wrapNative(fn))
}

// Accessor adds a prototype accessor property (set may be nil).
func (c *Class) Accessor(name string, get NativeFunc, set NativeFunc) {
	rt := c.rt
	var g, s *Object
	if get != nil {
		g = rt.newNativeFunc("get "+name, 0, rt.wrapNative(get))
		g.fn.noFrame = true
	}
	if set != nil {
		s = rt.newNativeFunc("set "+name, 1, rt.wrapNative(set))
		s.fn.noFrame = true
	}
	c.proto.setOwnAccessor(StrKey(name), g, s, pEnumerable|pConfigurable)
}

// StaticMethod adds a method on the constructor.
func (c *Class) StaticMethod(name string, length int, fn NativeFunc) {
	c.rt.defineMethod(c.ctor, name, length, c.rt.wrapNative(fn))
}

// Constant defines a read-only constant on both constructor and prototype.
func (c *Class) Constant(name string, v Value) {
	c.ctor.setOwn(StrKey(name), v, pEnumerable)
	c.proto.setOwn(StrKey(name), v, pEnumerable)
}

// InstanceOf reports whether o is an instance of class c (prototype chain).
func (c *Class) InstanceOf(o *Object) bool {
	if c == nil || o == nil {
		return false
	}
	for p, depth := o.proto, 0; p != nil && depth < 10000; p, depth = p.proto, depth+1 {
		if p == c.proto {
			return true
		}
		if p.ex != nil {
			if _, ok := p.ex.(*proxyHandler); ok {
				return false
			}
			if h, ok := p.ex.(*hostExotic); ok && h.meta != nil {
				return false
			}
		}
	}
	return false
}

// NewHostObject creates an instance of c carrying host.
func (rt *Runtime) NewHostObject(c *Class, host any) *Object {
	rt.alloc(allocObject)
	o := &Object{shape: rt.emptyShape, proto: rt.objectProto, class: classHost, x: &objExtra{host: host}}
	if c != nil {
		o.proto = c.proto
	}
	return o
}

// MarkHTMLDDA gives o the [[IsHTMLDDA]] internal slot (Annex B.3.6), as
// document.all has: typeof o is "undefined", ToBoolean(o) is false and
// o == null / o == undefined are true, while property access works as
// usual. A non-nil call makes o callable (WebIDL legacycaller); typeof
// stays "undefined". Mark an object before script can see it.
func (o *Object) MarkHTMLDDA(rt *Runtime, call NativeFunc) {
	o.flags |= ofHTMLDDA
	if call != nil && o.fn == nil {
		o.fn = &funcData{kind: fkNative, native: rt.wrapNative(call)}
		o.flags |= ofCallable
	}
}

// IsHTMLDDA reports whether o has the [[IsHTMLDDA]] internal slot.
func (o *Object) IsHTMLDDA() bool { return o != nil && o.flags&ofHTMLDDA != 0 }

// SetHostHooks gives an existing object (typically a function made by
// NewFunction or NewConstructor) the dynamic properties of hooks, as
// NewExoticObject does for new host objects: hooks answer first and the
// object's own properties are the fallback. It reports false, changing
// nothing, if o already has exotic behaviour (array, proxy, host hooks,
// ...). Set the hooks before script can see o.
func (o *Object) SetHostHooks(hooks HostHooks) bool {
	if o == nil || hooks == nil || o.flags&ofExotic != 0 || o.class == classArray {
		return false
	}
	o.setExotic(newHostExotic(hooks))
	if o.flags&ofProtoWatched != 0 {
		o.invalidateWatchedProto()
	}
	return true
}

// HostArrayHooks is an optional extension of HostHooks: an exotic host
// object whose hooks implement it and report true counts as an array for
// IsArray (Array.isArray, JSON.stringify, concat spreading, flat, ...), as
// a Proxy of an Array does. A cross-realm proxy of another window's Array
// uses it.
type HostArrayHooks interface {
	IsArray() bool
}

// HostHooks lets host objects expose dynamic properties.
type HostHooks interface {
	GetOwn(rt *Runtime, key PropertyKey) (v Value, ok bool, err error)
	SetOwn(rt *Runtime, key PropertyKey, v Value) (handled bool, err error)
	Delete(rt *Runtime, key PropertyKey) (handled bool, err error)
	OwnKeys(rt *Runtime) []PropertyKey
}

// HostDefineHooks is an optional HostHooks extension: DefineOwn handles
// [[DefineOwnProperty]] for keys the object does not hold itself, with
// the full descriptor (Object.freeze and Object.defineProperty on a
// forwarding proxy change the attributes of the target's property).
// handled false falls back to the default (a value-only descriptor goes
// to SetOwn, anything else defines an ordinary own property); ok is the
// [[DefineOwnProperty]] result. PreventExtensions is called by
// [[PreventExtensions]] before the object itself becomes non-extensible.
// SetIntegrity runs Object.freeze (frozen) or Object.seal for the whole
// object (the target's keys, non-enumerable ones included); the object
// itself is then made non-extensible.
type HostDefineHooks interface {
	DefineOwn(rt *Runtime, key PropertyKey, d PropertyDescriptor) (handled, ok bool, err error)
	PreventExtensions(rt *Runtime) (bool, error)
	SetIntegrity(rt *Runtime, frozen bool) (bool, error)
}

// SetIntegrity runs SetIntegrityLevel(o, frozen ? frozen : sealed).
func (o *Object) SetIntegrity(rt *Runtime, frozen bool) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var e error
		ok, e = rt.setIntegrity(o, frozen)
		return e
	})
	return ok, err
}

// PreventExtensions runs o.[[PreventExtensions]]().
func (o *Object) PreventExtensions(rt *Runtime) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var e error
		ok, e = o.preventExtensions(rt)
		return e
	})
	return ok, err
}

// HostCallForwarder is an optional HostHooks extension for objects that
// stand for an object of another Runtime: ForwardNative is called before
// a native function runs with the object as `this`. handled true replaces
// the call (the forwarder runs the matching built-in of the target's own
// Runtime on the target: brand checks such as WeakMap.prototype.get's then
// see the real object); false runs fn as usual.
type HostCallForwarder interface {
	ForwardNative(rt *Runtime, fn *Object, args []Value) (v Value, handled bool, err error)
}

// MatchingBuiltin returns rt's pristine built-in function corresponding to
// fn (a non-constructor, non-eval built-in created during other's realm
// initialization), or nil if fn is not such a built-in of other. A
// cross-realm HostCallForwarder uses this so forwarding never reads a
// page-replaceable global or prototype property.
func (rt *Runtime) MatchingBuiltin(other *Runtime, fn *Object) *Object {
	if rt == nil || other == nil || fn == nil || fn.fn == nil {
		return nil
	}
	id := int(fn.fn.builtinID)
	if id <= 0 || id > len(other.builtins) || other.builtins[id-1] != fn {
		return nil
	}
	if fn == other.evalFn || fn.flags&ofConstructor != 0 {
		return nil
	}
	if len(rt.builtins) != len(other.builtins) {
		// realms initialized differently: indexes may not correspond
		return nil
	}
	return rt.builtins[id-1]
}

// DefineOwnProperty runs o.[[DefineOwnProperty]](key, d) (no exception
// when it returns false).
//
// DefineOwnProperty, PreventExtensions and SetIntegrity run inside guard,
// like the other entry points that can run script (a proxy trap, a host
// hook): an API call nested in them (a trap that reads a property through
// another realm, which calls back into rt) must not see rt as idle when
// it returns, or exitAPI would reset the native call records of the call
// still running here.
func (o *Object) DefineOwnProperty(rt *Runtime, key PropertyKey, d PropertyDescriptor) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var e error
		ok, e = o.defineOwnProperty(rt, key, d)
		return e
	})
	return ok, err
}

// GetOwnProperty runs o.[[GetOwnProperty]](key) without walking the
// prototype chain.
func (o *Object) GetOwnProperty(rt *Runtime, key PropertyKey) (PropertyDescriptor, bool, error) {
	var d PropertyDescriptor
	var ok bool
	err := rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		d, ok, err = o.getOwnProperty(rt, key)
		return err
	})
	return d, ok, err
}

type hostExotic struct {
	hooks HostHooks
	meta  HostMetaHooks // hooks, when they answer every internal method (hostmeta.go)
}

// NewExoticObject creates a host object whose own properties are partly
// provided by hooks.
func (rt *Runtime) NewExoticObject(c *Class, host any, hooks HostHooks) *Object {
	o := rt.NewHostObject(c, host)
	if hooks != nil {
		o.setExotic(newHostExotic(hooks))
	}
	return o
}

func (h *hostExotic) hookGet(rt *Runtime, k PropertyKey) (v Value, ok bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ie, isIE := r.(*InterruptedError); isIE {
				err = ie
				return
			}
			err = rt.internalError(r)
		}
	}()
	if err := rt.enterCall(); err != nil {
		return Undefined, false, err
	}
	defer func() { rt.callDepth-- }()
	return h.hooks.GetOwn(rt, k)
}

func (h *hostExotic) getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error) {
	if h.meta != nil {
		return h.metaGetOwn(rt, k)
	}
	v, ok, err := h.hookGet(rt, k)
	if err != nil {
		return PropertyDescriptor{}, false, err
	}
	if ok {
		wr, en, cf := h.hookAttrs(rt, k) // hostattrs.go
		return dataDesc(v, wr, en, cf), true, nil
	}
	d, ok := o.ordinaryGetOwn(k)
	return d, ok, nil
}

func (h *hostExotic) defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if h.meta != nil {
		return h.metaDefineOwn(rt, k, d)
	}
	if dh, ok := h.hooks.(HostDefineHooks); ok {
		if _, own := o.ordinaryGetOwn(k); !own {
			handled, res, err := h.hookDefine(rt, dh, k, d)
			if err != nil || handled {
				return res, err
			}
		}
	}
	if d.HasValue && !d.isAccessor() {
		if _, ok := o.ordinaryGetOwn(k); !ok {
			handled, err := h.hookSet(rt, k, d.Value)
			if err != nil || handled {
				return handled, err
			}
		}
	}
	return rt.ordinaryDefineOwn(o, k, d)
}

func (h *hostExotic) hookDefine(rt *Runtime, dh HostDefineHooks, k PropertyKey, d PropertyDescriptor) (handled, res bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ie, isIE := r.(*InterruptedError); isIE {
				err = ie
				return
			}
			err = rt.internalError(r)
		}
	}()
	if err := rt.enterCall(); err != nil {
		return false, false, err
	}
	defer func() { rt.callDepth-- }()
	return dh.DefineOwn(rt, k, d)
}

func (h *hostExotic) hookForward(rt *Runtime, fw HostCallForwarder, fn *Object, args []Value) (v Value, handled bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ie, isIE := r.(*InterruptedError); isIE {
				v, handled, err = Undefined, true, ie
				return
			}
			v, handled, err = Undefined, true, rt.internalError(r)
		}
	}()
	return fw.ForwardNative(rt, fn, args)
}

func (h *hostExotic) hookIntegrity(rt *Runtime, dh HostDefineHooks, frozen bool) (res bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ie, isIE := r.(*InterruptedError); isIE {
				err = ie
				return
			}
			err = rt.internalError(r)
		}
	}()
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return dh.SetIntegrity(rt, frozen)
}

func (h *hostExotic) hookPreventExtensions(rt *Runtime, dh HostDefineHooks) (res bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ie, isIE := r.(*InterruptedError); isIE {
				err = ie
				return
			}
			err = rt.internalError(r)
		}
	}()
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return dh.PreventExtensions(rt)
}

func (h *hostExotic) hookSet(rt *Runtime, k PropertyKey, v Value) (handled bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ie, isIE := r.(*InterruptedError); isIE {
				err = ie
				return
			}
			err = rt.internalError(r)
		}
	}()
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return h.hooks.SetOwn(rt, k, v)
}

func (h *hostExotic) has(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if h.meta != nil {
		return h.metaHas(rt, k)
	}
	_, ok, err := h.hookGet(rt, k)
	if err != nil || ok {
		return ok, err
	}
	if _, ok := o.ordinaryGetOwn(k); ok {
		return true, nil
	}
	if o.proto == nil {
		return false, nil
	}
	return o.proto.hasProperty(rt, k)
}

func (h *hostExotic) get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if h.meta != nil {
		return h.metaGet(rt, k, recv)
	}
	v, ok, err := h.hookGet(rt, k)
	if err != nil || ok {
		return v, err
	}
	return ordinaryGetFrom(rt, o, k, recv)
}

func (h *hostExotic) set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	if h.meta != nil {
		return h.metaSet(rt, k, v, recv)
	}
	if recv.kind == KindObject && recv.obj() == o {
		if _, own := o.ordinaryGetOwn(k); !own {
			handled, err := h.hookSet(rt, k, v)
			if err != nil || handled {
				return handled, err
			}
		}
	}
	return rt.ordinarySetGeneric(o, k, v, recv)
}

func (h *hostExotic) del(rt *Runtime, o *Object, k PropertyKey) (handled bool, err error) {
	if h.meta != nil {
		return h.metaDelete(rt, k)
	}
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	func() {
		defer func() {
			rt.callDepth--
			if r := recover(); r != nil {
				if ie, ok := r.(*InterruptedError); ok {
					err = ie
					return
				}
				err = rt.internalError(r)
			}
		}()
		handled, err = h.hooks.Delete(rt, k)
	}()
	if err != nil {
		return false, err
	}
	if handled {
		return true, nil
	}
	return o.ordinaryDelete(k), nil
}

func (h *hostExotic) keys(rt *Runtime, o *Object) (keys []PropertyKey, err error) {
	if h.meta != nil {
		return h.metaKeys(rt)
	}
	if err := rt.enterCall(); err != nil {
		return nil, err
	}
	func() {
		defer func() {
			rt.callDepth--
			if r := recover(); r != nil {
				if ie, ok := r.(*InterruptedError); ok {
					err = ie
					return
				}
				err = rt.internalError(r)
			}
		}()
		keys = append(keys, h.hooks.OwnKeys(rt)...)
	}()
	if err != nil {
		return nil, err
	}
	seen := make(map[PropertyKey]bool, len(keys))
	for _, k := range keys {
		seen[k] = true
	}
	for _, k := range o.ordinaryOwnKeys() {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

// ---- misc API ----

// NewSymbol creates a new unique symbol.
func NewSymbol(desc string) *Symbol {
	return &Symbol{desc: newStringFromGo(desc), id: nextSymbolID()}
}

// SymbolValue wraps a symbol as a Value.
func SymbolValue(s *Symbol) Value {
	if s == nil {
		return Undefined
	}
	return symVal(s)
}

// Symbol returns the symbol held by v (nil otherwise).
func (v Value) Symbol() *Symbol {
	if v.kind == KindSymbol {
		return v.sym()
	}
	return nil
}

// StrKeyUTF16 builds a property key from UTF-16 code units.
func StrKeyUTF16(u []uint16) PropertyKey { return PropertyKey{name: wtf8.FromUTF16(u)} }

// IsInterrupted reports whether err is an uncatchable termination.
func IsInterrupted(err error) bool {
	_, ok := err.(*InterruptedError)
	return ok
}
