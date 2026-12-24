package wasm

import (
	"errors"
	"runtime"
	"testing"
)

// limitsWasm is wat/limits.wat: an imported host function, a 1-page
// exported memory, grow(n) and reenter(n) (calls the host with n+1).
const limitsWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x06\x01\x60\x01\x7f\x01\x7f\x02\x0c\x01\x03\x65\x6e\x76\x04\x68\x6f\x73\x74\x00\x00\x03\x03\x02\x00\x00\x05\x03\x01\x00\x01\x07\x18\x03\x03\x6d\x65\x6d\x02\x00\x04\x67\x72\x6f\x77\x00\x01\x07\x72\x65\x65\x6e\x74\x65\x72\x00\x02\x0a\x12\x02\x06\x00\x20\x00\x40\x00\x0b\x09\x00\x20\x00\x41\x01\x6a\x10\x00\x0b"

func limitsInstance(t *testing.T, cfg Config, host HostFunc) (*Store, *Instance) {
	t.Helper()
	m, err := Compile([]byte(limitsWasm))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(cfg)
	if host == nil {
		host = func(args []Value) ([]Value, error) { return []Value{args[0]}, nil }
	}
	h := s.NewHostFunc(&FuncType{Params: []ValType{I32}, Results: []ValType{I32}}, host)
	inst, err := s.Instantiate(m, []Extern{h})
	if err != nil {
		t.Fatal(err)
	}
	return s, inst
}

func TestMemoryPageCap(t *testing.T) {
	_, inst := limitsInstance(t, Config{MaxMemoryPages: 4}, nil)
	mem := inst.Memory()
	grows := 0
	mem.SetGrowHook(func() { grows++ })
	if r := call(t, inst, "grow", ValueI32(3)); r[0].I32() != 1 {
		t.Fatalf("grow(3) = %d, want 1", r[0].I32())
	}
	if r := call(t, inst, "grow", ValueI32(1)); r[0].I32() != -1 {
		t.Fatalf("grow past cap = %d, want -1", r[0].I32())
	}
	if r := call(t, inst, "grow", ValueI32(0)); r[0].I32() != 4 {
		t.Fatalf("grow(0) = %d, want 4", r[0].I32())
	}
	if mem.Pages() != 4 || len(mem.Bytes()) != 4*PageSize {
		t.Fatalf("pages = %d", mem.Pages())
	}
	if grows != 2 || mem.Generation() != 2 {
		t.Errorf("grow hook ran %d times, generation %d; want 2, 2", grows, mem.Generation())
	}
	// A huge delta must fail cleanly, not overflow.
	if r := call(t, inst, "grow", ValueI32(-1)); r[0].I32() != -1 {
		t.Errorf("grow(0xffffffff) = %d", r[0].I32())
	}

	// A module whose minimum exceeds the cap fails to instantiate.
	s := NewStore(Config{MaxMemoryPages: 4})
	if _, err := s.NewMemory(MemoryType{Min: 5}); !errors.Is(err, ErrMemoryLimit) {
		t.Errorf("NewMemory over cap: %v", err)
	}
}

