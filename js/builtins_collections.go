package js

import (
	"hash/maphash"
	"math"
	"math/big"
	"weak"
)

var numHashSeed = maphash.String(maphash.MakeSeed(), "js-map-seed") | 1

func mix64Step(x uint64) uint64 {
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	x *= 0xc4ceb9fe1a85ec53
	return x ^ (x >> 33)
}

func mixHash64(x uint64) uint32 {
	h := uint32(mix64Step(x ^ numHashSeed))
	if h == 0 {
		h = 1
	}
	return h
}

func hashComparable[T comparable](v T) uint32 {
	h64 := maphash.Comparable(strHashSeed, v)
	h := uint32(h64 ^ (h64 >> 32))
	if h == 0 {
		h = 1
	}
	return h
}

func hashBigInt(b *big.Int) uint32 {
	h := uint64(b.Sign()+2) ^ numHashSeed
	for _, w := range b.Bits() {
		h = mix64Step(h ^ uint64(w))
	}
	return mixHash64(h)
}

// hashValue returns a non-zero hash consistent with SameValueZero.
func hashValue(v Value) uint32 {
	switch v.kind {
	case KindString:
		return v.str().hashCode()
	case KindNumber:
		f := v.num
		if f == 0 {
			f = 0
		}
		var bits uint64
		if f != f {
			bits = 0x7ff8000000000000
		} else {
			bits = math.Float64bits(f)
		}
		return mixHash64(bits)
	case KindObject:
		return hashComparable(v.obj())
	case KindSymbol:
		return hashComparable(v.sym())
	case KindBool:
		if v.num != 0 {
			return 0x9e3779b1
		}
		return 0x85ebca77
	case KindUndefined:
		return 0xc2b2ae3d
	case KindNull:
		return 0x27d4eb2f
	case KindBigInt:
		return hashBigInt(v.big())
	default:
		return 1
	}
}

// mapKeyEqual reports whether a and b are equal under SameValueZero.
func mapKeyEqual(a, b Value) bool {
	if a.kind != b.kind {
		return false
	}
	switch a.kind {
	case KindString:
		sa, sb := a.str(), b.str()
		if sa == sb {
			return true
		}
		if sa.left == nil && sb.left == nil {
			return sa.s == sb.s
		}
		return sa.flat() == sb.flat()
	case KindNumber:
		if a.num == b.num {
			return true
		}
		return a.num != a.num && b.num != b.num
	case KindObject:
		return a.obj() == b.obj()
	case KindSymbol:
		return a.sym() == b.sym()
	case KindBool:
		return a.num == b.num
	case KindUndefined, KindNull:
		return true
	case KindBigInt:
		return a.big().Cmp(b.big()) == 0
	default:
		return a.ref == b.ref
	}
}

type mapEntry struct {
	key, val Value
	hash     uint32
	deleted  bool
}

// orderedMap is an insertion-ordered flat open-addressed hash map that
// tolerates mutation during iteration. Active iterators are tracked via
// weak pointers so abandoned iterators (e.g. break from for..of) cannot
// leak memory or retain remap logs.
type orderedMap struct {
	entries []mapEntry
	buckets []int32 // 0 = empty, -1 = tombstone, >0 = entries index + 1
	size    int     // live entries
	used    int     // occupied bucket slots (live + tombstones)
	iters   []weak.Pointer[mapIterState]
}

func newOrderedMap() *orderedMap {
	return &orderedMap{}
}

func nextBucketSize(need int) int {
	n := 4
	for need*10 > n*7 {
		n <<= 1
	}
	return n
}

func (m *orderedMap) get(k Value) (Value, bool) {
	if m.size == 0 {
		return Undefined, false
	}
	h := hashValue(k)
	buckets := m.buckets
	entries := m.entries
	mask := uint32(len(buckets) - 1)
	for slot := h & mask; ; slot = (slot + 1) & mask {
		b := buckets[slot]
		if b == 0 {
			return Undefined, false
		}
		if b > 0 {
			e := &entries[b-1]
			if e.hash == h && mapKeyEqual(e.key, k) {
				return e.val, true
			}
		}
	}
}

