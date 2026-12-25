package js

type genState uint8

const (
	genSuspendedStart genState = iota
	genSuspendedYield
	genExecuting
	genCompleted
)

type agRequest struct {
	mode int
	v    Value
	cap  *promiseCap
}

// generator holds a suspended function activation (generators, async
// functions and async generators).
type generator struct {
	state    genState
	frame    frame
	saved    []Value
	handlers []handler // sp relative to frame base
	lastOp   int32
	obj      *Object
	async    bool
	isAG     bool

	// async function
	cap *promiseCap

	// async generator
	queue          []agRequest
	awaitingReturn bool
	inAwait        bool // async generator suspended at an await (not a yield)
}

// newGenFrame prepares a suspended activation of fn without running it.
func (rt *Runtime) newGenFrame(fn *Object, this Value, args []Value) (*generator, error) {
	vm := rt.vm
	code := fn.fn.code
	if err := rt.ensureCompiled(code); err != nil {
		return nil, err
	}
	base := vm.sp
	if err := vm.ensure(base + len(args) + code.nparams + code.nlocals + code.maxStack + 2); err != nil {
		return nil, err
	}
	copy(vm.stack[base:], args)
	vm.sp = base + len(args)
	g := &generator{state: genSuspendedStart}
	f := &g.frame
	if err := vm.setupFrame(f, fn, code, base, len(args), this, Undefined); err != nil {
		vm.sp = base
		return nil, err
	}
	f.gen = g
	g.saved = append([]Value(nil), vm.stack[base:vm.sp]...)
	rt.alloc(allocObject + 400 + 32*cap(g.saved))
	for i := base; i < vm.sp; i++ {
		vm.stack[i] = Undefined
	}
	vm.sp = base
	f.base = 0
	f.lb -= int32(base)
	return g, nil
}

// suspend saves the frame state of a yielding/awaiting entry frame.
func (vm *vm) suspend(f *frame, op int32) {
	g := f.gen
	base := int(f.base)
	if n := vm.sp - base; n > cap(g.saved) {
		vm.rt.alloc(32 * n)
	}
	g.saved = append(g.saved[:0], vm.stack[base:vm.sp]...)
	g.handlers = g.handlers[:0]
	for _, h := range vm.handlers[f.hbase:] {
		h.sp -= base
		g.handlers = append(g.handlers, h)
	}
	vm.handlers = vm.handlers[:f.hbase]
	for i := base; i < vm.sp; i++ {
		vm.stack[i] = Undefined
	}
	vm.sp = base
	f.lb -= f.base
	f.base = 0
	g.frame = *f
	vm.popFrame()
	vm.rt.callDepth--
	g.lastOp = op
	if op == opInitialYield {
		g.state = genSuspendedStart
	} else {
		g.state = genSuspendedYield
	}
}

// resume continues a suspended activation. For genSuspendedYield the
// received value and resume mode are pushed for the resume opcode.
func (g *generator) resume(rt *Runtime, v Value, mode int) (Value, error) {
	vm := rt.vm
	if g.state == genExecuting {
		return Undefined, rt.typeError("Generator is already running")
	}
	if g.state == genCompleted {
		return Undefined, nil
	}
	if err := rt.enterCall(); err != nil {
		return Undefined, err
	}
	if vm.reentry >= maxGoReentry {
		rt.callDepth--
		return Undefined, rt.rangeError("Maximum call stack size exceeded")
	}
	base := vm.sp
	if err := vm.ensure(base + len(g.saved) + g.frame.code.maxStack + 4); err != nil {
		rt.callDepth--
		return Undefined, err
	}
	copy(vm.stack[base:], g.saved)
	vm.sp = base + len(g.saved)
	for i := range g.saved {
		g.saved[i] = Undefined
	}
	g.saved = g.saved[:0]
	hbase := len(vm.handlers)
	for _, h := range g.handlers {
		h.sp += base
		vm.handlers = append(vm.handlers, h)
	}
	g.handlers = g.handlers[:0]
	if g.state == genSuspendedYield {
		vm.stack[vm.sp] = v
		vm.stack[vm.sp+1] = Int(mode)
		vm.sp += 2
	}
	g.state = genExecuting
	nf := vm.pushFrame()
	*nf = g.frame
	nf.base = int32(base)
	nf.lb += int32(base)
	nf.hbase = int32(hbase)
	nf.entry = true
	nf.ret = -1
	vm.reentry++
	res, err := vm.run()
	vm.reentry--
	if g.state == genExecuting {
		// returned or threw
		g.state = genCompleted
	}
	return res, err
}

