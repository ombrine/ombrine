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
	Name string // "Interface.member", for error messages
}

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
}

// jsErr is a Go error that converts into a native JS error.
type jsErr struct {
	kind js.ErrorKind
	msg  string
}

func (e *jsErr) Error() string { return e.kind.String() + ": " + e.msg }

// TypeErr returns an error that becomes a JS TypeError.
func TypeErr(format string, args ...any) error {
	return &jsErr{js.TypeError, fmt.Sprintf(format, args...)}
}

// RangeErr returns an error that becomes a JS RangeError.
func RangeErr(format string, args ...any) error {
	return &jsErr{js.RangeError, fmt.Sprintf(format, args...)}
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
		defer func() {
			if r := recover(); r != nil {
				ret = js.Undefined
				err = w.recovered(r, name)
			}
			w.hostPollExit()
			if ce != nil {
				ce.popInvoke()
			}
		}()
		c := Call{W: w, RT: rt, This: this, Args: args, Name: name}
		ret = fn(&c)
		if e := w.hostPoll.intr; e != nil {
			// host work stopped early for an interrupt: terminate now
			// rather than hand the partial result to script
			return js.Undefined, e
		}
		return ret, nil
	}
}

// recovered converts a recovered panic value into an error.
func (w *Window) recovered(r any, name string) error {
	switch x := r.(type) {
	case throwSignal:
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
	if ctor != nil {
		def.Constructor = w.wrapFn(name, ctor)
	}
	cl := &Class{JS: w.rt.DefineClass(def), W: w, Name: name, Parent: p}
	w.classes[name] = cl
	w.global.DefineDataProperty(name, cl.JS.Ctor().Value(), true, false, true)
	return cl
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

// Is reports whether o is an instance (prototype chain) with a host.
func (cl *Class) Is(o *js.Object) bool {
	return o != nil && o.Host() != nil && cl.JS.InstanceOf(o)
}

func (cl *Class) branded(member string, fn Fn) Fn {
	name := cl.Name + "." + member
	if cl.NoBrand {
		return func(c *Call) js.Value {
			c.Name = name
			if c.This.IsNullish() {
				c.This = c.W.global.Value()
			}
			return fn(c)
		}
	}
	return func(c *Call) js.Value {
		c.Name = name
		if c.This.IsNullish() {
			c.This = c.W.global.Value()
		}
		o := c.This.Object()
		if o == nil || o.Host() == nil || !cl.JS.InstanceOf(o) {
			c.TypeError("Illegal invocation")
		}
		return fn(c)
	}
}

// Method adds a prototype method.
func (cl *Class) Method(name string, length int, fn Fn) *Class {
	cl.JS.Method(name, length, cl.W.wrapFn(cl.Name+"."+name, cl.branded(name, fn)))
	return cl
}

// Getter adds a read-only accessor.
func (cl *Class) Getter(name string, get Fn) *Class {
	cl.JS.Accessor(name, cl.W.wrapFn(cl.Name+"."+name, cl.branded(name, get)), nil)
	return cl
}

// Prop adds a read/write accessor.
func (cl *Class) Prop(name string, get Fn, set SetFn) *Class {
	var s js.NativeFunc
	if set != nil {
		sf := cl.branded(name, func(c *Call) js.Value {
			set(c, c.Arg(0))
			return js.Undefined
		})
		s = cl.W.wrapFn(cl.Name+"."+name, sf)
	} else {
		// [Replaceable]-less readonly attribute: setter ignored in sloppy
		// mode; keep it an accessor without setter.
	}
	cl.JS.Accessor(name, cl.W.wrapFn(cl.Name+"."+name, cl.branded(name, get)), s)
	return cl
}

// Const defines a constant on constructor and prototype.
func (cl *Class) Const(name string, v float64) *Class {
	cl.JS.Constant(name, js.Number(v))
	return cl
}

// Static adds a static method on the constructor.
func (cl *Class) Static(name string, length int, fn Fn) *Class {
	cl.JS.StaticMethod(name, length, cl.W.wrapFn(cl.Name+"."+name, fn))
	return cl
}

// Iterable makes instances iterable by aliasing Symbol.iterator to the
// given method name (e.g. "values" or "entries").
func (cl *Class) Iterable(method string) *Class {
	p := cl.Proto()
	v, err := p.Get(cl.W.rt, method)
	if err == nil && v.IsObject() {
		p.SetKey(cl.W.rt, js.SymKey(js.SymIterator), v)
	}
	return cl
}

// ---------------------------------------------------------------------------
// Call helpers

// Throw throws err (converted with toJSError).
func (c *Call) Throw(err error) {
	panic(throwSignal{err})
}

// Check throws err if non-nil.
func (c *Call) Check(err error) {
	if err != nil {
		panic(throwSignal{err})
	}
}

// TypeError throws a TypeError.
func (c *Call) TypeError(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if c.Name != "" && !strings.HasPrefix(msg, "Failed to") {
		msg = fmt.Sprintf("Failed to execute '%s': %s", c.Name, msg)
	}
	panic(throwSignal{&jsErr{js.TypeError, msg}})
}

// RangeError throws a RangeError.
func (c *Call) RangeError(format string, args ...any) {
	panic(throwSignal{&jsErr{js.RangeError, fmt.Sprintf(format, args...)}})
}

// DOMError throws a DOMException.
func (c *Call) DOMError(name, msg string) {
	panic(throwSignal{&dom.DOMException{Name: name, Message: msg}})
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
// conversion). It throws a TypeError for non-objects. At most max values.
func (c *Call) iterate(v js.Value, max int, fn func(x js.Value)) {
	o := v.Object()
	if o == nil {
		c.TypeError("The provided value cannot be converted to a sequence.")
	}
	if o.IsArray() {
		n := o.Len()
		for i := 0; i < n && i < max; i++ {
			x, err := o.Index(c.RT, i)
			c.Check(err)
			fn(x)
		}
		return
	}
	arr := c.Call(c.W.helper("arrayFrom"), js.Undefined, v)
	ao := arr.Object()
	n := ao.Len()
	for i := 0; i < n && i < max; i++ {
		x, err := ao.Index(c.RT, i)
		c.Check(err)
		fn(x)
	}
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
		return w.rt.NewError(e.kind, "%s", e.msg)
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
