package js

// Lazy properties: an own property whose function objects are created when
// the property is first used.
//
// A realm defines thousands of host (Web API) attributes and operations,
// and each one used to cost a function object per getter, setter or
// method (object, function data, length/name slots, name string, wrapper
// closures: about 400 bytes each) although a page touches a small part of
// them. A lazy property keeps only its slot and a LazyProperty value until
// something needs the functions.
//
// Representation: the slot holds Value{kind: kindAccessor, ref: lp} where
// lp is not an *accessor.
//   - A lazy accessor has the flags of the accessor it becomes (pAccessor
//     and its attributes); creating its functions replaces the slot's ref
//     with an *accessor, the shape does not change.
//   - A lazy data property (a method) has the flags of the data property
//     it becomes plus pAccessor|pLazy. Every path that reads slots directly
//     already leaves pAccessor slots alone, so the placeholder never leaks
//     as a value; creating the function stores it in the slot and clears
//     pAccessor|pLazy (the object's shape is, or becomes, a dictionary).
//
// The functions are created before the property's value, getter, setter or
// descriptor can be observed (accessorAt, forceLazy), so scripts cannot
// tell a lazy property from an eager one: key order, attributes and the
// identity of the functions (stable from their creation on) are the same.
// Deleting or redefining a lazy property simply drops the placeholder.

// LazyProperty supplies the function objects of a property defined with
// DefineLazyMethod or DefineLazyAccessor. ResolveLazy is called once, when
// the property is first used; it must not run script.
type LazyProperty interface {
	// ResolveLazy returns the method (set is ignored), or the accessor's
	// getter and setter (either may be nil).
	ResolveLazy() (fn, set *Object)
}

// DefineLazyMethod is DefineDataProperty(key, f.Value(), writable,
// enumerable, configurable) where f, the fn of p.ResolveLazy(), is created
// when the property is first used.
func (o *Object) DefineLazyMethod(key string, p LazyProperty, writable, enumerable, configurable bool) {
	if o == nil || p == nil {
		return
	}
	k := StrKey(key)
	if o.lazyOK(k) {
		o.ensureDict()
		o.addSlot(k, flagsOf(writable, enumerable, configurable)|pAccessor|pLazy, Value{kind: kindAccessor, ref: p})
		return
	}
	v := Undefined
	if fn, _ := p.ResolveLazy(); fn != nil {
		v = fn.Value()
	}
	o.DefineDataProperty(key, v, writable, enumerable, configurable)
}

// DefineLazyAccessor is DefineAccessor(key, get, set, enumerable,
// configurable) where get and set, the result of p.ResolveLazy(), are
// created when the property is first used.
func (o *Object) DefineLazyAccessor(key string, p LazyProperty, enumerable, configurable bool) {
	if o == nil || p == nil {
		return
	}
	k := StrKey(key)
	if o.lazyOK(k) {
		o.ensureDict()
		o.addSlot(k, flagsOf(false, enumerable, configurable)|pAccessor, Value{kind: kindAccessor, ref: p})
		return
	}
	get, set := p.ResolveLazy()
	o.DefineAccessor(key, get, set, enumerable, configurable)
}

// lazyOK reports whether a new named property k of o can be stored as a
// lazy slot: o is an extensible ordinary object without k, and k is not
// an array index (index keys may live in the elements) nor an array's
// length.
func (o *Object) lazyOK(k PropertyKey) bool {
	if o.ex != nil || !o.extensible() || o.class == classArray || maybeIndex(k.name) {
		return false
	}
	return o.shape.lookup(k) < 0
}

// accessorAt returns the accessor pair of slot s of o, whose flags have
// pAccessor. The functions of a lazy property are created first. nil
// means the slot was a lazy data property and now holds its value: the
// caller reads o.slots[s] and o.shape.props[s].flags again (o.shape may
// have changed).
func (o *Object) accessorAt(s int) *accessor {
	if a, ok := o.slots[s].ref.(*accessor); ok {
		return a
	}
	return o.forceLazy(s)
}

// lazyGetter returns the getter of the accessor value v read from slot s
// of o (v.kind == kindAccessor, cached by an inline cache); isData is
// true when the slot was a lazy data property, whose value is now in
// o.slots[s].
func (o *Object) lazyGetter(s int, v Value) (get *Object, isData bool) {
	if a, ok := v.ref.(*accessor); ok {
		return a.get, false
	}
	if a := o.forceLazy(s); a != nil {
		return a.get, false
	}
	return nil, true
}

// forceLazy creates the function objects of the lazy property in slot s
// of o. It returns the accessor pair, or nil for a data property (see
// accessorAt). It is also safe on a slot that is not lazy.
func (o *Object) forceLazy(s int) *accessor {
	if s < 0 || s >= len(o.slots) || s >= len(o.shape.props) {
		return &accessor{}
	}
	ref := o.slots[s].ref
	if a, ok := ref.(*accessor); ok {
		return a
	}
	f := o.shape.props[s].flags
	if f&pAccessor == 0 || o.slots[s].kind != kindAccessor {
		return nil // a data slot already
	}
	if p, ok := ref.(*lazyProto); ok {
		o.setLazyData(s, p.rt.funcPrototype(o))
		return nil
	}
	lp, _ := ref.(LazyProperty)
	var fn, set *Object
	if lp != nil {
		fn, set = lp.ResolveLazy()
	}
	if s >= len(o.slots) || s >= len(o.shape.props) || o.slots[s].ref != ref {
		// defensive: the slot changed under ResolveLazy (it must not run
		// script); describe whatever is there now
		if s < len(o.slots) {
			if a, ok := o.slots[s].ref.(*accessor); ok {
				return a
			}
			if s < len(o.shape.props) && o.shape.props[s].flags&pAccessor == 0 {
				return nil
			}
		}
		return &accessor{}
	}
	if f&pLazy == 0 {
		a := &accessor{get: fn, set: set}
		o.slots[s] = Value{kind: kindAccessor, ref: a}
		return a
	}
	v := Undefined
	if fn != nil {
		v = fn.Value()
	}
	o.setLazyData(s, v)
	return nil
}

// setLazyData turns the lazy data property in slot s of o into an
// ordinary data property with value v.
func (o *Object) setLazyData(s int, v Value) {
	p, _ := o.slots[s].ref.(*lazyProto)
	o.slots[s] = v
	if p != nil && p.rt.protoResolved(o, s) {
		return // a function's prototype: shared shapes (function.go)
	}
	// the flags of a shared (non-dictionary) shape cannot change in place.
	// No version bump: no cache holds a fact about a pAccessor slot, and
	// the keys and the other slots stay as they are.
	o.ensureDict()
	o.shape.props[s].flags &^= pAccessor | pLazy
}

// NativeFunctionCount returns the number of native function objects the
// Runtime has created so far (built-ins and host functions), for tests
// and diagnostics: a fresh realm should create few of them.
func (rt *Runtime) NativeFunctionCount() int { return rt.nNative }

// lazySlotBytes is the memory walker's estimate for the host's record
// behind a lazy property (it is not walked: it belongs to the host).
const lazySlotBytes = 48
