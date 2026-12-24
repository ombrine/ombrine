package wasm

// Threads proposal: shared memories, atomics through sharedmem, wait and
// notify across Stores (agents), interrupts, growth by another agent and
// budgets. Sources: testdata in the wat comments below (wat2wasm
// --enable-threads).

import (
	"errors"
	"sync"
	"testing"
	"time"

	"browser/internal/sharedmem"
)

const threadsWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x42\x0c\x60\x01\x7f\x00\x60\x03\x7f\x7f\x7e\x01\x7f\x60\x03\x7f\x7e\x7e\x01\x7f\x60\x02\x7f\x7f\x01\x7f\x60\x01\x7f\x01\x7f\x60\x00\x01\x7f\x60\x02\x7f\x7e\x00\x60\x02\x7f\x7f\x00\x60\x03\x7f\x7f\x7f\x00\x60\x02\x7f\x7e\x01\x7e\x60\x03\x7f\x7f\x7f\x01\x7f\x60\x00\x00\x02\x0d\x01\x03\x65\x6e\x76\x03\x6d\x65\x6d\x02\x03\x01\x04\x03\x13\x12\x00\x00\x01\x02\x03\x04\x05\x04\x04\x04\x06\x07\x08\x09\x0a\x09\x03\x0b\x07\x98\x01\x12\x03\x61\x64\x64\x00\x00\x07\x6c\x6f\x63\x6b\x69\x6e\x63\x00\x01\x06\x77\x61\x69\x74\x33\x32\x00\x02\x06\x77\x61\x69\x74\x36\x34\x00\x03\x06\x6e\x6f\x74\x69\x66\x79\x00\x04\x04\x67\x72\x6f\x77\x00\x05\x04\x73\x69\x7a\x65\x00\x06\x04\x6c\x6f\x61\x64\x00\x07\x05\x61\x6c\x6f\x61\x64\x00\x08\x06\x61\x6c\x6f\x61\x64\x38\x00\x09\x08\x61\x73\x74\x6f\x72\x65\x36\x34\x00\x0a\x05\x73\x74\x6f\x72\x65\x00\x0b\x04\x66\x69\x6c\x6c\x00\x0c\x06\x78\x63\x68\x67\x36\x34\x00\x0d\x09\x63\x6d\x70\x78\x63\x68\x67\x31\x36\x00\x0e\x05\x72\x6d\x77\x33\x32\x00\x0f\x04\x73\x70\x69\x6e\x00\x10\x05\x66\x65\x6e\x63\x65\x00\x11\x0a\xbb\x02\x12\x47\x01\x01\x7f\x02\x40\x03\x40\x20\x01\x20\x00\x4f\x0d\x01\x41\x00\x41\x01\xfe\x1e\x02\x00\x1a\x41\x08\x42\x01\xfe\x1f\x03\x00\x1a\x41\x10\x41\x01\xfe\x20\x00\x00\x1a\x41\x12\x41\x01\xfe\x21\x01\x00\x1a\x41\x18\x42\x01\xfe\x26\x03\x00\x1a\x20\x01\x41\x01\x6a\x21\x01\x0c\x00\x0b\x0b\x0b\x44\x01\x01\x7f\x02\x40\x03\x40\x20\x01\x20\x00\x4f\x0d\x01\x02\x40\x03\x40\x41\x20\x41\x00\x41\x01\xfe\x48\x02\x00\x45\x0d\x01\x0c\x00\x0b\x0b\x41\x24\x41\x24\x28\x02\x00\x41\x01\x6a\x36\x02\x00\x41\x20\x41\x00\xfe\x17\x02\x00\x20\x01\x41\x01\x6a\x21\x01\x0c\x00\x0b\x0b\x0b\x0c\x00\x20\x00\x20\x01\x20\x02\xfe\x01\x02\x00\x0b\x0c\x00\x20\x00\x20\x01\x20\x02\xfe\x02\x03\x00\x0b\x0a\x00\x20\x00\x20\x01\xfe\x00\x02\x00\x0b\x06\x00\x20\x00\x40\x00\x0b\x04\x00\x3f\x00\x0b\x07\x00\x20\x00\x28\x02\x00\x0b\x08\x00\x20\x00\xfe\x10\x02\x00\x0b\x08\x00\x20\x00\xfe\x12\x00\x00\x0b\x0a\x00\x20\x00\x20\x01\xfe\x18\x03\x00\x0b\x09\x00\x20\x00\x20\x01\x36\x02\x00\x0b\x0b\x00\x20\x00\x20\x01\x20\x02\xfc\x0b\x00\x0b\x0a\x00\x20\x00\x20\x01\xfe\x42\x03\x00\x0b\x0c\x00\x20\x00\x20\x01\x20\x02\xfe\x4b\x01\x00\x0b\x0a\x00\x20\x00\x20\x01\xfe\x39\x02\x00\x0b\x17\x00\x02\x40\x03\x40\x20\x00\xfe\x10\x02\x00\x20\x01\x46\x0d\x01\x0c\x00\x0b\x0b\x41\x01\x0b\x05\x00\xfe\x03\x00\x0b"
const defmemWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x0a\x02\x60\x00\x01\x7f\x60\x01\x7f\x01\x7f\x03\x04\x03\x00\x01\x01\x05\x04\x01\x03\x01\x03\x07\x1e\x04\x03\x6d\x65\x6d\x02\x00\x04\x73\x69\x7a\x65\x00\x00\x04\x67\x72\x6f\x77\x00\x01\x06\x61\x6c\x6f\x61\x64\x38\x00\x02\x0a\x16\x03\x04\x00\x3f\x00\x0b\x06\x00\x20\x00\x40\x00\x0b\x08\x00\x20\x00\xfe\x12\x00\x00\x0b\x0b\x08\x01\x00\x41\x00\x0b\x02\x68\x69"
const unsharedImportWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x02\x0d\x01\x03\x65\x6e\x76\x03\x6d\x65\x6d\x02\x01\x01\x04"

