package js

import (
	"math"
)

const maxSafeInt = 9007199254740991

func idxKey64(i int64) PropertyKey {
	if i >= 0 && i < 4294967295 {
		return idxKey(uint32(i))
	}
	return numKey(float64(i))
}

// createDataIdx is CreateDataPropertyOrThrow(o, i, v) for an index i:
// objects that keep their index properties as dense elements (no index
// key in the shape) store v there without building the key string.
func (rt *Runtime) createDataIdx(o *Object, i int64, v Value) error {
	if o.flags&(ofExotic|ofNoElems|ofProtoWatched) == 0 && i >= 0 && i < 4294967295 && o.shape.idxKeys == 0 {
		u := uint32(i)
		if !(o.class == classArray && u >= o.alen && o.flags&ofLengthRO != 0) {
			if i < int64(len(o.elems)) {
				if o.elems[i].kind != kindEmpty || o.extensible() {
					o.elems[i] = v
					if o.class == classArray && u >= o.alen {
						o.alen = u + 1
					}
					return nil
				}
			} else if o.extensible() && o.elemsOK(u) {
				if err := rt.setElem(o, u, v); err != nil {
					return err
				}
				if o.class == classArray && u >= o.alen {
					o.alen = u + 1
				}
				return nil
			}
		}
	}
	return rt.createDataPropertyOrThrow(o, idxKey64(i), v)
}

func (rt *Runtime) getIdx(o *Object, i int64) (Value, error) {
	if o.flags&ofExotic == 0 && i >= 0 {
		if i < int64(len(o.elems)) {
			if v := o.elems[i]; v.kind != kindEmpty {
				return v, nil
			}
		}
		if o.class == classArray && o.proto == rt.arrayProto && rt.noIndexedProto && o.shape.idxKeys == 0 && i < 4294967295 {
			return Undefined, nil
		}
	}
	return o.get(rt, idxKey64(i), o.Value())
}

func (rt *Runtime) setIdx(o *Object, i int64, v Value) error {
	if o.flags&ofExotic == 0 && i >= 0 {
		if i < int64(len(o.elems)) {
			if o.elems[i].kind != kindEmpty {
				o.elems[i] = v
				return nil
			}
			if o.class == classArray && o.proto == rt.arrayProto && rt.noIndexedProto && o.flags&(ofNoElems|ofNonExtensible|ofProtoWatched) == 0 && o.shape.idxKeys == 0 && (uint32(i) < o.alen || o.flags&ofLengthRO == 0) {
				o.elems[i] = v
				if uint32(i) >= o.alen {
					o.alen = uint32(i) + 1
				}
				return nil
			}
		} else if i < maxDenseElems && o.class == classArray && o.proto == rt.arrayProto && rt.noIndexedProto && o.flags&(ofNoElems|ofNonExtensible|ofProtoWatched) == 0 && o.shape.idxKeys == 0 {
			u := uint32(i)
			if (u < o.alen || o.flags&ofLengthRO == 0) && o.elemsOK(u) {
				if err := rt.setElem(o, u, v); err != nil {
					return err
				}
				if u >= o.alen {
					o.alen = u + 1
				}
				return nil
			}
		}
	}
	return rt.setProp(o, idxKey64(i), v)
}

func (rt *Runtime) hasIdx(o *Object, i int64) (bool, error) {
	if o.flags&ofExotic == 0 && i >= 0 {
		if i < int64(len(o.elems)) && o.elems[i].kind != kindEmpty {
			return true, nil
		}
		if o.class == classArray && o.proto == rt.arrayProto && rt.noIndexedProto && o.shape.idxKeys == 0 && i < 4294967295 {
			return false, nil
		}
	}
	return o.hasProperty(rt, idxKey64(i))
}

func (rt *Runtime) delIdx(o *Object, i int64) error {
	return rt.deletePropertyOrThrow(o, idxKey64(i))
}

func (rt *Runtime) setLength(o *Object, n int64) error {
	if o.class == classArray && o.flags&(ofExotic|ofLengthRO) == 0 && n >= 0 && n <= math.MaxUint32 {
		if uint32(n) >= o.alen {
			o.alen = uint32(n)
			return nil
		}
		if rt.truncateArray(o, uint32(n)) {
			return nil
		}
		return rt.typeError("Cannot delete array element")
	}
	return rt.setProp(o, wkey("length"), Number(float64(n)))
}

// plainSpecies reports whether ArraySpeciesCreate(o, n) is known to
// create a plain Array without running script: o has no own
// "constructor", inherits from the intrinsic Array.prototype whose
// constructor is Array, and Array[@@species] is the original getter.
func (rt *Runtime) plainSpecies(o *Object) bool {
	if o.proto != rt.arrayProto || o.shape.lookup(wkey("constructor")) >= 0 {
		return false
	}
	if c, ok := rt.arrayProto.getOwnDataNoSide(wkey("constructor")); !ok || c.kind != KindObject || c.obj() != rt.arrayCtor {
		return false
	}
	s := rt.arrayCtor.shape.lookup(SymKey(SymSpecies))
	if s < 0 || rt.arraySpeciesGetter == nil {
		return false
	}
	acc, ok := rt.arrayCtor.slots[s].ref.(*accessor)
	return ok && acc.get == rt.arraySpeciesGetter
}

// fastArray reports whether o is a plain extensible array whose elements
// can be manipulated directly.
func fastArray(o *Object) bool {
	return o.class == classArray && o.flags&(ofExotic|ofNoElems|ofLengthRO|ofNonExtensible|ofProtoWatched) == 0 &&
		len(o.elems) == int(o.alen) && o.shape.idxKeys == 0
}

func noHoles(o *Object) bool {
	for _, v := range o.elems {
		if v.kind == kindEmpty {
			return false
		}
	}
	return true
}

func (rt *Runtime) tick(i int64) error {
	if i&0xffff == 0xffff {
		return rt.checkInterrupt()
	}
	return nil
}

func relIndex(rel float64, n int64) int64 {
	if rel < 0 {
		r := float64(n) + rel
		if r < 0 {
			return 0
		}
		return int64(r)
	}
	if rel > float64(n) {
		return n
	}
	return int64(rel)
}

func (rt *Runtime) relArg(args []Value, i int, n int64, def int64) (int64, error) {
	v := arg(args, i)
	if v.kind == KindUndefined {
		return def, nil
	}
	f, err := rt.toIntegerOrInfinity(v)
	if err != nil {
		return 0, err
	}
	return relIndex(f, n), nil
}

