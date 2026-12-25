package js

import (
	"math"

	"browser/js/internal/jsmath"
)

type frame struct {
	code      *FuncCode
	fn        *Object
	pc        int
	base      int
	argc      int
	lb        int
	env       *Env
	this      Value
	newTarget Value
	hbase     int
	ret       int
	entry     bool
	construct bool
	gen       *generator
	argsObj   *Object
}

type handler struct {
	pc  int
	sp  int
	env *Env
}

type vm struct {
	rt       *Runtime
	stack    []Value
	sp       int
	frames   []*frame
	handlers []handler
	pool     []*frame
	reentry  int
	kics     *[keyedICs]keyedIC // getelem with string keys (see keyedGet)
}

func newVM(rt *Runtime) *vm {
	return &vm{rt: rt, stack: make([]Value, 4096)}
}

func (vm *vm) resetIfIdle() {
	if len(vm.frames) == 0 {
		vm.sp = 0
		vm.handlers = vm.handlers[:0]
		vm.reentry = 0
		vm.rt.callDepth = 0
		vm.rt.truncateNatives(0)
		if len(vm.stack) > 16384 {
			vm.stack = make([]Value, 4096)
		}
	}
}

func (vm *vm) truncateFrames(n int) {
	for len(vm.frames) > n {
		f := vm.frames[len(vm.frames)-1]
		vm.frames = vm.frames[:len(vm.frames)-1]
		vm.freeFrame(f)
	}
}

func (vm *vm) newFrame() *frame {
	if n := len(vm.pool); n > 0 {
		f := vm.pool[n-1]
		vm.pool = vm.pool[:n-1]
		return f
	}
	return &frame{}
}

func (vm *vm) freeFrame(f *frame) {
	if f.gen != nil {
		return // owned by the generator
	}
	if len(vm.pool) < 256 {
		// drop the references (setupFrame and its callers set every field
		// of a reused frame)
		f.code, f.fn, f.env, f.argsObj = nil, nil, nil, nil
		f.this, f.newTarget = Value{}, Value{}
		f.entry, f.construct = false, false
		vm.pool = append(vm.pool, f)
	}
}

// ensure guarantees room for n more stack slots above index top.
func (vm *vm) ensure(top int) error {
	if top <= len(vm.stack) {
		return nil
	}
	if top > maxStackSlots {
		return vm.rt.rangeError("Maximum call stack size exceeded")
	}
	n := len(vm.stack) * 2
	for n < top {
		n *= 2
	}
	if n > maxStackSlots {
		n = maxStackSlots
	}
	if n > 8192 {
		if err := vm.rt.chargeMem((n - len(vm.stack)) * int(sizeValue)); err != nil {
			return err
		}
	}
	ns := make([]Value, n)
	copy(ns, vm.stack[:vm.sp])
	vm.stack = ns
	return nil
}

func (vm *vm) push(v Value) {
	vm.stack[vm.sp] = v
	vm.sp++
}

func (vm *vm) pop() Value {
	vm.sp--
	v := vm.stack[vm.sp]
	vm.stack[vm.sp] = Value{}
	return v
}

func (vm *vm) top() Value { return vm.stack[vm.sp-1] }

// setupFrame initializes f for code whose args already occupy
// stack[base:base+argc]. vm.sp must equal base+argc.
func (vm *vm) setupFrame(f *frame, fn *Object, code *FuncCode, base, argc int, this Value, nt Value) error {
	if code.lazy != nil {
		// first call of a lazily compiled function (lazy.go)
		if err := vm.rt.compileLazy(code); err != nil {
			return err
		}
	}
	nargs := argc
	if nargs < code.nparams {
		nargs = code.nparams
	}
	lb := base + nargs
	if lb+code.nlocals+code.maxStack > len(vm.stack) {
		if err := vm.ensure(lb + code.nlocals + code.maxStack); err != nil {
			return err
		}
	}
	if code.ics == nil && code.nics+code.ngics > 0 {
		code.allocICs()
	}
	// missing arguments and the locals
	clear(vm.stack[base+argc : lb+code.nlocals])
	f.code = code
	f.fn = fn
	f.pc = 0
	f.base = base
	f.argc = argc
	f.lb = lb
	if fn != nil && fn.fn != nil {
		f.env = fn.fn.env
	}
	if !code.strict && !code.isArrow {
		if this.kind == KindUndefined || this.kind == KindNull {
			this = vm.rt.global.Value()
		} else if this.kind != KindObject && this.kind != kindEmpty {
			o, _ := vm.rt.ToObject(this)
			this = o.Value()
		}
	}
	f.this = this
	f.newTarget = nt
	f.hbase = len(vm.handlers)
	f.argsObj = nil
	f.gen = nil
	vm.sp = lb + code.nlocals
	return nil
}

// callClosure runs a closure to completion via a nested interpreter loop.
func (vm *vm) callClosure(fn *Object, this Value, args []Value, newTarget *Object, construct bool) (Value, error) {
	rt := vm.rt
	if err := rt.enterCall(); err != nil {
		return Undefined, err
	}
	if vm.reentry >= maxGoReentry {
		rt.callDepth--
		return Undefined, rt.rangeError("Maximum call stack size exceeded")
	}
	code := fn.fn.code
	if err := rt.ensureCompiled(code); err != nil {
		rt.callDepth--
		return Undefined, err
	}
	base := vm.sp
	if err := vm.ensure(base + len(args) + code.nparams + code.nlocals + code.maxStack); err != nil {
		rt.callDepth--
		return Undefined, err
	}
	if len(args) <= 4 {
		s := vm.stack[base : base+len(args)]
		for i := range s {
			s[i] = args[i]
		}
	} else {
		copy(vm.stack[base:], args)
	}
	vm.sp = base + len(args)
	f := vm.newFrame()
	nt := Undefined
	if newTarget != nil {
		nt = newTarget.Value()
	}
	if err := vm.setupFrame(f, fn, code, base, len(args), this, nt); err != nil {
		vm.sp = base
		vm.freeFrame(f)
		rt.callDepth--
		return Undefined, err
	}
	f.entry = true
	f.construct = construct
	f.ret = -1
	vm.frames = append(vm.frames, f)
	vm.reentry++
	v, err := vm.run()
	vm.reentry--
	return v, err
}

// runCode runs top-level code (script/eval) as an entry frame.
func (vm *vm) runCode(code *FuncCode, env *Env, this Value, fn *Object, nt Value) (Value, error) {
	rt := vm.rt
	if err := rt.enterCall(); err != nil {
		return Undefined, err
	}
	if vm.reentry >= maxGoReentry {
		rt.callDepth--
		return Undefined, rt.rangeError("Maximum call stack size exceeded")
	}
	base := vm.sp
	f := vm.newFrame()
	if err := vm.setupFrame(f, nil, code, base, 0, this, nt); err != nil {
		vm.freeFrame(f)
		rt.callDepth--
		return Undefined, err
	}
	f.fn = fn
	f.env = env
	f.entry = true
	f.ret = -1
	vm.frames = append(vm.frames, f)
	vm.reentry++
	v, err := vm.run()
	vm.reentry--
	return v, err
}

// activeFunc returns the function whose [[HomeObject]]/[[Fields]] apply.
func activeFunc(f *frame) *Object {
	fn := f.fn
	if fn != nil && fn.fn != nil && fn.fn.code != nil && fn.fn.code.isArrow {
		return fn.fn.lexFunc
	}
	return fn
}

func (vm *vm) envAt(env *Env, depth int32) *Env {
	for ; depth > 0; depth-- {
		env = env.parent
	}
	return env
}

// Small environments are allocated together with their slots (one
// allocation instead of two).
type (
	env1 struct {
		e Env
		a [1]Value
	}
	env2 struct {
		e Env
		a [2]Value
	}
	env4 struct {
		e Env
		a [4]Value
	}
)

func newEnv(desc *scopeDesc, parent *Env) *Env {
	var e *Env
	switch n := desc.size; {
	case n == 0:
		e = &Env{}
	case n == 1:
		x := &env1{}
		e = &x.e
		e.slots = x.a[:]
	case n == 2:
		x := &env2{}
		e = &x.e
		e.slots = x.a[:]
	case n <= 4:
		x := &env4{}
		e = &x.e
		e.slots = x.a[:n:n]
	default:
		e = &Env{slots: make([]Value, n)}
	}
	e.parent, e.desc = parent, desc
	if desc.size > 0 {
		for i, t := range desc.tdz {
			if t {
				e.slots[i] = empty
			}
		}
	}
	return e
}

// run executes the top frame until the entry frame returns.
func (vm *vm) run() (Value, error) {
	// script code is not a native: what it allocates is reachable from the
	// VM (or garbage), not in flight inside a native
	m := &vm.rt.mem
	inNative := m.inNative
	m.inNative = false
	v, err := vm.run1()
	m.inNative = inNative
	return v, err
}

