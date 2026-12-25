package js

import "slices"

const (
	promisePending = iota
	promiseFulfilled
	promiseRejected
)

type promise struct {
	state     int
	result    Value
	reactions []*promiseReaction
	handled   bool
	tag       any // script tag of the rejection (only with a tag handler)
}

type promiseReaction struct {
	cap   *promiseCap
	onFul Value
	onRej Value
	goFn  func(v Value, rejected bool) error
	ref   any // what goFn keeps alive (memory accounting)
	// the settled value, once the reaction is queued (a reaction is queued
	// at most once: see enqueueReaction)
	val      Value
	rejected bool
}

// promiseCap is a PromiseCapability record. When p is set, resolution
// goes directly to the native promise.
type promiseCap struct {
	promise Value
	resolve Value
	reject  Value
	p       *Object
	done    *bool
}

// promiseObj allocates a promise object and its state together.
type promiseObj struct {
	o Object
	p promise
}

func (rt *Runtime) newPromiseObject(proto *Object) *Object {
	rt.alloc(allocObject)
	x := &promiseObj{}
	x.o = Object{shape: rt.emptyShape, proto: proto, class: classPromise, internal: &x.p}
	return &x.o
}

// nativeCapObj allocates a native promise, its state and its capability
// record together.
type nativeCapObj struct {
	promiseObj
	c    promiseCap
	done bool
}

func promiseOf(o *Object) *promise {
	if o == nil || o.class != classPromise {
		return nil
	}
	p, _ := o.internal.(*promise)
	return p
}

func (rt *Runtime) newNativeCap() *promiseCap {
	rt.alloc(allocObject)
	x := &nativeCapObj{}
	x.o = Object{shape: rt.emptyShape, proto: rt.promiseProto, class: classPromise, internal: &x.p}
	x.c = promiseCap{promise: x.o.Value(), p: &x.o, done: &x.done}
	return &x.c
}

func (rt *Runtime) capResolve(c *promiseCap, v Value) error {
	if c.p != nil {
		if *c.done {
			return nil
		}
		*c.done = true
		return rt.resolvePromise(c.p, v)
	}
	_, err := rt.callValue(c.resolve, Undefined, []Value{v})
	return err
}

func (rt *Runtime) capReject(c *promiseCap, v Value) error {
	if c.p != nil {
		if *c.done {
			return nil
		}
		*c.done = true
		rt.rejectPromise(c.p, v)
		return nil
	}
	_, err := rt.callValue(c.reject, Undefined, []Value{v})
	return err
}

// capRejectErr rejects with a catchable error's value; returns uncatchable errors.
func (rt *Runtime) capRejectErr(c *promiseCap, err error) error {
	if ex, ok := err.(*Exception); ok {
		return rt.capReject(c, ex.Value)
	}
	return err
}

// newPromiseCapability implements NewPromiseCapability(C).
func (rt *Runtime) newPromiseCapability(c Value) (*promiseCap, error) {
	if c.kind == KindObject && c.obj() == rt.promiseCtor {
		return rt.newNativeCap(), nil
	}
	if c.kind != KindObject || !c.obj().isConstructor() {
		return nil, rt.typeError("Promise resolve or reject function is not callable")
	}
	cap := &promiseCap{resolve: Undefined, reject: Undefined}
	executor := rt.newNativeFunc("", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if cap.resolve.kind != KindUndefined || cap.reject.kind != KindUndefined {
			return Undefined, rt.typeError("Promise executor has already been invoked with non-undefined arguments")
		}
		cap.resolve = arg(args, 0)
		cap.reject = arg(args, 1)
		return Undefined, nil
	})
	p, err := rt.construct(c.obj(), []Value{executor.Value()}, nil)
	if err != nil {
		return nil, err
	}
	if !cap.resolve.IsCallable() || !cap.reject.IsCallable() {
		return nil, rt.typeError("Promise resolve or reject function is not callable")
	}
	cap.promise = p
	return cap, nil
}

