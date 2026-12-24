package wasm

import (
	"errors"

	"browser/internal/sharedmem"
	rawwasm "browser/wasm/internal/wazero/wasm"
)

// Shared memories (threads proposal). A shared memory's bytes are a
// *sharedmem.Buffer reserved at the memory's effective maximum when it is
// created, so they never move: every agent (Store) holding the buffer keeps
// a valid view of it. Growth by another agent only publishes a larger
// length; a Memory's cached view (Memory.data) is refreshed when
// memory.size runs, when an access would otherwise be out of bounds, and
// before the interpreter's slow-path instructions (see run).

// newSharedMemory creates a shared memory of this Store (NewMemory with
// t.Shared). The reservation (effective maximum) is charged once, to this
// Store and to the process budget, until the buffer is collected; if it
// does not fit, smaller reservations (down to the minimum) are tried and
// the memory's effective maximum shrinks accordingly.
func (s *Store) newSharedMemory(t MemoryType) (*Memory, error) {
	if !t.HasMax {
		return nil, errors.New("TypeError: shared memory must have a maximum")
	}
	limit := t.Max
	if s.cfg.MaxMemoryPages < limit {
		limit = s.cfg.MaxMemoryPages
	}
	if t.Min > limit {
		return nil, ErrMemoryLimit
	}
	res := limit
	for s.acct.charge(int64(res)*PageSize) != nil {
		if res == t.Min {
			return nil, ErrMemoryLimit
		}
		res = max(t.Min, res/2)
	}
	b, err := sharedmem.New(int(t.Min)*PageSize, int(res)*PageSize, true)
	if err != nil {
		s.acct.charge(-int64(res) * PageSize)
		return nil, ErrMemoryLimit
	}
	box := newAcctBox(s.acct, b) // released when the buffer (not this Memory) is collected
	box.n.Store(int64(res) * PageSize)
	return &Memory{store: s, typ: t, max: res, buf: b, data: b.Bytes()}, nil
}

// NewSharedMemory returns a Memory of this Store over an existing shared
// buffer: the receiving side of postMessage of a shared WebAssembly.Memory,
// or a worker instantiating a module that imports its creator's memory
// (imports must belong to the importing Store, so each agent wraps the
// buffer in its own Memory). t must be shared, declare a maximum, and be
// consistent with b: whole pages, t.Min at most b's current size and b's
// reservation at most t.Max. Nothing is charged (the creator charged the
// reservation). The Memory's effective maximum is b's reservation.
func (s *Store) NewSharedMemory(t MemoryType, b *sharedmem.Buffer) (*Memory, error) {
	if b == nil || !t.Shared || !t.HasMax {
		return nil, errors.New("TypeError: not a shared memory type")
	}
	if b.Len()%PageSize != 0 || b.Max()%PageSize != 0 || b.Max()/PageSize > MaxPages {
		return nil, errors.New("TypeError: buffer is not a WebAssembly memory")
	}
	maxPages := uint32(b.Max() / PageSize)
	if t.Min > MaxPages || t.Max > MaxPages || t.Max < t.Min ||
		uint64(t.Min)*PageSize > uint64(b.Len()) || maxPages > t.Max {
		return nil, errors.New("TypeError: memory type does not match the shared buffer")
	}
	return &Memory{store: s, typ: t, max: maxPages, buf: b, data: b.Bytes()}, nil
}

// SharedBuffer returns the backing store of a shared memory (nil for a
// non-shared one). JS wraps it in a SharedArrayBuffer for memory.buffer.
func (m *Memory) SharedBuffer() *sharedmem.Buffer { return m.buf }

// refresh updates a shared memory's cached view to the buffer's current
// length; it reports whether the length changed.
func (m *Memory) refresh() bool {
	if m.buf == nil || m.buf.Len() == len(m.data) {
		return false
	}
	m.data = m.buf.Bytes()
	return true
}

// GrowTo atomically grows a memory to targetPages (for growable
// SharedArrayBuffer.prototype.grow). For shared memories it delegates to
// sharedmem.Buffer.GrowTo so concurrent agents cannot overshoot; growing to
// the current length succeeds without running the grow hook.
func (m *Memory) GrowTo(targetPages uint32) (ok bool) {
	if m.store.hooks > 0 || targetPages > m.max {
		return false
	}
	if m.buf == nil {
		cur := m.Pages()
		if targetPages < cur {
			return false
		}
		if targetPages == cur {
			return true
		}
		_, ok = m.Grow(targetPages - cur)
		return ok
	}
	if !m.buf.GrowTo(int(targetPages) * PageSize) {
		return false
	}
	if m.refresh() {
		m.gen++
		if m.onGrow != nil {
			m.store.runHook(func() error { m.onGrow(); return nil })
		}
	}
	return true
}

// growShared is Grow for a shared memory: it grows the buffer in place.
// The grow hook runs only when the length changed (Chromium keeps
// memory.buffer for grow(0) of a shared memory).
func (m *Memory) growShared(delta uint32) (old uint32, ok bool) {
	if delta > m.max {
		return m.Pages(), false
	}
	oldLen, ok := m.buf.GrowBy(int(delta) * PageSize)
	old = uint32(oldLen / PageSize)
	m.refresh()
	if !ok || delta == 0 {
		return old, ok
	}
	m.gen++
	if m.onGrow != nil {
		m.store.runHook(func() error { m.onGrow(); return nil })
	}
	return old, true
}

// sharedMemOf returns inst's memory if it is shared, else nil.
func sharedMemOf(inst *Instance) *Memory {
	if m := inst.mem; m != nil && m.buf != nil {
		return m
	}
	return nil
}

// FeatureThreads allows shared memories (the threads proposal; atomic
// instructions are FeatureAtomics). Outside the iota list of module.go on
// purpose (an independent bit).
const FeatureThreads Features = 1 << 40

// checkShared reports whether memory 0 of a decoded module is shared, and
// rejects shared memories unless FeatureThreads is enabled. (The decoder
// already requires a maximum for them.)
func checkShared(raw *rawwasm.Module, f Features) (bool, error) {
	shared := false
	for i := range raw.ImportSection {
		if imp := &raw.ImportSection[i]; imp.Type == rawwasm.ExternTypeMemory && imp.DescMem != nil && imp.DescMem.IsShared {
			shared = true
		}
	}
	for _, mm := range definedMemories(raw) {
		if mm.IsShared {
			shared = true
		}
	}
	if shared && f&FeatureThreads == 0 {
		return false, &CompileError{Msg: "shared memories require the threads feature"}
	}
	return shared, nil
}

func b2u32(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}
