package js

func (rt *Runtime) toObjectArg(v Value) (*Object, error) {
	return rt.ToObject(v)
}

// setIntegrity implements SetIntegrityLevel (sealed or frozen).
func (rt *Runtime) setIntegrity(o *Object, frozen bool) (bool, error) {
	if h, ok := o.ex.(*hostExotic); ok {
		if dh, ok := h.hooks.(HostDefineHooks); ok {
			if ok, err := h.hookIntegrity(rt, dh, frozen); err != nil || !ok {
				return ok, err
			}
			o.flags |= ofNonExtensible
			return true, nil
		}
	}
	ok, err := o.preventExtensions(rt)
	if err != nil || !ok {
		return false, err
	}
	if o.ex == nil {
		// fast path for ordinary objects
		if len(o.elems) > 0 {
			o.moveElemsToShape()
		}
		o.flags |= ofNoElems
		o.ensureDict()
		for i := range o.shape.props {
			p := &o.shape.props[i]
			if p.flags&pDeleted != 0 {
				continue
			}
			p.flags &^= pConfigurable
			if frozen && p.flags&(pAccessor|pLazy) != pAccessor {
				p.flags &^= pWritable // data property (a lazy one included)
			}
		}
		o.shape.version++
		if o.class == classArray && frozen {
			o.flags |= ofLengthRO
		}
		return true, nil
	}
	keys, err := o.ownKeys(rt)
	if err != nil {
		return false, err
	}
	for i, k := range keys {
		if err := rt.tick(int64(i)); err != nil {
			return false, err
		}
		var d PropertyDescriptor
		if frozen {
			cur, ok, err := o.getOwnProperty(rt, k)
			if err != nil {
				return false, err
			}
			if !ok {
				continue
			}
			if cur.isAccessor() {
				d = PropertyDescriptor{Configurable: false, HasConfigurable: true}
			} else {
				d = PropertyDescriptor{Configurable: false, HasConfigurable: true, Writable: false, HasWritable: true}
			}
		} else {
			d = PropertyDescriptor{Configurable: false, HasConfigurable: true}
		}
		if err := rt.definePropOrThrowV8(o, k, d); err != nil {
			return false, err
		}
	}
	return true, nil
}

// testIntegrity implements TestIntegrityLevel.
func (rt *Runtime) testIntegrity(o *Object, frozen bool) (bool, error) {
	ext, err := o.isExtensibleM(rt)
	if err != nil || ext {
		return false, err
	}
	keys, err := o.ownKeys(rt)
	if err != nil {
		return false, err
	}
	for i, k := range keys {
		if err := rt.tick(int64(i)); err != nil {
			return false, err
		}
		d, ok, err := o.getOwnProperty(rt, k)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		if d.Configurable {
			return false, nil
		}
		if frozen && d.isData() && d.Writable {
			return false, nil
		}
	}
	return true, nil
}

// dictListed marks a dictionary shape listed once at its version
// (Shape.enumVer) without caching its keys yet.
var dictListed = &enumCache{}

// enumerableDict is enumerableOwn for a dictionary-shaped ordinary object
// without index keys or elements; ok is false when a value is an accessor
// (kind 1 and 2 then take the general path).
func (rt *Runtime) enumerableDict(o *Object, kind int) (out []Value, ok bool) {
	sh := o.shape
	if kind == 0 {
		// keys of a dictionary that did not change since the last call
		// (objects used as maps are listed over and over): its cached
		// key strings
		if e := sh.enum; e != nil && sh.enumVer == sh.version {
			if e != dictListed {
				return append([]Value(nil), e.vals...), true
			}
			// listed twice unchanged: cache from now on
			defer func() {
				sh.enum = &enumCache{vals: append([]Value(nil), out...)}
			}()
		} else {
			sh.enum, sh.enumVer = dictListed, sh.version
		}
	}
	props := sh.props
	n := 0
	for i := range props {
		p := &props[i]
		if p.flags&(pEnumerable|pDeleted) != pEnumerable || p.key.sym != nil {
			continue
		}
		if kind != 0 && p.flags&pAccessor != 0 {
			return nil, false
		}
		n++
	}
	out = make([]Value, 0, n)
	for i := range props {
		p := &props[i]
		if p.flags&(pEnumerable|pDeleted) != pEnumerable || p.key.sym != nil {
			continue
		}
		switch kind {
		case 0:
			out = append(out, wstr(p.key.name))
		case 1:
			out = append(out, o.slots[i])
		default:
			out = append(out, rt.NewArray(wstr(p.key.name), o.slots[i]).Value())
		}
	}
	return out, true
}

