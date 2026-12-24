package wasm

import (
	"errors"
	"runtime"
	"sync/atomic"

	"browser/internal/sharedmem"
)

// Extern is an importable/exportable object: *Func, *Table, *Memory,
// *Global or *Tag.
type Extern interface {
	Kind() ExternKind
}

// chargeBox is the amount a memory or table has charged to its Store; a GC
// cleanup returns it when the object becomes unreachable.
type chargeBox struct {
	acct *storeAcct // never the Store: see Store.acct
	n    atomic.Int64
}

func newChargeBox[T any](s *Store, owner *T) *chargeBox { return newAcctBox(s.acct, owner) }

// newAcctBox charges a, and releases the charge when owner is collected.
func newAcctBox[T any](a *storeAcct, owner *T) *chargeBox {
	b := &chargeBox{acct: a}
	runtime.AddCleanup(owner, func(b *chargeBox) {
		if n := b.n.Swap(0); n != 0 {
			b.acct.charge(-n)
		}
	}, b)
	return b
}

func (b *chargeBox) set(total int64) error {
	d := total - b.n.Load()
	if err := b.acct.charge(d); err != nil {
		return err
	}
	b.n.Add(d)
	return nil
}

// ---- Memory ----

// Memory is a linear memory. Its bytes are a Go slice; growing may move
// them (Bytes must be called again after any call into WebAssembly).
// A shared memory's bytes are a *sharedmem.Buffer reserved at its maximum:
// they never move, and other agents may grow it at any time (see shared.go).
type Memory struct {
	store  *Store
	typ    MemoryType
	data   []byte // len = pages*PageSize; cap may be larger (shared: a possibly stale view of buf)
	max    uint32 // effective maximum pages (type max capped by config)
	charge *chargeBox
	gen    uint64
	onGrow func()
	buf    *sharedmem.Buffer // shared memories only

	// HostData is free for the embedder (the JS bindings cache their
	// WebAssembly.Memory object here).
	HostData any
}

// Kind implements Extern.
func (m *Memory) Kind() ExternKind { return KindMemory }

// NewMemory creates a memory of the given type.
func (s *Store) NewMemory(t MemoryType) (*Memory, error) {
	if t.HasMax && t.Max < t.Min || !t.Is64 && (t.Min > MaxPages || t.HasMax && t.Max > MaxPages) {
		return nil, errors.New("RangeError: invalid memory limits")
	}
	if t.Shared {
		return s.newSharedMemory(t)
	}
	m := &Memory{store: s, typ: t}
	m.max = s.cfg.MaxMemoryPages
	if t.HasMax && t.Max < m.max {
		m.max = t.Max
	}
	if t.Min > m.max {
		return nil, ErrMemoryLimit
	}
	m.charge = newChargeBox(s, m)
	if err := m.charge.set(int64(t.Min) * PageSize); err != nil {
		return nil, err
	}
	m.data = make([]byte, int(t.Min)*PageSize)
	return m, nil
}

// Type returns the memory's type with its current minimum.
func (m *Memory) Type() MemoryType {
	t := m.typ
	t.Min = m.Pages()
	return t
}

// Bytes returns the live contents (valid until the memory grows).
func (m *Memory) Bytes() []byte {
	if m.buf != nil {
		m.refresh()
	}
	return m.data
}

// Pages returns the current size in pages.
func (m *Memory) Pages() uint32 {
	if m.buf != nil {
		return uint32(m.buf.Len() / PageSize)
	}
	return uint32(len(m.data) / PageSize)
}

// Generation counts successful Grow calls (including growth by 0 pages).
func (m *Memory) Generation() uint64 { return m.gen }

// SetGrowHook registers f to run after every successful grow, from the
// goroutine that grew the memory (memory.grow in code or Grow). The JS
// bindings detach the memory's ArrayBuffer there. For a shared memory the
// hook runs after a grow through this Memory (this agent) only, never for
// growth by another agent; nothing is detached (the bytes never move): the
// bindings refresh memory.buffer there, and must also compare the
// buffer's length when memory.buffer is read, to pick up growth by other
// agents.
func (m *Memory) SetGrowHook(f func()) { m.onGrow = f }

