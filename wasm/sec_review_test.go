package wasm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"browser/wasm/internal/wazero/leb128"
)

func secU32(b []byte, v uint32) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			c |= 0x80
		}
		b = append(b, c)
		if v == 0 {
			return b
		}
	}
}

func secS33(b []byte, v int64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		more := !((v == 0 && c&0x40 == 0) || (v == -1 && c&0x40 != 0))
		if more {
			c |= 0x80
		}
		b = append(b, c)
		if !more {
			return b
		}
	}
}

func secSection(id byte, payload []byte) []byte {
	out := []byte{id}
	out = secU32(out, uint32(len(payload)))
	return append(out, payload...)
}

func secModule(secs ...[]byte) []byte {
	out := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	for _, s := range secs {
		out = append(out, s...)
	}
	return out
}

func secVec(elems ...[]byte) []byte {
	out := secU32(nil, uint32(len(elems)))
	for _, e := range elems {
		out = append(out, e...)
	}
	return out
}

func secName(s string) []byte {
	out := secU32(nil, uint32(len(s)))
	return append(out, s...)
}

// WASM-01: evalConst ref.null advances only 1 byte instead of decoding s33 LEB128.
// Type index 1408 encodes as s33 LEB128 [0x80, 0x0b]. Skipping only 1 byte makes
// evalConst read 0x0b as OpcodeEnd and initialize a non-nullable (ref $S) global to nil!
func TestSecEvalConstRefNullMultiByte(t *testing.T) {
	// 1409 empty func types (0..1408) + type 1409: struct with field (ref null 1408).
	const refIdx = 1408 // s33: 0x80 0x0b
	const structIdx = 1409
	types := make([][]byte, 0, structIdx+1)
	for i := 0; i <= refIdx; i++ {
		types = append(types, []byte{0x60, 0x00, 0x00})
	}
	// struct: 0x5f, 1 field: ref null 1408 (0x63 <s33 1408>), immut (0x00)
	st := []byte{0x5f, 0x01, 0x63}
	st = secS33(st, refIdx)
	st = append(st, 0x00)
	types = append(types, st)

	// Global 0: immutable non-nullable (ref structIdx)
	// Init: ref.null 1408; struct.new structIdx; end
	glob := []byte{0x64}
	glob = secS33(glob, structIdx)
	glob = append(glob, 0x00) // immutable
	glob = append(glob, 0xd0) // ref.null
	glob = secS33(glob, refIdx)
	glob = append(glob, 0xfb, 0x00) // struct.new
	glob = secU32(glob, structIdx)
	glob = append(glob, 0x0b) // end

	// Export global 0 as "g"
	exp := append(secName("g"), 0x03, 0x00)

	bin := secModule(
		secSection(1, secVec(types...)),
		secSection(6, secVec(glob)),
		secSection(7, secVec(exp)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile valid GC module failed: %v", err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate failed: %v", err)
	}
	g := inst.Export("g").(*Global)
	v := g.Get()
	if v.Ref == nil {
		t.Fatalf("WASM-01 confirmed: non-nullable (ref $S) global initialized to nil via ref.null %d desync", refIdx)
	}
	if _, ok := v.Ref.(*Struct); !ok {
		t.Fatalf("expected *Struct in non-nullable global, got %T", v.Ref)
	}
}

// WASM-02: validator value stack must be bounded in-loop well below 1<<27.
// Calling a 1000-result function 2000 times pushes 2,000,000 values onto the validator stack;
// it must fail fast instead of growing without bound.
func TestSecValidatorStackBounded(t *testing.T) {
	// Type 0: () -> (i32 * 1000)
	t0 := []byte{0x60, 0x00}
	t0 = secU32(t0, 1000)
	for i := 0; i < 1000; i++ {
		t0 = append(t0, 0x7f)
	}
	// Type 1: () -> ()
	t1 := []byte{0x60, 0x00, 0x00}

	// Func 0 (type 0): unreachable; end
	f0 := []byte{0x00, 0x00, 0x0b}
	b0 := append(secU32(nil, uint32(len(f0))), f0...)

	// Func 1 (type 1): 2000x (call 0), unreachable, end -> pushes 2,000,000 values
	var f1 []byte
	f1 = append(f1, 0x00) // 0 locals
	for i := 0; i < 2000; i++ {
		f1 = append(f1, 0x10, 0x00) // call 0
	}
	f1 = append(f1, 0x00, 0x0b) // unreachable; end
	b1 := append(secU32(nil, uint32(len(f1))), f1...)

	bin := secModule(
		secSection(1, secVec(t0, t1)),
		secSection(3, secVec([]byte{0}, []byte{1})),
		secSection(10, secVec(b0, b1)),
	)
	if _, err := Compile(bin); err == nil {
		t.Fatalf("WASM-02 confirmed: validator accepted 2,000,000-slot operand stack (exceeding runtime MaxStackSlots)")
	}
}