func (vm *vm) run1() (Value, error) {
	rt := vm.rt
	var err error
	// pc, the stack pointer and the stack live in locals while the fast
	// layer below runs. f.pc and vm.sp are written back before the slow
	// layer (runSlow) runs an instruction, and everything is reloaded from
	// the frame and the VM after it: no local is live across a call, so the
	// compiler keeps them in registers instead of spilling them at the top
	// of the loop. Fast cases that must call out sync and reload the same
	// way.
outer:
	for {
		f := vm.frames[len(vm.frames)-1]
		insns := f.code.code
		pc := f.pc
		stack := vm.stack
		sp := vm.sp
		for {
			op := insns[pc]
			// Fast layer: the common cases of hot instructions, touching
			// only locals, the stack and inline caches. A case either
			// completes the instruction and continues, or breaks without
			// having changed any state, so that runSlow runs the whole
			// instruction.
			switch op {
			case opPop:
				sp--
				stack[sp] = Value{}
				pc++
				continue
			case opDup:
				stack[sp] = stack[sp-1]
				sp++
				pc++
				continue
			case opSwap:
				stack[sp-1], stack[sp-2] = stack[sp-2], stack[sp-1]
				pc++
				continue
			case opUndef:
				stack[sp] = Value{}
				sp++
				pc++
				continue
			case opNull:
				stack[sp] = Null
				sp++
				pc++
				continue
			case opTrue:
				stack[sp] = valTrue
				sp++
				pc++
				continue
			case opFalse:
				stack[sp] = valFalse
				sp++
				pc++
				continue
			case opInt:
				stack[sp] = Value{kind: KindNumber, num: float64(insns[pc+1])}
				sp++
				pc += 2
				continue
			case opConst:
				stack[sp] = f.code.consts[insns[pc+1]]
				sp++
				pc += 2
				continue
			case opGetLocal:
				stack[sp] = stack[f.lb+int(insns[pc+1])]
				sp++
				pc += 2
				continue
			case opSetLocal:
				stack[f.lb+int(insns[pc+1])] = stack[sp-1]
				pc += 2
				continue
			case opPutLocal:
				sp--
				stack[f.lb+int(insns[pc+1])] = stack[sp]
				pc += 2
				continue
			case opGetLocalChk:
				if v := stack[f.lb+int(insns[pc+1])]; v.kind != kindEmpty {
					stack[sp] = v
					sp++
					pc += 3
					continue
				}
			case opGetArg:
				stack[sp] = stack[f.base+int(insns[pc+1])]
				sp++
				pc += 2
				continue
			case opPutArg:
				sp--
				stack[f.base+int(insns[pc+1])] = stack[sp]
				pc += 2
				continue
			case opGetEnv:
				e := f.env
				for d := insns[pc+1]; d > 0; d-- {
					e = e.parent
				}
				stack[sp] = e.slots[insns[pc+2]]
				sp++
				pc += 3
				continue
			case opPutEnv:
				e := f.env
				for d := insns[pc+1]; d > 0; d-- {
					e = e.parent
				}
				sp--
				e.slots[insns[pc+2]] = stack[sp]
				pc += 3
				continue
			case opFEnvBitXor, opFEnvChkBitXor:
				e := f.env
				for d := insns[pc+1]; d > 0; d-- {
					e = e.parent
				}
				// (a number is never the TDZ marker)
				if v, a := e.slots[insns[pc+2]], stack[sp-1]; v.kind == KindNumber && a.kind == KindNumber {
					if x, y := a.num, v.num; x >= -9007199254740992 && x <= 9007199254740992 && y >= -9007199254740992 && y <= 9007199254740992 {
						stack[sp-1] = Value{kind: KindNumber, num: float64(int32(int64(x)) ^ int32(int64(y)))}
						if op == opFEnvBitXor {
							pc += 4
						} else {
							pc += 5
						}
						continue
					}
				}
			case opFEnvJumpTK:
				e := f.env
				for d := insns[pc+1]; d > 0; d-- {
					e = e.parent
				}
				v := e.slots[insns[pc+2]]
				if t, ok := fastTruthy(v); ok {
					if t {
						stack[sp] = v
						sp++
						pc = int(insns[pc+4])
					} else {
						pc += 5
					}
					continue
				}
				stack[sp] = v
				sp++
				pc += 3
				continue
			case opGetEnvChk:
				e := f.env
				for d := insns[pc+1]; d > 0; d-- {
					e = e.parent
				}
				if v := e.slots[insns[pc+2]]; v.kind != kindEmpty {
					stack[sp] = v
					sp++
					pc += 4
					continue
				}
			case opGetGlobal:
				if ic := &f.code.gics[insns[pc+2]]; ic.lex == nil {
					if g := rt.global; g.shape == ic.shape && g.shape.version == ic.version {
						stack[sp] = g.slots[ic.slot]
						sp++
						pc += 3
						continue
					}
				} else if v := ic.lex.v; v.kind != kindEmpty {
					stack[sp] = v
					sp++
					pc += 3
					continue
				}
			case opGetProp:
				if ov := stack[sp-1]; ov.kind == KindObject {
					o := ov.ref.(*Object)
					ic := &f.code.ics[insns[pc+2]]
					if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
						if ic.holder == nil {
							stack[sp-1] = o.slots[ic.slot]
							pc += 3
							continue
						}
						if h := ic.holder; o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
							stack[sp-1] = h.slots[ic.slot]
							pc += 3
							continue
						}
					}
					if o.class == classArray {
						if k := f.code.names[insns[pc+1]]; k.name == "length" && k.sym == nil {
							stack[sp-1] = Value{kind: KindNumber, num: float64(o.alen)}
							pc += 3
							continue
						}
					}
				} else if ov.kind == KindString || ov.kind == KindNumber {
					// a String.prototype / Number.prototype method
					// (getPrimitiveProp's cache), or a string's length
					ic := &f.code.ics[insns[pc+2]]
					proto := rt.numberProto
					if ov.kind == KindString {
						proto = rt.stringProto
					}
					if ic.holder == proto && ic.shape == nil && proto.shape == ic.hshape && proto.shape.version == ic.hver {
						stack[sp-1] = proto.slots[ic.slot]
						pc += 3
						continue
					}
					if k := f.code.names[insns[pc+1]]; ov.kind == KindString && k.name == "length" && k.sym == nil {
						stack[sp-1] = Value{kind: KindNumber, num: float64(ov.ref.(*jsString).n)}
						pc += 3
						continue
					}
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowGetProp(f, false)
				goto called
			case opGetMethod:
				if ov := stack[sp-1]; ov.kind == KindObject {
					o := ov.ref.(*Object)
					ic := &f.code.ics[insns[pc+2]]
					if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
						if ic.holder == nil {
							stack[sp-1] = o.slots[ic.slot]
							stack[sp] = ov
							sp++
							pc += 3
							continue
						}
						if h := ic.holder; o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
							stack[sp-1] = h.slots[ic.slot]
							stack[sp] = ov
							sp++
							pc += 3
							continue
						}
					}
				} else if ov.kind == KindString || ov.kind == KindNumber {
					// a String.prototype / Number.prototype method
					// (getPrimitiveProp's cache), or a string's length
					ic := &f.code.ics[insns[pc+2]]
					proto := rt.numberProto
					if ov.kind == KindString {
						proto = rt.stringProto
					}
					if ic.holder == proto && ic.shape == nil && proto.shape == ic.hshape && proto.shape.version == ic.hver {
						stack[sp-1] = proto.slots[ic.slot]
						stack[sp] = ov
						sp++
						pc += 3
						continue
					}
					if k := f.code.names[insns[pc+1]]; ov.kind == KindString && k.name == "length" && k.sym == nil {
						stack[sp-1] = Value{kind: KindNumber, num: float64(ov.ref.(*jsString).n)}
						stack[sp] = ov
						sp++
						pc += 3
						continue
					}
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowGetProp(f, true)
				goto called
			case opPutProp:
				if ov := stack[sp-2]; ov.kind == KindObject {
					o := ov.ref.(*Object)
					ic := &f.code.ics[insns[pc+2]]
					if o.shape == ic.shape && o.shape.version == ic.version && ic.holder == nil && o.ex == nil {
						v := stack[sp-1]
						o.slots[ic.slot] = v
						sp--
						stack[sp-1] = v
						stack[sp] = Value{}
						pc += 3
						continue
					}
					if t := ic.trans; t != nil && ic.holder == transSentinel && o.shape == ic.shape && o.flags&ofNonExtensible == 0 && o.ex == nil && len(o.slots) < cap(o.slots) {
						// add-property transition (putPropSlow's first
						// case) with room in the slots
						p := o.proto
						for i := 0; i < t.nprotos; i++ {
							if p != t.protos[i] || p.shape != t.pshapes[i] || p.shape.version != t.pvers[i] {
								p = transSentinel
								break
							}
							p = p.proto
						}
						if p != nil {
							break
						}
						v := stack[sp-1]
						o.shape = ic.trans.newShape
						n := len(o.slots)
						o.slots = o.slots[:n+1]
						o.slots[n] = v
						sp--
						stack[sp-1] = v
						stack[sp] = Value{}
						pc += 3
						continue
					}
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowPutProp(f, false)
				goto called
			case opGetElem:
				if ov, kv := stack[sp-2], stack[sp-1]; ov.kind == KindObject && kv.kind == KindNumber {
					o := ov.ref.(*Object)
					if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < len(o.elems) && o.ex == nil {
						if ev := o.elems[i]; ev.kind != kindEmpty {
							sp--
							stack[sp-1] = ev
							pc++
							continue
						}
					} else if o.class == classTypedArray && float64(i) == kv.num {
						if ta, ok := o.internal.(*typedArray); ok {
							if ev, ok := ta.fastGet(i); ok {
								sp--
								stack[sp-1] = ev
								stack[sp] = Value{}
								pc++
								continue
							}
						}
					}
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowGetElem(f)
				goto called
			case opPutElem:
				if ov, kv := stack[sp-3], stack[sp-2]; ov.kind == KindObject && kv.kind == KindNumber {
					o := ov.ref.(*Object)
					if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < len(o.elems) && o.ex == nil && o.elems[i].kind != kindEmpty {
						v := stack[sp-1]
						o.elems[i] = v
						sp -= 2
						stack[sp-1] = v
						stack[sp] = Value{}
						stack[sp+1] = Value{}
						pc++
						continue
					}
					if v := stack[sp-1]; o.class == classTypedArray && v.kind == KindNumber {
						if i := int(kv.num); float64(i) == kv.num {
							if ta, ok := o.internal.(*typedArray); ok && ta.fastPut(i, v.num) {
								sp -= 2
								stack[sp-1] = v
								stack[sp] = Value{}
								stack[sp+1] = Value{}
								pc++
								continue
							}
						}
					}
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowPutElem(f)
				goto called
			case opCall:
				argc := int(insns[pc+1])
				fnIdx := sp - argc - 2
				if fv := stack[fnIdx]; fv.kind == KindObject {
					fo := fv.ref.(*Object)
					if fd := fo.fn; fd != nil && fd.plain && fd.kind == fkClosure {
						if rt.callDepth >= rt.maxCallDepth || rt.interruptFlag.Load() != 0 {
							break
						}
						// inline JS-to-JS call
						rt.callDepth++
						f.pc = pc + 2
						nf := vm.newFrame()
						vm.sp = sp
						if err := vm.setupFrame(nf, fo, fd.code, fnIdx+2, argc, stack[fnIdx+1], Undefined); err != nil {
							rt.callDepth--
							vm.freeFrame(nf)
							vm.frames[len(vm.frames)-1].pc -= 2
							if v, done, err := vm.runSlow(opCall, err); done {
								return v, err
							}
							continue outer
						}
						nf.ret = fnIdx
						nf.entry = false
						nf.construct = false
						vm.frames = append(vm.frames, nf)
						// f, insns and stack only change in the outer loop,
						// so the compiler keeps them out of the per-dispatch
						// spills at the loop head
						continue outer
					}
					if fo.flags&ofCallable != 0 {
						vm.sp = sp
						f.pc = pc
						if fd := fo.fn; fd != nil && (fd.fast != 0 || fd.kind == fkBound) {
							// a fast builtin or bound function run inline without the native call glue
							if ok, e := vm.fastCall(f, fd.fast, fnIdx, argc); ok {
								if e != nil {
									err = e
									goto called
								}
								continue outer
							}
						}
						v, e := rt.call(fo, stack[fnIdx+1], stack[fnIdx+2:sp])
						if e != nil {
							err = e
							goto called
						}
						st := vm.stack
						for i, n := fnIdx+1, vm.sp; i < n; i++ {
							st[i] = Value{}
						}
						st[fnIdx] = v
						vm.sp = fnIdx + 1
						vm.frames[len(vm.frames)-1].pc += 2
						continue outer
					}
				}
			case opNew:
				if fv := stack[sp-int(insns[pc+1])-1]; fv.kind == KindObject {
					if fo := fv.ref.(*Object); fo.flags&ofConstructor != 0 && rt.callDepth < rt.maxCallDepth && rt.interruptFlag.Load() == 0 {
						vm.sp = sp
						f.pc = pc
						err = vm.slowNew(f, fo)
						goto called
					}
				}
			case opReturn:
				if !f.entry && (!f.construct || !f.code.isDerived && f.this.kind == KindObject) {
					sp--
					v := stack[sp]
					if f.construct {
						if fn := f.fn; fn != nil && fn.fn != nil {
							// slack tracking: presize the slots of the next instances
							if n := len(f.this.ref.(*Object).slots); n > int(fn.fn.instSlots) && n <= 64 {
								fn.fn.instSlots = uint8(n)
							}
						}
						if v.kind != KindObject {
							v = f.this
						}
					}
					vm.handlers = vm.handlers[:f.hbase]
					rt.callDepth--
					ret := f.ret
					vm.frames = vm.frames[:len(vm.frames)-1]
					vm.freeFrame(f)
					clear(vm.stack[ret : sp+1])
					vm.stack[ret] = v
					vm.sp = ret + 1
					continue outer
				}
				if !f.entry {
					vm.sp = sp
					f.pc = pc
					err = vm.slowReturn(f)
					goto called
				}
				if !f.construct && f.gen == nil {
					// return from an entry frame (a callback called by a
					// builtin or the host): leave this dispatch loop
					sp--
					v := stack[sp]
					vm.handlers = vm.handlers[:f.hbase]
					rt.callDepth--
					clear(stack[f.base : sp+1])
					vm.sp = f.base
					vm.frames = vm.frames[:len(vm.frames)-1]
					vm.freeFrame(f)
					return v, nil
				}
			case opNewObject:
				// (literals poll the interrupt: runSlow throws it)
				if rt.interruptFlag.Load() == 0 {
					rt.alloc(allocObject)
					stack[sp] = Value{kind: KindObject, ref: newObjectSlots(rt.emptyShape, rt.objectProto, int(insns[pc+1]))}
					sp++
					pc += 2
					continue
				}
			case opNewArray:
				if rt.interruptFlag.Load() == 0 {
					stack[sp] = Value{kind: KindObject, ref: rt.newArray(int(insns[pc+1]))}
					sp++
					pc += 2
					continue
				}
			case opArrayLit:
				if rt.interruptFlag.Load() == 0 {
					n := int(insns[pc+1])
					a := rt.newArrayLit(stack[sp-n : sp])
					clear(stack[sp-n : sp])
					sp -= n - 1
					stack[sp-1] = Value{kind: KindObject, ref: a}
					pc += 2
					continue
				}
			case opClosure:
				if rt.interruptFlag.Load() == 0 {
					stack[sp] = Value{kind: KindObject, ref: rt.makeClosure(f.code.funcs[insns[pc+1]], f.env, f.fn)}
					sp++
					pc += 2
					continue
				}
			case opThis:
				if t := f.this; t.kind != kindEmpty {
					stack[sp] = t
					sp++
					pc++
					continue
				}
			case opAdd:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					stack[sp-2] = Value{kind: KindNumber, num: a.num + b.num}
					sp--
					stack[sp] = Value{}
					pc++
					continue
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowAdd(f)
				goto called
			case opSub:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					stack[sp-2] = Value{kind: KindNumber, num: a.num - b.num}
					sp--
					pc++
					continue
				}
			case opMul:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					stack[sp-2] = Value{kind: KindNumber, num: a.num * b.num}
					sp--
					pc++
					continue
				}
			case opDiv:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					stack[sp-2] = Value{kind: KindNumber, num: a.num / b.num}
					sp--
					pc++
					continue
				}
			case opBitAnd, opBitOr, opBitXor, opShl, opSar, opShr:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					// |x|, |y| <= 2^53: ToInt32 is truncation then wrapping to
					// 32 bits, which int32(int64(x)) does (uint32 values of
					// hash code reach 2^32)
					if x, y := a.num, b.num; x >= -9007199254740992 && x <= 9007199254740992 && y >= -9007199254740992 && y <= 9007199254740992 {
						xi, yi := int32(int64(x)), int32(int64(y))
						var r float64
						switch op {
						case opBitAnd:
							r = float64(xi & yi)
						case opBitOr:
							r = float64(xi | yi)
						case opBitXor:
							r = float64(xi ^ yi)
						case opShl:
							r = float64(xi << (uint32(yi) & 31))
						case opSar:
							r = float64(xi >> (uint32(yi) & 31))
						default:
							r = float64(uint32(xi) >> (uint32(yi) & 31))
						}
						stack[sp-2] = Value{kind: KindNumber, num: r}
						sp--
						pc++
						continue
					}
				}
			case opNot:
				if t, ok := fastTruthy(stack[sp-1]); ok {
					stack[sp-1] = Bool(!t)
					pc++
					continue
				}
			case opInc:
				if a := stack[sp-1]; a.kind == KindNumber {
					stack[sp-1] = Value{kind: KindNumber, num: a.num + 1}
					pc++
					continue
				}
			case opDec:
				if a := stack[sp-1]; a.kind == KindNumber {
					stack[sp-1] = Value{kind: KindNumber, num: a.num - 1}
					pc++
					continue
				}
			case opSeq, opSne:
				if eq, ok := fastStrictEquals(stack[sp-2], stack[sp-1]); ok {
					if op == opSne {
						eq = !eq
					}
					sp--
					stack[sp-1] = Bool(eq)
					pc++
					continue
				}
			case opEq, opNe:
				// == / != on the shapes minified code is full of (0==(f&x),
				// null!=e, a==b on strings): no conversions involved
				if eq, ok := fastLooseEquals(stack[sp-2], stack[sp-1]); ok {
					if op == opNe {
						eq = !eq
					}
					sp--
					stack[sp-1] = Bool(eq)
					stack[sp] = Value{}
					pc++
					continue
				}
			case opLt, opGt, opLe, opGe:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					var r bool
					switch op {
					case opLt:
						r = a.num < b.num
					case opGt:
						r = a.num > b.num
					case opLe:
						r = a.num <= b.num
					default:
						r = a.num >= b.num
					}
					sp--
					stack[sp-1] = Bool(r)
					pc++
					continue
				}
			case opTypeof:
				stack[sp-1] = strVal(typeOf(stack[sp-1]))
				pc++
				continue
			case opMod:
				// non-negative integers (not -0: -0 % y is -0)
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					if x, y := a.num, b.num; (x >= 1 || math.Float64bits(x) == 0) && x <= 9007199254740991 && y >= 1 && y <= 9007199254740991 {
						if xi, yi := int64(x), int64(y); float64(xi) == x && float64(yi) == y {
							stack[sp-2] = Value{kind: KindNumber, num: float64(xi % yi)}
							sp--
							pc++
							continue
						}
					}
				}
			case opPutGlobal:
				if insns[pc+2] != 2 {
					if ic := &f.code.gics[insns[pc+3]]; ic.lex == nil {
						if g := rt.global; g.shape == ic.shape && g.shape.version == ic.version {
							sp--
							g.slots[ic.slot] = stack[sp]
							stack[sp] = Value{}
							pc += 4
							continue
						}
					} else if b := ic.lex; b.v.kind != kindEmpty && !b.isConst {
						sp--
						b.v = stack[sp]
						stack[sp] = Value{}
						pc += 4
						continue
					}
				}
			case opJumpIfNotNullishKeep:
				if k := stack[sp-1].kind; k != KindUndefined && k != KindNull {
					pc = int(insns[pc+1])
				} else {
					sp--
					pc += 2
				}
				continue
			case opJumpIfNullish:
				if k := stack[sp-1].kind; k == KindUndefined || k == KindNull {
					stack[sp-1] = Value{}
					pc = int(insns[pc+1])
				} else {
					pc += 2
				}
				continue
			case opToString:
				if stack[sp-1].kind == KindString {
					pc++
					continue
				}
			case opJump:
				if t := int(insns[pc+1]); t > pc || rt.interruptFlag.Load() == 0 {
					pc = t
					continue
				}
			case opJumpIfFalse, opJumpIfTrue:
				truthy, ok := fastTruthy(stack[sp-1])
				if !ok {
					break
				}
				if truthy == (op == opJumpIfTrue) {
					t := int(insns[pc+1])
					if t <= pc && rt.interruptFlag.Load() != 0 {
						break
					}
					pc = t
				} else {
					pc += 2
				}
				sp--
				continue
			case opJumpIfFalseKeep, opJumpIfTrueKeep:
				if t, ok := fastTruthy(stack[sp-1]); ok {
					if t == (op == opJumpIfTrueKeep) {
						pc = int(insns[pc+1])
					} else {
						sp--
						pc += 2
					}
					continue
				}
			case opJumpIfNotUndef:
				if stack[sp-1].kind != KindUndefined {
					pc = int(insns[pc+1])
				} else {
					sp--
					pc += 2
				}
				continue
			case opSwitchScan:
				// (forward jumps only)
				pc = vm.switchTarget(f, f.code.switches[insns[pc+2]], stack, stack[f.lb+int(insns[pc+1])], 0)
				continue
			case opSwitchResume:
				pc = vm.switchTarget(f, f.code.switches[insns[pc+2]], stack, stack[f.lb+int(insns[pc+1])], int(insns[pc+3]))
				continue
			case opCaseJump:
				eq, ok := fastStrictEquals(stack[sp-1], stack[f.lb+int(insns[pc+1])])
				if !ok {
					break
				}
				if !eq {
					sp--
					stack[sp] = Value{}
					pc += 3
					continue
				}
				if t := int(insns[pc+2]); t > pc || rt.interruptFlag.Load() == 0 {
					sp--
					stack[sp] = Value{}
					pc = t
					continue
				}
			case opJumpIfEqInt:
				if lv := stack[f.lb+int(insns[pc+1])]; lv.kind == KindNumber && lv.num == float64(insns[pc+2]) {
					pc = int(insns[pc+3])
				} else {
					pc += 4
				}
				continue
			case opFThisGetProp:
				if t := f.this; t.kind == KindObject {
					o := t.ref.(*Object)
					ic := &f.code.ics[insns[pc+3]]
					if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
						if ic.holder == nil {
							stack[sp] = o.slots[ic.slot]
							sp++
							pc += 4
							continue
						}
						if h := ic.holder; o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
							stack[sp] = h.slots[ic.slot]
							sp++
							pc += 4
							continue
						}
					}
					vm.sp = sp
					f.pc = pc
					err = vm.slowFGetProp(f, o, 2)
					goto called
				}
			case opFArgGetProp, opFLocalGetProp:
				var a Value
				if op == opFArgGetProp {
					a = stack[f.base+int(insns[pc+1])]
				} else {
					a = stack[f.lb+int(insns[pc+1])]
				}
				if a.kind == KindObject {
					o := a.ref.(*Object)
					ic := &f.code.ics[insns[pc+4]]
					if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
						if ic.holder == nil {
							stack[sp] = o.slots[ic.slot]
							sp++
							pc += 5
							continue
						}
						if h := ic.holder; o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
							stack[sp] = h.slots[ic.slot]
							sp++
							pc += 5
							continue
						}
					}
					if o.class == classArray && o.ex == nil {
						if k := f.code.names[insns[pc+3]]; k.name == "length" && k.sym == nil {
							stack[sp] = Value{kind: KindNumber, num: float64(o.alen)}
							sp++
							pc += 5
							continue
						}
					}
					vm.sp = sp
					f.pc = pc
					err = vm.slowFGetProp(f, o, 3)
					goto called
				}
			case opFLocalLocal:
				stack[sp] = stack[f.lb+int(insns[pc+1])]
				stack[sp+1] = stack[f.lb+int(insns[pc+3])]
				sp += 2
				pc += 4
				continue
			case opFLocalInt:
				stack[sp] = stack[f.lb+int(insns[pc+1])]
				stack[sp+1] = Value{kind: KindNumber, num: float64(insns[pc+3])}
				sp += 2
				pc += 4
				continue
			case opFArgLocal:
				stack[sp] = stack[f.base+int(insns[pc+1])]
				stack[sp+1] = stack[f.lb+int(insns[pc+3])]
				sp += 2
				pc += 4
				continue
			case opFLocalArg:
				stack[sp] = stack[f.lb+int(insns[pc+1])]
				stack[sp+1] = stack[f.base+int(insns[pc+3])]
				sp += 2
				pc += 4
				continue
			case opFArgArg:
				stack[sp] = stack[f.base+int(insns[pc+1])]
				stack[sp+1] = stack[f.base+int(insns[pc+3])]
				sp += 2
				pc += 4
				continue
			case opFArgInt:
				stack[sp] = stack[f.base+int(insns[pc+1])]
				stack[sp+1] = Value{kind: KindNumber, num: float64(insns[pc+3])}
				sp += 2
				pc += 4
				continue
			case opFPutLocalGetLocal:
				stack[f.lb+int(insns[pc+1])] = stack[sp-1]
				stack[sp-1] = stack[f.lb+int(insns[pc+3])]
				pc += 4
				continue
			case opFPutPropPop:
				if ov := stack[sp-2]; ov.kind == KindObject {
					o := ov.ref.(*Object)
					ic := &f.code.ics[insns[pc+2]]
					if o.shape == ic.shape && o.shape.version == ic.version && ic.holder == nil && o.ex == nil {
						o.slots[ic.slot] = stack[sp-1]
						stack[sp-1] = Value{}
						stack[sp-2] = Value{}
						sp -= 2
						pc += 4
						continue
					}
					if t := ic.trans; t != nil && ic.holder == transSentinel && o.shape == ic.shape && o.flags&ofNonExtensible == 0 && o.ex == nil && len(o.slots) < cap(o.slots) {
						p := o.proto
						for i := 0; i < t.nprotos; i++ {
							if p != t.protos[i] || p.shape != t.pshapes[i] || p.shape.version != t.pvers[i] {
								p = transSentinel
								break
							}
							p = p.proto
						}
						if p != nil {
							break
						}
						o.shape = ic.trans.newShape
						n := len(o.slots)
						o.slots = o.slots[:n+1]
						o.slots[n] = stack[sp-1]
						stack[sp-1] = Value{}
						stack[sp-2] = Value{}
						sp -= 2
						pc += 4
						continue
					}
				}
				vm.sp = sp
				f.pc = pc
				err = vm.slowPutProp(f, true)
				goto called
			case opFLtJumpF, opFGtJumpF, opFLeJumpF, opFGeJumpF:
				if a, b := stack[sp-2], stack[sp-1]; a.kind == KindNumber && b.kind == KindNumber {
					var r bool
					switch op {
					case opFLtJumpF:
						r = a.num < b.num
					case opFGtJumpF:
						r = a.num > b.num
					case opFLeJumpF:
						r = a.num <= b.num
					default:
						r = a.num >= b.num
					}
					if r {
						sp -= 2
						pc += 3
						continue
					}
					if t := int(insns[pc+2]); t > pc+1 || rt.interruptFlag.Load() == 0 {
						sp -= 2
						pc = t
						continue
					}
				}
			case opFSeqJumpF, opFSneJumpF, opFSeqJumpT, opFSneJumpT:
				eq, ok := fastStrictEquals(stack[sp-2], stack[sp-1])
				if !ok {
					break
				}
				// jump when: seq+jumpiffalse: !eq; sne+jumpiffalse: eq;
				// seq+jumpiftrue: eq; sne+jumpiftrue: !eq
				if eq != (op == opFSneJumpF || op == opFSeqJumpT) {
					stack[sp-1] = Value{}
					stack[sp-2] = Value{}
					sp -= 2
					pc += 3
					continue
				}
				if t := int(insns[pc+2]); t > pc+1 || rt.interruptFlag.Load() == 0 {
					stack[sp-1] = Value{}
					stack[sp-2] = Value{}
					sp -= 2
					pc = t
					continue
				}
			case opNop, opLoopHint, opDebugger:
				pc++
				continue
			case opDup2:
				stack[sp] = stack[sp-2]
				stack[sp+1] = stack[sp-1]
				sp += 2
				pc++
				continue
			case opRot3:
				c := stack[sp-1]
				stack[sp-1] = stack[sp-2]
				stack[sp-2] = stack[sp-3]
				stack[sp-3] = c
				pc++
				continue
			case opPick:
				stack[sp] = stack[sp-1-int(insns[pc+1])]
				sp++
				pc += 2
				continue
			case opVoid:
				stack[sp-1] = Value{}
				pc++
				continue
			case opToNumeric:
				if stack[sp-1].kind == KindNumber {
					pc++
					continue
				}
			case opToPropertyKey:
				if k := stack[sp-1].kind; k == KindString || k == KindSymbol || k == KindNumber {
					pc++
					continue
				}
			case opToPropertyKeyObj:
				if obk, k := stack[sp-2].kind, stack[sp-1].kind; obk != KindUndefined && obk != KindNull && (k == KindString || k == KindSymbol || k == KindNumber) {
					pc++
					continue
				}
			case opNeg:
				if a := stack[sp-1]; a.kind == KindNumber {
					stack[sp-1] = Value{kind: KindNumber, num: -a.num}
					pc++
					continue
				}
			case opBitNot:
				if a := stack[sp-1]; a.kind == KindNumber && a.num >= -9007199254740992 && a.num <= 9007199254740992 {
					stack[sp-1] = Value{kind: KindNumber, num: float64(^int32(int64(a.num)))}
					pc++
					continue
				}
			case opPopScope:
				f.env = f.env.parent
				pc++
				continue
			case opTryEnter:
				if h := vm.handlers; len(h) < cap(h) {
					h = h[:len(h)+1]
					h[len(h)-1] = handler{pc: int(insns[pc+1]), sp: sp, env: f.env}
					vm.handlers = h
					pc += 2
					continue
				}
			case opTryExit:
				vm.handlers = vm.handlers[:len(vm.handlers)-1]
				pc++
				continue
			case opIterStep:
				// virtual array iterator over dense elements (vm.iterStep)
				r := f.lb + int(insns[pc+1])
				if n := &stack[r+1]; n.kind == kindInternal && n.ref == any(virtIterTag) {
					if o := stack[r].ref.(*Object); o.ex == nil {
						if i := int64(n.num); i < int64(len(o.elems)) && i < int64(o.alen) {
							if v := o.elems[i]; v.kind != kindEmpty {
								n.num++
								stack[sp] = v
								sp++
								pc += 3
								continue
							}
						}
					}
				}
			case opArrayPush:
				if a := stack[sp-2].ref.(*Object); len(a.elems) < cap(a.elems) {
					sp--
					n := len(a.elems)
					a.elems = a.elems[:n+1]
					a.elems[n] = stack[sp]
					stack[sp] = Value{}
					a.alen++
					pc++
					continue
				}
			case opDefineFieldName:
				o := stack[sp-2].ref.(*Object)
				if ic := &f.code.ics[insns[pc+2]]; o.shape == ic.shape && ic.hshape != nil && o.ex == nil && len(o.slots) < cap(o.slots) {
					// cached transition of a literal's shape (see runSlow)
					sp--
					o.shape = ic.hshape
					n := len(o.slots)
					o.slots = o.slots[:n+1]
					o.slots[n] = stack[sp]
					stack[sp] = Value{}
					pc += 3
					continue
				}
			}

			vm.sp = sp
			f.pc = pc
			if v, done, err := vm.runSlow(op, nil); done {
				return v, err
			}
			continue outer
		}
	called:
		// a fast case completed its instruction out of line
		if err != nil {
			if v, done, err := vm.runSlow(0, err); done {
				return v, err
			}
			err = nil
		}
	}
}