// Grow adds delta pages and returns the previous size, or ok=false if the
// memory cannot grow that much (maximum or resource limits).
func (m *Memory) Grow(delta uint32) (old uint32, ok bool) {
	if m.store.hooks > 0 {
		return m.Pages(), false
	}
	if m.buf != nil {
		return m.growShared(delta)
	}
	old = m.Pages()
	if delta == 0 {
		m.gen++
		if m.onGrow != nil {
			m.store.runHook(func() error { m.onGrow(); return nil })
		}
		return old, true
	}
	n := uint64(old) + uint64(delta)
	if n > uint64(m.max) {
		return old, false
	}
	newLen := int(n) * PageSize
	if newLen <= cap(m.data) {
		m.data = m.data[:newLen]
	} else {
		// Capacity grows geometrically (bounded by the maximum) so a
		// sequence of small grows is amortized; the allocated capacity is
		// what is charged.
		c := cap(m.data) * 2
		if c < newLen {
			c = newLen
		}
		if lim := int(m.max) * PageSize; c > lim {
			c = lim
		}
		if c < newLen {
			c = newLen
		}
		if err := m.charge.set(int64(c)); err != nil {
			// retry with the exact size
			c = newLen
			if err := m.charge.set(int64(c)); err != nil {
				return old, false
			}
		}
		nd := make([]byte, newLen, c)
		copy(nd, m.data)
		m.data = nd
	}
	m.gen++
	if m.onGrow != nil {
		m.store.runHook(func() error { m.onGrow(); return nil })
	}
	return old, true
}

// ---- Global ----

// Global is a global variable.
type Global struct {
	store *Store
	typ   GlobalType
	bits  uint64
	hi    uint64 // v128: bits 64-127
	ref   any

	// HostData is free for the embedder.
	HostData any
}

// Kind implements Extern.
func (g *Global) Kind() ExternKind { return KindGlobal }

// NewGlobal creates a global with an initial value (its Type must match).
func (s *Store) NewGlobal(t GlobalType, v Value) (*Global, error) {
	if !sameValType(v.Type, t.Type) {
		return nil, errors.New("TypeError: global value type mismatch")
	}
	g := &Global{store: s, typ: t}
	if err := g.set(v); err != nil {
		return nil, err
	}
	return g, nil
}

// Type returns the global's type.
func (g *Global) Type() GlobalType { return g.typ }

// Get returns the current value.
func (g *Global) Get() Value {
	v := Value{Type: g.typ.Type, Bits: g.bits, Hi: g.hi}
	if g.ref != nil {
		v.Ref = exportRef(g.ref)
	}
	return v
}

// Set assigns a value; it fails for immutable globals or a type mismatch.
func (g *Global) Set(v Value) error {
	if !g.typ.Mutable {
		return errors.New("TypeError: cannot set an immutable global")
	}
	if !sameValType(v.Type, g.typ.Type) {
		return errors.New("TypeError: global value type mismatch")
	}
	return g.set(v)
}

func (g *Global) set(v Value) error {
	t := g.typ.Type
	if t.IsRef() {
		r, err := g.store.importRef(t, v.Ref, g.typ.def)
		if err != nil {
			return err
		}
		g.ref = r
		return nil
	}
	g.bits = normBits(t, v.Bits)
	if t == V128 {
		g.hi = v.Hi
	}
	return nil
}

// checkElem converts a table element value: its type must be a reference
// type (a numeric Value would otherwise be stored as null).
func (s *Store) checkElem(tt *TableType, v Value) (any, error) {
	if !v.Type.IsRef() {
		return nil, errors.New("TypeError: table element type mismatch")
	}
	return s.importRef(tt.Elem, v.Ref, tt.def)
}

// ---- Table ----

// Table is a table of references.
type Table struct {
	store  *Store
	typ    TableType
	elems  []any // nil = null; *Func for funcref tables
	max    uint32
	charge *chargeBox

	// HostData is free for the embedder.
	HostData any
}

// Kind implements Extern.
func (t *Table) Kind() ExternKind { return KindTable }

const tableEntryBytes = 16

// NewTable creates a table filled with init (a reference of the element
// type, or null).
func (s *Store) NewTable(tt TableType, init Value) (*Table, error) {
	if !tt.Elem.IsRef() {
		return nil, errors.New("TypeError: invalid table element type")
	}
	if tt.HasMax && tt.Max < tt.Min {
		return nil, errors.New("RangeError: invalid table limits")
	}
	if tt.Min > MaxTableSize {
		return nil, errors.New("RangeError: table size exceeds the implementation limit")
	}
	initRef, err := s.checkElem(&tt, init)
	if err != nil {
		return nil, err
	}
	return s.newTable(tt, initRef)
}