// WASM-03: br_on_null / br_on_non_null / br_on_cast / br_on_cast_fail backward loops
// must decrement poll budget and abort on Config.Poll.
func TestSecBrNullBrCastInterruptible(t *testing.T) {
	errStop := errors.New("stop")

	// 1. (loop $l (ref.null func) (br_on_null $l) drop)
	makeLoop := func(t *testing.T, types [][]byte, funcType byte, body []byte) []byte {
		fb := append([]byte{0x00}, body...)
		fb = append(fb, 0x0b)
		code := append(secU32(nil, uint32(len(fb))), fb...)
		exp := append(secName("f"), 0x00, 0x00)
		return secModule(
			secSection(1, secVec(types...)),
			secSection(3, secVec([]byte{funcType})),
			secSection(7, secVec(exp)),
			secSection(10, secVec(code)),
		)
	}

	cases := []struct {
		name  string
		types [][]byte
		body  []byte
		args  []Value
	}{
		{
			name:  "br_on_null",
			types: [][]byte{{0x60, 0x00, 0x00}},
			// loop () [ref.null func; br_on_null 0; drop] end
			body: []byte{0x03, 0x40, 0xd0, 0x70, 0xd5, 0x00, 0x1a, 0x0b},
		},
		{
			name:  "br_on_non_null",
			types: [][]byte{{0x60, 0x00, 0x00}, {0x60, 0x01, 0x6e, 0x00}}, // type 1: (anyref) -> ()
			// i32.const 0; ref.i31; loop (param anyref) [br_on_non_null 0] end
			body: []byte{0x41, 0x00, 0xfb, 0x1c, 0x03, 0x01, 0xd6, 0x00, 0x0b},
		},
		{
			name:  "br_on_cast",
			types: [][]byte{{0x60, 0x00, 0x00}, {0x60, 0x01, 0x6e, 0x00}},
			// i32.const 0; ref.i31; loop (param anyref) [br_on_cast flags=3 l=0 any i31; drop] end
			body: []byte{0x41, 0x00, 0xfb, 0x1c, 0x03, 0x01, 0xfb, 0x18, 0x03, 0x00, 0x6e, 0x6c, 0x1a, 0x0b},
		},
		{
			name:  "br_on_cast_fail",
			types: [][]byte{{0x60, 0x00, 0x00}, {0x60, 0x01, 0x6e, 0x00}},
			// ref.null any; loop (param anyref) [br_on_cast_fail flags=1 l=0 any i31; drop] end
			body: []byte{0xd0, 0x6e, 0x03, 0x01, 0xfb, 0x19, 0x01, 0x00, 0x6e, 0x6c, 0x1a, 0x0b},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := makeLoop(t, tc.types, 0, tc.body)
			m, err := Compile(bin)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			var polls atomic.Int32
			s := NewStore(Config{
				PollInterval: 32,
				Poll: func() error {
					if polls.Add(1) >= 2 {
						return errStop
					}
					return nil
				},
			})
			inst, err := s.Instantiate(m, nil)
			if err != nil {
				t.Fatalf("Instantiate: %v", err)
			}
			fn := inst.Export("f").(*Func)
			done := make(chan error, 1)
			go func() {
				_, err := fn.Call()
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, errStop) {
					t.Fatalf("got err=%v, want errStop", err)
				}
			case <-time.After(300 * time.Millisecond):
				t.Fatalf("WASM-03 confirmed: %s infinite loop ignored Config.Poll (hung >300ms)", tc.name)
			}
		})
	}
}

// WASM-04: nested try...delegate translation must not be O(N^3).
func TestSecDelegateLegacyTranslateLinear(t *testing.T) {
	const N = 2500
	var body []byte
	body = append(body, 0x00) // 0 locals
	for i := 0; i < N; i++ {
		body = append(body, 0x06, 0x40) // try ()
	}
	for i := 0; i < N; i++ {
		body = append(body, 0x18) // delegate
		body = secU32(body, uint32(N-1-i))
	}
	body = append(body, 0x0b) // end func
	code := append(secU32(nil, uint32(len(body))), body...)
	exp := append(secName("f"), 0x00, 0x00)
	bin := secModule(
		secSection(1, secVec([]byte{0x60, 0x00, 0x00})),
		secSection(3, secVec([]byte{0})),
		secSection(7, secVec(exp)),
		secSection(10, secVec(code)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	start := time.Now()
	if _, err := inst.Export("f").(*Func).Call(); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Fatalf("WASM-04 confirmed: translating %d nested try/delegate took %v (cubic blowup)", N, d)
	}
}

// WASM-05: type canonicalization keyBuf.ref must be O(1), not O(recGroupSize),
// and recGroup.refs must be deduplicated.
func TestSecTypeCanonLinear(t *testing.T) {
	const recSize = 50000
	const nFields = 4000
	// Rec group 0: recSize empty func types
	rg0 := []byte{0x4e}
	rg0 = secU32(rg0, recSize)
	for i := 0; i < recSize; i++ {
		rg0 = append(rg0, 0x60, 0x00, 0x00)
	}
	// Type recSize: struct with nFields fields referencing last type (recSize-1)
	st := []byte{0x5f}
	st = secU32(st, nFields)
	for i := 0; i < nFields; i++ {
		st = append(st, 0x63)
		st = secS33(st, recSize-1)
		st = append(st, 0x00)
	}
	bin := secModule(secSection(1, secVec(rg0, st)))

	start := time.Now()
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("WASM-05 confirmed: canonicalizing %d-type rec group with %d refs took %v (quadratic)", recSize, nFields, d)
	}
	if got := m.defs[recSize-1].recPos; got != recSize-1 {
		t.Fatalf("WASM-05: recPos = %d, want %d", got, recSize-1)
	}
	if got := len(m.defs[recSize].group.refs); got > 1 {
		t.Fatalf("WASM-05 confirmed: recGroup.refs not deduplicated: len=%d, want 1", got)
	}
}