func (m *orderedMap) has(k Value) bool {
	if m.size == 0 {
		return false
	}
	h := hashValue(k)
	buckets := m.buckets
	entries := m.entries
	mask := uint32(len(buckets) - 1)
	for slot := h & mask; ; slot = (slot + 1) & mask {
		b := buckets[slot]
		if b == 0 {
			return false
		}
		if b > 0 {
			e := &entries[b-1]
			if e.hash == h && mapKeyEqual(e.key, k) {
				return true
			}
		}
	}
}

func (m *orderedMap) set(k, v Value) bool {
	h := hashValue(k)
	if len(m.buckets) == 0 {
		m.buckets = make([]int32, 4)
	}
	buckets := m.buckets
	entries := m.entries
	mask := uint32(len(buckets) - 1)
	firstTomb := -1
	var slot uint32
	for slot = h & mask; ; slot = (slot + 1) & mask {
		b := buckets[slot]
		if b == 0 {
			break
		}
		if b < 0 {
			if firstTomb < 0 {
				firstTomb = int(slot)
			}
			continue
		}
		e := &entries[b-1]
		if e.hash == h && mapKeyEqual(e.key, k) {
			e.val = v
			return false
		}
	}
	if k.kind == KindNumber && k.num == 0 {
		k = valZero
	}
	if firstTomb >= 0 {
		idx := len(m.entries)
		m.entries = append(m.entries, mapEntry{key: k, val: v, hash: h})
		m.buckets[firstTomb] = int32(idx + 1)
		m.size++
		return true
	}
	if (m.used+1)*10 > len(m.buckets)*7 {
		if len(m.entries) >= 16 && m.size*2 <= len(m.entries) {
			m.compact(m.size + 1)
		} else {
			m.rehash(nextBucketSize(m.size + 1))
		}
		mask = uint32(len(m.buckets) - 1)
		slot = h & mask
		for m.buckets[slot] != 0 {
			slot = (slot + 1) & mask
		}
	}
	idx := len(m.entries)
	m.entries = append(m.entries, mapEntry{key: k, val: v, hash: h})
	m.buckets[slot] = int32(idx + 1)
	m.size++
	m.used++
	return true
}

func (m *orderedMap) delete(k Value) bool {
	if m.size == 0 {
		return false
	}
	h := hashValue(k)
	buckets := m.buckets
	entries := m.entries
	mask := uint32(len(buckets) - 1)
	for slot := h & mask; ; slot = (slot + 1) & mask {
		b := buckets[slot]
		if b == 0 {
			return false
		}
		if b > 0 {
			e := &entries[b-1]
			if e.hash == h && mapKeyEqual(e.key, k) {
				e.deleted = true
				e.key = Value{}
				e.val = Value{}
				e.hash = 0
				if buckets[(slot+1)&mask] == 0 {
					buckets[slot] = 0
					m.used--
				} else {
					buckets[slot] = -1
				}
				m.size--
				if len(m.entries) >= 16 && m.size*2 <= len(m.entries) {
					m.compact(m.size)
				}
				return true
			}
		}
	}
}

func (m *orderedMap) rehash(n int) {
	buckets := make([]int32, n)
	mask := uint32(n - 1)
	used := 0
	for i := range m.entries {
		e := &m.entries[i]
		if e.deleted {
			continue
		}
		slot := e.hash & mask
		for buckets[slot] != 0 {
			slot = (slot + 1) & mask
		}
		buckets[slot] = int32(i + 1)
		used++
	}
	m.buckets = buckets
	m.used = used
}

func (m *orderedMap) pruneIters() {
	w := 0
	for _, wp := range m.iters {
		if it := wp.Value(); it != nil && it.m == m {
			m.iters[w] = wp
			w++
		}
	}
	clear(m.iters[w:])
	m.iters = m.iters[:w]
	if w == 0 && cap(m.iters) > 16 {
		m.iters = nil
	} else if cap(m.iters) > 64 && cap(m.iters) > w*4 {
		ni := make([]weak.Pointer[mapIterState], w, w*2)
		copy(ni, m.iters)
		m.iters = ni
	}
}

