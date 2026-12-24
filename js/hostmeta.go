package js

// HostMetaHooks is an optional extension of HostHooks. When an exotic host
// object's hooks implement it, every internal method of the object is
// answered by the hooks alone (the object's own ordinary properties are
// ignored), like a Proxy whose handler is Go code. An object that stands
// for an object of another Runtime uses it to forward each operation as a
// whole: property descriptors keep their attributes and accessors, [[Get]]
// and [[Set]] keep their receiver, integrity levels and the prototype are
// the target's.
//
// The embedded HostHooks methods are not called for such an object.
type HostMetaHooks interface {
	HostHooks
	MetaGetOwnProperty(rt *Runtime, key PropertyKey) (d PropertyDescriptor, ok bool, err error)
	MetaDefineOwnProperty(rt *Runtime, key PropertyKey, d PropertyDescriptor) (bool, error)
	MetaHas(rt *Runtime, key PropertyKey) (bool, error)
	MetaGet(rt *Runtime, key PropertyKey, recv Value) (Value, error)
	MetaSet(rt *Runtime, key PropertyKey, v Value, recv Value) (bool, error)
	MetaDelete(rt *Runtime, key PropertyKey) (bool, error)
	MetaOwnKeys(rt *Runtime) ([]PropertyKey, error)
	MetaGetPrototypeOf(rt *Runtime) (*Object, error)
	MetaSetPrototypeOf(rt *Runtime, proto *Object) (bool, error)
	MetaIsExtensible(rt *Runtime) (bool, error)
	MetaPreventExtensions(rt *Runtime) (bool, error)
}

// newHostExotic returns the exotic behaviour of a host object with hooks.
func newHostExotic(hooks HostHooks) *hostExotic {
	h := &hostExotic{hooks: hooks}
	if m, ok := hooks.(HostMetaHooks); ok {
		h.meta = m
	}
	return h
}

// metaOf returns o's HostMetaHooks (nil if it has none).
func (o *Object) metaOf() (*hostExotic, HostMetaHooks) {
	if h, ok := o.ex.(*hostExotic); ok && h.meta != nil {
		return h, h.meta
	}
	return nil, nil
}

// metaRecover turns a panic of a hook into an error (hooks run host code
// on behalf of untrusted script: they must never take the process down).
func metaRecover(rt *Runtime, err *error) {
	if r := recover(); r != nil {
		if ie, isIE := r.(*InterruptedError); isIE {
			*err = ie
			return
		}
		*err = rt.internalError(r)
	}
}

func (h *hostExotic) metaGetOwn(rt *Runtime, k PropertyKey) (d PropertyDescriptor, ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return PropertyDescriptor{}, false, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaGetOwnProperty(rt, k)
}

func (h *hostExotic) metaDefineOwn(rt *Runtime, k PropertyKey, d PropertyDescriptor) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaDefineOwnProperty(rt, k, d)
}

func (h *hostExotic) metaHas(rt *Runtime, k PropertyKey) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaHas(rt, k)
}

func (h *hostExotic) metaGet(rt *Runtime, k PropertyKey, recv Value) (v Value, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return Undefined, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaGet(rt, k, recv)
}

func (h *hostExotic) metaSet(rt *Runtime, k PropertyKey, v Value, recv Value) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaSet(rt, k, v, recv)
}

func (h *hostExotic) metaDelete(rt *Runtime, k PropertyKey) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaDelete(rt, k)
}

func (h *hostExotic) metaKeys(rt *Runtime) (keys []PropertyKey, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return nil, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaOwnKeys(rt)
}

func (h *hostExotic) metaGetPrototypeOf(rt *Runtime, o *Object) (p *Object, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return nil, err
	}
	defer func() { rt.callDepth-- }()
	p, err = h.meta.MetaGetPrototypeOf(rt)
	if err == nil {
		// code that walks o.proto directly (for-in, inline caches) sees
		// the prototype as of the last [[GetPrototypeOf]]
		o.proto = p
	}
	return p, err
}

func (h *hostExotic) metaSetPrototypeOf(rt *Runtime, o, proto *Object) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	ok, err = h.meta.MetaSetPrototypeOf(rt, proto)
	if ok && err == nil {
		o.proto = proto
	}
	return ok, err
}