// runSlow runs the instruction op at the top frame's pc (every instruction,
// complete) with vm.sp and f.pc current, or, if err is set, unwinds the
// exception err thrown by that instruction. done reports that the entry
// frame returned (v, err) or suspended.
func (vm *vm) runSlow(op int32, err error) (Value, bool, error) {
	rt := vm.rt
	f := vm.frames[len(vm.frames)-1]
	code := f.code
	insns := code.code
	pc := f.pc
	if err != nil {
		goto throw
	}
redispatch:
	switch op {
	case opNop, opLoopHint, opDebugger:
		pc++
	case opSwitchScan:
		pc = vm.switchTarget(f, code.switches[insns[pc+2]], vm.stack, vm.stack[f.lb+int(insns[pc+1])], 0)
	case opSwitchResume:
		pc = vm.switchTarget(f, code.switches[insns[pc+2]], vm.stack, vm.stack[f.lb+int(insns[pc+1])], int(insns[pc+3]))
	case opPop:
		vm.sp--
		vm.stack[vm.sp] = Value{}
		pc++
	case opDup:
		vm.stack[vm.sp] = vm.stack[vm.sp-1]
		vm.sp++
		pc++
	case opDup2:
		vm.stack[vm.sp] = vm.stack[vm.sp-2]
		vm.stack[vm.sp+1] = vm.stack[vm.sp-1]
		vm.sp += 2
		pc++
	case opSwap:
		s := vm.stack
		s[vm.sp-1], s[vm.sp-2] = s[vm.sp-2], s[vm.sp-1]
		pc++
	case opRot3:
		s := vm.stack
		sp := vm.sp
		c := s[sp-1]
		s[sp-1] = s[sp-2]
		s[sp-2] = s[sp-3]
		s[sp-3] = c
		pc++
	case opRot4:
		s := vm.stack
		sp := vm.sp
		d := s[sp-1]
		s[sp-1] = s[sp-2]
		s[sp-2] = s[sp-3]
		s[sp-3] = s[sp-4]
		s[sp-4] = d
		pc++
	case opPick:
		vm.stack[vm.sp] = vm.stack[vm.sp-1-int(insns[pc+1])]
		vm.sp++
		pc += 2
	case opUndef:
		vm.stack[vm.sp] = Value{}
		vm.sp++
		pc++
	case opNull:
		vm.stack[vm.sp] = Null
		vm.sp++
		pc++
	case opTrue:
		vm.stack[vm.sp] = valTrue
		vm.sp++
		pc++
	case opFalse:
		vm.stack[vm.sp] = valFalse
		vm.sp++
		pc++
	case opEmpty:
		vm.stack[vm.sp] = empty
		vm.sp++
		pc++
	case opInt:
		vm.stack[vm.sp] = Value{kind: KindNumber, num: float64(insns[pc+1])}
		vm.sp++
		pc += 2
	case opConst:
		vm.stack[vm.sp] = code.consts[insns[pc+1]]
		vm.sp++
		pc += 2

	case opGetLocal:
		vm.stack[vm.sp] = vm.stack[f.lb+int(insns[pc+1])]
		vm.sp++
		pc += 2
	case opSetLocal:
		vm.stack[f.lb+int(insns[pc+1])] = vm.stack[vm.sp-1]
		pc += 2
	case opPutLocal:
		vm.sp--
		vm.stack[f.lb+int(insns[pc+1])] = vm.stack[vm.sp]
		pc += 2
	case opGetLocalChk:
		var v Value
		v = vm.stack[f.lb+int(insns[pc+1])]
		if v.kind == kindEmpty {
			err = vm.tdzError(code.names[insns[pc+2]].name)
			goto throw
		}
		vm.stack[vm.sp] = v
		vm.sp++
		pc += 3
	case opPutLocalChk:
		if vm.stack[f.lb+int(insns[pc+1])].kind == kindEmpty {
			err = vm.tdzError(code.names[insns[pc+2]].name)
			goto throw
		}
		vm.sp--
		vm.stack[f.lb+int(insns[pc+1])] = vm.stack[vm.sp]
		pc += 3
	case opGetArg:
		vm.stack[vm.sp] = vm.stack[f.base+int(insns[pc+1])]
		vm.sp++
		pc += 2
	case opPutArg:
		vm.sp--
		vm.stack[f.base+int(insns[pc+1])] = vm.stack[vm.sp]
		pc += 2
	case opGetEnv:
		e := f.env
		for d := insns[pc+1]; d > 0; d-- {
			e = e.parent
		}
		vm.stack[vm.sp] = e.slots[insns[pc+2]]
		vm.sp++
		pc += 3
	case opPutEnv:
		e := f.env
		for d := insns[pc+1]; d > 0; d-- {
			e = e.parent
		}
		vm.sp--
		e.slots[insns[pc+2]] = vm.stack[vm.sp]
		pc += 3
	case opGetEnvChk:
		var v Value
		e := vm.envAt(f.env, insns[pc+1])
		v = e.slots[insns[pc+2]]
		if v.kind == kindEmpty {
			err = vm.tdzError(code.names[insns[pc+3]].name)
			goto throw
		}
		vm.stack[vm.sp] = v
		vm.sp++
		pc += 4
	case opPutEnvChk:
		e := vm.envAt(f.env, insns[pc+1])
		if e.slots[insns[pc+2]].kind == kindEmpty {
			err = vm.tdzError(code.names[insns[pc+3]].name)
			goto throw
		}
		vm.sp--
		e.slots[insns[pc+2]] = vm.stack[vm.sp]
		pc += 4
	case opPushScope:
		rt.alloc(allocEnv)
		f.env = newEnv(code.descs[insns[pc+1]], f.env)
		pc += 2
	case opPopScope:
		f.env = f.env.parent
		pc++
	case opCopyScope:
		old := f.env
		ne := &Env{parent: old.parent, desc: old.desc, slots: append([]Value(nil), old.slots...)}
		f.env = ne
		pc++
	case opPushWith:
		var v Value
		v = vm.pop()
		var o *Object
		o, err = rt.ToObject(v)
		if err != nil {
			goto throw
		}
		f.env = &Env{parent: f.env, with: o}
		pc++

	case opGetGlobal:
		var v Value
		if ic := &code.gics[insns[pc+2]]; ic.lex == nil {
			if g := rt.global; g.shape == ic.shape && g.shape.version == ic.version {
				vm.stack[vm.sp] = g.slots[ic.slot]
				vm.sp++
				pc += 3
				goto out
			}
		} else if v = ic.lex.v; v.kind != kindEmpty {
			vm.stack[vm.sp] = v
			vm.sp++
			pc += 3
			goto out
		}
		v, err = vm.getGlobal(code, insns[pc+1], insns[pc+2])
		if err != nil {
			goto throw
		}
		vm.stack[vm.sp] = v
		vm.sp++
		pc += 3
	case opGetGlobalTypeof:
		var v Value
		v, err = vm.getGlobalTypeof(code.names[insns[pc+1]])
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opPutGlobal:
		var v Value
		v = vm.pop()
		if err = vm.putGlobalIC(code, insns[pc+1], insns[pc+2], insns[pc+3], v); err != nil {
			goto throw
		}
		pc += 4
	case opGetName:
		var v Value
		v, err = vm.getName(f.env, code.names[insns[pc+1]].name, false)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opPutName:
		var v Value
		v = vm.pop()
		if err = vm.putName(f.env, code.names[insns[pc+1]].name, v, insns[pc+2] != 0); err != nil {
			goto throw
		}
		pc += 3
	case opResolveName:
		var ref *nameRef
		ref, err = vm.resolveRef(f.env, code.names[insns[pc+1]].name)
		if err != nil {
			goto throw
		}
		vm.push(Value{kind: kindInternal, ref: ref})
		pc += 2
	case opGetRef:
		var v Value
		ref, _ := vm.stack[vm.sp-1].ref.(*nameRef)
		v, err = vm.getRef(ref, code.names[insns[pc+1]].name, code.strict)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opPutRef:
		var v Value
		v = vm.pop()
		ref, _ := vm.stack[vm.sp-1].ref.(*nameRef)
		if err = vm.putRef(ref, code.names[insns[pc+1]].name, v, insns[pc+2] != 0); err != nil {
			goto throw
		}
		vm.stack[vm.sp-1] = v
		pc += 3
	case opTypeofName:
		var v Value
		v, err = vm.getName(f.env, code.names[insns[pc+1]].name, true)
		if err != nil {
			goto throw
		}
		vm.push(strVal(typeOf(v)))
		pc += 2
	case opDeleteName:
		var ok bool
		ok, err = vm.deleteName(f.env, code.names[insns[pc+1]].name)
		if err != nil {
			goto throw
		}
		vm.push(Bool(ok))
		pc += 2
	case opGetNameThis:
		var v Value
		var this Value
		v, this, err = vm.getNameThis(f.env, code.names[insns[pc+1]].name)
		if err != nil {
			goto throw
		}
		vm.push(v)
		vm.push(this)
		pc += 2
	case opDeclareGlobals:
		if err = vm.declareGlobals(code.globals[insns[pc+1]]); err != nil {
			goto throw
		}
		pc += 2
	case opInitGlobalLex:
		var v Value
		v = vm.pop()
		name := code.names[insns[pc+1]].name
		if b := rt.globalLex[name]; b != nil {
			b.v = v
		}
		pc += 2
	case opDeclareEvalVar:
		if err = vm.declareEvalVar(f.env, code.names[insns[pc+1]].name); err != nil {
			goto throw
		}
		pc += 2
	case opPutEvalFunc:
		var v Value
		v = vm.pop()
		if err = vm.putEvalFunc(f.env, code.names[insns[pc+1]].name, v); err != nil {
			goto throw
		}
		pc += 2

	case opGetProp:
		var v Value
		ov := vm.stack[vm.sp-1]
		if ov.kind == KindObject {
			o := ov.ref.(*Object)
			ic := &code.ics[insns[pc+2]]
			if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
				if ic.holder == nil {
					vm.stack[vm.sp-1] = o.slots[ic.slot]
					pc += 3
					goto out
				}
				h := ic.holder
				if o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
					vm.stack[vm.sp-1] = h.slots[ic.slot]
					pc += 3
					goto out
				}
			}
			k := code.names[insns[pc+1]]
			if o.class == classArray && k.name == "length" && k.sym == nil {
				vm.stack[vm.sp-1] = Number(float64(o.alen))
				pc += 3
				goto out
			}
			v, err = vm.getPropSlow(o, k, ic)
		} else {
			v, err = vm.getPrimitiveProp(ov, code.names[insns[pc+1]], &code.ics[insns[pc+2]])
		}
		if err != nil {
			goto throw
		}
		vm.stack[vm.sp-1] = v
		pc += 3
	case opGetMethod:
		var v Value
		ov := vm.stack[vm.sp-1]
		if ov.kind == KindObject {
			o := ov.ref.(*Object)
			ic := &code.ics[insns[pc+2]]
			if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
				if ic.holder == nil {
					v = o.slots[ic.slot]
					goto gotMethod
				}
				h := ic.holder
				if o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
					v = h.slots[ic.slot]
					goto gotMethod
				}
			}
			v, err = vm.getPropSlow(o, code.names[insns[pc+1]], ic)
		} else {
			v, err = vm.getPrimitiveProp(ov, code.names[insns[pc+1]], &code.ics[insns[pc+2]])
		}
		if err != nil {
			goto throw
		}
	gotMethod:
		vm.stack[vm.sp-1] = v
		vm.stack[vm.sp] = ov
		vm.sp++
		pc += 3
	case opPutProp:
		var v Value
		ov := vm.stack[vm.sp-2]
		v = vm.stack[vm.sp-1]
		if ov.kind == KindObject {
			o := ov.ref.(*Object)
			ic := &code.ics[insns[pc+2]]
			if o.shape == ic.shape && o.shape.version == ic.version && ic.holder == nil && o.ex == nil {
				o.slots[ic.slot] = v
			} else if err = vm.putPropSlow(o, code.names[insns[pc+1]], v, ic, code.strict); err != nil {
				goto throw
			}
		} else if err = vm.putPrimitiveProp(ov, code.names[insns[pc+1]], v, code.strict); err != nil {
			goto throw
		}
		vm.sp--
		vm.stack[vm.sp-1] = v
		vm.stack[vm.sp] = Value{}
		pc += 3
	case opGetElem:
		var v Value
		ov := vm.stack[vm.sp-2]
		kv := vm.stack[vm.sp-1]
		if ov.kind == KindObject && kv.kind == KindNumber {
			o := ov.ref.(*Object)
			if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < len(o.elems) && o.ex == nil {
				if ev := o.elems[i]; ev.kind != kindEmpty {
					vm.sp--
					vm.stack[vm.sp-1] = ev
					pc++
					goto out
				}
			}
		}
		v, err = vm.getElem(ov, kv)
		if err != nil {
			goto throw
		}
		vm.sp--
		vm.stack[vm.sp-1] = v
		pc++
	case opGetElemMethod:
		var v Value
		ov := vm.stack[vm.sp-2]
		kv := vm.stack[vm.sp-1]
		v, err = vm.getElem(ov, kv)
		if err != nil {
			goto throw
		}
		vm.stack[vm.sp-2] = v
		vm.stack[vm.sp-1] = ov
		pc++
	case opPutElem:
		var v Value
		ov := vm.stack[vm.sp-3]
		kv := vm.stack[vm.sp-2]
		v = vm.stack[vm.sp-1]
		if ov.kind == KindObject && kv.kind == KindNumber {
			o := ov.ref.(*Object)
			if i := int(kv.num); float64(i) == kv.num && i >= 0 && o.ex == nil {
				if i < len(o.elems) && o.elems[i].kind != kindEmpty {
					o.elems[i] = v
					goto putElemDone
				}
				if i == len(o.elems) && o.class == classArray && o.extensible() && o.flags&(ofNoElems|ofLengthRO) == 0 && uint32(i) >= o.alen && i < maxDenseElems && !vm.protoHasIndexed(o) {
					if cap(o.elems) == len(o.elems) {
						if err = rt.chargeMem((len(o.elems) + 4) * 32); err != nil {
							goto throw
						}
					}
					o.elems = append(o.elems, v)
					o.alen = uint32(i + 1)
					goto putElemDone
				}
			}
		}
		if err = vm.putElem(ov, kv, v, code.strict); err != nil {
			goto throw
		}
	putElemDone:
		vm.sp -= 2
		vm.stack[vm.sp-1] = v
		vm.stack[vm.sp] = Value{}
		vm.stack[vm.sp+1] = Value{}
		pc++
	case opDeleteProp:
		ov := vm.pop()
		var ok bool
		ok, err = vm.deleteProp(ov, Value{kind: KindString, ref: newFlatString(code.names[insns[pc+1]].name)}, code.strict)
		if err != nil {
			goto throw
		}
		vm.push(Bool(ok))
		pc += 2
	case opDeleteElem:
		kv := vm.pop()
		ov := vm.pop()
		var ok bool
		ok, err = vm.deleteProp(ov, kv, code.strict)
		if err != nil {
			goto throw
		}
		vm.push(Bool(ok))
		pc++
	case opIn:
		ov := vm.pop()
		kv := vm.pop()
		if ov.kind != KindObject {
			err = rt.typeError("Cannot use 'in' operator to search for '%s' in %s", rt.describeValue(kv), rt.describeValue(ov))
			goto throw
		}
		var k PropertyKey
		k, err = rt.toPropertyKey(kv)
		if err != nil {
			goto throw
		}
		var ok bool
		ok, err = ov.obj().hasProperty(rt, k)
		if err != nil {
			goto throw
		}
		vm.push(Bool(ok))
		pc++
	case opPrivateIn:
		ov := vm.pop()
		pv := vm.pop()
		if ov.kind != KindObject {
			err = rt.typeError("Cannot use 'in' operator to search for a private field in a non-object")
			goto throw
		}
		vm.push(Bool(ov.obj().findPriv(pv.ref.(*privateName)) >= 0))
		pc++
	case opGetSuper:
		var v Value
		kv := vm.pop()
		this := vm.pop()
		v, err = vm.getSuper(f, this, kv)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opGetSuperMethod:
		var v Value
		kv := vm.stack[vm.sp-1]
		this := vm.stack[vm.sp-2]
		v, err = vm.getSuper(f, this, kv)
		if err != nil {
			goto throw
		}
		vm.stack[vm.sp-2] = v
		vm.stack[vm.sp-1] = this
		pc++
	case opPutSuper:
		var v Value
		v = vm.pop()
		kv := vm.pop()
		this := vm.pop()
		if err = vm.putSuper(f, this, kv, v); err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opGetPrivate:
		var v Value
		pv := vm.pop()
		ov := vm.pop()
		v, err = vm.getPrivate(ov, pv.ref.(*privateName))
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opPutPrivate:
		var v Value
		v = vm.pop()
		pv := vm.pop()
		ov := vm.pop()
		if err = vm.putPrivate(ov, pv.ref.(*privateName), v); err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opDefPrivate:
		var v Value
		v = vm.pop()
		pv := vm.pop()
		ov := vm.stack[vm.sp-1]
		if err = vm.defPrivate(ov, pv.ref.(*privateName), v); err != nil {
			goto throw
		}
		pc++
	case opAddPrivMethod:
		fv := vm.pop()
		pv := vm.pop()
		ov := vm.stack[vm.sp-1]
		if err = vm.addPrivMethod(ov, pv.ref.(*privateName), fv.obj(), insns[pc+1]); err != nil {
			goto throw
		}
		pc += 2
	case opNewPrivateName:
		name := code.names[insns[pc+1]].name
		vm.push(Value{kind: kindInternal, ref: &privateName{desc: name}})
		pc += 2

	case opNewObject:
		// literals and closures allocate in straight-line code with no
		// back edge or call to poll at: stop here once the entry is
		// interrupted (e.g. by the memory limit hit in a long literal)
		if rt.interruptFlag.Load() != 0 {
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		rt.alloc(allocObject)
		o := newObjectSlots(rt.emptyShape, rt.objectProto, int(insns[pc+1]))
		vm.push(Value{kind: KindObject, ref: o})
		pc += 2
	case opNewArray:
		if rt.interruptFlag.Load() != 0 {
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		n := int(insns[pc+1])
		rt.alloc(allocObject + 32*n)
		vm.push(rt.newArray(n).Value())
		pc += 2
	case opArrayLit:
		if rt.interruptFlag.Load() != 0 {
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		n := int(insns[pc+1])
		a := rt.newArrayLit(vm.stack[vm.sp-n : vm.sp])
		clear(vm.stack[vm.sp-n : vm.sp])
		vm.sp -= n - 1
		vm.stack[vm.sp-1] = a.Value()
		pc += 2
	case opArrayPush:
		var v Value
		v = vm.pop()
		a := vm.stack[vm.sp-1].ref.(*Object)
		a.elems = append(a.elems, v)
		a.alen++
		pc++
	case opArrayHole:
		a := vm.stack[vm.sp-1].ref.(*Object)
		a.elems = append(a.elems, empty)
		a.alen++
		pc++
	case opArraySpread:
		var v Value
		v = vm.pop()
		a := vm.stack[vm.sp-1].ref.(*Object)
		if err = vm.spreadInto(a, v, code, pc); err != nil {
			goto throw
		}
		pc++
	case opDefineField:
		var v Value
		v = vm.pop()
		kv := vm.pop()
		o := vm.stack[vm.sp-1].ref.(*Object)
		var k PropertyKey
		k, err = rt.toPropertyKey(kv)
		if err != nil {
			goto throw
		}
		if err = rt.createDataPropertyOrThrow(o, k, v); err != nil {
			goto throw
		}
		pc++
	case opDefineFieldName:
		var v Value
		v = vm.pop()
		o := vm.stack[vm.sp-1].ref.(*Object)
		ic := &code.ics[insns[pc+2]]
		if o.shape == ic.shape && ic.hshape != nil && o.ex == nil {
			// cached transition of a literal's shape (non-dict, so the
			// key is known to be absent and the result is the same)
			o.shape = ic.hshape
			o.slots = append(o.slots, v)
			pc += 3
			goto out
		}
		k := code.names[insns[pc+1]]
		if o.ex == nil && (k.sym != nil || !maybeIndex(k.name)) && o.shape.lookup(k) < 0 && o.extensible() && !(o.class == classArray && k.name == "length") {
			before := o.shape
			o.addSlot(k, pDefault, v)
			if !before.dict && !o.shape.dict {
				ic.shape, ic.hshape = before, o.shape
			}
		} else if err = rt.createDataPropertyOrThrow(o, k, v); err != nil {
			goto throw
		}
		pc += 3
	case opDefineMethod:
		fv := vm.pop()
		kv := vm.pop()
		o := vm.stack[vm.sp-1].ref.(*Object)
		if err = vm.defineMethod(o, kv, fv.obj(), insns[pc+1], insns[pc+2]); err != nil {
			goto throw
		}
		pc += 3
	case opCopyData:
		var v Value
		v = vm.pop()
		o := vm.stack[vm.sp-1].ref.(*Object)
		if err = rt.copyDataProperties(o, v, nil); err != nil {
			goto throw
		}
		pc++
	case opCopyDataExcl:
		n := int(insns[pc+1])
		excl := make([]PropertyKey, n)
		for i := n - 1; i >= 0; i-- {
			excl[i], err = rt.toPropertyKey(vm.pop())
			if err != nil {
				goto throw
			}
		}
		src := vm.pop()
		o := rt.NewObject()
		if err = rt.copyDataProperties(o, src, excl); err != nil {
			goto throw
		}
		vm.push(o.Value())
		pc += 2
	case opSetProtoLit:
		var v Value
		v = vm.pop()
		o := vm.stack[vm.sp-1].ref.(*Object)
		if v.kind == KindObject {
			o.proto = v.obj()
		} else if v.kind == KindNull {
			o.proto = nil
		}
		pc++
	case opToPropertyKeyObj:
		if ov := vm.stack[vm.sp-2]; ov.IsNullish() {
			err = rt.typeError("Cannot read properties of %s", rt.describeValue(ov))
			goto throw
		}
		fallthrough
	case opToPropertyKey:
		kv := vm.stack[vm.sp-1]
		// numbers stay numbers: their conversion has no side effects
		// and the element ops have fast paths for them
		if kv.kind != KindString && kv.kind != KindSymbol && kv.kind != KindNumber {
			var k PropertyKey
			k, err = rt.toPropertyKey(kv)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = k.toValue()
		}
		pc++
	case opRegExp:
		var v Value
		v, err = rt.regexpFromSite(code.regexps[insns[pc+1]])
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opTemplateObj:
		vm.push(rt.templateObject(code.templates[insns[pc+1]]).Value())
		pc += 2

	case opClosure:
		if rt.interruptFlag.Load() != 0 {
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		vm.push(rt.makeClosure(code.funcs[insns[pc+1]], f.env, f.fn).Value())
		pc += 2
	case opClass:
		if err = vm.createClass(f, code.funcs[insns[pc+1]], insns[pc+2]); err != nil {
			goto throw
		}
		pc += 3
	case opSetHome:
		h := vm.pop()
		fo := vm.stack[vm.sp-1].ref.(*Object)
		fo.fn.home = h.obj()
		pc++
	case opSetFuncName:
		fo := vm.stack[vm.sp-1].ref.(*Object)
		kv := vm.stack[vm.sp-2]
		var k PropertyKey
		k, err = rt.toPropertyKey(kv)
		if err != nil {
			goto throw
		}
		rt.setFunctionName(fo, k, "")
		pc++
	case opSetClassFields:
		fv := vm.pop()
		proto := vm.stack[vm.sp-1].ref.(*Object)
		ctor := vm.stack[vm.sp-2].ref.(*Object)
		fv.obj().fn.home = proto
		ctor.fn.fields = fv.obj()
		pc++
	case opCallInit:
		this := vm.pop()
		fv := vm.pop()
		fo := fv.obj()
		if fo.fn.home == nil && this.kind == KindObject {
			fo.fn.home = this.obj()
		}
		if _, err = rt.call(fo, this, nil); err != nil {
			goto throw
		}
		pc++

	case opCall:
		var v Value
		argc := int(insns[pc+1])
		fnIdx := vm.sp - argc - 2
		fv := vm.stack[fnIdx]
		if fv.kind == KindObject {
			fo := fv.ref.(*Object)
			if fd := fo.fn; fd != nil && fd.plain && fd.kind == fkClosure {
				// inline JS-to-JS call
				if rt.callDepth >= rt.maxCallDepth {
					err = rt.stackOverflowIn(fo, vm.stack[fnIdx+1], false)
					goto throw
				}
				if rt.interruptFlag.Load() != 0 {
					if err = rt.checkInterrupt(); err != nil {
						goto throw
					}
				}
				rt.callDepth++
				f.pc = pc + 2
				nf := vm.newFrame()
				this := vm.stack[fnIdx+1]
				if err = vm.setupFrame(nf, fo, fd.code, fnIdx+2, argc, this, Undefined); err != nil {
					rt.callDepth--
					vm.freeFrame(nf)
					goto throw
				}
				nf.ret = fnIdx
				nf.entry = false
				nf.construct = false
				vm.frames = append(vm.frames, nf)
				f = nf
				code = f.code
				insns = code.code
				pc = 0
				goto out
			}
		}
		if fv.kind != KindObject || !fv.obj().isCallable() {
			err = vm.notCallable(code, pc, fv)
			goto throw
		}
		f.pc = pc
		v, err = rt.call(fv.obj(), vm.stack[fnIdx+1], vm.stack[fnIdx+2:vm.sp])
		if err != nil {
			goto throw
		}
		for i := fnIdx + 1; i < vm.sp; i++ {
			vm.stack[i] = Value{}
		}
		vm.sp = fnIdx + 1
		vm.stack[fnIdx] = v
		pc += 2
	case opCallSpread:
		var v Value
		av := vm.pop()
		this := vm.pop()
		fv := vm.pop()
		if !fv.IsCallable() {
			err = vm.notCallable(code, pc, fv)
			goto throw
		}
		v, err = rt.call(fv.obj(), this, av.obj().elems)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opCallEval:
		var v Value
		argc := int(insns[pc+1])
		fnIdx := vm.sp - argc - 2
		fv := vm.stack[fnIdx]
		args := append([]Value(nil), vm.stack[fnIdx+2:vm.sp]...)
		this := vm.stack[fnIdx+1]
		for i := fnIdx; i < vm.sp; i++ {
			vm.stack[i] = Value{}
		}
		vm.sp = fnIdx
		if fv.kind == KindObject && fv.obj() == rt.evalFn {
			v, err = vm.directEval(f, args, !code.simpleParams && int32(pc) < code.paramsEnd)
		} else if !fv.IsCallable() {
			err = vm.notCallable(code, pc, fv)
		} else {
			v, err = rt.call(fv.obj(), this, args)
		}
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opNew:
		var v Value
		argc := int(insns[pc+1])
		fnIdx := vm.sp - argc - 1
		fv := vm.stack[fnIdx]
		if fv.kind == KindObject {
			fo := fv.ref.(*Object)
			if fd := fo.fn; fd != nil && fd.kind == fkClosure && fo.flags&ofConstructor != 0 && fd.fields == nil && !fd.code.isDerived {
				// inline [[Construct]] of an ordinary or base-class constructor
				if pv, ok := rt.ctorPrototype(fo); ok {
					if rt.callDepth >= rt.maxCallDepth {
						err = rt.stackOverflowIn(fo, Undefined, true)
						goto throw
					}
					if rt.interruptFlag.Load() != 0 {
						if err = rt.checkInterrupt(); err != nil {
							goto throw
						}
					}
					proto := rt.objectProto
					if pv.kind == KindObject {
						proto = pv.ref.(*Object)
					}
					rt.alloc(allocObject)
					this := newObjectSlots(rt.emptyShape, proto, int(fd.instSlots))
					rt.callDepth++
					f.pc = pc + 2
					nf := vm.newFrame()
					if err = vm.setupFrame(nf, fo, fd.code, fnIdx+1, argc, Value{kind: KindObject, ref: this}, fv); err != nil {
						rt.callDepth--
						vm.freeFrame(nf)
						goto throw
					}
					nf.ret = fnIdx
					nf.entry = false
					nf.construct = true
					vm.frames = append(vm.frames, nf)
					f = nf
					code = f.code
					insns = code.code
					pc = 0
					goto out
				}
			}
		}
		if fv.kind != KindObject || !fv.obj().isConstructor() {
			err = vm.notConstructor(code, pc, fv)
			goto throw
		}
		v, err = rt.construct(fv.obj(), vm.stack[fnIdx+1:vm.sp], nil)
		if err != nil {
			goto throw
		}
		for i := fnIdx + 1; i < vm.sp; i++ {
			vm.stack[i] = Value{}
		}
		vm.sp = fnIdx + 1
		vm.stack[fnIdx] = v
		pc += 2
	case opNewSpread:
		var v Value
		av := vm.pop()
		fv := vm.pop()
		if fv.kind != KindObject || !fv.obj().isConstructor() {
			err = vm.notConstructor(code, pc, fv)
			goto throw
		}
		v, err = rt.construct(fv.obj(), av.obj().elems, nil)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opSuperCall:
		var v Value
		argc := int(insns[pc+1])
		ntIdx := vm.sp - argc - 1
		args := append([]Value(nil), vm.stack[ntIdx+1:vm.sp]...)
		nt := vm.stack[ntIdx]
		for i := ntIdx; i < vm.sp; i++ {
			vm.stack[i] = Value{}
		}
		vm.sp = ntIdx
		v, err = vm.superCall(f, nt, args)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opSuperCallSpread:
		var v Value
		av := vm.pop()
		nt := vm.pop()
		v, err = vm.superCall(f, nt, av.obj().elems)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opSuperCallFwd:
		var v Value
		nt := vm.pop()
		args := append([]Value(nil), vm.stack[f.base:f.base+f.argc]...)
		v, err = vm.superCall(f, nt, args)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opInitFields:
		ov := vm.stack[vm.sp-1]
		if af := activeFunc(f); af != nil && af.fn != nil && af.fn.fields != nil {
			if _, err = rt.call(af.fn.fields, ov, nil); err != nil {
				goto throw
			}
		}
		pc++
	case opThrowSuperTwice:
		tv := vm.pop()
		if tv.kind != kindEmpty {
			err = rt.referenceError("Super constructor may only be called once")
			goto throw
		}
		pc++

	case opReturn, opReturnDerived:
		var v Value
		if op == opReturnDerived {
			tv := vm.pop()
			v = vm.pop()
			if v.kind != KindObject {
				if v.kind != KindUndefined {
					err = rt.typeError("Derived constructors may only return object or undefined")
					goto throw
				}
				if tv.kind == kindEmpty {
					err = rt.referenceError("Must call super constructor in derived class before accessing 'this' or returning from derived constructor")
					goto throw
				}
				v = tv
			}
		} else {
			v = vm.pop()
			if f.construct && f.this.kind == KindObject && f.fn != nil && f.fn.fn != nil {
				// slack tracking: presize the slots of the next instances
				if n := len(f.this.ref.(*Object).slots); n > int(f.fn.fn.instSlots) && n <= 64 {
					f.fn.fn.instSlots = uint8(n)
				}
			}
			if f.construct && v.kind != KindObject {
				if code.isDerived {
					if v.kind != KindUndefined {
						err = rt.typeError("Derived constructors may only return object or undefined")
						goto throw
					}
				}
				v = f.this
			}
		}
		vm.handlers = vm.handlers[:f.hbase]
		rt.callDepth--
		if f.entry {
			for i := f.base; i < vm.sp; i++ {
				vm.stack[i] = Value{}
			}
			vm.sp = f.base
			vm.frames = vm.frames[:len(vm.frames)-1]
			if f.gen != nil {
				f.gen.state = genCompleted
			}
			vm.freeFrame(f)
			return v, true, nil
		}
		ret := f.ret
		for i := ret; i < vm.sp; i++ {
			vm.stack[i] = Value{}
		}
		vm.frames = vm.frames[:len(vm.frames)-1]
		vm.freeFrame(f)
		f = vm.frames[len(vm.frames)-1]
		code = f.code
		insns = code.code
		pc = f.pc
		vm.stack[ret] = v
		vm.sp = ret + 1
	case opGetImport:
		var v Value
		cell := &code.module.imports[insns[pc+1]]
		v = cell.get()
		if v.kind == kindEmpty {
			err = vm.tdzError(code.names[insns[pc+2]].name)
			goto throw
		}
		vm.push(v)
		pc += 3
	case opImportCall:
		opts := vm.pop()
		vm.stack[vm.sp-1] = rt.dynamicImport(code, vm.stack[vm.sp-1], opts)
		pc++
	case opImportMeta:
		vm.push(rt.importMeta(code))
		pc++
	case opThis:
		if f.this.kind == kindEmpty {
			err = rt.referenceError("Must call super constructor in derived class before accessing 'this' or returning from derived constructor")
			goto throw
		}
		vm.push(f.this)
		pc++
	case opNewTarget:
		vm.push(f.newTarget)
		pc++
	case opCallee:
		vm.push(f.fn.Value())
		pc++
	case opArguments:
		vm.push(vm.createArguments(f).Value())
		pc++
	case opRestArgs:
		from := int(insns[pc+1])
		var elems []Value
		if f.argc > from {
			elems = append([]Value(nil), vm.stack[f.base+from:f.base+f.argc]...)
		}
		vm.push(rt.newArrayFromSlice(elems).Value())
		pc += 2
	case opArgc:
		vm.push(Int(f.argc))
		pc++

	case opAdd:
		var v Value
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		if a.kind == KindNumber && b.kind == KindNumber {
			vm.stack[vm.sp-2] = Value{kind: KindNumber, num: a.num + b.num}
		} else if a.kind == KindString && b.kind == KindString {
			as, bs := a.ref.(*jsString), b.ref.(*jsString)
			if as.n+bs.n > MaxStringLength {
				err = rt.rangeError("Invalid string length")
				goto throw
			}
			if as.nb+bs.nb <= 48 {
				rt.alloc(48)
			} else {
				rt.alloc(allocRope)
			}
			vm.stack[vm.sp-2] = Value{kind: KindString, ref: concatStrings(as, bs)}
		} else {
			v, err = rt.addSlow(a, b)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-2] = v
		}
		vm.sp--
		vm.stack[vm.sp] = Value{}
		pc++
	case opSub:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			vm.stack[vm.sp-2] = Value{kind: KindNumber, num: a.num - b.num}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opMul:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			vm.stack[vm.sp-2] = Value{kind: KindNumber, num: a.num * b.num}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opDiv:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			vm.stack[vm.sp-2] = Value{kind: KindNumber, num: a.num / b.num}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opBitAnd:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			x, y := a.num, b.num
			if x >= -2147483648 && x <= 2147483647 && y >= -2147483648 && y <= 2147483647 {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(int32(x) & int32(y))}
			} else {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(toInt32(x) & toInt32(y))}
			}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opBitOr:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			x, y := a.num, b.num
			if x >= -2147483648 && x <= 2147483647 && y >= -2147483648 && y <= 2147483647 {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(int32(x) | int32(y))}
			} else {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(toInt32(x) | toInt32(y))}
			}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opBitXor:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			x, y := a.num, b.num
			if x >= -2147483648 && x <= 2147483647 && y >= -2147483648 && y <= 2147483647 {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(int32(x) ^ int32(y))}
			} else {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(toInt32(x) ^ toInt32(y))}
			}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opShl:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			x, y := a.num, b.num
			if x >= -2147483648 && x <= 2147483647 && y >= -2147483648 && y <= 2147483647 {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(int32(x) << (uint32(int32(y)) & 31))}
			} else {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(toInt32(x) << (toUint32(y) & 31))}
			}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opSar:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			x, y := a.num, b.num
			if x >= -2147483648 && x <= 2147483647 && y >= -2147483648 && y <= 2147483647 {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(int32(x) >> (uint32(int32(y)) & 31))}
			} else {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(toInt32(x) >> (toUint32(y) & 31))}
			}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opShr:
		if a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]; a.kind == KindNumber && b.kind == KindNumber {
			x, y := a.num, b.num
			if x >= -2147483648 && x <= 2147483647 && y >= -2147483648 && y <= 2147483647 {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(uint32(int32(x)) >> (uint32(int32(y)) & 31))}
			} else {
				vm.stack[vm.sp-2] = Value{kind: KindNumber, num: float64(toUint32(x) >> (toUint32(y) & 31))}
			}
			vm.sp--
			pc++
			goto out
		}
		if err = vm.arithSlow(op); err != nil {
			goto throw
		}
		pc++
	case opMod, opExp:
		var v Value
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		if a.kind == KindNumber && b.kind == KindNumber {
			vm.stack[vm.sp-2] = Value{kind: KindNumber, num: numBinop(op, a.num, b.num)}
		} else {
			v, err = rt.arith(op, a, b)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-2] = v
		}
		vm.sp--
		pc++
	case opNeg:
		var v Value
		a := vm.stack[vm.sp-1]
		if a.kind == KindNumber {
			vm.stack[vm.sp-1] = Value{kind: KindNumber, num: -a.num}
		} else {
			v, err = rt.unaryArith(op, a)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = v
		}
		pc++
	case opPos:
		a := vm.stack[vm.sp-1]
		if a.kind != KindNumber {
			var n float64
			n, err = rt.ToNumber(a)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = Number(n)
		}
		pc++
	case opBitNot:
		var v Value
		a := vm.stack[vm.sp-1]
		if a.kind == KindNumber {
			vm.stack[vm.sp-1] = Value{kind: KindNumber, num: float64(^toInt32(a.num))}
		} else {
			v, err = rt.unaryArith(op, a)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = v
		}
		pc++
	case opNot:
		vm.stack[vm.sp-1] = Bool(!toBoolean(vm.stack[vm.sp-1]))
		pc++
	case opInc, opDec:
		var v Value
		a := vm.stack[vm.sp-1]
		if a.kind == KindNumber {
			if op == opInc {
				vm.stack[vm.sp-1] = Value{kind: KindNumber, num: a.num + 1}
			} else {
				vm.stack[vm.sp-1] = Value{kind: KindNumber, num: a.num - 1}
			}
		} else {
			v, err = rt.unaryArith(op, a)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = v
		}
		pc++
	case opToNumeric:
		var v Value
		a := vm.stack[vm.sp-1]
		if a.kind != KindNumber {
			v, err = rt.toNumeric(a)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = v
		}
		pc++
	case opSeq, opSne:
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		var eq bool
		if a.kind == KindNumber && b.kind == KindNumber {
			eq = a.num == b.num
		} else {
			eq = strictEquals(a, b)
		}
		if op == opSne {
			eq = !eq
		}
		vm.sp--
		vm.stack[vm.sp-1] = Bool(eq)
		pc++
	case opEq, opNe:
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		var eq bool
		if a.kind == KindNumber && b.kind == KindNumber {
			eq = a.num == b.num
		} else {
			eq, err = rt.looseEquals(a, b)
			if err != nil {
				goto throw
			}
		}
		if op == opNe {
			eq = !eq
		}
		vm.sp--
		vm.stack[vm.sp-1] = Bool(eq)
		pc++
	case opLt, opGt, opLe, opGe:
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		var r bool
		if a.kind == KindNumber && b.kind == KindNumber {
			switch op {
			case opLt:
				r = a.num < b.num
			case opGt:
				r = a.num > b.num
			case opLe:
				r = a.num <= b.num
			default:
				r = a.num >= b.num
			}
		} else {
			r, err = rt.compare(op, a, b)
			if err != nil {
				goto throw
			}
		}
		vm.sp--
		vm.stack[vm.sp-1] = Bool(r)
		pc++
	case opInstanceOf:
		b := vm.pop()
		a := vm.stack[vm.sp-1]
		var r bool
		r, err = rt.instanceOf(a, b)
		if err != nil {
			goto throw
		}
		vm.stack[vm.sp-1] = Bool(r)
		pc++
	case opTypeof:
		vm.stack[vm.sp-1] = strVal(typeOf(vm.stack[vm.sp-1]))
		pc++
	case opToString:
		a := vm.stack[vm.sp-1]
		if a.kind != KindString {
			var s *jsString
			s, err = rt.toString(a)
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = strVal(s)
		}
		pc++
	case opVoid:
		vm.stack[vm.sp-1] = Value{}
		pc++

	case opJump:
		t := int(insns[pc+1])
		if t <= pc && rt.interruptFlag.Load() != 0 {
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		pc = t
	case opJumpIfFalse:
		vm.sp--
		c := vm.stack[vm.sp]
		var truthy bool
		if c.kind == KindBool {
			truthy = c.num != 0
		} else {
			truthy = toBoolean(c)
		}
		if !truthy {
			t := int(insns[pc+1])
			if t <= pc && rt.interruptFlag.Load() != 0 {
				if err = rt.checkInterrupt(); err != nil {
					goto throw
				}
			}
			pc = t
		} else {
			pc += 2
		}
	case opJumpIfTrue:
		vm.sp--
		c := vm.stack[vm.sp]
		var truthy bool
		if c.kind == KindBool {
			truthy = c.num != 0
		} else {
			truthy = toBoolean(c)
		}
		if truthy {
			t := int(insns[pc+1])
			if t <= pc && rt.interruptFlag.Load() != 0 {
				if err = rt.checkInterrupt(); err != nil {
					goto throw
				}
			}
			pc = t
		} else {
			pc += 2
		}
	case opJumpIfFalseKeep:
		if !toBoolean(vm.stack[vm.sp-1]) {
			pc = int(insns[pc+1])
		} else {
			vm.sp--
			pc += 2
		}
	case opJumpIfTrueKeep:
		if toBoolean(vm.stack[vm.sp-1]) {
			pc = int(insns[pc+1])
		} else {
			vm.sp--
			pc += 2
		}
	case opJumpIfNotNullishKeep:
		if !vm.stack[vm.sp-1].IsNullish() {
			pc = int(insns[pc+1])
		} else {
			vm.sp--
			pc += 2
		}
	case opJumpIfNullish:
		if vm.stack[vm.sp-1].IsNullish() {
			vm.stack[vm.sp-1] = Value{}
			pc = int(insns[pc+1])
		} else {
			pc += 2
		}
	case opJumpIfNullishCall:
		if vm.stack[vm.sp-2].IsNullish() {
			vm.sp--
			vm.stack[vm.sp-1] = Value{}
			pc = int(insns[pc+1])
		} else {
			pc += 2
		}
	case opJumpIfNotUndef:
		if vm.stack[vm.sp-1].kind != KindUndefined {
			pc = int(insns[pc+1])
		} else {
			vm.sp--
			pc += 2
		}
	case opJumpIfEqInt:
		lv := vm.stack[f.lb+int(insns[pc+1])]
		if lv.kind == KindNumber && lv.num == float64(insns[pc+2]) {
			pc = int(insns[pc+3])
		} else {
			pc += 4
		}
	case opCaseJump:
		vm.sp--
		v := vm.stack[vm.sp]
		vm.stack[vm.sp] = Value{}
		if strictEquals(v, vm.stack[f.lb+int(insns[pc+1])]) {
			t := int(insns[pc+2])
			if t <= pc && rt.interruptFlag.Load() != 0 {
				if err = rt.checkInterrupt(); err != nil {
					goto throw
				}
			}
			pc = t
		} else {
			pc += 3
		}

	case opThrow:
		var v Value
		v = vm.pop()
		err = rt.makeException(v)
		goto throw
	case opTryEnter:
		vm.handlers = append(vm.handlers, handler{pc: int(insns[pc+1]), sp: vm.sp, env: f.env})
		pc += 2
	case opTryExit:
		vm.handlers = vm.handlers[:len(vm.handlers)-1]
		pc++
	case opThrowRef:
		err = rt.referenceError("%s", code.names[insns[pc+1]].name)
		goto throw
	case opThrowConst:
		err = rt.typeError("Assignment to constant variable.")
		goto throw
	case opThrowTypeError:
		err = rt.typeError("%s", code.names[insns[pc+1]].name)
		goto throw
	case opCheckCoercible:
		if a := vm.stack[vm.sp-1]; a.IsNullish() {
			err = vm.notCoercibleAt(code, pc, a)
			goto throw
		}
		pc++

	case opGetIterator, opGetAsyncIterator:
		ov := vm.pop()
		var it, next Value
		it, next, err = vm.getIteratorAt(ov, op == opGetAsyncIterator, code, pc)
		if err != nil {
			goto throw
		}
		vm.push(it)
		vm.push(next)
		pc++
	case opGetIteratorV:
		if ov := vm.stack[vm.sp-1]; ov.kind == KindObject && rt.isPlainArray(ov.obj()) {
			// virtual array iterator: the array stays in slot r
			vm.stack[vm.sp] = Value{kind: kindInternal, ref: virtIterTag}
			vm.sp++
			pc++
			break
		}
		op = opGetIterator
		goto redispatch
	case opIterStep:
		var v Value
		r := f.lb + int(insns[pc+1])
		var done bool
		v, done, err = vm.iterStep(r)
		if err != nil {
			goto throw
		}
		if done {
			pc = int(insns[pc+2])
			if rt.interruptFlag.Load() != 0 {
				if err = rt.checkInterrupt(); err != nil {
					goto throw
				}
			}
		} else {
			vm.push(v)
			pc += 3
		}
	case opIterClose, opIterCloseQuiet:
		r := f.lb + int(insns[pc+1])
		e2 := vm.iterClose(r)
		if e2 != nil && (op == opIterClose || !isCatchable(e2)) {
			err = e2
			goto throw
		}
		pc += 2
	case opAsyncIterClose, opAsyncIterCloseQuiet:
		r := f.lb + int(insns[pc+1])
		res, ok, e2 := vm.asyncIterReturn(r)
		if e2 != nil {
			if op == opAsyncIterClose || !isCatchable(e2) {
				err = e2
				goto throw
			}
			ok = false
		}
		if ok {
			vm.push(res)
			pc += 3
		} else {
			pc = int(insns[pc+2])
		}
	case opAsyncIterCheck:
		if res := vm.pop(); res.kind != KindObject {
			err = rt.typeError("Iterator result %s is not an object", rt.describeValue(res))
			goto throw
		}
		pc++
	case opResumeAwaitQuiet:
		vm.sp -= 2
		vm.stack[vm.sp] = Value{}
		vm.stack[vm.sp+1] = Value{}
		pc++
	case opIterCallNext:
		var v Value
		r := f.lb + int(insns[pc+1])
		v, err = rt.callValue(vm.stack[r+1], vm.stack[r], nil)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opIterResult:
		var v Value
		res := vm.stack[vm.sp-1]
		if res.kind != KindObject {
			err = rt.typeError("Iterator result %s is not an object", rt.describeValue(res))
			goto throw
		}
		var dv Value
		dv, err = res.obj().getV(rt, wkey("done"))
		if err != nil {
			goto throw
		}
		if toBoolean(dv) {
			vm.sp--
			pc = int(insns[pc+1])
		} else {
			v, err = res.obj().getV(rt, wkey("value"))
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = v
			pc += 2
		}
	case opDestructStep:
		var v Value
		r := f.lb + int(insns[pc+1])
		v, err = vm.destructStep(r)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opDestructRest:
		var v Value
		r := f.lb + int(insns[pc+1])
		v, err = vm.destructRest(r)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc += 2
	case opDestructClose:
		r := f.lb + int(insns[pc+1])
		if !toBoolean(vm.stack[r+2]) {
			if err = vm.iterClose(r); err != nil {
				goto throw
			}
		}
		pc += 2
	case opForInStart:
		var v Value
		ov := vm.pop()
		v, err = vm.forInStart(ov)
		if err != nil {
			goto throw
		}
		vm.push(v)
		pc++
	case opForInNext:
		var v Value
		r := f.lb + int(insns[pc+1])
		var done bool
		v, done, err = vm.forInNext(vm.stack[r])
		if err != nil {
			goto throw
		}
		if done {
			pc = int(insns[pc+2])
		} else {
			vm.push(v)
			pc += 3
			if rt.interruptFlag.Load() != 0 {
				if err = rt.checkInterrupt(); err != nil {
					goto throw
				}
			}
		}

	case opInitialYield, opYield, opYieldRaw, opAwait:
		var v Value
		if op == opInitialYield {
			v = Undefined
		} else {
			v = vm.pop()
		}
		f.pc = pc + 1
		vm.suspend(f, op)
		return v, true, nil
	case opResumeGen:
		mode := vm.pop()
		switch int(mode.num) {
		case resumeNext:
			pc = int(insns[pc+1])
		case resumeThrow:
			err = rt.makeException(vm.pop())
			goto throw
		default:
			pc += 2
		}
	case opResumeAwait:
		mode := vm.pop()
		if int(mode.num) == resumeThrow {
			err = rt.makeException(vm.pop())
			goto throw
		}
		pc++
	case opDelegateCall:
		var v Value
		r := f.lb + int(insns[pc+1])
		recv := vm.stack[vm.sp-1]
		v, err = vm.delegateCall(r, recv, f)
		if err != nil {
			goto throw
		}
		vm.stack[vm.sp-1] = v
		pc += 3
	case opDelegateCheck:
		var v Value
		res := vm.stack[vm.sp-1]
		if res.kind != KindObject {
			err = rt.typeError("Iterator result %s is not an object", rt.describeValue(res))
			goto throw
		}
		var dv Value
		dv, err = res.obj().getV(rt, wkey("done"))
		if err != nil {
			goto throw
		}
		if toBoolean(dv) {
			v, err = res.obj().getV(rt, wkey("value"))
			if err != nil {
				goto throw
			}
			vm.stack[vm.sp-1] = v
			pc = int(insns[pc+2])
		} else {
			pc += 3
		}
	case opCheckThisInit:
		if vm.stack[vm.sp-1].kind == kindEmpty {
			err = rt.referenceError("Must call super constructor in derived class before accessing 'this' or returning from derived constructor")
			goto throw
		}
		pc++
	// ---- superinstructions (see opFThisGetProp); on a slow path they
	// re-dispatch their first instruction ----
	case opFThisGetProp:
		if t := f.this; t.kind == KindObject {
			if v, ok := icGet(t.ref.(*Object), &code.ics[insns[pc+3]]); ok {
				vm.stack[vm.sp] = v
				vm.sp++
				pc += 4
				goto out
			}
		}
		op = opThis
		goto redispatch
	case opFEnvJumpTK, opFEnvBitXor:
		op = opGetEnv
		goto redispatch
	case opFEnvChkBitXor:
		op = opGetEnvChk
		goto redispatch
	case opFArgGetProp, opFLocalGetProp:
		var a Value
		if op == opFArgGetProp {
			a = vm.stack[f.base+int(insns[pc+1])]
		} else {
			a = vm.stack[f.lb+int(insns[pc+1])]
		}
		if a.kind == KindObject {
			o := a.ref.(*Object)
			if v, ok := icGet(o, &code.ics[insns[pc+4]]); ok {
				vm.stack[vm.sp] = v
				vm.sp++
				pc += 5
				goto out
			}
			if o.class == classArray && o.ex == nil {
				if k := code.names[insns[pc+3]]; k.name == "length" && k.sym == nil {
					vm.stack[vm.sp] = Value{kind: KindNumber, num: float64(o.alen)}
					vm.sp++
					pc += 5
					goto out
				}
			}
		}
		if op == opFArgGetProp {
			op = opGetArg
		} else {
			op = opGetLocal
		}
		goto redispatch
	case opFLocalLocal:
		vm.stack[vm.sp] = vm.stack[f.lb+int(insns[pc+1])]
		vm.stack[vm.sp+1] = vm.stack[f.lb+int(insns[pc+3])]
		vm.sp += 2
		pc += 4
	case opFLocalInt:
		vm.stack[vm.sp] = vm.stack[f.lb+int(insns[pc+1])]
		vm.stack[vm.sp+1] = Value{kind: KindNumber, num: float64(insns[pc+3])}
		vm.sp += 2
		pc += 4
	case opFArgLocal:
		vm.stack[vm.sp] = vm.stack[f.base+int(insns[pc+1])]
		vm.stack[vm.sp+1] = vm.stack[f.lb+int(insns[pc+3])]
		vm.sp += 2
		pc += 4
	case opFLocalArg:
		vm.stack[vm.sp] = vm.stack[f.lb+int(insns[pc+1])]
		vm.stack[vm.sp+1] = vm.stack[f.base+int(insns[pc+3])]
		vm.sp += 2
		pc += 4
	case opFArgArg:
		vm.stack[vm.sp] = vm.stack[f.base+int(insns[pc+1])]
		vm.stack[vm.sp+1] = vm.stack[f.base+int(insns[pc+3])]
		vm.sp += 2
		pc += 4
	case opFArgInt:
		vm.stack[vm.sp] = vm.stack[f.base+int(insns[pc+1])]
		vm.stack[vm.sp+1] = Value{kind: KindNumber, num: float64(insns[pc+3])}
		vm.sp += 2
		pc += 4
	case opFPutLocalGetLocal:
		vm.stack[f.lb+int(insns[pc+1])] = vm.stack[vm.sp-1]
		vm.stack[vm.sp-1] = vm.stack[f.lb+int(insns[pc+3])]
		pc += 4
	case opFPutPropPop:
		if ov := vm.stack[vm.sp-2]; ov.kind == KindObject {
			o := ov.ref.(*Object)
			ic := &code.ics[insns[pc+2]]
			if o.shape == ic.shape && o.shape.version == ic.version && ic.holder == nil && o.ex == nil {
				o.slots[ic.slot] = vm.stack[vm.sp-1]
				vm.stack[vm.sp-1] = Value{}
				vm.stack[vm.sp-2] = Value{}
				vm.sp -= 2
				pc += 4
				goto out
			}
		}
		op = opPutProp
		goto redispatch
	case opFLtJumpF, opFGtJumpF, opFLeJumpF, opFGeJumpF:
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		if a.kind != KindNumber || b.kind != KindNumber {
			op = opLt + (op - opFLtJumpF)
			goto redispatch
		}
		var r bool
		switch op {
		case opFLtJumpF:
			r = a.num < b.num
		case opFGtJumpF:
			r = a.num > b.num
		case opFLeJumpF:
			r = a.num <= b.num
		default:
			r = a.num >= b.num
		}
		vm.sp -= 2
		if r {
			pc += 3
			goto out
		}
		t := int(insns[pc+2])
		if t <= pc+1 && rt.interruptFlag.Load() != 0 {
			pc++ // report at the jump
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		pc = t
	case opFSeqJumpF, opFSneJumpF, opFSeqJumpT, opFSneJumpT:
		a := vm.stack[vm.sp-2]
		b := vm.stack[vm.sp-1]
		var eq bool
		if a.kind == KindNumber && b.kind == KindNumber {
			eq = a.num == b.num
		} else {
			eq = strictEquals(a, b)
		}
		vm.stack[vm.sp-1] = Value{}
		vm.stack[vm.sp-2] = Value{}
		vm.sp -= 2
		// jump when: seq+jumpiffalse: !eq; sne+jumpiffalse: eq;
		// seq+jumpiftrue: eq; sne+jumpiftrue: !eq
		jump := eq == (op == opFSneJumpF || op == opFSeqJumpT)
		if !jump {
			pc += 3
			goto out
		}
		t := int(insns[pc+2])
		if t <= pc+1 && rt.interruptFlag.Load() != 0 {
			pc++
			if err = rt.checkInterrupt(); err != nil {
				goto throw
			}
		}
		pc = t
	case opDeclareEvalFuncB:
		var ok bool
		if ok, err = vm.declareEvalAnnexB(f.env, code.names[insns[pc+1]].name); err != nil {
			goto throw
		}
		vm.push(Bool(ok))
		pc += 2
	case opPutEvalAnnexB:
		if err = vm.putEvalAnnexB(f.env, code.names[insns[pc+1]].name, vm.pop()); err != nil {
			goto throw
		}
		pc += 2
	default:
		err = rt.newError(GenericError, "internal error: bad opcode %d", op)
		goto throw
	}
out:
	f.pc = pc
	return Value{}, false, nil

throw:
	// unwind to the nearest handler within this run invocation
	f.pc = pc
	if isCatchable(err) {
		for {
			if len(vm.handlers) > f.hbase {
				h := vm.handlers[len(vm.handlers)-1]
				vm.handlers = vm.handlers[:len(vm.handlers)-1]
				for i := h.sp; i < vm.sp; i++ {
					vm.stack[i] = Value{}
				}
				vm.sp = h.sp
				f.env = h.env
				vm.push(err.(*Exception).Value)
				pc = h.pc
				err = nil
				break
			}
			rt.callDepth--
			vm.frames = vm.frames[:len(vm.frames)-1]
			if f.entry {
				for i := f.base; i < vm.sp; i++ {
					vm.stack[i] = Value{}
				}
				vm.sp = f.base
				if f.gen != nil {
					f.gen.state = genCompleted
				}
				vm.freeFrame(f)
				return Undefined, true, err
			}
			vm.freeFrame(f)
			f = vm.frames[len(vm.frames)-1]
			code = f.code
			insns = code.code
			pc = f.pc
		}
		if err == nil {
			goto out
		}
	}
	// uncatchable: unwind everything up to and including the entry frame
	for {
		vm.handlers = vm.handlers[:f.hbase]
		rt.callDepth--
		vm.frames = vm.frames[:len(vm.frames)-1]
		entry := f.entry
		if entry {
			vm.sp = f.base
			if f.gen != nil {
				f.gen.state = genCompleted
			}
		}
		vm.freeFrame(f)
		if entry {
			return Undefined, true, err
		}
		f = vm.frames[len(vm.frames)-1]
	}
}

