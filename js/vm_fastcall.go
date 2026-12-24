package js

import (
	"encoding/binary"
	"math"
)

// Fast natives: builtins that opCall runs without the native call glue
// (Runtime.call, enterCall, the host-forwarding check, the in-native
// memory bookkeeping). funcData.fast names the builtin; markFastNatives
// sets it on this realm's function objects after initialisation, so a
// script that replaces a method (Math.floor = ...) gets an unmarked
// function. Each fast case handles only arguments it can complete
// without calling user code, allocating, or throwing, and otherwise
// leaves the call to the generic path.
//
// Function.prototype.call and .apply of a plain closure push the
// target's frame inline like a direct call, instead of re-entering the
// interpreter through callClosure (a nested run1 per call).
const (
	fastNone uint8 = iota
	fastFnCall
	fastFnApply
	fastCharCodeAt
	fastImul
	fastMapGet
	fastMapHas
	fastFloor
	fastArrayPush
	fastArrayPop
	fastHasOwn
)

// maxFastApplyArgs bounds the argument list fastFnApply and fastBoundCall
// spread onto the stack; longer lists take the generic path.
const maxFastApplyArgs = 256

func (rt *Runtime) markFastNatives() {
	mark := func(o *Object, name string, id uint8) {
		if o == nil {
			return
		}
		if s := o.shape.lookup(wkey(name)); s >= 0 && o.shape.props[s].flags&pAccessor == 0 {
			if v := o.slots[s]; v.kind == KindObject {
				if fd := v.obj().fn; fd != nil && fd.kind == fkNative {
					fd.fast = id
				}
			}
		}
	}
	mark(rt.functionProto, "call", fastFnCall)
	mark(rt.functionProto, "apply", fastFnApply)
	mark(rt.stringProto, "charCodeAt", fastCharCodeAt)
	mark(rt.mapProto, "get", fastMapGet)
	mark(rt.mapProto, "has", fastMapHas)
	mark(rt.arrayProto, "push", fastArrayPush)
	mark(rt.arrayProto, "pop", fastArrayPop)
	mark(rt.objectProto, "hasOwnProperty", fastHasOwn)
	if g := rt.global; g != nil {
		if s := g.shape.lookup(wkey("Math")); s >= 0 && g.shape.props[s].flags&pAccessor == 0 {
			if v := g.slots[s]; v.kind == KindObject {
				m := v.obj()
				mark(m, "imul", fastImul)
				mark(m, "floor", fastFloor)
			}
		}
	}
}