// enumerableOwn implements EnumerableOwnProperties (kind 0 keys, 1 values, 2 entries).
func (rt *Runtime) enumerableOwn(o *Object, kind int) ([]Value, error) {
	if o.ex == nil && len(o.elems) == 0 && !o.shape.dict && o.shape.idxKeys == 0 {
		// ordinary object with named properties only: the shape's cached
		// enumerable keys (in property order, which is OwnPropertyKeys
		// order without index keys)
		if e := o.shape.enumKeys(); kind == 0 || !e.accessor {
			out := make([]Value, len(e.vals))
			switch kind {
			case 0:
				copy(out, e.vals)
			case 1:
				for i, s := range e.slots {
					out[i] = o.slots[s]
				}
			default:
				for i, s := range e.slots {
					out[i] = rt.NewArray(e.vals[i], o.slots[s]).Value()
				}
			}
			return out, nil
		}
	}
	if o.ex == nil && len(o.elems) == 0 && o.shape.dict && o.shape.idxKeys == 0 {
		// dictionary with named properties only (objects used as maps):
		// its props are in insertion order, which is OwnPropertyKeys
		// order without index keys; reading them runs no script unless
		// values of accessors are asked for
		if out, ok := rt.enumerableDict(o, kind); ok {
			return out, nil
		}
	}
	keys, err := o.ownKeys(rt)
	if err != nil {
		return nil, err
	}
	var out []Value
	for i, k := range keys {
		if err := rt.tick(int64(i)); err != nil {
			return nil, err
		}
		if k.sym != nil {
			continue
		}
		if o.ex == nil {
			// fast path
			d, ok := o.ordinaryGetOwn(k)
			if !ok || !d.Enumerable {
				continue
			}
		} else {
			d, ok, err := o.getOwnProperty(rt, k)
			if err != nil {
				return nil, err
			}
			if !ok || !d.Enumerable {
				continue
			}
		}
		if kind == 0 {
			out = append(out, k.toValue())
			continue
		}
		v, err := o.get(rt, k, o.Value())
		if err != nil {
			return nil, err
		}
		if kind == 1 {
			out = append(out, v)
		} else {
			out = append(out, rt.NewArray(k.toValue(), v).Value())
		}
	}
	return out, nil
}

func (rt *Runtime) objectDefineProperties(o *Object, props Value) error {
	po, err := rt.ToObject(props)
	if err != nil {
		return err
	}
	keys, err := po.ownKeys(rt)
	if err != nil {
		return err
	}
	type kd struct {
		k PropertyKey
		d PropertyDescriptor
	}
	var list []kd
	for _, k := range keys {
		pd, ok, err := po.getOwnProperty(rt, k)
		if err != nil {
			return err
		}
		if !ok || !pd.Enumerable {
			continue
		}
		dv, err := po.get(rt, k, po.Value())
		if err != nil {
			return err
		}
		d, err := rt.toPropertyDescriptor(dv)
		if err != nil {
			return err
		}
		list = append(list, kd{k, d})
	}
	for _, e := range list {
		if err := rt.definePropOrThrowV8(o, e.k, e.d); err != nil {
			return err
		}
	}
	return nil
}

func (rt *Runtime) builtinTag(o *Object) (string, error) {
	isArr, err := rt.isArrayValue(o.Value())
	if err != nil {
		return "", err
	}
	if isArr {
		return "Array", nil
	}
	switch o.class {
	case classArguments:
		return "Arguments", nil
	case classError:
		return "Error", nil
	case classBoolean:
		return "Boolean", nil
	case classNumber:
		return "Number", nil
	case classString:
		return "String", nil
	case classDate:
		return "Date", nil
	case classRegExp:
		return "RegExp", nil
	}
	if o.isCallable() {
		return "Function", nil
	}
	return "Object", nil
}