// Out-of-line completions of fast-layer instructions whose fast path
// missed (run1 calls them with vm.sp and f.pc current instead of going
// through runSlow's second dispatch). Each completes the instruction at
// f.pc on the VM state (advancing f.pc, or pushing a frame) and returns
// nil, or returns the instruction's exception with f.pc, the frames and
// the stack as they were. runSlow has the same cases (for redispatch and
// the less common paths): keep them in step.

// slowGetProp completes opGetProp/opGetMethod after an inline-cache miss.
func (vm *vm) slowGetProp(f *frame, method bool) error {
	code, pc := f.code, f.pc
	insns := code.code
	ov := vm.stack[vm.sp-1]
	var v Value
	var err error
	if ov.kind == KindObject {
		o := ov.ref.(*Object)
		k := code.names[insns[pc+1]]
		if !method && o.class == classArray && k.name == "length" && k.sym == nil {
			v = Number(float64(o.alen))
		} else {
			v, err = vm.getPropSlow(o, k, &code.ics[insns[pc+2]])
		}
	} else {
		v, err = vm.getPrimitiveProp(ov, code.names[insns[pc+1]], &code.ics[insns[pc+2]])
	}
	if err != nil {
		return err
	}
	vm.stack[vm.sp-1] = v
	if method {
		vm.stack[vm.sp] = ov
		vm.sp++
	}
	f.pc = pc + 3
	return nil
}

