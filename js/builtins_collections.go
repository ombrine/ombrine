package js

import "math"

type mapKey struct {
	kind Kind
	s    string
	f    float64
	p    any
}

func keyOf(v Value) mapKey {
	switch v.kind {
	case KindString:
		return mapKey{kind: KindString, s: v.str().flat()}
	case KindNumber:
		f := v.num
		if f == 0 {
			f = 0
		}
		if f != f {
			return mapKey{kind: KindNumber, s: "NaN"}
		}
		return mapKey{kind: KindNumber, f: f}
	case KindBigInt:
		// Compact binary representation avoids O(N^2) base-10 formatting per lookup.
		bi := v.big()
		b := bi.Bytes()
		if bi.Sign() < 0 {
			return mapKey{kind: KindBigInt, f: -1, s: string(b)}
		}
		return mapKey{kind: KindBigInt, s: string(b)}
	case KindBool:
		return mapKey{kind: KindBool, f: v.num}
	case KindUndefined, KindNull:
		return mapKey{kind: v.kind}
	}
	return mapKey{kind: v.kind, p: v.ref}
}

type mapEntry struct {
	key, val   Value
	next, prev *mapEntry
	deleted    bool
}

// orderedMap is an insertion-ordered hash map that tolerates mutation
// during iteration.
type orderedMap struct {
	index map[mapKey]*mapEntry
	head  *mapEntry // sentinel
	tail  *mapEntry
	size  int
}

func newOrderedMap() *orderedMap {
	h := &mapEntry{}
	return &orderedMap{index: map[mapKey]*mapEntry{}, head: h, tail: h}
}

func (m *orderedMap) get(k Value) (*mapEntry, bool) {
	e, ok := m.index[keyOf(k)]
	return e, ok
}

func (m *orderedMap) set(k, v Value) bool {
	mk := keyOf(k)
	if e, ok := m.index[mk]; ok {
		e.val = v
		return false
	}
	if k.kind == KindNumber && k.num == 0 {
		k = Number(0)
	}
	e := &mapEntry{key: k, val: v, prev: m.tail}
	m.tail.next = e
	m.tail = e
	m.index[mk] = e
	m.size++
	return true
}

func (m *orderedMap) delete(k Value) bool {
	mk := keyOf(k)
	e, ok := m.index[mk]
	if !ok {
		return false
	}
	delete(m.index, mk)
	e.deleted = true
	e.prev.next = e.next
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		m.tail = e.prev
	}
	m.size--
	return true
}

func (m *orderedMap) clear() {
	for e := m.head.next; e != nil; {
		n := e.next
		e.deleted = true
		e.next = m.head
		e = n
	}
	m.head.next = nil
	m.tail = m.head
	m.index = map[mapKey]*mapEntry{}
	m.size = 0
}

// liveAfter returns the first live entry after e, a deleted entry whose
// next is nil: e was the tail when it was deleted, so entries appended
// since then are linked from its nearest live predecessor (every live
// entry between that one and e was deleted, and the sentinel head is
// never deleted).
func liveAfter(e *mapEntry) *mapEntry {
	for e.deleted {
		e = e.prev
	}
	return e.next
}

type mapIterState struct {
	m   *orderedMap
	cur *mapEntry
}

func (it *mapIterState) step() *mapEntry {
	if it.m == nil {
		return nil
	}
	e := it.cur.next
	if e == nil && it.cur.deleted {
		e = liveAfter(it.cur)
	}
	for e != nil && e.deleted {
		if e.next == nil {
			e = liveAfter(e)
		} else {
			e = e.next
		}
	}
	if e == nil {
		it.m = nil
		return nil
	}
	if e == it.m.head {
		// cleared: continue from the start
		e = e.next
		for e != nil && e.deleted {
			e = e.next
		}
		if e == nil {
			it.cur = it.m.head
			it.m = nil
			return nil
		}
	}
	it.cur = e
	return e
}