// fastNativeExec runs a leaf fast native (id > fastFnApply) directly on
// (this, args) without touching the VM stack. It reports whether it handled
// the call without calling user code, allocating, or throwing.
func (vm *vm) fastNativeExec(id uint8, this Value, args []Value) (Value, bool) {
	argc := len(args)
	switch id {
	case fastCharCodeAt:
		if this.kind != KindString {
			return Value{}, false
		}
		p := 0.0
		if argc > 0 {
			a := args[0]
			if a.kind != KindNumber {
				return Value{}, false
			}
			if p = a.num; p != p {
				p = 0
			}
		}
		s := this.ref.(*jsString)
		if p = math.Trunc(p); p < 0 || p >= float64(s.n) {
			return valNaN, true
		}
		return Value{kind: KindNumber, num: float64(s.At(int(p)))}, true
	case fastImul:
		if argc < 2 || args[0].kind != KindNumber || args[1].kind != KindNumber {
			return Value{}, false
		}
		return Value{kind: KindNumber, num: float64(toInt32(args[0].num) * toInt32(args[1].num))}, true
	case fastFloor:
		if argc < 1 || args[0].kind != KindNumber {
			return Value{}, false
		}
		return Value{kind: KindNumber, num: math.Floor(args[0].num)}, true
	case fastMapGet, fastMapHas:
		if this.kind != KindObject || argc < 1 {
			return Value{}, false
		}
		o := this.ref.(*Object)
		if o.class != classMap {
			return Value{}, false
		}
		m, ok := o.internal.(*orderedMap)
		if !ok {
			return Value{}, false
		}
		e, ok := m.get(args[0])
		if id == fastMapHas {
			return Bool(ok), true
		}
		if ok {
			return e.val, true
		}
		return Undefined, true
	case fastArrayPush:
		if this.kind != KindObject || argc != 1 {
			return Value{}, false
		}
		o := this.ref.(*Object)
		if !fastArray(o) || len(o.elems) >= cap(o.elems) || len(o.elems)+1 >= maxDenseElems || vm.protoHasIndexed(o) {
			return Value{}, false
		}
		n := len(o.elems)
		o.elems = o.elems[:n+1]
		o.elems[n] = args[0]
		o.alen++
		return Value{kind: KindNumber, num: float64(o.alen)}, true
	case fastArrayPop:
		if this.kind != KindObject {
			return Value{}, false
		}
		o := this.ref.(*Object)
		if !fastArray(o) {
			return Value{}, false
		}
		n := len(o.elems)
		if n == 0 {
			return Undefined, true
		}
		v := o.elems[n-1]
		if v.kind == kindEmpty {
			return Value{}, false
		}
		o.elems[n-1] = Value{}
		o.elems = o.elems[:n-1]
		o.alen--
		return v, true
	case fastHasOwn:
		if this.kind != KindObject || argc < 1 || args[0].kind != KindString {
			return Value{}, false
		}
		o := this.ref.(*Object)
		ks := args[0].ref.(*jsString)
		if o.ex != nil || ks.left != nil || maybeIndex(ks.s) || (o.class == classArray && ks.s == "length") {
			return Value{}, false
		}
		return Bool(o.shape.lookup(PropertyKey{name: ks.s}) >= 0), true
	}
	return Value{}, false
}