// WASM-06: OpenSSL AES_encrypt intrinsic must not run on shared memory (TOCTOU double-fetch).
func TestSecAESIntrinsicSharedMemoryDisabled(t *testing.T) {
	body := intrMustHex(intrAESBody)
	// Build module with SHARED memory 0 (min=5, max=5, shared) and AES_encrypt body.
	t0 := []byte{0x60, 0x03, 0x7f, 0x7f, 0x7f, 0x00}
	// memory limits: flags=3 (hasMax|shared), min=5, max=5
	memSec := secVec([]byte{0x03, intrMinPage, intrMinPage})
	// locals: 9 i32 locals (0x01, 0x09, 0x7f)
	fb := append([]byte{0x01, 0x09, 0x7f}, body...)
	code0 := append(secU32(nil, uint32(len(fb))), fb...)
	// Wrapper func 1 calling func 0 so opCall dispatches ccf.native
	wfb := []byte{0x00, 0x20, 0x00, 0x20, 0x01, 0x20, 0x02, 0x10, 0x00, 0x0b}
	code1 := append(secU32(nil, uint32(len(wfb))), wfb...)
	exp := append(secName("aes"), 0x00, 0x01)
	bin := secModule(
		secSection(1, secVec(t0)),
		secSection(3, secVec([]byte{0}, []byte{0})),
		secSection(5, memSec),
		secSection(7, secVec(exp)),
		secSection(10, secVec(code0, code1)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	mem := inst.Memory().Bytes()
	// Set rounds = 10 at key(0)+240
	binary.LittleEndian.PutUint32(mem[240:], 10)
	before := intrinsicRuns.Load()
	if _, err := inst.Export("aes").(*Func).Call(ValueI32(0), ValueI32(16), ValueI32(0)); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if intrinsicRuns.Load() != before {
		t.Fatalf("WASM-06 confirmed: AES intrinsic executed on shared memory (TOCTOU double-fetch hazard)")
	}
}

// WASM-07: Signed LEB128 decoders omit bit 6 (0x40) on max-length byte,
// causing validator/translator divergence on 5-byte s33 heap types.
func TestSecSignedLEB128Bit6(t *testing.T) {
	// 5-byte s33 with bit 6 set (0x40) and low bits 0: invalid non-canonical sign extension.
	badS33 := []byte{0x80, 0x80, 0x80, 0x80, 0x40}
	if _, _, err := leb128.LoadInt33AsInt64(badS33); err == nil {
		t.Errorf("WASM-07 confirmed: LoadInt33AsInt64 accepted invalid bit-6 encoding %x", badS33)
	}
	badS32 := []byte{0x80, 0x80, 0x80, 0x80, 0x40}
	if _, _, err := leb128.LoadInt32(badS32); err == nil {
		t.Errorf("WASM-07 confirmed: LoadInt32 accepted invalid bit-6 encoding %x", badS32)
	}
	badS64 := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x40}
	if _, _, err := leb128.LoadInt64(badS64); err == nil {
		t.Errorf("WASM-07 confirmed: LoadInt64 accepted invalid bit-6 encoding %x", badS64)
	}

	// End-to-end: function body with `ref.null <badS33>; drop; end`.
	// Before fix: Compile accepts it, then Call panics in translator (ErrInternal)!
	fb := []byte{0x00, 0xd0}
	fb = append(fb, badS33...)
	fb = append(fb, 0x1a, 0x0b)
	code := append(secU32(nil, uint32(len(fb))), fb...)
	exp := append(secName("f"), 0x00, 0x00)
	bin := secModule(
		secSection(1, secVec([]byte{0x60, 0x00, 0x00})),
		secSection(3, secVec([]byte{0})),
		secSection(7, secVec(exp)),
		secSection(10, secVec(code)),
	)
	if _, err := Compile(bin); err == nil {
		t.Fatalf("WASM-07 confirmed: Compile accepted invalid bit-6 s33 heap type in ref.null")
	}
}

// WASM-08: Cross-Store isolation for *Struct, *Array, and *Exception.
func TestSecCrossStoreGCIsolation(t *testing.T) {
	// Module A: defines func $secret() -> i32 { 42 } and struct $S { (ref $sig) }
	// exports makeStruct() -> (ref $S), makeArray() -> (ref $A)
	tSig := []byte{0x60, 0x00, 0x01, 0x7f}               // 0: () -> i32
	tStruct := []byte{0x5f, 0x01, 0x64, 0x00, 0x00}      // 1: struct { (ref 0) }
	tArr := []byte{0x5e, 0x64, 0x00, 0x00}               // 2: array (ref 0)
	tMakeS := []byte{0x60, 0x00, 0x01, 0x64, 0x01}       // 3: () -> (ref 1)
	tMakeA := []byte{0x60, 0x00, 0x01, 0x64, 0x02}       // 4: () -> (ref 2)
	tCallS := []byte{0x60, 0x01, 0x63, 0x01, 0x01, 0x7f} // 5: ((ref null 1)) -> i32
	tCallA := []byte{0x60, 0x01, 0x63, 0x02, 0x01, 0x7f} // 6: ((ref null 2)) -> i32

	// Func 0 ($secret): i32.const 42
	f0 := []byte{0x00, 0x41, 42, 0x0b}
	// Func 1 (makeS): ref.func 0; struct.new 1
	f1 := []byte{0x00, 0xd2, 0x00, 0xfb, 0x00, 0x01, 0x0b}
	// Func 2 (makeA): ref.func 0; i32.const 1; array.new 2
	f2 := []byte{0x00, 0xd2, 0x00, 0x41, 0x01, 0xfb, 0x06, 0x02, 0x0b}
	// Func 3 (callS): local.get 0; struct.get 1 0; call_ref 0
	f3 := []byte{0x00, 0x20, 0x00, 0xfb, 0x02, 0x01, 0x00, 0x14, 0x00, 0x0b}
	// Func 4 (callA): local.get 0; i32.const 0; array.get 2; call_ref 0
	f4 := []byte{0x00, 0x20, 0x00, 0x41, 0x00, 0xfb, 0x0b, 0x02, 0x14, 0x00, 0x0b}

	wrap := func(b []byte) []byte { return append(secU32(nil, uint32(len(b))), b...) }
	// Declarative elem segment declaring func 0
	elem := []byte{0x03, 0x00, 0x01, 0x00}

	bin := secModule(
		secSection(1, secVec(tSig, tStruct, tArr, tMakeS, tMakeA, tCallS, tCallA)),
		secSection(3, secVec([]byte{0}, []byte{3}, []byte{4}, []byte{5}, []byte{6})),
		secSection(7, secVec(
			append(secName("makeS"), 0x00, 0x01),
			append(secName("makeA"), 0x00, 0x02),
			append(secName("callS"), 0x00, 0x03),
			append(secName("callA"), 0x00, 0x04),
		)),
		secSection(9, secVec(elem)),
		secSection(10, secVec(wrap(f0), wrap(f1), wrap(f2), wrap(f3), wrap(f4))),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	sA := NewStore(Config{})
	instA, err := sA.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate A: %v", err)
	}
	sB := NewStore(Config{})
	instB, err := sB.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate B: %v", err)
	}

	resS, err := instA.Export("makeS").(*Func).Call()
	if err != nil {
		t.Fatalf("makeS: %v", err)
	}
	resA, err := instA.Export("makeA").(*Func).Call()
	if err != nil {
		t.Fatalf("makeA: %v", err)
	}

	if _, err := instB.Export("callS").(*Func).Call(resS[0]); err == nil {
		t.Errorf("WASM-08 confirmed: Store B accepted Store A's *Struct and executed Store A's *Func")
	}
	if _, err := instB.Export("callA").(*Func).Call(resA[0]); err == nil {
		t.Errorf("WASM-08 confirmed: Store B accepted Store A's *Array and executed Store A's *Func")
	}

	// Foreign *Exception created in Store A rejected by Store B's Global/Table.
	tag := NewTag(&FuncType{Params: []ValType{I32}})
	excA, err := sA.NewException(tag, []Value{ValueI32(7)})
	if err != nil {
		t.Fatalf("NewException A: %v", err)
	}
	if _, err := sB.NewGlobal(GlobalType{Type: ExnRef, Mutable: true}, Value{Type: ExnRef, Ref: excA}); err == nil {
		t.Errorf("WASM-08 confirmed: Store B accepted Store A's *Exception in NewGlobal")
	}
}

