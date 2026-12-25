package js

// proxyHandler is the exotic behaviour of Proxy objects.
type proxyHandler struct {
	target  *Object
	handler *Object
}

func (p *proxyHandler) check(rt *Runtime, op string) error {
	if p.handler == nil {
		return rt.typeError("Cannot perform '%s' on a proxy that has been revoked", op)
	}
	return nil
}

// trap validates that the proxy is live, snapshots its target and
// handler, then looks up the trap (nil if undefined) on the snapshot
// handler. The lookup can run script (an accessor on the handler) that
// revokes the proxy; as the spec requires, the operation in progress
// keeps using the snapshots for the fallback, the trap call and the
// invariant checks, so callers must never re-read p.target/p.handler.
func (p *proxyHandler) trap(rt *Runtime, name string) (trap, target, handler *Object, err error) {
	if err := p.check(rt, name); err != nil {
		return nil, nil, nil, err
	}
	target, handler = p.target, p.handler
	trap, err = rt.getMethodNamed(handler.Value(), wkey(name))
	if err != nil {
		return nil, nil, nil, err
	}
	return trap, target, handler, nil
}

func (rt *Runtime) proxyEnter() error {
	return rt.enterCall()
}

func (p *proxyHandler) getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return PropertyDescriptor{}, false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "getOwnPropertyDescriptor")
	if err != nil {
		return PropertyDescriptor{}, false, err
	}
	if t == nil {
		return target.getOwnProperty(rt, k)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), k.toValue()})
	if err != nil {
		return PropertyDescriptor{}, false, err
	}
	if res.kind != KindObject && res.kind != KindUndefined {
		return PropertyDescriptor{}, false, rt.typeError("'getOwnPropertyDescriptor' on proxy: trap returned neither object nor undefined for property '%s'", k.String())
	}
	td, tok, err := target.getOwnProperty(rt, k)
	if err != nil {
		return PropertyDescriptor{}, false, err
	}
	if res.kind == KindUndefined {
		if !tok {
			return PropertyDescriptor{}, false, nil
		}
		if !td.Configurable {
			return PropertyDescriptor{}, false, rt.typeError("'getOwnPropertyDescriptor' on proxy: trap returned undefined for property '%s' which is non-configurable in the proxy target", k.String())
		}
		ext, err := target.isExtensibleM(rt)
		if err != nil {
			return PropertyDescriptor{}, false, err
		}
		if !ext {
			return PropertyDescriptor{}, false, rt.typeError("'getOwnPropertyDescriptor' on proxy: trap returned undefined for property '%s' which exists in the non-extensible proxy target", k.String())
		}
		return PropertyDescriptor{}, false, nil
	}
	ext, err := target.isExtensibleM(rt)
	if err != nil {
		return PropertyDescriptor{}, false, err
	}
	rd, err := rt.toPropertyDescriptor(res)
	if err != nil {
		return PropertyDescriptor{}, false, err
	}
	completeDescriptor(&rd)
	if !isCompatibleDescriptor(ext, rd, td, tok) {
		return PropertyDescriptor{}, false, rt.typeError("'getOwnPropertyDescriptor' on proxy: trap returned descriptor for property '%s' that is incompatible with the existing property in the proxy target", k.String())
	}
	if !rd.Configurable {
		if !tok || td.Configurable {
			return PropertyDescriptor{}, false, rt.typeError("'getOwnPropertyDescriptor' on proxy: trap reported non-configurability for property '%s' which is either non-existent or configurable in the proxy target", k.String())
		}
		if rd.HasWritable && !rd.Writable && td.Writable {
			return PropertyDescriptor{}, false, rt.typeError("'getOwnPropertyDescriptor' on proxy: trap reported non-configurable and writable for property '%s' which is non-configurable, non-writable in the proxy target", k.String())
		}
	}
	return rd, true, nil
}

func completeDescriptor(d *PropertyDescriptor) {
	if !d.isAccessor() {
		if !d.HasValue {
			d.Value = Undefined
			d.HasValue = true
		}
		d.HasWritable = true
	} else {
		if !d.HasGet {
			d.Get = Undefined
			d.HasGet = true
		}
		if !d.HasSet {
			d.Set = Undefined
			d.HasSet = true
		}
	}
	d.HasEnumerable = true
	d.HasConfigurable = true
}