// slowFGetProp completes opFThisGetProp/opFArgGetProp/opFLocalGetProp
// (push a variable, get a property of it) for an object receiver.
func (vm *vm) slowFGetProp(f *frame, o *Object, nameAt int) error {
	code, pc := f.code, f.pc
	insns := code.code
	v, err := vm.getPropSlow(o, code.names[insns[pc+nameAt]], &code.ics[insns[pc+nameAt+1]])
	if err != nil {
		return err
	}
	vm.stack[vm.sp] = v
	vm.sp++
	f.pc = pc + nameAt + 2
	return nil
}

// slowPutProp completes opPutProp (and opFPutPropPop, pop set) after an
// inline-cache miss.
func (vm *vm) slowPutProp(f *frame, pop bool) error {
	code, pc := f.code, f.pc
	insns := code.code
	ov := vm.stack[vm.sp-2]
	v := vm.stack[vm.sp-1]
	k := code.names[insns[pc+1]]
	if ov.kind == KindObject {
		o := ov.ref.(*Object)
		ic := &code.ics[insns[pc+2]]
		if o.shape == ic.shape && o.shape.version == ic.version && ic.holder == nil && o.ex == nil {
			o.slots[ic.slot] = v
		} else if err := vm.putPropSlow(o, k, v, ic, code.strict); err != nil {
			return err
		}
	} else if err := vm.putPrimitiveProp(ov, k, v, code.strict); err != nil {
		return err
	}
	if pop {
		vm.stack[vm.sp-1] = Value{}
		vm.stack[vm.sp-2] = Value{}
		vm.sp -= 2
		f.pc = pc + 4
		return nil
	}
	vm.sp--
	vm.stack[vm.sp-1] = v
	vm.stack[vm.sp] = Value{}
	f.pc = pc + 3
	return nil
}