// fastCall runs the call at f.pc (opCall with argc arguments, callee at
// vm.stack[fnIdx]) of the fast native id (or bound function when id == 0),
// with vm.sp and f.pc current. It reports whether it completed the
// instruction (result stored, or the target's frame pushed); err is an
// exception thrown by the instruction. When it reports false nothing has
// changed.
func (vm *vm) fastCall(f *frame, id uint8, fnIdx, argc int) (bool, error) {
	rt := vm.rt
	stack := vm.stack
	this := stack[fnIdx+1]
	args := stack[fnIdx+2 : vm.sp]
	if id == fastNone {
		return vm.fastBoundCall(f, stack[fnIdx].ref.(*Object).fn.bound, fnIdx, argc)
	}
	if id > fastFnApply {
		v, ok := vm.fastNativeExec(id, this, args)
		if !ok {
			return false, nil
		}
		clear(stack[fnIdx+1 : vm.sp])
		stack[fnIdx] = v
		vm.sp = fnIdx + 1
		f.pc += 2
		return true, nil
	}
	switch id {
	case fastFnCall, fastFnApply:
		if this.kind != KindObject {
			return false, nil
		}
		fo := this.ref.(*Object)
		fd := fo.fn
		if fd == nil {
			return false, nil
		}
		// Function.prototype.call on a leaf fast native (e.g. charCodeAt.call(s, i),
		// push.call(a, v), pop.call(a), Map.prototype.get.call(m, k)): run directly
		// without shifting the stack or going through rt.call twice.
		if id == fastFnCall && fd.kind == fkNative && fd.fast > fastFnApply {
			recv := Undefined
			var nargs []Value
			if argc > 0 {
				recv = args[0]
				nargs = args[1:]
			}
			v, ok := vm.fastNativeExec(fd.fast, recv, nargs)
			if !ok {
				return false, nil
			}
			clear(stack[fnIdx+1 : vm.sp])
			stack[fnIdx] = v
			vm.sp = fnIdx + 1
			f.pc += 2
			return true, nil
		}
		if !fd.plain || fd.kind != fkClosure || rt.callDepth >= rt.maxCallDepth || rt.interruptFlag.Load() != 0 {
			return false, nil
		}
		if id == fastFnCall {
			// [call, fn, thisArg, a...] -> [fn, thisArg, a...]
			stack[fnIdx] = this
			if argc == 0 {
				stack[fnIdx+1] = Undefined
			} else {
				copy(stack[fnIdx+1:], stack[fnIdx+2:vm.sp])
				vm.sp--
				stack[vm.sp] = Value{}
				argc--
			}
		} else {
			if argc > 2 {
				return false, nil
			}
			var list []Value
			var ax *argsExotic
			if argc == 2 {
				lv := args[1]
				if lv.kind == KindObject {
					o := lv.ref.(*Object)
					var ok bool
					if ax, ok = applyListFast(o); !ok {
						return false, nil
					}
					list = o.elems
				} else if lv.kind != KindUndefined && lv.kind != KindNull {
					return false, nil // TypeError: generic path
				}
			}
			// [apply, fn, thisArg, list] -> [fn, thisArg, list...]
			ta := Undefined
			if argc >= 1 {
				ta = args[0]
			}
			if n := fnIdx + 2 + len(list); n > len(stack) {
				if err := vm.ensure(n); err != nil {
					return false, nil
				}
				stack = vm.stack
			}
			clear(stack[fnIdx+2 : vm.sp])
			stack[fnIdx] = this
			stack[fnIdx+1] = ta
			copy(stack[fnIdx+2:], list)
			if ax != nil {
				// mapped arguments: the parameters hold the values
				for i, s := range ax.mapped[:min(len(ax.mapped), len(list))] {
					if s >= 0 {
						stack[fnIdx+2+i] = ax.env.slots[s]
					}
				}
			}
			argc = len(list)
			vm.sp = fnIdx + 2 + argc
		}
		// inline JS-to-JS call, as opCall does for a plain closure
		rt.callDepth++
		f.pc += 2
		nf := vm.newFrame()
		if err := vm.setupFrame(nf, fo, fd.code, fnIdx+2, argc, stack[fnIdx+1], Undefined); err != nil {
			// the stack was rearranged: throw at the call
			rt.callDepth--
			vm.freeFrame(nf)
			f.pc -= 2
			return true, err
		}
		nf.ret = fnIdx
		nf.entry = false
		nf.construct = false
		vm.frames = append(vm.frames, nf)
		return true, nil
	}
	return false, nil
}