// ---- sync generators ----

func (rt *Runtime) startGenerator(fn *Object, this Value, args []Value) (Value, error) {
	code := fn.fn.code
	if code.isAsync {
		return rt.startAsyncGenerator(fn, this, args)
	}
	proto, err := rt.getPrototypeFromCtor(fn, rt.generatorProto)
	if err != nil {
		return Undefined, err
	}
	g, err := rt.newGenFrame(fn, this, args)
	if err != nil {
		return Undefined, err
	}
	obj := &Object{shape: rt.emptyShape, proto: proto, class: classGenerator, internal: g}
	g.obj = obj
	// run parameter initialization up to the initial yield
	if _, err := g.resume(rt, Undefined, resumeNext); err != nil {
		return Undefined, err
	}
	return obj.Value(), nil
}

func (rt *Runtime) thisGenerator(this Value, method string) (*generator, error) {
	if this.kind == KindObject {
		if g, ok := this.obj().internal.(*generator); ok && this.obj().class == classGenerator {
			return g, nil
		}
	}
	return nil, rt.badThis(method, this)
}

func (rt *Runtime) generatorResume(this Value, v Value, mode int, method string) (Value, error) {
	g, err := rt.thisGenerator(this, method)
	if err != nil {
		return Undefined, err
	}
	switch g.state {
	case genExecuting:
		return Undefined, rt.typeError("Generator is already running")
	case genSuspendedStart:
		if mode != resumeNext {
			g.state = genCompleted
		}
	}
	if g.state == genCompleted {
		switch mode {
		case resumeThrow:
			return Undefined, rt.makeException(v)
		case resumeReturn:
			return rt.iterResult(v, true).Value(), nil
		}
		return rt.iterResult(Undefined, true).Value(), nil
	}
	res, err := g.resume(rt, v, mode)
	if err != nil {
		return Undefined, err
	}
	if g.state == genCompleted {
		return rt.iterResult(res, true).Value(), nil
	}
	if g.lastOp == opYieldRaw {
		return res, nil
	}
	return rt.iterResult(res, false).Value(), nil
}

// generatorStep is the original %GeneratorPrototype%.next(undefined)
// followed by IteratorComplete and IteratorValue on its result (as
// iterStepValues does), without allocating the result object.
func (rt *Runtime) generatorStep(g *generator) (Value, bool, error) {
	switch g.state {
	case genExecuting:
		return Undefined, true, rt.typeError("Generator is already running")
	case genCompleted:
		return Undefined, true, nil
	}
	// the frame of Generator.prototype.next, which this stands for
	nn := len(rt.natives)
	rt.natives = append(rt.natives, nativeRec{fn: rt.genNext, this: Value{kind: KindObject, ref: g.obj}, depth: int32(len(rt.vm.frames))})
	res, err := g.resume(rt, Undefined, resumeNext)
	rt.truncateNatives(nn)
	if err != nil {
		return Undefined, true, err
	}
	if g.state == genCompleted {
		return Undefined, true, nil
	}
	if g.lastOp == opYieldRaw {
		return rt.iterResultValues(res) // yield*: the inner iterator's result
	}
	return res, false, nil
}