// createResolvingFunctions returns JS resolve/reject functions for p.
func (rt *Runtime) createResolvingFunctions(p *Object) (*Object, *Object) {
	done := false
	res := rt.newNativeFunc("", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if done {
			return Undefined, nil
		}
		done = true
		return Undefined, rt.resolvePromise(p, arg(args, 0))
	})
	rej := rt.newNativeFunc("", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if done {
			return Undefined, nil
		}
		done = true
		rt.rejectPromise(p, arg(args, 0))
		return Undefined, nil
	})
	return res, rej
}

// resolvePromise implements the promise resolve function steps.
func (rt *Runtime) resolvePromise(p *Object, v Value) error {
	if v.kind == KindObject && v.obj() == p {
		rt.rejectPromise(p, rt.newErrorObject(TypeError, "Chaining cycle detected for promise #<Promise>").Value())
		return nil
	}
	if v.kind != KindObject {
		rt.fulfillPromise(p, v)
		return nil
	}
	then, err := v.obj().getV(rt, wkey("then"))
	if err != nil {
		if ex, ok := err.(*Exception); ok {
			rt.rejectPromise(p, ex.Value)
			return nil
		}
		return err
	}
	if !then.IsCallable() {
		rt.fulfillPromise(p, v)
		return nil
	}
	thenFn := then.obj()
	rt.enqueue(func() error {
		// fast path: native then on native promise
		if thenFn == rt.promiseThen && promiseOf(v.obj()) != nil {
			rt.performThen(v.obj(), Undefined, Undefined, nil, func(val Value, rejected bool) error {
				if rejected {
					rt.rejectPromise(p, val)
					return nil
				}
				return rt.resolvePromise(p, val)
			})
			// keep exactly the same tick count as the spec's resolving functions
			return nil
		}
		res, rej := rt.createResolvingFunctions(p)
		_, err := rt.call(thenFn, v, []Value{res.Value(), rej.Value()})
		if err != nil {
			if ex, ok := err.(*Exception); ok {
				rt.call(rej, Undefined, []Value{ex.Value})
				return nil
			}
			return err
		}
		return nil
	})
	return nil
}

func (rt *Runtime) fulfillPromise(o *Object, v Value) {
	p := promiseOf(o)
	if p.state != promisePending {
		return
	}
	rs := p.reactions
	p.reactions = nil
	p.state = promiseFulfilled
	p.result = v
	for _, r := range rs {
		rt.enqueueReaction(r, v, false)
	}
}

func (rt *Runtime) rejectPromise(o *Object, v Value) {
	p := promiseOf(o)
	if p.state != promisePending {
		return
	}
	rs := p.reactions
	p.reactions = nil
	p.state = promiseRejected
	p.result = v
	if !p.handled {
		rt.pendingRejections = append(rt.pendingRejections, o)
	}
	if rt.taggedRejection != nil {
		p.tag = rt.rejectionTag()
		for _, r := range rs {
			rt.enqueueRejectReaction(r, v, p.tag)
		}
		return
	}
	for _, r := range rs {
		rt.enqueueReaction(r, v, true)
	}
}

func (rt *Runtime) enqueueReaction(r *promiseReaction, v Value, rejected bool) {
	r.val, r.rejected = v, rejected
	rt.jobs = append(rt.jobs, job{r: r, seq: rt.nextJobSeq()})
}

func (rt *Runtime) runReaction(r *promiseReaction, v Value, rejected bool) error {
	if r.goFn != nil {
		return r.goFn(v, rejected)
	}
	h := r.onFul
	if rejected {
		h = r.onRej
	}
	var res Value
	var err error
	if h.kind == KindUndefined {
		if rejected {
			err = rt.makeException(v)
		} else {
			res = v
		}
	} else {
		res, err = rt.callValue(h, Undefined, []Value{v})
	}
	if r.cap == nil {
		if err != nil && !isCatchable(err) {
			return err
		}
		return nil
	}
	if err != nil {
		if ex, ok := err.(*Exception); ok && h.kind == KindObject && rt.taggedRejection != nil {
			return rt.capRejectFrom(r.cap, ex.Value, fnCode(h.obj()))
		}
		return rt.capRejectErr(r.cap, err)
	}
	return rt.capResolve(r.cap, res)
}