func (rt *Runtime) initObject() {
	op := rt.objectProto
	ctor := rt.newNativeCtor("Object", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt != nil && nt != rt.objectCtor {
			o, err := rt.ordinaryCreateFromCtor(nt, rt.objectProto, classObject)
			if err != nil {
				return Undefined, err
			}
			return o.Value(), nil
		}
		v := arg(args, 0)
		if v.IsNullish() {
			return rt.NewObject().Value(), nil
		}
		o, err := rt.ToObject(v)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	}, op)
	rt.objectCtor = ctor
	rt.setGlobal("Object", ctor.Value())

	m := func(name string, n int, f nativeFn) { rt.defineMethod(ctor, name, n, f) }
	m("assign", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		to, err := rt.ToObject(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		for _, src := range args[min(1, len(args)):] {
			if src.IsNullish() {
				continue
			}
			from, _ := rt.ToObject(src)
			keys, err := from.ownKeys(rt)
			if err != nil {
				return Undefined, err
			}
			for i, k := range keys {
				if err := rt.tick(int64(i)); err != nil {
					return Undefined, err
				}
				d, ok, err := from.getOwnProperty(rt, k)
				if err != nil {
					return Undefined, err
				}
				if !ok || !d.Enumerable {
					continue
				}
				v, err := from.get(rt, k, from.Value())
				if err != nil {
					return Undefined, err
				}
				if err := rt.setProp(to, k, v); err != nil {
					return Undefined, err
				}
			}
		}
		return to.Value(), nil
	})
	m("create", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		p := arg(args, 0)
		if p.kind != KindObject && p.kind != KindNull {
			return Undefined, rt.typeError("Object prototype may only be an Object or null: %s", rt.v8Str(p))
		}
		var proto *Object
		if p.kind == KindObject {
			proto = p.obj()
		}
		o := rt.newObjectProto(proto)
		if props := arg(args, 1); props.kind != KindUndefined {
			if err := rt.objectDefineProperties(o, props); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})
	m("defineProperties", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return Undefined, rt.typeError("Object.defineProperties called on non-object")
		}
		return o, rt.objectDefineProperties(o.obj(), arg(args, 1))
	})
	m("defineProperty", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return Undefined, rt.typeError("Object.defineProperty called on non-object")
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		d, err := rt.toPropertyDescriptor(arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		return o, rt.definePropOrThrowV8(o.obj(), k, d)
	})
	for i, name := range []string{"keys", "values", "entries"} {
		kind := i
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, err := rt.ToObject(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			l, err := rt.enumerableOwn(o, kind)
			if err != nil {
				return Undefined, err
			}
			return rt.newArrayFromSlice(l).Value(), nil
		})
	}
	m("freeze", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return o, nil
		}
		if ta := taOf(o.obj()); ta != nil && ta.length() > 0 {
			return Undefined, rt.integrityError(o.obj(), "freeze")
		}
		ok, err := rt.setIntegrity(o.obj(), true)
		if err != nil {
			return Undefined, err
		}
		if !ok {
			return Undefined, rt.integrityError(o.obj(), "freeze")
		}
		return o, nil
	})
	m("seal", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return o, nil
		}
		if ta := taOf(o.obj()); ta != nil && ta.length() > 0 {
			return Undefined, rt.integrityError(o.obj(), "seal")
		}
		ok, err := rt.setIntegrity(o.obj(), false)
		if err != nil {
			return Undefined, err
		}
		if !ok {
			return Undefined, rt.integrityError(o.obj(), "seal")
		}
		return o, nil
	})
	m("preventExtensions", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return o, nil
		}
		ok, err := o.obj().preventExtensions(rt)
		if err != nil {
			return Undefined, err
		}
		if !ok {
			return Undefined, rt.integrityError(o.obj(), "")
		}
		return o, nil
	})
	m("isFrozen", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return valTrue, nil
		}
		r, err := rt.testIntegrity(o.obj(), true)
		return Bool(r), err
	})
	m("isSealed", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return valTrue, nil
		}
		r, err := rt.testIntegrity(o.obj(), false)
		return Bool(r), err
	})
	m("isExtensible", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return valFalse, nil
		}
		r, err := o.obj().isExtensibleM(rt)
		return Bool(r), err
	})
	m("fromEntries", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		it := arg(args, 0)
		if it.IsNullish() {
			return Undefined, rt.typeError("%s is not iterable", rt.v8Str(it))
		}
		o := rt.NewObject()
		err := rt.iterate(it, func(e Value) error {
			if e.kind != KindObject {
				return rt.typeError("Iterator value %s is not an entry object", rt.v8Str(e))
			}
			k, err := e.obj().getV(rt, idxKey(0))
			if err != nil {
				return err
			}
			v, err := e.obj().getV(rt, idxKey(1))
			if err != nil {
				return err
			}
			pk, err := rt.toPropertyKey(k)
			if err != nil {
				return err
			}
			_, err = rt.createDataProperty(o, pk, v)
			return err
		})
		return o.Value(), err
	})
	m("getOwnPropertyDescriptor", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(arg(args, 0))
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
	m("getOwnPropertyDescriptors", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		keys, err := o.ownKeys(rt)
		if err != nil {
			return Undefined, err
		}
		res := rt.NewObject()
		for i, k := range keys {
			if err := rt.tick(int64(i)); err != nil {
				return Undefined, err
			}
			d, ok, err := o.getOwnProperty(rt, k)
			if err != nil {
				return Undefined, err
			}
			if ok {
				rt.createDataProperty(res, k, rt.fromPropertyDescriptor(d).Value())
			}
		}
		return res.Value(), nil
	})
	ownKeysOf := func(rt *Runtime, v Value, syms bool) (Value, error) {
		o, err := rt.ToObject(v)
		if err != nil {
			return Undefined, err
		}
		keys, err := o.ownKeys(rt)
		if err != nil {
			return Undefined, err
		}
		var out []Value
		for _, k := range keys {
			if (k.sym != nil) == syms {
				out = append(out, k.toValue())
			}
		}
		return rt.newArrayFromSlice(out).Value(), nil
	}
	m("getOwnPropertyNames", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return ownKeysOf(rt, arg(args, 0), false)
	})
	m("getOwnPropertySymbols", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return ownKeysOf(rt, arg(args, 0), true)
	})
	m("getPrototypeOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		p, err := o.getPrototypeOf(rt)
		if err != nil {
			return Undefined, err
		}
		if p == nil {
			return Null, nil
		}
		return p.Value(), nil
	})
	m("setPrototypeOf", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ov := arg(args, 0)
		if ov.IsNullish() {
			return Undefined, rt.typeError("Object.setPrototypeOf called on null or undefined")
		}
		p := arg(args, 1)
		if p.kind != KindObject && p.kind != KindNull {
			return Undefined, rt.typeError("Object prototype may only be an Object or null: %s", rt.v8Str(p))
		}
		if ov.kind != KindObject {
			return ov, nil
		}
		var proto *Object
		if p.kind == KindObject {
			proto = p.obj()
		}
		ok, err := ov.obj().setPrototypeOf(rt, proto)
		if err != nil {
			return Undefined, err
		}
		if !ok {
			return Undefined, rt.setProtoError(ov.obj(), true)
		}
		return ov, nil
	})
	m("hasOwn", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		r, err := o.hasOwnProperty(rt, k)
		return Bool(r), err
	})
	m("is", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return Bool(sameValue(arg(args, 0), arg(args, 1))), nil
	})
	m("groupBy", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		res := rt.newObjectProto(nil)
		var order []PropertyKey
		groups := map[PropertyKey]*Object{}
		count := 0
		err := rt.groupBy(arg(args, 0), arg(args, 1), true, func(k Value, v Value) error {
			pk, _ := rt.toPropertyKey(k)
			g := groups[pk]
			if g == nil {
				g = rt.newArray(0)
				groups[pk] = g
				order = append(order, pk)
				if len(order)&0xfff == 0 {
					if err := rt.chargeMem(0x1000 * 128); err != nil {
						return err
					}
				}
			}
			if len(g.elems) >= maxDenseElems {
				return rt.rangeError("Invalid array length")
			}
			g.elems = append(g.elems, v)
			g.alen++
			count++
			if count&0xfff == 0 {
				if err := rt.chargeMem(0x1000 * int(sizeValue)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return Undefined, err
		}
		for i, k := range order {
			if err := rt.tick(int64(i)); err != nil {
				return Undefined, err
			}
			rt.createDataProperty(res, k, groups[k].Value())
		}
		return res.Value(), nil
	})

	// Object.prototype
	pm := func(name string, n int, f nativeFn) { rt.defineMethod(op, name, n, f) }
	pm("hasOwnProperty", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		k, err := rt.toPropertyKey(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		r, err := o.hasOwnProperty(rt, k)
		return Bool(r), err
	})
	pm("isPrototypeOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		if v.kind != KindObject {
			return valFalse, nil
		}
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		p := v.obj()
		for i := 0; i < 1000000; i++ {
			p, err = p.getPrototypeOf(rt)
			if err != nil {
				return Undefined, err
			}
			if p == nil {
				return valFalse, nil
			}
			if p == o {
				return valTrue, nil
			}
		}
		return valFalse, nil
	})
	pm("propertyIsEnumerable", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		k, err := rt.toPropertyKey(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		d, ok, err := o.getOwnProperty(rt, k)
		if err != nil {
			return Undefined, err
		}
		return Bool(ok && d.Enumerable), nil
	})
	pm("toLocaleString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.IsNullish() {
			return Undefined, rt.nullThis("Object.prototype.toLocaleString")
		}
		return rt.invoke(this, wkey("toString"))
	})
	pm("toString", 0, objectProtoToString)
	pm("valueOf", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	protoGet := rt.newNativeFunc("get __proto__", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		p, err := o.getPrototypeOf(rt)
		if err != nil || p == nil {
			return Null, err
		}
		return p.Value(), nil
	})
	protoSet := rt.newNativeFunc("set __proto__", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.IsNullish() {
			return Undefined, rt.typeError("set Object.prototype.__proto__ called on null or undefined")
		}
		p := arg(args, 0)
		if (p.kind != KindObject && p.kind != KindNull) || this.kind != KindObject {
			return Undefined, nil
		}
		var proto *Object
		if p.kind == KindObject {
			proto = p.obj()
		}
		ok, err := this.obj().setPrototypeOf(rt, proto)
		if err != nil {
			return Undefined, err
		}
		if !ok {
			return Undefined, rt.setProtoError(this.obj(), false)
		}
		return Undefined, nil
	})
	op.setOwnAccessor(wkey("__proto__"), protoGet, protoSet, pConfigurable)
	defAcc := func(name string, getter bool) {
		pm(name, 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, err := rt.ToObject(this)
			if err != nil {
				return Undefined, err
			}
			f := arg(args, 1)
			if !f.IsCallable() {
				return Undefined, rt.typeError("Object.prototype.%s: Expecting function", name)
			}
			k, err := rt.toPropertyKey(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			d := PropertyDescriptor{Enumerable: true, HasEnumerable: true, Configurable: true, HasConfigurable: true}
			if getter {
				d.Get, d.HasGet = f, true
			} else {
				d.Set, d.HasSet = f, true
			}
			return Undefined, rt.definePropOrThrowV8(o, k, d)
		})
	}
	defAcc("__defineGetter__", true)
	defAcc("__defineSetter__", false)
	lookAcc := func(name string, getter bool) {
		pm(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, err := rt.ToObject(this)
			if err != nil {
				return Undefined, err
			}
			k, err := rt.toPropertyKey(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			for i := 0; o != nil && i < 1000000; i++ {
				d, ok, err := o.getOwnProperty(rt, k)
				if err != nil {
					return Undefined, err
				}
				if ok {
					if d.isAccessor() {
						if getter {
							return d.Get, nil
						}
						return d.Set, nil
					}
					return Undefined, nil
				}
				o, err = o.getPrototypeOf(rt)
				if err != nil {
					return Undefined, err
				}
			}
			return Undefined, nil
		})
	}
	lookAcc("__lookupGetter__", true)
	lookAcc("__lookupSetter__", false)
}