// threadAgent is one agent: a Store over a shared buffer and an instance
// of threadsWasm importing it.
type threadAgent struct {
	agent *sharedmem.Agent
	store *Store
	mem   *Memory
	inst  *Instance
}

func newThreadAgent(t testing.TB, b *sharedmem.Buffer, cfg Config) *threadAgent {
	t.Helper()
	if cfg.Agent == nil {
		cfg.Agent = sharedmem.NewAgent(true)
	}
	m, err := Compile([]byte(threadsWasm))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(cfg)
	mem, err := s.NewSharedMemory(MemoryType{Limits: Limits{Min: 1, Max: 4, HasMax: true}, Shared: true}, b)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := s.Instantiate(m, []Extern{mem})
	if err != nil {
		t.Fatal(err)
	}
	return &threadAgent{agent: cfg.Agent, store: s, mem: mem, inst: inst}
}

func (a *threadAgent) call(name string, args ...Value) ([]Value, error) {
	return a.inst.Export(name).(*Func).Call(args...)
}

func newSharedBuf(t testing.TB) *sharedmem.Buffer {
	t.Helper()
	b, err := sharedmem.New(PageSize, 4*PageSize, true)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSharedDecode(t *testing.T) {
	// (memory 1 1 shared), (memory 1 shared) without maximum
	if err := Validate([]byte("\x00\x61\x73\x6d\x01\x00\x00\x00\x05\x04\x01\x03\x01\x01")); err != nil {
		t.Errorf("shared memory rejected: %v", err)
	}
	if err := Validate([]byte("\x00\x61\x73\x6d\x01\x00\x00\x00\x05\x03\x01\x02\x01")); err == nil {
		t.Error("shared memory without maximum validated")
	}
	if _, err := CompileFeatures([]byte(defmemWasm), FeaturesM1&^FeatureThreads); err == nil {
		t.Error("shared memory compiled without FeatureThreads")
	}
	m, err := Compile([]byte(threadsWasm))
	if err != nil {
		t.Fatal(err)
	}
	if d := m.Imports()[0]; d.Memory == nil || !d.Memory.Shared || !d.Memory.HasMax || d.Memory.Max != 4 {
		t.Errorf("import = %+v", d.Memory)
	}
	dm, err := Compile([]byte(defmemWasm))
	if err != nil {
		t.Fatal(err)
	}
	if d := dm.Exports()[0]; d.Memory == nil || !d.Memory.Shared {
		t.Errorf("export = %+v", d)
	}
}

func TestSharedImportMatching(t *testing.T) {
	s := NewStore(Config{})
	plain, err := s.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 4, HasMax: true}})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := s.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 4, HasMax: true}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if plain.SharedBuffer() != nil || shared.SharedBuffer() == nil {
		t.Fatal("SharedBuffer")
	}
	mt, _ := Compile([]byte(threadsWasm))
	mu, _ := Compile([]byte(unsharedImportWasm))
	var le *LinkError
	if _, err := s.Instantiate(mt, []Extern{plain}); !errors.As(err, &le) {
		t.Errorf("shared import of a non-shared memory: %v", err)
	}
	if _, err := s.Instantiate(mu, []Extern{shared}); !errors.As(err, &le) {
		t.Errorf("non-shared import of a shared memory: %v", err)
	}
	big, _ := s.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 8, HasMax: true}, Shared: true})
	if _, err := s.Instantiate(mt, []Extern{big}); !errors.As(err, &le) {
		t.Errorf("shared import with a larger maximum: %v", err)
	}
	if _, err := s.Instantiate(mt, []Extern{shared}); err != nil {
		t.Errorf("matching shared import: %v", err)
	}
	// Memories of another Store are refused even when shared: wrap the
	// buffer with NewSharedMemory instead.
	s2 := NewStore(Config{})
	if _, err := s2.Instantiate(mt, []Extern{shared}); !errors.As(err, &le) {
		t.Errorf("import from another Store: %v", err)
	}
	if _, err := s.NewMemory(MemoryType{Limits: Limits{Min: 1}, Shared: true}); err == nil {
		t.Error("shared memory without maximum created")
	}
}