// fastBoundCall handles calling a bound function directly on the VM stack
// (zero heap allocation for the combined argument list): either unwrapping
// Function.prototype.call.bind(target) to a fast native or plain closure,
// or invoking a bound plain closure / leaf fast native inline.
func (vm *vm) fastBoundCall(f *frame, b *boundFunc, fnIdx, argc int) (bool, error) {
	if b == nil || b.target == nil || b.target.fn == nil {
		return false, nil
	}
	rt := vm.rt
	stack := vm.stack
	t := b.target
	td := t.fn
	// Function.prototype.call.bind(target) with no extra bound args:
	// the first call argument is target's `this`, the rest are target's args.
	if td.kind == fkNative && td.fast == fastFnCall && len(b.args) == 0 {
		if b.this.kind != KindObject {
			return false, nil
		}
		fo := b.this.ref.(*Object)
		fd := fo.fn
		if fd == nil {
			return false, nil
		}
		if fd.kind == fkNative && fd.fast > fastFnApply {
			recv := Undefined
			var nargs []Value
			if argc > 0 {
				recv = stack[fnIdx+2]
				nargs = stack[fnIdx+3 : vm.sp]
			}
			v, ok := vm.fastNativeExec(fd.fast, recv, nargs)
			if !ok {
				return false, nil
			}
			clear(stack[fnIdx+1 : vm.sp])
			stack[fnIdx] = v
			vm.sp = fnIdx + 1
			f.pc += 2
			return true, nil
		}
		if fd.kind == fkClosure && fd.plain && rt.callDepth < rt.maxCallDepth && rt.interruptFlag.Load() == 0 {
			stack[fnIdx] = b.this
			if argc == 0 {
				stack[fnIdx+1] = Undefined
			} else {
				copy(stack[fnIdx+1:], stack[fnIdx+2:vm.sp])
				vm.sp--
				stack[vm.sp] = Value{}
				argc--
			}
			rt.callDepth++
			f.pc += 2
			nf := vm.newFrame()
			if err := vm.setupFrame(nf, fo, fd.code, fnIdx+2, argc, stack[fnIdx+1], Undefined); err != nil {
				rt.callDepth--
				vm.freeFrame(nf)
				f.pc -= 2
				return true, err
			}
			nf.ret = fnIdx
			nf.entry = false
			nf.construct = false
			vm.frames = append(vm.frames, nf)
			return true, nil
		}
		return false, nil
	}
	// Bound leaf fast native with no bound args (e.g. charCodeAt.bind(str)).
	if td.kind == fkNative && td.fast > fastFnApply && len(b.args) == 0 {
		v, ok := vm.fastNativeExec(td.fast, b.this, stack[fnIdx+2:vm.sp])
		if !ok {
			return false, nil
		}
		clear(stack[fnIdx+1 : vm.sp])
		stack[fnIdx] = v
		vm.sp = fnIdx + 1
		f.pc += 2
		return true, nil
	}
	// Bound plain JS closure: prepend b.args in-place on the VM stack.
	if td.kind == fkClosure && td.plain && rt.callDepth < rt.maxCallDepth && rt.interruptFlag.Load() == 0 {
		nb := len(b.args)
		total := nb + argc
		if total > maxFastApplyArgs {
			return false, nil
		}
		if need := fnIdx + 2 + total; need > len(stack) {
			if err := vm.ensure(need); err != nil {
				return false, nil
			}
			stack = vm.stack
		}
		stack[fnIdx] = Value{kind: KindObject, ref: t}
		stack[fnIdx+1] = b.this
		if nb > 0 {
			copy(stack[fnIdx+2+nb:fnIdx+2+total], stack[fnIdx+2:fnIdx+2+argc])
			copy(stack[fnIdx+2:fnIdx+2+nb], b.args)
		}
		vm.sp = fnIdx + 2 + total
		rt.callDepth++
		f.pc += 2
		nf := vm.newFrame()
		if err := vm.setupFrame(nf, t, td.code, fnIdx+2, total, b.this, Undefined); err != nil {
			rt.callDepth--
			vm.freeFrame(nf)
			f.pc -= 2
			return true, err
		}
		nf.ret = fnIdx
		nf.entry = false
		nf.construct = false
		vm.frames = append(vm.frames, nf)
		return true, nil
	}
	return false, nil
}

// applyListFast reports whether o's elements are its whole argument list
// for apply (CreateListFromArrayLike) without observable lookups: a dense
// array, or an arguments object whose length is untouched, with no holes.
// For a mapped arguments object it returns the mapping (the mapped
// elements' values are in the parameters' environment slots).
func applyListFast(o *Object) (*argsExotic, bool) {
	if len(o.elems) > maxFastApplyArgs {
		return nil, false
	}
	var ax *argsExotic
	switch o.class {
	case classArray:
		if o.ex != nil || len(o.elems) != int(o.alen) {
			return nil, false
		}
	case classArguments:
		if o.ex != nil {
			var ok bool
			if ax, ok = o.ex.(*argsExotic); !ok {
				return nil, false
			}
		}
		// length is the first own property (createArguments)
		if len(o.slots) == 0 || len(o.shape.props) == 0 {
			return nil, false
		}
		if p := o.shape.props[0]; p.key.name != "length" || p.key.sym != nil || p.flags&pAccessor != 0 {
			return nil, false
		}
		if l := o.slots[0]; l.kind != KindNumber || l.num != float64(len(o.elems)) {
			return nil, false
		}
	default:
		return nil, false
	}
	for i := range o.elems {
		if o.elems[i].kind == kindEmpty {
			return nil, false
		}
	}
	return ax, true
}

