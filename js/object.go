package js

import (
	"hash/maphash"
	"math"
	"sort"
	"strconv"
	"unsafe"
	"weak"

	"browser/js/internal/wtf8"
)

// ---------------------------------------------------------------------------
// Property keys

// PropertyKey is a property name: a string (canonical WTF-8) or a symbol.
type PropertyKey struct {
	name string
	sym  *Symbol
}

// StrKey makes a string property key from a Go string.
func StrKey(s string) PropertyKey { return PropertyKey{name: wtf8.FromGo(s)} }

// SymKey makes a symbol property key.
func SymKey(s *Symbol) PropertyKey { return PropertyKey{sym: s} }

func wkey(s string) PropertyKey { return PropertyKey{name: s} }

func idxKey(i uint32) PropertyKey { return PropertyKey{name: strconv.FormatUint(uint64(i), 10)} }

func numKey(f float64) PropertyKey {
	if f >= 0 && f < 4294967295 && f == math.Trunc(f) {
		return idxKey(uint32(f))
	}
	return PropertyKey{name: numberToString(f)}
}

// IsSymbol reports whether k is a symbol key.
func (k PropertyKey) IsSymbol() bool { return k.sym != nil }

// Symbol returns the symbol (nil for string keys).
func (k PropertyKey) Symbol() *Symbol { return k.sym }

// String returns the key as a Go string (symbols render as Symbol(desc)).
func (k PropertyKey) String() string {
	if k.sym != nil {
		return k.sym.String()
	}
	return wtf8.ToValidUTF8(k.name)
}

// GoString is an alias of String.
func (k PropertyKey) GoString() string { return k.String() }

// Index returns the array index for canonical numeric index strings.
func (k PropertyKey) Index() (uint32, bool) {
	if k.sym != nil {
		return 0, false
	}
	return arrayIndex(k.name)
}

func (k PropertyKey) toValue() Value {
	if k.sym != nil {
		return symVal(k.sym)
	}
	return wstr(k.name)
}

// arrayIndex parses a canonical array index (0 .. 2^32-2).
func arrayIndex(s string) (uint32, bool) {
	n := len(s)
	if n == 0 || n > 10 {
		return 0, false
	}
	c := s[0]
	if c < '0' || c > '9' {
		return 0, false
	}
	if c == '0' {
		return 0, n == 1
	}
	var v uint64
	for i := 0; i < n; i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + uint64(c-'0')
	}
	if v >= 4294967295 {
		return 0, false
	}
	return uint32(v), true
}

func maybeIndex(s string) bool {
	return len(s) > 0 && s[0] >= '0' && s[0] <= '9'
}

// ---------------------------------------------------------------------------
// Descriptors

// PropertyDescriptor is a (possibly partial) property descriptor.
type PropertyDescriptor struct {
	Value                                 Value
	Get, Set                              Value // undefined or callable object
	Writable, Enumerable, Configurable    bool
	HasValue, HasWritable, HasGet, HasSet bool
	HasEnumerable, HasConfigurable        bool
}

func (d *PropertyDescriptor) isAccessor() bool { return d.HasGet || d.HasSet }
func (d *PropertyDescriptor) isData() bool     { return d.HasValue || d.HasWritable }

func dataDesc(v Value, w, e, c bool) PropertyDescriptor {
	return PropertyDescriptor{Value: v, Writable: w, Enumerable: e, Configurable: c,
		HasValue: true, HasWritable: true, HasEnumerable: true, HasConfigurable: true}
}

type propFlags uint8

const (
	pWritable propFlags = 1 << iota
	pEnumerable
	pConfigurable
	pAccessor
	pDeleted
	// pLazy (always with pAccessor): a data property whose value is created
	// on first use (lazyprop.go); the other bits are those of the data
	// property it becomes.
	pLazy
)

const pDefault = pWritable | pEnumerable | pConfigurable

func flagsOf(w, e, c bool) propFlags {
	var f propFlags
	if w {
		f |= pWritable
	}
	if e {
		f |= pEnumerable
	}
	if c {
		f |= pConfigurable
	}
	return f
}

type accessor struct {
	get, set *Object
}

// ---------------------------------------------------------------------------
// Shapes (hidden classes)

type shapeProp struct {
	key   PropertyKey
	flags propFlags
}

type transKey struct {
	key   PropertyKey
	flags propFlags
}

// Shape describes the layout of an object's named properties.
//
// Shapes along a transition chain share one props backing array (like
// V8's descriptor arrays): the first child of a shape whose array has room
// extends it in place (tail marks that the slot after len(props) is taken),
// later siblings copy. A chain of n additions thus costs O(n) memory
// instead of O(n^2). Shapes sharing an array also share its lookup index
// (lin): entry i of the array is the same for all of them, so a key found
// at i is valid for a shape exactly when i < len(props). Dictionary shapes
// always own their array and index.
type Shape struct {
	props []shapeProp
	lin   *shapeLineage
	// trans1 is the first transition (most shapes have one): its key and
	// flags are those of the property it added, trans1.props[len(props)].
	trans1  *Shape
	trans   map[transKey]*Shape // further transitions
	enum    *enumCache
	version uint32
	enumVer uint32 // dictionary shapes: the version enum was built at
	own     int32  // props entries this shape added to the backing array
	deleted int32
	idxKeys int32 // number of array-index keys stored in the shape
	dict    bool
	tail    bool // props[len:len+1] of the backing array belongs to a child
}

// shapeLineage is the lookup index of a props backing array, covering its
// first n entries (built on demand for shapes with more than
// shapeLinearMax props): an open-addressing hash table of entry numbers.
// A Go map[PropertyKey]int costs about 70 bytes per property; this table
// costs 4 to 11.
//
// A table entry is 0 (free) or tag<<shift | (i+1): i is the number of the
// props entry and tag the top 32-shift bits of the key's hash, so that most
// probes are settled without reading the entry. The table has 1<<shift
// entries, more than the props array has (deleted ones included), hence
// i+1 < 1<<shift, and is at most 3/4 full. Entries are never removed: a
// deleted property (dictionary shapes) keeps its table entry, which no key
// matches any more (its props entry is flagged pDeleted), until the table
// is rebuilt.
type shapeLineage struct {
	tab   []uint32
	n     int32 // props entries indexed
	used  int32 // occupied table entries
	shift uint8
}

// shapeLinearMax is the number of props up to which lookup scans them.
const shapeLinearMax = 8

// shapeSeed seeds the hash of string keys (per process).
var shapeSeed = maphash.MakeSeed()

func keyHash(k PropertyKey) uint64 {
	if k.sym != nil {
		return (uint64(k.sym.id) + 1) * 0x9E3779B97F4A7C15
	}
	return maphash.String(shapeSeed, k.name)
}