// performThen implements PerformPromiseThen. Either onFul/onRej (JS) or
// goFn (internal) is used.
func (rt *Runtime) performThen(o *Object, onFul, onRej Value, cap *promiseCap, goFn func(Value, bool) error) {
	p := promiseOf(o)
	if !onFul.IsCallable() {
		onFul = Undefined
	}
	if !onRej.IsCallable() {
		onRej = Undefined
	}
	r := &promiseReaction{cap: cap, onFul: onFul, onRej: onRej, goFn: goFn}
	switch p.state {
	case promisePending:
		p.reactions = append(p.reactions, r)
	case promiseFulfilled:
		rt.enqueueReaction(r, p.result, false)
	default:
		if !p.handled {
			rt.removePendingRejection(o)
		}
		if rt.taggedRejection != nil {
			rt.enqueueRejectReaction(r, p.result, p.tag)
		} else {
			rt.enqueueReaction(r, p.result, true)
		}
	}
	p.handled = true
}

// activeScriptTag returns the tag of the innermost running script code.
func (rt *Runtime) activeScriptTag() any {
	if n := len(rt.vm.frames); n > 0 {
		if c := rt.vm.frames[n-1].code; c != nil && c.unit != nil {
			return c.unit.tag
		}
	}
	return nil
}

// rejectionTag is the tag a rejection happening now is attributed to.
func (rt *Runtime) rejectionTag() any {
	if rt.rejectAttr != nil {
		return *rt.rejectAttr
	}
	return rt.activeScriptTag()
}

// rejectAs runs f with rejections attributed to tag.
func (rt *Runtime) rejectAs(tag any, f func()) {
	prev := rt.rejectAttr
	rt.rejectAttr = &tag
	f()
	rt.rejectAttr = prev
}

// capRejectFrom rejects c on behalf of code (an async function body, a
// reaction handler that threw).
func (rt *Runtime) capRejectFrom(c *promiseCap, v Value, code *FuncCode) error {
	if rt.taggedRejection == nil {
		return rt.capReject(c, v)
	}
	var tag any
	if code != nil && code.unit != nil {
		tag = code.unit.tag
	}
	var err error
	rt.rejectAs(tag, func() { err = rt.capReject(c, v) })
	return err
}

// enqueueRejectReaction queues a rejection reaction that remembers the
// source rejection's tag: a pass-through (no handler) rejects the derived
// promise on behalf of the same script.
func (rt *Runtime) enqueueRejectReaction(r *promiseReaction, v Value, tag any) {
	rt.enqueue(func() error {
		var err error
		rt.rejectAs(tag, func() { err = rt.runReaction(r, v, true) })
		return err
	})
}

func (rt *Runtime) removePendingRejection(o *Object) {
	for i, x := range rt.pendingRejections {
		if x == o {
			rt.pendingRejections = slices.Delete(rt.pendingRejections, i, i+1)
			return
		}
	}
}

func (rt *Runtime) reportUnhandled() {
	list := rt.pendingRejections
	rt.pendingRejections = nil
	if rt.taggedRejection != nil {
		for _, o := range list {
			if p := promiseOf(o); p != nil && !p.handled {
				func() {
					defer func() { recover() }()
					rt.taggedRejection(o, p.result, p.tag)
				}()
			}
		}
		return
	}
	if rt.unhandledRejection == nil {
		return
	}
	for _, o := range list {
		if p := promiseOf(o); p != nil && !p.handled {
			func() {
				defer func() { recover() }()
				rt.unhandledRejection(o, p.result)
			}()
		}
	}
}

// promiseResolve implements PromiseResolve(C, x).
func (rt *Runtime) promiseResolve(c *Object, x Value) (Value, error) {
	if x.kind == KindObject && promiseOf(x.obj()) != nil {
		xc, err := x.obj().getV(rt, wkey("constructor"))
		if err != nil {
			return Undefined, err
		}
		if xc.kind == KindObject && xc.obj() == c {
			return x, nil
		}
	}
	cap, err := rt.newPromiseCapability(c.Value())
	if err != nil {
		return Undefined, err
	}
	if err := rt.capResolve(cap, x); err != nil {
		return Undefined, err
	}
	return cap.promise, nil
}