// WASM-09: *Exception payloads must be charged to Store/process memory budgets.
func TestSecExceptionPayloadMemoryBudget(t *testing.T) {
	// Tag 0 with 1000 i64 parameters (~40 KiB per Exception).
	tTag := []byte{0x60}
	tTag = secU32(tTag, 1000)
	for i := 0; i < 1000; i++ {
		tTag = append(tTag, 0x7e) // i64
	}
	tTag = append(tTag, 0x00) // 0 results

	// Type 1: () -> exnref
	tFn := []byte{0x60, 0x00, 0x01, 0x69}
	// Type 2: () -> (exnref) block type
	// Body of func 0:
	//   block (result exnref)
	//     try_table (catch_all_ref 0)
	//       1000x (i64.const 1)
	//       throw 0
	//     end
	//     unreachable
	//   end
	var fb []byte
	fb = append(fb, 0x00)                         // 0 locals
	fb = append(fb, 0x02, 0x69)                   // block (result exnref)
	fb = append(fb, 0x1f, 0x40, 0x01, 0x03, 0x00) // try_table () 1 [catch_all_ref 0]
	for i := 0; i < 1000; i++ {
		fb = append(fb, 0x42, 0x01) // i64.const 1
	}
	fb = append(fb, 0x08, 0x00) // throw 0
	fb = append(fb, 0x0b)       // end try_table
	fb = append(fb, 0x00)       // unreachable
	fb = append(fb, 0x0b)       // end block
	fb = append(fb, 0x0b)       // end func

	code := append(secU32(nil, uint32(len(fb))), fb...)
	bin := secModule(
		secSection(1, secVec(tTag, tFn)),
		secSection(3, secVec([]byte{1})),
		secSection(13, secVec([]byte{0x00, 0x00})), // tag 0: attr 0, type 0
		secSection(7, secVec(append(secName("mk"), 0x00, 0x00))),
		secSection(10, secVec(code)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	// Budget: 512 KiB. 40 exceptions * 40 KiB = 1.6 MiB > 512 KiB.
	s := NewStore(Config{MaxStoreMemory: 512 << 10})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	mk := inst.Export("mk").(*Func)
	var keep []Value
	hitLimit := false
	for i := 0; i < 40; i++ {
		res, err := mk.Call()
		if errors.Is(err, ErrMemoryLimit) {
			hitLimit = true
			break
		}
		if err != nil {
			t.Fatalf("unexpected err at %d: %v", i, err)
		}
		keep = append(keep, res[0])
	}
	runtime.KeepAlive(keep)
	if !hitLimit {
		t.Fatalf("WASM-09 confirmed: allocated 40 x 40 KiB *Exception payloads without hitting 512 KiB Store budget (MemoryUsed=%d)", s.MemoryUsed())
	}
}

// WASM-15: Cross-instance calls must respect callee.inst.interrupted.
func TestSecCrossInstanceInterruptedGuard(t *testing.T) {
	// Module B: exports spin() (infinite loop) and ping() -> i32 { 7 }
	tVoid := []byte{0x60, 0x00, 0x00}
	tI32 := []byte{0x60, 0x00, 0x01, 0x7f}
	fSpin := []byte{0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x0b}
	fPing := []byte{0x00, 0x41, 0x07, 0x0b}
	wrap := func(b []byte) []byte { return append(secU32(nil, uint32(len(b))), b...) }
	binB := secModule(
		secSection(1, secVec(tVoid, tI32)),
		secSection(3, secVec([]byte{0}, []byte{1})),
		secSection(7, secVec(
			append(secName("spin"), 0x00, 0x00),
			append(secName("ping"), 0x00, 0x01),
		)),
		secSection(10, secVec(wrap(fSpin), wrap(fPing))),
	)
	// Module A: imports env.ping () -> i32, exports callB() and tailB()
	imp := append(secName("env"), secName("ping")...)
	imp = append(imp, 0x00, 0x00)
	fCallB := []byte{0x00, 0x10, 0x00, 0x0b}
	fTailB := []byte{0x00, 0x12, 0x00, 0x0b}
	binA := secModule(
		secSection(1, secVec(tI32)),
		secSection(2, secVec(imp)),
		secSection(3, secVec([]byte{0}, []byte{0})),
		secSection(7, secVec(
			append(secName("callB"), 0x00, 0x01),
			append(secName("tailB"), 0x00, 0x02),
		)),
		secSection(10, secVec(wrap(fCallB), wrap(fTailB))),
	)
	mB, err := Compile(binB)
	if err != nil {
		t.Fatalf("Compile B: %v", err)
	}
	mA, err := Compile(binA)
	if err != nil {
		t.Fatalf("Compile A: %v", err)
	}
	errStop := errors.New("abort")
	stop := false
	s := NewStore(Config{
		PollInterval: 8,
		Poll: func() error {
			if stop {
				return errStop
			}
			return nil
		},
	})
	instB, err := s.Instantiate(mB, nil)
	if err != nil {
		t.Fatalf("Instantiate B: %v", err)
	}
	instA, err := s.Instantiate(mA, []Extern{instB.Export("ping")})
	if err != nil {
		t.Fatalf("Instantiate A: %v", err)
	}
	stop = true
	if _, err := instB.Export("spin").(*Func).Call(); !errors.Is(err, errStop) {
		t.Fatalf("spin err = %v", err)
	}
	stop = false
	if !instB.Interrupted() {
		t.Fatalf("instB should be interrupted")
	}
	// Cross-instance call and tail call into interrupted instB must trap TrapInterrupted!
	for _, name := range []string{"callB", "tailB"} {
		_, err := instA.Export(name).(*Func).Call()
		var tr *Trap
		if !errors.As(err, &tr) || tr.Code != TrapInterrupted {
			t.Errorf("WASM-15 confirmed: %s into interrupted instB returned err=%v, want TrapInterrupted", name, err)
		}
	}
}

// WASM-17: Instantiate must poll on large evalConstGC array.new fills, and unwind must poll.
func TestSecInstantiatePollAndUnwindPoll(t *testing.T) {
	errStop := errors.New("stop")
	// Module with 1 global: (array.new $i8 (i32.const 1) (i32.const 1<<22)) (4 MiB fill)
	tArr := []byte{0x5e, 0x78, 0x01} // (array (mut i8))
	glob := []byte{0x64, 0x00, 0x00, 0x41, 0x01, 0x41}
	glob = secS33(glob, 1<<22)
	glob = append(glob, 0xfb, 0x06, 0x00, 0x0b)
	bin := secModule(
		secSection(1, secVec(tArr)),
		secSection(6, secVec(glob)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	s := NewStore(Config{
		PollInterval: 16,
		Poll:         func() error { return errStop },
	})
	if _, err := s.Instantiate(m, nil); !errors.Is(err, errStop) {
		t.Fatalf("WASM-17 confirmed: Instantiate evalConstGC array.new(4M) did not poll (err=%v)", err)
	}
}

// WASM-19: Validator accepts >5-byte u64 memarg offset on 32-bit memory,
// causing translator panic (ErrInternal).
func TestSecValidatorOverlongMemArg32(t *testing.T) {
	// 32-bit memory 0 (min 1)
	// func: i32.const 0; i32.load align=0 offset=<6-byte LEB128 zero>; drop; end
	fb := []byte{0x00, 0x41, 0x00, 0x28, 0x00, 0x80, 0x80, 0x80, 0x80, 0x80, 0x00, 0x1a, 0x0b}
	code := append(secU32(nil, uint32(len(fb))), fb...)
	bin := secModule(
		secSection(1, secVec([]byte{0x60, 0x00, 0x00})),
		secSection(3, secVec([]byte{0})),
		secSection(5, secVec([]byte{0x00, 0x01})),
		secSection(7, secVec(append(secName("f"), 0x00, 0x00))),
		secSection(10, secVec(code)),
	)
	if _, err := Compile(bin); err == nil {
		t.Fatalf("WASM-19 confirmed: validator accepted 6-byte u64 offset on 32-bit memory")
	}
}

// WASM-20: Typed-nil *Struct/*Array/*Exception in importRef and typed-nil Extern in Instantiate must not panic.
func TestSecTypedNilNoPanic(t *testing.T) {
	s := NewStore(Config{})
	// Typed-nil *Struct in concrete ref / abstract ref must fail cleanly without panic.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("WASM-20 confirmed: unrecovered panic on typed-nil: %v", r)
		}
	}()
	// Struct global with typed-nil *Struct
	if _, err := s.NewGlobal(GlobalType{Type: RefType(StructRef, false)}, Value{Type: StructRef, Ref: (*Struct)(nil)}); err == nil {
		t.Errorf("WASM-20 confirmed: non-nullable structref accepted typed-nil (*Struct)(nil)")
	}
	if _, err := s.NewGlobal(GlobalType{Type: RefType(ArrayRef, false)}, Value{Type: ArrayRef, Ref: (*Array)(nil)}); err == nil {
		t.Errorf("WASM-20 confirmed: non-nullable arrayref accepted typed-nil (*Array)(nil)")
	}
	if _, err := s.NewGlobal(GlobalType{Type: RefType(ExnRef, false)}, Value{Type: ExnRef, Ref: (*Exception)(nil)}); err == nil {
		t.Errorf("WASM-20 confirmed: non-nullable exnref accepted typed-nil (*Exception)(nil)")
	}
	// Concrete struct type
	tStruct := []byte{0x5f, 0x01, 0x7f, 0x00}
	tFn := []byte{0x60, 0x01, 0x63, 0x00, 0x00}
	fb := []byte{0x00, 0x0b}
	code := append(secU32(nil, uint32(len(fb))), fb...)
	bin := secModule(
		secSection(1, secVec(tStruct, tFn)),
		secSection(3, secVec([]byte{1})),
		secSection(7, secVec(append(secName("f"), 0x00, 0x00))),
		secSection(10, secVec(code)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	// Passing typed-nil *Struct to concrete-typed Func.Call panics before defer recover()!
	_, err = inst.Export("f").(*Func).Call(Value{Type: ConcreteRef(0, true), Ref: (*Struct)(nil)})
	if err == nil {
		t.Errorf("WASM-20 confirmed: Func.Call accepted typed-nil (*Struct)(nil)")
	}
}

// WASM-21: Re-entrancy in Store.Release(), Memory.Grow() inside Poll, and stale pollAborted.
func TestSecReentrancyReleaseAndPollAborted(t *testing.T) {
	// 1. Store.Release() called inside a host function with nested Wasm frames must not panic.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("WASM-21 confirmed: unrecovered panic after Store.Release() during active call: %v", r)
		}
	}()
	// Module: imports env.h () -> (), defines f1() calling h(), defines f0() calling f1()
	tVoid := []byte{0x60, 0x00, 0x00}
	imp := append(secName("env"), secName("h")...)
	imp = append(imp, 0x00, 0x00)
	f1 := []byte{0x00, 0x10, 0x00, 0x0b} // call 0 (host)
	f0 := []byte{0x00, 0x10, 0x01, 0x0b} // call 1 (f1) -> ensures nframes > 0
	wrap := func(b []byte) []byte { return append(secU32(nil, uint32(len(b))), b...) }
	bin := secModule(
		secSection(1, secVec(tVoid)),
		secSection(2, secVec(imp)),
		secSection(3, secVec([]byte{0}, []byte{0})),
		secSection(7, secVec(append(secName("f0"), 0x00, 0x02))),
		secSection(10, secVec(wrap(f1), wrap(f0))),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	var s *Store
	s = NewStore(Config{})
	h := s.NewHostFunc(&FuncType{}, func([]Value) ([]Value, error) {
		s.Release()
		return nil, nil
	})
	inst, err := s.Instantiate(m, []Extern{h})
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	if _, err := inst.Export("f0").(*Func).Call(); err != nil {
		t.Fatalf("f0 after Release inside host call failed: %v", err)
	}

	// 2. Stale pollAborted after outermost host Func.Call must not brick healthy instance.
	s2 := NewStore(Config{})
	hf := s2.NewHostFunc(&FuncType{}, func([]Value) ([]Value, error) {
		s2.MarkInterrupted()
		return nil, errors.New("host interrupted")
	})
	_, _ = hf.Call()

	// Healthy instance that traps with unreachable
	fTrap := []byte{0x00, 0x00, 0x0b}
	binTrap := secModule(
		secSection(1, secVec(tVoid)),
		secSection(3, secVec([]byte{0})),
		secSection(7, secVec(append(secName("trap"), 0x00, 0x00))),
		secSection(10, secVec(wrap(fTrap))),
	)
	mTrap, err := Compile(binTrap)
	if err != nil {
		t.Fatalf("Compile trap: %v", err)
	}
	instTrap, err := s2.Instantiate(mTrap, nil)
	if err != nil {
		t.Fatalf("Instantiate trap: %v", err)
	}
	_, _ = instTrap.Export("trap").(*Func).Call()
	if instTrap.Interrupted() {
		t.Errorf("WASM-21 confirmed: stale pollAborted falsely marked healthy instance as Interrupted")
	}

	// 3. Memory.Grow inside Poll hook must be refused.
	var mem *Memory
	grewInPoll := false
	s3 := NewStore(Config{
		PollInterval: 1,
		Poll: func() error {
			if mem != nil {
				if _, ok := mem.Grow(1); ok {
					grewInPoll = true
				}
			}
			return errors.New("stop")
		},
	})
	mem, err = s3.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 4, HasMax: true}})
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	fLoop := []byte{0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x0b}
	binLoop := secModule(
		secSection(1, secVec(tVoid)),
		secSection(3, secVec([]byte{0})),
		secSection(7, secVec(append(secName("loop"), 0x00, 0x00))),
		secSection(10, secVec(wrap(fLoop))),
	)
	mLoop, _ := Compile(binLoop)
	instLoop, _ := s3.Instantiate(mLoop, nil)
	_, _ = instLoop.Export("loop").(*Func).Call()
	if grewInPoll {
		t.Errorf("WASM-21 confirmed: Memory.Grow succeeded inside Config.Poll hook")
	}
}