// newArrayLit returns the array of an array literal with the elements
// vals (opArrayLit). Up to 4 elements share the object's allocation.
func (rt *Runtime) newArrayLit(vals []Value) *Object {
	n := len(vals)
	rt.alloc(allocObject + 32*n)
	var o *Object
	switch {
	case n <= 2:
		x := &objInline2{}
		o = &x.o
		o.elems = x.a[:n]
		o.flags = ofInline2
	case n <= 4:
		x := &objInline4{}
		o = &x.o
		o.elems = x.a[:n]
		o.flags = ofInline4
	default:
		o = &Object{elems: make([]Value, n)}
	}
	copy(o.elems, vals)
	o.shape, o.proto, o.class, o.alen = rt.arrayShape, rt.arrayProto, classArray, uint32(n)
	return o
}

// fastGet reads element i of a fixed-length typed array that is in
// bounds, as TypedArrayGetElement does, without the generic ByteOrder
// path; ok is false when the generic path must decide.
func (ta *typedArray) fastGet(i int) (Value, bool) {
	ab := ta.ab
	if ab.detached || ta.tracking || i < 0 || i >= ta.fixedLen {
		return Value{}, false
	}
	d := ab.data
	sz := taInfos[ta.kind].size
	if ta.offset+ta.fixedLen*sz > len(d) {
		return Value{}, false // out of bounds: length 0
	}
	off := ta.offset + i*sz
	var f float64
	switch ta.kind {
	case taFloat64:
		f = math.Float64frombits(binary.LittleEndian.Uint64(d[off : off+8]))
	case taFloat32:
		f = float64(math.Float32frombits(binary.LittleEndian.Uint32(d[off : off+4])))
	case taInt32:
		f = float64(int32(binary.LittleEndian.Uint32(d[off : off+4])))
	case taUint32:
		f = float64(binary.LittleEndian.Uint32(d[off : off+4]))
	case taUint8, taUint8Clamped:
		f = float64(d[off])
	case taInt8:
		f = float64(int8(d[off]))
	case taInt16:
		f = float64(int16(binary.LittleEndian.Uint16(d[off : off+2])))
	case taUint16:
		f = float64(binary.LittleEndian.Uint16(d[off : off+2]))
	default:
		return Value{}, false
	}
	return Value{kind: KindNumber, num: f}, true
}

// fastPut stores the number v at index i of a fixed-length typed array
// with a non-BigInt element type, as TypedArraySetElement does for a value
// that needs no conversion; an index out of bounds is a no-op. ok is false
// when the generic path must decide.
func (ta *typedArray) fastPut(i int, v float64) bool {
	ab := ta.ab
	if ab.detached || ta.tracking || i < 0 {
		return false
	}
	d := ab.data
	sz := taInfos[ta.kind].size
	if ta.offset+ta.fixedLen*sz > len(d) {
		return false
	}
	if i >= ta.fixedLen {
		return ta.kind <= taFloat64 // numeric kinds: ignored
	}
	off := ta.offset + i*sz
	switch ta.kind {
	case taFloat64:
		if v != v {
			binary.LittleEndian.PutUint64(d[off:off+8], 0x7FF8000000000000) // canonical NaN
		} else {
			binary.LittleEndian.PutUint64(d[off:off+8], math.Float64bits(v))
		}
	case taFloat32:
		if v != v {
			binary.LittleEndian.PutUint32(d[off:off+4], 0x7FC00000)
		} else {
			binary.LittleEndian.PutUint32(d[off:off+4], math.Float32bits(float32(v)))
		}
	case taInt32, taUint32:
		binary.LittleEndian.PutUint32(d[off:off+4], toUint32(v))
	case taInt8, taUint8:
		d[off] = byte(toUint32(v))
	case taInt16, taUint16:
		binary.LittleEndian.PutUint16(d[off:off+2], uint16(toUint32(v)))
	default:
		return false // Uint8Clamped, Float16, BigInt kinds
	}
	return true
}