// find returns the number of the live entry of props with key k among
// the first n, or -1. props is the indexed backing array (or a prefix of
// it: entries n..l.n are read through its capacity).
func (l *shapeLineage) find(props []shapeProp, n int, k PropertyKey) int {
	tab := l.tab
	if len(tab) == 0 {
		return -1
	}
	if int(l.n) > cap(props) {
		return -1 // cannot happen: the table indexes this array
	}
	props = props[:l.n]
	h := keyHash(k)
	shift := l.shift
	mask := uint32(len(tab) - 1)
	tag := uint32(h>>32) >> shift
	for i, probes := uint32(h)&mask, 0; probes < len(tab); i, probes = (i+1)&mask, probes+1 {
		e := tab[i]
		if e == 0 {
			return -1
		}
		if e>>shift != tag {
			continue
		}
		j := int(e&(1<<shift-1)) - 1
		if uint(j) >= uint(len(props)) {
			continue
		}
		if p := &props[j]; p.key.name == k.name && p.key.sym == k.sym && p.flags&pDeleted == 0 {
			if j < n {
				return j
			}
			return -1 // a property of a longer shape sharing the array
		}
	}
	return -1
}

// add indexes props[l.n:] (the entries of the backing array not indexed
// yet).
func (l *shapeLineage) add(props []shapeProp) {
	if (int(l.used)+len(props)-int(l.n)+1)*4 > len(l.tab)*3 || len(props) >= len(l.tab) {
		l.rebuild(props)
		return
	}
	for j := int(l.n); j < len(props); j++ {
		if p := &props[j]; p.flags&pDeleted == 0 {
			l.insert(p.key, j)
		}
	}
	l.n = int32(len(props))
}

// rebuild makes a table for all of props, sized for a few more. (The
// deleted entries of a dictionary count: entry numbers must fit, and
// removeSlot compacts a dictionary that is mostly deleted entries.)
func (l *shapeLineage) rebuild(props []shapeProp) {
	shift := uint8(4)
	for (len(props)+1)*3 > (1<<shift)*2 && shift < 31 {
		shift++ // at most 2/3 full after a rebuild
	}
	l.tab = make([]uint32, 1<<shift)
	l.shift, l.used = shift, 0
	for j := range props {
		if p := &props[j]; p.flags&pDeleted == 0 {
			l.insert(p.key, j)
		}
	}
	l.n = int32(len(props))
}

// insert adds entry j with key k (the table has a free entry).
func (l *shapeLineage) insert(k PropertyKey, j int) {
	h := keyHash(k)
	mask := uint32(len(l.tab) - 1)
	e := uint32(h>>32)>>l.shift<<l.shift | uint32(j+1)
	for i := uint32(h) & mask; ; i = (i + 1) & mask {
		if l.tab[i] == 0 {
			l.tab[i] = e
			l.used++
			return
		}
	}
}

// enumCache lists a (non-dictionary) shape's enumerable string keys, for
// for-in and Object.keys/values/entries (vals are shared: copy them before
// handing them to script). Array-index keys come first, in ascending order
// (OwnPropertyKeys order); the others follow in insertion order.
type enumCache struct {
	keys     []PropertyKey
	vals     []Value
	slots    []int32 // slot of each key
	accessor bool    // some of them are accessors
	nIdx     int     // keys[:nIdx] are the array-index keys
}

func (s *Shape) enumKeys() *enumCache {
	if s.enum == nil {
		s.enum = buildEnumCache(s)
	}
	return s.enum
}

// buildEnumCache lists s's enumerable string keys. keys is never nil.
func buildEnumCache(s *Shape) *enumCache {
	n := 0
	for i := range s.props {
		if p := &s.props[i]; p.flags&(pEnumerable|pDeleted) == pEnumerable && p.key.sym == nil {
			n++
		}
	}
	e := &enumCache{keys: make([]PropertyKey, 0, n), vals: make([]Value, 0, n), slots: make([]int32, 0, n)}
	add := func(i int) {
		p := &s.props[i]
		e.keys = append(e.keys, p.key)
		e.vals = append(e.vals, wstr(p.key.name))
		e.slots = append(e.slots, int32(i))
		if p.flags&pAccessor != 0 {
			e.accessor = true
		}
	}
	listed := func(p *shapeProp) bool {
		return p.flags&(pEnumerable|pDeleted) == pEnumerable && p.key.sym == nil
	}
	isIdx := func(p *shapeProp) (uint32, bool) {
		if s.idxKeys == 0 || !maybeIndex(p.key.name) {
			return 0, false
		}
		return arrayIndex(p.key.name)
	}
	if s.idxKeys > 0 {
		var idx []uint64 // index<<32 | slot
		for i := range s.props {
			if p := &s.props[i]; listed(p) {
				if v, ok := isIdx(p); ok {
					idx = append(idx, uint64(v)<<32|uint64(i))
				}
			}
		}
		sort.Slice(idx, func(a, b int) bool { return idx[a] < idx[b] })
		for _, v := range idx {
			add(int(uint32(v)))
		}
		e.nIdx = len(idx)
	}
	for i := range s.props {
		if p := &s.props[i]; listed(p) {
			if _, ok := isIdx(p); !ok {
				add(i)
			}
		}
	}
	return e
}

// noEnumerables reports whether o (an ordinary object) has no enumerable
// string-keyed own properties.
func (o *Object) noEnumerables() bool {
	if o.flags&ofExotic != 0 {
		return false
	}
	for i := range o.elems {
		if o.elems[i].kind != kindEmpty {
			return false
		}
	}
	for _, p := range o.shape.props {
		if p.flags&(pEnumerable|pDeleted) == pEnumerable && p.key.sym == nil {
			return false
		}
	}
	return true
}

const maxShapeTransitions = 64

func newRootShape() *Shape { return &Shape{} }

func (s *Shape) lookup(k PropertyKey) int {
	n := len(s.props)
	if n > shapeLinearMax {
		return s.indexed().find(s.props, n, k)
	}
	for i := n - 1; i >= 0; i-- {
		p := &s.props[i]
		if p.key.name == k.name && p.key.sym == k.sym && p.flags&pDeleted == 0 {
			return i
		}
	}
	return -1
}

// indexed returns s's lineage with its index covering all of s.props.
func (s *Shape) indexed() *shapeLineage {
	l := s.lin
	if l == nil {
		l = &shapeLineage{}
		s.lin = l
	}
	if int(l.n) < len(s.props) {
		l.add(s.props)
	}
	return l
}