// WASM-24: Memory64 max limits > 65536 must not be clamped to 65536 for linking.
func TestSecMemory64LimitsLinking(t *testing.T) {
	// Module A exports memory64 (min=1, max=100000)
	limA := []byte{0x05, 0x01} // flags=5 (is64|hasMax), min=1
	limA = secU32(limA, 100000)
	binA := secModule(
		secSection(5, secVec(limA)),
		secSection(7, secVec(append(secName("m"), 0x02, 0x00))),
	)
	// Module B imports memory64 (min=1, max=70000)
	impB := append(secName("env"), secName("m")...)
	impB = append(impB, 0x02, 0x05, 0x01)
	impB = secU32(impB, 70000)
	binB := secModule(secSection(2, secVec(impB)))

	mA, err := Compile(binA)
	if err != nil {
		t.Fatalf("Compile A: %v", err)
	}
	mB, err := Compile(binB)
	if err != nil {
		t.Fatalf("Compile B: %v", err)
	}
	s := NewStore(Config{})
	instA, err := s.Instantiate(mA, nil)
	if err != nil {
		t.Fatalf("Instantiate A: %v", err)
	}
	if _, err := s.Instantiate(mB, []Extern{instA.Export("m")}); err == nil {
		t.Fatalf("WASM-24 confirmed: memory64 max=100000 erroneously linked against import max=70000")
	}
}