func (rt *Runtime) thisMap(v Value, class objClass, name string) (*orderedMap, error) {
	if v.kind == KindObject && v.obj().class == class {
		if m, ok := v.obj().internal.(*orderedMap); ok {
			return m, nil
		}
	}
	return nil, rt.typeError("Method %s called on incompatible receiver %s", name, rt.v8Str(v))
}

func canBeHeldWeakly(v Value) bool {
	if v.kind == KindObject {
		return true
	}
	return v.kind == KindSymbol && !v.sym().registered
}

func (rt *Runtime) initCollections() {
	// ---- Map ----
	mp := rt.mapProto
	mapCtor := rt.newNativeCtor("Map", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Map requires 'new'")
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.mapProto, classMap)
		if err != nil {
			return Undefined, err
		}
		m := newOrderedMap()
		o.internal = m
		it := arg(args, 0)
		if it.IsNullish() {
			return o.Value(), nil
		}
		adder, err := o.getV(rt, wkey("set"))
		if err != nil {
			return Undefined, err
		}
		if !adder.IsCallable() {
			return Undefined, rt.typeError("'%s' returned for property 'set' of object '#<Map>' is not a function", rt.v8Str(adder))
		}
		fast := adder.obj() == rt.mapSetFn
		err = rt.iterate(it, func(e Value) error {
			if e.kind != KindObject {
				return rt.typeError("Iterator value %s is not an entry object", rt.v8Str(e))
			}
			k, err := e.obj().getV(rt, idxKey(0))
			if err != nil {
				return err
			}
			v, err := e.obj().getV(rt, idxKey(1))
			if err != nil {
				return err
			}
			if fast {
				if m.set(k, v) && m.size&0xfff == 0 {
					return rt.chargeMem(0x1000 * 128)
				}
				return nil
			}
			_, err = rt.call(adder.obj(), o.Value(), []Value{k, v})
			return err
		})
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	}, mp)
	rt.mapCtor = mapCtor
	rt.setGlobal("Map", mapCtor.Value())
	rt.defineGetterSym(mapCtor, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
	rt.defineMethod(mapCtor, "groupBy", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		rt.alloc(allocObject)
		res := &Object{shape: rt.emptyShape, proto: rt.mapProto, class: classMap}
		m := newOrderedMap()
		res.internal = m
		count := 0
		err := rt.groupBy(arg(args, 0), arg(args, 1), false, func(k, v Value) error {
			e, ok := m.get(k)
			if !ok {
				m.set(k, rt.newArray(0).Value())
				e, _ = m.get(k)
				if m.size&0xfff == 0 {
					if err := rt.chargeMem(0x1000 * 128); err != nil {
						return err
					}
				}
			}
			g := e.val.obj()
			if len(g.elems) >= maxDenseElems {
				return rt.rangeError("Invalid array length")
			}
			g.elems = append(g.elems, v)
			g.alen++
			count++
			if count&0xfff == 0 {
				if err := rt.chargeMem(0x1000 * int(sizeValue)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return Undefined, err
		}
		return res.Value(), nil
	})
	rt.defineMethod(mp, "get", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "Map.prototype.get")
		if err != nil {
			return Undefined, err
		}
		if e, ok := m.get(arg(args, 0)); ok {
			return e.val, nil
		}
		return Undefined, nil
	})
	rt.mapSetFn = rt.defineMethod(mp, "set", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "Map.prototype.set")
		if err != nil {
			return Undefined, err
		}
		if m.set(arg(args, 0), arg(args, 1)) && m.size&0xfff == 0 {
			if err := rt.chargeMem(0x1000 * 128); err != nil {
				return Undefined, err
			}
		}
		return this, nil
	})
	rt.defineMethod(mp, "has", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "Map.prototype.has")
		if err != nil {
			return Undefined, err
		}
		_, ok := m.get(arg(args, 0))
		return Bool(ok), nil
	})
	rt.defineMethod(mp, "delete", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "Map.prototype.delete")
		if err != nil {
			return Undefined, err
		}
		return Bool(m.delete(arg(args, 0))), nil
	})
	rt.defineMethod(mp, "clear", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "Map.prototype.clear")
		if err != nil {
			return Undefined, err
		}
		m.clear()
		return Undefined, nil
	})
	rt.defineGetter(mp, "size", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "get Map.prototype.size")
		if err != nil {
			return Undefined, err
		}
		return Int(m.size), nil
	})
	rt.defineMethod(mp, "forEach", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classMap, "Map.prototype.forEach")
		if err != nil {
			return Undefined, err
		}
		cb, err := rt.callbackArg(args, "forEach")
		if err != nil {
			return Undefined, err
		}
		it := &mapIterState{m: m, cur: m.head}
		for e := it.step(); e != nil; e = it.step() {
			if _, err := rt.call(cb, arg(args, 1), []Value{e.val, e.key, this}); err != nil {
				return Undefined, err
			}
		}
		return Undefined, nil
	})
	mapIter := func(kind int) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			m, err := rt.thisMap(this, classMap, "Map iterator")
			if err != nil {
				return Undefined, err
			}
			st := &mapIterState{m: m, cur: m.head}
			return rt.newNativeIterator(rt.mapIteratorProto, func() (Value, bool, error) {
				e := st.step()
				if e == nil {
					return Undefined, true, nil
				}
				switch kind {
				case 0:
					return e.key, false, nil
				case 1:
					return e.val, false, nil
				}
				return rt.NewArray(e.key, e.val).Value(), false, nil
			}).Value(), nil
		}
	}
	rt.defineMethod(mp, "keys", 0, mapIter(0))
	rt.defineMethod(mp, "values", 0, mapIter(1))
	entries := rt.defineMethod(mp, "entries", 0, mapIter(2))
	mp.setOwn(SymKey(SymIterator), entries.Value(), pWritable|pConfigurable)
	mp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Map")), pConfigurable)
	rt.defineNativeIterNext(rt.mapIteratorProto, "Map Iterator")

	// ---- Set ----
	sp := rt.setProto
	setCtor := rt.newNativeCtor("Set", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Set requires 'new'")
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.setProto, classSet)
		if err != nil {
			return Undefined, err
		}
		m := newOrderedMap()
		o.internal = m
		it := arg(args, 0)
		if it.IsNullish() {
			return o.Value(), nil
		}
		adder, err := o.getV(rt, wkey("add"))
		if err != nil {
			return Undefined, err
		}
		if !adder.IsCallable() {
			return Undefined, rt.typeError("'%s' returned for property 'add' of object '#<Set>' is not a function", rt.v8Str(adder))
		}
		fast := adder.obj() == rt.setAddFn
		err = rt.iterate(it, func(v Value) error {
			if fast {
				if m.set(v, Undefined) && m.size&0xfff == 0 {
					return rt.chargeMem(0x1000 * 128)
				}
				return nil
			}
			_, err := rt.call(adder.obj(), o.Value(), []Value{v})
			return err
		})
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	}, sp)
	rt.setCtor = setCtor
	rt.setGlobal("Set", setCtor.Value())
	rt.defineGetterSym(setCtor, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
	rt.setAddFn = rt.defineMethod(sp, "add", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classSet, "Set.prototype.add")
		if err != nil {
			return Undefined, err
		}
		if m.set(arg(args, 0), Undefined) && m.size&0xfff == 0 {
			if err := rt.chargeMem(0x1000 * 128); err != nil {
				return Undefined, err
			}
		}
		return this, nil
	})
	rt.defineMethod(sp, "has", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classSet, "Set.prototype.has")
		if err != nil {
			return Undefined, err
		}
		_, ok := m.get(arg(args, 0))
		return Bool(ok), nil
	})
	rt.defineMethod(sp, "delete", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classSet, "Set.prototype.delete")
		if err != nil {
			return Undefined, err
		}
		return Bool(m.delete(arg(args, 0))), nil
	})
	rt.defineMethod(sp, "clear", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classSet, "Set.prototype.clear")
		if err != nil {
			return Undefined, err
		}
		m.clear()
		return Undefined, nil
	})
	rt.defineGetter(sp, "size", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classSet, "get Set.prototype.size")
		if err != nil {
			return Undefined, err
		}
		return Int(m.size), nil
	})
	rt.defineMethod(sp, "forEach", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		m, err := rt.thisMap(this, classSet, "Set.prototype.forEach")
		if err != nil {
			return Undefined, err
		}
		cb, err := rt.callbackArg(args, "forEach")
		if err != nil {
			return Undefined, err
		}
		it := &mapIterState{m: m, cur: m.head}
		for e := it.step(); e != nil; e = it.step() {
			if _, err := rt.call(cb, arg(args, 1), []Value{e.key, e.key, this}); err != nil {
				return Undefined, err
			}
		}
		return Undefined, nil
	})
	setIter := func(entries bool) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			m, err := rt.thisMap(this, classSet, "Set iterator")
			if err != nil {
				return Undefined, err
			}
			st := &mapIterState{m: m, cur: m.head}
			return rt.newNativeIterator(rt.setIteratorProto, func() (Value, bool, error) {
				e := st.step()
				if e == nil {
					return Undefined, true, nil
				}
				if entries {
					return rt.NewArray(e.key, e.key).Value(), false, nil
				}
				return e.key, false, nil
			}).Value(), nil
		}
	}
	values := rt.defineMethod(sp, "values", 0, setIter(false))
	sp.setOwn(wkey("keys"), values.Value(), pWritable|pConfigurable)
	sp.setOwn(SymKey(SymIterator), values.Value(), pWritable|pConfigurable)
	rt.defineMethod(sp, "entries", 0, setIter(true))
	sp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Set")), pConfigurable)
	rt.defineNativeIterNext(rt.setIteratorProto, "Set Iterator")
	rt.initSetMethods(sp)

	// ---- WeakMap / WeakSet ----
	weak := func(name string, proto *Object, class objClass, isMap bool) {
		ctor := rt.newNativeCtor(name, 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
			if nt == nil {
				return Undefined, rt.typeError("Constructor %s requires 'new'", name)
			}
			o, err := rt.ordinaryCreateFromCtor(nt, proto, class)
			if err != nil {
				return Undefined, err
			}
			o.internal = rt.newWeakMap()
			it := arg(args, 0)
			if it.IsNullish() {
				return o.Value(), nil
			}
			adderName := "add"
			if isMap {
				adderName = "set"
			}
			adder, err := o.getV(rt, wkey(adderName))
			if err != nil {
				return Undefined, err
			}
			if !adder.IsCallable() {
				return Undefined, rt.typeError("'%s' returned for property '%s' of object '#<%s>' is not a function", rt.v8Str(adder), adderName, name)
			}
			err = rt.iterate(it, func(e Value) error {
				if !isMap {
					_, err := rt.call(adder.obj(), o.Value(), []Value{e})
					return err
				}
				if e.kind != KindObject {
					return rt.typeError("Iterator value %s is not an entry object", rt.v8Str(e))
				}
				k, err := e.obj().getV(rt, idxKey(0))
				if err != nil {
					return err
				}
				v, err := e.obj().getV(rt, idxKey(1))
				if err != nil {
					return err
				}
				_, err = rt.call(adder.obj(), o.Value(), []Value{k, v})
				return err
			})
			if err != nil {
				return Undefined, err
			}
			return o.Value(), nil
		}, proto)
		rt.setGlobal(name, ctor.Value())
		get := func(this Value, method string) (*weakMap, error) {
			if this.kind == KindObject && this.obj().class == class {
				if w, ok := this.obj().internal.(*weakMap); ok {
					return w, nil
				}
			}
			return nil, rt.typeError("Method %s.prototype.%s called on incompatible receiver %s", name, method, rt.v8Str(this))
		}
		if isMap {
			rt.defineMethod(proto, "get", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
				w, err := get(this, "get")
				if err != nil {
					return Undefined, err
				}
				k := arg(args, 0)
				if !canBeHeldWeakly(k) {
					return Undefined, nil
				}
				v, _ := w.get(k)
				return v, nil
			})
			rt.defineMethod(proto, "set", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
				w, err := get(this, "set")
				if err != nil {
					return Undefined, err
				}
				k := arg(args, 0)
				if !canBeHeldWeakly(k) {
					return Undefined, rt.typeError("Invalid value used as weak map key")
				}
				rt.wmSet(w, k, arg(args, 1))
				return this, nil
			})
		} else {
			rt.defineMethod(proto, "add", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
				w, err := get(this, "add")
				if err != nil {
					return Undefined, err
				}
				k := arg(args, 0)
				if !canBeHeldWeakly(k) {
					return Undefined, rt.typeError("Invalid value used in weak set")
				}
				rt.wmSet(w, k, Undefined)
				return this, nil
			})
		}
		rt.defineMethod(proto, "has", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			w, err := get(this, "has")
			if err != nil {
				return Undefined, err
			}
			k := arg(args, 0)
			if !canBeHeldWeakly(k) {
				return valFalse, nil
			}
			_, ok := w.get(k)
			return Bool(ok), nil
		})
		rt.defineMethod(proto, "delete", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			w, err := get(this, "delete")
			if err != nil {
				return Undefined, err
			}
			k := arg(args, 0)
			if !canBeHeldWeakly(k) {
				return valFalse, nil
			}
			return Bool(w.delete(k)), nil
		})
		proto.setOwn(SymKey(SymToStringTag), strVal(newFlatString(name)), pConfigurable)
	}
	weak("WeakMap", rt.weakMapProto, classWeakMap, true)
	weak("WeakSet", rt.weakSetProto, classWeakSet, false)

	// ---- WeakRef / FinalizationRegistry ----
	wrp := rt.weakRefProto
	wrc := rt.newNativeCtor("WeakRef", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor WeakRef requires 'new'")
		}
		t := arg(args, 0)
		if !canBeHeldWeakly(t) {
			return Undefined, rt.typeError("WeakRef: invalid target")
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.weakRefProto, classWeakRef)
		if err != nil {
			return Undefined, err
		}
		o.internal = makeWeakRef(t)
		rt.addToKeptObjects(t) // AddToKeptObjects
		return o.Value(), nil
	}, wrp)
	rt.setGlobal("WeakRef", wrc.Value())
	rt.defineMethod(wrp, "deref", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject || this.obj().class != classWeakRef {
			return Undefined, rt.badThis("WeakRef.prototype.deref", this)
		}
		wr, _ := this.obj().internal.(*weakRef)
		if wr == nil {
			return Undefined, nil
		}
		v := wr.value()
		if v.kind != KindUndefined {
			rt.addToKeptObjects(v) // AddToKeptObjects
		}
		return v, nil
	})
	wrp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("WeakRef")), pConfigurable)
	frp := rt.finRegProto
	frc := rt.newNativeCtor("FinalizationRegistry", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor FinalizationRegistry requires 'new'")
		}
		if !arg(args, 0).IsCallable() {
			return Undefined, rt.typeError("FinalizationRegistry: cleanup must be callable")
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.finRegProto, classFinalizationRegistry)
		if err != nil {
			return Undefined, err
		}
		o.internal = &finRegistry{cleanup: arg(args, 0).obj(), cells: map[uint64]*finEntry{}}
		return o.Value(), nil
	}, frp)
	rt.setGlobal("FinalizationRegistry", frc.Value())
	rt.defineMethod(frp, "register", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject || this.obj().class != classFinalizationRegistry {
			return Undefined, rt.badThis("FinalizationRegistry.prototype.register", this)
		}
		t := arg(args, 0)
		if !canBeHeldWeakly(t) {
			return Undefined, rt.typeError("FinalizationRegistry.prototype.register: invalid target")
		}
		if sameValue(t, arg(args, 1)) {
			return Undefined, rt.typeError("FinalizationRegistry.prototype.register: target and holdings must not be same")
		}
		tok := arg(args, 2)
		if !canBeHeldWeakly(tok) && tok.kind != KindUndefined {
			return Undefined, rt.typeError("Invalid unregisterToken ('%s')", rt.v8Str(tok))
		}
		reg, _ := this.obj().internal.(*finRegistry)
		if reg != nil {
			rt.finRegister(reg, this.obj(), t, arg(args, 1), tok)
		}
		return Undefined, nil
	})
	rt.defineMethod(frp, "unregister", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject || this.obj().class != classFinalizationRegistry {
			return Undefined, rt.badThis("FinalizationRegistry.prototype.unregister", this)
		}
		if !canBeHeldWeakly(arg(args, 0)) {
			return Undefined, rt.typeError("Invalid unregisterToken ('%s')", rt.v8Str(arg(args, 0)))
		}
		reg, _ := this.obj().internal.(*finRegistry)
		if reg == nil {
			return valFalse, nil
		}
		removed, err := rt.finUnregister(reg, arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return Bool(removed), nil
	})
	frp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("FinalizationRegistry")), pConfigurable)
}