// withProp returns the shape after adding key (non-dict shapes).
func (s *Shape) withProp(k PropertyKey, f propFlags) *Shape {
	n := len(s.props)
	if c := s.trans1; c != nil {
		if p := &c.props[n]; p.flags == f && p.key.name == k.name && p.key.sym == k.sym {
			return c
		}
		if s.trans != nil {
			if ns, ok := s.trans[transKey{k, f}]; ok {
				return ns
			}
		}
	}
	ns := &Shape{idxKeys: s.idxKeys}
	if !s.tail && n < cap(s.props) {
		// extend the shared backing array in place
		s.tail = true
		ns.props = s.props[:n+1]
		ns.lin = s.lin
		ns.own = 1
	} else {
		c := n + 1
		if n >= 4 {
			c += n / 2
		} else {
			c += 2
		}
		ns.props = make([]shapeProp, n+1, c)
		copy(ns.props, s.props)
		ns.own = int32(n + 1)
	}
	ns.props[n] = shapeProp{k, f}
	if k.sym == nil && maybeIndex(k.name) {
		if _, ok := arrayIndex(k.name); ok {
			ns.idxKeys++
		}
	}
	if s.trans1 == nil {
		s.trans1 = ns
	} else {
		if s.trans == nil {
			s.trans = make(map[transKey]*Shape)
		}
		if len(s.trans) < 255 {
			s.trans[transKey{k, f}] = ns
		}
	}
	return ns
}

// hasTransition reports whether adding k with flags f to s leads to a
// shape that exists already.
func (s *Shape) hasTransition(k PropertyKey, f propFlags) bool {
	c := s.trans1
	if c == nil {
		return false
	}
	if p := &c.props[len(s.props)]; p.flags == f && p.key.name == k.name && p.key.sym == k.sym {
		return true
	}
	return s.trans[transKey{k, f}] != nil
}

func (s *Shape) toDict() *Shape {
	ns := &Shape{dict: true, props: make([]shapeProp, 0, len(s.props)+4), idxKeys: s.idxKeys}
	for _, p := range s.props {
		if p.flags&pDeleted == 0 {
			ns.props = append(ns.props, p)
		}
	}
	ns.own = int32(cap(ns.props))
	return ns
}

// ---------------------------------------------------------------------------
// Objects

type objClass uint8

const (
	classObject objClass = iota
	classArray
	classFunction
	classError
	classBoolean
	classNumber
	classString
	classSymbol
	classBigInt
	classDate
	classRegExp
	classMap
	classSet
	classWeakMap
	classWeakSet
	classWeakRef
	classFinalizationRegistry
	classPromise
	classArguments
	classArrayBuffer
	classTypedArray
	classDataView
	classGenerator
	classAsyncGenerator
	classProxy
	classHost
	classIterator
	classForInIterator
)

type objFlags uint16

const (
	ofNonExtensible objFlags = 1 << iota
	ofCallable
	ofConstructor
	ofLengthRO  // array length non-writable
	ofNoElems   // index properties must live in the shape
	ofClassCtor // class constructor (throws when called without new)
	ofHTMLDDA   // [[IsHTMLDDA]] (document.all): typeof "undefined", falsy, == null
	ofImmutableProto
	ofInline2      // allocated with 2 inline slots (newObjectSlots) or elements (newArrayLit)
	ofInline4      // allocated with 4 inline slots or elements
	ofCtorLast     // host class prototype: "constructor" listed after its members (see Class.ConstructorLast)
	ofKeyOrder     // string keys listed in a registered order (keyorder.go)
	ofProtoWatched // Array.prototype / Object.prototype watched by Runtime.noIndexedProto
	ofExotic       // o.ex != nil (kept in Cache Line 1 with class/flags/alen)
)

// Objects with few named properties are allocated together with their
// slots storage (one allocation instead of two).
type (
	objInline2 struct {
		o Object
		a [2]Value
	}
	objInline4 struct {
		o Object
		a [4]Value
	}
)

// newObjectSlots returns an ordinary object with room for n named
// properties.
func newObjectSlots(shape *Shape, proto *Object, n int) *Object {
	var o *Object
	switch {
	case n <= 0:
		return &Object{shape: shape, proto: proto}
	case n <= 2:
		x := &objInline2{}
		o = &x.o
		o.slots = x.a[:0]
		o.flags = ofInline2
	case n <= 4:
		x := &objInline4{}
		o = &x.o
		o.slots = x.a[:0]
		o.flags = ofInline4
	default:
		o = &Object{slots: make([]Value, 0, n)}
	}
	o.shape, o.proto = shape, proto
	return o
}

// deadInlineSlots is the size of an object's inline slots storage that
// its slots no longer use (they outgrew it), for memory accounting.
func (o *Object) deadInlineSlots() int64 {
	var n int64
	switch {
	case o.flags&ofInline2 != 0:
		n = 2
	case o.flags&ofInline4 != 0:
		n = 4
	default:
		return 0
	}
	// the inline storage holds the slots, or an array literal's elements
	// (newArrayLit)
	inline := uintptr(unsafe.Pointer(o)) + unsafe.Sizeof(Object{})
	if cap(o.slots) > 0 && uintptr(unsafe.Pointer(unsafe.SliceData(o.slots))) == inline {
		return 0
	}
	if cap(o.elems) > 0 && uintptr(unsafe.Pointer(unsafe.SliceData(o.elems))) == inline {
		return 0
	}
	return n * int64(unsafe.Sizeof(Value{}))
}

type privEntry struct {
	name  *privateName
	value Value
	kind  uint8 // 0 field, 1 method, 2 accessor
	get   *Object
	set   *Object
}

// Object is a JavaScript object.
// Hot fields (shape, slots, elems, class, flags, alen) are packed into the
// first 64-byte cache line (offsets 0..63); colder fields follow in CL2.
type Object struct {
	shape    *Shape
	slots    []Value
	elems    []Value
	class    objClass
	flags    objFlags
	alen     uint32 // array length
	proto    *Object
	fn       *funcData
	internal any
	ex       exotic
	x        *objExtra // rarely used state, allocated on demand
}

// setExotic attaches (or clears) exotic internal-method hooks and keeps
// the Cache-Line-1 ofExotic flag in sync with o.ex != nil.
func (o *Object) setExotic(ex exotic) {
	o.ex = ex
	if ex != nil {
		o.flags |= ofExotic
	} else {
		o.flags &^= ofExotic
	}
}

// objExtra holds the object state most objects do not have, so that
// Object stays small.
type objExtra struct {
	primitive Value // [[BooleanData]], [[NumberData]], [[StringData]], [[DateValue]], ...
	host      any
	priv      []privEntry
	eph       map[weak.Pointer[weakMap]]Value // WeakMap/WeakSet entries keyed by this object
}

// ext returns the object's extra state, allocating it.
func (o *Object) ext() *objExtra {
	if o.x == nil {
		o.x = &objExtra{}
	}
	return o.x
}

// prim returns the wrapped primitive (undefined if none).
func (o *Object) prim() Value {
	if o.x == nil {
		return Value{}
	}
	return o.x.primitive
}