// NewPromise creates a pending promise with Go resolve/reject functions.
func (rt *Runtime) NewPromise() (p *Object, resolve, reject func(Value)) {
	cap := rt.newNativeCap()
	return cap.p, func(v Value) {
			rt.guard(func() (Value, error) { return Undefined, rt.capResolve(cap, v) })
		}, func(v Value) {
			rt.guard(func() (Value, error) { return Undefined, rt.capReject(cap, v) })
		}
}

// PromiseState reports the state ("pending", "fulfilled", "rejected") and
// result of a native promise.
func (rt *Runtime) PromiseState(o *Object) (string, Value) {
	p := promiseOf(o)
	if p == nil {
		return "", Undefined
	}
	switch p.state {
	case promiseFulfilled:
		return "fulfilled", p.result
	case promiseRejected:
		return "rejected", p.result
	}
	return "pending", Undefined
}

func (rt *Runtime) thisPromise(this Value) *Object {
	if this.kind == KindObject && promiseOf(this.obj()) != nil {
		return this.obj()
	}
	return nil
}

func (rt *Runtime) initPromise() {
	proto := rt.promiseProto
	ctor := rt.newNativeCtor("Promise", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Promise constructor cannot be invoked without 'new'")
		}
		ex := arg(args, 0)
		if !ex.IsCallable() {
			return Undefined, rt.typeError("Promise resolver %s is not a function", rt.v8Str(ex))
		}
		pr, err := rt.getPrototypeFromCtor(nt, rt.promiseProto)
		if err != nil {
			return Undefined, err
		}
		p := rt.newPromiseObject(pr)
		res, rej := rt.createResolvingFunctions(p)
		if _, err := rt.call(ex.obj(), Undefined, []Value{res.Value(), rej.Value()}); err != nil {
			if !isCatchable(err) {
				return Undefined, err
			}
			rt.call(rej, Undefined, []Value{err.(*Exception).Value})
		}
		return p.Value(), nil
	}, proto)
	rt.promiseCtor = ctor
	rt.global.setOwn(wkey("Promise"), ctor.Value(), pWritable|pConfigurable)
	proto.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Promise")), pConfigurable)
	rt.defineGetterSym(ctor, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
	if sl := ctor.shape.lookup(SymKey(SymSpecies)); sl >= 0 {
		rt.promiseSpecies = ctor.slots[sl].ref.(*accessor).get
	}

	rt.promiseThen = rt.defineMethod(proto, "then", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		p := rt.thisPromise(this)
		if p == nil {
			return Undefined, rt.typeError("Method Promise.prototype.then called on incompatible receiver %s", rt.v8Str(this))
		}
		var cap *promiseCap
		if rt.promiseSpeciesIntact(p) {
			cap = rt.newNativeCap()
		} else {
			c, err := rt.speciesConstructor(p, rt.promiseCtor)
			if err != nil {
				return Undefined, err
			}
			if cap, err = rt.newPromiseCapability(c.Value()); err != nil {
				return Undefined, err
			}
		}
		rt.performThen(p, arg(args, 0), arg(args, 1), cap, nil)
		return cap.promise, nil
	})
	rt.defineMethod(proto, "catch", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.invoke(this, wkey("then"), []Value{Undefined, arg(args, 0)}...)
	})
	rt.defineMethod(proto, "finally", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("Promise.prototype.finally called on non-object")
		}
		c, err := rt.speciesConstructor(this.obj(), rt.promiseCtor)
		if err != nil {
			return Undefined, err
		}
		onFinally := arg(args, 0)
		if !onFinally.IsCallable() {
			return rt.invoke(this, wkey("then"), []Value{onFinally, onFinally}...)
		}
		thenFinally := rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, a []Value, _ *Object) (Value, error) {
			value := arg(a, 0)
			res, err := rt.callValue(onFinally, Undefined, nil)
			if err != nil {
				return Undefined, err
			}
			p, err := rt.promiseResolve(c, res)
			if err != nil {
				return Undefined, err
			}
			valueThunk := rt.newNativeFunc("", 0, func(rt *Runtime, _ Value, _ []Value, _ *Object) (Value, error) {
				return value, nil
			})
			return rt.invoke(p, wkey("then"), []Value{valueThunk.Value()}...)
		})
		catchFinally := rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, a []Value, _ *Object) (Value, error) {
			reason := arg(a, 0)
			res, err := rt.callValue(onFinally, Undefined, nil)
			if err != nil {
				return Undefined, err
			}
			p, err := rt.promiseResolve(c, res)
			if err != nil {
				return Undefined, err
			}
			thrower := rt.newNativeFunc("", 0, func(rt *Runtime, _ Value, _ []Value, _ *Object) (Value, error) {
				return Undefined, rt.makeException(reason)
			})
			return rt.invoke(p, wkey("then"), []Value{thrower.Value()}...)
		})
		return rt.invoke(this, wkey("then"), []Value{thenFinally.Value(), catchFinally.Value()}...)
	})

	rt.defineMethod(ctor, "resolve", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("PromiseResolve called on non-object")
		}
		return rt.promiseResolve(this.obj(), arg(args, 0))
	})
	rt.defineMethod(ctor, "reject", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cap, err := rt.newPromiseCapability(this)
		if err != nil {
			return Undefined, err
		}
		if err := rt.capReject(cap, arg(args, 0)); err != nil {
			return Undefined, err
		}
		return cap.promise, nil
	})
	rt.defineMethod(ctor, "withResolvers", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cap, err := rt.newPromiseCapability(this)
		if err != nil {
			return Undefined, err
		}
		if cap.p != nil {
			res, rej := rt.createResolvingFunctions(cap.p)
			cap.resolve, cap.reject = res.Value(), rej.Value()
		}
		o := rt.NewObject()
		o.setOwn(wkey("promise"), cap.promise, pDefault)
		o.setOwn(wkey("resolve"), cap.resolve, pDefault)
		o.setOwn(wkey("reject"), cap.reject, pDefault)
		return o.Value(), nil
	})
	rt.defineMethod(ctor, "try", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cap, err := rt.newPromiseCapability(this)
		if err != nil {
			return Undefined, err
		}
		var rest []Value
		if len(args) > 1 {
			rest = append(rest, args[1:]...)
		}
		res, err := rt.callValue(arg(args, 0), Undefined, rest)
		if err != nil {
			if err := rt.capRejectErr(cap, err); err != nil {
				return Undefined, err
			}
		} else if err := rt.capResolve(cap, res); err != nil {
			return Undefined, err
		}
		return cap.promise, nil
	})

	combinator := func(name string, kind int) {
		rt.defineMethod(ctor, name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			return rt.promiseCombinator(this, arg(args, 0), kind)
		})
	}
	combinator("all", 0)
	combinator("allSettled", 1)
	combinator("any", 2)
	combinator("race", 3)
}