// definePropOrThrowV8 is definePropertyOrThrow with the reason V8 gives.
func (rt *Runtime) definePropOrThrowV8(o *Object, k PropertyKey, d PropertyDescriptor) error {
	ok, err := o.defineOwnProperty(rt, k, d)
	if err != nil || ok {
		return err
	}
	return rt.definePropError(o, k)
}

// definePropError is the TypeError for a [[DefineOwnProperty]] of o that
// returned false.
func (rt *Runtime) definePropError(o *Object, k PropertyKey) error {
	if _, ok := o.ex.(*proxyHandler); ok {
		return rt.typeError("'defineProperty' on proxy: trap returned falsish for property '%s'", k.String())
	}
	if o.class == classTypedArray {
		if _, isIdx := taNumericIndex(k); isIdx {
			if _, has, _ := o.getOwnProperty(rt, k); !has {
				return rt.typeError("Invalid typed array index")
			}
		}
	}
	if !o.extensible() {
		if _, has, err := o.getOwnProperty(rt, k); err == nil && !has {
			return rt.typeError("Cannot define property %s, object is not extensible", k.String())
		}
	}
	return rt.typeError("Cannot redefine property: %s", k.String())
}

// integrityError is the TypeError for a failed Object.freeze, Object.seal
// (level "freeze" or "seal") or Object.preventExtensions of o.
func (rt *Runtime) integrityError(o *Object, level string) error {
	if _, ok := o.ex.(*proxyHandler); ok {
		return rt.typeError("'preventExtensions' on proxy: trap returned falsish")
	}
	if o.class == classTypedArray && level != "" {
		return rt.typeError("Cannot %s array buffer views with elements", level)
	}
	switch level {
	case "freeze":
		return rt.typeError("Cannot freeze")
	case "seal":
		return rt.typeError("Cannot seal")
	}
	return rt.typeError("Cannot prevent extensions")
}

