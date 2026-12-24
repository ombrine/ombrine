package js

// V8's wording of a few engine errors whose text pages can see.

// setFailed is the TypeError of a failed strict-mode [[Set]] of k on o:
// a property that does not exist on a non-extensible object cannot be
// added; any other refusal is a read-only property. The object is named
// as V8 prints it.
func (rt *Runtime) setFailed(o *Object, k PropertyKey) error {
	if o.ex == nil && !o.extensible() {
		// an ordinary object: looking its own property up runs no script
		if _, own, err := o.getOwnProperty(rt, k); err == nil && !own {
			return rt.typeError("Cannot add property %s, object is not extensible", k.String())
		}
	}
	kind := "object"
	if o.isCallable() {
		kind = "function"
	}
	return rt.typeError("Cannot assign to read only property '%s' of %s '%s'", k.String(), kind, rt.v8ObjStr(o))
}

// notSuperConstructor is the TypeError of super() when the derived class
// fn's [[Prototype]] sc is not a constructor, as V8 words it: a function
// is named by its name ("null" when it has none, like
// Function.prototype under class extends null), null as "null", another
// object as V8 prints it; an anonymous class is called so.
func (rt *Runtime) notSuperConstructor(sc *Object, fn *Object) error {
	super := "null"
	if sc != nil {
		if sc.isCallable() {
			if nv, ok := sc.getOwnDataNoSide(wkey("name")); ok && nv.kind == KindString && nv.str().Len() != 0 {
				super = nv.str().GoString()
			}
		} else {
			super = rt.v8ObjStr(sc)
		}
	}
	name := ""
	if fn != nil {
		if nv, ok := fn.getOwnDataNoSide(wkey("name")); ok && nv.kind == KindString {
			name = nv.str().GoString()
		}
	}
	if name == "" {
		return rt.typeError("Super constructor %s of anonymous class is not a constructor", super)
	}
	return rt.typeError("Super constructor %s of %s is not a constructor", super, name)
}