func (rt *Runtime) thisObjLen(this Value) (*Object, int64, error) {
	o, err := rt.ToObject(this)
	if err != nil {
		return nil, 0, err
	}
	if o.class == classArray && o.flags&ofExotic == 0 {
		return o, int64(o.alen), nil
	}
	n, err := rt.lengthOf(o)
	return o, n, err
}

func (rt *Runtime) callbackArg(args []Value, name string) (*Object, error) {
	f := arg(args, 0)
	if !f.IsCallable() {
		return nil, rt.notCallable(f)
	}
	return f.obj(), nil
}

// arraySpeciesCreate implements ArraySpeciesCreate.
func (rt *Runtime) arraySpeciesCreate(orig *Object, n int64) (*Object, error) {
	isArr, err := rt.isArrayValue(orig.Value())
	if err != nil {
		return nil, err
	}
	if !isArr {
		return rt.arrayCreate(n, nil)
	}
	c, err := orig.getV(rt, wkey("constructor"))
	if err != nil {
		return nil, err
	}
	if c.kind == KindObject && c.obj().isConstructor() && c.obj() != rt.arrayCtor {
		// cross-realm check omitted (single realm)
	}
	if c.kind == KindObject {
		c, err = c.obj().getV(rt, SymKey(SymSpecies))
		if err != nil {
			return nil, err
		}
		if c.kind == KindNull {
			c = Undefined
		}
	}
	if c.kind == KindUndefined || (c.kind == KindObject && c.obj() == rt.arrayCtor) {
		return rt.arrayCreate(n, nil)
	}
	if c.kind != KindObject || !c.obj().isConstructor() {
		return nil, rt.typeError("object.constructor[Symbol.species] is not a constructor")
	}
	r, err := rt.construct(c.obj(), []Value{Number(float64(n))}, nil)
	if err != nil {
		return nil, err
	}
	return r.obj(), nil
}

func (rt *Runtime) isConcatSpreadable(v Value) (bool, error) {
	if v.kind != KindObject {
		return false, nil
	}
	s, err := v.obj().getV(rt, SymKey(SymIsConcatSpreadable))
	if err != nil {
		return false, err
	}
	if s.kind != KindUndefined {
		return toBoolean(s), nil
	}
	return rt.isArrayValue(v)
}

// arrayJoin joins with cycle detection (cycles produce "").
func (rt *Runtime) arrayJoin(o *Object, n int64, sep *jsString, locale bool, localeArgs ...Value) (Value, error) {
	if rt.joinStack == nil {
		rt.joinStack = map[*Object]bool{}
	}
	if rt.joinStack[o] {
		return strVal(emptyString), nil
	}
	if len(rt.joinStack) > 10000 {
		return Undefined, rt.rangeError("Maximum call stack size exceeded")
	}
	rt.joinStack[o] = true
	defer delete(rt.joinStack, o)
	b := newStringBuilder()
	for i := int64(0); i < n; i++ {
		if i > 0 {
			if b.len()+sep.n > MaxStringLength {
				return Undefined, rt.rangeError("Invalid string length")
			}
			b.appendStr(sep)
		}
		v, err := rt.getIdx(o, i)
		if err != nil {
			return Undefined, err
		}
		if !v.IsNullish() {
			var s *jsString
			if locale {
				r, err := rt.invoke(v, wkey("toLocaleString"), localeArgs...)
				if err != nil {
					return Undefined, err
				}
				s, err = rt.toString(r)
				if err != nil {
					return Undefined, err
				}
			} else if v.kind == KindString {
				s = v.str()
			} else {
				s, err = rt.toString(v)
				if err != nil {
					return Undefined, err
				}
			}
			if b.len()+s.n > MaxStringLength {
				return Undefined, rt.rangeError("Invalid string length")
			}
			b.appendStr(s)
		}
		if err := rt.chargeBuilder(b); err != nil {
			return Undefined, err
		}
		if err := rt.tick(i); err != nil {
			return Undefined, err
		}
	}
	return strVal(b.String()), nil
}

// sortValues sorts vals stably with the given comparator (nil = default
// string order). Undefined values must already be removed.
func (rt *Runtime) sortValues(vals []Value, cmp Value) error {
	if len(vals) >= 1<<12 {
		// Scratch buffers: idx (8B) + buf (8B) + out (sizeValue) + optional keys (8B).
		per := int64(sizeValue) + 24
		if int64(len(vals)) > math.MaxInt/per {
			return rt.rangeError("Invalid array length")
		}
		if err := rt.chargeMem(int(int64(len(vals)) * per)); err != nil {
			return err
		}
	}
	var less func(a, b Value) (bool, error)
	if cmp.kind != KindUndefined {
		cf := cmp.obj()
		less = func(a, b Value) (bool, error) {
			r, err := rt.call(cf, Undefined, []Value{a, b})
			if err != nil {
				return false, err
			}
			var f float64
			if r.kind == KindNumber {
				f = r.num
			} else {
				f, err = rt.ToNumber(r)
				if err != nil {
					return false, err
				}
			}
			return f < 0, nil
		}
	} else {
		// precompute strings
		allNum := true
		for _, v := range vals {
			if v.kind != KindNumber {
				allNum = false
				break
			}
		}
		strs := make(map[*jsString]bool)
		_ = strs
		if !allNum {
			keys := make([]*jsString, len(vals))
			for i, v := range vals {
				if err := rt.tick(int64(i)); err != nil {
					return err
				}
				s, err := rt.toString(v)
				if err != nil {
					return err
				}
				keys[i] = s
			}
			idx := make([]int, len(vals))
			for i := range idx {
				idx[i] = i
			}
			err := mergeSortIdx(rt, idx, func(a, b int) (bool, error) { return keys[a].Compare(keys[b]) < 0, nil })
			if err != nil {
				return err
			}
			out := make([]Value, len(vals))
			for i, j := range idx {
				out[i] = vals[j]
			}
			copy(vals, out)
			return nil
		}
		less = func(a, b Value) (bool, error) {
			return numberToJSString(a.num).Compare(numberToJSString(b.num)) < 0, nil
		}
	}
	idx := make([]int, len(vals))
	for i := range idx {
		idx[i] = i
	}
	err := mergeSortIdx(rt, idx, func(a, b int) (bool, error) { return less(vals[a], vals[b]) })
	if err != nil {
		return err
	}
	out := make([]Value, len(vals))
	for i, j := range idx {
		out[i] = vals[j]
	}
	copy(vals, out)
	return nil
}

