package wasm

import "testing"

// atomicsWasm is wat/atomics.wat (wat2wasm --enable-threads).
const atomicsWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x0c\x02\x60\x00\x04\x7f\x7f\x7e\x7f\x60\x00\x01\x7f\x03\x04\x03\x00\x01\x01\x05\x04\x01\x01\x01\x01\x07\x1a\x03\x03\x72\x6d\x77\x00\x00\x09\x75\x6e\x61\x6c\x69\x67\x6e\x65\x64\x00\x01\x04\x77\x61\x69\x74\x00\x02\x0a\x4b\x03\x33\x00\x41\x08\x41\x28\x36\x02\x00\x41\x08\x41\x02\xfe\x1e\x02\x00\x1a\x41\x08\xfe\x10\x02\x00\x41\x08\x41\xaa\x02\x41\x07\xfe\x4a\x00\x00\x41\x10\x42\x01\xfe\x26\x03\x00\x41\x08\x41\x01\xfe\x00\x02\x00\x0b\x08\x00\x41\x02\xfe\x10\x02\x00\x0b\x0c\x00\x41\x00\x41\x00\x42\x00\xfe\x01\x02\x00\x0b"

func TestAtomicsUnshared(t *testing.T) {
	m, err := Compile([]byte(atomicsWasm))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := call(t, inst, "rmw")
	// add: 40+2=42; load 42; cmpxchg8 expects 0x2a (0x12a wrapped) == 42 -> stores 7, returns 42;
	// i64 sub on 0 returns 0; notify returns 0.
	if r[0].I32() != 42 || r[1].I32() != 42 || r[2].I64() != 0 || r[3].I32() != 0 {
		t.Errorf("rmw = %v", r)
	}
	if b := inst.Memory().Bytes()[8]; b != 7 {
		t.Errorf("cmpxchg stored %d", b)
	}
	if v := inst.Memory().Bytes()[16]; v != 0xff {
		t.Errorf("i64 sub stored %#x", v)
	}
	if _, err := inst.Export("unaligned").(*Func).Call(); !IsTrap(err) || err.(*Trap).Code != TrapUnalignedAtomic {
		t.Errorf("unaligned: %v", err)
	}
	if _, err := inst.Export("wait").(*Func).Call(); !IsTrap(err) || err.(*Trap).Code != TrapWaitUnshared {
		t.Errorf("wait: %v", err)
	}
	// Shared memories (threads) are accepted: see threads_test.go.
}