// setRecord is GetSetRecord's result.
type setRecord struct {
	obj  *Object
	size float64
	has  *Object
	keys *Object
}

func (rt *Runtime) getSetRecord(v Value, method string) (*setRecord, error) {
	if v.kind != KindObject {
		return nil, rt.typeError("%s argument must be an object", method)
	}
	o := v.obj()
	sv, err := o.getV(rt, wkey("size"))
	if err != nil {
		return nil, err
	}
	n, err := rt.ToNumber(sv)
	if err != nil {
		return nil, err
	}
	if n != n {
		return nil, rt.typeError("The .size property is NaN")
	}
	n = toIntegerOrInfinity(n)
	if n < 0 {
		return nil, rt.rangeError("'%s' is an invalid size", numberToString(n))
	}
	has, err := o.getV(rt, wkey("has"))
	if err != nil {
		return nil, err
	}
	if !has.IsCallable() {
		return nil, rt.typeError("string \"has\" is not a function")
	}
	keys, err := o.getV(rt, wkey("keys"))
	if err != nil {
		return nil, err
	}
	if !keys.IsCallable() {
		return nil, rt.typeError("string \"keys\" is not a function")
	}
	return &setRecord{obj: o, size: n, has: has.obj(), keys: keys.obj()}, nil
}