// mergeSortIdx is a stable bottom-up merge sort with error propagation.
func mergeSortIdx(rt *Runtime, a []int, less func(x, y int) (bool, error)) error {
	n := len(a)
	if n < 2 {
		return nil
	}
	orig := a
	// insertion sort small runs
	const run = 16
	var steps int64
	for lo := 0; lo < n; lo += run {
		if lo&0xffff == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return err
			}
		}
		hi := lo + run
		if hi > n {
			hi = n
		}
		for i := lo + 1; i < hi; i++ {
			for j := i; j > lo; j-- {
				l, err := less(a[j], a[j-1])
				if err != nil {
					return err
				}
				if !l {
					break
				}
				a[j], a[j-1] = a[j-1], a[j]
			}
		}
	}
	buf := make([]int, n)
	for width := run; width < n; width *= 2 {
		for lo := 0; lo < n; lo += 2 * width {
			mid := lo + width
			if mid >= n {
				copy(buf[lo:n], a[lo:n])
				continue
			}
			hi := lo + 2*width
			if hi > n {
				hi = n
			}
			i, j, k := lo, mid, lo
			for i < mid && j < hi {
				l, err := less(a[j], a[i])
				if err != nil {
					return err
				}
				if l {
					buf[k] = a[j]
					j++
				} else {
					buf[k] = a[i]
					i++
				}
				k++
				steps++
				if steps&0xffff == 0 {
					if err := rt.checkInterrupt(); err != nil {
						return err
					}
				}
			}
			k += copy(buf[k:], a[i:mid])
			copy(buf[k:], a[j:hi])
		}
		a, buf = buf, a
	}
	// ensure result ends in the caller's slice
	if &a[0] != &orig[0] {
		copy(orig, a)
	}
	return nil
}

