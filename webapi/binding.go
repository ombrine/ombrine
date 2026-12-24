package webapi

// Binding infrastructure: a small declarative layer over js.DefineClass.
//
//	cl := w.DefineClass("Element", "Node", nil, 0)
//	cl.Method("getAttribute", 1, func(c *Call) js.Value { ... })
//	cl.Prop("id", getter, setter)
//	cl.Getter("tagName", getter)
//
// Native functions receive a *Call and return a js.Value. They throw by
// calling c.Throw / c.TypeError / c.Check, which unwind with a panic that
// the wrapper converts into a JS exception; any other Go panic becomes a
// JS Error so no panic escapes into the event loop.
//
// Methods and accessors registered on a Class get an automatic brand
// check: `this` must be an object whose prototype chain contains the
// class prototype and which carries a Go host value; otherwise a
// TypeError("Illegal invocation") is thrown. A null/undefined `this` is
// replaced by the global object (WebIDL), so window methods work when
// called bare.
//
// Exception messages follow Blink's (bindings/core/v8/exception_messages.cc):
// what a binding throws through its Call gets the context of the call in
// front, "Failed to execute 'appendChild' on 'Node': ", "Failed to
// construct 'Worker': ", "Failed to read the 'x' property from 'Y': " or
// "Failed to set the 'x' property on 'Y': " (errContext). A failed
// receiver check is the bare "Illegal invocation", except in a
// promise-returning operation or attribute, which rejects its promise
// with the context in front.

import (
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"strings"

	"browser/dom"
	"browser/js"
)

// throwSignal carries a JS exception through a Go panic inside a native
// function.
type throwSignal struct{ err error }

// Call is the context of one native function invocation.
type Call struct {
	W    *Window
	RT   *js.Runtime
	This js.Value
	Args []js.Value
	Name string // "Interface.member" ("Interface" in a constructor), for error messages
	// kind says what Name is (operation, attribute getter or setter,
	// constructor) and promise that the call returns a promise type: both
	// shape the context of exception messages (errContext).
	kind    callKind
	promise bool
	// member is the context of the dictionary member being converted
	// ("Failed to read the 'm' property from 'D': "), see enterMember.
	member string
}

// enterMember starts the conversion of the member of that name of the
// dictionary dict: a TypeError of the conversion then names the member as
// Blink does, "Failed to read the 'member' property from 'dict': ...".
// The caller sets c.member back to the result when the member is
// converted (members of nested dictionaries nest).
func (c *Call) enterMember(dict, member string) (old string) {
	old = c.member
	c.member = old + "Failed to read the '" + member + "' property from '" + dict + "': "
	return old
}

// RequiredMember throws the TypeError of a required dictionary member
// that is missing.
func (c *Call) RequiredMember(dict, member string) {
	c.member += "Failed to read the '" + member + "' property from '" + dict + "': "
	c.TypeError("Required member is undefined.")
}

// callKind is the kind of member a Call runs.
type callKind uint8

const (
	kindOp     callKind = iota // operation (the default; also a plain function)
	kindGetter                 // attribute getter
	kindSetter                 // attribute setter
	kindCtor                   // constructor
)

// Fn is a native function body.
type Fn func(c *Call) js.Value

// SetFn is an accessor setter body.
type SetFn func(c *Call, v js.Value)

// Class is a WebIDL interface bound into one Window's runtime.
type Class struct {
	JS     *js.Class
	W      *Window
	Name   string
	Parent *Class
	// NoBrand disables the automatic `this` check (for interfaces whose
	// members are shared by unrelated host objects).
	NoBrand bool
	// global is set for a [Global] interface: its attributes and
	// operations are own properties of this object (see members).
	global *js.Object
	// unforgeable lists the [LegacyUnforgeable] members, defined as
	// non-configurable own properties of every instance (applyUnforgeable).
	unforgeable []unforgeableMember
	// unscopables is the prototype's @@unscopables object (Unscopable).
	unscopables *js.Object
	// pristine keeps the member functions as defined (before page script
	// can replace them): for the interfaces a Window implements every
	// member (keepPristine), for other interfaces eager members and lazy
	// members another realm has forwarded a call to (pristineFuncs).
	// Another realm's operation called with this realm's object as `this`
	// runs them (forwardWindow, forwardForeign).
	pristine map[string]pristineMember
}

// pristineMember is a member's operation (fn) or accessor (get, set). A
// member defined lazily keeps its record instead: pristineFuncs creates
// private function objects from it when a forwarded call first needs them.
type pristineMember struct {
	fn, get, set *js.Object
	lazy         *lazyMember
}

// pristineFuncs returns cl's pristine member with its function objects
// created. A member missing from cl.pristine is looked up among the
// window's lazy member records (lazyArena) and cl's [LegacyUnforgeable]
// members, neither of which page script can replace, and kept in
// cl.pristine once resolved.
func (cl *Class) pristineFuncs(member string) (pristineMember, bool) {
	m, ok := cl.pristine[member]
	if !ok && !cl.keepsAllPristine() {
		if lm := cl.W.findLazyMember(cl, member); lm != nil {
			m, ok = pristineMember{lazy: lm}, true
		}
	}
	if !ok {
		for i := len(cl.unforgeable) - 1; i >= 0; i-- {
			u := &cl.unforgeable[i]
			if u.name == member {
				if u.get != nil {
					return pristineMember{get: u.get, set: u.set}, true
				}
				return pristineMember{fn: u.value.Object()}, true
			}
		}
		return m, false
	}
	if m.lazy != nil {
		f, s := m.lazy.ResolveLazy()
		if m.lazy.kind == lazyAttr {
			m = pristineMember{get: f, set: s}
		} else {
			m = pristineMember{fn: f}
		}
		if cl.pristine == nil {
			cl.pristine = make(map[string]pristineMember)
		}
		cl.pristine[member] = m
	}
	return m, ok
}

// keepsAllPristine reports whether cl.pristine records every member of
// cl (keepPristine): the interfaces a Window implements, whose members
// forwardWindow uses.
func (cl *Class) keepsAllPristine() bool { return cl.Name == "Window" || cl.Name == "EventTarget" }

// pristineCall returns the pristine function that runs member of cl
// (setter selects an attribute's setter) and the arguments to pass it.
// fn is nil with ok true for the setter of a readonly attribute, and with
// ok false when cl has no pristine record of member.
func (cl *Class) pristineCall(member string, setter bool, args []js.Value) (fn *js.Object, _ []js.Value, ok bool) {
	pm, ok := cl.pristineFuncs(member)
	fn = pm.fn
	switch {
	case !ok:
	case setter:
		fn = pm.set
		if len(args) > 1 {
			args = args[:1]
		}
	case fn == nil:
		fn = pm.get
		args = nil
	}
	return fn, args, ok
}

// lazyArenaBlock is the number of lazyMember records per block of a
// window's lazyArena (48-byte records: a 6 KiB size class).
const lazyArenaBlock = 128

