package cbor

import (
	"bytes"
	"encoding/hex"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 8949 Appendix A vectors in the supported subset.
func TestRFCVectors(t *testing.T) {
	cases := []struct {
		v   Value
		hex string
	}{
		{Uint(0), "00"},
		{Uint(1), "01"},
		{Uint(10), "0a"},
		{Uint(23), "17"},
		{Uint(24), "1818"},
		{Uint(25), "1819"},
		{Uint(100), "1864"},
		{Uint(1000), "1903e8"},
		{Uint(1000000), "1a000f4240"},
		{Uint(1000000000000), "1b000000e8d4a51000"},
		{Uint(18446744073709551615), "1bffffffffffffffff"},
		{Value{Kind: KindNint, Uint: 18446744073709551615}, "3bffffffffffffffff"},
		{Int(-1), "20"},
		{Int(-10), "29"},
		{Int(-100), "3863"},
		{Int(-1000), "3903e7"},
		{Bool(false), "f4"},
		{Bool(true), "f5"},
		{Null(), "f6"},
		{Bytes(nil), "40"},
		{Bytes([]byte{1, 2, 3, 4}), "4401020304"},
		{Text(""), "60"},
		{Text("a"), "6161"},
		{Text("IETF"), "6449455446"},
		{Text("\"\\"), "62225c"},
		{Text("\u00fc"), "62c3bc"},
		{Text("\u6c34"), "63e6b0b4"},
		{Text("\U00010151"), "64f0908591"},
		{Array(), "80"},
		{Array(Uint(1), Uint(2), Uint(3)), "83010203"},
		{Array(Uint(1), Array(Uint(2), Uint(3)), Array(Uint(4), Uint(5))), "8301820203820405"},
		{Map(), "a0"},
		{Map(Pair{Uint(1), Uint(2)}, Pair{Uint(3), Uint(4)}), "a201020304"},
		{Map(Pair{Text("a"), Uint(1)}, Pair{Text("b"), Array(Uint(2), Uint(3))}), "a26161016162820203"},
		{Array(Text("a"), Map(Pair{Text("b"), Text("c")})), "826161a161626163"},
	}
	for _, c := range cases {
		want := mustHex(t, c.hex)
		got, err := Encode(c.v)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("Encode(%+v) = %x, %v; want %s", c.v, got, err, c.hex)
		}
		dv, err := Decode(want, Limits{Canonical: true})
		if err != nil {
			t.Errorf("Decode(%s): %v", c.hex, err)
			continue
		}
		if !Equal(dv, c.v) {
			t.Errorf("Decode(%s) = %+v", c.hex, dv)
		}
	}
	// a 25-element array
	var vs []Value
	for i := 1; i <= 25; i++ {
		vs = append(vs, Uint(uint64(i)))
	}
	got, _ := Encode(Array(vs...))
	if want := mustHex(t, "98190102030405060708090a0b0c0d0e0f101112131415161718181819"); !bytes.Equal(got, want) {
		t.Errorf("25 elements: %x", got)
	}
}

func TestCanonicalKeyOrder(t *testing.T) {
	// CTAP2 §6: major type first (uints, then negative ints, then text),
	// then length, then bytewise
	m := Map(
		Pair{Int(-3), Uint(0)}, Pair{Text("aa"), Uint(0)}, Pair{Uint(1), Uint(0)},
		Pair{Int(-1), Uint(0)}, Pair{Uint(3), Uint(0)}, Pair{Int(-2), Uint(0)},
		Pair{Text("b"), Uint(0)}, Pair{Uint(100), Uint(0)},
	)
	got, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	want := mustHex(t, "a8 0100 0300 186400 2000 2100 2200 616200 62616100")
	if !bytes.Equal(got, want) {
		t.Fatalf("got %x\nwant %x", got, want)
	}
	if _, err := Encode(Map(Pair{Uint(1), Uint(0)}, Pair{Uint(1), Uint(2)})); err == nil {
		t.Error("duplicate key encoded")
	}
}