// isCompatibleDescriptor implements IsCompatiblePropertyDescriptor.
func isCompatibleDescriptor(ext bool, d PropertyDescriptor, cur PropertyDescriptor, has bool) bool {
	if !has {
		return ext
	}
	if !cur.Configurable {
		if d.HasConfigurable && d.Configurable {
			return false
		}
		if d.HasEnumerable && d.Enumerable != cur.Enumerable {
			return false
		}
		if d.isGeneric() {
			return true
		}
		if d.isAccessor() != cur.isAccessor() {
			return false
		}
		if cur.isAccessor() {
			if d.HasGet && !sameValue(d.Get, cur.Get) {
				return false
			}
			if d.HasSet && !sameValue(d.Set, cur.Set) {
				return false
			}
		} else if !cur.Writable {
			if d.HasWritable && d.Writable {
				return false
			}
			if d.HasValue && !sameValue(d.Value, cur.Value) {
				return false
			}
		}
	}
	return true
}

func (p *proxyHandler) defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "defineProperty")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.defineOwnProperty(rt, k, d)
	}
	descObj := rt.fromPropertyDescriptor(d).Value()
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), k.toValue(), descObj})
	if err != nil {
		return false, err
	}
	if !toBoolean(res) {
		return false, nil
	}
	td, tok, err := target.getOwnProperty(rt, k)
	if err != nil {
		return false, err
	}
	ext, err := target.isExtensibleM(rt)
	if err != nil {
		return false, err
	}
	settingNC := d.HasConfigurable && !d.Configurable
	if !tok {
		if !ext {
			return false, rt.typeError("'defineProperty' on proxy: trap returned truish for adding property '%s'  to the non-extensible proxy target", k.String())
		}
		if settingNC {
			return false, rt.typeError("'defineProperty' on proxy: trap returned truish for defining non-configurable property '%s' which is either non-existent or configurable in the proxy target", k.String())
		}
	} else {
		if !isCompatibleDescriptor(ext, d, td, true) {
			return false, rt.typeError("'defineProperty' on proxy: trap returned truish for adding property '%s'  that is incompatible with the existing property in the proxy target", k.String())
		}
		if settingNC && td.Configurable {
			return false, rt.typeError("'defineProperty' on proxy: trap returned truish for defining non-configurable property '%s' which is either non-existent or configurable in the proxy target", k.String())
		}
		if !td.isAccessor() && !td.Configurable && td.Writable && d.HasWritable && !d.Writable {
			return false, rt.typeError("'defineProperty' on proxy: trap returned truish for defining non-configurable property '%s' which cannot be non-writable, unless there exists a corresponding non-configurable, non-writable own property of the target object.", k.String())
		}
	}
	return true, nil
}

func (p *proxyHandler) has(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "has")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.hasProperty(rt, k)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), k.toValue()})
	if err != nil {
		return false, err
	}
	if !toBoolean(res) {
		td, tok, err := target.getOwnProperty(rt, k)
		if err != nil {
			return false, err
		}
		if tok {
			if !td.Configurable {
				return false, rt.typeError("'has' on proxy: trap returned falsish for property '%s' which exists in the proxy target as non-configurable", k.String())
			}
			ext, err := target.isExtensibleM(rt)
			if err != nil {
				return false, err
			}
			if !ext {
				return false, rt.typeError("'has' on proxy: trap returned falsish for property '%s' but the proxy target is not extensible", k.String())
			}
		}
		return false, nil
	}
	return true, nil
}

func (p *proxyHandler) get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if err := rt.proxyEnter(); err != nil {
		return Undefined, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "get")
	if err != nil {
		return Undefined, err
	}
	if t == nil {
		return target.get(rt, k, recv)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), k.toValue(), recv})
	if err != nil {
		return Undefined, err
	}
	td, tok, err := target.getOwnProperty(rt, k)
	if err != nil {
		return Undefined, err
	}
	if tok && !td.Configurable {
		if !td.isAccessor() && !td.Writable && !sameValue(res, td.Value) {
			return Undefined, rt.typeError("'get' on proxy: property '%s' is a read-only and non-configurable data property on the proxy target but the proxy did not return its actual value (expected '%s' but got '%s')", k.String(), rt.v8Str(td.Value), rt.v8Str(res))
		}
		if td.isAccessor() && td.Get.kind == KindUndefined && res.kind != KindUndefined {
			return Undefined, rt.typeError("'get' on proxy: property '%s' is a non-configurable accessor property on the proxy target and does not have a getter function, but the trap did not return 'undefined' (got '%s')", k.String(), rt.v8Str(res))
		}
	}
	return res, nil
}

func (p *proxyHandler) set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "set")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.set(rt, k, v, recv)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), k.toValue(), v, recv})
	if err != nil {
		return false, err
	}
	if !toBoolean(res) {
		return false, nil
	}
	td, tok, err := target.getOwnProperty(rt, k)
	if err != nil {
		return false, err
	}
	if tok && !td.Configurable {
		if !td.isAccessor() && !td.Writable && !sameValue(v, td.Value) {
			return false, rt.typeError("'set' on proxy: trap returned truish for property '%s' which exists in the proxy target as a non-configurable and non-writable data property with a different value", k.String())
		}
		if td.isAccessor() && td.Set.kind == KindUndefined {
			return false, rt.typeError("'set' on proxy: trap returned truish for property '%s' which exists in the proxy target as a non-configurable and non-writable accessor property without a setter", k.String())
		}
	}
	return true, nil
}