// newLazyMember allocates a lazyMember record in w's lazyArena. The arena
// keeps every record: it is the pristine definition of the interface
// members, which forwarded calls from other realms use (pristineFuncs)
// after page script replaced or deleted the property. Allocating records
// in blocks costs no more memory than allocating them one by one.
func (w *Window) newLazyMember() *lazyMember {
	n := len(w.lazyArena)
	if n == 0 || len(w.lazyArena[n-1]) == cap(w.lazyArena[n-1]) {
		w.lazyArena = append(w.lazyArena, make([]lazyMember, 0, lazyArenaBlock))
		n++
	}
	b := &w.lazyArena[n-1]
	*b = (*b)[:len(*b)+1] // within capacity: records never move
	return &(*b)[len(*b)-1]
}

// findLazyMember returns the last lazy member record named member that
// cl defined (a later definition replaces an earlier one), or nil.
func (w *Window) findLazyMember(cl *Class, member string) *lazyMember {
	for i := len(w.lazyArena) - 1; i >= 0; i-- {
		b := w.lazyArena[i]
		for j := len(b) - 1; j >= 0; j-- {
			if m := &b[j]; m.cl == cl && m.name == member {
				return m
			}
		}
	}
	return nil
}

// lazyMember is a regular operation or attribute of an interface whose
// function objects are created when the property is first used
// (js.LazyProperty): a realm defines thousands of members and a page uses
// few of them. ResolveLazy builds exactly what the eager definition built.
type lazyMember struct {
	cl     *Class
	name   string
	fn     Fn    // operation, or attribute getter
	set    SetFn // attribute setter (nil: readonly)
	length int32
	kind   uint8
}

const (
	lazyMethod        uint8 = iota // Method: brand and required-argument checks
	lazyMethodOptArgs              // MethodOptArgs: brand check only
	lazyPromiseMethod              // PromiseMethod: exceptions reject the returned promise
	lazyAttr                       // Getter, Prop
)

// ResolveLazy implements js.LazyProperty.
func (m *lazyMember) ResolveLazy() (fn, set *js.Object) {
	cl := m.cl
	w := cl.W
	full := cl.Name + "." + m.name
	switch m.kind {
	case lazyMethod:
		return w.rt.NewFunction(m.name, int(m.length), w.wrapFn(full, cl.branded(m.name, arity(int(m.length), m.fn)))), nil
	case lazyMethodOptArgs:
		return w.rt.NewFunction(m.name, int(m.length), w.wrapFn(full, cl.branded(m.name, m.fn))), nil
	case lazyPromiseMethod:
		return w.rt.NewFunction(m.name, int(m.length), w.wrapFn(full, cl.promiseOp(m.name, int(m.length), m.fn))), nil
	}
	fn = w.rt.NewFunction("get "+m.name, 0, w.wrapFn(full, cl.brandedGet(m.name, m.fn)))
	if m.set != nil {
		set = w.rt.NewFunction("set "+m.name, 1, w.wrapFn(full, cl.attrSetter(m.name, m.set)))
	}
	return fn, set
}

// attrSetter is the body of an attribute's setter function.
func (cl *Class) attrSetter(name string, set SetFn) Fn {
	return cl.brandedSet(name, func(c *Call) js.Value {
		if len(c.Args) == 0 {
			c.Need(1) // (a setter function called directly, without a value)
		}
		set(c, c.Arg(0))
		return js.Undefined
	})
}

// lazyOp installs a regular operation on the interface's members object
// like defineOp, creating its function on first use.
func (cl *Class) lazyOp(kind uint8, name string, length int, fn Fn) {
	m := cl.W.newLazyMember()
	*m = lazyMember{cl: cl, name: name, fn: fn, length: int32(length), kind: kind}
	cl.members().DefineLazyMethod(name, m, true, true, true)
	cl.keepPristine(cl.members(), name, pristineMember{lazy: m})
}

// lazyAttrDef installs an attribute accessor on the interface's members
// object like defineAttr, creating its functions on first use.
func (cl *Class) lazyAttrDef(name string, get Fn, set SetFn) {
	m := cl.W.newLazyMember()
	*m = lazyMember{cl: cl, name: name, fn: get, set: set, kind: lazyAttr}
	cl.members().DefineLazyAccessor(name, m, true, true)
	cl.keepPristine(cl.members(), name, pristineMember{lazy: m})
}

// unforgeableMember is one [LegacyUnforgeable] attribute (get, set) or
// operation (value).
type unforgeableMember struct {
	name     string
	get, set *js.Object
	value    js.Value
}

// jsErr is a Go error that converts into a native JS error. ctx is the
// exception context a binding call put in front of msg (Call.inContext):
// the error's message is ctx+msg.
type jsErr struct {
	kind js.ErrorKind
	msg  string
	ctx  string
}

func (e *jsErr) Error() string { return e.kind.String() + ": " + e.ctx + e.msg }

// TypeErr returns an error that becomes a JS TypeError.
func TypeErr(format string, args ...any) error {
	return &jsErr{kind: js.TypeError, msg: fmt.Sprintf(format, args...)}
}

// RangeErr returns an error that becomes a JS RangeError.
func RangeErr(format string, args ...any) error {
	return &jsErr{kind: js.RangeError, msg: fmt.Sprintf(format, args...)}
}

// DOMErr returns an error that becomes a JS DOMException.
func DOMErr(name, msg string) error { return &dom.DOMException{Name: name, Message: msg} }

// wrapFn converts a Fn into a js.NativeFunc with panic recovery.
func (w *Window) wrapFn(name string, fn Fn) js.NativeFunc {
	return func(rt *js.Runtime, this js.Value, args []js.Value) (ret js.Value, err error) {
		// [CEReactions]: every binding call gets its own element queue,
		// whose reactions run when the call returns (customelements.go).
		ce := w.ceActive()
		if ce != nil {
			ce.push()
		}
		w.hostPoll.calls++
		c := w.newCall(rt, this, args, name)
		defer func() {
			if r := recover(); r != nil {
				ret = js.Undefined
				if ts, ok := r.(throwSignal); ok {
					r = throwSignal{c.inContext(ts.err)} // (thrown past the Call helpers)
				}
				err = w.recovered(r, c.Name)
			}
			w.freeCall(c)
			w.hostPollExit()
			if ce != nil {
				ce.popInvoke()
			}
		}()
		ret = fn(c)
		if e := w.hostPoll.intr; e != nil {
			// host work stopped early for an interrupt: terminate now
			// rather than hand the partial result to script
			return js.Undefined, e
		}
		return ret, nil
	}
}