func (rt *Runtime) initGenerators() {
	// %GeneratorFunction.prototype.prototype% = generatorProto
	gp := rt.generatorProto
	gp.proto = rt.iteratorProto
	rt.genNext = rt.defineMethod(gp, "next", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.generatorResume(this, arg(args, 0), resumeNext, "[Generator].prototype.next")
	})
	rt.defineMethod(gp, "return", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.generatorResume(this, arg(args, 0), resumeReturn, "[Generator].prototype.return")
	})
	rt.defineMethod(gp, "throw", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.generatorResume(this, arg(args, 0), resumeThrow, "[Generator].prototype.throw")
	})
	gp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Generator")), pConfigurable)

	gfp := rt.generatorFunctionProto
	gfp.setOwn(wkey("prototype"), gp.Value(), pConfigurable)
	gp.setOwn(wkey("constructor"), gfp.Value(), pConfigurable)
	gfp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("GeneratorFunction")), pConfigurable)

	agp := rt.asyncGeneratorProto
	agp.proto = rt.asyncIteratorProto
	rt.defineMethod(agp, "next", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.agEnqueue(this, resumeNext, arg(args, 0))
	})
	rt.defineMethod(agp, "return", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.agEnqueue(this, resumeReturn, arg(args, 0))
	})
	rt.defineMethod(agp, "throw", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.agEnqueue(this, resumeThrow, arg(args, 0))
	})
	agp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("AsyncGenerator")), pConfigurable)
	agfp := rt.asyncGeneratorFunctionProto
	agfp.setOwn(wkey("prototype"), agp.Value(), pConfigurable)
	agp.setOwn(wkey("constructor"), agfp.Value(), pConfigurable)
	agfp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("AsyncGeneratorFunction")), pConfigurable)
	rt.asyncFunctionProto.setOwn(SymKey(SymToStringTag), strVal(newFlatString("AsyncFunction")), pConfigurable)

	rt.defineMethodSym(rt.asyncIteratorProto, SymAsyncIterator, "[Symbol.asyncIterator]", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
}

// ---- async functions ----

func (rt *Runtime) startAsync(fn *Object, this Value, args []Value) (Value, error) {
	cap := rt.newNativeCap()
	g, err := rt.newGenFrame(fn, this, args)
	if err != nil {
		if !isCatchable(err) {
			return Undefined, err
		}
		rt.capRejectFrom(cap, err.(*Exception).Value, fnCode(fn))
		return cap.promise, nil
	}
	g.async = true
	g.cap = cap
	if err := rt.asyncStep(g, Undefined, resumeNext); err != nil {
		return Undefined, err
	}
	return cap.promise, nil
}

// asyncStep resumes an async function; only uncatchable errors are returned.
func (rt *Runtime) asyncStep(g *generator, v Value, mode int) error {
	res, err := g.resume(rt, v, mode)
	if err != nil {
		if !isCatchable(err) {
			return err
		}
		rt.capRejectFrom(g.cap, err.(*Exception).Value, g.code())
		return nil
	}
	if g.state == genCompleted {
		return rt.capResolve(g.cap, res)
	}
	return rt.await(res, g, func(val Value, rejected bool) error {
		m := resumeNext
		if rejected {
			m = resumeThrow
		}
		return rt.asyncStep(g, val, m)
	})
}

// await subscribes cb to the settlement of v.
//
// ref is what cb keeps alive (the suspended generator), for the memory
// accounting, which cannot look inside Go closures.
func (rt *Runtime) await(v Value, ref any, cb func(Value, bool) error) error {
	p, err := rt.promiseResolve(rt.promiseCtor, v)
	if err != nil {
		if !isCatchable(err) {
			return err
		}
		ev := err.(*Exception).Value
		rt.enqueue(func() error { return cb(ev, true) })
		return nil
	}
	rt.performThen(p.obj(), Undefined, Undefined, nil, cb)
	if pr := promiseOf(p.obj()); pr != nil && pr.state == promisePending && ref != nil {
		pr.reactions[len(pr.reactions)-1].ref = ref
	}
	return nil
}

// ---- async generators ----