func (p *proxyHandler) del(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "deleteProperty")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.deleteProp(rt, k)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), k.toValue()})
	if err != nil {
		return false, err
	}
	if !toBoolean(res) {
		return false, nil
	}
	td, tok, err := target.getOwnProperty(rt, k)
	if err != nil {
		return false, err
	}
	if tok {
		if !td.Configurable {
			return false, rt.typeError("'deleteProperty' on proxy: trap returned truish for property '%s' which is non-configurable in the proxy target", k.String())
		}
		ext, err := target.isExtensibleM(rt)
		if err != nil {
			return false, err
		}
		if !ext {
			return false, rt.typeError("'deleteProperty' on proxy: trap returned truish for property '%s' but the proxy target is non-extensible", k.String())
		}
	}
	return true, nil
}

func (p *proxyHandler) keys(rt *Runtime, o *Object) ([]PropertyKey, error) {
	if err := rt.proxyEnter(); err != nil {
		return nil, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "ownKeys")
	if err != nil {
		return nil, err
	}
	if t == nil {
		return target.ownKeys(rt)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value()})
	if err != nil {
		return nil, err
	}
	if res.kind != KindObject {
		return nil, rt.typeError("CreateListFromArrayLike called on non-object")
	}
	n, err := rt.lengthOf(res.obj())
	if err != nil {
		return nil, err
	}
	if n > 1<<24 {
		return nil, rt.rangeError("Too many properties")
	}
	if err := rt.chargeKeys(int(n)); err != nil {
		return nil, err
	}
	var keys []PropertyKey
	seen := map[PropertyKey]bool{}
	for i := int64(0); i < n; i++ {
		if err := rt.tick(i); err != nil {
			return nil, err
		}
		v, err := res.obj().getV(rt, idxKey(uint32(i)))
		if err != nil {
			return nil, err
		}
		if v.kind != KindString && v.kind != KindSymbol {
			return nil, rt.typeError("%s is not a valid property name", rt.v8Str(v))
		}
		k, _ := rt.toPropertyKey(v)
		if seen[k] {
			return nil, rt.typeError("'ownKeys' on proxy: trap returned duplicate entries")
		}
		seen[k] = true
		keys = append(keys, k)
	}
	ext, err := target.isExtensibleM(rt)
	if err != nil {
		return nil, err
	}
	tkeys, err := target.ownKeys(rt)
	if err != nil {
		return nil, err
	}
	var configurable, nonconfig []PropertyKey
	for _, k := range tkeys {
		d, ok, err := target.getOwnProperty(rt, k)
		if err != nil {
			return nil, err
		}
		if ok && !d.Configurable {
			nonconfig = append(nonconfig, k)
		} else {
			configurable = append(configurable, k)
		}
	}
	if ext && len(nonconfig) == 0 {
		return keys, nil
	}
	unchecked := map[PropertyKey]bool{}
	for _, k := range keys {
		unchecked[k] = true
	}
	for _, k := range nonconfig {
		if !unchecked[k] {
			return nil, rt.typeError("'ownKeys' on proxy: trap result did not include '%s'", k.String())
		}
		delete(unchecked, k)
	}
	if ext {
		return keys, nil
	}
	for _, k := range configurable {
		if !unchecked[k] {
			return nil, rt.typeError("'ownKeys' on proxy: trap result did not include '%s'", k.String())
		}
		delete(unchecked, k)
	}
	if len(unchecked) > 0 {
		return nil, rt.typeError("'ownKeys' on proxy: trap returned extra keys but proxy target is non-extensible")
	}
	return keys, nil
}

func (p *proxyHandler) getPrototypeOf(rt *Runtime, o *Object) (*Object, error) {
	if err := rt.proxyEnter(); err != nil {
		return nil, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "getPrototypeOf")
	if err != nil {
		return nil, err
	}
	if t == nil {
		return target.getPrototypeOf(rt)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value()})
	if err != nil {
		return nil, err
	}
	if res.kind != KindObject && res.kind != KindNull {
		return nil, rt.typeError("'getPrototypeOf' on proxy: trap returned neither object nor null")
	}
	var proto *Object
	if res.kind == KindObject {
		proto = res.obj()
	}
	ext, err := target.isExtensibleM(rt)
	if err != nil {
		return nil, err
	}
	if ext {
		return proto, nil
	}
	tp, err := target.getPrototypeOf(rt)
	if err != nil {
		return nil, err
	}
	if tp != proto {
		return nil, rt.typeError("'getPrototypeOf' on proxy: proxy target is non-extensible but the trap did not return its actual prototype")
	}
	return proto, nil
}