func (rt *Runtime) promiseCombinator(c Value, iterable Value, kind int) (Value, error) {
	cap, err := rt.newPromiseCapability(c)
	if err != nil {
		return Undefined, err
	}
	fail := func(err error) (Value, error) {
		if e := rt.capRejectErr(cap, err); e != nil {
			return Undefined, e
		}
		return cap.promise, nil
	}
	resolveFn, err := c.obj().getV(rt, wkey("resolve"))
	if err != nil {
		return fail(err)
	}
	if !resolveFn.IsCallable() {
		return fail(rt.typeError("Promise resolve is not a function"))
	}
	it, next, err := rt.vm.getIterator(iterable, false)
	if err != nil {
		return fail(err)
	}
	values := []Value{}
	remaining := 1
	index := 0
	finish := func() error {
		switch kind {
		case 2:
			agg := rt.newErrorObject(AggregateError, "All promises were rejected")
			agg.setOwn(wkey("errors"), rt.NewArray(values...).Value(), pWritable|pConfigurable)
			return rt.capReject(cap, agg.Value())
		default:
			return rt.capResolve(cap, rt.NewArray(values...).Value())
		}
	}
	for {
		v, done, err := rt.iterStepValues(it, next)
		if err != nil {
			return fail(err)
		}
		if done {
			break
		}
		if index > 1<<24 {
			return fail(rt.rangeError("too many promises"))
		}
		if kind != 3 {
			values = append(values, Undefined)
		}
		np, err := rt.callValue(resolveFn, c, []Value{v})
		if err != nil {
			if isCatchable(err) {
				rt.iteratorCloseQuiet(it)
			}
			return fail(err)
		}
		i := index
		var onFul, onRej Value
		called := false
		mk := func(f func(Value) error) Value {
			return rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, a []Value, _ *Object) (Value, error) {
				if called {
					return Undefined, nil
				}
				called = true
				return Undefined, f(arg(a, 0))
			}).Value()
		}
		settle := func(x Value) error {
			values[i] = x
			remaining--
			if remaining == 0 {
				return finish()
			}
			return nil
		}
		switch kind {
		case 0:
			onFul = mk(settle)
			onRej = cap.reject
			if cap.p != nil {
				onRej = rt.capRejectFn(cap)
			}
		case 1:
			onFul = mk(func(x Value) error {
				o := rt.NewObject()
				o.setOwn(wkey("status"), strVal(newFlatString("fulfilled")), pDefault)
				o.setOwn(wkey("value"), x, pDefault)
				return settle(o.Value())
			})
			onRej = mk(func(x Value) error {
				o := rt.NewObject()
				o.setOwn(wkey("status"), strVal(newFlatString("rejected")), pDefault)
				o.setOwn(wkey("reason"), x, pDefault)
				return settle(o.Value())
			})
		case 2:
			onRej = mk(settle)
			onFul = rt.capResolveFn(cap)
		case 3:
			onFul = rt.capResolveFn(cap)
			onRej = rt.capRejectFn(cap)
		}
		remaining++
		if _, err := rt.invoke(np, wkey("then"), []Value{onFul, onRej}...); err != nil {
			if isCatchable(err) {
				rt.iteratorCloseQuiet(it)
			}
			return fail(err)
		}
		index++
	}
	remaining--
	if remaining == 0 && kind != 3 {
		if err := finish(); err != nil {
			return fail(err)
		}
	}
	return cap.promise, nil
}