func (rt *Runtime) startAsyncGenerator(fn *Object, this Value, args []Value) (Value, error) {
	proto, err := rt.getPrototypeFromCtor(fn, rt.asyncGeneratorProto)
	if err != nil {
		return Undefined, err
	}
	g, err := rt.newGenFrame(fn, this, args)
	if err != nil {
		return Undefined, err
	}
	g.async = true
	g.isAG = true
	obj := &Object{shape: rt.emptyShape, proto: proto, class: classAsyncGenerator, internal: g}
	g.obj = obj
	if _, err := g.resume(rt, Undefined, resumeNext); err != nil {
		return Undefined, err
	}
	return obj.Value(), nil
}

func (rt *Runtime) agEnqueue(this Value, mode int, v Value) (Value, error) {
	cap := rt.newNativeCap()
	var g *generator
	if this.kind == KindObject && this.obj().class == classAsyncGenerator {
		g, _ = this.obj().internal.(*generator)
	}
	if g == nil {
		name := "next"
		switch mode {
		case resumeReturn:
			name = "return"
		case resumeThrow:
			name = "throw"
		}
		rt.capReject(cap, rt.newErrorObject(TypeError, "Method [AsyncGenerator].prototype."+name+" called on incompatible receiver "+rt.v8Str(this)).Value())
		return cap.promise, nil
	}
	g.queue = append(g.queue, agRequest{mode: mode, v: v, cap: cap})
	if g.state != genExecuting && !g.awaitingReturn && !g.inAwait {
		if err := rt.agResumeNext(g); err != nil {
			return Undefined, err
		}
	}
	return cap.promise, nil
}

func (g *generator) agShift() agRequest {
	r := g.queue[0]
	g.queue[0] = agRequest{}
	g.queue = g.queue[1:]
	return r
}

func (rt *Runtime) agResumeNext(g *generator) error {
	for steps := 0; ; steps++ {
		if steps&255 == 255 {
			if err := rt.checkInterrupt(); err != nil {
				return err
			}
		}
		if g.state == genExecuting || g.awaitingReturn || g.inAwait || len(g.queue) == 0 {
			return nil
		}
		req := g.queue[0]
		if req.mode != resumeNext {
			if g.state == genSuspendedStart {
				g.state = genCompleted
			}
			if g.state == genCompleted {
				if req.mode == resumeReturn {
					g.awaitingReturn = true
					return rt.await(req.v, g, func(val Value, rejected bool) error {
						g.awaitingReturn = false
						r := g.agShift()
						if rejected {
							rt.capReject(r.cap, val)
						} else if err := rt.capResolve(r.cap, rt.iterResult(val, true).Value()); err != nil {
							return err
						}
						return rt.agResumeNext(g)
					})
				}
				g.agShift()
				rt.capReject(req.cap, req.v)
				continue
			}
		} else if g.state == genCompleted {
			g.agShift()
			if err := rt.capResolve(req.cap, rt.iterResult(Undefined, true).Value()); err != nil {
				return err
			}
			continue
		}
		res, err := g.resume(rt, req.v, req.mode)
		return rt.agHandle(g, res, err)
	}
}

func (rt *Runtime) agHandle(g *generator, res Value, err error) error {
	if err != nil {
		if !isCatchable(err) {
			return err
		}
		g.state = genCompleted
		r := g.agShift()
		rt.capRejectFrom(r.cap, err.(*Exception).Value, g.code())
		return rt.agResumeNext(g)
	}
	if g.state == genCompleted {
		r := g.agShift()
		if err := rt.capResolve(r.cap, rt.iterResult(res, true).Value()); err != nil {
			return err
		}
		return rt.agResumeNext(g)
	}
	if g.lastOp == opAwait {
		g.inAwait = true
		return rt.await(res, g, func(val Value, rejected bool) error {
			g.inAwait = false
			m := resumeNext
			if rejected {
				m = resumeThrow
			}
			res, err := g.resume(rt, val, m)
			return rt.agHandle(g, res, err)
		})
	}
	// yield
	r := g.agShift()
	if err := rt.capResolve(r.cap, rt.iterResult(res, false).Value()); err != nil {
		return err
	}
	return rt.agResumeNext(g)
}

// ---- async-from-sync iterator ----

type asyncFromSync struct {
	it, next Value
}