func (m *orderedMap) compact(targetSize int) {
	oldLen := len(m.entries)
	var single *mapIterState
	var live []*mapIterState
	if len(m.iters) > 0 {
		w := 0
		for _, wp := range m.iters {
			if it := wp.Value(); it != nil && it.m == m {
				m.iters[w] = wp
				w++
				if single == nil && live == nil {
					single = it
				} else {
					if live == nil {
						live = []*mapIterState{single}
						single = nil
					}
					live = append(live, it)
				}
			}
		}
		clear(m.iters[w:])
		m.iters = m.iters[:w]
		if w == 0 && cap(m.iters) > 16 {
			m.iters = nil
		}
	}
	var remap []int32
	if len(live) > 0 {
		remap = make([]int32, oldLen+1)
	}
	w := 0
	if single != nil {
		oldIdx := single.idx
		for r := 0; r < oldLen; r++ {
			if r == oldIdx {
				single.idx = w
			}
			if !m.entries[r].deleted {
				if w != r {
					m.entries[w] = m.entries[r]
				}
				w++
			}
		}
		if oldIdx >= oldLen {
			single.idx = w
		}
	} else if remap != nil {
		for r := 0; r < oldLen; r++ {
			remap[r] = int32(w)
			if !m.entries[r].deleted {
				if w != r {
					m.entries[w] = m.entries[r]
				}
				w++
			}
		}
		remap[oldLen] = int32(w)
		for _, it := range live {
			if it.idx >= oldLen {
				it.idx = w
			} else {
				it.idx = int(remap[it.idx])
			}
		}
	} else {
		for r := 0; r < oldLen; r++ {
			if !m.entries[r].deleted {
				if w != r {
					m.entries[w] = m.entries[r]
				}
				w++
			}
		}
	}
	if w == 0 {
		if cap(m.entries) > 64 {
			m.entries = nil
		} else {
			clear(m.entries)
			m.entries = m.entries[:0]
		}
		if targetSize > 0 {
			m.buckets = make([]int32, nextBucketSize(targetSize))
		} else {
			m.buckets = nil
		}
		m.used = 0
		return
	}
	if cap(m.entries) > 64 && cap(m.entries) > w*4 {
		ne := make([]mapEntry, w, w*2)
		copy(ne, m.entries[:w])
		m.entries = ne
	} else {
		clear(m.entries[w:oldLen])
		m.entries = m.entries[:w]
	}
	need := w
	if targetSize > need {
		need = targetSize
	}
	m.rehash(nextBucketSize(need))
}

func (m *orderedMap) clear() {
	if m.size == 0 && len(m.entries) == 0 {
		return
	}
	clear(m.entries)
	if cap(m.entries) > 64 {
		m.entries = nil
	} else {
		m.entries = m.entries[:0]
	}
	m.buckets = nil
	m.size = 0
	m.used = 0
	if len(m.iters) > 0 {
		w := 0
		for _, wp := range m.iters {
			if it := wp.Value(); it != nil && it.m == m {
				it.idx = 0
				m.iters[w] = wp
				w++
			}
		}
		clear(m.iters[w:])
		m.iters = m.iters[:w]
		if w == 0 && cap(m.iters) > 16 {
			m.iters = nil
		}
	}
}

type mapIterState struct {
	m   *orderedMap
	idx int
}

func (m *orderedMap) newIter() *mapIterState {
	it := &mapIterState{m: m}
	if len(m.iters) == cap(m.iters) && len(m.iters) > 0 {
		m.pruneIters()
	}
	m.iters = append(m.iters, weak.Make(it))
	return it
}

func (it *mapIterState) close() {
	m := it.m
	if m == nil {
		return
	}
	it.m = nil
	if n := len(m.iters); n > 0 && m.iters[n-1].Value() == it {
		m.iters[n-1] = weak.Pointer[mapIterState]{}
		m.iters = m.iters[:n-1]
		if len(m.iters) == 0 && cap(m.iters) > 16 {
			m.iters = nil
		}
	}
}