// privs returns the private elements.
func (o *Object) privs() []privEntry {
	if o.x == nil {
		return nil
	}
	return o.x.priv
}

// exotic implements non-ordinary internal methods.
type exotic interface {
	getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error)
	defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error)
	has(rt *Runtime, o *Object, k PropertyKey) (bool, error)
	get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error)
	set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error)
	del(rt *Runtime, o *Object, k PropertyKey) (bool, error)
	keys(rt *Runtime, o *Object) ([]PropertyKey, error)
}

func (o *Object) isCallable() bool { return o.flags&ofCallable != 0 }

func (o *Object) isConstructor() bool { return o.flags&ofConstructor != 0 }

func (o *Object) extensible() bool { return o.flags&ofNonExtensible == 0 }

func (o *Object) isArray() bool { return o.class == classArray }

func (o *Object) arrayLen() uint32 { return o.alen }

// Value returns the object as a Value.
func (o *Object) Value() Value {
	if o == nil {
		return Null
	}
	return Value{kind: KindObject, ref: o}
}

// Host returns the Go value attached with NewHostObject (nil otherwise).
func (o *Object) Host() any {
	if o == nil {
		return nil
	}
	if o.x == nil {
		return nil
	}
	return o.x.host
}

// SetHost attaches a Go value to the object.
func (o *Object) SetHost(h any) {
	if o != nil {
		o.ext().host = h
	}
}

// Prototype returns the [[Prototype]] (ordinary objects).
func (o *Object) Prototype() *Object {
	if o == nil {
		return nil
	}
	return o.proto
}

// ---------------------------------------------------------------------------
// Raw storage helpers (ordinary objects)

// findOwn locates an own property in ordinary storage. Returns
// (elemIndex>=0) or (slot>=0).
func (o *Object) findElem(k PropertyKey) (int, bool) {
	if len(o.elems) == 0 || k.sym != nil || !maybeIndex(k.name) {
		return -1, false
	}
	i, ok := arrayIndex(k.name)
	if !ok || int64(i) >= int64(len(o.elems)) {
		return -1, false
	}
	if o.elems[i].kind == kindEmpty {
		return -1, false
	}
	return int(i), true
}

// getOwnDataNoSide reads an own data property without invoking accessors.
func (o *Object) getOwnDataNoSide(k PropertyKey) (Value, bool) {
	if i, ok := o.findElem(k); ok {
		return o.elems[i], true
	}
	if s := o.shape.lookup(k); s >= 0 {
		if f := o.shape.props[s].flags; f&pAccessor != 0 {
			if f&pLazy == 0 || o.forceLazy(s) != nil {
				return Undefined, false
			}
		}
		return o.slots[s], true
	}
	return Undefined, false
}

func (o *Object) ordinaryGetOwn(k PropertyKey) (PropertyDescriptor, bool) {
	if i, ok := o.findElem(k); ok {
		return dataDesc(o.elems[i], true, true, true), true
	}
	if o.class == classArray && k.sym == nil && k.name == "length" {
		return dataDesc(Number(float64(o.alen)), o.flags&ofLengthRO == 0, false, false), true
	}
	s := o.shape.lookup(k)
	if s < 0 {
		return PropertyDescriptor{}, false
	}
	p := o.shape.props[s]
	if p.flags&pAccessor != 0 {
		if a := o.accessorAt(s); a != nil {
			d := PropertyDescriptor{HasGet: true, HasSet: true, HasEnumerable: true, HasConfigurable: true,
				Enumerable: p.flags&pEnumerable != 0, Configurable: p.flags&pConfigurable != 0}
			if a.get != nil {
				d.Get = a.get.Value()
			}
			if a.set != nil {
				d.Set = a.set.Value()
			}
			return d, true
		}
		p = o.shape.props[s] // was a lazy data property
	}
	return dataDesc(o.slots[s], p.flags&pWritable != 0, p.flags&pEnumerable != 0, p.flags&pConfigurable != 0), true
}

// invalidateWatchedProto clears the runtime's noIndexedProto protector
// when a watched intrinsic prototype (Array.prototype or Object.prototype)
// gains an indexed property, exotic hooks, or a changed prototype.
func (o *Object) invalidateWatchedProto() {
	if o.flags&ofProtoWatched != 0 {
		if rt, ok := o.internal.(*Runtime); ok {
			rt.noIndexedProto = false
		}
	}
}

// addSlot appends a new named property to the shape.
func (o *Object) addSlot(k PropertyKey, f propFlags, v Value) {
	if o.flags&ofProtoWatched != 0 && k.sym == nil && maybeIndex(k.name) {
		if _, ok := arrayIndex(k.name); ok {
			o.invalidateWatchedProto()
		}
	}
	sh := o.shape
	if sh.dict {
		// (the lookup index, if there is one, catches up at the next lookup)
		sh.props = append(sh.props, shapeProp{k, f})
		sh.own = int32(cap(sh.props))
		sh.version++
		if k.sym == nil && maybeIndex(k.name) {
			if _, ok := arrayIndex(k.name); ok {
				sh.idxKeys++
			}
		}
		o.slots = append(o.slots, v)
		return
	}
	if len(sh.props) >= maxShapeTransitions {
		o.shape = sh.toDict()
		o.addSlot(k, f, v)
		return
	}
	o.shape = sh.withProp(k, f)
	o.slots = append(o.slots, v)
}

// keyedDictProps is the number of named properties above which a keyed
// store (o[k] = v) that would create a new, uncached shape turns the
// object into a dictionary instead (V8 does the same past ~12
// out-of-object properties added by keyed stores). Objects used as maps
// (o[id] = x with ever new keys) otherwise allocate a shape per added key,
// copy the props array on every sibling transition and rebuild its lookup
// index (several GB per run on discord.com).
const keyedDictProps = 16

// noteKeyedAdd is called before a keyed store of k into o: when the store
// would add a named property along a transition no other object took yet,
// o becomes a dictionary. Representation only: no observable change.
func (o *Object) noteKeyedAdd(k PropertyKey) {
	sh := o.shape
	if sh.dict || len(sh.props) < keyedDictProps || o.class != classObject || o.ex != nil || !o.extensible() {
		return
	}
	if k.sym == nil && maybeIndex(k.name) {
		if _, ok := arrayIndex(k.name); ok {
			return
		}
	}
	if sh.hasTransition(k, pDefault) {
		return
	}
	if sh.lookup(k) >= 0 {
		return
	}
	o.shape = sh.toDict()
}

// ensureDict converts the object's shape to an owned dictionary shape.
func (o *Object) ensureDict() {
	if o.shape.dict {
		return
	}
	o.shape = o.shape.toDict()
}

func (o *Object) setSlotFlags(s int, f propFlags) {
	if o.shape.props[s].flags == f {
		return
	}
	o.ensureDict()
	o.shape.props[s].flags = f
	o.shape.version++
}