// WASM-18: memory64 bulk memory ops must use 64-bit bounds checks (not sat32
// truncation to 0xffffffff, which is in-bounds on a 4 GiB memory64).
func TestSecMemory64SatBounds(t *testing.T) {
	// Memory64 (min=1, max=65536), func fill(dst i64, val i32, len i64)
	tFn := []byte{0x60, 0x03, 0x7e, 0x7f, 0x7e, 0x00}
	lim := []byte{0x05, 0x01} // is64|hasMax, min=1
	lim = secU32(lim, MaxPages)
	fb := []byte{0x00, 0x20, 0x00, 0x20, 0x01, 0x20, 0x02, 0xfc, 0x0b, 0x00, 0x0b}
	code := append(secU32(nil, uint32(len(fb))), fb...)
	bin := secModule(
		secSection(1, secVec(tFn)),
		secSection(3, secVec([]byte{0})),
		secSection(5, secVec(lim)),
		secSection(7, secVec(append(secName("fill"), 0x00, 0x00))),
		secSection(10, secVec(code)),
	)
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	// Verify translated code routes memory64 memory.fill to opMemoryFillX without opSat64.
	cf, err := m.compile(0)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, in := range cf.code {
		if in.op == opSat64 {
			t.Fatalf("WASM-18 confirmed: memory64 memory.fill still uses opSat64 truncation")
		}
	}
	// Also test dst = 1<<32, len = 0 (out-of-bounds on 1-page memory64) traps cleanly.
	if _, err := inst.Export("fill").(*Func).Call(ValueI64(1<<32), ValueI32(1), ValueI64(1)); err == nil {
		t.Fatalf("memory64 memory.fill at 1<<32 did not trap")
	}
}

