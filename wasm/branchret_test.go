package wasm

import (
	"testing"
)

// retbrWasm is wat/retbr.wat: br_if / br_table to the function label with
// results that overlap parameter slots (found by review and differential
// fuzzing: the fall-through path read never-written slots).
const retbrWasm = "\x00\x61\x73\x6d\x01\x00\x00\x00\x01\x39\x09\x60\x00\x00\x60\x02\x7f\x7f\x02\x7f\x7f\x60\x03\x7f\x7f\x7f\x02\x7f\x7f\x60\x00\x02\x7f\x7f\x60\x01\x7d\x03\x7d\x7e\x7d\x60\x01\x7e\x02\x6f\x7e\x60\x00\x03\x7c\x7d\x7e\x60\x00\x01\x70\x60\x06\x7e\x7e\x7e\x7e\x7e\x7e\x01\x7e\x03\x0b\x0a\x00\x01\x02\x02\x01\x04\x05\x06\x07\x08\x07\x55\x09\x08\x62\x72\x69\x66\x5f\x72\x65\x74\x00\x01\x0b\x62\x72\x74\x61\x62\x6c\x65\x5f\x72\x65\x74\x00\x02\x0b\x62\x72\x74\x61\x62\x6c\x65\x5f\x6d\x69\x78\x00\x03\x0c\x62\x72\x69\x66\x5f\x72\x65\x74\x5f\x62\x6c\x6b\x00\x04\x02\x63\x37\x00\x05\x02\x61\x32\x00\x06\x02\x66\x30\x00\x07\x04\x66\x72\x65\x66\x00\x08\x05\x64\x69\x72\x74\x79\x00\x09\x09\x05\x01\x03\x00\x01\x00\x0a\xb2\x01\x0a\x02\x00\x0b\x0a\x00\x20\x01\x20\x00\x20\x00\x0d\x00\x0b\x0c\x00\x20\x01\x20\x00\x20\x02\x0e\x01\x00\x00\x0b\x0f\x00\x02\x03\x20\x01\x20\x00\x20\x02\x0e\x01\x01\x00\x0b\x0b\x11\x00\x02\x03\x20\x01\x20\x00\x20\x00\x0d\x01\x0b\x41\xe8\x07\x6a\x0b\x1c\x00\x43\x00\x00\x40\x40\x21\x00\x20\x00\x42\x80\x80\x80\x80\x80\x80\x80\x80\x80\x7f\x20\x00\x41\x00\x0d\x00\x0b\x13\x01\x01\x7e\x42\x09\x21\x01\xd0\x6f\x20\x01\x41\x02\x0e\x02\x00\x00\x00\x0b\x28\x02\x01\x7e\x01\x7f\x44\x00\x00\x00\x00\x00\x00\x00\x80\x44\x00\x00\x00\x00\x00\x00\x00\x80\x20\x01\x1c\x01\x7c\x43\x00\x00\x00\x80\x20\x00\x20\x01\x0d\x00\x0b\x14\x02\x01\x70\x01\x7f\x03\x7e\xd2\x00\x22\x00\x41\x01\x0e\x01\x01\x01\x0b\x00\x0b\x04\x00\x20\x00\x0b"

func TestBranchToFunctionLabel(t *testing.T) {
	bugHook = func(where string, r any) { t.Fatalf("bug in %s: %v", where, r) }
	defer func() { bugHook = nil }()
	m, err := Compile([]byte(retbrWasm))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := NewStore(Config{}).Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := ValueI64(0x5a5a5a5a5a5a5a5a)
	dirty := func() { call(t, inst, "dirty", g, g, g, g, g, g) }
	i32s := func(name string, want []int32, args ...int32) {
		t.Helper()
		dirty()
		var vs []Value
		for _, a := range args {
			vs = append(vs, ValueI32(a))
		}
		r := call(t, inst, name, vs...)
		for i, w := range want {
			if r[i].I32() != w {
				t.Errorf("%s%v = %v, want %v", name, args, r, want)
				return
			}
		}
	}
	i32s("brif_ret", []int32{7, 0}, 0, 7)
	i32s("brif_ret", []int32{7, 5}, 5, 7)
	i32s("brtable_ret", []int32{7, 3}, 3, 7, 0)
	i32s("brtable_ret", []int32{7, 3}, 3, 7, 1)
	i32s("brtable_mix", []int32{7, 3}, 3, 7, 0)
	i32s("brtable_mix", []int32{7, 3}, 3, 7, 1)
	i32s("brif_ret_blk", []int32{7, 1000}, 0, 7)
	i32s("brif_ret_blk", []int32{7, 5}, 5, 7) // br_if 1 is the function label

	dirty()
	if r := call(t, inst, "c7", ValueF32(9)); r[0].Bits != 0x40400000 || r[1].I64() != -1<<63 || r[2].Bits != 0x40400000 {
		t.Errorf("c7 = %#x %#x %#x", r[0].Bits, r[1].Bits, r[2].Bits)
	}
	dirty()
	if r := call(t, inst, "a2", ValueI64(0)); r[0].Ref != nil || r[1].I64() != 9 {
		t.Errorf("a2 = %v", r)
	}
	dirty()
	if r := call(t, inst, "f0"); r[0].Bits != 1<<63 || r[1].Bits != 1<<31 || r[2].Bits != 0 {
		t.Errorf("f0 = %#x %#x %#x", r[0].Bits, r[1].Bits, r[2].Bits)
	}
	dirty()
	if r := call(t, inst, "fref"); r[0].Ref == nil {
		t.Errorf("fref returned null")
	}
}

// TestDecoderConformance covers JS API decoding rules (WPT wasm/jsapi)
// and a fuzzer find.
func TestDecoderConformance(t *testing.T) {
	hdr := "\x00asm\x01\x00\x00\x00"
	for _, c := range []struct {
		name, bin string
		valid     bool
	}{
		{"custom section with empty name and payload", hdr + "\x00\x01\x00", true},
		{"custom section without payload", hdr + "\x00\x02\x01a", true},
		{"two name sections", hdr + "\x00\x05\x04name" + "\x00\x05\x04name", true},
		{"empty import module name", hdr + "\x01\x04\x01\x60\x00\x00" + "\x02\x06\x01\x00\x01f\x00\x00", true},
		{"function type index out of range", hdr + "\x01\x04\x01\x60\x00\x00\x03\x03\x02\x00\x30\x0a\x0a\x02\x05\x00\x10\x01\x30\x0b\x02\x00\x0b", false},
	} {
		err := Validate([]byte(c.bin))
		if (err == nil) != c.valid {
			t.Errorf("%s: err = %v, want valid=%v", c.name, err, c.valid)
		}
	}
	m, err := Compile([]byte(hdr + "\x00\x06\x04name\x01" + "\x00\x04\x03foo" + "\x00\x06\x04name\x02"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.CustomSections("name"); len(got) != 2 || string(got[0]) != "\x01" || string(got[1]) != "\x02" {
		t.Errorf("CustomSections(name) = %q", got)
	}
	if got := m.CustomSections("foo"); len(got) != 1 || len(got[0]) != 0 {
		t.Errorf("CustomSections(foo) = %q", got)
	}
}