// newCall returns a Call record for one binding invocation. Records are
// recycled (freeCall) because a Call escapes to the heap through the
// indirect fn(c) call, and one allocation per DOM call is a large share of
// the binding overhead. A binding must therefore not keep its *Call (or a
// closure using it) past its return: copy the fields it needs instead.
// TestCallNotRetained enforces this for the package sources.
func (w *Window) newCall(rt *js.Runtime, this js.Value, args []js.Value, name string) *Call {
	if n := len(w.callFree); n > 0 {
		c := w.callFree[n-1]
		w.callFree = w.callFree[:n-1]
		*c = Call{W: w, RT: rt, This: this, Args: args, Name: name}
		return c
	}
	return &Call{W: w, RT: rt, This: this, Args: args, Name: name}
}

// freeCall recycles c (see newCall). The free list is bounded; deeper
// nesting allocates.
func (w *Window) freeCall(c *Call) {
	if len(w.callFree) < 32 {
		*c = Call{}
		w.callFree = append(w.callFree, c)
	}
}

// recovered converts a recovered panic value into an error.
func (w *Window) recovered(r any, name string) error {
	switch x := r.(type) {
	case throwSignal:
		if e := w.hostPoll.intr; e != nil {
			return e // the work failed because the script was terminated (dombudget.go)
		}
		return w.toJSError(x.err)
	case *js.InterruptedError:
		return x
	case *js.Exception:
		return x
	}
	if w.opts.Debug {
		w.consoleOut("error", fmt.Sprintf("internal error in %s: %v\n%s", name, r, debug.Stack()))
	}
	return w.rt.NewError(js.GenericError, "internal error in %s: %v", name, r)
}

// Func creates a standalone JS function.
func (w *Window) Func(name string, length int, fn Fn) *js.Object {
	return w.rt.NewFunction(name, length, w.wrapFn(name, fn))
}

// DefineClass defines an interface. parent is the name of an already
// defined class ("" for none). ctor nil makes `new X()` throw "Illegal
// constructor". The constructor is exposed on the global object.
func (w *Window) DefineClass(name, parent string, ctor Fn, ctorLen int) *Class {
	var p *Class
	if parent != "" {
		p = w.classes[parent]
		if p == nil {
			panic("webapi: undefined parent class " + parent + " for " + name)
		}
	}
	def := js.ClassDef{Name: name, Length: ctorLen}
	if p != nil {
		def.Parent = p.JS
	}
	var cl *Class
	if ctor != nil {
		def.Constructor = w.wrapFn(name, func(c *Call) js.Value {
			c.kind = kindCtor
			if len(c.Args) < ctorLen {
				c.Need(ctorLen)
			}
			r := ctor(c)
			if o := c.This.Object(); o != nil && cl.hasUnforgeable() {
				cl.applyUnforgeable(o)
			}
			return r
		})
	}
	cl = &Class{JS: w.rt.DefineClass(def), W: w, Name: name, Parent: p}
	w.classes[name] = cl
	w.global.DefineDataProperty(name, cl.JS.Ctor().Value(), true, false, true)
	return cl
}

// constructorsLast lists each interface prototype's "constructor" after
// the members defined so far, as Blink installs it after the attributes
// and operations, and its keys in Chromium's order where blinkorder.go
// has it (Object.getOwnPropertyNames(X.prototype) order).
func (w *Window) constructorsLast() {
	for _, cl := range w.classes {
		cl.JS.ConstructorLast()
	}
}

// HiddenClass defines a class that is not exposed on the global object.
func (w *Window) HiddenClass(name, parent string) *Class {
	cl := w.DefineClass(name, parent, nil, 0)
	w.global.Delete(w.rt, name)
	return cl
}

// Class returns a previously defined class (nil if unknown).
func (w *Window) Class(name string) *Class { return w.classes[name] }

// Proto is the class prototype object.
func (cl *Class) Proto() *js.Object { return cl.JS.Prototype() }

// Ctor is the class constructor.
func (cl *Class) Ctor() *js.Object { return cl.JS.Ctor() }

// Is reports whether o is an instance (prototype chain) with a host, or
// a membrane proxy of another realm's node implementing the interface.
func (cl *Class) Is(o *js.Object) bool {
	return o != nil && o.Host() != nil && (cl.JS.InstanceOf(o) || cl.isForeignNode(o))
}

// isForeignNode reports whether o is w's membrane proxy of a node of
// another realm (frames.go nodeProxy) whose interface inherits from cl:
// platform objects of other realms pass brand checks, as in browsers.
func (cl *Class) isForeignNode(o *js.Object) bool {
	n, ok := o.Host().(*dom.Node)
	w := cl.W
	if !ok || n == nil || w.fr == nil {
		return false
	}
	if _, ok := w.fr.proxied[o]; !ok {
		return false
	}
	for c, i := w.classForNode(n), 0; c != nil && i < 32; c, i = c.Parent, i+1 {
		if c == cl {
			return true
		}
	}
	return false
}

// forwardForeign runs member on `this` when it is w's membrane proxy of
// a platform object of another same-origin realm (frames.go): the
// operation or attribute runs in that realm with its own (pristine)
// implementation, as browsers run it on the object (brand checks do not
// depend on the realm) and create the results in the relevant realm of
// `this` (webidl/current-realm.html). setter selects an attribute's
// setter. A page script's replacement of the member in that realm is not
// called: consent managers wrap Element.prototype.getAttribute and call a
// clean iframe's getAttribute from the wrapper, which must not recurse.
func (cl *Class) forwardForeign(c *Call, member string, setter bool) (js.Value, bool) {
	w := cl.W
	o := c.This.Object()
	if o == nil || w.fr == nil {
		return js.Undefined, false
	}
	pi, ok := w.fr.proxied[o]
	if !ok || pi.owner == nil || pi.owner == w {
		return js.Undefined, false
	}
	from := pi.owner
	fcl := from.classes[cl.Name]
	if fcl == nil || pi.orig.Host() == nil || !fcl.JS.InstanceOf(pi.orig) {
		return js.Undefined, false
	}
	args := make([]js.Value, len(c.Args))
	for i, a := range c.Args {
		args[i] = from.importValue(w, a)
	}
	fn, args, ok := fcl.pristineCall(member, setter, args)
	var res js.Value
	var err error
	from.inRealm(func() {
		switch {
		case fn != nil:
			res, err = from.rt.Call(fn.Value(), pi.orig.Value(), args...)
		case ok && setter:
			res = js.Undefined // readonly attribute: the assignment is ignored
		default:
			err = from.toJSError(TypeErr("Illegal invocation"))
		}
	})
	if err != nil {
		c.Throw(w.foreignError(from, err))
	}
	return w.importValue(from, res), true
}