// WASM-09 (decoder): Custom section count and empty rec groups must be bounded/charged.
func TestSecDecoderCustomSectionLimit(t *testing.T) {
	// 50,000 tiny 3-byte custom sections (150 KB binary)
	var b bytes.Buffer
	b.Write([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})
	for i := 0; i < 50000; i++ {
		b.Write([]byte{0x00, 0x01, 0x00}) // custom section, len=1, empty name
	}
	m, err := Compile(b.Bytes())
	if err == nil && len(m.customs) == 50000 {
		t.Fatalf("WASM-09 confirmed: decoder accepted %d custom sections without cap", len(m.customs))
	}
}

// WASM-14: Validator try_table with many catch clauses must be bounded/fast.
func TestSecValidatorTryTableBounded(t *testing.T) {
	// Tag 0 with 1000 i32 params
	tTag := []byte{0x60}
	tTag = secU32(tTag, 1000)
	for i := 0; i < 1000; i++ {
		tTag = append(tTag, 0x7f)
	}
	tTag = append(tTag, 0x00)
	// Type 1: () -> ()
	tVoid := []byte{0x60, 0x00, 0x00}
	// Type 2: () -> (i32 * 1000)
	tBlock := []byte{0x60, 0x00}
	tBlock = secU32(tBlock, 1000)
	for i := 0; i < 1000; i++ {
		tBlock = append(tBlock, 0x7f)
	}

	// Body: block (type 2) [ try_table () <100000 catch clauses: catch 0 0> end unreachable ] end; unreachable; end
	const clauses = 100000
	var fb []byte
	fb = append(fb, 0x00)       // 0 locals
	fb = append(fb, 0x02, 0x02) // block type 2
	fb = append(fb, 0x1f, 0x40) // try_table ()
	fb = secU32(fb, clauses)
	for i := 0; i < clauses; i++ {
		fb = append(fb, 0x00, 0x00, 0x00) // catch tag=0 label=0
	}
	fb = append(fb, 0x0b, 0x00, 0x0b, 0x00, 0x0b)
	code := append(secU32(nil, uint32(len(fb))), fb...)
	bin := secModule(
		secSection(1, secVec(tTag, tVoid, tBlock)),
		secSection(3, secVec([]byte{1})),
		secSection(13, secVec([]byte{0x00, 0x00})),
		secSection(10, secVec(code)),
	)
	start := time.Now()
	_, err := Compile(bin)
	d := time.Since(start)
	if err == nil {
		t.Fatalf("WASM-14 confirmed: validator accepted try_table with %d clauses (%v)", clauses, d)
	}
	if d > 100*time.Millisecond {
		t.Fatalf("WASM-14 confirmed: rejecting try_table with %d clauses took %v", clauses, d)
	}
}