func (o *Object) removeSlot(s int) {
	o.ensureDict()
	sh := o.shape
	k := sh.props[s].key
	if k.sym == nil && maybeIndex(k.name) {
		if _, ok := arrayIndex(k.name); ok {
			sh.idxKeys--
		}
	}
	// (the lookup index keeps its entry, which matches no key any more)
	sh.props[s].flags = pDeleted
	sh.props[s].key = PropertyKey{}
	o.slots[s] = Undefined
	sh.deleted++
	sh.version++
	if sh.deleted > 16 && int(sh.deleted) > len(sh.props)/2 {
		// compact
		np := make([]shapeProp, 0, len(sh.props)-int(sh.deleted))
		ns := make([]Value, 0, len(sh.props)-int(sh.deleted))
		for i, p := range sh.props {
			if p.flags&pDeleted == 0 {
				np = append(np, p)
				ns = append(ns, o.slots[i])
			}
		}
		nsh := &Shape{dict: true, props: np, idxKeys: sh.idxKeys, version: sh.version + 1, own: int32(cap(np))}
		o.shape = nsh
		o.slots = ns
	}
}

// canUseElems reports whether index i may be stored densely.
func (o *Object) elemsOK(i uint32) bool {
	if o.flags&ofNoElems != 0 {
		return false
	}
	n := uint32(len(o.elems))
	if i < n {
		return true
	}
	if o.shape.idxKeys > 0 && o.shape.lookup(idxKey(i)) >= 0 {
		return false
	}
	return i <= n+1024 && i <= 2*n+64 && i < maxDenseElems
}

const maxDenseElems = 1 << 27

// setElem stores a value densely (caller checked elemsOK).
func (rt *Runtime) setElem(o *Object, i uint32, v Value) error {
	if o.flags&ofProtoWatched != 0 {
		o.invalidateWatchedProto()
	}
	n := uint32(len(o.elems))
	if i < n {
		o.elems[i] = v
		return nil
	}
	if i >= uint32(cap(o.elems)) {
		newCap := int(i)*2 + 4
		if newCap > maxDenseElems {
			newCap = int(i) + 1
		}
		if err := rt.chargeMem((newCap - cap(o.elems)) * 32); err != nil {
			return err
		}
		ne := make([]Value, n, newCap)
		copy(ne, o.elems)
		o.elems = ne
	}
	o.elems = o.elems[:i+1]
	for j := n; j < i; j++ {
		o.elems[j] = empty
	}
	o.elems[i] = v
	return nil
}

// moveElemsToShape migrates dense elements into the shape so that index
// properties can carry non-default attributes.
func (o *Object) moveElemsToShape() {
	if o.flags&ofNoElems != 0 {
		return
	}
	o.flags |= ofNoElems
	if len(o.elems) == 0 {
		o.elems = nil
		return
	}
	elems := o.elems
	o.elems = nil
	o.ensureDict()
	// index keys must come first in key order; ownKeys sorts them anyway
	for i, v := range elems {
		if v.kind != kindEmpty {
			o.addSlot(idxKey(uint32(i)), pDefault, v)
		}
	}
}

// ---------------------------------------------------------------------------
// Internal methods (dispatching)

func (o *Object) getOwnProperty(rt *Runtime, k PropertyKey) (PropertyDescriptor, bool, error) {
	if o.flags&ofExotic != 0 {
		return o.ex.getOwn(rt, o, k)
	}
	d, ok := o.ordinaryGetOwn(k)
	return d, ok, nil
}

func (o *Object) defineOwnProperty(rt *Runtime, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if o.flags&ofExotic != 0 {
		return o.ex.defineOwn(rt, o, k, d)
	}
	return rt.ordinaryDefineOwn(o, k, d)
}

func (o *Object) hasProperty(rt *Runtime, k PropertyKey) (bool, error) {
	for obj := o; obj != nil; obj = obj.proto {
		if obj.flags&ofExotic != 0 {
			return obj.ex.has(rt, obj, k)
		}
		if _, ok := obj.findElem(k); ok {
			return true, nil
		}
		if obj.shape.lookup(k) >= 0 {
			return true, nil
		}
		if obj.class == classArray && k.sym == nil && k.name == "length" {
			return true, nil
		}
	}
	return false, nil
}

func (o *Object) hasOwnProperty(rt *Runtime, k PropertyKey) (bool, error) {
	if o.flags&ofExotic != 0 {
		_, ok, err := o.ex.getOwn(rt, o, k)
		return ok, err
	}
	return o.ordinaryHasOwn(k), nil
}

// ordinaryHasOwn reports whether ordinaryGetOwn would find k, without
// building the descriptor (nor a lazy property's functions).
func (o *Object) ordinaryHasOwn(k PropertyKey) bool {
	if _, ok := o.findElem(k); ok {
		return true
	}
	if o.class == classArray && k.sym == nil && k.name == "length" {
		return true
	}
	return o.shape.lookup(k) >= 0
}

func (o *Object) get(rt *Runtime, k PropertyKey, recv Value) (Value, error) {
	for obj := o; obj != nil; obj = obj.proto {
		if obj.flags&ofExotic != 0 {
			return obj.ex.get(rt, obj, k, recv)
		}
		if i, ok := obj.findElem(k); ok {
			return obj.elems[i], nil
		}
		if s := obj.shape.lookup(k); s >= 0 {
			if obj.shape.props[s].flags&pAccessor != 0 {
				if a := obj.accessorAt(s); a != nil {
					if a.get == nil {
						return Undefined, nil
					}
					return rt.call(a.get, recv, nil)
				}
			}
			return obj.slots[s], nil
		}
		if obj.class == classArray && k.sym == nil && k.name == "length" {
			return Number(float64(obj.alen)), nil
		}
	}
	return Undefined, nil
}

// getV gets with receiver = o.
func (o *Object) getV(rt *Runtime, k PropertyKey) (Value, error) {
	return o.get(rt, k, o.Value())
}

func (o *Object) set(rt *Runtime, k PropertyKey, v Value, recv Value) (bool, error) {
	if o.flags&ofExotic != 0 {
		return o.ex.set(rt, o, k, v, recv)
	}
	return rt.ordinarySet(o, k, v, recv)
}

func (o *Object) deleteProp(rt *Runtime, k PropertyKey) (bool, error) {
	if o.flags&ofExotic != 0 {
		return o.ex.del(rt, o, k)
	}
	return o.ordinaryDelete(k), nil
}

func (o *Object) ownKeys(rt *Runtime) ([]PropertyKey, error) {
	if o.flags&ofExotic != 0 {
		return o.ex.keys(rt, o)
	}
	return o.ordinaryOwnKeys(), nil
}