func (rt *Runtime) initArray() {
	ap := rt.arrayProto
	ctor := rt.newNativeCtor("Array", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		proto := rt.arrayProto
		if nt != nil && nt != rt.arrayCtor {
			p, err := rt.getPrototypeFromCtor(nt, rt.arrayProto)
			if err != nil {
				return Undefined, err
			}
			proto = p
		}
		if len(args) == 1 {
			if args[0].kind == KindNumber {
				n := args[0].num
				if n < 0 || n != math.Trunc(n) || n > math.MaxUint32 {
					return Undefined, rt.rangeError("Invalid array length")
				}
				a, err := rt.arrayCreate(int64(n), proto)
				if err != nil {
					return Undefined, err
				}
				return a.Value(), nil
			}
			a := rt.NewArray(args[0])
			a.proto = proto
			return a.Value(), nil
		}
		a := rt.NewArray(args...)
		a.proto = proto
		return a.Value(), nil
	}, ap)
	rt.arrayCtor = ctor
	rt.setGlobal("Array", ctor.Value())
	rt.defineGetterSym(ctor, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
	if s := ctor.shape.lookup(SymKey(SymSpecies)); s >= 0 {
		if acc, ok := ctor.slots[s].ref.(*accessor); ok {
			rt.arraySpeciesGetter = acc.get
		}
	}
	rt.defineMethod(ctor, "isArray", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		r, err := rt.isArrayValue(arg(args, 0))
		return Bool(r), err
	})
	rt.defineMethod(ctor, "of", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		var a *Object
		if this.kind == KindObject && this.obj().isConstructor() && this.obj() != rt.arrayCtor {
			r, err := rt.construct(this.obj(), []Value{Int(len(args))}, nil)
			if err != nil {
				return Undefined, err
			}
			a = r.obj()
		} else {
			a, _ = rt.arrayCreate(0, nil)
		}
		for i, v := range args {
			if err := rt.createDataPropertyOrThrow(a, idxKey(uint32(i)), v); err != nil {
				return Undefined, err
			}
		}
		return a.Value(), rt.setProp(a, wkey("length"), Int(len(args)))
	})
	rt.defineMethod(ctor, "fromAsync", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		impl, err := rt.fromAsyncImpl()
		if err != nil {
			return Undefined, err
		}
		return rt.call(impl, Undefined, []Value{this, arg(args, 0), arg(args, 1), arg(args, 2)})
	})
	rt.defineMethod(ctor, "from", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		items := arg(args, 0)
		mapFn := arg(args, 1)
		thisArg := arg(args, 2)
		if mapFn.kind != KindUndefined && !mapFn.IsCallable() {
			return Undefined, rt.notCallable(mapFn)
		}
		useCtor := this.kind == KindObject && this.obj().isConstructor() && this.obj() != rt.arrayCtor
		m, err := rt.getMethod(items, SymKey(SymIterator))
		if err != nil {
			return Undefined, err
		}
		if m != nil {
			var a *Object
			if useCtor {
				r, err := rt.construct(this.obj(), nil, nil)
				if err != nil {
					return Undefined, err
				}
				a = r.obj()
			} else {
				a = rt.newArray(0)
			}
			k := int64(0)
			err := rt.iterateMethod(items, m, func(v Value) error {
				if mapFn.kind != KindUndefined {
					var err error
					v, err = rt.call(mapFn.obj(), thisArg, []Value{v, Number(float64(k))})
					if err != nil {
						return err
					}
				}
				if !useCtor && fastArray(a) && len(a.elems) < maxDenseElems {
					a.elems = append(a.elems, v)
					a.alen++
					if a.alen&0xfff == 0 {
						if err := rt.chargeMem(0x1000 * 32); err != nil {
							return err
						}
					}
				} else if err := rt.createDataIdx(a, k, v); err != nil {
					return err
				}
				k++
				return nil
			})
			if err != nil {
				return Undefined, err
			}
			return a.Value(), rt.setProp(a, wkey("length"), Number(float64(k)))
		}
		src, err := rt.ToObject(items)
		if err != nil {
			return Undefined, err
		}
		n, err := rt.lengthOf(src)
		if err != nil {
			return Undefined, err
		}
		var a *Object
		if useCtor {
			r, err := rt.construct(this.obj(), []Value{Number(float64(n))}, nil)
			if err != nil {
				return Undefined, err
			}
			a = r.obj()
		} else {
			a, err = rt.arrayCreate(n, nil)
			if err != nil {
				return Undefined, err
			}
		}
		for k := int64(0); k < n; k++ {
			v, err := rt.getIdx(src, k)
			if err != nil {
				return Undefined, err
			}
			if mapFn.kind != KindUndefined {
				v, err = rt.call(mapFn.obj(), thisArg, []Value{v, Number(float64(k))})
				if err != nil {
					return Undefined, err
				}
			}
			if err := rt.createDataIdx(a, k, v); err != nil {
				return Undefined, err
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return a.Value(), rt.setProp(a, wkey("length"), Number(float64(n)))
	})

	m := func(name string, n int, f nativeFn) *Object { return rt.defineMethod(ap, name, n, f) }

	m("at", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		rel, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		k := rel
		if rel < 0 {
			k = float64(n) + rel
		}
		if k < 0 || k >= float64(n) {
			return Undefined, nil
		}
		return rt.getIdx(o, int64(k))
	})
	m("concat", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.IsNullish() {
			return Undefined, rt.nullThis("Array.prototype.concat")
		}
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		a, err := rt.arraySpeciesCreate(o, 0)
		if err != nil {
			return Undefined, err
		}
		n := int64(0)
		items := append([]Value{o.Value()}, args...)
		for _, e := range items {
			spread, err := rt.isConcatSpreadable(e)
			if err != nil {
				return Undefined, err
			}
			if !spread {
				if n >= maxSafeInt {
					return Undefined, rt.typeError("Invalid array length")
				}
				if err := rt.createDataIdx(a, n, e); err != nil {
					return Undefined, err
				}
				n++
				continue
			}
			eo := e.obj()
			l, err := rt.lengthOf(eo)
			if err != nil {
				return Undefined, err
			}
			if n+l > maxSafeInt {
				return Undefined, rt.typeError("Invalid array length")
			}
			k := int64(0)
			if fastArray(a) && int64(len(a.elems)) == n && eo.class == classArray && eo.flags&ofExotic == 0 && n+l < maxDenseElems {
				if err := rt.chargeMem(int(l) * 32); err != nil {
					return Undefined, err
				}
				base := n
				for ; k < l; k++ {
					if err := rt.tick(k); err != nil {
						return Undefined, err
					}
					if k < int64(len(eo.elems)) && eo.elems[k].kind != kindEmpty {
						a.elems = append(a.elems, eo.elems[k])
						a.alen = uint32(len(a.elems))
						continue
					}
					// A hole: the lookup can reach a getter or proxy on the
					// prototype chain, i.e. run script.
					has, err := eo.hasProperty(rt, idxKey64(k))
					if err != nil {
						return Undefined, err
					}
					v := empty
					if has {
						v, err = eo.get(rt, idxKey64(k), e)
						if err != nil {
							return Undefined, err
						}
					}
					if !fastArray(a) || int64(len(a.elems)) != base+k {
						// that script changed the result array (reachable
						// through Symbol.species): finish on the generic path
						if has {
							if err := rt.createDataIdx(a, base+k, v); err != nil {
								return Undefined, err
							}
						}
						k++
						break
					}
					a.elems = append(a.elems, v)
					a.alen = uint32(len(a.elems))
				}
				n = base + k
				if k == l {
					continue
				}
			}
			for ; k < l; k++ {
				has, err := rt.hasIdx(eo, k)
				if err != nil {
					return Undefined, err
				}
				if has {
					v, err := rt.getIdx(eo, k)
					if err != nil {
						return Undefined, err
					}
					if err := rt.createDataIdx(a, n, v); err != nil {
						return Undefined, err
					}
				}
				n++
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
			}
		}
		return a.Value(), rt.setLength(a, n)
	})
	m("copyWithin", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		to, err := rt.relArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		from, err := rt.relArg(args, 1, n, 0)
		if err != nil {
			return Undefined, err
		}
		final, err := rt.relArg(args, 2, n, n)
		if err != nil {
			return Undefined, err
		}
		count := min(final-from, n-to)
		dir := int64(1)
		if from < to && to < from+count {
			dir = -1
			from += count - 1
			to += count - 1
		}
		for i := int64(0); count > 0; i++ {
			has, err := rt.hasIdx(o, from)
			if err != nil {
				return Undefined, err
			}
			if has {
				v, err := rt.getIdx(o, from)
				if err != nil {
					return Undefined, err
				}
				if err := rt.setIdx(o, to, v); err != nil {
					return Undefined, err
				}
			} else if err := rt.delIdx(o, to); err != nil {
				return Undefined, err
			}
			from += dir
			to += dir
			count--
			if err := rt.tick(i); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})
	iterFn := func(kind int) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, err := rt.ToObject(this)
			if err != nil {
				return Undefined, err
			}
			return rt.newArrayIterator(o, kind).Value(), nil
		}
	}
	m("entries", 0, iterFn(2))
	m("keys", 0, iterFn(1))
	values := m("values", 0, iterFn(0))
	rt.arrayProtoValues = values
	ap.setOwn(SymKey(SymIterator), values.Value(), pWritable|pConfigurable)

	// iteration methods with callbacks
	type iterKind int
	const (
		ikEvery iterKind = iota
		ikSome
		ikForEach
		ikMap
		ikFilter
	)
	iterMethod := func(name string, kind iterKind) {
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.IsNullish() {
				return Undefined, rt.nullThis("Array.prototype." + name)
			}
			o, n, err := rt.thisObjLen(this)
			if err != nil {
				return Undefined, err
			}
			cb, err := rt.callbackArg(args, name)
			if err != nil {
				return Undefined, err
			}
			thisArg := arg(args, 1)
			var res *Object
			switch kind {
			case ikMap:
				res, err = rt.arraySpeciesCreate(o, n)
			case ikFilter:
				res, err = rt.arraySpeciesCreate(o, 0)
			}
			if err != nil {
				return Undefined, err
			}
			to := int64(0)
			argv := make([]Value, 3)
			for k := int64(0); k < n; k++ {
				// holes are skipped without calling back into script, so
				// the loop itself must notice interrupts
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
				var v Value
				if o.flags&ofExotic == 0 && k < int64(len(o.elems)) && o.elems[k].kind != kindEmpty {
					v = o.elems[k] // HasProperty and Get of a dense element
				} else {
					has, err := rt.hasIdx(o, k)
					if err != nil {
						return Undefined, err
					}
					if !has {
						continue
					}
					if v, err = rt.getIdx(o, k); err != nil {
						return Undefined, err
					}
				}
				argv[0], argv[1], argv[2] = v, Number(float64(k)), o.Value()
				r, err := rt.call(cb, thisArg, argv)
				if err != nil {
					return Undefined, err
				}
				switch kind {
				case ikEvery:
					if !toBoolean(r) {
						return valFalse, nil
					}
				case ikSome:
					if toBoolean(r) {
						return valTrue, nil
					}
				case ikMap:
					if err := rt.createDataIdx(res, k, r); err != nil {
						return Undefined, err
					}
				case ikFilter:
					if toBoolean(r) {
						if err := rt.createDataIdx(res, to, v); err != nil {
							return Undefined, err
						}
						to++
					}
				}
			}
			switch kind {
			case ikEvery:
				return valTrue, nil
			case ikSome:
				return valFalse, nil
			case ikMap, ikFilter:
				return res.Value(), nil
			}
			return Undefined, nil
		})
	}
	iterMethod("every", ikEvery)
	iterMethod("some", ikSome)
	iterMethod("forEach", ikForEach)
	iterMethod("map", ikMap)
	iterMethod("filter", ikFilter)

	findMethod := func(name string, last, index bool) {
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.IsNullish() {
				return Undefined, rt.nullThis("Array.prototype." + name)
			}
			o, n, err := rt.thisObjLen(this)
			if err != nil {
				return Undefined, err
			}
			cb, err := rt.callbackArg(args, name)
			if err != nil {
				return Undefined, err
			}
			thisArg := arg(args, 1)
			argv := make([]Value, 3)
			for i := int64(0); i < n; i++ {
				k := i
				if last {
					k = n - 1 - i
				}
				v, err := rt.getIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				argv[0], argv[1], argv[2] = v, Number(float64(k)), o.Value()
				r, err := rt.call(cb, thisArg, argv)
				if err != nil {
					return Undefined, err
				}
				if toBoolean(r) {
					if index {
						return Number(float64(k)), nil
					}
					return v, nil
				}
			}
			if index {
				return Int(-1), nil
			}
			return Undefined, nil
		})
	}
	findMethod("find", false, false)
	findMethod("findIndex", false, true)
	findMethod("findLast", true, false)
	findMethod("findLastIndex", true, true)

	m("fill", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		v := arg(args, 0)
		start, err := rt.relArg(args, 1, n, 0)
		if err != nil {
			return Undefined, err
		}
		end, err := rt.relArg(args, 2, n, n)
		if err != nil {
			return Undefined, err
		}
		for k := start; k < end; k++ {
			if err := rt.setIdx(o, k, v); err != nil {
				return Undefined, err
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})
	var flatten func(rt *Runtime, target *Object, src *Object, srcLen int64, start int64, depth float64, mapFn *Object, thisArg Value, level int) (int64, error)
	flatten = func(rt *Runtime, target *Object, src *Object, srcLen int64, start int64, depth float64, mapFn *Object, thisArg Value, level int) (int64, error) {
		if level > 1000 {
			return 0, rt.rangeError("Maximum call stack size exceeded")
		}
		if err := rt.enterNative(); err != nil {
			return 0, err
		}
		defer rt.leaveNative()
		idx := start
		for k := int64(0); k < srcLen; k++ {
			if err := rt.tick(k); err != nil {
				return 0, err
			}
			has, err := rt.hasIdx(src, k)
			if err != nil {
				return 0, err
			}
			if !has {
				continue
			}
			v, err := rt.getIdx(src, k)
			if err != nil {
				return 0, err
			}
			if mapFn != nil {
				v, err = rt.call(mapFn, thisArg, []Value{v, Number(float64(k)), src.Value()})
				if err != nil {
					return 0, err
				}
			}
			isArr := false
			if depth > 0 {
				isArr, err = rt.isArrayValue(v)
				if err != nil {
					return 0, err
				}
			}
			if isArr {
				l, err := rt.lengthOf(v.obj())
				if err != nil {
					return 0, err
				}
				idx, err = flatten(rt, target, v.obj(), l, idx, depth-1, nil, Undefined, level+1)
				if err != nil {
					return 0, err
				}
			} else {
				if idx >= maxSafeInt {
					return 0, rt.typeError("Invalid array length")
				}
				if err := rt.createDataIdx(target, idx, v); err != nil {
					return 0, err
				}
				idx++
			}
		}
		return idx, nil
	}
	m("flat", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		depth := 1.0
		if d := arg(args, 0); d.kind != KindUndefined {
			depth, err = rt.toIntegerOrInfinity(d)
			if err != nil {
				return Undefined, err
			}
			if depth < 0 {
				depth = 0
			}
		}
		a, err := rt.arraySpeciesCreate(o, 0)
		if err != nil {
			return Undefined, err
		}
		_, err = flatten(rt, a, o, n, 0, depth, nil, Undefined, 0)
		return a.Value(), err
	})
	m("flatMap", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		cb, err := rt.callbackArg(args, "flatMap")
		if err != nil {
			return Undefined, err
		}
		a, err := rt.arraySpeciesCreate(o, 0)
		if err != nil {
			return Undefined, err
		}
		_, err = flatten(rt, a, o, n, 0, 1, cb, arg(args, 1), 0)
		return a.Value(), err
	})
	m("includes", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n == 0 {
			return valFalse, nil
		}
		k, err := rt.relArg(args, 1, n, 0)
		if err != nil {
			return Undefined, err
		}
		target := arg(args, 0)
		for ; k < n; k++ {
			v, err := rt.getIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			if sameValueZero(v, target) {
				return valTrue, nil
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return valFalse, nil
	})
	m("indexOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.IsNullish() {
			return Undefined, rt.nullThis("Array.prototype.indexOf")
		}
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n == 0 {
			return Int(-1), nil
		}
		k, err := rt.relArg(args, 1, n, 0)
		if err != nil {
			return Undefined, err
		}
		target := arg(args, 0)
		for ; k < n; k++ {
			if o.flags&ofExotic == 0 && k < int64(len(o.elems)) {
				if v := o.elems[k]; v.kind != kindEmpty {
					if strictEquals(v, target) {
						return Number(float64(k)), nil
					}
					if err := rt.tick(k); err != nil {
						return Undefined, err
					}
					continue
				}
			}
			has, err := rt.hasIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			if has {
				v, err := rt.getIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				if strictEquals(v, target) {
					return Number(float64(k)), nil
				}
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return Int(-1), nil
	})
	m("lastIndexOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n == 0 {
			return Int(-1), nil
		}
		k := n - 1
		if len(args) > 1 {
			f, err := rt.toIntegerOrInfinity(args[1])
			if err != nil {
				return Undefined, err
			}
			if f < 0 {
				f += float64(n)
			}
			if f < 0 {
				return Int(-1), nil
			}
			if f < float64(n-1) {
				k = int64(f)
			}
		}
		target := arg(args, 0)
		for ; k >= 0; k-- {
			has, err := rt.hasIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			if has {
				v, err := rt.getIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				if strictEquals(v, target) {
					return Number(float64(k)), nil
				}
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return Int(-1), nil
	})
	m("join", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		sep := newFlatString(",")
		if s := arg(args, 0); s.kind != KindUndefined {
			sep, err = rt.toString(s)
			if err != nil {
				return Undefined, err
			}
		}
		return rt.arrayJoin(o, n, sep, false)
	})
	m("toLocaleString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		return rt.arrayJoin(o, n, newFlatString(","), true, args[:min(len(args), 2)]...)
	})
	m("toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		j, err := o.getV(rt, wkey("join"))
		if err != nil {
			return Undefined, err
		}
		if !j.IsCallable() {
			return rt.objectToString(o.Value())
		}
		return rt.call(j.obj(), o.Value(), nil)
	})
	m("pop", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n == 0 {
			return Undefined, rt.setLength(o, 0)
		}
		if fastArray(o) && o.elems[n-1].kind != kindEmpty {
			v := o.elems[n-1]
			o.elems[n-1] = Undefined
			o.elems = o.elems[:n-1]
			o.alen--
			return v, nil
		}
		v, err := rt.getIdx(o, n-1)
		if err != nil {
			return Undefined, err
		}
		if err := rt.delIdx(o, n-1); err != nil {
			return Undefined, err
		}
		return v, rt.setLength(o, n-1)
	})
	m("push", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if fastArray(o) && n+int64(len(args)) < maxDenseElems && !rt.vm.protoHasIndexed(o) {
			if cap(o.elems)-len(o.elems) < len(args) {
				if err := rt.chargeMem((len(o.elems) + len(args)) * 16); err != nil {
					return Undefined, err
				}
			}
			o.elems = append(o.elems, args...)
			o.alen += uint32(len(args))
			return Number(float64(o.alen)), nil
		}
		if n+int64(len(args)) > maxSafeInt {
			return Undefined, rt.typeError("Pushing %d elements on an array-like of length %d is disallowed, as the total surpasses 2**53-1", len(args), n)
		}
		for _, v := range args {
			if err := rt.setProp(o, idxKey64(n), v); err != nil {
				return Undefined, err
			}
			n++
		}
		return Number(float64(n)), rt.setLength(o, n)
	})
	reduceMethod := func(name string, right bool) {
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.IsNullish() {
				return Undefined, rt.nullThis("Array.prototype." + name)
			}
			o, n, err := rt.thisObjLen(this)
			if err != nil {
				return Undefined, err
			}
			cb, err := rt.callbackArg(args, name)
			if err != nil {
				return Undefined, err
			}
			k, step, end := int64(0), int64(1), n
			if right {
				k, step, end = n-1, -1, -1
			}
			var acc Value
			if len(args) > 1 {
				acc = args[1]
			} else {
				found := false
				for ; k != end; k += step {
					if err := rt.tick(k); err != nil {
						return Undefined, err
					}
					has, err := rt.hasIdx(o, k)
					if err != nil {
						return Undefined, err
					}
					if has {
						acc, err = rt.getIdx(o, k)
						if err != nil {
							return Undefined, err
						}
						found = true
						k += step
						break
					}
				}
				if !found {
					return Undefined, rt.typeError("Reduce of empty array with no initial value")
				}
			}
			argv := make([]Value, 4)
			for ; k != end; k += step {
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
				has, err := rt.hasIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				if !has {
					continue
				}
				v, err := rt.getIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				argv[0], argv[1], argv[2], argv[3] = acc, v, Number(float64(k)), o.Value()
				acc, err = rt.call(cb, Undefined, argv)
				if err != nil {
					return Undefined, err
				}
			}
			return acc, nil
		})
	}
	reduceMethod("reduce", false)
	reduceMethod("reduceRight", true)
	m("reverse", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if fastArray(o) && noHoles(o) {
			e := o.elems
			for i, j := 0, len(e)-1; i < j; i, j = i+1, j-1 {
				e[i], e[j] = e[j], e[i]
			}
			return o.Value(), nil
		}
		for lower := int64(0); lower < n/2; lower++ {
			upper := n - 1 - lower
			lh, err := rt.hasIdx(o, lower)
			if err != nil {
				return Undefined, err
			}
			var lv, uv Value
			if lh {
				if lv, err = rt.getIdx(o, lower); err != nil {
					return Undefined, err
				}
			}
			uh, err := rt.hasIdx(o, upper)
			if err != nil {
				return Undefined, err
			}
			if uh {
				if uv, err = rt.getIdx(o, upper); err != nil {
					return Undefined, err
				}
			}
			switch {
			case lh && uh:
				if err := rt.setIdx(o, lower, uv); err != nil {
					return Undefined, err
				}
				if err := rt.setIdx(o, upper, lv); err != nil {
					return Undefined, err
				}
			case uh:
				if err := rt.setIdx(o, lower, uv); err != nil {
					return Undefined, err
				}
				if err := rt.delIdx(o, upper); err != nil {
					return Undefined, err
				}
			case lh:
				if err := rt.delIdx(o, lower); err != nil {
					return Undefined, err
				}
				if err := rt.setIdx(o, upper, lv); err != nil {
					return Undefined, err
				}
			}
			if err := rt.tick(lower); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})
	m("shift", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n == 0 {
			return Undefined, rt.setLength(o, 0)
		}
		if fastArray(o) && noHoles(o) {
			v := o.elems[0]
			copy(o.elems, o.elems[1:])
			o.elems[len(o.elems)-1] = Undefined
			o.elems = o.elems[:len(o.elems)-1]
			o.alen--
			return v, nil
		}
		first, err := rt.getIdx(o, 0)
		if err != nil {
			return Undefined, err
		}
		for k := int64(1); k < n; k++ {
			has, err := rt.hasIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			if has {
				v, err := rt.getIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				if err := rt.setIdx(o, k-1, v); err != nil {
					return Undefined, err
				}
			} else if err := rt.delIdx(o, k-1); err != nil {
				return Undefined, err
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		if err := rt.delIdx(o, n-1); err != nil {
			return Undefined, err
		}
		return first, rt.setLength(o, n-1)
	})
	m("unshift", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		c := int64(len(args))
		if c > 0 {
			if fastArray(o) && noHoles(o) && n+c < maxDenseElems && !rt.vm.protoHasIndexed(o) {
				if err := rt.chargeMem(int(n+c) * 16); err != nil {
					return Undefined, err
				}
				ne := make([]Value, 0, n+c)
				ne = append(ne, args...)
				ne = append(ne, o.elems...)
				o.elems = ne
				o.alen = uint32(n + c)
				return Number(float64(n + c)), nil
			}
			if n+c > maxSafeInt {
				return Undefined, rt.typeError("Invalid array length")
			}
			for k := n; k > 0; k-- {
				has, err := rt.hasIdx(o, k-1)
				if err != nil {
					return Undefined, err
				}
				if has {
					v, err := rt.getIdx(o, k-1)
					if err != nil {
						return Undefined, err
					}
					if err := rt.setIdx(o, k+c-1, v); err != nil {
						return Undefined, err
					}
				} else if err := rt.delIdx(o, k+c-1); err != nil {
					return Undefined, err
				}
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
			}
			for j, v := range args {
				if err := rt.setIdx(o, int64(j), v); err != nil {
					return Undefined, err
				}
			}
		}
		return Number(float64(n + c)), rt.setLength(o, n+c)
	})
	m("slice", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		k, err := rt.relArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		final, err := rt.relArg(args, 1, n, n)
		if err != nil {
			return Undefined, err
		}
		count := max(final-k, 0)
		// (converting the arguments may have run script that resized the
		// array, so the fast path re-checks the length it captured)
		if fastArray(o) && int64(len(o.elems)) == n && noHoles(o) {
			if rt.plainSpecies(o) {
				if err := rt.chargeMem(int(count) * 32); err != nil {
					return Undefined, err
				}
				return rt.NewArray(o.elems[k : k+count]...).Value(), nil
			}
		}
		a, err := rt.arraySpeciesCreate(o, count)
		if err != nil {
			return Undefined, err
		}
		i := int64(0)
		for ; k < final; k++ {
			has, err := rt.hasIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			if has {
				v, err := rt.getIdx(o, k)
				if err != nil {
					return Undefined, err
				}
				if err := rt.createDataIdx(a, i, v); err != nil {
					return Undefined, err
				}
			}
			i++
			if err := rt.tick(i); err != nil {
				return Undefined, err
			}
		}
		return a.Value(), rt.setLength(a, i)
	})
	sortCollect := func(rt *Runtime, o *Object, n int64, skipHoles bool) ([]Value, int64, error) {
		var vals []Value
		undefs := int64(0)
		if n > maxDenseElems {
			return nil, 0, rt.rangeError("Invalid array length")
		}
		for k := int64(0); k < n; k++ {
			if err := rt.tick(k); err != nil {
				return nil, 0, err
			}
			if skipHoles {
				has, err := rt.hasIdx(o, k)
				if err != nil {
					return nil, 0, err
				}
				if !has {
					continue
				}
			}
			v, err := rt.getIdx(o, k)
			if err != nil {
				return nil, 0, err
			}
			if v.kind == KindUndefined {
				undefs++
			} else {
				if len(vals) == cap(vals) && len(vals) >= 1<<16 {
					if err := rt.chargeMem(len(vals) * 16); err != nil {
						return nil, 0, err
					}
				}
				vals = append(vals, v)
			}
		}
		return vals, undefs, nil
	}
	m("sort", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cmp := arg(args, 0)
		if cmp.kind != KindUndefined && !cmp.IsCallable() {
			return Undefined, rt.typeError("The comparison function must be either a function or undefined: %s", rt.v8Str(cmp))
		}
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n < 2 {
			return o.Value(), nil // nothing to sort: elements are not accessed
		}
		vals, undefs, err := sortCollect(rt, o, n, true)
		if err != nil {
			return Undefined, err
		}
		if err := rt.sortValues(vals, cmp); err != nil {
			return Undefined, err
		}
		k := int64(0)
		for _, v := range vals {
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
			if err := rt.setIdx(o, k, v); err != nil {
				return Undefined, err
			}
			k++
		}
		for ; undefs > 0; undefs-- {
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
			if err := rt.setIdx(o, k, Undefined); err != nil {
				return Undefined, err
			}
			k++
		}
		for ; k < n; k++ {
			if err := rt.delIdx(o, k); err != nil {
				return Undefined, err
			}
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})
	m("toSorted", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cmp := arg(args, 0)
		if cmp.kind != KindUndefined && !cmp.IsCallable() {
			return Undefined, rt.typeError("The comparison function must be either a function or undefined: %s", rt.v8Str(cmp))
		}
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		vals, undefs, err := sortCollect(rt, o, n, false)
		if err != nil {
			return Undefined, err
		}
		if err := rt.sortValues(vals, cmp); err != nil {
			return Undefined, err
		}
		if undefs > 0 {
			total := int64(len(vals)) + undefs
			if total > maxDenseElems || total > math.MaxInt/sizeValue {
				return Undefined, rt.rangeError("Invalid array length")
			}
			if err := rt.chargeMem(int(undefs * sizeValue)); err != nil {
				return Undefined, err
			}
			out := make([]Value, int(total))
			copy(out, vals)
			for i := len(vals); i < len(out); i++ {
				if err := rt.tick(int64(i)); err != nil {
					return Undefined, err
				}
				out[i] = Undefined
			}
			vals = out
		}
		return rt.newArrayFromSlice(vals).Value(), nil
	})
	m("toReversed", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		if n > maxDenseElems {
			return Undefined, rt.rangeError("Invalid array length")
		}
		if err := rt.chargeMem(int(n) * 32); err != nil {
			return Undefined, err
		}
		out := make([]Value, n)
		for k := int64(0); k < n; k++ {
			v, err := rt.getIdx(o, n-1-k)
			if err != nil {
				return Undefined, err
			}
			out[k] = v
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
		}
		return rt.newArrayFromSlice(out).Value(), nil
	})
	m("with", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		rel, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		idx := rel
		if rel < 0 {
			idx = float64(n) + rel
		}
		if idx >= float64(n) || idx < 0 {
			return Undefined, rt.rangeError("Invalid index : %v", rel)
		}
		if n > maxDenseElems {
			return Undefined, rt.rangeError("Invalid array length")
		}
		if err := rt.chargeMem(int(n) * 32); err != nil {
			return Undefined, err
		}
		out := make([]Value, n)
		for k := int64(0); k < n; k++ {
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
			if k == int64(idx) {
				out[k] = arg(args, 1)
				continue
			}
			v, err := rt.getIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			out[k] = v
		}
		return rt.newArrayFromSlice(out).Value(), nil
	})
	m("splice", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		start, err := rt.relArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		var delCount int64
		var items []Value
		switch len(args) {
		case 0:
		case 1:
			delCount = n - start
		default:
			dc, err := rt.toIntegerOrInfinity(args[1])
			if err != nil {
				return Undefined, err
			}
			delCount = int64(math.Min(math.Max(dc, 0), float64(n-start)))
			items = args[2:]
		}
		ic := int64(len(items))
		if n+ic-delCount > maxSafeInt {
			return Undefined, rt.typeError("Invalid array length")
		}
		// (converting the arguments may have run script that resized the
		// array, so the fast path re-checks the length it captured)
		if fastArray(o) && int64(len(o.elems)) == n && noHoles(o) && n+ic < maxDenseElems && !rt.vm.protoHasIndexed(o) {
			if rt.plainSpecies(o) {
				if err := rt.chargeMem(int(n+ic) * 16); err != nil {
					return Undefined, err
				}
				removed := rt.NewArray(o.elems[start : start+delCount]...)
				ne := make([]Value, 0, n-delCount+ic)
				ne = append(ne, o.elems[:start]...)
				ne = append(ne, items...)
				ne = append(ne, o.elems[start+delCount:]...)
				o.elems = ne
				o.alen = uint32(len(ne))
				return removed.Value(), nil
			}
		}
		a, err := rt.arraySpeciesCreate(o, delCount)
		if err != nil {
			return Undefined, err
		}
		for k := int64(0); k < delCount; k++ {
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
			has, err := rt.hasIdx(o, start+k)
			if err != nil {
				return Undefined, err
			}
			if has {
				v, err := rt.getIdx(o, start+k)
				if err != nil {
					return Undefined, err
				}
				if err := rt.createDataIdx(a, k, v); err != nil {
					return Undefined, err
				}
			}
		}
		if err := rt.setLength(a, delCount); err != nil {
			return Undefined, err
		}
		move := func(from, to int64) error {
			has, err := rt.hasIdx(o, from)
			if err != nil {
				return err
			}
			if has {
				v, err := rt.getIdx(o, from)
				if err != nil {
					return err
				}
				return rt.setIdx(o, to, v)
			}
			return rt.delIdx(o, to)
		}
		if ic < delCount {
			for k := start; k < n-delCount; k++ {
				if err := move(k+delCount, k+ic); err != nil {
					return Undefined, err
				}
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
			}
			for k := n; k > n-delCount+ic; k-- {
				if err := rt.delIdx(o, k-1); err != nil {
					return Undefined, err
				}
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
			}
		} else if ic > delCount {
			for k := n - delCount; k > start; k-- {
				if err := move(k+delCount-1, k+ic-1); err != nil {
					return Undefined, err
				}
				if err := rt.tick(k); err != nil {
					return Undefined, err
				}
			}
		}
		for j, v := range items {
			if err := rt.setIdx(o, start+int64(j), v); err != nil {
				return Undefined, err
			}
		}
		return a.Value(), rt.setLength(o, n-delCount+ic)
	})
	m("toSpliced", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, n, err := rt.thisObjLen(this)
		if err != nil {
			return Undefined, err
		}
		start, err := rt.relArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		var skip int64
		var items []Value
		switch len(args) {
		case 0:
		case 1:
			skip = n - start
		default:
			dc, err := rt.toIntegerOrInfinity(args[1])
			if err != nil {
				return Undefined, err
			}
			skip = int64(math.Min(math.Max(dc, 0), float64(n-start)))
			items = args[2:]
		}
		newLen := n + int64(len(items)) - skip
		if newLen > maxSafeInt {
			return Undefined, rt.typeError("Invalid array length")
		}
		if newLen > maxDenseElems {
			return Undefined, rt.rangeError("Invalid array length")
		}
		if err := rt.chargeMem(int(newLen) * 32); err != nil {
			return Undefined, err
		}
		out := make([]Value, 0, newLen)
		for k := int64(0); k < start; k++ {
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
			v, err := rt.getIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			out = append(out, v)
		}
		out = append(out, items...)
		for k := start + skip; k < n; k++ {
			if err := rt.tick(k); err != nil {
				return Undefined, err
			}
			v, err := rt.getIdx(o, k)
			if err != nil {
				return Undefined, err
			}
			out = append(out, v)
		}
		return rt.newArrayFromSlice(out).Value(), nil
	})
	unscop := rt.newObjectProto(nil)
	for _, n := range []string{"at", "copyWithin", "entries", "fill", "find", "findIndex", "findLast", "findLastIndex", "flat", "flatMap", "includes", "keys", "toReversed", "toSorted", "toSpliced", "values"} {
		unscop.setOwn(wkey(n), valTrue, pDefault)
	}
	ap.setOwn(SymKey(SymUnscopables), unscop.Value(), pConfigurable)
}