func (h *hostExotic) metaIsExtensible(rt *Runtime) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	return h.meta.MetaIsExtensible(rt)
}

func (h *hostExotic) metaPreventExtensions(rt *Runtime, o *Object) (ok bool, err error) {
	defer metaRecover(rt, &err)
	if err := rt.enterCall(); err != nil {
		return false, err
	}
	defer func() { rt.callDepth-- }()
	ok, err = h.meta.MetaPreventExtensions(rt)
	if ok && err == nil {
		o.flags |= ofNonExtensible
	}
	return ok, err
}

// ---- the same operations on an object, for hooks that forward them ----

// GetOwnPropertyDescriptor runs o.[[GetOwnProperty]](key).
func (o *Object) GetOwnPropertyDescriptor(rt *Runtime, key PropertyKey) (d PropertyDescriptor, ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		d, ok, err = o.getOwnProperty(rt, key)
		return err
	})
	return d, ok, err
}

// OwnPropertyKeys runs o.[[OwnPropertyKeys]](): every own key, symbols and
// non-enumerable ones included, in property order.
func (o *Object) OwnPropertyKeys(rt *Runtime) (keys []PropertyKey, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		keys, err = o.ownKeys(rt)
		return err
	})
	return keys, err
}

// HasKey runs o.[[HasProperty]](key).
func (o *Object) HasKey(rt *Runtime, key PropertyKey) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.hasProperty(rt, key)
		return err
	})
	return ok, err
}

// GetWithReceiver runs o.[[Get]](key, recv).
func (o *Object) GetWithReceiver(rt *Runtime, key PropertyKey, recv Value) (Value, error) {
	return rt.guard(func() (Value, error) {
		if o == nil {
			return Undefined, rt.nilObjectError()
		}
		return o.get(rt, key, recv)
	})
}

// SetWithReceiver runs o.[[Set]](key, v, recv) and returns its result
// (false: the property could not be written; nothing is thrown for that).
func (o *Object) SetWithReceiver(rt *Runtime, key PropertyKey, v Value, recv Value) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.set(rt, key, v, recv)
		return err
	})
	return ok, err
}

// DeleteKey runs o.[[Delete]](key).
func (o *Object) DeleteKey(rt *Runtime, key PropertyKey) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.deleteProp(rt, key)
		return err
	})
	return ok, err
}

// GetPrototypeOf runs o.[[GetPrototypeOf]]() (Prototype reads the slot
// without running a Proxy's trap or a host object's hook).
func (o *Object) GetPrototypeOf(rt *Runtime) (p *Object, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		p, err = o.getPrototypeOf(rt)
		return err
	})
	return p, err
}

// SetPrototypeOf runs o.[[SetPrototypeOf]](proto).
func (o *Object) SetPrototypeOf(rt *Runtime, proto *Object) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.setPrototypeOf(rt, proto)
		return err
	})
	return ok, err
}

// IsExtensible runs o.[[IsExtensible]]().
func (o *Object) IsExtensible(rt *Runtime) (ok bool, err error) {
	err = rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		var err error
		ok, err = o.isExtensibleM(rt)
		return err
	})
	return ok, err
}

// LookupDataNoSide looks key up on o and its prototype chain without
// running script. resolved is false when the answer needs script or a
// hook (an accessor, a lazy property that failed to load, a Proxy or host
// object on the way, a chain longer than 64 objects): use GetWithReceiver
// then. Otherwise found tells whether the property exists and v is its
// value.
func (o *Object) LookupDataNoSide(key PropertyKey) (v Value, found, resolved bool) {
	if o == nil {
		return Undefined, false, false
	}
	for obj, i := o, 0; obj != nil; obj, i = obj.proto, i+1 {
		if obj.ex != nil || i >= 64 {
			return Undefined, false, false
		}
		if j, ok := obj.findElem(key); ok {
			return obj.elems[j], true, true
		}
		if s := obj.shape.lookup(key); s >= 0 {
			if obj.shape.props[s].flags&(pAccessor|pLazy) != 0 {
				return Undefined, false, false
			}
			return obj.slots[s], true, true
		}
		if obj.class == classArray && key.sym == nil && key.name == "length" {
			return Number(float64(obj.alen)), true, true
		}
	}
	return Undefined, false, true
}