func (o *Object) getPrototypeOf(rt *Runtime) (*Object, error) {
	if p, ok := o.ex.(*proxyHandler); ok {
		return p.getPrototypeOf(rt, o)
	}
	if h, m := o.metaOf(); m != nil {
		return h.metaGetPrototypeOf(rt, o)
	}
	return o.proto, nil
}

func (o *Object) setPrototypeOf(rt *Runtime, proto *Object) (bool, error) {
	if p, ok := o.ex.(*proxyHandler); ok {
		return p.setPrototypeOf(rt, o, proto)
	}
	if h, m := o.metaOf(); m != nil {
		return h.metaSetPrototypeOf(rt, o, proto)
	}
	return o.ordinarySetPrototypeOf(proto), nil
}

func (o *Object) ordinarySetPrototypeOf(proto *Object) bool {
	if o.proto == proto {
		return true
	}
	if !o.extensible() || o.flags&ofImmutableProto != 0 {
		return false
	}
	for p, depth := proto, 0; p != nil && depth < 10000; p, depth = p.proto, depth+1 {
		if p == o {
			return false
		}
		if p.ex != nil {
			if _, ok := p.ex.(*proxyHandler); ok {
				break
			}
			if h, ok := p.ex.(*hostExotic); ok && h.meta != nil {
				break
			}
		}
	}
	o.proto = proto
	if o.flags&ofProtoWatched != 0 {
		o.invalidateWatchedProto()
	}
	return true
}

func (o *Object) isExtensibleM(rt *Runtime) (bool, error) {
	if p, ok := o.ex.(*proxyHandler); ok {
		return p.isExtensible(rt, o)
	}
	if h, m := o.metaOf(); m != nil {
		return h.metaIsExtensible(rt)
	}
	return o.extensible(), nil
}

func (o *Object) preventExtensions(rt *Runtime) (bool, error) {
	if p, ok := o.ex.(*proxyHandler); ok {
		return p.preventExtensions(rt, o)
	}
	if h, m := o.metaOf(); m != nil {
		return h.metaPreventExtensions(rt, o)
	}
	if o.class == classTypedArray {
		// fixed length typed arrays: fine
	}
	if h, ok := o.ex.(*hostExotic); ok {
		if dh, ok := h.hooks.(HostDefineHooks); ok {
			if ok, err := h.hookPreventExtensions(rt, dh); err != nil || !ok {
				return ok, err
			}
		}
	}
	o.flags |= ofNonExtensible
	return true, nil
}

// ---------------------------------------------------------------------------
// Ordinary implementations

func (o *Object) ordinaryDelete(k PropertyKey) bool {
	if i, ok := o.findElem(k); ok {
		if i == len(o.elems)-1 {
			o.elems = o.elems[:i]
		} else {
			o.elems[i] = empty
		}
		return true
	}
	if o.class == classArray && k.sym == nil && k.name == "length" {
		return false
	}
	s := o.shape.lookup(k)
	if s < 0 {
		return true
	}
	if o.shape.props[s].flags&pConfigurable == 0 {
		return false
	}
	o.removeSlot(s)
	return true
}

func (o *Object) ordinaryOwnKeys() []PropertyKey {
	n := len(o.shape.props) + len(o.elems)
	keys := make([]PropertyKey, 0, n+1)
	for i, v := range o.elems {
		if v.kind != kindEmpty {
			keys = append(keys, idxKey(uint32(i)))
		}
	}
	sh := o.shape
	if sh.idxKeys > 0 {
		var idx []uint32
		for _, p := range sh.props {
			if p.flags&pDeleted == 0 && p.key.sym == nil {
				if i, ok := arrayIndex(p.key.name); ok {
					idx = append(idx, i)
				}
			}
		}
		if len(o.elems) > 0 {
			for i, v := range o.elems {
				if v.kind != kindEmpty {
					idx = append(idx, uint32(i))
				}
			}
			keys = keys[:0]
		}
		sort.Slice(idx, func(a, b int) bool { return idx[a] < idx[b] })
		for _, i := range idx {
			keys = append(keys, idxKey(i))
		}
	}
	if o.class == classArray {
		keys = append(keys, wkey("length"))
	}
	ctorAt := -1 // ofCtorLast: the props index before which "constructor" is listed
	if o.flags&ofCtorLast != 0 {
		// alen (an array's length) holds the index for these host objects
		if s := sh.lookup(wkey("constructor")); s >= 0 && s < int(o.alen) {
			ctorAt = int(o.alen)
		}
	}
	strStart := len(keys)
	for i, p := range sh.props {
		if i == ctorAt {
			keys = append(keys, wkey("constructor"))
		}
		if p.flags&pDeleted != 0 || p.key.sym != nil {
			continue
		}
		if ctorAt >= 0 && p.key == wkey("constructor") {
			continue
		}
		if sh.idxKeys > 0 {
			if _, ok := arrayIndex(p.key.name); ok {
				continue
			}
		}
		keys = append(keys, p.key)
	}
	if ctorAt >= len(sh.props) {
		keys = append(keys, wkey("constructor"))
	}
	if o.flags&ofKeyOrder != 0 {
		o.applyKeyOrder(keys[strStart:])
	}
	for _, p := range sh.props {
		if p.flags&pDeleted == 0 && p.key.sym != nil {
			keys = append(keys, p.key)
		}
	}
	return keys
}

func (rt *Runtime) ordinarySet(o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	// fast path: own writable data property, receiver is o
	if recv.kind == KindObject && recv.ref == o {
		if i, ok := o.findElem(k); ok {
			o.elems[i] = v
			return true, nil
		}
		if s := o.shape.lookup(k); s >= 0 {
			f := o.shape.props[s].flags
			if f&pAccessor == 0 {
				if f&pWritable == 0 {
					return false, nil
				}
				o.slots[s] = v
				return true, nil
			}
			if f&pLazy != 0 && o.slots[s].kind == kindAccessor {
				// a lazy data property: its value is not needed
				if f&pWritable == 0 {
					return false, nil
				}
				o.setLazyData(s, v)
				return true, nil
			}
		}
	}
	// walk the prototype chain looking for the property
	var ownDesc PropertyDescriptor
	found := false
	for obj := o; obj != nil; {
		if obj.ex != nil {
			if obj != o {
				return obj.ex.set(rt, obj, k, v, recv)
			}
			d, ok, err := obj.ex.getOwn(rt, obj, k)
			if err != nil {
				return false, err
			}
			if ok {
				ownDesc, found = d, true
				break
			}
		} else if d, ok := obj.ordinaryGetOwn(k); ok {
			ownDesc, found = d, true
			break
		}
		p, err := obj.getPrototypeOf(rt)
		if err != nil {
			return false, err
		}
		obj = p
	}
	if !found {
		ownDesc = dataDesc(Undefined, true, true, true)
	}
	if ownDesc.isAccessor() {
		if ownDesc.Set.kind != KindObject {
			return false, nil
		}
		_, err := rt.call(ownDesc.Set.obj(), recv, []Value{v})
		return err == nil, err
	}
	if !ownDesc.Writable {
		return false, nil
	}
	if recv.kind != KindObject {
		return false, nil
	}
	ro := recv.obj()
	// receiver's own property
	var existing PropertyDescriptor
	var has bool
	if ro.ex != nil {
		d, ok, err := ro.ex.getOwn(rt, ro, k)
		if err != nil {
			return false, err
		}
		existing, has = d, ok
	} else {
		existing, has = ro.ordinaryGetOwn(k)
	}
	if has {
		if existing.isAccessor() || !existing.Writable {
			return false, nil
		}
		return ro.defineOwnProperty(rt, k, PropertyDescriptor{Value: v, HasValue: true})
	}
	return rt.createDataProperty(ro, k, v)
}