// forwardWindow runs member on `this` when it is w's WindowProxy of
// another same-origin window: the operation or attribute runs in that
// window with its own (pristine) implementation. WebIDL's brand check
// accepts any realm's Window, and the operation acts on that Window
// (frame.contentWindow.setTimeout.bind(window) schedules on window, as in
// browsers; ad scripts take clean timers from a hidden iframe this way).
func (cl *Class) forwardWindow(c *Call, member string, setter bool) (js.Value, bool) {
	w := cl.W
	o := c.This.Object()
	if o == nil {
		return js.Undefined, false
	}
	h, ok := o.Host().(*windowProxyHost)
	if !ok || h.w != w || h.target == nil || h.target == w || !w.sameOriginWith(h.target) {
		return js.Undefined, false
	}
	t := h.target
	tcl := t.classes[cl.Name]
	if tcl == nil || t.global == nil || !(tcl.global == t.global || tcl.JS.InstanceOf(t.global)) {
		return js.Undefined, false
	}
	args := make([]js.Value, len(c.Args))
	for i, a := range c.Args {
		args[i] = t.importValue(w, a)
	}
	fn, args, ok := tcl.pristineCall(member, setter, args)
	var res js.Value
	var err error
	t.inRealm(func() {
		switch {
		case fn != nil:
			res, err = t.rt.Call(fn.Value(), t.global.Value(), args...)
		case ok && setter:
			res = js.Undefined // readonly attribute: the assignment is ignored
		default:
			err = t.toJSError(TypeErr("Illegal invocation"))
		}
	})
	if err != nil {
		c.Throw(w.foreignError(t, err))
	}
	return w.importValue(t, res), true
}

// branded wraps the body of an operation with the receiver check.
func (cl *Class) branded(member string, fn Fn) Fn { return cl.brandedKind(member, kindOp, false, fn) }

// brandedGet is branded for an attribute getter.
func (cl *Class) brandedGet(member string, fn Fn) Fn {
	return cl.brandedKind(member, kindGetter, false, fn)
}

// brandedSet is branded for an attribute setter.
func (cl *Class) brandedSet(member string, fn Fn) Fn {
	return cl.brandedKind(member, kindSetter, false, fn)
}

// brandedKind wraps fn, the body of a member of the given kind, with the
// receiver check; promise marks a promise-returning operation or
// attribute (see Call.promise).
func (cl *Class) brandedKind(member string, kind callKind, promise bool, fn Fn) Fn {
	name := cl.Name + "." + member
	setter := kind == kindSetter
	if cl.NoBrand {
		return func(c *Call) js.Value {
			c.Name, c.kind, c.promise = name, kind, promise
			if c.This.IsNullish() {
				c.This = c.W.global.Value()
			}
			return fn(c)
		}
	}
	return func(c *Call) js.Value {
		c.Name, c.kind, c.promise = name, kind, promise
		if c.This.IsNullish() {
			c.This = c.W.global.Value()
		}
		o := c.This.Object()
		if o != nil && o == cl.global {
			return fn(c) // [Global] member on the global itself
		}
		if o == nil || o.Host() == nil || !cl.JS.InstanceOf(o) {
			if v, ok := cl.forwardForeign(c, member, setter); ok {
				return v
			}
			if v, ok := cl.forwardWindow(c, member, setter); ok {
				return v
			}
			if !cl.Is(o) {
				c.TypeError("Illegal invocation")
			}
		}
		return fn(c)
	}
}

// Method adds a prototype method (a regular operation: writable,
// enumerable and configurable, WebIDL 3.7.7).
//
// length is the number of required arguments (the function's length):
// fewer arguments throw a TypeError before fn runs (WebIDL 3.7.7
// overload resolution, step "if args < shortest required length").
func (cl *Class) Method(name string, length int, fn Fn) *Class {
	cl.lazyOp(lazyMethod, name, length, fn)
	return cl
}

// PromiseMethod adds a promise-returning operation: every exception,
// including the `this` check and argument conversion, rejects the
// returned promise instead of being thrown (WebIDL 3.7.7, "if the
// operation returns a promise type").
func (cl *Class) PromiseMethod(name string, length int, fn Fn) *Class {
	cl.lazyOp(lazyPromiseMethod, name, length, fn)
	return cl
}

// promiseOp is the body of a promise-returning operation (PromiseMethod).
func (cl *Class) promiseOp(name string, length int, fn Fn) Fn {
	w := cl.W
	inner := cl.brandedKind(name, kindOp, true, arity(length, fn))
	return func(c *Call) (ret js.Value) {
		defer func() {
			if r := recover(); r != nil {
				ts, ok := r.(throwSignal)
				var ie *js.InterruptedError
				if !ok || errors.As(ts.err, &ie) {
					panic(r)
				}
				ret = w.RejectedPromise(c.inContext(ts.err))
			}
		}()
		return inner(c)
	}
}

// PromiseGetter adds a read-only attribute of a promise type: a failed
// `this` check returns a rejected promise instead of throwing.
func (cl *Class) PromiseGetter(name string, get Fn) *Class {
	w := cl.W
	inner := cl.brandedKind(name, kindGetter, true, get)
	cl.defineAttr(cl.members(), name, w.wrapFn(cl.Name+"."+name, func(c *Call) (ret js.Value) {
		defer func() {
			if r := recover(); r != nil {
				ts, ok := r.(throwSignal)
				var ie *js.InterruptedError
				if !ok || errors.As(ts.err, &ie) {
					panic(r)
				}
				ret = w.RejectedPromise(c.inContext(ts.err))
			}
		}()
		return inner(c)
	}), nil)
	return cl
}

// MethodOptArgs adds an operation whose length counts optional
// arguments (async iterator return(value), WebIDL 3.7.10.2): no
// required-argument check.
func (cl *Class) MethodOptArgs(name string, length int, fn Fn) *Class {
	cl.lazyOp(lazyMethodOptArgs, name, length, fn)
	return cl
}

// arity wraps fn with the required-argument count check.
func arity(length int, fn Fn) Fn {
	if length <= 0 {
		return fn
	}
	return func(c *Call) js.Value {
		if len(c.Args) < length {
			c.Need(length)
		}
		return fn(c)
	}
}

// defineOp installs a native operation on o with the WebIDL attributes of
// operations ({writable, enumerable, configurable}).
func (cl *Class) defineOp(o *js.Object, name string, length int, fn js.NativeFunc) {
	f := cl.W.rt.NewFunction(name, length, fn)
	o.DefineDataProperty(name, f.Value(), true, true, true)
	cl.keepPristine(o, name, pristineMember{fn: f})
}

// keepPristine records m for forwardWindow and forwardForeign: every
// member of an interface that a Window implements, and the members of
// other interfaces defined eagerly (a lazily defined member's record stays
// in the window's lazyArena). o is the object m is defined on.
func (cl *Class) keepPristine(o *js.Object, name string, m pristineMember) {
	if o != cl.members() {
		return
	}
	if m.lazy != nil && !cl.keepsAllPristine() {
		if cl.pristine != nil {
			delete(cl.pristine, name)
		}
		return
	}
	if cl.pristine == nil {
		cl.pristine = make(map[string]pristineMember)
	}
	cl.pristine[name] = m
}

// members is the object holding the interface's regular attributes and
// operations: the prototype, or the global object itself for a [Global]
// interface (WebIDL 3.7.5, 3.7.6: Window, WorkerGlobalScope).
func (cl *Class) members() *js.Object {
	if cl.global != nil {
		return cl.global
	}
	return cl.Proto()
}

