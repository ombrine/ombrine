package wasm

import (
	"errors"
	"math"
	"runtime"
	"testing"
)

// Regression tests for an external review of the engine (C3, C5, C6, C8,
// C9, C10). Modules: wat/bulk.wat, wat/gimport.wat, wat/tsel*.wat and the
// review's binary repros.

// TestBulkOpsReachPoll: memory.fill and table.fill charge the poll budget,
// so straight-line or looping bulk work is interruptible.
func TestBulkOpsReachPoll(t *testing.T) {
	m, err := Compile([]byte("\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x04\x01\x60\x00\x00\x03\x03\x02\x00\x00\x04\x06\x01\x70\x00\xc0\xcf\x24\x05\x06\x01\x01\x80\x02\x80\x02\x07\x11\x02\x05\x66\x69\x6c\x6c\x73\x00\x00\x05\x74\x66\x69\x6c\x6c\x00\x01\x0a\xf8\x03\x02\xe2\x03\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x41\x00\x41\x2a\x41\x80\x80\x80\x08\xfc\x0b\x00\x0b\x12\x00\x03\x40\x41\x00\xd0\x70\x41\xa0\xc2\x1e\xfc\x11\x00\x0c\x00\x0b\x0b"))
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	for _, name := range []string{"fills", "tfill"} {
		polls := 0
		s := NewStore(Config{Poll: func() error { polls++; return stop }})
		inst, err := s.Instantiate(m, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inst.Export(name).(*Func).Call(); err != stop || polls != 1 {
			t.Errorf("%s: err = %v, polls = %d; want the Poll error", name, err, polls)
		}
	}
}

func TestCrossStoreGlobalImport(t *testing.T) {
	m, err := Compile([]byte("\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x05\x01\x60\x00\x01\x7f\x02\x08\x01\x01\x61\x01\x67\x03\x7f\x00\x03\x02\x01\x00\x07\x07\x01\x03\x67\x65\x74\x00\x00\x0a\x06\x01\x04\x00\x23\x00\x0b"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewStore(Config{}).NewGlobal(GlobalType{Type: I32}, ValueI32(7))
	if err != nil {
		t.Fatal(err)
	}
	var le *LinkError
	if _, err := NewStore(Config{}).Instantiate(m, []Extern{g}); !errors.As(err, &le) {
		t.Errorf("global from another Store: err = %v, want LinkError", err)
	}
}

// elemModule builds a module with a passive element segment of n entries
// and an export "drop" doing elem.drop 0.
func elemModule(n int) []byte {
	leb := func(v int) []byte {
		var b []byte
		for {
			c := byte(v & 0x7f)
			v >>= 7
			if v == 0 {
				return append(b, c)
			}
			b = append(b, c|0x80)
		}
	}
	sec := func(id byte, p []byte) []byte { return append(append([]byte{id}, leb(len(p))...), p...) }
	b := []byte("\x00asm\x01\x00\x00\x00")
	b = append(b, sec(1, []byte{1, 0x60, 0, 0})...)
	b = append(b, sec(3, []byte{2, 0, 0})...)
	b = append(b, sec(7, []byte{1, 4, 'd', 'r', 'o', 'p', 0, 1})...)
	elem := append([]byte{1, 1, 0}, leb(n)...)
	elem = append(elem, make([]byte, n)...)
	b = append(b, sec(9, elem)...)
	b = append(b, sec(10, []byte{2, 2, 0, 0x0b, 5, 0, 0xfc, 0x0d, 0, 0x0b})...)
	return b
}

func TestElemSegmentsCharged(t *testing.T) {
	m, err := Compile(elemModule(100000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(Config{MaxStoreMemory: 1 << 20}).Instantiate(m, nil); !errors.Is(err, ErrMemoryLimit) {
		t.Errorf("1.6 MB of element entries under a 1 MiB budget: err = %v", err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.MemoryUsed(); got != 100000*tableEntryBytes {
		t.Errorf("MemoryUsed = %d after instantiation", got)
	}
	call(t, inst, "drop")
	if got := s.MemoryUsed(); got != 0 {
		t.Errorf("MemoryUsed = %d after elem.drop", got)
	}
	runtime.KeepAlive(inst)
}

func TestReviewValidation(t *testing.T) {
	for _, c := range []struct {
		name, bin string
		valid     bool
	}{
		{"typed select f64 on i32 operands", "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x05\x01\x60\x00\x01\x7c\x03\x02\x01\x00\x0a\x0d\x01\x0b\x00\x41\x01\x41\x02\x41\x00\x1c\x01\x7c\x0b", false},
		{"typed select f64 after unreachable into i32.add", "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x05\x01\x60\x00\x01\x7f\x03\x02\x01\x00\x0a\x0b\x01\x09\x00\x00\x1c\x01\x7c\x41\x01\x6a\x0b", false},
		{"typed select i32", "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x05\x01\x60\x00\x01\x7f\x03\x02\x01\x00\x0a\x0d\x01\x0b\x00\x41\x01\x41\x02\x41\x00\x1c\x01\x7f\x0b", true},
		{"table of i32 with init expr", "\x00\x61\x73\x6d\x01\x00\x00\x00\x04\x09\x01\x40\x00\x7f\x00\x01\x41\x00\x0b", false},
		{"imported table of i32", "\x00\x61\x73\x6d\x01\x00\x00\x00\x02\x09\x01\x01\x61\x01\x74\x01\x7f\x00\x01", false},
		{"imported table with init expr", "\x00\x61\x73\x6d\x01\x00\x00\x00\x02\x0e\x01\x01\x61\x01\x74\x01\x40\x00\x70\x00\x01\xd0\x70\x0b", false},
		{"table init expr without typed function references", "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x05\x01\x60\x00\x01\x7f\x03\x02\x01\x00\x04\x09\x01\x40\x00\x70\x00\x02\xd2\x00\x0b\x07\x09\x02\x01\x74\x01\x00\x01\x66\x00\x00\x0a\x06\x01\x04\x00\x41\x2a\x0b", false},
		{"i32.atomic.load align=0", "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x05\x01\x60\x00\x01\x7f\x03\x02\x01\x00\x05\x03\x01\x00\x01\x07\x05\x01\x01\x66\x00\x00\x0a\x0a\x01\x08\x00\x41\x00\xfe\x10\x00\x00\x0b", false},
	} {
		_, err := CompileFeatures([]byte(c.bin), FeaturesM1) // M1 rules (some are valid with typed function references)
		if (err == nil) != c.valid {
			t.Errorf("%s: err = %v, want valid=%v", c.name, err, c.valid)
		}
	}
}

// TestTableElemTypeChecked: a numeric Value is not silently stored as null.
func TestTableElemTypeChecked(t *testing.T) {
	s := NewStore(Config{})
	tt := TableType{Elem: FuncRef, Limits: Limits{Min: 1}}
	if _, err := s.NewTable(tt, ValueI32(1)); err == nil {
		t.Error("NewTable accepted an i32 initial value")
	}
	tb, err := s.NewTable(tt, Value{Type: FuncRef})
	if err != nil {
		t.Fatal(err)
	}
	if err := tb.Set(0, ValueI32(1)); err == nil {
		t.Error("Table.Set accepted an i32 value")
	}
	if _, ok := tb.Grow(1, ValueI32(1)); ok {
		t.Error("Table.Grow accepted an i32 value")
	}
}

// TestMemoryPageClamp: by default a memory fits a JS ArrayBuffer
// (at most 2^31-1 bytes), and an embedder's page cap is clamped so that
// the byte length fits an int on 32-bit platforms.
func TestMemoryPageClamp(t *testing.T) {
	if uint64(DefaultMaxMemoryPages)*PageSize > 1<<31-1 {
		t.Errorf("DefaultMaxMemoryPages = %d exceeds the ArrayBuffer limit", DefaultMaxMemoryPages)
	}
	s := NewStore(Config{MaxMemoryPages: MaxPages})
	if uint64(s.cfg.MaxMemoryPages)*PageSize > uint64(math.MaxInt) {
		t.Errorf("MaxMemoryPages = %d overflows int", s.cfg.MaxMemoryPages)
	}
}

// intrWasm is wat/intr.wat: an endless loop, a call to import env.h and
// add.
const intrWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x0a\x02\x60\x00\x00\x60\x02\x7f\x7f\x01\x7f\x02\x09\x01\x03\x65\x6e\x76\x01\x68\x00\x00\x03\x04\x03\x00\x00\x01\x06\x06\x01\x7f\x01\x41\x00\x0b\x07\x16\x03\x04\x6c\x6f\x6f\x70\x00\x01\x05\x63\x61\x6c\x6c\x68\x00\x02\x03\x61\x64\x64\x00\x03\x0a\x1d\x03\x0e\x00\x03\x40\x23\x00\x41\x01\x6a\x24\x00\x0c\x00\x0b\x0b\x04\x00\x10\x00\x0b\x07\x00\x20\x00\x20\x01\x6a\x0b"

// TestInterruptLeavesInstanceTrapped: an instance whose code was stopped
// by a Poll abort (or by an interrupt inside a host import) is not
// re-entered half-updated: later calls fail with TrapInterrupted, while
// other instances of the Store keep working.
func TestInterruptLeavesInstanceTrapped(t *testing.T) {
	m, err := Compile([]byte(intrWasm))
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	var s *Store
	interruptInHost := false
	s = NewStore(Config{Poll: func() error { return stop }})
	h := s.NewHostFunc(&FuncType{}, func([]Value) ([]Value, error) {
		if interruptInHost {
			s.MarkInterrupted()
			return nil, stop
		}
		return nil, nil
	})
	inst := func() *Instance {
		i, err := s.Instantiate(m, []Extern{h})
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	add := func(i *Instance) error {
		_, err := i.Export("add").(*Func).Call(ValueI32(1), ValueI32(2))
		return err
	}
	isInterrupted := func(err error) bool {
		var tr *Trap
		return errors.As(err, &tr) && tr.Code == TrapInterrupted
	}

	a := inst()
	if _, err := a.Export("loop").(*Func).Call(); err != stop {
		t.Fatalf("loop: %v", err)
	}
	if err := add(a); !a.Interrupted() || !isInterrupted(err) {
		t.Errorf("after a Poll abort: Interrupted=%v, add err=%v", a.Interrupted(), err)
	}

	b := inst()
	if err := add(b); err != nil {
		t.Errorf("fresh instance: %v", err)
	}
	if _, err := b.Export("callh").(*Func).Call(); err != nil || b.Interrupted() {
		t.Errorf("host call: err=%v Interrupted=%v", err, b.Interrupted())
	}
	// An ordinary host error (a JS exception) leaves the instance usable.
	c := inst()
	plain := s.NewHostFunc(&FuncType{}, func([]Value) ([]Value, error) { return nil, stop })
	ci, err := s.Instantiate(m, []Extern{plain})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ci.Export("callh").(*Func).Call(); err != stop || ci.Interrupted() {
		t.Errorf("plain host error: err=%v Interrupted=%v", err, ci.Interrupted())
	}
	interruptInHost = true
	if _, err := c.Export("callh").(*Func).Call(); err != stop {
		t.Fatalf("callh: %v", err)
	}
	if err := add(c); !c.Interrupted() || !isInterrupted(err) {
		t.Errorf("after an interrupt in a host import: Interrupted=%v, add err=%v", c.Interrupted(), err)
	}
	interruptInHost = false
	if err := add(b); err != nil {
		t.Errorf("unrelated instance after interrupts: %v", err)
	}
}