// createDataProperty implements CreateDataProperty.
func (rt *Runtime) createDataProperty(o *Object, k PropertyKey, v Value) (bool, error) {
	if o.flags&ofExotic == 0 {
		return rt.ordinaryAddData(o, k, v)
	}
	return o.defineOwnProperty(rt, k, dataDesc(v, true, true, true))
}

// ordinaryAddData adds or overwrites an own data property with default
// attributes, assuming ordinary object semantics.
func (rt *Runtime) ordinaryAddData(o *Object, k PropertyKey, v Value) (bool, error) {
	if k.sym == nil && maybeIndex(k.name) {
		if i, ok := arrayIndex(k.name); ok {
			return rt.defineIndexData(o, i, k, v)
		}
		if o.class == classArray && k.name == "length" {
			return rt.ordinaryDefineOwn(o, k, dataDesc(v, true, true, true))
		}
	} else if o.class == classArray && k.sym == nil && k.name == "length" {
		return rt.ordinaryDefineOwn(o, k, dataDesc(v, true, true, true))
	}
	if s := o.shape.lookup(k); s >= 0 {
		if o.shape.props[s].flags&pConfigurable == 0 {
			return false, nil
		}
		o.slots[s] = v
		o.setSlotFlags(s, pDefault)
		return true, nil
	}
	if !o.extensible() {
		return false, nil
	}
	o.addSlot(k, pDefault, v)
	return true, nil
}

func (rt *Runtime) defineIndexData(o *Object, i uint32, k PropertyKey, v Value) (bool, error) {
	if o.class == classArray && i >= o.alen && o.flags&ofLengthRO != 0 {
		return false, nil
	}
	if o.flags&ofProtoWatched != 0 {
		o.invalidateWatchedProto()
	}
	if int64(i) < int64(len(o.elems)) {
		if o.elems[i].kind == kindEmpty && !o.extensible() {
			return false, nil
		}
		o.elems[i] = v
	} else if s := o.shape.lookup(k); s >= 0 {
		// a {configurable: true} data descriptor cannot be applied to a
		// non-configurable property
		if o.shape.props[s].flags&pConfigurable == 0 {
			return false, nil
		}
		o.slots[s] = v
		o.setSlotFlags(s, pDefault)
	} else {
		if !o.extensible() {
			return false, nil
		}
		if o.elemsOK(i) {
			if err := rt.setElem(o, i, v); err != nil {
				return false, err
			}
		} else {
			rt.alloc(64)
			o.addSlot(k, pDefault, v)
		}
	}
	if o.class == classArray && i >= o.alen {
		o.alen = i + 1
	}
	return true, nil
}

// ordinaryDefineOwn implements OrdinaryDefineOwnProperty
// (ValidateAndApplyPropertyDescriptor), with array exotic handling.
func (rt *Runtime) ordinaryDefineOwn(o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if o.class == classArray && k.sym == nil {
		if k.name == "length" {
			return rt.arraySetLength(o, d)
		}
		if i, ok := arrayIndex(k.name); ok {
			if i >= o.alen && o.flags&ofLengthRO != 0 {
				return false, nil
			}
			ok, err := rt.validateAndApply(o, k, d)
			if ok && i >= o.alen {
				o.alen = i + 1
			}
			return ok, err
		}
	}
	return rt.validateAndApply(o, k, d)
}

func (rt *Runtime) validateAndApply(o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	cur, has := o.ordinaryGetOwn(k)
	if !has {
		if !o.extensible() {
			return false, nil
		}
		// new property
		if d.isAccessor() {
			a := &accessor{}
			if d.Get.kind == KindObject {
				a.get = d.Get.obj()
			}
			if d.Set.kind == KindObject {
				a.set = d.Set.obj()
			}
			f := pAccessor | flagsOf(false, d.Enumerable, d.Configurable)
			rt.storeNewProp(o, k, f, Value{kind: kindAccessor, ref: a})
			return true, nil
		}
		v := d.Value
		f := flagsOf(d.Writable, d.Enumerable, d.Configurable)
		if f == pDefault {
			if ok, err := rt.ordinaryAddData(o, k, v); ok || err != nil {
				return ok, err
			}
		}
		rt.storeNewProp(o, k, f, v)
		return true, nil
	}
	// existing property
	if !cur.Configurable {
		if d.HasConfigurable && d.Configurable {
			return false, nil
		}
		if d.HasEnumerable && d.Enumerable != cur.Enumerable {
			return false, nil
		}
		isGeneric := !d.isAccessor() && !d.isData()
		if !isGeneric && d.isAccessor() != cur.isAccessor() {
			return false, nil
		}
		if cur.isAccessor() {
			if d.HasGet && !sameValue(d.Get, cur.Get) {
				return false, nil
			}
			if d.HasSet && !sameValue(d.Set, cur.Set) {
				return false, nil
			}
		} else if !cur.Writable {
			if d.HasWritable && d.Writable {
				return false, nil
			}
			if d.HasValue && !sameValue(d.Value, cur.Value) {
				return false, nil
			}
		}
	}
	// apply
	enum := cur.Enumerable
	if d.HasEnumerable {
		enum = d.Enumerable
	}
	conf := cur.Configurable
	if d.HasConfigurable {
		conf = d.Configurable
	}
	if d.isAccessor() || (cur.isAccessor() && !d.isData()) {
		a := &accessor{}
		if cur.isAccessor() {
			if cur.Get.kind == KindObject {
				a.get = cur.Get.obj()
			}
			if cur.Set.kind == KindObject {
				a.set = cur.Set.obj()
			}
		}
		if d.HasGet {
			a.get = nil
			if d.Get.kind == KindObject {
				a.get = d.Get.obj()
			}
		}
		if d.HasSet {
			a.set = nil
			if d.Set.kind == KindObject {
				a.set = d.Set.obj()
			}
		}
		rt.replaceProp(o, k, pAccessor|flagsOf(false, enum, conf), Value{kind: kindAccessor, ref: a})
		return true, nil
	}
	v := cur.Value
	w := cur.Writable
	if cur.isAccessor() {
		v = Undefined
		w = false
	}
	if d.HasValue {
		v = d.Value
	}
	if d.HasWritable {
		w = d.Writable
	}
	rt.replaceProp(o, k, flagsOf(w, enum, conf), v)
	return true, nil
}