// defineAttr installs an attribute accessor (enumerable, configurable;
// getter named "get <name>" with length 0, setter "set <name>" with
// length 1).
func (cl *Class) defineAttr(o *js.Object, name string, get, set js.NativeFunc) {
	rt := cl.W.rt
	var g, s *js.Object
	if get != nil {
		g = rt.NewFunction("get "+name, 0, get)
	}
	if set != nil {
		s = rt.NewFunction("set "+name, 1, set)
	}
	o.DefineAccessor(name, g, s, true, true)
	cl.keepPristine(o, name, pristineMember{get: g, set: s})
}

// Getter adds a read-only accessor.
func (cl *Class) Getter(name string, get Fn) *Class {
	cl.lazyAttrDef(name, get, nil)
	return cl
}

// Prop adds a read/write accessor.
func (cl *Class) Prop(name string, get Fn, set SetFn) *Class {
	// a nil set is a readonly attribute without [Replaceable]: the
	// assignment is ignored in sloppy mode; it stays an accessor without
	// setter
	cl.lazyAttrDef(name, get, set)
	return cl
}

// UnforgeableProp adds a [LegacyUnforgeable] attribute: an own,
// non-configurable accessor of each instance instead of a prototype
// member (WebIDL 3.7.6). set may be nil (readonly). Instances get it from
// applyUnforgeable, which the wrapper factories and constructors call.
func (cl *Class) UnforgeableProp(name string, get Fn, set SetFn) *Class {
	rt := cl.W.rt
	m := unforgeableMember{name: name}
	m.get = rt.NewFunction("get "+name, 0, cl.W.wrapFn(cl.Name+"."+name, cl.brandedGet(name, get)))
	if set != nil {
		m.set = rt.NewFunction("set "+name, 1, cl.W.wrapFn(cl.Name+"."+name, cl.attrSetter(name, set)))
	}
	cl.unforgeable = append(cl.unforgeable, m)
	return cl
}

// UnforgeableMethod adds a [LegacyUnforgeable] operation (own,
// non-writable, non-configurable data property of each instance).
func (cl *Class) UnforgeableMethod(name string, length int, fn Fn) *Class {
	f := cl.W.rt.NewFunction(name, length, cl.W.wrapFn(cl.Name+"."+name, cl.branded(name, fn)))
	cl.unforgeable = append(cl.unforgeable, unforgeableMember{name: name, value: f.Value()})
	return cl
}

// hasUnforgeable reports whether cl or an ancestor has unforgeable members.
func (cl *Class) hasUnforgeable() bool {
	for c := cl; c != nil; c = c.Parent {
		if len(c.unforgeable) > 0 {
			return true
		}
	}
	return false
}

// applyUnforgeable defines the [LegacyUnforgeable] members of cl and its
// ancestors on the new instance o.
func (cl *Class) applyUnforgeable(o *js.Object) {
	for c := cl; c != nil; c = c.Parent {
		for _, m := range c.unforgeable {
			if m.get != nil {
				o.DefineAccessor(m.name, m.get, m.set, true, false)
			} else {
				o.DefineDataProperty(m.name, m.value, false, true, false)
			}
		}
	}
}

// LenientProp adds a [LegacyLenientThis] attribute: with a `this` that
// does not implement the interface the getter returns undefined and the
// setter does nothing, instead of throwing.
func (cl *Class) LenientProp(name string, get Fn, set SetFn) *Class {
	ok := func(c *Call) bool { return cl.Is(c.This.Object()) }
	g := cl.W.wrapFn(cl.Name+"."+name, func(c *Call) js.Value {
		c.Name, c.kind = cl.Name+"."+name, kindGetter
		if !ok(c) {
			return js.Undefined
		}
		return get(c)
	})
	var s js.NativeFunc
	if set != nil {
		s = cl.W.wrapFn(cl.Name+"."+name, func(c *Call) js.Value {
			c.Name, c.kind = cl.Name+"."+name, kindSetter
			if ok(c) {
				set(c, c.Arg(0))
			}
			return js.Undefined
		})
	}
	cl.defineAttr(cl.members(), name, g, s)
	return cl
}

// PutForwards adds a readonly attribute with [PutForwards=target]:
// assigning to it assigns to the target attribute of the object the
// getter returns, read with an ordinary [[Get]] so overridden getters and
// setters are honoured (WebIDL 3.7.6, attribute setter steps 4.3).
func (cl *Class) PutForwards(name string, get Fn, target string) *Class {
	set := func(c *Call, v js.Value) {
		q := c.Get(c.This.Object(), name)
		qo := q.Object()
		if qo == nil {
			c.TypeError("Cannot forward the assignment to '%s': the attribute value is not an object.", name)
		}
		c.Call(c.W.helper("setNoThrow"), js.Undefined, q, js.String(target), v)
	}
	return cl.Prop(name, get, set)
}

// Replaceable adds a [Replaceable] readonly attribute: assignment
// replaces it with an own data property of the object
// (CreateDataProperty; a TypeError if that fails).
func (cl *Class) Replaceable(name string, get Fn) *Class {
	w := cl.W
	return cl.Prop(name, get, func(c *Call, v js.Value) {
		ok := c.Call(w.helper("createDataProp"), js.Undefined, c.This, js.String(name), v)
		if !ok.BoolValue() {
			c.TypeError("Cannot redefine property: %s", name)
		}
	})
}

// Unscopable records [Unscopable] members in the prototype's
// @@unscopables object (null prototype, each name true; the property is
// non-writable, non-enumerable, configurable).
func (cl *Class) Unscopable(names ...string) *Class {
	w := cl.W
	p := cl.Proto()
	uo := cl.unscopables
	if uo == nil {
		uo = w.rt.NewObject()
		uo.SetPrototype(nil)
		p.DefineDataPropertyKey(js.SymKey(js.SymUnscopables), uo.Value(), false, false, true)
		cl.unscopables = uo
	}
	for _, n := range names {
		uo.DefineDataProperty(n, js.Bool(true), true, true, true)
	}
	return cl
}

// Const defines a constant on constructor and prototype.
func (cl *Class) Const(name string, v float64) *Class {
	cl.JS.Constant(name, js.Number(v))
	return cl
}

// Static adds a static method on the constructor (enumerable, like
// regular operations).
func (cl *Class) Static(name string, length int, fn Fn) *Class {
	cl.defineOp(cl.Ctor(), name, length, cl.W.wrapFn(cl.Name+"."+name, arity(length, fn)))
	return cl
}

// Iterable makes instances iterable by aliasing Symbol.iterator to the
// given method name (e.g. "values" or "entries"). @@iterator is not
// enumerable (WebIDL 3.7.9.1).
func (cl *Class) Iterable(method string) *Class {
	p := cl.Proto()
	v, err := p.Get(cl.W.rt, method)
	if err == nil && v.IsObject() {
		p.DefineDataPropertyKey(js.SymKey(js.SymIterator), v, true, false, true)
	}
	return cl
}