func TestStoreMemoryCap(t *testing.T) {
	s := NewStore(Config{MaxStoreMemory: 3 * PageSize})
	m1, err := s.NewMemory(MemoryType{Min: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NewMemory(MemoryType{Min: 2}); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("second memory over store cap: %v", err)
	}
	if _, ok := m1.Grow(2); ok {
		t.Fatal("grow over store cap succeeded")
	}
	if _, ok := m1.Grow(1); !ok {
		t.Fatal("grow within store cap failed")
	}
	if got := s.MemoryUsed(); got != 3*PageSize {
		t.Errorf("MemoryUsed = %d, want %d", got, 3*PageSize)
	}
	// Tables count against the same budget.
	if _, err := s.NewTable(TableType{Elem: FuncRef, Limits: Limits{Min: 1 << 20}}, Value{Type: FuncRef}); err == nil {
		t.Error("table over store cap succeeded")
	}
	runtime.KeepAlive(m1)
}

func TestMemoryReleasedByGC(t *testing.T) {
	s := NewStore(Config{MaxStoreMemory: 2 * PageSize})
	for i := 0; i < 50; i++ {
		var m *Memory
		var err error
		for try := 0; try < 20; try++ {
			if m, err = s.NewMemory(MemoryType{Min: 2}); err == nil {
				break
			}
			runtime.GC()
		}
		if err != nil {
			t.Fatalf("iteration %d: memory budget not returned after GC: %v", i, err)
		}
		runtime.KeepAlive(m)
	}
}

func TestHostReentryBounded(t *testing.T) {
	var reenter *Func
	depth := 0
	_, inst := limitsInstance(t, Config{MaxHostDepth: 50}, func(args []Value) ([]Value, error) {
		depth = max(depth, int(args[0].I32()))
		r, err := reenter.Call(args[0])
		if err != nil {
			return nil, err
		}
		return r, nil
	})
	reenter = inst.Export("reenter").(*Func)
	_, err := reenter.Call(ValueI32(0))
	if !errors.Is(err, ErrStackOverflow) {
		t.Fatalf("unbounded re-entry: err = %v", err)
	}
	if depth < 10 || depth > 50 {
		t.Errorf("re-entry depth %d", depth)
	}
	// The store is usable afterwards.
	if r := call(t, inst, "grow", ValueI32(0)); r[0].I32() != 1 {
		t.Errorf("after overflow: grow(0) = %d", r[0].I32())
	}
}

func TestHostResultChecked(t *testing.T) {
	_, inst := limitsInstance(t, Config{}, func(args []Value) ([]Value, error) {
		return []Value{ValueI64(1)}, nil // wrong type
	})
	if _, err := inst.Export("reenter").(*Func).Call(ValueI32(0)); err == nil {
		t.Error("host result of the wrong type accepted")
	}
	other := NewStore(Config{})
	f := other.NewHostFunc(&FuncType{}, func([]Value) ([]Value, error) { return nil, nil })
	s := NewStore(Config{})
	if _, err := s.NewGlobal(GlobalType{Type: FuncRef, Mutable: true}, ValueFuncRef(f)); err == nil {
		t.Error("funcref from another store accepted")
	}
}

// brtWasm is wat/brt.wat: a loop whose back-edge is a br_table.
const brtWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x06\x01\x60\x01\x7f\x01\x7f\x03\x02\x01\x00\x07\x07\x01\x03\x62\x72\x74\x00\x00\x0a\x1e\x01\x1c\x01\x01\x7f\x02\x40\x03\x40\x20\x01\x41\x01\x6a\x21\x01\x20\x01\x20\x00\x4f\x0e\x01\x00\x01\x0b\x0b\x20\x01\x0b"

// TestBrTableBackEdgePoll: a br_table back-edge that exhausts the poll
// budget must resume at the branch target.
func TestBrTableBackEdgePoll(t *testing.T) {
	m, err := Compile([]byte(brtWasm))
	if err != nil {
		t.Fatal(err)
	}
	for _, interval := range []int{1, 2, 3, 1024} {
		polls := 0
		s := NewStore(Config{PollInterval: interval, Poll: func() error { polls++; return nil }})
		inst, err := s.Instantiate(m, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r := call(t, inst, "brt", ValueI32(5000)); r[0].I32() != 5000 {
			t.Errorf("interval %d: brt(5000) = %d", interval, r[0].I32())
		}
		if polls == 0 {
			t.Errorf("interval %d: never polled", interval)
		}
	}
}

// TestHookReentryRefused: Poll and grow hooks run with unsaved frames, so
// calls into the Store from them must fail without disturbing the running
// code.
func TestHookReentryRefused(t *testing.T) {
	m, err := Compile([]byte(brtWasm))
	if err != nil {
		t.Fatal(err)
	}
	var inner error
	var f *Func
	s := NewStore(Config{PollInterval: 1, Poll: func() error {
		if inner == nil {
			_, inner = f.Call(ValueI32(3))
		}
		return nil
	}})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	f = inst.Export("brt").(*Func)
	if r := call(t, inst, "brt", ValueI32(100)); r[0].I32() != 100 {
		t.Errorf("brt(100) = %d", r[0].I32())
	}
	if !errors.Is(inner, errHookReentry) {
		t.Errorf("call from Poll: %v", inner)
	}

	_, li := limitsInstance(t, Config{}, nil)
	var growErr error
	grow := li.Export("grow").(*Func)
	li.Memory().SetGrowHook(func() { _, growErr = grow.Call(ValueI32(1)) })
	if r := call(t, li, "grow", ValueI32(1)); r[0].I32() != 1 {
		t.Errorf("grow(1) = %d", r[0].I32())
	}
	if !errors.Is(growErr, errHookReentry) || li.Memory().Pages() != 2 {
		t.Errorf("call from grow hook: %v, pages %d", growErr, li.Memory().Pages())
	}
}

// leakWasm is wat/leak.wat: a function that traps with a funcref on its
// frame.
const leakWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x04\x01\x60\x00\x00\x03\x02\x01\x00\x05\x03\x01\x00\x01\x06\x06\x01\x70\x00\xd2\x00\x0b\x07\x0b\x02\x03\x6d\x65\x6d\x02\x00\x01\x66\x00\x00\x0a\x07\x01\x05\x00\x23\x00\x00\x0b"

// TestNoLeakAfterTrap: a trap must not leave references in the Store that
// keep the instance (and its memory budget) alive.
func TestNoLeakAfterTrap(t *testing.T) {
	m, err := Compile([]byte(leakWasm))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(Config{MaxStoreMemory: 4 * PageSize})
	for i := 0; i < 200; i++ {
		var inst *Instance
		for try := 0; try < 20; try++ {
			if inst, err = s.Instantiate(m, nil); err == nil {
				break
			}
			runtime.GC()
		}
		if err != nil {
			t.Fatalf("iteration %d: %v (memory of trapped instances not released)", i, err)
		}
		if _, err := inst.Export("f").(*Func).Call(); !IsTrap(err) {
			t.Fatalf("f: %v", err)
		}
	}
	if s.refsHW != 0 {
		t.Errorf("refsHW = %d after calls returned", s.refsHW)
	}
	for _, r := range s.refs {
		if r != nil {
			t.Fatal("reference left in Store.refs after a trap")
		}
	}
}

func TestTableLimitAtCompile(t *testing.T) {
	_, err := Compile([]byte("\x00asm\x01\x00\x00\x00\x04\x07\x01\x70\x00\xf6\x80\x80\x30"))
	var ce *CompileError
	if !errors.As(err, &ce) {
		t.Errorf("oversized table: %v, want CompileError", err)
	}
}