func (rt *Runtime) createAsyncFromSyncIterator(it, next Value) *Object {
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: rt.asyncFromSyncIteratorProto, class: classIterator, internal: &asyncFromSync{it: it, next: next}}
}

func (rt *Runtime) initAsyncFromSync() {
	p := rt.newObjectProto(rt.asyncIteratorProto)
	rt.asyncFromSyncIteratorProto = p
	cont := func(rt *Runtime, cap *promiseCap, res Value, closeIt Value) (Value, error) {
		if res.kind != KindObject {
			rt.capReject(cap, rt.newErrorObject(TypeError, "iterator result is not an object").Value())
			return cap.promise, nil
		}
		dv, err := res.obj().getV(rt, wkey("done"))
		if err != nil {
			if err := rt.capRejectErr(cap, err); err != nil {
				return Undefined, err
			}
			return cap.promise, nil
		}
		done := toBoolean(dv)
		val, err := res.obj().getV(rt, wkey("value"))
		if err != nil {
			if err := rt.capRejectErr(cap, err); err != nil {
				return Undefined, err
			}
			return cap.promise, nil
		}
		err = rt.await(val, nil, func(v Value, rejected bool) error {
			if rejected {
				if !done && closeIt.kind != KindUndefined {
					rt.iteratorCloseQuiet(closeIt)
				}
				rt.capReject(cap, v)
				return nil
			}
			return rt.capResolve(cap, rt.iterResult(v, done).Value())
		})
		if err != nil {
			if err := rt.capRejectErr(cap, err); err != nil {
				return Undefined, err
			}
		}
		return cap.promise, nil
	}
	get := func(this Value) *asyncFromSync {
		if this.kind == KindObject {
			if a, ok := this.obj().internal.(*asyncFromSync); ok {
				return a
			}
		}
		return nil
	}
	rt.defineMethod(p, "next", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cap := rt.newNativeCap()
		a := get(this)
		if a == nil {
			rt.capReject(cap, rt.newErrorObject(TypeError, "bad receiver").Value())
			return cap.promise, nil
		}
		var cargs []Value
		if len(args) > 0 {
			cargs = []Value{args[0]}
		}
		res, err := rt.callValue(a.next, a.it, cargs)
		if err != nil {
			if !isCatchable(err) {
				return Undefined, err
			}
			rt.capRejectErr(cap, err)
			return cap.promise, nil
		}
		return cont(rt, cap, res, a.it)
	})
	for _, name := range []string{"return", "throw"} {
		name := name
		rt.defineMethod(p, name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			cap := rt.newNativeCap()
			a := get(this)
			if a == nil {
				rt.capReject(cap, rt.newErrorObject(TypeError, "bad receiver").Value())
				return cap.promise, nil
			}
			m, err := rt.getMethod(a.it, wkey(name))
			if err != nil {
				if !isCatchable(err) {
					return Undefined, err
				}
				rt.capRejectErr(cap, err)
				return cap.promise, nil
			}
			if m == nil {
				if name == "return" {
					rt.capResolve(cap, rt.iterResult(arg(args, 0), true).Value())
				} else {
					rt.iteratorCloseQuiet(a.it)
					rt.capReject(cap, rt.newErrorObject(TypeError, "The iterator does not provide a 'throw' method").Value())
				}
				return cap.promise, nil
			}
			var cargs []Value
			if len(args) > 0 {
				cargs = []Value{args[0]}
			}
			res, err := rt.call(m, a.it, cargs)
			if err != nil {
				if !isCatchable(err) {
					return Undefined, err
				}
				rt.capRejectErr(cap, err)
				return cap.promise, nil
			}
			closeIt := Undefined
			if name == "throw" {
				closeIt = a.it
			}
			return cont(rt, cap, res, closeIt)
		})
	}
}

// code returns the generator's function code (nil if unknown).
func (g *generator) code() *FuncCode {
	if g == nil {
		return nil
	}
	return g.frame.code
}

func fnCode(fn *Object) *FuncCode {
	if fn == nil || fn.fn == nil {
		return nil
	}
	return fn.fn.code
}