// ---------------------------------------------------------------------------
// Call helpers

// Throw throws err (converted with toJSError), with the context of the
// call in front of its message (inContext).
func (c *Call) Throw(err error) {
	panic(throwSignal{c.inContext(err)})
}

// Check throws err if non-nil.
func (c *Call) Check(err error) {
	if err != nil {
		panic(throwSignal{c.inContext(err)})
	}
}

// TypeError throws a TypeError.
func (c *Call) TypeError(format string, args ...any) {
	panic(throwSignal{c.inContext(&jsErr{kind: js.TypeError, msg: fmt.Sprintf(format, args...)})})
}

// RangeError throws a RangeError.
func (c *Call) RangeError(format string, args ...any) {
	panic(throwSignal{c.inContext(&jsErr{kind: js.RangeError, msg: fmt.Sprintf(format, args...)})})
}

// DOMError throws a DOMException.
func (c *Call) DOMError(name, msg string) {
	panic(throwSignal{c.inContext(&dom.DOMException{Name: name, Message: msg})})
}

// illegalInvocation is the message of a failed receiver check.
const illegalInvocation = "Illegal invocation"

// errContext returns the exception context of the call as Blink words it
// ("" for a function that is not an interface member).
func (c *Call) errContext() string {
	if c.kind == kindCtor {
		return "Failed to construct '" + c.Name + "': "
	}
	iface, member, ok := strings.Cut(c.Name, ".")
	if !ok {
		return ""
	}
	if iface == "WebAssembly" {
		// V8's own API: "WebAssembly.Memory.grow(): ", "WebAssembly.Module(): "
		switch c.kind {
		case kindGetter:
			return "get " + c.Name + "): " // (sic, V8 156)
		case kindSetter:
			return "set " + c.Name + "): "
		}
		return c.Name + "(): "
	}
	switch c.kind {
	case kindGetter:
		return "Failed to read the '" + member + "' property from '" + iface + "': "
	case kindSetter:
		return "Failed to set the '" + member + "' property on '" + iface + "': "
	}
	return "Failed to execute '" + member + "' on '" + iface + "': "
}

// hasErrContext reports whether the message of an error names the failing
// member already (strings spelled out at the throw site, exceptions of a
// nested binding call). A dictionary member's or a conversion's own
// "Failed to read the 'm' property from 'D': " / "Failed to convert value
// to 'T'." follows the context of the call and does not count.
func hasErrContext(msg, ctx string) bool {
	if !strings.HasPrefix(msg, "Failed to ") {
		return strings.HasPrefix(msg, "WebAssembly.")
	}
	if ctx != "" && strings.HasPrefix(msg, ctx) {
		return true
	}
	rest := msg[len("Failed to "):]
	for _, p := range [...]string{"execute '", "construct '", "set the '", "set a named property ", "set an indexed property ",
		"read a named property ", "delete a named property ", "execute on '"} {
		if strings.HasPrefix(rest, p) {
			return true
		}
	}
	return false
}

// trimOldContext removes the context of an earlier spelling of our
// messages, "Failed to execute 'member': ", which named no interface.
func trimOldContext(msg string) string {
	const p = "Failed to execute '"
	if !strings.HasPrefix(msg, p) {
		return msg
	}
	if i := strings.IndexByte(msg[len(p):], '\''); i >= 0 && strings.HasPrefix(msg[len(p)+i:], "': ") {
		return msg[len(p)+i+3:]
	}
	return msg
}

// inContext returns err with the context of the call in front of its
// message, as Blink's ExceptionState adds it to the TypeErrors,
// RangeErrors and DOMExceptions of a binding. Errors that are JS values
// already (exceptions of callbacks) pass unchanged.
func (c *Call) inContext(err error) error {
	switch e := err.(type) {
	case *jsErr:
		if e.ctx != "" {
			return err
		}
		if e.msg == illegalInvocation && !c.promise {
			return err
		}
		ctx := c.errContext()
		msg := trimOldContext(e.msg)
		if e.kind != js.TypeError && e.kind != js.RangeError || hasErrContext(msg, ctx) {
			return err
		}
		if ctx += c.member; ctx == "" {
			return err
		}
		return &jsErr{kind: e.kind, msg: msg, ctx: ctx}
	case *dom.DOMException:
		ctx := c.errContext()
		msg := trimOldContext(e.Message)
		if msg == "" || hasErrContext(msg, ctx) {
			return err
		}
		if m := c.blinkDOMMessage(e); m != "" {
			msg = m
		} else if ctx == "" {
			return err
		}
		return &dom.DOMException{Name: e.Name, Message: ctx + msg}
	case *js.Exception, *js.InterruptedError, *js.SyntaxError, nil:
		return err
	}
	var de *dom.DOMException
	if errors.As(err, &de) {
		return c.inContext(de)
	}
	// canvas.Error and similar: Name + IsDOMException()
	if ne, ok := err.(interface {
		IsDOMException() bool
		error
	}); ok {
		name, msg := splitErrName(ne.Error())
		if ne.IsDOMException() {
			return c.inContext(&dom.DOMException{Name: name, Message: msg})
		}
		kind := js.TypeError
		if name == "RangeError" {
			kind = js.RangeError
		}
		return c.inContext(&jsErr{kind: kind, msg: msg})
	}
	return err
}

// Arg returns argument i (undefined if missing).
func (c *Call) Arg(i int) js.Value {
	if i < len(c.Args) {
		return c.Args[i]
	}
	return js.Undefined
}

// Has reports whether argument i was passed and is not undefined.
func (c *Call) Has(i int) bool { return i < len(c.Args) && !c.Args[i].IsUndefined() }

// Need throws a TypeError if fewer than n arguments were passed.
func (c *Call) Need(n int) {
	if len(c.Args) < n {
		s := "s"
		if n == 1 {
			s = ""
		}
		c.TypeError("%d argument%s required, but only %d present.", n, s, len(c.Args))
	}
}

// Str converts argument i with ToString (DOMString).
func (c *Call) Str(i int) string { return c.W.toStr(c.Arg(i)) }

// StrOr returns def if argument i is undefined, else ToString.
func (c *Call) StrOr(i int, def string) string {
	if !c.Has(i) {
		return def
	}
	return c.Str(i)
}

// NullableStr converts a DOMString? argument; ok=false for null/undefined.
func (c *Call) NullableStr(i int) (string, bool) {
	v := c.Arg(i)
	if v.IsNullish() {
		return "", false
	}
	return c.W.toStr(v), true
}

// Num converts argument i with ToNumber (unrestricted double).
func (c *Call) Num(i int) float64 { return c.W.toNum(c.Arg(i)) }

// NumOr returns def when argument i is undefined.
func (c *Call) NumOr(i int, def float64) float64 {
	if !c.Has(i) {
		return def
	}
	return c.Num(i)
}

// Finite converts a restricted double argument (TypeError if NaN/Inf).
func (c *Call) Finite(i int) float64 {
	f := c.Num(i)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("The provided double value is non-finite.")
	}
	return f
}

