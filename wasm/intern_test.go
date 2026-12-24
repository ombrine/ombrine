package wasm

import (
	"runtime"
	"testing"
	"time"
)

// sigModule returns a module whose type section has count distinct
// signatures of n i32/i64 params and n i32 results, numbered from start.
func sigModule(start, count, n int) []byte {
	leb := func(b []byte, v uint32) []byte {
		for v >= 0x80 {
			b = append(b, byte(v)|0x80)
			v >>= 7
		}
		return append(b, byte(v))
	}
	p := leb(nil, uint32(count))
	for i := start; i < start+count; i++ {
		p = append(p, 0x60)
		p = leb(p, uint32(n))
		for j := 0; j < n; j++ {
			v := byte(0x7f)
			if j < 30 && i&(1<<j) != 0 {
				v = 0x7e
			}
			p = append(p, v)
		}
		p = leb(p, uint32(n))
		for j := 0; j < n; j++ {
			p = append(p, 0x7f)
		}
	}
	b := []byte{0, 'a', 's', 'm', 1, 0, 0, 0, 1}
	return append(leb(b, uint32(len(p))), p...)
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func registrySize() int {
	typeRegistry.Lock()
	defer typeRegistry.Unlock()
	return len(typeRegistry.groups)
}

// TestTypeRegistryBounded: the process-wide canonical type registry does
// not keep attacker-chosen types alive (a review found the old signature
// interner pinned ~2 GiB through WebAssembly.validate): entries go away
// with the modules that use them.
func TestTypeRegistryBounded(t *testing.T) {
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	n0 := registrySize()
	before := liveHeap()
	for _, start := range []int{0, 1024, 2048, 3072} {
		if _, err := Compile(sigModule(start, 1024, 1000)); err != nil { // 8 MB of long signatures
			t.Fatal(err)
		}
	}
	for start := 0; start < 6*8192; start += 8192 {
		if _, err := Compile(sigModule(start, 8192, 20)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 50 && registrySize() > n0+16; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if n := registrySize(); n > n0+16 {
		t.Errorf("registry holds %d groups after the modules were dropped (was %d)", n, n0)
	}
	if grown := int64(liveHeap()) - int64(before); grown > 2<<20 {
		t.Errorf("compiling and dropping modules retained %d KiB", grown>>10)
	}
}

// TestLongSignaturesLinear: decoding long signatures costs time linear in
// their size (the fork's signature key used to be built quadratically).
func TestLongSignaturesLinear(t *testing.T) {
	bin := sigModule(0, 2048, 1000) // 4 MB
	start := time.Now()
	if _, err := Compile(bin); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("compiling 2048 signatures of 2000 types took %v", d)
	}
}

// TestCanonicalTypes: equivalent signatures of different modules and
// host functions share one canonical type, also for long signatures.
func TestCanonicalTypes(t *testing.T) {
	long := &FuncType{Params: make([]ValType, 300), Results: []ValType{I32}}
	for i := range long.Params {
		long.Params[i] = I32
	}
	same := &FuncType{Params: long.Params, Results: []ValType{I32}}
	other := &FuncType{Params: long.Params, Results: []ValType{I64}}
	if funcDef(long) != funcDef(same) || funcDef(long) == funcDef(other) {
		t.Error("canonical function types wrong")
	}
	m1, err := Compile(sigModule(5, 3, 4))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := Compile(sigModule(4, 3, 4))
	if err != nil {
		t.Fatal(err)
	}
	if m1.defs[0] != m2.defs[1] || m1.defs[0] == m2.defs[0] {
		t.Error("equal signatures of two modules are not canonicalized")
	}
}

// TestModuleCharged: a Module's decoded sections and IR count against the
// process budget while it is alive and are released when it is collected.
func TestModuleCharged(t *testing.T) {
	for i := 0; i < 5; i++ { // let earlier tests' cleanups run
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	used := ProcessMemoryUsed
	base := used()
	m, err := Compile([]byte(retbrWasm))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := NewStore(Config{}).Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range inst.Exports() {
		if f, ok := e.Extern.(*Func); ok && len(f.Type().Params) == 0 {
			f.Call() // translate
		}
	}
	if used := used() - base; used < moduleBaseCost(m.Size()) {
		t.Errorf("live module charged %d bytes", used)
	}
	m, inst = nil, nil
	for i := 0; i < 50 && used() > base; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if used := used() - base; used > 0 {
		t.Errorf("collected module still charged %d bytes", used)
	}
}