// newTable creates a table filled with an already converted reference.
func (s *Store) newTable(tt TableType, initRef any) (*Table, error) {
	if tt.Min > MaxTableSize {
		return nil, errors.New("RangeError: table size exceeds the implementation limit")
	}
	t := &Table{store: s, typ: tt, max: MaxTableSize}
	if tt.HasMax && tt.Max < t.max {
		t.max = tt.Max
	}
	t.charge = newChargeBox(s, t)
	if err := t.charge.set(int64(tt.Min) * tableEntryBytes); err != nil {
		return nil, err
	}
	t.elems = make([]any, tt.Min)
	if initRef != nil {
		for i := range t.elems {
			if i > 0 && i&0xffff == 0 {
				if err := s.poll(); err != nil {
					return nil, err
				}
			}
			t.elems[i] = initRef
		}
	}
	return t, nil
}

// Type returns the table's type with its current minimum.
func (t *Table) Type() TableType {
	tt := t.typ
	tt.Min = uint32(len(t.elems))
	return tt
}

// Size returns the number of elements.
func (t *Table) Size() uint32 { return uint32(len(t.elems)) }

// Get returns element i.
func (t *Table) Get(i uint32) (Value, error) {
	if uint64(i) >= uint64(len(t.elems)) {
		return Value{}, errors.New("RangeError: table index out of bounds")
	}
	return Value{Type: t.typ.Elem, Ref: exportRef(t.elems[i])}, nil
}

// Set stores element i.
func (t *Table) Set(i uint32, v Value) error {
	if uint64(i) >= uint64(len(t.elems)) {
		return errors.New("RangeError: table index out of bounds")
	}
	r, err := t.store.checkElem(&t.typ, v)
	if err != nil {
		return err
	}
	t.elems[i] = r
	return nil
}

// Grow adds delta elements set to init and returns the previous size, or
// ok=false if the table cannot grow that much.
func (t *Table) Grow(delta uint32, init Value) (old uint32, ok bool) {
	if t.store.hooks > 0 {
		return uint32(len(t.elems)), false
	}
	old = uint32(len(t.elems))
	n := uint64(old) + uint64(delta)
	if n > uint64(t.max) {
		return old, false
	}
	initRef, err := t.store.checkElem(&t.typ, init)
	if err != nil {
		return old, false
	}
	return t.grow(delta, initRef)
}

// grow implements Grow with an already converted element value.
func (t *Table) grow(delta uint32, initRef any) (old uint32, ok bool) {
	old = uint32(len(t.elems))
	n := uint64(old) + uint64(delta)
	if n > uint64(t.max) {
		return old, false
	}
	if delta == 0 {
		return old, true
	}
	if uint64(n) > uint64(cap(t.elems)) {
		c := cap(t.elems) * 2
		if c < int(n) {
			c = int(n)
		}
		if c > int(t.max) {
			c = int(t.max)
		}
		if err := t.charge.set(int64(c) * tableEntryBytes); err != nil {
			c = int(n)
			if err := t.charge.set(int64(c) * tableEntryBytes); err != nil {
				return old, false
			}
		}
		ne := make([]any, n, c)
		copy(ne, t.elems)
		t.elems = ne
	} else {
		t.elems = t.elems[:n]
	}
	if initRef != nil {
		for i := old; i < uint32(n); i++ {
			t.elems[i] = initRef
		}
	} else {
		clear(t.elems[old:n])
	}
	return old, true
}

// ---- Tag ----

// Tag is an exception tag. Tags are compared by identity: catch clauses
// match the tag object an exception was created with. Tags belong to no
// Store (a tag may be shared between agents' modules through the JS API).
type Tag struct {
	typ *FuncType
	def *typeDef

	// HostData is free for the embedder.
	HostData any
}

// Kind implements Extern.
func (t *Tag) Kind() ExternKind { return KindTag }

// NewTag creates a tag with the given parameter types (Results must be
// empty).
func NewTag(t *FuncType) *Tag { return &Tag{typ: t, def: funcDef(t)} }

// Type returns the tag's signature.
func (t *Tag) Type() *FuncType { return t.typ }
