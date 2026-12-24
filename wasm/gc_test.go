package wasm

import (
	"encoding/hex"
	"errors"
	"runtime"
	"testing"
	"time"
)

// gcallocHex: a linked list of structs kept in a global ("list", "sum",
// "drop") and a byte array allocation ("big"). Source:
//
//	(module
//	  (type $node (struct (field (mut (ref null 0))) (field i64)))
//	  (type $bytes (array (mut i8)))
//	  (global $keep (mut (ref null $node)) (ref.null $node))
//	  ;; builds a linked list of n nodes and keeps it in $keep
//	  (func (export "list") (param $n i32)
//	    (local $l (ref null $node))
//	    (block $done (loop $lp
//	      (br_if $done (i32.eqz (local.get $n)))
//	      (local.set $l (struct.new $node (local.get $l) (i64.extend_i32_u (local.get $n))))
//	      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
//	      (br $lp)))
//	    (global.set $keep (local.get $l)))
//	  (func (export "drop") (global.set $keep (ref.null $node)))
//	  (func (export "big") (param $n i32) (result i32)
//	    (array.len (array.new_default $bytes (local.get $n))))
//	  (func (export "sum") (result i64)
//	    (local $l (ref null $node)) (local $s i64)
//	    (local.set $l (global.get $keep))
//	    (block $done (loop $lp
//	      (br_on_null $done (local.get $l))
//	      (struct.get $node 1)
//	      (local.set $s (i64.add (local.get $s)))
//	      (local.set $l (struct.get $node 0 (local.get $l)))
//	      (br $lp)))
//	    (local.get $s)))
const gcallocHex = "0061736d01000000011b065f026300017e005e780160017f0060000060017f017f6000017e03050402030405060701630001d0000b071b04046c69737400000464726f7000010362696700020373756d00030a65042701016300024003402000450d0120012000adfb00002101200041016b21000c000b0b200124000b0600d00024000b09002000fb0701fb0f0b2a02016300017e23002100024003402000d501fb02000120017c21012000fb02000021000c000b0b20010b0051046e616d65021603000200016e01016c020100016e030200016c01017303190200020004646f6e6501026c7003020004646f6e6501026c70040e0200046e6f64650105627974657307070100046b656570"

func gcInstance(t *testing.T, cfg Config) (*Store, *Instance) {
	bin, _ := hex.DecodeString(gcallocHex)
	m, err := Compile(bin)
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

// TestGCObjectsCharged: GC objects count against the Store's memory budget
// while they are reachable and are released when they are collected.
func TestGCObjectsCharged(t *testing.T) {
	s, inst := gcInstance(t, Config{})
	call := func(name string, args ...Value) []Value {
		t.Helper()
		res, err := inst.Export(name).(*Func).Call(args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}
	settle := func() {
		for i := 0; i < 5; i++ {
			runtime.GC()
			time.Sleep(5 * time.Millisecond)
		}
	}
	settle()
	base := s.MemoryUsed()
	const n = 100000
	call("list", ValueI32(n))
	if got := call("sum")[0].I64(); got != n*(n+1)/2 {
		t.Fatalf("sum = %d", got)
	}
	settle()
	if used := s.MemoryUsed() - base; used < n*gcObjectHeader {
		t.Errorf("live list of %d structs charged %d bytes", n, used)
	}
	call("drop")
	for i := 0; i < 50 && s.MemoryUsed()-base > 64<<10; i++ {
		settle()
	}
	if used := s.MemoryUsed() - base; used > 64<<10 {
		t.Errorf("dropped list still charged %d bytes", used)
	}
	// Large arrays carry their own charge.
	if got := call("big", ValueI32(10<<20))[0].I32(); got != 10<<20 {
		t.Fatalf("array.len = %d", got)
	}
	for i := 0; i < 50 && s.MemoryUsed()-base > 64<<10; i++ {
		settle()
	}
	if used := s.MemoryUsed() - base; used > 64<<10 {
		t.Errorf("dropped array still charged %d bytes", used)
	}
}

// TestGCBudget: allocations beyond the Store budget fail with
// ErrMemoryLimit instead of growing the process.
func TestGCBudget(t *testing.T) {
	_, inst := gcInstance(t, Config{MaxStoreMemory: 16 << 20})
	_, err := inst.Export("big").(*Func).Call(ValueI32(64 << 20))
	if !errors.Is(err, ErrMemoryLimit) {
		t.Errorf("64 MiB array with a 16 MiB budget: %v", err)
	}
	_, err = inst.Export("list").(*Func).Call(ValueI32(1 << 20)) // 1M structs > 16 MiB
	if !errors.Is(err, ErrMemoryLimit) {
		t.Errorf("1M structs with a 16 MiB budget: %v", err)
	}
	_, err = inst.Export("big").(*Func).Call(ValueI32(-1))
	if !IsTrap(err) {
		t.Errorf("array of 2^32-1 elements: %v, want a trap", err)
	}
}
