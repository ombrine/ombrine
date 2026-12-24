package wasm

import (
	"errors"
	"os"
	"testing"
	"time"
)

// smokeWasm is wat/smoke.wat (fib, sum loop, memory, multi-value, br_table,
// div, infinite loop, infinite recursion) compiled with wat2wasm.
const smokeWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x1b\x05\x60\x01\x7f\x01\x7f\x60\x01\x7f\x01\x7e\x60\x02\x7f\x7f\x01\x7f\x60\x02\x7f\x7f\x02\x7f\x7f\x60\x00\x00\x03\x09\x08\x00\x01\x02\x03\x00\x02\x04\x04\x05\x03\x01\x00\x01\x07\x3a\x09\x03\x6d\x65\x6d\x02\x00\x03\x66\x69\x62\x00\x00\x03\x73\x75\x6d\x00\x01\x05\x6d\x65\x6d\x6f\x70\x00\x02\x04\x73\x77\x61\x70\x00\x03\x03\x74\x62\x6c\x00\x04\x03\x64\x69\x76\x00\x05\x03\x69\x6e\x66\x00\x06\x03\x72\x65\x63\x00\x07\x0a\x87\x01\x08\x1c\x00\x20\x00\x41\x02\x49\x04\x7f\x20\x00\x05\x20\x00\x41\x01\x6b\x10\x00\x20\x00\x41\x02\x6b\x10\x00\x6a\x0b\x0b\x22\x01\x01\x7e\x02\x40\x03\x40\x20\x00\x45\x0d\x01\x20\x01\x20\x00\xad\x7c\x21\x01\x20\x00\x41\x01\x6b\x21\x00\x0c\x00\x0b\x0b\x20\x01\x0b\x0e\x00\x20\x00\x20\x01\x36\x02\x00\x20\x00\x2d\x00\x01\x0b\x06\x00\x20\x01\x20\x00\x0b\x1a\x00\x02\x40\x02\x40\x02\x40\x20\x00\x0e\x02\x00\x01\x02\x0b\x41\x0a\x0f\x0b\x41\x14\x0f\x0b\x41\x1e\x0b\x07\x00\x20\x00\x20\x01\x6d\x0b\x07\x00\x03\x40\x0c\x00\x0b\x0b\x04\x00\x10\x07\x0b"

func smokeInstance(t testing.TB, cfg Config) (*Store, *Instance) {
	m, err := Compile([]byte(smokeWasm))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(cfg)
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, inst
}

func call(t testing.TB, inst *Instance, name string, args ...Value) []Value {
	t.Helper()
	f, _ := inst.Export(name).(*Func)
	if f == nil {
		t.Fatalf("no export %q", name)
	}
	res, err := f.Call(args...)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func TestSmoke(t *testing.T) {
	bugHook = func(where string, r any) { t.Fatalf("bug in %s: %v", where, r) }
	defer func() { bugHook = nil }()
	_, inst := smokeInstance(t, Config{})
	if r := call(t, inst, "fib", ValueI32(20)); r[0].I32() != 6765 {
		t.Errorf("fib(20) = %d", r[0].I32())
	}
	if r := call(t, inst, "sum", ValueI32(100000)); r[0].I64() != 5000050000 {
		t.Errorf("sum = %d", r[0].I64())
	}
	if r := call(t, inst, "memop", ValueI32(100), ValueI32(0x11223344)); r[0].I32() != 0x33 {
		t.Errorf("memop = %#x", r[0].I32())
	}
	if r := call(t, inst, "swap", ValueI32(1), ValueI32(2)); r[0].I32() != 2 || r[1].I32() != 1 {
		t.Errorf("swap = %v", r)
	}
	for i, want := range []int32{10, 20, 30, 30} {
		if r := call(t, inst, "tbl", ValueI32(int32(i))); r[0].I32() != want {
			t.Errorf("tbl(%d) = %d, want %d", i, r[0].I32(), want)
		}
	}
	f := inst.Export("div").(*Func)
	if _, err := f.Call(ValueI32(1), ValueI32(0)); !IsTrap(err) {
		t.Errorf("div by zero: %v", err)
	}
	if _, err := inst.Export("memop").(*Func).Call(ValueI32(65535), ValueI32(0)); !IsTrap(err) {
		t.Errorf("oob store: %v", err)
	}
	if _, err := inst.Export("rec").(*Func).Call(); !errors.Is(err, ErrStackOverflow) {
		t.Errorf("rec: %v", err)
	}
}

func TestSmokeInterrupt(t *testing.T) {
	stop := errors.New("stopped")
	deadline := time.Now().Add(50 * time.Millisecond)
	_, inst := smokeInstance(t, Config{Poll: func() error {
		if time.Now().After(deadline) {
			return stop
		}
		return nil
	}})
	if _, err := inst.Export("inf").(*Func).Call(); err != stop {
		t.Fatalf("inf: %v", err)
	}
}

// BenchmarkKernels runs the research kernels (WASM_KERNELS=path/kernels.wasm).
func BenchmarkKernels(b *testing.B) {
	path := os.Getenv("WASM_KERNELS")
	if path == "" {
		b.Skip("WASM_KERNELS not set")
	}
	bin, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	m, err := Compile(bin)
	if err != nil {
		b.Fatal(err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, make([]Extern, len(m.Imports())))
	if err != nil {
		b.Fatal(err)
	}
	for _, k := range []struct {
		name string
		arg  int32
	}{{"fib", 30}, {"matmul", 2}, {"sha256", 2}, {"sort", 1}, {"bytes", 4}} {
		b.Run(k.name, func(b *testing.B) {
			f := inst.Export(k.name).(*Func)
			for i := 0; i < b.N; i++ {
				r, err := f.Call(ValueI32(k.arg))
				if err != nil {
					b.Fatal(err)
				}
				if i == 0 {
					b.Logf("%s r=%d", k.name, uint32(r[0].I32()))
				}
			}
		})
	}
}