// Long converts argument i to a WebIDL long.
func (c *Call) Long(i int) int { return int(toInt32(c.Num(i))) }

// LongOr returns def when argument i is undefined.
func (c *Call) LongOr(i int, def int) int {
	if !c.Has(i) {
		return def
	}
	return c.Long(i)
}

// ULong converts argument i to a WebIDL unsigned long.
func (c *Call) ULong(i int) uint32 { return toUint32(c.Num(i)) }

// ULongOr converts argument i to unsigned long, or def if undefined.
func (c *Call) ULongOr(i int, def uint32) uint32 {
	if !c.Has(i) {
		return def
	}
	return c.ULong(i)
}

// Bool converts argument i with ToBoolean.
func (c *Call) Bool(i int) bool { return c.RT.ToBoolean(c.Arg(i)) }

// Obj returns argument i as an object (nil if not an object).
func (c *Call) Obj(i int) *js.Object { return c.Arg(i).Object() }

// Func returns argument i if callable, nil for null/undefined, and throws
// a TypeError otherwise.
func (c *Call) Func(i int) *js.Object {
	v := c.Arg(i)
	if v.IsNullish() {
		return nil
	}
	if !v.IsCallable() {
		c.TypeError("parameter %d is not of type 'Function'.", i+1)
	}
	return v.Object()
}

// NodeArg returns argument i as a *dom.Node (TypeError otherwise).
func (c *Call) NodeArg(i int) *dom.Node {
	n := c.W.nodeOf(c.Arg(i))
	if n == nil {
		c.TypeError("parameter %d is not of type 'Node'.", i+1)
	}
	return n
}

// NullableNode returns argument i as a node; nil for null/undefined.
func (c *Call) NullableNode(i int) *dom.Node {
	v := c.Arg(i)
	if v.IsNullish() {
		return nil
	}
	return c.NodeArg(i)
}

// ElementArg returns argument i as an element.
func (c *Call) ElementArg(i int) *dom.Node {
	n := c.W.nodeOf(c.Arg(i))
	if n == nil || n.Type != dom.ElementNode {
		c.TypeError("parameter %d is not of type 'Element'.", i+1)
	}
	return n
}

// Host returns the host value of `this`.
func (c *Call) Host() any {
	if o := c.This.Object(); o != nil {
		return o.Host()
	}
	return nil
}

// Node returns `this` as a *dom.Node (TypeError otherwise).
func (c *Call) Node() *dom.Node {
	if n, ok := c.Host().(*dom.Node); ok {
		return n
	}
	c.TypeError("Illegal invocation")
	return nil
}

// Doc returns `this` as a document.
func (c *Call) Doc() *dom.Document {
	n := c.Node()
	if n.Type != dom.DocumentNode {
		c.TypeError("Illegal invocation")
	}
	return n.OwnerDocument
}

// HostAs returns `this`'s host value as T or throws "Illegal invocation".
func HostAs[T any](c *Call) T {
	if h, ok := c.Host().(T); ok {
		return h
	}
	c.TypeError("Illegal invocation")
	var zero T
	return zero
}

// ArgHost returns argument i's host value as T (ok=false otherwise).
func ArgHost[T any](c *Call, i int) (T, bool) {
	var zero T
	o := c.Arg(i).Object()
	if o == nil {
		return zero, false
	}
	h, ok := o.Host().(T)
	return h, ok
}

// Call calls fn with this and args; JS exceptions are rethrown.
func (c *Call) Call(fn js.Value, this js.Value, args ...js.Value) js.Value {
	v, err := c.RT.Call(fn, this, args...)
	c.Check(err)
	return v
}

// Get reads o[key], rethrowing exceptions.
func (c *Call) Get(o *js.Object, key string) js.Value {
	v, err := o.Get(c.RT, key)
	c.Check(err)
	return v
}

// ---------------------------------------------------------------------------
// Value helpers

// Str makes a JS string.
func Str(s string) js.Value { return js.String(s) }

// Num makes a JS number.
func Num(f float64) js.Value { return js.Number(f) }

// Int makes a JS number from an int.
func Int(i int) js.Value { return js.Number(float64(i)) }

// Bool makes a JS boolean.
func Bool(b bool) js.Value { return js.Bool(b) }

// StrOrNull returns s or null.
func StrOrNull(s string, ok bool) js.Value {
	if !ok {
		return js.Null
	}
	return js.String(s)
}

func (w *Window) toStr(v js.Value) string {
	if v.IsString() {
		return v.StringValue()
	}
	if v.IsSymbol() {
		// the conversion's own TypeError: it gets the context of the call
		// (exceptions of toString/valueOf methods pass as they are)
		panic(throwSignal{TypeErr("Cannot convert a Symbol value to a string")})
	}
	s, err := w.rt.ToString(v)
	if err != nil {
		panic(throwSignal{err})
	}
	return s
}

func (w *Window) toBool(v js.Value) bool { return w.rt.ToBoolean(v) }

func (w *Window) toNum(v js.Value) float64 {
	if v.IsNumber() {
		return v.Float()
	}
	f, err := w.rt.ToNumber(v)
	if err != nil {
		panic(throwSignal{err})
	}
	return f
}

func toInt32(f float64) int32 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	f = math.Trunc(f)
	f = math.Mod(f, 4294967296)
	if f < 0 {
		f += 4294967296
	}
	u := uint32(f)
	return int32(u)
}

func toUint32(f float64) uint32 { return uint32(toInt32(f)) }

// NewArray creates a JS array.
func (w *Window) NewArray(vals ...js.Value) js.Value { return w.rt.NewArray(vals...).Value() }

// StrArray makes a JS array of strings.
func (w *Window) StrArray(ss []string) js.Value {
	vals := make([]js.Value, len(ss))
	for i, s := range ss {
		vals[i] = js.String(s)
	}
	return w.rt.NewArray(vals...).Value()
}

// NodeArray makes a JS array of node wrappers.
func (w *Window) NodeArray(ns []*dom.Node) js.Value {
	vals := make([]js.Value, len(ns))
	for i, n := range ns {
		vals[i] = w.Wrap(n)
	}
	return w.rt.NewArray(vals...).Value()
}

// iterate calls fn for each element of the JS iterable v (sequence<T>
// conversion, WebIDL 3.2.27): @@iterator is read once and the iterator
// protocol is followed, so an overridden @@iterator or %ArrayIterator%
// next is honoured. Arrays whose iteration is untouched take a direct
// indexed path. It throws a TypeError for non-objects and for objects
// without @@iterator. At most max values are consumed.
func (c *Call) iterate(v js.Value, max int, fn func(x js.Value)) {
	o := v.Object()
	if o == nil {
		c.TypeError("The provided value cannot be converted to a sequence.")
	}
	if o.IsArray() && c.W.pristineArrayIteration(o) {
		for i := 0; i < o.Len() && i < max; i++ { // length re-read: fn may run script
			x, err := o.Index(c.RT, i)
			c.Check(err)
			fn(x)
		}
		return
	}
	arr := c.Call(c.W.helper("sequence"), js.Undefined, v, js.Number(float64(max)))
	ao := arr.Object()
	n := ao.Len()
	for i := 0; i < n && i < max; i++ {
		x, err := ao.Index(c.RT, i)
		c.Check(err)
		fn(x)
	}
}