// slowGetElem completes opGetElem.
func (vm *vm) slowGetElem(f *frame) error {
	ov, kv := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
	var v Value
	if ov.kind == KindObject && kv.kind == KindNumber && ov.ref.(*Object).class == classTypedArray {
		if ta, ok := ov.ref.(*Object).internal.(*typedArray); ok {
			if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < ta.length() {
				v = ta.get(i)
				goto done
			}
		}
	}
	{
		var err error
		v, err = vm.getElem(ov, kv)
		if err != nil {
			return err
		}
	}
done:
	vm.sp--
	vm.stack[vm.sp-1] = v
	vm.stack[vm.sp] = Value{}
	f.pc++
	return nil
}

// slowPutElem completes opPutElem.
func (vm *vm) slowPutElem(f *frame) error {
	rt := vm.rt
	ov, kv, v := vm.stack[vm.sp-3], vm.stack[vm.sp-2], vm.stack[vm.sp-1]
	done := false
	if ov.kind == KindObject && kv.kind == KindNumber {
		o := ov.ref.(*Object)
		if i := int(kv.num); float64(i) == kv.num && i >= 0 && o.class == classTypedArray && (v.kind == KindNumber || v.kind == KindBigInt) {
			// a numeric value of the array's type needs no conversion (no
			// user code): TypedArraySetElement is then a checked store
			if ta, ok := o.internal.(*typedArray); ok && (v.kind == KindBigInt) == ta.isBig() {
				ta.putNumeric(i, v)
				done = true
			}
		} else if float64(i) == kv.num && i >= 0 && o.ex == nil {
			if i < len(o.elems) && o.elems[i].kind != kindEmpty {
				o.elems[i] = v
				done = true
			} else if i == len(o.elems) && o.class == classArray && o.extensible() && o.flags&(ofNoElems|ofLengthRO) == 0 && uint32(i) >= o.alen && i < maxDenseElems && !vm.protoHasIndexed(o) {
				if cap(o.elems) == len(o.elems) {
					if err := rt.chargeMem((len(o.elems) + 4) * 32); err != nil {
						return err
					}
				}
				o.elems = append(o.elems, v)
				o.alen = uint32(i + 1)
				done = true
			}
		}
	}
	if !done {
		if err := vm.putElem(ov, kv, v, f.code.strict); err != nil {
			return err
		}
	}
	vm.sp -= 2
	vm.stack[vm.sp-1] = v
	vm.stack[vm.sp] = Value{}
	vm.stack[vm.sp+1] = Value{}
	f.pc++
	return nil
}