func (p *proxyHandler) setPrototypeOf(rt *Runtime, o *Object, proto *Object) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "setPrototypeOf")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.setPrototypeOf(rt, proto)
	}
	pv := Null
	if proto != nil {
		pv = proto.Value()
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), pv})
	if err != nil {
		return false, err
	}
	if !toBoolean(res) {
		return false, nil
	}
	ext, err := target.isExtensibleM(rt)
	if err != nil {
		return false, err
	}
	if ext {
		return true, nil
	}
	tp, err := target.getPrototypeOf(rt)
	if err != nil {
		return false, err
	}
	if tp != proto {
		return false, rt.typeError("'setPrototypeOf' on proxy: trap returned truish for setting a new prototype on the non-extensible proxy target")
	}
	return true, nil
}

func (p *proxyHandler) isExtensible(rt *Runtime, o *Object) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "isExtensible")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.isExtensibleM(rt)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value()})
	if err != nil {
		return false, err
	}
	te, err := target.isExtensibleM(rt)
	if err != nil {
		return false, err
	}
	if toBoolean(res) != te {
		return false, rt.typeError("'isExtensible' on proxy: trap result does not reflect extensibility of proxy target (which is '%v')", te)
	}
	return te, nil
}

func (p *proxyHandler) preventExtensions(rt *Runtime, o *Object) (bool, error) {
	if err := rt.proxyEnter(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "preventExtensions")
	if err != nil {
		return false, err
	}
	if t == nil {
		return target.preventExtensions(rt)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value()})
	if err != nil {
		return false, err
	}
	if toBoolean(res) {
		te, err := target.isExtensibleM(rt)
		if err != nil {
			return false, err
		}
		if te {
			return false, rt.typeError("'preventExtensions' on proxy: trap returned truish but the proxy target is extensible")
		}
	}
	return toBoolean(res), nil
}

func (rt *Runtime) proxyCall(fn *Object, this Value, args []Value) (Value, error) {
	p := fn.ex.(*proxyHandler)
	if err := rt.proxyEnter(); err != nil {
		return Undefined, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "apply")
	if err != nil {
		return Undefined, err
	}
	if t == nil {
		return rt.call(target, this, args)
	}
	return rt.call(t, handler.Value(), []Value{target.Value(), this, rt.NewArray(args...).Value()})
}

func (rt *Runtime) proxyConstruct(fn *Object, args []Value, nt *Object) (Value, error) {
	p := fn.ex.(*proxyHandler)
	if err := rt.proxyEnter(); err != nil {
		return Undefined, err
	}
	defer func() { rt.callDepth-- }()
	t, target, handler, err := p.trap(rt, "construct")
	if err != nil {
		return Undefined, err
	}
	if t == nil {
		return rt.construct(target, args, nt)
	}
	res, err := rt.call(t, handler.Value(), []Value{target.Value(), rt.NewArray(args...).Value(), nt.Value()})
	if err != nil {
		return Undefined, err
	}
	if res.kind != KindObject {
		return Undefined, rt.typeError("'construct' on proxy: trap returned non-object ('%s')", rt.v8Str(res))
	}
	return res, nil
}

func (rt *Runtime) proxyCreate(target, handler Value) (*Object, error) {
	if target.kind != KindObject || handler.kind != KindObject {
		return nil, rt.typeError("Cannot create proxy with a non-object as target or handler")
	}
	t := target.obj()
	rt.alloc(allocObject)
	o := &Object{shape: rt.emptyShape, class: classProxy, proto: nil}
	o.setExotic(&proxyHandler{target: t, handler: handler.obj()})
	if t.isCallable() {
		o.flags |= ofCallable
		o.fn = &funcData{kind: fkProxy}
		if t.isConstructor() {
			o.flags |= ofConstructor
		}
	}
	return o, nil
}

func (rt *Runtime) initProxy() {
	ctor := rt.newNativeFunc("Proxy", 2, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Proxy requires 'new'")
		}
		o, err := rt.proxyCreate(arg(args, 0), arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	ctor.flags |= ofConstructor
	rt.proxyCtor = ctor
	rt.defineMethod(ctor, "revocable", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.proxyCreate(arg(args, 0), arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		revoke := rt.newNativeFunc("", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if o != nil {
				ph := o.ex.(*proxyHandler)
				ph.handler = nil
				ph.target = nil
				o = nil
			}
			return Undefined, nil
		})
		res := rt.NewObject()
		res.setOwn(wkey("proxy"), o.Value(), pDefault)
		res.setOwn(wkey("revoke"), revoke.Value(), pDefault)
		return res.Value(), nil
	})
	rt.global.setOwn(wkey("Proxy"), ctor.Value(), pWritable|pConfigurable)
}