// captureIterIntrinsics records Array.prototype.values and
// %ArrayIteratorPrototype%.next before page script runs.
func (w *Window) captureIterIntrinsics() {
	rt := w.rt
	if fc, _ := w.global.Get(rt, "Function"); fc.Object() != nil {
		if fp, _ := fc.Object().Get(rt, "prototype"); fp.Object() != nil {
			for i, k := range []string{"toString", "call", "apply"} {
				w.fnIntrinsics[i], _ = fp.Object().OwnDataValue(js.StrKey(k))
			}
		}
	}
	if pc, _ := w.global.Get(rt, "Promise"); pc.Object() != nil {
		if pp, _ := pc.Object().Get(rt, "prototype"); pp.Object() != nil {
			w.promiseThen, _ = pp.Object().OwnDataValue(js.StrKey("then"))
		}
	}
	arr, err := w.global.Get(rt, "Array")
	if err != nil || arr.Object() == nil {
		return
	}
	ap, _ := arr.Object().Get(rt, "prototype")
	if ap.Object() == nil {
		return
	}
	vals, _ := ap.Object().GetKey(rt, js.SymKey(js.SymIterator))
	it, err := rt.Call(vals, ap)
	if err != nil || it.Object() == nil {
		return
	}
	w.arrayValues = vals.Object()
	w.arrayIterProto = it.Object().Prototype()
	if w.arrayIterProto != nil {
		w.arrayIterNext, _ = w.arrayIterProto.OwnDataValue(js.StrKey("next"))
	}
}

// addIndexedIterators gives the interfaces that support indexed
// properties (an indexed getter and an integer length) the @@iterator
// WebIDL defines for them, %Array.prototype.values% (3.7.9), when they
// declare no iterable of their own: new Blob(selectElement), for...of
// over a FileList. An interface that inherits its indexed properties
// (RadioNodeList, HTMLOptionsCollection, HTMLFormControlsCollection) has
// the property on its own prototype too, as in Blink.
func (w *Window) addIndexedIterators() {
	if w.arrayValues == nil {
		return
	}
	key := js.SymKey(js.SymIterator)
	for _, cl := range w.classes {
		p := cl.Proto()
		if p == nil || cl.global != nil || !supportsIndexed(w.rt, cl) {
			continue
		}
		// (an @@iterator that is another function is the iterable the
		// interface, or the one it inherits from, declares)
		if v, err := p.GetKey(w.rt, key); err != nil || !v.IsUndefined() && v.Object() != w.arrayValues {
			continue
		}
		p.DefineDataPropertyKey(key, w.arrayValues.Value(), true, false, true)
	}
}

// supportsIndexed reports whether cl, or an interface it inherits from,
// supports indexed properties: it has an item() operation and a length
// attribute, or is one of the interfaces whose indexed getter is
// unnamed.
func supportsIndexed(rt *js.Runtime, cl *Class) bool {
	for c, depth := cl, 0; c != nil && depth < 64; c, depth = c.Parent, depth+1 {
		switch c.Name {
		case "HTMLFormElement", "TextTrackList", "AudioTrackList", "VideoTrackList", "SourceBufferList",
			"TextTrackCueList", "ImageTrackList", "CSSKeyframesRule":
			return true
		}
		p := c.Proto()
		if p == nil {
			continue
		}
		if _, ok := p.OwnDataValue(js.StrKey("item")); ok {
			if has, _ := p.Has(rt, "length"); has {
				return true
			}
		}
	}
	return false
}

// pristineArrayIteration reports whether iterating array o with the
// iterator protocol is observably the same as reading its indices: its
// @@iterator is the original Array.prototype.values and
// %ArrayIteratorPrototype%.next was not replaced. The @@iterator lookup
// is the one Get the conversion performs anyway.
func (w *Window) pristineArrayIteration(o *js.Object) bool {
	if w.arrayValues == nil || w.arrayIterProto == nil {
		return false
	}
	m, err := o.GetKey(w.rt, js.SymKey(js.SymIterator))
	if err != nil || m.Object() != w.arrayValues {
		return false
	}
	next, ok := w.arrayIterProto.OwnDataValue(js.StrKey("next"))
	return ok && next.Object() != nil && next.Object() == w.arrayIterNext.Object()
}

// Sequence converts an iterable to a slice of values.
func (c *Call) Sequence(v js.Value) []js.Value {
	var out []js.Value
	c.iterate(v, 1<<24, func(x js.Value) { out = append(out, x) })
	return out
}

// ---------------------------------------------------------------------------
// Error conversion

// toJSError converts Go errors (dom.DOMException, canvas errors, jsErr) into
// throwable JS exceptions.
func (w *Window) toJSError(err error) error {
	if err == nil {
		return nil
	}
	switch e := err.(type) {
	case *js.Exception, *js.InterruptedError:
		return err
	case *js.SyntaxError:
		if e.Value.IsObject() {
			return w.rt.Throw(e.Value)
		}
		return w.rt.NewError(js.SyntaxErrorKind, "%s", e.Msg)
	case *jsErr:
		jerr := w.rt.NewError(e.kind, "%s", e.ctx+e.msg)
		if x, ok := jerr.(*js.Exception); ok && e.ctx != "" {
			// Blink adds the context to the message after V8 has fixed
			// the first line of the stack: that line keeps the bare text
			// (thrown or rejecting a promise alike).
			w.rt.SetStackMessage(x.Value.Object(), e.msg)
		}
		return jerr
	case *dom.DOMException:
		return w.rt.Throw(w.newDOMException(e.Name, e.Message))
	}
	var de *dom.DOMException
	if errors.As(err, &de) {
		return w.rt.Throw(w.newDOMException(de.Name, de.Message))
	}
	// canvas.Error and similar: Name + IsDOMException().
	if ne, ok := err.(interface {
		IsDOMException() bool
		error
	}); ok {
		name, msg := splitErrName(ne.Error())
		if ne.IsDOMException() {
			return w.rt.Throw(w.newDOMException(name, msg))
		}
		kind := js.TypeError
		if name == "RangeError" {
			kind = js.RangeError
		}
		return w.rt.NewError(kind, "%s", msg)
	}
	return w.rt.NewError(js.GenericError, "%s", err.Error())
}

func splitErrName(s string) (string, string) {
	if i := strings.Index(s, ": "); i > 0 && !strings.Contains(s[:i], " ") {
		return s[:i], s[i+2:]
	}
	if !strings.Contains(s, " ") {
		return s, ""
	}
	return "Error", s
}