// storeNewProp adds a new property with the given flags (not existing).
func (rt *Runtime) storeNewProp(o *Object, k PropertyKey, f propFlags, v Value) {
	if k.sym == nil && maybeIndex(k.name) {
		if i, ok := arrayIndex(k.name); ok {
			if f == pDefault && o.elemsOK(i) {
				if rt.setElem(o, i, v) == nil {
					return
				}
			}
			if f != pDefault {
				o.moveElemsToShape()
			}
		}
	}
	o.addSlot(k, f, v)
}

// replaceProp overwrites an existing own property with new flags/value.
func (rt *Runtime) replaceProp(o *Object, k PropertyKey, f propFlags, v Value) {
	if i, ok := o.findElem(k); ok {
		if f == pDefault {
			o.elems[i] = v
			return
		}
		o.moveElemsToShape()
	}
	s := o.shape.lookup(k)
	if s < 0 {
		o.addSlot(k, f, v)
		return
	}
	o.slots[s] = v
	o.setSlotFlags(s, f)
}

// arraySetLength implements ArraySetLength.
func (rt *Runtime) arraySetLength(o *Object, d PropertyDescriptor) (bool, error) {
	if !d.HasValue {
		if d.HasConfigurable && d.Configurable || d.HasEnumerable && d.Enumerable || d.isAccessor() {
			return false, nil
		}
		if d.HasWritable {
			if d.Writable && o.flags&ofLengthRO != 0 {
				return false, nil
			}
			if !d.Writable {
				o.flags |= ofLengthRO
			}
		}
		return true, nil
	}
	newLen, err := rt.toUint32(d.Value)
	if err != nil {
		return false, err
	}
	num, err := rt.ToNumber(d.Value)
	if err != nil {
		return false, err
	}
	if float64(newLen) != num {
		return false, rt.newError(RangeError, "Invalid array length")
	}
	if d.HasConfigurable && d.Configurable || d.HasEnumerable && d.Enumerable || d.isAccessor() {
		return false, nil
	}
	if d.HasWritable && d.Writable && o.flags&ofLengthRO != 0 {
		return false, nil
	}
	if newLen >= o.alen {
		if o.flags&ofLengthRO != 0 && newLen != o.alen {
			return false, nil
		}
		o.alen = newLen
		if d.HasWritable && !d.Writable {
			o.flags |= ofLengthRO
		}
		return true, nil
	}
	if o.flags&ofLengthRO != 0 {
		return false, nil
	}
	ok := rt.truncateArray(o, newLen)
	if d.HasWritable && !d.Writable {
		o.flags |= ofLengthRO
	}
	return ok, nil
}

// truncateArray deletes elements >= newLen; returns false if a
// non-configurable element prevented full truncation.
func (rt *Runtime) truncateArray(o *Object, newLen uint32) bool {
	if uint32(len(o.elems)) > newLen {
		for i := newLen; i < uint32(len(o.elems)); i++ {
			o.elems[i] = Undefined
		}
		o.elems = o.elems[:newLen]
	}
	if o.shape.idxKeys > 0 {
		// collect index keys >= newLen, delete from highest
		var idx []uint32
		for _, p := range o.shape.props {
			if p.flags&pDeleted == 0 && p.key.sym == nil {
				if i, ok := arrayIndex(p.key.name); ok && i >= newLen {
					idx = append(idx, i)
				}
			}
		}
		sort.Slice(idx, func(a, b int) bool { return idx[a] > idx[b] })
		for _, i := range idx {
			s := o.shape.lookup(idxKey(i))
			if o.shape.props[s].flags&pConfigurable == 0 {
				o.alen = i + 1
				return false
			}
			o.removeSlot(s)
		}
	}
	o.alen = newLen
	return true
}

// ---------------------------------------------------------------------------
// Convenience operations used throughout the engine

// getProp is [[Get]] with receiver o.
func (rt *Runtime) getProp(o *Object, k PropertyKey) (Value, error) {
	return o.get(rt, k, o.Value())
}

// setProp is Set(O, P, V, Throw=true).
func (rt *Runtime) setProp(o *Object, k PropertyKey, v Value) error {
	ok, err := o.set(rt, k, v, o.Value())
	if err != nil {
		return err
	}
	if !ok {
		return rt.setFailed(o, k)
	}
	return nil
}

// definePropertyOrThrow.
func (rt *Runtime) definePropertyOrThrow(o *Object, k PropertyKey, d PropertyDescriptor) error {
	ok, err := o.defineOwnProperty(rt, k, d)
	if err != nil {
		return err
	}
	if !ok {
		return rt.newError(TypeError, "Cannot redefine property: %s", k.String())
	}
	return nil
}

// createDataPropertyOrThrow.
func (rt *Runtime) createDataPropertyOrThrow(o *Object, k PropertyKey, v Value) error {
	ok, err := rt.createDataProperty(o, k, v)
	if err != nil {
		return err
	}
	if !ok {
		return rt.newError(TypeError, "Cannot define property %s, object is not extensible", k.String())
	}
	return nil
}

// deletePropertyOrThrow.
func (rt *Runtime) deletePropertyOrThrow(o *Object, k PropertyKey) error {
	ok, err := o.deleteProp(rt, k)
	if err != nil {
		return err
	}
	if !ok {
		return rt.newError(TypeError, "Cannot delete property '%s'", k.String())
	}
	return nil
}

// setupData defines a builtin data property directly (no checks).
func (o *Object) setOwn(k PropertyKey, v Value, f propFlags) {
	if s := o.shape.lookup(k); s >= 0 {
		o.slots[s] = v
		o.setSlotFlags(s, f)
		return
	}
	if k.sym == nil && maybeIndex(k.name) {
		if _, ok := arrayIndex(k.name); ok {
			o.moveElemsToShape()
		}
	}
	o.addSlot(k, f, v)
}

func (o *Object) setOwnAccessor(k PropertyKey, get, set *Object, f propFlags) {
	v := Value{kind: kindAccessor, ref: &accessor{get: get, set: set}}
	f |= pAccessor
	f &^= pWritable
	if s := o.shape.lookup(k); s >= 0 {
		o.slots[s] = v
		o.setSlotFlags(s, f)
		return
	}
	o.addSlot(k, f, v)
}

func (d *PropertyDescriptor) isGeneric() bool { return !d.isAccessor() && !d.isData() }