func (it *mapIterState) step() (Value, Value, bool) {
	m := it.m
	if m == nil {
		return Undefined, Undefined, false
	}
	entries := m.entries
	for it.idx < len(entries) {
		e := &entries[it.idx]
		it.idx++
		if !e.deleted {
			return e.key, e.val, true
		}
	}
	it.close()
	return Undefined, Undefined, false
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
			val, ok := m.get(k)
			if !ok {
				val = rt.newArray(0).Value()
				m.set(k, val)
				if m.size&0xfff == 0 {
					if err := rt.chargeMem(0x1000 * 128); err != nil {
						return err
					}
				}
			}
			g := val.obj()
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
		v, _ := m.get(arg(args, 0))
		return v, nil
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
		return Bool(m.has(arg(args, 0))), nil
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
		it := m.newIter()
		defer it.close()
		for k, v, ok := it.step(); ok; k, v, ok = it.step() {
			if _, err := rt.call(cb, arg(args, 1), []Value{v, k, this}); err != nil {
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
			st := m.newIter()
			return rt.newNativeIterator(rt.mapIteratorProto, func() (Value, bool, error) {
				k, v, ok := st.step()
				if !ok {
					return Undefined, true, nil
				}
				switch kind {
				case 0:
					return k, false, nil
				case 1:
					return v, false, nil
				}
				return rt.NewArray(k, v).Value(), false, nil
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
		return Bool(m.has(arg(args, 0))), nil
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
		it := m.newIter()
		defer it.close()
		for k, _, ok := it.step(); ok; k, _, ok = it.step() {
			if _, err := rt.call(cb, arg(args, 1), []Value{k, k, this}); err != nil {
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
			st := m.newIter()
			return rt.newNativeIterator(rt.setIteratorProto, func() (Value, bool, error) {
				k, _, ok := st.step()
				if !ok {
					return Undefined, true, nil
				}
				if entries {
					return rt.NewArray(k, k).Value(), false, nil
				}
				return k, false, nil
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
		n := newOrderedMap()
		if m.size == 0 {
			return n, nil
		}
		if m.size >= 1<<12 {
			if err := rt.chargeMem(m.size * 128); err != nil {
				return nil, err
			}
		}
		n.entries = make([]mapEntry, 0, m.size)
		n.buckets = make([]int32, nextBucketSize(m.size))
		mask := uint32(len(n.buckets) - 1)
		cnt := int64(0)
		for i := range m.entries {
			e := &m.entries[i]
			if e.deleted {
				continue
			}
			if err := rt.tick(cnt); err != nil {
				return nil, err
			}
			cnt++
			idx := len(n.entries)
			n.entries = append(n.entries, mapEntry{key: e.key, val: e.val, hash: e.hash})
			slot := e.hash & mask
			for n.buckets[slot] != 0 {
				slot = (slot + 1) & mask
			}
			n.buckets[slot] = int32(idx + 1)
		}
		n.size = len(n.entries)
		n.used = n.size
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
			it := m.newIter()
			defer it.close()
			for k, _, ok := it.step(); ok; k, _, ok = it.step() {
				has, err := otherHas(rt, r, k)
				if err != nil {
					return Undefined, err
				}
				if has {
					if err := setAddCharged(rt, n, k); err != nil {
						return Undefined, err
					}
				}
			}
		} else {
			err := rt.setRecordKeys(r, func(v Value) (bool, error) {
				if m.has(v) {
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
			it := n.newIter()
			defer it.close()
			for k, _, ok := it.step(); ok; k, _, ok = it.step() {
				has, err := otherHas(rt, r, k)
				if err != nil {
					return Undefined, err
				}
				if has {
					n.delete(k)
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
			if m.has(v) {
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
		it := m.newIter()
		defer it.close()
		for k, _, ok := it.step(); ok; k, _, ok = it.step() {
			has, err := otherHas(rt, r, k)
			if err != nil {
				return Undefined, err
			}
			if !has {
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
			if !m.has(v) {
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
			it := m.newIter()
			defer it.close()
			for k, _, ok := it.step(); ok; k, _, ok = it.step() {
				has, err := otherHas(rt, r, k)
				if err != nil {
					return Undefined, err
				}
				if has {
					return valFalse, nil
				}
			}
			return valTrue, nil
		}
		err := rt.setRecordKeys(r, func(v Value) (bool, error) {
			if m.has(v) {
				res = false
				return false, nil
			}
			return true, nil
		})
		return Bool(res), err
	})
}