// setProtoError is the TypeError for a [[SetPrototypeOf]] of o that
// returned false: V8 names the reason (immutable prototype, non-extensible
// object, prototype cycle, proxy trap).
func (rt *Runtime) setProtoError(o *Object, fromStatic bool) error {
	if _, ok := o.ex.(*proxyHandler); ok {
		if fromStatic {
			return rt.typeError("'setPrototypeOf' on proxy: trap returned falsish for property 'undefined'")
		}
		return rt.typeError("'setPrototypeOf' on proxy: trap returned falsish")
	}
	if o.flags&ofImmutableProto != 0 {
		name := "Object.prototype"
		if o != rt.objectProto {
			name = rt.v8Str(o.Value())
		}
		return rt.typeError("Immutable prototype object '%s' cannot have their prototype set", name)
	}
	if !o.extensible() {
		return rt.typeError("%s is not extensible", rt.v8Str(o.Value()))
	}
	return rt.typeError("Cyclic __proto__ value")
}

// objectProtoToString is Object.prototype.toString. It is a named function so
// that isObjectProtoToString can recognise it.
func objectProtoToString(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
	return rt.objectToString(this)
}

func (rt *Runtime) objectToString(this Value) (Value, error) {
	switch this.kind {
	case KindUndefined:
		return strVal(newFlatString("[object Undefined]")), nil
	case KindNull:
		return strVal(newFlatString("[object Null]")), nil
	}
	o, err := rt.ToObject(this)
	if err != nil {
		return Undefined, err
	}
	tag, err := rt.builtinTag(o)
	if err != nil {
		return Undefined, err
	}
	t, err := o.get(rt, SymKey(SymToStringTag), o.Value())
	if err != nil {
		return Undefined, err
	}
	if t.kind == KindString {
		b := newStringBuilder()
		b.appendASCII("[object ")
		b.appendStr(t.str())
		b.appendASCII("]")
		return strVal(b.String()), nil
	}
	if tag == "Object" {
		return strVal(strObjectObj), nil
	}
	return strVal(newFlatString("[object " + tag + "]")), nil
}

// groupBy implements GroupBy; cb receives (key, value).
func (rt *Runtime) groupBy(items, cbv Value, propKeys bool, add func(k, v Value) error) error {
	if items.IsNullish() {
		if propKeys {
			return rt.typeError("Object.groupBy called on null or undefined")
		}
		return rt.typeError("Map.groupBy called on null or undefined")
	}
	if !cbv.IsCallable() {
		return rt.notCallable(cbv)
	}
	cb := cbv.obj()
	k := 0
	return rt.iterate(items, func(v Value) error {
		key, err := rt.call(cb, Undefined, []Value{v, Int(k)})
		if err != nil {
			return err
		}
		if propKeys {
			pk, err := rt.toPropertyKey(key)
			if err != nil {
				return err
			}
			key = pk.toValue()
		} else if key.kind == KindNumber && key.num == 0 {
			key = Number(0)
		}
		k++
		return add(key, v)
	})
}