func TestNewSharedMemoryChecks(t *testing.T) {
	b := newSharedBuf(t) // 1 page, reserved 4
	s := NewStore(Config{})
	typ := func(min, max uint32, shared bool) MemoryType {
		return MemoryType{Limits: Limits{Min: min, Max: max, HasMax: true}, Shared: shared}
	}
	for _, c := range []struct {
		t  MemoryType
		ok bool
	}{
		{typ(1, 4, true), true},
		{typ(0, 4, true), true},
		{typ(1, 8, true), true},   // reservation 4 <= declared 8
		{typ(1, 2, true), false},  // reservation 4 > declared 2
		{typ(2, 4, true), false},  // larger than the current size
		{typ(1, 4, false), false}, // not shared
		{MemoryType{Limits: Limits{Min: 1}, Shared: true}, false},
	} {
		m, err := s.NewSharedMemory(c.t, b)
		if (err == nil) != c.ok {
			t.Errorf("%+v: err = %v", c.t, err)
		}
		if err == nil && (m.SharedBuffer() != b || m.Pages() != 1) {
			t.Errorf("%+v: wrong memory", c.t)
		}
	}
	if _, err := s.NewSharedMemory(typ(1, 4, true), nil); err == nil {
		t.Error("nil buffer accepted")
	}
	odd, _ := sharedmem.New(100, 1000, true)
	if _, err := s.NewSharedMemory(typ(0, 4, true), odd); err == nil {
		t.Error("buffer of partial pages accepted")
	}
}