func TestDecodeRejects(t *testing.T) {
	cases := map[string]error{
		"":                    ErrTruncated,
		"18":                  ErrTruncated,
		"1817":                ErrNonMinimal, // 23 in two bytes
		"190017":              ErrNonMinimal,
		"1a0000ffff":          ErrNonMinimal,
		"1b00000000ffffffff":  ErrNonMinimal,
		"5f":                  ErrUnsupported, // indefinite bytes
		"9f01ff":              ErrUnsupported, // indefinite array
		"bf":                  ErrUnsupported,
		"c001":                ErrUnsupported, // tag
		"f7":                  ErrUnsupported, // undefined
		"f93c00":              ErrUnsupported, // half float
		"fb3ff199999999999a":  ErrUnsupported,
		"f820":                ErrUnsupported, // simple(32)
		"1c":                  ErrUnsupported, // reserved
		"62c3":                ErrTruncated,
		"61ff":                ErrInvalid, // bad UTF-8
		"5a ffffffff 00":      ErrTruncated,
		"9b ffffffffffffffff": ErrLimit,
		"bb ffffffffffffffff": ErrLimit,
		"a2 01 02 01 03":      ErrInvalid, // duplicate key
		"a1 80 00":            ErrUnsupported,
		"0000":                ErrTrailing,
		"a2 03 00 01 00":      ErrInvalid, // non-canonical order (strict)
		"a2 6161 00 20 00":    ErrInvalid,
		"8181818181818181818181818181818181818100": ErrLimit, // depth 17
	}
	for h, want := range cases {
		_, err := Decode(mustHex(t, h), Limits{Canonical: true})
		if !errors.Is(err, want) {
			t.Errorf("Decode(%s) = %v, want %v", h, err, want)
		}
	}
	// non-canonical order is accepted without Canonical
	if _, err := Decode(mustHex(t, "a2 03 00 01 00"), Limits{}); err != nil {
		t.Errorf("lenient order: %v", err)
	}
}

func TestLimits(t *testing.T) {
	// 5000 one-byte items in an array: over MaxItems
	b := []byte{0x99, 0x13, 0x88}
	b = append(b, bytes.Repeat([]byte{0}, 5000)...)
	if _, err := Decode(b, Limits{}); !errors.Is(err, ErrLimit) && !errors.Is(err, ErrTruncated) {
		t.Errorf("items: %v", err)
	}
	if _, err := Decode(b, Limits{MaxItems: 6000}); err != nil {
		t.Errorf("items raised: %v", err)
	}
	if _, err := Decode(make([]byte, 100), Limits{MaxBytes: 10}); !errors.Is(err, ErrLimit) {
		t.Errorf("bytes: %v", err)
	}
	// DecodeFirst leaves the rest
	v, rest, err := DecodeFirst(mustHex(t, "0102"), Limits{})
	if err != nil || v.Uint != 1 || !bytes.Equal(rest, []byte{2}) {
		t.Errorf("DecodeFirst: %v %v %x", v, err, rest)
	}
}

func TestAccessors(t *testing.T) {
	m := Map(Pair{Int(-2), Bytes([]byte{9})}, Pair{Text("fmt"), Text("none")})
	if v, ok := m.Get(-2); !ok || !bytes.Equal(v.Bytes, []byte{9}) {
		t.Error("Get")
	}
	if v, ok := m.GetText("fmt"); !ok || v.Text != "none" {
		t.Error("GetText")
	}
	if _, ok := Int(-5).Int64(); !ok {
		t.Error("Int64")
	}
	if _, ok := Uint(1 << 63).Int64(); ok {
		t.Error("Int64 overflow")
	}
}

// TestNeonCBORRegressions: canonical key order is CTAP2's (major type
// first); hostile container lengths neither pre-allocate nor report the
// wrong error.
func TestNeonCBORRegressions(t *testing.T) {
	b, err := Encode(Map(Pair{Key: Int(-1), Val: Uint(0)}, Pair{Key: Uint(24), Val: Uint(0)}))
	if err != nil || hex.EncodeToString(b) != "a21818002000" {
		t.Fatalf("Encode({24:0,-1:0}) = %x, %v", b, err)
	}
	if _, err := Decode(b, Limits{Canonical: true}); err != nil {
		t.Fatalf("canonical CTAP2 map rejected: %v", err)
	}
	b, _ = Encode(Map(Pair{Key: Text(""), Val: Uint(0)}, Pair{Key: Uint(100), Val: Uint(0)}))
	if hex.EncodeToString(b) != "a21864006000" {
		t.Fatalf("Encode({100:0,\"\":0}) = %x", b)
	}
	if _, err := Decode([]byte{0xa2, 0x20, 0x00, 0x18, 0x18, 0x00}, Limits{Canonical: true}); err == nil {
		t.Fatal("non-canonical order accepted")
	}
	// array(5000) with the bytes present: a limit, not truncation
	arr := append([]byte{0x99, 0x13, 0x88}, make([]byte, 5000)...)
	if _, err := Decode(arr, Limits{}); !errors.Is(err, ErrLimit) {
		t.Fatalf("array(5000): %v", err)
	}
	// 16 nested maps of 4096 declared pairs, 8 KB of input
	var in []byte
	for i := 0; i < 15; i++ {
		in = append(in, 0xb9, 0x10, 0x00, 0x00) // map(4096) { 0: map(...
	}
	in = append(in, 0xb9, 0x10, 0x00)
	in = append(in, make([]byte, 8192)...)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	for i := 0; i < 10; i++ {
		Decode(in, Limits{MaxItems: 1 << 20, MaxDepth: 32})
	}
	runtime.ReadMemStats(&m1)
	if per := (m1.TotalAlloc - m0.TotalAlloc) / 10; per > 512<<10 { // was 18 MB
		t.Fatalf("decoding %d hostile bytes allocated %d bytes", len(in), per)
	}
}