func (rt *Runtime) capResolveFn(cap *promiseCap) Value {
	if cap.p == nil {
		return cap.resolve
	}
	return rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, a []Value, _ *Object) (Value, error) {
		return Undefined, rt.capResolve(cap, arg(a, 0))
	}).Value()
}

func (rt *Runtime) capRejectFn(cap *promiseCap) Value {
	if cap.p == nil {
		return cap.reject
	}
	return rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, a []Value, _ *Object) (Value, error) {
		return Undefined, rt.capReject(cap, arg(a, 0))
	}).Value()
}

// promiseSpeciesIntact reports whether SpeciesConstructor(p, %Promise%) is
// %Promise% without observable lookups: p is ordinary without own
// properties, its prototype is %Promise.prototype% whose "constructor" is
// %Promise%, whose @@species is the original getter (slot positions are
// cached per shape and version; the values are checked every time).
func (rt *Runtime) promiseSpeciesIntact(p *Object) bool {
	pp, pc := rt.promiseProto, rt.promiseCtor
	if p.proto != pp || p.shape != rt.emptyShape || p.ex != nil || pp.ex != nil || pc.ex != nil || rt.promiseSpecies == nil {
		return false
	}
	c := &rt.psCache
	if c.ps != pp.shape || c.pver != pp.shape.version || c.cs != pc.shape || c.cver != pc.shape.version {
		s1 := pp.shape.lookup(wkey("constructor"))
		s2 := pc.shape.lookup(SymKey(SymSpecies))
		if s1 < 0 || s2 < 0 || pp.shape.props[s1].flags&pAccessor != 0 || pc.shape.props[s2].flags&pAccessor == 0 {
			return false
		}
		c.ps, c.pver, c.cs, c.cver, c.pslot, c.cslot = pp.shape, pp.shape.version, pc.shape, pc.shape.version, int32(s1), int32(s2)
	}
	if v := pp.slots[c.pslot]; v.kind != KindObject || v.ref.(*Object) != pc {
		return false
	}
	a, ok := pc.slots[c.cslot].ref.(*accessor)
	return ok && a.get == rt.promiseSpecies
}

// promiseSpeciesCache remembers where %Promise.prototype%.constructor and
// %Promise%[@@species] live (see promiseSpeciesIntact).
type promiseSpeciesCache struct {
	ps, cs       *Shape
	pver, cver   uint32
	pslot, cslot int32
}