// slowNew completes opNew for a constructor fo (inline [[Construct]] of a
// closure pushes its frame).
func (vm *vm) slowNew(f *frame, fo *Object) error {
	rt := vm.rt
	pc := f.pc
	argc := int(f.code.code[pc+1])
	fnIdx := vm.sp - argc - 1
	if fd := fo.fn; fd != nil && fd.kind == fkClosure && fo.flags&ofConstructor != 0 && fd.fields == nil && !fd.code.isDerived {
		if pv, ok := rt.ctorPrototype(fo); ok {
			proto := rt.objectProto
			if pv.kind == KindObject {
				proto = pv.ref.(*Object)
			}
			rt.alloc(allocObject)
			this := newObjectSlots(rt.emptyShape, proto, int(fd.instSlots))
			rt.callDepth++
			f.pc = pc + 2
			nf := vm.newFrame()
			if err := vm.setupFrame(nf, fo, fd.code, fnIdx+1, argc, Value{kind: KindObject, ref: this}, fo.Value()); err != nil {
				rt.callDepth--
				vm.freeFrame(nf)
				f.pc = pc
				return err
			}
			nf.ret = fnIdx
			nf.entry = false
			nf.construct = true
			vm.frames = append(vm.frames, nf)
			return nil
		}
	}
	v, err := rt.construct(fo, vm.stack[fnIdx+1:vm.sp], nil)
	if err != nil {
		return err
	}
	clear(vm.stack[fnIdx+1 : vm.sp])
	vm.sp = fnIdx + 1
	vm.stack[fnIdx] = v
	f.pc = pc + 2
	return nil
}

