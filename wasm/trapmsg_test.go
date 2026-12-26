package wasm

import (
	"errors"
	"testing"
)

// TestTrapMessagesV8 verifies that WebAssembly traps report the same
// RuntimeError messages as V8/Chromium across arithmetic, conversions,
// indirect calls, bulk segment init, GC segment ops, and throw_ref.
func TestTrapMessagesV8(t *testing.T) {
	// Helper to encode unsigned LEB128.
	uleb := func(v uint32) []byte {
		var out []byte
		for {
			b := byte(v & 0x7f)
			v >>= 7
			if v == 0 {
				return append(out, b)
			}
			out = append(out, b|0x80)
		}
	}
	sec := func(id byte, body []byte) []byte {
		return append(append([]byte{id}, uleb(uint32(len(body)))...), body...)
	}
	vec := func(items ...[]byte) []byte {
		out := uleb(uint32(len(items)))
		for _, it := range items {
			out = append(out, it...)
		}
		return out
	}
	fnBody := func(locals []byte, instrs ...byte) []byte {
		b := append(append([]byte{}, locals...), instrs...)
		b = append(b, 0x0b)
		return append(uleb(uint32(len(b))), b...)
	}

	// Build a module with all trap scenarios:
	// Types:
	//   0: () -> ()
	//   1: (i32, i32) -> (i32)
	//   2: (i64, i64) -> (i64)
	//   3: (f64) -> (i32)
	//   4: (f32) -> (i64)
	//   5: (i32) -> ()
	//   6: (i32, i32, i32) -> ()
	//   7: (array (mut i8)) (GC)
	//   8: (array (mut funcref)) (GC)
	//   9: (i32, i32) -> (arrayref)
	types := vec(
		[]byte{0x60, 0, 0},                   // 0: () -> ()
		[]byte{0x60, 2, 0x7f, 0x7f, 1, 0x7f}, // 1: (i32, i32) -> i32
		[]byte{0x60, 2, 0x7e, 0x7e, 1, 0x7e}, // 2: (i64, i64) -> i64
		[]byte{0x60, 1, 0x7c, 1, 0x7f},       // 3: (f64) -> i32
		[]byte{0x60, 1, 0x7d, 1, 0x7e},       // 4: (f32) -> i64
		[]byte{0x60, 1, 0x7f, 0},             // 5: (i32) -> ()
		[]byte{0x60, 3, 0x7f, 0x7f, 0x7f, 0}, // 6: (i32, i32, i32) -> ()
		[]byte{0x5e, 0x78, 0x01},             // 7: (array (mut i8))
		[]byte{0x5e, 0x70, 0x01},             // 8: (array (mut funcref))
		[]byte{0x60, 2, 0x7f, 0x7f, 1, 0x6a}, // 9: (i32, i32) -> arrayref
		[]byte{0x60, 1, 0x7f, 1, 0x7f},       // 10: (i32) -> i32
	)

	type fnDef struct {
		name   string
		typeIx byte
		body   []byte
	}
	fns := []fnDef{
		// 0: callee_void () -> ()
		{"callee_void", 0, fnBody([]byte{0})},
		// 1: i32_div_s
		{"i32_div_s", 1, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x6d)},
		// 2: i32_rem_s
		{"i32_rem_s", 1, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x6f)},
		// 3: i32_rem_u
		{"i32_rem_u", 1, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x70)},
		// 4: i64_div_s
		{"i64_div_s", 2, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x7f)},
		// 5: i64_rem_s
		{"i64_rem_s", 2, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x81)},
		// 6: i64_rem_u
		{"i64_rem_u", 2, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x82)},
		// 7: i32_trunc_f64_s (handled in fast)
		{"i32_trunc_f64_s", 3, fnBody([]byte{0}, 0x20, 0, 0xaa)},
		// 8: i32_trunc_f64_u (handled in run)
		{"i32_trunc_f64_u", 3, fnBody([]byte{0}, 0x20, 0, 0xab)},
		// 9: i64_trunc_f32_s (handled in run)
		{"i64_trunc_f32_s", 4, fnBody([]byte{0}, 0x20, 0, 0xae)},
		// 10: call_indirect expecting type 10 (i32)->i32, arg 0 = table index
		{"call_ind", 10, fnBody([]byte{0}, 0x41, 0, 0x20, 0, 0x11, 10, 0)},
		// 11: return_call_indirect expecting type 10 (i32)->i32
		{"ret_call_ind", 10, fnBody([]byte{0}, 0x41, 0, 0x20, 0, 0x13, 10, 0)},
		// 12: memory.init 0 0 (dst, src, n)
		{"mem_init", 6, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x20, 2, 0xfc, 8, 0, 0)},
		// 13: table.init 0 0 (dst, src, n)
		{"tbl_init", 6, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x20, 2, 0xfc, 12, 0, 0)},
		// 14: throw_ref on null exnref
		{"throw_null", 0, fnBody([]byte{0}, 0xd0, 0x69, 0x0a)},
		// 15: array.new_data 7 0 (off, n)
		{"arr_new_data", 9, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0xfb, 9, 7, 0)},
		// 16: array.new_elem 8 0 (off, n)
		{"arr_new_elem", 9, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0xfb, 10, 8, 0)},
		// 17: array.init_data 7 0 (dst, src, n) on a 4-byte array
		{"arr_init_data", 6, fnBody([]byte{0},
			0x41, 4, 0xfb, 7, 7, // array.new_default 7 (len 4)
			0x20, 0, 0x20, 1, 0x20, 2,
			0xfb, 18, 7, 0)},
		// 18: array.init_elem 8 0 (dst, src, n) on a 4-elem array
		{"arr_init_elem", 6, fnBody([]byte{0},
			0x41, 4, 0xfb, 7, 8, // array.new_default 8 (len 4)
			0x20, 0, 0x20, 1, 0x20, 2,
			0xfb, 19, 8, 0)},
		// 19: memory.init on memory 1 (opMemoryInitX)
		{"mem1_init", 6, fnBody([]byte{0}, 0x20, 0, 0x20, 1, 0x20, 2, 0xfc, 8, 0, 1)},
	}

	funcSec := uleb(uint32(len(fns)))
	var expItems [][]byte
	var codeItems [][]byte
	for i, fn := range fns {
		funcSec = append(funcSec, fn.typeIx)
		e := append(uleb(uint32(len(fn.name))), fn.name...)
		e = append(e, 0x00)
		e = append(e, uleb(uint32(i))...)
		expItems = append(expItems, e)
		codeItems = append(codeItems, fn.body)
	}

	// Table 0: size 2 funcref; elem 0 passive [func 0] (length 1); elem 1 active at offset 0: [func 0] (slot 0 = void fn, slot 1 = null)
	tableSec := vec([]byte{0x70, 0x00, 0x02})
	// Two memories (mem 0 and mem 1), each 1 page.
	memSec := vec([]byte{0x00, 0x01}, []byte{0x00, 0x01})
	// Passive element segment 0: 1 func (func 0); Active element segment 1: table 0 offset 0: [func 0]
	elemSec := vec(
		[]byte{0x01, 0x00, 0x01, 0x00},             // seg 0: passive funcref [func 0]
		[]byte{0x00, 0x41, 0x00, 0x0b, 0x01, 0x00}, // seg 1: active table 0 @0 [func 0]
	)
	// DataCount section (required for memory.init / array.new_data): 1 data segment
	dataCountSec := []byte{0x01}
	// Passive data segment 0: 4 bytes
	dataSec := vec([]byte{0x01, 0x04, 1, 2, 3, 4})

	var bin []byte
	bin = append(bin, "\x00asm\x01\x00\x00\x00"...)
	bin = append(bin, sec(1, types)...)
	bin = append(bin, sec(3, funcSec)...)
	bin = append(bin, sec(4, tableSec)...)
	bin = append(bin, sec(5, memSec)...)
	bin = append(bin, sec(7, vec(expItems...))...)
	bin = append(bin, sec(9, elemSec)...)
	bin = append(bin, sec(12, dataCountSec)...)
	bin = append(bin, sec(10, vec(codeItems...))...)
	bin = append(bin, sec(11, dataSec)...)

	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}

	cases := []struct {
		name    string
		fn      string
		args    []Value
		wantMsg string
	}{
		{"i32.div_s by zero", "i32_div_s", []Value{ValueI32(1), ValueI32(0)}, "divide by zero"},
		{"i32.div_s INT_MIN/-1", "i32_div_s", []Value{ValueI32(-2147483648), ValueI32(-1)}, "divide result unrepresentable"},
		{"i32.rem_s by zero", "i32_rem_s", []Value{ValueI32(1), ValueI32(0)}, "remainder by zero"},
		{"i32.rem_u by zero", "i32_rem_u", []Value{ValueI32(1), ValueI32(0)}, "remainder by zero"},
		{"i64.div_s by zero", "i64_div_s", []Value{ValueI64(1), ValueI64(0)}, "divide by zero"},
		{"i64.div_s INT_MIN/-1", "i64_div_s", []Value{ValueI64(-9223372036854775808), ValueI64(-1)}, "divide result unrepresentable"},
		{"i64.rem_s by zero", "i64_rem_s", []Value{ValueI64(1), ValueI64(0)}, "remainder by zero"},
		{"i64.rem_u by zero", "i64_rem_u", []Value{ValueI64(1), ValueI64(0)}, "remainder by zero"},
		{"i32.trunc_f64_s overflow (fast)", "i32_trunc_f64_s", []Value{ValueF64(1e20)}, "float unrepresentable in integer range"},
		{"i32.trunc_f64_u overflow (run)", "i32_trunc_f64_u", []Value{ValueF64(-1.0)}, "float unrepresentable in integer range"},
		{"i64.trunc_f32_s overflow (run)", "i64_trunc_f32_s", []Value{ValueF32(1e30)}, "float unrepresentable in integer range"},
		{"call_indirect oob", "call_ind", []Value{ValueI32(99)}, "table index is out of bounds"},
		{"call_indirect null", "call_ind", []Value{ValueI32(1)}, "null function"},
		{"call_indirect sig mismatch", "call_ind", []Value{ValueI32(0)}, "function signature mismatch"},
		{"return_call_indirect oob", "ret_call_ind", []Value{ValueI32(99)}, "table index is out of bounds"},
		{"return_call_indirect null", "ret_call_ind", []Value{ValueI32(1)}, "null function"},
		{"return_call_indirect sig mismatch", "ret_call_ind", []Value{ValueI32(0)}, "function signature mismatch"},
		{"memory.init mem oob", "mem_init", []Value{ValueI32(65536), ValueI32(0), ValueI32(1)}, "memory access out of bounds"},
		{"memory.init seg oob", "mem_init", []Value{ValueI32(0), ValueI32(0), ValueI32(5)}, "data segment out of bounds"},
		{"memory.init mem1 oob", "mem1_init", []Value{ValueI32(65536), ValueI32(0), ValueI32(1)}, "memory access out of bounds"},
		{"memory.init mem1 seg oob", "mem1_init", []Value{ValueI32(0), ValueI32(0), ValueI32(5)}, "data segment out of bounds"},
		{"table.init tbl oob", "tbl_init", []Value{ValueI32(2), ValueI32(0), ValueI32(1)}, "table index is out of bounds"},
		{"table.init seg oob", "tbl_init", []Value{ValueI32(0), ValueI32(0), ValueI32(2)}, "element segment out of bounds"},
		{"throw_ref null", "throw_null", nil, "rethrowing null value"},
		{"array.new_data seg oob", "arr_new_data", []Value{ValueI32(0), ValueI32(5)}, "data segment out of bounds"},
		{"array.new_elem seg oob", "arr_new_elem", []Value{ValueI32(0), ValueI32(2)}, "element segment out of bounds"},
		{"array.init_data seg oob", "arr_init_data", []Value{ValueI32(0), ValueI32(2), ValueI32(3)}, "data segment out of bounds"},
		{"array.init_elem seg oob", "arr_init_elem", []Value{ValueI32(0), ValueI32(0), ValueI32(2)}, "element segment out of bounds"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := inst.Export(tc.fn).(*Func)
			_, err := f.Call(tc.args...)
			var tr *Trap
			if !errors.As(err, &tr) {
				t.Fatalf("got %v, want *Trap", err)
			}
			if tr.Msg != tc.wantMsg {
				t.Errorf("trap message = %q, want %q", tr.Msg, tc.wantMsg)
			}
		})
	}
}