func TestSharedDefinedMemory(t *testing.T) {
	m, err := Compile([]byte(defmemWasm))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	mem := inst.Memory()
	b := mem.SharedBuffer()
	if b == nil || b.Max() != 3*PageSize || b.Len() != PageSize {
		t.Fatalf("buffer %v", b)
	}
	if string(mem.Bytes()[:2]) != "hi" || string(b.Bytes()[:2]) != "hi" {
		t.Error("data segment")
	}
	hooks := 0
	mem.SetGrowHook(func() { hooks++ })
	if r := call(t, inst, "grow", ValueI32(0)); r[0].I32() != 1 || hooks != 0 {
		t.Errorf("grow(0) = %v, hooks %d", r, hooks)
	}
	if r := call(t, inst, "grow", ValueI32(2)); r[0].I32() != 1 || hooks != 1 {
		t.Errorf("grow(2) = %v, hooks %d", r, hooks)
	}
	if r := call(t, inst, "grow", ValueI32(1)); r[0].I32() != -1 {
		t.Errorf("grow past maximum = %v", r)
	}
	if old, ok := mem.Grow(1); ok || old != 3 {
		t.Errorf("Grow past maximum = %d %v", old, ok)
	}
	if mem.Pages() != 3 || len(mem.Bytes()) != 3*PageSize || b.Len() != 3*PageSize {
		t.Errorf("pages %d", mem.Pages())
	}
	if mt := mem.Type(); !mt.Shared || mt.Min != 3 || mt.Max != 3 {
		t.Errorf("Type() = %+v", mt)
	}
}