// slowAdd completes opAdd for operands that are not both numbers.
func (vm *vm) slowAdd(f *frame) error {
	rt := vm.rt
	a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
	if a.kind == KindString && b.kind == KindString {
		as, bs := a.ref.(*jsString), b.ref.(*jsString)
		if as.n+bs.n > MaxStringLength {
			return rt.rangeError("Invalid string length")
		}
		if as.nb+bs.nb <= 48 {
			rt.alloc(48)
		} else {
			rt.alloc(allocRope)
		}
		vm.stack[vm.sp-2] = Value{kind: KindString, ref: concatStrings(as, bs)}
	} else {
		v, err := rt.addSlow(a, b)
		if err != nil {
			return err
		}
		vm.stack[vm.sp-2] = v
	}
	vm.sp--
	vm.stack[vm.sp] = Value{}
	f.pc++
	return nil
}

// slowReturn completes opReturn of a frame that is not an entry frame
// (pops it; the caller's f.pc is already past its call).
func (vm *vm) slowReturn(f *frame) error {
	rt := vm.rt
	vm.sp--
	v := vm.stack[vm.sp]
	vm.stack[vm.sp] = Value{}
	if f.construct {
		if f.this.kind == KindObject && f.fn != nil && f.fn.fn != nil {
			// slack tracking: presize the slots of the next instances
			if n := len(f.this.ref.(*Object).slots); n > int(f.fn.fn.instSlots) && n <= 64 {
				f.fn.fn.instSlots = uint8(n)
			}
		}
		if v.kind != KindObject {
			if f.code.isDerived && v.kind != KindUndefined {
				return rt.typeError("Derived constructors may only return object or undefined")
			}
			v = f.this
		}
	}
	vm.handlers = vm.handlers[:f.hbase]
	rt.callDepth--
	ret := f.ret
	clear(vm.stack[ret:vm.sp])
	vm.frames = vm.frames[:len(vm.frames)-1]
	vm.freeFrame(f)
	vm.stack[ret] = v
	vm.sp = ret + 1
	return nil
}

func numBinop(op int32, a, b float64) float64 {
	switch op {
	case opSub:
		return a - b
	case opMul:
		return a * b
	case opDiv:
		return a / b
	case opMod:
		return jsMod(a, b)
	case opExp:
		return jsPow(a, b)
	case opBitAnd:
		return float64(toInt32(a) & toInt32(b))
	case opBitOr:
		return float64(toInt32(a) | toInt32(b))
	case opBitXor:
		return float64(toInt32(a) ^ toInt32(b))
	case opShl:
		return float64(toInt32(a) << (toUint32(b) & 31))
	case opSar:
		return float64(toInt32(a) >> (toUint32(b) & 31))
	case opShr:
		return float64(toUint32(a) >> (toUint32(b) & 31))
	}
	return math.NaN()
}

func jsMod(a, b float64) float64 {
	if b == 0 || math.IsInf(a, 0) || a != a || b != b {
		return math.NaN()
	}
	if math.IsInf(b, 0) {
		return a
	}
	if a == 0 {
		return a
	}
	if a >= 0 && b > 0 && a < 1<<53 && b < 1<<53 && a == math.Trunc(a) && b == math.Trunc(b) {
		return float64(int64(a) % int64(b))
	}
	r := math.Mod(a, b)
	if r == 0 && math.Signbit(a) {
		return math.Copysign(0, -1)
	}
	return r
}

// jsPow is Number::exponentiate, with V8's results (see jsmath.Pow).
func jsPow(a, b float64) float64 { return jsmath.Pow(a, b) }

// fastTruthy is toBoolean for the values that need no call (for the
// interpreter's fast layer); ok is false for the others.
func fastTruthy(v Value) (t, ok bool) {
	switch v.kind {
	case KindBool, KindNumber: // a Boolean's num is 0 or 1
		return v.num == v.num && v.num != 0, true
	case KindUndefined, KindNull:
		return false, true
	case KindString:
		return v.ref.(*jsString).n != 0, true
	case KindObject:
		return v.ref.(*Object).flags&ofHTMLDDA == 0, true
	}
	return false, false
}

// fastStrictEquals is strictEquals for the cases that need no call (for
// the interpreter's fast layer); ok is false for the others.
func fastStrictEquals(a, b Value) (eq, ok bool) {
	if a.kind != b.kind {
		return false, true
	}
	switch a.kind {
	case KindNumber, KindBool:
		return a.num == b.num, true
	case KindUndefined, KindNull:
		return true, true
	case KindObject:
		return a.ref.(*Object) == b.ref.(*Object), true
	case KindString:
		if as, bs := a.ref.(*jsString), b.ref.(*jsString); as == bs {
			return true, true
		} else if as.n != bs.n {
			return false, true
		} else if as.left == nil && bs.left == nil {
			// both flat: compare the bytes here (switch statements over
			// string cases compare same-length strings in a row; the
			// first byte settles most of them without a memequal call)
			if a, b := as.s, bs.s; len(a) != len(b) || len(a) > 0 && a[0] != b[0] {
				return false, true
			}
			return as.s == bs.s, true
		}
	}
	return false, false
}

// fastLooseEquals is IsLooselyEqual for the operand pairs that need no
// conversion: equal kinds (strict equality), undefined/null against each
// other, and undefined/null against any other primitive or a plain object
// (false; an [[IsHTMLDDA]] object equals them). ok is false for the pairs
// that convert (number/string, booleans, objects to primitives, bigints).
func fastLooseEquals(a, b Value) (eq, ok bool) {
	if a.kind == b.kind {
		return fastStrictEquals(a, b)
	}
	an, bn := a.IsNullish(), b.IsNullish()
	if !an && !bn {
		return false, false
	}
	if an && bn {
		return true, true
	}
	if !an {
		a, b = b, a
	}
	// a is nullish, b is not
	if b.kind == KindObject {
		return b.ref.(*Object).flags&ofHTMLDDA != 0, true
	}
	return false, true
}

// icGet returns o's property through a get-site inline cache: an own data
// slot, or a data slot of o's direct prototype.
func icGet(o *Object, ic *propIC) (Value, bool) {
	if o.shape == ic.shape && o.shape.version == ic.version && o.ex == nil {
		if ic.holder == nil {
			return o.slots[ic.slot], true
		}
		if h := ic.holder; o.proto == h && h.shape == ic.hshape && h.shape.version == ic.hver {
			return h.slots[ic.slot], true
		}
	}
	return Value{}, false
}

// arithSlow performs a binary numeric operator on the two top stack values
// when they are not both numbers.
func (vm *vm) arithSlow(op int32) error {
	a, b := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
	v, err := vm.rt.arith(op, a, b)
	if err != nil {
		return err
	}
	vm.stack[vm.sp-2] = v
	vm.sp--
	vm.stack[vm.sp] = Value{}
	return nil
}