// fromAsyncSrc implements Array.fromAsync on top of for-await; it is
// compiled on first use. The helpers are native so that user code cannot
// intercept them.
const fromAsyncSrc = `(function (h) {
  return function fromAsync(C, items, mapfn, thisArg) {
    return (async function () {
      if (mapfn !== undefined && typeof mapfn !== "function") throw new TypeError("Array.fromAsync: mapper is not a function");
      const obj = h.toObject(items);
      const ai = obj[Symbol.asyncIterator], si = obj[Symbol.iterator];
      if (ai != null || si != null) {
        const A = h.isCtor(C) ? new C() : [];
        let k = 0;
        for await (let v of items) {
          if (mapfn !== undefined) v = await h.call(mapfn, thisArg, v, k);
          h.define(A, k, v);
          k++;
        }
        h.setLength(A, k);
        return A;
      }
      const len = h.toLength(obj.length);
      const A = h.isCtor(C) ? new C(len) : new Array(len);
      for (let k = 0; k < len; k++) {
        let v = await obj[k];
        if (mapfn !== undefined) v = await h.call(mapfn, thisArg, v, k);
        h.define(A, k, v);
      }
      h.setLength(A, len);
      return A;
    })();
  };
})`

func (rt *Runtime) fromAsyncImpl() (*Object, error) {
	if rt.fromAsyncFn != nil {
		return rt.fromAsyncFn, nil
	}
	code, err := rt.compileScript("<Array.fromAsync>", fromAsyncSrc)
	if err != nil {
		return nil, err
	}
	factory, err := rt.vm.runCode(code, nil, Undefined, nil, Undefined)
	if err != nil {
		return nil, err
	}
	h := rt.newObjectProto(nil)
	def := func(name string, n int, fn nativeFn) { h.setOwn(wkey(name), rt.newNativeFunc(name, n, fn).Value(), 0) }
	def("toObject", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	def("isCtor", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		return Bool(v.kind == KindObject && v.obj().flags&ofConstructor != 0), nil
	})
	def("call", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		rest := append([]Value(nil), args[min(2, len(args)):]...)
		return rt.callValue(arg(args, 0), arg(args, 1), rest)
	})
	def("define", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return Undefined, rt.typeError("not an object")
		}
		k, err := rt.toPropertyKey(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return Undefined, rt.createDataPropertyOrThrow(o.obj(), k, arg(args, 2))
	})
	def("toLength", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		n, err := rt.toLength(arg(args, 0))
		return Number(float64(n)), err
	})
	def("setLength", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o := arg(args, 0)
		if o.kind != KindObject {
			return Undefined, rt.typeError("not an object")
		}
		return Undefined, rt.setProp(o.obj(), wkey("length"), arg(args, 1))
	})
	fn, err := rt.callValue(factory, Undefined, []Value{h.Value()})
	if err != nil {
		return nil, err
	}
	rt.fromAsyncFn = fn.obj()
	return rt.fromAsyncFn, nil
}