func TestSharedAtomicsConcurrent(t *testing.T) {
	b := newSharedBuf(t)
	const agents, n = 4, 3000
	var as []*threadAgent
	for i := 0; i < agents; i++ {
		as = append(as, newThreadAgent(t, b, Config{}))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2*agents)
	for _, a := range as {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.call("add", ValueI32(n)); err != nil {
				errs <- err
			}
			if _, err := a.call("lockinc", ValueI32(n)); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	total := uint64(agents * n)
	if v := b.Load(0, 4); v != total {
		t.Errorf("i32 add: %d, want %d", v, total)
	}
	if v := b.Load(8, 8); v != total {
		t.Errorf("i64 add: %d, want %d", v, total)
	}
	if v := b.Load(16, 1); v != total&0xff {
		t.Errorf("i8 add: %d, want %d", v, total&0xff)
	}
	if v := b.Load(18, 2); v != total&0xffff {
		t.Errorf("i16 add: %d, want %d", v, total&0xffff)
	}
	if v := b.Load(24, 8); v != -total {
		t.Errorf("i64 sub: %#x, want %#x", v, -total)
	}
	if v := b.Load(36, 4); v != total {
		t.Errorf("lock-protected counter: %d, want %d", v, total)
	}
}

func TestSharedAtomicsSemantics(t *testing.T) {
	b := newSharedBuf(t)
	a := newThreadAgent(t, b, Config{})
	call := func(name string, args ...Value) []Value {
		t.Helper()
		r, err := a.call(name, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
	call("astore64", ValueI32(64), ValueI64(0x1122334455667788))
	if b.Load(64, 8) != 0x1122334455667788 {
		t.Error("i64.atomic.store")
	}
	if r := call("aload8", ValueI32(65)); r[0].I32() != 0x77 {
		t.Errorf("load8_u = %#x", r[0].I32())
	}
	if r := call("xchg64", ValueI32(64), ValueI64(-1)); r[0].I64() != 0x1122334455667788 {
		t.Errorf("xchg64 = %#x", r[0].I64())
	}
	// cmpxchg16: expected is wrapped to 16 bits; a mismatch stores nothing.
	b.Store(80, 2, 0xabcd)
	if r := call("cmpxchg16", ValueI32(80), ValueI32(0x1abcd), ValueI32(0x1234)); r[0].I32() != 0xabcd || b.Load(80, 2) != 0x1234 {
		t.Errorf("cmpxchg16 = %#x, mem %#x", r[0].I32(), b.Load(80, 2))
	}
	if r := call("cmpxchg16", ValueI32(80), ValueI32(0xabcd), ValueI32(0x5555)); r[0].I32() != 0x1234 || b.Load(80, 2) != 0x1234 {
		t.Errorf("cmpxchg16 mismatch = %#x, mem %#x", r[0].I32(), b.Load(80, 2))
	}
	b.Store(88, 4, 0xf0)
	if r := call("rmw32", ValueI32(88), ValueI64(0x10000000f)); r[0].I64() != 0xf0 || b.Load(88, 4) != 0xff {
		t.Errorf("rmw32.or_u = %#x, mem %#x", r[0].I64(), b.Load(88, 4))
	}
	call("fence")
	for _, c := range []struct {
		name string
		args []Value
		code TrapCode
	}{
		{"aload", []Value{ValueI32(2)}, TrapUnalignedAtomic},
		{"aload", []Value{ValueI32(PageSize)}, TrapMemoryOutOfBounds},
		{"aload", []Value{ValueI32(PageSize + 2)}, TrapUnalignedAtomic}, // alignment first, as V8
		{"aload", []Value{ValueI32(-2)}, TrapUnalignedAtomic},
		{"xchg64", []Value{ValueI32(4), ValueI64(0)}, TrapUnalignedAtomic},
		{"notify", []Value{ValueI32(PageSize), ValueI32(1)}, TrapMemoryOutOfBounds},
		{"notify", []Value{ValueI32(1), ValueI32(1)}, TrapUnalignedAtomic},
		{"wait32", []Value{ValueI32(PageSize), ValueI32(0), ValueI64(0)}, TrapMemoryOutOfBounds},
		{"wait64", []Value{ValueI32(4), ValueI64(0), ValueI64(0)}, TrapUnalignedAtomic},
	} {
		_, err := a.call(c.name, c.args...)
		var tr *Trap
		if !errors.As(err, &tr) || tr.Code != c.code {
			t.Errorf("%s%v: %v, want trap %d", c.name, c.args, err, c.code)
		}
	}
	// wait: not-equal, timed-out (0 and 1 ms), on a 64-bit value
	b.Store(96, 8, 5)
	if r := call("wait32", ValueI32(96), ValueI32(4), ValueI64(-1)); r[0].I32() != 1 {
		t.Errorf("wait32 not-equal = %d", r[0].I32())
	}
	if r := call("wait32", ValueI32(96), ValueI32(5), ValueI64(0)); r[0].I32() != 2 {
		t.Errorf("wait32 timeout 0 = %d", r[0].I32())
	}
	start := time.Now()
	if r := call("wait64", ValueI32(96), ValueI64(5), ValueI64(1e6)); r[0].I32() != 2 {
		t.Errorf("wait64 timeout 1ms = %d", r[0].I32())
	}
	if d := time.Since(start); d < time.Millisecond {
		t.Errorf("wait64 returned after %v", d)
	}
	if r := call("wait64", ValueI32(96), ValueI64(5|1<<32), ValueI64(0)); r[0].I32() != 1 {
		t.Errorf("wait64 compares 64 bits: %d", r[0].I32())
	}
	if r := call("notify", ValueI32(96), ValueI32(-1)); r[0].I32() != 0 {
		t.Errorf("notify without waiters = %d", r[0].I32())
	}
}

// staticOOBWasm: (memory 0 0 shared), i32.atomic.load of the argument.
const staticOOBWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x06\x01\x60\x01\x7f\x01\x7f\x03\x02\x01\x00\x05\x04\x01\x03\x00\x00\x07\x07\x01\x03\x6c\x64\x30\x00\x00\x0a\x0a\x01\x08\x00\x20\x00\xfe\x10\x02\x00\x0b"

// TestAtomicStaticOOB: V8 reports an access that cannot fit the declared
// maximum as out of bounds even when it is also misaligned.
func TestAtomicStaticOOB(t *testing.T) {
	m, err := Compile([]byte(staticOOBWasm))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := NewStore(Config{}).Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = inst.Export("ld0").(*Func).Call(ValueI32(2))
	var tr *Trap
	if !errors.As(err, &tr) || tr.Code != TrapMemoryOutOfBounds {
		t.Errorf("unaligned load from a 0-page memory: %v", err)
	}
}

func TestSharedWaitCannotBlock(t *testing.T) {
	b := newSharedBuf(t)
	for _, ag := range []*sharedmem.Agent{sharedmem.NewAgent(false), nil} {
		a := newThreadAgent(t, b, Config{})
		a.store.cfg.Agent = ag
		// V8 traps even when the value differs or the timeout is 0.
		for _, args := range [][]Value{
			{ValueI32(0), ValueI32(1), ValueI64(0)},
			{ValueI32(0), ValueI32(0), ValueI64(-1)},
		} {
			_, err := a.call("wait32", args...)
			var tr *Trap
			if !errors.As(err, &tr) || tr.Code != TrapWaitUnshared || tr.Msg != "Atomics.wait cannot be called in this context" {
				t.Errorf("agent %v: wait32%v = %v", ag, args, err)
			}
		}
		if r, err := a.call("notify", ValueI32(0), ValueI32(1)); err != nil || r[0].I32() != 0 {
			t.Errorf("notify = %v %v", r, err)
		}
	}
}

// waitUntilWaiters polls until n waiters are queued at off.
func waitUntilWaiters(t *testing.T, b *sharedmem.Buffer, off, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for b.Waiters(off) < n {
		if time.Now().After(deadline) {
			t.Fatalf("waiters at %d: %d, want %d", off, b.Waiters(off), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSharedWaitNotifyAcrossStores(t *testing.T) {
	b := newSharedBuf(t)
	waiter := newThreadAgent(t, b, Config{})
	notifier := newThreadAgent(t, b, Config{})
	const k = 3
	waiters := []*threadAgent{waiter}
	for i := 1; i < k; i++ {
		waiters = append(waiters, newThreadAgent(t, b, Config{}))
	}
	res := make(chan int32, k)
	for _, w := range waiters {
		go func() {
			r, err := w.call("wait32", ValueI32(128), ValueI32(0), ValueI64(-1))
			if err != nil {
				res <- -100
				return
			}
			res <- r[0].I32()
		}()
	}
	waitUntilWaiters(t, b, 128, k)
	// notify(count 1) wakes exactly one, then all the rest.
	if r, err := notifier.call("notify", ValueI32(128), ValueI32(1)); err != nil || r[0].I32() != 1 {
		t.Fatalf("notify 1 = %v %v", r, err)
	}
	if got := <-res; got != 0 {
		t.Errorf("wait result %d, want 0 (ok)", got)
	}
	if r, err := notifier.call("notify", ValueI32(128), ValueI32(-1)); err != nil || r[0].I32() != k-1 {
		t.Fatalf("notify all = %v %v", r, err)
	}
	for i := 1; i < k; i++ {
		if got := <-res; got != 0 {
			t.Errorf("wait result %d", got)
		}
	}

	// A Go (JS Atomics) Notify on the buffer wakes a Wasm waiter...
	go func() {
		r, err := waiter.call("wait64", ValueI32(136), ValueI64(0), ValueI64(-1))
		if err != nil {
			res <- -100
			return
		}
		res <- r[0].I32()
	}()
	waitUntilWaiters(t, b, 136, 1)
	if n := b.Notify(136, 1); n != 1 {
		t.Fatalf("Buffer.Notify woke %d", n)
	}
	if got := <-res; got != 0 {
		t.Errorf("wait64 result %d", got)
	}
	// ...and memory.atomic.notify wakes a Buffer.Wait (JS Atomics.wait).
	done := make(chan sharedmem.WaitResult, 1)
	go func() { done <- b.Wait(sharedmem.NewAgent(true), 144, 4, 0, sharedmem.Forever) }()
	waitUntilWaiters(t, b, 144, 1)
	if r, err := notifier.call("notify", ValueI32(144), ValueI32(1)); err != nil || r[0].I32() != 1 {
		t.Fatalf("notify = %v %v", r, err)
	}
	if got := <-done; got != sharedmem.WaitOK {
		t.Errorf("Buffer.Wait = %v", got)
	}
}

func TestSharedWaitInterrupt(t *testing.T) {
	b := newSharedBuf(t)
	errStop := errors.New("stop")
	var mu sync.Mutex
	stop := false
	ag := sharedmem.NewAgent(true)
	a := newThreadAgent(t, b, Config{Agent: ag, Poll: func() error {
		mu.Lock()
		defer mu.Unlock()
		if stop {
			return errStop
		}
		return nil
	}})
	errc := make(chan error, 1)
	go func() {
		_, err := a.call("wait32", ValueI32(0), ValueI32(0), ValueI64(-1))
		errc <- err
	}()
	waitUntilWaiters(t, b, 0, 1)
	mu.Lock()
	stop = true
	mu.Unlock()
	ag.Interrupt()
	select {
	case err := <-errc:
		if err != errStop {
			t.Errorf("interrupted wait: %v, want Poll's error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("interrupt did not wake the wait")
	}
	if !a.inst.Interrupted() {
		t.Error("instance not left trapped")
	}
	if b.Waiters(0) != 0 {
		t.Error("waiter left queued")
	}

	// Interrupted but Poll reports nothing: a trap (RuntimeError).
	ag2 := sharedmem.NewAgent(true)
	a2 := newThreadAgent(t, b, Config{Agent: ag2})
	ag2.Interrupt()
	_, err := a2.call("wait32", ValueI32(0), ValueI32(0), ValueI64(-1))
	var tr *Trap
	if !errors.As(err, &tr) || tr.Code != TrapInterrupted {
		t.Errorf("wait on an interrupted agent: %v", err)
	}
	if !a2.inst.Interrupted() {
		t.Error("instance not left trapped")
	}
}

func TestSharedGrowSeenByOtherStore(t *testing.T) {
	b := newSharedBuf(t)
	a := newThreadAgent(t, b, Config{})
	o := newThreadAgent(t, b, Config{})
	call := func(x *threadAgent, name string, args ...Value) []Value {
		t.Helper()
		r, err := x.call(name, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
	// o caches its 1-page view.
	if r := call(o, "size"); r[0].I32() != 1 {
		t.Fatal("size")
	}
	if _, err := o.call("load", ValueI32(PageSize)); !IsTrap(err) {
		t.Fatalf("load past the end: %v", err)
	}
	if r := call(a, "grow", ValueI32(2)); r[0].I32() != 1 {
		t.Fatalf("grow = %v", r)
	}
	call(a, "store", ValueI32(2*PageSize+8), ValueI32(77))
	// o sees the growth: memory.size, plain loads (fast path), memory.fill
	// (slow path), atomics, Pages and Bytes.
	if r := call(o, "size"); r[0].I32() != 3 {
		t.Errorf("size after another agent's grow = %d", r[0].I32())
	}
	if r := call(o, "load", ValueI32(2*PageSize+8)); r[0].I32() != 77 {
		t.Errorf("load = %d", r[0].I32())
	}
	if o.mem.Pages() != 3 || len(o.mem.Bytes()) != 3*PageSize {
		t.Errorf("Pages %d", o.mem.Pages())
	}
	o2 := newThreadAgent(t, b, Config{}) // fresh view taken before the next grow
	call(a, "grow", ValueI32(1))
	call(o2, "fill", ValueI32(3*PageSize), ValueI32(9), ValueI32(16))
	if b.Load(3*PageSize, 1) != 9 {
		t.Error("fill in grown memory")
	}
	if r := call(o, "aload8", ValueI32(3*PageSize+15)); r[0].I32() != 9 {
		t.Errorf("atomic load in grown memory = %d", r[0].I32())
	}
	// Maximum reached for everybody.
	if r := call(o, "grow", ValueI32(1)); r[0].I32() != -1 {
		t.Errorf("grow past the reservation = %d", r[0].I32())
	}

	// Growth while the other agent is running a loop: it spins on an atomic
	// flag, then reads memory.size.
	b2 := newSharedBuf(t)
	x := newThreadAgent(t, b2, Config{})
	y := newThreadAgent(t, b2, Config{})
	got := make(chan []Value, 1)
	go func() {
		r, err := y.call("spin", ValueI32(0), ValueI32(1))
		if err != nil {
			got <- nil
			return
		}
		s, _ := y.call("load", ValueI32(PageSize))
		got <- append(r, s...)
	}()
	call(x, "grow", ValueI32(1))
	call(x, "store", ValueI32(PageSize), ValueI32(5))
	b2.Store(0, 4, 1)
	r := <-got
	if len(r) != 2 || r[1].I32() != 5 {
		t.Errorf("spin/load = %v", r)
	}
}

func TestSharedBudgets(t *testing.T) {
	const page = int64(PageSize)
	s := NewStore(Config{MaxStoreMemory: 64 * page})
	m, err := s.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 10, HasMax: true}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.MemoryUsed(); got != 10*page {
		t.Errorf("creator charged %d, want the reservation %d", got, 10*page)
	}
	// Growing within the reservation charges nothing more.
	if _, ok := m.Grow(9); !ok || s.MemoryUsed() != 10*page {
		t.Errorf("grow: used %d", s.MemoryUsed())
	}
	// Another Store wrapping the buffer charges nothing.
	s2 := NewStore(Config{MaxStoreMemory: page})
	if _, err := s2.NewSharedMemory(MemoryType{Limits: Limits{Min: 1, Max: 10, HasMax: true}, Shared: true}, m.SharedBuffer()); err != nil {
		t.Fatal(err)
	}
	if s2.MemoryUsed() != 0 {
		t.Errorf("importing Store charged %d", s2.MemoryUsed())
	}
	// The effective maximum is capped by MaxMemoryPages...
	s3 := NewStore(Config{MaxMemoryPages: 4})
	m3, err := s3.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 100, HasMax: true}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if m3.SharedBuffer().Max() != 4*PageSize || s3.MemoryUsed() != 4*page {
		t.Errorf("reservation %d, charged %d", m3.SharedBuffer().Max(), s3.MemoryUsed())
	}
	// ...and shrinks to what the Store budget allows (halving, down to
	// the minimum).
	s4 := NewStore(Config{MaxStoreMemory: 6 * page})
	m4, err := s4.NewMemory(MemoryType{Limits: Limits{Min: 2, Max: 10, HasMax: true}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if m4.SharedBuffer().Max() != 5*PageSize || s4.MemoryUsed() != 5*page {
		t.Errorf("fallback reservation %d, charged %d", m4.SharedBuffer().Max(), s4.MemoryUsed())
	}
	if _, ok := m4.Grow(3); !ok {
		t.Error("grow within the fallback reservation failed")
	}
	if _, ok := m4.Grow(1); ok {
		t.Error("grow past the fallback reservation succeeded")
	}
	if _, err := s4.NewMemory(MemoryType{Limits: Limits{Min: 2, Max: 10, HasMax: true}, Shared: true}); !errors.Is(err, ErrMemoryLimit) {
		t.Errorf("over budget: %v", err)
	}
	if s4.MemoryUsed() != 5*page {
		t.Errorf("failed creation left a charge: %d", s4.MemoryUsed())
	}
}

// TestSharedConcurrentGrow grows a shared memory page by page in one agent
// while others read memory.size and immediately load the last word of
// the memory they saw: growth must be visible without spurious traps.
func TestSharedConcurrentGrow(t *testing.T) {
	for round := 0; round < 20; round++ {
		b := newSharedBuf(t)
		grower := newThreadAgent(t, b, Config{})
		var readers []*threadAgent
		for i := 0; i < 3; i++ {
			readers = append(readers, newThreadAgent(t, b, Config{}))
		}
		var wg sync.WaitGroup
		errs := make(chan error, len(readers))
		for _, rd := range readers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					r, err := rd.call("size")
					if err == nil {
						_, err = rd.call("load", ValueI32(r[0].I32()*PageSize-4))
					}
					if err != nil {
						errs <- err
						return
					}
				}
			}()
		}
		for i := 0; i < 3; i++ {
			if r, err := grower.call("grow", ValueI32(1)); err != nil || r[0].I32() != int32(i+1) {
				t.Fatalf("grow: %v %v", r, err)
			}
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}
}