func (rt *Runtime) setRecordKeys(r *setRecord, f func(Value) (bool, error)) error {
	it, err := rt.call(r.keys, r.obj.Value(), nil)
	if err != nil {
		return err
	}
	if it.kind != KindObject {
		return rt.typeError("Result of the keys method is not an object")
	}
	next, err := it.obj().getV(rt, wkey("next"))
	if err != nil {
		return err
	}
	for {
		v, done, err := rt.iterStepValues(it, next)
		if err != nil || done {
			return err
		}
		cont, err := f(v)
		if err != nil {
			return err
		}
		if !cont {
			return rt.iteratorClose(it)
		}
	}
}

func (rt *Runtime) initSetMethods(sp *Object) {
	newSet := func(m *orderedMap) Value {
		rt.alloc(allocObject)
		return (&Object{shape: rt.emptyShape, proto: rt.setProto, class: classSet, internal: m}).Value()
	}
	copyMap := func(rt *Runtime, m *orderedMap) (*orderedMap, error) {
		if m.size >= 1<<12 {
			if err := rt.chargeMem(m.size * 128); err != nil {
				return nil, err
			}
		}
		n := newOrderedMap()
		i := int64(0)
		for e := m.head.next; e != nil; e = e.next {
			if err := rt.tick(i); err != nil {
				return nil, err
			}
			n.set(e.key, Undefined)
			i++
		}
		return n, nil
	}
	op := func(name string, f func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error)) {
		rt.defineMethod(sp, name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			m, err := rt.thisMap(this, classSet, "Set.prototype."+name)
			if err != nil {
				return Undefined, err
			}
			r, err := rt.getSetRecord(arg(args, 0), "Set.prototype."+name)
			if err != nil {
				return Undefined, err
			}
			return f(rt, this, m, r)
		})
	}
	otherHas := func(rt *Runtime, r *setRecord, v Value) (bool, error) {
		res, err := rt.call(r.has, r.obj.Value(), []Value{v})
		return toBoolean(res), err
	}
	setAddCharged := func(rt *Runtime, n *orderedMap, v Value) error {
		prev := n.size
		n.set(v, Undefined)
		if n.size > prev && n.size&0xfff == 0 {
			return rt.chargeMem(0x1000 * 128)
		}
		return nil
	}
	op("union", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		n, err := copyMap(rt, m)
		if err != nil {
			return Undefined, err
		}
		err = rt.setRecordKeys(r, func(v Value) (bool, error) {
			if err := setAddCharged(rt, n, v); err != nil {
				return false, err
			}
			return true, nil
		})
		return newSet(n), err
	})
	op("intersection", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		n := newOrderedMap()
		if float64(m.size) <= r.size {
			it := &mapIterState{m: m, cur: m.head}
			for e := it.step(); e != nil; e = it.step() {
				ok, err := otherHas(rt, r, e.key)
				if err != nil {
					return Undefined, err
				}
				if ok {
					if err := setAddCharged(rt, n, e.key); err != nil {
						return Undefined, err
					}
				}
			}
		} else {
			err := rt.setRecordKeys(r, func(v Value) (bool, error) {
				if _, ok := m.get(v); ok {
					if err := setAddCharged(rt, n, v); err != nil {
						return false, err
					}
				}
				return true, nil
			})
			if err != nil {
				return Undefined, err
			}
		}
		return newSet(n), nil
	})
	op("difference", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		n, err := copyMap(rt, m)
		if err != nil {
			return Undefined, err
		}
		if float64(m.size) <= r.size {
			// over the copy (resultSetData): changes to this set made by
			// other.has do not matter
			it := &mapIterState{m: n, cur: n.head}
			for e := it.step(); e != nil; e = it.step() {
				ok, err := otherHas(rt, r, e.key)
				if err != nil {
					return Undefined, err
				}
				if ok {
					n.delete(e.key)
				}
			}
		} else {
			err := rt.setRecordKeys(r, func(v Value) (bool, error) { n.delete(v); return true, nil })
			if err != nil {
				return Undefined, err
			}
		}
		return newSet(n), nil
	})
	op("symmetricDifference", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		n, err := copyMap(rt, m)
		if err != nil {
			return Undefined, err
		}
		err = rt.setRecordKeys(r, func(v Value) (bool, error) {
			if _, ok := m.get(v); ok {
				n.delete(v)
			} else if err := setAddCharged(rt, n, v); err != nil {
				return false, err
			}
			return true, nil
		})
		return newSet(n), err
	})
	op("isSubsetOf", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		if float64(m.size) > r.size {
			return valFalse, nil
		}
		it := &mapIterState{m: m, cur: m.head}
		for e := it.step(); e != nil; e = it.step() {
			ok, err := otherHas(rt, r, e.key)
			if err != nil {
				return Undefined, err
			}
			if !ok {
				return valFalse, nil
			}
		}
		return valTrue, nil
	})
	op("isSupersetOf", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		if float64(m.size) < r.size {
			return valFalse, nil
		}
		res := true
		err := rt.setRecordKeys(r, func(v Value) (bool, error) {
			if _, ok := m.get(v); !ok {
				res = false
				return false, nil
			}
			return true, nil
		})
		return Bool(res), err
	})
	op("isDisjointFrom", func(rt *Runtime, this Value, m *orderedMap, r *setRecord) (Value, error) {
		res := true
		if float64(m.size) <= r.size {
			it := &mapIterState{m: m, cur: m.head}
			for e := it.step(); e != nil; e = it.step() {
				ok, err := otherHas(rt, r, e.key)
				if err != nil {
					return Undefined, err
				}
				if ok {
					return valFalse, nil
				}
			}
			return valTrue, nil
		}
		err := rt.setRecordKeys(r, func(v Value) (bool, error) {
			if _, ok := m.get(v); ok {
				res = false
				return false, nil
			}
			return true, nil
		})
		return Bool(res), err
	})
}

var _ = math.Inf
